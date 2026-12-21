package work

import (
	"context"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/provider"
)

func TestRoomHistoryDoesNotSelectAnUnrelatedInterruptedTask(t *testing.T) {
	f := newPushFixture(t)
	ctx := context.Background()
	room := domain.NewID("room")
	tasks := []domain.Task{}
	for i := 0; i < 2; i++ {
		task := domain.Task{ID: domain.NewID("task"), ProjectID: domain.AdhocProjectID, CreatedBy: f.me.ID, AssigneeID: f.me.ID, Status: domain.Paused, LastRunID: domain.NewID("run")}
		parent := conversationAction{ID: domain.NewID("parent"), Source: Launch{RoomMessage: &domain.RoomMessage{ID: domain.NewID("message"), RoomID: room}}}
		if err := f.engine.State.Put(ctx, "conversation-task:"+task.ID, parent.ID); err != nil {
			t.Fatal(err)
		}
		if err := f.engine.State.Put(ctx, "conversation-action:"+parent.ID, parent); err != nil {
			t.Fatal(err)
		}
		tasks = append(tasks, task)
	}
	history := []domain.RoomMessage{{ID: "first", RoomID: room, Body: tasks[0].ID}, {ID: "second", RoomID: room, Body: tasks[1].ID}}
	for _, tc := range []struct {
		name, body, quoted, explicit, want string
		legacy, ambiguous                  bool
	}{
		{name: "unrelated", body: "Check the pending reviews."},
		{name: "single unrelated", body: "Inspect this new request."},
		{name: "named", body: "Continue " + tasks[1].ID, want: tasks[1].ID},
		{name: "quoted", body: "Continue.", quoted: "first", want: tasks[0].ID},
		{name: "ambiguous", body: tasks[0].ID + " " + tasks[1].ID, ambiguous: true},
		{name: "old journal stays isolated", body: "Check the pending reviews.", legacy: true, ambiguous: true},
		{name: "explicit", body: "Continue.", explicit: tasks[1].ID, want: tasks[1].ID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			launch := Launch{RoomMessage: &domain.RoomMessage{ID: "current", RoomID: room, Body: tc.body, ReplyToID: tc.quoted}, RoomHistory: history, ReferencedTasks: tasks, ScopedRoomReferences: !tc.legacy}
			if tc.name == "single unrelated" {
				launch.ReferencedTasks = tasks[:1]
			}
			a := conversationAction{Source: launch, Plan: provider.ConversationAction{TaskID: tc.explicit}}
			err := f.engine.resolveConversationContinuation(ctx, &a)
			if tc.ambiguous {
				if err == nil || domain.AsFault(err).Code != domain.Provider {
					t.Fatalf("ambiguous plan did not isolate reply: %v", err)
				}
			} else if err != nil || a.Plan.TaskID != tc.want {
				t.Fatalf("selected %q, expected %q: %v", a.Plan.TaskID, tc.want, err)
			}
		})
	}
}
