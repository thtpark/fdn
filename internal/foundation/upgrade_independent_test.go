package foundation

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func TestAutomaticIndependentServerWithLiveWork(t *testing.T) {
	ctx := t.Context()
	f := newSecurityFixture(t)
	founder := f.founder.AgentID
	active, _, _ := f.register(t, "Working", 4101)
	assisted, _, _ := f.register(t, "Helping", 4102)
	manual, _, _ := f.register(t, "Paused", 4103)
	disabled, _, _ := f.register(t, "Disabled", 4104)
	maintenanceMode(t, f, manual.AgentID, "manual", "Keep this worker paused")
	if _, err := f.s.Revoke(ctx, founder, disabled.AgentID, domain.AgentRequest{Command: op()}); err != nil {
		t.Fatal(err)
	}
	work := &fixture{s: f.s, founder: domain.Agent{ID: founder}, worker: domain.Agent{ID: active.AgentID}}
	task := work.ready(t)
	report := claimForVerificationPolicy(t, work, task)
	if _, err := f.s.db.ExecContext(ctx, "INSERT INTO sessions(id,data,requester_id,target_id,state,expires_at) VALUES('test-live','{}',?,?,'active',?)", founder, assisted.AgentID, f.now.Unix()+1000); err != nil {
		t.Fatal(err)
	}
	before := map[string]domain.Agent{}
	for _, worker := range []domain.AgentIdentity{active, assisted, manual, disabled} {
		a, err := get[domain.Agent](ctx, f.s.db, "agents", worker.AgentID)
		if err != nil {
			t.Fatal(err)
		}
		before[a.ID] = a
	}
	unchanged := func() {
		t.Helper()
		for id, a := range before {
			got, err := get[domain.Agent](ctx, f.s.db, "agents", id)
			if err != nil || !reflect.DeepEqual(a, got) {
				t.Fatal("server changed worker", id, got.Mode, got.Revision, err)
			}
		}
		if held, err := drainingServer(ctx, f.s.db, f.now.Unix()); err != nil || held {
			t.Fatal("unexpected fleet drain", err)
		}
	}
	req := automaticRequest(t, f)
	view, err := f.s.StartUpgradeRollout(ctx, founder, req, rolloutSign)
	if err != nil || len(view.Steps) != 1 || view.Steps[0].State != "queued" || view.Steps[0].MessageID == "" || view.Steps[0].PermitSHA256 == "" {
		t.Fatal("server was not dispatched immediately", err, view)
	}
	m, err := readMaintenance(ctx, f.s.db, req.ID)
	if err != nil || len(m.PausedModes) != 0 {
		t.Fatal("unexpected worker pauses", err)
	}
	r, err := loadRollout(ctx, f.s.db, req.ID)
	if err != nil || r == nil || !r.IndependentServer || len(r.Revisions) != 1 || r.Revisions[founder] == 0 {
		t.Fatal("wrong scope", r, err)
	}
	unchanged()
	// New work may start during the same approval. Both the first and
	// second task must still be able to report with the original run token.
	late, _, _ := f.register(t, "New", 4105)
	work.worker.ID = late.AgentID
	next := work.ready(t)
	later := claimForVerificationPolicy(t, work, next)
	server := followInstall(t, f, view, 0)
	unchanged()
	if err = f.s.Close(); err != nil {
		t.Fatal(err)
	}
	f.s, err = OpenWithFiles(ctx, f.path, FileStoreOptions{Permissions: &recordingFilePermissions{readers: make(map[string][]uint32)}})
	if err != nil {
		t.Fatal(err)
	}
	f.s.now = func() time.Time { return f.now }
	maintenanceReport(t, f, server, verifiedMaintenanceReport(server))
	version, commit := domain.Version, domain.Commit
	t.Cleanup(func() { domain.Version, domain.Commit = version, commit })
	domain.Version, domain.Commit = req.Proposals[0].Release.Version, req.Proposals[0].Release.Commit
	if _, err = f.s.ReportSystemUpgradePreflight(ctx, closeoutReply(t, f, server)); err != nil {
		t.Fatal(err)
	}
	if got := rolloutStatus(t, f, req.ID); got.State != "completed" {
		t.Fatal(got.State, got.Reason)
	}
	unchanged()
	var state string
	if err := f.s.db.QueryRowContext(ctx, "SELECT state FROM sessions WHERE id='test-live'").Scan(&state); err != nil || state != "active" {
		t.Fatal("server disturbed assistance", state, err)
	}
	p := req.Proposals[0]
	for _, worker := range []domain.AgentIdentity{active, assisted, late} {
		_, err := f.s.ClaimWorkerUpgrade(ctx, worker.AgentID, automaticClaimFor(f, worker, p), rolloutSign)
		assertCode(t, err, domain.Prerequisite)
		requireCloseoutMode(t, f, worker.AgentID, "ai")
	}
	for _, worker := range []domain.AgentIdentity{manual, disabled} {
		if _, err := f.s.ClaimWorkerUpgrade(ctx, worker.AgentID, automaticClaimFor(f, worker, p), rolloutSign); err == nil {
			t.Fatal("ineligible worker admitted", worker.AgentID)
		}
	}
	if result, err := f.s.Report(ctx, active.AgentID, task.ID, report); err != nil || !result.Accepted || result.Stale {
		t.Fatal("original run was lost", err)
	}
	// The active assistance and the other task must not delay this worker.
	claim := automaticClaimFor(f, active, p)
	if _, err := f.s.ClaimWorkerUpgrade(ctx, active.AgentID, claim, rolloutSign); err != nil {
		t.Fatal("idle worker could not catch up", err)
	}
	requireCloseoutMode(t, f, active.AgentID, "manual")
	msg := followInstall(t, f, rolloutStatus(t, f, strings.TrimSuffix(claim.Proposal.Challenge.ID, ".0")), 0)
	maintenanceReport(t, f, msg, verifiedMaintenanceReport(msg))
	if _, err := f.s.ReportUpgradePreflight(ctx, active.AgentID, closeoutReply(t, f, msg)); err != nil {
		t.Fatal(err)
	}
	requireCloseoutMode(t, f, active.AgentID, "ai")
	requireCloseoutMode(t, f, manual.AgentID, "manual")
	if result, err := f.s.Report(ctx, late.AgentID, next.ID, later); err != nil || !result.Accepted || result.Stale {
		t.Fatal("later run was lost", err)
	}
}

