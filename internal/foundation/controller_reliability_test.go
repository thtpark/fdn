package foundation

import (
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"strings"
	"testing"
	"time"
)

func TestControllerPauseSettlementIsIdempotent(t *testing.T) {
	f := newFixture(t)
	task := f.ready(t)
	req := claimForVerificationPolicy(t, f, task)
	req.Outcome = "paused"
	req.Summary = "Review posted. Waiting for follow-up."
	req.Evidence = []string{"Review receipt"}
	req.Checkpoint = domain.NewID("invocation")
	req.SafeToRetry = false
	for i := 0; i < 2; i++ {
		result, err := f.s.Report(t.Context(), f.worker.ID, task.ID, req)
		if err != nil || !result.Accepted || result.Run.State != "paused" || result.Task.Status != domain.Paused || !result.Task.UnsafeRetry || result.Task.ActiveRun != nil || result.Task.Failures != task.Failures || result.Run.Checkpoint != req.Checkpoint {
			t.Fatal(err, result)
		}
	}
	tasks, err := f.s.Ownership(t.Context(), f.worker.ID)
	if err != nil || len(tasks) > 0 {
		t.Fatal(err, tasks)
	}
	t.Log("Identical report replay preserved the pause, no failure charged, unsafe retry held, no active claim.")
}

func TestControllerStallCountsDistinctFailedStepsOnly(t *testing.T) {
	f := newFixture(t)
	h := observedHealth(f.now.Unix())
	h.Phase, h.Activity, h.Blocker, h.JournalID = "blocked", "execution", "controller-error", "invocation_private"
	started := f.now.Unix()
	step := func(newStep bool) domain.AgentDiagnostics {
		t.Helper()
		f.now = f.now.Add(time.Second)
		h.ObservedAt = f.now.Unix()
		h.Sequence++
		if newStep {
			h.StepStartedAt, h.StepFinishedAt, h.LastProgressAt, h.PhaseStartedAt = h.ObservedAt, h.ObservedAt, h.ObservedAt, h.ObservedAt
		}
		h.Problems = []domain.HealthProblem{{Component: "controller", Code: domain.Provider, FirstSeenAt: started, LastSeenAt: h.ObservedAt}}
		publishHealth(t, f.s, f.worker.ID, h)
		publishHealth(t, f.s, f.worker.ID, h)
		return diagnoseHealth(t, f.s, f.founder.ID, f.worker.ID)
	}
	for _, fresh := range []bool{true, false, false, true, false} {
		if d := step(fresh); d.Reason == "controller-stalled" {
			t.Fatal("counted a heartbeat as progress or another attempt", d)
		}
	}
	// A partial scan may be observed between two copies of a failed step.
	scan := h
	scan.Sequence++
	scan.Phase, scan.StepFinishedAt, scan.JournalID = "checking", 0, ""
	publishHealth(t, f.s, f.worker.ID, scan)
	h.Sequence++
	d := step(true)
	if d.Reason != "controller-stalled" || d.State != "blocked" || !strings.Contains(d.NextAction, "3 failed attempts") || d.Health.JournalID != "" || strings.Contains(d.NextAction, h.JournalID) {
		t.Fatal(d)
	}
	sweepHealth(t, f.s)
	d = diagnoseHealth(t, f.s, f.founder.ID, f.worker.ID)
	if d.Incident == nil || d.Incident.State != "active" || d.Incident.Kind != "controller-stalled" {
		t.Fatal(d)
	}
	notices := len(healthMessages(t, f.s, f.worker.ID, f.founder.ID))
	step(true)
	sweepHealth(t, f.s)
	again := diagnoseHealth(t, f.s, f.founder.ID, f.worker.ID)
	if again.Incident == nil || again.Incident.ID != d.Incident.ID || len(healthMessages(t, f.s, f.worker.ID, f.founder.ID)) != notices {
		t.Fatal("repeat alert", again)
	}
	h.LastActionAt = h.ObservedAt
	if d := step(true); d.Reason == "controller-stalled" {
		t.Fatal("meaningful progress failed to reset", d)
	}
	step(true)
	h.JournalID = "invocation_other"
	if d := step(true); d.Reason == "controller-stalled" {
		t.Fatal("different operation inherited a hold", d)
	}
	step(true)
	h.Blocker = "invocation-uncertain"
	if d := step(true); d.Reason != "invocation-uncertain" {
		t.Fatal("uncertain process masked", d)
	}
}

func TestControllerStallPolicyAndFreshness(t *testing.T) {
	f := newFixture(t)
	f.s.SetControllerLimits(&config.ControllerLimits{Transient: 2})
	h := observedHealth(f.now.Unix())
	h.Phase, h.Activity, h.Blocker, h.JournalID, h.PendingReports = "blocked", "execution", "report-pending", "invocation_held", 1
	for i := 0; i < 2; i++ {
		f.now = f.now.Add(time.Second)
		h.Sequence++
		h.ObservedAt, h.StepStartedAt, h.StepFinishedAt = f.now.Unix(), f.now.Unix(), f.now.Unix()
		publishHealth(t, f.s, f.worker.ID, h)
	}
	d := diagnoseHealth(t, f.s, f.founder.ID, f.worker.ID)
	if d.Reason != "controller-stalled" || !strings.Contains(d.NextAction, "exact receipt") {
		t.Fatal(d)
	}
	f.now = f.now.Add(time.Hour)
	if d = diagnoseHealth(t, f.s, f.founder.ID, f.worker.ID); !d.Stale || d.Reason == "controller-stalled" {
		t.Fatal("stale evidence", d)
	}
	h.Mode = "manual"
	if r := observeController(&controllerObservation{Attempts: 3}, f.worker, h, f.now.Unix()); r != nil {
		t.Fatal("manual observation counted")
	}
}

func TestControllerStallAfterCoalescedAttempts(t *testing.T) {
	f := newFixture(t)
	f.s.SetWorkSupervision(&config.WorkSupervision{InvestigateAfterSeconds: 60, NotifyAfterSeconds: 90, EscalateAfterSeconds: 120})
	h := observedHealth(f.now.Unix())
	h.Phase, h.Activity, h.Blocker, h.JournalID = "blocked", "execution", "controller-error", "invocation_parked"
	h.StepStartedAt, h.StepFinishedAt = h.ObservedAt, h.ObservedAt
	for i := 0; i < 3; i++ {
		h.ObservedAt = f.now.Unix()
		publishHealth(t, f.s, f.worker.ID, h)
		d := diagnoseHealth(t, f.s, f.founder.ID, f.worker.ID)
		if (d.Reason == "controller-stalled") != (i == 2) || (i == 2 && !strings.Contains(d.NextAction, "1 observed")) {
			t.Fatal(i, d)
		}
		f.now = f.now.Add(30 * time.Second)
	}
	// A monitoring gap cannot supply evidence that work was continuously held.
	f.now = f.now.Add(time.Hour)
	h.ObservedAt = f.now.Unix()
	publishHealth(t, f.s, f.worker.ID, h)
	if d := diagnoseHealth(t, f.s, f.founder.ID, f.worker.ID); d.Reason == "controller-stalled" {
		t.Fatal("observation gap counted as progress evidence", d)
	}
}
