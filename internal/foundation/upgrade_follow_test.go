package foundation

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func followRequest(t *testing.T, f *securityFixture, workers ...domain.AgentIdentity) domain.UpgradeRolloutRequest {
	t.Helper()
	r := closeoutRequest(t, f, true, workers...)
	followRelease(r)
	r.OperationID = r.ID + ".follow"
	return r
}

func followRelease(req domain.UpgradeRolloutRequest) {
	for i := range req.Proposals {
		release := &req.Proposals[i].Release
		release.BundleURL = strings.ReplaceAll(release.BundleURL, release.Version, "0.3.95")
		release.Version = "0.3.95"
	}
}

func TestFollowServerRefusesIncompatibleDestination(t *testing.T) {
	f := newSecurityFixture(t)
	worker, _, _ := f.register(t, "Worker", 4101)
	req := closeoutRequest(t, f, true, worker)
	req.OperationID = req.ID + ".follow"
	_, err := f.s.StartUpgradeRollout(context.Background(), f.founder.AgentID, req, rolloutSign)
	assertCode(t, err, domain.Invalid)
	requireCloseoutMode(t, f, worker.AgentID, "ai")
}

func followInstall(t *testing.T, f *securityFixture, view domain.UpgradeRollout, i int) domain.Message {
	t.Helper()
	msg := executeMaintenance(t, f, rolloutMessage(t, f, view.Steps[i].MessageID))
	if err := testRolloutLease(f, msg); err != nil {
		t.Fatal(err)
	}
	return msg
}

