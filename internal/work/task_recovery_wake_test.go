package work

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
)

type recoverySelectionFixture struct{ selectionExecutor }

func TestManageProjectRecoveryQueuePrioritizesExhaustedWithoutDuplicates(t *testing.T) {
	f := newPushFixture(t)
	e := f.engine
	now := e.Now()
	e.Now = func() time.Time { return now }
	due := &workDeadline{}
	ctx := context.WithValue(t.Context(), workDeadlineContext{}, due)
	first := domain.Task{ID: "task_first", AssigneeID: "agent_worker", ProjectID: f.project.ID, Status: domain.Paused, UnsafeRetry: true,
		LastRunID: "run_first", Waiting: &domain.Waiting{Kind: "retry", Since: now.Add(-time.Hour).Unix()}}
	spent := first
	spent.ID, spent.LastRunID, spent.RecoveryAttempts = "task_spent", "run_second", domain.MaxTaskRecoveries
	var requested []string
	e.Client.HTTP.Transport = pushRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case req.URL.Path == "/v1/projects":
			return f.response([]domain.Project{f.project}, nil)
		case req.URL.Path == "/v1/tasks" && req.Method == http.MethodPost:
			var r domain.TaskRequest
			if err := json.NewDecoder(req.Body).Decode(&r); err != nil {
				t.Fatal(err)
			}
			requested = append(requested, r.ManagementKey)
			return f.response(domain.Task{ID: domain.NewID("task"), ProjectID: f.project.ID, ManagementKey: r.ManagementKey}, nil)
		case req.URL.Path == "/v1/tasks" && req.URL.Query().Get("status") == string(domain.Paused):
			return f.response(domain.Page[domain.Task]{Items: []domain.Task{first, spent}}, nil)
		}
		return f.RoundTrip(req)
	})
	wait := domain.Task{ManagementKey: "pending", Status: domain.Todo, UpdatedAt: now.Unix()}
	if id, err := e.manageProject(ctx, f.me, []domain.Task{wait}); err != nil || id != "" || due.at.IsZero() {
		t.Fatal("pending inspection did not schedule the next scan", id, err, due.at)
	}
	for range 3 {
		now = now.Add(time.Minute)
		if _, err := e.manageProject(ctx, f.me, nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(requested) != 2 || requested[0] != domain.HoldKey(f.project, spent) || requested[1] != domain.HoldKey(f.project, first) {
		t.Fatal("wrong inspection order or repeated hold", requested)
	}
}

func (*recoverySelectionFixture) InstalledProviders() []string { return []string{"another-provider"} }

func TestRecoveryProviderOutageDefersOnlyAffectedTask(t *testing.T) {
	f := newPushFixture(t)
	e := f.engine
	x := &recoverySelectionFixture{}
	x.err = domain.Fail(domain.Provider, "private failure")
	e.Executor = x
	due := &workDeadline{}
	ctx := context.WithValue(t.Context(), workDeadlineContext{}, due)
	launch := Launch{Phase: domain.RecoveryRun, Task: &f.task, Recovery: &TaskRecoveryContext{SourceRun: domain.Run{Provider: "original-provider"}}}
	if _, _, err := e.selected(ctx, e.Config, launch); domain.AsFault(err).Code != domain.Prerequisite || due.at.IsZero() || strings.Contains(err.Error(), "private failure") {
		t.Fatal("recovery outage blocked unrelated work or leaked private data", err, due.at)
	}
	if len(x.names) != 1 || x.names[0] != "original-provider" || f.task.Provider != "" {
		t.Fatal(x.names, f.task.Provider)
	}
	x.err = nil
	health, _, err := e.selected(ctx, e.Config, Launch{Task: &domain.Task{Provider: "available-provider"}, Phase: domain.ExecutionRun})
	if err != nil || health.Provider != "available-provider" {
		t.Fatal(health, err)
	}
}

func TestSettledInterruptionSchedulesScanWithoutNewFeedEvent(t *testing.T) {
	for _, state := range []string{"failed", "stopped", "stale", "completed"} {
		t.Run(state, func(t *testing.T) {
			f := newPushFixture(t)
			e := f.engine
			schedule := &workDeadline{}
			ctx := context.WithValue(t.Context(), workDeadlineContext{}, schedule)
			now := e.Now()
			e.Now = func() time.Time { return now }
			task := f.task
			request := domain.ReportRequest{Command: domain.Command{OperationID: "exact.report"}, RunID: task.ActiveRun.ID, Outcome: state}
			data, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			path := api.Path("tasks", task.ID, "report")
			if err := e.State.Enqueue(ctx, local.Outbox{OperationID: request.OperationID, Path: path, Method: http.MethodPost, Body: data}); err != nil {
				t.Fatal(err)
			}
			f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path != path {
					return f.RoundTrip(req)
				}
				return f.response(domain.ReportOutcome{Task: task, Run: domain.Run{ID: request.RunID, State: state}, Accepted: state != "stale", Stale: state == "stale"}, nil)
			})
			if err := e.flushReports(ctx); err != nil {
				t.Fatal(err)
			}
			wake := state == "failed" || state == "stopped"
			if wake != schedule.at.Equal(now) {
				t.Fatal("unexpected recovery deadline", schedule.at)
			}
			if f.executor.invocations.Load() != 0 {
				t.Fatal("inference at settlement")
			}
			// Even when the provider step failed, the new deadline survives the
			// controller's durable acknowledgement of its earlier wake.
			p, err := e.updateCheckpoint(ctx, func(p *updateCheckpoint) { p.request(updateWork) })
			if err != nil {
				t.Fatal(err)
			}
			if err := e.finishUpdateWork(ctx, p, Status{}, domain.Fail(domain.Provider, "interrupted"), schedule.at); err != nil {
				t.Fatal(err)
			}
			after, err := e.updateCheckpoint(ctx, nil)
			if err != nil || wake != (after.WorkDueAt == now.UnixNano()) || after.Work.pending() {
				t.Fatal(after, err)
			}
		})
	}
}
