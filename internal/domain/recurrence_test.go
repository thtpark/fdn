package domain_test

import (
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func mustTime(t *testing.T, rfc3339 string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, rfc3339)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func TestRecurrenceDSTTransitionsAndExampleCalendars(t *testing.T) {
	loc, err := domain.LoadRecurrenceLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Spring-forward gap: 2026-03-08 02:30 America/Los_Angeles does not exist
	// (01:59:59 PST -> 03:00:00 PDT = 2026-03-08T10:00:00Z).
	// Must resolve to 03:00:00 PDT (10:00:00Z), never backwards to 01:30 PST (09:30:00Z).
	spring := domain.ResolveLocalWallTime(loc, 2026, time.March, 8, 2, 30)
	wantSpring := mustTime(t, "2026-03-08T10:00:00Z")
	if !spring.Equal(wantSpring) {
		t.Fatalf("spring-forward 02:30 resolved to %s (%s), want %s", spring.UTC().Format(time.RFC3339), spring.In(loc), wantSpring.Format(time.RFC3339))
	}

	ruleSpring := domain.RecurrenceRule{
		Cadence:         domain.CadenceDaily,
		Interval:        1,
		Timezone:        "America/Los_Angeles",
		Hour:            2,
		Minute:          30,
		FirstEligibleAt: mustTime(t, "2026-03-07T00:00:00Z").Unix(),
		MissedPolicy:    domain.MissedPolicySkip,
	}
	// At 09:45Z (01:45 PST on March 8), March 8 is NOT due yet; only March 7 is due.
	dueBeforeGap, nextBeforeGap, err := domain.EvaluateRecurrence(ruleSpring, mustTime(t, "2026-03-08T09:45:00Z").Unix(), map[string]bool{"daily:2026-03-07": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(dueBeforeGap) != 0 || nextBeforeGap == nil || nextBeforeGap.PeriodKey != "daily:2026-03-08" || nextBeforeGap.DueAt != wantSpring.Unix() {
		t.Fatalf("unexpected pre-gap evaluation: due=%v next=%+v", dueBeforeGap, nextBeforeGap)
	}
	// At 10:00Z (03:00 PDT), March 8 becomes due once.
	dueAtGap, nextAtGap, err := domain.EvaluateRecurrence(ruleSpring, wantSpring.Unix(), map[string]bool{"daily:2026-03-07": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(dueAtGap) != 1 || dueAtGap[0].PeriodKey != "daily:2026-03-08" || dueAtGap[0].DueAt != wantSpring.Unix() {
		t.Fatalf("expected daily:2026-03-08 due at transition, got %+v", dueAtGap)
	}
	if nextAtGap == nil || nextAtGap.PeriodKey != "daily:2026-03-09" || nextAtGap.DueAt != mustTime(t, "2026-03-09T09:30:00Z").Unix() {
		t.Fatalf("expected next period on 2026-03-09 02:30 PDT (09:30Z), got %+v", nextAtGap)
	}

	// 2. Fall-back fold: 2026-11-01 01:30 America/Los_Angeles occurs twice:
	// first at 08:30:00Z (01:30 PDT) and again at 09:30:00Z (01:30 PST).
	// Must fire on first arrival (08:30:00Z) and NOT produce a second period at 09:30:00Z.
	fall := domain.ResolveLocalWallTime(loc, 2026, time.November, 1, 1, 30)
	wantFall := mustTime(t, "2026-11-01T08:30:00Z")
	if !fall.Equal(wantFall) {
		t.Fatalf("fall-back 01:30 resolved to %s, want %s", fall.Format(time.RFC3339), wantFall.Format(time.RFC3339))
	}

	ruleFall := domain.RecurrenceRule{
		Cadence:         domain.CadenceDaily,
		Interval:        1,
		Timezone:        "America/Los_Angeles",
		Hour:            1,
		Minute:          30,
		FirstEligibleAt: mustTime(t, "2026-11-01T00:00:00Z").Unix(),
		MissedPolicy:    domain.MissedPolicyCatchUp,
		MaxCatchUp:      4,
	}
	dueFirstFold, _, err := domain.EvaluateRecurrence(ruleFall, wantFall.Unix(), map[string]bool{})
	if err != nil || len(dueFirstFold) != 1 || dueFirstFold[0].PeriodKey != "daily:2026-11-01" {
		t.Fatalf("expected single daily:2026-11-01 at first fold, got %+v err=%v", dueFirstFold, err)
	}
	// One hour later at second 01:30 PST (09:30Z), with daily:2026-11-01 already generated, nothing is due!
	dueSecondFold, nextAfterFold, err := domain.EvaluateRecurrence(ruleFall, mustTime(t, "2026-11-01T09:30:00Z").Unix(), map[string]bool{"daily:2026-11-01": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(dueSecondFold) != 0 {
		t.Fatalf("expected zero duplicate occurrences on second 01:30 fold, got %+v", dueSecondFold)
	}
	if nextAfterFold == nil || nextAfterFold.PeriodKey != "daily:2026-11-02" || nextAfterFold.DueAt != mustTime(t, "2026-11-02T09:30:00Z").Unix() {
		t.Fatalf("expected next period on 2026-11-02 01:30 PST (09:30Z), got %+v", nextAfterFold)
	}
}

func TestRecurrenceWeeklyMonthlySkipCatchUpAndLongHorizon(t *testing.T) {
	// Weekly Mon (1) & Thu (4) at 09:00 UTC, biweekly (interval=2).
	ruleWeekly := domain.RecurrenceRule{
		Cadence:         domain.CadenceWeekly,
		Interval:        2,
		Timezone:        "UTC",
		Hour:            9,
		Minute:          0,
		Weekdays:        []int{4, 1},
		FirstEligibleAt: mustTime(t, "2026-01-05T00:00:00Z").Unix(), // Monday 2026-01-05
		MissedPolicy:    domain.MissedPolicyCatchUp,
		MaxCatchUp:      3,
	}
	// Evaluate 20 years later: still O(1), bounded to last 3 due slots.
	farNow := mustTime(t, "2046-06-15T12:00:00Z").Unix()
	start := time.Now()
	due, next, err := domain.EvaluateRecurrence(ruleWeekly, farNow, nil)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 100*time.Millisecond {
		t.Fatalf("expected O(1) calendar jump, took %s", time.Since(start))
	}
	if len(due) != 3 || next == nil || next.DueAt <= farNow {
		t.Fatalf("expected 3 bounded catch-up periods and future next period, got due=%+v next=%+v", due, next)
	}

	// Skip policy returns only the single latest due period, never backfilling missed history.
	ruleSkip := ruleWeekly
	ruleSkip.MissedPolicy = domain.MissedPolicySkip
	ruleSkip.MaxCatchUp = 0
	dueSkip, _, err := domain.EvaluateRecurrence(ruleSkip, farNow, nil)
	if err != nil || len(dueSkip) != 1 || dueSkip[0].PeriodKey != due[2].PeriodKey {
		t.Fatalf("expected skip policy to yield only latest period %s, got %+v err=%v", due[2].PeriodKey, dueSkip, err)
	}

	// Monthly on day 31 clamps cleanly across Jan 31, leap Feb 29 (2028), non-leap Feb 28 (2027), Apr 30.
	ruleMonthly := domain.RecurrenceRule{
		Cadence:         domain.CadenceMonthly,
		Interval:        1,
		Timezone:        "UTC",
		Hour:            12,
		Minute:          0,
		MonthDay:        31,
		FirstEligibleAt: mustTime(t, "2028-01-01T00:00:00Z").Unix(),
		MissedPolicy:    domain.MissedPolicyCatchUp,
		MaxCatchUp:      4,
	}
	dueMonthly, nextMonthly, err := domain.EvaluateRecurrence(ruleMonthly, mustTime(t, "2028-04-30T12:00:00Z").Unix(), nil)
	if err != nil {
		t.Fatal(err)
	}
	wantKeys := []string{"monthly:2028-01", "monthly:2028-02", "monthly:2028-03", "monthly:2028-04"}
	wantDue := []int64{
		mustTime(t, "2028-01-31T12:00:00Z").Unix(),
		mustTime(t, "2028-02-29T12:00:00Z").Unix(),
		mustTime(t, "2028-03-31T12:00:00Z").Unix(),
		mustTime(t, "2028-04-30T12:00:00Z").Unix(),
	}
	if len(dueMonthly) != 4 {
		t.Fatalf("expected 4 monthly periods, got %+v", dueMonthly)
	}
	for i := range wantKeys {
		if dueMonthly[i].PeriodKey != wantKeys[i] || dueMonthly[i].DueAt != wantDue[i] {
			t.Fatalf("month %d mismatch: got %+v, want key=%s due=%d", i, dueMonthly[i], wantKeys[i], wantDue[i])
		}
	}
	if nextMonthly == nil || nextMonthly.PeriodKey != "monthly:2028-05" {
		t.Fatalf("expected next monthly:2028-05, got %+v", nextMonthly)
	}
}

func TestRecurrenceValidationAndDeterministicIdentity(t *testing.T) {
	badRules := []domain.RecurrenceRule{
		{Cadence: "daily", Interval: 1, Timezone: "Local", FirstEligibleAt: 1000},
		{Cadence: "daily", Interval: 1, Timezone: "../UTC", FirstEligibleAt: 1000},
		{Cadence: "daily", Interval: 1, Timezone: "Mars/Olympus", FirstEligibleAt: 1000},
		{Cadence: "weekly", Interval: 1, Timezone: "UTC", FirstEligibleAt: 1000},
		{Cadence: "weekly", Interval: 1, Timezone: "UTC", Weekdays: []int{0}, FirstEligibleAt: 1000},
		{Cadence: "monthly", Interval: 1, Timezone: "UTC", MonthDay: 32, FirstEligibleAt: 1000},
		{Cadence: "daily", Interval: 1, Timezone: "UTC", FirstEligibleAt: 1000, MissedPolicy: "catch-up", MaxCatchUp: 0},
		{Cadence: "daily", Interval: 1, Timezone: "UTC", FirstEligibleAt: 1000, MissedPolicy: "skip", MaxCatchUp: 2},
	}
	for i, rule := range badRules {
		if _, err := rule.Normalize(); err == nil {
			t.Fatalf("bad rule %d (%+v) unexpectedly passed validation", i, rule)
		}
	}

	childA := domain.DeterministicChildTaskID("task_parent1", "weekly:2026-12-07")
	childB := domain.DeterministicChildTaskID("task_parent1", "weekly:2026-12-07")
	childC := domain.DeterministicChildTaskID("task_parent1", "weekly:2026-12-14")
	if childA != childB || childA == childC || !strings.HasPrefix(childA, "task_") || len(childA) != 37 {
		t.Fatalf("unexpected deterministic child IDs: %s vs %s vs %s", childA, childB, childC)
	}

	longTitle := strings.Repeat("a", 510)
	titled := domain.RecurringChildTitle(longTitle, "2026-12-07")
	if len(titled) > 512 || !strings.HasSuffix(titled, "(2026-12-07)") {
		t.Fatalf("unexpected bounded child title len=%d: %s", len(titled), titled)
	}
}
