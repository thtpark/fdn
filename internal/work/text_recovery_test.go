package work_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

type recoveryFixtureExecutor struct {
	mu           sync.Mutex
	overridePath string
	managedPath  string
	workingPath  string
	workingModel string
	models       []string
	invocations  []provider.Invocation
}

func (x *recoveryFixtureExecutor) Check(_ context.Context, name string) (provider.Health, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	path := x.overridePath
	if path == "" {
		path = x.managedPath
	}
	return provider.Health{
		Provider:       name,
		Version:        "1.0.112",
		Path:           path,
		Authentication: "authenticated",
		Models:         append([]string(nil), x.models...),
	}, nil
}

func (x *recoveryFixtureExecutor) CheckManaged(_ context.Context, name string) (provider.Health, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.managedPath == "" {
		return provider.Health{}, domain.Fail(domain.Prerequisite, "no managed provider installed")
	}
	return provider.Health{
		Provider:       name,
		Version:        "1.0.112",
		Path:           x.managedPath,
		Authentication: "authenticated",
		Models:         append([]string(nil), x.models...),
	}, nil
}

func (x *recoveryFixtureExecutor) Invoke(_ context.Context, inv provider.Invocation) (provider.Reply, error) {
	_, raw, ok := strings.Cut(inv.Prompt, "\nFDN_CONTEXT_JSON\n")
	if !ok {
		return provider.Reply{}, domain.Fail(domain.Internal, "missing context JSON")
	}
	var launch work.Launch
	if err := json.Unmarshal([]byte(raw), &launch); err != nil {
		return provider.Reply{}, err
	}
	x.mu.Lock()
	x.invocations = append(x.invocations, inv)
	workingPath := x.workingPath
	workingModel := x.workingModel
	x.mu.Unlock()

	if launch.Phase == "onboarding" {
		return provider.Reply{Outcome: "reviewed", Summary: "Capabilities reviewed.", Evidence: []string{"inventory"}}, nil
	}
	if launch.Phase == "scope" {
		return provider.Reply{
			Outcome:   "paused",
			Summary:   "Need clarification on deployment target.",
			Questions: []provider.Question{{Body: "Which environment should this target?"}},
		}, nil
	}
	if workingPath != "" && inv.Path != workingPath {
		return provider.Reply{}, provider.FailProviderStage(provider.StageProcessFailed, "wrapper rejected model flag")
	}
	if workingModel != "*" && inv.Model != workingModel {
		return provider.Reply{}, provider.FailProviderStage(provider.StageProcessFailed, "provider rejected requested model")
	}
	noResp := false
	return provider.Reply{
		Outcome:           "responded",
		Summary:           "All clear — replied using " + inv.Provider + " (" + inv.Model + ").",
		Evidence:          []string{},
		ResponseRequested: &noResp,
	}, nil
}

func (x *recoveryFixtureExecutor) count() int {
	x.mu.Lock()
	defer x.mu.Unlock()
	return len(x.invocations)
}

func newRoomRecoveryEnv(t *testing.T, exec provider.Executor, providerOverride string) (context.Context, *api.Client, *api.Client, domain.Agent, domain.Agent, *work.Engine, *time.Time) {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	storeDir := filepath.Join(root, "server")
	if err := os.MkdirAll(storeDir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := foundation.OpenWithFiles(ctx, filepath.Join(storeDir, "foundation.sqlite"),
		foundation.FileStoreOptions{
			Permissions: filestore.PermissionFunc(func(context.Context, string, []uint32) error { return nil }),
		})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	founder, err := testidentity.Register(ctx, store, "", "Founder", 5300)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := testidentity.Register(ctx, store, founder.ID, "Agent1", 5301)
	if err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv, err := api.NewAuthenticated(store, logger, func(*http.Request) (domain.Agent, error) {
		return founder, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })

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
	founderClient := clientFor(founder.ID)
	agentClient := clientFor(agent.ID)

	wDir := filepath.Join(root, "agent1")
	if err := os.MkdirAll(wDir, 0700); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultWorker(filepath.Join(wDir, "state"))
	cfg.WorkspaceRoot = filepath.Join(wDir, "workspaces")
	cfg.AllowWorkspaceTools = true
	cfg.Mode = "ai"
	cfg.Provider = "copilot"
	cfg.Model = "gpt-6.2-sol"
	if providerOverride != "" {
		cfg.ProviderPaths["copilot"] = providerOverride
	}
	cfg.CAFile = filepath.Join(wDir, "state", "ca.pem")
	cfg.CredentialFile = filepath.Join(wDir, "state", "cred.json")
	state, err := local.Open(ctx, cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })

	eng := work.New(cfg, "", agentClient, state, exec)
	eng.Log = logger
	now := time.Now().UTC()
	eng.Now = func() time.Time { return now }
	return ctx, founderClient, agentClient, founder, agent, eng, &now
}

