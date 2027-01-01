package foundation

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/database"
	"github.com/thtpark/fdn/internal/domain"
)

func periodBalance(t *testing.T, status domain.AgentCreditBudgetStatus, period string) domain.PeriodCreditBalance {
	t.Helper()
	for _, p := range status.Periods {
		if p.Period == period {
			return p
		}
	}
	t.Fatalf("period %s not found in status", period)
	return domain.PeriodCreditBalance{}
}

func recordUsageFixture(t *testing.T, f *fixture, agentID, invID, provider string, micro int64) domain.UsageReportOutcome {
	t.Helper()
	creditSource := domain.CreditSourceProvider
	if provider == "local" {
		creditSource = domain.CreditSourceLocal
		micro = 0
	}
	out, err := f.s.RecordAgentUsage(context.Background(), agentID, agentID, domain.UsageReportRequest{
		Command:      op(),
		InvocationID: invID,
		Phase:        domain.ExecutionRun,
		Provider:     provider,
		Model:        "test-model",
		Outcome:      "completed",
		CreditSource: creditSource,
		TokenSource:  domain.TokenSourceProvider,
		Invocations:  1,
		InputTokens:  100,
		OutputTokens: 50,
		TotalTokens:  150,
		MicroCredits: micro,
	})
	if err != nil {
		t.Fatalf("RecordAgentUsage(%s, %s): %v", agentID, invID, err)
	}
	return out
}

func TestCreditBudgetIndependentAgentsProvidersArithmeticZeroVsUnsetAndReset(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.now = time.Date(2027, 1, 13, 12, 0, 0, 0, time.UTC) // Wednesday

	// Without caps: behavior is unchanged and even unbounded billable requests succeed.
	initial, err := f.s.AgentCreditBudget(ctx, f.worker.ID, f.worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if initial.HasActiveCap || initial.Budget.DailyMicroCredits != nil || initial.Budget.WeeklyMicroCredits != nil || initial.Budget.MonthlyMicroCredits != nil {
		t.Fatalf("expected unset caps by default: %+v", initial)
	}
	if p := periodBalance(t, initial, domain.BudgetPeriodDaily); p.LimitMicroCredits != nil || p.RemainingMicroCredits != nil {
		t.Fatalf("unset cap must leave limit and remaining nil: %+v", p)
	}
	unboundedRes, err := f.s.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:        op(),
		InvocationID:   "inv_unbounded_no_cap",
		OperationScope: "scope:task:task_1:1:0:0:",
		Phase:          "scope",
		Provider:       "codex",
		Bounded:        false,
	})
	if err != nil {
		t.Fatalf("unbounded request without active caps should succeed: %v", err)
	}
	if unboundedRes.Reservation.Bounded || unboundedRes.Reservation.ReservedMicroCredits != 0 {
		t.Fatalf("unexpected unbounded reservation: %+v", unboundedRes.Reservation)
	}

	// Configure worker and other independently (other gets explicit zero daily cap, unset weekly/monthly).
	workerBudget, err := f.s.SetAgentCreditBudget(ctx, f.founder.ID, f.worker.ID, domain.CreditBudgetSetRequest{
		Command:             domain.Command{OperationID: op().OperationID, ExpectedRevision: 1},
		DailyMicroCredits:   domain.Int64Ptr(1_000_000), // 1.000000 credit
		WeeklyMicroCredits:  domain.Int64Ptr(5_000_000),
		MonthlyMicroCredits: domain.Int64Ptr(20_000_000),
		Reason:              "worker daily/weekly/monthly limits",
	})
	if err != nil {
		t.Fatal(err)
	}
	if workerBudget.Budget.Revision != 2 || !workerBudget.HasActiveCap {
		t.Fatalf("unexpected worker budget: %+v", workerBudget)
	}
	otherBudget, err := f.s.SetAgentCreditBudget(ctx, f.founder.ID, f.other.ID, domain.CreditBudgetSetRequest{
		Command:           domain.Command{OperationID: op().OperationID, ExpectedRevision: 1},
		DailyMicroCredits: domain.Int64Ptr(0), // explicit zero cap
		Reason:            "zero daily cap for other agent",
	})
	if err != nil {
		t.Fatal(err)
	}
	otherDaily := periodBalance(t, otherBudget, domain.BudgetPeriodDaily)
	otherWeekly := periodBalance(t, otherBudget, domain.BudgetPeriodWeekly)
	if otherDaily.LimitMicroCredits == nil || *otherDaily.LimitMicroCredits != 0 || otherDaily.RemainingMicroCredits == nil || *otherDaily.RemainingMicroCredits != 0 {
		t.Fatalf("explicit zero daily cap not distinguished: %+v", otherDaily)
	}
	if otherWeekly.LimitMicroCredits != nil || otherWeekly.RemainingMicroCredits != nil {
		t.Fatalf("unset weekly cap should remain nil: %+v", otherWeekly)
	}

	// Under explicit zero cap: billable 1 micro-credit blocks, local 0-credit fits!
	if _, err := f.s.ReserveAgentCredits(ctx, f.other.ID, f.other.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_other_billable",
		OperationScope:  "scope:other",
		Phase:           "scope",
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(1),
	}); err == nil || domain.AsFault(err).Code != domain.Prerequisite || !strings.Contains(err.Error(), "daily") {
		t.Fatalf("expected zero daily cap to block 1 micro-credit billable call, got %v", err)
	}
	if _, err := f.s.ReserveAgentCredits(ctx, f.other.ID, f.other.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_other_local",
		OperationScope:  "scope:other-local",
		Phase:           "scope",
		Provider:        "local",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(0),
	}); err != nil {
		t.Fatalf("local 0-credit invocation should fit even under zero cap: %v", err)
	}

	// Multi-provider usage for worker with exact micro-credit arithmetic.
	recordUsageFixture(t, f, f.worker.ID, "inv_w_codex", "codex", 333_333)
	recordUsageFixture(t, f, f.worker.ID, "inv_w_copilot", "copilot", 444_444)
	recordUsageFixture(t, f, f.worker.ID, "inv_w_antigravity", "antigravity", 222_222)
	recordUsageFixture(t, f, f.worker.ID, "inv_w_local", "local", 0)
	// Total = 999,999 micro-credits; remaining daily = exactly 1 micro-credit!

	status, err := f.s.AgentCreditBudget(ctx, f.worker.ID, f.worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	daily := periodBalance(t, status, domain.BudgetPeriodDaily)
	if daily.UsedMicroCredits != 999_999 || daily.UsedCredits != "0.999999" {
		t.Fatalf("expected exact 999999 micro-credits used: %+v", daily)
	}
	if daily.RemainingMicroCredits == nil || *daily.RemainingMicroCredits != 1 || daily.RemainingCredits != "0.000001" {
		t.Fatalf("expected exact 1 micro-credit remaining: %+v", daily)
	}
	if len(daily.ByProvider) != 4 {
		t.Fatalf("expected 4 providers in daily breakdown, got %+v", daily.ByProvider)
	}

	// Founder resets display usage counter: display totals go to 0, but budget gets ZERO extra allowance!
	usageBefore, err := f.s.AgentUsage(ctx, f.other.ID, f.worker.ID) // team-readable preserved
	if err != nil || usageBefore.Totals.MicroCredits != 999_999 {
		t.Fatalf("expected team-readable AgentUsage before reset: %+v, %v", usageBefore, err)
	}
	resetRes, err := f.s.ResetAgentUsage(ctx, f.founder.ID, f.worker.ID, domain.UsageResetRequest{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: usageBefore.Revision},
		Reason:  "display counter reset test",
	})
	if err != nil || resetRes.Totals.MicroCredits != 0 {
		t.Fatalf("expected display reset to zero agent_usage_state: %+v, %v", resetRes, err)
	}

	// After display reset, remaining daily allowance MUST still be 1 micro-credit (2 micro-credits blocked!).
	if _, err := f.s.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_w_over_after_reset",
		OperationScope:  "execution:after-reset",
		Phase:           domain.ExecutionRun,
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(2),
	}); err == nil || domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatalf("display reset must not grant extra budget allowance; got %v", err)
	}
	// Exact 1 micro-credit fit succeeds!
	if _, err := f.s.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_w_exact_fit",
		OperationScope:  "execution:exact-fit",
		Phase:           domain.ExecutionRun,
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(1),
	}); err != nil {
		t.Fatalf("exact 1 micro-credit fit should succeed: %v", err)
	}

	// Verify existing usage history permissions and budget read isolation are preserved.
	if _, err := f.s.QueryUsage(ctx, f.worker.ID, "2027-01-01", "2027-01-31", "", "", 50); err == nil || domain.AsFault(err).Code != domain.Denied {
		t.Fatalf("QueryUsage must stay Founder-only, got %v", err)
	}
	if _, err := f.s.ResetAgentUsage(ctx, f.worker.ID, f.worker.ID, domain.UsageResetRequest{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: resetRes.Revision},
		Reason:  "unauthorized reset",
	}); err == nil || domain.AsFault(err).Code != domain.Denied {
		t.Fatalf("ResetAgentUsage must stay Founder-only, got %v", err)
	}
	if _, err := f.s.AgentCreditBudget(ctx, f.other.ID, f.worker.ID); err == nil || domain.AsFault(err).Code != domain.Denied {
		t.Fatalf("non-Founder other agent must not inspect worker budget, got %v", err)
	}
	if _, err := f.s.AgentCreditBudget(ctx, f.founder.ID, f.worker.ID); err != nil {
		t.Fatalf("Founder must inspect worker budget: %v", err)
	}
	// Other agent's usage stayed completely isolated at 0.
	otherAfter, err := f.s.AgentCreditBudget(ctx, f.founder.ID, f.other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if periodBalance(t, otherAfter, domain.BudgetPeriodDaily).UsedMicroCredits != 0 {
		t.Fatalf("worker usage leaked into other agent: %+v", otherAfter)
	}
}

