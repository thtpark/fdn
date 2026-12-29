package foundation

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

// Reproduce the receipt, intent and journal a 0.3.94/0.3.95 server committed
// before or after pausing workers. Replays must retain that original scope.
func persistLegacyServer(t *testing.T, f *securityFixture, req domain.UpgradeRolloutRequest, waiting bool) {
	t.Helper()
	ctx := t.Context()
	_, err := mutate(ctx, f.s, f.founder.AgentID, "upgrade.rollout", req.Command, req, func(tx *sql.Tx, founder domain.Agent) (domain.UpgradeRollout, error) {
		var zero domain.UpgradeRollout
		var packages []domain.UpgradeRelease
		if req.OperationID == req.ID+".automatic" {
			var err error
			packages, err = splitAutomatic(&req)
			if err != nil {
				return zero, err
			}
		}
		m, err := f.s.stageMaintenance(ctx, tx, founder, domain.UpgradeMaintenanceRequest{ID: req.ID, Proposals: req.Proposals}, waiting)
		if err != nil {
			return zero, err
		}
		r := rolloutIntent{Request: req, AutomaticPackages: packages, CreatedAt: f.now.Unix(),
			BindingID: founder.ID, BindingGeneration: f.founder.Generation, Revisions: map[string]int64{founder.ID: founder.Revision}}
		for _, p := range m.PausedModes {
			r.Revisions[p.AgentID] = p.Revision
		}
		if waiting {
			r.DrainUntil = min(req.Proposals[0].Challenge.ExpiresAt, r.expires()) - 30
			if _, err = tx.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES(?,?)", drainKey, m.ID); err != nil {
				return zero, err
			}
		}
		raw, err := json.Marshal(r)
		if err != nil {
			return zero, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES(?,?),(?,?) ON CONFLICT(key) DO NOTHING",
			rolloutPrefix+m.ID, string(raw), "mode-revision:"+founder.ID, founder.Revision); err != nil {
			return zero, err
		}
		if !waiting {
			if err := f.s.dispatchRollout(ctx, tx, founder, m, 0, rolloutSign); err != nil {
				return zero, err
			}
		}
		return rolloutView(ctx, tx, founder.ID, m.ID, f.now.Unix())
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLegacyAutomaticServerDrain(t *testing.T) {
	for _, scenario := range []string{"finish", "expire", "changed", "signer", "restart"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			f := newSecurityFixture(t)
			a, _, _ := f.register(t, "Active", 4101)
			b, _, _ := f.register(t, "Idle", 4102)
			req := automaticRequest(t, f)
			if _, err := f.s.db.Exec(`INSERT INTO sessions(id,data,requester_id,target_id,state,expires_at) VALUES('test-drain','{}',?,?,'active',?)`, f.founder.AgentID, a.AgentID, f.now.Unix()+1000); err != nil {
				t.Fatal(err)
			}
			persistLegacyServer(t, f, req, true)
			calls := 0
			sign := func(p domain.UpgradePermit) (string, error) {
				calls++
				if scenario == "signer" {
					return "", domain.Fail(domain.Denied, "authority revoked")
				}
				return rolloutSign(p)
			}
			for range 2 {
				v, err := f.s.StartUpgradeRollout(ctx, f.founder.AgentID, req, sign)
				if err != nil || v.State != "running" || len(v.Steps) != 1 || v.Steps[0].State != "waiting" || v.Steps[0].ChallengeID != "" || v.Steps[0].PermitSHA256 != "" || v.Steps[0].MessageID != "" || calls != 0 {
					t.Fatal("expected a held approval without any installation", v.State, err, calls)
				}
			}
			if err := f.s.AdvanceServerDrain(ctx, sign); err != nil || calls != 0 {
				t.Fatal("signed while busy", err)
			}
			requireCloseoutMode(t, f, a.AgentID, "ai")
			requireCloseoutMode(t, f, b.AgentID, "ai")
			if _, err := f.s.Claim(ctx, b.AgentID, "not-yet-admitted", domain.ClaimRequest{Command: op()}); domain.AsFault(err).Code != domain.Prerequisite {
				t.Fatal("new work admitted during drain", err)
			}
			if _, err := f.s.StartUpgradeRollout(ctx, f.founder.AgentID, automaticRequest(t, f), sign); domain.AsFault(err).Code != domain.Conflict {
				t.Fatal("competing approval admitted", err)
			}
			if scenario == "expire" {
				f.now = f.now.Add(901 * time.Second)
				if held, err := drainingServer(ctx, f.s.db, f.now.Unix()); err != nil || held {
					t.Fatal("expired hold persisted without monitor")
				}
			} else if scenario != "changed" {
				if _, err := f.s.db.Exec("UPDATE sessions SET state='closed' WHERE id='test-drain'"); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "changed" {
				maintenanceMode(t, f, f.founder.AgentID, "manual", "Change authority while waiting")
			}
			if scenario == "restart" {
				if err := f.s.Close(); err != nil {
					t.Fatal(err)
				}
				reopened, err := OpenWithFiles(ctx, f.path, FileStoreOptions{Permissions: &recordingFilePermissions{readers: make(map[string][]uint32)}})
				if err != nil {
					t.Fatal(err)
				}
				f.s = reopened
				f.s.now = func() time.Time { return f.now }
			}
			for range 2 {
				if err := f.s.AdvanceServerDrain(ctx, sign); err != nil {
					t.Fatal(err)
				}
			}
			if held, err := drainingServer(ctx, f.s.db, f.now.Unix()); err != nil || held {
				t.Fatal("drain still live", err)
			}
			view := rolloutStatus(t, f, req.ID)
			switch scenario {
			case "finish", "restart":
				if calls != 1 || view.State != "running" || view.Steps[0].State != "queued" || view.Steps[0].Proposal != req.Proposals[0] {
					t.Fatal(calls, view.State, view.Reason)
				}
				requireCloseoutMode(t, f, a.AgentID, "manual")
				msg := followInstall(t, f, view, 0)
				maintenanceReport(t, f, msg, verifiedMaintenanceReport(msg))
				version, commit := domain.Version, domain.Commit
				t.Cleanup(func() { domain.Version, domain.Commit = version, commit })
				domain.Version, domain.Commit = req.Proposals[0].Release.Version, req.Proposals[0].Release.Commit
				if _, err := f.s.ReportSystemUpgradePreflight(ctx, closeoutReply(t, f, msg)); err != nil {
					t.Fatal(err)
				}
				requireCloseoutMode(t, f, a.AgentID, "ai")
				if offer, err := f.s.CurrentWorkerUpgrade(ctx, b.AgentID, "linux-amd64"); err != nil || offer != req.Proposals[0].Release {
					t.Fatal(offer, err)
				}
			default:
				if view.State != "blocked" || view.Steps[0].State != "blocked" || view.Steps[0].MessageID != "" || calls > 1 || scenario != "signer" && calls != 0 {
					t.Fatal("unverified cutover", view.State, view.Reason, calls)
				}
				requireCloseoutMode(t, f, a.AgentID, "ai")
				requireCloseoutMode(t, f, b.AgentID, "ai")
			}
		})
	}
}

func TestLegacyServerApprovalRetainsFleetScope(t *testing.T) {
	for _, route := range []string{"rollout", "automatic"} {
		t.Run(route, func(t *testing.T) {
			ctx := t.Context()
			f := newSecurityFixture(t)
			worker, _, _ := f.register(t, "Previously paused", 4101)
			req := closeoutRequest(t, f, true)
			if route == "automatic" {
				req = automaticRequest(t, f)
			}
			persistLegacyServer(t, f, req, false)
			view, err := f.s.StartUpgradeRollout(ctx, f.founder.AgentID, req, nil)
			if err != nil || len(view.Steps) != 1 || view.Steps[0].State != "queued" {
				t.Fatal("legacy approval not replayed", view, err)
			}
			requireCloseoutMode(t, f, worker.AgentID, "manual")
			late, _, _ := f.register(t, "Unlisted", 4102)
			rejectOverlappingRollout(t, f, newRolloutRequest(t, f, false, late))
			rejectOverlappingRollout(t, f, newRolloutRequest(t, f, true))
			server := executeMaintenance(t, f, rolloutMessage(t, f, view.Steps[0].MessageID))
			assertCode(t, testRolloutLease(f, server), domain.Prerequisite)
			maintenanceMode(t, f, late.AgentID, "manual", "Independent Founder pause")
			if err := testRolloutLease(f, server); err != nil {
				t.Fatal(err)
			}
			maintenanceReport(t, f, server, verifiedMaintenanceReport(server))
			version, commit := domain.Version, domain.Commit
			t.Cleanup(func() { domain.Version, domain.Commit = version, commit })
			domain.Version, domain.Commit = req.Proposals[0].Release.Version, req.Proposals[0].Release.Commit
			if _, err := f.s.ReportSystemUpgradePreflight(ctx, closeoutReply(t, f, server)); err != nil {
				t.Fatal(err)
			}
			requireCloseoutMode(t, f, worker.AgentID, "ai")
			requireCloseoutMode(t, f, late.AgentID, "manual")
			if offer, err := loadAutomatic(ctx, f.s.db); err != nil || (offer != nil) != (route == "automatic") {
				t.Fatal("replay changed original worker permission", offer, err)
			}
		})
	}
}
