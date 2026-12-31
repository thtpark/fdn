package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/upgrade"
)

func automaticCLI(t *testing.T) *rolloutCLI {
	t.Helper()
	f := rolloutScenario(t, false, true)
	target := f.read(t).Items[0].Target
	f.path += ".automatic"
	f.app.operation = domain.NewID("op")
	if err := config.Write(f.path+".targets", upgrade.Targets{Targets: []upgrade.Target{target}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.upgradeWith(context.Background(), f.res, []string{"plan", "--input", f.path + ".targets", "--output", f.path}, f.catalog, &f.operator); err != nil {
		t.Fatal(err)
	}
	original := f.read(t)
	primary := original.Items[0].Proposal
	if original.AutomaticWorkers || original.WorkerReleases != nil || len(original.Items) != 1 ||
		!slices.Equal(f.calls, []string{"GET /v1/upgrades/server", "POST /v1/upgrades/preflight", "GET /v1/upgrades/preflight/" + original.Items[0].PreflightID, "catalog"}) {
		t.Fatal("planning queried workers or recorded an approval", f.calls)
	}
	f.calls = nil
	f.catalog.HTTP.Transport = upgradeHTTPFixture(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.URL.Path != "/repos/thtpark/fdn/releases/tags/v"+primary.Release.Version {
			t.Fatal("approval must query the exact published tag")
		}
		f.calls = append(f.calls, "catalog")
		var assets []map[string]any
		for i, platform := range []string{"linux-amd64", "linux-arm64", "darwin-arm64"} {
			name := "fdn-" + primary.Release.Version + "-" + platform + ".zip"
			assets = append(assets, map[string]any{
				"name": name, "browser_download_url": "https://github.com/thtpark/fdn/releases/download/v" + primary.Release.Version + "/" + name,
				"digest": "sha256:" + strings.Repeat([]string{"c", "d", "e"}[i], 64), "size": primary.Release.BundleBytes + int64(i), "state": "uploaded",
			})
		}
		commit := primary.Release.Commit
		if f.missing && len(f.calls) == 4 {
			commit = strings.Repeat("f", 40)
		}
		body, _ := json.Marshal(map[string]any{"tag_name": "v" + primary.Release.Version, "target_commitish": commit, "assets": assets})
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	})
	previous := f.res.client.HTTP.Transport
	f.res.client.HTTP.Transport = upgradeHTTPFixture(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.URL.Path != "/v1/upgrades/rollouts" {
			return previous.RoundTrip(r)
		}
		f.calls = append(f.calls, "approval")
		p := f.read(t)
		body, err := io.ReadAll(r.Body)
		var req domain.UpgradeRolloutRequest
		if err != nil || config.Decode(body, &req) != nil || strings.Contains(string(body), "AGE-SECRET-KEY-") ||
			p.State != "rollout-submitting" || !p.AutomaticWorkers || p.FollowServer || p.RecoveryRolloutID != "" ||
			p.BackupRecipient != original.BackupRecipient || p.RecoveryKey != original.RecoveryKey || verifyUpgradeRecoveryKey(p) != nil ||
			req.ID != original.ID || req.OperationID != req.ID+".automatic" || req.WindowSeconds != 14400 ||
			len(req.Proposals) != 3 || len(p.WorkerReleases) != 3 || len(p.Items) != 1 || req.Proposals[0] != primary ||
			!slices.Equal(req.PreflightIDs, []string{original.Items[0].PreflightID}) {
			t.Fatal("automatic approval was not saved and bound to the only server preflight")
		}
		for i, platform := range []string{"linux-amd64", "linux-arm64", "darwin-arm64"} {
			pkg := p.WorkerReleases[i]
			expected := primary
			expected.Release = pkg
			if pkg.Version != primary.Release.Version || pkg.Commit != primary.Release.Commit || pkg.Platform != platform ||
				pkg.BundleBytes != primary.Release.BundleBytes+int64(i) || req.Proposals[i] != expected {
				t.Fatal("package was not the exact server proposal with the corresponding official release", i)
			}
		}
		f.record = domain.UpgradeRollout{ID: p.ID, FounderID: p.FounderID, State: "running", WindowSeconds: 14400,
			CreatedAt: 100, ExpiresAt: 14500, Steps: []domain.UpgradeRolloutStep{{Proposal: primary, State: "queued",
				ChallengeID: primary.Challenge.ID, PermitSHA256: domain.Hash("server"), MessageID: domain.NewID("message")}}}
		if f.lostReply {
			return nil, errors.New("lost reply")
		}
		w := httptest.NewRecorder()
		w.Header().Set("X-Fdn-API-Version", strconv.Itoa(domain.APIVersion))
		diagnosticsEnvelope(t, w, f.record, nil)
		return w.Result(), nil
	})
	return f
}

