package api

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/message"
	"github.com/thtpark/fdn/internal/pki"
	"github.com/thtpark/fdn/internal/upgrade"
)

func TestUpgradeRolloutAPIStrictFounderScope(t *testing.T) {
	f := newAuthenticationAPIFixture(t)
	ctx := context.Background()
	id := domain.NewID("upgrade")
	// A missing preflight would return NotFound. Invalid must come from the
	// transport rejecting an override before the request reaches the store.
	req := domain.UpgradeRolloutRequest{Command: domain.Command{OperationID: id + ".rollout"}, ID: id, WindowSeconds: 14400,
		Proposals: []domain.UpgradeProposal{{}}, PreflightIDs: []string{domain.NewID("preflight")}}
	const submit = "/v1/upgrades/rollouts"
	status := Path("upgrades", "rollouts", id)
	oldID := domain.NewID("upgrade")
	recoverPath := Path("upgrades", "rollouts", oldID, "recover")
	recovery := req
	recovery.OperationID = id + ".recover." + oldID
	for _, actor := range []domain.Agent{f.target, f.delegate} {
		client := messageFixtureClient(t, f.server, actor.ID)
		for _, route := range []struct {
			method, path string
			body         any
		}{{"POST", submit, req}, {"GET", status, nil}, {"POST", recoverPath, recovery}} {
			envelope, code := f.request(t, actor, route.method, route.path, route.body)
			if code != http.StatusForbidden || envelope.Error == nil || envelope.Error.Code != domain.Denied {
				t.Fatal("worker acquired Founder rollout access", route.method, code, envelope)
			}
			if err := client.Request(ctx, route.method, route.path, route.body, nil); err == nil || domain.AsFault(err).Code != domain.Denied {
				t.Fatal("native worker acquired Founder rollout access", route.method, err)
			}
		}
	}
	founder := messageFixtureClient(t, f.server, f.founder.ID)
	for _, route := range []struct {
		method, path string
		body         any
	}{
		{"POST", submit + "?force=true", req},
		{"POST", submit + "?", req},
		{"POST", submit, map[string]any{"operation_id": req.OperationID, "id": id, "force": true}},
		{"POST", recoverPath + "?force=true", recovery},
		{"POST", recoverPath + "?", recovery},
		{"POST", recoverPath, req},
		{"POST", status + "/recover", recovery},
		{"POST", recoverPath, map[string]any{"operation_id": recovery.OperationID, "id": id, "issuer": f.target.ID}},
		{"GET", status + "?limit=1", nil},
		{"GET", status + "?", nil},
		{"GET", status + "?&", nil},
		{"GET", status, req},
	} {
		envelope, code := f.request(t, f.founder, route.method, route.path, route.body)
		if code != http.StatusBadRequest || envelope.Error == nil || envelope.Error.Code != domain.Invalid {
			t.Fatal("rollout accepted an override", route.path, code, envelope)
		}
	}
	payload, err := message.MarshalPayload(req)
	if err != nil {
		t.Fatal(err)
	}
	submitOp := "command.upgrades.rollouts." + message.RolloutSchemaSHA256()
	statusOp := "query.upgrades.rollouts.by_id." + message.RolloutSchemaSHA256()
	recoverOp := "command.upgrades.rollouts.by_id.recover." + message.RolloutSchemaSHA256()
	recoveryPayload, err := message.MarshalPayload(recovery)
	if err != nil {
		t.Fatal(err)
	}
	for _, packet := range []message.Request{
		{Operation: submitOp, Payload: payload},
		{Operation: statusOp, Target: id},
		{Operation: recoverOp, Target: oldID, Payload: recoveryPayload},
	} {
		if err := ValidateOrdinaryMessage(packet); err != nil {
			t.Fatal("identity proxy rejected the rollout packet", packet.Operation, err)
		}
	}
	for _, packet := range []message.Request{
		{Operation: submitOp, Query: map[string]string{"force": "true"}, Payload: payload},
		{Operation: submitOp, Target: id, Payload: payload},
		{Operation: recoverOp, Target: oldID, Payload: recoveryPayload, Query: map[string]string{"force": "true"}},
		{Operation: recoverOp, Payload: recoveryPayload},
		{Operation: statusOp, Target: id, Query: map[string]string{"limit": "1"}},
		{Operation: statusOp, Target: id, Payload: payload},
	} {
		if err := ValidateOrdinaryMessage(packet); err == nil || domain.AsFault(err).Code != domain.Invalid {
			t.Fatal("identity proxy accepted an override", packet.Operation, err)
		}
		if _, err := founder.Message(ctx, packet); err == nil || domain.AsFault(err).Code != domain.Invalid {
			t.Fatal("native rollout accepted an override", packet.Operation, err)
		}
	}
}

