package foundation

import (
	"context"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func TestAutomaticServerDrain(t *testing.T) {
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
