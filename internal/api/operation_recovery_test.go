package api

import (
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/evolution"
)

func TestRecoverySnapshotIsPrivateAndRecheckTargetsOneObservation(t *testing.T) {
	f := newAuthenticationAPIFixture(t)
	ctx := t.Context()
	founder := messageFixtureClient(t, f.server, f.founder.ID)
	worker := messageFixtureClient(t, f.server, f.target.ID)
	other := messageFixtureClient(t, f.server, f.delegate.ID)
	supported, err := founder.RecoverySupported(ctx)
	if err != nil || !supported {
		t.Fatal("recovery discovery", supported, err)
	}
	base, err := founder.Discover(ctx)
	if err != nil || base.Profile != evolution.Profile || base.Selected["command.agents.by_id.recheck"] != "" {
		t.Fatal("existing profile changed", err)
	}
	path := Path("agents", f.target.ID, "recovery")
	command := Path("agents", f.target.ID, "recheck")
	first := domain.OperationRecovery{ID: domain.Hash("first"), Phase: "request", State: "waiting", BlockedSinceAt: time.Now().Unix() - 20, Reason: "Prerequisite missing", NextAction: "Check task readiness", Attempts: 1, WaitingCount: 1, CanRecheck: true}
	report := domain.OperationRecoveryReport{ObservedAt: first.BlockedSinceAt + 1, Items: []domain.OperationRecovery{first}}
	send := func(c *Client) (domain.OperationRecheckReceipt, error) {
		return Call[domain.OperationRecheckReceipt](ctx, c, "POST", path, report)
	}
	check := func(c *Client, id, op string) (domain.OperationRecheckReceipt, error) {
		return Call[domain.OperationRecheckReceipt](ctx, c, "POST", command, domain.OperationRecheck{Command: domain.Command{OperationID: op}, RecoveryID: id, Reason: "Check current conditions"})
	}
	fail := func(err error, code domain.Code) {
		t.Helper()
		if err == nil || domain.AsFault(err).Code != code {
			t.Fatalf("want %v, got %v", code, err)
		}
	}
	_, err = send(founder)
	fail(err, domain.Denied)
	if obs, err := send(worker); err != nil || obs.State != "observed" {
		t.Fatal(obs, err)
	}
	_, err = Call[domain.OperationRecoverySnapshot](ctx, other, "GET", path, nil)
	fail(err, domain.Denied)
	data, err := Call[domain.OperationRecoverySnapshot](ctx, founder, "GET", path, nil)
	if err != nil || data.Stale || len(data.Items) != 1 || data.Items[0] != first {
		t.Fatal(data, err, f.target.Mode)
	}
	_, err = check(worker, first.ID, "foreign")
	fail(err, domain.Denied)
	_, err = check(founder, domain.Hash("other"), "mismatch")
	fail(err, domain.Conflict)
	receipt, err := check(founder, first.ID, "recheck-one")
	if err != nil || receipt.State != "queued" || receipt.RecoveryID != first.ID || receipt.RequestID == "" {
		t.Fatal(receipt, err)
	}
	if replay, err := check(founder, first.ID, "recheck-one"); err != nil || replay != receipt {
		t.Fatal("receipt replay", replay, err)
	}
	_, err = check(founder, first.ID, "repeat")
	fail(err, domain.Conflict)
	report.ObservedAt++
	if got, err := send(worker); err != nil || got != receipt {
		t.Fatal("worker didn't receive exact recheck", got, err)
	}
	report.AcknowledgedID = receipt.RequestID
	report.ObservedAt++
	if got, err := send(worker); err != nil || got.State != "observed" {
		t.Fatal("acknowledgement", got, err)
	}
	report.AcknowledgedID = ""
	report.ObservedAt--
	_, err = send(worker)
	fail(err, domain.Conflict)
	report.ObservedAt += 2
	report.Items = append(report.Items, first)
	_, err = send(worker)
	fail(err, domain.Invalid)
	report.Items = nil
	if got, err := send(worker); err != nil || got.State != "observed" {
		t.Fatal("clear after settlement", got, err)
	}
	_, err = check(founder, first.ID, "settled")
	fail(err, domain.Conflict)
}
