package foundation

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

// A configured wait has its own recipient and deadline in place of the
// ordinary project queue reminder. The sweep already owns the write lock
// and loaded the current project, task and active Founder in this transaction.
func (s *Store) observeTaskEscalation(ctx context.Context, tx *sql.Tx, founder string, p domain.Project, t domain.Task, now int64) (bool, error) {
	c := t.Coordination
	if c == nil || c.EscalateAfterMinutes <= 0 || c.EscalateTo == "" || t.CoordinationSince <= 0 ||
		p.Archived || t.ArchivedAt != 0 || t.ActiveRun != nil || t.Status == domain.Running || t.Status.Terminal() {
		return false, nil
	}
	to := c.EscalateTo
	if to != founder && !slices.Contains(p.Delegates, to) {
		// Revocation restores ordinary queue monitoring. Never forward
		// the configured notice to a replacement without a policy change.
		return false, nil
	}
	if t.EscalatedAt != 0 || (now-t.CoordinationSince)/60 < int64(c.EscalateAfterMinutes) {
		return true, nil
	}
	if to != founder {
		agent, err := get[domain.Agent](ctx, tx, "agents", to)
		if err != nil {
			if domain.AsFault(err).Code == domain.NotFound {
				return false, nil
			}
			return false, err
		}
		if _, active, err := healthIdentity(ctx, tx, agent); err != nil || !active {
			return false, err
		}
	}

	body := fmt.Sprintf("Foundation escalation for @%s in @%s. The task has been waiting in %s since %s. Review the task and its outstanding decisions before intervening.",
		t.ID, p.ID, t.Status, time.Unix(t.CoordinationSince, 0).UTC().Format(time.RFC3339))
	if len(t.PendingDependencies) != 0 {
		body += " Some prerequisites are still outstanding."
	}
	// Both message parties can read the body. Keep the service notice private
	// to the current recipient. Delivery and the per-wait receipt commit together.
	accessScope := "project-delegate"
	if to == founder {
		accessScope = "founder-only"
	}
	incidentID := domain.NewID("incident")
	if _, _, err := s.emitAlertTx(ctx, tx, AlertOccurrenceInput{
		MessageID:       domain.HealthMessageID(incidentID, "active", to),
		SenderID:        to,
		RecipientID:     to,
		AccessScope:     accessScope,
		AffectedAgentID: t.AssigneeID,
		Cause:           "task-escalation",
		EpisodeKey:      fmt.Sprintf("task-escalation:%s:%d", t.ID, t.CoordinationSince),
		TaskOrAction:    "task:" + t.ID,
		Severity:        "critical",
		ActionableState: "action-required",
		Kind:            "health",
		Origin:          "service",
		Urgent:          true,
		EventID:         fmt.Sprintf("task-escalation:%s:%d:%s", t.ID, t.CoordinationSince, to),
		IncidentID:      incidentID,
		ObservedAt:      now,
		Summary:         fmt.Sprintf("task escalation for %s in %s", t.ID, p.ID),
		Body:            body,
		TaskID:          t.ID,
		ProjectID:       p.ID,
	}); err != nil {
		return false, err
	}
	t.EscalatedAt = now
	return true, s.persistTask(ctx, tx, &t, "service", "task.escalate", "Configured wait exceeded its deadline")
}