func TestBrokenProviderPathsOverrideAutoRecoversViaManagedExecutableAndNotifiesFounder(t *testing.T) {
	exec := &recoveryFixtureExecutor{
		overridePath: "/opt/legacy/copilot.py",
		managedPath:  "/opt/managed/copilot",
		workingPath:  "/opt/managed/copilot",
		workingModel: "*",
		models:       []string{"gpt-6.2-sol"},
	}
	ctx, founderClient, _, _, agent, eng, _ := newRoomRecoveryEnv(t, exec, "/opt/legacy/copilot.py")

	// Onboarding step.
	if _, err := eng.Step(ctx, false); err != nil {
		t.Fatal(err)
	}

	room, err := api.Call[domain.MessageRoom](ctx, founderClient, "POST", "/v1/rooms", domain.RoomCreateRequest{
		Command:   domain.Command{OperationID: domain.NewID("op")},
		Kind:      domain.RoomKindDirect,
		MemberIDs: []string{agent.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	for idx := range 2 {
		if _, err := api.Call[domain.RoomMessage](ctx, founderClient, "POST", api.Path("rooms", room.ID, "messages"), domain.RoomMessageRequest{
			Command: domain.Command{OperationID: domain.NewID("op")},
			Body:    "Ping from Founder",
			Origin:  "human",
		}); err != nil {
			t.Fatal(err)
		}
		st, err := eng.Step(ctx, false)
		if err != nil || st.State != "message" || len(st.TextResponseBlocks) != 0 {
			t.Fatalf("message %d should auto-recover via managed binary, got status=%+v err=%v", idx+1, st, err)
		}
	}

	roomMsgs, err := api.Call[domain.Page[domain.RoomMessage]](ctx, founderClient, "GET", api.Path("rooms", room.ID, "messages")+"?limit=20", nil)
	if err != nil {
		t.Fatal(err)
	}
	replies := 0
	for _, msg := range roomMsgs.Items {
		if msg.SenderID == agent.ID && strings.Contains(msg.Body, "All clear") {
			replies++
		}
	}
	if replies != 2 {
		t.Fatalf("expected 2 immediate auto-recovered room replies, got %d in %+v", replies, roomMsgs.Items)
	}

	inbox, err := api.Call[domain.Page[domain.Message]](ctx, founderClient, "GET", "/v1/messages?limit=20", nil)
	if err != nil {
		t.Fatal(err)
	}
	recoveryNotices := 0
	for _, msg := range inbox.Items {
		if msg.Origin == "service" && msg.Kind == "direct" && strings.Contains(msg.Body, "Auto-recovered") {
			recoveryNotices++
			if msg.ResponseRequest || !strings.Contains(msg.Body, "provider_paths.copilot") || strings.Contains(msg.Body, "/opt/") {
				t.Fatalf("unexpected recovery notice format or leaked local path: %+v", msg)
			}
		}
	}
	if recoveryNotices != 1 {
		t.Fatalf("expected exactly 1 deduplicated Founder auto-recovery notice across 2 messages, got %d", recoveryNotices)
	}
}

func TestRoomMessageFailurePostsActionableErrorSurfacesHealthBlockerAndAutoUnblocksOnPreferenceChange(t *testing.T) {
	exec := &recoveryFixtureExecutor{
		overridePath: "/opt/managed/copilot",
		workingPath:  "/opt/managed/copilot",
		workingModel: "gpt-6.1-sol",
		models:       []string{"gpt-6.2-sol", "gpt-6.1-sol"},
	}
	ctx, founderClient, _, _, agent, eng, _ := newRoomRecoveryEnv(t, exec, "")

	// Onboarding step.
	if _, err := eng.Step(ctx, false); err != nil {
		t.Fatal(err)
	}

	// Create an assigned task that enters Waiting for clarification so we prove it never masks a message provider error.
	project, err := api.Call[domain.Project](ctx, founderClient, "POST", "/v1/projects", domain.ProjectRequest{
		Command: domain.Command{OperationID: domain.NewID("op")},
		Name:    "Clarification Fixture",
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := api.Call[domain.Task](ctx, founderClient, "POST", "/v1/tasks", domain.TaskRequest{
		Command:            domain.Command{OperationID: domain.NewID("op")},
		ProjectID:          project.ID,
		Title:              "Ambiguous deployment task",
		Description:        "Deploy service to target environment.",
		AcceptanceCriteria: "Target confirmed and verified.",
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err = api.Call[domain.Task](ctx, founderClient, "POST", api.Path("tasks", task.ID, "change"), domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision},
		Kind:    "assign",
		AgentID: agent.ID,
		Reason:  "assign",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Call[domain.Task](ctx, founderClient, "POST", api.Path("tasks", task.ID, "change"), domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision},
		Kind:    "status",
		Status:  domain.Todo,
		Reason:  "ready for scope",
	}); err != nil {
		t.Fatal(err)
	}
	// Scope step pauses task for clarification.
	if _, err := eng.Step(ctx, false); err != nil {
		t.Fatal(err)
	}

	// Founder sends a room message while gpt-6.2-sol and empty-model fallback both fail (only gpt-6.1-sol works).
	room, err := api.Call[domain.MessageRoom](ctx, founderClient, "POST", "/v1/rooms", domain.RoomCreateRequest{
		Command:   domain.Command{OperationID: domain.NewID("op")},
		Kind:      domain.RoomKindDirect,
		MemberIDs: []string{agent.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	sent, err := api.Call[domain.RoomMessage](ctx, founderClient, "POST", api.Path("rooms", room.ID, "messages"), domain.RoomMessageRequest{
		Command: domain.Command{OperationID: domain.NewID("op")},
		Body:    "Are you stuck?",
		Origin:  "human",
	})
	if err != nil {
		t.Fatal(err)
	}

	st, err := eng.Step(ctx, false)
	if err != nil {
		t.Fatalf("fenced room message should not abort Step: %v", err)
	}
	if st.Health == nil || st.Health.Blocker != string(provider.StageProcessFailed) || st.ActivityText != "Blocked after provider execution error" {
		t.Fatalf("expected provider-process-failed blocker instead of clarification mask, got health=%+v activity=%q", st.Health, st.ActivityText)
	}

	// Verify transparent room error reply was posted once and unchanged polling neither loops nor duplicates it.
	callsAfterFirstFailure := exec.count()
	for range 2 {
		st, err = eng.Step(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		if st.Health == nil || st.Health.Blocker != string(provider.StageProcessFailed) {
			t.Fatalf("unchanged poll lost concrete provider-process-failed blocker: %+v", st.Health)
		}
	}
	if exec.count() != callsAfterFirstFailure {
		t.Fatalf("unchanged polling repeated broken model invocation: before=%d after=%d", callsAfterFirstFailure, exec.count())
	}

	roomMsgs, err := api.Call[domain.Page[domain.RoomMessage]](ctx, founderClient, "GET", api.Path("rooms", room.ID, "messages")+"?limit=20", nil)
	if err != nil {
		t.Fatal(err)
	}
	errorNotices := 0
	for _, msg := range roomMsgs.Items {
		if msg.SenderID == agent.ID && strings.Contains(msg.Body, "Could not reply to @"+sent.ID+" yet") {
			errorNotices++
			if msg.ResponseRequest || !strings.Contains(msg.Body, "provider-process-failed") || !strings.Contains(msg.Body, "agent preferences") {
				t.Fatalf("room error notice missing actionable guidance: %+v", msg)
			}
		}
	}
	if errorNotices != 1 {
		t.Fatalf("expected 1 idempotent room error notice, got %d in %+v", errorNotices, roomMsgs.Items)
	}

	// Verify permission handoff to Founder includes phase, provider/model, stage, and remote preferences guidance.
	inbox, err := api.Call[domain.Page[domain.Message]](ctx, founderClient, "GET", "/v1/messages?limit=20", nil)
	if err != nil {
		t.Fatal(err)
	}
	foundPermission := false
	for _, msg := range inbox.Items {
		if msg.Kind == "permission" {
			foundPermission = true
			for _, snippet := range []string{"Controller phase: message", "Provider: copilot (model gpt-6.2-sol)", "Failure stage: provider-process-failed", "agent-cli agent preferences " + agent.ID} {
				if !strings.Contains(msg.Body, snippet) {
					t.Fatalf("permission handoff missing %q:\n%s", snippet, msg.Body)
				}
			}
		}
	}
	if !foundPermission {
		t.Fatal("missing permission handoff in Founder inbox")
	}

	// Founder fixes model preference remotely — no SSH, no manual work recover!
	prov, nextModel := "copilot", "gpt-6.1-sol"
	if _, err := api.Call[domain.ProviderPreferences](ctx, founderClient, "POST", api.Path("agents", agent.ID, "preferences"), domain.AgentPreferencesRequest{
		Command:  domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: 1},
		Provider: &prov,
		Model:    &nextModel,
		Reason:   "Switch away from rejected model",
	}); err != nil {
		t.Fatal(err)
	}

	recoveredStatus, err := eng.Step(ctx, false)
	if err != nil || recoveredStatus.State != "message" || len(recoveredStatus.TextResponseBlocks) != 0 {
		t.Fatalf("expected preference change to auto-unblock and answer message, got status=%+v err=%v", recoveredStatus, err)
	}

	roomMsgs, err = api.Call[domain.Page[domain.RoomMessage]](ctx, founderClient, "GET", api.Path("rooms", room.ID, "messages")+"?limit=20", nil)
	if err != nil {
		t.Fatal(err)
	}
	answered := false
	for _, msg := range roomMsgs.Items {
		if msg.SenderID == agent.ID && strings.Contains(msg.Body, "All clear — replied using copilot (gpt-6.1-sol).") {
			answered = true
		}
	}
	if !answered {
		t.Fatalf("expected original room message to be answered after auto-unblock: %+v", roomMsgs.Items)
	}

	inbox, err = api.Call[domain.Page[domain.Message]](ctx, founderClient, "GET", "/v1/messages?limit=20", nil)
	if err != nil {
		t.Fatal(err)
	}
	unblockNotified := false
	for _, msg := range inbox.Items {
		if msg.Origin == "service" && msg.Kind == "direct" && strings.Contains(msg.Body, "Auto-recovered previously blocked") {
			unblockNotified = true
		}
	}
	if !unblockNotified {
		t.Fatalf("expected Founder auto-unblock notification after remote preference fix: %+v", inbox.Items)
	}
}

func TestLegacySignaturelessTextFailedFenceSelfHealsOnceWithoutInfiniteLoop(t *testing.T) {
	exec := &recoveryFixtureExecutor{
		overridePath: "/opt/legacy/copilot.py",
		workingPath:  "/opt/managed/copilot",
		workingModel: "*",
		models:       []string{"gpt-6.2-sol"},
	}
	ctx, founderClient, _, _, agent, eng, _ := newRoomRecoveryEnv(t, exec, "/opt/legacy/copilot.py")

	if _, err := eng.Step(ctx, false); err != nil {
		t.Fatal(err)
	}

	room, err := api.Call[domain.MessageRoom](ctx, founderClient, "POST", "/v1/rooms", domain.RoomCreateRequest{
		Command:   domain.Command{OperationID: domain.NewID("op")},
		Kind:      domain.RoomKindDirect,
		MemberIDs: []string{agent.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	sent, err := api.Call[domain.RoomMessage](ctx, founderClient, "POST", api.Path("rooms", room.ID, "messages"), domain.RoomMessageRequest{
		Command: domain.Command{OperationID: domain.NewID("op")},
		Body:    "Hello from pre-0.3.73",
		Origin:  "human",
	})
	if err != nil {
		t.Fatal(err)
	}

	// First failure writes a 0.3.73 block; rewrite it without ProviderSignature to simulate a pre-0.3.73 retained fence.
	st, err := eng.Step(ctx, false)
	if err != nil || len(st.TextResponseBlocks) != 1 {
		t.Fatalf("expected 1 blocked fence, got %+v err=%v", st, err)
	}
	legacy := st.TextResponseBlocks[0]
	legacy.ProviderSignature = ""
	legacy.AutoRecoveredBy = ""
	journal, err := eng.State.Journal(ctx, legacy.JournalID)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.State.SaveTextResponse(ctx, journal, legacy.ActionHash, legacy); err != nil {
		t.Fatal(err)
	}

	// While still broken, 0.3.73 probes once, records the signature, and does not loop on subsequent polls.
	before := exec.count()
	if _, err := eng.Step(ctx, false); err != nil {
		t.Fatal(err)
	}
	afterOneProbe := exec.count()
	if afterOneProbe <= before {
		t.Fatalf("expected legacy signatureless fence to be probed once: before=%d after=%d", before, afterOneProbe)
	}
	for range 2 {
		if _, err := eng.Step(ctx, false); err != nil {
			t.Fatal(err)
		}
	}
	if exec.count() != afterOneProbe {
		t.Fatalf("legacy fence probe looped on unchanged broken config: afterOne=%d current=%d", afterOneProbe, exec.count())
	}

	// Once managed binary is available, the next poll unblocks and replies automatically without manual work recover.
	exec.mu.Lock()
	exec.managedPath = "/opt/managed/copilot"
	exec.mu.Unlock()

	recovered, err := eng.Step(ctx, false)
	if err != nil || recovered.State != "message" || len(recovered.TextResponseBlocks) != 0 {
		t.Fatalf("expected managed binary availability to self-heal stuck message, got %+v err=%v", recovered, err)
	}
	roomMsgs, err := api.Call[domain.Page[domain.RoomMessage]](ctx, founderClient, "GET", api.Path("rooms", room.ID, "messages")+"?limit=20", nil)
	if err != nil {
		t.Fatal(err)
	}
	replied := false
	for _, msg := range roomMsgs.Items {
		if msg.SenderID == agent.ID && msg.ReplyToID == sent.ID && strings.Contains(msg.Body, "All clear") {
			replied = true
		}
	}
	if !replied {
		t.Fatalf("expected reply to @%s after legacy self-heal: %+v", sent.ID, roomMsgs.Items)
	}
}