func TestUpgradeRolloutRequiresExactExtensionAndKeepsReceiverOperations(t *testing.T) {
	f := newAuthenticationAPIFixture(t)
	founder := messageFixtureClient(t, f.server, f.founder.ID)
	ctx := context.Background()
	for _, suffix := range []string{"", "." + domain.Hash("incompatible rollout schema")} {
		for _, packet := range []message.Request{
			{Operation: "command.upgrades.rollouts" + suffix, Payload: []byte{0xff}},
			{Operation: "command.upgrades.rollouts.by_id.recover" + suffix, Target: domain.NewID("upgrade"), Payload: []byte{0xff}},
			{Operation: "query.upgrades.rollouts.by_id" + suffix, Target: domain.NewID("upgrade")},
		} {
			if err := ValidateOrdinaryMessage(packet); err == nil || domain.AsFault(err).Code != domain.Denied {
				t.Fatal("identity proxy failed to reject an incompatible rollout schema before decoding", packet.Operation, err)
			}
			if _, err := founder.Message(ctx, packet); err == nil || domain.AsFault(err).Code != domain.Denied {
				t.Fatal("Foundation failed to reject an incompatible rollout schema before decoding", packet.Operation, err)
			}
		}
	}
	// The same connection can still use the v0.3.90 maintenance operations.
	for pattern, want := range map[string]string{
		"GET /v1/upgrades/preflight-requests":     "query.upgrades.preflight-requests",
		"POST /v1/upgrades/preflight/{id}/result": "command.upgrades.preflight.by_id.result",
		"GET /v1/message-requests":                "query.message-requests",
		"POST /v1/messages/{id}/request":          "command.messages.by_id.request",
		"POST /v1/upgrades/lease":                 "command.upgrades.lease",
	} {
		if got := operationName(pattern); got != want {
			t.Fatalf("receiver operation %s changed to %s", want, got)
		}
	}
	if _, err := founder.Message(ctx, message.Request{Operation: "query.upgrades.context"}); err != nil {
		t.Fatal("extension rejection damaged the base session", err)
	}
}

func TestUpgradeRolloutNativeAPIAdvancesWithoutFounderConnection(t *testing.T) {
	runOfflineRollout(t, "0.3.3", false, false)
}

func TestUpgradeRolloutNativeAPIVerifiesEveryWorkerWithoutFounderConnection(t *testing.T) {
	runOfflineRollout(t, "0.3.92", true, false)
}

func TestUpgradeRolloutNativeAPIRecoversOnlyWithFreshAuthority(t *testing.T) {
	runOfflineRollout(t, "0.3.92", true, true)
}

