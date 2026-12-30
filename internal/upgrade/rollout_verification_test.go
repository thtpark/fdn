package upgrade

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/secure"
)

// The release globals are linked into a production receiver. Run the normal
// receiver loop with the exact source from the simulated installed package.
func verificationFixture(t *testing.T) (*Native, *nativeRecorder, domain.UpgradePreflight, nativeJob, string) {
	t.Helper()
	n, rec, record, job, dir, _ := verificationFixtureWithSigner(t, nil)
	return n, rec, record, job, dir
}

func verificationFixtureWithSigner(t *testing.T, enabled *bool) (*Native, *nativeRecorder, domain.UpgradePreflight, nativeJob, string, []byte) {
	t.Helper()
	n, recorder, signer, key := nativeFixture(t)
	n.Policy.PruneOfficialWorkerBackups = enabled
	recorder.clearFence = true
	permit := preparePermit(t, n, recorder, signer, key)
	dir, job := verifiedOfficialBackup(t, n, permit)
	fence, err := n.idle(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	job.Fence = fence
	if err := config.Write(filepath.Join(dir, "job.json"), job); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(permit.ExpiresAt+3600, 0)
	n.Now = func() time.Time { return now }
	n.Lease = func(context.Context, domain.UpgradeLeaseRequest) (domain.UpgradeLease, error) {
		t.Fatal("verification requested new admission")
		return domain.UpgradeLease{}, nil
	}
	version, commit := domain.Version, domain.Commit
	t.Cleanup(func() { domain.Version, domain.Commit = version, commit })
	domain.Version, domain.Commit = recorder.release.Version, recorder.release.Commit
	recorder.newSource, recorder.calls = true, nil
	c := permit.Proposal.Challenge
	record := domain.UpgradePreflight{
		ID: "preflight_verify", State: "queued", Revision: 1,
		CreatedAt: now.Unix(), ExpiresAt: now.Unix() + domain.UpgradePreflightTTL,
		FounderID: permit.ActorID, FounderBindingID: permit.ActorID, FounderGeneration: permit.ActorGeneration, TargetGeneration: c.Generation,
		Request: domain.UpgradePreflightRequest{
			Command:    domain.Command{OperationID: RolloutVerifyPrefix + domain.Hash(permit.Signature)},
			InstanceID: c.InstanceID, TargetID: c.TargetID, Role: c.Role, Platform: recorder.release.Platform,
			Native: domain.UpgradeNativeRequest{Action: "status", ID: c.ID},
		},
	}
	t.Cleanup(func() {
		for _, call := range recorder.calls {
			read := slices.Equal(call.Args, []string{"--version"}) ||
				slices.Equal(call.Args, []string{"--config", n.Policy.ConfigFile, "agent", "identity"}) ||
				slices.Equal(call.Args, []string{"--config", n.Policy.ConfigFile, "work", "status"}) ||
				slices.Equal(call.Args, []string{"--config", n.Policy.ConfigFile, "doctor"})
			if filepath.Base(call.Path) != "agent-cli" || !read {
				t.Fatal("verification changed services, software or backups", call.Path)
			}
		}
	})
	return n, recorder, record, job, dir, signer
}

func TestRolloutVerificationRechecksActualArchiveAndServices(t *testing.T) {
	for _, scenario := range []string{
		"verified", "device", "wrong-receiver", "wrong-installed", "generation", "issuer", "binding-generation", "policy",
		"wrong-control", "wrong-signature", "incomplete", "challenge", "archive", "archive-during-check", "hard-link",
		"journal-during-check", "expired", "busy", "fence", "unhealthy", "inflight", "locked",
	} {
		t.Run(scenario, func(t *testing.T) {
			n, rec, record, job, dir := verificationFixture(t)
			write := func(name string, value any) {
				t.Helper()
				if err := config.Write(filepath.Join(dir, name), value); err != nil {
					t.Fatal(err)
				}
			}
			archive := filepath.Join(dir, coldBackupArchive)
			tamper := func() {
				data, err := os.ReadFile(archive)
				if err != nil {
					t.Fatal(err)
				}
				data[len(data)-1] ^= 1
				if err := os.WriteFile(archive, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			switch scenario {
			case "device":
				record.FounderBindingID, record.FounderGeneration = "device_founder", 77
			case "wrong-receiver":
				domain.Commit = job.Permit.Proposal.Challenge.CurrentCommit
			case "wrong-installed":
				rec.newSource = false
			case "generation":
				rec.generation++
			case "issuer":
				record.FounderID = "agent_other"
			case "binding-generation":
				record.FounderGeneration++
			case "policy":
				n.Policy.PruneOfficialWorkerBackups = new(true)
			case "wrong-control":
				record.Request.OperationID = RolloutVerifyPrefix + domain.Hash("wrong")
			case "wrong-signature":
				job.Permit.Proposal.Reason = "altered"
				write("job.json", job)
			case "incomplete":
				job.State = "installing"
				write("job.json", job)
			case "challenge":
				c := job.Permit.Proposal.Challenge
				c.Nonce = domain.NewToken()
				write("challenge.json", c)
			case "archive":
				tamper()
			case "archive-during-check":
				n.CheckServices = func(context.Context) error { tamper(); return nil }
			case "hard-link":
				if err := os.Link(archive, archive+".other"); err != nil {
					t.Fatal(err)
				}
			case "journal-during-check":
				n.CheckServices = func(context.Context) error { job.Backup = domain.Hash("changed"); write("job.json", job); return nil }
			case "expired":
				n.CheckServices = func(context.Context) error {
					n.Now = func() time.Time { return time.Unix(record.ExpiresAt, 0) }
					return nil
				}
			case "busy":
				rec.busy = true
			case "fence":
				rec.clearFence = false
			case "unhealthy":
				n.CheckServices = func(context.Context) error { return errors.New("inactive") }
			case "inflight":
				if err := config.Write(filepath.Join(n.Policy.StateDir, "message-inflight.json"), struct{}{}); err != nil {
					t.Fatal(err)
				}
			case "locked":
				lock, err := secure.Acquire(filepath.Join(n.Policy.StateDir, "upgrade.lock"))
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
			}
			reply, err := n.verifyRollout(context.Background(), record)
			if scenario != "verified" && scenario != "device" {
				if err == nil {
					t.Fatal("unproven verification reported", reply)
				}
				return
			}
			reply.Platform = record.Request.Platform
			if err != nil || reply.Code != domain.Hash(job.Permit.Signature) || reply.BackupSHA256 != job.Backup || reply.Challenge == nil ||
				*reply.Challenge != job.Permit.Proposal.Challenge || ValidatePreflightResult(record, reply, n.Now().Unix()) != nil {
				t.Fatal(err, reply)
			}
			if len(rec.calls) != 4 || rec.calls[3].Args[len(rec.calls[3].Args)-1] != "doctor" {
				t.Fatal("missing live native verification")
			}
			legacy := reply
			legacy.Challenge, legacy.Code = nil, ""
			if ValidatePreflightResult(record, legacy, n.Now().Unix()) == nil {
				t.Fatal("unbound legacy receipt closed a rollout")
			}
			record.Request.OperationID = "ordinary-status"
			if err := ValidatePreflightResult(record, legacy, n.Now().Unix()); err != nil {
				t.Fatal("ordinary status changed", err)
			}
		})
	}
}

func TestRolloutVerificationRejectsMismatchedProof(t *testing.T) {
	n, _, record, _, _ := verificationFixture(t)
	now := n.Now().Unix()
	reply, err := n.verifyRollout(context.Background(), record)
	if err != nil {
		t.Fatal(err)
	}
	reply.Platform = record.Request.Platform
	for _, scenario := range []string{"digest", "fenced", "challenge", "source", "policy", "missing-backup", "failed-proof"} {
		bad, challenge := reply, *reply.Challenge
		bad.Challenge = &challenge
		switch scenario {
		case "digest":
			bad.Code = domain.Hash("other permit")
		case "fenced":
			bad.ResumeSafe = false
		case "challenge":
			challenge.ID += ".other"
		case "source":
			bad.Version = challenge.CurrentVersion
		case "policy":
			challenge.PolicySHA256 = ""
		case "missing-backup":
			bad.BackupSHA256 = ""
		case "failed-proof":
			bad = domain.UpgradeNativeReply{State: "failed", Code: reply.Code, Error: domain.AsFault(domain.Fail(domain.Conflict, PreflightFailureMessage))}
		}
		if ValidatePreflightResult(record, bad, now) == nil {
			t.Fatal("invalid rollout verification accepted", scenario)
		}
	}
	control := record.Request
	control.Native.Action = "inspect"
	if ValidatePreflight(control) == nil {
		t.Fatal("reserved rollout operation allowed another action")
	}
	control = record.Request
	control.OperationID = RolloutVerifyPrefix + "malformed"
	if ValidatePreflight(control) == nil {
		t.Fatal("reserved rollout operation missing the exact permit fingerprint")
	}
}

// The Foundation server records an empty worker fence. Exercise the local
// archive proof independently of the Linux administrator-only service policy.
func TestRolloutVerificationFoundationArchive(t *testing.T) {
	n, rec, signer, key := nativeFixture(t)
	permit := preparePermit(t, n, rec, signer, key)
	dir, job := verifiedOfficialBackup(t, n, permit)
	n.Policy.Role, n.Policy.TargetID = "foundation", n.Policy.InstanceID
	c := &permit.Proposal.Challenge
	c.Role, c.TargetID, c.PolicySHA256 = n.Policy.Role, n.Policy.TargetID, n.policyHash()
	var err error
	permit.Signature, err = SignPermit(permit, signer)
	if err != nil {
		t.Fatal(err)
	}
	job.Permit = permit
	if err := config.Write(filepath.Join(dir, "challenge.json"), *c); err != nil {
		t.Fatal(err)
	}
	if err := config.Write(filepath.Join(dir, "job.json"), job); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	ca, err := secure.ReadPublic(n.Policy.CAFile, domain.MaxBody)
	if err != nil {
		t.Fatal(err)
	}
	if n.officialBackupCandidate(root, c.ID, "", job, ca).digest != "" {
		t.Fatal("Foundation proof accepted a worker fence")
	}
	job.Fence = ""
	if err := config.Write(filepath.Join(dir, "job.json"), job); err != nil {
		t.Fatal(err)
	}
	if n.officialBackupCandidate(root, c.ID, "", job, ca).digest != job.Backup {
		t.Fatal("Foundation proof missing encrypted archive")
	}
}

func TestRolloutVerificationPreflightRedelivery(t *testing.T) {
	for _, scenario := range []string{"lost-ack", "interrupted-read", "missing-archive", "old-process"} {
		t.Run(scenario, func(t *testing.T) {
			n, rec, record, job, dir := verificationFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if scenario == "missing-archive" {
				if err := os.Remove(filepath.Join(dir, coldBackupArchive)); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "interrupted-read" {
				n.CheckServices = func(context.Context) error { cancel(); return ctx.Err() }
			}
			if scenario == "old-process" {
				old := job.Permit.Proposal.Challenge
				domain.Version, domain.Commit = old.CurrentVersion, old.CurrentCommit
			}
			deliveries := 0
			var pending domain.UpgradePreflightReport
			n.Mailbox = func(_ context.Context, cmd domain.MessageWorkerCommand) (domain.MessageWorkerReply, error) {
				if cmd.Preflight {
					return domain.MessageWorkerReply{Preflights: []domain.UpgradePreflight{record}}, nil
				}
				result := cmd.PreflightReport
				if result == nil || result.ID != record.ID {
					t.Fatal("missing exact read-only observation")
				}
				deliveries++
				if scenario == "lost-ack" && deliveries == 1 {
					pending = *result
					return domain.MessageWorkerReply{}, domain.Fail(domain.Unavailable, "lost ack")
				}
				if scenario == "lost-ack" && !reflect.DeepEqual(pending, *result) {
					t.Fatal("observed result changed after failed delivery")
				}
				record.State = "completed"
				if scenario == "missing-archive" {
					if result.Result.Error == nil || result.Result.Error.Message != PreflightFailureMessage || result.Result.ResumeSafe || result.Result.Code != "" {
						t.Fatal("failed archive did not produce a safe failure")
					}
					record.State = "failed"
				} else if result.Result.Error != nil || result.Result.Code != domain.Hash(job.Permit.Signature) || !result.Result.ResumeSafe {
					t.Fatal("incomplete positive verification")
				}
				record.Revision++
				record.Result = &result.Result
				return domain.MessageWorkerReply{Preflight: &record}, nil
			}
			handled, err := n.PreflightStep(ctx)
			if !handled {
				t.Fatal("no verification received")
			}
			switch scenario {
			case "old-process":
				if !errors.Is(err, errAwaitReceiver) || deliveries != 0 {
					t.Fatal("stale process settled the observation", err)
				}
				domain.Version, domain.Commit = rec.release.Version, rec.release.Commit
				handled, err = n.PreflightStep(context.Background())
			case "lost-ack":
				if domain.AsFault(err).Code != domain.Unavailable || deliveries != 1 {
					t.Fatal(err)
				}
				count := len(rec.calls)
				handled, err = n.PreflightStep(context.Background())
				if count != len(rec.calls) || deliveries != 2 {
					t.Fatal("lost reply re-executed verification")
				}
			case "interrupted-read":
				if !errors.Is(err, context.Canceled) || deliveries != 0 {
					t.Fatal("interruption wrote a terminal report", err)
				}
				n.CheckServices = func(context.Context) error { return nil }
				handled, err = n.PreflightStep(context.Background())
			}
			if !handled || err != nil || deliveries == 0 {
				t.Fatal("unable to settle original verification", handled, err)
			}
			if _, err := os.Stat(filepath.Join(n.Policy.StateDir, "preflight-inflight.json")); !os.IsNotExist(err) {
				t.Fatal("pending delivery remained")
			}
		})
	}
}
