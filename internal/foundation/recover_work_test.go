package foundation

import (
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func TestRecoverWorkSelectionAndGuards(t *testing.T) {
	for _, name := range []string{"older worker", "downgrade", "idle", "controller", "ambiguous", "report", "session", "live session", "paused", "stale", "long offline", "recent offline", "authentication", "backoff", "exact session", "work"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			f := newFixture(t)
			h := observedHealth(f.now.Unix())
			target := f.worker.ID
			report := domain.OperationRecoveryReport{ObservedAt: f.now.Unix(), Mode: "ai", AgentRevision: f.worker.Revision}
			want := ""
			item := domain.OperationRecovery{ID: domain.Hash("review"), Phase: "preflight", State: "blocked", Reason: "rejected", NextAction: "inspect", BlockedSinceAt: f.now.Unix(), Attempts: 3}
			switch name {
			case "idle":
				want = "diagnostics"
			case "controller":
				h.Phase, h.Blocker, h.BlockedSinceAt = "blocked", "controller-error", f.now.Unix()
				want = "idle-reset"
			case "report":
				h.PendingReports = 1
			case "session", "exact session":
				h.Phase, h.Blocker, h.BlockedSinceAt = "blocked", "session-fence", f.now.Unix()
				want = "diagnostics"
			case "live session":
				h.Phase, h.Blocker, h.BlockedSinceAt = "session", "session-active", f.now.Unix()
			case "authentication":
				h.Authentication = "login-required"
			case "ambiguous":
				other := item
				other.ID = domain.Hash("second")
				report.Items = []domain.OperationRecovery{item, other}
			case "backoff":
				item.State = "retry-wait"
				item.NextRetryAt = f.now.Unix() + 5
				item.Attempts = 1
				report.Items = []domain.OperationRecovery{item}
			case "work":
				h.Phase, h.Blocker, h.BlockedSinceAt = "blocked", "provider-reply-invalid", f.now.Unix()
				h.JournalID = "invocation_held"
				report.Items = []domain.OperationRecovery{item}
				want = "work-recovery"
			}
			publishHealth(t, f.s, target, h)
			if name != "older worker" {
				if _, err := f.s.ReportRecoverableWork(ctx, target, target, report); err != nil {
					t.Fatal(err)
				}
			}
			switch name {
			case "older worker", "downgrade":
				legacyReport := domain.OperationRecoveryReport{ObservedAt: report.ObservedAt, Items: report.Items}
				if _, err := f.s.ReportOperationRecovery(ctx, target, target, legacyReport); err != nil {
					t.Fatal(err)
				}
			case "stale":
				f.now = f.now.Add(2 * time.Minute)
				h.Sequence++
				h.ObservedAt = f.now.Unix()
				publishHealth(t, f.s, target, h)
			case "long offline":
				f.now = f.now.Add(time.Hour)
			case "recent offline":
				f.now = f.now.Add(2 * time.Minute)
				want = "native-restart"
			case "paused":
				me, err := f.s.Me(ctx, target)
				if err != nil {
					t.Fatal(err)
				}
				cmd := op()
				cmd.ExpectedRevision = me.Revision
				if _, err := f.s.SetMode(ctx, f.founder.ID, target, domain.ModeRequest{Command: cmd, Mode: "manual", Reason: "pause"}); err != nil {
					t.Fatal(err)
				}
			case "exact session":
				ses := seedOperationSession(t, f, target, "closed", f.now.Unix()+10)
				inspect, _ := requestDiagnosticOperation(t, f)
				inspect, _ = checkingAgentOperation(t, f, inspect)
				outcome := diagnosticOperationReport(f, inspect)
				outcome.Result.Observation.SessionFence = &domain.SessionFenceObservation{SessionID: ses.ID, SessionState: "closed", CleanupProven: true, RecoveryState: "recoverable", Fingerprint: domain.Hash(ses.ID)}
				if _, err := f.s.ReportAgentOperation(ctx, target, inspect.ID, outcome); err != nil {
					t.Fatal(err)
				}
				want = "session-recovery"
			}
			signed := 0
			request := domain.AgentResetRequest{Command: op(), Reason: "Recover one affected worker"}
			submit := func() (domain.AgentOperation, error) {
				return f.s.RequestWorkRecovery(ctx, f.founder.ID, target, request, func(p domain.AgentRestartPermit) (string, error) {
					signed++
					if p.TargetID != target {
						t.Fatal("wrong target")
					}
					return "fixture-signed-permit", nil
				})
			}
			result, err := submit()
			if want == "" {
				if err == nil || signed != 0 {
					t.Fatal("unsafe action", result, err)
				}
				return
			}
			if err != nil || result.Kind != want || result.State != "queued" {
				t.Fatal(result, err)
			}
			if want == "idle-reset" && result.ExpectedFence == "" {
				t.Fatal("unguarded reset")
			}
			replay, err := submit()
			if err != nil || replay.ID != result.ID || replay.Kind != want || signed > 1 || (signed == 1) != (want == "native-restart") {
				t.Fatal(replay, err, signed)
			}
		})
	}
}