func runOfflineRollout(t *testing.T, version string, verify, recovering bool) {
	t.Helper()
	f := newAuthenticationAPIFixture(t)
	f.server.health.close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ca, err := pki.Generate(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f.server.identity.ca, f.server.identity.key = ca.CA, ca.CAKey
	founder := messageFixtureClient(t, f.server, f.founder.ID)
	workers := []*Client{messageFixtureClient(t, f.server, f.target.ID), messageFixtureClient(t, f.server, f.delegate.ID)}
	release := domain.UpgradeRelease{Version: version, Commit: strings.Repeat("c", 40), Platform: "linux-amd64",
		BundleURL:    "https://github.com/thtpark/fdn/releases/download/v" + version + "/fdn-" + version + "-linux-amd64.zip",
		BundleSHA256: domain.Hash("fixture bundle"), BundleBytes: 12345}
	reportChallenge := func(worker *Client, control domain.UpgradePreflight) domain.UpgradeChallenge {
		t.Helper()
		report := apiPreflightReply(control)
		report.Result.State = "planned"
		challenge := report.Result.Challenge
		challenge.ID, challenge.Nonce, challenge.ExpiresAt = control.Request.Native.ID, domain.NewToken(), control.ExpiresAt
		result, err := Call[domain.UpgradePreflight](ctx, worker, "POST", Path("upgrades", "preflight", control.ID, "result"), report)
		if err != nil || result.State != "completed" || result.Result == nil || result.Result.Challenge == nil || *result.Result.Challenge != *challenge {
			t.Fatal("worker failed to report its native challenge", result, err)
		}
		return *challenge
	}
	freshPlan := func() domain.UpgradeRolloutRequest {
		t.Helper()
		backup, err := age.GenerateX25519Identity()
		if err != nil {
			t.Fatal(err)
		}
		id := domain.NewID("upgrade")
		plan := domain.UpgradeRolloutRequest{Command: domain.Command{OperationID: id + ".rollout"}, ID: id, WindowSeconds: 14400}
		for i, worker := range workers {
			request := apiPreflightRequest(t, f, "agent")
			request.TargetID = worker.Credential.AgentID
			request.Native = domain.UpgradeNativeRequest{Action: "challenge", ID: id + "." + strconv.Itoa(i)}
			control, err := Call[domain.UpgradePreflight](ctx, founder, "POST", "/v1/upgrades/preflight", request)
			if err != nil {
				t.Fatal(err)
			}
			plan.PreflightIDs = append(plan.PreflightIDs, control.ID)
			plan.Proposals = append(plan.Proposals, domain.UpgradeProposal{Challenge: reportChallenge(worker, control),
				Release: release, BackupRecipient: backup.Recipient().String(), Reason: "Install the approved fixture release"})
		}
		return plan
	}
	plan := freshPlan()
	path := "/v1/upgrades/rollouts"
	var priorID, failedID string
	if recovering {
		prior, err := Call[domain.UpgradeRollout](ctx, founder, "POST", path, plan)
		if err != nil || prior.State != "running" || len(prior.Steps) != len(workers) {
			t.Fatal("first rollout was not admitted", err)
		}
		// A receiver that failed before receiving its start lease never
		// stopped services. The old request must stay terminal.
		inbox, err := Call[[]domain.Message](ctx, workers[0], "GET", "/v1/message-requests", nil)
		if err != nil || len(inbox) != 1 || inbox[0].ID != prior.Steps[0].MessageID {
			t.Fatal("missing original installation request", err)
		}
		msg := inbox[0]
		for _, state := range []string{"accepted", "executing", "failed"} {
			report := domain.MessageActionReport{Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: msg.Revision},
				State: state, Reason: "Native fixture reported " + state}
			msg, err = Call[domain.Message](ctx, workers[0], "POST", Path("messages", msg.ID, "request"), report)
			if err != nil || msg.Request == nil || msg.Request.State != state {
				t.Fatal("first request did not fail before lease", state, err)
			}
		}
		priorID, failedID = prior.ID, msg.ID
		plan = freshPlan()
		plan.OperationID = plan.ID + ".recover." + priorID
		path = Path("upgrades", "rollouts", priorID, "recover")
	}
	id := plan.ID
	start, err := Call[domain.UpgradeRollout](ctx, founder, "POST", path, plan)
	if err != nil || start.ID != id || start.State != "running" || len(start.Steps) != 2 || start.Steps[0].State != "queued" ||
		start.Steps[1].State != "waiting" || start.Steps[1].MessageID != "" || start.Steps[1].PermitSHA256 != "" {
		t.Fatal("unexpected rollout admission", start, err)
	}
	founder.Close()
	var messages []string
	var results []domain.UpgradeResult
	var actual []domain.UpgradeChallenge
	for i, worker := range workers {
		expected := plan.Proposals[i]
		if i == 1 {
			controls, err := Call[[]domain.UpgradePreflight](ctx, worker, "GET", "/v1/upgrades/preflight-requests", nil)
			if err != nil || len(controls) != 1 || controls[0].ID == plan.PreflightIDs[i] || controls[0].Request.Native.Action != "challenge" ||
				controls[0].FounderID != f.founder.ID || controls[0].FounderBindingID != f.founder.ID {
				t.Fatal("second worker did not receive a fresh Founder-bound challenge", controls, err)
			}
			expected.Challenge = reportChallenge(worker, controls[0])
			if expected.Challenge.ID == plan.Proposals[i].Challenge.ID || expected.Challenge.Nonce == plan.Proposals[i].Challenge.Nonce {
				t.Fatal("the original second proposal was reused")
			}
		}
		inbox, err := Call[[]domain.Message](ctx, worker, "GET", "/v1/message-requests", nil)
		if err != nil || len(inbox) != 1 || inbox[0].Request == nil || inbox[0].Request.Action.Upgrade == nil ||
			!slices.Equal(inbox[0].Request.Action.Dependencies, messages) {
			t.Fatal("worker did not receive its ordered native request", inbox, err)
		}
		msg := inbox[0]
		permit := *msg.Request.Action.Upgrade
		if err := upgrade.VerifyPermit(permit, ca.CA, time.Now()); err != nil || permit.Proposal != expected || permit.ActorID != f.founder.ID {
			t.Fatal("permit signature, scope or Founder identity changed", i, err)
		}
		messages = append(messages, msg.ID)
		actual = append(actual, permit.Proposal.Challenge)
		result := domain.UpgradeResult{ChallengeID: expected.Challenge.ID, PermitSHA256: domain.Hash(permit.Signature),
			Version: release.Version, Commit: release.Commit, BackupSHA256: domain.Hash("fixture archive " + msg.ID), ResumeSafe: true}
		results = append(results, result)
		for _, state := range []string{"accepted", "executing", "completed"} {
			report := domain.MessageActionReport{Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: msg.Revision},
				State: state, Reason: "Native fixture reported " + state}
			if state == "completed" {
				leaseReq := domain.UpgradeLeaseRequest{PermitSHA256: result.PermitSHA256, Nonce: domain.NewToken()}
				lease, err := Call[domain.UpgradeLease](ctx, worker, "POST", "/v1/upgrades/lease", leaseReq)
				if err != nil {
					t.Fatal(err)
				}
				if err := upgrade.VerifyLease(lease, leaseReq, ca.CA, time.Now()); err != nil {
					t.Fatal(err)
				}
				report.UpgradeResult = &result
			}
			msg, err = Call[domain.Message](ctx, worker, "POST", Path("messages", msg.ID, "request"), report)
			if err != nil || msg.Request == nil || msg.Request.State != state {
				t.Fatal("worker report did not advance the exact request", state, msg, err)
			}
		}
	}
	if verify {
		for i, worker := range workers {
			view, err := f.store.UpgradeRollout(ctx, f.founder.ID, id)
			if err != nil || view.State != "running" || view.Reason == "" || len(view.Steps) != len(workers) {
				t.Fatal("rollout must await independent verification", view, err)
			}
			for _, step := range view.Steps {
				agent, err := f.store.Agent(ctx, f.founder.ID, step.Proposal.Challenge.TargetID)
				if err != nil || agent.Mode != "manual" {
					t.Fatal("temporary pause ended while verification was pending", err)
				}
				if step.State != "completed" {
					t.Fatal("lost completed installation", step)
				}
			}
			controls, err := Call[[]domain.UpgradePreflight](ctx, worker, "GET", "/v1/upgrades/preflight-requests", nil)
			if err != nil || len(controls) != 1 || controls[0].Request.Native.Action != "status" || controls[0].Request.Native.ID != actual[i].ID ||
				controls[0].Request.OperationID != "rollout-verify."+results[i].PermitSHA256 || controls[0].Request.Native.Permit != nil {
				t.Fatal("expected exact read-only verification", controls, err)
			}
			proof := apiPreflightReply(controls[0])
			proof.Result = domain.UpgradeNativeReply{State: "verified", ResumeSafe: true, Platform: release.Platform,
				Version: release.Version, Commit: release.Commit, BackupSHA256: results[i].BackupSHA256,
				Challenge: &actual[i], Code: results[i].PermitSHA256}
			for range 2 {
				saved, err := Call[domain.UpgradePreflight](ctx, worker, "POST", Path("upgrades", "preflight", controls[0].ID, "result"), proof)
				if err != nil || saved.State != "completed" || saved.Result == nil || saved.Result.Code != results[i].PermitSHA256 {
					t.Fatal("verification proof or replay lost", saved, err)
				}
			}
		}
	}
	reconnected := messageFixtureClient(t, f.server, f.founder.ID)
	done, err := Call[domain.UpgradeRollout](ctx, reconnected, "GET", Path("upgrades", "rollouts", id), nil)
	if err != nil || done.State != "completed" || done.FounderID != f.founder.ID || len(done.Steps) != len(results) {
		t.Fatal("reconnected Founder lost rollout status", done, err)
	}
	if recovering {
		closed, err := Call[domain.UpgradeRollout](ctx, reconnected, "GET", Path("upgrades", "rollouts", priorID), nil)
		if err != nil || closed.State != "blocked" || len(closed.Steps) != len(workers) || closed.Steps[0].State != "failed" ||
			closed.Steps[0].MessageID != failedID || closed.Steps[1].MessageID != "" || failedID == done.Steps[0].MessageID {
			t.Fatal("recovery changed or reused the original failed request", err)
		}
	}
	for i, step := range done.Steps {
		worker, err := f.store.Agent(ctx, f.founder.ID, workers[i].Credential.AgentID)
		if err != nil || worker.Mode != "ai" {
			t.Fatal("verified rollout did not restore a temporary pause", i, err)
		}
		if step.State != "completed" || step.Proposal != plan.Proposals[i] || step.MessageID != messages[i] || step.Result == nil ||
			*step.Result != results[i] || step.PermitSHA256 != results[i].PermitSHA256 || step.ChallengeID != results[i].ChallengeID {
			t.Fatal("rollout status lost approved scope or signed execution evidence", i, step)
		}
	}
}