func TestCreditBudgetIndependentAndCombinedPeriodLimitsAndUnboundedCost(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.now = time.Date(2027, 1, 13, 12, 0, 0, 0, time.UTC)

	var rev int64 = 1
	setCaps := func(d, w, m *int64) {
		t.Helper()
		st, err := f.s.SetAgentCreditBudget(ctx, f.founder.ID, f.worker.ID, domain.CreditBudgetSetRequest{
			Command:             domain.Command{OperationID: op().OperationID, ExpectedRevision: rev},
			DailyMicroCredits:   d,
			WeeklyMicroCredits:  w,
			MonthlyMicroCredits: m,
			Reason:              "configure caps",
		})
		if err != nil {
			t.Fatal(err)
		}
		rev = st.Budget.Revision
	}

	// 1. Daily only.
	setCaps(domain.Int64Ptr(500_000), nil, nil)
	if _, err := f.s.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_daily_over",
		OperationScope:  "scope:daily",
		Phase:           "scope",
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(500_001),
	}); err == nil || !strings.Contains(err.Error(), "daily") || !strings.Contains(err.Error(), "500000") {
		t.Fatalf("expected daily block naming period and remaining, got %v", err)
	}

	// Unbounded billable call under active daily cap must block before spending.
	if _, err := f.s.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:        op(),
		InvocationID:   "inv_unbounded_under_cap",
		OperationScope: "scope:unbounded",
		Phase:          "scope",
		Provider:       "copilot",
		Bounded:        false,
	}); err == nil || domain.AsFault(err).Code != domain.Prerequisite || !strings.Contains(err.Error(), "cannot bound cost") || !strings.Contains(err.Error(), "daily") {
		t.Fatalf("expected unbounded cost rejection under active cap, got %v", err)
	}

	// 2. Weekly only.
	setCaps(nil, domain.Int64Ptr(800_000), nil)
	if _, err := f.s.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_weekly_over",
		OperationScope:  "scope:weekly",
		Phase:           "scope",
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(800_001),
	}); err == nil || !strings.Contains(err.Error(), "weekly") || !strings.Contains(err.Error(), "800000") {
		t.Fatalf("expected weekly block naming period and remaining, got %v", err)
	}

	// 3. Monthly only.
	setCaps(nil, nil, domain.Int64Ptr(900_000))
	if _, err := f.s.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_monthly_over",
		OperationScope:  "scope:monthly",
		Phase:           "scope",
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(900_001),
	}); err == nil || !strings.Contains(err.Error(), "monthly") || !strings.Contains(err.Error(), "900000") {
		t.Fatalf("expected monthly block naming period and remaining, got %v", err)
	}

	// 4. All three together: prior usage leaves monthly tightest (200k), weekly (300k), daily (500k).
	recordUsageFixture(t, f, f.worker.ID, "inv_prior_usage", "codex", 1_000_000)
	setCaps(domain.Int64Ptr(1_500_000), domain.Int64Ptr(1_300_000), domain.Int64Ptr(1_200_000))
	if _, err := f.s.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_all3_over_monthly",
		OperationScope:  "scope:all3",
		Phase:           "scope",
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(250_000),
	}); err == nil || !strings.Contains(err.Error(), "monthly") || !strings.Contains(err.Error(), "200000") {
		t.Fatalf("expected monthly to block when tightest among all three, got %v", err)
	}
	// Request exceeding both weekly (300k) and monthly (200k) reports both.
	if _, err := f.s.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_all3_over_weekly_monthly",
		OperationScope:  "scope:all3",
		Phase:           "scope",
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(350_000),
	}); err == nil || !strings.Contains(err.Error(), "weekly") || !strings.Contains(err.Error(), "monthly") {
		t.Fatalf("expected weekly and monthly in block message, got %v", err)
	}
	// Exact fit on tightest (200k) succeeds!
	if _, err := f.s.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_all3_exact",
		OperationScope:  "scope:all3",
		Phase:           "scope",
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(200_000),
	}); err != nil {
		t.Fatalf("exact fit against tightest of all three limits should succeed: %v", err)
	}
}

