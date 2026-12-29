package cli

import (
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
	"sync"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/backup"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/upgrade"
)

type rolloutCLI struct {
	app       *app
	res       *resources
	catalog   upgrade.Catalog
	path      string
	operator  upgradeOperatorFixture
	calls     []string
	record    domain.UpgradeRollout
	prior     domain.UpgradeRollout
	lostReply bool
	missing   bool
	legacy    bool
	authority *domain.UpgradeContext
}

func (f *rolloutCLI) run(args ...string) (any, error) {
	return f.app.upgradeWith(context.Background(), f.res, append(args, "--input", f.path), f.catalog, &f.operator)
}

func (f *rolloutCLI) read(t *testing.T) upgrade.Plan {
	t.Helper()
	var plan upgrade.Plan
	if err := config.Read(f.path, &plan); err != nil {
		t.Fatal(err)
	}
	return plan
}

// No sockets, SSH, provider, GitHub or native installer. Produce a real routed
// plan, then simulate a dropped acknowledgement after the server accepted it.
func newRolloutCLI(t *testing.T) *rolloutCLI {
	return rolloutFixture(t, false)
}

func rolloutFixture(t *testing.T, recovering bool) *rolloutCLI {
	return rolloutScenario(t, recovering, false)
}

func rolloutScenario(t *testing.T, recovering, follow bool) *rolloutCLI {
	t.Helper()
	root := filepath.Join(t.TempDir(), "private")
	cfg := config.DefaultWorker(root)
	credential := config.Credential{AgentID: domain.NewID("agent")}
	if err := config.Write(cfg.CredentialFile, credential); err != nil {
		t.Fatal(err)
	}
	client := &api.Client{BaseURL: "https://fixture.invalid", Credential: credential, HTTP: &http.Client{}}
	f := &rolloutCLI{app: &app{operation: domain.NewID("op")}, res: &resources{config: cfg, client: client},
		path: filepath.Join(root, "plan.json"), catalog: upgrade.NewCatalog()}
	version := "0.3.3"
	if recovering {
		version = "0.3.92"
	} else if follow {
		version = "0.3.95"
	}
	f.catalog.HTTP.Transport = upgradeHTTPFixture(func(r *http.Request) (*http.Response, error) {
		f.calls = append(f.calls, "catalog")
		body := `{"tag_name":"v0.3.3","target_commitish":"` + strings.Repeat("b", 40) + `","assets":[{"name":"fdn-0.3.3-linux-amd64.zip","browser_download_url":"https://github.com/thtpark/fdn/releases/download/v0.3.3/fdn-0.3.3-linux-amd64.zip","size":12345,"state":"uploaded","digest":"sha256:` + strings.Repeat("c", 64) + `"}]}`
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(strings.ReplaceAll(body, "0.3.3", version)))}, nil
	})
	authority := domain.UpgradeContext{InstanceID: domain.NewID("instance"), Version: "0.3.2", Commit: strings.Repeat("a", 40),
		Agents: []domain.Agent{{ID: credential.AgentID, Founder: true, Active: true, Mode: "manual"}}}
	targets := upgrade.Targets{Targets: []upgrade.Target{
		{Role: "agent", TargetID: domain.NewID("agent"), Platform: "linux-amd64", ViaFoundation: true},
		{Role: "foundation", TargetID: authority.InstanceID, Platform: "linux-amd64", ViaFoundation: true},
	}}
	if recovering {
		targets.Targets[1] = upgrade.Target{Role: "agent", TargetID: domain.NewID("agent"), Platform: "linux-amd64", ViaFoundation: true}
		for _, target := range targets.Targets {
			authority.Agents = append(authority.Agents, domain.Agent{ID: target.TargetID, Active: true, Mode: "manual"})
		}
	} else {
		authority.Agents = append(authority.Agents, domain.Agent{ID: targets.Targets[0].TargetID, Active: true, Mode: "ai"})
	}
	if follow {
		authority.Version = "0.3.94"
		extra := upgrade.Target{Role: "agent", TargetID: domain.NewID("agent"), Platform: "linux-amd64", ViaFoundation: true}
		targets.Targets = append(targets.Targets, extra)
		authority.Agents = append(authority.Agents, domain.Agent{ID: extra.TargetID, Active: true, Mode: "ai"})
	}
	f.authority = &authority
	var mu sync.Mutex
	controls := make(map[string]domain.UpgradePreflight)
	client.HTTP.Transport = upgradeHTTPFixture(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		call := r.Method + " " + r.URL.RequestURI()
		control := controls[strings.TrimPrefix(r.URL.Path, "/v1/upgrades/preflight/")]
		f.calls = append(f.calls, call)
		w := httptest.NewRecorder()
		w.Header().Set("X-Fdn-API-Version", strconv.Itoa(domain.APIVersion))
		switch call {
		case "GET /v1/upgrades/context":
			diagnosticsEnvelope(t, w, authority, nil)
		case "GET /v1/upgrades/server":
			server := authority
			server.Agents = authority.Agents[:1]
			diagnosticsEnvelope(t, w, server, nil)
		case "POST /v1/upgrades/preflight":
			var req domain.UpgradePreflightRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			now := time.Now().Unix()
			control = domain.UpgradePreflight{ID: domain.NewID("preflight"), Request: req, FounderID: credential.AgentID,
				FounderBindingID: credential.AgentID, FounderGeneration: 1, TargetGeneration: 1, State: "queued",
				Revision: 1, CreatedAt: now, ExpiresAt: now + 900}
			controls[control.ID] = control
			diagnosticsEnvelope(t, w, control, nil)
		case "GET /v1/upgrades/preflight/" + control.ID:
			reply := (&upgradePreflightFixture{}).complete(control)
			if follow {
				reply.Result.Challenge.CurrentVersion = authority.Version
			}
			if recovering {
				// A valid opaque nonce can contain the letters "ssh".
				challenge := reply.Result.Challenge
				challenge.Nonce = "ssh" + challenge.Nonce[3:]
			}
			diagnosticsEnvelope(t, w, reply, nil)
		case "GET /v1/upgrades/rollouts/" + f.prior.ID:
			diagnosticsEnvelope(t, w, f.prior, nil)
		case "POST /v1/upgrades/rollouts", "POST /v1/upgrades/rollouts/" + f.prior.ID + "/recover":
			plan := f.read(t)
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatal(err)
			}
			// Match actual operator data. The strict decoder below also rejects
			// unknown fields at any depth, including nested SSH configuration.
			raw := string(body)
			if strings.Contains(raw, root) || strings.Contains(raw, `"ssh":`) ||
				strings.Contains(raw, "ssh://") || strings.Contains(raw, "AGE-SECRET-KEY-") {
				t.Fatal("request exposed local files or operator information")
			}
			var req domain.UpgradeRolloutRequest
			if err := config.Decode(body, &req); err != nil {
				t.Fatal(err)
			}
			role, operation, route := "foundation", plan.ID+".rollout", "POST /v1/upgrades/rollouts"
			count, wantFollow := len(targets.Targets), follow
			if recovering || follow && f.prior.ID != "" {
				role, operation, route = "agent", plan.ID+".recover."+f.prior.ID, route+"/"+f.prior.ID+"/recover"
				if follow {
					count, wantFollow = 1, false
				}
			} else if follow {
				operation = plan.ID + ".follow"
			}
			if call != route || plan.RecoveryRolloutID != f.prior.ID || plan.State != "rollout-submitting" || req.ID != plan.ID || req.OperationID != operation ||
				plan.RolloutWindowSeconds != 14400 || req.WindowSeconds != plan.RolloutWindowSeconds ||
				plan.FollowServer != wantFollow || len(req.Proposals) != count || len(req.PreflightIDs) != count || req.Proposals[0].Challenge.Role != role {
				t.Fatal("batch did not match the durable journal")
			}
			f.record = domain.UpgradeRollout{ID: req.ID, FounderID: plan.FounderID, State: "running",
				WindowSeconds: req.WindowSeconds, CreatedAt: 100, ExpiresAt: 100 + req.WindowSeconds}
			for i, p := range req.Proposals {
				if p != plan.Items[i].Proposal || req.PreflightIDs[i] != plan.Items[i].PreflightID {
					t.Fatal("changed approval or preflight")
				}
				f.record.Steps = append(f.record.Steps, domain.UpgradeRolloutStep{Proposal: p, State: "waiting"})
			}
			first := &f.record.Steps[0]
			first.State, first.ChallengeID = "queued", first.Proposal.Challenge.ID
			first.PermitSHA256, first.MessageID = domain.Hash("permit"), domain.NewID("message")
			if f.lostReply {
				return nil, errors.New("lost acknowledgement")
			}
			diagnosticsEnvelope(t, w, f.record, nil)
		case "GET /v1/upgrades/rollouts/" + f.record.ID:
			if f.missing {
				diagnosticsEnvelope(t, w, nil, domain.Fail(domain.NotFound, "unconfirmed"))
			} else {
				diagnosticsEnvelope(t, w, f.record, nil)
			}
		default:
			if !f.legacy {
				t.Fatalf("unexpected action %s", call)
			}
			switch call {
			case "POST /v1/upgrades/maintenance":
				diagnosticsEnvelope(t, w, domain.UpgradeMaintenance{ID: f.read(t).ID, State: "paused"}, nil)
			case "POST /v1/upgrades/authorize":
				var req domain.UpgradeAuthorizationRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Fatal(err)
				}
				diagnosticsEnvelope(t, w, domain.UpgradePermit{Proposal: req.Proposal}, nil)
			case "POST /v1/messages":
				diagnosticsEnvelope(t, w, domain.Message{ID: domain.NewID("message"), Request: &domain.MessageActionState{State: "queued"}}, nil)
			default:
				t.Fatalf("unexpected legacy action %s", call)
			}
		}
		return w.Result(), nil
	})
	if _, err := f.app.planUpgradeViaFoundation(context.Background(), f.res, authority, targets, f.path, f.catalog, &f.operator); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if len(f.operator.calls) != 0 {
			t.Error("rollout contacted an operator", f.operator.calls)
		}
	})
	f.calls = nil
	return f
}

