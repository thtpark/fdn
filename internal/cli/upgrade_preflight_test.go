package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/message"
	"github.com/thtpark/fdn/internal/upgrade"
)

type upgradePreflightFixture struct {
	pending   bool
	malformed bool
	records   map[string]domain.UpgradePreflight
	posts     []domain.UpgradePreflightRequest
}

func (f *upgradePreflightFixture) complete(record domain.UpgradePreflight) domain.UpgradePreflight {
	challenge := &domain.UpgradeChallenge{
		InstanceID: record.Request.InstanceID, TargetID: record.Request.TargetID,
		Role: record.Request.Role, Generation: record.TargetGeneration, CurrentVersion: "0.3.2",
		CurrentCommit: strings.Repeat("a", 40), PolicySHA256: strings.Repeat("e", 64),
	}
	reply := domain.UpgradeNativeReply{State: "observed", Version: "0.3.2", Commit: strings.Repeat("a", 40),
		Platform: record.Request.Platform, Challenge: challenge}
	switch record.Request.Native.Action {
	case "challenge":
		reply.State, reply.Version, reply.Commit = "planned", "", ""
		challenge.ID, challenge.Nonce, challenge.ExpiresAt = record.Request.Native.ID, domain.NewToken(), time.Now().Unix()+900
	case "status":
		reply = domain.UpgradeNativeReply{State: "verified", Platform: record.Request.Platform,
			Version: "0.3.3", Commit: strings.Repeat("b", 40), BackupSHA256: strings.Repeat("f", 64)}
	}
	if f.malformed && reply.Challenge != nil {
		reply.Challenge.TargetID = "agent_other"
	}
	record.Result, record.State, record.Revision, record.CompletedAt = &reply, "completed", 2, time.Now().Unix()
	return record
}

func TestUpgradeLegacyChallengesRemainSerial(t *testing.T) {
	f := newRolloutCLI(t)
	var targets upgrade.Targets
	for _, item := range f.read(t).Items {
		targets.Targets = append(targets.Targets, item.Target)
	}
	f.authority.Version = "0.3.93"
	f.app.operation = domain.NewID("op")
	f.path += ".serial"
	if _, err := f.app.planUpgradeViaFoundation(context.Background(), f.res, *f.authority, targets, f.path, f.catalog, &f.operator); err != nil {
		t.Fatal(err)
	}
	p := f.read(t)
	if !slices.Equal(f.calls, []string{
		"POST /v1/upgrades/preflight", "GET /v1/upgrades/preflight/" + p.Items[0].PreflightID, "catalog",
		"POST /v1/upgrades/preflight", "GET /v1/upgrades/preflight/" + p.Items[1].PreflightID,
	}) {
		t.Fatal("legacy releases must resolve the first proposal before contacting the next target", f.calls)
	}
}

