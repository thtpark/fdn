package work

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
)

func TestHeldTaskCountsUseOnlyTheMatchingCompletedLocalScan(t *testing.T) {
	f := sharedAuthorityFixture(t)
	e, ctx := f.engine, context.Background()
	st := Status{State: "blocked", Mode: "ai"}
	st.Blockers = []Blocker{{TaskID: "task_private", Reason: "private note"}, {TaskID: "task_private"}}
	check := func(want string) {
		t.Helper()
		got, err := e.Status(ctx)
		if err != nil || got.ActivityText != want {
			t.Fatalf("want %q, got %q, %v", want, got.ActivityText, err)
		}
	}
	for i := range 2 {
		if err := e.beginHealth(ctx, e.Config); err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			// Checking falls back to the public summary without the old count.
			check("Idle with tasks on hold")
		}
		if err := e.finishHealth(ctx, st, nil); err != nil {
			t.Fatal(err)
		}
		st.Health = readHealth(t, e)
		if i > 0 {
			// New health arrived before the new blocker list.
			check("Idle with tasks on hold")
		}
		if err := e.State.Put(ctx, "work-status", st); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			check("Idle with 1 task on hold")
			for j := range 10000 {
				st.Blockers = append(st.Blockers, Blocker{TaskID: fmt.Sprintf("task_private_%d", j)})
			}
		} else {
			check("Idle with 10000+ tasks on hold")
		}
		if got := domain.SummarizeActivity(*st.Health); got.Text != "Idle with tasks on hold" || got.State != "idle" {
			t.Fatal("local counts changed the public activity", got)
		}
		select {
		case <-e.statusWake:
			t.Fatal("local count caused urgent publication")
		default:
		}
	}
	if err := e.State.Put(ctx, "session-fence", map[string]bool{"active": true}); err != nil {
		t.Fatal(err)
	}
	check("Waiting for session recovery")
}

func TestTaskWaitsLeaveWorkerAvailableWithNoMisattributedAction(t *testing.T) {
	f := sharedAuthorityFixture(t)
	ctx := context.Background()
	question := f.task
	question.ActiveRun, question.Status = nil, domain.Paused
	question.Waiting = &domain.Waiting{Kind: "clarification", QuestionIDs: []string{"comment_required"}}
	exhausted := question
	exhausted.ID, exhausted.Waiting, exhausted.LastRunID = "task_spent", &domain.Waiting{Kind: "retry"}, "run_spent"
	exhausted.UnsafeRetry, exhausted.Failures, exhausted.RetryPolicy.MaxRetries = true, 4, 3
	f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/tasks" && r.URL.Query().Get("status") == "paused" {
			return f.response(domain.Page[domain.Task]{Items: []domain.Task{question, exhausted}}, nil)
		}
		return f.RoundTrip(r)
	})
	for range 2 {
		st, err := f.engine.Step(ctx, false)
		if err != nil || len(st.Blockers) != 2 || f.executor.invocations.Load() != 0 {
			t.Fatalf("lost holds or attempted a retry: %+v %v", st, err)
		}
		for _, b := range st.Blockers {
			if (b.TaskID == exhausted.ID && !strings.Contains(b.Reason, "exhausted")) || (b.TaskID == question.ID && !strings.Contains(b.Reason, "replies")) {
				t.Fatal("wrong task-specific blocker", b)
			}
		}
		h := st.Health
		if h == nil || h.Phase != "idle" || h.Blocker != "" || h.ActionID != "" || h.TaskID != "" || h.JournalID != "" || h.LastProgressAt != 0 || h.BlockedSinceAt != 0 || st.ActivityText != "Idle with 2 tasks on hold" {
			t.Fatal("task wait appeared as a worker outage or progress", h, st.ActivityText)
		}
		if err := domain.ValidateWorkerHealth(*h); err != nil {
			t.Fatal(err)
		}
	}
	if f.counts["GET "+api.Path("tasks", exhausted.ID, "entries")] != 0 || f.counts["GET "+api.Path("tasks", exhausted.ID, "runs")] != 0 {
		t.Fatal("spent budget fetched execution context")
	}
	// Neither hold should disable an unrelated response.
	m := domain.Message{ID: "message_ready", Revision: 1, SenderID: "agent_founder", RecipientID: f.me.ID, Kind: "direct", State: "pending", ResponseRequest: true}
	f.messages[m.ID] = m
	st, err := f.engine.Step(ctx, false)
	if err != nil || st.State != "message" || len(st.Blockers) != 2 || strings.Contains(st.ActivityText, "on hold") || f.messages[m.ID].State != "handled" || f.executor.invocations.Load() != 1 {
		t.Fatal("independent work stalled", st, err)
	}
}