func TestUpgradeAutomaticServerDrain(t *testing.T) {
	f := automaticCLI(t)
	server := f.res.client.HTTP.Transport
	f.res.client.HTTP.Transport = upgradeHTTPFixture(func(r *http.Request) (*http.Response, error) {
		res, err := server.RoundTrip(r)
		if err != nil || r.Method != "POST" || r.URL.Path != "/v1/upgrades/rollouts" {
			return res, err
		}
		res.Body.Close()
		f.record.Steps[0] = domain.UpgradeRolloutStep{Proposal: f.record.Steps[0].Proposal, State: "waiting"}
		w := httptest.NewRecorder()
		w.Header().Set("X-Fdn-API-Version", strconv.Itoa(domain.APIVersion))
		diagnosticsEnvelope(t, w, f.record, nil)
		return w.Result(), nil
	})
	if _, err := f.run("apply", "--rollout-window", "4h", "--automatic-workers"); err != nil {
		t.Fatal("rejected approval awaiting quiescence", err)
	}
	p := f.read(t)
	if p.State != "rollout-accepted" {
		t.Fatal("waiting approval was not retained")
	}
	for _, state := range []string{"running", "blocked"} {
		f.record.State = state
		if state == "blocked" {
			f.record.Steps[0].State = "blocked"
		}
		f.calls = nil
		if _, err := f.run("status"); err != nil || !slices.Equal(f.calls, []string{"GET /v1/upgrades/rollouts/" + p.ID}) {
			t.Fatal("drain status lost read-only access", state, f.calls, err)
		}
		for _, change := range []string{"legacy", "worker", "multiple", "mismatch", "preflight", "completed", "proposal", "challenge", "message", "permit", "result"} {
			plan, record := p, f.record
			plan.Items, record.Steps = slices.Clone(p.Items), slices.Clone(f.record.Steps)
			step := &record.Steps[0]
			switch change {
			case "legacy":
				plan.AutomaticWorkers, plan.WorkerReleases = false, nil
			case "worker":
				step.Proposal.Challenge.Role = "agent"
				plan.Items[0].Proposal = step.Proposal
			case "multiple":
				plan.Items = append(plan.Items, p.Items[0])
				record.Steps = append(record.Steps, *step)
			case "mismatch":
				record.State = map[string]string{"running": "blocked", "blocked": "running"}[state]
			case "preflight":
				step.State = "preflight"
			case "completed":
				record.State = "completed"
			case "proposal":
				step.Proposal.Challenge.Nonce = domain.NewToken()
			case "challenge":
				step.ChallengeID = step.Proposal.Challenge.ID
			case "message":
				step.MessageID = domain.NewID("message")
			case "permit":
				step.PermitSHA256 = domain.Hash("permit")
			case "result":
				step.Result = &domain.UpgradeResult{}
			}
			if err := validateRolloutRecord(plan, record); err == nil {
				t.Fatal("accepted inconsistent server drain", state, change)
			}
		}
	}
}

