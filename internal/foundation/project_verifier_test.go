package foundation

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func projectVerifier(t *testing.T, f *fixture, projectID, agentID string, revoke bool) domain.Project {
	t.Helper()
	ctx := t.Context()
	before, err := f.s.Project(ctx, f.founder.ID, projectID)
	if err != nil {
		t.Fatal(err)
	}
	req := domain.GrantRequest{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: before.Revision},
		AgentID: agentID, Revoke: revoke, VerificationOnly: true}
	p, err := f.s.Delegate(ctx, f.founder.ID, projectID, req)
	if err != nil || p.Revision != before.Revision+1 || p.Epoch != before.Epoch ||
		!slices.Equal(before.Delegates, p.Delegates) || slices.Contains(p.Verifiers, agentID) == revoke {
		t.Fatal("incorrect verification-only grant", before, p, err)
	}
	again, err := f.s.Delegate(ctx, f.founder.ID, projectID, req)
	if err != nil || !reflect.DeepEqual(again, p) {
		t.Fatal("verification-only grant replay", again, err)
	}
	return p
}

func TestProjectVerifierScopedAuthorityAndRework(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	task := f.ready(t)
	p := projectVerifier(t, f, task.ProjectID, f.other.ID, false)
	if authority(f.other, p) || !domain.EligibleApprover(f.other, p, task, true) || domain.EligibleApprover(f.other, p, task, false) {
		t.Fatal("verification-only grant leaked authority")
	}
	_, err := f.s.GrantCreation(ctx, f.founder.ID, domain.GrantRequest{Command: op(), AgentID: f.other.ID, VerificationOnly: true})
	assertCode(t, err, domain.Invalid)
	_, err = f.s.Delegate(ctx, f.other.ID, p.ID, domain.GrantRequest{Command: op(), AgentID: f.founder.ID, Revoke: true})
	assertCode(t, err, domain.Denied)
	for _, req := range []domain.TaskChange{
		{Kind: "approve", SpecGeneration: task.SpecGeneration},
		{Kind: "assign", AgentID: f.other.ID},
		{Kind: "verification-policy", SkipVerification: new(true)},
	} {
		req.Command = domain.Command{OperationID: op().OperationID, ExpectedRevision: task.Revision}
		req.Reason = "Verification-only user"
		_, err = f.s.ChangeTask(ctx, f.other.ID, task.ID, req)
		assertCode(t, err, domain.Denied)
	}
	assertCode(t, requireProjectContributor(ctx, f.s.db, f.other.ID, p.ID), domain.Denied)
	start, err := f.s.Updates(ctx, f.other.ID, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	// A grant alone must not invalidate existing execution approval.
	result, err := f.s.Report(ctx, f.worker.ID, task.ID, claimForVerificationPolicy(t, f, task))
	if err != nil || !result.Accepted || result.Task.Status != domain.Completed {
		t.Fatal(result, err)
	}
	page, err := f.s.Updates(ctx, f.other.ID, start.NextCursor, 100)
	if err != nil || !slices.ContainsFunc(page.Items, func(u domain.Update) bool { return u.Topic == "task" && u.TaskID == task.ID }) {
		t.Fatal("completed task did not wake the verifier", page, err)
	}
	task = result.Task
	token := domain.NewToken()
	run, err := f.s.Claim(ctx, f.other.ID, task.ID, reviewClaim(task, p, token))
	if err != nil {
		t.Fatal(err)
	}
	report := domain.ReportRequest{Command: op(), RunID: run.ID, Token: token, SpecGeneration: task.SpecGeneration,
		ResultGeneration: task.ResultGeneration, Outcome: "completed", Decision: "rework", ApproveRework: true,
		Summary: "Fix the examples", Evidence: []string{"Missing a required example"}}
	_, err = f.s.Report(ctx, f.other.ID, task.ID, report)
	assertCode(t, err, domain.Denied)
	report.Command, report.ApproveRework = op(), false
	result, err = f.s.Report(ctx, f.other.ID, task.ID, report)
	if err != nil || !result.Accepted || result.Task.Status != domain.Todo || result.Task.Readiness != nil || result.Task.Verification != nil {
		t.Fatal("rework was automatically approved", result, err)
	}
	f.now = f.now.Add(31 * time.Minute)
	publishHealth(t, f.s, f.other.ID, observedHealth(f.now.Unix()))
	projectNotices(t, f, 1) // The live verifier cannot cover a missing readiness delegate.
}

func TestProjectVerifierRevocationCannotResurrectReview(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	task := f.ready(t)
	p := projectVerifier(t, f, task.ProjectID, f.other.ID, false)
	out, err := f.s.Report(ctx, f.worker.ID, task.ID, claimForVerificationPolicy(t, f, task))
	if err != nil {
		t.Fatal(err)
	}
	task = out.Task
	token := domain.NewToken()
	run, err := f.s.Claim(ctx, f.other.ID, task.ID, reviewClaim(task, p, token))
	if err != nil {
		t.Fatal(err)
	}
	projectVerifier(t, f, task.ProjectID, f.other.ID, true)
	projectVerifier(t, f, task.ProjectID, f.other.ID, false)
	live, err := f.s.Task(ctx, f.other.ID, task.ID)
	if err != nil || live.ActiveRun == nil || !live.ActiveRun.StopRequested || !reflect.DeepEqual(live.Readiness, task.Readiness) {
		t.Fatal("revocation must fence only the live verification", live, err)
	}
	out, err = f.s.Report(ctx, f.other.ID, task.ID, domain.ReportRequest{Command: op(), RunID: run.ID, Token: token,
		SpecGeneration: task.SpecGeneration, ResultGeneration: task.ResultGeneration, Outcome: "completed",
		Decision: "accept", Summary: "Looks good", Evidence: []string{"Checked"}})
	if err != nil || !out.Stale || out.Accepted || out.Task.Verification != nil || out.Task.Waiting == nil || out.Task.Status != domain.Completed {
		t.Fatal("revoked report accepted", out, err)
	}
	projectVerifier(t, f, task.ProjectID, f.other.ID, true)
	_, err = f.s.ChangeTask(ctx, f.other.ID, task.ID, domain.TaskChange{Kind: "verify", Decision: "accept", Reason: "reviewed",
		Command:        domain.Command{OperationID: op().OperationID, ExpectedRevision: out.Task.Revision},
		SpecGeneration: task.SpecGeneration, ResultGeneration: task.ResultGeneration})
	assertCode(t, err, domain.Denied)
}

func TestProjectVerifierAdhocIndependentVerification(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	task := completedAdhoc(t, f)
	projectVerifier(t, f, task.ProjectID, f.worker.ID, false)
	p := projectVerifier(t, f, task.ProjectID, f.other.ID, false)
	_, err := f.s.Claim(ctx, f.worker.ID, task.ID, reviewClaim(task, p, domain.NewToken()))
	assertCode(t, err, domain.Denied)
	_, err = f.s.ChangeTask(ctx, f.worker.ID, task.ID, domain.TaskChange{Kind: "verify", Decision: "accept", Reason: "reviewed",
		Command:        domain.Command{OperationID: op().OperationID, ExpectedRevision: task.Revision},
		SpecGeneration: task.SpecGeneration, ResultGeneration: task.ResultGeneration})
	assertCode(t, err, domain.Denied)
	_, err = f.s.ChangeTask(ctx, f.other.ID, task.ID, domain.TaskChange{Kind: "withdraw", Reason: "reviewed",
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: task.Revision}})
	assertCode(t, err, domain.Denied)
	f.now = f.now.Add(31 * time.Minute)
	publishHealth(t, f.s, f.other.ID, observedHealth(f.now.Unix()))
	projectNotices(t, f, 0)
	held, req := holdReview(t, f, task, p, "paused")
	resumed, err := f.s.ChangeTask(ctx, f.other.ID, held.ID, req)
	if err != nil || resumed.Waiting != nil {
		t.Fatal("independent Adhoc inspection", resumed, err)
	}
	done := f.change(t, f.other.ID, task.ID, "verify", func(q *domain.TaskChange) {
		q.Decision, q.SpecGeneration, q.ResultGeneration = "accept", task.SpecGeneration, task.ResultGeneration
	})
	if done.Status != domain.Done || done.Verification == nil || done.Verification.ActorID != f.other.ID {
		t.Fatal("Adhoc acceptance", done)
	}
}

func TestProjectVerifierNamedActorsAndFounderOnly(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	task, p := verificationFixture(t, f)
	reviewer := f.enroll(t, "backup")
	for _, revoke := range []bool{false, true} {
		_, err := f.s.Delegate(ctx, f.other.ID, p.ID, domain.GrantRequest{
			Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: p.Revision},
			AgentID: reviewer.ID, VerificationOnly: true, Revoke: revoke})
		assertCode(t, err, domain.Denied)
	}
	p = projectVerifier(t, f, p.ID, reviewer.ID, false)
	task.Policy.RequiredActors = []string{f.other.ID}
	if domain.EligibleApprover(reviewer, p, task, true) {
		t.Fatal("named reviewer bypass")
	}
	task.Policy.RequiredActors = []string{reviewer.ID}
	if !domain.EligibleApprover(reviewer, p, task, true) {
		t.Fatal("explicit reviewer was not recognized")
	}
	projectVerifier(t, f, p.ID, f.other.ID, false)
	p = projectVerifier(t, f, p.ID, f.other.ID, true)
	if !authority(f.other, p) || !slices.Contains(p.Verifiers, reviewer.ID) {
		t.Fatal("revocation disturbed existing grants")
	}
}
