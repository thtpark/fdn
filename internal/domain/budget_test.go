package domain

import (
	"testing"
	"time"
)

func TestBudgetPeriodWindowsAndBoundaries(t *testing.T) {
	mustUnix := func(ts string) int64 {
		t.Helper()
		parsed, err := time.Parse(time.RFC3339, ts)
		if err != nil {
			t.Fatal(err)
		}
		return parsed.UTC().Unix()
	}

	cases := []struct {
		name      string
		now       string
		period    string
		wantKey   string
		wantStart string
		wantReset string
	}{
		// Year rollover: 2026-12-31 is Thursday; ISO week 2026-W53 runs Mon Dec 28 -> Mon Jan 4.
		{"year-end-daily", "2026-12-31T23:59:59Z", BudgetPeriodDaily, "2026-12-31", "2026-12-31T00:00:00Z", "2027-01-01T00:00:00Z"},
		{"year-end-weekly", "2026-12-31T23:59:59Z", BudgetPeriodWeekly, "2026-W53", "2026-12-28T00:00:00Z", "2027-01-04T00:00:00Z"},
		{"year-end-monthly", "2026-12-31T23:59:59Z", BudgetPeriodMonthly, "2026-12", "2026-12-01T00:00:00Z", "2027-01-01T00:00:00Z"},
		// 1 second later: daily and monthly reset, weekly does NOT reset.
		{"new-year-daily", "2027-01-01T00:00:00Z", BudgetPeriodDaily, "2027-01-01", "2027-01-01T00:00:00Z", "2027-01-02T00:00:00Z"},
		{"new-year-weekly", "2027-01-01T00:00:00Z", BudgetPeriodWeekly, "2026-W53", "2026-12-28T00:00:00Z", "2027-01-04T00:00:00Z"},
		{"new-year-monthly", "2027-01-01T00:00:00Z", BudgetPeriodMonthly, "2027-01", "2027-01-01T00:00:00Z", "2027-02-01T00:00:00Z"},
		// Simultaneous 3-period reset: 2027-01-31 is Sunday, 2027-02-01 is Monday.
		{"sim-before-daily", "2027-01-31T23:59:59Z", BudgetPeriodDaily, "2027-01-31", "2027-01-31T00:00:00Z", "2027-02-01T00:00:00Z"},
		{"sim-before-weekly", "2027-01-31T23:59:59Z", BudgetPeriodWeekly, "2027-W04", "2027-01-25T00:00:00Z", "2027-02-01T00:00:00Z"},
		{"sim-before-monthly", "2027-01-31T23:59:59Z", BudgetPeriodMonthly, "2027-01", "2027-01-01T00:00:00Z", "2027-02-01T00:00:00Z"},
		{"sim-after-daily", "2027-02-01T00:00:00Z", BudgetPeriodDaily, "2027-02-01", "2027-02-01T00:00:00Z", "2027-02-02T00:00:00Z"},
		{"sim-after-weekly", "2027-02-01T00:00:00Z", BudgetPeriodWeekly, "2027-W05", "2027-02-01T00:00:00Z", "2027-02-08T00:00:00Z"},
		{"sim-after-monthly", "2027-02-01T00:00:00Z", BudgetPeriodMonthly, "2027-02", "2027-02-01T00:00:00Z", "2027-03-01T00:00:00Z"},
		// Leap February 2028.
		{"leap-feb-end", "2028-02-29T23:59:59Z", BudgetPeriodMonthly, "2028-02", "2028-02-01T00:00:00Z", "2028-03-01T00:00:00Z"},
		{"leap-mar-start", "2028-03-01T00:00:00Z", BudgetPeriodMonthly, "2028-03", "2028-03-01T00:00:00Z", "2028-04-01T00:00:00Z"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			key, start, reset, err := BudgetPeriodWindow(tc.period, mustUnix(tc.now))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if key != tc.wantKey || start != mustUnix(tc.wantStart) || reset != mustUnix(tc.wantReset) {
				t.Fatalf("got (%s, %s, %s), want (%s, %s, %s)",
					key, time.Unix(start, 0).UTC().Format(time.RFC3339), time.Unix(reset, 0).UTC().Format(time.RFC3339),
					tc.wantKey, tc.wantStart, tc.wantReset)
			}
		})
	}
}

func TestPeriodCreditBalanceExactArithmeticZeroVsUnset(t *testing.T) {
	// Unset cap: remaining stays nil.
	unset := PeriodCreditBalance{
		Period:               BudgetPeriodDaily,
		UsedMicroCredits:     123_456,
		ReservedMicroCredits: 654_321,
	}
	unset.Normalize()
	if unset.RemainingMicroCredits != nil || unset.LimitMicroCredits != nil {
		t.Fatalf("unset cap should have nil limit and remaining: %+v", unset)
	}
	if unset.CommittedMicroCredits != 777_777 || unset.CommittedCredits != "0.777777" {
		t.Fatalf("unexpected committed arithmetic: %+v", unset)
	}

	// Explicit zero cap: remaining is &0, distinct from nil.
	zero := PeriodCreditBalance{
		Period:            BudgetPeriodDaily,
		LimitMicroCredits: Int64Ptr(0),
	}
	zero.Normalize()
	if zero.LimitMicroCredits == nil || *zero.LimitMicroCredits != 0 || zero.LimitCredits != "0" {
		t.Fatalf("expected explicit 0 limit: %+v", zero)
	}
	if zero.RemainingMicroCredits == nil || *zero.RemainingMicroCredits != 0 || zero.RemainingCredits != "0" {
		t.Fatalf("expected explicit 0 remaining: %+v", zero)
	}

	// Exact fit and overage.
	exact := PeriodCreditBalance{
		Period:               BudgetPeriodWeekly,
		LimitMicroCredits:    Int64Ptr(1_000_001),
		UsedMicroCredits:     400_000,
		ReservedMicroCredits: 600_001,
	}
	exact.Normalize()
	if exact.RemainingMicroCredits == nil || *exact.RemainingMicroCredits != 0 || exact.OverageMicroCredits != 0 {
		t.Fatalf("exact fit should have 0 remaining and 0 overage: %+v", exact)
	}

	over := PeriodCreditBalance{
		Period:               BudgetPeriodMonthly,
		LimitMicroCredits:    Int64Ptr(1_000_000),
		UsedMicroCredits:     1_000_001,
		ReservedMicroCredits: 500_000,
	}
	over.Normalize()
	if over.RemainingMicroCredits == nil || *over.RemainingMicroCredits != 0 || over.OverageMicroCredits != 500_001 || over.OverageCredits != "0.500001" {
		t.Fatalf("unexpected overage balance: %+v", over)
	}
}

