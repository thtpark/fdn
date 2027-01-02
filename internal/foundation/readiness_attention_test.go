package foundation

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
)

func readinessTask(t *testing.T, f *fixture) domain.Task {
	t.Helper()
	ctx := context.Background()
	project, err := f.s.Project(ctx, f.founder.ID, domain.FoundationProjectID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.s.Delegate(ctx, f.founder.ID, project.ID, domain.GrantRequest{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: project.Revision}, AgentID: f.other.ID})
	if err != nil {
		t.Fatal(err)
	}
	task, err := f.s.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
		Command: op(), ProjectID: project.ID, Title: "Bound retries", Description: "Keep a finite retry budget.", AcceptanceCriteria: "Verify retries stop at the limit.",
	})
	if err != nil {
		t.Fatal(err)
	}
	f.change(t, f.founder.ID, task.ID, "assign", func(r *domain.TaskChange) { r.AgentID = f.worker.ID })
	return f.change(t, f.founder.ID, task.ID, "status", func(r *domain.TaskChange) { r.Status = domain.Todo })
}

func readinessNotice(body string) domain.EntryRequest {
	return domain.EntryRequest{
		Command: domain.Command{OperationID: domain.NewID("invocation") + ".readiness-feedback"},
		Kind:    "comment", Body: body, Informational: true,
	}
}

func TestInformationalReadinessPreservesDiscussionAndGenerationFences(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	task := readinessTask(t, f)
	request := readinessNotice("Still waiting for a decision on the retry budget.")
	_, err := f.s.CreateEntry(ctx, f.other.ID, task.ID, request)
	assertCode(t, err, domain.Invalid)
	request.ExpectedRevision = task.Revision
	entry, err := f.s.CreateEntry(ctx, f.other.ID, task.ID, request)
	if err != nil || entry.Kind != "comment" || entry.Review != nil {
		t.Fatal(entry, err)
	}
	if replay, err := f.s.CreateEntry(ctx, f.other.ID, task.ID, request); err != nil || !reflect.DeepEqual(entry, replay) {
		t.Fatal("lost acknowledgement failed exact replay", replay, err)
	}
	current, err := f.s.Task(ctx, f.worker.ID, task.ID)
	if err != nil || current.DiscussionGeneration != task.DiscussionGeneration+1 || current.Revision != task.Revision+1 ||
		current.Readiness != nil || current.Status != task.Status {
		t.Fatal("readiness notice granted authority or duplicated the discussion", current, err)
	}
	history, err := f.s.Histories(ctx, f.worker.ID, entry.ID)
	if err != nil || len(history) != 1 || history[0].Action != readinessUpdate {
		t.Fatal("informational provenance lost", history, err)
	}
	pending, err := f.s.Attention(ctx, f.worker.ID, "", 1)
	if err != nil || len(pending.Items) != 0 {
		t.Fatal("informational update generated work", pending, err)
	}
	_, err = f.s.AttentionReceipt(ctx, f.worker.ID, entry.ID, domain.AttentionRequest{Command: op(), Generation: 1, State: "handled"})
	assertCode(t, err, domain.Conflict)
	request.Informational = false
	_, err = f.s.CreateEntry(ctx, f.other.ID, task.ID, request)
	assertCode(t, err, domain.Conflict)
	request = readinessNotice("An obsolete decision.")
	request.ExpectedRevision = task.Revision
	_, err = f.s.CreateEntry(ctx, f.other.ID, task.ID, request)
	assertCode(t, err, domain.Conflict)

	edit := readinessNotice("Please change the budget.")
	edit.ExpectedRevision = entry.Revision
	_, err = f.s.EditEntry(ctx, f.other.ID, entry.ID, edit)
	assertCode(t, err, domain.Invalid)
	edit.Informational = false
	edited, err := f.s.EditEntry(ctx, f.other.ID, entry.ID, edit)
	if err != nil || edited.Generation != entry.Generation+1 {
		t.Fatal(edited, err)
	}
	pending, err = f.s.Attention(ctx, f.worker.ID, "", 1)
	if err != nil || len(pending.Items) != 1 || pending.Items[0].EntryID != entry.ID || pending.Items[0].Generation != edited.Generation {
		t.Fatal("edited comment inherited an old deferral", pending, err)
	}
	_, err = f.s.AttentionReceipt(ctx, f.worker.ID, entry.ID, domain.AttentionRequest{Command: op(), Generation: entry.Generation, State: "deferred"})
	assertCode(t, err, domain.Conflict)
}

