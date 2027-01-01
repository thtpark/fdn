package foundation

import (
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
)

func TestWorkRequestRejectsTemplateAndUnreadyBeforeQueueing(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	task := f.ready(t)
	message := taskRequestFixtureMessage(t, f, task)
	project, err := f.s.Project(ctx, f.founder.ID, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	parent := prepareRecurringParent(t, f, project, domain.RecurrenceRule{Cadence: domain.CadenceDaily, Interval: 1, Timezone: "UTC", Hour: 9, FirstEligibleAt: f.now.Unix(), MissedPolicy: domain.MissedPolicyCatchUp, MaxCatchUp: 2, InheritReadiness: true}, f.founder.ID, nil, nil, nil)
	send := func(task domain.Task) error {
		_, err := f.s.SendMessage(ctx, f.founder.ID, domain.MessageRequest{
			Command: op(), RecipientID: f.worker.ID, Body: "Review this assignment.", Origin: "human", Kind: "request", ResponseRequest: true,
			Request: &domain.MessageAction{Kind: "work", ProjectID: task.ProjectID, TaskID: task.ID},
		})
		return err
	}
	assertCode(t, send(parent), domain.Invalid)
	f.change(t, f.founder.ID, task.ID, "withdraw", nil)
	assertCode(t, send(task), domain.Prerequisite)
	// A request sent by an older server remains recipient-owned. The sender
	// can see why it is blocked even after read acknowledgement.
	if _, err := f.s.db.ExecContext(ctx, `UPDATE messages SET data=json_set(data, '$.request.action.task_id', ?, '$.request.spec_generation', ?, '$.read_at', ?) WHERE id=?`, parent.ID, parent.SpecGeneration, f.now.Unix(), message.ID); err != nil {
		t.Fatal(err)
	}
	publishHealth(t, f.s, f.worker.ID, observedHealth(f.now.Unix()))
	if d := diagnoseHealth(t, f.s, f.founder.ID, f.worker.ID); d.PendingReplies != 1 {
		t.Fatal("queued decision not counted", d)
	}
	for _, actor := range []string{f.founder.ID, f.worker.ID} {
		d, err := f.s.MessageDiagnostics(ctx, actor, message.ID)
		if err != nil || d.State != "blocked" || d.Stage != "request" || !strings.Contains(d.NextAction, "occurrence") {
			t.Fatal(d, err)
		}
	}
	_, err = f.s.MessageDiagnostics(ctx, f.other.ID, message.ID)
	assertCode(t, err, domain.Denied)
	for _, decision := range []string{"accepted", "deferred"} {
		_, err := f.s.ReportMessageAction(ctx, f.worker.ID, message.ID, domain.MessageActionReport{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: message.Revision}, State: decision, Reason: "Requires a concrete unblocked task."})
		if decision == "accepted" {
			assertCode(t, err, domain.Prerequisite)
		} else if err != nil {
			t.Fatal(err)
		}
	}
	d, err := f.s.MessageDiagnostics(ctx, f.founder.ID, message.ID)
	if err != nil || d.State != "handled" || d.Reason != "request-deferred" {
		t.Fatal(d, err)
	}
	if d := diagnoseHealth(t, f.s, f.founder.ID, f.worker.ID); d.PendingReplies != 0 {
		t.Fatal(d)
	}
}

