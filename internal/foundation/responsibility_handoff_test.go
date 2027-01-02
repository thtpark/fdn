package foundation

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func handoffRequest(t *testing.T, f *fixture, tasks ...domain.Task) domain.ResponsibilityRequest {
	t.Helper()
	ctx := t.Context()
	project, err := f.s.Project(ctx, f.founder.ID, tasks[0].ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	req := responsibilityInput(f, project.ID)
	req.Title, req.Instructions = "Check outstanding work", "Identify issues that require action."
	item, err := f.s.SetResponsibility(ctx, f.founder.ID, req)
	if err != nil {
		t.Fatal(err)
	}
	req.ID, req.OwnerID, req.Command = item.ID, f.other.ID, op()
	req.ExpectedRevision, req.Reason = item.Revision, "Transfer responsibility for the unfinished work"
	req.Handoff = &domain.ResponsibilityHandoffRequest{ProjectEpoch: project.Epoch, FromOwnerID: item.OwnerID}
	for _, task := range tasks {
		req.Handoff.Tasks = append(req.Handoff.Tasks, domain.ResponsibilityHandoffTask{
			TaskID: task.ID, ExpectedRevision: task.Revision,
		})
	}
	return req
}

func checkHandoffItem(t *testing.T, r domain.Responsibility, task domain.Task) {
	t.Helper()
	if r.Handoff == nil {
		t.Fatal("missing handoff")
	}
	count := 0
	for _, item := range r.Handoff.Tasks {
		if item.TaskID == task.ID {
			count++
			if item.Revision != task.Revision || item.Disposition == "" {
				t.Fatalf("missing disposition or wrong revision for %s: %+v", task.ID, item)
			}
		}
	}
	if count != 1 {
		t.Fatalf("got %d handoff items for %s, want one", count, task.ID)
	}
}

func TestResponsibilityHandoffAssignmentAndReplay(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	project, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{Command: op(), Name: "Inventory"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := f.s.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
		Command: op(), ProjectID: project.ID, Title: "Count stock", Description: "Reconcile stock",
		AcceptanceCriteria: "Record counts", Coordination: &domain.TaskCoordination{
			OwnerID: f.worker.ID, EscalateAfterMinutes: 90, EscalateTo: f.founder.ID,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	task = f.change(t, f.founder.ID, task.ID, "assign", func(c *domain.TaskChange) { c.AgentID = f.worker.ID })
	task = f.change(t, f.founder.ID, task.ID, "status", func(c *domain.TaskChange) { c.Status = domain.Todo })
	task = f.change(t, f.founder.ID, task.ID, "approve", func(c *domain.TaskChange) { c.SpecGeneration = task.SpecGeneration })
	req := handoffRequest(t, f, task)
	req.Handoff.Tasks[0].MoveAssignment = true
	f.now = f.now.Add(time.Hour)
	item, err := f.s.SetResponsibility(ctx, f.founder.ID, req)
	if err != nil || item.OwnerID != f.other.ID {
		t.Fatal(item, err)
	}
	moved := readCoordinated(t, f, task.ID)
	if moved.AssigneeID != f.other.ID || moved.Coordination == nil || moved.Coordination.OwnerID != f.other.ID ||
		moved.Coordination.EscalateAfterMinutes != 90 || moved.Coordination.EscalateTo != f.founder.ID ||
		moved.CoordinationSince != task.CoordinationSince ||
		moved.SpecGeneration != task.SpecGeneration+1 || moved.Readiness != nil || moved.Clarity != nil ||
		moved.Status != domain.Todo || moved.ActiveRun != nil {
		t.Fatal("assignment must preserve escalation policy and require fresh readiness", moved)
	}
	checkHandoffItem(t, item, moved)
	again, err := f.s.SetResponsibility(ctx, f.founder.ID, req)
	if err != nil || again.Revision != item.Revision || !reflect.DeepEqual(again.Handoff, item.Handoff) {
		t.Fatal("lost acknowledgement must not repeat the transfer", again, err)
	}
	req.Handoff.Tasks[0].MoveAssignment = false
	_, err = f.s.SetResponsibility(ctx, f.founder.ID, req)
	assertCode(t, err, domain.Conflict)
	if current := readCoordinated(t, f, task.ID); current.Revision != moved.Revision {
		t.Fatal("replay rewrote the task", current)
	}
	notices := healthMessages(t, f.s, f.other.ID, f.other.ID)
	if len(notices) != 1 || notices[0].ResponseRequest || !strings.Contains(notices[0].Body, moved.ID) ||
		!strings.Contains(notices[0].Body, item.ID) || strings.Contains(notices[0].Body, task.Description) {
		t.Fatal("expected one scoped service notice without task content", notices)
	}
	_, err = f.s.Message(ctx, f.worker.ID, notices[0].ID)
	assertCode(t, err, domain.Denied)
}

func TestResponsibilityHandoffOnCreationKeepsOlderWorkVisible(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	task := f.ready(t)
	project, err := f.s.Project(ctx, f.founder.ID, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	req := responsibilityInput(f, task.ProjectID)
	req.OwnerID = f.other.ID
	req.Handoff = &domain.ResponsibilityHandoffRequest{
		FromOwnerID: f.worker.ID, ProjectEpoch: project.Epoch,
		Tasks: []domain.ResponsibilityHandoffTask{{TaskID: task.ID, ExpectedRevision: task.Revision}},
	}
	item, err := f.s.SetResponsibility(ctx, f.founder.ID, req)
	if err != nil {
		t.Fatal(err)
	}
	moved := readCoordinated(t, f, task.ID)
	checkHandoffItem(t, item, moved)
	if moved.Coordination == nil || moved.Coordination.OwnerID != f.other.ID || moved.AssigneeID != f.worker.ID {
		t.Fatal("creating the responsibility should transfer only the requested outcome", moved)
	}
	f.now = f.now.Add(time.Hour)
	for range 41 {
		if _, err := f.s.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
			Command: op(), ProjectID: task.ProjectID, Title: "Unrelated activity",
			Description: "Record a reading", AcceptanceCriteria: "Reading recorded",
		}); err != nil {
			t.Fatal(err)
		}
	}
	view, err := f.s.Responsibility(ctx, f.other.ID, item.ID)
	if err != nil || len(view.RecentTasks) != 40 || view.RecentTasks[0].ID != task.ID ||
		view.RecentTasks[0].Revision != moved.Revision {
		t.Fatal("older unfinished work was displaced from the bounded view", err)
	}
}

func TestResponsibilityHandoffRetainsInterruptedExecution(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	task, source := stoppedRecoveryTask(t, f)
	req := handoffRequest(t, f, task)
	req.Handoff.Tasks[0].MoveAssignment = true
	item, err := f.s.SetResponsibility(ctx, f.founder.ID, req)
	if err != nil {
		t.Fatal(err)
	}
	held := readCoordinated(t, f, task.ID)
	checkHandoffItem(t, item, held)
	if held.Coordination == nil || held.Coordination.OwnerID != f.other.ID || held.AssigneeID != f.worker.ID ||
		held.Status != domain.Paused || !held.UnsafeRetry || !reflect.DeepEqual(held.Waiting, task.Waiting) ||
		held.SpecGeneration != task.SpecGeneration || !reflect.DeepEqual(held.Readiness, task.Readiness) ||
		held.WorkspaceRef != task.WorkspaceRef || held.LastRunID != source.ID || held.RetryApproval != nil ||
		held.Attempts != task.Attempts || held.Failures != task.Failures || held.RecoveryAttempts != task.RecoveryAttempts {
		t.Fatal("outcome ownership must not move the interrupted run or weaken its holds", held)
	}
	_, err = f.s.Claim(ctx, f.other.ID, task.ID, recoveryClaim(held, source, domain.NewToken()))
	assertCode(t, err, domain.Denied)
	if _, err := f.s.Claim(ctx, f.worker.ID, task.ID, recoveryClaim(held, source, domain.NewToken())); err != nil {
		t.Fatal("original worker lost its ability to inspect the interrupted run", err)
	}
}

func TestResponsibilityHandoffDoesNotInterruptActiveWork(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	task := f.ready(t)
	report := claimForVerificationPolicy(t, f, task)
	active := readCoordinated(t, f, task.ID)
	req := handoffRequest(t, f, active)
	req.Handoff.Tasks[0].MoveAssignment = true
	item, err := f.s.SetResponsibility(ctx, f.founder.ID, req)
	if err != nil {
		t.Fatal(err)
	}
	checkHandoffItem(t, item, active)
	if got := readCoordinated(t, f, task.ID); !reflect.DeepEqual(got, active) {
		t.Fatal("standing assignment change altered the active run", got)
	}
	out, err := f.s.Report(ctx, f.worker.ID, task.ID, report)
	if err != nil || !out.Accepted || out.Stale || out.Task.Status != domain.Completed {
		t.Fatal("original worker could not report the active run", out, err)
	}
}

func TestResponsibilityHandoffRejectsPartialOrStaleTransfers(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	first := f.ready(t)
	second, err := f.s.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
		Command: op(), ProjectID: first.ProjectID, Title: "Second task",
		Coordination: &domain.TaskCoordination{OwnerID: f.worker.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{Command: op(), Name: "Unrelated"})
	if err != nil {
		t.Fatal(err)
	}
	outside, err := f.s.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
		Command: op(), ProjectID: foreign.ID, Title: "Other project",
		Coordination: &domain.TaskCoordination{OwnerID: f.worker.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := handoffRequest(t, f, first, second)
	for _, tc := range []struct {
		name   string
		actor  string
		change func(*domain.ResponsibilityHandoffRequest)
		code   domain.Code
	}{
		{"observer cannot transfer", f.worker.ID, func(h *domain.ResponsibilityHandoffRequest) {}, domain.Denied},
		{"stale owner", f.founder.ID, func(h *domain.ResponsibilityHandoffRequest) { h.FromOwnerID = f.founder.ID }, domain.Conflict},
		{"stale project", f.founder.ID, func(h *domain.ResponsibilityHandoffRequest) { h.ProjectEpoch++ }, domain.Conflict},
		{"stale second task", f.founder.ID, func(h *domain.ResponsibilityHandoffRequest) { h.Tasks[1].ExpectedRevision++ }, domain.Conflict},
		{"cross project", f.founder.ID, func(h *domain.ResponsibilityHandoffRequest) { h.Tasks[1].TaskID = outside.ID }, domain.Invalid},
		{"duplicate", f.founder.ID, func(h *domain.ResponsibilityHandoffRequest) { h.Tasks[1] = h.Tasks[0] }, domain.Invalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempt, handoff := req, *req.Handoff
			handoff.Tasks = append([]domain.ResponsibilityHandoffTask(nil), handoff.Tasks...)
			tc.change(&handoff)
			attempt.Handoff, attempt.OperationID = &handoff, op().OperationID
			_, err := f.s.SetResponsibility(ctx, tc.actor, attempt)
			assertCode(t, err, tc.code)
			current, err := f.s.Responsibility(ctx, f.founder.ID, req.ID)
			if err != nil || current.Revision != req.ExpectedRevision || current.OwnerID != f.worker.ID {
				t.Fatal("invalid transfer changed responsibility", current, err)
			}
			for _, task := range []domain.Task{first, second, outside} {
				if got := readCoordinated(t, f, task.ID); got.Revision != task.Revision {
					t.Fatal("part of an invalid transfer was committed", got)
				}
			}
			if got := healthMessages(t, f.s, f.other.ID, f.other.ID); len(got) != 0 {
				t.Fatal("invalid transfer notified a new owner", got)
			}
		})
	}
}

func TestResponsibilityHandoffObservationsAreForReviewOnly(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	task := f.ready(t)
	req := handoffRequest(t, f, task)
	plan := req.Handoff
	req.Handoff = nil
	item, err := f.s.Responsibility(ctx, f.worker.ID, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		report := responsibilityCheck(item, "attention")
		if i == 0 {
			report.TaskID = task.ID
		} else {
			report.Draft = &domain.ResponsibilityDraft{Title: "Check counts", Description: "Investigate a mismatch", AcceptanceCriteria: "Report findings"}
		}
		item, err = f.s.ReportResponsibility(ctx, f.worker.ID, req.ID, report)
		if err != nil {
			t.Fatal(err)
		}
		f.now = f.now.Add(time.Hour)
	}
	draft := readCoordinated(t, f, item.LastTaskID)
	req.ExpectedRevision = item.Revision
	updated, err := f.s.SetResponsibility(ctx, f.founder.ID, req)
	if err != nil {
		t.Fatal(err)
	}
	for _, original := range []domain.Task{task, draft} {
		checkHandoffItem(t, updated, original)
		if got := readCoordinated(t, f, original.ID); !reflect.DeepEqual(got, original) {
			t.Fatal("a check cannot authorize an assignment change", got)
		}
	}

	// The Founder can reconcile old work even after transferring the check.
	req.Command, req.ExpectedRevision, req.Handoff = op(), updated.Revision, plan
	reconciled, err := f.s.SetResponsibility(ctx, f.founder.ID, req)
	if err != nil {
		t.Fatal(err)
	}
	got := readCoordinated(t, f, task.ID)
	checkHandoffItem(t, reconciled, got)
	if got.Coordination == nil || got.Coordination.OwnerID != f.other.ID || got.AssigneeID != f.worker.ID ||
		got.WorkspaceRef != task.WorkspaceRef || got.SpecGeneration != task.SpecGeneration || !reflect.DeepEqual(got.Readiness, task.Readiness) {
		t.Fatal("outcome-only transfer changed the work assignment or its authority", got)
	}
}
