package foundation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
)

func validateContent(t domain.Task, requireSpec bool) error {
	if t.CompletionMode == domain.CompletionReviewOnly && (t.BuildID != "" || t.Source != nil && t.Source.Ref != "") {
		return domain.Fail(domain.Invalid, "review-only cannot require a build or a writable contribution")
	}
	for _, field := range []struct {
		value    string
		name     string
		max      int
		required bool
	}{
		{t.Title, "title", 512, true},
		{t.Description, "description", 65536, requireSpec},
		{t.AcceptanceCriteria, "acceptance criteria", 32768, requireSpec},
	} {
		if err := domain.CheckText(field.value, field.name, field.max, field.required); err != nil {
			return err
		}
	}
	if !domain.PriorityRank(t.Priority).Valid() || t.Importance < 1 || t.Importance > 3 {
		return domain.Fail(domain.Invalid, "priority rank must be 1-4 (4 is P1) and importance 1-3")
	}
	if err := domain.ValidateProviderModel(t.Provider, t.Model); err != nil {
		return err
	}
	return t.RetryPolicy.Validate()
}

func (s *Store) saveTask(ctx context.Context, tx *sql.Tx, t *domain.Task, actor, action string, reasons ...string) error {
	if err := checkDiscussion(ctx, tx, *t, action); err != nil {
		return err
	}
	var previous domain.Status
	if t.Revision != 0 {
		if err := tx.QueryRowContext(ctx, "SELECT status FROM tasks WHERE id=?", t.ID).Scan(&previous); err != nil {
			return err
		}
	}
	if t.CompletionMode == domain.CompletionFinishIt && (t.Coordination == nil || t.Coordination.OwnerID == "" || t.AssigneeID != t.Coordination.OwnerID) {
		return domain.Fail(domain.Conflict, "the accountable owner must remain assigned")
	}
	if previous == domain.Completed && t.Status == domain.Todo {
		t.ReworkCount++
	}
	if len(t.SupportRequests) > 0 && (action == "edit" || action == "revert") {
		if err := s.inheritPriority(ctx, tx, t, actor); err != nil {
			return err
		}
	}
	if err := s.refreshCoordination(ctx, tx, t, previous, action == "coordinate"); err != nil {
		return err
	}
	if err := s.persistTask(ctx, tx, t, actor, action, reasons...); err != nil {
		return err
	}
	if err := s.syncProjectRoomFileGrants(ctx, tx, t.ProjectID); err != nil {
		return err
	}
	supportChanged := action == "dismiss-support" || action == "request-support" || action == "report" && len(t.SupportRequests) > 0
	if action == "coordinate" || supportChanged || previous == "" && t.Coordination != nil {
		if err := indexDependencies(ctx, tx, *t); err != nil {
			return err
		}
	}
	if t.SupportFor != nil && previous != "" && !t.SupportFor.Dismissed {
		if err := s.syncSupportParent(ctx, tx, *t, actor); err != nil {
			return err
		}
	}
	if previous != "" && (previous == domain.Done) != (t.Status == domain.Done) {
		return s.refreshDependents(ctx, tx, *t, actor)
	}
	return nil
}