func TestUpgradeParallelChallengesJournalAndExactReplay(t *testing.T) {
	f := rolloutScenario(t, false, true)
	f.app.operation = domain.NewID("op")
	original := f.read(t)
	f.path += ".parallel"
	var targets upgrade.Targets
	var records []domain.UpgradePreflight
	for _, item := range original.Items {
		targets.Targets = append(targets.Targets, item.Target)
		records = append(records, domain.UpgradePreflight{ID: domain.NewID("preflight")})
	}
	run := func(interrupt bool) error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		done := make([]chan struct{}, len(records))
		for i := range done {
			done[i] = make(chan struct{})
		}
		f.res.client.HTTP.Transport = upgradeHTTPFixture(func(r *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			w.Header().Set("X-Fdn-API-Version", strconv.Itoa(domain.APIVersion))
			switch {
			case r.Method == "POST" && r.URL.Path == "/v1/upgrades/preflight":
				var q domain.UpgradePreflightRequest
				if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
					return nil, err
				}
				i := slices.IndexFunc(targets.Targets, func(x upgrade.Target) bool { return x.TargetID == q.TargetID })
				if i < 0 {
					return nil, errors.New("unexpected challenge target")
				}
				// Force the last receiver to finish first. A serial planner
				// will time out without completing a single acknowledgement.
				if i+1 < len(records) {
					select {
					case <-done[i+1]:
					case <-r.Context().Done():
						return nil, r.Context().Err()
					}
				}
				var plan upgrade.Plan
				if err := config.Read(f.path, &plan); err != nil {
					return nil, err
				}
				id := plan.ID + "." + strconv.Itoa(i)
				if plan.State != "planning" || q.Native.ID != id || q.Native.Action != "challenge" ||
					q.OperationID != "preflight."+domain.Hash(f.app.operation+"|"+id+"|challenge") {
					return nil, errors.New("changed challenge identity")
				}
				if interrupt {
					now := time.Now().Unix()
					records[i] = domain.UpgradePreflight{ID: records[i].ID, Request: q, FounderID: plan.FounderID,
						FounderBindingID: plan.FounderID, FounderGeneration: 1, TargetGeneration: 1, State: "queued",
						Revision: 1, CreatedAt: now, ExpiresAt: now + domain.UpgradePreflightTTL}
				}
				diagnosticsEnvelope(t, w, records[i], nil)
			case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/v1/upgrades/preflight/"):
				id := strings.TrimPrefix(r.URL.Path, "/v1/upgrades/preflight/")
				i := slices.IndexFunc(records, func(x domain.UpgradePreflight) bool { return x.ID == id })
				var plan upgrade.Plan
				if err := config.Read(f.path, &plan); err != nil {
					return nil, err
				}
				if i < 0 || plan.Items[i].PreflightID != id || plan.BackupRecipient == "" {
					return nil, errors.New("polled before durable acknowledgement and key")
				}
				if records[i].Result == nil {
					records[i] = (&upgradePreflightFixture{}).complete(records[i])
					records[i].Result.Challenge.CurrentVersion = f.authority.Version
				}
				diagnosticsEnvelope(t, w, records[i], nil)
				close(done[i])
				if i == 0 && interrupt {
					cancel()
					return nil, ctx.Err()
				}
			default:
				return nil, errors.New("unexpected upgrade request")
			}
			return w.Result(), nil
		})
		_, err := f.app.planUpgradeViaFoundation(ctx, f.res, *f.authority, targets, f.path, f.catalog, &f.operator)
		return err
	}
	if err := run(true); err == nil || domain.AsFault(err).Code != domain.Cancelled {
		t.Fatal("interrupted preflight did not stop", err)
	}
	before := f.read(t)
	if before.State != "planning" || len(f.calls) != 0 {
		t.Fatal("incomplete plan was promoted or resolved a release")
	}
	key, err := os.ReadFile(before.RecoveryKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := run(false); err != nil {
		t.Fatal(err)
	}
	after := f.read(t)
	again, err := os.ReadFile(after.RecoveryKey)
	if err != nil || !bytes.Equal(key, again) || before.ID != after.ID || before.BackupRecipient != after.BackupRecipient ||
		after.State != "planned" || !slices.Equal(f.calls, []string{"catalog"}) {
		t.Fatal("replay changed the plan, release resolution or recovery key", err)
	}
	for i, item := range after.Items {
		if before.Items[i].PreflightID != records[i].ID || item.PreflightID != records[i].ID ||
			item.Proposal.Challenge != *records[i].Result.Challenge || item.Proposal.BackupRecipient != before.BackupRecipient {
			t.Fatal("lost a receipt or changed the approved target order", i)
		}
	}
}

func minimalUpgradeTargets(t *testing.T, path string) {
	t.Helper()
	var targets upgrade.Targets
	if err := config.Read(path, &targets); err != nil {
		t.Fatal(err)
	}
	for i, target := range targets.Targets {
		targets.Targets[i] = upgrade.Target{Role: target.Role, TargetID: target.TargetID, Platform: target.Platform}
	}
	if err := config.Write(path, targets); err != nil {
		t.Fatal(err)
	}
}

