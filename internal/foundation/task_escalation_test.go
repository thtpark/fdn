package foundation

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func timedOutcome(t *testing.T, f *fixture) (domain.Project, domain.Task) {
	t.Helper()
	ctx := t.Context()
	p, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{Command: op(), Name: "Fulfillment"})
	if err != nil {
		t.Fatal(err)
	}
	p, err = f.s.Delegate(ctx, f.founder.ID, p.ID, domain.GrantRequest{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: p.Revision}, AgentID: f.other.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := f.s.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
		Command: op(), ProjectID: p.ID, Title: "Private delivery details",
		Description: "Confirm delivery", AcceptanceCriteria: "Record the receipt",
		Coordination: &domain.TaskCoordination{OwnerID: f.founder.ID, EscalateAfterMinutes: 5, EscalateTo: f.other.ID},
	})
	if err != nil || task.CoordinationSince != f.now.Unix() {
		t.Fatalf("timer was not initialized: %+v %v", task, err)
	}
	return p, task
}

func TestTaskEscalationPrivateOncePerWait(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	p, task := timedOutcome(t, f)
	f.now = f.now.Add(5*time.Minute - time.Second)
	projectNotices(t, f, 0)
	if n := len(healthMessages(t, f.s, f.other.ID, f.other.ID)); n != 0 {
		t.Fatalf("premature notice: %d", n)
	}
	f.now = f.now.Add(time.Second)
	// Two sweeps racing to handle the same deadline must leave one receipt.
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- f.s.sweepProjectHealth(ctx) }()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	notices := healthMessages(t, f.s, f.other.ID, f.other.ID)
	if len(notices) != 1 {
		t.Fatalf("expected one private notice, got %d", len(notices))
	}
	m := notices[0]
	if !domain.IsHealthMessageID(m.ID) || m.Origin != "service" || m.ResponseRequest || !m.Urgent ||
		!strings.Contains(m.Body, p.ID) || !strings.Contains(m.Body, task.ID) || strings.Contains(m.Body, task.Title) {
		t.Fatalf("unexpected notice: %+v", m)
	}
	for _, a := range []domain.Agent{f.founder, f.worker} {
		_, err := f.s.Message(ctx, a.ID, m.ID)
		assertCode(t, err, domain.Denied)
	}
	after, err := f.s.Task(ctx, f.other.ID, task.ID)
	if err != nil || after.EscalatedAt != f.now.Unix() || after.CoordinationSince != task.CoordinationSince ||
		after.Revision != task.Revision+1 || after.Status != domain.Draft {
		t.Fatalf("wrong escalation receipt: %+v %v", after, err)
	}
	if _, err := f.s.ReceiveMessage(ctx, f.other.ID, m.ID, domain.MessageReceipt{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: m.Revision}, State: "handled",
	}); err != nil {
		t.Fatal(err)
	}
	path := f.s.dbPath
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenWithFiles(ctx, path, FileStoreOptions{Permissions: f.fileACL})
	if err != nil {
		t.Fatal(err)
	}
	f.s = reopened
	f.s.now = func() time.Time { return f.now }
	f.now = f.now.Add(2 * time.Hour)
	projectNotices(t, f, 0)
	if n := len(healthMessages(t, f.s, f.other.ID, f.other.ID)); n != 1 {
		t.Fatalf("read or restart repeated the notice: %d", n)
	}
	next := f.change(t, f.founder.ID, task.ID, "status", func(r *domain.TaskChange) { r.Status = domain.Backlogged })
	if next.CoordinationSince != f.now.Unix() || next.EscalatedAt != 0 {
		t.Fatalf("new state did not rearm: %+v", next)
	}
	f.now = f.now.Add(5 * time.Minute)
	projectNotices(t, f, 0)
	if n := len(healthMessages(t, f.s, f.other.ID, f.other.ID)); n != 2 {
		t.Fatalf("new wait must have its own notice, got %d", n)
	}
}

