package upgrade

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/process"
)

type restoredWorkerRecorder struct{ *nativeRecorder }

func TestInstallKeeperBindsPreparedArchiveToExactVerifiedReceipt(t *testing.T) {
	for _, scenario := range []string{"unchanged", "different-fence", "replaced", "tampered", "bad-digest", "closed"} {
		t.Run(scenario, func(t *testing.T) {
			n, _, _, job, directory := verificationFixture(t)
			root, err := os.OpenRoot(n.Policy.StateDir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			info, err := privateBackupDirectory(root, ".")
			if err != nil {
				t.Fatal(err)
			}
			id := job.Permit.Proposal.Challenge.ID
			dir, err := openBackupJob(root, id)
			if err != nil {
				t.Fatal(err)
			}
			defer dir.Close()
			ca, err := os.ReadFile(n.Policy.CAFile)
			if err != nil {
				t.Fatal(err)
			}
			record := filepath.Join(directory, "job.json")
			job.State = "prepared"
			if scenario == "bad-digest" {
				job.Backup = domain.Hash("not the archive")
			}
			if err := config.Write(record, job); err != nil {
				t.Fatal(err)
			}
			var pin rolloutKeeper
			defer pin.close()
			err = n.verifyForInstall(context.Background(), directory, job, ca, &pin)
			if scenario == "bad-digest" {
				if err == nil || pin.expectedReceipt != nil {
					t.Fatal("prepared archive was not checked")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			job.State = "verified"
			switch scenario {
			case "different-fence":
				job.Fence = domain.Hash("new session")
			case "closed":
				pin.close()
			case "tampered", "replaced":
				path := filepath.Join(directory, coldBackupArchive)
				original, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if scenario == "replaced" {
					if err := os.Rename(path, path+".saved"); err != nil {
						t.Fatal(err)
					}
				} else {
					original[len(original)-1] ^= 1
				}
				if err := os.WriteFile(path, original, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := config.Write(record, job); err != nil {
				t.Fatal(err)
			}
			proof := n.officialBackupCandidate(dir, id, "", job, ca)
			if proof.digest == "" || pin.reuse(info, dir, ca, &proof) != (scenario == "unchanged") {
				t.Fatal("incorrect decision on sharing the pre-install read")
			}
		})
	}
}

func TestRolloutKeeperRequiresLiveVerifiedFileAndMatchingReceipt(t *testing.T) {
	n, _, record, job, _ := verificationFixture(t)
	var pin rolloutKeeper
	defer pin.close()
	if _, err := n.verifyRolloutWithKeeper(context.Background(), record, &pin); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(n.Policy.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	info, err := privateBackupDirectory(root, ".")
	if err != nil {
		t.Fatal(err)
	}
	id := record.Request.Native.ID
	dir, err := openBackupJob(root, id)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	ca, err := os.ReadFile(n.Policy.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	fresh := n.officialBackupCandidate(dir, id, "", job, ca)
	check := func(p *rolloutKeeper, trust []byte, c backupCandidate, want bool) {
		t.Helper()
		before := c
		if got := p.reuse(info, dir, trust, &c); got != want {
			t.Fatalf("reuse = %t, expected %t", got, want)
		}
		if want && (c != pin.verified || c.file.Bytes == 0) || !want && c != before {
			t.Fatal("incorrect backup evidence after reuse check")
		}
	}
	check(&pin, ca, fresh, true)
	check(nil, ca, fresh, false)
	check(&pin, []byte("different CA"), fresh, false)
	changed := fresh
	changed.jobSHA = domain.Hash("changed journal")
	check(&pin, ca, changed, false)
	changed = fresh
	changed.digest = domain.Hash("changed encrypted bytes")
	check(&pin, ca, changed, false)
	missingProof := pin
	missingProof.verified = backupCandidate{}
	check(&missingProof, ca, fresh, false)
	pin.close()
	check(&pin, ca, fresh, false)
}

func (r restoredWorkerRecorder) Run(ctx context.Context, spec process.Spec) error {
	if len(spec.Args) != 4 || spec.Args[2] != "work" || spec.Args[3] != "status" {
		return r.nativeRecorder.Run(ctx, spec)
	}
	var buf bytes.Buffer
	out := spec.Stdout
	spec.Stdout = &buf
	if err := r.nativeRecorder.Run(ctx, spec); err != nil {
		return err
	}
	_, err := out.Write(bytes.Replace(buf.Bytes(), []byte(`"mode":"manual"`), []byte(`"mode":"ai"`), 1))
	return err
}

// The previous receiver has already installed the release and left old
// archives on disk. Exercise the activated receiver without replaying apply.
func TestActivatedWorkerRetention(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled *bool
		retire  bool
	}{
		{"default", nil, true},
		{"enabled", new(true), true},
		{"disabled", new(false), false},
		{"restored-ai", nil, true},
		{"lost-ack", nil, true},
		{"damaged-on-redelivery", nil, false},
		{"mismatched-ack", nil, false},
		{"failed-verification", nil, false},
		{"changed-before-ack", nil, false},
		{"changed-older-archive", nil, false},
		{"replaced-before-ack", nil, false},
		{"new-fence", nil, false},
		{"new-generation", nil, false},
		{"ordinary-status", nil, false},
		{"read-only-preflight", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, recorder, record, job, current, signer := verificationFixtureWithSigner(t, tc.enabled)
			old, prior := verifiedOfficialBackup(t, n, previousOfficialPermit(t, job.Permit, signer, "previous"))
			var oldest string
			if tc.name == "default" {
				// More than one update may have passed without cleanup.
				permit := previousOfficialPermit(t, prior.Permit, signer, "oldest")
				c := &permit.Proposal.Challenge
				c.CurrentVersion, c.CurrentCommit = "0.3.0", strings.Repeat("d", 40)
				var err error
				permit.Signature, err = SignPermit(permit, signer)
				if err != nil {
					t.Fatal(err)
				}
				oldest, _ = verifiedOfficialBackup(t, n, permit)
			}
			recorder.calls = nil // Exclude the synthetic prior backup from the receiver's calls.
			ctx := context.Background()
			tamper := func(dir string, replace bool) {
				t.Helper()
				path := filepath.Join(dir, coldBackupArchive)
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				data[len(data)-1] ^= 1
				if replace {
					if err := os.Rename(path, path+".saved"); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				// Same size, name, age header and mtime must not bypass a
				// changed inode or ctime during the acknowledgement round trip.
				if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "failed-verification" {
				tamper(current, false)
			}
			if tc.name == "ordinary-status" {
				record.Request.OperationID = "ordinary-status"
			}

			var first *domain.UpgradePreflightReport
			deliveries := 0
			n.Mailbox = func(_ context.Context, cmd domain.MessageWorkerCommand) (domain.MessageWorkerReply, error) {
				if cmd.Preflight {
					if deliveries != 0 {
						t.Fatal("lost acknowledgement requested a different observation")
					}
					return domain.MessageWorkerReply{Preflights: []domain.UpgradePreflight{record}}, nil
				}
				report := cmd.PreflightReport
				if report == nil || report.ID != record.ID {
					t.Fatal("unexpected maintenance command")
				}
				deliveries++
				requireBackupEntry(t, old, coldBackupArchive, true)
				requireBackupEntry(t, old, backupRetirementFile, false)
				requireBackupEntry(t, current, coldBackupArchive, true)
				if oldest != "" {
					requireBackupEntry(t, oldest, coldBackupArchive, true)
				}
				if tc.name == "lost-ack" || tc.name == "damaged-on-redelivery" {
					if deliveries == 1 {
						first = report
						return domain.MessageWorkerReply{}, domain.Fail(domain.Unavailable, "lost acknowledgement")
					}
					if !reflect.DeepEqual(first, report) {
						t.Fatal("changed the retained verification report on redelivery")
					}
				}
				ack := record
				ack.Revision++
				ack.Result = &report.Result
				ack.State = "completed"
				if tc.name == "failed-verification" {
					ack.State = "failed"
					if report.Result.Error == nil || report.Result.ResumeSafe {
						t.Fatal("damaged replacement was accepted")
					}
				} else if report.Result.Error != nil || report.Result.State != "verified" ||
					!report.Result.ResumeSafe || report.Result.BackupSHA256 != job.Backup {
					t.Fatal("expected an exact verified replacement")
				}
				switch tc.name {
				case "restored-ai":
					n.Runner = restoredWorkerRecorder{recorder}
				case "mismatched-ack":
					ack.TargetGeneration++
				case "changed-before-ack":
					tamper(current, false)
				case "replaced-before-ack":
					tamper(current, true)
				case "changed-older-archive":
					tamper(old, false)
				case "new-fence":
					recorder.clearFence = false
				case "new-generation":
					recorder.generation++
				}
				return domain.MessageWorkerReply{Preflight: &ack}, nil
			}

			step := n.ControlStep
			if tc.name == "read-only-preflight" {
				step = n.PreflightStep
			}
			handled, err := step(ctx)
			if tc.name == "lost-ack" || tc.name == "damaged-on-redelivery" {
				if !handled || err == nil || deliveries != 1 {
					t.Fatal("lost acknowledgement was not retained", handled, err, deliveries)
				}
				requireBackupEntry(t, old, coldBackupArchive, true)
				requireBackupEntry(t, old, backupRetirementFile, false)
				if tc.name == "damaged-on-redelivery" {
					tamper(current, false)
				}
				handled, err = step(ctx)
				if deliveries != 2 {
					t.Fatal("expected only one redelivery", deliveries)
				}
			}
			if !handled || deliveries == 0 || (err != nil) != (tc.name == "mismatched-ack") {
				t.Fatal("unexpected control outcome", handled, err, deliveries)
			}
			requireBackupEntry(t, n.Policy.StateDir, "preflight-inflight.json", tc.name == "mismatched-ack")
			if tc.name == "restored-ai" {
				// Only retirement may proceed after automatic restoration.
				if _, err := n.idle(ctx); !errors.Is(err, pauseObservationPending) {
					t.Fatal("another upgrade would no longer require the Founder pause", err)
				}
			}
			requireBackupEntry(t, current, coldBackupArchive, true)
			requireBackupEntry(t, current, backupRetirementFile, false)
			requireBackupEntry(t, old, coldBackupArchive, !tc.retire)
			requireBackupEntry(t, old, backupRetirementFile, tc.retire)
			if oldest != "" {
				requireBackupEntry(t, oldest, coldBackupArchive, false)
				requireBackupEntry(t, oldest, backupRetirementFile, true)
			}
			for _, dir := range []string{current, old} {
				for _, name := range []string{"job.json", "challenge.json", "backup-result.json"} {
					requireBackupEntry(t, dir, name, true)
				}
			}
			if tc.retire {
				var receipt backupRetirementReceipt
				if err := config.Read(filepath.Join(old, backupRetirementFile), &receipt); err != nil ||
					receipt.Backup.ArchiveSHA256 != prior.Backup ||
					receipt.TriggerPermitID != job.Permit.Proposal.Challenge.ID ||
					receipt.TriggerPermitSHA != domain.Hash(job.Permit.Signature) {
					t.Fatal("retirement receipt does not match the old archive and current permit", err)
				}
				if err := n.verifyColdBackup(current, job.Backup); err != nil {
					t.Fatal("lost the most recent rollback", err)
				}
			}
		})
	}
}
