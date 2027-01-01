package foundation

import (
	"context"
	"database/sql"
	"errors"

	"github.com/thtpark/fdn/internal/domain"
)

func mayExecuteSupport(p domain.Project, t domain.Task, id string) bool {
	link := t.SupportFor
	if link.Dismissed || link.OwnerID == id || !p.SupportsCapability(id, link.Capability) {
		return false
	}
	route, _ := p.RouteFor(link.Capability)
	// A delegate may explicitly assign a helper without an automatic route.
	return !link.Automatic || route.Automatic
}

// Policy is scoped to the current project. Rank eligible, live candidates by
// occupied slot, then queued work at or above this request, then route order.
// An assignment is never a readiness grant and cannot displace an active run.
func (s *Store) selectSupporter(ctx context.Context, tx *sql.Tx, roster projectRoster, r domain.SupportRoute, t domain.Task) (string, error) {
	best := ""
	bestLoad := 0
	busy := false
	for _, id := range r.AgentIDs {
		if id == t.SupportFor.OwnerID {
			continue
		}
		w, err := roster.lookup(ctx, tx, id, s.timestamp())
		if err != nil {
			return "", err
		}
		if !w.routable {
			continue
		}
		var load int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM tasks WHERE assignee_id=? AND archived=0 AND status='todo' AND priority>=? AND id<>?`, id, t.Priority, t.ID).Scan(&load); err != nil {
			return "", err
		}
		if best == "" || busy && !w.busy || busy == w.busy && load < bestLoad {
			best, busy, bestLoad = id, w.busy, load
		}
	}
	return best, nil
}

// Revisit unstarted requests from the bounded project health sweep. Keep a
// manual choice, a hold, or any evidence of execution for delegate inspection.
func (s *Store) scheduleSupport(ctx context.Context, tx *sql.Tx, roster projectRoster, p domain.Project, t *domain.Task, initial bool) error {
	link := t.SupportFor
	if link == nil || link.Dismissed || t.ActiveRun != nil || t.Waiting != nil || t.UnsafeRetry || t.ArchivedAt != 0 ||
		t.Status != domain.Todo && t.Status != domain.Draft {
		return nil
	}
	route, configured := p.RouteFor(link.Capability)
	old, oldReason, automatic := t.AssigneeID, link.Escalation, link.Automatic
	if initial {
		link.Automatic = true
	}
	unavailable := false
	if old != "" {
		w, err := roster.lookup(ctx, tx, old, s.timestamp())
		if err != nil {
			return err
		}
		unavailable = !p.SupportsCapability(old, link.Capability) || !w.routable || link.Automatic && !route.Automatic
		if !unavailable && oldReason == "" {
			return nil
		}
	}
	canMove := link.Automatic && t.Attempts == 0 && t.LastRunID == "" && t.RecoveryRunID == "" && t.Result == nil && t.Failures == 0 &&
		len(t.InputFiles) == 0 && len(t.PublicationPins) == 0 && t.Provider == "" && t.Model == "" && len(t.PendingDependencies) == 0
	link.Escalation = ""
	switch {
	case unavailable && (!canMove || !route.Automatic):
		link.Escalation = "Assigned supporter is unavailable or outside the current capability route. Delegate intervention is required."
	case old != "" && !unavailable:
	case !configured:
		link.Escalation = "No capability route is configured. A delegate must identify a qualified supporter."
	case !route.Automatic || !canMove:
		link.Escalation = "A delegate must schedule this request."
	default:
		candidate, err := s.selectSupporter(ctx, tx, roster, route, *t)
		if err != nil {
			return err
		}
		if candidate == "" {
			link.Escalation = "No qualified supporter is currently available. Waiting for the delegate or a live worker."
		} else if candidate != old {
			if !initial {
				invalidate(t)
			}
			if old != "" {
				t.HandoffCount++
			}
			t.AssigneeID, t.WorkspaceRef, t.Status = candidate, "", domain.Todo
		}
	}
	if initial {
		if link.Escalation != "" {
			return s.notifySupport(ctx, tx, p, t.ID, link.Escalation)
		}
		return nil
	}
	if old == t.AssigneeID && oldReason == link.Escalation && automatic == link.Automatic {
		return nil
	}
	return s.saveTask(ctx, tx, t, "service", "support.schedule", "Checked the project capability route and current workload")
}

// A single notice per transition goes to the project's active delegates.
// Use the Founder only when there is no active coordinating delegate.
func (s *Store) notifySupport(ctx context.Context, tx *sql.Tx, p domain.Project, id, reason string) error {
	var recipients []string
	for _, candidate := range p.Delegates {
		a, err := get[domain.Agent](ctx, tx, "agents", candidate)
		if err != nil {
			return err
		}
		if a.Founder || a.Mode != "ai" {
			continue
		}
		if _, active, err := healthIdentity(ctx, tx, a); err != nil {
			return err
		} else if active {
			recipients = append(recipients, a.ID)
		}
	}
	if len(recipients) == 0 {
		founder, err := activeFounder(ctx, tx)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		recipients = append(recipients, founder.ID)
	}
	for _, to := range recipients {
		notice := domain.Message{ID: domain.HealthMessageID(domain.NewID("incident"), "active", to), SenderID: to, RecipientID: to, Origin: "service", Kind: "health", State: "pending", Revision: 1, CreatedAt: s.timestamp(),
			Body: "Support request @" + id + " in @" + p.ID + " needs coordination. " + reason + " Review its current priority, scope and available capabilities."}
		if _, err := insertMessage(ctx, tx, notice); err != nil {
			return err
		}
	}
	return nil
}