func TestTaskEscalationRechecksAuthorityAndTermination(t *testing.T) {
	for _, mode := range []string{"revoked", "cancelled", "archived"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			ctx := t.Context()
			p, task := timedOutcome(t, f)
			switch mode {
			case "revoked":
				_, err := f.s.Delegate(ctx, f.founder.ID, p.ID, domain.GrantRequest{
					Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: p.Revision}, AgentID: f.other.ID, Revoke: true,
				})
				if err != nil {
					t.Fatal(err)
				}
			case "cancelled", "archived":
				f.change(t, f.founder.ID, task.ID, "status", func(r *domain.TaskChange) { r.Status = domain.CancelledStatus })
				if mode == "archived" {
					f.change(t, f.founder.ID, task.ID, "archive", nil)
				}
			}
			f.now = f.now.Add(10 * time.Minute)
			projectNotices(t, f, 0)
			task, err := f.s.Task(ctx, f.founder.ID, task.ID)
			if err != nil || task.EscalatedAt != 0 || len(healthMessages(t, f.s, f.other.ID, f.other.ID)) != 0 {
				t.Fatalf("delivered invalid escalation: %+v %v", task, err)
			}
		})
	}
}

func TestTaskEscalationPreservesApprovalsExecutionAndVerification(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	_, task := timedOutcome(t, f)
	task = f.change(t, f.founder.ID, task.ID, "assign", func(r *domain.TaskChange) { r.AgentID, r.Provider = f.worker.ID, "codex" })
	f.change(t, f.worker.ID, task.ID, "workspace", func(r *domain.TaskChange) { r.WorkspaceRef = "workspace_fixture" })
	task = f.change(t, f.founder.ID, task.ID, "status", func(r *domain.TaskChange) { r.Status = domain.Todo })
	task = f.change(t, f.worker.ID, task.ID, "clarity", func(r *domain.TaskChange) { r.SpecGeneration = task.SpecGeneration })
	task = f.change(t, f.founder.ID, task.ID, "approve", func(r *domain.TaskChange) { r.SpecGeneration = task.SpecGeneration })
	f.now = f.now.Add(2 * time.Hour)
	projectNotices(t, f, 0)
	ready, err := f.s.Task(ctx, f.worker.ID, task.ID)
	if err != nil || ready.EscalatedAt == 0 || !reflect.DeepEqual(ready.Readiness, task.Readiness) ||
		!reflect.DeepEqual(ready.Clarity, task.Clarity) || ready.SpecGeneration != task.SpecGeneration {
		t.Fatalf("escalation changed approvals: %+v %v", ready, err)
	}
	report := claimForVerificationPolicy(t, f, ready)
	f.now = f.now.Add(5 * time.Minute)
	projectNotices(t, f, 0)
	if n := len(healthMessages(t, f.s, f.other.ID, f.other.ID)); n != 1 {
		t.Fatalf("escalated an active run: %d", n)
	}
	if _, err := f.s.Report(ctx, f.worker.ID, task.ID, report); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(5 * time.Minute)
	projectNotices(t, f, 0)
	waiting, err := f.s.Task(ctx, f.other.ID, task.ID)
	if err != nil || waiting.Status != domain.Completed || waiting.EscalatedAt != f.now.Unix() || waiting.Verification != nil ||
		len(healthMessages(t, f.s, f.other.ID, f.other.ID)) != 2 {
		t.Fatalf("unexpected verification state: %+v %v", waiting, err)
	}
}

