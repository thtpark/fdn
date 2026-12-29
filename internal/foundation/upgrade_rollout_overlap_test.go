package foundation

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func rejectOverlappingRollout(t *testing.T, f *securityFixture, req domain.UpgradeRolloutRequest) {
	t.Helper()
	ctx := context.Background()
	_, err := f.s.StartUpgradeRollout(ctx, f.founder.AgentID, req, func(domain.UpgradePermit) (string, error) {
		t.Fatal("a conflicting rollout reached signing")
		return "", nil
	})
	assertCode(t, err, domain.Conflict)
	_, err = readMaintenance(ctx, f.s.db, req.ID)
	assertCode(t, err, domain.NotFound)
	_, err = f.s.UpgradeRollout(ctx, f.founder.AgentID, req.ID)
	assertCode(t, err, domain.NotFound)
}

func TestRolloutOverlapReservesEntireSequenceButAllowsDisjointWorkers(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	first, _, _ := f.register(t, "First", 4101)
	later, _, _ := f.register(t, "Later", 4102)
	free, _, _ := f.register(t, "Other", 4103)
	maintenanceMode(t, f, later.AgentID, "manual", "Preexisting pause does not remove the reservation")
	original := startTestRollout(t, f, newRolloutRequest(t, f, false, first, later))

	// A shared worker can occur anywhere in either sequence. A combined
	// server and worker plan reserves even workers absent from its list.
	rejectOverlappingRollout(t, f, newRolloutRequest(t, f, false, first))
	rejectOverlappingRollout(t, f, newRolloutRequest(t, f, false, later))
	rejectOverlappingRollout(t, f, newRolloutRequest(t, f, false, free, later))
	rejectOverlappingRollout(t, f, newRolloutRequest(t, f, true, free))
	for _, req := range []domain.UpgradeMaintenanceRequest{
		maintenanceRequest(t, f, false, free, later), maintenanceRequest(t, f, true),
	} {
		_, err := f.s.PauseUpgradeMaintenance(ctx, f.founder.AgentID, req)
		assertCode(t, err, domain.Conflict)
	}
	_, err := f.s.AuthorizeUpgrade(ctx, f.founder.AgentID, upgradeFixtureRequest(t, f, later), func(domain.UpgradePermit) (string, error) {
		t.Fatal("a standalone permit bypassed a later target's reservation")
		return "", nil
	})
	assertCode(t, err, domain.Conflict)
	if worker, err := f.s.Agent(ctx, f.founder.AgentID, free.AgentID); err != nil || worker.Mode != "ai" {
		t.Fatal("a rejected sequence paused an unrelated worker", err)
	}

	other := startTestRollout(t, f, newRolloutRequest(t, f, false, free))
	msg := executeMaintenance(t, f, rolloutMessage(t, f, other.Steps[0].MessageID))
	maintenanceReport(t, f, msg, verifiedMaintenanceReport(msg))
	if rolloutStatus(t, f, other.ID).State != "completed" || !reflect.DeepEqual(original, rolloutStatus(t, f, original.ID)) {
		t.Fatal("a disjoint worker could not complete independently")
	}
	startTestRollout(t, f, newRolloutRequest(t, f, true))
	if !reflect.DeepEqual(original, rolloutStatus(t, f, original.ID)) {
		t.Fatal("a server-only plan changed the worker sequence")
	}
	requireCloseoutMode(t, f, free.AgentID, "ai")
}

func TestRolloutOverlapCombinedServerCoversUnlistedWorkers(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	worker, _, _ := f.register(t, "Other", 4101)
	listed, _, _ := f.register(t, "Listed", 4102)
	maintenanceMode(t, f, worker.AgentID, "manual", "Unlisted worker was already paused")
	startTestRollout(t, f, newRolloutRequest(t, f, true, listed))
	rejectOverlappingRollout(t, f, newRolloutRequest(t, f, true))
	rejectOverlappingRollout(t, f, newRolloutRequest(t, f, false, worker))
	_, err := f.s.PauseUpgradeMaintenance(ctx, f.founder.AgentID, maintenanceRequest(t, f, false, worker))
	assertCode(t, err, domain.Conflict)
	_, err = f.s.AuthorizeUpgrade(ctx, f.founder.AgentID, upgradeFixtureRequest(t, f, worker), rolloutSign)
	assertCode(t, err, domain.Conflict)
}