func TestUpgradeAutomaticWorkersOneServerAndReadOnlyStatus(t *testing.T) {
	for _, lost := range []bool{false, true} {
		f := automaticCLI(t)
		f.lostReply = lost
		args := []string{"apply", "--rollout-window", "4h", "--automatic-workers"}
		_, err := f.run(args...)
		plan := f.read(t)
		if lost && (err == nil || plan.State != "rollout-submitting") || !lost && (err != nil || plan.State != "rollout-accepted") ||
			!slices.Equal(f.calls, []string{"GET /v1/upgrades/server", "catalog", "catalog", "catalog", "approval"}) {
			t.Fatal("inconsistent approval", f.calls, err)
		}
		f.calls = nil
		if _, err := f.run(args...); err == nil || !slices.Equal(f.calls, []string{"GET /v1/upgrades/server"}) {
			t.Fatal("replayed an automatic approval", f.calls)
		}
		f.calls = nil
		if _, err := f.run("status"); err != nil || !slices.Equal(f.calls, []string{"GET /v1/upgrades/rollouts/" + plan.ID}) {
			t.Fatal("status did not inspect only the original server request", f.calls, err)
		}
		f.record.Steps = append(f.record.Steps, f.record.Steps[0])
		if _, err := f.run("status"); err == nil {
			t.Fatal("accepted a worker as an extra installation step")
		}
		plan.WorkerReleases[2].Commit = strings.Repeat("f", 40)
		if _, err := rolloutRequest(plan); err == nil {
			t.Fatal("accepted mismatched retained worker sources")
		}
	}
}

func TestUpgradeAutomaticWorkersRejectsUnapprovedScope(t *testing.T) {
	for _, which := range []string{"window", "recovery", "follow", "duplicate", "disabled", "old", "manual", "preloaded", "mixed-commit", "multi"} {
		t.Run(which, func(t *testing.T) {
			f := automaticCLI(t)
			args := []string{"apply", "--automatic-workers", "--rollout-window", "4h"}
			switch which {
			case "window":
				args = args[:2]
			case "recovery":
				args = append(args, "--recover-from", f.path)
			case "follow":
				args = append(args, "--follow-server")
			case "duplicate":
				args = append(args, "--automatic-workers")
			case "disabled":
				args[1] = "--automatic-workers=false"
			case "old":
				f.authority.Version = "0.3.93"
			case "manual":
				f.authority.Agents[0].Mode = "ai"
			case "preloaded":
				p := f.read(t)
				p.WorkerReleases = []domain.UpgradeRelease{p.Items[0].Proposal.Release}
				if err := config.Write(f.path, p); err != nil {
					t.Fatal(err)
				}
			case "mixed-commit":
				f.missing = true
			case "multi":
				f = rolloutScenario(t, false, true)
			}
			if _, err := f.run(args...); err == nil || f.record.ID != "" || f.read(t).State != "planned" {
				t.Fatal("escaped automatic approval boundaries", f.calls, err)
			}
		})
	}
}

