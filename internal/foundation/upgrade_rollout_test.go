package foundation

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func newRolloutRequest(t *testing.T, f *securityFixture, server bool, targets ...domain.AgentIdentity) domain.UpgradeRolloutRequest {
	t.Helper()
	m := maintenanceRequest(t, f, server, targets...)
	req := domain.UpgradeRolloutRequest{Command: domain.Command{OperationID: m.ID + ".rollout"}, ID: m.ID, WindowSeconds: 14400, Proposals: m.Proposals}
	ctx := context.Background()
	for i, p := range req.Proposals {
		ch := p.Challenge
		record, err := f.s.RequestUpgradePreflight(ctx, f.founder.AgentID, domain.UpgradePreflightRequest{
			Command: op(), InstanceID: ch.InstanceID, TargetID: ch.TargetID, Role: ch.Role, Platform: p.Release.Platform,
			Native: domain.UpgradeNativeRequest{ID: ch.ID, Action: "challenge"}})
		if err != nil {
			t.Fatal(err)
		}
		reply := domain.UpgradePreflightReport{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: 1}, ID: record.ID, Result: preflightResult(record, f.now.Unix())}
		if ch.Role == "foundation" {
			_, err = f.s.ReportSystemUpgradePreflight(ctx, reply)
		} else {
			_, err = f.s.ReportUpgradePreflight(ctx, ch.TargetID, reply)
		}
		if err != nil {
			t.Fatal(err)
		}
		req.Proposals[i].Challenge = *reply.Result.Challenge
		req.Proposals[i].BackupRecipient = req.Proposals[0].BackupRecipient
		req.PreflightIDs = append(req.PreflightIDs, record.ID)
	}
	return req
}

func rolloutSign(p domain.UpgradePermit) (string, error) {
	return "signed-" + p.Proposal.Challenge.ID, nil
}

func startTestRollout(t *testing.T, f *securityFixture, req domain.UpgradeRolloutRequest) domain.UpgradeRollout {
	t.Helper()
	view, err := f.s.StartUpgradeRollout(context.Background(), f.founder.AgentID, req, rolloutSign)
	if err != nil || view.State != "running" || len(view.Steps) != len(req.Proposals) || view.Steps[0].State != "queued" {
		t.Fatal(view, err)
	}
	return view
}

