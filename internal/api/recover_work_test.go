package api

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/evolution"
)

func TestRecoverWorkNegotiatedTargetOnlyAndExactReplay(t *testing.T) {
	f := newAuthenticationAPIFixture(t)
	ctx := t.Context()
	founder := messageFixtureClient(t, f.server, f.founder.ID)
	worker := messageFixtureClient(t, f.server, f.target.ID)
	delegate := messageFixtureClient(t, f.server, f.delegate.ID)
	if supported, err := founder.RecoverWorkSupported(ctx); err != nil || !supported {
		t.Fatal(supported, err)
	}
	if legacy, err := founder.Discover(ctx); err != nil || legacy.Profile != evolution.Profile || legacy.Selected["command.agents.by_id.recover-work"] != "" {
		t.Fatal(legacy, err)
	}
	req := domain.AgentResetRequest{Command: domain.Command{OperationID: "recover-work.v1"}, Reason: "Review one isolated decision"}
	path := Path("agents", f.target.ID, "recover-work")
	call := func(c *Client, req domain.AgentResetRequest) (domain.AgentOperation, error) {
		return Call[domain.AgentOperation](ctx, c, "POST", path, req)
	}
	status := Path("agents", f.target.ID, "recovery-status")
	now := time.Now().Unix()
	item := domain.OperationRecovery{ID: domain.Hash("a"), State: "blocked", Reason: "Rejected decision", NextAction: "Inspect", Phase: "preflight", BlockedSinceAt: now - 12, Attempts: 3, WaitingCount: 1}
	report := domain.OperationRecoveryReport{ObservedAt: now, Mode: "ai", AgentRevision: f.target.Revision, Items: []domain.OperationRecovery{item}}
	if _, err := Call[domain.OperationRecheckReceipt](ctx, founder, "POST", status, report); domain.AsFault(err).Code != domain.Denied {
		t.Fatal(err)
	}
	if _, err := Call[domain.OperationRecheckReceipt](ctx, worker, "POST", status, report); err != nil {
		t.Fatal(err)
	}
	h := apiHealthObservation()
	if _, err := f.store.HeartbeatWithHealth(ctx, f.target.ID, &h); err != nil {
		t.Fatal(err)
	}
	for _, c := range []*Client{worker, delegate} {
		if _, err := call(c, req); err == nil || domain.AsFault(err).Code != domain.Denied {
			t.Fatal(err)
		}
	}
	got, err := call(founder, req)
	if err != nil || got.Kind != "work-recovery" || got.TargetID != f.target.ID || got.State != "queued" || got.ExpectedFence != item.ID || got.Reason != req.Reason {
		t.Fatal(got, err)
	}
	if err := domain.ValidateAgentOperation(got); err != nil {
		t.Fatal(err)
	}
	if repeat, err := call(founder, req); err != nil || repeat.ID != got.ID {
		t.Fatal("changed replay", repeat, err)
	}
	other := req
	other.OperationID += ".other"
	if _, err := call(founder, other); err == nil || domain.AsFault(err).Code != domain.Conflict {
		t.Fatal("concurrent request", err)
	}
	if _, err := Call[domain.AgentOperation](ctx, delegate, "GET", Path("agent-operations", got.ID), nil); err == nil {
		t.Fatal("leaked recovery")
	}
	pending, err := Call[domain.Page[domain.AgentOperation]](ctx, worker, "GET", "/v1/agent-operations", nil)
	if err != nil || len(pending.Items) != 1 || pending.Items[0].ID != got.ID {
		t.Fatal(pending, err)
	}
	post := func(op domain.AgentOperation, s string, result *domain.AgentOperationResult) (domain.AgentOperation, error) {
		return Call[domain.AgentOperation](ctx, worker, "POST", Path("agent-operations", got.ID, "result"), domain.AgentOperationReport{Command: domain.Command{OperationID: domain.NewID("control"), ExpectedRevision: op.Revision}, State: s, Result: result})
	}
	checked, err := post(got, "checking", nil)
	if err != nil {
		t.Fatal(err)
	}
	res := &domain.AgentOperationResult{Code: "runtime-reset", CapturedAt: checked.ServerObservedAt, ModeAtCheck: "ai", Observation: &domain.AgentInspection{WorkSlot: "free", ObservedAt: now}}
	if _, err := post(checked, "reset", res); err == nil {
		t.Fatal("allowed cross-kind result")
	}
	res.Code = "review-authorized"
	done, err := post(checked, "recovered", res)
	if err != nil || done.State != "recovered" {
		t.Fatal(done, err)
	}
	if replay, err := call(founder, req); err != nil || replay.ID != got.ID || replay.State != "recovered" {
		t.Fatal(replay, err)
	}
}

