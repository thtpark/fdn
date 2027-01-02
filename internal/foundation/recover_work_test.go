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
			report := domain.OperationRecoveryReport{ObservedAt: f.now.Unix()}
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
				if _, err := f.s.ReportOperationRecovery(ctx, target, target, report); err != nil {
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
			report := domain.OperationRecoveryReport{ObservedAt: f.now.Unix()}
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
				if _, err := f.s.ReportOperationRecovery(ctx, id, id, report); err != nil {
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
