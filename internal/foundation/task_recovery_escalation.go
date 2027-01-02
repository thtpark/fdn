package foundation

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
)

// Only this page is in memory. Each task has at most one current receipt,
// committed with its private notice. A fresh run, authority or owner creates
// a new episode. Worklogs and polling never clear the receipt.
type recoveryNoticeReceipt struct {
	Hold       string   `json:"hold"`
	Recipients []string `json:"recipients"`
}

type recoveryNoticeBatch struct {
	tasks     []string
	holds     []string
	assignees []string
}

type recoveryNotices map[string]*recoveryNoticeBatch

// A retained recovery may belong to a previous execution. Only a settled
// inspection for the current run can block a fresh automatic inspection.
func recoveryNeedsReview(ctx context.Context, tx *sql.Tx, t domain.Task) (bool, error) {
	if t.RecoveryBudgetExhausted() {
		return true, nil
	}
	if t.RecoveryRunID == "" {
		return false, nil
	}
	run, err := get[domain.Run](ctx, tx, "runs", t.RecoveryRunID)
	if err != nil {
		if domain.AsFault(err).Code == domain.NotFound {
			return false, nil // keep the ordinary coverage alarm
		}
		return false, err
	}
	return run.ID == t.RecoveryRunID && run.TaskID == t.ID && run.AgentID == t.AssigneeID &&
		run.SpecGeneration == t.SpecGeneration && run.Kind == domain.RecoveryRun &&
		run.SourceRunID == t.LastRunID && run.FinishedAt > 0 &&
		slices.Contains([]string{"paused", "failed", "stopped", "stale", "interrupted"}, run.State), nil
}

func (notices recoveryNotices) observe(ctx context.Context, tx *sql.Tx, roster projectRoster, founder string, p domain.Project, t domain.Task, now int64) (bool, error) {
	if t.Status != domain.Paused || !t.UnsafeRetry || t.RetryApproval != nil || t.NextAttemptAt > now ||
		len(t.PendingDependencies) != 0 || t.Waiting == nil || now-t.Waiting.Since < 300 {
		return false, nil
	}
	key := domain.HoldKey(p, t)
	if key == "" {
		return false, nil
	}
	if needed, err := recoveryNeedsReview(ctx, tx, t); err != nil || !needed {
		return false, err
	}
	worker, err := roster.lookup(ctx, tx, t.AssigneeID, now)
	if err != nil || worker.paused {
		return false, err
	}
	// Prefer the outcome owner only if independently authorized and live.
	// Ownership never grants access or authority to approve a retry.
	owner := ""
	if t.Coordination != nil {
		owner = t.Coordination.OwnerID
	}
	to := ""
	paused := false
	var lastSeen int64
	for _, id := range p.Delegates {
		if id == founder || id == t.AssigneeID {
			continue
		}
		d, err := roster.lookup(ctx, tx, id, now)
		if err != nil {
			return false, err
		}
		if !domain.EligibleApprover(d.agent, p, t, false) {
			continue
		}
		if d.live && (to == "" || id == owner) {
			to = id
			if owner == "" || id == owner {
				break
			}
		}
		paused = paused || d.paused
		lastSeen = max(lastSeen, d.lastSeen)
	}
	if to == "" {
		if paused || now-max(t.Waiting.Since, t.NextAttemptAt, lastSeen) < noReviewerGrace {
			return true, nil
		}
		to = founder
	}
	setting := "health.recovery:" + t.ID
	receipt, err := healthSetting[recoveryNoticeReceipt](ctx, tx, setting)
	if err != nil {
		return false, err
	}
	condition := domain.Hash(key + "/" + t.AssigneeID + "/" + owner)
	if receipt.Hold != condition {
		receipt = recoveryNoticeReceipt{Hold: condition}
	}
	if slices.Contains(receipt.Recipients, to) {
		return true, nil
	}
	if open, err := hasOpenQuestions(ctx, tx, t); err != nil || open {
		return true, err
	}
	receipt.Recipients = append(receipt.Recipients, to)
	batch := notices[to]
	if batch == nil {
		batch = &recoveryNoticeBatch{}
		notices[to] = batch
	}
	batch.tasks = append(batch.tasks, "@"+t.ID)
	batch.holds = append(batch.holds, condition)
	if t.AssigneeID != "" && !slices.Contains(batch.assignees, t.AssigneeID) {
		batch.assignees = append(batch.assignees, t.AssigneeID)
	}
	return true, saveHealthSetting(ctx, tx, setting, receipt)
}

func (notices recoveryNotices) send(ctx context.Context, s *Store, tx *sql.Tx, founder, project string, now int64) error {
	for to, batch := range notices {
		body := fmt.Sprintf("Automatic recovery needs review in @%s for %s. An inspection could not establish safe continuation or the approved budget is spent. Check the latest run, recovery evidence and external effects. Reuse linked work. If the budget is spent, scope only the remaining corrective work with an owner. No retry is authorized by this notice.", project, strings.Join(batch.tasks, ", "))
		holds := slices.Clone(batch.holds)
		slices.Sort(holds)
		holdDigest := domain.Hash(strings.Join(holds, ","))[:16]
		accessScope := "project-delegate"
		if to == founder {
			accessScope = "founder-only"
		}
		affectedAgent := ""
		if len(batch.assignees) == 1 {
			affectedAgent = batch.assignees[0]
		}
		incidentID := domain.NewID("incident")
		_, _, err := s.emitAlertTx(ctx, tx, AlertOccurrenceInput{
			MessageID:       domain.HealthMessageID(incidentID, "active", to),
			SenderID:        to,
			RecipientID:     to,
			AccessScope:     accessScope,
			AffectedAgentID: affectedAgent,
			Cause:           "recovery-review",
			EpisodeKey:      "recovery-hold:" + holdDigest,
			TaskOrAction:    "project:" + project,
			Severity:        "critical",
			ActionableState: "action-required",
			Kind:            "health",
			Origin:          "service",
			Urgent:          true,
			EventID:         fmt.Sprintf("recovery-review:%s:%s:%s", project, to, holdDigest),
			IncidentID:      incidentID,
			ObservedAt:      now,
			Summary:         fmt.Sprintf("recovery review needed in %s (%d task(s))", project, len(batch.tasks)),
			Body:            body,
			ProjectID:       project,
		})
		if err != nil {
			return err
		}
	}
	return nil
}