func TestAutomaticIndependentServerOverlapsWorker(t *testing.T) {
	for _, scenario := range []string{"worker-first", "server-first", "checking-worker", "stale-lease", "missing-parent", "changed-worker"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			f := newSecurityFixture(t)
			worker, _, _ := f.register(t, "Updating", 4101)
			first := automaticRequest(t, f)
			activateAutomatic(t, f, first)
			claim := automaticClaimFor(f, worker, first.Proposals[0])
			if _, err := f.s.ClaimWorkerUpgrade(ctx, worker.AgentID, claim, rolloutSign); err != nil {
				t.Fatal(err)
			}
			id := strings.TrimSuffix(claim.Proposal.Challenge.ID, ".0")
			msg := executeMaintenance(t, f, rolloutMessage(t, f, rolloutStatus(t, f, id).Steps[0].MessageID))
			if scenario != "stale-lease" {
				if err := testRolloutLease(f, msg); err != nil {
					t.Fatal(err)
				}
			}
			finishWorker := func() {
				t.Helper()
				if scenario != "checking-worker" {
					maintenanceReport(t, f, msg, verifiedMaintenanceReport(msg))
				}
				if _, err := f.s.ReportUpgradePreflight(ctx, worker.AgentID, closeoutReply(t, f, msg)); err != nil {
					t.Fatal(err)
				}
				requireCloseoutMode(t, f, worker.AgentID, "ai")
			}
			next := automaticRequest(t, f)
			for i := range next.Proposals {
				p := &next.Proposals[i].Release
				p.BundleURL = strings.ReplaceAll(p.BundleURL, p.Version, "0.3.98")
				p.Version = "0.3.98"
			}
			view, err := f.s.StartUpgradeRollout(ctx, f.founder.AgentID, next, rolloutSign)
			if err != nil || len(view.Steps) != 1 || view.Steps[0].State != "queued" {
				t.Fatal("worker held the server", view.State, err)
			}
			requireCloseoutMode(t, f, worker.AgentID, "manual")
			_, err = f.s.StartUpgradeRollout(ctx, f.founder.AgentID, automaticRequest(t, f), rolloutSign)
			assertCode(t, err, domain.Conflict)
			if scenario == "worker-first" {
				finishWorker()
			} else if scenario == "checking-worker" {
				maintenanceReport(t, f, msg, verifiedMaintenanceReport(msg))
			}
			activateAutomatic(t, f, next)
			switch scenario {
			case "stale-lease", "missing-parent", "changed-worker":
				if scenario == "stale-lease" && testRolloutLease(f, msg) == nil {
					t.Fatal("superseded worker offer granted a new lease")
				}
				if scenario == "missing-parent" {
					if _, err := f.s.db.ExecContext(ctx, "DELETE FROM settings WHERE key=?", rolloutPrefix+first.ID); err != nil {
						t.Fatal(err)
					}
				}
				if scenario == "changed-worker" {
					maintenanceMode(t, f, worker.AgentID, "manual", "Independent Founder pause")
				}
				maintenanceReport(t, f, msg, verifiedMaintenanceReport(msg))
				if v := rolloutStatus(t, f, id); v.State != "blocked" {
					t.Fatal("unexpected worker completion", v.State, v.Reason)
				}
				requireCloseoutMode(t, f, worker.AgentID, "manual")
				return
			case "server-first", "checking-worker":
				finishWorker()
			}
			if got, err := f.s.CurrentWorkerUpgrade(ctx, worker.AgentID, next.Proposals[0].Release.Platform); err != nil || got != next.Proposals[0].Release {
				t.Fatal("next release not offered", got, err)
			}
		})
	}
}

