package work_test

import (
	"context"
	"fmt"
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

type usageFakeExecutor struct {
	creditsPerCall int64
}

func (f *usageFakeExecutor) Check(_ context.Context, name string) (provider.Health, error) {
	return provider.Health{
		Provider:       name,
		Version:        "1.0.0",
		Path:           "/bin/echo",
		Authentication: "authenticated",
		Models:         []string{"gpt-6.1-sol"},
	}, nil
}

func (f *usageFakeExecutor) Invoke(_ context.Context, inv provider.Invocation) (provider.Reply, error) {
	_, raw, ok := strings.Cut(inv.Prompt, "\nFDN_CONTEXT_JSON\n")
	if !ok {
		return provider.Reply{}, domain.Fail(domain.Internal, "missing context JSON")
	}
	var launch work.Launch
	if err := config.Decode([]byte(raw), &launch); err != nil {
		return provider.Reply{}, err
	}
	if inv.OnUsage != nil {
		inv.OnUsage(provider.ObservedUsage{
			Provider:             inv.Provider,
			Model:                "gpt-6.1-sol",
			CreditSource:         domain.CreditSourceProvider,
			TokenSource:          domain.TokenSourceProvider,
			Invocations:          1,
			InputTokens:          2500,
			CachedInputTokens:    1000,
			OutputTokens:         400,
			TotalTokens:          2900,
			PremiumRequestsMicro: f.creditsPerCall,
			MicroCredits:         f.creditsPerCall,
			DurationMS:           420,
		})
	}
	if launch.Phase == "onboarding" {
		return provider.Reply{Outcome: "reviewed", Summary: "Onboarding complete", Evidence: []string{}, Questions: []provider.Question{}, AnswerIDs: []string{}}, nil
	}
	falseVal := false
	return provider.Reply{
		Outcome:           "responded",
		Summary:           "Handled message cleanly",
		Evidence:          []string{},
		Questions:         []provider.Question{},
		AnswerIDs:         []string{},
		ResponseRequested: &falseVal,
	}, nil
}

func TestWorkerAutomaticallyRecordsUsageOverBinaryProtocolAndFounderManagesIt(t *testing.T) {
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
	defer store.Close()

	founder, err := testidentity.Register(ctx, store, "", "Founder", 5200)
	if err != nil {
		t.Fatal(err)
	}
	workerAgent, err := testidentity.Register(ctx, store, founder.ID, "Worker1", 5201)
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
	defer srv.Close()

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
	workerClient := clientFor(workerAgent.ID)

	wDir := filepath.Join(root, "worker1")
	if err := os.MkdirAll(wDir, 0700); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(wDir, "state")
	st, err := local.Open(ctx, stateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.BindIdentity(ctx, workerAgent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RefreshInventory(ctx, map[string]string{"copilot": "/bin/echo"}); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultWorker(stateDir)
	cfg.Mode = "ai"
	cfg.Provider = "copilot"
	exec := &usageFakeExecutor{creditsPerCall: 1_000_000} // 1.0 credit per invocation
	engine := work.New(cfg, "", workerClient, st, exec)
	engine.Log = logger

	// Step 1: onboarding runs 1 invocation (1.0 credit).
	if _, err := engine.Step(ctx, false); err != nil {
		t.Fatalf("onboarding step failed: %v", err)
	}
	// Step 2: Founder sends a direct room message; worker replies (another 1.0 credit => 2.0 credits total).
	room, err := api.Call[domain.MessageRoom](ctx, founderClient, "POST", "/v1/rooms", domain.RoomCreateRequest{
		Command:   domain.Command{OperationID: "op_room_create"},
		Kind:      domain.RoomKindDirect,
		MemberIDs: []string{workerAgent.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Call[domain.RoomMessage](ctx, founderClient, "POST", api.Path("rooms", room.ID, "messages"), domain.RoomMessageRequest{
		Command: domain.Command{OperationID: "op_room_msg"},
		Body:    "Status check",
		Origin:  "human",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Step(ctx, false); err != nil {
		t.Fatalf("message step failed: %v", err)
	}

	// Worker can view current usage summary (2.0 credits, 2 invocations, 5800 tokens),
	// and Agent record also projects Usage.
	usageSummary, err := api.Call[domain.AgentCreditUsage](ctx, workerClient, "GET", api.Path("agents", workerAgent.ID, "usage"), nil)
	if err != nil || usageSummary.Totals.Credits != "2" || usageSummary.Totals.Invocations != 2 || usageSummary.Totals.TotalTokens != 5800 {
		t.Fatalf("unexpected worker usage summary: %+v err=%v", usageSummary, err)
	}
	agentRecord, err := api.Call[domain.Agent](ctx, workerClient, "GET", api.Path("agents", workerAgent.ID), nil)
	if err != nil || agentRecord.Usage == nil || agentRecord.Usage.Totals.Credits != "2" {
		t.Fatalf("expected projected Agent.Usage=2, got %+v err=%v", agentRecord.Usage, err)
	}

	// Non-Founder worker is denied date-range query and reset over binary protocol.
	now := time.Now().UTC().Unix()
	queryPath := fmt.Sprintf("/v1/usage?start=%d&end=%d", now-3600, now+3600)
	if _, err := api.Call[domain.UsageQueryResult](ctx, workerClient, "GET", queryPath, nil); domain.AsFault(err).Code != domain.Denied {
		t.Fatalf("expected non-Founder /v1/usage to fail with Denied, got %v", err)
	}
	if _, err := api.Call[domain.AgentCreditUsage](ctx, workerClient, "POST", api.Path("agents", workerAgent.ID, "usage", "reset"), domain.UsageResetRequest{
		Command: domain.Command{OperationID: "op_worker_reset_denied"},
		Reason:  "Attempt worker reset",
	}); domain.AsFault(err).Code != domain.Denied {
		t.Fatalf("expected non-Founder reset to fail with Denied, got %v", err)
	}

	// Founder queries by date range and resets worker usage; historical query still retains the 2.0 credits.
	queried, err := api.Call[domain.UsageQueryResult](ctx, founderClient, "GET", queryPath, nil)
	if err != nil || queried.Totals.Credits != "2" || len(queried.Events) != 2 {
		t.Fatalf("Founder date-range query failed: %+v err=%v", queried, err)
	}
	afterReset, err := api.Call[domain.AgentCreditUsage](ctx, founderClient, "POST", api.Path("agents", workerAgent.ID, "usage", "reset"), domain.UsageResetRequest{
		Command: domain.Command{OperationID: "op_founder_reset_worker", ExpectedRevision: usageSummary.Revision},
		Reason:  "Reset counter after sprint",
	})
	if err != nil || afterReset.Totals.Credits != "0" || afterReset.Revision != usageSummary.Revision+1 {
		t.Fatalf("Founder reset failed: %+v err=%v", afterReset, err)
	}
	queriedAfterReset, err := api.Call[domain.UsageQueryResult](ctx, founderClient, "GET", queryPath, nil)
	if err != nil || queriedAfterReset.Totals.Credits != "2" || len(queriedAfterReset.Events) != 2 {
		t.Fatalf("historical query changed after counter reset: %+v err=%v", queriedAfterReset, err)
	}
}
