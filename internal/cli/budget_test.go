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

func TestAgentBudgetCLIEmbeddedAndObserverContracts(t *testing.T) {
	ctx := context.Background()
	var setBodies [][]byte
	revisionReads := 0
	var grantedReq domain.CreditBudgetExceptionRequest
	var revokedReq domain.CreditBudgetExceptionRevokeRequest

	worker, file, _ := operationCLIFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/agents/agent_target/budget":
			revisionReads++
			budget := domain.AgentCreditBudget{
				AgentID:             "agent_target",
				Revision:            4,
				DailyMicroCredits:   domain.Int64Ptr(1_000_000),
				WeeklyMicroCredits:  domain.Int64Ptr(5_000_000),
				MonthlyMicroCredits: domain.Int64Ptr(20_000_000),
				UpdatedAt:           1799841600,
				UpdatedBy:           "agent_founder",
				Reason:              "initial caps",
			}
			budget.Normalize()
			daily := domain.PeriodCreditBalance{
				Period:               domain.BudgetPeriodDaily,
				PeriodKey:            "2027-01-13",
				WindowStartAt:        1799798400,
				ResetAt:              1799884800,
				LimitMicroCredits:    domain.Int64Ptr(1_000_000),
				UsedMicroCredits:     400_000,
				ReservedMicroCredits: 100_000,
				ByProvider:           []domain.ProviderCreditUsage{},
			}
			daily.Normalize()
			diagnosticsEnvelope(t, w, domain.AgentCreditBudgetStatus{
				AgentID:            "agent_target",
				ObservedAt:         1799841600,
				Timezone:           domain.BudgetTimezoneUTC,
				Budget:             budget,
				HasActiveCap:       true,
				Periods:            []domain.PeriodCreditBalance{daily},
				ActiveReservations: []domain.CreditReservation{},
				ActiveExceptions:   []domain.CreditBudgetException{},
			}, nil)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/agents/agent_target/budget":
			var req domain.CreditBudgetSetRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(req)
			setBodies = append(setBodies, raw)
			if len(setBodies) == 1 {
				diagnosticsEnvelope(t, w, nil, domain.Fail(domain.Unavailable, "Simulated lost budget-set response"))
				return
			}
			budget := domain.AgentCreditBudget{
				AgentID:             "agent_target",
				Revision:            req.ExpectedRevision + 1,
				DailyMicroCredits:   req.DailyMicroCredits,
				WeeklyMicroCredits:  req.WeeklyMicroCredits,
				MonthlyMicroCredits: req.MonthlyMicroCredits,
				Reason:              req.Reason,
			}
			budget.Normalize()
			diagnosticsEnvelope(t, w, domain.AgentCreditBudgetStatus{
				AgentID:            "agent_target",
				ObservedAt:         1799841610,
				Timezone:           domain.BudgetTimezoneUTC,
				Budget:             budget,
				HasActiveCap:       budget.HasActiveCap(),
				Periods:            []domain.PeriodCreditBalance{},
				ActiveReservations: []domain.CreditReservation{},
				ActiveExceptions:   []domain.CreditBudgetException{},
			}, nil)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/agents/agent_target/budget/exceptions":
			if err := json.NewDecoder(r.Body).Decode(&grantedReq); err != nil {
				t.Fatal(err)
			}
			exc := domain.CreditBudgetException{
				ID:                "cexc_fixture",
				AgentID:           "agent_target",
				OperationScope:    grantedReq.OperationScope,
				AffectedPeriods:   grantedReq.AffectedPeriods,
				ExtraMicroCredits: grantedReq.ExtraMicroCredits,
				Reason:            grantedReq.Reason,
				Status:            domain.ExceptionStatusActive,
				GrantedBy:         "agent_founder",
				GrantedAt:         1799841620,
				ExpiresAt:         grantedReq.ExpiresAt,
			}
			exc.Normalize()
			diagnosticsEnvelope(t, w, exc, nil)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/agents/agent_target/budget/exception-revoke":
			if err := json.NewDecoder(r.Body).Decode(&revokedReq); err != nil {
				t.Fatal(err)
			}
			exc := domain.CreditBudgetException{
				ID:                revokedReq.ExceptionID,
				AgentID:           "agent_target",
				OperationScope:    "execution:task:task_1:1:0:0:",
				AffectedPeriods:   []string{domain.BudgetPeriodDaily},
				ExtraMicroCredits: 500_000,
				Reason:            "original",
				Status:            domain.ExceptionStatusRevoked,
				GrantedBy:         "agent_founder",
				RevokedBy:         "agent_founder",
				RevokedAt:         1799841630,
				RevokeReason:      revokedReq.Reason,
			}
			exc.Normalize()
			diagnosticsEnvelope(t, w, exc, nil)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/agents/agent_target/budget/audit":
			q := r.URL.Query()
			if q.Get("event_type") != domain.BudgetAuditReservationBlocked || q.Get("limit") != "25" {
				t.Errorf("unexpected budget audit selectors: %v", q)
			}
			ev := domain.CreditBudgetAuditEvent{
				ID:                    "baud_1",
				Sequence:              1,
				AgentID:               "agent_target",
				ActorID:               "agent_target",
				EventType:             domain.BudgetAuditReservationBlocked,
				OperationScope:        "execution:task:task_1:1:0:0:",
				BlockingPeriod:        domain.BudgetPeriodDaily,
				BlockingPeriods:       []string{domain.BudgetPeriodDaily},
				RequestedMicroCredits: domain.Int64Ptr(600_000),
				RemainingMicroCredits: domain.Int64Ptr(500_000),
				Reason:                "exceeded daily cap",
				CreatedAt:             1799841640,
			}
			ev.Normalize()
			diagnosticsEnvelope(t, w, domain.Page[domain.CreditBudgetAuditEvent]{
				Items: []domain.CreditBudgetAuditEvent{ev},
			}, nil)
		default:
			t.Errorf("unexpected CLI budget path: %s %s", r.Method, r.URL.RequestURI())
		}
	})

	if resp, code := invoke(t, "agent", []string{"--config", file, "agent", "budget", "agent_target"}, nil); code != 0 || !resp.OK {
		t.Fatalf("agent budget read failed: %+v code=%d", resp, code)
	}
	if resp, code := invoke(t, "agent", []string{"--config", file, "agent", "budget-audit", "agent_target", "--event-type", domain.BudgetAuditReservationBlocked, "--limit", "25"}, nil); code != 0 || !resp.OK {
		t.Fatalf("agent budget-audit failed: %+v code=%d", resp, code)
	}

	// budget-set pins nested budget.revision once and replays exact proposal after lost response.
	setArgs := []string{"--config", file, "--operation-id", "op_budget_set_exact", "agent", "budget-set", "agent_target", "--input", "-"}
	setInput := map[string]any{
		"daily_micro_credits":  0,
		"weekly_micro_credits": 5_000_000,
		"reason":               "zero daily cap, 5.0 weekly, unset monthly",
	}
	if resp, code := invoke(t, "agent", setArgs, setInput); code != 7 || resp.OK {
		t.Fatalf("expected transient error on lost budget-set response, got %+v code=%d", resp, code)
	}
	beforeReads := revisionReads
	if resp, code := invoke(t, "agent", setArgs, setInput); code != 0 || !resp.OK {
		t.Fatalf("expected exact budget-set replay to succeed, got %+v code=%d", resp, code)
	}
	if revisionReads != beforeReads || len(setBodies) != 2 || !bytes.Equal(setBodies[0], setBodies[1]) {
		t.Fatalf("budget-set replay re-fetched revision or mutated body: reads=%d bodies=%d", revisionReads, len(setBodies))
	}
	var pinnedReq domain.CreditBudgetSetRequest
	if err := json.Unmarshal(setBodies[0], &pinnedReq); err != nil || pinnedReq.ExpectedRevision != 4 || pinnedReq.DailyMicroCredits == nil || *pinnedReq.DailyMicroCredits != 0 || pinnedReq.MonthlyMicroCredits != nil {
		t.Fatalf("expected pinned revision=4, daily=0, monthly=nil; got %+v err=%v", pinnedReq, err)
	}

	// budget-exception and budget-exception-revoke.
	excInput := map[string]any{
		"operation_scope":     "execution:task:task_1:1:0:0:",
		"affected_periods":    []string{"daily"},
		"extra_micro_credits": 500_000,
		"reason":              "Founder one-time overrun",
		"expires_at":          1799845200,
	}
	if resp, code := invoke(t, "agent", []string{"--config", file, "--operation-id", "op_budget_exc_1", "agent", "budget-exception", "agent_target", "--input", "-"}, excInput); code != 0 || !resp.OK {
		t.Fatalf("agent budget-exception failed: %+v code=%d", resp, code)
	}
	if grantedReq.OperationScope != "execution:task:task_1:1:0:0:" || grantedReq.ExtraMicroCredits != 500_000 {
		t.Fatalf("unexpected granted exception request: %+v", grantedReq)
	}
	revInput := map[string]any{
		"exception_id": "cexc_fixture",
		"reason":       "No longer needed",
	}
	if resp, code := invoke(t, "agent", []string{"--config", file, "--operation-id", "op_budget_rev_1", "agent", "budget-exception-revoke", "agent_target", "--input", "-"}, revInput); code != 0 || !resp.OK {
		t.Fatalf("agent budget-exception-revoke failed: %+v code=%d", resp, code)
	}
	if revokedReq.ExceptionID != "cexc_fixture" {
		t.Fatalf("unexpected revoked request: %+v", revokedReq)
	}

	// Verify Embedded mobile runtime supports budget, budgetAudit, and budget mutations.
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
	if _, err := embedded.Snapshot(ctx, observe.Query{Kind: "budget", ID: "agent_target"}); err != nil {
		t.Fatalf("embedded budget snapshot failed: %v", err)
	}
	if _, err := embedded.Snapshot(ctx, observe.Query{Kind: "budgetAudit", ID: "agent_target", EventType: domain.BudgetAuditReservationBlocked, Limit: 25}); err != nil {
		t.Fatalf("embedded budgetAudit snapshot failed: %v", err)
	}
	if _, err := embedded.Mutate(ctx, []string{"agent", "budget-set", "agent_target", "--input", "-"},
		json.RawMessage(`{"daily_micro_credits":1000000,"reason":"Mobile Founder cap"}`), "op_mobile_budget_set", 4); err != nil {
		t.Fatalf("embedded budget-set failed: %v", err)
	}
	if _, err := embedded.Mutate(ctx, []string{"agent", "budget-exception", "agent_target", "--input", "-"},
		json.RawMessage(`{"operation_scope":"execution:task:task_1:1:0:0:","affected_periods":["daily"],"extra_micro_credits":250000,"reason":"Mobile exception","expires_at":1799845200}`), "op_mobile_budget_exc", 0); err != nil {
		t.Fatalf("embedded budget-exception failed: %v", err)
	}
	if _, err := embedded.Mutate(ctx, []string{"agent", "budget-exception-revoke", "agent_target", "--input", "-"},
		json.RawMessage(`{"exception_id":"cexc_fixture","reason":"Mobile revoke"}`), "op_mobile_budget_rev", 0); err != nil {
		t.Fatalf("embedded budget-exception-revoke failed: %v", err)
	}
}
