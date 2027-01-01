package work

import (
	"context"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/remote"
)

func TestActivityWakeSuppressesNormalAndUnchangedWorkPolling(t *testing.T) {
	e, _ := healthEngine(t)
	ctx := context.Background()
	if err := e.beginHealth(ctx, e.Config); err != nil {
		t.Fatal(err)
	}
	if err := e.finishHealth(ctx, Status{State: "idle", Mode: "ai"}, nil); err != nil {
		t.Fatal(err)
	}
	launch := Launch{Phase: "scope", Task: &domain.Task{ID: "task_private"}}
	if err := e.phaseHealth(ctx, "invoking", &launch, "invocation_scope", 300, true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-e.statusWake:
		t.Fatal("normal phase caused extra immediate heartbeat")
	default:
	}
	if err := e.waitingActivity(ctx, "clarification"); err != nil {
		t.Fatal(err)
	}
	if err := e.finishHealth(ctx, Status{State: "blocked", Mode: "ai"}, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-e.statusWake:
	default:
		t.Fatal("new blocker was not scheduled promptly")
	}
	for range 3 {
		if err := e.beginHealth(ctx, e.Config); err != nil {
			t.Fatal(err)
		}
		if err := e.phaseHealth(ctx, "preparing", &launch, "", 120, false); err != nil {
			t.Fatal(err)
		}
		if err := e.waitingActivity(ctx, "clarification"); err != nil {
			t.Fatal(err)
		}
		if err := e.finishHealth(ctx, Status{State: "blocked", Mode: "ai"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-e.statusWake:
		t.Fatal("unchanged blocked polls spammed critical publication")
	default:
	}
	status, err := e.Status(ctx)
	if err != nil || status.ActivityText != "Waiting for clarification" || status.Health.Activity != "clarification" {
		t.Fatal("local status is not human-readable", status, err)
	}
	if err := e.phaseHealth(ctx, "invoking", &launch, "invocation_resumed", 300, true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-e.statusWake:
	default:
		t.Fatal("observed recovery did not request prompt publication")
	}
}

func TestUnobservedLocalActivityDoesNotPretendHealthy(t *testing.T) {
	e, _ := healthEngine(t)
	status, err := e.Status(context.Background())
	if err != nil || status.ActivityText != "No activity observed yet" {
		t.Fatal("missing activity became success", status, err)
	}
}

func TestProjectedFenceRecoveryIsObservedWithoutAStoredPhaseChange(t *testing.T) {
	e, _ := healthEngine(t)
	ctx := context.Background()
	if err := e.beginHealth(ctx, e.Config); err != nil {
		t.Fatal(err)
	}
	if err := e.finishHealth(ctx, Status{State: "idle", Mode: "ai"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.State.Put(ctx, "session-fence", remote.Fence{}); err != nil {
		t.Fatal(err)
	}
	before, err := e.localSafetyFingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	health, err := e.health(ctx)
	if err != nil {
		t.Fatal(err)
	}
	e.observeProjectedActivity(health)
	if err := e.State.Put(ctx, "session-fence", remote.Fence{Active: true, ID: "session_transient"}); err != nil {
		t.Fatal(err)
	}
	blocked, err := e.health(ctx)
	if err != nil || blocked.Blocker != "session-fence" || !e.observeProjectedActivity(blocked) {
		t.Fatal("transient projected fence was not observed", blocked, err)
	}
	if err := e.State.Put(ctx, "session-fence", remote.Fence{}); err != nil {
		t.Fatal(err)
	}
	after, err := e.localSafetyFingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatal("fixture did not restore the same local safety fingerprint")
	}
	recovered, err := e.health(ctx)
	if err != nil || recovered.Blocker != "" || !e.observeProjectedActivity(recovered) {
		t.Fatal("projected recovery disappeared between local observations", recovered, err)
	}
	if e.observeProjectedActivity(recovered) {
		t.Fatal("unchanged idle projection created status churn")
	}
}

func TestStaleLocalFenceBlockerDetectsClearedPersistedFence(t *testing.T) {
	e, _ := healthEngine(t)
	ctx := context.Background()
	if err := e.beginHealth(ctx, e.Config); err != nil {
		t.Fatal(err)
	}
	if err := e.State.Put(ctx, "session-fence", remote.Fence{Active: true, ID: "session_brief"}); err != nil {
		t.Fatal(err)
	}
	if err := e.blockHealth(ctx, "session-fence"); err != nil {
		t.Fatal(err)
	}
	if err := e.finishHealth(ctx, Status{State: "blocked", Mode: "ai"}, domain.Fail(domain.Prerequisite, "fence")); err != nil {
		t.Fatal(err)
	}
	if e.staleLocalFenceBlocker(ctx) {
		t.Fatal("active session fence must not be reported as stale")
	}
	if err := e.State.Put(ctx, "session-fence", remote.Fence{}); err != nil {
		t.Fatal(err)
	}
	if !e.staleLocalFenceBlocker(ctx) {
		t.Fatal("cleared session fence with persisted blocked health must trigger recovery wake")
	}
	if err := e.beginHealth(ctx, e.Config); err != nil {
		t.Fatal(err)
	}
	if err := e.finishHealth(ctx, Status{State: "idle", Mode: "ai"}, nil); err != nil {
		t.Fatal(err)
	}
	if e.staleLocalFenceBlocker(ctx) {
		t.Fatal("idle worker health must not report a stale fence blocker")
	}
}

func TestProjectedActivityStaysDirtyAcrossCheckingUntilDelivered(t *testing.T) {
	e, _ := healthEngine(t)
	ctx := context.Background()
	if err := e.beginHealth(ctx, e.Config); err != nil {
		t.Fatal(err)
	}
	if err := e.finishHealth(ctx, Status{State: "idle", Mode: "ai"}, nil); err != nil {
		t.Fatal(err)
	}
	drain := func(ch <-chan struct{}) {
		for {
			select {
			case <-ch:
			default:
				return
			}
		}
	}
	drain(e.statusWake)
	drain(e.healthWake)

	// Simulate the server accepting a dynamic session-fence heartbeat.
	if err := e.State.Put(ctx, "session-fence", remote.Fence{Active: true, ID: "session_checking_race"}); err != nil {
		t.Fatal(err)
	}
	blocked, err := e.health(ctx)
	if err != nil || blocked.Blocker != "session-fence" {
		t.Fatal("expected overlaid session fence", blocked, err)
	}
	if !e.observeProjectedActivity(blocked) {
		t.Fatal("expected initial blocked projection to record delivery")
	}

	// Clear the fence and verify read-only observation detects an urgent recovery
	// transition without prematurely marking idle as delivered.
	if err := e.State.Put(ctx, "session-fence", remote.Fence{}); err != nil {
		t.Fatal(err)
	}
	idle, err := e.health(ctx)
	if err != nil || idle.Blocker != "" {
		t.Fatal("expected cleared session fence", idle, err)
	}
	changed, urgent := e.projectedActivityTransition(idle)
	if !changed || !urgent {
		t.Fatalf("expected urgent recovery transition, got changed=%v urgent=%v", changed, urgent)
	}

	// Simulate a heartbeat firing while Step() is mid-scan in phase "checking":
	// empty summaries must not advance the delivered projection marker.
	if err := e.beginHealth(ctx, e.Config); err != nil {
		t.Fatal(err)
	}
	checking, err := e.health(ctx)
	if err != nil || checking.Phase != "checking" {
		t.Fatal("expected checking health", checking, err)
	}
	if e.observeProjectedActivity(checking) {
		t.Fatal("checking poll should not change delivered activity projection")
	}

	// When Step() finishes idle, persisted LastStatus was already idle from before
	// the dynamic fence overlay, so changeHealth must still wake statusWake because
	// the delivered projection is still blocked.
	if err := e.finishHealth(ctx, Status{State: "idle", Mode: "ai"}, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-e.statusWake:
	default:
		t.Fatal("finishHealth did not schedule immediate recovery wake against blocked delivered projection")
	}

	// Until heartbeat delivery confirms idle, observeLocal still sees a pending transition.
	recovered, err := e.health(ctx)
	if err != nil {
		t.Fatal(err)
	}
	changed, urgent = e.projectedActivityTransition(recovered)
	if !changed || !urgent {
		t.Fatalf("expected recovery transition to remain pending until delivery, got changed=%v urgent=%v", changed, urgent)
	}

	// Once heartbeat succeeds, observeProjectedActivity records idle and stops churn.
	if !e.observeProjectedActivity(recovered) {
		t.Fatal("expected accepted idle heartbeat to advance delivered projection")
	}
	changed, urgent = e.projectedActivityTransition(recovered)
	if changed || urgent {
		t.Fatalf("expected zero churn after idle delivery, got changed=%v urgent=%v", changed, urgent)
	}
}
