package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/upgrade"
)

func TestUpgradeFollowServerExplicitApprovalAndReadOnlyStatus(t *testing.T) {
	f := rolloutScenario(t, false, true)
	if f.read(t).FollowServer {
		t.Fatal("planning opted into independent updates")
	}
	f.lostReply = true
	if _, err := f.run("apply", "--rollout-window", "4h", "--follow-server"); err == nil {
		t.Fatal("uncertain submission was accepted")
	}
	p := f.read(t)
	if !p.FollowServer || p.State != "rollout-submitting" || !slices.Equal(f.calls, []string{"GET /v1/upgrades/context", "catalog", "POST /v1/upgrades/rollouts"}) {
		t.Fatal("approval did not persist exactly once", f.calls)
	}
	if _, err := f.run("apply", "--rollout-window", "4h", "--follow-server"); err == nil || f.calls[len(f.calls)-1] != "GET /v1/upgrades/context" {
		t.Fatal("uncertain approval replayed")
	}
	checkStatus := func(valid bool) {
		t.Helper()
		f.calls = nil
		_, err := f.run("status")
		if (err == nil) != valid || !slices.Equal(f.calls, []string{"GET /v1/upgrades/rollouts/" + p.ID}) {
			t.Fatalf("status accepted=%v expected=%v calls=%v err=%v", err == nil, valid, f.calls, err)
		}
	}
	checkStatus(true)
	server, first, other := &f.record.Steps[0], &f.record.Steps[1], &f.record.Steps[2]
	first.State = "preflight"
	checkStatus(false)
	complete := func(s *domain.UpgradeRolloutStep) {
		s.State, s.Reason = "completed", "Final verification passed."
		s.Result = &domain.UpgradeResult{ChallengeID: s.ChallengeID, PermitSHA256: s.PermitSHA256, Version: s.Proposal.Release.Version, Commit: s.Proposal.Release.Commit, BackupSHA256: domain.Hash(s.MessageID), ResumeSafe: true}
	}
	dispatch := func(s *domain.UpgradeRolloutStep) {
		s.State, s.MessageID, s.ChallengeID = "executing", domain.NewID("message"), domain.NewID("upgrade")+".0"
		s.PermitSHA256 = domain.Hash(s.ChallengeID)
	}
	complete(server)
	server.Reason = "Final verification pending."
	checkStatus(false)
	server.Reason = "Final verification passed."
	dispatch(other)
	checkStatus(true)
	actual := other.ChallengeID
	other.ChallengeID = first.Proposal.Challenge.ID
	checkStatus(false)
	other.ChallengeID = actual
	dispatch(first)
	checkStatus(true)
	first.State = "failed"
	checkStatus(true)
	f.record.State = "blocked"
	checkStatus(false)
	complete(other)
	checkStatus(true)
	f.record.State = "completed"
	checkStatus(false)
	complete(first)
	checkStatus(true)
	other.Proposal.Release.Commit = domain.Hash("wrong")[:40]
	checkStatus(false)
}