func TestUpgradeFleetCountsOneSnapshot(t *testing.T) {
	f := rolloutScenario(t, false, true)
	var rows []domain.ActivitySummary
	calls := 0
	f.res.client.HTTP.Transport = upgradeHTTPFixture(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != "GET" || r.URL.Path != "/v1/upgrades/fleet" {
			t.Fatal("fleet requested another resource", r.Method, r.URL.Path)
		}
		w := httptest.NewRecorder()
		w.Header().Set("X-Fdn-API-Version", strconv.Itoa(domain.APIVersion))
		diagnosticsEnvelope(t, w, rows, nil)
		return w.Result(), nil
	})
	check := func(want map[string]int) {
		t.Helper()
		calls = 0
		v, err := f.app.upgradeWith(context.Background(), f.res, []string{"fleet"}, f.catalog, &f.operator)
		if calls != 1 || len(f.calls) != 0 || want == nil && err == nil || want != nil && (err != nil || !maps.Equal(v.(map[string]int), want)) {
			t.Fatal("inconsistent fleet snapshot", err, calls, v)
		}
	}
	want := map[string]int{"current": 0, "waiting": 0, "updating": 0, "verified": 0, "blocked": 0, "manual": 0, "total": 0}
	check(want)
	for i := range 120 {
		state := []string{"current", "waiting", "updating", "verified", "blocked", "manual"}[i%6]
		rows = append(rows, domain.ActivitySummary{State: state, ContextKey: domain.NewID("agent"), Text: "private name"})
		want["total"]++
		want[state]++
	}
	check(want)
	const shortage = "Insufficient backup space before service shutdown (100 MiB available, 200 MiB budgeted). Free space and request a fresh upgrade."
	rows[4].Text = shortage
	calls = 0
	res, err := f.app.upgradeWith(context.Background(), f.res, []string{"fleet", "--details"}, f.catalog, &f.operator)
	observations, ok := res.([]domain.ActivitySummary)
	if err != nil || !ok || calls != 1 || len(observations) != len(rows) || observations[4] != rows[4] || observations[0].Text != "" || observations[10].Text != "" || observations[1].ContextKey != rows[1].ContextKey {
		t.Fatal("unexpected detailed snapshot", err)
	}
	rows[0].State = "total"
	check(nil)
	rows[0] = rows[1]
	check(nil)
	calls = 0
	for _, args := range [][]string{{"fleet", "--input", f.path}, {"fleet", "other"}, {"fleet", "--automatic-workers"}} {
		_, err := f.app.upgradeWith(context.Background(), f.res, args, f.catalog, &f.operator)
		if err == nil || domain.AsFault(err).Code != domain.Invalid || calls != 0 {
			t.Fatal("fleet accepted a target override or an installation flag", args, calls, err)
		}
	}
}

func TestUpgradeAutomaticWorkersOfflineHelp(t *testing.T) {
	for command, phrase := range map[string]string{"apply": "--automatic-workers", "fleet": "worker update counts"} {
		envelope, code := invoke(t, "agent", []string{"--config", "missing-worker-config.json", "upgrade", command, "--help"}, nil)
		var help struct{ Command, Usage string }
		if code != 0 || !envelope.OK || json.Unmarshal(envelope.Data, &help) != nil ||
			help.Command != "upgrade "+command || !strings.Contains(help.Usage, phrase) {
			t.Fatal("upgrade help unavailable offline", command, envelope.Error)
		}
	}
}

func TestUpgradeAutomaticWorkersCompactDiscoveryAndLegacyFallback(t *testing.T) {
	f := rolloutScenario(t, false, true)
	check := func(supported bool, calls ...string) {
		t.Helper()
		f.calls = nil
		got, err := f.app.upgradeWith(context.Background(), f.res, []string{"check", "--platform", "linux-amd64"}, f.catalog, &f.operator)
		if err != nil || got.(map[string]any)["autonomous_workers_supported"] != supported || !slices.Equal(f.calls, calls) {
			t.Fatal("unexpected discovery path or compatibility", f.calls, err)
		}
	}
	check(true, "GET /v1/upgrades/server", "catalog")
	f.authority.Version = "0.3.93"
	previous := f.res.client.HTTP.Transport
	f.res.client.HTTP.Transport = upgradeHTTPFixture(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.URL.Path != "/v1/upgrades/server" {
			return previous.RoundTrip(r)
		}
		f.calls = append(f.calls, "legacy")
		w := httptest.NewRecorder()
		w.Header().Set("X-Fdn-API-Version", strconv.Itoa(domain.APIVersion))
		diagnosticsEnvelope(t, w, nil, domain.Fail(domain.NotFound, "unknown message operation"))
		return w.Result(), nil
	})
	check(false, "legacy", "GET /v1/upgrades/context", "catalog")
	f.calls = nil
	if _, err := upgradeAuthority(context.Background(), f.res.client, true, true); err == nil || !slices.Equal(f.calls, []string{"legacy"}) {
		t.Fatal("automatic approval silently fell back to legacy context")
	}
}