func rolloutMessage(t *testing.T, f *securityFixture, id string) domain.Message {
	t.Helper()
	msg, err := f.s.Message(context.Background(), f.founder.AgentID, id)
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

func rolloutStatus(t *testing.T, f *securityFixture, id string) domain.UpgradeRollout {
	t.Helper()
	item, err := f.s.UpgradeRollout(context.Background(), f.founder.AgentID, id)
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func rolloutControlReply(t *testing.T, f *securityFixture, key string) domain.UpgradePreflightReport {
	t.Helper()
	inbox, err := f.s.NativeUpgradePreflights(context.Background(), key)
	if err != nil || len(inbox) != 1 {
		t.Fatal(inbox, err)
	}
	return domain.UpgradePreflightReport{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: 1}, ID: inbox[0].ID, Result: preflightResult(inbox[0], f.now.Unix())}
}

func testRolloutLease(f *securityFixture, m domain.Message) error {
	_, err := f.s.LeaseUpgrade(context.Background(), m.RecipientID, domain.UpgradeLeaseRequest{
		PermitSHA256: domain.Hash(m.Request.Action.Upgrade.Signature), Nonce: domain.NewToken(),
	}, m.RecipientID == f.founder.InstanceID, func(domain.UpgradeLease) (string, error) { return "test-lease", nil })
	return err
}

func TestRolloutOfflineFounderLongSequenceAndReplay(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	first, _, _ := f.register(t, "Agent1", 4101)
	second, _, _ := f.register(t, "Agent2", 4102)
	mac, macKeys, _ := f.register(t, "MacAgent", 4103)
	manual := maintenanceMode(t, f, second.AgentID, "manual", "Keep paused")
	req := newRolloutRequest(t, f, true, first, second, mac)
	view := startTestRollout(t, f, req)
	if view.Steps[1].MessageID != "" || view.Steps[1].PermitSHA256 != "" || view.Steps[1].State != "waiting" {
		t.Fatal("worker admitted before server", view)
	}
	noSign := func(domain.UpgradePermit) (string, error) { t.Fatal("authorization repeated"); return "", nil }
	again, err := f.s.StartUpgradeRollout(ctx, f.founder.AgentID, req, noSign)
	if err != nil || !reflect.DeepEqual(again, view) {
		t.Fatal("lost submission response", err)
	}
	_, err = f.s.UpgradeRollout(ctx, first.AgentID, req.ID)
	assertCode(t, err, domain.Denied)
	// Same-generation authentication changes the general agent revision,
	// without superseding the Founder’s pause.
	securityActivate(t, f.s, mac, macKeys, mac.UID)
	for i, p := range req.Proposals {
		if i != 0 {
			reply := rolloutControlReply(t, f, p.Challenge.TargetID)
			if reply.Result.Challenge.ID == p.Challenge.ID || p.Challenge.ExpiresAt >= f.now.Unix() {
				t.Fatal("missing distinct challenge after expiry")
			}
			a, err := f.s.ReportUpgradePreflightWithSigner(ctx, p.Challenge.TargetID, reply, rolloutSign)
			if err != nil {
				t.Fatal(err)
			}
			b, err := f.s.ReportUpgradePreflightWithSigner(ctx, p.Challenge.TargetID, reply, noSign)
			if err != nil || !reflect.DeepEqual(a, b) {
				t.Fatal("lost challenge response", err)
			}
			view = rolloutStatus(t, f, req.ID)
		}
		if view.State != "running" || view.Steps[i].State != "queued" || view.Steps[i].Proposal != p {
			t.Fatal("scope changed", view)
		}
		msg := rolloutMessage(t, f, view.Steps[i].MessageID)
		permit := msg.Request.Action.Upgrade
		if permit.IssuedAt != f.now.Unix() || permit.ExpiresAt != permit.IssuedAt+900 || len(msg.Request.Action.Dependencies) != i {
			t.Fatal("wrong permit admission or dependency set")
		}
		for j, mid := range msg.Request.Action.Dependencies {
			if mid != view.Steps[j].MessageID {
				t.Fatal("dependency drift")
			}
		}
		assertCode(t, testRolloutLease(f, msg), domain.Denied)
		msg = executeMaintenance(t, f, msg)
		if err := testRolloutLease(f, msg); err != nil {
			t.Fatal(err)
		}
		f.now = f.now.Add(24 * time.Minute)
		report := verifiedMaintenanceReport(msg)
		maintenanceReport(t, f, msg, report)
		maintenanceReport(t, f, msg, report)
		view = rolloutStatus(t, f, req.ID)
		if view.Steps[i].State != "completed" || view.Steps[i].Result == nil || !view.Steps[i].Result.ResumeSafe {
			t.Fatal(view)
		}
		if i < len(req.Proposals)-1 {
			if view.Steps[i+1].State != "preflight" || view.Steps[i+1].MessageID != "" {
				t.Fatal("next permit issued too early", view)
			}
			if err := f.s.Close(); err != nil {
				t.Fatal(err)
			}
			f.s, err = OpenWithFiles(ctx, f.path, FileStoreOptions{Permissions: &recordingFilePermissions{readers: make(map[string][]uint32)}})
			if err != nil {
				t.Fatal(err)
			}
			f.s.now = func() time.Time { return f.now }
		}
	}
	if view.State != "completed" {
		t.Fatal(view)
	}
	for _, key := range []string{first.AgentID, mac.AgentID} {
		a, err := f.s.Agent(ctx, f.founder.AgentID, key)
		if err != nil || a.Mode != "ai" {
			t.Fatal("worker not restored", a, err)
		}
	}
	a, err := f.s.Agent(ctx, f.founder.AgentID, second.AgentID)
	if err != nil || a.Revision != manual.Revision || a.Mode != "manual" {
		t.Fatal("pre-existing pause overwritten", a, err)
	}
	again, err = f.s.StartUpgradeRollout(ctx, f.founder.AgentID, req, noSign)
	if err != nil || !reflect.DeepEqual(again, view) {
		t.Fatal("replay did not return durable completion", err)
	}
}

func TestRolloutRejectedSubmissionIsAtomic(t *testing.T) {
	for _, test := range []string{"signing", "expired", "wrong-key", "worker", "too-long", "wrong-platform", "changed-replay"} {
		t.Run(test, func(t *testing.T) {
			f := newSecurityFixture(t)
			target, _, _ := f.register(t, "Worker", 4101)
			req := newRolloutRequest(t, f, true, target)
			ctx := context.Background()
			actor := f.founder.AgentID
			called := false
			signer := func(domain.UpgradePermit) (string, error) {
				called = true
				return "", domain.Fail(domain.Prerequisite, "signer unavailable")
			}
			switch test {
			case "expired":
				f.now = f.now.Add(16 * time.Minute)
			case "wrong-key":
				req.Proposals[1].BackupRecipient = upgradeFixtureRequest(t, f, target).Proposal.BackupRecipient
			case "worker":
				actor = target.AgentID
			case "too-long":
				req.WindowSeconds = 86401
			case "wrong-platform":
				req.Proposals[1].Challenge.PolicySHA256 = domain.Hash("changed")
			case "changed-replay":
				startTestRollout(t, f, req)
				req.WindowSeconds++
				_, err := f.s.StartUpgradeRollout(ctx, actor, req, signer)
				assertCode(t, err, domain.Conflict)
				return
			}
			_, err := f.s.StartUpgradeRollout(ctx, actor, req, signer)
			if err == nil || called != (test == "signing") {
				t.Fatal(err, called)
			}
			a, err := f.s.Agent(ctx, f.founder.AgentID, target.AgentID)
			if err != nil || a.Mode != "ai" {
				t.Fatal("a failed submission left a pause", a, err)
			}
			_, err = f.s.UpgradeRollout(ctx, f.founder.AgentID, req.ID)
			assertCode(t, err, domain.NotFound)
		})
	}
}

func TestRolloutWithholdsLaterTargetsWithoutLosingEarlierReceipt(t *testing.T) {
	for _, test := range []string{"policy", "source", "window", "preflight-failure", "new-pause", "unsafe", "signer", "nonce", "too-late"} {
		t.Run(test, func(t *testing.T) {
			f := newSecurityFixture(t)
			target, _, _ := f.register(t, "Worker", 4101)
			req := newRolloutRequest(t, f, true, target)
			ctx := context.Background()
			view := startTestRollout(t, f, req)
			msg := executeMaintenance(t, f, rolloutMessage(t, f, view.Steps[0].MessageID))
			done := verifiedMaintenanceReport(msg)
			if test == "window" {
				f.now = f.now.Add(5 * time.Hour)
			}
			if test == "unsafe" {
				done.UpgradeResult.ResumeSafe = false
			}
			maintenanceReport(t, f, msg, done)
			if test != "window" && test != "unsafe" {
				reply := rolloutControlReply(t, f, target.AgentID)
				called := false
				switch test {
				case "policy":
					reply.Result.Challenge.PolicySHA256 = domain.Hash("changed")
				case "source":
					reply.Result.Challenge.CurrentCommit = strings.Repeat("f", 40)
				case "new-pause":
					maintenanceMode(t, f, target.AgentID, "manual", "Independent decision")
				case "nonce":
					reply.Result.Challenge.Nonce = req.Proposals[1].Challenge.Nonce
				case "preflight-failure":
					reply.Result = domain.UpgradeNativeReply{State: "failed", Error: domain.Fail(domain.Unavailable, "private")}
				case "too-late":
					f.now = f.now.Add(16 * time.Minute)
					// A delayed success is denied. The receiver then reports
					// failure under a new operation without repeating the probe.
					_, err := f.s.ReportUpgradePreflightWithSigner(ctx, target.AgentID, reply, rolloutSign)
					assertCode(t, err, domain.Denied)
					if rolloutStatus(t, f, req.ID).State != "blocked" {
						t.Fatal("expired control still appears live")
					}
					reply.OperationID = op().OperationID
					reply.Result = domain.UpgradeNativeReply{State: "failed", Error: domain.Fail(domain.Denied, "expired")}
				}
				_, err := f.s.ReportUpgradePreflightWithSigner(ctx, target.AgentID, reply, func(domain.UpgradePermit) (string, error) {
					called = true
					return "", domain.Fail(domain.Prerequisite, "signer unavailable")
				})
				if err != nil || called != (test == "signer") {
					t.Fatal(err, called)
				}
			}
			view = rolloutStatus(t, f, req.ID)
			if view.State != "blocked" || view.Steps[0].Result == nil || view.Steps[1].MessageID != "" || view.Steps[1].PermitSHA256 != "" {
				t.Fatal("failed admission lost evidence or advanced", view)
			}
			if row, err := f.s.Agent(ctx, f.founder.AgentID, target.AgentID); err != nil || row.Mode != "manual" {
				t.Fatal(row, err)
			}
		})
	}
}

func TestRolloutLeaseHonorsShorterRemainingWindow(t *testing.T) {
	f := newSecurityFixture(t)
	worker, _, _ := f.register(t, "Worker", 4101)
	req := newRolloutRequest(t, f, true, worker)
	req.WindowSeconds = 900
	view := startTestRollout(t, f, req)
	server := executeMaintenance(t, f, rolloutMessage(t, f, view.Steps[0].MessageID))
	f.now = f.now.Add(12 * time.Minute)
	maintenanceReport(t, f, server, verifiedMaintenanceReport(server))
	reply := rolloutControlReply(t, f, worker.AgentID)
	if _, err := f.s.ReportUpgradePreflightWithSigner(context.Background(), worker.AgentID, reply, rolloutSign); err != nil {
		t.Fatal(err)
	}
	view = rolloutStatus(t, f, req.ID)
	msg := executeMaintenance(t, f, rolloutMessage(t, f, view.Steps[1].MessageID))
	f.now = f.now.Add(4 * time.Minute)
	if msg.Request.Action.Upgrade.ExpiresAt <= f.now.Unix() {
		t.Fatal("test requires a still-valid native permit")
	}
	assertCode(t, testRolloutLease(f, msg), domain.Denied)
}

func TestRolloutExpiredReplayCannotRestartAdmission(t *testing.T) {
	for _, state := range []string{"accepted", "executing"} {
		t.Run(state, func(t *testing.T) {
			ctx := context.Background()
			f := newSecurityFixture(t)
			target, _, _ := f.register(t, "Offline", 4101)
			req := newRolloutRequest(t, f, false, target)
			view := startTestRollout(t, f, req)
			msg := rolloutMessage(t, f, view.Steps[0].MessageID)
			if state == "executing" {
				msg = maintenanceReport(t, f, msg, domain.MessageActionReport{Command: domain.Command{
					OperationID: op().OperationID, ExpectedRevision: msg.Revision}, State: "accepted", Reason: "Ready."})
			}
			f.now = time.Unix(msg.Request.Action.Upgrade.Proposal.Challenge.ExpiresAt-29, 0)
			expired := rolloutStatus(t, f, req.ID)
			got, err := f.s.StartUpgradeRollout(ctx, f.founder.AgentID, req, nil)
			if err != nil || got.State != "blocked" || !reflect.DeepEqual(got, expired) {
				t.Fatal("stale replay and status disagree", err, got)
			}
			_, err = f.s.ReportMessageAction(ctx, target.AgentID, msg.ID, domain.MessageActionReport{
				Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: msg.Revision}, State: state, Reason: "Too late."})
			assertCode(t, err, domain.Denied)
			if !reflect.DeepEqual(expired, rolloutStatus(t, f, req.ID)) {
				t.Fatal("late admission changed a blocked rollout")
			}
		})
	}
}