// Use saveTask for ordinary writes. Only derived wait state and escalation
// receipts can be persisted directly, since they cannot change the graph,
// status, discussion, project membership or file grants.
func (s *Store) persistTask(ctx context.Context, tx *sql.Tx, t *domain.Task, actor, action string, reasons ...string) error {
	t.Revision++
	t.UpdatedAt = s.timestamp()
	data, err := encode(t)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO tasks(id, data, project_id, assignee_id, status, priority, archived)
VALUES(?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET data=excluded.data, assignee_id=excluded.assignee_id, status=excluded.status, priority=excluded.priority, archived=excluded.archived`,
		t.ID, data, t.ProjectID, t.AssigneeID, t.Status, t.Priority, t.ArchivedAt != 0)
	if err != nil {
		return err
	}
	if err := s.history(ctx, tx, t.ID, actor, action, t, reasons...); err != nil {
		return err
	}
	return s.event(ctx, tx, "task", t.ID, t.ID, t.ProjectID)
}

func (s *Store) CreateTask(ctx context.Context, actor string, req domain.TaskRequest) (domain.Task, error) {
	return mutate(ctx, s, actor, "task.create", req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.Task, error) {
		if req.CompletionMode != "" && req.CompletionMode != domain.CompletionCollaborative && (req.ManagementKey != "" || req.ManagementSubject != "" || len(req.ManagementEvidence) > 0) {
			return domain.Task{}, domain.Fail(domain.Invalid, "management scope is fixed")
		}
		if req.ManagementKey != "" || req.ManagementSubject != "" || len(req.ManagementEvidence) > 0 {
			return s.createManagement(ctx, tx, a, req)
		}
		var p domain.Project
		var err error
		if req.ProjectID == domain.AdhocProjectID {
			p, err = s.adhocProject(ctx, tx, a)
		} else {
			p, err = s.writeProject(ctx, tx, req.ProjectID, a.ID)
		}
		if err != nil {
			return domain.Task{}, err
		}
		if p.Archived {
			return domain.Task{}, domain.Fail(domain.Prerequisite, "project is archived")
		}
		if (req.Provider != "" || req.Model != "") && !authority(a, p) {
			return domain.Task{}, domain.Fail(domain.Denied, "task provider/model preferences require current project authority")
		}
		if req.SkipVerification != nil && *req.SkipVerification && !authority(a, p) {
			return domain.Task{}, domain.Fail(domain.Denied, "enabling skip_verification requires current project authority")
		}
		if req.Priority == 0 {
			req.Priority = domain.DefaultTaskRank
		}
		if req.Importance == 0 {
			req.Importance = 2
		}
		internalDelivery, err := internalSoftwareProject(ctx, tx, p.ID)
		if err != nil {
			return domain.Task{}, err
		}
		t := domain.Task{ID: domain.NewID("task"), ProjectID: req.ProjectID, Title: req.Title,
			Description: req.Description, AcceptanceCriteria: req.AcceptanceCriteria, ParentID: req.ParentID,
			RelatedTaskID: req.RelatedTaskID, Provider: req.Provider, Model: req.Model,
			Repetitive: req.Repetitive, Status: domain.Draft, Priority: req.Priority, Importance: req.Importance,
			SpecGeneration: 1, CreatedBy: a.ID, CreatedAt: s.timestamp(), SkipVerification: req.SkipVerification,
			Policy:      domain.ApprovalPolicy{RequiredActors: []string{}},
			RetryPolicy: domain.RetryPolicy{MaxRetries: 3, BackoffSeconds: 30}}
		if req.Coordination != nil {
			if err := configureTask(ctx, tx, a, p, &t, req.Coordination); err != nil {
				return t, err
			}
		}
		if req.CompletionMode != "" && req.CompletionMode != domain.CompletionCollaborative {
			var owner string
			if req.CompletionMode == domain.CompletionFinishIt && req.Coordination != nil {
				owner = req.Coordination.OwnerID
			}
			if err := s.setCompletion(ctx, tx, a, p, &t, req.CompletionMode, owner); err != nil {
				return t, err
			}
		}
		if req.Source != nil {
			if err := requireAuthority(a, p); err != nil {
				return t, err
			}
			if err := s.validateTaskSource(ctx, tx, p, req.Source); err != nil {
				return t, err
			}
			t.Source = req.Source
			t.Policy.IndependentReadiness, t.Policy.IndependentVerification = true, true
		}
		if p.ID == domain.FoundationProjectID || internalDelivery {
			t.Policy.IndependentReadiness, t.Policy.IndependentVerification = true, true
		}
		if p.ID == domain.AdhocProjectID {
			if req.ParentID != "" || req.Repetitive || req.Recurrence != nil {
				return t, domain.Fail(domain.Invalid, "Adhoc records must be standalone non-repetitive tasks")
			}
			t.AssigneeID, t.Status = a.ID, domain.Todo
			t.Policy.IndependentVerification = true
			t.RetryPolicy.MaxRetries = 0
		}
		if req.Recurrence != nil {
			if !req.Repetitive {
				return t, domain.Fail(domain.Invalid, "recurrence schedule requires repetitive=true")
			}
			if req.Recurrence.InheritReadiness {
				if err := requireAuthority(a, p); err != nil {
					return t, err
				}
			}
			rule, err := validateRecurrenceInput(req.Recurrence)
			if err != nil {
				return t, err
			}
			rule.Revision = 1
			t.Recurrence = &rule
		}
		if req.SkipVerification != nil && *req.SkipVerification && t.VerificationRequired() {
			return t, domain.Fail(domain.Denied, "this task requires separate verification")
		}
		if t.SkipVerification == nil {
			t.SkipVerification = new(t.SkipsVerification())
		}
		if err := validateContent(t, p.ID == domain.AdhocProjectID || p.ID == domain.FoundationProjectID || t.Source != nil || internalDelivery); err != nil {
			return t, err
		}
		t.Attachments, err = s.resolveAttachments(ctx, tx, a.ID, "", req.AttachmentIDs)
		if err != nil {
			return t, err
		}
		t.InputFiles, err = s.resolveInputFiles(ctx, tx, a.ID, t.AssigneeID, req.InputFileIDs)
		if err != nil {
			return t, err
		}
		t.PublicationPins, err = s.resolvePublicationPins(ctx, tx, a.ID, t.AssigneeID, req.PublicationVersionIDs)
		if err != nil {
			return t, err
		}
		if err := checkInlineAttachments(t.Description+"\n"+t.AcceptanceCriteria, t.Attachments); err != nil {
			return t, err
		}
		if req.RelatedTaskID != "" {
			if _, err := get[domain.Task](ctx, tx, "tasks", req.RelatedTaskID); err != nil {
				return t, err
			}
		}
		if req.ParentID != "" {
			parent, err := get[domain.Task](ctx, tx, "tasks", req.ParentID)
			if err != nil {
				return t, err
			}
			if parent.ProjectID != t.ProjectID {
				return t, domain.Fail(domain.Invalid, "parent must belong to the same project")
			}
		}
		err = s.saveTask(ctx, tx, &t, a.ID, "create")
		if err == nil && t.ProjectID == domain.AdhocProjectID {
			err = s.adhocCreationWorklog(ctx, tx, t, a.ID)
		}
		return t, err
	})
}

func invalidate(t *domain.Task) {
	t.SpecGeneration++
	t.Readiness, t.Verification, t.RetryApproval, t.Clarity = nil, nil, nil, nil
	t.Attempts, t.Failures, t.NextAttemptAt, t.UnsafeRetry = 0, 0, 0, false
	t.RecoveryRunID, t.RecoveryAttempts = "", 0
	if t.Waiting != nil && t.Waiting.Kind != "clarification" && t.Waiting.Kind != "direction" {
		t.Waiting = nil
	}
	if t.Status == domain.Completed || t.Status == domain.Done {
		t.Status = domain.Todo
	}
	if t.ActiveRun != nil {
		t.ActiveRun.StopRequested = true
		t.Status = domain.Paused
	}
}

func requireAuthority(a domain.Agent, p domain.Project) error {
	if !authority(a, p) {
		return domain.Fail(domain.Denied, "Founder or a current delegate of this project is required")
	}
	return nil
}

func eligibleApprover(a domain.Agent, p domain.Project, t domain.Task, verification bool) bool {
	return domain.EligibleApprover(a, p, t, verification)
}

func (s *Store) validApproval(ctx context.Context, q queryer, p domain.Project, t domain.Task, approval *domain.Approval, verify bool) (bool, error) {
	if approval == nil || approval.SpecGeneration != t.SpecGeneration || approval.ProjectEpoch != p.Epoch {
		return false, nil
	}
	actor, err := activeIdentitySubject(ctx, q, approval.ActorID)
	if err != nil {
		var fault *domain.Fault
		if errors.As(err, &fault) && (fault.Code == domain.NotFound || fault.Code == domain.Denied) {
			return false, nil
		}
		return false, err
	}
	if !eligibleApprover(actor, p, t, verify) {
		return false, nil
	}
	if !verify && approval.Inherited {
		if t.ParentID == "" {
			return false, nil
		}
		parent, err := get[domain.Task](ctx, q, "tasks", t.ParentID)
		if err != nil {
			var fault *domain.Fault
			if errors.As(err, &fault) && fault.Code == domain.NotFound {
				return false, nil
			}
			return false, err
		}
		if parent.ArchivedAt != 0 || !parent.Repetitive || parent.Status != domain.Todo ||
			parent.Recurrence == nil || parent.Recurrence.Paused || parent.Recurrence.ReconcileRequired ||
			!parent.Recurrence.InheritReadiness || parent.Readiness == nil || parent.Readiness.Inherited {
			return false, nil
		}
		return s.validApproval(ctx, q, p, parent, parent.Readiness, false)
	}
	return true, nil
}

func validateChange(req domain.TaskChange) error {
	fields := map[string]string{
		"edit":                 "title description acceptance_criteria priority importance attachment_ids input_file_ids publication_version_ids project_epoch",
		"coordinate":           "coordination project_epoch",
		"completion-mode":      "completion_mode agent_id project_epoch",
		"request-support":      "support_request project_epoch",
		"dismiss-support":      "support_task_id project_epoch",
		"inherit-priority":     "project_epoch",
		"recurrence":           "recurrence",
		"recurrence-reconcile": "reconcile",
		"verification-policy":  "skip_verification",
		"status":               "status project_epoch", "assign": "agent_id provider model catalog project_epoch", "provider": "provider model catalog",
		"workspace": "workspace_ref", "policy": "policy", "retry-policy": "retry_policy",
		"approve": "spec_generation project_epoch", "verify": "spec_generation result_generation decision",
		"requeue-verification": "spec_generation result_generation project_epoch run_id external_effects_inspected",
		"retry-approve":        "spec_generation run_id attempt", "recovery-review": "spec_generation run_id attempt", "withdraw": "",
		"ask-founder": "spec_generation project_epoch",
		"clarity":     "spec_generation answer_ids", "waiting": "spec_generation waiting",
		"revert": "history_sequence", "archive": "", "stop": "", "release": "run_id stopped_acknowledged",
		"source": "source project_epoch",
	}
	allowed, ok := fields[req.Kind]
	if !ok {
		return domain.Fail(domain.Invalid, "unknown task change kind")
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return err
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil {
		return err
	}
	for key := range values {
		if key == "operation_id" || key == "expected_revision" || key == "kind" || key == "reason" {
			continue
		}
		if !slices.Contains(strings.Fields(allowed), key) {
			return domain.Fail(domain.Invalid, "field "+key+" is not valid for "+req.Kind)
		}
	}
	return domain.CheckText(req.Reason, "change reason", 8192, true)
}

func (s *Store) ChangeTask(ctx context.Context, actor, id string, req domain.TaskChange) (domain.Task, error) {
	if err := validateChange(req); err != nil {
		return domain.Task{}, err
	}
	return mutate(ctx, s, actor, "task."+req.Kind+":"+id, req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.Task, error) {
		t, err := get[domain.Task](ctx, tx, "tasks", id)
		if err != nil {
			return t, err
		}
		p, err := get[domain.Project](ctx, tx, "projects", t.ProjectID)
		if err != nil {
			return t, err
		}
		internalDelivery, err := internalSoftwareProject(ctx, tx, p.ID)
		if err != nil {
			return t, err
		}
		if err := expect(t.Revision, req.ExpectedRevision); err != nil {
			return t, err
		}
		if t.ArchivedAt != 0 || p.Archived {
			return t, domain.Fail(domain.Prerequisite, "task or project is archived")
		}
		review := req.Kind == "verify" || req.Kind == "requeue-verification"
		if p.ID == domain.AdhocProjectID && (t.CreatedBy != a.ID || t.AssigneeID != a.ID) && !authority(a, p) &&
			!(review && eligibleApprover(a, p, t, true)) {
			return t, domain.Fail(domain.Denied, "only an Adhoc task's creator/assignee or current project authority may change it")
		}
		// A delegated decision is bound to the exact project snapshot seen by
		// the reviewer. Older clients omit this optional precondition.
		if req.ProjectEpoch != 0 && req.Kind != "requeue-verification" {
			if req.ProjectEpoch != p.Epoch {
				return t, domain.Fail(domain.Conflict, "project changed during delegate review")
			}
			if !authority(a, p) || (!a.Founder && a.Mode != "ai") {
				return t, domain.Fail(domain.Denied, "current project approval authority is required")
			}
		}
		if t.ManagementKey != "" {
			// The standing grant covers this fixed inspection only. A user
			// cannot convert it into an approved implementation by editing it.
			switch req.Kind {
			case "clarity", "waiting", "stop", "release", "archive", "withdraw":
			case "workspace":
				if t.WorkspaceRef != "" && t.WorkspaceRef != req.WorkspaceRef {
					return t, domain.Fail(domain.Denied, "management workspace is fixed")
				}
			case "status":
				if req.Status != domain.CancelledStatus && req.Status != domain.Paused {
					return t, domain.Fail(domain.Denied, "use a new decision for a new management scope")
				}
			default:
				return t, domain.Fail(domain.Denied, "management inspections have fixed scope and cannot be repurposed")
			}
		}
		administrative := slices.Contains([]string{"assign", "provider", "retry-approve", "recovery-review", "release", "source", "recurrence", "recurrence-reconcile", "verification-policy"}, req.Kind)
		if administrative {
			if err := requireAuthority(a, p); err != nil {
				return t, err
			}
		}
		if err := guardSupportChange(p, &t, a, req); err != nil {
			return t, err
		}
		switch req.Kind {
		case "completion-mode":
			if err := s.setCompletion(ctx, tx, a, p, &t, req.CompletionMode, req.AgentID); err != nil {
				return t, err
			}
		case "request-support":
			if err := validateSupport(a, p, &t, req.SupportRequest); err != nil {
				return t, err
			}
			if err := s.requestSupport(ctx, tx, a, p, &t, req.SupportRequest); err != nil {
				return t, err
			}
		case "dismiss-support":
			if err := s.dismissSupport(ctx, tx, a, p, &t, req.SupportTaskID, req.Reason); err != nil {
				return t, err
			}
		case "inherit-priority":
			if err := requireAuthority(a, p); err != nil {
				return t, err
			}
			if t.SupportFor == nil || !t.SupportFor.PriorityOverride {
				return t, domain.Fail(domain.Invalid, "there is no support priority override")
			}
			parent, err := get[domain.Task](ctx, tx, "tasks", t.SupportFor.TaskID)
			if err != nil {
				return t, err
			}
			t.Priority = parent.Priority
			t.SupportFor.PriorityOverride = false
		case "coordinate":
			if err := configureTask(ctx, tx, a, p, &t, req.Coordination); err != nil {
				return t, err
			}
		case "recurrence":
			if !t.Repetitive || p.ID == domain.AdhocProjectID {
				return t, domain.Fail(domain.Invalid, "only repetitive parent tasks accept a recurrence schedule")
			}
			if t.Recurrence != nil && t.Recurrence.ReconcileRequired {
				return t, domain.Fail(domain.Prerequisite, "reconcile restored recurring template with kind recurrence-reconcile before replacing its schedule")
			}
			rule, err := validateRecurrenceInput(req.Recurrence)
			if err != nil {
				return t, err
			}
			var prevRev int64
			if t.Recurrence != nil {
				prevRev = t.Recurrence.Revision
			}
			rule.Revision = prevRev + 1
			t.Recurrence = &rule
			invalidate(&t)
		case "recurrence-reconcile":
			if err := s.reconcileRecurringTask(ctx, tx, a, p, &t, req); err != nil {
				return t, err
			}
		case "source":
			if req.Source == nil {
				return t, domain.Fail(domain.Invalid, "source requires an exact hosted repository and commit")
			}
			if err := s.validateTaskSource(ctx, tx, p, req.Source); err != nil {
				return t, err
			}
			t.Source, t.ResultSource, t.BuildID = req.Source, nil, ""
			t.SkipVerification = new(false)
			t.Policy.IndependentReadiness, t.Policy.IndependentVerification = true, true
			invalidate(&t)
		case "edit":
			if req.Title == nil && req.Description == nil && req.AcceptanceCriteria == nil && req.Priority == nil && req.Importance == nil && req.AttachmentIDs == nil && req.InputFileIDs == nil && req.PublicationVersionIDs == nil {
				return t, domain.Fail(domain.Invalid, "edit must include an editable field")
			}
			if (req.Priority != nil || req.Importance != nil) && p.ID != domain.AdhocProjectID {
				if err := requireAuthority(a, p); err != nil {
					return t, err
				}
			}
			specChanged := req.Title != nil || req.Description != nil || req.AcceptanceCriteria != nil || req.AttachmentIDs != nil || req.InputFileIDs != nil || req.PublicationVersionIDs != nil
			if req.Title != nil {
				t.Title = *req.Title
			}
			if req.Description != nil {
				t.Description = *req.Description
			}
			if req.AcceptanceCriteria != nil {
				t.AcceptanceCriteria = *req.AcceptanceCriteria
			}
			if req.Priority != nil {
				t.Priority = *req.Priority
			}
			if req.Importance != nil {
				t.Importance = *req.Importance
			}
			if req.AttachmentIDs != nil {
				t.Attachments, err = s.resolveAttachments(ctx, tx, a.ID, "", *req.AttachmentIDs)
				if err != nil {
					return t, err
				}
			}
			if req.InputFileIDs != nil {
				t.InputFiles, err = s.resolveInputFiles(ctx, tx, a.ID, t.AssigneeID, *req.InputFileIDs)
				if err != nil {
					return t, err
				}
			}
			if req.PublicationVersionIDs != nil {
				t.PublicationPins, err = s.resolvePublicationPins(ctx, tx, a.ID, t.AssigneeID, *req.PublicationVersionIDs)
				if err != nil {
					return t, err
				}
			}
			if err := checkInlineAttachments(t.Description+"\n"+t.AcceptanceCriteria, t.Attachments); err != nil {
				return t, err
			}
			if specChanged {
				invalidate(&t)
			}
		case "assign", "provider":
			if err := domain.ValidateProviderModel(req.Provider, req.Model); err != nil {
				return t, err
			}
			if req.Kind == "assign" {
				if req.AgentID != "" {
					if _, err := activeIdentitySubject(ctx, tx, req.AgentID); err != nil {
						return t, err
					}
					if _, err := s.verifyLiveTaskReferences(ctx, tx, t, req.AgentID); err != nil {
						return t, err
					}
				}
				if t.AssigneeID != req.AgentID {
					if t.AssigneeID != "" {
						t.HandoffCount++
					}
					t.WorkspaceRef = ""
				}
				t.AssigneeID = req.AgentID
			}
			t.Provider, t.Model = req.Provider, req.Model
			if req.Catalog != nil {
				if err := s.validateModelChoice(ctx, tx, a, t.AssigneeID, *req.Catalog, t.Provider, t.Model); err != nil {
					return t, err
				}
			}
			invalidate(&t)
		case "workspace":
			if a.ID != t.AssigneeID {
				return t, domain.Fail(domain.Denied, "only the assigned worker sets its workspace reference")
			}
			if err := domain.CheckText(req.WorkspaceRef, "opaque workspace reference", 128, true); err != nil {
				return t, err
			}
			if !domain.ValidOperation(req.WorkspaceRef) {
				return t, domain.Fail(domain.Invalid, "workspace reference must be opaque, not a filesystem path")
			}
			initialApprovedBind := t.WorkspaceRef == "" && t.Readiness != nil
			changed := t.WorkspaceRef != req.WorkspaceRef
			t.WorkspaceRef = req.WorkspaceRef
			if changed && !initialApprovedBind {
				invalidate(&t)
			}
		case "policy":
			if req.Policy == nil || len(req.Policy.RequiredActors) > 32 {
				return t, domain.Fail(domain.Invalid, "bounded approval policy is required")
			}
			if (p.ID == domain.FoundationProjectID || t.Source != nil || internalDelivery) && (!req.Policy.IndependentReadiness || !req.Policy.IndependentVerification) {
				return t, domain.Fail(domain.Denied, "Foundation and internal software work retain independent readiness and verification")
			}
			for _, actor := range req.Policy.RequiredActors {
				if _, err := activeIdentitySubject(ctx, tx, actor); err != nil {
					return t, err
				}
			}
			weaker := (t.Policy.IndependentReadiness && !req.Policy.IndependentReadiness) ||
				(t.Policy.IndependentVerification && !req.Policy.IndependentVerification)
			for _, id := range req.Policy.RequiredActors {
				if len(t.Policy.RequiredActors) > 0 && !slices.Contains(t.Policy.RequiredActors, id) {
					weaker = true
				}
			}
			if len(t.Policy.RequiredActors) != 0 && len(req.Policy.RequiredActors) == 0 {
				weaker = true
			}
			if weaker {
				if err := requireAuthority(a, p); err != nil {
					return t, err
				}
			}
			t.Policy = *req.Policy
			if t.VerificationRequired() {
				t.SkipVerification = new(false)
			}
			invalidate(&t)
		case "verification-policy":
			if req.SkipVerification == nil {
				return t, domain.Fail(domain.Invalid, "verification-policy requires skip_verification")
			}
			if !slices.Contains([]domain.Status{domain.Draft, domain.Backlogged, domain.Todo, domain.Paused}, t.Status) ||
				t.ActiveRun != nil || t.LastRunID != "" || t.Attempts != 0 || t.Result != nil || t.ResultGeneration != 0 {
				return t, domain.Fail(domain.Prerequisite, "verification policy must be set before execution")
			}
			if *req.SkipVerification && t.VerificationRequired() {
				return t, domain.Fail(domain.Denied, "this task requires separate verification")
			}
			if t.SkipsVerification() != *req.SkipVerification {
				invalidate(&t)
			}
			t.SkipVerification = req.SkipVerification
		case "retry-policy":
			if req.RetryPolicy == nil {
				return t, domain.Fail(domain.Invalid, "retry policy is required")
			}
			if err := requireAuthority(a, p); err != nil {
				return t, err
			}
			t.RetryPolicy = *req.RetryPolicy
			invalidate(&t)
		case "status":
			if err := s.transition(&t, a, p, req.Status); err != nil {
				return t, err
			}
		case "approve":
			if err := requireDependencies(ctx, tx, t); err != nil {
				return t, err
			}
			if !eligibleApprover(a, p, t, false) {
				return t, domain.Fail(domain.Denied, "actor does not satisfy current readiness authority/policy")
			}
			if req.SpecGeneration != t.SpecGeneration {
				return t, domain.Fail(domain.Conflict, "specification changed")
			}
			if t.AssigneeID == "" || strings.TrimSpace(t.Description) == "" || strings.TrimSpace(t.AcceptanceCriteria) == "" || t.Waiting != nil || t.ActiveRun != nil {
				return t, domain.Fail(domain.Prerequisite, "readiness needs instructions, criteria, assignment, and no unresolved blocker/run")
			}
			if _, err := activeIdentitySubject(ctx, tx, t.AssigneeID); err != nil {
				return t, err
			}
			if _, err := s.verifyLiveTaskReferences(ctx, tx, t, a.ID, t.AssigneeID); err != nil {
				return t, err
			}
			t.Readiness = &domain.Approval{ActorID: a.ID, SpecGeneration: t.SpecGeneration, ProjectEpoch: p.Epoch, At: s.timestamp(), OperationID: req.OperationID}
		case "withdraw":
			if err := requireAuthority(a, p); err != nil {
				return t, err
			}
			t.Readiness, t.Verification, t.RetryApproval = nil, nil, nil
			if t.ActiveRun != nil {
				t.ActiveRun.StopRequested = true
			}
			if t.Status == domain.Done {
				t.Status = domain.Completed
			}
		case "verify":
			if t.Waiting != nil && t.Waiting.Kind == "direction" {
				return t, domain.Fail(domain.Prerequisite, "awaiting a Founder reply on the delegate question")
			}
			if !eligibleApprover(a, p, t, true) {
				return t, domain.Fail(domain.Denied, "actor does not satisfy current verification authority/policy")
			}
			if req.SpecGeneration != t.SpecGeneration || req.ResultGeneration != t.ResultGeneration {
				return t, domain.Fail(domain.Conflict, "specification or result changed")
			}
			if t.Status != domain.Completed || t.Result == nil || t.Result.SpecGeneration != t.SpecGeneration || t.ActiveRun != nil {
				return t, domain.Fail(domain.Prerequisite, "only a current completed result can be verified")
			}
			switch req.Decision {
			case "accept":
				if err := s.requireIntegratedSource(ctx, tx, t); err != nil {
					return t, err
				}
				t.Status, t.Waiting = domain.Done, nil
				t.Verification = &domain.Approval{ActorID: a.ID, SpecGeneration: t.SpecGeneration, ResultGeneration: t.ResultGeneration, ProjectEpoch: p.Epoch, At: s.timestamp(), OperationID: req.OperationID}
			case "rework":
				specGen, resultGen := t.SpecGeneration, t.ResultGeneration
				body := "Verification of result " + strconv.FormatInt(resultGen, 10) + ", rework: " + req.Reason
				if t.AssigneeID != "" && t.AssigneeID != a.ID {
					body += " @{" + t.AssigneeID + "}"
				}
				entry := domain.Entry{
					ID: domain.NewID("comment"), TaskID: t.ID, Kind: "comment", Body: body,
					Review:   &domain.ReviewReference{SpecGeneration: specGen, ResultGeneration: resultGen, Decision: "rework"},
					AuthorID: a.ID, Generation: 1, Revision: 1,
					CreatedAt: s.timestamp(), UpdatedAt: s.timestamp(),
				}
				if err := s.saveEntry(ctx, tx, &entry, a.ID, "verification"); err != nil {
					return t, err
				}
				t, err = get[domain.Task](ctx, tx, "tasks", t.ID)
				if err != nil {
					return t, err
				}
				invalidate(&t)
				t.Status = domain.Todo
				if eligibleApprover(a, p, t, false) && t.AssigneeID != "" &&
					strings.TrimSpace(t.Description) != "" && strings.TrimSpace(t.AcceptanceCriteria) != "" {
					if _, activeErr := activeIdentitySubject(ctx, tx, t.AssigneeID); activeErr == nil {
						if _, refErr := s.verifyLiveTaskReferences(ctx, tx, t, a.ID, t.AssigneeID); refErr == nil {
							t.Readiness = &domain.Approval{ActorID: a.ID, SpecGeneration: t.SpecGeneration, ProjectEpoch: p.Epoch, At: s.timestamp(), OperationID: req.OperationID}
						}
					} else {
						var fault *domain.Fault
						if !errors.As(activeErr, &fault) || (fault.Code != domain.Denied && fault.Code != domain.NotFound) {
							return t, activeErr
						}
					}
				}
			default:
				return t, domain.Fail(domain.Invalid, "verification decision must be accept or rework")
			}
		case "requeue-verification":
			if err := requeueVerification(ctx, tx, a, p, &t, req); err != nil {
				return t, err
			}
			req.Reason = "Inspected external effects of " + req.RunID + ". " + req.Reason
		case "recovery-review":
			if err := s.authorizeRecoveryReview(ctx, tx, a, p, &t, req); err != nil {
				return t, err
			}
		case "retry-approve":
			if !eligibleApprover(a, p, t, false) {
				return t, domain.Fail(domain.Denied, "actor does not satisfy retry approval policy")
			}
			if req.SpecGeneration != t.SpecGeneration || req.RunID != t.LastRunID || req.Attempt != t.Attempts+1 {
				return t, domain.Fail(domain.Conflict, "retry must identify the exact current specification, prior run, and next attempt")
			}
			if !t.UnsafeRetry || t.ActiveRun != nil {
				return t, domain.Fail(domain.Prerequisite, "no stopped unsafe attempt awaits approval")
			}
			t.RetryApproval = &domain.Approval{ActorID: a.ID, SpecGeneration: t.SpecGeneration, ProjectEpoch: p.Epoch, RunID: req.RunID, Attempt: req.Attempt, At: s.timestamp(), OperationID: req.OperationID}
		case "ask-founder":
			return s.askFounder(ctx, tx, a, p, t, req)
		case "clarity":
			if err := requireDependencies(ctx, tx, t); err != nil {
				return t, err
			}
			if a.ID != t.AssigneeID {
				return t, domain.Fail(domain.Denied, "only the assigned worker can record understanding")
			}
			if req.SpecGeneration != t.SpecGeneration {
				return t, domain.Fail(domain.Conflict, "specification changed")
			}
			if t.ActiveRun != nil {
				return t, domain.Fail(domain.Prerequisite, "stop active operations before reviewing continuation")
			}
			if t.Waiting != nil {
				if t.Waiting.Kind == "clarification" {
					if err := s.validateAnswers(ctx, tx, t, req.AnswerIDs); err != nil {
						return t, err
					}
				} else if t.Waiting.Kind == "retry" {
					if err := s.retryReady(ctx, tx, p, t); err != nil {
						return t, err
					}
				} else {
					return t, domain.Fail(domain.Prerequisite, "recorded blocker must be resolved before clarity review")
				}
			}
			t.Clarity = &domain.Clarity{ActorID: a.ID, SpecGeneration: t.SpecGeneration, DiscussionGeneration: t.DiscussionGeneration, ProjectEpoch: p.Epoch, Rationale: req.Reason, AnswerIDs: req.AnswerIDs}
			for _, id := range req.AnswerIDs {
				answer, err := get[domain.Entry](ctx, tx, "entries", id)
				if err != nil {
					return t, err
				}
				if answer.TaskID != t.ID || !domain.RelevantComment(answer, t, a.ID) {
					return t, domain.Fail(domain.Invalid, "reviewed answer must be a relevant comment on this task")
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO attention(agent_id,entry_id,generation,task_id,state) VALUES(?,?,?,?,'handled')
ON CONFLICT(agent_id,entry_id,generation) DO UPDATE SET state='handled'`, a.ID, answer.ID, answer.Generation, t.ID); err != nil {
					return t, err
				}
			}
			t.Waiting = nil
			if t.Status == domain.Paused {
				t.Status = domain.Todo
			}
		case "waiting":
			if t.Waiting != nil && t.Waiting.Kind == "direction" {
				return t, domain.Fail(domain.Prerequisite, "awaiting a Founder reply on the delegate question")
			}
			if a.ID != t.AssigneeID {
				return t, domain.Fail(domain.Denied, "only the assigned worker records its blockers")
			}
			if req.SpecGeneration != t.SpecGeneration {
				return t, domain.Fail(domain.Conflict, "specification changed")
			}
			if t.ActiveRun != nil {
				return t, domain.Fail(domain.Prerequisite, "active runs must pause through a fenced report")
			}
			if err := s.validateWaiting(ctx, tx, t, a.ID, req.Waiting); err != nil {
				return t, err
			}
			waiting := *req.Waiting
			waiting.Since = s.timestamp()
			t.Waiting, t.Clarity, t.Status = &waiting, nil, domain.Paused
		case "revert":
			if len(t.SupportRequests) > 0 && !authority(a, p) {
				return t, domain.Fail(domain.Denied, "reverting coordinated work requires project authority")
			}
			var data []byte
			if err := tx.QueryRowContext(ctx, "SELECT snapshot FROM histories WHERE source_id = ? AND sequence = ?", t.ID, req.HistorySequence).Scan(&data); err != nil {
				if err == sql.ErrNoRows {
					return t, domain.Fail(domain.NotFound, "snapshot is outside the retained three-history window")
				}
				return t, err
			}
			var prior domain.Task
			if err := json.Unmarshal(data, &prior); err != nil {
				return t, err
			}
			t.Title, t.Description, t.AcceptanceCriteria = prior.Title, prior.Description, prior.AcceptanceCriteria
			t.Priority, t.Importance = prior.Priority, prior.Importance
			invalidate(&t)
		case "archive":
			if !t.Status.Terminal() || t.ActiveRun != nil {
				return t, domain.Fail(domain.Prerequisite, "only stopped terminal tasks can be archived")
			}
			t.ArchivedAt = s.timestamp()
			if t.SupportFor != nil {
				if err := s.expireSupportEscalation(ctx, tx, t.ID); err != nil {
					return t, err
				}
			}
			for _, r := range t.SupportRequests {
				if err := s.expireSupportEscalation(ctx, tx, r.TaskID); err != nil {
					return t, err
				}
			}
		case "stop":
			if a.ID != t.AssigneeID && !authority(a, p) {
				return t, domain.Fail(domain.Denied, "only the worker or project authority can stop execution")
			}
			if t.ActiveRun == nil {
				return t, domain.Fail(domain.Prerequisite, "no active run")
			}
			t.ActiveRun.StopRequested, t.ActiveRun.AfterStop = true, domain.Paused
		case "release":
			if !req.StoppedAcknowledged || t.ActiveRun == nil || req.RunID != t.ActiveRun.ID {
				return t, domain.Fail(domain.Prerequisite, "exact run and explicit acknowledgment that its process has stopped are required")
			}
			run, err := get[domain.Run](ctx, tx, "runs", req.RunID)
			if err != nil {
				return t, err
			}
			run.State, run.Summary, run.FinishedAt = "interrupted", req.Reason, s.timestamp()
			if err := s.saveRun(ctx, tx, run); err != nil {
				return t, err
			}
			if run.Kind == domain.VerificationRun {
				afterStop := t.ActiveRun.AfterStop
				t.ActiveRun = nil
				if t.Result != nil && t.Result.SpecGeneration == t.SpecGeneration {
					t.Status = domain.Completed
					t.Waiting = &domain.Waiting{Kind: "verification", Reason: req.Reason, Since: s.timestamp()}
				}
				if afterStop == domain.CancelledStatus {
					t.Status, t.Waiting = domain.CancelledStatus, nil
				}
			} else {
				t.ActiveRun, t.Clarity, t.UnsafeRetry, t.Status = nil, nil, true, domain.Paused
				t.Waiting = &domain.Waiting{Kind: "retry", Reason: req.Reason, Since: s.timestamp()}
			}
		}
		if err := validateContent(t, p.ID == domain.AdhocProjectID || p.ID == domain.FoundationProjectID || t.Source != nil || internalDelivery); err != nil {
			return t, err
		}
		err = s.saveTask(ctx, tx, &t, a.ID, req.Kind, req.Reason)
		return t, err
	})
}

