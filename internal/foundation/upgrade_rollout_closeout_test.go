package foundation

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/upgrade"
)

func closeoutRequest(t *testing.T, f *securityFixture, server bool, agents ...domain.AgentIdentity) domain.UpgradeRolloutRequest {
	t.Helper()
	req := newRolloutRequest(t, f, server, agents...)
	for i := range req.Proposals {
		p := &req.Proposals[i].Release
		p.BundleURL = strings.ReplaceAll(p.BundleURL, p.Version, "0.3.92")
		p.Version = "0.3.92"
	}
	return req
}

func installForCloseout(t *testing.T, f *securityFixture, view domain.UpgradeRollout) []domain.Message {
	t.Helper()
	var installed []domain.Message
	for i, step := range view.Steps {
		if i != 0 {
			key := step.Proposal.Challenge.TargetID
			reply := rolloutControlReply(t, f, key)
			if _, err := f.s.ReportUpgradePreflightWithSigner(context.Background(), key, reply, rolloutSign); err != nil {
				t.Fatal(err)
			}
			view = rolloutStatus(t, f, view.ID)
		}
		msg := executeMaintenance(t, f, rolloutMessage(t, f, view.Steps[i].MessageID))
		if err := testRolloutLease(f, msg); err != nil {
			t.Fatal(err)
		}
		if i == len(view.Steps)-1 {
			// The last install started in time. Its result arrives after start authority expires.
			f.now = f.now.Add(time.Duration(view.WindowSeconds+1) * time.Second)
		}
		done := verifiedMaintenanceReport(msg)
		maintenanceReport(t, f, msg, done)
		maintenanceReport(t, f, msg, done)
		installed = append(installed, msg)
	}
	return installed
}

func closeoutReply(t *testing.T, f *securityFixture, msg domain.Message) domain.UpgradePreflightReport {
	t.Helper()
	ctx := context.Background()
	permit := msg.Request.Action.Upgrade
	p := permit.Proposal
	var inbox []domain.UpgradePreflight
	var err error
	if p.Challenge.Role == "foundation" {
		inbox, err = f.s.SystemUpgradePreflights(ctx)
	} else {
		inbox, err = f.s.NativeUpgradePreflights(ctx, msg.RecipientID)
	}
	if err != nil || len(inbox) != 1 {
		t.Fatal("expected one final check", err, inbox)
	}
	check := inbox[0]
	hash := domain.Hash(permit.Signature)
	if check.Request.Native.Action != "status" || check.Request.Native.Permit != nil ||
		check.Request.Native.ID != p.Challenge.ID || check.Request.OperationID != upgrade.RolloutVerifyPrefix+hash ||
		check.ExpiresAt != f.now.Unix()+domain.UpgradePreflightTTL {
		t.Fatal("wrong verification authority or challenge", check)
	}
	return domain.UpgradePreflightReport{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: check.Revision}, ID: check.ID,
		Result: domain.UpgradeNativeReply{State: "verified", ResumeSafe: true, Code: hash, Challenge: &p.Challenge,
			BackupSHA256: verifiedMaintenanceReport(msg).UpgradeResult.BackupSHA256,
			Version:      p.Release.Version, Commit: p.Release.Commit, Platform: p.Release.Platform},
	}
}

func requireCloseoutMode(t *testing.T, f *securityFixture, id, mode string) {
	t.Helper()
	a, err := f.s.Agent(context.Background(), f.founder.AgentID, id)
	if err != nil || a.Mode != mode {
		t.Fatal("unexpected mode", a.Mode, err)
	}
}

func TestRolloutFinalVerificationSurvivesRestartAndLostResponses(t *testing.T) {
	ctx := context.Background()
	f := newSecurityFixture(t)
	worker, keys, _ := f.register(t, "Agent1", 4101)
	manual, _, _ := f.register(t, "Agent2", 4102)
	keep := maintenanceMode(t, f, manual.AgentID, "manual", "Keep paused")
	req := closeoutRequest(t, f, true, worker, manual)
	msgs := installForCloseout(t, f, startTestRollout(t, f, req))
	view := rolloutStatus(t, f, req.ID)
	if view.State != "running" || view.Reason != verifying || view.Steps[1].ChallengeID == req.Proposals[1].Challenge.ID {
		t.Fatal(view)
	}
	_, err := f.s.PauseUpgradeMaintenance(ctx, f.founder.AgentID, maintenanceRequest(t, f, false, worker))
	assertCode(t, err, domain.Conflict)
	proof := closeoutReply(t, f, msgs[1])
	_, err = f.s.ReportUpgradePreflight(ctx, manual.AgentID, proof)
	assertCode(t, err, domain.Denied)
	if _, err = f.s.ReportUpgradePreflight(ctx, worker.AgentID, proof); err != nil {
		t.Fatal(err)
	}
	if err = f.s.Close(); err != nil {
		t.Fatal(err)
	}
	f.s, err = OpenWithFiles(ctx, f.path, FileStoreOptions{Permissions: &recordingFilePermissions{readers: make(map[string][]uint32)}})
	if err != nil {
		t.Fatal(err)
	}
	f.s.now = func() time.Time { return f.now }
	securityActivate(t, f.s, worker, keys, worker.UID)
	if _, err = f.s.ReportUpgradePreflight(ctx, worker.AgentID, proof); err != nil {
		t.Fatal("lost response", err)
	}
	if _, err = f.s.ReportUpgradePreflight(ctx, manual.AgentID, closeoutReply(t, f, msgs[2])); err != nil {
		t.Fatal(err)
	}
	requireCloseoutMode(t, f, worker.AgentID, "manual")
	if v := rolloutStatus(t, f, req.ID); v.State != "running" || !reflect.DeepEqual(v, rolloutStatus(t, f, req.ID)) {
		t.Fatal("status reads must be inert", v)
	}
	server := closeoutReply(t, f, msgs[0])
	for range 2 {
		if _, err = f.s.ReportSystemUpgradePreflight(ctx, server); err != nil {
			t.Fatal(err)
		}
	}
	if v := rolloutStatus(t, f, req.ID); v.State != "completed" {
		t.Fatal(v)
	}
	requireCloseoutMode(t, f, worker.AgentID, "ai")
	if a, err := f.s.Agent(ctx, f.founder.AgentID, manual.AgentID); err != nil || a.Revision != keep.Revision || a.Mode != "manual" {
		t.Fatal("manual choice overwritten", a, err)
	}
}

