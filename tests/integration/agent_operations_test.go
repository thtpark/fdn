//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/provider"
	"github.com/thtpark/fdn/internal/remote"
	"github.com/thtpark/fdn/internal/work"
)

type operationReadOnlyExecutor struct{ checks, invocations atomic.Int64 }

func (x *operationReadOnlyExecutor) Check(_ context.Context, name string) (provider.Health, error) {
	x.checks.Add(1)
	return provider.Health{Provider: name, Version: "1.2.3", Path: "/PRIVATE_CONTROL_PROVIDER_PATH", Authentication: "credentials-present-unverified"}, nil
}
func (x *operationReadOnlyExecutor) Invoke(context.Context, provider.Invocation) (provider.Reply, error) {
	x.invocations.Add(1)
	return provider.Reply{}, domain.Fail(domain.Provider, "remote control must not start inference")
}

func waitAgentOperation(t *testing.T, client *api.Client, id string, engines ...*work.Engine) domain.AgentOperation {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		operation, err := api.Call[domain.AgentOperation](context.Background(), client, "GET", api.Path("agent-operations", id), nil)
		if err != nil {
			t.Fatal(err)
		}
		if operation.State != "queued" && operation.State != "checking" {
			return operation
		}
		if time.Now().After(deadline) {
			for _, engine := range engines {
				var problem domain.Fault
				_, _ = engine.State.Get(context.Background(), "agent-control-problem", &problem)
				pending, _ := engine.State.PendingAgentOperationResults(context.Background(), 20)
				t.Log("retained control diagnostic", problem, "pending results", pending)
			}
			t.Fatal("independent agent operation did not finish", operation)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func startOperationWorker(t *testing.T, engine *work.Engine) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- engine.Serve(ctx, nil) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(10 * time.Second):
			t.Error("independent control loop did not join")
		}
	})
}

func closedOperationSession(t *testing.T, h *harness) domain.Session {
	t.Helper()
	ctx := context.Background()
	grant := grantFor(t, h, h.founderAgent.ID, h.workerAgent.ID, "tmux", "terminal", "")
	session, err := api.Call[domain.Session](ctx, h.founder, "POST", "/v1/sessions", domain.SessionRequest{Command: command(), GrantID: grant.ID,
		TargetID: h.workerAgent.ID, Mode: "tmux", Purpose: "terminal", Reason: "Isolated fixture, no native endpoint was opened", ExpiresAt: time.Now().Unix() + 120})
	if err != nil {
		t.Fatal(err)
	}
	close := domain.SessionChange{Command: command(), Action: "close"}
	close.ExpectedRevision = session.Revision
	session, err = api.Call[domain.Session](ctx, h.founder, "POST", api.Path("sessions", session.ID), close)
	if err != nil || session.State != "closed" {
		t.Fatal("fixture session did not close", session, err)
	}
	return session
}

