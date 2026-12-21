package foundation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/thtpark/fdn/internal/domain"
)

// requeueVerification clears only the hold on an inspected result. The usual
// independent claim, workspace and acceptance checks still govern the review.
func requeueVerification(ctx context.Context, tx *sql.Tx, a domain.Agent, p domain.Project, t *domain.Task, req domain.TaskChange) error {
	if a.ID == t.AssigneeID || !eligibleApprover(a, p, *t, true) {
		return domain.Fail(domain.Denied, "only a current independent project verifier may requeue a review")
	}
	if !req.EffectsInspected || req.RunID == "" {
		return domain.Fail(domain.Invalid, "identify the stopped verification run and confirm inspection of its external effects")
	}
	if req.ProjectEpoch != p.Epoch || req.SpecGeneration != t.SpecGeneration || req.ResultGeneration != t.ResultGeneration {
		return domain.Fail(domain.Conflict, "project authority, specification or result changed")
	}
	if t.Status != domain.Completed || t.Repetitive || t.Waiting == nil || t.Waiting.Kind != "verification" ||
		t.ActiveRun != nil || t.UnsafeRetry || t.RetryApproval != nil || t.Verification != nil ||
		t.Result == nil || t.Result.SpecGeneration != t.SpecGeneration || t.Result.RunID == "" || t.Result.RunID != t.LastRunID {
		return domain.Fail(domain.Prerequisite, "requires an unverified completed result held only for stopped verification")
	}
	// LastRunID identifies execution, not verification. Claims insert one row
	// and reports update it in place. Use claim order even for same-second
	// reviews of the same result, including holds from before this command.
	var latest string
	err := tx.QueryRowContext(ctx, "SELECT id FROM runs WHERE task_id = ? ORDER BY rowid DESC LIMIT 1", t.ID).Scan(&latest)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && latest != req.RunID) {
		return domain.Fail(domain.Conflict, "the requested run is not the latest claim on this task")
	}
	if err != nil {
		return err
	}
	run, err := get[domain.Run](ctx, tx, "runs", latest)
	if err != nil {
		return err
	}
	if run.ID != req.RunID || run.TaskID != t.ID || run.Kind != domain.VerificationRun ||
		run.SpecGeneration != t.SpecGeneration || run.ResultGeneration != t.ResultGeneration ||
		run.ProjectEpoch != p.Epoch ||
		run.FinishedAt <= 0 || run.FinishedAt > t.Waiting.Since || run.Decision != "" ||
		!slices.Contains([]string{"paused", "failed", "interrupted", "stopped"}, run.State) {
		return domain.Fail(domain.Prerequisite, "the stopped review must match the current result, project authority and discussion")
	}
	if run.DiscussionGeneration != t.DiscussionGeneration {
		matches, err := onlyFounderDirection(ctx, tx, *t, run)
		if err != nil {
			return err
		}
		if !matches {
			return domain.Fail(domain.Prerequisite, "discussion changed outside the stopped review's Founder question and answers")
		}
	}
	t.Waiting = nil
	return nil
}

// The paused run keeps its original snapshot. Only its own immutable question
// and direct answers from the addressed Founder can explain a newer discussion.
// Each create and edit advances both an entry generation and the discussion by
// one. Count all versions so unrelated changes still prevent a fresh claim.
func onlyFounderDirection(ctx context.Context, tx *sql.Tx, t domain.Task, run domain.Run) (bool, error) {
	if run.State != "paused" || len(t.Waiting.QuestionIDs) != 1 {
		return false, nil
	}
	q, err := get[domain.Entry](ctx, tx, "entries", t.Waiting.QuestionIDs[0])
	if err != nil {
		return false, err
	}
	if !q.IsDirectionQuestion() || q.TaskID != t.ID || q.AuthorID != run.AgentID ||
		q.Review.RunID != run.ID || q.Review.SpecGeneration != run.SpecGeneration ||
		q.Review.ResultGeneration != run.ResultGeneration || q.Generation != 1 || len(q.Mentions) != 1 {
		return false, nil
	}
	var versions int64
	err = tx.QueryRowContext(ctx, `SELECT coalesce(sum(json_extract(data,'$.generation')),0)
FROM entries WHERE task_id=? AND kind='comment' AND author_id=? AND json_extract(data,'$.parent_id')=?`,
		t.ID, q.Mentions[0], q.ID).Scan(&versions)
	if err != nil {
		return false, err
	}
	return versions > 0 && t.DiscussionGeneration-run.DiscussionGeneration == 1+versions, nil
}