func TestRecoverWorkStatusBindsModeAuthorityAndLegacyRouteCapsFields(t *testing.T) {
	f := newAuthenticationAPIFixture(t)
	ctx := t.Context()
	var clock atomic.Int64
	fixed := time.Now().UTC().Truncate(time.Second).Unix()
	clock.Store(fixed - 1)
	f.store.SetClock(func() time.Time { return time.Unix(clock.Load(), 0).UTC() })

	founder := messageFixtureClient(t, f.server, f.founder.ID)
	worker := messageFixtureClient(t, f.server, f.target.ID)
	legacyPath := Path("agents", f.target.ID, "recovery")
	statusPath := Path("agents", f.target.ID, "recovery-status")
	recoverPath := Path("agents", f.target.ID, "recover-work")

	// Legacy recovery.v1 must reject appended mode-authority fields at the wire limit.
	if _, err := Call[domain.OperationRecheckReceipt](ctx, worker, "POST", legacyPath, domain.OperationRecoveryReport{
		ObservedAt: fixed - 1, Mode: "ai", AgentRevision: f.target.Revision,
	}); err == nil || domain.AsFault(err).Code != domain.Invalid {
		t.Fatalf("legacy recovery route accepted mode authority fields: %v", err)
	}
	// recovery-status.v1 must require observation-time mode authority.
	if _, err := Call[domain.OperationRecheckReceipt](ctx, worker, "POST", statusPath, domain.OperationRecoveryReport{
		ObservedAt: fixed - 1,
	}); err == nil || domain.AsFault(err).Code != domain.Invalid {
		t.Fatalf("recovery-status accepted missing mode authority: %v", err)
	}

	item := domain.OperationRecovery{
		ID: domain.Hash("delayed-api"), State: "blocked", Reason: "Rejected decision",
		NextAction: "Inspect", Phase: "preflight", BlockedSinceAt: fixed - 12, Attempts: 3, WaitingCount: 1,
	}
	h := apiHealthObservation()
	h.ObservedAt, h.AuthenticationObservedAt, h.PhaseStartedAt, h.BlockedSinceAt = fixed-1, fixed-1, fixed-1, fixed-1
	if _, err := f.store.HeartbeatWithHealth(ctx, f.target.ID, &h); err != nil {
		t.Fatal(err)
	}

	// Retain a valid snapshot at T-1 under initial mode authority.
	initial := f.target
	if _, err := Call[domain.OperationRecheckReceipt](ctx, worker, "POST", statusPath, domain.OperationRecoveryReport{
		ObservedAt: fixed - 1, Mode: "ai", AgentRevision: initial.Revision, Items: []domain.OperationRecovery{item},
	}); err != nil {
		t.Fatal(err)
	}

	// Advance to T, hold a pre-pause report unsent, then pause and resume within second T.
	clock.Store(fixed)
	delayedPrePause := domain.OperationRecoveryReport{
		ObservedAt: fixed, Mode: "ai", AgentRevision: initial.Revision, Items: []domain.OperationRecovery{item},
	}
	setMode := func(expectedRev int64, mode, reason string) domain.Agent {
		t.Helper()
		updated, err := Call[domain.Agent](ctx, founder, "POST", Path("agents", f.target.ID, "mode"), domain.ModeRequest{
			Command: domain.Command{OperationID: domain.NewID("mode"), ExpectedRevision: expectedRev},
			Mode:    mode, Reason: reason,
		})
		if err != nil {
			t.Fatal(err)
		}
		return updated
	}
	paused := setMode(initial.Revision, "manual", "API same-second pause")
	resumed := setMode(paused.Revision, "ai", "API same-second resume")

	// Advance server clock to T+1 before first delivery of the pre-pause ObservedAt=T report.
	clock.Store(fixed + 1)
	if _, err := Call[domain.OperationRecheckReceipt](ctx, worker, "POST", statusPath, delayedPrePause); err == nil || domain.AsFault(err).Code != domain.Conflict {
		t.Fatalf("delayed pre-pause report was not rejected: %v", err)
	}
	if _, err := Call[domain.AgentOperation](ctx, founder, "POST", recoverPath, domain.AgentResetRequest{
		Command: domain.Command{OperationID: domain.NewID("rec")}, Reason: "Must not authorize from delayed pre-pause report",
	}); err == nil || domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatalf("delayed pre-pause report enabled recover-work: %v", err)
	}

	// A genuine post-resume observation under resumed.Revision authorizes recovery.
	if _, err := Call[domain.OperationRecheckReceipt](ctx, worker, "POST", statusPath, domain.OperationRecoveryReport{
		ObservedAt: fixed + 1, Mode: "ai", AgentRevision: resumed.Revision, Items: []domain.OperationRecovery{item},
	}); err != nil {
		t.Fatal(err)
	}
	op, err := Call[domain.AgentOperation](ctx, founder, "POST", recoverPath, domain.AgentResetRequest{
		Command: domain.Command{OperationID: domain.NewID("rec")}, Reason: "Authorize after post-resume status",
	})
	if err != nil || op.Kind != "work-recovery" || op.State != "queued" {
		t.Fatalf("post-resume recover-work failed: %+v err=%v", op, err)
	}
}