func TestCreditBudgetConcurrencyRaceRestartDuplicatesRetriesAndUncertainCharges(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "private", "foundation.sqlite")
	permissions := &recordingFilePermissions{readers: make(map[string][]uint32)}
	store, err := OpenWithFiles(ctx, dbPath, FileStoreOptions{Permissions: permissions})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2027, 1, 13, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	f := &fixture{s: store, fileACL: permissions, now: now, keys: map[string]securityKeys{}, activations: map[string]domain.ActivateIdentityRequest{}}
	keys := securityPublic(t, "founder")
	identity, err := store.BootstrapIdentity(ctx, keys.public, op().OperationID)
	if err != nil {
		t.Fatal(err)
	}
	identity, _ = securityActivate(t, store, identity, keys, 4100)
	f.founder, err = store.Me(ctx, identity.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	f.worker = f.enroll(t, "worker")

	// Set daily cap = 1_000_000 micro-credits (1.0 credit).
	if _, err := store.SetAgentCreditBudget(ctx, f.founder.ID, f.worker.ID, domain.CreditBudgetSetRequest{
		Command:           domain.Command{OperationID: op().OperationID, ExpectedRevision: 1},
		DailyMicroCredits: domain.Int64Ptr(1_000_000),
		Reason:            "concurrency cap",
	}); err != nil {
		t.Fatal(err)
	}

	// Race 12 concurrent requests each asking for 1_000_000 micro-credits.
	const racers = 12
	var wg sync.WaitGroup
	var mu sync.Mutex
	var winners []domain.CreditReservation
	var blockedCount int
	for i := 0; i < racers; i++ {
		wg.Add(1)
		invID := domain.NewID("invocation")
		go func() {
			defer wg.Done()
			res, err := store.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
				Command:         op(),
				InvocationID:    invID,
				OperationScope:  "execution:race",
				Phase:           domain.ExecutionRun,
				Provider:        "codex",
				Bounded:         true,
				MaxMicroCredits: domain.Int64Ptr(1_000_000),
			})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				winners = append(winners, res.Reservation)
			} else if domain.AsFault(err).Code == domain.Prerequisite {
				blockedCount++
			} else {
				t.Errorf("unexpected race error: %v", err)
			}
		}()
	}
	wg.Wait()
	if len(winners) != 1 || blockedCount != racers-1 {
		t.Fatalf("expected exactly 1 winner and %d blocked, got winners=%d blocked=%d", racers-1, len(winners), blockedCount)
	}
	winner := winners[0]

	// Idempotent duplicate reservation replay with same parameters succeeds without double-counting.
	replayed, err := store.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    winner.InvocationID,
		OperationScope:  "execution:race",
		Phase:           domain.ExecutionRun,
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(1_000_000),
	})
	if err != nil || replayed.Reservation.ID != winner.ID {
		t.Fatalf("expected idempotent reservation replay: %+v, %v", replayed, err)
	}
	// Conflicting reservation parameters for same invocation_id must fail with Conflict.
	if _, err := store.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    winner.InvocationID,
		OperationScope:  "execution:race",
		Phase:           domain.ExecutionRun,
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(500_000),
	}); err == nil || domain.AsFault(err).Code != domain.Conflict {
		t.Fatalf("conflicting reservation must fail with Conflict, got %v", err)
	}

	// Mark winner uncertain (e.g. provider crashed without usage telemetry).
	uncertainRes, err := store.UpdateCreditReservation(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationUpdateRequest{
		Command:       op(),
		ReservationID: winner.ID,
		InvocationID:  winner.InvocationID,
		Status:        domain.ReservationStatusUncertain,
		Reason:        "provider interrupted without telemetry",
	})
	if err != nil || uncertainRes.Status != domain.ReservationStatusUncertain {
		t.Fatalf("expected uncertain reservation: %+v, %v", uncertainRes, err)
	}
	// Uncertain reservation CANNOT be released without settled usage.
	if _, err := store.UpdateCreditReservation(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationUpdateRequest{
		Command:       op(),
		ReservationID: winner.ID,
		Status:        domain.ReservationStatusReleased,
		Reason:        "cannot discard uncertain charge",
	}); err == nil || domain.AsFault(err).Code != domain.Conflict {
		t.Fatalf("uncertain reservation must refuse release, got %v", err)
	}

	// Simulate server restart: close and reopen SQLite store.
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenWithFiles(ctx, dbPath, FileStoreOptions{Permissions: permissions})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reopened.now = func() time.Time { return now }

	// After restart, unresolved uncertain reservation is retained and retry cannot spend the same allowance!
	afterRestart, err := reopened.AgentCreditBudget(ctx, f.worker.ID, f.worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	daily := periodBalance(t, afterRestart, domain.BudgetPeriodDaily)
	if daily.ReservedMicroCredits != 1_000_000 || *daily.RemainingMicroCredits != 0 || len(afterRestart.ActiveReservations) != 1 {
		t.Fatalf("uncertain reservation lost across restart: %+v", afterRestart)
	}
	if _, err := reopened.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_retry_after_restart",
		OperationScope:  "execution:race",
		Phase:           domain.ExecutionRun,
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(1),
	}); err == nil || domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatalf("retry after restart must not spend retained uncertain reservation, got %v", err)
	}

	// Actual usage report arrives (600,000 micro-credits): settles once, releases unused 400,000!
	usageReq := domain.UsageReportRequest{
		Command:      op(),
		InvocationID: winner.InvocationID,
		Phase:        domain.ExecutionRun,
		Provider:     "codex",
		Model:        "test-model",
		Outcome:      "completed",
		CreditSource: domain.CreditSourceProvider,
		TokenSource:  domain.TokenSourceProvider,
		Invocations:  1,
		InputTokens:  100,
		OutputTokens: 50,
		TotalTokens:  150,
		MicroCredits: 600_000,
	}
	if _, err := reopened.RecordAgentUsage(ctx, f.worker.ID, f.worker.ID, usageReq); err != nil {
		t.Fatal(err)
	}
	// Duplicate usage report (new operation_id, same invocation_id + metrics) must settle ONCE!
	dupReq := usageReq
	dupReq.Command = op()
	if _, err := reopened.RecordAgentUsage(ctx, f.worker.ID, f.worker.ID, dupReq); err != nil {
		t.Fatalf("idempotent duplicate usage report should succeed: %v", err)
	}
	// Conflicting usage report for same invocation_id must fail with Conflict.
	conflictReq := usageReq
	conflictReq.Command = op()
	conflictReq.MicroCredits = 100_000
	if _, err := reopened.RecordAgentUsage(ctx, f.worker.ID, f.worker.ID, conflictReq); err == nil || domain.AsFault(err).Code != domain.Conflict {
		t.Fatalf("conflicting usage report must fail with Conflict, got %v", err)
	}

	settledStatus, err := reopened.AgentCreditBudget(ctx, f.worker.ID, f.worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	settledDaily := periodBalance(t, settledStatus, domain.BudgetPeriodDaily)
	if settledDaily.UsedMicroCredits != 600_000 || settledDaily.ReservedMicroCredits != 0 || *settledDaily.RemainingMicroCredits != 400_000 {
		t.Fatalf("expected 600k used, 0 reserved, 400k remaining after settlement: %+v", settledDaily)
	}

	// Pre-launch release frees unused active reservation cleanly.
	preLaunch, err := reopened.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_prelaunch_abort",
		OperationScope:  "execution:abort",
		Phase:           domain.ExecutionRun,
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(400_000),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.UpdateCreditReservation(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationUpdateRequest{
		Command:       op(),
		ReservationID: preLaunch.Reservation.ID,
		InvocationID:  "inv_prelaunch_abort",
		Status:        domain.ReservationStatusReleased,
		Reason:        "provider never started",
	}); err != nil {
		t.Fatal(err)
	}
	afterRelease, err := reopened.AgentCreditBudget(ctx, f.worker.ID, f.worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if *periodBalance(t, afterRelease, domain.BudgetPeriodDaily).RemainingMicroCredits != 400_000 {
		t.Fatalf("pre-launch release should restore 400k remaining: %+v", afterRelease)
	}
}

func TestCreditBudgetClockBoundariesSimultaneousResetsAndLateReports(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	// Start at 2026-12-31 23:59:59Z (Thursday; ISO week 2026-W53 runs Dec 28 -> Jan 4).
	f.now = time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)

	if _, err := f.s.SetAgentCreditBudget(ctx, f.founder.ID, f.worker.ID, domain.CreditBudgetSetRequest{
		Command:             domain.Command{OperationID: op().OperationID, ExpectedRevision: 1},
		DailyMicroCredits:   domain.Int64Ptr(1_000_000),
		WeeklyMicroCredits:  domain.Int64Ptr(2_000_000),
		MonthlyMicroCredits: domain.Int64Ptr(3_000_000),
		Reason:              "boundary clock test",
	}); err != nil {
		t.Fatal(err)
	}

	// Reserve 1_000_000 right before New Year midnight (leaves daily=0, weekly=1M, monthly=2M).
	if _, err := f.s.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_nye_late",
		OperationScope:  "execution:nye",
		Phase:           domain.ExecutionRun,
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(1_000_000),
	}); err != nil {
		t.Fatal(err)
	}

	// Cross midnight to 2027-01-01 00:00:00Z (Friday):
	// Daily and Monthly reset; Weekly (2026-W53) MUST NOT reset and retains the 1M reservation!
	f.now = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	ny, err := f.s.AgentCreditBudget(ctx, f.worker.ID, f.worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d := periodBalance(t, ny, domain.BudgetPeriodDaily); d.UsedMicroCredits != 0 || d.ReservedMicroCredits != 0 || *d.RemainingMicroCredits != 1_000_000 {
		t.Fatalf("daily should reset at 2027-01-01T00:00:00Z: %+v", d)
	}
	if m := periodBalance(t, ny, domain.BudgetPeriodMonthly); m.UsedMicroCredits != 0 || m.ReservedMicroCredits != 0 || *m.RemainingMicroCredits != 3_000_000 {
		t.Fatalf("monthly should reset at 2027-01-01T00:00:00Z: %+v", m)
	}
	if w := periodBalance(t, ny, domain.BudgetPeriodWeekly); w.PeriodKey != "2026-W53" || w.ReservedMicroCredits != 1_000_000 || *w.RemainingMicroCredits != 1_000_000 {
		t.Fatalf("weekly must NOT reset on Friday Jan 1 and must retain 1M reservation: %+v", w)
	}

	// Late usage report for inv_nye_late arrives on 2027-01-01 (actual = 400_000):
	// Must settle into elapsed Dec 31 daily/monthly (leaving Jan 1 daily & monthly at 0!),
	// while updating still-active Week 2026-W53 from 1M reserved -> 400k used (1.6M remaining)!
	recordUsageFixture(t, f, f.worker.ID, "inv_nye_late", "codex", 400_000)
	afterLate, err := f.s.AgentCreditBudget(ctx, f.worker.ID, f.worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d := periodBalance(t, afterLate, domain.BudgetPeriodDaily); d.UsedMicroCredits != 0 || d.ReservedMicroCredits != 0 || *d.RemainingMicroCredits != 1_000_000 {
		t.Fatalf("late report from Dec 31 must not charge Jan 1 daily budget: %+v", d)
	}
	if m := periodBalance(t, afterLate, domain.BudgetPeriodMonthly); m.UsedMicroCredits != 0 || m.ReservedMicroCredits != 0 || *m.RemainingMicroCredits != 3_000_000 {
		t.Fatalf("late report from Dec 31 must not charge Jan 2027 monthly budget: %+v", m)
	}
	if w := periodBalance(t, afterLate, domain.BudgetPeriodWeekly); w.UsedMicroCredits != 400_000 || w.ReservedMicroCredits != 0 || *w.RemainingMicroCredits != 1_600_000 {
		t.Fatalf("late report must settle active Week 2026-W53 to 400k used / 1.6M remaining: %+v", w)
	}

	// Advance to Sunday 2027-01-03 23:59:59Z -> still in 2026-W53.
	f.now = time.Date(2027, 1, 3, 23, 59, 59, 0, time.UTC)
	recordUsageFixture(t, f, f.worker.ID, "inv_jan3", "codex", 500_000)
	sun, err := f.s.AgentCreditBudget(ctx, f.worker.ID, f.worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if w := periodBalance(t, sun, domain.BudgetPeriodWeekly); w.UsedMicroCredits != 900_000 {
		t.Fatalf("expected 900k used in 2026-W53 on Sunday night: %+v", w)
	}
	// 1 second later: Monday 2027-01-04 00:00:00Z -> daily and weekly reset; monthly retains Jan 3's 500k!
	f.now = time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC)
	mon, err := f.s.AgentCreditBudget(ctx, f.worker.ID, f.worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if w := periodBalance(t, mon, domain.BudgetPeriodWeekly); w.PeriodKey != "2027-W01" || w.UsedMicroCredits != 0 {
		t.Fatalf("weekly should reset on Monday Jan 4: %+v", w)
	}
	if m := periodBalance(t, mon, domain.BudgetPeriodMonthly); m.UsedMicroCredits != 500_000 || *m.RemainingMicroCredits != 2_500_000 {
		t.Fatalf("monthly must retain Jan 3 usage after Monday weekly reset: %+v", m)
	}

	// Simultaneous 3-period reset: Sunday 2027-01-31 23:59:59Z -> Monday 2027-02-01 00:00:00Z.
	f.now = time.Date(2027, 1, 31, 23, 59, 59, 0, time.UTC)
	recordUsageFixture(t, f, f.worker.ID, "inv_jan31", "codex", 600_000)
	beforeSim, err := f.s.AgentCreditBudget(ctx, f.worker.ID, f.worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if periodBalance(t, beforeSim, domain.BudgetPeriodDaily).UsedMicroCredits != 600_000 ||
		periodBalance(t, beforeSim, domain.BudgetPeriodWeekly).UsedMicroCredits != 600_000 ||
		periodBalance(t, beforeSim, domain.BudgetPeriodMonthly).UsedMicroCredits != 1_100_000 {
		t.Fatalf("unexpected pre-simultaneous-reset balances: %+v", beforeSim.Periods)
	}
	f.now = time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	afterSim, err := f.s.AgentCreditBudget(ctx, f.worker.ID, f.worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range afterSim.Periods {
		if p.UsedMicroCredits != 0 || p.ReservedMicroCredits != 0 {
			t.Fatalf("simultaneous reset should zero all three periods, got %+v", p)
		}
	}
}

func TestCreditBudgetFounderAuthorityExceptionsRejectionsAndAuditHistory(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.now = time.Date(2027, 1, 13, 12, 0, 0, 0, time.UTC)

	// Create a ready approved task and appoint f.other as project delegate.
	task := f.ready(t)
	project, err := f.s.Project(ctx, f.founder.ID, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Delegate(ctx, f.founder.ID, project.ID, domain.GrantRequest{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: project.Revision},
		AgentID: f.other.ID,
	}); err != nil {
		t.Fatal(err)
	}

	// Reject self-approval and delegate overrides for both cap setting and exceptions.
	if _, err := f.s.SetAgentCreditBudget(ctx, f.worker.ID, f.worker.ID, domain.CreditBudgetSetRequest{
		Command:           domain.Command{OperationID: op().OperationID, ExpectedRevision: 1},
		DailyMicroCredits: domain.Int64Ptr(99_000_000),
		Reason:            "self cap raise",
	}); err == nil || domain.AsFault(err).Code != domain.Denied {
		t.Fatalf("self cap change must be denied, got %v", err)
	}
	if _, err := f.s.SetAgentCreditBudget(ctx, f.other.ID, f.worker.ID, domain.CreditBudgetSetRequest{
		Command:           domain.Command{OperationID: op().OperationID, ExpectedRevision: 1},
		DailyMicroCredits: domain.Int64Ptr(99_000_000),
		Reason:            "delegate cap raise",
	}); err == nil || domain.AsFault(err).Code != domain.Denied {
		t.Fatalf("delegate cap change must be denied, got %v", err)
	}
	if _, err := f.s.GrantCreditBudgetException(ctx, f.worker.ID, f.worker.ID, domain.CreditBudgetExceptionRequest{
		Command:           op(),
		OperationScope:    "execution:task:" + task.ID,
		AffectedPeriods:   []string{domain.BudgetPeriodDaily},
		ExtraMicroCredits: 1_000_000,
		Reason:            "self exception",
		ExpiresAt:         f.now.Unix() + 3600,
	}); err == nil || domain.AsFault(err).Code != domain.Denied {
		t.Fatalf("self exception must be denied, got %v", err)
	}
	if _, err := f.s.GrantCreditBudgetException(ctx, f.other.ID, f.worker.ID, domain.CreditBudgetExceptionRequest{
		Command:           op(),
		OperationScope:    "execution:task:" + task.ID,
		AffectedPeriods:   []string{domain.BudgetPeriodDaily},
		ExtraMicroCredits: 1_000_000,
		Reason:            "delegate override exception",
		ExpiresAt:         f.now.Unix() + 3600,
	}); err == nil || domain.AsFault(err).Code != domain.Denied {
		t.Fatalf("delegate exception override must be denied, got %v", err)
	}

	// Founder sets daily=500k, weekly=1_000k, monthly=5_000k for worker; worker spends 500k.
	if _, err := f.s.SetAgentCreditBudget(ctx, f.founder.ID, f.worker.ID, domain.CreditBudgetSetRequest{
		Command:             domain.Command{OperationID: op().OperationID, ExpectedRevision: 1},
		DailyMicroCredits:   domain.Int64Ptr(500_000),
		WeeklyMicroCredits:  domain.Int64Ptr(1_000_000),
		MonthlyMicroCredits: domain.Int64Ptr(5_000_000),
		Reason:              "enforce daily/weekly/monthly caps",
	}); err != nil {
		t.Fatal(err)
	}
	recordUsageFixture(t, f, f.worker.ID, "inv_base_500k", "codex", 500_000)

	// Founder grants daily-only +600k exception for scope A.
	excA, err := f.s.GrantCreditBudgetException(ctx, f.founder.ID, f.worker.ID, domain.CreditBudgetExceptionRequest{
		Command:           op(),
		OperationScope:    "execution:scope-a",
		AffectedPeriods:   []string{domain.BudgetPeriodDaily},
		ExtraMicroCredits: 600_000,
		Reason:            "approve scope-a daily overrun",
		ExpiresAt:         f.now.Unix() + 600,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Task approval and other agent caps remain completely intact!
	taskCheck, err := f.s.Task(ctx, f.founder.ID, task.ID)
	if err != nil || taskCheck.Readiness == nil || taskCheck.Revision != task.Revision {
		t.Fatalf("budget change/exception modified task approval: %+v, %v", taskCheck, err)
	}

	// Mismatched agent rejected.
	if _, err := f.s.ReserveAgentCredits(ctx, f.other.ID, f.other.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_wrong_agent",
		OperationScope:  "execution:scope-a",
		Phase:           domain.ExecutionRun,
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(400_000),
		ExceptionID:     excA.ID,
	}); err == nil || domain.AsFault(err).Code != domain.Denied {
		t.Fatalf("mismatched agent exception must be denied, got %v", err)
	}

	// Mismatched operation_scope rejected.
	if _, err := f.s.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_wrong_scope",
		OperationScope:  "execution:scope-b",
		Phase:           domain.ExecutionRun,
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(400_000),
		ExceptionID:     excA.ID,
	}); err == nil || domain.AsFault(err).Code != domain.Denied {
		t.Fatalf("mismatched scope exception must be denied, got %v", err)
	}

	// Other limits remain strictly intact! Requesting 600k exceeds remaining weekly (500k) because excA only covers daily!
	if _, err := f.s.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_exceeds_weekly",
		OperationScope:  "execution:scope-a",
		Phase:           domain.ExecutionRun,
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(600_000),
		ExceptionID:     excA.ID,
	}); err == nil || domain.AsFault(err).Code != domain.Prerequisite || !strings.Contains(err.Error(), "weekly") {
		t.Fatalf("non-affected weekly cap must still block 600k, got %v", err)
	}

	// 500k fits BOTH daily (0 + 600k exception) AND weekly (500k remaining) — automatic lookup consumes excA ONCE!
	okRes, err := f.s.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_scope_a_ok",
		OperationScope:  "execution:scope-a",
		Phase:           domain.ExecutionRun,
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(500_000),
	})
	if err != nil || okRes.Reservation.ExceptionID != excA.ID {
		t.Fatalf("expected automatic exception consumption of %s, got %+v, %v", excA.ID, okRes, err)
	}

	// Replaying the consumed exception must fail with Conflict!
	if _, err := f.s.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_replay_exc",
		OperationScope:  "execution:scope-a",
		Phase:           domain.ExecutionRun,
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(100_000),
		ExceptionID:     excA.ID,
	}); err == nil || domain.AsFault(err).Code != domain.Conflict {
		t.Fatalf("replaying consumed exception must fail with Conflict, got %v", err)
	}

	// Revoked exception is rejected.
	excRevoke, err := f.s.GrantCreditBudgetException(ctx, f.founder.ID, f.worker.ID, domain.CreditBudgetExceptionRequest{
		Command:           op(),
		OperationScope:    "execution:scope-revoked",
		AffectedPeriods:   []string{domain.BudgetPeriodDaily, domain.BudgetPeriodWeekly},
		ExtraMicroCredits: 500_000,
		Reason:            "will revoke",
		ExpiresAt:         f.now.Unix() + 600,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.RevokeCreditBudgetException(ctx, f.other.ID, f.worker.ID, domain.CreditBudgetExceptionRevokeRequest{
		Command:     op(),
		ExceptionID: excRevoke.ID,
		Reason:      "delegate revoke denied",
	}); err == nil || domain.AsFault(err).Code != domain.Denied {
		t.Fatalf("delegate revoke must be denied, got %v", err)
	}
	if _, err := f.s.RevokeCreditBudgetException(ctx, f.founder.ID, f.worker.ID, domain.CreditBudgetExceptionRevokeRequest{
		Command:     op(),
		ExceptionID: excRevoke.ID,
		Reason:      "no longer needed",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_use_revoked",
		OperationScope:  "execution:scope-revoked",
		Phase:           domain.ExecutionRun,
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(100_000),
		ExceptionID:     excRevoke.ID,
	}); err == nil || domain.AsFault(err).Code != domain.Conflict {
		t.Fatalf("revoked exception must fail with Conflict, got %v", err)
	}

	// Expired exception is rejected.
	excExpire, err := f.s.GrantCreditBudgetException(ctx, f.founder.ID, f.worker.ID, domain.CreditBudgetExceptionRequest{
		Command:           op(),
		OperationScope:    "execution:scope-exp",
		AffectedPeriods:   []string{domain.BudgetPeriodDaily, domain.BudgetPeriodWeekly},
		ExtraMicroCredits: 500_000,
		Reason:            "short lived",
		ExpiresAt:         f.now.Unix() + 60,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(60 * time.Second)
	if _, err := f.s.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_use_expired",
		OperationScope:  "execution:scope-exp",
		Phase:           domain.ExecutionRun,
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(100_000),
		ExceptionID:     excExpire.ID,
	}); err == nil || domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatalf("expired exception must fail with Prerequisite, got %v", err)
	}

	// Settle inv_scope_a_ok so consumption is audited too.
	recordUsageFixture(t, f, f.worker.ID, "inv_scope_a_ok", "codex", 450_000)

	// Audit history is Founder-only and records every lifecycle event with actor, time, scope, amounts.
	if _, err := f.s.QueryCreditBudgetAudit(ctx, f.worker.ID, f.worker.ID, "", "", 50); err == nil || domain.AsFault(err).Code != domain.Denied {
		t.Fatalf("QueryCreditBudgetAudit must be Founder-only, got %v", err)
	}
	var allAudit []domain.CreditBudgetAuditEvent
	cursor := ""
	for {
		page, err := f.s.QueryCreditBudgetAudit(ctx, f.founder.ID, f.worker.ID, "", cursor, 5)
		if err != nil {
			t.Fatal(err)
		}
		allAudit = append(allAudit, page.Items...)
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	seenTypes := map[string]int{}
	for _, ev := range allAudit {
		if ev.ActorID == "" || ev.CreatedAt <= 0 || ev.AgentID != f.worker.ID {
			t.Fatalf("audit row missing actor/time/agent: %+v", ev)
		}
		seenTypes[ev.EventType]++
	}
	for _, required := range []string{
		domain.BudgetAuditBudgetSet,
		domain.BudgetAuditBudgetSetDenied,
		domain.BudgetAuditExceptionGranted,
		domain.BudgetAuditExceptionDenied,
		domain.BudgetAuditExceptionRevoked,
		domain.BudgetAuditExceptionRejected,
		domain.BudgetAuditExceptionConsumed,
		domain.BudgetAuditReservationCreated,
		domain.BudgetAuditReservationBlocked,
		domain.BudgetAuditUsageSettled,
	} {
		if seenTypes[required] == 0 {
			t.Fatalf("expected durable audit event %q, got counts %+v", required, seenTypes)
		}
	}
}

func TestSQL19CreditBudgetMigrationFromSQL18(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "private", "foundation.sqlite")
	schemas := serverSchemas()
	if len(schemas) != 19 {
		t.Fatalf("expected 19 server schemas, got %d", len(schemas))
	}

	// Open at SQL18 only, bootstrap agents, write usage events and reset display counter.
	oldDB, err := database.Open(ctx, dbPath, schemas[:18], 5)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2027, 1, 13, 12, 0, 0, 0, time.UTC).Unix()
	founderData, _ := encode(domain.Agent{ID: "agent_founder", Name: "Founder", Founder: true, Active: true, Mode: "manual", Revision: 1})
	workerData, _ := encode(domain.Agent{ID: "agent_worker", Name: "Worker", Founder: false, Active: true, Mode: "ai", Revision: 1})
	if _, err := oldDB.ExecContext(ctx, `INSERT INTO agents(id, data, credential_hash, active) VALUES('agent_founder', ?, 'h1', 1), ('agent_worker', ?, 'h2', 1)`, founderData, workerData); err != nil {
		t.Fatal(err)
	}
	usageEvent := domain.UsageEvent{
		ID: "usage_legacy_1", AgentID: "agent_worker", InvocationID: "inv_legacy_1",
		Phase: domain.ExecutionRun, Provider: "codex", CreditSource: domain.CreditSourceProvider,
		TokenSource: domain.TokenSourceProvider, Invocations: 1, MicroCredits: 750_000, Credits: "0.75", RecordedAt: now,
	}
	evData, _ := encode(usageEvent)
	if _, err := oldDB.ExecContext(ctx, `
INSERT INTO agent_usage_events(
 id, agent_id, binding_id, key_generation, invocation_id, task_id, run_id, phase, provider, model, outcome,
 credit_source, token_source, invocations, input_tokens, cached_input_tokens, cache_write_tokens, output_tokens,
 reasoning_tokens, total_tokens, premium_requests_micro, nano_aiu, duration_ms, micro_credits, recorded_at, data
) VALUES ('usage_legacy_1', 'agent_worker', 'agent_worker', 1, 'inv_legacy_1', '', '', 'execution', 'codex', '', 'completed',
 'provider', 'provider', 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 750000, ?, ?)`, now, evData); err != nil {
		t.Fatal(err)
	}
	// Reset display state to 0 before migrating to SQL19.
	resetState, _ := encode(emptyAgentCreditUsage("agent_worker"))
	if _, err := oldDB.ExecContext(ctx, `
INSERT INTO agent_usage_state(agent_id, revision, reset_sequence, reset_at, reset_by, reset_reason, updated_at, data)
VALUES('agent_worker', 2, 1, ?, 'agent_founder', 'pre-migration display reset', ?, ?)`, now, now, resetState); err != nil {
		t.Fatal(err)
	}
	if err := oldDB.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen with SQL19.
	permissions := &recordingFilePermissions{readers: make(map[string][]uint32)}
	upgraded, err := OpenWithFiles(ctx, dbPath, FileStoreOptions{Permissions: permissions})
	if err != nil {
		t.Fatal(err)
	}
	upgraded.now = func() time.Time { return time.Unix(now, 0).UTC() }
	var version int
	if err := upgraded.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != 19 {
		t.Fatalf("expected SQL19 user_version=19, got %d (%v)", version, err)
	}
	// Pre-existing ledger event (750k) must be counted immediately even though display state was reset!
	st, err := upgraded.SetAgentCreditBudget(ctx, "agent_founder", "agent_worker", domain.CreditBudgetSetRequest{
		Command:           domain.Command{OperationID: op().OperationID, ExpectedRevision: 1},
		DailyMicroCredits: domain.Int64Ptr(1_000_000),
		Reason:            "post-migration cap",
	})
	if err != nil {
		t.Fatal(err)
	}
	d := periodBalance(t, st, domain.BudgetPeriodDaily)
	if d.UsedMicroCredits != 750_000 || *d.RemainingMicroCredits != 250_000 {
		t.Fatalf("expected pre-migration ledger usage 750k counted (250k remaining): %+v", d)
	}
	if err := upgraded.Close(); err != nil {
		t.Fatal(err)
	}

	// Opening an SQL19 database with an older SQL18 binary must be refused.
	if _, err := database.Open(ctx, dbPath, schemas[:18], 5); err == nil {
		t.Fatal("opening SQL19 database with SQL18 schema list must be refused")
	}
}