func TestAutomaticIndependentServerStillReservesFoundation(t *testing.T) {
	for _, scenario := range []string{"manual", "legacy-fleet", "legacy-permit", "legacy-executing", "automatic"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			f := newSecurityFixture(t)
			founder := f.founder.AgentID
			worker, _, _ := f.register(t, "Busy", 4101)
			switch scenario {
			case "manual":
				if _, err := f.s.PauseUpgradeMaintenance(ctx, founder, maintenanceRequest(t, f, true)); err != nil {
					t.Fatal(err)
				}
			case "legacy-fleet":
				startTestRollout(t, f, newRolloutRequest(t, f, true, worker))
			case "legacy-permit", "legacy-executing":
				maintenanceMode(t, f, worker.AgentID, "manual", "Preexisting server authorization")
				req := maintenanceRequest(t, f, true)
				msg := queueMaintenanceStandalone(t, f, req.Proposals[0])
				if scenario == "legacy-executing" {
					executeMaintenance(t, f, msg)
					f.now = f.now.Add(16 * time.Minute)
				}
			case "automatic":
				if _, err := f.s.StartUpgradeRollout(ctx, founder, automaticRequest(t, f), rolloutSign); err != nil {
					t.Fatal(err)
				}
				rejectOverlappingRollout(t, f, newRolloutRequest(t, f, true))
				_, err := f.s.PauseUpgradeMaintenance(ctx, founder, maintenanceRequest(t, f, true))
				assertCode(t, err, domain.Conflict)
				requireCloseoutMode(t, f, worker.AgentID, "ai")
			}
			rejectOverlappingRollout(t, f, automaticRequest(t, f))
		})
	}
}

func queueMaintenanceStandalone(t *testing.T, f *securityFixture, proposal domain.UpgradeProposal) domain.Message {
	t.Helper()
	ctx := t.Context()
	permit, err := f.s.AuthorizeUpgrade(ctx, f.founder.AgentID, domain.UpgradeAuthorizationRequest{Command: op(), Proposal: proposal}, rolloutSign)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := f.s.SendMessage(ctx, f.founder.AgentID, domain.MessageRequest{
		Command: op(), RecipientID: proposal.Challenge.TargetID, Body: "Standalone server authorization.",
		Origin: "human", Kind: "request", ResponseRequest: true,
		Request: &domain.MessageAction{Kind: "upgrade", Upgrade: &permit}})
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

func TestAutomaticIndependentServerFailsClosed(t *testing.T) {
	for _, scenario := range []string{"signer", "revoked", "expired", "wrong-backup", "rolled-back", "unsafe"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			f := newSecurityFixture(t)
			founder := f.founder.AgentID
			worker, _, _ := f.register(t, "Busy", 4101)
			req := automaticRequest(t, f)
			if scenario == "signer" {
				_, err := f.s.StartUpgradeRollout(ctx, founder, req, nil)
				assertCode(t, err, domain.Prerequisite)
				_, err = readMaintenance(ctx, f.s.db, req.ID)
				assertCode(t, err, domain.NotFound)
				requireCloseoutMode(t, f, worker.AgentID, "ai")
				return
			}
			view, err := f.s.StartUpgradeRollout(ctx, founder, req, rolloutSign)
			if err != nil {
				t.Fatal(err)
			}
			server := executeMaintenance(t, f, rolloutMessage(t, f, view.Steps[0].MessageID))
			switch scenario {
			case "revoked", "expired":
				if scenario == "revoked" {
					maintenanceMode(t, f, founder, "manual", "Replace original consent")
				} else {
					f.now = f.now.Add(871 * time.Second)
				}
				assertCode(t, testRolloutLease(f, server), domain.Denied)
			default:
				if err := testRolloutLease(f, server); err != nil {
					t.Fatal(err)
				}
				result := verifiedMaintenanceReport(server)
				if scenario == "unsafe" {
					result.UpgradeResult.ResumeSafe = false
				}
				maintenanceReport(t, f, server, result)
				if scenario != "unsafe" {
					proof := closeoutReply(t, f, server)
					if scenario == "wrong-backup" {
						version, commit := domain.Version, domain.Commit
						t.Cleanup(func() { domain.Version, domain.Commit = version, commit })
						domain.Version, domain.Commit = req.Proposals[0].Release.Version, req.Proposals[0].Release.Commit
						proof.Result.BackupSHA256 = domain.Hash("unrelated backup")
					}
					// A verified report from the proposed build cannot publish
					// packages when the server is running its original build.
					if _, err := f.s.ReportSystemUpgradePreflight(ctx, proof); err != nil {
						t.Fatal(err)
					}
				}
				if got := rolloutStatus(t, f, req.ID); got.State != "blocked" {
					t.Fatal(got.State, got.Reason)
				}
			}
			var published bool
			if err := f.s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM settings WHERE key=?)", automaticKey).Scan(&published); err != nil || published {
				t.Fatal("published unverified server release", err)
			}
			requireCloseoutMode(t, f, worker.AgentID, "ai")
		})
	}
}

