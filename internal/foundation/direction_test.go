package foundation

import (
	"reflect"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
)

func assertNoDirectionDM(t *testing.T, f *fixture) {
	t.Helper()
	messages, err := f.s.Inbox(t.Context(), f.founder.ID, "", 10, false)
	if err != nil || len(messages.Items) != 0 {
		t.Fatalf("expected only a task mention for Founder, got %d inbox messages, err %v", len(messages.Items), err)
	}
}

func TestDirectionQuestionStaysWithFounderAcrossAssignments(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	task := readinessTask(t, f)
	task = f.change(t, f.other.ID, task.ID, "ask-founder", func(q *domain.TaskChange) {
		q.SpecGeneration, q.Reason = task.SpecGeneration, "Which retention policy applies?"
	})
	question, err := f.s.Entry(ctx, f.worker.ID, task.Waiting.QuestionIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	checkInbox := func(actor string, want ...string) {
		t.Helper()
		page, err := f.s.Attention(ctx, actor, "", 10)
		if err != nil || len(page.Items) != len(want) {
			t.Fatalf("unexpected attention for %s: %+v, %v", actor, page, err)
		}
		for i, id := range want {
			if page.Items[i].EntryID != id {
				t.Fatalf("attention got %s, want %s", page.Items[i].EntryID, id)
			}
		}
	}
	checkInbox(f.founder.ID, question.ID)
	checkInbox(f.worker.ID)
	assertNoDirectionDM(t, f)
	answer, err := f.s.CreateEntry(ctx, f.founder.ID, task.ID, domain.EntryRequest{
		Command: op(), Kind: "comment", ParentID: question.ID, Body: "Keep existing records.",
	})
	if err != nil {
		t.Fatal(err)
	}
	checkInbox(f.founder.ID)
	checkInbox(f.worker.ID, answer.ID)
	next := f.enroll(t, "next")
	task = f.change(t, f.founder.ID, task.ID, "assign", func(q *domain.TaskChange) { q.AgentID = next.ID })
	checkInbox(next.ID, answer.ID)
	if domain.RelevantComment(question, task, next.ID) || !domain.RelevantComment(answer, task, next.ID) {
		t.Fatal("comment eligibility disagrees with the inbox")
	}
	_, err = f.s.AttentionReceipt(ctx, next.ID, question.ID, domain.AttentionRequest{Command: op(), Generation: 1, State: "handled"})
	assertCode(t, err, domain.Conflict)
	_, err = f.s.EditEntry(ctx, f.other.ID, question.ID, domain.EntryRequest{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: question.Revision}, Body: "Changed after answer",
	})
	assertCode(t, err, domain.Prerequisite)
}

func TestVerificationDirectionFollowUpsAndDiscussionFence(t *testing.T) {
	for _, change := range []string{"edit", "second reply", "other respondent", "unrelated comment"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			f := newFixture(t)
			task, project := verificationFixture(t, f)
			token := domain.NewToken()
			run, err := f.s.Claim(ctx, f.other.ID, task.ID, reviewClaim(task, project, token))
			if err != nil {
				t.Fatal(err)
			}
			paused, err := f.s.Report(ctx, f.other.ID, task.ID, domain.ReportRequest{
				Command: op(), RunID: run.ID, Token: token, SpecGeneration: task.SpecGeneration,
				ResultGeneration: task.ResultGeneration, Outcome: "paused", Summary: "Need rollout direction",
				Waiting: &domain.Waiting{Kind: "direction", Reason: "Keep existing records?"},
			})
			if err != nil || paused.Task.Waiting == nil || len(paused.Task.Waiting.QuestionIDs) != 1 {
				t.Fatal("missing verification question", err)
			}
			question := paused.Task.Waiting.QuestionIDs[0]
			assertNoDirectionDM(t, f)
			post := func(actor, parent, body string) domain.Entry {
				t.Helper()
				entry, err := f.s.CreateEntry(ctx, actor, task.ID, domain.EntryRequest{Command: op(), Kind: "comment", ParentID: parent, Body: body})
				if err != nil {
					t.Fatal(err)
				}
				return entry
			}
			if change == "other respondent" {
				post(f.worker.ID, question, "I suggest keeping them.")
			}
			answer := post(f.founder.ID, question, "Keep existing records.")
			before, err := f.s.Task(ctx, f.other.ID, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "edit":
				_, err = f.s.EditEntry(ctx, f.founder.ID, answer.ID, domain.EntryRequest{
					Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: answer.Revision},
					Body:    "Keep all records, including drafts.",
				})
				if err != nil {
					t.Fatal(err)
				}
			case "second reply":
				post(f.founder.ID, question, "Include drafts too.")
			case "unrelated comment":
				post(f.worker.ID, "", "There is a new compatibility concern.")
			}
			held, err := f.s.Task(ctx, f.other.ID, task.ID)
			if err != nil || held.Status != domain.Completed || held.ActiveRun != nil || held.Verification != nil ||
				held.Waiting == nil || held.Waiting.Kind != domain.VerificationRun || !reflect.DeepEqual(held.Readiness, task.Readiness) ||
				!reflect.DeepEqual(held.Result, task.Result) || held.ResultGeneration != task.ResultGeneration {
				t.Fatal("direction affected review, readiness or execution", err)
			}
			req := domain.TaskChange{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: before.Revision},
				Kind: "requeue-verification", ProjectEpoch: project.Epoch, SpecGeneration: task.SpecGeneration,
				ResultGeneration: task.ResultGeneration, RunID: run.ID, EffectsInspected: true, Reason: "Inspected the run and current discussion."}
			if before.Revision != held.Revision {
				_, err = f.s.ChangeTask(ctx, f.other.ID, task.ID, req)
				assertCode(t, err, domain.Conflict)
			}
			req.ExpectedRevision = held.Revision
			requeued, err := f.s.ChangeTask(ctx, f.other.ID, task.ID, req)
			if change == "other respondent" || change == "unrelated comment" {
				assertCode(t, err, domain.Prerequisite)
			} else if err != nil || requeued.Waiting != nil || requeued.ActiveRun != nil || requeued.Status != domain.Completed {
				t.Fatal("only the explicitly inspected hold should clear", err)
			}
		})
	}
}
