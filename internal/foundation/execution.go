package foundation

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
)

func (s *Store) retryReady(ctx context.Context, tx *sql.Tx, p domain.Project, t domain.Task) error {
	if err := s.retryBudget(t); err != nil {
		return err
	}
	if t.UnsafeRetry {
		valid, err := s.validApproval(ctx, tx, p, t, t.RetryApproval, false)
		if err != nil {
			return err
		}
		if !valid || t.RetryApproval.RunID != t.LastRunID || t.RetryApproval.Attempt != t.Attempts+1 {
			return domain.Fail(domain.Prerequisite, "unknown side effects require exact unsafe-retry approval")
		}
	}
	return nil
}

func (s *Store) retryBudget(t domain.Task) error {
	if t.Failures >= t.RetryPolicy.MaxRetries+1 {
		return domain.Fail(domain.Prerequisite, "approved retry budget is exhausted; revise and reapprove the specification")
	}
	if t.NextAttemptAt > s.timestamp() {
		return domain.Fail(domain.Prerequisite, "retry backoff has not elapsed")
	}
	return nil
}

func (s *Store) Claim(ctx context.Context, actor, id string, req domain.ClaimRequest) (domain.Run, error) {
	return mutate(ctx, s, actor, "task.claim:"+id, req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.Run, error) {
		if held, err := drainingServer(ctx, tx, s.timestamp()); err != nil {
			return domain.Run{}, err
		} else if held {
			return domain.Run{}, domain.Fail(domain.Prerequisite, "Foundation is waiting for active work before the approved server update")
		}
		if !a.Founder && a.Mode != "ai" {
			return domain.Run{}, domain.Fail(domain.Prerequisite, "Founder paused this agent; a new claim requires Founder-authorized resumption")
		}
		t, err := get[domain.Task](ctx, tx, "tasks", id)
		if err != nil {
			return domain.Run{}, err
		}
		if err := expect(t.Revision, req.ExpectedRevision); err != nil {
			return domain.Run{}, err
		}
		p, err := get[domain.Project](ctx, tx, "projects", t.ProjectID)
		if err != nil {
			return domain.Run{}, err
		}
		if t.ManagementKey != "" && (req.Kind == "" || req.Kind == domain.ExecutionRun) {
			if err := s.checkManagementClaim(ctx, tx, a, p, t); err != nil {
				return domain.Run{}, err
			}
		}
		kind := req.Kind
		if kind == "" {
			kind = domain.ExecutionRun
		}
		if kind != domain.ExecutionRun && kind != domain.VerificationRun && kind != domain.RecoveryRun {
			return domain.Run{}, domain.Fail(domain.Invalid, "claim kind must be execution, verification or recovery")
		}
		if kind == domain.VerificationRun && req.CompletionMode != "" {
			return domain.Run{}, domain.Fail(domain.Invalid, "independent verification cannot supply an execution mode")
		}
		if kind != domain.VerificationRun && req.CompletionMode != t.CompletionMode {
			return domain.Run{}, domain.Fail(domain.Conflict, "completion mode changed or worker requires an upgrade")
		}
		if kind == domain.RecoveryRun && t.CompletionMode == domain.CompletionReviewOnly {
			return domain.Run{}, domain.Fail(domain.Denied, "review-only does not permit tool-based recovery")
		}
		if kind == domain.ExecutionRun && t.SupportFor != nil && !mayExecuteSupport(p, t, a.ID) {
			return domain.Run{}, domain.Fail(domain.Denied, "current project route does not permit this supporter")
		}
		if kind != domain.RecoveryRun && req.SourceRunID != "" {
			return domain.Run{}, domain.Fail(domain.Invalid, "source_run_id is only valid for a recovery claim")
		}
		if !domain.ValidHash(req.TokenHash) || !domain.ValidProvider(req.Provider) {
			return domain.Run{}, domain.Fail(domain.Invalid, "claim requires an ownership-token hash and supported provider")
		}
		if err := domain.CheckText(req.Model, "claim model", 256, false); err != nil {
			return domain.Run{}, err
		}
		if kind == domain.RecoveryRun {
			if err := s.recoveryReady(ctx, tx, a, p, t, req); err != nil {
				return domain.Run{}, err
			}
		} else if kind == domain.VerificationRun {
			if !eligibleApprover(a, p, t, true) || a.ID == t.AssigneeID {
				return domain.Run{}, domain.Fail(domain.Denied, "verification runs require independent current project authority satisfying task policy")
			}
			if t.SpecGeneration != req.SpecGeneration || t.ResultGeneration != req.ResultGeneration || p.Epoch != req.ProjectEpoch {
				return domain.Run{}, domain.Fail(domain.Conflict, "verification specification, result or project authority changed")
			}
			if t.ArchivedAt != 0 || t.Repetitive || t.ActiveRun != nil || t.Waiting != nil || t.Status != domain.Completed || t.Result == nil || t.Result.SpecGeneration != t.SpecGeneration {
				return domain.Run{}, domain.Fail(domain.Prerequisite, "verification requires an unblocked current completed result and no active run")
			}
		} else {
			if req.ResultGeneration != 0 || req.ProjectEpoch != 0 {
				return domain.Run{}, domain.Fail(domain.Invalid, "result and project epoch fields are only valid for verification claims")
			}
			if t.AssigneeID != a.ID {
				return domain.Run{}, domain.Fail(domain.Denied, "only the assigned agent can claim execution")
			}
			if t.SpecGeneration != req.SpecGeneration {
				return domain.Run{}, domain.Fail(domain.Conflict, "specification changed")
			}
			if t.ArchivedAt != 0 || p.Archived || t.Repetitive || t.ActiveRun != nil || (t.Status != domain.Todo && t.Status != domain.Paused) {
				return domain.Run{}, domain.Fail(domain.Prerequisite, "task is not an executable stopped candidate")
			}
			if err := requireDependencies(ctx, tx, t); err != nil {
				return domain.Run{}, err
			}
			valid, err := s.validApproval(ctx, tx, p, t, t.Readiness, false)
			if err != nil {
				return domain.Run{}, err
			}
			if t.WorkspaceRef == "" && t.CompletionMode != domain.CompletionReviewOnly || t.Waiting != nil || !valid {
				return domain.Run{}, domain.Fail(domain.Prerequisite, "current readiness approval, workspace, and resolved blockers are required")
			}
			if t.Clarity == nil || t.Clarity.ActorID != a.ID || t.Clarity.SpecGeneration != t.SpecGeneration || t.Clarity.DiscussionGeneration != t.DiscussionGeneration || t.Clarity.ProjectEpoch != p.Epoch {
				return domain.Run{}, domain.Fail(domain.Prerequisite, "assigned worker must review the latest specification and discussion")
			}
			if (t.Provider != "" && t.Provider != req.Provider) || (t.Model != "" && req.Model != "" && t.Model != req.Model) {
				return domain.Run{}, domain.Fail(domain.Prerequisite, "provider/model preference does not match the approved task; an empty model delegates selection to the provider")
			}
			if _, err := s.verifyLiveTaskReferences(ctx, tx, t, a.ID); err != nil {
				return domain.Run{}, err
			}
			if err := s.retryReady(ctx, tx, p, t); err != nil {
				return domain.Run{}, err
			}
		}
		var active int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sessions
WHERE target_id=? AND state IN ('consented','active') AND `+sessionLiveSQL+`
AND (json_extract(data,'$.purpose')='sharing-input'
OR (json_extract(data,'$.purpose')='sharing' AND COALESCE(json_extract(data,'$.input_requested_by'),'')<>''))`,
			a.ID, s.timestamp()).Scan(&active); err != nil {
			return domain.Run{}, err
		}
		if active != 0 {
			return domain.Run{}, domain.Fail(domain.Prerequisite, "a Founder-requested task-safe input handoff is pending or active")
		}
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM tasks WHERE json_extract(data, '$.active_run.agent_id') = ?", a.ID).Scan(&active); err != nil {
			return domain.Run{}, err
		}
		if active != 0 {
			return domain.Run{}, domain.Fail(domain.Conflict, "this agent already owns an active task")
		}
		if err := s.validateTaskSource(ctx, tx, p, t.Source); err != nil {
			return domain.Run{}, err
		}
		run := domain.Run{ID: domain.NewID("run"), Kind: kind, TaskID: t.ID, AgentID: a.ID, SpecGeneration: t.SpecGeneration,
			DiscussionGeneration: t.DiscussionGeneration, ProjectEpoch: p.Epoch, AgentRevision: a.Revision,
			Attempt: t.Attempts + 1, Provider: req.Provider, Model: req.Model, State: "running", Evidence: []string{}, StartedAt: s.timestamp()}
		if kind == domain.VerificationRun {
			run.Attempt, run.ResultGeneration = 1, t.ResultGeneration
		} else if kind == domain.RecoveryRun {
			run.SourceRunID, run.Attempt = req.SourceRunID, t.RecoveryAttempts+1
		}
		data, err := encode(run)
		if err != nil {
			return run, err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO runs(id, data, task_id, agent_id, token_hash) VALUES(?, ?, ?, ?, ?)", run.ID, data, t.ID, a.ID, req.TokenHash); err != nil {
			return run, err
		}
		t.ActiveRun = &domain.ActiveRun{ID: run.ID, Kind: kind, AgentID: a.ID, SpecGeneration: t.SpecGeneration, Attempt: run.Attempt}
		if kind == domain.ExecutionRun {
			t.LastRunID, t.Attempts, t.Status = run.ID, run.Attempt, domain.Running
			t.RetryApproval = nil
		} else if kind == domain.RecoveryRun {
			t.RecoveryRunID, t.RecoveryAttempts = run.ID, run.Attempt
		}
		if err := s.saveTask(ctx, tx, &t, a.ID, "claim"); err != nil {
			return run, err
		}
		return run, s.adhocRunWorklog(ctx, tx, t, run)
	})
}

func (s *Store) saveRun(ctx context.Context, tx *sql.Tx, run domain.Run) error {
	data, err := encode(run)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE runs SET data = ? WHERE id = ?", data, run.ID)
	return err
}

func (s *Store) Report(ctx context.Context, actor, taskID string, req domain.ReportRequest) (domain.ReportOutcome, error) {
	return mutate(ctx, s, actor, "task.report:"+taskID, req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.ReportOutcome, error) {
		var outcome domain.ReportOutcome
		if !slices.Contains([]string{"completed", "support", "paused", "failed", "stopped", "interrupted", "reconciled", domain.RecoveryNotStarted}, req.Outcome) {
			return outcome, domain.Fail(domain.Invalid, "unsupported report outcome")
		}
		if err := domain.CheckText(req.Summary, "report summary", 32768, true); err != nil {
			return outcome, err
		}
		if len(req.Evidence) > 64 {
			return outcome, domain.Fail(domain.Invalid, "too many evidence references")
		}
		for _, evidence := range req.Evidence {
			if err := domain.CheckText(evidence, "evidence reference", 8192, true); err != nil {
				return outcome, err
			}
		}
		if err := domain.CheckText(req.Checkpoint, "opaque checkpoint", 256, false); err != nil {
			return outcome, err
		}
		t, err := get[domain.Task](ctx, tx, "tasks", taskID)
		if err != nil {
			return outcome, err
		}
		run, err := get[domain.Run](ctx, tx, "runs", req.RunID)
		if err != nil {
			return outcome, err
		}
		var tokenHash string
		if err := tx.QueryRowContext(ctx, "SELECT token_hash FROM runs WHERE id = ?", run.ID).Scan(&tokenHash); err != nil {
			return outcome, err
		}
		if run.AgentID != a.ID || run.TaskID != t.ID || len(req.Token) != 43 ||
			subtle.ConstantTimeCompare([]byte(tokenHash), []byte(domain.Hash(req.Token))) != 1 {
			return outcome, domain.Fail(domain.Denied, "report ownership does not match")
		}
		if t.ActiveRun == nil || t.ActiveRun.ID != run.ID || run.State != "running" || req.SpecGeneration != run.SpecGeneration {
			return outcome, domain.Fail(domain.Conflict, "run is no longer the active ownership generation")
		}
		if (req.Outcome == "support") != (req.SupportRequest != nil) || req.SupportRequest != nil && (run.Kind != domain.ExecutionRun || req.Waiting != nil || req.SafeToRetry || t.CompletionMode != domain.CompletionFinishIt) {
			return outcome, domain.Fail(domain.Invalid, "only a finish-it execution may yield a structured support request")
		}
		if (req.Outcome == "reconciled" || req.Outcome == domain.RecoveryNotStarted) && run.Kind != domain.RecoveryRun {
			return outcome, domain.Fail(domain.Invalid, "only a recovery run can report reconciliation")
		}
		if run.Kind == domain.VerificationRun {
			return s.reportVerification(ctx, tx, a, t, run, req)
		}
		if run.Kind == domain.RecoveryRun {
			return s.reportRecovery(ctx, tx, a, t, run, req)
		}
		if req.ResultGeneration != 0 || req.Decision != "" || req.ApproveRework {
			return outcome, domain.Fail(domain.Invalid, "verification fields are not valid for an execution report")
		}
		if req.Waiting != nil {
			if err := s.validateWaiting(ctx, tx, t, a.ID, req.Waiting); err != nil {
				return outcome, err
			}
			req.Outcome = "paused"
		}
		project, err := get[domain.Project](ctx, tx, "projects", t.ProjectID)
		if err != nil {
			return outcome, err
		}
		approved, err := s.validApproval(ctx, tx, project, t, t.Readiness, false)
		if err != nil {
			return outcome, err
		}
		stale := t.SpecGeneration != run.SpecGeneration || t.AssigneeID != a.ID || t.ActiveRun.StopRequested || !approved || project.Archived
		// A result can arrive after the worker lost the control channel. A
		// reapproval or a pause/resume during that gap cannot authorize the
		// older execution retroactively. Keep its evidence for reconciliation.
		// Certificate rotation and repeated AI requests do not count as pauses.
		if req.Outcome == "support" && t.DiscussionGeneration != run.DiscussionGeneration {
			// Do not spawn a helper against a superseded snapshot. Settle this
			// report with the same retained-evidence fence as other stale work.
			stale = true
		}
		if req.Outcome == "completed" || req.Outcome == "support" {
			stale = stale || run.ProjectEpoch != project.Epoch || (!a.Founder && a.Mode != "ai")
			if !stale && run.AgentRevision > 0 && a.Revision > run.AgentRevision {
				var pauseRevision int64
				if err := tx.QueryRowContext(ctx, "SELECT value FROM settings WHERE key=?", "pause-revision:"+a.ID).Scan(&pauseRevision); err != nil && !errors.Is(err, sql.ErrNoRows) {
					return outcome, err
				}
				stale = pauseRevision > run.AgentRevision
			}
		}
		if !stale && req.Outcome == "completed" && t.BuildID != "" {
			if err := s.validateSubmittedBuild(ctx, tx, t, run, a); err != nil {
				return outcome, err
			}
			build, err := get[domain.SoftwareBuild](ctx, tx, "software_builds", t.BuildID)
			if err != nil {
				return outcome, err
			}
			if build.RunID != run.ID {
				req.Evidence = append(req.Evidence, "Reused immutable @"+build.ID+" submitted by @"+build.BuilderID+
					" under original @"+build.RunID+"; artifact @"+build.ArtifactID+" unchanged")
			}
		}
		run.State, run.Summary, run.Evidence, run.Checkpoint, run.FinishedAt = req.Outcome, req.Summary, req.Evidence, req.Checkpoint, s.timestamp()
		afterStop := t.ActiveRun.AfterStop
		t.ActiveRun, t.Clarity = nil, nil
		if stale {
			run.State = "stale"
			t.Status, t.UnsafeRetry = domain.Paused, true
			t.Waiting = &domain.Waiting{Kind: "retry", Reason: "stopped/stale run evidence retained; review side effects before another attempt", Since: s.timestamp()}
			if afterStop == domain.CancelledStatus {
				t.Status, t.Waiting = domain.CancelledStatus, nil
			}
			if err := s.applyRunFeedback(ctx, tx, project, &t, run, req.OperationID, false); err != nil {
				return outcome, err
			}
		} else {
			switch req.Outcome {
			case "support":
				t.Status, t.UnsafeRetry = domain.Todo, false
				if err := s.applyRunFeedback(ctx, tx, project, &t, run, req.OperationID, false); err != nil {
					return outcome, err
				}
				if err := validateSupport(a, project, &t, req.SupportRequest); err != nil {
					// A deterministic rejection must not strand a signed outbox entry.
					// The request validates before any helper or notice is written.
					switch domain.AsFault(err).Code {
					case domain.Invalid, domain.Prerequisite, domain.Conflict:
						run.State = "paused"
						t.Failures++
						t.UnsafeRetry = true
						t.Readiness = nil
						t.Status = domain.Paused
						t.Waiting = &domain.Waiting{Kind: "retry", Reason: "Support needs delegate review: " + err.Error(), Since: s.timestamp()}
						if err := s.notifySupport(ctx, tx, project, t.ID, "Review the retained support request before retrying."); err != nil {
							return outcome, err
						}
					default:
						return outcome, err
					}
				} else if err := s.requestSupport(ctx, tx, a, project, &t, req.SupportRequest); err != nil {
					return outcome, err
				}
			case "completed":
				if t.CompletionMode == domain.CompletionReviewOnly && len(req.Evidence) == 0 {
					return outcome, domain.Fail(domain.Invalid, "review-only requires evidence")
				}
				if err := s.captureResultSource(ctx, tx, &t); err != nil {
					return outcome, err
				}
				t.Status, t.Waiting, t.UnsafeRetry = domain.Completed, nil, false
				t.ResultGeneration++
				t.Result = &domain.Result{RunID: run.ID, SpecGeneration: run.SpecGeneration, Summary: req.Summary, Evidence: req.Evidence}
				if err := s.applyRunFeedback(ctx, tx, project, &t, run, req.OperationID, true); err != nil {
					return outcome, err
				}
				// Feedback can reopen execution. An unresolved discussion also
				// retains the result for review, without losing the run receipt.
				if t.Status == domain.Completed && t.SkipsVerification() && t.ArchivedAt == 0 && run.ProjectEpoch == project.Epoch {
					if open, err := hasOpenQuestions(ctx, tx, t); err != nil {
						return outcome, err
					} else if !open {
						t.Status = domain.Done
					}
				}
			case "paused", "stopped":
				t.Status = domain.Paused
				t.Waiting = req.Waiting
				if t.Waiting == nil {
					t.Waiting = &domain.Waiting{Kind: "retry", Reason: req.Summary, Since: s.timestamp()}
					t.UnsafeRetry = !req.SafeToRetry
				} else {
					t.Waiting.Since = s.timestamp()
				}
				if err := s.applyRunFeedback(ctx, tx, project, &t, run, req.OperationID, false); err != nil {
					return outcome, err
				}
			case "failed", "interrupted":
				t.Failures++
				t.Status, t.UnsafeRetry = domain.Paused, !req.SafeToRetry || req.Outcome == "interrupted"
				t.Waiting = &domain.Waiting{Kind: "retry", Reason: req.Summary, Since: s.timestamp()}
				delay := t.RetryPolicy.BackoffSeconds << max(0, t.Failures-1)
				t.NextAttemptAt = s.timestamp() + min(delay, 86400)
				if err := s.applyRunFeedback(ctx, tx, project, &t, run, req.OperationID, false); err != nil {
					return outcome, err
				}
			}
		}
		if err := s.saveRun(ctx, tx, run); err != nil {
			return outcome, err
		}
		if err := s.saveTask(ctx, tx, &t, a.ID, "report"); err != nil {
			return outcome, err
		}
		if err := s.adhocRunWorklog(ctx, tx, t, run); err != nil {
			return outcome, err
		}
		return domain.ReportOutcome{Accepted: !stale, Stale: stale, Task: t, Run: run}, nil
	})
}

func (s *Store) applyRunFeedback(ctx context.Context, tx *sql.Tx, project domain.Project, t *domain.Task, run domain.Run, opID string, completed bool) error {
	if t.DiscussionGeneration == run.DiscussionGeneration {
		return nil
	}
	rows, err := tx.QueryContext(ctx, "SELECT data FROM entries WHERE task_id = ? AND kind = 'comment' AND author_id <> ? ORDER BY id", t.ID, run.AgentID)
	if err != nil {
		return err
	}
	entries, err := scanJSON[domain.Entry](rows)
	if err != nil {
		return err
	}
	matched := make([]domain.Entry, 0)
	for _, entry := range entries {
		if entry.Review != nil && entry.Review.Decision == "feedback" && entry.Review.RunID == run.ID && entry.Review.ResultGeneration == 0 {
			matched = append(matched, entry)
		}
	}
	if len(matched) == 0 {
		return nil
	}
	clearPending := func() error {
		for _, entry := range matched {
			entry.Review = nil
			data, err := encode(entry)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE entries SET data = ? WHERE id = ?", data, entry.ID); err != nil {
				return err
			}
		}
		return nil
	}
	if !completed || t.Result == nil || t.ArchivedAt != 0 || project.Archived || t.Repetitive || t.AssigneeID == "" {
		return clearPending()
	}
	// Keep the result and clear transient feedback instead of failing the
	// worker's final report or reopening execution during an open discussion.
	if open, err := hasOpenQuestions(ctx, tx, *t); err != nil {
		return err
	} else if open {
		return clearPending()
	}
	if _, err := activeIdentitySubject(ctx, tx, t.AssigneeID); err != nil {
		var fault *domain.Fault
		if errors.As(err, &fault) && (fault.Code == domain.Denied || fault.Code == domain.NotFound) {
			return clearPending()
		}
		return err
	}
	refreshed := false
	for _, entry := range matched {
		author, err := activeIdentitySubject(ctx, tx, entry.AuthorID)
		if err != nil {
			continue
		}
		if eligibleApprover(author, project, *t, false) &&
			strings.TrimSpace(t.Description) != "" && strings.TrimSpace(t.AcceptanceCriteria) != "" {
			if _, err := s.verifyLiveTaskReferences(ctx, tx, *t, author.ID, t.AssigneeID); err == nil {
				t.Readiness = &domain.Approval{ActorID: author.ID, SpecGeneration: t.SpecGeneration, ProjectEpoch: project.Epoch, At: s.timestamp(), OperationID: opID}
				t.Attempts, t.Failures, t.NextAttemptAt = 0, 0, 0
				refreshed = true
			}
		}
	}
	if !refreshed {
		valid, err := s.validApproval(ctx, tx, project, *t, t.Readiness, false)
		if err != nil {
			return err
		}
		if !valid {
			return clearPending()
		}
	}
	for _, entry := range matched {
		entry.Review = &domain.ReviewReference{RunID: run.ID, SpecGeneration: t.Result.SpecGeneration, ResultGeneration: t.ResultGeneration, Decision: "feedback"}
		data, err := encode(entry)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE entries SET data = ? WHERE id = ?", data, entry.ID); err != nil {
			return err
		}
	}
	t.Status = domain.Todo
	return nil
}

func (s *Store) Ownership(ctx context.Context, actor string) ([]domain.Task, error) {
	if _, err := s.actor(ctx, s.db, actor); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT data FROM tasks WHERE json_extract(data, '$.active_run.agent_id') = ? ORDER BY id", actor)
	if err != nil {
		return nil, err
	}
	return scanJSON[domain.Task](rows)
}

func (s *Store) Runs(ctx context.Context, actor, taskID string) ([]domain.Run, error) {
	if _, err := s.actor(ctx, s.db, actor); err != nil {
		return nil, err
	}

	if _, err := get[domain.Task](ctx, s.db, "tasks", taskID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT data FROM runs WHERE task_id = ? ORDER BY id", taskID)
	if err != nil {
		return nil, err
	}
	return scanJSON[domain.Run](rows)
}

func (s *Store) Run(ctx context.Context, actor, id string) (domain.Run, error) {
	if _, err := s.actor(ctx, s.db, actor); err != nil {
		return domain.Run{}, err
	}
	run, err := get[domain.Run](ctx, s.db, "runs", id)
	if err != nil {
		return domain.Run{}, err
	}
	if _, err := get[domain.Task](ctx, s.db, "tasks", run.TaskID); err != nil {
		return domain.Run{}, err
	}
	return run, nil
}