func TestFounderUpgradeRolloutDisconnectUsesOneApprovalAndReadOnlyStatus(t *testing.T) {
	for _, lost := range []bool{true, false} {
		t.Run("lost-reply-"+strconv.FormatBool(lost), func(t *testing.T) {
			f := newRolloutCLI(t)
			f.lostReply = lost
			value, err := f.run("apply", "--rollout-window", "4h")
			plan := f.read(t)
			if lost {
				if err == nil || !strings.Contains(err.Error(), "upgrade status") || domain.AsFault(err).Retryable || plan.State != "rollout-submitting" {
					t.Fatal("uncertain delivery did not retain a nonretryable intent", err)
				}
			} else if err != nil || value.(map[string]any)["executed"] != false || plan.State != "rollout-accepted" {
				t.Fatal("queued was not distinguished from installed", err)
			}
			if !slices.Equal(f.calls, []string{"GET /v1/upgrades/context", "catalog", "POST /v1/upgrades/rollouts"}) {
				t.Fatal("non-atomic dispatch", f.calls)
			}
			f.calls = nil
			if lost {
				f.missing = true
				_, err = f.run("status")
				if domain.AsFault(err).Code != domain.NotFound || !strings.Contains(err.Error(), "Do not resubmit") ||
					!slices.Equal(f.calls, []string{"GET /v1/upgrades/rollouts/" + plan.ID}) || f.read(t).State != plan.State {
					t.Fatal("uncertain record must remain read-only", err, f.calls)
				}
				f.missing, f.calls = false, nil
			}
			for _, args := range [][]string{{"apply"}, {"apply", "--rollout-window", "4h"}, {"status", "--operator"}} {
				if _, err := f.run(args...); err == nil {
					t.Fatal("replayed submission or switched to operator route")
				}
			}
			if !slices.Equal(f.calls, []string{"GET /v1/upgrades/context", "GET /v1/upgrades/context"}) {
				t.Fatal("unexpected mutation after submission", f.calls)
			}
			f.calls = nil
			if err := os.Rename(plan.RecoveryKey, plan.RecoveryKey+".offline"); err != nil {
				t.Fatal(err)
			}
			f.record.Steps[1].State = "unexpected"
			if _, err := f.run("status"); err == nil {
				t.Fatal("unsupported rollout state accepted")
			}
			f.calls = nil
			f.record.State = "completed"
			for i := range f.record.Steps {
				s := &f.record.Steps[i]
				s.State = "completed"
				if i > 0 {
					s.ChallengeID, s.PermitSHA256, s.MessageID = domain.NewID("upgrade"), domain.Hash("later"), domain.NewID("message")
				}
				s.Result = &domain.UpgradeResult{ChallengeID: s.ChallengeID, PermitSHA256: s.PermitSHA256, Version: s.Proposal.Release.Version,
					Commit: s.Proposal.Release.Commit, BackupSHA256: domain.Hash(s.MessageID), ResumeSafe: true}
			}
			got, err := f.run("status")
			if err != nil || got.(map[string]any)["rollout"].(domain.UpgradeRollout).State != "completed" ||
				!slices.Equal(f.calls, []string{"GET /v1/upgrades/rollouts/" + plan.ID}) || f.read(t).State != plan.State {
				t.Fatal("status dispatched work or failed to read the exact rollout", err, f.calls)
			}
			f.record.Steps[0].Result.ResumeSafe = false
			if _, err := f.run("status"); err == nil {
				t.Fatal("unverified predecessor accepted")
			}
			f.record.Steps[0].Result.ResumeSafe = true
			f.record.Steps[1].Result.BackupSHA256 = ""
			if _, err := f.run("status"); err == nil {
				t.Fatal("incomplete receipt was called verified")
			}
			f.record.Steps[1].Result = nil
			f.record.State = "blocked"
			if _, err := f.run("status"); err != nil {
				t.Fatal("blocked sequence lost its inspection path", err)
			}
			f.record.Steps[1].Proposal.Release.Commit = strings.Repeat("e", 40)
			if _, err := f.run("status"); err == nil {
				t.Fatal("changed proposal accepted")
			}
		})
	}
}