func TestFounderUpgradePreflightPlansAppliesAndReadsStatusWithoutOperatorSSH(t *testing.T) {
	control := &upgradePreflightFixture{}
	a, r, catalog, targets := upgradeCLIFixture(t, control)
	minimalUpgradeTargets(t, targets)
	output := filepath.Join(filepath.Dir(targets), "foundation-plan.json")
	operator := &upgradeOperatorFixture{}
	if _, err := a.upgradeWith(context.Background(), r, []string{"plan", "--input", targets, "--output", output}, catalog, operator); err != nil {
		t.Fatal(err)
	}
	var plan upgrade.Plan
	if err := config.Read(output, &plan); err != nil {
		t.Fatal(err)
	}
	if plan.Version != 2 || plan.State != "planned" || plan.OperationID != a.operation ||
		plan.BackupRecipient == "" || !domain.ValidHash(plan.TargetsSHA256) || len(operator.calls) != 0 ||
		len(control.posts) != 2 || plan.Items[0].Target.Role != "foundation" {
		t.Fatal("Foundation preflight lost source/route/recovery evidence or invoked operator SSH", plan.State, operator.calls)
	}
	for _, item := range plan.Items {
		if !item.Target.FoundationRoute() || item.Target.Helper != "" || item.Target.PolicyFile != "" ||
			item.Proposal.Challenge.ID == "" || item.Proposal.BackupRecipient != plan.BackupRecipient {
			t.Fatal("minimal native target required operator credentials or lost exact proof")
		}
	}
	if _, err := a.upgradeWith(context.Background(), r, []string{"apply", "--input", output}, catalog, operator); err != nil {
		t.Fatal(err)
	}
	result, err := a.upgradeWith(context.Background(), r, []string{"status", "--input", output}, catalog, operator)
	if err != nil {
		t.Fatal(err)
	}
	value := result.(map[string]any)
	observations := value["native_results"].([]domain.UpgradeNativeReply)
	if len(observations) != 2 || len(operator.calls) != 0 || observations[0].State != "verified" {
		t.Fatal("Foundation-routed status used SSH or lost target observations", operator.calls, observations)
	}
	for _, request := range control.posts {
		if request.Native.Action != "challenge" && request.Native.Action != "status" || request.Native.Permit != nil {
			t.Fatal("preflight transport sent an installation capability")
		}
	}
}

func TestFounderUpgradePreflightPendingPlanResumesExactOperationAndBackupKey(t *testing.T) {
	control := &upgradePreflightFixture{pending: true}
	a, r, catalog, targets := upgradeCLIFixture(t, control)
	minimalUpgradeTargets(t, targets)
	output := filepath.Join(filepath.Dir(targets), "pending-plan.json")
	operator := &upgradeOperatorFixture{}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	_, err := a.upgradeWith(ctx, r, []string{"plan", "--input", targets, "--output", output}, catalog, operator)
	cancel()
	if domain.AsFault(err).Code != domain.Unavailable {
		t.Fatal("pending preflight was reported as ready or unjournaled", err)
	}
	var before upgrade.Plan
	if err := config.Read(output, &before); err != nil || before.State != "planning" || len(control.posts) != 1 {
		t.Fatal("uncertain native preflight did not retain its exact planning state", before.State, err)
	}
	if before.Items[0].PreflightID == "" {
		t.Fatal("pending native preflight lost its inspectable server reference")
	}
	status, err := a.upgradeWith(context.Background(), r, []string{"status", "--input", output}, catalog, operator)
	if err != nil || len(control.posts) != 1 {
		t.Fatal("status dispatched another native action instead of reading the retained preflight", err)
	}
	inspection := status.(map[string]any)["preflight_results"].([]domain.UpgradePreflight)
	if len(inspection) != 1 || inspection[0].State != "queued" || inspection[0].ID != before.Items[0].PreflightID {
		t.Fatal("status did not distinguish queued preflight from actual installation", inspection)
	}
	key, err := os.ReadFile(before.RecoveryKey)
	if err != nil {
		t.Fatal(err)
	}
	original := a.operation
	a.operation = domain.NewID("op")
	if _, err := a.upgradeWith(context.Background(), r, []string{"plan", "--input", targets, "--output", output}, catalog, operator); domain.AsFault(err).Code != domain.Conflict {
		t.Fatal("new operation adopted uncertain preflight evidence", err)
	}
	a.operation, control.pending = original, false
	if _, err := a.upgradeWith(context.Background(), r, []string{"plan", "--input", targets, "--output", output}, catalog, operator); err != nil {
		t.Fatal(err)
	}
	var after upgrade.Plan
	if err := config.Read(output, &after); err != nil {
		t.Fatal(err)
	}
	retained, err := os.ReadFile(after.RecoveryKey)
	if err != nil || string(key) != string(retained) || before.ID != after.ID ||
		before.BackupRecipient != after.BackupRecipient || after.State != "planned" ||
		control.posts[0].Native.ID != control.posts[1].Native.ID || control.posts[0].OperationID != control.posts[1].OperationID ||
		len(operator.calls) != 0 {
		t.Fatal("resumed preflight rotated its backup identity/native operation or used SSH", err)
	}
}