func TestRolloutFinalVerificationBlocksWithReceiptIntact(t *testing.T) {
	for _, test := range []string{"digest", "source", "nonce", "failed", "expired", "mode"} {
		t.Run(test, func(t *testing.T) {
			ctx := context.Background()
			f := newSecurityFixture(t)
			worker, _, _ := f.register(t, "Agent1", 4101)
			req := closeoutRequest(t, f, false, worker)
			msg := installForCloseout(t, f, startTestRollout(t, f, req))[0]
			proof := closeoutReply(t, f, msg)
			switch test {
			case "digest":
				proof.Result.BackupSHA256 = domain.Hash("another backup")
			case "source":
				proof.Result.Commit = strings.Repeat("d", 40)
			case "nonce":
				proof.Result.Challenge.Nonce = domain.NewToken()
			case "failed":
				proof.Result = domain.UpgradeNativeReply{State: "failed", Error: domain.AsFault(domain.Fail(domain.Conflict, "private local reason"))}
			case "mode":
				maintenanceMode(t, f, worker.AgentID, "manual", "Founder requested another pause")
			case "expired":
				f.now = f.now.Add(15 * time.Minute)
				if v := rolloutStatus(t, f, req.ID); v.State != "blocked" || v.Reason != verifyExpired {
					t.Fatal(v)
				}
				for range 2 {
					if err := f.s.SweepHealth(ctx); err != nil {
						t.Fatal(err)
					}
				}
				m, err := readMaintenance(ctx, f.s.db, req.ID)
				if err != nil || m.State != "blocked" || m.Reason != verifyExpired {
					t.Fatal(m, err)
				}
				var notices int
				if err := f.s.db.QueryRowContext(ctx, "SELECT count(*) FROM messages WHERE instr(data,?)>0", verifyExpired).Scan(&notices); err != nil || notices != 1 {
					t.Fatal("expected one notice", notices, err)
				}
			}
			_, err := f.s.ReportUpgradePreflight(ctx, worker.AgentID, proof)
			if test == "expired" {
				assertCode(t, err, domain.Denied)
			} else if err != nil {
				t.Fatal(err)
			}
			if v := rolloutStatus(t, f, req.ID); v.State != "blocked" ||
				!reflect.DeepEqual(v.Steps[0].Result, verifiedMaintenanceReport(msg).UpgradeResult) || strings.Contains(v.Reason, "private") {
				t.Fatal(v)
			}
			requireCloseoutMode(t, f, worker.AgentID, "manual")
		})
	}
}

func failFirstWorker(t *testing.T, f *securityFixture, req domain.UpgradeRolloutRequest, leased bool) {
	t.Helper()
	v := startTestRollout(t, f, req)
	msg := executeMaintenance(t, f, rolloutMessage(t, f, v.Steps[0].MessageID))
	if leased {
		if err := testRolloutLease(f, msg); err != nil {
			t.Fatal(err)
		}
	}
	maintenanceReport(t, f, msg, domain.MessageActionReport{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: msg.Revision},
		State: "failed", Reason: "Insufficient space before installation."})
	if v := rolloutStatus(t, f, req.ID); v.State != "blocked" {
		t.Fatal(v)
	}
}