func TestFounderUpgradeRolloutRefusesChangedPlans(t *testing.T) {
	for _, change := range []string{"key", "recipient", "release", "role", "operator", "control", "target", "source", "issuer", "v1", "fingerprint", "permit"} {
		t.Run(change, func(t *testing.T) {
			f := newRolloutCLI(t)
			p := f.read(t)
			switch change {
			case "key":
				if err := os.Rename(p.RecoveryKey, p.RecoveryKey+".original"); err != nil {
					t.Fatal(err)
				}
				if _, err := backup.Keygen(p.RecoveryKey); err != nil {
					t.Fatal(err)
				}
			case "recipient":
				p.Items[1].Proposal.BackupRecipient = "unrelated"
			case "release":
				p.Items[1].Proposal.Release.BundleSHA256 = strings.Repeat("d", 64)
			case "role":
				p.Items[0].Target.Role = "agent"
			case "operator":
				p.Items[1].Target.ViaFoundation = false
				p.Items[1].Target.SSH.Host = "operator.invalid"
			case "control":
				p.Items[1].PreflightID = p.Items[0].PreflightID
			case "target":
				p.Items[1].Proposal.Challenge.TargetID = "agent_another"
			case "source":
				p.Items[0].Proposal.Challenge.CurrentCommit = strings.Repeat("d", 40)
			case "issuer":
				p.FounderID = "agent_someoneelse"
			case "v1":
				p.Version = 1
			case "fingerprint":
				p.TargetsSHA256 = domain.Hash("unrelated")
			case "permit":
				p.Items[0].Permit = &domain.UpgradePermit{}
			}
			if err := config.Write(f.path, p); err != nil {
				t.Fatal(err)
			}
			if _, err := f.run("apply", "--rollout-window", "4h"); err == nil || f.read(t).State != "planned" || f.record.ID != "" {
				t.Fatal("changed approval was dispatched", err)
			}
		})
	}
}