func TestRolloutOverlapExecutingSurvivesWindowExpiry(t *testing.T) {
	f := newSecurityFixture(t)
	first, _, _ := f.register(t, "First", 4101)
	later, _, _ := f.register(t, "Later", 4102)
	view := startTestRollout(t, f, newRolloutRequest(t, f, false, first, later))
	executeMaintenance(t, f, rolloutMessage(t, f, view.Steps[0].MessageID))
	f.now = f.now.Add(time.Duration(view.WindowSeconds+1) * time.Second)
	rejectOverlappingRollout(t, f, newRolloutRequest(t, f, false, first))
	rejectOverlappingRollout(t, f, newRolloutRequest(t, f, false, later))
	if current := rolloutStatus(t, f, view.ID); current.Steps[0].State != "executing" || current.Steps[1].MessageID != "" {
		t.Fatal("an expired window interrupted or advanced an executing request", current)
	}
}

func TestRolloutOverlapExpiredAdmissionReleasesScope(t *testing.T) {
	for _, stage := range []string{"queued", "accepted", "preflight"} {
		t.Run(stage, func(t *testing.T) {
			f := newSecurityFixture(t)
			first, _, _ := f.register(t, "First", 4101)
			later, _, _ := f.register(t, "Later", 4102)
			view := startTestRollout(t, f, newRolloutRequest(t, f, false, first, later))
			m := rolloutMessage(t, f, view.Steps[0].MessageID)
			switch stage {
			case "accepted":
				maintenanceReport(t, f, m, domain.MessageActionReport{Command: domain.Command{
					OperationID: op().OperationID, ExpectedRevision: m.Revision}, State: "accepted", Reason: "Admission accepted."})
			case "preflight":
				m = executeMaintenance(t, f, m)
				f.now = f.now.Add(16 * time.Minute)
				maintenanceReport(t, f, m, verifiedMaintenanceReport(m))
				if rolloutStatus(t, f, view.ID).Steps[1].State != "preflight" {
					t.Fatal("missing fresh preflight after the first permit expired")
				}
			}
			// Queued and accepted requests still need a full 30s start
			// lease. Preflight itself can report up to the control deadline.
			lastLive := 15*time.Minute - 30*time.Second
			if stage == "preflight" {
				lastLive = 15*time.Minute - time.Second
			}
			f.now = f.now.Add(lastLive)
			rejectOverlappingRollout(t, f, newRolloutRequest(t, f, false, later))
			f.now = f.now.Add(time.Second)
			// The rollout window remains open, but the current step can no
			// longer be admitted. A new explicit plan may reserve the worker.
			replacement := startTestRollout(t, f, newRolloutRequest(t, f, false, later))
			next := executeMaintenance(t, f, rolloutMessage(t, f, replacement.Steps[0].MessageID))
			maintenanceReport(t, f, next, verifiedMaintenanceReport(next))
			if rolloutStatus(t, f, replacement.ID).State != "completed" {
				t.Fatal("the expired request blocked completion of its explicit replacement")
			}
			if a, err := f.s.Agent(context.Background(), f.founder.AgentID, later.AgentID); err != nil || a.Mode != "manual" {
				t.Fatal("a replacement adopted the previous approval's pause", err)
			}
			if old := rolloutStatus(t, f, view.ID); old.State != "blocked" || old.Steps[1].MessageID != "" {
				t.Fatal("expired approval advanced or lost its blocked state", old)
			}
		})
	}
}

func TestRolloutOverlapLegacyMaintenance(t *testing.T) {
	for _, stage := range []string{"pause", "queued", "executing", "server"} {
		t.Run(stage, func(t *testing.T) {
			ctx := context.Background()
			f := newSecurityFixture(t)
			worker, _, _ := f.register(t, "Worker", 4101)
			other, _, _ := f.register(t, "Other", 4102)
			legacy := maintenanceRequest(t, f, false, worker)
			if stage == "server" {
				legacy = maintenanceRequest(t, f, true)
			}
			if _, err := f.s.PauseUpgradeMaintenance(ctx, f.founder.AgentID, legacy); err != nil {
				t.Fatal(err)
			}
			if stage == "queued" || stage == "executing" {
				m := queueMaintenance(t, f, legacy)[0]
				if stage == "executing" {
					executeMaintenance(t, f, m)
					f.now = f.now.Add(16 * time.Minute)
				}
			}
			rejectOverlappingRollout(t, f, newRolloutRequest(t, f, false, worker))
			rejectOverlappingRollout(t, f, newRolloutRequest(t, f, true, other))
			if stage == "server" {
				rejectOverlappingRollout(t, f, newRolloutRequest(t, f, true))
			} else {
				completePlainServerAlongsideWorker(t, f, worker)
				requireCloseoutMode(t, f, other.AgentID, "ai")
			}
			if stage != "executing" {
				f.now = f.now.Add(16 * time.Minute)
				startTestRollout(t, f, newRolloutRequest(t, f, false, worker))
			}
		})
	}
}

