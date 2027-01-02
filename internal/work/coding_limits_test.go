package work

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
)

func TestCodingLimitsFollowTheActualWorkspaceAndSurviveRecovery(t *testing.T) {
	cfg := config.DefaultWorker(t.TempDir())
	cfg.InvocationTimeoutSeconds = 3600
	cfg.InvocationStallSeconds = 180
	binding := local.Binding{TimeoutSeconds: 900}
	run := Launch{Phase: domain.ExecutionRun}
	run.CodingLimits = codingLimits(codingInvocationTimeouts(cfg, binding, run))
	if *run.CodingLimits != (CodingLimits{FirstWindowSeconds: 180, StallSeconds: 180, CeilingSeconds: 900}) {
		t.Fatal("effective legacy workspace limit", run.CodingLimits)
	}
	binding.TimeoutSeconds = 3600
	next := Launch{Phase: domain.RecoveryRun, Recovery: &TaskRecoveryContext{SourceLimits: run.CodingLimits}}
	next.CodingLimits = codingLimits(codingInvocationTimeouts(cfg, binding, next))
	data, err := json.Marshal(next)
	if err != nil {
		t.Fatal(err)
	}
	prompt, err := invocationPrompt(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"coding_limits":{"first_window_seconds":180,"stall_seconds":180,"ceiling_seconds":3600}`, `"source_limits":{"first_window_seconds":180,"stall_seconds":180,"ceiling_seconds":900}`, "next unperformed step", "work recovery-inspect", "inspect the authorized destination read-only", "exact item, version or state and prior effects", "keep the action paused"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("missing %q in recovery context", want)
		}
	}
	var old Launch
	if err := json.Unmarshal([]byte(`{"phase":"execution"}`), &old); err != nil || old.CodingLimits != nil {
		t.Fatal("old journals must not imply a known time limit", err)
	}
}

func TestCodingFailureDistinguishesStreamingAndSilence(t *testing.T) {
	limits := *codingLimits(300*time.Second, 120*time.Second, 3600*time.Second)
	active := codingFailureSummary(provider.StageTimeoutStreaming, limits)
	idle := codingFailureSummary(provider.StageStalled, limits)
	if !strings.Contains(active, "3600s") || !strings.Contains(active, "provider-timeout-streaming") || !strings.Contains(active, "workspace") || strings.Contains(active, "120s") {
		t.Fatal(active)
	}
	if !strings.Contains(idle, "120s") || !strings.Contains(idle, "provider-stalled") || strings.Contains(idle, "3600s") {
		t.Fatal(idle)
	}
}

func TestKnownRecoveryHoldsNeedNoRemoteLookup(t *testing.T) {
	e := &Engine{Now: func() time.Time { return time.Unix(1000, 0) }}
	task := domain.Task{Status: domain.Paused, UnsafeRetry: true, Waiting: &domain.Waiting{Kind: "retry"}, LastRunID: "run_fixture", Readiness: &domain.Approval{}, RetryPolicy: domain.RetryPolicy{MaxRetries: 3}}
	ctx := context.Background()
	if err := e.taskRecoveryEligibility(ctx, task); err != nil {
		t.Fatal(err)
	}
	// No client or workspace is available in this test. A remote lookup would fail.
	for _, tc := range []struct {
		failures, recoveries int
		next                 int64
		reason               string
	}{
		{4, 3, 0, "failure retry budget"}, {1, 3, 0, "automatic recovery budget"}, {0, 0, 1001, "backoff"},
	} {
		m := task
		m.Failures, m.RecoveryAttempts, m.NextAttemptAt = tc.failures, tc.recoveries, tc.next
		_, err := e.taskRecoveryContext(ctx, m)
		if err == nil || !strings.Contains(err.Error(), tc.reason) {
			t.Errorf("unexpected eligibility decision %v", err)
		}
	}
}