func TestCreditBudgetUpdatesNotifyTargetAndFounderOnly(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	now := time.Date(2027, 2, 10, 12, 0, 0, 0, time.UTC)
	f.s.now = func() time.Time { return now }

	workerPage, err := f.s.Updates(ctx, f.worker.ID, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	otherPage, err := f.s.Updates(ctx, f.other.ID, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	founderPage, err := f.s.Updates(ctx, f.founder.ID, "", 50)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.s.SetAgentCreditBudget(ctx, f.founder.ID, f.worker.ID, domain.CreditBudgetSetRequest{
		Command:           domain.Command{OperationID: op().OperationID, ExpectedRevision: 1},
		DailyMicroCredits: domain.Int64Ptr(500_000),
		Reason:            "notify worker on cap change",
	}); err != nil {
		t.Fatal(err)
	}
	wUpdates, err := f.s.Updates(ctx, f.worker.ID, workerPage.NextCursor, 50)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(wUpdates.Items, func(u domain.Update) bool { return u.Topic == "agent-budget" && u.SourceID == f.worker.ID }) {
		t.Fatalf("expected target worker to receive agent-budget update on cap change, got %+v", wUpdates.Items)
	}
	fUpdates, err := f.s.Updates(ctx, f.founder.ID, founderPage.NextCursor, 50)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(fUpdates.Items, func(u domain.Update) bool { return u.Topic == "agent-budget" && u.SourceID == f.worker.ID }) {
		t.Fatalf("expected Founder to receive agent-budget update on cap change, got %+v", fUpdates.Items)
	}
	oUpdates, err := f.s.Updates(ctx, f.other.ID, otherPage.NextCursor, 50)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(oUpdates.Items, func(u domain.Update) bool { return u.Topic == "agent-budget" }) {
		t.Fatalf("unrelated agent must not receive another agent's budget update: %+v", oUpdates.Items)
	}
}

func TestEstimatedUsageKeepsReservedBoundAndAllowsSingleAuthoritativeSettlement(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "private", "foundation.sqlite")
	permissions := &recordingFilePermissions{readers: make(map[string][]uint32)}
	store, err := OpenWithFiles(ctx, dbPath, FileStoreOptions{Permissions: permissions})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2027, 2, 11, 10, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	f := &fixture{s: store, fileACL: permissions, now: now, keys: map[string]securityKeys{}, activations: map[string]domain.ActivateIdentityRequest{}}
	keys := securityPublic(t, "founder")
	identity, err := store.BootstrapIdentity(ctx, keys.public, op().OperationID)
	if err != nil {
		t.Fatal(err)
	}
	identity, _ = securityActivate(t, store, identity, keys, 4150)
	f.founder, err = store.Me(ctx, identity.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	f.worker = f.enroll(t, "worker")

	if _, err := f.s.SetAgentCreditBudget(ctx, f.founder.ID, f.worker.ID, domain.CreditBudgetSetRequest{
		Command:            domain.Command{OperationID: op().OperationID, ExpectedRevision: 1},
		DailyMicroCredits:  domain.Int64Ptr(1_000_000),
		WeeklyMicroCredits: domain.Int64Ptr(2_000_000),
		Reason:             "daily 1.0 and weekly 2.0 caps for estimated usage test",
	}); err != nil {
		t.Fatal(err)
	}

	// Reserve 600,000 micro-credits for invocation 1.
	res1, err := f.s.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_est_1",
		OperationScope:  "execution:task_est_1",
		Phase:           domain.ExecutionRun,
		Provider:        "codex",
		Model:           "gpt-5.3-codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(600_000),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Record a synthesized display estimate (50,000 micro-credits, credit_source="estimated").
	estReq := domain.UsageReportRequest{
		Command:      op(),
		InvocationID: "inv_est_1",
		Phase:        domain.ExecutionRun,
		Provider:     "codex",
		Model:        "gpt-5.3-codex",
		Outcome:      "completed",
		CreditSource: domain.CreditSourceEstimated,
		TokenSource:  domain.TokenSourceEstimated,
		Invocations:  1,
		InputTokens:  500,
		OutputTokens: 100,
		TotalTokens:  600,
		MicroCredits: 50_000,
	}
	estOut, err := f.s.RecordAgentUsage(ctx, f.worker.ID, f.worker.ID, estReq)
	if err != nil {
		t.Fatalf("recording display estimate failed: %v", err)
	}
	if estOut.Event.CreditSource != domain.CreditSourceEstimated || estOut.Usage.Totals.MicroCredits != 50_000 {
		t.Fatalf("unexpected display estimate outcome: %+v", estOut)
	}

	// The estimate MUST NOT release the 600,000 bound or double-count on top of it.
	statusAfterEst, err := f.s.AgentCreditBudget(ctx, f.worker.ID, f.worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	daily := periodBalance(t, statusAfterEst, domain.BudgetPeriodDaily)
	weekly := periodBalance(t, statusAfterEst, domain.BudgetPeriodWeekly)
	if daily.UsedMicroCredits != 0 || daily.ReservedMicroCredits != 600_000 || *daily.RemainingMicroCredits != 400_000 {
		t.Fatalf("display estimate altered daily allowance: %+v", daily)
	}
	if weekly.UsedMicroCredits != 0 || weekly.ReservedMicroCredits != 600_000 || *weekly.RemainingMicroCredits != 1_400_000 {
		t.Fatalf("display estimate altered weekly allowance: %+v", weekly)
	}
	if len(statusAfterEst.ActiveReservations) != 1 || statusAfterEst.ActiveReservations[0].ID != res1.Reservation.ID ||
		statusAfterEst.ActiveReservations[0].Status != domain.ReservationStatusUncertain {
		t.Fatalf("expected reservation to transition to uncertain after display estimate, got %+v", statusAfterEst.ActiveReservations)
	}

	// A 500,000 call MUST be blocked because 600,000 remains held (400,000 remaining).
	if _, err := f.s.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_blocked_500k",
		OperationScope:  "execution:task_est_2",
		Phase:           domain.ExecutionRun,
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(500_000),
	}); err == nil || domain.AsFault(err).Code != domain.Prerequisite || !strings.Contains(err.Error(), "daily") || !strings.Contains(err.Error(), "400000") {
		t.Fatalf("expected 500,000 request blocked on daily with 400000 remaining, got %v", err)
	}

	// A second different estimate for the same invocation must be rejected.
	otherEst := estReq
	otherEst.Command = op()
	otherEst.MicroCredits = 25_000
	if _, err := f.s.RecordAgentUsage(ctx, f.worker.ID, f.worker.ID, otherEst); domain.AsFault(err).Code != domain.Conflict {
		t.Fatalf("expected Conflict mutating estimate to another estimate, got %v", err)
	}

	// Reopen SQLite store (restart) and verify uncertain bound is still enforced.
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenWithFiles(ctx, dbPath, FileStoreOptions{Permissions: permissions})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reopened.now = func() time.Time { return now }

	afterRestart, err := reopened.AgentCreditBudget(ctx, f.worker.ID, f.worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	daily = periodBalance(t, afterRestart, domain.BudgetPeriodDaily)
	if daily.UsedMicroCredits != 0 || daily.ReservedMicroCredits != 600_000 || *daily.RemainingMicroCredits != 400_000 {
		t.Fatalf("uncertain reservation not preserved across restart: %+v", daily)
	}
	if _, err := reopened.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_blocked_after_restart",
		OperationScope:  "execution:task_est_2",
		Phase:           domain.ExecutionRun,
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(500_000),
	}); err == nil || domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatalf("expected 500,000 call still blocked after restart, got %v", err)
	}

	// Authoritative provider billing (250,000 micro-credits) supersedes the display
	// estimate, settles the uncertain reservation once, and reconciles display totals.
	authReq := domain.UsageReportRequest{
		Command:              op(),
		InvocationID:         "inv_est_1",
		Phase:                domain.ExecutionRun,
		Provider:             "codex",
		Model:                "gpt-5.3-codex",
		Outcome:              "completed",
		CreditSource:         domain.CreditSourceProvider,
		TokenSource:          domain.TokenSourceProvider,
		Invocations:          1,
		InputTokens:          2000,
		OutputTokens:         500,
		TotalTokens:          2500,
		PremiumRequestsMicro: 250_000,
		MicroCredits:         250_000,
	}
	authOut, err := reopened.RecordAgentUsage(ctx, f.worker.ID, f.worker.ID, authReq)
	if err != nil {
		t.Fatalf("authoritative settlement after display estimate failed: %v", err)
	}
	if authOut.Event.ID != estOut.Event.ID || authOut.Event.CreditSource != domain.CreditSourceProvider || authOut.Event.MicroCredits != 250_000 {
		t.Fatalf("expected in-place authoritative upgrade, got %+v (est id=%s)", authOut.Event, estOut.Event.ID)
	}
	if authOut.Usage.Totals.MicroCredits != 250_000 || authOut.Usage.Totals.Invocations != 1 {
		t.Fatalf("display usage double-counted or drifted after authoritative upgrade: %+v", authOut.Usage)
	}

	// Replay with same operation_id and different operation_id: idempotent, settled once.
	if replaySame, err := reopened.RecordAgentUsage(ctx, f.worker.ID, f.worker.ID, authReq); err != nil || replaySame.Usage.Totals.MicroCredits != 250_000 {
		t.Fatalf("same-op authoritative replay failed: %+v %v", replaySame, err)
	}
	authDupOp := authReq
	authDupOp.Command = op()
	if replayDup, err := reopened.RecordAgentUsage(ctx, f.worker.ID, f.worker.ID, authDupOp); err != nil || replayDup.Usage.Totals.MicroCredits != 250_000 {
		t.Fatalf("different-op identical authoritative replay failed: %+v %v", replayDup, err)
	}
	// Divergent second authoritative report or late estimate must fail with Conflict.
	authConflict := authReq
	authConflict.Command = op()
	authConflict.MicroCredits = 300_000
	if _, err := reopened.RecordAgentUsage(ctx, f.worker.ID, f.worker.ID, authConflict); domain.AsFault(err).Code != domain.Conflict {
		t.Fatalf("expected Conflict on second divergent authoritative settlement, got %v", err)
	}
	lateEst := estReq
	lateEst.Command = op()
	if _, err := reopened.RecordAgentUsage(ctx, f.worker.ID, f.worker.ID, lateEst); domain.AsFault(err).Code != domain.Conflict {
		t.Fatalf("expected Conflict on late estimate after authoritative settlement, got %v", err)
	}

	// Budget now reflects exact 250,000 settled spend and admits the 500,000 request.
	settledStatus, err := reopened.AgentCreditBudget(ctx, f.worker.ID, f.worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	daily = periodBalance(t, settledStatus, domain.BudgetPeriodDaily)
	if daily.UsedMicroCredits != 250_000 || daily.ReservedMicroCredits != 0 || *daily.RemainingMicroCredits != 750_000 || len(settledStatus.ActiveReservations) != 0 {
		t.Fatalf("unexpected settled budget status: %+v", settledStatus)
	}
	admitted, err := reopened.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_admitted_500k",
		OperationScope:  "execution:task_est_2",
		Phase:           domain.ExecutionRun,
		Provider:        "codex",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(500_000),
	})
	if err != nil {
		t.Fatalf("expected 500,000 request admitted after exact settlement, got %v", err)
	}

	// Display reset between estimate and authoritative settlement must keep post-reset display at 0
	// while still updating authoritative budget and ledger.
	if _, err := reopened.RecordAgentUsage(ctx, f.worker.ID, f.worker.ID, domain.UsageReportRequest{
		Command:      op(),
		InvocationID: admitted.Reservation.InvocationID,
		Phase:        domain.ExecutionRun,
		Provider:     "codex",
		CreditSource: domain.CreditSourceEstimated,
		TokenSource:  domain.TokenSourceEstimated,
		Invocations:  1,
		InputTokens:  100,
		OutputTokens: 50,
		MicroCredits: 10_000,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.ResetAgentUsage(ctx, f.founder.ID, f.worker.ID, domain.UsageResetRequest{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: 1},
		Reason:  "reset display before authoritative settlement",
	}); err != nil {
		t.Fatal(err)
	}
	postResetAuth, err := reopened.RecordAgentUsage(ctx, f.worker.ID, f.worker.ID, domain.UsageReportRequest{
		Command:      op(),
		InvocationID: admitted.Reservation.InvocationID,
		Phase:        domain.ExecutionRun,
		Provider:     "codex",
		CreditSource: domain.CreditSourceProvider,
		TokenSource:  domain.TokenSourceProvider,
		Invocations:  1,
		InputTokens:  1000,
		OutputTokens: 200,
		MicroCredits: 200_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if postResetAuth.Usage.Totals.MicroCredits != 0 {
		t.Fatalf("pre-reset invocation upgrade must not resurrect reset display totals: %+v", postResetAuth.Usage)
	}
	finalBudget, err := reopened.AgentCreditBudget(ctx, f.worker.ID, f.worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	daily = periodBalance(t, finalBudget, domain.BudgetPeriodDaily)
	if daily.UsedMicroCredits != 450_000 || daily.ReservedMicroCredits != 0 || *daily.RemainingMicroCredits != 550_000 {
		t.Fatalf("expected 450,000 authoritative spend across both settled invocations, got %+v", daily)
	}

	// Verify immutable date-range ledger has exactly 2 authoritative rows (zero duplicates).
	ledger, err := reopened.QueryUsage(ctx, f.founder.ID, "2027-02-11", "2027-02-12", f.worker.ID, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	if ledger.Totals.MicroCredits != 450_000 || ledger.Totals.Invocations != 2 || len(ledger.Events) != 2 {
		t.Fatalf("expected 2 authoritative ledger rows totaling 450,000, got %+v", ledger)
	}
}

func TestStorePartialUsageRetainsBoundWithoutDoubleCountingAndSettlesOnce(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.now = time.Date(2027, 2, 14, 9, 0, 0, 0, time.UTC)

	if _, err := f.s.SetAgentCreditBudget(ctx, f.founder.ID, f.worker.ID, domain.CreditBudgetSetRequest{
		Command:           domain.Command{OperationID: op().OperationID, ExpectedRevision: 1},
		DailyMicroCredits: domain.Int64Ptr(1_000_000),
		Reason:            "daily 1.0 cap for partial telemetry retention test",
	}); err != nil {
		t.Fatal(err)
	}

	// Reserve 600,000 for invocation 1 and 300,000 for invocation 2.
	if _, err := f.s.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_partial_1",
		OperationScope:  "execution:task_partial_1",
		Phase:           domain.ExecutionRun,
		Provider:        "copilot",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(600_000),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.ReserveAgentCredits(ctx, f.worker.ID, f.worker.ID, domain.CreditReservationRequest{
		Command:         op(),
		InvocationID:    "inv_partial_same",
		OperationScope:  "message:room_partial_same",
		Phase:           "message",
		Provider:        "copilot",
		Bounded:         true,
		MaxMicroCredits: domain.Int64Ptr(300_000),
	}); err != nil {
		t.Fatal(err)
	}

	// Both invocations report non-final partial telemetry (100,000 micro-credits, outcome=failed, credit_source=estimated).
	partial1, err := f.s.RecordAgentUsage(ctx, f.worker.ID, f.worker.ID, domain.UsageReportRequest{
		Command:              op(),
		InvocationID:         "inv_partial_1",
		Phase:                domain.ExecutionRun,
		Provider:             "copilot",
		Model:                "gpt-6.1-sol",
		Outcome:              "failed",
		CreditSource:         domain.CreditSourceEstimated,
		TokenSource:          domain.TokenSourceProvider,
		Invocations:          1,
		InputTokens:          900,
		OutputTokens:         150,
		TotalTokens:          1050,
		PremiumRequestsMicro: 100_000,
		MicroCredits:         100_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	partialSame, err := f.s.RecordAgentUsage(ctx, f.worker.ID, f.worker.ID, domain.UsageReportRequest{
		Command:              op(),
		InvocationID:         "inv_partial_same",
		Phase:                "message",
		Provider:             "copilot",
		Model:                "gpt-6.1-sol",
		Outcome:              "failed",
		CreditSource:         domain.CreditSourceEstimated,
		TokenSource:          domain.TokenSourceProvider,
		Invocations:          1,
		InputTokens:          500,
		OutputTokens:         100,
		TotalTokens:          600,
		PremiumRequestsMicro: 100_000,
		MicroCredits:         100_000,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Full unresolved bounds (600,000 + 300,000 = 900,000) MUST remain held with zero double-counting of the 200,000 partial telemetry.
	status, err := f.s.AgentCreditBudget(ctx, f.worker.ID, f.worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	daily := periodBalance(t, status, domain.BudgetPeriodDaily)
	if daily.UsedMicroCredits != 0 || daily.ReservedMicroCredits != 900_000 || *daily.RemainingMicroCredits != 100_000 {
		t.Fatalf("expected 0 used + 900,000 uncertain reserved + 100,000 remaining, got %+v", daily)
	}
	if len(status.ActiveReservations) != 2 ||
		status.ActiveReservations[0].Status != domain.ReservationStatusUncertain ||
		status.ActiveReservations[1].Status != domain.ReservationStatusUncertain {
		t.Fatalf("expected 2 uncertain reservations, got %+v", status.ActiveReservations)
	}

	// Wrong-phase authoritative upgrade must fail with Conflict.
	if _, err := f.s.RecordAgentUsage(ctx, f.worker.ID, f.worker.ID, domain.UsageReportRequest{
		Command:      op(),
		InvocationID: "inv_partial_1",
		Phase:        "message",
		Provider:     "copilot",
		Outcome:      "failed",
		CreditSource: domain.CreditSourceProvider,
		TokenSource:  domain.TokenSourceProvider,
		Invocations:  1,
		MicroCredits: 350_000,
	}); domain.AsFault(err).Code != domain.Conflict {
		t.Fatalf("expected Conflict on mismatched phase authoritative upgrade, got %v", err)
	}

	// Final authoritative provider report with the EXACT SAME micro-credits (100,000) upgrades inv_partial_same cleanly.
	authSame, err := f.s.RecordAgentUsage(ctx, f.worker.ID, f.worker.ID, domain.UsageReportRequest{
		Command:              op(),
		InvocationID:         "inv_partial_same",
		Phase:                "message",
		Provider:             "copilot",
		Model:                "gpt-6.1-sol",
		Outcome:              "failed",
		CreditSource:         domain.CreditSourceProvider,
		TokenSource:          domain.TokenSourceProvider,
		Invocations:          1,
		InputTokens:          500,
		OutputTokens:         100,
		TotalTokens:          600,
		PremiumRequestsMicro: 100_000,
		MicroCredits:         100_000,
	})
	if err != nil {
		t.Fatalf("same-amount authoritative settlement failed: %v", err)
	}
	if authSame.Event.ID != partialSame.Event.ID || authSame.Event.CreditSource != domain.CreditSourceProvider || authSame.Event.MicroCredits != 100_000 {
		t.Fatalf("expected in-place upgrade for same-amount authoritative report, got %+v", authSame.Event)
	}

	// Final authoritative provider report with a LARGER charge (350,000) upgrades inv_partial_1 cleanly.
	authLargerReq := domain.UsageReportRequest{
		Command:              op(),
		InvocationID:         "inv_partial_1",
		Phase:                domain.ExecutionRun,
		Provider:             "copilot",
		Model:                "gpt-6.1-sol",
		Outcome:              "failed",
		CreditSource:         domain.CreditSourceProvider,
		TokenSource:          domain.TokenSourceProvider,
		Invocations:          1,
		InputTokens:          2100,
		OutputTokens:         450,
		TotalTokens:          2550,
		PremiumRequestsMicro: 350_000,
		MicroCredits:         350_000,
	}
	authLarger, err := f.s.RecordAgentUsage(ctx, f.worker.ID, f.worker.ID, authLargerReq)
	if err != nil {
		t.Fatalf("larger authoritative settlement failed: %v", err)
	}
	if authLarger.Event.ID != partial1.Event.ID || authLarger.Event.CreditSource != domain.CreditSourceProvider || authLarger.Event.MicroCredits != 350_000 {
		t.Fatalf("expected in-place upgrade for larger authoritative report, got %+v", authLarger.Event)
	}
	// Display totals must equal 100,000 + 350,000 = 450,000 (never 550,000 or 650,000).
	if authLarger.Usage.Totals.MicroCredits != 450_000 || authLarger.Usage.Totals.Invocations != 2 {
		t.Fatalf("display usage double-counted after partial upgrades: %+v", authLarger.Usage)
	}

	// Replay is idempotent; divergent second authoritative report returns Conflict.
	replayReq := authLargerReq
	replayReq.Command = op()
	if _, err := f.s.RecordAgentUsage(ctx, f.worker.ID, f.worker.ID, replayReq); err != nil {
		t.Fatalf("authoritative replay failed: %v", err)
	}
	divergentReq := authLargerReq
	divergentReq.Command = op()
	divergentReq.MicroCredits = 400_000
	if _, err := f.s.RecordAgentUsage(ctx, f.worker.ID, f.worker.ID, divergentReq); domain.AsFault(err).Code != domain.Conflict {
		t.Fatalf("expected Conflict on second divergent authoritative settlement, got %v", err)
	}

	// Final budget and ledger both show exact 450,000 settled spend and 550,000 remaining.
	finalStatus, err := f.s.AgentCreditBudget(ctx, f.worker.ID, f.worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	daily = periodBalance(t, finalStatus, domain.BudgetPeriodDaily)
	if daily.UsedMicroCredits != 450_000 || daily.ReservedMicroCredits != 0 || *daily.RemainingMicroCredits != 550_000 || len(finalStatus.ActiveReservations) != 0 {
		t.Fatalf("unexpected final budget after partial settlements: %+v", finalStatus)
	}
	ledger, err := f.s.QueryUsage(ctx, f.founder.ID, "2027-02-14", "2027-02-15", f.worker.ID, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	if ledger.Totals.MicroCredits != 450_000 || ledger.Totals.Invocations != 2 || len(ledger.Events) != 2 {
		t.Fatalf("unexpected final usage ledger after partial settlements: %+v", ledger)
	}
}
