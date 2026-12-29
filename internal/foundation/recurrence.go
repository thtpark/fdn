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

func validateRecurrenceInput(rule *domain.RecurrenceRule) (domain.RecurrenceRule, error) {
	if rule == nil {
		return domain.RecurrenceRule{}, domain.Fail(domain.Invalid, "recurrence rule is required")
	}
	if rule.Revision != 0 || rule.ReconcileRequired || rule.RestoredAt != 0 || rule.ReconciledBy != "" || rule.ReconciledAt != 0 {
		return domain.RecurrenceRule{}, domain.Fail(domain.Invalid, "recurrence input cannot set server-maintained revision or restore fields")
	}
	return rule.Normalize()
}

func (s *Store) resolveInputFiles(ctx context.Context, q queryer, actor, assignee string, ids []string) ([]domain.FileReference, error) {
	if len(ids) > domain.MaxAttachments {
		return nil, domain.Fail(domain.Invalid, "at most 32 input files may be referenced")
	}
	references := make([]domain.FileReference, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if seen[id] {
			return nil, domain.Fail(domain.Invalid, "duplicate input file reference")
		}
		seen[id] = true
		file, err := readFile(ctx, q, id)
		if err != nil {
			return nil, err
		}
		if file.TransferTo != "" {
			return nil, domain.Fail(domain.Invalid, "designated one-recipient transfer files cannot be pinned on tasks")
		}
		if file.State != "ready" {
			return nil, domain.Fail(domain.Prerequisite, "only finalized available content may be referenced as an input file")
		}
		if err := requireFileReader(ctx, q, actor, file); err != nil {
			return nil, err
		}
		// Never auto-grant readership: an assigned worker must already hold an
		// explicit owner-issued FileGrant (or team publication).
		if assignee != "" {
			if err := requireFileReader(ctx, q, assignee, file); err != nil {
				return nil, domain.Fail(domain.Denied, "assigned worker lacks an explicit owner-issued read grant for input file "+id)
			}
		}
		references = append(references, file.FileReference)
	}
	return references, nil
}

func (s *Store) resolvePublicationPins(ctx context.Context, q queryer, actor, assignee string, versionIDs []string) ([]domain.PublicationPin, error) {
	if len(versionIDs) > domain.MaxAttachments {
		return nil, domain.Fail(domain.Invalid, "at most 32 publication versions may be pinned")
	}
	pins := make([]domain.PublicationPin, 0, len(versionIDs))
	seenVersion := make(map[string]bool, len(versionIDs))
	seenPub := make(map[string]bool, len(versionIDs))
	for _, vid := range versionIDs {
		if !strings.HasPrefix(vid, "publication_version_") {
			return nil, domain.Fail(domain.Invalid, "task publication pins must specify immutable publication_version IDs, never mutable publication IDs")
		}
		if seenVersion[vid] {
			return nil, domain.Fail(domain.Invalid, "duplicate publication version pin")
		}
		seenVersion[vid] = true
		pub, err := get[domain.Publication](ctx, q, "publication_versions", vid)
		if err != nil {
			return nil, err
		}
		if pub.VersionID != vid {
			return nil, domain.Fail(domain.Invalid, "publication version snapshot does not match requested version ID")
		}
		if seenPub[pub.ID] {
			return nil, domain.Fail(domain.Invalid, "cannot pin multiple versions of the same publication on one task")
		}
		seenPub[pub.ID] = true
		for _, att := range pub.Attachments {
			file, err := readFile(ctx, q, att.ID)
			if err != nil {
				return nil, err
			}
			if file.State != "ready" || !file.TeamReadable || file.SHA256 != att.SHA256 {
				return nil, domain.Fail(domain.Prerequisite, "attachment "+att.ID+" of pinned publication version "+vid+" is missing, deleted or no longer team-readable")
			}
			if err := requireFileReader(ctx, q, actor, file); err != nil {
				return nil, err
			}
			if assignee != "" {
				if err := requireFileReader(ctx, q, assignee, file); err != nil {
					return nil, err
				}
			}
		}
		pins = append(pins, domain.PublicationPin{
			PublicationID: pub.ID,
			VersionID:     pub.VersionID,
			Kind:          pub.Kind,
			Scope:         pub.Scope,
			TargetID:      pub.TargetID,
			Title:         pub.Title,
			Revision:      pub.Revision,
			SHA256:        pub.SHA256,
		})
	}
	return pins, nil
}