func TestUpgradeInventoryPreservesTargetOrderAndOperationIDs(t *testing.T) {
	f := rolloutScenario(t, false, true)
	plan := f.read(t)
	var targets upgrade.Targets
	for _, item := range plan.Items {
		targets.Targets = append(targets.Targets, item.Target)
	}
	path := f.path + ".targets"
	if err := config.Write(path, targets); err != nil {
		t.Fatal(err)
	}
	var acknowledged sync.Map
	var completed atomic.Int32
	last := make(chan struct{})
	f.res.client.HTTP.Transport = upgradeHTTPFixture(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		w.Header().Set("X-Fdn-API-Version", strconv.Itoa(domain.APIVersion))
		switch {
		case r.URL.Path == "/v1/upgrades/context":
			diagnosticsEnvelope(t, w, f.authority, nil)
		case r.Method == "POST" && r.URL.Path == "/v1/upgrades/preflight":
			var q domain.UpgradePreflightRequest
			if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
				return nil, err
			}
			i := slices.IndexFunc(targets.Targets, func(x upgrade.Target) bool { return x.TargetID == q.TargetID })
			nativeID := f.app.operation + "." + strconv.Itoa(i)
			if i < 0 || q.Native.ID != nativeID || q.Native.Action != "inspect" || q.OperationID != "preflight."+domain.Hash(f.app.operation+"|"+nativeID+"|inspect") {
				return nil, errors.New("inventory changed operation identity")
			}
			now := time.Now().Unix()
			record := domain.UpgradePreflight{ID: domain.NewID("preflight"), Request: q, FounderID: plan.FounderID, FounderBindingID: plan.FounderID, FounderGeneration: 1, TargetGeneration: 1, State: "queued", Revision: 1, CreatedAt: now, ExpiresAt: now + 900}
			acknowledged.Store(record.ID, record)
			diagnosticsEnvelope(t, w, record, nil)
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/v1/upgrades/preflight/"):
			saved, ok := acknowledged.Load(strings.TrimPrefix(r.URL.Path, "/v1/upgrades/preflight/"))
			if !ok {
				return nil, errors.New("unexpected observation")
			}
			record := saved.(domain.UpgradePreflight)
			// Hold the first target until both later targets answer.
			if record.Request.TargetID == targets.Targets[0].TargetID {
				select {
				case <-last:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
			} else if completed.Add(1) == 2 {
				close(last)
			}
			diagnosticsEnvelope(t, w, (&upgradePreflightFixture{}).complete(record), nil)
		default:
			return nil, errors.New("unexpected operation")
		}
		return w.Result(), nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	v, err := f.app.upgradeWith(ctx, f.res, []string{"check", "--platform", "linux-amd64", "--via-foundation", "--input", path}, f.catalog, &f.operator)
	if err != nil {
		t.Fatal(err)
	}
	rows := v.(map[string]any)["targets"].([]map[string]any)
	if len(rows) != len(targets.Targets) {
		t.Fatal("missing inventory")
	}
	for i, row := range rows {
		if row["target_id"] != targets.Targets[i].TargetID || row["latest"] != plan.Items[i].Proposal.Release {
			t.Fatalf("target %d out of order", i)
		}
	}
}

func TestUpgradeFollowServerRequiresCurrentAuthorityAndWindow(t *testing.T) {
	for _, test := range []string{"window", "recovery", "manual", "banned", "premarked", "old", "false", "duplicate"} {
		t.Run(test, func(t *testing.T) {
			f := rolloutScenario(t, false, true)
			args := []string{"apply", "--follow-server", "--rollout-window", "4h"}
			switch test {
			case "window":
				args = args[:2]
			case "recovery":
				args = append(args, "--recover-from", f.path)
			case "manual":
				f.authority.Agents[1].Mode = "manual"
			case "banned":
				f.authority.Agents[2].Banned = true
			case "premarked":
				p := f.read(t)
				p.FollowServer = true
				if err := config.Write(f.path, p); err != nil {
					t.Fatal(err)
				}
				args = []string{"apply"}
			case "old":
				f.authority.Version = "0.3.93"
			case "false":
				args[1] = "--follow-server=false"
			case "duplicate":
				args = append(args, "--follow-server")
			}
			if _, err := f.run(args...); err == nil || f.record.ID != "" || f.read(t).State != "planned" {
				t.Fatal("unexpected follow-server submission", f.calls, err)
			}
		})
	}
	f := rolloutFixture(t, true)
	p := f.read(t)
	p.RolloutWindowSeconds, p.FollowServer = 14400, true
	if _, err := rolloutRequest(p); err == nil {
		t.Fatal("worker-only plan followed a nonexistent server")
	}
}

func TestUpgradeFollowServerSupportAndAcceptedJournal(t *testing.T) {
	for _, follow := range []bool{false, true} {
		f := rolloutScenario(t, false, follow)
		v, err := f.app.upgradeWith(context.Background(), f.res, []string{"check", "--platform", "linux-amd64"}, f.catalog, &f.operator)
		if err != nil || v.(map[string]any)["follow_server_supported"] != follow {
			t.Fatal("incorrect capability", err)
		}
		if follow {
			if _, err := f.run("apply", "--rollout-window", "4h", "--follow-server"); err != nil {
				t.Fatal(err)
			}
			if p := f.read(t); p.State != "rollout-accepted" || !p.FollowServer {
				t.Fatal("accepted journal missing follow approval")
			}
		}
	}
}

func TestUpgradeInventoryConcurrencyAndOperatorOrder(t *testing.T) {
	targets := make([]upgrade.Target, 12)
	for i := range targets {
		targets[i] = upgrade.Target{TargetID: "agent_" + strconv.Itoa(i), Role: "agent", Platform: "linux-amd64"}
	}
	var active, peak atomic.Int32
	started := make(chan struct{})
	observed := make([]string, len(targets))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := inspectUpgradeTargets(ctx, targets, func(ctx context.Context, i int) error {
		n := active.Add(1)
		defer active.Add(-1)
		for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
		}
		if i < inventoryConcurrency {
			if n == inventoryConcurrency {
				close(started)
			}
			select {
			case <-started:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		observed[i] = targets[i].TargetID
		return nil
	})
	if err != nil || peak.Load() != inventoryConcurrency || active.Load() != 0 {
		t.Fatal("unexpected concurrency", peak.Load(), err)
	}
	for i, target := range targets {
		if observed[i] != target.TargetID {
			t.Fatal("missing target", i)
		}
	}
	fail := errors.New("unverified")
	if err := inspectUpgradeTargets(ctx, targets, func(ctx context.Context, i int) error {
		if i == 0 {
			return fail
		}
		<-ctx.Done()
		return ctx.Err()
	}); err != fail {
		t.Fatal("lost first failure", err)
	}
	targets[2].SSH.Host = "operator.invalid"
	next := 0
	if err := inspectUpgradeTargets(ctx, targets, func(_ context.Context, i int) error {
		if i != next {
			return fail
		}
		next++
		return nil
	}); err != nil || next != len(targets) {
		t.Fatal("mixed inventory did not stay serial", err)
	}
}

func blockedFollowerCLI(t *testing.T) (*rolloutCLI, string, upgrade.Plan) {
	t.Helper()
	f := rolloutScenario(t, false, true)
	path, prior := previousWorkerRollout(t, f)
	prior.FollowServer = true
	if err := config.Write(path, prior); err != nil {
		t.Fatal(err)
	}
	f.prior.Reason = "The first worker failed before Foundation issued a start lease. Inspect the failed worker."
	for i := range f.prior.Steps {
		step := &f.prior.Steps[i]
		if i > 0 {
			step.ChallengeID = domain.NewID("upgrade") + ".0"
			step.MessageID = domain.NewID("message")
			step.PermitSHA256 = domain.Hash(step.ChallengeID)
		}
		if i == 2 {
			step.State, step.Reason = "failed", "Insufficient backup space before service shutdown (500 MiB available, 3000 MiB budgeted). Free space and request a fresh upgrade."
		} else {
			step.State, step.Reason = "completed", "Final verification passed."
			step.Result = &domain.UpgradeResult{ChallengeID: step.ChallengeID, PermitSHA256: step.PermitSHA256, Version: step.Proposal.Release.Version, Commit: step.Proposal.Release.Commit, BackupSHA256: domain.Hash(step.MessageID), ResumeSafe: true}
		}
	}
	fresh := f.read(t)
	// The failed worker was the second sibling. Its new, independent plan
	// starts at index zero, with a different key and exact original scope.
	fresh.Items = fresh.Items[2:]
	fresh.Items[0].Proposal.Challenge.ID = fresh.ID + ".0"
	targets, err := json.Marshal(upgrade.Targets{Targets: []upgrade.Target{fresh.Items[0].Target}})
	if err != nil {
		t.Fatal(err)
	}
	fresh.TargetsSHA256 = domain.Hash(string(targets))
	if err := config.Write(f.path, fresh); err != nil {
		t.Fatal(err)
	}
	f.authority.Version = prior.Items[0].Proposal.Release.Version
	f.authority.Commit = prior.Items[0].Proposal.Release.Commit
	f.authority.Agents[2].Mode = "manual"
	return f, path, prior
}

func TestUpgradeFollowServerRecoveryUsesParentAndOnlyFailedWorker(t *testing.T) {
	f, path, prior := blockedFollowerCLI(t)
	args := []string{"apply", "--rollout-window", "4h", "--recover-from", path}
	if _, err := f.run(args...); err != nil {
		t.Fatal(err)
	}
	p := f.read(t)
	want := []string{"GET /v1/upgrades/context", "GET /v1/upgrades/rollouts/" + prior.ID, "catalog", "POST /v1/upgrades/rollouts/" + prior.ID + "/recover"}
	if !slices.Equal(f.calls, want) || p.State != "rollout-accepted" || p.FollowServer || p.RecoveryRolloutID != prior.ID || len(p.Items) != 1 || p.Items[0].Target != prior.Items[2].Target || p.BackupRecipient == prior.BackupRecipient {
		t.Fatal("recovery broadened scope or replaced original evidence", f.calls)
	}
	if _, err := f.run(args...); err == nil {
		t.Fatal("replayed follower recovery")
	}
	var original upgrade.Plan
	if err := config.Read(path, &original); err != nil || !original.FollowServer || original.State != "rollout-accepted" || original.ID != prior.ID || verifyUpgradeRecoveryKey(original) != nil {
		t.Fatal("lost original proof", err)
	}
}

func TestUpgradeFollowServerRecoveryRejectsUncertainOrChangedScope(t *testing.T) {
	for _, kind := range []string{"running", "lease", "server", "sibling", "multiple", "result", "reason", "policy", "nonce", "receiver", "release", "manual", "scope", "admission"} {
		t.Run(kind, func(t *testing.T) {
			f, path, prior := blockedFollowerCLI(t)
			fresh := f.read(t)
			switch kind {
			case "running":
				f.prior.State = "running"
			case "lease":
				f.prior.Reason = "Pre-start status uncertain."
			case "server":
				f.prior.Steps[0].Reason = "Final verification pending."
			case "sibling":
				f.prior.Steps[1].Reason = "Mode changed."
			case "multiple":
				f.prior.Steps[1].State = "failed"
				f.prior.Steps[1].Result = nil
				f.prior.Steps[1].Reason = f.prior.Steps[2].Reason
			case "result":
				f.prior.Steps[2].Result = &domain.UpgradeResult{}
			case "reason":
				f.prior.Steps[2].Reason += " altered"
			case "policy":
				fresh.Items[0].Proposal.Challenge.PolicySHA256 = domain.Hash("other")
			case "nonce":
				fresh.Items[0].Proposal.Challenge.Nonce = prior.Items[1].Proposal.Challenge.Nonce
			case "receiver":
				fresh.Items[0].Proposal.Challenge.Generation++
			case "release":
				f.authority.Commit = domain.Hash("changed")[:40]
			case "manual":
				f.authority.Agents[2].Mode = "ai"
			case "scope":
				fresh.Items = append(fresh.Items, prior.Items[1])
			case "admission":
				f.prior.Steps[2].ChallengeID = fresh.Items[0].Proposal.Challenge.ID
			}
			if err := config.Write(f.path, fresh); err != nil {
				t.Fatal(err)
			}
			if _, err := f.run("apply", "--rollout-window", "4h", "--recover-from", path); err == nil || f.record.ID != "" || f.read(t).State != "planned" {
				t.Fatal("unexpected recovery", f.calls, err)
			}
		})
	}
}
