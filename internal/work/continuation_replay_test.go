package work_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
	"github.com/thtpark/fdn/internal/work"
)

func TestInvalidRoomContinuationReplayIsolatesOnlyTheBadReply(t *testing.T) {
	exec := &roomFakeExecutor{}
	ctx, founder, _, _, agent, eng, now := newRoomRecoveryEnv(t, exec, "")
	if _, err := eng.Step(ctx, false); err != nil {
		t.Fatal(err)
	}
	room, err := api.Call[domain.MessageRoom](ctx, founder, "POST", "/v1/rooms", domain.RoomCreateRequest{
		Command: domain.Command{OperationID: domain.NewID("op")}, Kind: domain.RoomKindDirect, MemberIDs: []string{agent.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	send := func(body string) domain.RoomMessage {
		t.Helper()
		msg, err := api.Call[domain.RoomMessage](ctx, founder, "POST", api.Path("rooms", room.ID, "messages"), domain.RoomMessageRequest{
			Command: domain.Command{OperationID: domain.NewID("op")}, Body: body, Origin: "human",
		})
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}
	first := send("Can you resume the earlier work?")
	// Reconcile a saved provider result, as on restart. The unrelated task
	// must never turn into a new action or change model preferences.
	launch := work.Launch{Phase: "message", AgentID: agent.ID, Room: &room, RoomMessage: &first,
		ReferencedTasks: []domain.Task{{ID: "task_other", Status: domain.Paused, ProjectID: domain.AdhocProjectID,
			CreatedBy: agent.ID, AssigneeID: agent.ID, LastRunID: "run_other"}}}
	reply := provider.Reply{Outcome: "responded", Summary: "Resume an existing task.",
		Action:      &provider.ConversationAction{TaskID: "task_missing", Instructions: "Continue the same scope."},
		Preferences: &provider.PreferenceChoice{Provider: "copilot", Model: "fixture-model", Reason: "Test change"}}
	data, err := json.Marshal(launch)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(reply)
	if err != nil {
		t.Fatal(err)
	}
	journal := local.Journal{ID: domain.NewID("invocation"), Kind: "message", Provider: "copilot",
		State: "reply-prepared", Context: data, Reply: body, CreatedAt: now.Unix()}
	if err := eng.State.SaveJournal(ctx, journal); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Step(ctx, false); err == nil || domain.AsFault(err).Code != domain.Provider {
		t.Fatalf("expected invalid provider reply, got %v", err)
	}
	stored, err := eng.State.Journal(ctx, journal.ID)
	if err != nil || stored.State != "reply-rejected" || !bytes.Equal(stored.Reply, body) {
		t.Fatalf("rejected reply was not preserved: state=%s err=%v", stored.State, err)
	}
	if pending, err := eng.State.PendingConversationActions(ctx); err != nil || len(pending) != 0 {
		t.Fatalf("unexpected queued action: count=%d err=%v", len(pending), err)
	}
	var request domain.ProviderCatalogRequest
	if found, err := eng.State.Get(ctx, "preferred-model-catalog:"+journal.ID, &request); err != nil || found {
		t.Fatalf("invalid continuation attempted to update preferences: found=%v err=%v", found, err)
	}
	second := send("An unrelated question.")
	for range 3 {
		if _, err := eng.Step(ctx, false); err != nil {
			t.Fatal(err)
		}
	}
	if len(exec.calls) != 2 || exec.calls[1].RoomMessage == nil || exec.calls[1].RoomMessage.ID != second.ID {
		t.Fatalf("expected onboarding and only the second message, got %d invocations", len(exec.calls))
	}
}