func TestWorkRequestDecisionResolvesOnlyItsReplyAlert(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	task := f.ready(t)
	for i := range 2 {
		var m domain.Message
		if i == 0 {
			m = taskRequestFixtureMessage(t, f, task)
		} else {
			m = requestFixtureMessage(t, f)
		}
		f.now = f.now.Add(3 * time.Minute)
		publishHealth(t, f.s, f.worker.ID, observedHealth(f.now.Unix()))
		sweepHealth(t, f.s)
		d, err := f.s.MessageDiagnostics(ctx, f.worker.ID, m.ID)
		if err != nil || d.Reason != "reply-overdue" || d.State != "blocked" {
			t.Fatal(d, err)
		}
		_, err = f.s.ReportMessageAction(ctx, f.worker.ID, m.ID, domain.MessageActionReport{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: m.Revision}, State: "accepted", Reason: "I accept."})
		if err != nil {
			t.Fatal(err)
		}
		d, err = f.s.MessageDiagnostics(ctx, f.founder.ID, m.ID)
		if err != nil || d.State != "accepted" || d.Stage != "request" {
			t.Fatal(d, err)
		}
		sweepHealth(t, f.s)
		diag := diagnoseHealth(t, f.s, f.founder.ID, f.worker.ID)
		if diag.Incident == nil || diag.Incident.State != "resolved" {
			t.Fatal("accepted request no longer owes a decision", diag)
		}
	}
}

func TestWorkSupervisionRetriesDoNotRenewProgress(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	task := f.ready(t)
	p := noteDelegate(t, f, task.ProjectID)
	r, err := f.s.SetResponsibility(ctx, f.founder.ID, responsibilityInput(f, p.ID))
	if err != nil {
		t.Fatal(err)
	}
	clock := f.now
	var sequence int64
	check := func(elapsed time.Duration, progress bool) domain.AgentDiagnostics {
		f.now = clock.Add(elapsed)
		sequence++
		h := observedHealth(f.now.Unix() + 7200)
		h.Sequence = sequence
		h.Phase, h.Blocker, h.BlockedSinceAt = "blocked", "work-prerequisite", h.ObservedAt
		h.LastProgressAt, h.StepStartedAt, h.StepFinishedAt = h.ObservedAt, h.ObservedAt, h.ObservedAt
		h.LastActionAt = clock.Unix() + 7200 - 30
		if progress {
			h.LastActionAt = h.ObservedAt
		}
		publishHealth(t, f.s, f.worker.ID, h)
		publishHealth(t, f.s, f.other.ID, observedHealth(f.now.Unix()))
		for range 2 {
			if err := f.s.sweepAgentHealth(ctx, f.worker.ID); err != nil {
				t.Fatal(err)
			}
		}
		return diagnoseHealth(t, f.s, f.founder.ID, f.worker.ID)
	}
	check(0, false)
	if d := check(5*time.Minute-time.Second, false); d.Incident != nil {
		t.Fatal(d)
	}
	d := check(5*time.Minute, false)
	if d.Incident == nil || d.Incident.Kind != "work-stalled" || d.Incident.Since != clock.Unix() {
		t.Fatal(d)
	}
	if msgs := healthMessages(t, f.s, f.other.ID, f.other.ID); len(msgs) > 0 {
		t.Fatal("premature notice")
	}
	if d2 := check(10*time.Minute, false); d2.Incident == nil || d2.Incident.ID != d.Incident.ID {
		t.Fatal(d2)
	}
	msgs := healthMessages(t, f.s, f.other.ID, f.other.ID)
	if len(msgs) != 1 || !msgs[0].Urgent || msgs[0].ResponseRequest || strings.Contains(msgs[0].Body, r.Title) || strings.Contains(msgs[0].Body, r.ID) || !strings.Contains(msgs[0].Body, p.ID) {
		t.Fatal(msgs)
	}
	path := f.s.dbPath
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	f.s, err = OpenWithFiles(ctx, path, FileStoreOptions{Permissions: f.fileACL})
	if err != nil {
		t.Fatal(err)
	}
	f.s.SetClock(func() time.Time { return f.now })
	check(19*time.Minute, false)
	if msgs := healthMessages(t, f.s, f.founder.ID, f.founder.ID); len(msgs) > 0 {
		t.Fatal("early escalation")
	}
	check(20*time.Minute, false)
	check(21*time.Minute, false)
	if len(healthMessages(t, f.s, f.founder.ID, f.founder.ID)) != 1 || len(healthMessages(t, f.s, f.other.ID, f.other.ID)) != 1 {
		t.Fatal("repeated polling duplicated or lost coverage")
	}
	if d := check(22*time.Minute, true); d.Incident != nil {
		t.Fatal("completed work did not reset supervision", d)
	}
}

