package foundation

import (
	"context"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
)

func TestClarityConsumesOnlyExplicitlyReviewedCommentGenerations(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	task := f.ready(t)
	answer, err := f.s.CreateEntry(ctx, f.founder.ID, task.ID, domain.EntryRequest{Command: op(), Kind: "comment", Body: "An answer incorporated into the current task."})
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.s.CreateEntry(ctx, f.founder.ID, task.ID, domain.EntryRequest{Command: op(), Kind: "comment", Body: "A distinct pending follow-up."})
	if err != nil {
		t.Fatal(err)
	}
	task = f.change(t, f.worker.ID, task.ID, "clarity", func(q *domain.TaskChange) {
		q.SpecGeneration, q.AnswerIDs = task.SpecGeneration, []string{answer.ID}
	})
	pending, err := f.s.Attention(ctx, f.worker.ID, "", 200)
	if err != nil || len(pending.Items) != 1 || pending.Items[0].EntryID != other.ID {
		t.Fatal("clarity either repeated incorporated answers or swallowed unrelated comments", pending, err)
	}
	changed, err := f.s.EditEntry(ctx, f.founder.ID, answer.ID, domain.EntryRequest{
		Command: domain.Command{OperationID: domain.NewID("edit"), ExpectedRevision: answer.Revision}, Body: "A new body generation needs another review.",
	})
	if err != nil {
		t.Fatal(err)
	}
	pending, err = f.s.Attention(ctx, f.worker.ID, "", 200)
	if err != nil || len(pending.Items) != 2 {
		t.Fatal("previous clarity swallowed a later comment generation", pending, err)
	}
	found := false
	for _, item := range pending.Items {
		if item.EntryID == changed.ID && item.Generation == changed.Generation {
			found = true
		}
	}
	if !found {
		t.Fatal("changed incorporated answer did not become pending again")
	}
}