func (s *Store) transition(t *domain.Task, a domain.Agent, p domain.Project, next domain.Status) error {
	if t.ActiveRun != nil {
		if (a.ID != t.AssigneeID && !authority(a, p)) || (next != domain.Paused && next != domain.CancelledStatus) {
			return domain.Fail(domain.Prerequisite, "active work requires an authorized stop acknowledgment")
		}
		t.ActiveRun.StopRequested, t.ActiveRun.AfterStop, t.Status = true, next, domain.Paused
		return nil
	}
	allowed := map[domain.Status][]domain.Status{
		domain.Draft:      {domain.Backlogged, domain.Todo, domain.WontDo, domain.CancelledStatus},
		domain.Backlogged: {domain.Draft, domain.Todo, domain.WontDo, domain.CancelledStatus},
		domain.Todo:       {domain.Draft, domain.Backlogged, domain.Paused, domain.WontDo, domain.CancelledStatus},
		domain.Paused:     {domain.Todo, domain.Backlogged, domain.CancelledStatus},
	}
	if !slices.Contains(allowed[t.Status], next) {
		return domain.Fail(domain.Prerequisite, "transition requires the dedicated claim, report, verification, or rework operation")
	}
	if t.Waiting != nil && next == domain.Todo {
		return domain.Fail(domain.Prerequisite, "resolve the recorded blocker through clarity review")
	}
	t.Status = next
	return nil
}