func TestWorkSupervisionProtectsBoundedWorkAndStops(t *testing.T) {
	for _, kind := range []string{"invoking", "manual", "withheld", "question", "idle", "offline", "maintenance", "claimed", "stale", "report"} {
		t.Run(kind, func(t *testing.T) {
			f := newFixture(t)
			ctx := t.Context()
			task := f.ready(t)
			f.s.SetWorkSupervision(&config.WorkSupervision{InvestigateAfterSeconds: 5, NotifyAfterSeconds: 10, EscalateAfterSeconds: 20})
			if kind == "manual" {
				_, err := f.s.SetMode(ctx, f.founder.ID, f.worker.ID, domain.ModeRequest{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: f.worker.Revision}, Mode: "manual", Reason: "Operator paused"})
				if err != nil {
					t.Fatal(err)
				}
			}
			if kind == "withheld" {
				f.change(t, f.founder.ID, task.ID, "withdraw", nil)
			}
			if kind == "question" {
				postDiscussion(t, f, task.ID, f.worker.ID, "", "@{Founder} Is this ready?")
			}
			if kind == "claimed" {
				claimForVerificationPolicy(t, f, task)
			}
			for i := range 2 {
				h := observedHealth(f.now.Unix())
				switch kind {
				case "manual":
					h.Mode, h.Phase = "manual", "paused"
				case "invoking":
					h.Phase, h.ActionKind, h.ActionID, h.TaskID, h.DeadlineAt = "invoking", "task", task.ID, task.ID, h.ObservedAt+600
				case "maintenance":
					h.Phase, h.Blocker, h.BlockedSinceAt = "blocked", "maintenance", h.ObservedAt
				case "report":
					h.PendingReports = 1
				}
				if kind != "offline" && (kind != "stale" || i == 0) {
					publishHealth(t, f.s, f.worker.ID, h)
				}
				if err := f.s.sweepAgentHealth(ctx, f.worker.ID); err != nil {
					t.Fatal(err)
				}
				f.now = f.now.Add(2 * time.Minute)
			}
			msgs := healthMessages(t, f.s, f.founder.ID, f.founder.ID)
			if kind == "idle" && len(msgs) != 1 || kind != "idle" && len(msgs) != 0 {
				t.Fatal("incorrect queue detection", msgs)
			}
		})
	}
}

