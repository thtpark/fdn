package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/observe"
)

func TestAgentUsageCLIEmbeddedAndObserverContracts(t *testing.T) {
	ctx := context.Background()
	var resetBodies [][]byte
	revisionReads := 0

	worker, file, _ := operationCLIFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/agents/agent_target/usage":
			revisionReads++
			diagnosticsEnvelope(t, w, domain.AgentCreditUsage{
				AgentID:  "agent_target",
				Revision: 3,
				Totals:   domain.CreditUsageTotals{MicroCredits: 1_250_000, Credits: "1.25", Invocations: 2, TotalTokens: 4500},
				ByProvider: []domain.ProviderCreditUsage{
					{Provider: "copilot", Totals: domain.CreditUsageTotals{MicroCredits: 1_250_000, Credits: "1.25", Invocations: 2, TotalTokens: 4500}},
				},
			}, nil)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/agents/agent_target/usage/reset":
			var req domain.UsageResetRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(req)
			resetBodies = append(resetBodies, raw)
			if len(resetBodies) == 1 {
				diagnosticsEnvelope(t, w, nil, domain.Fail(domain.Unavailable, "Simulated lost reset response"))
				return
			}
			diagnosticsEnvelope(t, w, domain.AgentCreditUsage{
				AgentID:     "agent_target",
				Revision:    4,
				Totals:      domain.CreditUsageTotals{Credits: "0"},
				ByProvider:  []domain.ProviderCreditUsage{},
				ResetReason: req.Reason,
			}, nil)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/usage":
			q := r.URL.Query()
			if q.Get("start") != "2026-12-01" || q.Get("end") != "2026-12-07" || q.Get("agent") != "agent_target" {
				t.Errorf("unexpected usage query selectors: %v", q)
			}
			diagnosticsEnvelope(t, w, domain.UsageQueryResult{
				StartAt:          1796083200,
				EndAt:            1796687999,
				AgentID:          "agent_target",
				ServerObservedAt: 1796200000,
				Totals:           domain.CreditUsageTotals{MicroCredits: 1_250_000, Credits: "1.25", Invocations: 2, TotalTokens: 4500},
				ByAgent:          []domain.AgentPeriodUsage{},
				ByProvider:       []domain.ProviderCreditUsage{},
				Events:           []domain.UsageEvent{},
			}, nil)
		default:
			t.Errorf("unexpected CLI usage path: %s %s", r.Method, r.URL.RequestURI())
		}
	})

	if resp, code := invoke(t, "agent", []string{"--config", file, "agent", "usage", "agent_target"}, nil); code != 0 || !resp.OK {
		t.Fatalf("agent usage read failed: %+v code=%d", resp, code)
	}
	if resp, code := invoke(t, "agent", []string{"--config", file, "agent", "usage-query", "--start", "2026-12-01", "--end", "2026-12-07", "--agent", "agent_target"}, nil); code != 0 || !resp.OK {
		t.Fatalf("agent usage-query failed: %+v code=%d", resp, code)
	}

	// Reset pins revision once and preserves exact proposal across lost response.
	resetArgs := []string{"--config", file, "--operation-id", "op_usage_reset_exact", "agent", "usage-reset", "agent_target", "--input", "-"}
	resetInput := map[string]any{"reason": "Reset monthly credit counter"}
	if resp, code := invoke(t, "agent", resetArgs, resetInput); code != 7 || resp.OK {
		t.Fatalf("expected transient error on lost reset response, got %+v code=%d", resp, code)
	}
	beforeReads := revisionReads
	if resp, code := invoke(t, "agent", resetArgs, resetInput); code != 0 || !resp.OK {
		t.Fatalf("expected exact reset replay to succeed, got %+v code=%d", resp, code)
	}
	if revisionReads != beforeReads || len(resetBodies) != 2 || !bytes.Equal(resetBodies[0], resetBodies[1]) {
		t.Fatalf("reset replay re-fetched revision or mutated body: reads=%d bodies=%d", revisionReads, len(resetBodies))
	}

	// Verify Embedded mobile runtime supports usage, usageQuery, and usage-reset.
	state, err := local.Open(ctx, worker.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	client, err := api.NewLocalClient(worker)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := config.Read(worker.CredentialFile, &client.Credential); err != nil {
		t.Fatal(err)
	}
	embedded, err := NewEmbedded(worker, state, client, func() any { return map[string]bool{"ready": true} })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := embedded.Snapshot(ctx, observe.Query{Kind: "usage", ID: "agent_target"}); err != nil {
		t.Fatalf("embedded usage snapshot failed: %v", err)
	}
	if _, err := embedded.Snapshot(ctx, observe.Query{Kind: "usageQuery", ID: "agent_target", Start: "2026-12-01", End: "2026-12-07"}); err != nil {
		t.Fatalf("embedded usageQuery snapshot failed: %v", err)
	}
	if _, err := embedded.Mutate(ctx, []string{"agent", "usage-reset", "agent_target", "--input", "-"},
		json.RawMessage(`{"reason":"Mobile Founder reset"}`), "op_mobile_usage_reset", 3); err != nil {
		t.Fatalf("embedded usage-reset failed: %v", err)
	}
}