func (s *Store) Task(ctx context.Context, actor, id string) (domain.Task, error) {
	if _, err := s.actor(ctx, s.db, actor); err != nil {
		return domain.Task{}, err
	}
	return get[domain.Task](ctx, s.db, "tasks", id)
}

func (s *Store) Tasks(ctx context.Context, actor string, query domain.ListQuery) (domain.Page[domain.Task], error) {
	page := domain.Page[domain.Task]{Items: []domain.Task{}}
	if query.Status != "" && !query.Status.Valid() {
		return page, domain.Fail(domain.Invalid, "unknown task status filter")
	}
	if _, err := s.actor(ctx, s.db, actor); err != nil {
		return page, err
	}
	limit, err := limitSize(query.Limit)
	if err != nil {
		return page, err
	}
	queryKey := query
	queryKey.Cursor, queryKey.Limit = "", limit
	raw, err := json.Marshal(queryKey)
	if err != nil {
		return page, err
	}
	last, err := readCursor(query.Cursor, actor, string(raw))
	if err != nil {
		return page, err
	}
	sqlQuery := "SELECT data FROM tasks WHERE id > ?"
	args := []any{last}
	if query.ProjectID != "" {
		sqlQuery += " AND project_id = ?"
		args = append(args, query.ProjectID)
	}
	if query.AssigneeID != "" {
		sqlQuery += " AND assignee_id = ?"
		args = append(args, query.AssigneeID)
	}
	if query.OwnerID != "" {
		sqlQuery += " AND json_extract(data,'$.coordination.owner_id') = ?"
		args = append(args, query.OwnerID)
	}
	if query.DependsOn != "" {
		sqlQuery += " AND id IN (SELECT task_id FROM task_dependencies WHERE prerequisite_id = ?)"
		args = append(args, query.DependsOn)
	}
	if query.Status != "" {
		sqlQuery += " AND status = ?"
		args = append(args, query.Status)
	}
	if !query.IncludeArchived {
		sqlQuery += " AND archived = 0"
	}
	sqlQuery += " ORDER BY id LIMIT ?"
	args = append(args, limit+1)
	rows, err := s.db.QueryContext(ctx, sqlQuery, args...)
	if err != nil {
		return page, err
	}
	page.Items, err = scanJSON[domain.Task](rows)
	if err != nil {
		return page, err
	}
	// A dense task page may include thousands of nested support summaries.
	// End the page on a whole task, keeping the caller's original cursor key.
	// This leaves room for the task bodies in the fixed native framing budget.
	links := 0
	for i, item := range page.Items {
		links += len(item.SupportRequests)
		if links > domain.MaxPageSupportSummaries {
			limit = min(limit, i)
			break
		}
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		page.NextCursor = makeCursor(actor, string(raw), page.Items[limit-1].ID)
	}
	return page, nil
}