func TestAvailableTaskScanPreservesActualBlockers(t *testing.T) {
	e, _ := healthEngine(t)
	ctx := context.Background()
	for _, blocker := range []string{"authentication-required", "provider-reply-invalid", "invocation-uncertain", "session-fence", "maintenance", "workspace-permission", "approval-required", "work-prerequisite"} {
		if err := e.beginHealth(ctx, e.Config); err != nil {
			t.Fatal(err)
		}
		if err := e.blockHealth(ctx, blocker); err != nil {
			t.Fatal(err)
		}
		if concreteStepBlocker(blocker) {
			if err := e.blockHealth(ctx, "approval-required"); err != nil {
				t.Fatal(err)
			}
		}
		if err := e.finishHealth(ctx, Status{State: "blocked", Mode: "ai", Blockers: []Blocker{{TaskID: "task_other"}}}, nil); err != nil {
			t.Fatal(err)
		}
		if h := readHealth(t, e); h.Blocker != blocker || h.Phase != "blocked" {
			t.Fatal("task wait hid safety blocker", blocker, h)
		}
	}
}

func TestFutureScheduleDoesNotBlockWorker(t *testing.T) {
	f := sharedAuthorityFixture(t)
	schedule := &workDeadline{}
	ctx := context.WithValue(context.Background(), workDeadlineContext{}, schedule)
	parent := f.task
	parent.Repetitive, parent.ActiveRun, parent.Recurrence = true, nil, &domain.RecurrenceRule{}
	parent.Clarity = &domain.Clarity{ActorID: f.me.ID, ProjectEpoch: f.project.Epoch, SpecGeneration: parent.SpecGeneration, DiscussionGeneration: parent.DiscussionGeneration}
	due := f.engine.Now().Add(time.Hour).Unix()
	f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/tasks" && r.URL.Query().Get("status") == "todo" {
			return f.response(domain.Page[domain.Task]{Items: []domain.Task{parent}}, nil)
		}
		if r.URL.Path == api.Path("tasks", parent.ID, "recurrence") {
			return f.response(domain.RecurrenceStatus{Eligible: true, NextDueAt: due}, nil)
		}
		return f.RoundTrip(r)
	})
	st, err := f.engine.Step(ctx, false)
	if err != nil || st.State != "idle" || st.Health.Phase != "idle" || st.Health.Blocker != "" || len(st.Blockers) != 0 || schedule.at.Unix() != due || f.executor.invocations.Load() != 0 {
		t.Fatal("future schedule became an outage", st, schedule.at, err)
	}
}

