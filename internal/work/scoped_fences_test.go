package work

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
)

func TestHeldQueueWithRetainedAttentionAndResearch(t *testing.T) {
	f := sharedAuthorityFixture(t)
	ctx := context.Background()
	f.task.ActiveRun = nil
	f.task.Status = domain.Backlogged
	source := domain.Entry{ID: "comment_held", Generation: 1, TaskID: f.task.ID, Kind: "comment", AuthorID: "agent_founder", Body: "What changed?"}
	item := domain.Attention{EntryID: source.ID, TaskID: f.task.ID, Generation: 1}
	var tasks []domain.Task
	for i := range 22 {
		task := f.task
		task.ID = fmt.Sprintf("task_wait_%d", i)
		task.Status = domain.Paused
		task.Waiting = &domain.Waiting{Kind: "retry"}
		task.UnsafeRetry, task.Failures, task.RetryPolicy.MaxRetries = true, 2, 1
		task.LastRunID = fmt.Sprintf("run_spent_%d", i)
		tasks = append(tasks, task)
	}
	f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/v1/tasks":
			switch r.URL.Query().Get("status") {
			case "paused":
				return f.response(domain.Page[domain.Task]{Items: tasks}, nil)
			case "backlogged":
				return f.response(domain.Page[domain.Task]{Items: []domain.Task{f.task}}, nil)
			}
		case "/v1/attention":
			return f.response(domain.Page[domain.Attention]{Items: []domain.Attention{item}}, nil)
		case api.Path("entries", source.ID):
			return f.response(source, nil)
		case api.Path("tasks", f.task.ID, "entries"):
			if r.Method != http.MethodGet {
				t.Fatal("unexpected reply")
			}
			return f.response(domain.Page[domain.Entry]{Items: []domain.Entry{source}}, nil)
		}
		return f.RoundTrip(r)
	})
	var expired []PermissionRequest
	var blocks []TextResponseBlock
	for _, phase := range []string{"attention", "research"} {
		launch, err := f.engine.launch(ctx, phase, &f.task)
		if err != nil {
			t.Fatal(err)
		}
		if phase == "attention" {
			launch.Attention = &item
		}
		hash := textActionHash(launch)
		b := TextResponseBlock{Version: textResponseFormat, ActionHash: hash, JournalID: "invocation_" + phase, Phase: phase, TaskID: f.task.ID, State: "blocked", CreatedAt: 1}
		if phase == "research" {
			b.Failure = "interrupted"
			if err := f.engine.State.SaveJournal(ctx, local.Journal{ID: b.JournalID, Kind: phase, State: "text-failed", TextActionHash: hash}); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.engine.State.Put(ctx, "text-response:"+hash, b); err != nil {
			t.Fatal(err)
		}
		blocks = append(blocks, b)
		expired = append(expired, PermissionRequest{ID: "request_" + phase, ProjectID: f.project.ID, TaskID: f.task.ID, ActionKey: "text-response:" + b.JournalID, Requirement: "provider-response", State: "expired", CreatedAt: 1, ExpiresAt: 2})
	}
	if err := f.engine.State.Put(ctx, permissionKey, expired); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		st, err := f.engine.Step(ctx, false)
		if err != nil || st.State != "blocked" || len(st.Blockers) != 22 {
			t.Fatalf("lost task holds: %v, %v, %d", err, st.State, len(st.Blockers))
		}
		h := st.Health
		if h == nil || h.Phase != "idle" || h.Activity != "task-readiness" || st.ActivityText != "Idle with 22 tasks on hold" || h.ActionKind != "" || h.TaskID != "" || h.Blocker != "" || h.BlockedSinceAt != 0 || h.JournalID != "" || h.LastProgressAt != 0 {
			t.Fatalf("scoped waits became an outage: %+v", h)
		}
		if f.executor.checks.Load() != 0 || f.executor.invocations.Load() != 0 {
			t.Fatal("ineligible source triggered a provider probe or invocation")
		}
		for _, b := range blocks {
			var actual TextResponseBlock
			if ok, err := f.engine.State.Get(ctx, "text-response:"+b.ActionHash, &actual); err != nil || !ok || actual != b {
				t.Fatal("changed retained evidence", err)
			}
		}
	}
	m := domain.Message{ID: "message_independent", Revision: 1, SenderID: "agent_founder", RecipientID: f.me.ID, Kind: "direct", State: "pending", ResponseRequest: true}
	f.messages[m.ID] = m
	st, err := f.engine.Step(ctx, false)
	if err != nil || st.State != "message" || f.messages[m.ID].State != "handled" || f.executor.invocations.Load() != 1 {
		t.Fatal("unrelated message stalled", st.State, err)
	}
}