func (s *Store) TaskSummary(ctx context.Context, actor string, query domain.ListQuery) (domain.TaskSummary, error) {
	summary := domain.TaskSummary{
		ProjectID:        query.ProjectID,
		AssigneeID:       query.AssigneeID,
		IncludeArchived:  query.IncludeArchived,
		ByStatus:         map[string]int{},
		ServerObservedAt: s.timestamp(),
	}
	if _, err := s.actor(ctx, s.db, actor); err != nil {
		return summary, err
	}
	sqlQuery := "SELECT status, count(*) FROM tasks WHERE 1=1"
	var args []any
	if query.ProjectID != "" {
		sqlQuery += " AND project_id = ?"
		args = append(args, query.ProjectID)
	}
	if query.AssigneeID != "" {
		sqlQuery += " AND assignee_id = ?"
		args = append(args, query.AssigneeID)
	}
	if !query.IncludeArchived {
		sqlQuery += " AND archived = 0"
	}
	sqlQuery += " GROUP BY status"
	rows, err := s.db.QueryContext(ctx, sqlQuery, args...)
	if err != nil {
		return summary, err
	}
	defer rows.Close()
	for rows.Next() {
		var status string
		var count int
		if err := rows.Scan(&status, &count); err != nil {
			return summary, err
		}
		summary.Total += count
		summary.ByStatus[status] = count
		switch domain.Status(status) {
		case domain.Draft, domain.Backlogged:
			summary.Backlog += count
		case domain.Todo:
			summary.Todo += count
		case domain.Running, domain.Paused:
			summary.InProgress += count
		case domain.Completed:
			summary.AwaitingVerification += count
		case domain.Done:
			summary.Done += count
		case domain.WontDo, domain.CancelledStatus:
			summary.Closed += count
		}
	}
	if err := rows.Err(); err != nil {
		return summary, err
	}
	return summary, nil
}