func TestCommentsAndManualReworkResumeCompletedTasksUntilAccepted(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	task := f.ready(t)
	project, err := f.s.Project(ctx, f.founder.ID, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	delegate := f.enroll(t, "delegate")
	grant := domain.GrantRequest{Command: domain.Command{OperationID: domain.NewID("grant"), ExpectedRevision: project.Revision}, AgentID: delegate.ID}
	if _, err := f.s.Delegate(ctx, f.founder.ID, project.ID, grant); err != nil {
		t.Fatal(err)
	}
	task = f.change(t, f.founder.ID, task.ID, "approve", func(q *domain.TaskChange) { q.SpecGeneration = task.SpecGeneration })
	task = f.change(t, f.worker.ID, task.ID, "clarity", func(q *domain.TaskChange) { q.SpecGeneration = task.SpecGeneration })

	completeCurrent := func(current domain.Task) domain.Task {
		t.Helper()
		if current.Clarity == nil || current.Clarity.DiscussionGeneration != current.DiscussionGeneration || current.Clarity.SpecGeneration != current.SpecGeneration {
			current = f.change(t, f.worker.ID, current.ID, "clarity", func(q *domain.TaskChange) { q.SpecGeneration = current.SpecGeneration })
		}
		token := domain.NewToken()
		claim := domain.ClaimRequest{Command: op(), SpecGeneration: current.SpecGeneration, TokenHash: domain.Hash(token), Provider: "codex"}
		claim.ExpectedRevision = current.Revision
		run, err := f.s.Claim(ctx, f.worker.ID, current.ID, claim)
		if err != nil {
			t.Fatal(err)
		}
		out, err := f.s.Report(ctx, f.worker.ID, current.ID, domain.ReportRequest{
			Command: op(), RunID: run.ID, Token: token, SpecGeneration: current.SpecGeneration,
			Outcome: "completed", Summary: "implemented current scope", Evidence: []string{"unit checks passed"},
		})
		if err != nil || !out.Accepted {
			t.Fatal("completion failed", out, err)
		}
		return out.Task
	}

	task = completeCurrent(task)
	if task.Status != domain.Completed || task.ResultGeneration != 1 {
		t.Fatalf("expected completed result 1, got status=%s result=%d", task.Status, task.ResultGeneration)
	}

	// Worklogs and the assignee's own comments must not self-trigger rework.
	if _, err := f.s.CreateEntry(ctx, f.founder.ID, task.ID, domain.EntryRequest{Command: op(), Kind: "worklog", Body: "Inspection log note."}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.CreateEntry(ctx, f.worker.ID, task.ID, domain.EntryRequest{Command: op(), Kind: "comment", Body: "Assignee status note."}); err != nil {
		t.Fatal(err)
	}
	task, err = f.s.Task(ctx, f.founder.ID, task.ID)
	if err != nil || task.Status != domain.Completed {
		t.Fatalf("worklog or self-comment reopened completed task: %+v err=%v", task, err)
	}

	// A non-delegate teammate comment reopens completed -> todo while preserving Founder's existing readiness without forging new authority.
	peerFeedback, err := f.s.CreateEntry(ctx, f.other.ID, task.ID, domain.EntryRequest{Command: op(), Kind: "comment", Body: "Mobile menu overlaps the hero title on narrow viewports."})
	if err != nil {
		t.Fatal(err)
	}
	if peerFeedback.Review == nil || peerFeedback.Review.Decision != "feedback" || peerFeedback.Review.ResultGeneration != 1 {
		t.Fatalf("peer feedback on completed task lacked feedback provenance: %+v", peerFeedback.Review)
	}
	task, err = f.s.Task(ctx, f.founder.ID, task.ID)
	if err != nil || task.Status != domain.Todo || task.Readiness == nil || task.Readiness.ActorID != f.founder.ID {
		t.Fatalf("peer comment did not reopen task with preserved Founder readiness: %+v err=%v", task, err)
	}

	// Complete result 2, withdraw readiness, and verify non-approvers cannot override withdrawal while Delegate feedback re-authorizes readiness.
	task = completeCurrent(task)
	if task.Status != domain.Completed || task.ResultGeneration != 2 {
		t.Fatalf("expected completed result 2, got status=%s result=%d", task.Status, task.ResultGeneration)
	}
	task = f.change(t, f.founder.ID, task.ID, "withdraw", nil)
	if _, err := f.s.CreateEntry(ctx, f.other.ID, task.ID, domain.EntryRequest{Command: op(), Kind: "comment", Body: "Peer note while readiness is withdrawn."}); err != nil {
		t.Fatal(err)
	}
	task, err = f.s.Task(ctx, f.founder.ID, task.ID)
	if err != nil || task.Status != domain.Completed || task.Readiness != nil {
		t.Fatalf("non-approver bypassed Founder readiness withdrawal: %+v err=%v", task, err)
	}
	delegateFeedback, err := f.s.CreateEntry(ctx, delegate.ID, task.ID, domain.EntryRequest{Command: op(), Kind: "comment", Body: "Restore responsive header breakpoints and re-verify."})
	if err != nil || delegateFeedback.Review == nil || delegateFeedback.Review.Decision != "feedback" || delegateFeedback.Review.ResultGeneration != 2 {
		t.Fatalf("delegate feedback did not stamp result 2 feedback provenance: %+v err=%v", delegateFeedback, err)
	}
	task, err = f.s.Task(ctx, f.founder.ID, task.ID)
	if err != nil || task.Status != domain.Todo || task.Readiness == nil || task.Readiness.ActorID != delegate.ID {
		t.Fatalf("delegate feedback did not re-authorize readiness and reopen todo: %+v err=%v", task, err)
	}

	// Comments posted mid-flight during an ExecutionRun immediately reopen the task upon completion while preserving the new result generation.
	task = f.change(t, f.worker.ID, task.ID, "clarity", func(q *domain.TaskChange) { q.SpecGeneration = task.SpecGeneration })
	midToken := domain.NewToken()
	midClaim := domain.ClaimRequest{Command: op(), SpecGeneration: task.SpecGeneration, TokenHash: domain.Hash(midToken), Provider: "codex"}
	midClaim.ExpectedRevision = task.Revision
	midRun, err := f.s.Claim(ctx, f.worker.ID, task.ID, midClaim)
	if err != nil {
		t.Fatal(err)
	}
	midComment, err := f.s.CreateEntry(ctx, f.founder.ID, task.ID, domain.EntryRequest{Command: op(), Kind: "comment", Body: "Also add keyboard focus styles to the navigation links."})
	if err != nil {
		t.Fatal(err)
	}
	midOut, err := f.s.Report(ctx, f.worker.ID, task.ID, domain.ReportRequest{
		Command: op(), RunID: midRun.ID, Token: midToken, SpecGeneration: task.SpecGeneration,
		Outcome: "completed", Summary: "responsive header updated", Evidence: []string{"header breakpoints checked"},
	})
	if err != nil || !midOut.Accepted || midOut.Task.ResultGeneration != 3 || midOut.Task.Status != domain.Todo || midOut.Task.Readiness == nil || midOut.Task.Readiness.ActorID != f.founder.ID {
		t.Fatalf("mid-run comment did not preserve result 3 and immediately reopen todo: %+v err=%v", midOut, err)
	}
	storedMid, err := f.s.Entry(ctx, f.founder.ID, midComment.ID)
	if err != nil || storedMid.Review == nil || storedMid.Review.Decision != "feedback" || storedMid.Review.ResultGeneration != 3 {
		t.Fatalf("mid-run comment was not bound to completed result 3: %+v err=%v", storedMid, err)
	}

	// Complete result 4, test manual verify decision=rework publishes discussion feedback and fresh readiness.
	task = completeCurrent(midOut.Task)
	if task.Status != domain.Completed || task.ResultGeneration != 4 {
		t.Fatalf("expected completed result 4, got status=%s result=%d", task.Status, task.ResultGeneration)
	}
	prevSpec := task.SpecGeneration
	task = f.change(t, delegate.ID, task.ID, "verify", func(q *domain.TaskChange) {
		q.SpecGeneration = task.SpecGeneration
		q.ResultGeneration = task.ResultGeneration
		q.Decision = "rework"
		q.Reason = "Update the footer links to HTTPS before acceptance"
	})
	if task.Status != domain.Todo || task.SpecGeneration != prevSpec+1 || task.Readiness == nil || task.Readiness.ActorID != delegate.ID || task.Readiness.SpecGeneration != task.SpecGeneration {
		t.Fatalf("manual verify rework did not advance spec with fresh delegate readiness: %+v", task)
	}
	entries, err := f.s.Entries(ctx, f.founder.ID, task.ID, "", 200)
	if err != nil {
		t.Fatal(err)
	}
	foundReworkComment := false
	for _, entry := range entries.Items {
		if entry.Review != nil && entry.Review.Decision == "rework" && entry.Review.ResultGeneration == 4 && strings.Contains(entry.Body, "footer links to HTTPS") {
			foundReworkComment = true
		}
	}
	if !foundReworkComment {
		t.Fatalf("manual verify rework did not publish review feedback entry: %+v", entries.Items)
	}

	// Complete result 5, verify an uncertain verification fence blocks non-verifiers while eligible verifiers can resume via comment.
	task = completeCurrent(task)
	if task.Status != domain.Completed || task.ResultGeneration != 5 {
		t.Fatalf("expected completed result 5, got status=%s result=%d", task.Status, task.ResultGeneration)
	}
	vToken := domain.NewToken()
	project, err = f.s.Project(ctx, f.founder.ID, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	vRun, err := f.s.Claim(ctx, delegate.ID, task.ID, domain.ClaimRequest{
		Command: domain.Command{OperationID: domain.NewID("vclaim"), ExpectedRevision: task.Revision},
		Kind:    domain.VerificationRun, SpecGeneration: task.SpecGeneration, ResultGeneration: task.ResultGeneration,
		ProjectEpoch: project.Epoch, TokenHash: domain.Hash(vToken), Provider: "copilot",
	})
	if err != nil {
		t.Fatal(err)
	}
	vOut, err := f.s.Report(ctx, delegate.ID, task.ID, domain.ReportRequest{
		Command: op(), RunID: vRun.ID, Token: vToken, SpecGeneration: task.SpecGeneration,
		ResultGeneration: task.ResultGeneration, Outcome: "paused", Summary: "uncertain check during review",
	})
	if err != nil || vOut.Task.Status != domain.Completed || vOut.Task.Waiting == nil || vOut.Task.Waiting.Kind != "verification" {
		t.Fatalf("expected verification uncertainty fence, got %+v err=%v", vOut, err)
	}
	if _, err := f.s.CreateEntry(ctx, f.other.ID, task.ID, domain.EntryRequest{Command: op(), Kind: "comment", Body: "Peer comment cannot clear verification fence."}); err != nil {
		t.Fatal(err)
	}
	task, err = f.s.Task(ctx, f.founder.ID, task.ID)
	if err != nil || task.Status != domain.Completed || task.Waiting == nil {
		t.Fatalf("non-verifier comment cleared verification uncertainty fence: %+v err=%v", task, err)
	}
	if _, err := f.s.CreateEntry(ctx, f.founder.ID, task.ID, domain.EntryRequest{Command: op(), Kind: "comment", Body: "Inspected external state; fix the broken asset reference and push again."}); err != nil {
		t.Fatal(err)
	}
	task, err = f.s.Task(ctx, f.founder.ID, task.ID)
	if err != nil || task.Status != domain.Todo || task.Waiting != nil || task.Readiness == nil || task.Readiness.ActorID != f.founder.ID {
		t.Fatalf("eligible verifier comment did not clear verification fence and reopen todo: %+v err=%v", task, err)
	}

	// Complete result 6, accept to done, and verify post-acceptance comments/edits never reopen an accepted task.
	task = completeCurrent(task)
	task = f.change(t, delegate.ID, task.ID, "verify", func(q *domain.TaskChange) {
		q.SpecGeneration = task.SpecGeneration
		q.ResultGeneration = task.ResultGeneration
		q.Decision = "accept"
	})
	if task.Status != domain.Done {
		t.Fatalf("expected done task, got %s", task.Status)
	}
	postAccept, err := f.s.CreateEntry(ctx, f.founder.ID, task.ID, domain.EntryRequest{Command: op(), Kind: "comment", Body: "Looks great, deployed."})
	if err != nil || postAccept.Review != nil {
		t.Fatalf("post-acceptance comment carried rework metadata: %+v err=%v", postAccept, err)
	}
	if _, err := f.s.EditEntry(ctx, delegate.ID, delegateFeedback.ID, domain.EntryRequest{
		Command: domain.Command{OperationID: domain.NewID("edit"), ExpectedRevision: delegateFeedback.Revision},
		Body:    "Restore responsive header breakpoints and re-verify (resolved).",
	}); err != nil {
		t.Fatal(err)
	}
	task, err = f.s.Task(ctx, f.founder.ID, task.ID)
	if err != nil || task.Status != domain.Done {
		t.Fatalf("comment or edit reopened an accepted done task: %+v err=%v", task, err)
	}
}

func TestVerificationDirectionPreservesInspectionHold(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	task := f.ready(t)
	token := domain.NewToken()
	run, err := f.s.Claim(ctx, f.worker.ID, task.ID, domain.ClaimRequest{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: task.Revision}, SpecGeneration: task.SpecGeneration, TokenHash: domain.Hash(token), Provider: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	report, err := f.s.Report(ctx, f.worker.ID, task.ID, domain.ReportRequest{Command: op(), RunID: run.ID, Token: token, SpecGeneration: run.SpecGeneration, Outcome: "completed", Summary: "PR opened", Evidence: []string{"original PR and head"}})
	if err != nil {
		t.Fatal(err)
	}
	task = report.Task
	p, err := f.s.Project(ctx, f.founder.ID, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	p, err = f.s.Delegate(ctx, f.founder.ID, p.ID, domain.GrantRequest{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: p.Revision}, AgentID: f.other.ID})
	if err != nil {
		t.Fatal(err)
	}
	token = domain.NewToken()
	claim := domain.ClaimRequest{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: task.Revision}, Kind: domain.VerificationRun, SpecGeneration: task.SpecGeneration, ResultGeneration: task.ResultGeneration, ProjectEpoch: p.Epoch, TokenHash: domain.Hash(token), Provider: "copilot"}
	review, err := f.s.Claim(ctx, f.other.ID, task.ID, claim)
	if err != nil {
		t.Fatal(err)
	}
	req := domain.ReportRequest{Command: op(), RunID: review.ID, Token: token, SpecGeneration: task.SpecGeneration, ResultGeneration: task.ResultGeneration, Outcome: "paused", Summary: "Risk to user data", Waiting: &domain.Waiting{Kind: "direction", Reason: "Should the migration retain existing records? I recommend preserving them."}}
	var id string
	for range 2 {
		paused, err := f.s.Report(ctx, f.other.ID, task.ID, req)
		if err != nil || !paused.Accepted || paused.Task.Waiting == nil || paused.Task.Waiting.Kind != "direction" || len(paused.Task.Waiting.QuestionIDs) != 1 {
			t.Fatalf("missing verification question: %+v %v", paused, err)
		}
		if id != "" && paused.Task.Waiting.QuestionIDs[0] != id {
			t.Fatal("report replay published another question")
		}
		id = paused.Task.Waiting.QuestionIDs[0]
	}
	assertNoDirectionDM(t, f)
	if attention, err := f.s.Attention(ctx, f.founder.ID, "", 100); err != nil || len(attention.Items) != 1 || attention.Items[0].EntryID != id {
		t.Fatalf("missing or duplicate task mention: %+v %v", attention, err)
	}
	answer, err := f.s.CreateEntry(ctx, f.founder.ID, task.ID, domain.EntryRequest{Command: op(), Kind: "comment", ParentID: id, Body: "Preserve all existing records."})
	if err != nil {
		t.Fatal(err)
	}
	inbox, err := f.s.Inbox(ctx, f.other.ID, "", 100, false)
	if err != nil || len(inbox.Items) != 1 || !strings.Contains(inbox.Items[0].Body, answer.ID) || !strings.Contains(inbox.Items[0].Body, task.ID) || inbox.Items[0].ResponseRequest {
		t.Fatalf("expected linked notice to the verifier without replay: %+v %v", inbox, err)
	}
	if body := inbox.Items[0].Body; !strings.Contains(body, "current result") || strings.Contains(body, "current head") {
		t.Fatalf("a review notice must apply to deliverables outside source control: %s", body)
	}
	task, err = f.s.Task(ctx, f.other.ID, task.ID)
	if err != nil || task.Status != domain.Completed || task.ActiveRun != nil || task.Verification != nil || task.Waiting == nil || task.Waiting.Kind != domain.VerificationRun {
		t.Fatal("reply replayed verification, authorized rework or accepted the PR", task, err)
	}
	claim.Command = domain.Command{OperationID: op().OperationID, ExpectedRevision: task.Revision}
	if _, err := f.s.Claim(ctx, f.other.ID, task.ID, claim); err == nil {
		t.Fatal("replayed held review")
	}
	task = f.change(t, f.other.ID, task.ID, "verify", func(r *domain.TaskChange) {
		r.SpecGeneration = task.SpecGeneration
		r.ResultGeneration = task.ResultGeneration
		r.Decision = "accept"
		r.Reason = "Checked retained records and current PR head."
	})
	if task.Status != domain.Done || task.Verification == nil || task.Verification.ActorID != f.other.ID {
		t.Fatal("delegate could not close reviewed work")
	}
}
