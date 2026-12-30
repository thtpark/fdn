package foundation

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func TestDelegateInspectionPreservesHoldAndCannotBeRepurposed(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t)
	task := f.ready(t)
	report := claimForVerificationPolicy(t, f, task)
	report.Outcome = "interrupted"
	report.Summary = "Transport lost after a possible push"
	outcome, err := f.s.Report(ctx, f.worker.ID, task.ID, report)
	if err != nil {
		t.Fatal(err)
	}
	held := outcome.Task
	p := noteDelegate(t, f, task.ProjectID)
	f.now = f.now.Add(time.Hour)
	key := domain.HoldKey(p, held)
	if key == "" {
		t.Fatal("no hold key")
	}
	change := held
	change.DiscussionGeneration++
	change.Revision++
	if domain.HoldKey(p, change) != key {
		t.Fatal("a comment reopened a hold")
	}
	req := domain.TaskRequest{Command: op(), ProjectID: p.ID, ManagementKey: key}
	req.ExpectedRevision = p.Revision
	_, err = f.s.CreateTask(ctx, f.worker.ID, req)
	assertCode(t, err, domain.Denied)
	req.OperationID = op().OperationID
	req.Description = "run an unapproved deployment"
	_, err = f.s.CreateTask(ctx, f.other.ID, req)
	assertCode(t, err, domain.Invalid)
	req.OperationID = op().OperationID
	req.Description = ""
	inspect, err := f.s.CreateTask(ctx, f.other.ID, req)
	if err != nil {
		t.Fatal(err)
	}
	if inspect.RelatedTaskID != task.ID || inspect.ManagementKey != key || !inspect.SkipsVerification() || inspect.Readiness == nil || inspect.Readiness.ProjectEpoch != p.Epoch || inspect.AssigneeID != f.other.ID || inspect.Status != domain.Todo {
		t.Fatal(inspect)
	}
	req.OperationID = op().OperationID
	again, err := f.s.CreateTask(ctx, f.other.ID, req)
	if err != nil || again.ID != inspect.ID || again.Revision != 1 {
		t.Fatal(again, err)
	}
	_, err = f.s.ChangeTask(ctx, f.other.ID, inspect.ID, domain.TaskChange{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: inspect.Revision}, Kind: "edit", Reason: "rewrite", Title: new("other scope")})
	assertCode(t, err, domain.Denied)
	read, err := f.s.Task(ctx, f.worker.ID, held.ID)
	if err != nil || !reflect.DeepEqual(held, read) {
		t.Fatal("inspection changed source", err)
	}
	inspect = f.change(t, f.other.ID, inspect.ID, "workspace", func(q *domain.TaskChange) { q.WorkspaceRef = "review_workspace" })
	inspect = f.change(t, f.other.ID, inspect.ID, "clarity", func(q *domain.TaskChange) { q.SpecGeneration = 1 })
	f.change(t, f.founder.ID, held.ID, "status", func(q *domain.TaskChange) { q.Status = domain.CancelledStatus })
	_, err = f.s.Claim(ctx, f.other.ID, inspect.ID, domain.ClaimRequest{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: inspect.Revision}, SpecGeneration: 1, Provider: "codex", TokenHash: domain.Hash(domain.NewToken())})
	assertCode(t, err, domain.Conflict)
}

func TestDelegatePullRequestRequiresCurrentObservationAndGrant(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t)
	p := noteDelegate(t, f, f.ready(t).ProjectID)
	input := responsibilityInput(f, p.ID)
	input.OwnerID, input.Trigger, input.Repository = f.other.ID, "github", "example/repo"
	r, err := f.s.SetResponsibility(ctx, f.founder.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	head := "12." + strings.Repeat("a", 40) + "." + domain.Hash("passing")
	proof := []string{domain.Hash("observation"), head}
	check := responsibilityCheck(r, "attention")
	check.Fingerprint = domain.ManagementSignal(proof)
	r, err = f.s.ReportResponsibility(ctx, f.other.ID, r.ID, check)
	if err != nil {
		t.Fatal(err)
	}
	req := domain.TaskRequest{Command: op(), ProjectID: p.ID, ManagementSubject: head, ManagementKey: domain.FollowUpKey(p, r, head), ManagementEvidence: []string{domain.Hash("invented"), head}}
	req.ExpectedRevision = p.Revision
	_, err = f.s.CreateTask(ctx, f.other.ID, req)
	assertCode(t, err, domain.Conflict)
	req.ManagementEvidence = proof
	req.OperationID = op().OperationID
	inspection, err := f.s.CreateTask(ctx, f.other.ID, req)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(inspection.Title, "example/repo#12") || strings.Contains(inspection.Description, input.Instructions) {
		t.Fatal(inspection)
	}
	inspection = f.change(t, f.other.ID, inspection.ID, "workspace", func(q *domain.TaskChange) { q.WorkspaceRef = "review_workspace" })
	inspection = f.change(t, f.other.ID, inspection.ID, "clarity", func(q *domain.TaskChange) { q.SpecGeneration = 1 })
	_, err = f.s.Delegate(ctx, f.founder.ID, p.ID, domain.GrantRequest{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: p.Revision}, AgentID: f.other.ID, Revoke: true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.s.Claim(ctx, f.other.ID, inspection.ID, domain.ClaimRequest{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: inspection.Revision}, SpecGeneration: 1, Provider: "codex", TokenHash: domain.Hash(domain.NewToken())})
	assertCode(t, err, domain.Denied)
}