func (s *Store) Histories(ctx context.Context, actor, source string) ([]domain.History, error) {
	if _, err := s.actor(ctx, s.db, actor); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(source, "task_") && !strings.HasPrefix(source, "project_") && !strings.HasPrefix(source, "comment_") && !strings.HasPrefix(source, "worklog_") && !strings.HasPrefix(source, "note_") && !strings.HasPrefix(source, "publication_") {
		return nil, domain.Fail(domain.Denied, "private or unknown history source")
	}
	rows, err := s.db.QueryContext(ctx, "SELECT sequence, source_id, actor_id, action, reason, created_at, snapshot FROM histories WHERE source_id = ? ORDER BY sequence DESC", source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.History{}
	for rows.Next() {
		var h domain.History
		if err := rows.Scan(&h.Sequence, &h.SourceID, &h.ActorID, &h.Action, &h.Reason, &h.CreatedAt, &h.Snapshot); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *Store) Events(ctx context.Context, actor, project, task, since string, limit int) (domain.Page[domain.Event], error) {
	page := domain.Page[domain.Event]{Items: []domain.Event{}}
	if _, err := s.actor(ctx, s.db, actor); err != nil {
		return page, err
	}
	limit, err := limitSize(limit)
	if err != nil {
		return page, err
	}
	key := project + ":" + task + ":" + strconv.Itoa(limit)
	last, err := readCursor(since, actor, key)
	if err != nil {
		return page, err
	}
	if last == "" {
		last = "0"
	}
	sequence, err := strconv.ParseInt(last, 10, 64)
	if err != nil || sequence < 0 {
		return page, domain.Fail(domain.Invalid, "invalid watch cursor")
	}
	query := "SELECT sequence, topic, source_id, task_id, project_id, created_at FROM events WHERE sequence > ?"
	args := []any{sequence}
	if project != "" {
		query += " AND project_id = ?"
		args = append(args, project)
	}
	if task != "" {
		query += " AND task_id = ?"
		args = append(args, task)
	}
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY sequence LIMIT ?", args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var event domain.Event
		if err := rows.Scan(&event.Sequence, &event.Topic, &event.SourceID, &event.TaskID, &event.ProjectID, &event.CreatedAt); err != nil {
			return page, err
		}
		page.Items = append(page.Items, event)
		sequence = event.Sequence
	}
	page.NextCursor = makeCursor(actor, key, strconv.FormatInt(sequence, 10))
	return page, rows.Err()
}
