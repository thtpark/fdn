package foundation

import (
	"slices"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
)

func acceptPrerequisite(t *testing.T, f *fixture, prerequisite domain.Task) {
	t.Helper()
	f.change(t, f.founder.ID, prerequisite.ID, "verify", func(c *domain.TaskChange) {
		c.Decision, c.SpecGeneration, c.ResultGeneration = "accept", prerequisite.SpecGeneration, prerequisite.ResultGeneration
	})
}

func readyDependent(t *testing.T, f *fixture) (domain.Task, domain.Task) {
	t.Helper()
	source := f.ready(t)
	out, err := f.s.Report(t.Context(), f.worker.ID, source.ID, claimForVerificationPolicy(t, f, source))
	if err != nil || out.Task.Status != domain.Completed {
		t.Fatal("expected a result awaiting acceptance", out, err)
	}
	acceptPrerequisite(t, f, out.Task)
	task := coordinationTask(t, f, source.ProjectID, "Deliver the approved order", source.ID)
	task = f.change(t, f.founder.ID, task.ID, "assign", func(c *domain.TaskChange) { c.AgentID, c.Provider = f.worker.ID, "codex" })
	task = f.change(t, f.worker.ID, task.ID, "workspace", func(c *domain.TaskChange) { c.WorkspaceRef = "workspace_order" })
	task = f.change(t, f.founder.ID, task.ID, "status", func(c *domain.TaskChange) { c.Status = domain.Todo })
	task = f.change(t, f.worker.ID, task.ID, "clarity", func(c *domain.TaskChange) { c.SpecGeneration = task.SpecGeneration })
	task = f.change(t, f.founder.ID, task.ID, "approve", func(c *domain.TaskChange) { c.SpecGeneration = task.SpecGeneration })
	return task, out.Task
}

func TestCoordinationFeedbackCannotRestoreWithdrawnReadiness(t *testing.T) {
	f := newFixture(t)
	task, prerequisite := readyDependent(t, f)
	out, err := f.s.Report(t.Context(), f.worker.ID, task.ID, claimForVerificationPolicy(t, f, task))
	if err != nil || out.Task.Status != domain.Completed {
		t.Fatal(out, err)
	}
	comment := func(actor, body string) domain.Task {
		t.Helper()
		_, err := f.s.CreateEntry(t.Context(), actor, task.ID, domain.EntryRequest{Command: op(), Kind: "comment", Body: body})
		if err != nil {
			t.Fatal(err)
		}
		return readCoordinated(t, f, task.ID)
	}
	// A peer can reopen a current result without resetting the execution budget.
	reopened := comment(f.other.ID, "The delivery receipt is missing a date.")
	if reopened.Status != domain.Todo || reopened.Readiness == nil || reopened.Attempts != 1 {
		t.Fatal("expected ordinary feedback to reopen work", reopened)
	}
	f.change(t, f.founder.ID, prerequisite.ID, "withdraw", nil)
	blocked := readCoordinated(t, f, task.ID)
	if blocked.Readiness != nil || !slices.Equal(blocked.PendingDependencies, []string{prerequisite.ID}) {
		t.Fatal("withdrawal did not block rework", blocked)
	}
	// Approver feedback normally refreshes readiness for a current result.
	again := comment(f.founder.ID, "Include the delivery date and reference number.")
	if again.Readiness != nil || again.Clarity != nil || again.Attempts != reopened.Attempts ||
		again.DependencyRevision != blocked.DependencyRevision || again.DiscussionGeneration != blocked.DiscussionGeneration+1 {
		t.Fatal("feedback while blocked must only advance discussion", again)
	}
	acceptPrerequisite(t, f, prerequisite)
	current := readCoordinated(t, f, task.ID)
	if len(current.PendingDependencies) != 0 || current.DependencyRevision <= blocked.DependencyRevision ||
		current.Readiness != nil || current.Clarity != nil || current.Attempts != reopened.Attempts {
		t.Fatal("reacceptance must leave rework awaiting fresh review", current)
	}
}

func TestCoordinationWithdrawnPrerequisiteSuspendsRecovery(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	task, prerequisite := readyDependent(t, f)
	report := claimForVerificationPolicy(t, f, task)
	report.Outcome, report.Summary, report.Checkpoint = "stopped", "Delivery may have started.", "invocation_owned"
	report.Evidence = nil
	stopped, err := f.s.Report(ctx, f.worker.ID, task.ID, report)
	if err != nil {
		t.Fatal(err)
	}
	wait := func() domain.Task {
		t.Helper()
		current := readCoordinated(t, f, task.ID)
		if current.Readiness == nil || *current.Readiness != *task.Readiness || current.Status != domain.Paused ||
			!current.UnsafeRetry || current.Waiting == nil || current.Waiting.Kind != "retry" || current.RetryApproval != nil ||
			current.LastRunID != stopped.Run.ID || current.Attempts != 1 || current.ActiveRun != nil {
			t.Fatal("prerequisite change lost the interrupted execution or its retry fence", current)
		}
		return current
	}
	f.change(t, f.founder.ID, prerequisite.ID, "withdraw", nil)
	blocked := wait()
	if !slices.Equal(blocked.PendingDependencies, []string{prerequisite.ID}) {
		t.Fatal("withdrawal did not suspend recovery", blocked)
	}
	_, err = f.s.Claim(ctx, f.worker.ID, task.ID, recoveryClaim(blocked, stopped.Run, domain.NewToken()))
	assertCode(t, err, domain.Prerequisite)
	acceptPrerequisite(t, f, prerequisite)
	token := domain.NewToken()
	recovery, err := f.s.Claim(ctx, f.worker.ID, task.ID, recoveryClaim(wait(), stopped.Run, token))
	if err != nil || recovery.Attempt != 1 || recovery.SourceRunID != stopped.Run.ID {
		t.Fatal("recovery failed to resume on the original execution", recovery, err)
	}

	// An inconclusive recovery requires explicit authorization for a second inspection.
	_, err = f.s.Report(ctx, f.worker.ID, task.ID, domain.ReportRequest{
		Command: op(), RunID: recovery.ID, Token: token, SpecGeneration: task.SpecGeneration,
		Outcome: "paused", Summary: "Delivery status is unknown.", Checkpoint: "invocation_prior_review",
		Evidence: []string{"No final delivery receipt was available."},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.change(t, f.founder.ID, prerequisite.ID, "withdraw", nil)
	_, err = f.s.ChangeTask(ctx, f.founder.ID, task.ID, recoveryReviewRequest(wait()))
	assertCode(t, err, domain.Prerequisite)
	acceptPrerequisite(t, f, prerequisite)
	authorized, err := f.s.ChangeTask(ctx, f.founder.ID, task.ID, recoveryReviewRequest(wait()))
	if err != nil || authorized.RecoveryAttempts != 1 || !authorized.UnsafeRetry || authorized.RetryApproval != nil {
		t.Fatal("corrective review must retain the retry fence and spent recovery", authorized, err)
	}
	next, err := f.s.Claim(ctx, f.worker.ID, task.ID, recoveryClaim(authorized, stopped.Run, domain.NewToken()))
	if err != nil || next.Attempt != 2 || next.SourceRunID != stopped.Run.ID {
		t.Fatal("corrective recovery lost the source execution or spent attempt", next, err)
	}
}
