package foundation

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
)

// Reconcile in the responsibility writer transaction. Links recorded by a
// worker are observations only. Neither text matching nor the worker's report
// can change another assignment, even when the responsibility changes hands.
func (s *Store) reconcileResponsibility(ctx context.Context, tx *sql.Tx, actor domain.Agent, project domain.Project, previous domain.Responsibility, req domain.ResponsibilityRequest) (*domain.ResponsibilityHandoff, error) {
	h := &domain.ResponsibilityHandoff{FromOwnerID: previous.OwnerID, ProjectEpoch: project.Epoch, Revision: previous.Revision + 1}
	seen := make(map[string]bool)
	if plan := req.Handoff; plan != nil {
		if plan.FromOwnerID == "" || plan.FromOwnerID == req.OwnerID || len(plan.Tasks) == 0 || len(plan.Tasks) > domain.MaxHandoffTasks {
			return nil, domain.Fail(domain.Invalid, "handoff requires a distinct previous owner and 1–32 exact tasks")
		}
		if plan.ProjectEpoch != project.Epoch || (previous.OwnerID != "" && previous.OwnerID != req.OwnerID && previous.OwnerID != plan.FromOwnerID) {
			return nil, domain.Fail(domain.Conflict, "responsibility owner or project epoch changed")
		}
		h.FromOwnerID = plan.FromOwnerID
		for _, target := range plan.Tasks {
			if !domain.ValidOperation(target.TaskID) || target.ExpectedRevision <= 0 || seen[target.TaskID] {
				return nil, domain.Fail(domain.Invalid, "each handoff task needs a unique ID and a positive expected revision")
			}
			seen[target.TaskID] = true
			task, err := get[domain.Task](ctx, tx, "tasks", target.TaskID)
			if err != nil {
				return nil, err
			}
			if task.ProjectID != project.ID {
				return nil, domain.Fail(domain.Invalid, "handoff tasks must belong to this project")
			}
			if err := expect(task.Revision, target.ExpectedRevision); err != nil {
				return nil, err
			}
			result, err := s.handoffTask(ctx, tx, actor, project, &task, plan.FromOwnerID, req.OwnerID, target.MoveAssignment, previous.ID)
			if err != nil {
				return nil, err
			}
			h.Tasks = append(h.Tasks, domain.ResponsibilityHandoffItem{TaskID: task.ID, Revision: task.Revision, Disposition: result})
		}
	}

	// Surface open links from earlier checks, including proposals older
	// than the history window. No run context or observation body moves.
	addReview := func(id string) error {
		if id == "" || seen[id] {
			return nil
		}
		seen[id] = true
		t, err := get[domain.Task](ctx, tx, "tasks", id)
		if err != nil {
			return err
		}
		if t.ProjectID != project.ID || t.ArchivedAt != 0 || t.Status.Terminal() || t.ManagementKey != "" {
			return nil
		}
		if len(h.Tasks) == domain.MaxHandoffTasks {
			h.More = true
			return nil
		}
		h.Tasks = append(h.Tasks, domain.ResponsibilityHandoffItem{TaskID: id, Revision: t.Revision, Disposition: "review"})
		return nil
	}
	// Prefer the latest live links over items from a full earlier receipt.
	if err := addReview(previous.LastTaskID); err != nil {
		return nil, err
	}
	for _, c := range previous.History {
		if err := addReview(c.TaskID); err != nil {
			return nil, err
		}
	}
	if previous.Handoff != nil {
		for _, item := range previous.Handoff.Tasks {
			if err := addReview(item.TaskID); err != nil {
				return nil, err
			}
		}
	}
	if previous.OwnerID != "" && !h.More {
		ids, err := openResponsibilityProposals(ctx, tx, previous)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			if err := addReview(id); err != nil {
				return nil, err
			}
			if h.More {
				break
			}
		}
	}
	if len(h.Tasks) == 0 {
		return nil, nil
	}
	var tasks []string
	for _, item := range h.Tasks {
		tasks = append(tasks, "@"+item.TaskID+" ("+item.Disposition+")")
	}
	body := fmt.Sprintf("Responsibility %s changed in @%s. Review the linked tasks and coordinate unfinished work. Check current assignment and readiness before acting. Existing holds and execution limits still apply. %s", previous.ID, project.ID, strings.Join(tasks, ", "))
	if h.More {
		body += " More unfinished links exist. Review the project queue."
	}
	// An owner-only service notice survives missed worker updates. Do not
	// fabricate a request or send prior findings as the previous owner.
	incidentID := domain.NewID("incident")
	_, _, err := s.emitAlertTx(ctx, tx, AlertOccurrenceInput{
		MessageID:       domain.HealthMessageID(incidentID, "active", req.OwnerID),
		SenderID:        req.OwnerID,
		RecipientID:     req.OwnerID,
		AccessScope:     "project-delegate",
		AffectedAgentID: req.OwnerID,
		Cause:           "responsibility-handoff",
		EpisodeKey:      fmt.Sprintf("responsibility:%s:rev:%d", previous.ID, h.Revision),
		TaskOrAction:    "project:" + project.ID,
		Severity:        "warning",
		ActionableState: "action-required",
		Kind:            "health",
		Origin:          "service",
		Urgent:          false,
		EventID:         fmt.Sprintf("responsibility-handoff:%s:%d:%s", previous.ID, h.Revision, req.OwnerID),
		IncidentID:      incidentID,
		ObservedAt:      s.timestamp(),
		Summary:         fmt.Sprintf("responsibility %s handoff in %s", previous.ID, project.ID),
		Body:            body,
		ProjectID:       project.ID,
	})
	return h, err
}

