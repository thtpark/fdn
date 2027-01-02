package foundation

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
)

func verificationFixture(t *testing.T, f *fixture) (domain.Task, domain.Project) {
	t.Helper()
	ctx := context.Background()
	task := f.ready(t)
	token := domain.NewToken()
	run, err := f.s.Claim(ctx, f.worker.ID, task.ID, domain.ClaimRequest{
		Command:        domain.Command{OperationID: op().OperationID, ExpectedRevision: task.Revision},
		SpecGeneration: task.SpecGeneration, TokenHash: domain.Hash(token), Provider: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := f.s.Report(ctx, f.worker.ID, task.ID, domain.ReportRequest{
		Command: op(), RunID: run.ID, Token: token, SpecGeneration: task.SpecGeneration,
		Outcome: "completed", Summary: "Added a fixture", Evidence: []string{"Fixture passed"},
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := f.s.Project(ctx, f.founder.ID, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	// The assignee has project authority, but cannot authorize its own review.
	for _, id := range []string{f.worker.ID, f.other.ID} {
		p, err = f.s.Delegate(ctx, f.founder.ID, p.ID, domain.GrantRequest{
			Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: p.Revision}, AgentID: id,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return result.Task, p
}

func reviewClaim(task domain.Task, p domain.Project, token string) domain.ClaimRequest {
	return domain.ClaimRequest{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: task.Revision}, Kind: domain.VerificationRun,
		SpecGeneration: task.SpecGeneration, ResultGeneration: task.ResultGeneration, ProjectEpoch: p.Epoch,
		TokenHash: domain.Hash(token), Provider: "codex",
	}
}

func holdReview(t *testing.T, f *fixture, task domain.Task, p domain.Project, outcome string) (domain.Task, domain.TaskChange) {
	t.Helper()
	ctx := context.Background()
	token := domain.NewToken()
	run, err := f.s.Claim(ctx, f.other.ID, task.ID, reviewClaim(task, p, token))
	if err != nil {
		t.Fatal(err)
	}
	if outcome == "release" {
		task = f.change(t, f.founder.ID, task.ID, "release", func(q *domain.TaskChange) {
			q.RunID, q.StoppedAcknowledged = run.ID, true
		})
	} else {
		if outcome == "stale" {
			f.change(t, f.founder.ID, task.ID, "stop", nil)
			outcome = "stopped"
		}
		result, err := f.s.Report(ctx, f.other.ID, task.ID, domain.ReportRequest{
			Command: op(), RunID: run.ID, Token: token, SpecGeneration: run.SpecGeneration,
			ResultGeneration: run.ResultGeneration, Outcome: outcome, Summary: "Could not confirm merge state",
		})
		if err != nil {
			t.Fatal(err)
		}
		task = result.Task
	}
	if task.Status != domain.Completed || task.Waiting == nil || task.Waiting.Kind != "verification" {
		t.Fatalf("missing verification hold: %+v", task)
	}
	return task, domain.TaskChange{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: task.Revision}, Kind: "requeue-verification",
		RunID: run.ID, SpecGeneration: task.SpecGeneration, ResultGeneration: task.ResultGeneration, ProjectEpoch: p.Epoch,
		EffectsInspected: true, Reason: "Checked merge history and found no external changes.",
	}
}

func TestRequeueVerificationPreservesEvidenceAndRequiresNewClaim(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	task, p := verificationFixture(t, f)
	held, req := holdReview(t, f, task, p, "paused")
	_, err := f.s.Claim(ctx, f.other.ID, task.ID, reviewClaim(held, p, domain.NewToken()))
	assertCode(t, err, domain.Prerequisite)
	got, err := f.s.ChangeTask(ctx, f.founder.ID, task.ID, req)
	want := held
	want.Revision++
	want.Waiting = nil
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("expected only verification hold to clear: got %+v, want %+v, error %v", got, want, err)
	}
	history, err := f.s.Histories(ctx, f.founder.ID, task.ID)
	if err != nil || len(history) == 0 || history[0].ActorID != f.founder.ID || history[0].Action != req.Kind ||
		!strings.Contains(history[0].Reason, req.RunID) || !strings.Contains(history[0].Reason, req.Reason) {
		t.Fatal("missing review authorization history", history, err)
	}
	runs, err := f.s.Runs(ctx, f.founder.ID, task.ID)
	if err != nil || len(runs) != 2 {
		t.Fatal("requeue launched work or discarded evidence", runs, err)
	}
	entries, err := f.s.Entries(ctx, f.worker.ID, task.ID, "", 10)
	if err != nil || len(entries.Items) != 0 {
		t.Fatal("requeue posted feedback to the assignee", entries, err)
	}

	// Both reviews have identical timestamps and generations. A lost first
	// response or a fresh request with its old run must not clear the new hold.
	held, second := holdReview(t, f, got, p, "release")
	replayed, err := f.s.ChangeTask(ctx, f.founder.ID, task.ID, req)
	if err != nil || !reflect.DeepEqual(replayed, held) {
		t.Fatal("replaying the first decision did not preserve the new hold", err)
	}
	old := second
	old.RunID = req.RunID
	_, err = f.s.ChangeTask(ctx, f.founder.ID, task.ID, old)
	assertCode(t, err, domain.Conflict)
	got, err = f.s.ChangeTask(ctx, f.other.ID, task.ID, second)
	if err != nil || got.Waiting != nil || got.Revision != held.Revision+1 {
		t.Fatal("current delegate could not requeue the exact interrupted review", got, err)
	}
	run, err := f.s.Claim(ctx, f.other.ID, task.ID, reviewClaim(got, p, domain.NewToken()))
	if err != nil || run.Kind != domain.VerificationRun || run.ResultGeneration != task.ResultGeneration {
		t.Fatal("fresh independent verification did not claim the original evidence", run, err)
	}
	second.OperationID, second.ExpectedRevision = op().OperationID, got.Revision+1
	_, err = f.s.ChangeTask(ctx, f.founder.ID, task.ID, second)
	assertCode(t, err, domain.Prerequisite)
}

func TestRequeueVerificationRejectsUncertainOrUnrelatedChanges(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	task, p := verificationFixture(t, f)
	held, req := holdReview(t, f, task, p, "failed")
	for _, actor := range []string{f.worker.ID, f.enroll(t, "peer").ID} {
		_, err := f.s.ChangeTask(ctx, actor, task.ID, req)
		assertCode(t, err, domain.Denied)
	}
	for _, test := range []struct {
		name   string
		change func(*domain.TaskChange)
		code   domain.Code
	}{
		{"uninspected", func(q *domain.TaskChange) { q.EffectsInspected = false }, domain.Invalid},
		{"no reason", func(q *domain.TaskChange) { q.Reason = "" }, domain.Invalid},
		{"revision", func(q *domain.TaskChange) { q.ExpectedRevision-- }, domain.Conflict},
		{"spec", func(q *domain.TaskChange) { q.SpecGeneration++ }, domain.Conflict},
		{"result", func(q *domain.TaskChange) { q.ResultGeneration++ }, domain.Conflict},
		{"epoch", func(q *domain.TaskChange) { q.ProjectEpoch++ }, domain.Conflict},
		{"execution", func(q *domain.TaskChange) { q.RunID = held.LastRunID }, domain.Conflict},
		{"accept", func(q *domain.TaskChange) { q.Decision = "accept" }, domain.Invalid},
		{"retry", func(q *domain.TaskChange) { q.Attempt = 2 }, domain.Invalid},
	} {
		t.Run(test.name, func(t *testing.T) {
			q := req
			test.change(&q)
			_, err := f.s.ChangeTask(ctx, f.founder.ID, task.ID, q)
			assertCode(t, err, test.code)
		})
	}
	p, err := f.s.Delegate(ctx, f.founder.ID, p.ID, domain.GrantRequest{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: p.Revision}, AgentID: f.other.ID, Revoke: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	req.ProjectEpoch = p.Epoch
	_, err = f.s.ChangeTask(ctx, f.other.ID, task.ID, req)
	assertCode(t, err, domain.Denied)
	_, err = f.s.ChangeTask(ctx, f.founder.ID, task.ID, req)
	assertCode(t, err, domain.Prerequisite)
	current, err := f.s.Task(ctx, f.founder.ID, task.ID)
	if err != nil || !reflect.DeepEqual(current, held) {
		t.Fatal("rejected request changed the original task", err)
	}
}

func TestRequeueVerificationRejectsStaleReview(t *testing.T) {
	f := newFixture(t)
	task, p := verificationFixture(t, f)
	_, req := holdReview(t, f, task, p, "stale")
	_, err := f.s.ChangeTask(context.Background(), f.founder.ID, task.ID, req)
	assertCode(t, err, domain.Prerequisite)
}

func TestRequeueVerificationCannotClearExecutionUncertainty(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	task, run := stoppedRecoveryTask(t, f)
	_, err := f.s.ChangeTask(ctx, f.founder.ID, task.ID, domain.TaskChange{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: task.Revision},
		Kind:    "requeue-verification", ProjectEpoch: task.Readiness.ProjectEpoch, SpecGeneration: task.SpecGeneration,
		RunID: run.ID, EffectsInspected: true, Reason: "Inspected the last run.",
	})
	assertCode(t, err, domain.Prerequisite)
	current, err := f.s.Task(ctx, f.founder.ID, task.ID)
	if err != nil || !current.UnsafeRetry || !reflect.DeepEqual(current, task) {
		t.Fatal("verification requeue changed execution uncertainty", err)
	}
}

func TestRequeueVerificationRejectsChangedDiscussionAndArchivedProject(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	task, p := verificationFixture(t, f)
	_, req := holdReview(t, f, task, p, "interrupted")
	_, err := f.s.CreateEntry(ctx, f.worker.ID, task.ID, domain.EntryRequest{Command: op(), Kind: "comment", Body: "The result needs another check."})
	if err != nil {
		t.Fatal(err)
	}
	task, err = f.s.Task(ctx, f.founder.ID, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	req.ExpectedRevision = task.Revision
	_, err = f.s.ChangeTask(ctx, f.founder.ID, task.ID, req)
	assertCode(t, err, domain.Prerequisite)
	archived := true
	p, err = f.s.ChangeProject(ctx, f.founder.ID, p.ID, domain.ProjectChange{
		Command:  domain.Command{OperationID: op().OperationID, ExpectedRevision: p.Revision},
		Archived: &archived, Reason: "Close the project.",
	})
	if err != nil {
		t.Fatal(err)
	}
	req.ProjectEpoch = p.Epoch
	_, err = f.s.ChangeTask(ctx, f.founder.ID, task.ID, req)
	assertCode(t, err, domain.Prerequisite)
}
