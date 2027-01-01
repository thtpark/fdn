package foundation

import (
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func TestRecoveryNoticeRespectsIndependentCoverageAndExistingTimers(t *testing.T) {
	for _, mode := range []string{"paused-worker", "paused-delegate", "open-question", "named-reviewer", "explicit-timer", "revoked-owner"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f := newFixture(t)
			task, _ := stoppedRecoveryTask(t, f)
			p := noteDelegate(t, f, task.ProjectID)
			if _, err := f.s.db.ExecContext(ctx, `UPDATE tasks SET data=json_set(data,'$.recovery_attempts',?) WHERE id=?`, domain.MaxTaskRecoveries, task.ID); err != nil {
				t.Fatal(err)
			}
			want := 0
			switch mode {
			case "paused-worker", "paused-delegate":
				a := f.worker
				if mode == "paused-delegate" {
					a = f.other
				}
				if _, err := f.s.SetMode(ctx, f.founder.ID, a.ID, domain.ModeRequest{
					Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: a.Revision},
					Mode:    "manual", Reason: "Intentional pause",
				}); err != nil {
					t.Fatal(err)
				}
			case "open-question":
				postDiscussion(t, f, task.ID, f.worker.ID, "", "@{Founder} Is this in scope?")
			case "named-reviewer":
				if _, err := f.s.db.ExecContext(ctx, `UPDATE tasks SET data=json_set(data,'$.policy.required_actors',json_array(?)) WHERE id=?`, f.founder.ID, task.ID); err != nil {
					t.Fatal(err)
				}
				want = 1
			case "explicit-timer":
				f.change(t, f.founder.ID, task.ID, "coordinate", func(r *domain.TaskChange) {
					r.Coordination = &domain.TaskCoordination{EscalateAfterMinutes: 120, EscalateTo: f.founder.ID}
				})
			case "revoked-owner":
				f.change(t, f.founder.ID, task.ID, "coordinate", func(r *domain.TaskChange) {
					r.Coordination = &domain.TaskCoordination{OwnerID: f.other.ID}
				})
				if _, err := f.s.Delegate(ctx, f.founder.ID, p.ID, domain.GrantRequest{
					Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: p.Revision},
					AgentID: f.other.ID, Revoke: true,
				}); err != nil {
					t.Fatal(err)
				}
				want = 1
			}
			f.now = f.now.Add(31 * time.Minute)
			publishHealth(t, f.s, f.other.ID, observedHealth(f.now.Unix()))
			for range 2 {
				projectNotices(t, f, want)
			}
			if msgs := healthMessages(t, f.s, f.other.ID, f.other.ID); len(msgs) != 0 {
				t.Fatal("unwanted recovery notice", msgs)
			}
		})
	}
}