// verifyLiveTaskReferences rechecks current availability and exact readership
// of all attached files, private input file grants, and pinned immutable
// publication versions without upgrading version pins or broadening readership.
func (s *Store) verifyLiveTaskReferences(ctx context.Context, q queryer, t domain.Task, readers ...string) (string, error) {
	for _, ref := range t.Attachments {
		file, err := readFile(ctx, q, ref.ID)
		if err != nil {
			if domain.AsFault(err).Code == domain.NotFound {
				return "attachment-unavailable", domain.Fail(domain.Prerequisite, "task attachment "+ref.ID+" is missing")
			}
			return "attachment-unavailable", err
		}
		if file.State != "ready" || !file.TeamReadable || file.SHA256 != ref.SHA256 {
			return "attachment-unavailable", domain.Fail(domain.Prerequisite, "task attachment "+ref.ID+" is deleted or no longer available")
		}
		for _, reader := range readers {
			if reader == "" {
				continue
			}
			if err := requireFileReader(ctx, q, reader, file); err != nil {
				return "attachment-unavailable", err
			}
		}
	}
	for _, ref := range t.InputFiles {
		file, err := readFile(ctx, q, ref.ID)
		if err != nil {
			if domain.AsFault(err).Code == domain.NotFound {
				return "attachment-unavailable", domain.Fail(domain.Prerequisite, "task input file "+ref.ID+" is missing")
			}
			return "attachment-unavailable", err
		}
		if file.State != "ready" || file.SHA256 != ref.SHA256 {
			return "attachment-unavailable", domain.Fail(domain.Prerequisite, "task input file "+ref.ID+" is deleted or no longer available")
		}
		for _, reader := range readers {
			if reader == "" {
				continue
			}
			if err := requireFileReader(ctx, q, reader, file); err != nil {
				return "file-grant-withdrawn", domain.Fail(domain.Denied, "read grant for input file "+ref.ID+" is missing or withdrawn for "+reader)
			}
		}
	}
	for _, pin := range t.PublicationPins {
		pub, err := get[domain.Publication](ctx, q, "publication_versions", pin.VersionID)
		if err != nil {
			if domain.AsFault(err).Code == domain.NotFound {
				return "publication-unavailable", domain.Fail(domain.Prerequisite, "pinned publication version "+pin.VersionID+" is missing")
			}
			return "publication-unavailable", err
		}
		if pub.ID != pin.PublicationID || pub.VersionID != pin.VersionID || pub.SHA256 != pin.SHA256 {
			return "publication-unavailable", domain.Fail(domain.Prerequisite, "pinned publication version "+pin.VersionID+" failed integrity check")
		}
		for _, att := range pub.Attachments {
			file, err := readFile(ctx, q, att.ID)
			if err != nil {
				if domain.AsFault(err).Code == domain.NotFound {
					return "attachment-unavailable", domain.Fail(domain.Prerequisite, "attachment "+att.ID+" of pinned publication version "+pin.VersionID+" is missing")
				}
				return "attachment-unavailable", err
			}
			if file.State != "ready" || !file.TeamReadable || file.SHA256 != att.SHA256 {
				return "attachment-unavailable", domain.Fail(domain.Prerequisite, "attachment "+att.ID+" of pinned publication version "+pin.VersionID+" is deleted or unavailable")
			}
			for _, reader := range readers {
				if reader == "" {
					continue
				}
				if err := requireFileReader(ctx, q, reader, file); err != nil {
					return "attachment-unavailable", err
				}
			}
		}
	}
	return "", nil
}