func (s *Store) reportVerification(ctx context.Context, tx *sql.Tx, a domain.Agent, t domain.Task, run domain.Run, req domain.ReportRequest) (domain.ReportOutcome, error) {
	var outcome domain.ReportOutcome
	if req.ResultGeneration != run.ResultGeneration {
		return outcome, domain.Fail(domain.Conflict, "verification report must identify its exact claimed result")
	}
	if w := req.Waiting; w != nil && (a.Founder || req.Outcome != "paused" || w.Kind != "direction" ||
		len(w.QuestionIDs) != 0 || len(w.RequestedIDs) != 0 || w.Since != 0) {
		return outcome, domain.Fail(domain.Invalid, "a paused delegate verification can request Founder direction only")
	}
	if req.SafeToRetry || (req.ApproveRework && (req.Outcome != "completed" || req.Decision != "rework")) {
		return outcome, domain.Fail(domain.Invalid, "verification cannot resolve assignee blockers, declare safe retries or approve unrelated work")
	}
	if req.Outcome == "completed" {
		if (req.Decision != "accept" && req.Decision != "rework") || len(req.Evidence) == 0 {
			return outcome, domain.Fail(domain.Invalid, "completed verification requires an accept/rework decision and evidence")
		}
	} else if req.Decision != "" {
		return outcome, domain.Fail(domain.Invalid, "only completed verification may decide accept or rework")
	}
	p, err := get[domain.Project](ctx, tx, "projects", t.ProjectID)
	if err != nil {
		return outcome, err
	}
	stale := t.SpecGeneration != run.SpecGeneration || t.ResultGeneration != run.ResultGeneration ||
		t.DiscussionGeneration != run.DiscussionGeneration || p.Epoch != run.ProjectEpoch ||
		t.ActiveRun.StopRequested || !eligibleApprover(a, p, t, true) || a.ID == t.AssigneeID ||
		(!a.Founder && a.Mode != "ai") || a.Revision != run.AgentRevision || t.Result == nil || t.Result.SpecGeneration != run.SpecGeneration || t.ArchivedAt != 0
	if !stale && req.Outcome == "completed" && req.Decision == "accept" {
		if err := s.requireIntegratedSource(ctx, tx, t); err != nil {
			return outcome, err
		}
	}
	if !stale && req.ApproveRework {
		if !eligibleApprover(a, p, t, false) {
			return outcome, domain.Fail(domain.Denied, "rework approval requires current readiness authority and policy")
		}
		if _, err := activeIdentitySubject(ctx, tx, t.AssigneeID); err != nil {
			var fault *domain.Fault
			if !errors.As(err, &fault) || (fault.Code != domain.Denied && fault.Code != domain.NotFound) {
				return outcome, err
			}
			stale = true
		}
	}
	afterStop := t.ActiveRun.AfterStop
	t.ActiveRun = nil
	run.State, run.Decision, run.Summary, run.Evidence, run.Checkpoint, run.FinishedAt = req.Outcome, req.Decision, req.Summary, req.Evidence, req.Checkpoint, s.timestamp()
	if stale {
		run.State = "stale"
	}
	if err := s.saveRun(ctx, tx, run); err != nil {
		return outcome, err
	}
	if stale || req.Outcome != "completed" {
		if t.Result != nil && t.Result.SpecGeneration == t.SpecGeneration && t.ResultGeneration == run.ResultGeneration {
			t.Status = domain.Completed
			t.Waiting = &domain.Waiting{Kind: "verification", Reason: "verification stopped or became uncertain; project authority must inspect external effects before accepting or requesting rework", Since: s.timestamp()}
		}
		if afterStop == domain.CancelledStatus {
			t.Status, t.Waiting = domain.CancelledStatus, nil
		}
	} else {
		// Entry publication advances discussion; reload before the final decision so
		// neither the feedback nor its generation is overwritten by the old task.
		if err := s.saveTask(ctx, tx, &t, a.ID, "verification-stopped"); err != nil {
			return outcome, err
		}
		body := fmt.Sprintf("Verification of result %d (%s), %s: %s", run.ResultGeneration, run.ID, req.Decision, req.Summary)
		if req.Decision == "rework" {
			body += " @{" + t.AssigneeID + "}"
		}
		entry := domain.Entry{ID: domain.NewID("comment"), TaskID: t.ID, Kind: "comment", Body: body,
			Review:   &domain.ReviewReference{RunID: run.ID, SpecGeneration: run.SpecGeneration, ResultGeneration: run.ResultGeneration, Decision: req.Decision},
			AuthorID: a.ID, Generation: 1, Revision: 1,
			CreatedAt: s.timestamp(), UpdatedAt: s.timestamp()}
		if err := s.saveEntry(ctx, tx, &entry, a.ID, "verification"); err != nil {
			return outcome, err
		}
		t, err = get[domain.Task](ctx, tx, "tasks", t.ID)
		if err != nil {
			return outcome, err
		}
		if req.Decision == "accept" {
			t.Status, t.Waiting = domain.Done, nil
			t.Verification = &domain.Approval{ActorID: a.ID, SpecGeneration: t.SpecGeneration, ResultGeneration: t.ResultGeneration, ProjectEpoch: p.Epoch, At: s.timestamp(), OperationID: req.OperationID}
		} else {
			invalidate(&t)
			t.Status = domain.Todo
			if req.ApproveRework {
				t.Readiness = &domain.Approval{ActorID: a.ID, SpecGeneration: t.SpecGeneration, ProjectEpoch: p.Epoch, At: s.timestamp(), OperationID: req.OperationID}
			}
		}
	}
	if !stale && req.Waiting != nil {
		// The current claim binds the delegate, project and result. A stale
		// reviewer must not notify the Founder or overwrite a newer wait.
		t, err = s.publishDirection(ctx, tx, a, t, run.ID, req.Waiting.Reason)
		if err != nil {
			return outcome, err
		}
	} else if err := s.saveTask(ctx, tx, &t, a.ID, "verification-report", req.Summary); err != nil {
		return outcome, err
	}
	if err := s.adhocRunWorklog(ctx, tx, t, run); err != nil {
		return outcome, err
	}
	return domain.ReportOutcome{Accepted: !stale, Stale: stale, Task: t, Run: run}, nil
}