func TestCreditBudgetValidation(t *testing.T) {
	now := int64(1800000000)

	if err := ValidateCreditBudgetSet(CreditBudgetSetRequest{
		Command:           Command{OperationID: "op_budget_1", ExpectedRevision: 1},
		DailyMicroCredits: Int64Ptr(0),
		Reason:            "zero daily cap",
	}); err != nil {
		t.Fatalf("zero cap should be valid: %v", err)
	}
	if err := ValidateCreditBudgetSet(CreditBudgetSetRequest{
		Command:           Command{OperationID: "op_budget_2", ExpectedRevision: 1},
		DailyMicroCredits: Int64Ptr(-1),
		Reason:            "negative cap",
	}); err == nil {
		t.Fatal("negative cap must be rejected")
	}

	if err := ValidateCreditReservationRequest(CreditReservationRequest{
		Command:         Command{OperationID: "op_res_1"},
		InvocationID:    "invocation_1",
		OperationScope:  "execution:task:task_1:1:0:0:",
		Phase:           ExecutionRun,
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: Int64Ptr(500_000),
	}); err != nil {
		t.Fatalf("valid bounded reservation rejected: %v", err)
	}
	if err := ValidateCreditReservationRequest(CreditReservationRequest{
		Command:        Command{OperationID: "op_res_2"},
		InvocationID:   "invocation_2",
		OperationScope: "scope:task:task_1:1:0:0:",
		Phase:          "scope",
		Provider:       "codex",
		Bounded:        false,
	}); err != nil {
		t.Fatalf("unbounded request must pass syntax validation so store enforces cap policy: %v", err)
	}
	if err := ValidateCreditReservationRequest(CreditReservationRequest{
		Command:         Command{OperationID: "op_res_3"},
		InvocationID:    "invocation_3",
		OperationScope:  "scope:task:task_1:1:0:0:",
		Phase:           "scope",
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: Int64Ptr(0),
	}); err == nil {
		t.Fatal("bounded billable reservation with 0 max_micro_credits must fail validation")
	}
	if err := ValidateCreditReservationRequest(CreditReservationRequest{
		Command:         Command{OperationID: "op_res_4"},
		InvocationID:    "invocation_4",
		OperationScope:  "scope:task:task_1:1:0:0:",
		Phase:           "scope",
		Provider:        "local",
		Bounded:         true,
		MaxMicroCredits: Int64Ptr(0),
	}); err != nil {
		t.Fatalf("local 0-cost reservation should be valid: %v", err)
	}

	if err := ValidateCreditBudgetExceptionRequest(CreditBudgetExceptionRequest{
		Command:           Command{OperationID: "op_exc_1"},
		OperationScope:    "execution:task:task_1:1:0:0:",
		AffectedPeriods:   []string{BudgetPeriodMonthly, BudgetPeriodDaily},
		ExtraMicroCredits: 1_000_000,
		Reason:            "urgent release hotfix",
		ExpiresAt:         now + 3600,
	}, now); err != nil {
		t.Fatalf("valid exception rejected: %v", err)
	}
	if err := ValidateCreditBudgetExceptionRequest(CreditBudgetExceptionRequest{
		Command:           Command{OperationID: "op_exc_2"},
		OperationScope:    "execution:task:task_1:1:0:0:",
		AffectedPeriods:   []string{BudgetPeriodDaily, BudgetPeriodDaily},
		ExtraMicroCredits: 1_000_000,
		Reason:            "duplicate period",
		ExpiresAt:         now + 3600,
	}, now); err == nil {
		t.Fatal("duplicate affected_periods must be rejected")
	}
	if err := ValidateCreditBudgetExceptionRequest(CreditBudgetExceptionRequest{
		Command:           Command{OperationID: "op_exc_3"},
		OperationScope:    "execution:task:task_1:1:0:0:",
		AffectedPeriods:   []string{BudgetPeriodDaily},
		ExtraMicroCredits: 1_000_000,
		Reason:            "already expired",
		ExpiresAt:         now,
	}, now); err == nil {
		t.Fatal("non-future expires_at must be rejected")
	}

	if !AuthoritativeCreditSource(CreditSourceProvider, "codex") ||
		!AuthoritativeCreditSource(CreditSourceLocal, "local") ||
		AuthoritativeCreditSource(CreditSourceEstimated, "codex") ||
		AuthoritativeCreditSource(CreditSourceLocal, "codex") {
		t.Fatal("AuthoritativeCreditSource misclassified credit source")
	}
}
