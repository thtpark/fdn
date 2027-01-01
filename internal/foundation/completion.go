package foundation

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
)

// A completion instruction is local to one outcome. Reassignment, policy
// changes and readiness remain separate from capability scheduling.
func (s *Store) setCompletion(ctx context.Context, tx *sql.Tx, a domain.Agent, p domain.Project, t *domain.Task, mode, owner string) error {
	if err := requireAuthority(a, p); err != nil {
		return err
	}
	if t.Repetitive || p.ID == domain.AdhocProjectID || t.ManagementKey != "" || t.SupportFor != nil {
		return domain.Fail(domain.Invalid, "completion modes apply to individual project outcomes")
	}
	if t.BuildID != "" {
		return domain.Fail(domain.Prerequisite, "do not change completion mode on an existing build assignment")
	}
	if t.ActiveRun != nil || t.Status.Terminal() || t.Status == domain.Completed || t.Waiting != nil || t.UnsafeRetry || t.RecoveryRunID != "" || t.Failures > 0 || hasPendingSupport(*t) {
		return domain.Fail(domain.Prerequisite, "resolve active work, assistance, review and recovery holds before changing completion mode")
	}
	switch mode {
	case domain.CompletionCollaborative:
		mode = ""
	case domain.CompletionFinishIt, domain.CompletionReviewOnly:
	default:
		return domain.Fail(domain.Invalid, "use collaborative, finish-it or review-only")
	}
	if t.Revision != 0 && mode == t.CompletionMode {
		return domain.Fail(domain.Invalid, "completion mode is unchanged")
	}
	if mode != domain.CompletionFinishIt && owner != "" {
		return domain.Fail(domain.Invalid, "only finish-it designates an owner")
	}
	if mode == domain.CompletionFinishIt {
		if owner == "" {
			owner = t.AssigneeID
		}
		if owner == "" {
			return domain.Fail(domain.Invalid, "finish-it requires an accountable assignee")
		}
		if _, err := activeIdentitySubject(ctx, tx, owner); err != nil {
			return err
		}
		if t.Revision != 0 && t.AssigneeID != owner {
			if _, err := s.verifyLiveTaskReferences(ctx, tx, *t, owner); err != nil {
				return err
			}
			if t.AssigneeID != "" {
				t.HandoffCount++
			}
			t.WorkspaceRef = ""
		}
		if t.Coordination == nil {
			t.Coordination = &domain.TaskCoordination{}
		}
		t.AssigneeID = owner
		t.Coordination.OwnerID = owner
	}
	t.CompletionMode = mode
	if t.Revision != 0 {
		invalidate(t)
	}
	return nil
}

func hasPendingSupport(t domain.Task) bool {
	for _, r := range t.SupportRequests {
		if r.Status != domain.Done {
			return true
		}
	}
	return false
}

// A route can restrict assignment, but never gives the helper approval rights.
// A manual assignment is an explicit delegate decision and disables automatic
// reassignment. Only the routing policy can nominate a helper automatically.
func guardSupportChange(p domain.Project, t *domain.Task, a domain.Agent, req domain.TaskChange) error {
	if t.CompletionMode == domain.CompletionFinishIt {
		reassign := req.Kind == "assign" && req.AgentID != t.AssigneeID
		changeOwner := req.Kind == "coordinate" && (req.Coordination == nil || req.Coordination.OwnerID != t.AssigneeID)
		if reassign || changeOwner {
			return domain.Fail(domain.Denied, "finish-it retains its owner until completion or an explicit mode change")
		}
		if hasPendingSupport(*t) && (req.Kind == "status" && req.Status.Terminal() || req.Kind == "stop" && req.Status == domain.CancelledStatus) {
			return domain.Fail(domain.Prerequisite, "resolve or dismiss outstanding assistance before closing the outcome")
		}
	}
	link := t.SupportFor
	if link == nil {
		return nil
	}
	if (link.Dismissed || t.Status.Terminal()) && req.Kind != "archive" {
		return domain.Fail(domain.Prerequisite, "closed support is historical; request new assistance")
	}
	switch req.Kind {
	case "assign":
		if req.AgentID != "" && (link.OwnerID == req.AgentID || !p.SupportsCapability(req.AgentID, link.Capability)) {
			return domain.Fail(domain.Denied, "choose a capable supporter other than the owner from the current route")
		}
		if t.ActiveRun != nil || t.UnsafeRetry || t.Waiting != nil || t.Status == domain.Completed {
			return domain.Fail(domain.Prerequisite, "resolve active work and holds before reassigning assistance")
		}
		link.Automatic = false
		link.Escalation = ""
	case "edit":
		if req.Priority != nil {
			link.PriorityOverride = true
		}
		if req.Title != nil || req.Description != nil || req.AcceptanceCriteria != nil {
			return domain.Fail(domain.Invalid, "the requested outcome and acceptance criteria are fixed; replace the request to change its scope")
		}
	case "revert", "policy", "verification-policy":
		return domain.Fail(domain.Denied, "retain the requested outcome and independent verification")
	case "status":
		if req.Status != domain.Paused && !authority(a, p) {
			return domain.Fail(domain.Denied, "the delegate schedules support")
		}
		if req.Status == domain.Backlogged || req.Status == domain.Draft {
			link.Automatic = false
		}
	}
	return nil
}

func validateSupportRoutes(ctx context.Context, tx *sql.Tx, p domain.Project, routes []domain.SupportRoute) error {
	if p.Archived || p.ID == domain.AdhocProjectID || len(routes) > 64 {
		return domain.Fail(domain.Invalid, "configure at most 64 routes on an active project")
	}
	seen := map[string]bool{}
	for i, r := range routes {
		if err := domain.ValidateCapability(r.Capability); err != nil {
			return err
		}
		for _, existing := range routes[:i] {
			if strings.EqualFold(existing.Capability, r.Capability) {
				return domain.Fail(domain.Invalid, "capability routes must be unique")
			}
		}
		if len(r.AgentIDs) == 0 || len(r.AgentIDs) > 32 {
			return domain.Fail(domain.Invalid, "each capability requires one to 32 qualified agents")
		}
		for j, id := range r.AgentIDs {
			if slices.Contains(r.AgentIDs[:j], id) {
				return domain.Fail(domain.Invalid, "duplicate capability agent")
			}
			if seen[id] {
				continue
			}
			if _, err := activeIdentitySubject(ctx, tx, id); err != nil {
				return err
			}
			seen[id] = true
		}
	}
	return nil
}