func finishServerForFollowers(t *testing.T, f *securityFixture, req domain.UpgradeRolloutRequest) {
	t.Helper()
	ctx := context.Background()
	view := startTestRollout(t, f, req)
	server := followInstall(t, f, view, 0)
	f.now = f.now.Add(20 * time.Minute)
	maintenanceReport(t, f, server, verifiedMaintenanceReport(server))
	if v := rolloutStatus(t, f, req.ID); v.State != "running" || v.Steps[1].State != "waiting" {
		t.Fatal("started before server proof", v.State, v.Steps[1].State)
	}
	for _, p := range req.Proposals[1:] {
		inbox, err := f.s.NativeUpgradePreflights(ctx, p.Challenge.TargetID)
		if err != nil || len(inbox) != 0 {
			t.Fatal("early worker preflight", err)
		}
	}
	proof := closeoutReply(t, f, server)
	for range 2 {
		if _, err := f.s.ReportSystemUpgradePreflight(ctx, proof); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFollowServerWorkersStartTogetherAndRestoreSeparately(t *testing.T) {
	ctx := context.Background()
	f := newSecurityFixture(t)
	one, _, _ := f.register(t, "Alpha", 4101)
	two, _, _ := f.register(t, "Beta", 4102)
	notSelected, _, _ := f.register(t, "Other", 4103)
	req := followRequest(t, f, one, two)
	finishServerForFollowers(t, f, req)
	requireCloseoutMode(t, f, notSelected.AgentID, "ai")
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	f.s, err = OpenWithFiles(ctx, f.path, FileStoreOptions{Permissions: &recordingFilePermissions{readers: make(map[string][]uint32)}})
	if err != nil {
		t.Fatal(err)
	}
	f.s.now = func() time.Time { return f.now }
	v := rolloutStatus(t, f, req.ID)
	if v.State != "running" || v.Steps[1].State != "preflight" || v.Steps[2].State != "preflight" {
		t.Fatal("expected two live challenges", v.State, v.Steps[1].State, v.Steps[2].State)
	}
	_, err = f.s.PauseUpgradeMaintenance(ctx, f.founder.AgentID, maintenanceRequest(t, f, false, one))
	assertCode(t, err, domain.Conflict)
	// The second worker may claim its own lease first, with no Founder online.
	var msgs [3]domain.Message
	for _, i := range []int{2, 1} {
		key := req.Proposals[i].Challenge.TargetID
		requireCloseoutMode(t, f, key, "manual")
		proof := rolloutControlReply(t, f, key)
		for range 2 {
			if _, err := f.s.ReportUpgradePreflightWithSigner(ctx, key, proof, rolloutSign); err != nil {
				t.Fatal(err)
			}
		}
		v = rolloutStatus(t, f, req.ID)
		if v.Steps[i].State != "queued" || v.Steps[i].ChallengeID == req.Proposals[i].Challenge.ID || v.Steps[i].Proposal != req.Proposals[i] {
			t.Fatal("expected fresh permit", v.Steps[i].State, v.Steps[i].Reason)
		}
		msgs[i] = followInstall(t, f, v, i)
	}
	v = rolloutStatus(t, f, req.ID)
	if v.Steps[1].State != "executing" || v.Steps[2].State != "executing" {
		t.Fatal("serialized workers")
	}
	for _, i := range []int{1, 2} {
		msg := msgs[i]
		maintenanceReport(t, f, msg, verifiedMaintenanceReport(msg))
		if _, err := f.s.ReportUpgradePreflight(ctx, msg.RecipientID, closeoutReply(t, f, msg)); err != nil {
			t.Fatal(err)
		}
		requireCloseoutMode(t, f, msg.RecipientID, "ai")
		if i == 1 {
			requireCloseoutMode(t, f, two.AgentID, "manual")
			if rolloutStatus(t, f, req.ID).State != "running" {
				t.Fatal("early completion")
			}
		}
	}
	v = rolloutStatus(t, f, req.ID)
	if v.State != "completed" {
		t.Fatal(v.State, v.Reason)
	}
	for i, step := range v.Steps {
		if step.Proposal != req.Proposals[i] || step.Reason != "Final verification passed." || !step.Result.ResumeSafe {
			t.Fatal(i, step.Reason)
		}
	}
	replay, err := f.s.StartUpgradeRollout(ctx, f.founder.AgentID, req, nil)
	if err != nil || !reflect.DeepEqual(v, replay) {
		t.Fatal("lost acknowledgement", err)
	}
}

func TestFollowServerRefusesManualWorker(t *testing.T) {
	f := newSecurityFixture(t)
	worker, _, _ := f.register(t, "Worker", 4101)
	maintenanceMode(t, f, worker.AgentID, "manual", "Keep paused")
	req := followRequest(t, f, worker)
	_, err := f.s.StartUpgradeRollout(context.Background(), f.founder.AgentID, req, rolloutSign)
	assertCode(t, err, domain.Conflict)
	requireCloseoutMode(t, f, worker.AgentID, "manual")
}

func TestFollowServerFailureIsScopedToItsWorker(t *testing.T) {
	ctx := context.Background()
	f := newSecurityFixture(t)
	one, _, _ := f.register(t, "Alpha", 4101)
	two, _, _ := f.register(t, "Beta", 4102)
	req := followRequest(t, f, one, two)
	finishServerForFollowers(t, f, req)
	bad := rolloutControlReply(t, f, one.AgentID)
	bad.Result.Challenge.PolicySHA256 = domain.Hash("changed policy")
	if _, err := f.s.ReportUpgradePreflightWithSigner(ctx, one.AgentID, bad, rolloutSign); err != nil {
		t.Fatal(err)
	}
	v := rolloutStatus(t, f, req.ID)
	if v.State != "running" || v.Steps[1].State != "blocked" || v.Steps[1].MessageID != "" {
		t.Fatal(v.State, v.Steps[1].State)
	}
	if _, err := f.s.ReportUpgradePreflightWithSigner(ctx, two.AgentID, rolloutControlReply(t, f, two.AgentID), rolloutSign); err != nil {
		t.Fatal(err)
	}
	msg := followInstall(t, f, rolloutStatus(t, f, req.ID), 2)
	maintenanceReport(t, f, msg, verifiedMaintenanceReport(msg))
	if _, err := f.s.ReportUpgradePreflight(ctx, two.AgentID, closeoutReply(t, f, msg)); err != nil {
		t.Fatal(err)
	}
	v = rolloutStatus(t, f, req.ID)
	if v.State != "blocked" || v.Steps[2].Reason != "Final verification passed." {
		t.Fatal(v.State, v.Steps[2].Reason)
	}
	requireCloseoutMode(t, f, one.AgentID, "manual")
	requireCloseoutMode(t, f, two.AgentID, "ai")
}

func TestFollowServerStopsBeforeDispatchOnExpiredWindowOrBadServer(t *testing.T) {
	for _, test := range []string{"expiry", "changed-proof", "new-pause"} {
		t.Run(test, func(t *testing.T) {
			ctx := context.Background()
			f := newSecurityFixture(t)
			worker, _, _ := f.register(t, "Worker", 4101)
			req := followRequest(t, f, worker)
			server := followInstall(t, f, startTestRollout(t, f, req), 0)
			if test == "expiry" {
				f.now = f.now.Add(time.Duration(req.WindowSeconds+1) * time.Second)
			}
			maintenanceReport(t, f, server, verifiedMaintenanceReport(server))
			reply := closeoutReply(t, f, server)
			switch test {
			case "changed-proof":
				reply.Result.BackupSHA256 = domain.Hash("wrong")
			case "new-pause":
				maintenanceMode(t, f, worker.AgentID, "manual", "Keep paused")
			}
			if _, err := f.s.ReportSystemUpgradePreflight(ctx, reply); err != nil {
				t.Fatal(err)
			}
			v := rolloutStatus(t, f, req.ID)
			if v.State != "blocked" || v.Steps[1].State != "blocked" || v.Steps[1].MessageID != "" {
				t.Fatal("worker admitted without current authority", v.State, v.Steps[1].State)
			}
			if inbox, err := f.s.NativeUpgradePreflights(ctx, worker.AgentID); err != nil || len(inbox) != 0 {
				t.Fatal("unexpected child challenge", err)
			}
			requireCloseoutMode(t, f, worker.AgentID, "manual")
		})
	}
}

func TestFollowServerSingleWorkerRecovery(t *testing.T) {
	for _, test := range []string{"success", "leased", "repause", "mismatch", "non-capacity", "changed-after-install"} {
		t.Run(test, func(t *testing.T) {
			ctx := context.Background()
			f := newSecurityFixture(t)
			one, _, _ := f.register(t, "Alpha", 4101)
			two, _, _ := f.register(t, "Beta", 4102)
			req := followRequest(t, f, one, two)
			finishServerForFollowers(t, f, req)
			for _, id := range []string{one.AgentID, two.AgentID} {
				if _, err := f.s.ReportUpgradePreflightWithSigner(ctx, id, rolloutControlReply(t, f, id), rolloutSign); err != nil {
					t.Fatal(err)
				}
			}
			v := rolloutStatus(t, f, req.ID)
			msg := executeMaintenance(t, f, rolloutMessage(t, f, v.Steps[2].MessageID))
			if test == "leased" || test == "changed-after-install" {
				if err := testRolloutLease(f, msg); err != nil {
					t.Fatal(err)
				}
			}
			if test == "changed-after-install" {
				maintenanceReport(t, f, msg, verifiedMaintenanceReport(msg))
				proof := closeoutReply(t, f, msg)
				maintenanceMode(t, f, two.AgentID, "manual", "Keep paused")
				if _, err := f.s.ReportUpgradePreflight(ctx, two.AgentID, proof); err != nil {
					t.Fatal(err)
				}
				v = rolloutStatus(t, f, req.ID)
				if v.State != "running" || !strings.HasPrefix(v.Steps[2].Reason, "Blocked. ") || v.Steps[2].Result == nil {
					t.Fatal("blocked worker hidden", v.State, v.Steps[2].Reason)
				}
				return
			}
			reason := "Insufficient backup space before service shutdown (10808 MiB available, 13776 MiB budgeted). Free space and request a fresh upgrade."
			if test == "non-capacity" {
				reason = "Another error"
			}
			maintenanceReport(t, f, msg, domain.MessageActionReport{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: msg.Revision}, State: "failed", Reason: reason})
			if v := rolloutStatus(t, f, req.ID); v.State != "running" || v.Steps[2].Reason != reason {
				t.Fatal("sibling activity or failure hidden", v.State, v.Steps[2].Reason)
			}
			peer := followInstall(t, f, v, 1)
			maintenanceReport(t, f, peer, verifiedMaintenanceReport(peer))
			if _, err := f.s.ReportUpgradePreflight(ctx, one.AgentID, closeoutReply(t, f, peer)); err != nil {
				t.Fatal(err)
			}
			requireCloseoutMode(t, f, one.AgentID, "ai")
			requireCloseoutMode(t, f, two.AgentID, "manual")
			next := closeoutRequest(t, f, false, two)
			followRelease(next)
			next.OperationID = next.ID + ".recover." + req.ID
			switch test {
			case "mismatch":
				next.Proposals[0].Release.BundleSHA256 = domain.Hash("different")
			case "repause":
				maintenanceMode(t, f, two.AgentID, "manual", "Keep paused")
			}
			recovered, err := f.s.RecoverUpgradeRollout(ctx, f.founder.AgentID, req.ID, next, rolloutSign)
			if test != "success" {
				if err == nil {
					t.Fatal("unsafe recovery")
				}
				return
			}
			if err != nil || len(recovered.Steps) != 1 || recovered.Steps[0].Proposal != next.Proposals[0] {
				t.Fatal("expected a fresh single receiver", err)
			}
			done := installForCloseout(t, f, recovered)[0]
			if _, err := f.s.ReportUpgradePreflight(ctx, two.AgentID, closeoutReply(t, f, done)); err != nil {
				t.Fatal(err)
			}
			requireCloseoutMode(t, f, two.AgentID, "ai")
			if rolloutStatus(t, f, req.ID).State != "blocked" || rolloutStatus(t, f, next.ID).State != "completed" {
				t.Fatal("original and successor receipts not preserved")
			}
		})
	}
}