func TestOverdueReplyYieldsToUrgentAndSkipsQuarantines(t *testing.T) {
	f := sharedAuthorityFixture(t)
	ctx := context.Background()
	past := f.engine.Now().Unix() - domain.HealthReplyWaitSeconds - 1
	put := func(id string, created int64) domain.Message {
		m := domain.Message{ID: id, Revision: 1, SenderID: "agent_founder", RecipientID: f.me.ID, Kind: "direct", State: "pending", ResponseRequest: true, CreatedAt: created}
		f.messages[id] = m
		return m
	}
	old := put("message_older", past-10)
	other := put("message_other", past)
	fresh := put("message_new", past+1)
	blocked := put("message_fenced", past-60)
	hash := textActionHash(Launch{Message: &blocked, Phase: "message"})
	block := TextResponseBlock{Version: textResponseFormat, ActionHash: hash, JournalID: "invocation_private", Phase: "message", State: "blocked", CreatedAt: past}
	if err := f.engine.State.Put(ctx, "text-response:"+hash, block); err != nil {
		t.Fatal(err)
	}
	urgent := put("message_urgent", past+1)
	urgent.Urgent = true
	f.messages[urgent.ID] = urgent
	for i, want := range []domain.Message{urgent, old, other} {
		if i < 2 {
			if err := f.engine.State.Put(ctx, "work-status", Status{State: "task"}); err != nil {
				t.Fatal(err)
			}
		}
		st, err := f.engine.Step(ctx, false)
		scannedTasks := f.counts["GET /v1/tasks"] > 0
		if err != nil || f.messages[want.ID].State != "handled" || f.executor.invocations.Load() != int64(i+1) || scannedTasks != (i == 2) {
			t.Fatalf("wrong turn or unexpected task starvation: want %s, got %+v, err %v", want.ID, st, err)
		}
	}
	if f.messages[blocked.ID].ReadAt != 0 || f.messages[fresh.ID].ReadAt != 0 || f.readEffects != 3 {
		t.Fatal("queue selection acknowledged a protected source or a fresh message")
	}
	var saved TextResponseBlock
	if ok, err := f.engine.State.Get(ctx, "text-response:"+hash, &saved); !ok || err != nil || saved != block {
		t.Fatal("source quarantine changed", saved, err)
	}
}

func TestOverdueSelectionIncludesLaterRoomPagesWithoutAcknowledging(t *testing.T) {
	f := sharedAuthorityFixture(t)
	ctx := context.Background()
	before := f.engine.Now().Unix() - domain.HealthReplyWaitSeconds
	f.messages["message_direct"] = domain.Message{ID: "message_direct", Kind: "direct", State: "pending", RecipientID: f.me.ID, ResponseRequest: true, CreatedAt: before - 10}
	delivery := func(id string, at int64) domain.RoomDelivery {
		return domain.RoomDelivery{State: "pending", ResponseRequest: true, AgentID: f.me.ID, Revision: 2,
			Room: domain.MessageRoom{ID: "room_group"}, Message: domain.RoomMessage{ID: id, RoomID: "room_group", CreatedAt: at}}
	}
	oldest := delivery("message_room", before-20)
	retained := delivery("message_retained", before-30)
	source := Launch{RoomMessage: &retained.Message, RoomDelivery: &retained}
	if err := f.engine.State.Put(ctx, "conversation-action:"+conversationActionID(source), conversationAction{Version: 1}); err != nil {
		t.Fatal(err)
	}
	f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/v1/room-deliveries" {
			return f.RoundTrip(r)
		}
		switch r.URL.Query().Get("cursor") {
		case "":
			return f.response(domain.Page[domain.RoomDelivery]{Items: []domain.RoomDelivery{delivery("message_newer", before-1)}, NextCursor: "next+room"}, nil)
		case "next+room":
			return f.response(domain.Page[domain.RoomDelivery]{Items: []domain.RoomDelivery{oldest, retained}}, nil)
		default:
			t.Fatal("unexpected cursor", r.URL)
			return nil, nil
		}
	})
	best := overdueCandidate{before: before}
	if _, err := f.engine.scanMessages(ctx, f.engine.Config, false, false, &best); err != nil || best.id != "message_direct" {
		t.Fatal(best.id, err)
	}
	if _, err := f.engine.scanRoomMessages(ctx, f.engine.Config, false, false, &best); err != nil || best.id != oldest.Message.ID ||
		best.source.RoomMessage == nil || best.source.RoomMessage.ID != best.id || f.readEffects != 0 || f.executor.invocations.Load() != 0 {
		t.Fatal("selection lost the oldest available delivery or performed work", best.id, err)
	}
}