func TestRecoverWorkRevokesPendingControlOnPauseOrDowngrade(t *testing.T) {
	for _, name := range []string{"pause", "legacy report"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			f := newFixture(t)
			id := f.worker.ID
			h := observedHealth(f.now.Unix())
			h.Phase, h.Blocker, h.BlockedSinceAt = "blocked", "controller-error", f.now.Unix()
			publishHealth(t, f.s, id, h)
			report := domain.OperationRecoveryReport{ObservedAt: f.now.Unix(), Mode: "ai", AgentRevision: f.worker.Revision}
			if _, err := f.s.ReportRecoverableWork(ctx, id, id, report); err != nil {
				t.Fatal(err)
			}
			queued, err := f.s.RequestWorkRecovery(ctx, f.founder.ID, id, domain.AgentResetRequest{Command: op(), Reason: "Recover idle controller"}, nil)
			if err != nil || queued.Kind != "idle-reset" {
				t.Fatal(queued, err)
			}
			switch name {
			case "pause":
				current, err := f.s.Me(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				cmd := op()
				cmd.ExpectedRevision = current.Revision
				if _, err := f.s.SetMode(ctx, f.founder.ID, id, domain.ModeRequest{Command: cmd, Mode: "manual", Reason: "Pause"}); err != nil {
					t.Fatal(err)
				}
			case "legacy report":
				if _, err := f.s.ReportOperationRecovery(ctx, id, id, domain.OperationRecoveryReport{ObservedAt: f.now.Unix()}); err != nil {
					t.Fatal(err)
				}
			}
			view, err := f.s.GetAgentOperation(ctx, id, queued.ID)
			if err != nil || view.State != "rejected" || view.Result == nil || view.Result.Code != "authority-changed" {
				t.Fatal(view, err)
			}
			cmd := op()
			cmd.ExpectedRevision = queued.Revision
			if _, err := f.s.ReportAgentOperation(ctx, id, queued.ID, domain.AgentOperationReport{Command: cmd, State: "checking"}); err == nil || domain.AsFault(err).Code != domain.Denied {
				t.Fatal("allowed revoked recovery", err)
			}
		})
	}
}

