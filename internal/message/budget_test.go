package message

import (
	"math"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/message/payloadschema"
)

func TestBudgetContract(t *testing.T) {
	s, err := payloadschema.BudgetContract()
	if err != nil || s != budgetContract || domain.Hash(s) != BudgetSchemaSHA256() {
		t.Fatal("stale credit budget extension", err)
	}
	for _, token := range []string{
		`import "internal/message/payload.proto";`,
		"message Budget_Go_AgentCreditBudgetStatus",
		"message Budget_Go_CreditBudgetSetRequest",
		"message Budget_Go_CreditReservationRequest",
		"message Budget_Go_CreditReservationOutcome",
		"message Budget_Go_CreditReservationUpdateRequest",
		"message Budget_Go_CreditBudgetExceptionRequest",
		"message Budget_Go_CreditBudgetExceptionRevokeRequest",
		"message Budget_Page_Go_CreditBudgetAuditEvent",
	} {
		if !strings.Contains(s, token) {
			t.Fatal("budget extension missing", token)
		}
	}
	if strings.Contains(payloadContract, "AgentCreditBudget") || strings.Contains(payloadContract, "CreditReservation") {
		t.Fatal("budget DTOs must remain outside the frozen base payload contract")
	}
}

func TestBudgetPayloadPreservesZeroVsUnsetCapsAndRoundTrips(t *testing.T) {
	cmd := domain.Command{OperationID: "budget.fixture", ExpectedRevision: math.MaxInt64}
	// Zero daily cap (&0) vs unset weekly cap (nil) vs positive monthly cap must round-trip with exact presence.
	setReq := domain.CreditBudgetSetRequest{
		Command:             cmd,
		DailyMicroCredits:   domain.Int64Ptr(0),
		WeeklyMicroCredits:  nil,
		MonthlyMicroCredits: domain.Int64Ptr(5_000_000),
		Reason:              "zero daily cap, unset weekly cap, 5.0 monthly cap",
	}
	roundTrip(t, setReq)
	data, err := MarshalPayload(setReq)
	if err != nil {
		t.Fatal(err)
	}
	var decoded domain.CreditBudgetSetRequest
	if err := UnmarshalPayload(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.DailyMicroCredits == nil || *decoded.DailyMicroCredits != 0 {
		t.Fatalf("zero daily cap lost presence: %+v", decoded.DailyMicroCredits)
	}
	if decoded.WeeklyMicroCredits != nil {
		t.Fatalf("unset weekly cap gained value: %+v", decoded.WeeklyMicroCredits)
	}
	if decoded.MonthlyMicroCredits == nil || *decoded.MonthlyMicroCredits != 5_000_000 {
		t.Fatalf("monthly cap mismatch: %+v", decoded.MonthlyMicroCredits)
	}

	budget := domain.AgentCreditBudget{
		AgentID:             "agent_worker",
		Revision:            2,
		DailyMicroCredits:   domain.Int64Ptr(0),
		MonthlyMicroCredits: domain.Int64Ptr(5_000_000),
		UpdatedAt:           1799841600,
		UpdatedBy:           "agent_founder",
		Reason:              "fixture",
	}
	budget.Normalize()
	daily := domain.PeriodCreditBalance{
		Period:            domain.BudgetPeriodDaily,
		PeriodKey:         "2027-01-13",
		WindowStartAt:     1799798400,
		ResetAt:           1799884800,
		LimitMicroCredits: domain.Int64Ptr(0),
		ByProvider:        []domain.ProviderCreditUsage{},
	}
	daily.Normalize()
	weekly := domain.PeriodCreditBalance{
		Period:               domain.BudgetPeriodWeekly,
		PeriodKey:            "2027-W02",
		WindowStartAt:        1799625600,
		ResetAt:              1800230400,
		LimitMicroCredits:    nil,
		UsedMicroCredits:     250_000,
		ReservedMicroCredits: 100_000,
		ByProvider: []domain.ProviderCreditUsage{
			{Provider: "codex", Totals: domain.CreditUsageTotals{Invocations: 1, MicroCredits: 200_000, Credits: "0.2"}},
			{Provider: "copilot", Totals: domain.CreditUsageTotals{Invocations: 1, MicroCredits: 50_000, Credits: "0.05"}},
		},
	}
	weekly.Normalize()
	res := domain.CreditReservation{
		ID:                   "res_1",
		AgentID:              "agent_worker",
		InvocationID:         "inv_1",
		OperationScope:       "execution:task:task_1",
		Phase:                domain.ExecutionRun,
		Provider:             "codex",
		Bounded:              true,
		ReservedMicroCredits: 100_000,
		Status:               domain.ReservationStatusActive,
		ReservedAt:           1799841500,
		UpdatedAt:            1799841500,
	}
	res.Normalize()
	exc := domain.CreditBudgetException{
		ID:                "exc_1",
		AgentID:           "agent_worker",
		OperationScope:    "execution:task:task_1",
		AffectedPeriods:   []string{domain.BudgetPeriodDaily},
		ExtraMicroCredits: 500_000,
		Reason:            "approved spike",
		GrantedBy:         "agent_founder",
		GrantedAt:         1799841500,
		ExpiresAt:         1799845100,
		Status:            domain.ExceptionStatusActive,
	}
	exc.Normalize()

	status := domain.AgentCreditBudgetStatus{
		AgentID:            "agent_worker",
		ObservedAt:         1799841600,
		Timezone:           domain.BudgetTimezoneUTC,
		Budget:             budget,
		HasActiveCap:       true,
		Periods:            []domain.PeriodCreditBalance{daily, weekly},
		ActiveReservations: []domain.CreditReservation{res},
		ActiveExceptions:   []domain.CreditBudgetException{exc},
	}
	roundTrip(t, status)

	roundTrip(t, domain.CreditReservationRequest{
		Command:         cmd,
		InvocationID:    "inv_2",
		OperationScope:  "execution:task:task_1",
		TaskID:          "task_1",
		RunID:           "run_1",
		Phase:           domain.ExecutionRun,
		Provider:        "codex",
		Model:           "gpt-5",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(100_000),
		ExceptionID:     "exc_1",
	})
	roundTrip(t, domain.CreditReservationOutcome{
		Reservation: res,
		Budget:      status,
	})
	roundTrip(t, domain.CreditReservationUpdateRequest{
		Command:       cmd,
		ReservationID: "res_1",
		InvocationID:  "inv_1",
		Status:        domain.ReservationStatusUncertain,
		Reason:        "provider exited without telemetry",
	})
	roundTrip(t, domain.CreditBudgetExceptionRequest{
		Command:           cmd,
		OperationScope:    "execution:task:task_1",
		AffectedPeriods:   []string{domain.BudgetPeriodDaily, domain.BudgetPeriodWeekly},
		ExtraMicroCredits: 1_000_000,
		Reason:            "approved overrun",
		ExpiresAt:         1799845100,
	})
	roundTrip(t, domain.CreditBudgetExceptionRevokeRequest{
		Command:     cmd,
		ExceptionID: "exc_1",
		Reason:      "no longer needed",
	})
	audit := domain.CreditBudgetAuditEvent{
		ID:                    "audit_1",
		Sequence:              1,
		AgentID:               "agent_worker",
		ActorID:               "agent_founder",
		EventType:             domain.BudgetAuditReservationBlocked,
		OperationScope:        "execution:task:task_1",
		InvocationID:          "inv_3",
		Provider:              "codex",
		BlockingPeriod:        domain.BudgetPeriodDaily,
		BlockingPeriods:       []string{domain.BudgetPeriodDaily},
		RequestedMicroCredits: domain.Int64Ptr(100_000),
		RemainingMicroCredits: domain.Int64Ptr(0),
		Reason:                "exceeded daily cap",
		CreatedAt:             1799841600,
	}
	audit.Normalize()
	roundTrip(t, domain.Page[domain.CreditBudgetAuditEvent]{
		Items:      []domain.CreditBudgetAuditEvent{audit},
		NextCursor: "1",
	})
}