func TestWorkSupervisionSkipsStalledDelegateAndEscalatesOnce(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	p := noteDelegate(t, f, f.ready(t).ProjectID)
	var err error
	for _, name := range []string{"backup", "alternate"} {
		delegate := f.enroll(t, name)
		p, err = f.s.Delegate(ctx, f.founder.ID, p.ID, domain.GrantRequest{
			Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: p.Revision}, AgentID: delegate.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err = f.s.SetResponsibility(ctx, f.founder.ID, responsibilityInput(f, p.ID)); err != nil {
		t.Fatal(err)
	}
	var delegates []string
	for _, id := range p.Delegates {
		if id != f.founder.ID {
			delegates = append(delegates, id)
		}
	}
	for i := range 4 {
		h := observedHealth(f.now.Unix())
		publishHealth(t, f.s, f.worker.ID, h)
		for j, id := range delegates {
			d := h
			if j == 0 {
				d.Phase, d.Blocker, d.BlockedSinceAt = "blocked", "work-prerequisite", d.ObservedAt
			}
			publishHealth(t, f.s, id, d)
		}
		if err := f.s.sweepAgentHealth(ctx, f.worker.ID); err != nil {
			t.Fatal(err)
		}
		for j, id := range delegates {
			want := 0
			if j > 0 && i >= j {
				want = 1
			}
			if got := len(healthMessages(t, f.s, id, id)); got != want {
				t.Fatalf("stage %d, delegate %d got %d notices, want %d", i, j, got, want)
			}
		}
		f.now = f.now.Add(10 * time.Minute)
	}
	if len(healthMessages(t, f.s, f.founder.ID, f.founder.ID)) != 0 {
		t.Fatal("unnecessary escalation to Founder")
	}
}

func TestHealthControllerRetriesPreserveEpisode(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	var seq int64
	check := func(h domain.WorkerHealth) *domain.HealthIncident {
		t.Helper()
		seq++
		h.Sequence = seq
		publishHealth(t, f.s, f.worker.ID, h)
		if err := f.s.sweepAgentHealth(ctx, f.worker.ID); err != nil {
			t.Fatal(err)
		}
		d := diagnoseHealth(t, f.s, f.founder.ID, f.worker.ID)
		if d.Incident == nil {
			t.Fatal(d)
		}
		f.now = f.now.Add(30 * time.Second)
		return d.Incident
	}
	blocked := func() domain.WorkerHealth {
		h := observedHealth(f.now.Unix())
		h.Phase, h.Blocker, h.BlockedSinceAt = "blocked", "work-prerequisite", h.ObservedAt
		h.Activity, h.JournalID, h.LastProgressAt = "request", "retained-operation", h.ObservedAt
		h.Problems = []domain.HealthProblem{{Component: "controller", Code: domain.Prerequisite, FirstSeenAt: h.ObservedAt, LastSeenAt: h.ObservedAt}}
		return h
	}
	original := check(blocked())
	for i := range 32 {
		h := blocked()
		switch i % 4 {
		case 0:
			h.Problems = nil
		case 1:
			h.Problems[0].Component, h.Problems[0].Code = "heartbeat", domain.Conflict
		case 2:
			h.Phase, h.Blocker, h.BlockedSinceAt, h.Problems = "applying", "", 0, nil
		}
		if current := check(h); current.ID != original.ID || current.State != "active" {
			t.Fatal("same retry generated a new episode", i, current)
		}
	}
	if got := len(healthMessages(t, f.s, f.worker.ID, f.founder.ID)); got != 1 {
		t.Fatalf("received %d notices for the same retry", got)
	}
	completed := observedHealth(f.now.Unix())
	completed.LastActionAt = completed.ObservedAt
	if closed := check(completed); closed.ID != original.ID || closed.State != "resolved" {
		t.Fatal("completed action failed to resolve controller alert", closed)
	}
	retry := check(blocked())
	fence := blocked()
	fence.Blocker = "invocation-uncertain"
	if urgent := check(fence); urgent.ID == retry.ID || urgent.Kind != "invocation-uncertain" {
		t.Fatal("retry hid an urgent safety fence", urgent)
	}
}

func TestHealthDirectReplyOverdueWhileBlocked(t *testing.T) {
	f := newFixture(t)
	m := directHealthMessage(t, f, f.other.ID, true)
	for range 3 {
		f.now = f.now.Add(3 * time.Minute)
		h := observedHealth(f.now.Unix())
		h.Phase, h.Blocker, h.BlockedSinceAt = "blocked", "work-prerequisite", h.ObservedAt
		publishHealth(t, f.s, f.worker.ID, h)
		if err := f.s.sweepAgentHealth(t.Context(), f.worker.ID); err != nil {
			t.Fatal(err)
		}
	}
	d := diagnoseHealth(t, f.s, f.founder.ID, f.worker.ID)
	if d.Incident == nil || d.Incident.Kind != "reply-overdue" {
		t.Fatal("direct reply hidden by a blocked controller", d)
	}
	if msgs := healthMessages(t, f.s, f.worker.ID, f.founder.ID); len(msgs) != 1 || strings.Contains(msgs[0].Body, m.ID) || strings.Contains(msgs[0].Body, m.Body) {
		t.Fatal("duplicate or unredacted notice", msgs)
	}
}
