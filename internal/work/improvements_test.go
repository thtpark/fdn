package work

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"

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

func TestUnifiedPriorityOrderingAndDelegateTriageReadinessWithoutLimits(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := foundation.OpenWithFiles(ctx, filepath.Join(root, "server", "foundation.sqlite"),
		foundation.FileStoreOptions{Permissions: filestore.PermissionFunc(func(context.Context, string, []uint32) error { return nil })})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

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

	// Appoint delegate on project_foundation and on an internal-tool project; keep an ordinary project separate.
	foundationProject, err := store.Project(ctx, founder.ID, domain.FoundationProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Delegate(ctx, founder.ID, domain.FoundationProjectID, domain.GrantRequest{
		Command: domain.Command{OperationID: "delegate-foundation", ExpectedRevision: foundationProject.Revision}, AgentID: delegate.ID,
	}); err != nil {
		t.Fatal(err)
	}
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
	if _, err := store.Delegate(ctx, founder.ID, ordinaryProject.ID, domain.GrantRequest{
		Command: domain.Command{OperationID: "delegate-ordinary", ExpectedRevision: ordinaryProject.Revision}, AgentID: delegate.ID,
	}); err != nil {
		t.Fatal(err)
	}

	// Worker proposes self-healing task in project_foundation and internal-tool task in toolProject; ordinary draft stays untouched by auto-triage.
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

	server, err := api.NewAuthenticated(store, nil, func(r *http.Request) (domain.Agent, error) {
		return testidentity.Authenticate(store, r)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	httpServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Fdn-API-Version", strconv.Itoa(domain.APIVersion))
		server.Handler().ServeHTTP(w, r)
	}))
	defer httpServer.Close()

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

	// Delegate triages both draft tasks (healTask -> priority 4, toolTask -> priority 3), leaving ordinaryDraft untouched.
	for range 2 {
		if _, err := delegateEngine.Step(ctx, false); err != nil {
			t.Fatal(err)
		}
	}
	if checkOrdinary, err := store.Task(ctx, founder.ID, ordinaryDraft.ID); err != nil || checkOrdinary.Status != domain.Draft {
		t.Fatal("auto-triage touched an ordinary external project's draft", checkOrdinary, err)
	}

	// Delegate approves readiness for both todo tasks.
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
