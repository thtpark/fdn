package foundation

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/thtpark/fdn/internal/domain"
)

// Only the outcome owner or project leadership may split off assistance.
// Never accept an arbitrary child ID, a substitute owner, a provider pin,
// a readiness grant, or a workspace from a support request.
func validateSupport(a domain.Agent, p domain.Project, parent *domain.Task, r *domain.SupportRequest) error {
	if r == nil {
		return domain.Fail(domain.Invalid, "support_request is required")
	}
	if err := r.Validate(); err != nil {
		return err
	}
	if parent.CompletionMode != domain.CompletionFinishIt || parent.Coordination == nil || parent.AssigneeID != parent.Coordination.OwnerID || parent.SupportFor != nil {
		return domain.Fail(domain.Invalid, "support requires an accountable finish-it task")
	}
	if parent.AssigneeID != a.ID && !authority(a, p) {
		return domain.Fail(domain.Denied, "only the owner or project leadership can request support")
	}
	if parent.ActiveRun != nil || parent.Status.Terminal() || parent.Status == domain.Completed || parent.ArchivedAt != 0 || parent.UnsafeRetry || parent.Waiting != nil || p.Archived {
		return domain.Fail(domain.Prerequisite, "support requires a current open outcome without an active run or hold")
	}
	if len(parent.SupportRequests)+len(parent.Coordination.DependsOn) >= domain.MaxTaskDependencies {
		return domain.Fail(domain.Prerequisite, "resolve or retire older requests before adding support")
	}
	for _, prior := range parent.SupportRequests {
		if prior.Status != domain.Done && strings.EqualFold(prior.Capability, r.Capability) && prior.Outcome == r.Outcome {
			return domain.Fail(domain.Conflict, "this support request is already pending")
		}
	}
	return checkInlineAttachments(r.Capability+"\n"+r.Outcome+"\n"+r.AcceptanceCriteria, nil)
}

func (s *Store) requestSupport(ctx context.Context, tx *sql.Tx, a domain.Agent, p domain.Project, parent *domain.Task, r *domain.SupportRequest) error {
	child := domain.Task{
		ID: domain.NewID("task"), ParentID: parent.ID, ProjectID: p.ID, CreatedBy: a.ID, CreatedAt: s.timestamp(),
		Status: domain.Draft, Title: r.Outcome, Description: "Requested capability: " + r.Capability + "\n" + r.Outcome,
		AcceptanceCriteria: r.AcceptanceCriteria, Priority: parent.Priority, Importance: parent.Importance,
		SpecGeneration: 1, RetryPolicy: domain.RetryPolicy{MaxRetries: 3, BackoffSeconds: 30},
		Policy:           domain.ApprovalPolicy{RequiredActors: []string{}, IndependentVerification: true, IndependentReadiness: true},
		SkipVerification: new(false),
		SupportFor:       &domain.SupportLink{TaskID: parent.ID, OwnerID: parent.AssigneeID, Capability: r.Capability},
	}
	if err := validateContent(child, true); err != nil {
		return err
	}

	if err := s.scheduleSupport(ctx, tx, projectRoster{}, p, &child, true); err != nil {
		return err
	}
	if err := s.saveTask(ctx, tx, &child, a.ID, "support.create", "Requested by "+parent.ID); err != nil {
		return err
	}
	parent.SupportRequests = append(parent.SupportRequests, supportSummary(child))
	return nil
}

func supportSummary(child domain.Task) domain.SupportSummary {
	link := child.SupportFor
	r := domain.SupportSummary{TaskID: child.ID, Capability: link.Capability, Outcome: child.Title, Status: child.Status,
		AssigneeID: child.AssigneeID, Priority: child.Priority, PriorityOverride: link.PriorityOverride, Escalation: link.Escalation}
	switch {
	case child.Status == domain.Done && child.Result != nil:
		text := child.Result.Summary
		if len(child.Result.Evidence) > 0 {
			text += "\n" + strings.Join(child.Result.Evidence, "\n")
		}
		if len(text) > 1024 {
			text = text[:1024]
			for !utf8.ValidString(text) {
				text = text[:len(text)-1]
			}
			text += "…"
		}
		r.Evidence = text
		r.Escalation = ""
	case child.Status.Terminal():
		r.Escalation = "Support ended without acceptance. The delegate must replace or dismiss this request."
	case child.UnsafeRetry || child.Waiting != nil || child.Status == domain.Paused:
		r.Escalation = "The supporter needs a decision before continuing."
	case child.ReworkCount >= 2 || child.Failures >= 2:
		r.Escalation = "Repeated attempts need delegate review."
	}
	return r
}

