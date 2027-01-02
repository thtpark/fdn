package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/message"
)

func TestWorkerDiscoveryProxySharedPollAndClaim(t *testing.T) {
	platform := runtime.GOOS + "-" + runtime.GOARCH
	release := domain.UpgradeRelease{Version: "0.3.99", Commit: strings.Repeat("b", 40), Platform: platform,
		BundleURL:    "https://github.com/thtpark/fdn/releases/download/v0.3.99/fdn-0.3.99-" + platform + ".zip",
		BundleSHA256: domain.Hash("fixture"), BundleBytes: 555}
	for _, name := range []string{"founder", "manual", "preflight", "queued", "offer"} {
		t.Run(name, func(t *testing.T) {
			_, file, calls := operationCLIFixture(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.RequestURI() {
				case "GET /v1/upgrades/preflight-requests":
					items := []domain.UpgradePreflight{}
					if name == "preflight" {
						items = append(items, domain.UpgradePreflight{ID: "preflight_fixture"})
					}
					diagnosticsEnvelope(t, w, items, nil)
				case "GET /v1/message-requests":
					items := []domain.Message{}
					if name == "queued" {
						items = append(items, domain.Message{ID: "message_fixture", Request: &domain.MessageActionState{Action: domain.MessageAction{Kind: "upgrade"}}})
					}
					diagnosticsEnvelope(t, w, items, nil)
				case "GET /v1/upgrades/current/" + platform:
					diagnosticsEnvelope(t, w, release, nil)
				case "POST /v1/upgrades/claim":
					diagnosticsEnvelope(t, w, domain.UpgradePermit{ActorID: "agent_founder"}, nil)
				default:
					t.Error("unexpected worker route", r.Method, r.URL)
				}
			}, name == "founder")
			var out bytes.Buffer
			a := &app{configFile: file, out: &out}
			r, err := a.loadTransport(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer r.close()
			if r.autonomousWorker {
				t.Fatal("manual or Founder credential reached self-service")
			}
			// The operation fixture authenticates a manual profile. Model the
			// active AI selection for the positive paths on the same proxy.
			if name != "founder" && name != "manual" {
				r.autonomousWorker = true
			}
			if _, err := a.messageWorker(t.Context(), r, []string{"poll"}); err != nil {
				t.Fatal(err)
			}
			var parts [][]byte
			if err := message.UnmarshalPayload(out.Bytes(), &parts); err != nil || len(parts) != 2 {
				t.Fatal("bad poll", err)
			}
			var inbox domain.MessageWorkerReply
			var offer domain.UpgradeRelease
			if err := message.UnmarshalPayload(parts[0], &inbox); err != nil || inbox.Error != nil {
				t.Fatal("inbox", err, inbox.Error)
			}
			if err := message.UnmarshalPayload(parts[1], &offer); err != nil {
				t.Fatal(err)
			}
			want := []string{"/v1/me", "/v1/upgrades/preflight-requests"}
			if name != "preflight" {
				want = append(want, "/v1/message-requests")
			}
			if name == "offer" {
				want = append(want, "/v1/upgrades/current/"+platform)
			}
			var got []string
			for _, call := range calls() {
				if call.method != "GET" || len(call.body) != 0 {
					t.Fatal("poll performed a mutation")
				}
				got = append(got, call.path)
			}
			if !slices.Equal(got, want) || (offer == release) != (name == "offer") || (len(inbox.Messages) == 1) != (name == "queued") ||
				(len(inbox.Preflights) == 1) != (name == "preflight") {
				t.Fatal("discovery did not respect queue order", got, inbox, offer)
			}
			c := domain.UpgradeChallenge{ID: domain.NewID("upgrade") + ".0", TargetID: r.client.Credential.AgentID, Role: "agent", Generation: 1,
				CurrentCommit: strings.Repeat("a", 40), CurrentVersion: "0.3.95", PolicySHA256: domain.Hash("fixture"), Nonce: domain.NewToken(),
				ExpiresAt: time.Now().Unix() + 900, InstanceID: "instance_fixture"}
			req := domain.UpgradeAuthorizationRequest{Command: domain.Command{OperationID: c.ID + ".claim"}, Proposal: domain.UpgradeProposal{Challenge: c, Release: release}}
			claim := func(req domain.UpgradeAuthorizationRequest) error {
				data, err := message.MarshalPayload(req)
				if err != nil {
					t.Fatal(err)
				}
				a.in = bytes.NewReader(data)
				out.Reset()
				_, err = a.messageWorker(t.Context(), r, []string{"claim"})
				return err
			}
			if !r.autonomousWorker {
				if err := claim(req); err == nil || len(calls()) != len(want) {
					t.Fatal("manual/Founder claim escaped local check")
				}
				return
			}
			if name != "offer" {
				return
			}
			for _, edit := range []func(*domain.UpgradeAuthorizationRequest){
				func(q *domain.UpgradeAuthorizationRequest) { q.Proposal.Challenge.TargetID = "other" },
				func(q *domain.UpgradeAuthorizationRequest) { q.Proposal.Challenge.Role = "foundation" },
				func(q *domain.UpgradeAuthorizationRequest) {
					q.Proposal.Release.BundleURL = "https://untrusted.invalid/"
				},
				func(q *domain.UpgradeAuthorizationRequest) { q.Proposal.Reason = "override" },
				func(q *domain.UpgradeAuthorizationRequest) { q.Proposal.BackupRecipient = "override" },
				func(q *domain.UpgradeAuthorizationRequest) { q.OperationID = "different" },
				func(q *domain.UpgradeAuthorizationRequest) { q.ExpectedRevision = 1 },
				func(q *domain.UpgradeAuthorizationRequest) { q.MaintenanceID = "other" },
			} {
				changed := req
				edit(&changed)
				if err := claim(changed); err == nil || len(calls()) != len(want) {
					t.Fatal("authority override reached the remote proxy")
				}
			}
			if err := claim(req); err != nil {
				t.Fatal(err)
			}
			var permit domain.UpgradePermit
			if err := message.UnmarshalPayload(out.Bytes(), &permit); err != nil || permit.ActorID != "agent_founder" {
				t.Fatal("missing permit", err)
			}
			log := calls()
			last := log[len(log)-1]
			var posted domain.UpgradeAuthorizationRequest
			if len(log) != len(want)+1 || last.method != "POST" || last.path != "/v1/upgrades/claim" || json.Unmarshal(last.body, &posted) != nil || posted != req {
				t.Fatal("claim drifted in transit", last.path)
			}
		})
	}
}

