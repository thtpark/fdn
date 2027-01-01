package work_test

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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
	"github.com/thtpark/fdn/internal/work"
)

type budgetTestExecutor struct {
	mu           sync.Mutex
	bounded      bool
	boundMicro   int64
	actualMicro  int64
	failNoUsage  bool
	failErr      error
	calls        atomic.Int32
	providerList map[string]bool
	boundFn      func(provider.Invocation) provider.InvocationBound
	invokeFn     func(provider.Invocation, work.Launch) (provider.Reply, error)
}

func (f *budgetTestExecutor) BoundInvocation(_ context.Context, inv provider.Invocation) provider.InvocationBound {
	f.mu.Lock()
	defer f.mu.Unlock()
	if inv.Provider == "local" {
		return provider.InvocationBound{Bounded: true, MaxMicroCredits: 0, Reason: "local provider is free"}
	}
	if f.boundFn != nil {
		return f.boundFn(inv)
	}
	if !f.bounded {
		return provider.InvocationBound{Bounded: false, Reason: inv.Provider + " has no hard credit bound"}
	}
	return provider.InvocationBound{Bounded: true, MaxMicroCredits: f.boundMicro, Reason: "configured hard per-invocation bound"}
}

func (f *budgetTestExecutor) Check(_ context.Context, name string) (provider.Health, error) {
	f.mu.Lock()
	allowed := len(f.providerList) == 0 || f.providerList[name]
	f.mu.Unlock()
	if !allowed {
		return provider.Health{}, domain.Fail(domain.Prerequisite, "provider not configured in test")
	}
	model := "gpt-6.1-sol"
	if name == "local" {
		model = "qwen3.8:27b"
	} else if name == "antigravity" {
		model = "gemini-3-pro"
	}
	return provider.Health{
		Provider:       name,
		Version:        "1.0.0",
		Path:           "/bin/echo",
		Authentication: "authenticated",
		Models:         []string{model},
	}, nil
}

func (f *budgetTestExecutor) Invoke(_ context.Context, inv provider.Invocation) (provider.Reply, error) {
	f.calls.Add(1)
	_, raw, ok := strings.Cut(inv.Prompt, "\nFDN_CONTEXT_JSON\n")
	if !ok {
		return provider.Reply{}, domain.Fail(domain.Internal, "missing context JSON")
	}
	var launch work.Launch
	if err := config.Decode([]byte(raw), &launch); err != nil {
		return provider.Reply{}, err
	}
	f.mu.Lock()
	failNoUsage := f.failNoUsage
	failErr := f.failErr
	actual := f.actualMicro
	custom := f.invokeFn
	f.mu.Unlock()

	if custom != nil {
		return custom(inv, launch)
	}
	if failNoUsage {
		if failErr == nil {
			failErr = errors.New("simulated provider crash without telemetry")
		}
		return provider.Reply{}, failErr
	}
	if inv.OnUsage != nil {
		src := domain.CreditSourceProvider
		if inv.Provider == "local" {
			src = domain.CreditSourceLocal
			actual = 0
		}
		inv.OnUsage(provider.ObservedUsage{
			Provider:             inv.Provider,
			Model:                inv.Model,
			CreditSource:         src,
			TokenSource:          domain.TokenSourceProvider,
			Invocations:          1,
			InputTokens:          1000,
			OutputTokens:         200,
			TotalTokens:          1200,
			PremiumRequestsMicro: actual,
			MicroCredits:         actual,
			DurationMS:           150,
		})
	}
	switch launch.Phase {
	case "onboarding":
		return provider.Reply{Outcome: "reviewed", Summary: "Onboarding reviewed", Evidence: []string{}, Questions: []provider.Question{}, AnswerIDs: []string{}}, nil
	case "scope", "acceptance", "preflight":
		return provider.Reply{Outcome: "clear", Summary: "Clear", Evidence: []string{}, Questions: []provider.Question{}, AnswerIDs: []string{}}, nil
	case domain.ExecutionRun:
		return provider.Reply{Outcome: "completed", Summary: "Task executed", Evidence: []string{"tests passed"}, Questions: []provider.Question{}, AnswerIDs: []string{}}, nil
	case "responsibility":
		return provider.Reply{Outcome: "reviewed", Summary: "No issues found", Evidence: []string{}, Questions: []provider.Question{}, AnswerIDs: []string{}}, nil
	default:
		falseVal := false
		return provider.Reply{
			Outcome:           "responded",
			Summary:           "Replied cleanly",
			Evidence:          []string{},
			Questions:         []provider.Question{},
			AnswerIDs:         []string{},
			ResponseRequested: &falseVal,
		}, nil
	}
}

type workBudgetHarness struct {
	t             *testing.T
	root          string
	store         *foundation.Store
	srv           *api.Server
	founder       domain.Agent
	worker        domain.Agent
	founderClient *api.Client
	workerClient  *api.Client
	stateDir      string
	workspaceDir  string
	st            *local.State
	cfg           config.Worker
	exec          *budgetTestExecutor
	engine        *work.Engine
	logger        *slog.Logger
	now           time.Time
}

