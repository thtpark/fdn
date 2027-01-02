package api

import (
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
	report := domain.OperationRecoveryReport{ObservedAt: now, Items: []domain.OperationRecovery{item}}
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
