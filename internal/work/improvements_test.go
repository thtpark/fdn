package work

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/filestore"
	"github.com/thtpark/fdn/internal/foundation"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
	"github.com/thtpark/fdn/internal/testidentity"
)

type scriptedWorkExecutor struct {
	reply func(provider.Invocation) (provider.Reply, error)
}

func (s scriptedWorkExecutor) Check(context.Context, string) (provider.Health, error) {
	return provider.Health{Provider: "codex", Version: "1.0.0", Path: "/bin/sh", Authentication: "authenticated", Models: []string{"fixture-model"}}, nil
}

func (s scriptedWorkExecutor) Invoke(_ context.Context, inv provider.Invocation) (provider.Reply, error) {
	if inv.Started != nil {
		if err := inv.Started(4242); err != nil {
			return provider.Reply{}, err
		}
	}
	return s.reply(inv)
}

func newDelegateFixture(t *testing.T) (*foundation.Store, domain.Agent, domain.Agent, domain.Agent, func(domain.Agent, provider.Executor) *Engine) {
	t.Helper()
	return newDelegateFixtureWithClock(t, nil)
}

func newDelegateFixtureWithClock(t *testing.T, clock func() time.Time) (*foundation.Store, domain.Agent, domain.Agent, domain.Agent, func(domain.Agent, provider.Executor) *Engine) {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	store, err := foundation.OpenWithFiles(ctx, filepath.Join(root, "server", "foundation.sqlite"),
		foundation.FileStoreOptions{Permissions: filestore.PermissionFunc(func(context.Context, string, []uint32) error { return nil })})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	// Set the clock before NewAuthenticated starts its background health monitor.
	store.SetClock(clock)

	founder, err := testidentity.Register(ctx, store, "", "Founder", 4100)
	if err != nil {
		t.Fatal(err)
	}
	delegate, err := testidentity.Register(ctx, store, founder.ID, "Delegate", 4101)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := testidentity.Register(ctx, store, founder.ID, "Worker", 4102)
	if err != nil {
		t.Fatal(err)
	}

	// Appoint a delegate on project_foundation.
	foundationProject, err := store.Project(ctx, founder.ID, domain.FoundationProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Delegate(ctx, founder.ID, domain.FoundationProjectID, domain.GrantRequest{
		Command: domain.Command{OperationID: "delegate-foundation", ExpectedRevision: foundationProject.Revision}, AgentID: delegate.ID,
	}); err != nil {
		t.Fatal(err)
	}
	server, err := api.NewAuthenticated(store, nil, func(r *http.Request) (domain.Agent, error) {
		return testidentity.Authenticate(store, r)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	httpServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Fdn-API-Version", strconv.Itoa(domain.APIVersion))
		server.Handler().ServeHTTP(w, r)
	}))
	t.Cleanup(httpServer.Close)

	makeEngine := func(agent domain.Agent, exec provider.Executor) *Engine {
		agentRoot := filepath.Join(root, agent.ID)
		c := config.DefaultWorker(agentRoot)
		c.Mode = agent.Mode
		c.Provider = "codex"
		c.Model = "fixture-model"
		st, err := local.Open(ctx, c.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		if _, err := st.RefreshInventory(ctx, map[string]string{}); err != nil {
			t.Fatal(err)
		}
		inv, err := st.SystemCapabilitiesInventory(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Put(ctx, "initial-review", inv.Hash()); err != nil {
			t.Fatal(err)
		}
		baseTransport := httpServer.Client().Transport
		httpClient := &http.Client{Transport: testidentity.Transport(baseTransport, agent.ID)}
		client := &api.Client{BaseURL: httpServer.URL, HTTP: httpClient, Credential: config.Credential{AgentID: agent.ID}}
		return New(c, "", client, st, exec)
	}

	return store, founder, delegate, worker, makeEngine
}

func TestUnifiedPriorityOrderingAndDelegateTriageReadinessWithoutLimits(t *testing.T) {
	ctx := context.Background()
	store, founder, delegate, worker, makeEngine := newDelegateFixture(t)
	toolProject, err := store.CreateProject(ctx, founder.ID, domain.ProjectRequest{Command: domain.Command{OperationID: "create-tool-proj"}, Name: "Internal Tool"})
	if err != nil {
		t.Fatal(err)
	}
	toolProject, err = store.Delegate(ctx, founder.ID, toolProject.ID, domain.GrantRequest{
		Command: domain.Command{OperationID: "delegate-tool", ExpectedRevision: toolProject.Revision}, AgentID: delegate.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateSoftwareProduct(ctx, founder.ID, domain.SoftwareProductRequest{
		Command: domain.Command{OperationID: "register-vendor-tool"}, ProjectID: toolProject.ID, Name: "internal-helper",
		Kind: "cli", Provenance: "vendor", License: "Internal", Reason: "Register internal tool project",
	}); err != nil {
		t.Fatal(err)
	}
	ordinaryProject, err := store.CreateProject(ctx, founder.ID, domain.ProjectRequest{Command: domain.Command{OperationID: "create-ordinary"}, Name: "External Project"})
	if err != nil {
		t.Fatal(err)
	}
	// Worker proposes self-healing task in project_foundation and internal-tool task in toolProject; a project without this delegate stays untouched.
	healTask, err := store.CreateTask(ctx, worker.ID, domain.TaskRequest{
		Command: domain.Command{OperationID: "create-heal"}, ProjectID: domain.FoundationProjectID,
		Title: "Fix stream reconnect edge case", Description: "Reconnect cleanly when stream EOF races keepalive so workers do not stall.",
		AcceptanceCriteria: "Regression test reproduces race and passes.",
	})
	if err != nil {
		t.Fatal(err)
	}
	toolTask, err := store.CreateTask(ctx, worker.ID, domain.TaskRequest{
		Command: domain.Command{OperationID: "create-tool-task"}, ProjectID: toolProject.ID,
		Title: "Add JSON output flag to internal-helper", Description: "Support --json so Foundation pipelines parse output deterministically.",
		AcceptanceCriteria: "Valid JSON emitted and verified by consumer test.",
	})
	if err != nil {
		t.Fatal(err)
	}
	ordinaryDraft, err := store.CreateTask(ctx, founder.ID, domain.TaskRequest{
		Command: domain.Command{OperationID: "create-ordinary-draft"}, ProjectID: ordinaryProject.ID,
		Title: "Ordinary external draft", Description: "External work", AcceptanceCriteria: "Manual triage",
	})
	if err != nil {
		t.Fatal(err)
	}

	delegateEngine := makeEngine(delegate, scriptedWorkExecutor{reply: func(inv provider.Invocation) (provider.Reply, error) {
		var launch Launch
		_, raw, _ := cutPromptContext(inv.Prompt)
		if err := json.Unmarshal([]byte(raw), &launch); err != nil {
			return provider.Reply{}, err
		}
		switch launch.Phase {
		case "task-triage":
			prio := 3
			if launch.Task.ID == healTask.ID {
				prio = 4
			}
			return provider.Reply{
				Outcome:  "reviewed",
				Summary:  "Approved scope for preparation and adjusted priority",
				Triage:   &provider.TaskTriageChoice{Decision: "accept", AssigneeID: worker.ID, Priority: prio, Importance: 3},
				Evidence: []string{}, Questions: []provider.Question{}, AnswerIDs: []string{},
			}, nil
		case "task-readiness":
			return provider.Reply{
				Outcome: "clear", Summary: "Specification and criteria are clear and actionable",
				Evidence: []string{}, Questions: []provider.Question{}, AnswerIDs: []string{},
			}, nil
		case domain.VerificationRun:
			return provider.Reply{
				Outcome: "reviewed", Decision: "accept", Summary: "Independently verified completed work",
				Evidence: []string{"checked outputs and tests"}, Questions: []provider.Question{}, AnswerIDs: []string{},
			}, nil
		default:
			t.Fatalf("unexpected delegate phase: %s", launch.Phase)
			return provider.Reply{}, nil
		}
	}})

	var executedOrder []string
	workerEngine := makeEngine(worker, scriptedWorkExecutor{reply: func(inv provider.Invocation) (provider.Reply, error) {
		var launch Launch
		_, raw, _ := cutPromptContext(inv.Prompt)
		if err := json.Unmarshal([]byte(raw), &launch); err != nil {
			return provider.Reply{}, err
		}
		if launch.Phase == domain.ExecutionRun {
			executedOrder = append(executedOrder, launch.Task.ID)
			return provider.Reply{
				Outcome: "completed", Summary: "Implemented and tested " + launch.Task.Title,
				Evidence: []string{"unit tests passed"}, Questions: []provider.Question{}, AnswerIDs: []string{},
			}, nil
		}
		return provider.Reply{
			Outcome: "clear", Summary: "Clear scope and acceptance criteria",
			Evidence: []string{}, Questions: []provider.Question{}, AnswerIDs: []string{},
		}, nil
	}})

	// Review each draft and its readiness in separate turns.
	for range 2 {
		if _, err := delegateEngine.Step(ctx, false); err != nil {
			t.Fatal(err)
		}
	}
	if checkOrdinary, err := store.Task(ctx, founder.ID, ordinaryDraft.ID); err != nil || checkOrdinary.Status != domain.Draft {
		t.Fatal("auto-triage touched a project without delegation", checkOrdinary, err)
	}

	// Finish the second assignment and readiness review.
	for range 2 {
		if _, err := delegateEngine.Step(ctx, false); err != nil {
			t.Fatal(err)
		}
	}

	// Worker prepares (preflight) and executes both tasks continuously with no slice/window limit, higher priority (healTask=4) first!
	for range 6 {
		if _, err := workerEngine.Step(ctx, false); err != nil {
			t.Fatal(err)
		}
	}
	if len(executedOrder) != 2 || executedOrder[0] != healTask.ID || executedOrder[1] != toolTask.ID {
		t.Fatalf("expected priority-ordered unlimited execution [%s, %s], got %v", healTask.ID, toolTask.ID, executedOrder)
	}

	// Delegate independently verifies both completed tasks to Done.
	for range 2 {
		if _, err := delegateEngine.Step(ctx, false); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{healTask.ID, toolTask.ID} {
		doneTask, err := store.Task(ctx, founder.ID, id)
		if err != nil || doneTask.Status != domain.Done {
			t.Fatalf("expected task %s to reach done, got %+v (err=%v)", id, doneTask, err)
		}
	}
}

func cutPromptContext(prompt string) (string, string, bool) {
	for i := 0; i+len("\nFDN_CONTEXT_JSON\n") <= len(prompt); i++ {
		if prompt[i:i+len("\nFDN_CONTEXT_JSON\n")] == "\nFDN_CONTEXT_JSON\n" {
			return prompt[:i], prompt[i+len("\nFDN_CONTEXT_JSON\n"):], true
		}
	}
	return prompt, "", false
}

func TestTaskTriageHasItsOwnStructuredSourceFence(t *testing.T) {
	reply := provider.Reply{Outcome: "reviewed", Triage: &provider.TaskTriageChoice{Decision: "defer"}}
	first := Launch{Phase: "task-triage", Task: &domain.Task{ID: "task_first", SpecGeneration: 1}}
	second := Launch{Phase: "task-triage", Task: &domain.Task{ID: "task_second", SpecGeneration: 1}}
	if err := validateTextPhase(first, reply); err != nil {
		t.Fatal("dedicated triage shape was rejected", err)
	}
	if textActionHash(first) == textActionHash(second) {
		t.Fatal("one invalid triage response fenced all other draft tasks")
	}
	if err := validateTextPhase(Launch{Phase: "scope"}, reply); err == nil {
		t.Fatal("triage fields escaped into ordinary task preparation")
	}
	if improvementContent(domain.Task{}) != "" {
		t.Fatal("legacy ordinary-task preparation hashes were changed")
	}
}

func TestDelegateDirectionOnlyPausesAffectedReview(t *testing.T) {
	ctx := context.Background()
	store, founder, delegate, worker, makeEngine := newDelegateFixture(t)
	create := func(title string) domain.Task {
		t.Helper()
		task, err := store.CreateTask(ctx, worker.ID, domain.TaskRequest{Command: domain.Command{OperationID: domain.NewID("op")}, ProjectID: domain.FoundationProjectID, Title: title, Description: "Plan the storage change.", AcceptanceCriteria: "Show the plan and tests."})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	target := create("Review retention")
	read := func() domain.Task {
		t.Helper()
		task, err := store.Task(ctx, founder.ID, target.ID)
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	request := domain.TaskChange{Command: domain.Command{OperationID: "invalid-direction", ExpectedRevision: target.Revision}, Kind: "ask-founder", SpecGeneration: target.SpecGeneration, Reason: "Which option?"}
	if _, err := store.ChangeTask(ctx, worker.ID, target.ID, request); domain.AsFault(err).Code != domain.Denied {
		t.Fatalf("worker could pose as a delegate: %v", err)
	}
	accept := provider.Reply{Outcome: "reviewed", Summary: "Proceed with the plan", Triage: &provider.TaskTriageChoice{Decision: "accept", AssigneeID: worker.ID}}
	ask := provider.Reply{Outcome: "reviewed", Summary: "Retention decision", Triage: &provider.TaskTriageChoice{Decision: "defer"}, Questions: []provider.Question{{Body: "Delete old backups or archive them? I recommend archiving."}}}
	response := ask
	var last Launch
	engine := makeEngine(delegate, scriptedWorkExecutor{reply: func(inv provider.Invocation) (provider.Reply, error) {
		_, raw, _ := cutPromptContext(inv.Prompt)
		last = Launch{}
		if err := json.Unmarshal([]byte(raw), &last); err != nil {
			return provider.Reply{}, err
		}
		return response, nil
	}})
	step := func(want string) {
		t.Helper()
		acted, id, err := engine.delegateStep(ctx, engine.Config, false, delegate)
		if err != nil || acted != (want != "") || id != want {
			t.Fatalf("expected review %q, got %v %s %v", want, acted, id, err)
		}
	}
	post := func(actor, parent, body string) domain.Entry {
		t.Helper()
		entry, err := store.CreateEntry(ctx, actor, target.ID, domain.EntryRequest{Command: domain.Command{OperationID: domain.NewID("op")}, Kind: "comment", ParentID: parent, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		return entry
	}
	step(target.ID)
	pending := read()
	if pending.Status != domain.Draft || pending.Waiting == nil || pending.Waiting.Kind != "direction" || len(pending.Waiting.QuestionIDs) != 1 || pending.AssigneeID != "" {
		t.Fatalf("wrong pending draft: %+v", pending)
	}
	q := pending.Waiting.QuestionIDs[0]
	founderEngine := makeEngine(founder, scriptedWorkExecutor{reply: func(provider.Invocation) (provider.Reply, error) {
		t.Fatal("Founder worker tried to answer a human decision")
		return provider.Reply{}, nil
	}})
	for _, manual := range []bool{false, true} {
		if acted, err := founderEngine.attention(ctx, founderEngine.Config, manual); err != nil || acted {
			t.Fatalf("processed the Founder decision automatically: %v %v", acted, err)
		}
	}
	if page, err := store.Attention(ctx, founder.ID, "", 100); err != nil || len(page.Items) != 1 || page.Items[0].EntryID != q {
		t.Fatalf("lost the human decision request: %+v %v", page, err)
	}
	question, err := store.Entry(ctx, founder.ID, q)
	if err != nil || question.AuthorID != delegate.ID || len(question.Mentions) != 1 || question.Mentions[0] != founder.ID {
		t.Fatalf("wrong direction question: %+v %v", question, err)
	}
	if _, err := store.EditEntry(ctx, delegate.ID, q, domain.EntryRequest{Command: domain.Command{OperationID: "edit-pending", ExpectedRevision: question.Revision}, Body: "Changed question"}); err == nil {
		t.Fatal("edited the pending question")
	}
	post(worker.ID, q, "Proceed.")
	post(founder.ID, "", "Unrelated comment")
	step("")
	inbox, err := store.Inbox(ctx, founder.ID, "", 100, false)
	if err != nil || len(inbox.Items) != 0 {
		t.Fatalf("triage question escaped the task discussion: %+v %v", inbox, err)
	}
	update, err := store.SendMessage(ctx, delegate.ID, domain.MessageRequest{
		Command: domain.Command{OperationID: "team-update"}, Origin: "ai", Kind: "direct", RecipientID: founder.ID,
		Body: "The team is waiting for your input on @" + target.ID + ".",
	})
	if err != nil {
		t.Fatal(err)
	}
	response = accept
	other := create("Plan a reversible change")
	step(other.ID)
	response = provider.Reply{Outcome: "clear", Summary: "Ready"}
	step(other.ID)
	answer := post(founder.ID, q, "Archive, without deleting anything.")
	if task := read(); task.Waiting != nil || task.Readiness != nil || task.Status != domain.Draft {
		t.Fatal("reply should reopen review only")
	}
	response = accept
	step(target.ID)
	if !slices.ContainsFunc(last.Discussion, func(e domain.Entry) bool { return e.ID == answer.ID && e.Body == answer.Body }) {
		t.Fatal("new review omitted Founder direction")
	}
	response = provider.Reply{Outcome: "blocked", Summary: "Cost decision", Questions: []provider.Question{{Body: "The archive costs $30 per month. Should we use existing disk instead?"}}}
	step(target.ID)
	pending = read()
	if pending.Waiting == nil || pending.Status != domain.Draft || pending.AssigneeID != worker.ID || pending.Readiness != nil {
		t.Fatal("readiness question did not return the assigned task to discussion")
	}
	if len(pending.Waiting.QuestionIDs) != 1 || !slices.Equal(pending.Waiting.RequestedIDs, []string{founder.ID}) {
		t.Fatalf("readiness question lost the Founder mention: %+v", pending.Waiting)
	}
	inbox, err = store.Inbox(ctx, founder.ID, "", 100, false)
	if err != nil || len(inbox.Items) != 1 || inbox.Items[0].ID != update.ID || !strings.Contains(inbox.Items[0].Body, target.ID) {
		t.Fatalf("expected only the daily update in direct messages: %+v %v", inbox, err)
	}
	if _, err := store.ChangeTask(ctx, delegate.ID, target.ID, domain.TaskChange{Command: domain.Command{OperationID: "premature-approve", ExpectedRevision: pending.Revision}, Kind: "approve", SpecGeneration: pending.SpecGeneration, Reason: "Skip decision"}); err == nil {
		t.Fatal("approved despite open question")
	}
	post(founder.ID, q, "Additional context on the previous decision.")
	step("")
	post(founder.ID, pending.Waiting.QuestionIDs[0], "Use existing disk only.")
	if task := read(); task.Readiness != nil || task.Status != domain.Draft || task.Waiting != nil {
		t.Fatal("answer should reopen triage without promoting or approving work")
	}
	response = accept
	step(target.ID)
	response = provider.Reply{Outcome: "blocked", Summary: "Please document the disk capacity."}
	step(target.ID)
	step("") // Ordinary feedback must not trigger its own review.
	post(worker.ID, "", "Capacity verified.")
	response = provider.Reply{Outcome: "clear", Summary: "The plan now uses existing capacity."}
	step(target.ID)
	if ready := read().Readiness; ready == nil || ready.ActorID != delegate.ID {
		t.Fatal("delegate did not resume review")
	}
}

func TestDelegateSkipsOpenQuestionsBeforeInvokingProvider(t *testing.T) {
	ctx := context.Background()
	store, founder, delegate, worker, makeEngine := newDelegateFixture(t)
	create := func(name string) domain.Task {
		t.Helper()
		task, err := store.CreateTask(ctx, worker.ID, domain.TaskRequest{
			Command: domain.Command{OperationID: domain.NewID("op")}, ProjectID: domain.FoundationProjectID,
			Title: name, Description: "Review the capacity plan.", AcceptanceCriteria: "Document storage costs.",
		})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	task := create("Confirm cost limit")
	post := func(actor, parent, body string) domain.Entry {
		t.Helper()
		entry, err := store.CreateEntry(ctx, actor, task.ID, domain.EntryRequest{
			Command: domain.Command{OperationID: domain.NewID("op")}, Kind: "comment", ParentID: parent, Body: body,
		})
		if err != nil {
			t.Fatal(err)
		}
		return entry
	}
	var calls int
	reply := provider.Reply{Outcome: "reviewed", Summary: "Ready for assessment", Triage: &provider.TaskTriageChoice{Decision: "accept", AssigneeID: worker.ID}}
	engine := makeEngine(delegate, scriptedWorkExecutor{reply: func(provider.Invocation) (provider.Reply, error) {
		calls++
		return reply, nil
	}})
	step := func(want string) {
		t.Helper()
		before := calls
		acted, id, err := engine.delegateStep(ctx, engine.Config, false, delegate)
		if err != nil || id != want || acted != (want != "") || (calls > before) != acted {
			t.Fatalf("want review %q, got %q acted=%v calls=%d err=%v", want, id, acted, calls-before, err)
		}
	}
	q := post(worker.ID, "", "@{Founder} What is our storage budget?")
	post(delegate.ID, q.ID, "Try $10.")
	post(founder.ID, "", "This is important.")
	step("")
	unrelated := create("Document local capacity")
	step(unrelated.ID)
	accept := reply
	reply = provider.Reply{Outcome: "clear", Summary: "Proceed."}
	step(unrelated.ID)
	step("")
	post(founder.ID, q.ID, "Use existing capacity.")
	reply = accept
	step(task.ID)
	q = post(worker.ID, "", "@{Founder} Which location should we use?")
	step("")
	assigned, err := store.Task(ctx, worker.ID, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	assignee := makeEngine(worker, scriptedWorkExecutor{reply: func(provider.Invocation) (provider.Reply, error) {
		t.Fatal("preparation invoked a provider despite a pending Founder question")
		return provider.Reply{}, nil
	}})
	if acted, err := assignee.prepare(ctx, assignee.Config, assigned, false); acted || err == nil || domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatalf("assignee continued while waiting for a reply: acted=%v err=%v", acted, err)
	}
	post(founder.ID, q.ID, "Use the secondary site.")
	reply = provider.Reply{Outcome: "clear", Summary: "Proceed."}
	step(task.ID)
}

func TestFounderWorkerLeavesQuestionsForHumanAndRepliesToUpdates(t *testing.T) {
	ctx := context.Background()
	store, founder, _, worker, makeEngine := newDelegateFixture(t)
	task, err := store.CreateTask(ctx, worker.ID, domain.TaskRequest{
		Command: domain.Command{OperationID: domain.NewID("op")}, ProjectID: domain.FoundationProjectID,
		Title: "Storage plan", Description: "Choose a location.", AcceptanceCriteria: "Record a decision.",
	})
	if err != nil {
		t.Fatal(err)
	}
	comment := func(text string) domain.Entry {
		t.Helper()
		entry, err := store.CreateEntry(ctx, worker.ID, task.ID, domain.EntryRequest{
			Command: domain.Command{OperationID: domain.NewID("op")}, Kind: "comment", Body: "@{Founder} " + text,
		})
		if err != nil {
			t.Fatal(err)
		}
		return entry
	}
	q := comment("Which site should we use?")
	var answered []string
	engine := makeEngine(founder, scriptedWorkExecutor{reply: func(inv provider.Invocation) (provider.Reply, error) {
		var launch Launch
		_, raw, _ := cutPromptContext(inv.Prompt)
		if err := json.Unmarshal([]byte(raw), &launch); err != nil {
			return provider.Reply{}, err
		}
		answered = append(answered, launch.Attention.EntryID)
		return provider.Reply{Outcome: "responded", Summary: "Thanks for the update."}, nil
	}})
	for _, manual := range []bool{false, true} {
		if acted, err := engine.attention(ctx, engine.Config, manual); err != nil || acted || len(answered) != 0 {
			t.Fatalf("a Founder decision reached the provider: %v %v %v", acted, err, answered)
		}
	}
	update := comment("The storage estimate is available.")
	if acted, err := engine.attention(ctx, engine.Config, true); err != nil || !acted || !slices.Equal(answered, []string{update.ID}) {
		t.Fatalf("ordinary update lost its response: %v %v %v", acted, err, answered)
	}
	if page, err := store.Attention(ctx, founder.ID, "", 100); err != nil || len(page.Items) != 1 || page.Items[0].EntryID != q.ID {
		t.Fatalf("Founder question did not stay pending: %+v %v", page, err)
	}
	task.Waiting = &domain.Waiting{Kind: "clarification", QuestionIDs: []string{update.ID}, RequestedIDs: []string{founder.ID}}
	if !founderQuestion(founder, task, update) || founderQuestion(worker, task, update) {
		t.Fatal("structured clarification lost its addressed human recipient")
	}
}

func TestDirectionCannotBeCombinedWithAnAction(t *testing.T) {
	q := []provider.Question{{Body: "Which scope?"}}
	for _, r := range []provider.Reply{
		{Outcome: "clear", Questions: q},
		{Outcome: "blocked", Questions: append(q, q...)},
		{Outcome: "blocked", Questions: []provider.Question{{Body: "Which scope?", RespondentIDs: []string{"other"}}}},
		{Outcome: "reviewed", Triage: &provider.TaskTriageChoice{Decision: "accept", AssigneeID: "worker"}, Questions: q},
		{Outcome: "reviewed", Triage: &provider.TaskTriageChoice{Decision: "defer", Priority: 1}, Questions: q},
	} {
		phase := "task-readiness"
		if r.Triage != nil {
			phase = "task-triage"
		}
		if err := validateTextPhase(Launch{Phase: phase}, r); err == nil {
			t.Fatalf("accepted mixed or misdirected decision %+v", r)
		}
	}
}
