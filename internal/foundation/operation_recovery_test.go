package foundation

import (
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func TestOperationRecoveryRefusesUnsafeOffers(t *testing.T) {
	item := domain.OperationRecovery{ID: domain.Hash("subject"), Phase: "review", State: "retry-wait", BlockedSinceAt: 1,
		NextRetryAt: 5, Attempts: 1, CanRecheck: true, Reason: "Invalid response", NextAction: "Recheck eligibility"}
	validate := func(item domain.OperationRecovery) error {
		return validateRecoveryReport(domain.OperationRecoveryReport{ObservedAt: 5, Items: []domain.OperationRecovery{item}}, false)
	}
	if err := validate(item); err != nil {
		t.Fatal(err)
	}
	assertCode(t, validateRecoveryReport(domain.OperationRecoveryReport{ObservedAt: 5, Mode: "ai", AgentRevision: 1}, false), domain.Invalid)
	assertCode(t, validateRecoveryReport(domain.OperationRecoveryReport{ObservedAt: 5}, true), domain.Invalid)
	assertCode(t, validateRecoveryReport(domain.OperationRecoveryReport{ObservedAt: 5, Mode: "ai"}, true), domain.Invalid)
	assertCode(t, validateRecoveryReport(domain.OperationRecoveryReport{ObservedAt: 5, Mode: "unknown", AgentRevision: 1}, true), domain.Invalid)
	if err := validateRecoveryReport(domain.OperationRecoveryReport{ObservedAt: 5, Mode: "ai", AgentRevision: 1, Items: []domain.OperationRecovery{item}}, true); err != nil {
		t.Fatal(err)
	}
	for _, edit := range []func(*domain.OperationRecovery){
		func(x *domain.OperationRecovery) { x.State = "blocked" },
		func(x *domain.OperationRecovery) { x.NextRetryAt++ },
		func(x *domain.OperationRecovery) { x.NextRetryAt = 0 },
		func(x *domain.OperationRecovery) { x.Attempts = domain.MaxPlanningAttempts },
	} {
		invalid := item
		edit(&invalid)
		assertCode(t, validate(invalid), domain.Invalid)
	}
}

func TestOperationRecoveryReplayExpiryAndPause(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	target := f.worker.ID
	item := domain.OperationRecovery{ID: domain.Hash("source"), Phase: "request", State: "waiting", BlockedSinceAt: f.now.Unix() - 1, Attempts: 1, Reason: "Needs readiness", NextAction: "Inspect task", CanRecheck: true}
	report := domain.OperationRecoveryReport{ObservedAt: f.now.Unix(), Items: []domain.OperationRecovery{item}}
	send := func() domain.OperationRecheckReceipt {
		t.Helper()
		receipt, err := f.s.ReportOperationRecovery(ctx, target, target, report)
		if err != nil {
			t.Fatal(err)
		}
		return receipt
	}
	view := func() domain.OperationRecoverySnapshot {
		t.Helper()
		data, err := f.s.OperationRecovery(ctx, f.founder.ID, target)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	wake := func() error {
		_, err := f.s.RequestOperationRecheck(ctx, f.founder.ID, target, domain.OperationRecheck{Command: op(), RecoveryID: item.ID, Reason: "Inspect a waiting operation"})
		return err
	}
	send()
	if err := wake(); err != nil {
		t.Fatal(err)
	}
	if send().State != "queued" {
		t.Fatal("missing recheck")
	}
	f.now = f.now.Add(2 * time.Minute)
	if send().State != "observed" || !view().Stale || view().Items[0].CanRecheck {
		t.Fatal("duplicate revived expired control")
	}
	assertCode(t, wake(), domain.Conflict)
	report.ObservedAt = f.now.Unix()
	send()
	if err := wake(); err != nil {
		t.Fatal(err)
	}
	cmd := op()
	current, err := f.s.Agent(ctx, f.founder.ID, target)
	if err != nil {
		t.Fatal(err)
	}
	cmd.ExpectedRevision = current.Revision
	if _, err := f.s.SetMode(ctx, f.founder.ID, target, domain.ModeRequest{Command: cmd, Mode: "manual", Reason: "Pause"}); err != nil {
		t.Fatal(err)
	}
	if send().State != "observed" || view().Items[0].CanRecheck {
		t.Fatal("recheck crossed a pause")
	}
	assertCode(t, wake(), domain.Conflict)
	report.Items[0].TaskID = "task_absent"
	report.ObservedAt++
	send()
	if len(view().Items) != 0 {
		t.Fatal("absent task was still offered")
	}
}