func newWorkBudgetHarness(t *testing.T, exec *budgetTestExecutor) *workBudgetHarness {
	t.Helper()
	ctx := context.Background()
	rawRoot := t.TempDir()
	root, err := filepath.EvalSymlinks(rawRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	storeDir := filepath.Join(root, "server")
	if err := os.MkdirAll(storeDir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := foundation.OpenWithFiles(ctx, filepath.Join(storeDir, "foundation.sqlite"),
		foundation.FileStoreOptions{Permissions: filestore.PermissionFunc(func(context.Context, string, []uint32) error { return nil })})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	fixedNow := time.Date(2027, 1, 13, 10, 0, 0, 0, time.UTC)
	store.SetClock(func() time.Time { return fixedNow })

	founder, err := testidentity.Register(ctx, store, "", "Founder", 5300)
	if err != nil {
		t.Fatal(err)
	}
	workerAgent, err := testidentity.Register(ctx, store, founder.ID, "WorkerBudget", 5301)
	if err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	srv, err := api.NewAuthenticated(store, logger, func(r *http.Request) (domain.Agent, error) {
		return founder, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	clientFor := func(agentID string) *api.Client {
		pipeCtx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		c := api.NewMessageClient("fixture://foundation", func(context.Context) (net.Conn, error) {
			left, right := net.Pipe()
			wg.Go(func() {
				defer left.Close()
				_ = srv.ServeTrustedMessages(pipeCtx, left, agentID)
			})
			return right, nil
		})
		c.Credential.AgentID = agentID
		t.Cleanup(func() {
			c.Close()
			cancel()
			wg.Wait()
		})
		return c
	}

	wDir := filepath.Join(root, "worker")
	stateDir := filepath.Join(wDir, "state")
	workspaceDir := filepath.Join(wDir, "workspace")
	if err := os.MkdirAll(workspaceDir, 0700); err != nil {
		t.Fatal(err)
	}
	st, err := local.Open(ctx, stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.BindIdentity(ctx, workerAgent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RefreshInventory(ctx, map[string]string{
		"codex":       "/bin/echo",
		"copilot":     "/bin/echo",
		"antigravity": "/bin/echo",
		"local":       "/bin/echo",
	}); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultWorker(stateDir)
	cfg.Mode = "ai"
	cfg.Provider = "codex"
	cfg.Model = "gpt-6.1-sol"

	workerClient := clientFor(workerAgent.ID)
	engine := work.New(cfg, "", workerClient, st, exec)
	engine.Log = logger
	h := &workBudgetHarness{
		t:             t,
		root:          root,
		store:         store,
		srv:           srv,
		founder:       founder,
		worker:        workerAgent,
		founderClient: clientFor(founder.ID),
		workerClient:  workerClient,
		stateDir:      stateDir,
		workspaceDir:  workspaceDir,
		st:            st,
		cfg:           cfg,
		exec:          exec,
		engine:        engine,
		logger:        logger,
		now:           fixedNow,
	}
	store.SetClock(func() time.Time { return h.now })
	engine.Now = func() time.Time { return h.now }
	return h
}

func (h *workBudgetHarness) createReadyTask(t *testing.T, title string) (domain.Project, domain.Task) {
	t.Helper()
	ctx := context.Background()
	proj, err := api.Call[domain.Project](ctx, h.founderClient, "POST", "/v1/projects", domain.ProjectRequest{
		Command: domain.Command{OperationID: domain.NewID("op")},
		Name:    "Proj-" + domain.NewID("p"),
	})
	if err != nil {
		t.Fatal(err)
	}
	binding, err := h.st.BindWorkspace(ctx, h.workspaceDir, true, 120, nil)
	if err != nil {
		t.Fatal(err)
	}
	skipVer := true
	task, err := api.Call[domain.Task](ctx, h.founderClient, "POST", "/v1/tasks", domain.TaskRequest{
		Command:            domain.Command{OperationID: domain.NewID("op")},
		ProjectID:          proj.ID,
		Title:              title,
		Description:        "Test task description",
		AcceptanceCriteria: "Pass unit test",
		SkipVerification:   &skipVer,
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err = api.Call[domain.Task](ctx, h.founderClient, "POST", api.Path("tasks", task.ID, "change"), domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision},
		Kind:    "assign",
		AgentID: h.worker.ID,
		Reason:  "Assign to worker",
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err = api.Call[domain.Task](ctx, h.founderClient, "POST", api.Path("tasks", task.ID, "change"), domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision},
		Kind:    "status",
		Status:  domain.Todo,
		Reason:  "Move to todo",
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err = api.Call[domain.Task](ctx, h.workerClient, "POST", api.Path("tasks", task.ID, "change"), domain.TaskChange{
		Command:      domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision},
		Kind:         "workspace",
		WorkspaceRef: binding.Ref,
		Reason:       "Attach owned workspace",
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err = api.Call[domain.Task](ctx, h.founderClient, "POST", api.Path("tasks", task.ID, "change"), domain.TaskChange{
		Command:        domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision},
		Kind:           "approve",
		SpecGeneration: task.SpecGeneration,
		Reason:         "Ready for test execution",
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err = api.Call[domain.Task](ctx, h.workerClient, "POST", api.Path("tasks", task.ID, "change"), domain.TaskChange{
		Command:        domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision},
		Kind:           "clarity",
		SpecGeneration: task.SpecGeneration,
		AnswerIDs:      []string{},
		Reason:         "Preflight clarity recorded for execution",
	})
	if err != nil {
		t.Fatal(err)
	}
	return proj, task
}

func TestWorkerBudgetEnforcementTaskBackgroundDisplayResetAndFounderException(t *testing.T) {
	ctx := context.Background()
	exec := &budgetTestExecutor{bounded: false, actualMicro: 300_000}
	h := newWorkBudgetHarness(t, exec)

	// 1. Without caps: unbounded provider runs onboarding cleanly (unchanged behavior without caps).
	if _, err := h.engine.Step(ctx, false); err != nil {
		t.Fatalf("onboarding without caps failed: %v", err)
	}
	if exec.calls.Load() != 1 {
		t.Fatalf("expected 1 onboarding invocation, got %d", exec.calls.Load())
	}

	// Create a ready task for execution.
	_, task1 := h.createReadyTask(t, "Task 1 bounded execution")

	// 2. Founder configures daily cap = 1.0 credit (1_000_000 micro-credits).
	// Note onboarding already spent 300_000 today in ledger -> remaining daily = 700_000.
	status, err := api.Call[domain.AgentCreditBudgetStatus](ctx, h.founderClient, "POST", api.Path("agents", h.worker.ID, "budget"), domain.CreditBudgetSetRequest{
		Command:           domain.Command{OperationID: "op_set_daily_1", ExpectedRevision: 1},
		DailyMicroCredits: domain.Int64Ptr(1_000_000),
		Reason:            "set 1.0 daily cap",
	})
	if err != nil {
		t.Fatal(err)
	}
	if status.Periods[0].UsedMicroCredits != 300_000 || *status.Periods[0].RemainingMicroCredits != 700_000 {
		t.Fatalf("unexpected initial daily balance: %+v", status.Periods[0])
	}

	// 3. Unbounded billable provider is BLOCKED before spending and BEFORE claiming task1!
	callsBefore := exec.calls.Load()
	stepStatus, err := h.engine.Step(ctx, false)
	if err != nil {
		t.Fatalf("unexpected step error for task-level prerequisite block: %v", err)
	}
	if stepStatus.State != "blocked" || len(stepStatus.Blockers) == 0 || stepStatus.Blockers[0].TaskID != task1.ID || stepStatus.Blockers[0].Code != domain.Prerequisite {
		t.Fatalf("expected Prerequisite blocker for task1 unbounded provider under cap, got status=%+v", stepStatus)
	}
	if exec.calls.Load() != callsBefore {
		t.Fatalf("provider was invoked despite unbounded cap block")
	}
	task1Check, err := api.Call[domain.Task](ctx, h.founderClient, "GET", api.Path("tasks", task1.ID), nil)
	if err != nil || task1Check.Status != domain.Todo || task1Check.ActiveRun != nil {
		t.Fatalf("blocked task should NOT have been claimed: %+v err=%v", task1Check, err)
	}

	// 4. Enable hard bound = 500_000, actual = 400_000 -> fits remaining 700_000!
	exec.mu.Lock()
	exec.bounded = true
	exec.boundMicro = 500_000
	exec.actualMicro = 400_000
	exec.mu.Unlock()
	if _, err := h.engine.Step(ctx, false); err != nil {
		t.Fatalf("bounded task1 execution failed: %v", err)
	}
	task1Done, err := api.Call[domain.Task](ctx, h.founderClient, "GET", api.Path("tasks", task1.ID), nil)
	if err != nil || task1Done.Status != domain.Done {
		t.Fatalf("expected task1 done, got %+v err=%v", task1Done, err)
	}
	// Daily ledger now has 300_000 + 400_000 = 700_000 -> remaining = 300_000, reserved = 0.
	status, err = api.Call[domain.AgentCreditBudgetStatus](ctx, h.workerClient, "GET", api.Path("agents", h.worker.ID, "budget"), nil)
	if err != nil || status.Periods[0].UsedMicroCredits != 700_000 || status.Periods[0].ReservedMicroCredits != 0 || *status.Periods[0].RemainingMicroCredits != 300_000 {
		t.Fatalf("unexpected daily balance after task1 settlement: %+v err=%v", status.Periods[0], err)
	}

	// 5. Display reset does NOT grant any extra allowance!
	usageBefore, err := api.Call[domain.AgentCreditUsage](ctx, h.founderClient, "GET", api.Path("agents", h.worker.ID, "usage"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Call[domain.AgentCreditUsage](ctx, h.founderClient, "POST", api.Path("agents", h.worker.ID, "usage", "reset"), domain.UsageResetRequest{
		Command: domain.Command{OperationID: "op_display_reset", ExpectedRevision: usageBefore.Revision},
		Reason:  "reset display total",
	}); err != nil {
		t.Fatal(err)
	}

	// 6. Task 2 requires 500_000 bound (exceeds remaining 300_000 even after display reset!).
	_, task2 := h.createReadyTask(t, "Task 2 exceeds daily cap")
	callsBefore = exec.calls.Load()
	stepStatus, err = h.engine.Step(ctx, false)
	if err != nil {
		t.Fatalf("unexpected step error for task2 budget block: %v", err)
	}
	if stepStatus.State != "blocked" || len(stepStatus.Blockers) == 0 || stepStatus.Blockers[0].TaskID != task2.ID || stepStatus.Blockers[0].Code != domain.Prerequisite {
		t.Fatalf("expected Prerequisite blocker for task2, got status=%+v", stepStatus)
	}
	if !strings.Contains(stepStatus.Blockers[0].Reason, "daily") || !strings.Contains(stepStatus.Blockers[0].Reason, "300000") {
		t.Fatalf("expected blocking period daily and remaining 300000 in blocker reason, got: %+v", stepStatus.Blockers[0])
	}
	if exec.calls.Load() != callsBefore {
		t.Fatalf("provider invoked despite budget block")
	}

	// Inspect durable audit log (Founder-only; worker denied) to extract exact blocked operation_scope!
	if _, err := api.Call[domain.Page[domain.CreditBudgetAuditEvent]](ctx, h.workerClient, "GET", api.Path("agents", h.worker.ID, "budget", "audit"), nil); err == nil || domain.AsFault(err).Code != domain.Denied {
		t.Fatalf("expected worker audit query to be denied, got %v", err)
	}
	auditPage, err := api.Call[domain.Page[domain.CreditBudgetAuditEvent]](ctx, h.founderClient, "GET", api.Path("agents", h.worker.ID, "budget", "audit")+"?event_type=reservation-blocked&limit=5", nil)
	if err != nil || len(auditPage.Items) == 0 {
		t.Fatalf("expected reservation-blocked audit event, got %+v err=%v", auditPage, err)
	}
	blockedScope := auditPage.Items[0].OperationScope
	if !strings.HasPrefix(blockedScope, "execution:task:"+task2.ID+":") {
		t.Fatalf("unexpected blocked operation_scope: %q", blockedScope)
	}

	// 7. Founder grants scoped exception (+250_000 on daily for exact task2 execution scope).
	if _, err := api.Call[domain.CreditBudgetException](ctx, h.founderClient, "POST", api.Path("agents", h.worker.ID, "budget", "exceptions"), domain.CreditBudgetExceptionRequest{
		Command:           domain.Command{OperationID: "op_grant_exc_task2"},
		OperationScope:    blockedScope,
		AffectedPeriods:   []string{domain.BudgetPeriodDaily},
		ExtraMicroCredits: 250_000, // 300_000 remaining + 250_000 extra = 550_000 >= 500_000!
		Reason:            "Approve task2 execution overrun",
		ExpiresAt:         h.now.Unix() + 3600,
	}); err != nil {
		t.Fatal(err)
	}
	// Task2 readiness remains intact.
	task2Pre, err := api.Call[domain.Task](ctx, h.founderClient, "GET", api.Path("tasks", task2.ID), nil)
	if err != nil || task2Pre.Readiness == nil || task2Pre.Revision != task2.Revision {
		t.Fatalf("exception altered task2 readiness: %+v err=%v", task2Pre, err)
	}

	// Next Step consumes the exception and completes task2!
	if _, err := h.engine.Step(ctx, false); err != nil {
		t.Fatalf("task2 with Founder exception failed: %v", err)
	}
	task2Done, err := api.Call[domain.Task](ctx, h.founderClient, "GET", api.Path("tasks", task2.ID), nil)
	if err != nil || task2Done.Status != domain.Done {
		t.Fatalf("expected task2 done, got %+v err=%v", task2Done, err)
	}

	// 8. Background work (direct room message) is now blocked (daily used=1_100_000 > 1_000_000, exception consumed!).
	room, err := api.Call[domain.MessageRoom](ctx, h.founderClient, "POST", "/v1/rooms", domain.RoomCreateRequest{
		Command:   domain.Command{OperationID: "op_room_budget"},
		Kind:      domain.RoomKindDirect,
		MemberIDs: []string{h.worker.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Call[domain.RoomMessage](ctx, h.founderClient, "POST", api.Path("rooms", room.ID, "messages"), domain.RoomMessageRequest{
		Command: domain.Command{OperationID: "op_room_msg_budget"},
		Body:    "Background work check",
		Origin:  "human",
	}); err != nil {
		t.Fatal(err)
	}
	callsBefore = exec.calls.Load()
	if _, err := h.engine.Step(ctx, false); err == nil || domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatalf("expected background message to be blocked after exception consumed, got %v", err)
	}
	if exec.calls.Load() != callsBefore {
		t.Fatalf("provider invoked for blocked background message")
	}

	// 9. Switching worker to local provider succeeds even under a 0 daily cap!
	if _, err := api.Call[domain.AgentCreditBudgetStatus](ctx, h.founderClient, "POST", api.Path("agents", h.worker.ID, "budget"), domain.CreditBudgetSetRequest{
		Command:           domain.Command{OperationID: "op_set_zero_cap", ExpectedRevision: 2},
		DailyMicroCredits: domain.Int64Ptr(0),
		Reason:            "zero daily cap blocks billable but allows local",
	}); err != nil {
		t.Fatal(err)
	}
	h.engine.Config.Provider = "local"
	h.engine.Config.Model = "qwen3.8:27b"
	if _, err := h.engine.Step(ctx, false); err != nil {
		t.Fatalf("local provider should succeed under zero cap, got %v", err)
	}
}

func TestWorkerUncertainChargeRetainedAcrossRestartAndFallbackBlocked(t *testing.T) {
	ctx := context.Background()
	exec := &budgetTestExecutor{bounded: true, boundMicro: 600_000, actualMicro: 0}
	h := newWorkBudgetHarness(t, exec)

	// Complete onboarding first with 0 actual credits (under no cap yet).
	if _, err := h.engine.Step(ctx, false); err != nil {
		t.Fatal(err)
	}

	// Founder sets daily cap = 1_000_000.
	if _, err := api.Call[domain.AgentCreditBudgetStatus](ctx, h.founderClient, "POST", api.Path("agents", h.worker.ID, "budget"), domain.CreditBudgetSetRequest{
		Command:           domain.Command{OperationID: "op_set_daily_uncertain", ExpectedRevision: 1},
		DailyMicroCredits: domain.Int64Ptr(1_000_000),
		Reason:            "daily 1.0 cap for uncertain charge test",
	}); err != nil {
		t.Fatal(err)
	}

	// Send a direct room message. Primary provider (codex, bound=600k) fails with StageProcessFailed AND NO telemetry;
	// fallback candidate (copilot, bound=500k) would exceed remaining 400k (since 600k uncertain reservation is retained!)
	// so fallback MUST be blocked before invoking!
	var fallbackInvoked atomic.Int32
	exec.mu.Lock()
	exec.providerList = map[string]bool{"codex": true, "copilot": true}
	exec.boundFn = func(inv provider.Invocation) provider.InvocationBound {
		if inv.Provider == "codex" {
			return provider.InvocationBound{Bounded: true, MaxMicroCredits: 600_000, Reason: "primary 0.6 bound"}
		}
		return provider.InvocationBound{Bounded: true, MaxMicroCredits: 500_000, Reason: "fallback 0.5 bound"}
	}
	exec.invokeFn = func(inv provider.Invocation, launch work.Launch) (provider.Reply, error) {
		if inv.Provider == "copilot" {
			fallbackInvoked.Add(1)
			return provider.Reply{Outcome: "responded", Summary: "should never run"}, nil
		}
		return provider.Reply{}, provider.WithFailureStage(provider.StageProcessFailed, errors.New("crash without usage"))
	}
	exec.mu.Unlock()

	room, err := api.Call[domain.MessageRoom](ctx, h.founderClient, "POST", "/v1/rooms", domain.RoomCreateRequest{
		Command:   domain.Command{OperationID: "op_room_uncertain"},
		Kind:      domain.RoomKindDirect,
		MemberIDs: []string{h.worker.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Call[domain.RoomMessage](ctx, h.founderClient, "POST", api.Path("rooms", room.ID, "messages"), domain.RoomMessageRequest{
		Command: domain.Command{OperationID: "op_room_msg_uncertain"},
		Body:    "Trigger primary failure and fallback budget check",
		Origin:  "human",
	}); err != nil {
		t.Fatal(err)
	}

	_, _ = h.engine.Step(ctx, false)
	if fallbackInvoked.Load() != 0 {
		t.Fatalf("fallback candidate was invoked even though retained uncertain reservation left only 400k < 500k")
	}

	// Verify 600k reservation is retained as uncertain on server.
	status, err := api.Call[domain.AgentCreditBudgetStatus](ctx, h.workerClient, "GET", api.Path("agents", h.worker.ID, "budget"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if status.Periods[0].ReservedMicroCredits != 600_000 || *status.Periods[0].RemainingMicroCredits != 400_000 {
		t.Fatalf("expected 600k uncertain reservation retained and 400k remaining, got %+v", status.Periods[0])
	}
	if len(status.ActiveReservations) != 1 || status.ActiveReservations[0].Status != domain.ReservationStatusUncertain {
		t.Fatalf("expected 1 uncertain reservation, got %+v", status.ActiveReservations)
	}

	// Simulate worker restart (new Engine over same local.State) and attempt a new task needing 500k -> MUST still be blocked!
	restartedExec := &budgetTestExecutor{bounded: true, boundMicro: 500_000, actualMicro: 500_000}
	restartedEngine := work.New(h.cfg, "", h.workerClient, h.st, restartedExec)
	restartedEngine.Log = h.logger
	restartedEngine.Now = func() time.Time { return h.now }

	_, taskAfterRestart := h.createReadyTask(t, "Task after restart cannot spend uncertain allowance")
	stepStatus, err := restartedEngine.Step(ctx, false)
	if err != nil {
		t.Fatalf("unexpected step error after restart: %v", err)
	}
	if stepStatus.State != "blocked" || len(stepStatus.Blockers) == 0 || stepStatus.Blockers[0].TaskID != taskAfterRestart.ID || stepStatus.Blockers[0].Code != domain.Prerequisite {
		t.Fatalf("expected restarted worker to remain blocked by retained uncertain reservation, got status=%+v", stepStatus)
	}
	if !strings.Contains(stepStatus.Blockers[0].Reason, "daily") || !strings.Contains(stepStatus.Blockers[0].Reason, "400000") {
		t.Fatalf("expected blocking period daily and remaining 400000 in blocker reason, got %+v", stepStatus.Blockers[0])
	}
	if restartedExec.calls.Load() != 0 {
		t.Fatalf("restarted worker spent allowance already held by uncertain reservation")
	}
	taskCheck, err := api.Call[domain.Task](ctx, h.founderClient, "GET", api.Path("tasks", taskAfterRestart.ID), nil)
	if err != nil || taskCheck.Status != domain.Todo {
		t.Fatalf("blocked task after restart should stay todo, got %+v err=%v", taskCheck, err)
	}

	// Now advance clock past UTC midnight (next day) -> yesterday's uncertain daily reservation no longer constrains today's daily window!
	h.now = h.now.Add(24 * time.Hour)
	if _, err := restartedEngine.Step(ctx, false); err != nil {
		t.Fatalf("expected next UTC day window to allow task execution, got %v", err)
	}
	taskDone, err := api.Call[domain.Task](ctx, h.founderClient, "GET", api.Path("tasks", taskAfterRestart.ID), nil)
	if err != nil || taskDone.Status != domain.Done {
		t.Fatalf("expected task done after UTC daily reset, got %+v err=%v", taskDone, err)
	}
}

func TestWorkerBudgetBlocksResponsibilityCheckAndRetryBeforeSpending(t *testing.T) {
	ctx := context.Background()
	exec := &budgetTestExecutor{bounded: true, boundMicro: 500_000, actualMicro: 0}
	h := newWorkBudgetHarness(t, exec)

	// Complete onboarding without caps.
	if _, err := h.engine.Step(ctx, false); err != nil {
		t.Fatal(err)
	}

	// Create a project and a standing responsibility owned by worker (background work).
	proj, err := api.Call[domain.Project](ctx, h.founderClient, "POST", "/v1/projects", domain.ProjectRequest{
		Command: domain.Command{OperationID: "op_proj_resp_budget"},
		Name:    "Budget Responsibility Project",
	})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := api.Call[domain.Responsibility](ctx, h.founderClient, "POST", "/v1/responsibilities", domain.ResponsibilityRequest{
		Command:         domain.Command{OperationID: "op_create_resp_budget"},
		ProjectID:       proj.ID,
		OwnerID:         h.worker.ID,
		Title:           "Periodic health watch",
		Instructions:    "Check project status periodically",
		Trigger:         "schedule",
		IntervalMinutes: 15,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Set daily cap = 400_000 (below the 500_000 bound).
	if _, err := api.Call[domain.AgentCreditBudgetStatus](ctx, h.founderClient, "POST", api.Path("agents", h.worker.ID, "budget"), domain.CreditBudgetSetRequest{
		Command:           domain.Command{OperationID: "op_set_resp_cap", ExpectedRevision: 1},
		DailyMicroCredits: domain.Int64Ptr(400_000),
		Reason:            "block standing responsibility check over daily budget",
	}); err != nil {
		t.Fatal(err)
	}

	callsBefore := exec.calls.Load()
	_, err = h.engine.Step(ctx, false)
	if err == nil || domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatalf("expected standing responsibility check to fail with Prerequisite budget block, got %v", err)
	}
	if !strings.Contains(err.Error(), "daily") || !strings.Contains(err.Error(), "400000") {
		t.Fatalf("expected blocking period daily and remaining 400000 in error, got %v", err)
	}
	if exec.calls.Load() != callsBefore {
		t.Fatalf("provider was invoked despite standing responsibility budget block")
	}

	// Pause the responsibility so we can also test a task retry being blocked before spending.
	if _, err := api.Call[domain.Responsibility](ctx, h.founderClient, "POST", "/v1/responsibilities", domain.ResponsibilityRequest{
		Command:         domain.Command{OperationID: "op_pause_resp_budget", ExpectedRevision: resp.Revision},
		ID:              resp.ID,
		ProjectID:       proj.ID,
		OwnerID:         h.worker.ID,
		Title:           resp.Title,
		Instructions:    resp.Instructions,
		Trigger:         resp.Trigger,
		IntervalMinutes: resp.IntervalMinutes,
		Paused:          true,
		Reason:          "pause responsibility to test task retry budget block",
	}); err != nil {
		t.Fatal(err)
	}

	// Raise daily cap to 700_000; first task attempt spends 400_000 and returns paused (needs retry);
	// second attempt (retry) requires 500_000 > 300_000 remaining and MUST be blocked before spending!
	if _, err := api.Call[domain.AgentCreditBudgetStatus](ctx, h.founderClient, "POST", api.Path("agents", h.worker.ID, "budget"), domain.CreditBudgetSetRequest{
		Command:           domain.Command{OperationID: "op_set_retry_cap", ExpectedRevision: 2},
		DailyMicroCredits: domain.Int64Ptr(700_000),
		Reason:            "allow first attempt but block second retry attempt",
	}); err != nil {
		t.Fatal(err)
	}
	_, retryTask := h.createReadyTask(t, "Retry task budget check")
	var attempt atomic.Int32
	exec.mu.Lock()
	exec.actualMicro = 400_000
	exec.invokeFn = func(inv provider.Invocation, launch work.Launch) (provider.Reply, error) {
		n := attempt.Add(1)
		if inv.OnUsage != nil {
			inv.OnUsage(provider.ObservedUsage{
				Provider:             inv.Provider,
				Model:                inv.Model,
				CreditSource:         domain.CreditSourceProvider,
				TokenSource:          domain.TokenSourceProvider,
				Invocations:          1,
				InputTokens:          1000,
				OutputTokens:         200,
				TotalTokens:          1200,
				PremiumRequestsMicro: 400_000,
				MicroCredits:         400_000,
				DurationMS:           150,
			})
		}
		if n == 1 {
			return provider.Reply{
				Outcome:     "paused",
				Summary:     "Paused cleanly after partial progress",
				Evidence:    []string{"partial progress"},
				Questions:   []provider.Question{},
				AnswerIDs:   []string{},
				Checkpoint:  "halfway done",
				SafeToRetry: true,
			}, nil
		}
		return provider.Reply{Outcome: "completed", Summary: "should not reach second attempt", Evidence: []string{}, Questions: []provider.Question{}, AnswerIDs: []string{}}, nil
	}
	exec.mu.Unlock()

	if _, err := h.engine.Step(ctx, false); err != nil {
		t.Fatalf("first attempt failed: %v", err)
	}
	if attempt.Load() != 1 {
		t.Fatalf("expected 1 attempt, got %d", attempt.Load())
	}
	// Verify task entered safe retry-waiting state; next Step attempts the retry and MUST block before spending!
	pausedTask, err := api.Call[domain.Task](ctx, h.founderClient, "GET", api.Path("tasks", retryTask.ID), nil)
	if err != nil || pausedTask.Status != domain.Paused || pausedTask.Waiting == nil || pausedTask.Waiting.Kind != "retry" || pausedTask.UnsafeRetry {
		t.Fatalf("expected safe retry-waiting task after attempt 1, got %+v err=%v", pausedTask, err)
	}

	stepStatus, err := h.engine.Step(ctx, false)
	if err != nil {
		t.Fatalf("unexpected step error on retry budget block: %v", err)
	}
	if stepStatus.State != "blocked" || len(stepStatus.Blockers) == 0 || stepStatus.Blockers[0].TaskID != retryTask.ID || stepStatus.Blockers[0].Code != domain.Prerequisite {
		t.Fatalf("expected retry attempt to be blocked with Prerequisite, got status=%+v", stepStatus)
	}
	if !strings.Contains(stepStatus.Blockers[0].Reason, "daily") || !strings.Contains(stepStatus.Blockers[0].Reason, "300000") {
		t.Fatalf("expected daily and 300000 remaining in retry block reason, got %+v", stepStatus.Blockers[0])
	}
	if attempt.Load() != 1 {
		t.Fatalf("retry attempt invoked provider despite budget block! attempts=%d", attempt.Load())
	}
}

func TestWorkerSuccessWithoutTelemetryRetainsBoundAcrossRestartAndSettlesOnce(t *testing.T) {
	t.Run("coding path", func(t *testing.T) {
		ctx := context.Background()
		exec := &budgetTestExecutor{bounded: true, boundMicro: 600_000, actualMicro: 0}
		h := newWorkBudgetHarness(t, exec)

		// Onboarding before caps with normal zero-credit authoritative telemetry.
		if _, err := h.engine.Step(ctx, false); err != nil {
			t.Fatal(err)
		}

		// Configure daily cap = 1,000,000 micro-credits.
		if _, err := api.Call[domain.AgentCreditBudgetStatus](ctx, h.founderClient, "POST", api.Path("agents", h.worker.ID, "budget"), domain.CreditBudgetSetRequest{
			Command:           domain.Command{OperationID: "op_coding_no_tel_cap", ExpectedRevision: 1},
			DailyMicroCredits: domain.Int64Ptr(1_000_000),
			Reason:            "daily 1.0 cap for missing coding telemetry test",
		}); err != nil {
			t.Fatal(err)
		}

		// Succeed with neither OnUsage nor Reply.ObservedUsage so recordInvocationUsage
		// synthesizes a small display estimate.
		exec.mu.Lock()
		exec.invokeFn = func(inv provider.Invocation, launch work.Launch) (provider.Reply, error) {
			return provider.Reply{
				Outcome:   "completed",
				Summary:   "completed without billing telemetry",
				Evidence:  []string{"coding completed"},
				Questions: []provider.Question{},
				AnswerIDs: []string{},
			}, nil
		}
		exec.mu.Unlock()

		// Task 1 reserves 600,000 and succeeds without provider telemetry.
		_, task1 := h.createReadyTask(t, "Coding task succeeding without billing telemetry")
		if _, err := h.engine.Step(ctx, false); err != nil {
			t.Fatalf("task1 step failed: %v", err)
		}
		got1, err := api.Call[domain.Task](ctx, h.founderClient, "GET", api.Path("tasks", task1.ID), nil)
		if err != nil || got1.Status != domain.Done {
			t.Fatalf("expected task1 done, got %+v err=%v", got1, err)
		}

		// The 600,000 bound MUST remain reserved/uncertain (400,000 remaining), NOT settled to the tiny estimate.
		budget1, err := api.Call[domain.AgentCreditBudgetStatus](ctx, h.workerClient, "GET", api.Path("agents", h.worker.ID, "budget"), nil)
		if err != nil {
			t.Fatal(err)
		}
		if budget1.Periods[0].UsedMicroCredits != 0 || budget1.Periods[0].ReservedMicroCredits != 600_000 || *budget1.Periods[0].RemainingMicroCredits != 400_000 {
			t.Fatalf("expected 600k uncertain reservation retained and 400k remaining, got %+v", budget1.Periods[0])
		}
		if len(budget1.ActiveReservations) != 1 || budget1.ActiveReservations[0].Status != domain.ReservationStatusUncertain {
			t.Fatalf("expected 1 uncertain reservation after no-telemetry coding success, got %+v", budget1.ActiveReservations)
		}
		inv1ID := budget1.ActiveReservations[0].InvocationID

		// Task 2 needs 500,000 (> 400,000 remaining) -> MUST be blocked before spending!
		exec.mu.Lock()
		exec.boundMicro = 500_000
		exec.mu.Unlock()
		_, task2 := h.createReadyTask(t, "Second coding task blocked while first charge is uncertain")
		callsBefore := exec.calls.Load()
		stepStatus, err := h.engine.Step(ctx, false)
		if err != nil {
			t.Fatalf("unexpected step error on blocked task2: %v", err)
		}
		if stepStatus.State != "blocked" || len(stepStatus.Blockers) == 0 || stepStatus.Blockers[0].TaskID != task2.ID ||
			stepStatus.Blockers[0].Code != domain.Prerequisite || !strings.Contains(stepStatus.Blockers[0].Reason, "400000") {
			t.Fatalf("expected task2 blocked with 400000 remaining, got %+v", stepStatus)
		}
		if exec.calls.Load() != callsBefore {
			t.Fatalf("task2 invoked provider despite retained uncertain bound")
		}

		// Simulate worker restart (new Engine over same local state) -> task2 MUST still be blocked!
		restartedExec := &budgetTestExecutor{bounded: true, boundMicro: 500_000, actualMicro: 500_000}
		restartedEngine := work.New(h.cfg, "", h.workerClient, h.st, restartedExec)
		restartedEngine.Log = h.logger
		restartedEngine.Now = func() time.Time { return h.now }

		restartStatus, err := restartedEngine.Step(ctx, false)
		if err != nil {
			t.Fatalf("unexpected step error after restart: %v", err)
		}
		if restartStatus.State != "blocked" || len(restartStatus.Blockers) == 0 || restartStatus.Blockers[0].TaskID != task2.ID {
			t.Fatalf("expected task2 still blocked after restart, got %+v", restartStatus)
		}
		if restartedExec.calls.Load() != 0 {
			t.Fatalf("restarted worker invoked provider despite retained uncertain bound")
		}

		// Authoritative provider settlement (250,000) arrives for inv1ID -> settles once and unblocks task2!
		authReq := domain.UsageReportRequest{
			Command:              domain.Command{OperationID: "op_coding_auth_settle"},
			InvocationID:         inv1ID,
			TaskID:               task1.ID,
			Phase:                domain.ExecutionRun,
			Provider:             "codex",
			Model:                "gpt-6.1-sol",
			Outcome:              "completed",
			CreditSource:         domain.CreditSourceProvider,
			TokenSource:          domain.TokenSourceProvider,
			Invocations:          1,
			InputTokens:          2000,
			OutputTokens:         400,
			TotalTokens:          2400,
			PremiumRequestsMicro: 250_000,
			MicroCredits:         250_000,
		}
		if _, err := api.Call[domain.UsageReportOutcome](ctx, h.workerClient, "POST", api.Path("agents", h.worker.ID, "usage"), authReq); err != nil {
			t.Fatalf("authoritative settlement failed: %v", err)
		}
		// Replay with different operation_id is idempotent; divergent authoritative report fails with Conflict.
		dupAuth := authReq
		dupAuth.OperationID = "op_coding_auth_settle_replay"
		if _, err := api.Call[domain.UsageReportOutcome](ctx, h.workerClient, "POST", api.Path("agents", h.worker.ID, "usage"), dupAuth); err != nil {
			t.Fatalf("identical authoritative replay failed: %v", err)
		}
		conflictAuth := authReq
		conflictAuth.OperationID = "op_coding_auth_settle_conflict"
		conflictAuth.MicroCredits = 300_000
		if _, err := api.Call[domain.UsageReportOutcome](ctx, h.workerClient, "POST", api.Path("agents", h.worker.ID, "usage"), conflictAuth); domain.AsFault(err).Code != domain.Conflict {
			t.Fatalf("expected Conflict on divergent second authoritative settlement, got %v", err)
		}

		settledBudget, err := api.Call[domain.AgentCreditBudgetStatus](ctx, h.workerClient, "GET", api.Path("agents", h.worker.ID, "budget"), nil)
		if err != nil {
			t.Fatal(err)
		}
		if settledBudget.Periods[0].UsedMicroCredits != 250_000 || settledBudget.Periods[0].ReservedMicroCredits != 0 ||
			*settledBudget.Periods[0].RemainingMicroCredits != 750_000 || len(settledBudget.ActiveReservations) != 0 {
			t.Fatalf("expected 250k settled and 750k remaining, got %+v", settledBudget)
		}

		// Now task2 (500,000 <= 750,000) is admitted and completes!
		if _, err := restartedEngine.Step(ctx, false); err != nil {
			t.Fatalf("expected task2 admitted after exact settlement, got %v", err)
		}
		got2, err := api.Call[domain.Task](ctx, h.founderClient, "GET", api.Path("tasks", task2.ID), nil)
		if err != nil || got2.Status != domain.Done {
			t.Fatalf("expected task2 done after settlement, got %+v err=%v", got2, err)
		}
	})

	t.Run("text path", func(t *testing.T) {
		ctx := context.Background()
		exec := &budgetTestExecutor{bounded: true, boundMicro: 600_000, actualMicro: 0}
		h := newWorkBudgetHarness(t, exec)

		// Onboarding before caps with normal zero-credit authoritative telemetry.
		if _, err := h.engine.Step(ctx, false); err != nil {
			t.Fatal(err)
		}

		// Configure daily cap = 1,000,000 micro-credits.
		if _, err := api.Call[domain.AgentCreditBudgetStatus](ctx, h.founderClient, "POST", api.Path("agents", h.worker.ID, "budget"), domain.CreditBudgetSetRequest{
			Command:           domain.Command{OperationID: "op_text_no_tel_cap", ExpectedRevision: 1},
			DailyMicroCredits: domain.Int64Ptr(1_000_000),
			Reason:            "daily 1.0 cap for missing text telemetry test",
		}); err != nil {
			t.Fatal(err)
		}

		// Succeed with no billing telemetry (synthesized estimate on text path).
		exec.mu.Lock()
		exec.invokeFn = func(inv provider.Invocation, launch work.Launch) (provider.Reply, error) {
			return provider.Reply{
				Outcome:   "responded",
				Summary:   "replied without billing telemetry",
				Evidence:  []string{},
				Questions: []provider.Question{},
				AnswerIDs: []string{},
			}, nil
		}
		exec.mu.Unlock()

		room, err := api.Call[domain.MessageRoom](ctx, h.founderClient, "POST", "/v1/rooms", domain.RoomCreateRequest{
			Command:   domain.Command{OperationID: "op_room_no_tel"},
			Kind:      domain.RoomKindDirect,
			MemberIDs: []string{h.worker.ID},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := api.Call[domain.RoomMessage](ctx, h.founderClient, "POST", api.Path("rooms", room.ID, "messages"), domain.RoomMessageRequest{
			Command: domain.Command{OperationID: "op_room_msg_no_tel_1"},
			Body:    "First direct message without billing telemetry",
			Origin:  "human",
		}); err != nil {
			t.Fatal(err)
		}

		// Message 1 succeeds without telemetry -> reservation must remain uncertain at 600,000!
		if _, err := h.engine.Step(ctx, false); err != nil {
			t.Fatalf("first text step failed: %v", err)
		}
		budget1, err := api.Call[domain.AgentCreditBudgetStatus](ctx, h.workerClient, "GET", api.Path("agents", h.worker.ID, "budget"), nil)
		if err != nil {
			t.Fatal(err)
		}
		if budget1.Periods[0].UsedMicroCredits != 0 || budget1.Periods[0].ReservedMicroCredits != 600_000 || *budget1.Periods[0].RemainingMicroCredits != 400_000 {
			t.Fatalf("expected 600k uncertain reservation retained on text path, got %+v", budget1.Periods[0])
		}
		if len(budget1.ActiveReservations) != 1 || budget1.ActiveReservations[0].Status != domain.ReservationStatusUncertain {
			t.Fatalf("expected 1 uncertain reservation on text path, got %+v", budget1.ActiveReservations)
		}
		inv1ID := budget1.ActiveReservations[0].InvocationID

		// Message 2 needs 500,000 (> 400,000 remaining) -> MUST be blocked before provider call!
		exec.mu.Lock()
		exec.boundMicro = 500_000
		exec.mu.Unlock()
		if _, err := api.Call[domain.RoomMessage](ctx, h.founderClient, "POST", api.Path("rooms", room.ID, "messages"), domain.RoomMessageRequest{
			Command: domain.Command{OperationID: "op_room_msg_no_tel_2"},
			Body:    "Second direct message must wait while first charge is uncertain",
			Origin:  "human",
		}); err != nil {
			t.Fatal(err)
		}
		callsBefore := exec.calls.Load()
		if _, err := h.engine.Step(ctx, false); err == nil || domain.AsFault(err).Code != domain.Prerequisite || !strings.Contains(err.Error(), "400000") {
			t.Fatalf("expected second text message blocked with Prerequisite and 400000 remaining, got %v", err)
		}
		if exec.calls.Load() != callsBefore {
			t.Fatalf("second text message invoked provider despite uncertain bound")
		}

		// Simulate restart (new Engine over same local state) -> message 2 MUST still be blocked!
		restartedExec := &budgetTestExecutor{bounded: true, boundMicro: 500_000, actualMicro: 300_000}
		restartedEngine := work.New(h.cfg, "", h.workerClient, h.st, restartedExec)
		restartedEngine.Log = h.logger
		restartedEngine.Now = func() time.Time { return h.now }

		if _, err := restartedEngine.Step(ctx, false); err == nil || domain.AsFault(err).Code != domain.Prerequisite {
			t.Fatalf("expected second text message still blocked after restart, got %v", err)
		}
		if restartedExec.calls.Load() != 0 {
			t.Fatalf("restarted worker invoked provider for blocked text message")
		}

		// Settle message 1 authoritatively (200,000) -> exactly once -> message 2 is now admitted!
		authReq := domain.UsageReportRequest{
			Command:              domain.Command{OperationID: "op_text_auth_settle"},
			InvocationID:         inv1ID,
			Phase:                "message",
			Provider:             "codex",
			Model:                "gpt-6.1-sol",
			Outcome:              "responded",
			CreditSource:         domain.CreditSourceProvider,
			TokenSource:          domain.TokenSourceProvider,
			Invocations:          1,
			InputTokens:          1500,
			OutputTokens:         300,
			TotalTokens:          1800,
			PremiumRequestsMicro: 200_000,
			MicroCredits:         200_000,
		}
		if _, err := api.Call[domain.UsageReportOutcome](ctx, h.workerClient, "POST", api.Path("agents", h.worker.ID, "usage"), authReq); err != nil {
			t.Fatalf("authoritative text settlement failed: %v", err)
		}
		authReplay := authReq
		authReplay.OperationID = "op_text_auth_settle_replay"
		if _, err := api.Call[domain.UsageReportOutcome](ctx, h.workerClient, "POST", api.Path("agents", h.worker.ID, "usage"), authReplay); err != nil {
			t.Fatalf("authoritative text replay failed: %v", err)
		}

		// Message 2 (500,000 <= 800,000 remaining) is now admitted and handled cleanly!
		if _, err := restartedEngine.Step(ctx, false); err != nil {
			t.Fatalf("expected message 2 admitted after authoritative settlement, got %v", err)
		}
		if restartedExec.calls.Load() != 1 {
			t.Fatalf("expected 1 provider call for message 2 after settlement, got %d", restartedExec.calls.Load())
		}
		finalBudget, err := api.Call[domain.AgentCreditBudgetStatus](ctx, h.workerClient, "GET", api.Path("agents", h.worker.ID, "budget"), nil)
		if err != nil {
			t.Fatal(err)
		}
		if finalBudget.Periods[0].UsedMicroCredits != 500_000 || finalBudget.Periods[0].ReservedMicroCredits != 0 || *finalBudget.Periods[0].RemainingMicroCredits != 500_000 {
			t.Fatalf("expected 500k total authoritative spend (200k + 300k), got %+v", finalBudget.Periods[0])
		}
	})
}
