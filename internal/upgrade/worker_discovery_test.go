package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/message"
	"github.com/thtpark/fdn/internal/process"
)

type discoveryRunner struct {
	t                               *testing.T
	n                               *Native
	rec                             *nativeRecorder
	signer                          []byte
	recipient                       string
	offer                           domain.UpgradeRelease
	inbox                           domain.MessageWorkerReply
	claims                          []domain.UpgradeAuthorizationRequest
	states                          []string
	polls, reads, statuses          int
	deliver, loseReply, wrongPermit bool
	pending, reports                int
	fence, stopped                  bool
	mode                            string
}

func discoveryFixture(t *testing.T) *discoveryRunner {
	t.Helper()
	n, rec, signer, key := nativeFixture(t)
	rec.clearFence = true
	r := &discoveryRunner{t: t, n: n, rec: rec, signer: signer, recipient: key.Recipient().String(), offer: rec.release, mode: "ai"}
	n.Runner, n.Mailbox = r, r.mailbox
	return r
}

func (r *discoveryRunner) step() (bool, error) {
	return r.n.workerStep(r.t.Context(), "0.3.2", strings.Repeat("b", 40))
}

func (r *discoveryRunner) Run(ctx context.Context, spec process.Spec) error {
	t := r.t
	t.Helper()
	args := strings.Join(spec.Args, " ")
	switch {
	case strings.HasSuffix(args, "work status") && r.mode != "paused":
		r.statuses++
		return json.NewEncoder(spec.Stdout).Encode(map[string]any{"ok": true, "data": map[string]any{
			"daemon_running": !r.stopped,
			"work":           map[string]any{"mode": r.mode, "pending_reports": r.reports},
			"session_fence":  map[string]any{"active": r.fence}, "pending_invocations": make([]string, r.pending),
		}})
	case strings.Contains(args, "message-worker"):
		if _, ok := ctx.Deadline(); !ok || spec.Path != filepath.Join(r.n.Policy.BinaryDir, "agent-cli") ||
			!slices.Equal(spec.Args[:3], []string{"--config", r.n.Policy.ConfigFile, "message-worker"}) || len(spec.Args) != 4 {
			t.Fatal("discovery escaped its bounded local agent proxy", spec)
		}
		data, err := io.ReadAll(spec.Stdin)
		if err != nil {
			t.Fatal(err)
		}
		switch spec.Args[3] {
		case "poll":
			r.polls++
			if len(data) != 0 {
				t.Fatal("read-only poll sent a body")
			}
			out, err := EncodeWorkerPoll(r.inbox, r.offer)
			if err != nil {
				t.Fatal(err)
			}
			_, err = spec.Stdout.Write(out)
			return err
		case "claim":
			var req domain.UpgradeAuthorizationRequest
			if err := message.UnmarshalPayload(data, &req); err != nil {
				t.Fatal(err)
			}
			c := req.Proposal.Challenge
			if err := ValidateWorkerClaim(req, r.n.Policy.TargetID); err != nil || req.Proposal.Release != r.offer {
				t.Fatal("non-exact claim", req, err)
			}
			var durable domain.UpgradeChallenge
			if err := config.Read(filepath.Join(r.n.Policy.StateDir, c.ID, "challenge.json"), &durable); err != nil || c != durable {
				t.Fatal("claim did not originate in durable native planning", err)
			}
			r.claims = append(r.claims, req)
			permit := domain.UpgradePermit{Proposal: req.Proposal, ActorID: "agent_founder", ActorGeneration: 1,
				IssuedAt: r.n.Now().Unix(), ExpiresAt: r.n.Now().Unix() + 900}
			permit.Proposal.BackupRecipient, permit.Proposal.Reason = r.recipient, "Approved server release"
			if r.wrongPermit {
				permit.Proposal.Challenge.Nonce = domain.NewToken()
			}
			permit.Signature, err = SignPermit(permit, r.signer)
			if err != nil {
				t.Fatal(err)
			}
			if r.deliver {
				r.mode = "paused"
				r.inbox.Messages = []domain.Message{{ID: "message_self_claim", SenderID: permit.ActorID, RecipientID: r.n.Policy.TargetID, Revision: 1,
					Request: &domain.MessageActionState{State: "queued", Action: domain.MessageAction{Kind: "upgrade", Upgrade: &permit}}}}
			}
			if r.loseReply {
				return errors.New("fixture disconnected after claim")
			}
			out, err := message.MarshalPayload(permit)
			if err != nil {
				t.Fatal(err)
			}
			_, err = spec.Stdout.Write(out)
			return err
		default:
			t.Fatal("unexpected maintenance subcommand", spec.Args)
		}
	}
	return r.rec.Run(ctx, spec)
}

func (r *discoveryRunner) mailbox(_ context.Context, req domain.MessageWorkerCommand) (domain.MessageWorkerReply, error) {
	if req.Report == nil {
		r.reads++
		return r.inbox, nil
	}
	if len(r.inbox.Messages) != 1 {
		r.t.Fatal("reported without the private request")
	}
	m := r.inbox.Messages[0]
	if req.MessageID != m.ID || req.Report.ExpectedRevision != m.Revision {
		r.t.Fatal("wrong durable request")
	}
	m.Revision++
	m.Request.State, m.Request.UpgradeResult = req.Report.State, req.Report.UpgradeResult
	r.states = append(r.states, m.Request.State)
	r.inbox.Messages[0] = m
	if m.Request.State == "completed" || m.Request.State == "failed" {
		r.inbox.Messages = nil
	}
	return domain.MessageWorkerReply{Message: &m}, nil
}