func TestFounderUpgradeRolloutOmittedWindowUsesOriginalWorkflow(t *testing.T) {
	f := newRolloutCLI(t)
	f.legacy = true
	if _, err := f.run("apply"); err != nil {
		t.Fatal(err)
	}
	want := []string{"GET /v1/upgrades/context", "POST /v1/upgrades/maintenance", "POST /v1/upgrades/authorize",
		"POST /v1/upgrades/authorize", "POST /v1/messages", "POST /v1/messages"}
	plan := f.read(t)
	if !slices.Equal(want, f.calls) || plan.State != "queued" || plan.RolloutWindowSeconds != 0 || plan.Items[1].MessageID == "" {
		t.Fatal("immediate authorization changed without opt-in", f.calls)
	}
}

func TestFounderUpgradeRolloutWindowRejectsInvalidInputWithoutLegacyFallback(t *testing.T) {
	f := newRolloutCLI(t)
	for _, args := range [][]string{{""}, {"0"}, {"14m59s"}, {"24h1s"}, {"1h1ms"}, {"1h", "--rollout-window", "2h"}} {
		if _, err := f.run(append([]string{"apply", "--rollout-window"}, args...)...); domain.AsFault(err).Code != domain.Invalid {
			t.Fatal("unexpected window accepted", args, err)
		}
	}
	if f.read(t).State != "planned" || f.record.ID != "" {
		t.Fatal("invalid window caused a submission")
	}
}