func (s *Store) evaluateParentRecurrence(ctx context.Context, q queryer, p domain.Project, parent domain.Task, nowUnix int64) (domain.RecurrenceStatus, error) {
	status := domain.RecurrenceStatus{
		TaskID:           parent.ID,
		SpecGeneration:   parent.SpecGeneration,
		ProjectEpoch:     p.Epoch,
		Policy:           parent.Policy,
		ServerObservedAt: nowUnix,
	}
	if parent.Recurrence != nil {
		ruleCopy := *parent.Recurrence
		status.Rule = &ruleCopy
		status.Configured = true
		status.ScheduleRevision = parent.Recurrence.Revision
		status.ReconcileRequired = parent.Recurrence.ReconcileRequired
	}

	generated := map[string]bool{}
	rows, err := q.QueryContext(ctx, "SELECT period_key, status FROM task_occurrences WHERE parent_id = ?", parent.ID)
	if err != nil {
		return status, err
	}
	for rows.Next() {
		var key, occStatus string
		if err := rows.Scan(&key, &occStatus); err != nil {
			rows.Close()
			return status, err
		}
		generated[key] = true
		if occStatus == "generated" {
			status.TotalGenerated++
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return status, err
	}

	var lastRaw []byte
	err = q.QueryRowContext(ctx, `SELECT data FROM task_occurrences WHERE parent_id = ? AND status = 'generated'
ORDER BY generated_at DESC, due_at DESC, id DESC LIMIT 1`, parent.ID).Scan(&lastRaw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return status, err
	}
	if err == nil {
		var lastOcc domain.TaskOccurrence
		if err := json.Unmarshal(lastRaw, &lastOcc); err != nil {
			return status, err
		}
		status.LastOccurrence = &lastOcc
		if lastOcc.ChildTaskID != "" {
			if child, childErr := get[domain.Task](ctx, q, "tasks", lastOcc.ChildTaskID); childErr == nil {
				status.LastChildStatus = child.Status
			}
		}
	}

	if !parent.Repetitive {
		status.BlockedCode = "not-repetitive"
		status.BlockedReason = "task is not a repetitive parent"
		return status, nil
	}
	if parent.Recurrence == nil {
		status.BlockedCode = "schedule-unconfigured"
		status.BlockedReason = "repetitive parent has no recurrence schedule configured; marker-only parents remain inert"
		return status, nil
	}

	duePeriods, nextPeriod, err := domain.EvaluateRecurrence(*parent.Recurrence, nowUnix, generated)
	if err != nil {
		return status, err
	}
	status.PendingDueCount = len(duePeriods)
	if len(duePeriods) > 0 {
		due := duePeriods[0]
		status.DuePeriod = &due
	}
	if nextPeriod != nil {
		status.NextPeriod = nextPeriod
		status.NextDueAt = nextPeriod.DueAt
	}

	if parent.ArchivedAt != 0 || p.Archived {
		status.BlockedCode = "archived"
		status.BlockedReason = "repetitive parent or its project is archived"
		return status, nil
	}
	if parent.Recurrence.ReconcileRequired {
		status.BlockedCode = "reconcile-required"
		status.BlockedReason = "restored recurring template requires explicit authority reconciliation before generating occurrences"
		return status, nil
	}
	if parent.Recurrence.Paused {
		status.BlockedCode = "schedule-paused"
		status.BlockedReason = "recurrence schedule is paused"
		return status, nil
	}
	if parent.Status != domain.Todo {
		status.BlockedCode = "parent-status"
		status.BlockedReason = "repetitive parent must be in todo status to generate occurrences"
		return status, nil
	}
	if parent.Waiting != nil {
		status.BlockedCode = "waiting"
		status.BlockedReason = "repetitive parent has an unresolved waiting blocker"
		return status, nil
	}
	if parent.AssigneeID == "" {
		status.BlockedCode = "unassigned"
		status.BlockedReason = "repetitive parent has no assigned worker"
		return status, nil
	}
	assignee, err := activeIdentitySubject(ctx, q, parent.AssigneeID)
	if err != nil {
		status.BlockedCode = "assignee-inactive"
		status.BlockedReason = "assigned worker does not have an active non-banned identity"
		return status, nil
	}
	if assignee.Mode != "ai" {
		status.BlockedCode = "assignee-paused"
		status.BlockedReason = "assigned worker is not in ai mode"
		return status, nil
	}
	var activeRuns int
	if err := q.QueryRowContext(ctx, "SELECT count(*) FROM tasks WHERE json_extract(data, '$.active_run.agent_id') = ?", assignee.ID).Scan(&activeRuns); err != nil {
		return status, err
	}
	if activeRuns != 0 {
		status.BlockedCode = "assignee-busy"
		status.BlockedReason = "assigned worker owns an active task under the single-slot rule"
		return status, nil
	}
	var activeSessions int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM sessions
WHERE target_id=? AND state IN ('consented','active') AND `+sessionLiveSQL+`
AND (json_extract(data,'$.purpose')='sharing-input'
OR (json_extract(data,'$.purpose')='sharing' AND COALESCE(json_extract(data,'$.input_requested_by'),'')<>''))`,
		assignee.ID, nowUnix).Scan(&activeSessions); err != nil {
		return status, err
	}
	if activeSessions != 0 {
		status.BlockedCode = "session-active"
		status.BlockedReason = "assigned worker has a pending or active task-safe input handoff"
		return status, nil
	}
	validReady, err := s.validApproval(ctx, q, p, parent, parent.Readiness, false)
	if err != nil {
		return status, err
	}
	if !validReady {
		if parent.Recurrence.InheritReadiness && parent.Readiness != nil {
			status.BlockedCode = "inheritance-withdrawn"
			status.BlockedReason = "template readiness approval is stale or its approver is no longer eligible"
		} else {
			status.BlockedCode = "readiness-required"
			status.BlockedReason = "repetitive parent requires current eligible readiness approval"
		}
		return status, nil
	}
	if parent.Clarity == nil || parent.Clarity.ActorID != assignee.ID ||
		parent.Clarity.SpecGeneration != parent.SpecGeneration ||
		parent.Clarity.DiscussionGeneration != parent.DiscussionGeneration ||
		parent.Clarity.ProjectEpoch != p.Epoch {
		status.BlockedCode = "clarity-required"
		status.BlockedReason = "assigned worker must review and record clarity for the current parent specification and discussion"
		return status, nil
	}
	if parent.Source != nil {
		if err := s.validateTaskSource(ctx, q, p, parent.Source); err != nil {
			status.BlockedCode = "source-invalid"
			status.BlockedReason = domain.AsFault(err).Message
			return status, nil
		}
	}
	if code, refErr := s.verifyLiveTaskReferences(ctx, q, parent, assignee.ID); refErr != nil {
		status.BlockedCode = code
		status.BlockedReason = domain.AsFault(refErr).Message
		return status, nil
	}
	if parent.Recurrence.RequirePriorTerminal {
		var nonTerminalID string
		err := q.QueryRowContext(ctx, `SELECT id FROM tasks WHERE project_id = ? AND archived = 0
AND json_extract(data, '$.parent_id') = ? AND status NOT IN ('done','wont-do','cancelled')
ORDER BY id LIMIT 1`, parent.ProjectID, parent.ID).Scan(&nonTerminalID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return status, err
		}
		if err == nil && nonTerminalID != "" {
			status.BlockedCode = "prior-child-active"
			status.BlockedReason = "prior generated child " + nonTerminalID + " is still non-terminal"
			return status, nil
		}
	}

	if len(duePeriods) == 0 {
		if parent.Recurrence.UntilAt != 0 && nowUnix >= parent.Recurrence.UntilAt && nextPeriod == nil {
			status.BlockedCode = "schedule-ended"
			status.BlockedReason = "recurrence window has ended"
			return status, nil
		}
		status.Eligible = true
		return status, nil
	}

	// Older templates may have recorded clarity before comment questions
	// were checked. Inspect only a due, otherwise eligible parent's own thread.
	if open, err := hasOpenQuestions(ctx, q, parent); err != nil {
		return status, err
	} else if open {
		status.BlockedCode = "waiting"
		status.BlockedReason = "the recurring task has unanswered questions in its discussion"
		return status, nil
	}
	status.Eligible = true
	return status, nil
}

func (s *Store) RecurrenceStatus(ctx context.Context, actor, taskID string) (domain.RecurrenceStatus, error) {
	snapshot, err := s.readSnapshot(ctx)
	if err != nil {
		return domain.RecurrenceStatus{}, err
	}
	defer snapshot.Close()
	if _, err := s.actor(ctx, snapshot, actor); err != nil {
		return domain.RecurrenceStatus{}, err
	}
	parent, err := get[domain.Task](ctx, snapshot, "tasks", taskID)
	if err != nil {
		return domain.RecurrenceStatus{}, err
	}
	project, err := get[domain.Project](ctx, snapshot, "projects", parent.ProjectID)
	if err != nil {
		return domain.RecurrenceStatus{}, err
	}
	return s.evaluateParentRecurrence(ctx, snapshot, project, parent, s.timestamp())
}

func (s *Store) TaskOccurrences(ctx context.Context, actor, taskID, cursor string, limit int) (domain.Page[domain.TaskOccurrence], error) {
	page := domain.Page[domain.TaskOccurrence]{Items: []domain.TaskOccurrence{}}
	snapshot, err := s.readSnapshot(ctx)
	if err != nil {
		return page, err
	}
	defer snapshot.Close()
	if _, err := s.actor(ctx, snapshot, actor); err != nil {
		return page, err
	}
	if _, err := get[domain.Task](ctx, snapshot, "tasks", taskID); err != nil {
		return page, err
	}
	limit, err = limitSize(limit)
	if err != nil {
		return page, err
	}
	key := "occurrences:" + taskID + ":" + strconv.Itoa(limit)
	last, err := readCursor(cursor, actor, key)
	if err != nil {
		return page, err
	}
	var rows *sql.Rows
	if last == "" {
		rows, err = snapshot.QueryContext(ctx, `SELECT data FROM task_occurrences
WHERE parent_id = ? ORDER BY due_at DESC, id DESC LIMIT ?`, taskID, limit+1)
	} else {
		dueStr, lastID, ok := strings.Cut(last, "|")
		dueVal, parseErr := strconv.ParseInt(dueStr, 10, 64)
		if !ok || parseErr != nil || lastID == "" {
			return page, domain.Fail(domain.Invalid, "invalid occurrences cursor")
		}
		rows, err = snapshot.QueryContext(ctx, `SELECT data FROM task_occurrences
WHERE parent_id = ? AND (due_at < ? OR (due_at = ? AND id < ?))
ORDER BY due_at DESC, id DESC LIMIT ?`, taskID, dueVal, dueVal, lastID, limit+1)
	}
	if err != nil {
		return page, err
	}
	page.Items, err = scanJSON[domain.TaskOccurrence](rows)
	if err != nil {
		return page, err
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		tail := page.Items[limit-1]
		page.NextCursor = makeCursor(actor, key, strconv.FormatInt(tail.DueAt, 10)+"|"+tail.ID)
	}
	return page, nil
}

func (s *Store) GenerateTaskOccurrence(ctx context.Context, actor, parentID string, req domain.TaskOccurrenceRequest) (domain.TaskOccurrence, error) {
	if err := domain.ValidateTaskOccurrenceRequest(req); err != nil {
		return domain.TaskOccurrence{}, err
	}
	return mutate(ctx, s, actor, "task.occurrence:"+parentID, req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.TaskOccurrence, error) {
		var occ domain.TaskOccurrence
		parent, err := get[domain.Task](ctx, tx, "tasks", parentID)
		if err != nil {
			return occ, err
		}
		project, err := get[domain.Project](ctx, tx, "projects", parent.ProjectID)
		if err != nil {
			return occ, err
		}
		if !parent.Repetitive || parent.Recurrence == nil {
			return occ, domain.Fail(domain.Prerequisite, "task is not a configured recurring parent")
		}
		if a.ID != parent.AssigneeID {
			return occ, domain.Fail(domain.Denied, "only the assigned worker may generate recurring occurrences while idle")
		}
		if a.Mode != "ai" {
			return occ, domain.Fail(domain.Prerequisite, "recurring occurrence generation requires the assigned worker to be in ai mode")
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM task_occurrences WHERE parent_id = ? AND period_key = ?)", parent.ID, req.PeriodKey).Scan(&exists); err != nil {
			return occ, err
		}
		if exists {
			return occ, domain.Fail(domain.Conflict, "occurrence for parent "+parent.ID+" and period "+req.PeriodKey+" already exists")
		}
		if req.ExpectedRevision != 0 {
			if err := expect(parent.Revision, req.ExpectedRevision); err != nil {
				return occ, err
			}
		}
		if req.SpecGeneration != parent.SpecGeneration || req.ScheduleRevision != parent.Recurrence.Revision || req.ProjectEpoch != project.Epoch {
			return occ, domain.Fail(domain.Conflict, "recurring parent specification, schedule revision or project epoch changed")
		}

		now := s.timestamp()
		status, err := s.evaluateParentRecurrence(ctx, tx, project, parent, now)
		if err != nil {
			return occ, err
		}
		if !status.Eligible {
			if status.BlockedCode == "file-grant-withdrawn" || status.BlockedCode == "inheritance-withdrawn" {
				return occ, domain.Fail(domain.Denied, status.BlockedReason)
			}
			return occ, domain.Fail(domain.Prerequisite, status.BlockedReason)
		}
		if status.DuePeriod == nil {
			return occ, domain.Fail(domain.Prerequisite, "no recurrence period is currently due")
		}
		if req.PeriodKey != status.DuePeriod.PeriodKey {
			return occ, domain.Fail(domain.Conflict, "period "+req.PeriodKey+" is not the current eligible due period "+status.DuePeriod.PeriodKey)
		}

		internalDelivery, err := internalSoftwareProject(ctx, tx, project.ID)
		if err != nil {
			return occ, err
		}
		occID := domain.DeterministicOccurrenceID(parent.ID, req.PeriodKey)
		childID := domain.DeterministicChildTaskID(parent.ID, req.PeriodKey)

		var childReadiness *domain.Approval
		inherited := false
		if parent.Recurrence.InheritReadiness && project.ID != domain.AdhocProjectID && parent.Readiness != nil {
			childReadiness = &domain.Approval{
				ActorID:        parent.Readiness.ActorID,
				SpecGeneration: 1,
				ProjectEpoch:   project.Epoch,
				At:             now,
				OperationID:    req.OperationID,
				Inherited:      true,
			}
			inherited = true
		}

		childClarity := &domain.Clarity{
			ActorID:              a.ID,
			SpecGeneration:       1,
			DiscussionGeneration: 0,
			ProjectEpoch:         project.Epoch,
			Rationale:            "Verified recurring parent template " + parent.ID + " specification generation " + strconv.FormatInt(parent.SpecGeneration, 10),
			AnswerIDs:            []string{},
		}

		child := domain.Task{
			Source:              parent.Source,
			Attachments:         slices.Clone(parent.Attachments),
			InputFiles:          slices.Clone(parent.InputFiles),
			PublicationPins:     slices.Clone(parent.PublicationPins),
			OccurrenceID:        occID,
			OccurrencePeriodKey: req.PeriodKey,
			ID:                  childID,
			ProjectID:           parent.ProjectID,
			Title:               domain.RecurringChildTitle(parent.Title, status.DuePeriod.Label),
			Description:         parent.Description,
			AcceptanceCriteria:  parent.AcceptanceCriteria,
			Status:              domain.Todo,
			Priority:            parent.Priority,
			Importance:          parent.Importance,
			AssigneeID:          parent.AssigneeID,
			Provider:            parent.Provider,
			Model:               parent.Model,
			WorkspaceRef:        parent.WorkspaceRef,
			ParentID:            parent.ID,
			Repetitive:          false,
			SkipVerification:    new(parent.SkipsVerification()),
			SpecGeneration:      1,
			CreatedBy:           a.ID,
			CreatedAt:           now,
			Policy: domain.ApprovalPolicy{
				RequiredActors:          slices.Clone(parent.Policy.RequiredActors),
				IndependentReadiness:    parent.Policy.IndependentReadiness,
				IndependentVerification: parent.Policy.IndependentVerification,
			},
			RetryPolicy: parent.RetryPolicy,
			Readiness:   childReadiness,
			Clarity:     childClarity,
		}
		if project.ID == domain.FoundationProjectID || child.Source != nil || internalDelivery {
			child.Policy.IndependentReadiness = true
			child.Policy.IndependentVerification = true
		}
		if err := validateContent(child, project.ID == domain.FoundationProjectID || child.Source != nil || internalDelivery); err != nil {
			return occ, err
		}
		if err := s.saveTask(ctx, tx, &child, a.ID, "create-occurrence", "Recurring occurrence "+req.PeriodKey+" from "+parent.ID); err != nil {
			return occ, err
		}

		lag := max(int64(0), now-status.DuePeriod.DueAt)
		busy := min(lag, max(int64(0), req.BusyDeferredSec))
		occ = domain.TaskOccurrence{
			ID:                 occID,
			ParentID:           parent.ID,
			PeriodKey:          req.PeriodKey,
			Label:              status.DuePeriod.Label,
			ChildTaskID:        childID,
			Status:             "generated",
			SpecGeneration:     parent.SpecGeneration,
			ScheduleRevision:   parent.Recurrence.Revision,
			ProjectEpoch:       project.Epoch,
			AssigneeID:         a.ID,
			WindowStart:        status.DuePeriod.WindowStart,
			WindowEnd:          status.DuePeriod.WindowEnd,
			DueAt:              status.DuePeriod.DueAt,
			GeneratedAt:        now,
			SchedulingLagSec:   lag,
			BusyDeferredSec:    busy,
			EligibleLatencySec: max(int64(0), lag-busy),
			InheritedReadiness: inherited,
		}
		data, err := encode(occ)
		if err != nil {
			return occ, err
		}
		inheritedInt := 0
		if inherited {
			inheritedInt = 1
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_occurrences(
id, parent_id, period_key, child_task_id, status, spec_generation, schedule_revision,
project_epoch, assignee_id, window_start, window_end, due_at, generated_at, inherited_readiness, data
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			occ.ID, occ.ParentID, occ.PeriodKey, occ.ChildTaskID, occ.Status,
			occ.SpecGeneration, occ.ScheduleRevision, occ.ProjectEpoch, occ.AssigneeID,
			occ.WindowStart, occ.WindowEnd, occ.DueAt, occ.GeneratedAt, inheritedInt, data,
		); err != nil {
			return occ, err
		}
		if err := s.event(ctx, tx, "task", parent.ID, parent.ID, parent.ProjectID); err != nil {
			return occ, err
		}
		return occ, nil
	})
}

func (s *Store) reconcileRecurringTask(ctx context.Context, tx *sql.Tx, a domain.Agent, p domain.Project, t *domain.Task, req domain.TaskChange) error {
	if !t.Repetitive || t.Recurrence == nil || !t.Recurrence.ReconcileRequired {
		return domain.Fail(domain.Prerequisite, "task has no pending post-restore recurrence reconciliation")
	}
	if req.Reconcile == nil {
		return domain.Fail(domain.Invalid, "reconcile payload is required for recurrence-reconcile")
	}
	if req.Reconcile.EffectiveFromAt <= 0 {
		return domain.Fail(domain.Invalid, "recurrence reconciliation requires a positive effective_from_at UTC timestamp")
	}
	if t.Recurrence.UntilAt != 0 && req.Reconcile.EffectiveFromAt > t.Recurrence.UntilAt {
		return domain.Fail(domain.Invalid, "effective_from_at cannot exceed until_at")
	}
	if len(req.Reconcile.SkipPeriodKeys) > 64 {
		return domain.Fail(domain.Invalid, "at most 64 skip_period_keys may be recorded per reconciliation")
	}
	now := s.timestamp()
	seen := make(map[string]bool, len(req.Reconcile.SkipPeriodKeys))
	for _, key := range req.Reconcile.SkipPeriodKeys {
		if err := domain.CheckText(key, "skip_period_key", 128, true); err != nil {
			return err
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		occID := domain.DeterministicOccurrenceID(t.ID, key)
		rec := domain.TaskOccurrence{
			ID:               occID,
			ParentID:         t.ID,
			PeriodKey:        key,
			Label:            key,
			Status:           "skipped-reconcile",
			SpecGeneration:   t.SpecGeneration,
			ScheduleRevision: t.Recurrence.Revision,
			ProjectEpoch:     p.Epoch,
			AssigneeID:       t.AssigneeID,
			DueAt:            now,
			GeneratedAt:      now,
			ReconciledReason: req.Reason,
		}
		data, err := encode(rec)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_occurrences(
id, parent_id, period_key, child_task_id, status, spec_generation, schedule_revision,
project_epoch, assignee_id, window_start, window_end, due_at, generated_at, inherited_readiness, data
) VALUES(?,?,?,'','skipped-reconcile',?,?,?,?,0,0,?,?,0,?)
ON CONFLICT(parent_id, period_key) DO NOTHING`,
			rec.ID, rec.ParentID, rec.PeriodKey, rec.SpecGeneration, rec.ScheduleRevision,
			rec.ProjectEpoch, rec.AssigneeID, now, now, data,
		); err != nil {
			return err
		}
	}
	t.Recurrence.EffectiveFromAt = max(t.Recurrence.FirstEligibleAt, req.Reconcile.EffectiveFromAt)
	t.Recurrence.ReconcileRequired = false
	t.Recurrence.ReconciledBy = a.ID
	t.Recurrence.ReconciledAt = now
	t.Recurrence.Revision++
	return nil
}