func TestWorkerDiscoveryUsesOnlyQueuedNativeRequest(t *testing.T) {
	for _, name := range []string{"immediate", "lost-claim-ack", "failed-install", "permit-without-message", "changed-permit"} {
		t.Run(name, func(t *testing.T) {
			r := discoveryFixture(t)
			r.deliver = name != "permit-without-message" && name != "changed-permit"
			r.loseReply = name == "lost-claim-ack"
			r.wrongPermit = name == "changed-permit"
			r.rec.failApply = name == "failed-install"
			handled, err := r.step()
			if r.loseReply {
				if err == nil || len(r.states) != 0 || r.rec.newSource {
					t.Fatal("ambiguous claim started installation")
				}
				handled, err = r.step()
			}
			if len(r.claims) != 1 {
				t.Fatal("claim count", len(r.claims))
			}
			if !r.deliver {
				if len(r.states) != 0 || r.rec.newSource || (err != nil) != r.wrongPermit || handled == r.wrongPermit {
					t.Fatal("the claim reply was treated as a request", handled, err)
				}
				if r.wrongPermit && r.reads != 0 {
					t.Fatal("accepted another challenge's permit")
				}
				return
			}
			final := "completed"
			if r.rec.failApply {
				final = "failed"
			}
			if !handled || (err != nil) != r.rec.failApply || !slices.Equal(r.states, []string{"accepted", "executing", final}) ||
				r.rec.newSource == r.rec.failApply {
				t.Fatal("private request lifecycle", r.states, handled, err)
			}
			r.mode = "ai"
			n := len(r.rec.calls)
			if handled, err := r.step(); err != nil || handled || len(r.claims) != 1 || len(r.rec.calls) != n {
				t.Fatal("a stale offer repeated a decided request", handled, err)
			}
		})
	}
}

func TestWorkerDiscoveryPreservesWorkAndInboxPriority(t *testing.T) {
	for _, name := range []string{"none", "older", "same", "foreign-platform", "invalid-url", "pending", "reports", "fence", "manual", "stopped", "work-locked", "retained", "queued", "preflight"} {
		t.Run(name, func(t *testing.T) {
			r := discoveryFixture(t)
			wantErr := false
			version := "0.3.2"
			switch name {
			case "none":
				r.offer = domain.UpgradeRelease{}
			case "older":
				version = "1.2.3"
			case "same":
				version = r.offer.Version
			case "foreign-platform":
				platform := "linux-arm64"
				if platform == runtime.GOOS+"-"+runtime.GOARCH {
					platform = "linux-amd64"
				}
				r.offer, _ = fixtureBundle(t, platform, nil)
			case "invalid-url":
				r.offer.BundleURL = "https://untrusted.invalid/release"
				wantErr = true
			case "pending":
				r.pending = 1
			case "reports":
				r.reports = 1
			case "manual":
				r.mode = "manual"
			case "stopped":
				r.stopped = true
			case "fence":
				r.fence = true
			case "work-locked":
				lock, err := r.n.lockApplication()
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
			case "retained":
				if err := config.Write(filepath.Join(r.n.Policy.StateDir, "message-inflight.json"), nativeMessageProgress{}); err != nil {
					t.Fatal(err)
				}
				wantErr = true
			case "queued":
				r.inbox.Messages = []domain.Message{{ID: "message_pending", Request: &domain.MessageActionState{Action: domain.MessageAction{Kind: "upgrade"}}}}
				wantErr = true
			case "preflight":
				r.inbox.Preflights = []domain.UpgradePreflight{{ID: "preflight_pending"}}
				wantErr = true
			}
			_, err := r.n.workerStep(t.Context(), version, strings.Repeat("b", 40))
			if (err != nil) != wantErr || len(r.claims) != 0 || len(r.rec.calls) != 0 {
				t.Fatal("unsafe discovery", r.claims, err)
			}
			if name == "retained" && r.polls != 0 {
				t.Fatal("poll preceded retained evidence")
			}
			if name != "retained" && r.polls != 1 {
				t.Fatal("expected one shared inbox poll", r.polls)
			}
			if name != "retained" {
				if _, err := os.Stat(r.n.Policy.StateDir); !os.IsNotExist(err) {
					t.Fatal("idle/busy poll mutated native evidence", err)
				}
			}
		})
	}
}

func TestWorkerDiscoveryReusesUnacknowledgedChallenge(t *testing.T) {
	r := discoveryFixture(t)
	r.loseReply = true
	for range 2 {
		if _, err := r.step(); err == nil {
			t.Fatal("lost response hidden")
		}
	}
	if len(r.claims) != 2 || r.claims[0] != r.claims[1] || !r.n.AwaitingUpgrade() {
		t.Fatal("reconnect changed pending claim")
	}
}

func TestWorkerDiscoveryRechecksEvidenceBeforeReusingClaim(t *testing.T) {
	for _, reason := range []string{"changed", "begun", "reenrolled"} {
		t.Run(reason, func(t *testing.T) {
			r := discoveryFixture(t)
			r.loseReply = true
			if _, err := r.step(); err == nil || len(r.claims) != 1 {
				t.Fatal("expected lost claim response")
			}
			c := r.claims[0].Proposal.Challenge
			dir := filepath.Join(r.n.Policy.StateDir, c.ID)
			switch reason {
			case "changed":
				c.Nonce = domain.NewToken()
				if err := config.Write(filepath.Join(dir, "challenge.json"), c); err != nil {
					t.Fatal(err)
				}
			case "begun":
				if err := config.Write(filepath.Join(dir, "job.json"), nativeJob{State: "stopping"}); err != nil {
					t.Fatal(err)
				}
			case "reenrolled":
				r.rec.generation++
			}
			if handled, err := r.step(); handled || len(r.claims) != 1 || (err == nil && reason != "reenrolled") {
				t.Fatal("reused an unsafe claim", handled, err)
			}
		})
	}
}
