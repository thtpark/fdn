package foundation

import (
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func projectNotices(t *testing.T, f *fixture, want int) []domain.Message {
	t.Helper()
	if err := f.s.sweepProjectHealth(t.Context()); err != nil {
		t.Fatal(err)
	}
	all := healthMessages(t, f.s, f.founder.ID, f.founder.ID)
	if len(all) != want {
		t.Fatalf("expected %d project notices, got %+v", want, all)
	}
	return all
}

func completedAdhoc(t *testing.T, f *fixture) domain.Task {
	t.Helper()
	ctx := t.Context()
	task, err := f.s.CreateTask(ctx, f.worker.ID, domain.TaskRequest{Command: op(), ProjectID: domain.AdhocProjectID,
		Title: "Private task title", Description: "Private description", AcceptanceCriteria: "Private criteria"})
	if err != nil {
		t.Fatal(err)
	}
	task = f.change(t, f.worker.ID, task.ID, "workspace", func(r *domain.TaskChange) { r.WorkspaceRef = "assigned_workspace" })
	f.change(t, f.worker.ID, task.ID, "approve", func(r *domain.TaskChange) { r.SpecGeneration = task.SpecGeneration })
	task = f.change(t, f.worker.ID, task.ID, "clarity", func(r *domain.TaskChange) { r.SpecGeneration = task.SpecGeneration })
	out, err := f.s.Report(ctx, f.worker.ID, task.ID, claimForVerificationPolicy(t, f, task))
	if err != nil || out.Task.Status != domain.Completed {
		t.Fatal(out, err)
	}
	return out.Task
}

func TestProjectHealthRequiresActiveFounderAndScansBeyondFirstPage(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	task := completedAdhoc(t, f)
	// Put one full page of deliberately paused records before the actionable
	// task. The cursor must reach the oldest stalled item on a later sweep.
	if _, err := f.s.db.ExecContext(ctx, `WITH RECURSIVE page(n) AS (
	VALUES (1) UNION ALL SELECT n+1 FROM page WHERE n<?)
INSERT INTO tasks(id,data,project_id,assignee_id,status,priority,archived)
SELECT printf('task_%032d', n), json_object('id',printf('task_%032d', n),'project_id',?,'status','paused'), ?, '', 'paused', 1, 0
FROM page`, projectHealthTasks, task.ProjectID, task.ProjectID); err != nil {
		t.Fatal(err)
	}
	identity := func(state string) {
		t.Helper()
		if _, err := f.s.db.ExecContext(ctx, "UPDATE agent_identities SET data=json_set(data,'$.state',?) WHERE agent_id=?", state, f.founder.ID); err != nil {
			t.Fatal(err)
		}
	}
	f.now = f.now.Add(time.Hour)
	identity("revoked")
	projectNotices(t, f, 0)
	projectNotices(t, f, 0)
	identity("active")
	projectNotices(t, f, 0)
	if msg := projectNotices(t, f, 1)[0]; !strings.Contains(msg.Body, task.ID) {
		t.Fatal("unrelated project notice", msg)
	}
	for range 4 {
		projectNotices(t, f, 1)
	}
}

func TestProjectHealthAggregateFounderOnlyAndRearm(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	verify := func(task domain.Task) {
		f.change(t, f.founder.ID, task.ID, "verify", func(r *domain.TaskChange) {
			r.SpecGeneration, r.ResultGeneration, r.Decision = task.SpecGeneration, task.ResultGeneration, "accept"
		})
	}
	a, b := completedAdhoc(t, f), completedAdhoc(t, f)
	f.now = f.now.Add(30*time.Minute - time.Second)
	projectNotices(t, f, 0)
	f.now = f.now.Add(time.Second)
	publishHealth(t, f.s, f.worker.ID, observedHealth(f.now.Unix()))
	publishHealth(t, f.s, f.other.ID, observedHealth(f.now.Unix()))
	sweepHealth(t, f.s)
	notice := projectNotices(t, f, 1)[0]
	if notice.Origin != "service" || notice.Kind != "health" || !domain.IsHealthMessageID(notice.ID) ||
		notice.ResponseRequest || !notice.Urgent || !strings.Contains(notice.Body, domain.AdhocProjectID) ||
		(!strings.Contains(notice.Body, a.ID) && !strings.Contains(notice.Body, b.ID)) || strings.Contains(notice.Body, "Private") {
		t.Fatal("incorrect project health notice", notice)
	}
	for _, actor := range []string{f.worker.ID, f.other.ID} {
		_, err := f.s.Message(ctx, actor, notice.ID)
		assertCode(t, err, domain.Denied)
	}
	if _, err := f.s.ReceiveMessage(ctx, f.founder.ID, notice.ID, domain.MessageReceipt{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: notice.Revision}, State: "handled",
	}); err != nil {
		t.Fatal(err)
	}
	verify(a)
	path := f.s.dbPath
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := OpenWithFiles(ctx, path, FileStoreOptions{Permissions: f.fileACL})
	if err != nil {
		t.Fatal(err)
	}
	f.s = store
	f.s.now = func() time.Time { return f.now }
	f.now = f.now.Add(time.Hour)
	projectNotices(t, f, 1)
	verify(b)
	projectNotices(t, f, 1)
	completedAdhoc(t, f)
	f.now = f.now.Add(30 * time.Minute)
	projectNotices(t, f, 2)
}