func TestRolloutOverlapStandalonePermit(t *testing.T) {
	for _, stage := range []string{"signed", "executing"} {
		t.Run(stage, func(t *testing.T) {
			ctx := context.Background()
			f := newSecurityFixture(t)
			worker, _, _ := f.register(t, "Worker", 4101)
			other, _, _ := f.register(t, "Other", 4102)
			maintenanceMode(t, f, worker.AgentID, "manual", "Independent maintenance")
			permit, err := f.s.AuthorizeUpgrade(ctx, f.founder.AgentID, upgradeFixtureRequest(t, f, worker), rolloutSign)
			if err != nil {
				t.Fatal(err)
			}
			if stage == "executing" {
				msg, err := f.s.SendMessage(ctx, f.founder.AgentID, domain.MessageRequest{
					Command: op(), RecipientID: worker.AgentID, Body: "Independent maintenance.",
					Origin: "human", Kind: "request", ResponseRequest: true,
					Request: &domain.MessageAction{Kind: "upgrade", Upgrade: &permit}})
				if err != nil {
					t.Fatal(err)
				}
				executeMaintenance(t, f, msg)
				f.now = f.now.Add(16 * time.Minute)
			}
			rejectOverlappingRollout(t, f, newRolloutRequest(t, f, false, worker))
			rejectOverlappingRollout(t, f, newRolloutRequest(t, f, true, other))
			completePlainServerAlongsideWorker(t, f, worker)
			requireCloseoutMode(t, f, other.AgentID, "ai")
			if stage == "signed" {
				// Account for a final lease that might have been issued
				// immediately before the permit expired.
				f.now = f.now.Add(15*time.Minute + 29*time.Second)
				rejectOverlappingRollout(t, f, newRolloutRequest(t, f, false, worker))
				f.now = f.now.Add(time.Second)
				startTestRollout(t, f, newRolloutRequest(t, f, false, worker))
			}
		})
	}
}

func completePlainServerAlongsideWorker(t *testing.T, f *securityFixture, worker domain.AgentIdentity) {
	t.Helper()
	view := startTestRollout(t, f, newRolloutRequest(t, f, true))
	msg := followInstall(t, f, view, 0)
	maintenanceReport(t, f, msg, verifiedMaintenanceReport(msg))
	if v := rolloutStatus(t, f, view.ID); v.State != "completed" {
		t.Fatal("server was held by worker maintenance", v.State, v.Reason)
	}
	requireCloseoutMode(t, f, worker.AgentID, "manual")
}

func TestRolloutOverlapTerminalLegacyPermit(t *testing.T) {
	f := newSecurityFixture(t)
	worker, _, _ := f.register(t, "Worker", 4101)
	legacy := maintenanceRequest(t, f, false, worker)
	if _, err := f.s.PauseUpgradeMaintenance(context.Background(), f.founder.AgentID, legacy); err != nil {
		t.Fatal(err)
	}
	m := queueMaintenance(t, f, legacy)[0]
	maintenanceReport(t, f, m, domain.MessageActionReport{Command: domain.Command{
		OperationID: op().OperationID, ExpectedRevision: m.Revision}, State: "declined", Reason: "Declined by receiver."})
	// Even a terminal legacy batch can have an unexpired signed permit.
	f.now = f.now.Add(15*time.Minute + 29*time.Second)
	rejectOverlappingRollout(t, f, newRolloutRequest(t, f, false, worker))
	f.now = f.now.Add(time.Second)
	startTestRollout(t, f, newRolloutRequest(t, f, false, worker))
}