func TestFounderRefreshAndClosedSessionRepairWorkWhileAgentIsPausedAndFenced(t *testing.T) {
	for _, item := range []struct {
		name  string
		proof bool
		skew  time.Duration
	}{
		{"legacy-proof-required", false, 0},
		{"durably-proven-cleanup", true, 0},
		{"target-clock-behind", true, -time.Hour},
		{"target-clock-ahead", true, time.Hour},
	} {
		t.Run(item.name, func(t *testing.T) {
			proof := item.proof
			h := newHarness(t)
			ctx := context.Background()
			pause := domain.ModeRequest{Command: command(), Mode: "manual", Reason: "Founder explicitly pauses isolated operation fixture"}
			pause.ExpectedRevision = h.workerAgent.Revision
			if _, err := api.Call[domain.Agent](ctx, h.founder, "POST", api.Path("agents", h.workerAgent.ID, "mode"), pause); err != nil {
				t.Fatal(err)
			}
			session := closedOperationSession(t, h)
			x := &operationReadOnlyExecutor{}
			engine := newEngine(t, h, &executor{})
			engine.Executor = x
			engine.Now = func() time.Time { return time.Now().Add(item.skew) }
			if err := engine.State.Put(ctx, "session-fence", remote.Fence{Active: true, ID: session.ID, CleanupProven: proof, Generation: "fence_isolated"}); err != nil {
				t.Fatal(err)
			}
			refresh, err := api.Call[domain.AgentOperation](ctx, h.founder, "POST", api.Path("agents", h.workerAgent.ID, "diagnostics"), domain.DiagnosticRefreshRequest{Command: command(), Reason: "Founder requests new safe evidence"})
			if err != nil || refresh.State != "queued" {
				t.Fatal("refresh request was not durably queued", refresh, err)
			}
			startOperationWorker(t, engine)
			refresh = waitAgentOperation(t, h.founder, refresh.ID)
			if refresh.State != "refreshed" || refresh.Result == nil || refresh.Result.Observation == nil || refresh.Result.Observation.Provider == nil {
				t.Fatal("fresh evidence was blocked by pause/fence", refresh)
			}
			observation := refresh.Result.Observation
			if observation.Provider.Authentication != "credentials-present-unverified" || observation.SessionFence == nil || observation.SessionFence.SessionID != session.ID {
				t.Fatal("fresh inspection did not preserve readiness/fence distinction", observation)
			}
			data, _ := json.Marshal(refresh)
			if strings.Contains(string(data), "PRIVATE_CONTROL_PROVIDER_PATH") {
				t.Fatal("provider private path entered remote diagnostics", string(data))
			}
			repair, err := api.Call[domain.AgentOperation](ctx, h.founder, "POST", api.Path("agents", h.workerAgent.ID, "repairs"), domain.SessionRecoveryRequest{Command: command(), SessionID: session.ID,
				ExpectedFence: observation.SessionFence.Fingerprint, Reason: "Founder authorizes only this exact closed-session fence"})
			if err != nil {
				t.Fatal(err)
			}
			repair = waitAgentOperation(t, h.founder, repair.ID, engine)
			want := "operator-required"
			if proof {
				want = "recovered"
			}
			if repair.State != want || repair.Result == nil || repair.Result.ModeAtCheck != "manual" || repair.Result.AutomationMayResume {
				t.Fatal("unsafe or misleading remote recovery result", repair)
			}
			var fence remote.Fence
			if _, err := engine.State.Get(ctx, "session-fence", &fence); err != nil || fence.Active == proof {
				t.Fatal("fence mutation did not match durable cleanup proof", fence, err)
			}
			me, err := api.Call[domain.Agent](ctx, h.worker, "GET", "/v1/me", nil)
			checks := x.checks.Load()
			if err != nil || me.Mode != "manual" || x.invocations.Load() != 0 ||
				checks < 1 || checks > int64(len(domain.ProviderNames())+1) {
				t.Fatal("remote control changed pause, inferred or exceeded bounded read-only probes", me, err, x.invocations.Load(), checks)
			}
		})
	}
}

func TestFounderDiagnosticRefreshDoesNotWaitForBlockedProviderInvocation(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	release := make(chan struct{})
	x := &executor{block: release, entered: make(chan struct{})}
	engine := newEngine(t, h, x)
	skipHealthOnboarding(t, engine)
	if _, err := api.Call[domain.Message](ctx, h.founder, "POST", "/v1/messages", domain.MessageRequest{Command: command(), RecipientID: h.workerAgent.ID,
		Body: "Isolated request held by a deterministic provider", Origin: "human", Kind: "direct", ResponseRequest: true}); err != nil {
		t.Fatal(err)
	}
	startOperationWorker(t, engine)
	select {
	case <-x.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("fixture invocation did not start")
	}
	defer close(release)
	refresh, err := api.Call[domain.AgentOperation](ctx, h.founder, "POST", api.Path("agents", h.workerAgent.ID, "diagnostics"), domain.DiagnosticRefreshRequest{Command: command(), Reason: "Read-only check during a blocked invocation"})
	if err != nil {
		t.Fatal(err)
	}
	refresh = waitAgentOperation(t, h.founder, refresh.ID)
	if refresh.State != "refreshed" || refresh.Result == nil || refresh.Result.Observation == nil {
		t.Fatal("operation waited for normal inference admission", refresh)
	}
	observation := refresh.Result.Observation
	if observation.WorkSlot != "occupied" || observation.Health == nil || observation.Health.Phase != "invoking" || x.count("message") != 1 {
		t.Fatal("refresh cancelled, reran or hid the current invocation", observation, x.count("message"))
	}
}