func TestProjectHealthDelegateFirstAndNoInterruption(t *testing.T) {
	f := newFixture(t)
	task, _ := verificationFixture(t, f)
	f.now = f.now.Add(30 * time.Minute)
	publishHealth(t, f.s, f.other.ID, observedHealth(f.now.Unix()+8*3600))
	projectNotices(t, f, 0)
	f.now = f.now.Add(30 * time.Minute)
	busy := observedHealth(f.now.Unix() + 8*3600)
	busy.Sequence, busy.Phase, busy.ActionKind, busy.ActionID = 2, "invoking", "task", task.ID
	busy.DeadlineAt = busy.ObservedAt + 200
	publishHealth(t, f.s, f.other.ID, busy)
	projectNotices(t, f, 0)
	f.now = f.now.Add(time.Minute)
	idle := observedHealth(f.now.Unix() + 8*3600)
	idle.Sequence = 3
	publishHealth(t, f.s, f.other.ID, idle)
	notice := projectNotices(t, f, 1)[0]
	if !strings.Contains(notice.Body, "hour") {
		t.Fatal("worker wall clock incorrectly used for grace", notice)
	}
}

func TestProjectHealthReviewCoverageAndPauses(t *testing.T) {
	for _, mode := range []string{"no-report", "self", "named", "paused-worker", "paused-delegate", "open-question"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			ctx := t.Context()
			task := f.ready(t)
			if mode == "named" {
				task = f.change(t, f.founder.ID, task.ID, "policy", func(r *domain.TaskChange) {
					r.Policy = &domain.ApprovalPolicy{RequiredActors: []string{f.founder.ID}}
				})
				f.change(t, f.founder.ID, task.ID, "approve", func(r *domain.TaskChange) { r.SpecGeneration = task.SpecGeneration })
				task = f.change(t, f.worker.ID, task.ID, "clarity", func(r *domain.TaskChange) { r.SpecGeneration = task.SpecGeneration })
			}
			if _, err := f.s.Report(ctx, f.worker.ID, task.ID, claimForVerificationPolicy(t, f, task)); err != nil {
				t.Fatal(err)
			}
			delegate := f.other
			if mode == "self" {
				delegate = f.worker
			}
			_, err := f.s.Delegate(ctx, f.founder.ID, task.ProjectID, domain.GrantRequest{
				Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: 1}, AgentID: delegate.ID,
			})
			if err != nil {
				t.Fatal(err)
			}
			want := 1
			switch mode {
			case "paused-worker", "paused-delegate":
				a := f.worker
				if mode == "paused-delegate" {
					a = f.other
				}
				_, err := f.s.SetMode(ctx, f.founder.ID, a.ID, domain.ModeRequest{
					Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: a.Revision},
					Mode:    "manual", Reason: "Intentional pause",
				})
				if err != nil {
					t.Fatal(err)
				}
				want = 0
			case "open-question":
				postDiscussion(t, f, task.ID, f.worker.ID, "", "@{Founder} Can this be published?")
				want = 0
			}
			f.now = f.now.Add(31 * time.Minute)
			if mode != "no-report" {
				publishHealth(t, f.s, delegate.ID, observedHealth(f.now.Unix()))
			}
			projectNotices(t, f, want)
			if want == 0 {
				f.now = f.now.Add(time.Hour)
				projectNotices(t, f, 0)
			}
		})
	}
}

func TestProjectHealthRoutineWaitAndTaskStates(t *testing.T) {
	p := domain.Project{Epoch: 1}
	now := int64(5000)
	ready := &domain.Approval{SpecGeneration: 1, ProjectEpoch: 1}
	for _, tc := range []struct {
		task domain.Task
		duty string
	}{
		{domain.Task{Status: domain.Todo, SpecGeneration: 1, AssigneeID: "worker", Readiness: ready}, "execution"},
		{domain.Task{Status: domain.Todo, AssigneeID: "worker", Repetitive: true, Recurrence: &domain.RecurrenceRule{}}, "readiness"},
		{domain.Task{Status: domain.Backlogged, AssigneeID: "worker"}, "assigned backlog"},
		{domain.Task{Status: domain.Backlogged}, ""},
		{domain.Task{Status: domain.Paused}, ""},
		{domain.Task{Status: domain.Paused, Waiting: &domain.Waiting{Kind: "retry"}}, "retry inspection"},
		{domain.Task{Status: domain.Paused, Waiting: &domain.Waiting{Kind: "retry"}, NextAttemptAt: now + 1}, ""},
		{domain.Task{Status: domain.Paused, Waiting: &domain.Waiting{Kind: "direction"}}, ""},
		{domain.Task{Status: domain.Completed, Result: &domain.Result{}, Waiting: &domain.Waiting{Kind: "verification", QuestionIDs: []string{"question"}}}, ""},
		{domain.Task{Status: domain.Todo, AssigneeID: "worker", SpecGeneration: 1, Readiness: ready, Repetitive: true, Recurrence: &domain.RecurrenceRule{}}, ""},
		{domain.Task{Status: domain.Todo, Repetitive: true}, ""},
		{domain.Task{Status: domain.Todo, Repetitive: true, Recurrence: &domain.RecurrenceRule{Paused: true}}, ""},
		{domain.Task{Status: domain.Completed, ActiveRun: &domain.ActiveRun{}, Result: &domain.Result{}}, ""},
	} {
		if got := projectDuty(tc.task, p, now); got != tc.duty {
			t.Errorf("%+v got %q, want %q", tc.task, got, tc.duty)
		}
	}
}