func TestRecoverWorkRevokesAcrossSameSecondPauseAndResume(t *testing.T) {
	setMode := func(t *testing.T, f *fixture, id, mode, reason string) domain.Agent {
		t.Helper()
		ctx := t.Context()
		current, err := f.s.Me(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		cmd := op()
		cmd.ExpectedRevision = current.Revision
		updated, err := f.s.SetMode(ctx, f.founder.ID, id, domain.ModeRequest{Command: cmd, Mode: mode, Reason: reason})
		if err != nil {
			t.Fatal(err)
		}
		return updated
	}
	assertRevoked := func(t *testing.T, f *fixture, id string, queued domain.AgentOperation, originalReq domain.AgentResetRequest) {
		t.Helper()
		ctx := t.Context()
		for _, actor := range []string{f.founder.ID, id} {
			view, err := f.s.GetAgentOperation(ctx, actor, queued.ID)
			if err != nil || view.State != "rejected" || view.Result == nil || view.Result.Code != "authority-changed" {
				t.Fatalf("expected revoked operation for actor %s, got %+v err=%v", actor, view, err)
			}
		}
		page, err := f.s.ListAgentOperations(ctx, id, "", 20)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			if item.ID == queued.ID {
				t.Fatalf("revoked operation %s still listed for delivery: %+v", queued.ID, item)
			}
		}
		cmd := op()
		cmd.ExpectedRevision = queued.Revision
		if _, err := f.s.ReportAgentOperation(ctx, id, queued.ID, domain.AgentOperationReport{Command: cmd, State: "checking"}); err == nil || domain.AsFault(err).Code != domain.Denied {
			t.Fatalf("allowed checking on revoked operation: %v", err)
		}
		replay, err := f.s.RequestWorkRecovery(ctx, f.founder.ID, id, originalReq, nil)
		if err != nil || replay.ID != queued.ID || replay.State != "rejected" || replay.Result == nil || replay.Result.Code != "authority-changed" {
			t.Fatalf("exact replay revived revoked operation: %+v err=%v", replay, err)
		}
	}

	for _, kind := range []string{"work-recovery", "idle-reset"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			f := newFixture(t)
			id := f.worker.ID
			fixed := f.now.Unix()
			initialRev := f.worker.Revision
			h := observedHealth(fixed)
			report := domain.OperationRecoveryReport{ObservedAt: fixed, Mode: "ai", AgentRevision: initialRev}
			if kind == "work-recovery" {
				h.Phase, h.Blocker, h.BlockedSinceAt = "blocked", "provider-reply-invalid", fixed
				h.JournalID = "invocation_held"
				report.Items = []domain.OperationRecovery{{
					ID: domain.Hash("review"), Phase: "preflight", State: "blocked",
					Reason: "rejected", NextAction: "inspect", BlockedSinceAt: fixed, Attempts: domain.MaxPlanningAttempts,
				}}
			} else {
				h.Phase, h.Blocker, h.BlockedSinceAt = "blocked", "controller-error", fixed
			}
			publishHealth(t, f.s, id, h)
			if _, err := f.s.ReportRecoverableWork(ctx, id, id, report); err != nil {
				t.Fatal(err)
			}
			req1 := domain.AgentResetRequest{Command: op(), Reason: "Recover affected worker"}
			op1, err := f.s.RequestWorkRecovery(ctx, f.founder.ID, id, req1, nil)
			if err != nil || op1.Kind != kind || op1.State != "queued" || op1.CreatedAt != fixed {
				t.Fatalf("initial queue failed: %+v err=%v", op1, err)
			}
			listed, err := f.s.ListAgentOperations(ctx, id, "", 20)
			if err != nil || len(listed.Items) != 1 || listed.Items[0].ID != op1.ID {
				t.Fatalf("initial queue not listed: %+v err=%v", listed, err)
			}

			// Pause and resume in the exact same Unix second as CreatedAt.
			paused := setMode(t, f, id, "manual", "Founder same-second pause")
			resumed := setMode(t, f, id, "ai", "Founder same-second resume")
			if paused.ModeChangedAt != fixed || resumed.ModeChangedAt != fixed || resumed.Mode != "ai" {
				t.Fatalf("expected same-second pause/resume at %d, got paused=%d resumed=%d mode=%s", fixed, paused.ModeChangedAt, resumed.ModeChangedAt, resumed.Mode)
			}
			assertRevoked(t, f, id, op1, req1)

			// The stored pre-pause snapshot (AgentRevision == initialRev) must not authorize a new control.
			if _, err := f.s.RequestWorkRecovery(ctx, f.founder.ID, id, domain.AgentResetRequest{Command: op(), Reason: "Pre-pause snapshot attempt"}, nil); err == nil || domain.AsFault(err).Code != domain.Prerequisite {
				t.Fatalf("stored pre-pause snapshot authorized control: %v", err)
			}
			// Re-presenting the pre-pause snapshot at the old authority revision must be rejected with Conflict.
			if _, err := f.s.ReportRecoverableWork(ctx, id, id, report); err == nil || domain.AsFault(err).Code != domain.Conflict {
				t.Fatalf("pre-pause snapshot report was not rejected: %v", err)
			}
			if _, err := f.s.RequestWorkRecovery(ctx, f.founder.ID, id, domain.AgentResetRequest{Command: op(), Reason: "Re-presented pre-pause snapshot attempt"}, nil); err == nil || domain.AsFault(err).Code != domain.Prerequisite {
				t.Fatalf("re-presented pre-pause snapshot authorized control: %v", err)
			}

			// Even after the clock advances by 1 second, neither the stored snapshot nor a delayed pre-pause report may authorize a new control.
			f.now = f.now.Add(time.Second)
			if _, err := f.s.ReportRecoverableWork(ctx, id, id, report); err == nil || domain.AsFault(err).Code != domain.Conflict {
				t.Fatalf("delayed pre-pause snapshot was not rejected on next second: %v", err)
			}
			if _, err := f.s.RequestWorkRecovery(ctx, f.founder.ID, id, domain.AgentResetRequest{Command: op(), Reason: "Stale pre-pause snapshot next second"}, nil); err == nil || domain.AsFault(err).Code != domain.Prerequisite {
				t.Fatalf("pre-pause snapshot authorized control on next second: %v", err)
			}

			// A fresh post-resume observation bound to resumed.Revision allows a new control while the original operation remains permanently rejected.
			report.ObservedAt = f.now.Unix()
			report.Mode = "ai"
			report.AgentRevision = resumed.Revision
			if _, err := f.s.ReportRecoverableWork(ctx, id, id, report); err != nil {
				t.Fatal(err)
			}
			assertRevoked(t, f, id, op1, req1)

			req2 := domain.AgentResetRequest{Command: op(), Reason: "Recover worker after fresh post-resume observation"}
			op2, err := f.s.RequestWorkRecovery(ctx, f.founder.ID, id, req2, nil)
			if err != nil || op2.ID == op1.ID || op2.Kind != kind || op2.State != "queued" {
				t.Fatalf("post-resume queue failed: %+v err=%v", op2, err)
			}
			listed, err = f.s.ListAgentOperations(ctx, id, "", 20)
			if err != nil || len(listed.Items) != 1 || listed.Items[0].ID != op2.ID {
				t.Fatalf("expected only op2 listed, got %+v err=%v", listed, err)
			}
			checkCmd := op()
			checkCmd.ExpectedRevision = op2.Revision
			checked, err := f.s.ReportAgentOperation(ctx, id, op2.ID, domain.AgentOperationReport{Command: checkCmd, State: "checking"})
			if err != nil || checked.State != "checking" {
				t.Fatalf("post-resume checking failed: %+v err=%v", checked, err)
			}
			doneState, doneCode := "recovered", "review-authorized"
			if kind == "idle-reset" {
				doneState, doneCode = "reset", "runtime-reset"
			}
			doneCmd := op()
			doneCmd.ExpectedRevision = checked.Revision
			done, err := f.s.ReportAgentOperation(ctx, id, op2.ID, domain.AgentOperationReport{
				Command: doneCmd, State: doneState,
				Result: &domain.AgentOperationResult{Code: doneCode, ModeAtCheck: "ai", CapturedAt: f.now.Unix(), Observation: &domain.AgentInspection{ObservedAt: f.now.Unix(), WorkSlot: "free"}},
			})
			if err != nil || done.State != doneState {
				t.Fatalf("post-resume completion failed: %+v err=%v", done, err)
			}

			// A later same-second pause/resume must preserve terminal replay history for op2.
			setMode(t, f, id, "manual", "Post-completion pause")
			setMode(t, f, id, "ai", "Post-completion resume")
			replay2, err := f.s.RequestWorkRecovery(ctx, f.founder.ID, id, req2, nil)
			if err != nil || replay2.ID != op2.ID || replay2.State != doneState {
				t.Fatalf("terminal replay altered after later pause/resume: %+v err=%v", replay2, err)
			}
		})
	}

	t.Run("mid-check-revocation", func(t *testing.T) {
		ctx := t.Context()
		f := newFixture(t)
		id := f.worker.ID
		fixed := f.now.Unix()
		h := observedHealth(fixed)
		h.Phase, h.Blocker, h.BlockedSinceAt = "blocked", "provider-reply-invalid", fixed
		h.JournalID = "invocation_held"
		publishHealth(t, f.s, id, h)
		report := domain.OperationRecoveryReport{
			ObservedAt: fixed, Mode: "ai", AgentRevision: f.worker.Revision,
			Items: []domain.OperationRecovery{{
				ID: domain.Hash("midcheck"), Phase: "preflight", State: "blocked",
				Reason: "rejected", NextAction: "inspect", BlockedSinceAt: fixed, Attempts: domain.MaxPlanningAttempts,
			}},
		}
		if _, err := f.s.ReportRecoverableWork(ctx, id, id, report); err != nil {
			t.Fatal(err)
		}
		op1, err := f.s.RequestWorkRecovery(ctx, f.founder.ID, id, domain.AgentResetRequest{Command: op(), Reason: "Recover before pause"}, nil)
		if err != nil || op1.Kind != "work-recovery" {
			t.Fatal(op1, err)
		}
		checkCmd := op()
		checkCmd.ExpectedRevision = op1.Revision
		checked, err := f.s.ReportAgentOperation(ctx, id, op1.ID, domain.AgentOperationReport{Command: checkCmd, State: "checking"})
		if err != nil || checked.State != "checking" {
			t.Fatal(checked, err)
		}
		setMode(t, f, id, "manual", "Mid-check same-second pause")
		resumed := setMode(t, f, id, "ai", "Mid-check same-second resume")
		view, err := f.s.GetAgentOperation(ctx, f.founder.ID, op1.ID)
		if err != nil || view.State != "rejected" || view.Result == nil || view.Result.Code != "authority-changed" {
			t.Fatalf("mid-check op not projected rejected: %+v err=%v", view, err)
		}
		page, err := f.s.ListAgentOperations(ctx, id, "", 20)
		if err != nil || len(page.Items) != 0 {
			t.Fatalf("revoked checking op still listed: %+v err=%v", page, err)
		}
		doneCmd := op()
		doneCmd.ExpectedRevision = checked.Revision
		if _, err := f.s.ReportAgentOperation(ctx, id, op1.ID, domain.AgentOperationReport{
			Command: doneCmd, State: "recovered",
			Result: &domain.AgentOperationResult{Code: "review-authorized", ModeAtCheck: "ai", CapturedAt: fixed, Observation: &domain.AgentInspection{ObservedAt: fixed, WorkSlot: "free"}},
		}); err == nil || domain.AsFault(err).Code != domain.Denied {
			t.Fatalf("allowed completion of mid-check revoked op: %v", err)
		}
		// Even with a fresh post-resume snapshot, an in-flight checking op blocks overlapping controls until expiry.
		f.now = f.now.Add(time.Second)
		report.ObservedAt = f.now.Unix()
		report.AgentRevision = resumed.Revision
		if _, err := f.s.ReportRecoverableWork(ctx, id, id, report); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.RequestWorkRecovery(ctx, f.founder.ID, id, domain.AgentResetRequest{Command: op(), Reason: "Overlapping recovery while checking"}, nil); err == nil || domain.AsFault(err).Code != domain.Conflict {
			t.Fatalf("allowed overlapping recovery during unexpired checking op: %v", err)
		}
	})

	t.Run("pre-resume-manual-snapshot", func(t *testing.T) {
		ctx := t.Context()
		f := newFixture(t)
		id := f.worker.ID
		fixed := f.now.Unix()
		h := observedHealth(fixed)
		h.Phase, h.Blocker, h.BlockedSinceAt = "blocked", "provider-reply-invalid", fixed
		h.JournalID = "invocation_held"
		publishHealth(t, f.s, id, h)
		paused := setMode(t, f, id, "manual", "Pause before snapshot")
		report := domain.OperationRecoveryReport{
			ObservedAt: fixed, Mode: "manual", AgentRevision: paused.Revision,
			Items: []domain.OperationRecovery{{
				ID: domain.Hash("manual-snap"), Phase: "preflight", State: "blocked",
				Reason: "rejected", NextAction: "inspect", BlockedSinceAt: fixed, Attempts: domain.MaxPlanningAttempts,
			}},
		}
		if _, err := f.s.ReportRecoverableWork(ctx, id, id, report); err != nil {
			t.Fatal(err)
		}
		resumed := setMode(t, f, id, "ai", "Resume in same second")
		if _, err := f.s.RequestWorkRecovery(ctx, f.founder.ID, id, domain.AgentResetRequest{Command: op(), Reason: "Should reject manual-mode snapshot"}, nil); err == nil || domain.AsFault(err).Code != domain.Prerequisite {
			t.Fatalf("accepted snapshot captured while paused: %v", err)
		}
		f.now = f.now.Add(time.Second)
		if _, err := f.s.ReportRecoverableWork(ctx, id, id, report); err == nil || domain.AsFault(err).Code != domain.Conflict {
			t.Fatalf("delayed manual snapshot was not rejected after resume: %v", err)
		}
		report.ObservedAt = f.now.Unix()
		report.Mode = "ai"
		report.AgentRevision = resumed.Revision
		if _, err := f.s.ReportRecoverableWork(ctx, id, id, report); err != nil {
			t.Fatal(err)
		}
		queued, err := f.s.RequestWorkRecovery(ctx, f.founder.ID, id, domain.AgentResetRequest{Command: op(), Reason: "Fresh AI-mode snapshot"}, nil)
		if err != nil || queued.Kind != "work-recovery" || queued.State != "queued" {
			t.Fatalf("fresh post-resume AI snapshot rejected: %+v err=%v", queued, err)
		}
	})

	t.Run("older-peer-recheck-and-same-second-pause-resume", func(t *testing.T) {
		ctx := t.Context()
		f := newFixture(t)
		id := f.worker.ID
		fixed := f.now.Unix()
		h := observedHealth(fixed)
		publishHealth(t, f.s, id, h)
		item := domain.OperationRecovery{
			ID: domain.Hash("legacy-wait"), Phase: "request", State: "waiting",
			BlockedSinceAt: fixed, Attempts: 1, Reason: "Needs readiness", NextAction: "Inspect task", CanRecheck: true,
		}
		report := domain.OperationRecoveryReport{ObservedAt: fixed, Items: []domain.OperationRecovery{item}}
		if _, err := f.s.ReportOperationRecovery(ctx, id, id, report); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.RequestWorkRecovery(ctx, f.founder.ID, id, domain.AgentResetRequest{Command: op(), Reason: "Legacy peer must not authorize work-recovery"}, nil); err == nil || domain.AsFault(err).Code != domain.Prerequisite {
			t.Fatalf("legacy reporter authorized work-recovery: %v", err)
		}
		if _, err := f.s.RequestOperationRecheck(ctx, f.founder.ID, id, domain.OperationRecheck{Command: op(), RecoveryID: item.ID, Reason: "Queue legacy recheck"}); err != nil {
			t.Fatal(err)
		}
		setMode(t, f, id, "manual", "Same-second pause for legacy peer")
		setMode(t, f, id, "ai", "Same-second resume for legacy peer")
		if receipt, err := f.s.ReportOperationRecovery(ctx, id, id, report); err != nil || receipt.State != "observed" {
			t.Fatalf("legacy pending recheck survived same-second pause/resume: %+v err=%v", receipt, err)
		}
	})

	t.Run("in-flight-pre-pause-snapshot-same-second", func(t *testing.T) {
		ctx := t.Context()
		f := newFixture(t)
		id := f.worker.ID
		initialRev := f.worker.Revision
		prior := f.now.Unix()
		h := observedHealth(prior)
		h.Phase, h.Blocker, h.BlockedSinceAt = "blocked", "provider-reply-invalid", prior
		h.JournalID = "invocation_held"
		publishHealth(t, f.s, id, h)
		item := domain.OperationRecovery{
			ID: domain.Hash("inflight-snap"), Phase: "preflight", State: "blocked",
			Reason: "rejected", NextAction: "inspect", BlockedSinceAt: prior, Attempts: domain.MaxPlanningAttempts,
		}
		if _, err := f.s.ReportRecoverableWork(ctx, id, id, domain.OperationRecoveryReport{ObservedAt: prior, Mode: "ai", AgentRevision: initialRev, Items: []domain.OperationRecovery{item}}); err != nil {
			t.Fatal(err)
		}
		f.now = f.now.Add(time.Second)
		fixed := f.now.Unix()
		req1 := domain.AgentResetRequest{Command: op(), Reason: "Queue before same-second pause/resume"}
		op1, err := f.s.RequestWorkRecovery(ctx, f.founder.ID, id, req1, nil)
		if err != nil || op1.Kind != "work-recovery" {
			t.Fatalf("initial queue failed: %+v err=%v", op1, err)
		}
		setMode(t, f, id, "manual", "Same-second pause")
		resumed := setMode(t, f, id, "ai", "Same-second resume")
		assertRevoked(t, f, id, op1, req1)

		// An in-flight pre-pause report with a newer ObservedAt arriving during the pause/resume second must be rejected.
		if _, err := f.s.ReportRecoverableWork(ctx, id, id, domain.OperationRecoveryReport{ObservedAt: fixed, Mode: "ai", AgentRevision: initialRev, Items: []domain.OperationRecovery{item}}); err == nil || domain.AsFault(err).Code != domain.Conflict {
			t.Fatalf("in-flight pre-pause snapshot was not rejected: %v", err)
		}
		if _, err := f.s.RequestWorkRecovery(ctx, f.founder.ID, id, domain.AgentResetRequest{Command: op(), Reason: "Same-second in-flight snapshot"}, nil); err == nil || domain.AsFault(err).Code != domain.Prerequisite {
			t.Fatalf("in-flight same-second snapshot authorized recovery: %v", err)
		}

		// Strictly after the mode-change second, a fresh post-resume observation authorizes a new control while op1 stays rejected.
		f.now = f.now.Add(time.Second)
		if _, err := f.s.ReportRecoverableWork(ctx, id, id, domain.OperationRecoveryReport{ObservedAt: f.now.Unix(), Mode: "ai", AgentRevision: resumed.Revision, Items: []domain.OperationRecovery{item}}); err != nil {
			t.Fatal(err)
		}
		assertRevoked(t, f, id, op1, req1)
		op2, err := f.s.RequestWorkRecovery(ctx, f.founder.ID, id, domain.AgentResetRequest{Command: op(), Reason: "Post-resume snapshot"}, nil)
		if err != nil || op2.ID == op1.ID || op2.Kind != "work-recovery" || op2.State != "queued" {
			t.Fatalf("post-resume recovery failed: %+v err=%v", op2, err)
		}
	})

	t.Run("delayed-pre-pause-first-delivery-at-next-second", func(t *testing.T) {
		ctx := t.Context()
		f := newFixture(t)
		id := f.worker.ID
		initialRev := f.worker.Revision
		prior := f.now.Unix()
		h := observedHealth(prior)
		h.Phase, h.Blocker, h.BlockedSinceAt = "blocked", "provider-reply-invalid", prior
		h.JournalID = "invocation_held"
		publishHealth(t, f.s, id, h)
		item := domain.OperationRecovery{
			ID: domain.Hash("delayed-first-delivery"), Phase: "preflight", State: "blocked",
			Reason: "rejected", NextAction: "inspect", BlockedSinceAt: prior, Attempts: domain.MaxPlanningAttempts,
		}
		// Retain a valid snapshot at T-1.
		if _, err := f.s.ReportRecoverableWork(ctx, id, id, domain.OperationRecoveryReport{
			ObservedAt: prior, Mode: "ai", AgentRevision: initialRev, Items: []domain.OperationRecovery{item},
		}); err != nil {
			t.Fatal(err)
		}

		// Advance to T; capture a new pre-pause report at ObservedAt=T without delivering it yet.
		f.now = f.now.Add(time.Second)
		fixed := f.now.Unix()
		delayedPrePause := domain.OperationRecoveryReport{
			ObservedAt: fixed, Mode: "ai", AgentRevision: initialRev, Items: []domain.OperationRecovery{item},
		}
		req1 := domain.AgentResetRequest{Command: op(), Reason: "Queue before same-second pause/resume"}
		op1, err := f.s.RequestWorkRecovery(ctx, f.founder.ID, id, req1, nil)
		if err != nil || op1.Kind != "work-recovery" || op1.State != "queued" {
			t.Fatalf("initial queue failed: %+v err=%v", op1, err)
		}

		// Pause and resume in the same Unix second T.
		paused := setMode(t, f, id, "manual", "Same-second pause")
		resumed := setMode(t, f, id, "ai", "Same-second resume")
		if paused.ModeChangedAt != fixed || resumed.ModeChangedAt != fixed {
			t.Fatalf("expected same-second pause/resume at %d, got paused=%d resumed=%d", fixed, paused.ModeChangedAt, resumed.ModeChangedAt)
		}
		assertRevoked(t, f, id, op1, req1)

		// Advance server clock to T+1 BEFORE first delivery of the ObservedAt=T pre-pause report.
		f.now = f.now.Add(time.Second)
		if _, err := f.s.ReportRecoverableWork(ctx, id, id, delayedPrePause); err == nil || domain.AsFault(err).Code != domain.Conflict {
			t.Fatalf("delayed pre-pause first delivery was not rejected: %v", err)
		}
		// Forward worker clock skew on a pre-pause report, delayed manual-mode report, and future revision must also fail.
		for _, bad := range []domain.OperationRecoveryReport{
			{ObservedAt: fixed + 3600, Mode: "ai", AgentRevision: initialRev, Items: []domain.OperationRecovery{item}},
			{ObservedAt: fixed, Mode: "manual", AgentRevision: paused.Revision, Items: []domain.OperationRecovery{item}},
			{ObservedAt: f.now.Unix(), Mode: "ai", AgentRevision: resumed.Revision + 1, Items: []domain.OperationRecovery{item}},
		} {
			if _, err := f.s.ReportRecoverableWork(ctx, id, id, bad); err == nil || domain.AsFault(err).Code != domain.Conflict {
				t.Fatalf("stale or mismatched report %+v was not rejected: %v", bad, err)
			}
		}
		// Recovery must remain unavailable because the delayed pre-pause report was never relabeled.
		if _, err := f.s.RequestWorkRecovery(ctx, f.founder.ID, id, domain.AgentResetRequest{Command: op(), Reason: "Delayed pre-pause must not authorize"}, nil); err == nil || domain.AsFault(err).Code != domain.Prerequisite {
			t.Fatalf("delayed pre-pause arrival authorized new control: %v", err)
		}

		// Only a genuine post-resume observation under resumed.Revision authorizes a new control, while op1 remains permanently rejected.
		if _, err := f.s.ReportRecoverableWork(ctx, id, id, domain.OperationRecoveryReport{
			ObservedAt: f.now.Unix(), Mode: "ai", AgentRevision: resumed.Revision, Items: []domain.OperationRecovery{item},
		}); err != nil {
			t.Fatal(err)
		}
		assertRevoked(t, f, id, op1, req1)
		req2 := domain.AgentResetRequest{Command: op(), Reason: "Post-resume recovery after delayed arrival"}
		op2, err := f.s.RequestWorkRecovery(ctx, f.founder.ID, id, req2, nil)
		if err != nil || op2.ID == op1.ID || op2.Kind != "work-recovery" || op2.State != "queued" {
			t.Fatalf("post-resume recovery failed: %+v err=%v", op2, err)
		}
		replay2, err := f.s.RequestWorkRecovery(ctx, f.founder.ID, id, req2, nil)
		if err != nil || replay2.ID != op2.ID || replay2.State != "queued" {
			t.Fatalf("exact replay of post-resume recovery changed: %+v err=%v", replay2, err)
		}
	})

	t.Run("same-second-post-resume-and-downgrade-duplicate", func(t *testing.T) {
		ctx := t.Context()
		f := newFixture(t)
		id := f.worker.ID
		fixed := f.now.Unix()
		h := observedHealth(fixed)
		h.Phase, h.Blocker, h.BlockedSinceAt = "blocked", "provider-reply-invalid", fixed
		h.JournalID = "invocation_held"
		publishHealth(t, f.s, id, h)
		item := domain.OperationRecovery{
			ID: domain.Hash("same-second-post-resume"), Phase: "preflight", State: "blocked",
			Reason: "rejected", NextAction: "inspect", BlockedSinceAt: fixed, Attempts: domain.MaxPlanningAttempts,
		}
		if _, err := f.s.ReportRecoverableWork(ctx, id, id, domain.OperationRecoveryReport{
			ObservedAt: fixed, Mode: "ai", AgentRevision: f.worker.Revision, Items: []domain.OperationRecovery{item},
		}); err != nil {
			t.Fatal(err)
		}
		setMode(t, f, id, "manual", "Same-second pause")
		resumed := setMode(t, f, id, "ai", "Same-second resume")

		// A genuine post-resume observation captured in the same second under resumed.Revision is fresh and authorizes recovery.
		if _, err := f.s.ReportRecoverableWork(ctx, id, id, domain.OperationRecoveryReport{
			ObservedAt: fixed, Mode: "ai", AgentRevision: resumed.Revision, Items: []domain.OperationRecovery{item},
		}); err != nil {
			t.Fatal(err)
		}
		// Legacy downgrade clears work-recovery capability without resetting monotonic ObservedAgentRevision.
		if _, err := f.s.ReportOperationRecovery(ctx, id, id, domain.OperationRecoveryReport{
			ObservedAt: fixed, Items: []domain.OperationRecovery{item},
		}); err != nil {
			t.Fatal(err)
		}
		f.now = f.now.Add(2 * time.Minute)
		// Re-sending the exact same (ObservedAt, AgentRevision) after downgrade must NOT re-enable WorkRecovery or freshen ReceivedAt.
		if _, err := f.s.ReportRecoverableWork(ctx, id, id, domain.OperationRecoveryReport{
			ObservedAt: fixed, Mode: "ai", AgentRevision: resumed.Revision, Items: []domain.OperationRecovery{item},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.RequestWorkRecovery(ctx, f.founder.ID, id, domain.AgentResetRequest{Command: op(), Reason: "Downgraded duplicate must not re-enable recovery"}, nil); err == nil || domain.AsFault(err).Code != domain.Prerequisite {
			t.Fatalf("downgraded duplicate re-enabled work recovery: %v", err)
		}
	})
}