func TestWorkerDiscoveryBoundsReconnectAndIdleTraffic(t *testing.T) {
	for range 100 {
		for failures := range 10 {
			delay := workerPollDelay(failures)
			if failures == 0 {
				if delay < 20*time.Second || delay >= 30*time.Second {
					t.Fatal("idle delay", delay)
				}
			} else if delay < 2*time.Second || delay >= 17*time.Second || failures == 1 && delay >= 3*time.Second {
				t.Fatal("reconnect delay", failures, delay)
			}
		}
	}
}

func TestWorkerDiscoveryUncertainSourceOnlyChecksOrdinaryInbox(t *testing.T) {
	n, probe, _ := receiverFixture(t, "agent")
	oldVersion, oldCommit := domain.Version, domain.Commit
	t.Cleanup(func() { domain.Version, domain.Commit = oldVersion, oldCommit })
	domain.Version, domain.Commit = "0.3.90", probe.commit
	probe.partial, probe.version = true, "0.3.92"
	n.Policy.StateDir = t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var checked bool
	n.Mailbox = func(_ context.Context, req domain.MessageWorkerCommand) (domain.MessageWorkerReply, error) {
		if !req.Preflight {
			checked = true
			cancel()
		}
		return domain.MessageWorkerReply{}, nil
	}
	var diagnostics bytes.Buffer
	a := &app{diagnostic: &diagnostics}
	_, err := a.runReceiver(ctx, n, false, func(context.Context) (bool, error) {
		t.Fatal("partial package originated discovery")
		return false, nil
	}, true)
	if !checked || err != context.Canceled || diagnostics.Len() == 0 {
		t.Fatal("partial switch blocked normal delivery", checked, err)
	}
}