func TestReadinessNoticesCannotSuppressRequests(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	task := readinessTask(t, f)
	post := func(actor string, request domain.EntryRequest) domain.Entry {
		t.Helper()
		current, err := f.s.Task(ctx, f.worker.ID, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		request.ExpectedRevision = current.Revision
		entry, err := f.s.CreateEntry(ctx, actor, task.ID, request)
		if err != nil {
			t.Fatal(err)
		}
		return entry
	}
	original := post(f.worker.ID, domain.EntryRequest{Command: op(), Kind: "comment", Body: "Here is my current plan."})
	reply := readinessNotice("Keep the budget at two.")
	reply.ParentID = original.ID
	ordinary := readinessNotice("Please clarify the budget.")
	ordinary.Command = op()
	legacy := readinessNotice("The budget is undecided.")
	legacy.Informational = false
	expected := []domain.Entry{
		post(f.founder.ID, readinessNotice("Please change this decision.")),
		post(f.other.ID, readinessNotice("What should the budget be?")),
		post(f.other.ID, readinessNotice("预算是多少？")),
		post(f.other.ID, readinessNotice("@{"+f.worker.ID+"} please confirm.")),
		post(f.other.ID, readinessNotice("@{"+f.founder.ID+"} please confirm.")),
		post(f.other.ID, reply),
		post(f.other.ID, ordinary),
		post(f.other.ID, legacy),
	}
	for i := 0; i < 5; i++ {
		post(f.other.ID, readinessNotice(fmt.Sprintf("Awaiting budget decision %d.", i)))
	}
	items, err := f.s.Attention(ctx, f.worker.ID, "", 200)
	if err != nil || len(items.Items) != len(expected) {
		t.Fatal("protected attention count", items, err)
	}
	pending := map[string]int64{}
	for _, item := range items.Items {
		pending[item.EntryID] = item.Generation
	}
	for _, entry := range expected {
		if pending[entry.ID] != entry.Generation {
			t.Fatal("request silently suppressed", entry)
		}
	}
	explicit, err := f.s.Attention(ctx, f.founder.ID, "", 10)
	if err != nil || len(explicit.Items) != 1 || explicit.Items[0].EntryID != expected[4].ID {
		t.Fatal("explicit mention disappeared", explicit, err)
	}
}

func TestContextEntriesOnlyGroupsAdjacentUpdatesAndDeferredLegacyReadiness(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	task := readinessTask(t, f)
	expected := map[string]domain.Entry{}
	post := func(actor string, req domain.EntryRequest) domain.Entry {
		t.Helper()
		current, err := f.s.Task(ctx, f.worker.ID, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		req.ExpectedRevision = current.Revision
		e, err := f.s.CreateEntry(ctx, actor, task.ID, req)
		if err != nil {
			t.Fatal(err)
		}
		expected[e.ID] = e
		return e
	}
	legacy := func(body string) domain.EntryRequest {
		req := readinessNotice(body)
		req.Informational = false
		return req
	}
	deferred := func(e domain.Entry) {
		t.Helper()
		current, err := f.s.Task(ctx, f.worker.ID, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.s.AttentionReceipt(ctx, f.worker.ID, e.ID, domain.AttentionRequest{
			Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: current.Revision}, State: "deferred", Generation: e.Generation,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	parent := post(f.other.ID, readinessNotice("This status is referenced in a reply."))
	middle := post(f.other.ID, readinessNotice("Replaced status."))
	post(f.other.ID, readinessNotice("Latest status."))
	criteria := "Test twice."
	f.change(t, f.founder.ID, task.ID, "edit", func(r *domain.TaskChange) { r.AcceptanceCriteria = &criteria })
	post(f.other.ID, readinessNotice("Updated specification."))
	post(f.founder.ID, domain.EntryRequest{Command: op(), Kind: "comment", Body: "Keep case A.", ParentID: parent.ID})
	post(f.other.ID, readinessNotice("Updated status after a reply."))

	post(f.other.ID, legacy("Still pending."))
	old := post(f.other.ID, legacy("Earlier readiness status."))
	deferred(old)
	deferred(post(f.other.ID, legacy("Most recent readiness status.")))
	deferred(post(f.other.ID, legacy("Should we wait?")))
	deferred(post(f.other.ID, legacy("Follow-up status.")))
	deferred(post(f.other.ID, legacy("@{"+f.worker.ID+"} confirm the budget.")))
	deferred(post(f.other.ID, legacy("Later status.")))
	deferred(post(f.other.ID, domain.EntryRequest{Command: op(), Kind: "comment", Body: "A separate request."}))
	deferred(post(f.other.ID, legacy("Last status.")))
	deferred(post(f.founder.ID, legacy("First Founder input.")))
	deferred(post(f.founder.ID, legacy("Second Founder input.")))

	full, err := f.s.Entries(ctx, f.worker.ID, task.ID, "", 200)
	if err != nil || len(full.Items) != len(expected) {
		t.Fatal("full history lost an entry", len(full.Items), len(expected), err)
	}
	delete(expected, middle.ID)
	delete(expected, old.ID)
	pending, err := f.s.Attention(ctx, f.worker.ID, "", 200)
	if err != nil {
		t.Fatal(err)
	}
	for _, actor := range []string{f.worker.ID, f.other.ID} {
		got := map[string]domain.Entry{}
		cursor := ""
		for {
			page, err := f.s.ContextEntries(ctx, actor, task.ID, cursor, 2)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range page.Items {
				if _, duplicate := got[e.ID]; duplicate || expected[e.ID].Body != e.Body {
					t.Fatal("unexpected context entry", e)
				}
				got[e.ID] = e
			}
			if page.NextCursor == "" {
				break
			}
			if cursor == "" {
				_, err := f.s.Entries(ctx, actor, task.ID, page.NextCursor, 2)
				assertCode(t, err, domain.Conflict)
			}
			cursor = page.NextCursor
		}
		if !reflect.DeepEqual(got, expected) {
			t.Fatal("compact context lost independent input", got, expected)
		}
	}
	after, err := f.s.Attention(ctx, f.worker.ID, "", 200)
	if err != nil || !reflect.DeepEqual(pending, after) {
		t.Fatal("reading compact context changed pending attention", pending, after, err)
	}
}

func TestReadinessNoticeCannotReopenAResultOrStandInForReview(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	task := f.ready(t)
	token := domain.NewToken()
	run, err := f.s.Claim(ctx, f.worker.ID, task.ID, domain.ClaimRequest{
		Command:        domain.Command{OperationID: op().OperationID, ExpectedRevision: task.Revision},
		SpecGeneration: task.SpecGeneration, TokenHash: domain.Hash(token), Provider: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := f.s.Report(ctx, f.worker.ID, task.ID, domain.ReportRequest{
		Command: op(), RunID: run.ID, Token: token, SpecGeneration: task.SpecGeneration,
		Outcome: "completed", Summary: "Added a fixture", Evidence: []string{"Fixture passed"},
	})
	if err != nil {
		t.Fatal(err)
	}
	task = result.Task
	request := readinessNotice("Previous budget decision outstanding.")
	request.ExpectedRevision = task.Revision
	_, err = f.s.CreateEntry(ctx, f.other.ID, task.ID, request)
	assertCode(t, err, domain.Conflict)
	after, err := f.s.Task(ctx, f.worker.ID, task.ID)
	if err != nil || after.Status != domain.Completed || after.Revision != task.Revision || after.ResultGeneration != task.ResultGeneration {
		t.Fatal("stale status reopened a result", after, err)
	}
	feedback, err := f.s.CreateEntry(ctx, f.founder.ID, task.ID, domain.EntryRequest{Command: op(), Kind: "comment", Body: "Please also test recovery after the retry limit."})
	if err != nil || feedback.Review == nil || feedback.Review.Decision != "feedback" {
		t.Fatal("lost ordinary verification feedback", feedback, err)
	}
	pending, err := f.s.Attention(ctx, f.worker.ID, "", 200)
	if err != nil || len(pending.Items) != 1 || pending.Items[0].EntryID != feedback.ID {
		t.Fatal("lost review request", pending, err)
	}
}