func TestTaskEscalationLeavesQuestionOpen(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	task := f.ready(t)
	question := postDiscussion(t, f, task.ID, f.worker.ID, "", "@{Founder} Which dock should accept the delivery?")
	task = f.change(t, f.worker.ID, task.ID, "waiting", func(r *domain.TaskChange) {
		r.SpecGeneration = task.SpecGeneration
		r.Waiting = &domain.Waiting{Kind: "clarification", Reason: "Dock required", RequestedIDs: []string{f.founder.ID}, QuestionIDs: []string{question.ID}}
	})
	task = f.change(t, f.founder.ID, task.ID, "coordinate", func(r *domain.TaskChange) {
		r.Coordination = &domain.TaskCoordination{EscalateAfterMinutes: 1, EscalateTo: f.founder.ID}
	})
	f.now = f.now.Add(time.Minute)
	notice := projectNotices(t, f, 1)[0]
	if !strings.Contains(notice.Body, task.ID) || strings.Contains(notice.Body, question.Body) {
		t.Fatal("wrong task or private question copied into notice")
	}
	after, err := f.s.Task(ctx, f.founder.ID, task.ID)
	if err != nil || after.Status != domain.Paused || after.EscalatedAt == 0 || !reflect.DeepEqual(after.Waiting, task.Waiting) || after.DiscussionGeneration != task.DiscussionGeneration {
		t.Fatalf("timer disturbed recorded question: %+v %v", after, err)
	}
	rejectPromotion(t, f, task.ID, f.worker.ID, domain.TaskChange{Kind: "clarity"})
}

func TestPendingDependenciesSuppressQueueReminderUntilConfiguredDeadline(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	original := f.ready(t)
	f.change(t, f.founder.ID, original.ID, "status", func(r *domain.TaskChange) { r.Status = domain.Draft })
	var dependent domain.Task
	for i := range 2 {
		minutes, to := 0, ""
		if i == 1 {
			minutes, to = 90, f.founder.ID
		}
		task, err := f.s.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
			Command: op(), ProjectID: original.ProjectID, Title: "Arrange delivery", Description: "Ship after inspection",
			AcceptanceCriteria: "Carrier receipt", Coordination: &domain.TaskCoordination{
				DependsOn: []string{original.ID}, EscalateAfterMinutes: minutes, EscalateTo: to,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		f.change(t, f.founder.ID, task.ID, "assign", func(r *domain.TaskChange) { r.AgentID, r.Provider = f.worker.ID, "codex" })
		dependent = f.change(t, f.founder.ID, task.ID, "status", func(r *domain.TaskChange) { r.Status = domain.Backlogged })
	}
	f.now = f.now.Add(89 * time.Minute)
	projectNotices(t, f, 0)
	f.now = f.now.Add(time.Minute)
	notice := projectNotices(t, f, 1)[0]
	if !strings.Contains(notice.Body, dependent.ID) || !strings.Contains(notice.Body, "prerequisites") {
		t.Fatal("wrong wait notice", notice)
	}
	f.now = f.now.Add(2 * time.Hour)
	projectNotices(t, f, 1)
}

func TestTaskEscalationRequiresPolicyAndProjectAuthority(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	p, task := timedOutcome(t, f)
	for _, tc := range []struct {
		actor, to string
		minutes   int
		code      domain.Code
	}{
		{f.worker.ID, f.other.ID, 5, domain.Denied},
		{f.founder.ID, f.worker.ID, 5, domain.Denied},
		{f.founder.ID, "", 1, domain.Invalid},
		{f.founder.ID, f.founder.ID, 0, domain.Invalid},
		{f.founder.ID, f.founder.ID, -1, domain.Invalid},
		{f.founder.ID, f.founder.ID, 365*24*60 + 1, domain.Invalid},
	} {
		_, err := f.s.CreateTask(ctx, tc.actor, domain.TaskRequest{
			Command: op(), ProjectID: p.ID, Title: "Schedule acceptance",
			Coordination: &domain.TaskCoordination{EscalateAfterMinutes: tc.minutes, EscalateTo: tc.to},
		})
		assertCode(t, err, tc.code)
	}
	f.change(t, f.founder.ID, task.ID, "coordinate", func(r *domain.TaskChange) {
		r.Coordination = &domain.TaskCoordination{OwnerID: f.founder.ID}
	})
	f.now = f.now.Add(10 * time.Minute)
	projectNotices(t, f, 0)
	if n := len(healthMessages(t, f.s, f.other.ID, f.other.ID)); n != 0 {
		t.Fatalf("disabled timer still notified recipient: %d", n)
	}
}