func openResponsibilityProposals(ctx context.Context, tx *sql.Tx, r domain.Responsibility) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT f.task_id FROM responsibility_followups f
      JOIN tasks t ON t.id=f.task_id WHERE f.responsibility_id=? AND t.project_id=?
      AND t.archived=0 AND t.status NOT IN (?,?,?) ORDER BY f.task_id LIMIT ?`,
		r.ID, r.ProjectID, domain.Done, domain.WontDo, domain.CancelledStatus, domain.MaxHandoffTasks+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Outcome ownership and execution are separate. A paused execution retains
// its original worker, private evidence, exact approval and retry budget.
func (s *Store) handoffTask(ctx context.Context, tx *sql.Tx, actor domain.Agent, p domain.Project, t *domain.Task, from, to string, move bool, responsibility string) (string, error) {
	if t.ArchivedAt != 0 || t.Status.Terminal() {
		return "", domain.Fail(domain.Conflict, "handoff task is closed")
	}
	owner := t.AssigneeID
	if t.Coordination != nil && t.Coordination.OwnerID != "" {
		owner = t.Coordination.OwnerID
	}
	if owner != from || (move && t.AssigneeID != from) {
		return "", domain.Fail(domain.Conflict, "handoff task ownership changed")
	}
	if t.ActiveRun != nil || t.Status == domain.Running {
		return "active-review", nil
	}
	if t.ManagementKey != "" || t.Repetitive || t.OccurrenceID != "" || t.ParentID != "" {
		return "scope-review", nil
	}
	policy := domain.TaskCoordination{}
	if t.Coordination != nil {
		policy = *t.Coordination
	}
	policy.OwnerID = to
	if err := configureTask(ctx, tx, actor, p, t, &policy); err != nil {
		return "", err
	}
	disposition := "outcome"
	if move {
		disposition = "execution-review"
		if cleanAssignment(*t) {
			open, err := hasOpenQuestions(ctx, tx, *t)
			if err != nil {
				return "", err
			}
			if !open {
				if _, err := s.verifyLiveTaskReferences(ctx, tx, *t, to); err != nil {
					return "", err
				}
				t.AssigneeID = to
				invalidate(t)
				disposition = "reassigned"
			}
		}
	}
	// No dependency edges changed. Preserve an existing escalation clock.
	return disposition, s.saveTask(ctx, tx, t, actor.ID, "responsibility-handoff", responsibility)
}

func cleanAssignment(t domain.Task) bool {
	return (t.Status == domain.Draft || t.Status == domain.Backlogged || t.Status == domain.Todo) &&
		t.Waiting == nil && t.LastRunID == "" && t.RecoveryRunID == "" && t.RecoveryAttempts == 0 &&
		!t.UnsafeRetry && t.RetryApproval == nil && t.Attempts == 0 && t.Failures == 0 && t.NextAttemptAt == 0 &&
		t.Result == nil && t.ResultGeneration == 0 && t.Verification == nil && t.WorkspaceRef == "" &&
		t.Provider == "" && t.Model == "" && t.Source == nil && t.ResultSource == nil && t.BuildID == "" && t.IncidentID == ""
}
