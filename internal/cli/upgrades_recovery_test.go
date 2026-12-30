package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/thtpark/fdn/internal/backup"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/upgrade"
)

// The old rollout stopped before its first native start. Give it a distinct
// private journal, recovery key, operation, challenges and routing receipts.
func previousWorkerRollout(t *testing.T, f *rolloutCLI) (string, upgrade.Plan) {
	t.Helper()
	path := filepath.Join(filepath.Dir(f.path), "previous.json")
	p := f.read(t)
	p.ID, p.OperationID = domain.NewID("upgrade"), domain.NewID("op")
	p.State, p.RolloutWindowSeconds, p.RecoveryKey = "rollout-accepted", 14400, path+".agekey"
	recipient, err := backup.Keygen(p.RecoveryKey)
	if err != nil {
		t.Fatal(err)
	}
	p.BackupRecipient = recipient
	f.prior = domain.UpgradeRollout{ID: p.ID, FounderID: p.FounderID, State: "blocked", WindowSeconds: 14400, CreatedAt: 100, ExpiresAt: 14500}
	for i := range p.Items {
		item := &p.Items[i]
		item.PreflightID = domain.NewID("preflight")
		item.Proposal.BackupRecipient = recipient
		item.Proposal.Challenge.ID = p.ID + "." + strconv.Itoa(i)
		item.Proposal.Challenge.Nonce = domain.NewToken()
		f.prior.Steps = append(f.prior.Steps, domain.UpgradeRolloutStep{Proposal: item.Proposal, State: "blocked"})
	}
	failed := &f.prior.Steps[0]
	failed.MessageID, failed.State = domain.NewID("message"), "failed"
	failed.PermitSHA256, failed.ChallengeID = domain.Hash("prior"), p.Items[0].Proposal.Challenge.ID
	if err := config.Write(path, p); err != nil {
		t.Fatal(err)
	}
	return path, p
}

func TestFounderUpgradeRolloutRecoveryKeepsOldEvidenceAndNeverReplays(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run("lost-reply-"+strconv.FormatBool(lost), func(t *testing.T) {
			f := rolloutFixture(t, true)
			path, prior := previousWorkerRollout(t, f)
			if lost {
				prior.State = "rollout-submitting"
				if err := config.Write(path, prior); err != nil {
					t.Fatal(err)
				}
			}
			f.lostReply = lost
			args := []string{"apply", "--rollout-window", "4h", "--recover-from", path}
			_, err := f.run(args...)
			plan := f.read(t)
			if lost {
				if err == nil || plan.State != "rollout-submitting" || domain.AsFault(err).Retryable {
					t.Fatal("uncertain acknowledgement must be read-only", err)
				}
			} else if err != nil || plan.State != "rollout-accepted" {
				t.Fatal("recovery not accepted", err)
			}
			if plan.RecoveryRolloutID != prior.ID || plan.ID == prior.ID || !slices.Equal(f.calls, []string{"GET /v1/upgrades/context", "GET /v1/upgrades/rollouts/" + prior.ID, "catalog", "POST /v1/upgrades/rollouts/" + prior.ID + "/recover"}) {
				t.Fatal("unexpected recovery dispatch", f.calls)
			}
			var retained upgrade.Plan
			if err := config.Read(path, &retained); err != nil || !reflect.DeepEqual(prior, retained) || verifyUpgradeRecoveryKey(retained) != nil {
				t.Fatal("original evidence changed", err)
			}
			f.calls = nil
			if _, err := f.run(args...); err == nil {
				t.Fatal("accepted recovery was resubmitted")
			}
			if _, err := f.run("status"); err != nil || !slices.Equal(f.calls, []string{"GET /v1/upgrades/context", "GET /v1/upgrades/rollouts/" + plan.ID}) {
				t.Fatal("recovery did not preserve read-only status", err, f.calls)
			}
		})
	}
}

func TestFounderUpgradeRolloutRecoveryRefusesChangedScope(t *testing.T) {
	for _, kind := range []string{"key", "recipient", "state", "issuer", "instance", "policy", "generation", "binary", "release", "nonce", "preflight", "operation", "prior-status", "prior-source", "next-issued", "preloaded", "server"} {
		t.Run(kind, func(t *testing.T) {
			f := rolloutFixture(t, kind != "server")
			path, prior := previousWorkerRollout(t, f)
			fresh := f.read(t)
			switch kind {
			case "key":
				if err := os.Rename(prior.RecoveryKey, prior.RecoveryKey+".offline"); err != nil {
					t.Fatal(err)
				}
			case "recipient":
				prior.BackupRecipient = fresh.BackupRecipient
			case "state":
				prior.State = "planned"
			case "issuer":
				prior.FounderID = domain.NewID("agent")
			case "instance":
				prior.InstanceID = domain.NewID("instance")
			case "policy":
				prior.Items[0].Proposal.Challenge.PolicySHA256 = domain.Hash("other")
			case "generation":
				prior.Items[1].Proposal.Challenge.Generation++
			case "binary":
				prior.Items[1].Proposal.Challenge.CurrentCommit = prior.Items[1].Proposal.Release.Commit
			case "release":
				prior.Items[0].Proposal.Release.BundleSHA256 = domain.Hash("other")
			case "nonce":
				prior.Items[0].Proposal.Challenge.Nonce = fresh.Items[1].Proposal.Challenge.Nonce
			case "preflight":
				prior.Items[0].PreflightID = fresh.Items[1].PreflightID
			case "operation":
				prior.OperationID = fresh.OperationID
			case "prior-status":
				f.prior.State = "running"
			case "prior-source":
				f.prior.Steps[0].Proposal.Challenge.Generation++
			case "next-issued":
				f.prior.Steps[1].MessageID = domain.NewID("message")
			case "preloaded":
				fresh.RecoveryRolloutID = prior.ID
				if err := config.Write(f.path, fresh); err != nil {
					t.Fatal(err)
				}
			}
			if err := config.Write(path, prior); err != nil {
				t.Fatal(err)
			}
			if _, err := f.run("apply", "--rollout-window", "4h", "--recover-from", path); err == nil || f.record.ID != "" || f.read(t).State != "planned" {
				t.Fatal("unsafe recovery dispatched", err, f.calls)
			}
		})
	}
}

func TestFounderUpgradeRolloutRecoveryRequiresExplicitNewApproval(t *testing.T) {
	f := rolloutFixture(t, true)
	path, _ := previousWorkerRollout(t, f)
	for _, args := range [][]string{
		{"apply", "--recover-from", path},
		{"apply", "--rollout-window", "4h", "--recover-from=-"},
		{"apply", "--rollout-window", "4h", "--recover-from="},
		{"apply", "--rollout-window", "4h", "--recover-from", path, "--recover-from", path},
		{"status", "--recover-from", path},
		{"plan", "--recover-from", path},
	} {
		if _, err := f.run(args...); domain.AsFault(err).Code != domain.Invalid {
			t.Fatal("invalid recovery accepted", args, err)
		}
	}
	if f.record.ID != "" || f.read(t).State != "planned" {
		t.Fatal("changed plan without approval")
	}
}