func TestFounderUpgradePreflightInventoryNeverDefaultsQueuedOrForeignProofToHealthy(t *testing.T) {
	for _, pending := range []bool{false, true} {
		control := &upgradePreflightFixture{pending: pending, malformed: !pending}
		a, r, catalog, targets := upgradeCLIFixture(t, control)
		minimalUpgradeTargets(t, targets)
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		value, err := a.upgradeWith(ctx, r, []string{"check", "--input", targets, "--platform", "linux-amd64"}, catalog, &upgradeOperatorFixture{})
		cancel()
		if err == nil || value != nil {
			t.Fatal("queued or foreign preflight became an up-to-date inventory result", err)
		}
		expected := domain.Denied
		if pending {
			expected = domain.Unavailable
		}
		if domain.AsFault(err).Code != expected {
			t.Fatal("native inventory hid its actual proof failure", err)
		}
	}
}

func TestFounderUpgradePreflightExplicitRouteDoesNotFallBackToOperator(t *testing.T) {
	control := &upgradePreflightFixture{}
	a, r, catalog, targets := upgradeCLIFixture(t, control)
	operator := &upgradeOperatorFixture{fail: "foundation:inspect"}
	if _, err := a.upgradeWith(context.Background(), r, []string{
		"check", "--input", targets, "--platform", "linux-amd64", "--via-foundation",
	}, catalog, operator); err != nil || len(operator.calls) != 0 || len(control.posts) != 2 {
		t.Fatal("explicit Foundation route still contacted operator SSH", operator.calls, err)
	}
}

func TestNativeUpgradePreflightWorkerAdapterUsesOnlyItsTypedInboxAndResult(t *testing.T) {
	record := domain.UpgradePreflight{ID: "preflight_adapter", State: "queued", Revision: 1}
	_, file, _ := operationCLIFixture(t, func(w http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/v1/upgrades/preflight-requests":
			if request.Method != "GET" || request.ContentLength > 0 {
				t.Error("native inbox accepted a body or wrong method")
			}
			diagnosticsEnvelope(t, w, []domain.UpgradePreflight{record}, nil)
		case "/v1/upgrades/preflight/preflight_adapter/result":
			var report domain.UpgradePreflightReport
			if err := json.NewDecoder(request.Body).Decode(&report); err != nil {
				t.Error(err)
			}
			if report.ID != record.ID || report.ExpectedRevision != record.Revision || report.OperationID == "" {
				t.Error("native result lost its exact request/operation/revision")
			}
			record.State, record.Revision, record.Result = "failed", 2, &report.Result
			diagnosticsEnvelope(t, w, record, nil)
		default:
			t.Error("native preflight adapter escaped its narrow API", request.URL.Path)
		}
	}, false)
	a := &app{configFile: file, operation: domain.NewID("op"), diagnostic: io.Discard}
	r, err := a.load(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	for _, command := range []domain.MessageWorkerCommand{
		{Preflight: true},
		{PreflightReport: &domain.UpgradePreflightReport{
			Command: domain.Command{OperationID: "preflight_adapter.result", ExpectedRevision: 1}, ID: record.ID,
			Result: domain.UpgradeNativeReply{State: "failed", Error: domain.AsFault(domain.Fail(domain.Unavailable, upgrade.PreflightFailureMessage))},
		}},
	} {
		raw, err := message.MarshalPayload(command)
		if err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		a.in, a.out = bytes.NewReader(raw), &output
		if _, err := a.messageWorker(context.Background(), r, nil); err != nil {
			t.Fatal(err)
		}
		var reply domain.MessageWorkerReply
		if err := message.UnmarshalPayload(output.Bytes(), &reply); err != nil {
			t.Fatal("native adapter emitted captured JSON instead of its bounded protobuf", err)
		}
		if command.Preflight && (len(reply.Preflights) != 1 || reply.Preflights[0].ID != record.ID) ||
			command.PreflightReport != nil && (reply.Preflight == nil || reply.Preflight.State != "failed") {
			t.Fatal("native adapter changed its typed control response")
		}
	}
}