func TestRecoverWorkSameSecondPauseResumeGrantsNoFreshInvocation(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	var clock atomic.Int64
	clock.Store(time.Now().UTC().Truncate(time.Second).Unix())
	nowFn := func() time.Time { return time.Unix(clock.Load(), 0).UTC() }
	h.store.SetClock(nowFn)

	project := requestedHelpProject(t, h)
	task := requestedHelpTask(t, h, project.ID, "Same-second work-recovery fixture")
	x := &textPhaseExecutor{badScope: true}
	engine := newEngine(t, h, &executor{})
	engine.Executor = x
	engine.Now = nowFn
	skipHealthOnboarding(t, engine)
	if err := engine.State.Put(ctx, "session-fence", remote.Fence{}); err != nil {
		t.Fatal(err)
	}

	var status work.Status
	for attempt := 1; attempt <= domain.MaxPlanningAttempts; attempt++ {
		var err error
		status, err = engine.Step(ctx, false)
		if err == nil || domain.AsFault(err).Code != domain.Provider || len(status.TextResponseBlocks) != 1 {
			t.Fatalf("attempt %d did not quarantine invalid scope outcome: status=%+v err=%v", attempt, status, err)
		}
		if attempt < domain.MaxPlanningAttempts {
			block := status.TextResponseBlocks[0]
			if block.State != "retry-wait" || block.RetryAt <= 0 {
				t.Fatalf("attempt %d expected retry-wait block, got %+v", attempt, block)
			}
			clock.Store(block.RetryAt + 1)
		}
	}
	block := status.TextResponseBlocks[0]
	if block.State != "blocked" || block.Attempts != domain.MaxPlanningAttempts || x.count("scope") != domain.MaxPlanningAttempts {
		t.Fatalf("expected exhausted scope block, got block=%+v scopeCount=%d", block, x.count("scope"))
	}
	badJournal, err := engine.State.Journal(ctx, block.JournalID)
	if err != nil || badJournal.State != "reply-rejected" {
		t.Fatalf("expected retained reply-rejected journal, got %+v err=%v", badJournal, err)
	}
	// Mark the in-process fixture journal with an absent PID so reviewableText
	// would admit a valid recovery (proving revocation, not PID checks, blocks op1).
	badJournal.PID = 1 << 30
	if err := engine.State.SaveJournal(ctx, badJournal); err != nil {
		t.Fatal(err)
	}

	// Retain a valid pre-pause snapshot at T-1 under initial mode authority, then advance to T.
	initialMe, err := api.Call[domain.Agent](ctx, h.worker, "GET", "/v1/me", nil)
	if err != nil {
		t.Fatal(err)
	}
	prior := clock.Load()
	recoveryID := domain.Hash(fmt.Sprintf("recheck/v1/%s/%s/%s/%s/%d/%d",
		block.JournalID, block.ActionHash, block.State, block.Basis, block.Attempts, block.RetryAt))
	item := domain.OperationRecovery{
		ID: recoveryID, Phase: block.Phase, TaskID: block.TaskID, State: "blocked",
		BlockedSinceAt: block.CreatedAt, NextRetryAt: block.RetryAt, Attempts: block.Attempts, WaitingCount: 1,
		Reason: "The returned decision did not meet the phase contract.", NextAction: "Inspect the retained evidence on the worker. Fresh review requires exact local recovery.",
	}
	priorReport := domain.OperationRecoveryReport{
		ObservedAt: prior, Mode: "ai", AgentRevision: initialMe.Revision, Items: []domain.OperationRecovery{item},
	}
	if _, err := api.Call[domain.OperationRecheckReceipt](ctx, h.worker, "POST", api.Path("agents", h.workerAgent.ID, "recovery-status"), priorReport); err != nil {
		t.Fatal(err)
	}
	clock.Store(prior + 1)
	fixed := clock.Load()
	// Capture a pre-pause report at ObservedAt=T (fixed) before pause/resume, holding it unsent until T+1.
	delayedPrePause := domain.OperationRecoveryReport{
		ObservedAt: fixed, Mode: "ai", AgentRevision: initialMe.Revision, Items: []domain.OperationRecovery{item},
	}
	health := domain.WorkerHealth{
		Version: domain.WorkerHealthVersion, Sequence: 100, ObservedAt: fixed, Mode: "ai",
		PreferredProvider: "codex", Provider: "codex", ProviderVersion: "1.2.3", Model: "fixture-model",
		Authentication: "authenticated", AuthenticationObservedAt: fixed, Phase: "blocked",
		PhaseStartedAt: fixed, Blocker: "provider-reply-invalid", BlockedSinceAt: fixed,
		JournalID: badJournal.ID, TaskID: task.ID, Problems: []domain.HealthProblem{},
	}
	if _, err := h.store.HeartbeatWithHealth(ctx, h.workerAgent.ID, &health); err != nil {
		t.Fatal(err)
	}

	req1 := domain.AgentResetRequest{Command: command(), Reason: "Authorize single fresh review before pause"}
	op1, err := api.Call[domain.AgentOperation](ctx, h.founder, "POST", api.Path("agents", h.workerAgent.ID, "recover-work"), req1)
	if err != nil || op1.Kind != "work-recovery" || op1.State != "queued" || op1.CreatedAt != fixed || op1.ExpectedFence != recoveryID {
		t.Fatalf("unexpected initial work-recovery: %+v err=%v", op1, err)
	}

	// Pause and resume in the exact same Unix second as op1.CreatedAt.
	setMode := func(mode, reason string) domain.Agent {
		t.Helper()
		me, err := api.Call[domain.Agent](ctx, h.worker, "GET", "/v1/me", nil)
		if err != nil {
			t.Fatal(err)
		}
		cmd := command()
		cmd.ExpectedRevision = me.Revision
		updated, err := api.Call[domain.Agent](ctx, h.founder, "POST", api.Path("agents", h.workerAgent.ID, "mode"), domain.ModeRequest{Command: cmd, Mode: mode, Reason: reason})
		if err != nil {
			t.Fatal(err)
		}
		return updated
	}
	paused := setMode("manual", "Founder same-second pause")
	resumed := setMode("ai", "Founder same-second resume")
	if paused.ModeChangedAt != fixed || resumed.ModeChangedAt != fixed || resumed.Mode != "ai" {
		t.Fatalf("expected same-second pause/resume at %d, got paused=%d resumed=%d mode=%s", fixed, paused.ModeChangedAt, resumed.ModeChangedAt, resumed.Mode)
	}

	// Original control must remain rejected on read, omitted from delivery, denied on checking, and rejected on replay.
	view, err := api.Call[domain.AgentOperation](ctx, h.founder, "GET", api.Path("agent-operations", op1.ID), nil)
	if err != nil || view.State != "rejected" || view.Result == nil || view.Result.Code != "authority-changed" {
		t.Fatalf("revoked work-recovery not projected rejected: %+v err=%v", view, err)
	}
	pending, err := api.Call[domain.Page[domain.AgentOperation]](ctx, h.worker, "GET", "/v1/agent-operations", nil)
	if err != nil || len(pending.Items) != 0 {
		t.Fatalf("revoked work-recovery remained deliverable: %+v err=%v", pending, err)
	}
	checkCmd := command()
	checkCmd.ExpectedRevision = op1.Revision
	if _, err := api.Call[domain.AgentOperation](ctx, h.worker, "POST", api.Path("agent-operations", op1.ID, "result"), domain.AgentOperationReport{Command: checkCmd, State: "checking"}); err == nil || domain.AsFault(err).Code != domain.Denied {
		t.Fatalf("revoked work-recovery allowed checking: %v", err)
	}
	replay1, err := api.Call[domain.AgentOperation](ctx, h.founder, "POST", api.Path("agents", h.workerAgent.ID, "recover-work"), req1)
	if err != nil || replay1.ID != op1.ID || replay1.State != "rejected" || replay1.Result == nil || replay1.Result.Code != "authority-changed" {
		t.Fatalf("exact replay revived revoked work-recovery: %+v err=%v", replay1, err)
	}

	// Stored pre-pause snapshot must not authorize a new control.
	if _, err := api.Call[domain.AgentOperation](ctx, h.founder, "POST", api.Path("agents", h.workerAgent.ID, "recover-work"), domain.AgentResetRequest{Command: command(), Reason: "Pre-pause stored snapshot"}); err == nil || domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatalf("stored pre-pause snapshot authorized new control: %v", err)
	}

	// Advance server clock to T+1 BEFORE first delivery of the ObservedAt=T pre-pause report.
	// Neither that delayed pre-pause report, a forward-skewed pre-pause report, nor a delayed manual-mode report may be relabeled or authorize recovery.
	clock.Store(fixed + 1)
	for _, stale := range []domain.OperationRecoveryReport{
		delayedPrePause,
		{ObservedAt: fixed + 3600, Mode: "ai", AgentRevision: initialMe.Revision, Items: []domain.OperationRecovery{item}},
		{ObservedAt: fixed, Mode: "manual", AgentRevision: paused.Revision, Items: []domain.OperationRecovery{item}},
	} {
		if _, err := api.Call[domain.OperationRecheckReceipt](ctx, h.worker, "POST", api.Path("agents", h.workerAgent.ID, "recovery-status"), stale); err == nil || domain.AsFault(err).Code != domain.Conflict {
			t.Fatalf("delayed pre-resume report %+v was not rejected: %v", stale, err)
		}
	}
	if _, err := api.Call[domain.AgentOperation](ctx, h.founder, "POST", api.Path("agents", h.workerAgent.ID, "recover-work"), domain.AgentResetRequest{Command: command(), Reason: "Delayed pre-pause snapshot"}); err == nil || domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatalf("delayed pre-pause snapshot authorized new control: %v", err)
	}

	// Allow future scope replies to succeed, then start the real worker loop at T+1 before any post-resume status is delivered.
	// Wait for startup environment publication and work scans to settle before queueing op2 so work-recovery
	// never races startup work.lock/mode-control.lock acquisition on slower runners.
	x.mu.Lock()
	x.badScope = false
	x.mu.Unlock()
	startOperationWorker(t, engine)
	settleDeadline := time.Now().Add(15 * time.Second)
	for {
		env, envErr := api.Call[domain.AgentEnvironment](ctx, h.founder, "GET", api.Path("agents", h.workerAgent.ID, "environment"), nil)
		var control work.ModeControl
		foundControl, ctrlErr := engine.State.Get(ctx, "automation-control", &control)
		if envErr == nil && len(env.Computers) > 0 &&
			ctrlErr == nil && foundControl && control.Mode == "ai" && control.Revision == resumed.Revision {
			break
		}
		if time.Now().After(settleDeadline) {
			t.Fatalf("worker startup loops did not settle: env=%+v (%v) control=%+v found=%v (%v)",
				env, envErr, control, foundControl, ctrlErr)
		}
		time.Sleep(20 * time.Millisecond)
	}
	barrier, err := api.Call[domain.AgentOperation](ctx, h.founder, "POST", api.Path("agents", h.workerAgent.ID, "diagnostics"), domain.DiagnosticRefreshRequest{Command: command(), Reason: "Deterministic worker control-loop barrier"})
	if err != nil {
		t.Fatal(err)
	}
	if got := waitAgentOperation(t, h.founder, barrier.ID, engine); got.State != "refreshed" {
		t.Fatalf("barrier diagnostics did not finish: %+v", got)
	}
	type updateGen struct {
		Requested uint64 `json:"requested"`
		Handled   uint64 `json:"handled"`
	}
	type daemonUpdates struct {
		Work       updateGen `json:"work"`
		Mode       updateGen `json:"mode"`
		Operations updateGen `json:"operations"`
	}
	for {
		var updates daemonUpdates
		foundUpdates, updatesErr := engine.State.Get(ctx, "daemon-updates", &updates)
		if updatesErr == nil && foundUpdates &&
			updates.Work.Requested > 0 && updates.Work.Handled >= updates.Work.Requested &&
			updates.Mode.Requested > 0 && updates.Mode.Handled >= updates.Mode.Requested &&
			updates.Operations.Requested > 0 && updates.Operations.Handled >= updates.Operations.Requested {
			break
		}
		if time.Now().After(settleDeadline) {
			t.Fatalf("worker startup work scan did not settle: updates=%+v found=%v err=%v", updates, foundUpdates, updatesErr)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if x.count("scope") != domain.MaxPlanningAttempts {
		t.Fatalf("revoked work-recovery or delayed pre-pause report granted fresh inference: scopeCount=%d want=%d", x.count("scope"), domain.MaxPlanningAttempts)
	}
	retained, err := engine.State.Journal(ctx, badJournal.ID)
	if err != nil || retained.State != "reply-rejected" {
		t.Fatalf("revoked work-recovery mutated retained journal: %+v err=%v", retained, err)
	}
	currentStatus, err := engine.Status(ctx)
	if err != nil || len(currentStatus.TextResponseBlocks) != 1 || currentStatus.TextResponseBlocks[0].State != "blocked" {
		t.Fatalf("revoked work-recovery mutated text response fence: %+v err=%v", currentStatus.TextResponseBlocks, err)
	}

	// Submit a genuinely post-resume observation under resumed.Revision and verify a new work-recovery grants exactly one review while op1 stays rejected.
	postResume := domain.OperationRecoveryReport{
		ObservedAt: fixed + 1, Mode: "ai", AgentRevision: resumed.Revision, Items: []domain.OperationRecovery{item},
	}
	if _, err := api.Call[domain.OperationRecheckReceipt](ctx, h.worker, "POST", api.Path("agents", h.workerAgent.ID, "recovery-status"), postResume); err != nil {
		t.Fatal(err)
	}
	if _, err := api.Call[domain.AgentOperation](ctx, h.worker, "POST", api.Path("agent-operations", op1.ID, "result"), domain.AgentOperationReport{Command: checkCmd, State: "checking"}); err == nil || domain.AsFault(err).Code != domain.Denied {
		t.Fatalf("fresh post-resume snapshot revived original revoked control: %v", err)
	}
	req2 := domain.AgentResetRequest{Command: command(), Reason: "Authorize single fresh review after post-resume snapshot"}
	op2, err := api.Call[domain.AgentOperation](ctx, h.founder, "POST", api.Path("agents", h.workerAgent.ID, "recover-work"), req2)
	if err != nil || op2.ID == op1.ID || op2.Kind != "work-recovery" || op2.State != "queued" {
		t.Fatalf("post-resume work-recovery failed: %+v err=%v", op2, err)
	}
	done2 := waitAgentOperation(t, h.founder, op2.ID, engine)
	if done2.State != "recovered" || done2.Result == nil || done2.Result.Code != "review-authorized" {
		t.Fatalf("post-resume work-recovery did not authorize review: %+v result=%+v", done2, done2.Result)
	}
	deadline := time.Now().Add(10 * time.Second)
	for x.count("scope") != domain.MaxPlanningAttempts+1 {
		if time.Now().After(deadline) {
			t.Fatalf("post-resume authorized review never ran: scopeCount=%d", x.count("scope"))
		}
		time.Sleep(20 * time.Millisecond)
	}
	retained, err = engine.State.Journal(ctx, badJournal.ID)
	if err != nil || retained.State != "abandoned" || string(retained.Reply) != string(badJournal.Reply) {
		t.Fatalf("post-resume review did not retain original rejected reply as abandoned: %+v err=%v", retained, err)
	}
	replay2, err := api.Call[domain.AgentOperation](ctx, h.founder, "POST", api.Path("agents", h.workerAgent.ID, "recover-work"), req2)
	if err != nil || replay2.ID != op2.ID || replay2.State != "recovered" {
		t.Fatalf("exact replay of recovered work-recovery changed: %+v err=%v", replay2, err)
	}
}
