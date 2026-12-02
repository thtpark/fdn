package foundation

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/database"
	"github.com/thtpark/fdn/internal/domain"
)

func TestSQL14MigrationPreservesSQL13StateAndSupportsCreditUsage(t *testing.T) {
	ctx := context.Background()
	rawDir := t.TempDir()
	resolvedDir, err := filepath.EvalSymlinks(rawDir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(resolvedDir, "private", "foundation.sqlite")
	oldDB, err := database.Open(ctx, path, serverSchemas()[:13], 5)
	if err != nil {
		t.Fatal(err)
	}
	var oldVer int
	if err := oldDB.QueryRowContext(ctx, "PRAGMA user_version").Scan(&oldVer); err != nil || oldVer != 13 {
		t.Fatalf("expected SQL13 setup, got version=%d err=%v", oldVer, err)
	}
	if err := oldDB.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var newVer int
	if err := store.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&newVer); err != nil || newVer != len(serverSchemas()) {
		t.Fatalf("expected SQL14 (%d), got %d (err=%v)", len(serverSchemas()), newVer, err)
	}
}

func TestCreditUsageRecordingVisibilityFounderDateRangeQueryAndReset(t *testing.T) {
	ctx := context.Background()
	f := newSecurityFixture(t)
	store := f.s
	founderID := f.founder.AgentID
	a1Ident, _, _ := f.register(t, "Atlas", 4201)
	a2Ident, _, _ := f.register(t, "Ember", 4202)
	atlasID := a1Ident.AgentID
	emberID := a2Ident.AgentID

	nowUnix := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC).Unix()
	store.now = func() time.Time { return time.Unix(nowUnix, 0).UTC() }

	// Uninitialized agent omits Agent.Usage on Agent record while AgentUsage returns zeroed Revision 1.
	initialAgent, err := store.Agent(ctx, emberID, atlasID)
	if err != nil || initialAgent.Usage != nil {
		t.Fatalf("expected nil Agent.Usage before any usage recorded, got %+v err=%v", initialAgent.Usage, err)
	}
	initialUsage, err := store.AgentUsage(ctx, emberID, atlasID)
	if err != nil || initialUsage.AgentID != atlasID || initialUsage.Revision != 1 || initialUsage.Totals.Credits != "0" {
		t.Fatalf("unexpected initial AgentUsage: %+v err=%v", initialUsage, err)
	}

	// Self-only enforcement: Ember cannot forge usage for Atlas.
	_, err = store.RecordAgentUsage(ctx, emberID, atlasID, domain.UsageReportRequest{
		Command:      domain.Command{OperationID: "op_forge_1"},
		InvocationID: "inv_forge_1",
		Phase:        "execution",
		Provider:     "codex",
		CreditSource: domain.CreditSourceEstimated,
		TokenSource:  domain.TokenSourceProvider,
		Invocations:  1,
		InputTokens:  100,
		OutputTokens: 50,
		MicroCredits: 17_500,
	})
	if domain.AsFault(err).Code != domain.Denied {
		t.Fatalf("expected Denied when recording usage for another agent, got %v", err)
	}

	// Atlas records day-1 Copilot usage (1.5 credits) and Codex usage (0.5 credits).
	report1 := domain.UsageReportRequest{
		Command:              domain.Command{OperationID: "op_atlas_u1"},
		InvocationID:         "inv_atlas_01",
		Phase:                "execution",
		Provider:             "copilot",
		Model:                "gpt-6.1-sol",
		Outcome:              "completed",
		CreditSource:         domain.CreditSourceProvider,
		TokenSource:          domain.TokenSourceProvider,
		Invocations:          1,
		InputTokens:          5000,
		CachedInputTokens:    3000,
		OutputTokens:         600,
		PremiumRequestsMicro: 1_500_000,
		MicroCredits:         1_500_000,
	}
	out1, err := store.RecordAgentUsage(ctx, atlasID, atlasID, report1)
	if err != nil || out1.Usage.Totals.Credits != "1.5" || out1.Usage.Totals.TotalTokens != 5600 {
		t.Fatalf("unexpected first usage outcome: %+v err=%v", out1, err)
	}

	// Idempotent replay with same operation_id and with different operation_id for same invocation_id.
	replay1, err := store.RecordAgentUsage(ctx, atlasID, atlasID, report1)
	if err != nil || replay1.Event.ID != out1.Event.ID || replay1.Usage.Totals.MicroCredits != 1_500_000 {
		t.Fatalf("operation replay double-counted or changed event: %+v err=%v", replay1, err)
	}
	dupOp := report1
	dupOp.OperationID = "op_atlas_u1_dup"
	replayDup, err := store.RecordAgentUsage(ctx, atlasID, atlasID, dupOp)
	if err != nil || replayDup.Event.ID != out1.Event.ID || replayDup.Usage.Totals.MicroCredits != 1_500_000 {
		t.Fatalf("invocation_id deduplication failed: %+v err=%v", replayDup, err)
	}
	conflictReq := report1
	conflictReq.OperationID = "op_atlas_u1_conflict"
	conflictReq.MicroCredits = 2_000_000
	if _, err := store.RecordAgentUsage(ctx, atlasID, atlasID, conflictReq); domain.AsFault(err).Code != domain.Conflict {
		t.Fatalf("expected Conflict when mutating recorded invocation metrics, got %v", err)
	}

	// Second Atlas usage on Dec 2 (0.5 credits on Codex) + Local usage (0 credits, 2000 tokens).
	nowUnix = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC).Unix()
	if _, err := store.RecordAgentUsage(ctx, atlasID, atlasID, domain.UsageReportRequest{
		Command:      domain.Command{OperationID: "op_atlas_u2"},
		InvocationID: "inv_atlas_02",
		Phase:        "message",
		Provider:     "codex",
		Model:        "gpt-5.3-codex",
		Outcome:      "responded",
		CreditSource: domain.CreditSourceEstimated,
		TokenSource:  domain.TokenSourceProvider,
		Invocations:  1,
		InputTokens:  5000,
		OutputTokens: 1000,
		MicroCredits: 500_000,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecordAgentUsage(ctx, atlasID, atlasID, domain.UsageReportRequest{
		Command:      domain.Command{OperationID: "op_atlas_u3"},
		InvocationID: "inv_atlas_03",
		Phase:        "research",
		Provider:     "local",
		Model:        "qwen3.8:27b-q8_0",
		Outcome:      "researched",
		CreditSource: domain.CreditSourceLocal,
		TokenSource:  domain.TokenSourceProvider,
		Invocations:  1,
		InputTokens:  1500,
		OutputTokens: 500,
		MicroCredits: 0,
	}); err != nil {
		t.Fatal(err)
	}

	// Ember records 0.75 credits on Dec 2.
	if _, err := store.RecordAgentUsage(ctx, emberID, emberID, domain.UsageReportRequest{
		Command:      domain.Command{OperationID: "op_ember_u1"},
		InvocationID: "inv_ember_01",
		Phase:        "verification",
		Provider:     "antigravity",
		Model:        "gemini-4-carbon-high",
		Outcome:      "reviewed",
		CreditSource: domain.CreditSourceEstimated,
		TokenSource:  domain.TokenSourceProvider,
		Invocations:  1,
		InputTokens:  3000,
		OutputTokens: 2400,
		MicroCredits: 750_000,
	}); err != nil {
		t.Fatal(err)
	}

	// Team-visible current summary: Ember can view Atlas's current usage via Agent, Agents, and AgentUsage.
	atlasProjected, err := store.Agent(ctx, emberID, atlasID)
	if err != nil || atlasProjected.Usage == nil || atlasProjected.Usage.Totals.Credits != "2" ||
		atlasProjected.Usage.Totals.Invocations != 3 || len(atlasProjected.Usage.ByProvider) != 3 {
		t.Fatalf("expected team-visible Atlas usage of 2 credits across 3 providers, got %+v err=%v", atlasProjected.Usage, err)
	}

	// Non-Founder (even a project delegate!) CANNOT query usages by date range and CANNOT reset usage.
	proj, err := store.CreateProject(ctx, founderID, domain.ProjectRequest{
		Command: domain.Command{OperationID: "op_proj_usage"},
		Name:    "Usage Auth Check",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Delegate(ctx, founderID, proj.ID, domain.GrantRequest{
		Command: domain.Command{OperationID: "op_del_ember", ExpectedRevision: proj.Revision},
		AgentID: emberID,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.QueryUsage(ctx, emberID, "2026-12-01", "2026-12-03", "", "", 50); domain.AsFault(err).Code != domain.Denied {
		t.Fatalf("expected non-Founder QueryUsage to fail with Denied, got %v", err)
	}
	if _, err := store.ResetAgentUsage(ctx, emberID, atlasID, domain.UsageResetRequest{
		Command: domain.Command{OperationID: "op_ember_reset"},
		Reason:  "Attempt unauthorized reset",
	}); domain.AsFault(err).Code != domain.Denied {
		t.Fatalf("expected non-Founder ResetAgentUsage to fail with Denied, got %v", err)
	}
	if _, err := store.ResetAgentUsage(ctx, atlasID, atlasID, domain.UsageResetRequest{
		Command: domain.Command{OperationID: "op_self_reset"},
		Reason:  "Attempt self reset",
	}); domain.AsFault(err).Code != domain.Denied {
		t.Fatalf("expected non-Founder self ResetAgentUsage to fail with Denied, got %v", err)
	}

	// Founder queries Dec 1 only -> sees only Atlas's 1.5 credits.
	dec1, err := store.QueryUsage(ctx, founderID, "2026-12-01", "2026-12-01", "", "", 50)
	if err != nil || dec1.Totals.Credits != "1.5" || len(dec1.ByAgent) != 1 || dec1.ByAgent[0].AgentID != atlasID || len(dec1.Events) != 1 {
		t.Fatalf("unexpected Dec 1 usage query result: %+v err=%v", dec1, err)
	}

	// Founder queries Dec 1..Dec 2 -> sees 2.75 total credits (Atlas 2.0, Ember 0.75) and pagination works.
	page1, err := store.QueryUsage(ctx, founderID, "2026-12-01", "2026-12-02", "", "", 2)
	if err != nil || page1.Totals.Credits != "2.75" || len(page1.ByAgent) != 2 || len(page1.Events) != 2 || page1.NextCursor == "" {
		t.Fatalf("unexpected Dec 1..2 page 1: %+v err=%v", page1, err)
	}
	page2, err := store.QueryUsage(ctx, founderID, "2026-12-01", "2026-12-02", "", page1.NextCursor, 2)
	if err != nil || len(page2.Events) != 2 || page2.NextCursor != "" {
		t.Fatalf("unexpected Dec 1..2 page 2: %+v err=%v", page2, err)
	}

	// Founder resets Atlas's usage; then in the EXACT SAME Unix second Atlas records 0.25 credits!
	resetReq := domain.UsageResetRequest{
		Command: domain.Command{OperationID: "op_founder_reset_atlas", ExpectedRevision: 1},
		Reason:  "Start new billing cycle",
	}
	resetOut, err := store.ResetAgentUsage(ctx, founderID, atlasID, resetReq)
	if err != nil || resetOut.Revision != 2 || resetOut.Totals.Credits != "0" || len(resetOut.ByProvider) != 0 ||
		resetOut.ResetBy != founderID || resetOut.ResetReason != "Start new billing cycle" || resetOut.ResetAt != nowUnix {
		t.Fatalf("unexpected reset result: %+v err=%v", resetOut, err)
	}

	// Atlas records 0.25 credits in the same second right after reset.
	if _, err := store.RecordAgentUsage(ctx, atlasID, atlasID, domain.UsageReportRequest{
		Command:      domain.Command{OperationID: "op_atlas_post_reset"},
		InvocationID: "inv_atlas_04",
		Phase:        "message",
		Provider:     "copilot",
		Outcome:      "responded",
		CreditSource: domain.CreditSourceProvider,
		TokenSource:  domain.TokenSourceProvider,
		Invocations:  1,
		InputTokens:  1000,
		OutputTokens: 200,
		MicroCredits: 250_000,
	}); err != nil {
		t.Fatal(err)
	}

	// Replaying the original reset operation returns the original receipt WITHOUT wiping the new 0.25 credits!
	replayedReset, err := store.ResetAgentUsage(ctx, founderID, atlasID, resetReq)
	if err != nil || replayedReset.Totals.Credits != "0" || replayedReset.Revision != 2 {
		t.Fatalf("unexpected reset replay receipt: %+v err=%v", replayedReset, err)
	}
	currentAtlas, err := store.AgentUsage(ctx, emberID, atlasID)
	if err != nil || currentAtlas.Totals.Credits != "0.25" || currentAtlas.Totals.Invocations != 1 || currentAtlas.Revision != 2 {
		t.Fatalf("post-reset usage was lost or miscounted: %+v err=%v", currentAtlas, err)
	}

	// Historical date-range query STILL includes pre-reset + post-reset Atlas usage (2.0 + 0.25 = 2.25 credits)!
	atlasHistory, err := store.QueryUsage(ctx, founderID, "2026-12-01", "2026-12-02", atlasID, "", 50)
	if err != nil || atlasHistory.Totals.Credits != "2.25" || atlasHistory.Totals.Invocations != 4 || len(atlasHistory.Events) != 4 {
		t.Fatalf("historical date-range query lost pre-reset events: %+v err=%v", atlasHistory, err)
	}
}
