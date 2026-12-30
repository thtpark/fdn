package work

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/provider"
)

func TestConversationContinuesOnlyAfterReviewedActionAnswers(t *testing.T) {
	ctx := t.Context()
	store, founder, _, worker, makeEngine := newDelegateFixture(t)
	human := makeEngine(founder, scriptedWorkExecutor{}).Client
	room, err := api.Call[domain.MessageRoom](ctx, human, "POST", "/v1/rooms", domain.RoomCreateRequest{
		Command: domain.Command{OperationID: domain.NewID("op")}, Kind: domain.RoomKindDirect, MemberIDs: []string{worker.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = api.Call[domain.RoomMessage](ctx, human, "POST", api.Path("rooms", room.ID, "messages"), domain.RoomMessageRequest{
		Command: domain.Command{OperationID: domain.NewID("op")}, Body: "Inspect the mobile build.", Origin: "human",
	})
	if err != nil {
		t.Fatal(err)
	}

	var taskID, actionID, answerID, workspace string
	executions := 0
	eng := makeEngine(worker, scriptedWorkExecutor{reply: func(inv provider.Invocation) (provider.Reply, error) {
		var l Launch
		_, raw, _ := cutPromptContext(inv.Prompt)
		if err := json.Unmarshal([]byte(raw), &l); err != nil {
			t.Fatal(err)
		}
		no := false
		switch l.Phase {
		case "message":
			return provider.Reply{Outcome: "responded", Summary: "Checking the mobile build.", ResponseRequested: &no,
				Action: &provider.ConversationAction{Title: "Inspect the mobile build", Description: "Check the requested build.", AcceptanceCriteria: "Report the inspected target.", Instructions: "Inspect the requested target."}}, nil
		case domain.ExecutionRun:
			executions++
			if executions == 1 {
				taskID, actionID, workspace = l.Task.ID, l.ConversationID, l.Task.WorkspaceRef
				return provider.Reply{Outcome: "paused", Summary: "Need the target.", PublicReport: &provider.PublicReport{Summary: "Awaiting target confirmation."}, Questions: []provider.Question{{Body: "Which target?", RespondentIDs: []string{founder.ID}}}}, nil
			}
			if executions != 2 || l.Task.ID != taskID || l.ConversationID != actionID || l.Task.WorkspaceRef != workspace ||
				!slices.ContainsFunc(l.Discussion, func(q domain.Entry) bool { return q.ID == answerID && q.Body == "Use the iOS target." }) {
				t.Fatalf("lost original scope or reviewed answer: task=%s action=%s", l.Task.ID, l.ConversationID)
			}
			return provider.Reply{Outcome: "completed", Summary: "Checked the iOS target.", Evidence: []string{"Inspected target."}, ResponseRequested: &no,
				PublicReport: &provider.PublicReport{Summary: "Checked the requested target.", Evidence: []string{"Inspected build configuration."}}}, nil
		default:
			t.Fatalf("unexpected phase %s", l.Phase)
		}
		return provider.Reply{}, nil
	}})
	for range 2 {
		if _, err := eng.Step(ctx, false); err != nil {
			t.Fatal(err)
		}
	}
	read := func() domain.Task {
		t.Helper()
		task, err := store.Task(ctx, worker.ID, taskID)
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	task := read()
	if task.Status != domain.Paused || task.Waiting == nil || len(task.Waiting.QuestionIDs) != 1 {
		t.Fatalf("no published clarification: %+v", task)
	}
	answer, err := store.CreateEntry(ctx, founder.ID, taskID, domain.EntryRequest{Command: domain.Command{OperationID: domain.NewID("op")}, Kind: "comment", ParentID: task.Waiting.QuestionIDs[0], Body: "Use the iOS target."})
	if err != nil {
		t.Fatal(err)
	}
	answerID = answer.ID
	task = read()
	blocked := func(candidate domain.Task) {
		t.Helper()
		acted, err := eng.continueManagedTask(ctx, eng.Config, candidate, actionID, false)
		if acted || (err != nil && domain.AsFault(err).Code != domain.Prerequisite) {
			t.Fatalf("unsafe continuation: acted=%t err=%v", acted, err)
		}
	}
	blocked(task)
	task, err = store.ChangeTask(ctx, worker.ID, taskID, domain.TaskChange{Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision}, Kind: "clarity", SpecGeneration: task.SpecGeneration, AnswerIDs: []string{answerID}, Reason: "Reviewed the requested target."})
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*domain.Task){
		func(c *domain.Task) { c.UnsafeRetry = true }, func(c *domain.Task) { c.AssigneeID = founder.ID },
		func(c *domain.Task) { c.WorkspaceRef = "other" }, func(c *domain.Task) { c.DiscussionGeneration++ },
		func(c *domain.Task) { c.Clarity.AnswerIDs = nil }, func(c *domain.Task) { c.Clarity.AnswerIDs = []string{"wrong-answer"} },
	} {
		candidate, clarity := task, *task.Clarity
		candidate.Clarity = &clarity
		change(&candidate)
		blocked(candidate)
	}
	for range 2 {
		status, err := eng.Step(ctx, false)
		if err != nil || status.State != "task" {
			t.Fatalf("continuation not scheduled: status=%+v err=%v", status, err)
		}
	}
	result := read()
	if executions != 2 || result.Status != domain.Completed || result.Attempts != 2 || result.Failures != 0 || result.Verification != nil || result.AssigneeID != worker.ID || result.SpecGeneration != task.SpecGeneration {
		t.Fatalf("incorrect continuation: executions=%d task=%+v", executions, result)
	}
	if acted, err := eng.continueConversationActions(ctx, eng.Config, false); acted || err != nil {
		t.Fatalf("duplicate action: acted=%t err=%v", acted, err)
	}
}