func TestRolloutRecoveryOnlyInheritsUnchangedPreStartPauses(t *testing.T) {
	for _, test := range []string{"success", "leased", "legacy", "repause", "same-key", "changed-release", "superseded"} {
		t.Run(test, func(t *testing.T) {
			ctx := context.Background()
			f := newSecurityFixture(t)
			worker, keys, _ := f.register(t, "Agent1", 4101)
			manual, _, _ := f.register(t, "Agent2", 4102)
			maintenanceMode(t, f, manual.AgentID, "manual", "Keep paused")
			old := closeoutRequest(t, f, false, worker, manual)
			if test == "legacy" {
				old = newRolloutRequest(t, f, false, worker, manual)
			}
			failFirstWorker(t, f, old, test == "leased")
			status := rolloutStatus(t, f, old.ID)
			if strings.Contains(status.Reason, "--recover-from") != (test != "leased" && test != "legacy") {
				t.Fatal("unexpected recovery guidance", status.Reason)
			}
			securityActivate(t, f.s, worker, keys, worker.UID)
			next := closeoutRequest(t, f, false, worker, manual)
			next.OperationID = next.ID + ".recover." + old.ID
			switch test {
			case "legacy":
				for i := range next.Proposals {
					next.Proposals[i].Release = old.Proposals[i].Release
				}
			case "repause":
				maintenanceMode(t, f, worker.AgentID, "manual", "Keep paused")
			case "same-key":
				for i := range next.Proposals {
					next.Proposals[i].BackupRecipient = old.Proposals[i].BackupRecipient
				}
			case "changed-release":
				next.Proposals[1].Release.BundleSHA256 = domain.Hash("changed")
			case "superseded":
				failFirstWorker(t, f, closeoutRequest(t, f, false, manual), true)
			}
			recoverWith := func(sign func(domain.UpgradePermit) (string, error)) (domain.UpgradeRollout, error) {
				return f.s.RecoverUpgradeRollout(ctx, f.founder.AgentID, old.ID, next, sign)
			}
			if test != "success" {
				if _, err := recoverWith(rolloutSign); err == nil {
					t.Fatal("unsafe pause recovery")
				}
				requireCloseoutMode(t, f, worker.AgentID, "manual")
				return
			}
			_, err := recoverWith(func(domain.UpgradePermit) (string, error) { return "", errors.New("signer offline") })
			if err == nil {
				t.Fatal("signing failure lost")
			}
			v, err := recoverWith(rolloutSign)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.StartUpgradeRollout(ctx, f.founder.AgentID, next, rolloutSign); err == nil {
				t.Fatal("replayed on wrong route")
			}
			requireCloseoutMode(t, f, worker.AgentID, "manual")
			msgs := installForCloseout(t, f, v)
			for _, msg := range msgs {
				requireCloseoutMode(t, f, worker.AgentID, "manual")
				if _, err := f.s.ReportUpgradePreflight(ctx, msg.RecipientID, closeoutReply(t, f, msg)); err != nil {
					t.Fatal(err)
				}
			}
			requireCloseoutMode(t, f, worker.AgentID, "ai")
			requireCloseoutMode(t, f, manual.AgentID, "manual")
			if v, err := recoverWith(nil); err != nil || v.State != "completed" || rolloutStatus(t, f, old.ID).State != "blocked" {
				t.Fatal("lost response or original receipt changed", v, err)
			}
		})
	}
}

func TestRolloutFinalVerificationQueueAdmissionIsAtomic(t *testing.T) {
	ctx := context.Background()
	f := newSecurityFixture(t)
	worker, _, _ := f.register(t, "Agent1", 4101)
	req := closeoutRequest(t, f, true, worker)
	v := startTestRollout(t, f, req)
	server := executeMaintenance(t, f, rolloutMessage(t, f, v.Steps[0].MessageID))
	maintenanceReport(t, f, server, verifiedMaintenanceReport(server))
	reply := rolloutControlReply(t, f, worker.AgentID)
	if _, err := f.s.ReportUpgradePreflightWithSigner(ctx, worker.AgentID, reply, rolloutSign); err != nil {
		t.Fatal(err)
	}
	v = rolloutStatus(t, f, req.ID)
	msg := executeMaintenance(t, f, rolloutMessage(t, f, v.Steps[1].MessageID))
	control := preflightRequest(f, worker, "status")
	control.OperationID = upgrade.RolloutVerifyPrefix + v.Steps[1].PermitSHA256
	_, err := f.s.RequestUpgradePreflight(ctx, f.founder.AgentID, control)
	assertCode(t, err, domain.Invalid)
	// Room for one observation but not both. Preserve the last result
	// without issuing even one of the two checks.
	for range 31 {
		if _, err := f.s.RequestUpgradePreflight(ctx, f.founder.AgentID, preflightRequest(f, worker, "inspect")); err != nil {
			t.Fatal(err)
		}
	}
	done := verifiedMaintenanceReport(msg)
	maintenanceReport(t, f, msg, done)
	v = rolloutStatus(t, f, req.ID)
	if v.State != "blocked" || !reflect.DeepEqual(v.Steps[1].Result, done.UpgradeResult) {
		t.Fatal(v)
	}
	if inbox, err := f.s.SystemUpgradePreflights(ctx); err != nil || len(inbox) != 0 {
		t.Fatal("partial final observation", inbox, err)
	}
	requireCloseoutMode(t, f, worker.AgentID, "manual")
}