func TestExhaustedRecoveryRoutesOnePrivateBatchWithoutChangingHolds(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t)
	task, _ := stoppedRecoveryTask(t, f)
	p := noteDelegate(t, f, task.ProjectID)
	// Model a retained project with both kinds of exhausted budget. Neither
	// fixture is allowed to rely on how a provider described the failure.
	if _, err := f.s.db.ExecContext(ctx, `UPDATE tasks SET data=json_set(data,'$.recovery_attempts',?) WHERE id=?`, domain.MaxTaskRecoveries, task.ID); err != nil {
		t.Fatal(err)
	}
	second := domain.NewID("task")
	if _, err := f.s.db.ExecContext(ctx, `INSERT INTO tasks(id,data,project_id,assignee_id,status,priority,archived)
SELECT ?,json_set(data,'$.id',?,'$.recovery_attempts',0,'$.failures',4),project_id,assignee_id,status,priority,archived FROM tasks WHERE id=?`, second, second, task.ID); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(5*time.Minute - time.Second)
	publishHealth(t, f.s, f.other.ID, observedHealth(f.now.Unix()))
	projectNotices(t, f, 0)
	if msgs := healthMessages(t, f.s, f.other.ID, f.other.ID); len(msgs) != 0 {
		t.Fatal("not yet due", msgs)
	}
	f.now = f.now.Add(time.Second)
	for range 3 {
		projectNotices(t, f, 0)
	}
	msgs := healthMessages(t, f.s, f.other.ID, f.other.ID)
	if len(msgs) != 1 || !strings.Contains(msgs[0].Body, task.ID) || !strings.Contains(msgs[0].Body, second) || strings.Contains(msgs[0].Body, task.Title) || strings.Contains(msgs[0].Body, task.Waiting.Reason) || msgs[0].ResponseRequest {
		t.Fatal("expected a single private action summary with no raw evidence", msgs)
	}
	current, err := get[domain.Task](ctx, f.s.db, "tasks", task.ID)
	if err != nil || current.Revision != task.Revision || current.Status != domain.Paused || !current.UnsafeRetry || current.RecoveryAttempts != domain.MaxTaskRecoveries || current.RetryApproval != nil {
		t.Fatal("notice changed the task", current, err)
	}
	inspection, err := f.s.CreateTask(ctx, f.other.ID, domain.TaskRequest{ProjectID: p.ID, ManagementKey: domain.HoldKey(p, current), Command: domain.Command{OperationID: domain.NewID("review"), ExpectedRevision: p.Revision}})
	if err != nil || !strings.Contains(inspection.Description, "budget is exhausted") || !strings.Contains(inspection.Description, "unfinished work") || inspection.RelatedTaskID != task.ID {
		t.Fatal("wrong inspection scope", inspection, err)
	}
	// Unrelated updates cannot trigger a repeat. A new source must.
	if _, err := f.s.db.ExecContext(ctx, `UPDATE tasks SET data=json_set(data,'$.revision',555,'$.updated_at',?) WHERE id=?`, f.now.Unix(), second); err != nil {
		t.Fatal(err)
	}
	projectNotices(t, f, 0)
	if _, err := f.s.db.ExecContext(ctx, `UPDATE tasks SET data=json_set(data,'$.last_run_id','run_new') WHERE id=?`, second); err != nil {
		t.Fatal(err)
	}
	projectNotices(t, f, 0)
	msgs = healthMessages(t, f.s, f.other.ID, f.other.ID)
	if len(msgs) != 2 || strings.Count(msgs[0].Body+msgs[1].Body, task.ID) != 1 || strings.Count(msgs[0].Body+msgs[1].Body, second) != 2 {
		t.Fatal("wrong hold identity", msgs)
	}
	f.change(t, f.founder.ID, task.ID, "coordinate", func(r *domain.TaskChange) {
		r.Coordination = &domain.TaskCoordination{OwnerID: f.other.ID}
	})
	for range 2 {
		projectNotices(t, f, 0)
	}
	if len(healthMessages(t, f.s, f.other.ID, f.other.ID)) != 3 {
		t.Fatal("outcome ownership changed without exactly one new notice")
	}
}

func TestRecoveryNoticeRequiresCurrentInspectionAndHonorsCoverage(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t)
	task, source := stoppedRecoveryTask(t, f)
	token := domain.NewToken()
	run, err := f.s.Claim(ctx, f.worker.ID, task.ID, recoveryClaim(task, source, token))
	if err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(90 * time.Minute)
	projectNotices(t, f, 0) // No escalation of an active inspection.
	_, err = f.s.Report(ctx, f.worker.ID, task.ID, domain.ReportRequest{Command: op(), RunID: run.ID, Token: token, SpecGeneration: task.SpecGeneration, Outcome: "paused", Summary: "Retained effect is unknown.", Checkpoint: "invocation_recovery", Evidence: []string{"sensitive detail"}})
	if err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(6 * time.Minute)
	projectNotices(t, f, 0) // Allow coverage grace before a Founder fallback.
	noteDelegate(t, f, task.ProjectID)
	publishHealth(t, f.s, f.other.ID, observedHealth(f.now.Unix()))
	update := func(field string, v any) {
		t.Helper()
		if _, err := f.s.db.ExecContext(ctx, `UPDATE tasks SET data=json_set(data,?,?) WHERE id=?`, "$."+field, v, task.ID); err != nil {
			t.Fatal(err)
		}
	}
	update("last_run_id", "run_other")
	projectNotices(t, f, 0)
	update("last_run_id", source.ID)
	update("next_attempt_at", f.now.Unix()+1)
	projectNotices(t, f, 0)
	if msgs := healthMessages(t, f.s, f.other.ID, f.other.ID); len(msgs) != 0 {
		t.Fatal("wrong source or early", msgs)
	}
	f.now = f.now.Add(time.Second)
	projectNotices(t, f, 0)
	if msgs := healthMessages(t, f.s, f.other.ID, f.other.ID); len(msgs) != 1 || strings.Contains(msgs[0].Body, "sensitive detail") {
		t.Fatal(msgs)
	}
	f.now = f.now.Add(31 * time.Minute)
	for range 2 {
		msg := projectNotices(t, f, 1)[0]
		if !strings.Contains(msg.Body, "Automatic recovery needs review") {
			t.Fatal(msg)
		}
	}
}