// Refresh the parent in the same transaction as each meaningful support
// transition. This also invalidates deferrals and wakes a waiting controller.
func (s *Store) syncSupportParent(ctx context.Context, tx *sql.Tx, child domain.Task, actor string) error {
	parent, err := get[domain.Task](ctx, tx, "tasks", child.SupportFor.TaskID)
	if err != nil {
		return err
	}
	for i, prior := range parent.SupportRequests {
		if prior.TaskID != child.ID {
			continue
		}
		next := supportSummary(child)
		if prior == next {
			return nil
		}
		parent.SupportRequests[i] = next
		if err := s.refreshCoordination(ctx, tx, &parent, parent.Status, false); err != nil {
			return err
		}
		if next.Escalation != "" && next.Escalation != prior.Escalation {
			p, err := get[domain.Project](ctx, tx, "projects", parent.ProjectID)
			if err != nil {
				return err
			}
			if err := s.notifySupportEscalation(ctx, tx, p, parent, child, next.Escalation); err != nil {
				return err
			}
		} else if next.Escalation == "" {
			if err := s.expireSupportEscalation(ctx, tx, child.ID); err != nil {
				return err
			}
		}
		return s.persistTask(ctx, tx, &parent, actor, "support.progress", "Assistance "+child.ID+" changed")
	}
	return domain.Fail(domain.Conflict, "support link is no longer current")
}

// Propagate through the bounded direct links only. Writing the derived rank
// leaves the assignment, approval, active execution and retry fences intact.
func (s *Store) inheritPriority(ctx context.Context, tx *sql.Tx, parent *domain.Task, actor string) error {
	for i, r := range parent.SupportRequests {
		if r.PriorityOverride || r.Status.Terminal() || r.Priority == parent.Priority {
			continue
		}
		child, err := get[domain.Task](ctx, tx, "tasks", r.TaskID)
		if err != nil {
			return err
		}
		if child.SupportFor == nil || child.SupportFor.TaskID != parent.ID || child.SupportFor.PriorityOverride {
			return domain.Fail(domain.Conflict, "support relationship changed")
		}
		child.Priority = parent.Priority
		if err := s.persistTask(ctx, tx, &child, actor, "support.priority", "Inherited priority from "+parent.ID); err != nil {
			return err
		}
		parent.SupportRequests[i] = supportSummary(child)
	}
	return nil
}

func (s *Store) dismissSupport(ctx context.Context, tx *sql.Tx, a domain.Agent, p domain.Project, parent *domain.Task, id, reason string) error {
	if err := requireAuthority(a, p); err != nil {
		return err
	}
	if parent.ActiveRun != nil || parent.Status.Terminal() || parent.Status == domain.Completed || parent.UnsafeRetry || parent.Waiting != nil {
		return domain.Fail(domain.Prerequisite, "resolve parent execution or holds before dismissing assistance")
	}
	for i, r := range parent.SupportRequests {
		if r.TaskID != id {
			continue
		}
		child, err := get[domain.Task](ctx, tx, "tasks", id)
		if err != nil {
			return err
		}
		if child.SupportFor == nil || child.SupportFor.TaskID != parent.ID || child.ActiveRun != nil || child.UnsafeRetry || child.Status == domain.Completed {
			return domain.Fail(domain.Prerequisite, "resolve active work, recovery and pending verification first")
		}
		if !child.Status.Terminal() {
			child.Status = domain.CancelledStatus
		}
		child.SupportFor.Dismissed = true
		if err := s.saveTask(ctx, tx, &child, a.ID, "support.dismiss", reason); err != nil {
			return err
		}
		if err := s.expireSupportEscalation(ctx, tx, child.ID); err != nil {
			return err
		}
		parent.SupportRequests = slices.Delete(parent.SupportRequests, i, i+1)
		parent.Clarity = nil
		return nil
	}
	return domain.Fail(domain.Invalid, "choose an attached support task")
}