func TestRolloutIndependentServerWithoutWorkerAuthorization(t *testing.T) {
	for _, scenario := range []string{"success", "rollback", "bad-backup"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			f := newSecurityFixture(t)
			worker, _, _ := f.register(t, "Worker", 4101)
			other, _, _ := f.register(t, "Other", 4102)
			work := &fixture{s: f.s, founder: domain.Agent{ID: f.founder.AgentID}, worker: domain.Agent{ID: worker.AgentID}}
			task := work.ready(t)
			report := claimForVerificationPolicy(t, work, task)
			if _, err := f.s.db.ExecContext(ctx, "INSERT INTO sessions(id,data,requester_id,target_id,state,expires_at) VALUES('test-server-only','{}',?,?,'active',?)", f.founder.AgentID, other.AgentID, f.now.Unix()+1000); err != nil {
				t.Fatal(err)
			}
			req := closeoutRequest(t, f, true)
			followRelease(req)
			view := startTestRollout(t, f, req)
			rejectOverlappingRollout(t, f, newRolloutRequest(t, f, true))
			rejectOverlappingRollout(t, f, automaticRequest(t, f))
			m, err := readMaintenance(ctx, f.s.db, req.ID)
			if err != nil || len(m.PausedModes) != 0 {
				t.Fatal("plain server rollout recorded worker pauses", err)
			}
			if held, err := drainingServer(ctx, f.s.db, f.now.Unix()); err != nil || held {
				t.Fatal("plain server rollout created a drain", err)
			}
			server := followInstall(t, f, view, 0)
			maintenanceReport(t, f, server, verifiedMaintenanceReport(server))
			proof := closeoutReply(t, f, server)
			version, commit := domain.Version, domain.Commit
			t.Cleanup(func() { domain.Version, domain.Commit = version, commit })
			if scenario != "rollback" {
				domain.Version, domain.Commit = req.Proposals[0].Release.Version, req.Proposals[0].Release.Commit
			}
			if scenario == "bad-backup" {
				proof.Result.BackupSHA256 = domain.Hash("different archive")
			}
			if _, err := f.s.ReportSystemUpgradePreflight(ctx, proof); err != nil {
				t.Fatal(err)
			}
			want := "completed"
			if scenario != "success" {
				want = "blocked"
			}
			if v := rolloutStatus(t, f, req.ID); v.State != want {
				t.Fatal(v.State, v.Reason)
			}
			requireCloseoutMode(t, f, worker.AgentID, "ai")
			requireCloseoutMode(t, f, other.AgentID, "ai")
			if result, err := f.s.Report(ctx, worker.AgentID, task.ID, report); err != nil || !result.Accepted || result.Stale {
				t.Fatal("lost original task", err)
			}
			if offer, err := f.s.CurrentWorkerUpgrade(ctx, worker.AgentID, req.Proposals[0].Release.Platform); err != nil || offer.Version != "" {
				t.Fatal("plain rollout published a worker package", offer, err)
			}
			_, err = f.s.ClaimWorkerUpgrade(ctx, worker.AgentID, automaticClaimFor(f, worker, req.Proposals[0]), rolloutSign)
			assertCode(t, err, domain.Conflict)
		})
	}
}
