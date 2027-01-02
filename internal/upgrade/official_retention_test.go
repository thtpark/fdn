package upgrade

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
)

func previousOfficialPermit(t *testing.T, current domain.UpgradePermit, signer []byte, id string) domain.UpgradePermit {
	t.Helper()
	permit := current
	c, r := &permit.Proposal.Challenge, &permit.Proposal.Release
	r.BundleURL = strings.ReplaceAll(r.BundleURL, r.Version, c.CurrentVersion)
	r.Version, r.Commit = c.CurrentVersion, c.CurrentCommit
	c.ID, c.Nonce = id, domain.NewToken()
	c.CurrentVersion, c.CurrentCommit = "0.3.1", strings.Repeat("c", 40)
	c.ExpiresAt -= 1800
	permit.IssuedAt -= 1800
	permit.ExpiresAt -= 1800
	var err error
	permit.Signature, err = SignPermit(permit, signer)
	if err != nil {
		t.Fatal(err)
	}
	return permit
}

// Simulate the official direct-operator path without any mailbox records.
// Use the production encryption and backup evidence writer with a fixture tar.
func verifiedOfficialBackup(t *testing.T, n *Native, permit domain.UpgradePermit) (string, nativeJob) {
	t.Helper()
	dir := filepath.Join(n.Policy.StateDir, permit.Proposal.Challenge.ID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := config.Write(filepath.Join(dir, "challenge.json"), permit.Proposal.Challenge); err != nil {
		t.Fatal(err)
	}
	digest, err := n.backup(context.Background(), dir, permit.Proposal.BackupRecipient, nil)
	if err != nil {
		t.Fatal(err)
	}
	job := nativeJob{Permit: permit, State: "verified", Backup: digest, Fence: domain.Hash("clear")}
	if err := config.Write(filepath.Join(dir, "job.json"), job); err != nil {
		t.Fatal(err)
	}
	return dir, job
}

func TestOfficialBackupRetentionPreservesEvidenceAndUsableRollback(t *testing.T) {
	n, rec, signer, key := nativeFixture(t)
	legacyHash := n.policyHash()
	n.Policy.PruneOfficialWorkerBackups = new(true)
	permit := preparePermit(t, n, rec, signer, key)
	old := previousOfficialPermit(t, permit, signer, "older.direct")
	old.Proposal.Challenge.PolicySHA256 = legacyHash
	var err error
	old.Signature, err = SignPermit(old, signer)
	if err != nil {
		t.Fatal(err)
	}
	older, oldJob := verifiedOfficialBackup(t, n, old)
	rec.clearFence = true
	req := domain.UpgradeNativeRequest{Action: "prepare", ID: permit.Proposal.Challenge.ID, Permit: &permit}
	prepared, err := n.Handle(context.Background(), req)
	if err != nil || prepared.State != "prepared" {
		t.Fatal(prepared, err)
	}
	requireBackupEntry(t, older, coldBackupArchive, true)
	req.Action = "apply"
	reply, err := n.Handle(context.Background(), req)
	if err != nil || reply.State != "verified" || !reply.ResumeSafe {
		t.Fatal(reply, err)
	}
	dir := filepath.Join(n.Policy.StateDir, req.ID)
	requireBackupEntry(t, older, coldBackupArchive, false)
	for _, file := range []string{"job.json", "challenge.json", "backup-result.json"} {
		requireBackupEntry(t, older, file, true)
	}
	var receipt backupRetirementReceipt
	if err := config.Read(filepath.Join(older, backupRetirementFile), &receipt); err != nil ||
		receipt.Backup.ArchiveSHA256 != oldJob.Backup || receipt.TriggerPermitID != permit.Proposal.Challenge.ID ||
		receipt.TriggerPermitSHA != domain.Hash(permit.Signature) {
		t.Fatal(receipt, err)
	}
	// Replaying the same request checks the receipt without new retention.
	recentlyFound, _ := verifiedOfficialBackup(t, n, previousOfficialPermit(t, permit, signer, "untouched"))
	replay, err := n.Handle(context.Background(), req)
	if err != nil || replay != reply {
		t.Fatal(replay, err)
	}
	requireBackupEntry(t, recentlyFound, coldBackupArchive, true)
	requireBackupEntry(t, dir, backupRetirementFile, false)
	file, err := os.Open(filepath.Join(dir, coldBackupArchive))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, err := age.Decrypt(file, key)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(reader)
	if err != nil || !strings.Contains(string(data), "original keys") {
		t.Fatal("rollback did not retain the original cold backup", err)
	}
}

func TestOfficialBackupRetentionSkipsAmbiguousHistory(t *testing.T) {
	n, rec, signer, key := nativeFixture(t)
	n.Policy.PruneOfficialWorkerBackups = new(true)
	permit := preparePermit(t, n, rec, signer, key)
	dir, current := verifiedOfficialBackup(t, n, permit)
	var preserved []string
	for _, id := range []string{"bad-signature", "foreign", "generation", "policy", "mismatched-source", "future-release", "concurrent", "prepared", "digest", "failed", "missing-challenge", "internal-paired", "linked", "insecure"} {
		old := previousOfficialPermit(t, permit, signer, id)
		switch id {
		case "foreign":
			old.Proposal.Challenge.TargetID = "agent_another"
		case "generation":
			old.Proposal.Challenge.Generation++
		case "policy":
			old.Proposal.Challenge.PolicySHA256 = domain.Hash("foreign")
		case "mismatched-source":
			old.Proposal.Release.Commit = strings.Repeat("f", 40)
		case "future-release":
			old.Proposal.Release = permit.Proposal.Release
		case "concurrent":
			old.Proposal.Challenge.ExpiresAt = permit.Proposal.Challenge.ExpiresAt
			old.IssuedAt, old.ExpiresAt = permit.IssuedAt, permit.ExpiresAt
		}
		var err error
		old.Signature, err = SignPermit(old, signer)
		if err != nil {
			t.Fatal(err)
		}
		if id == "bad-signature" {
			old.Signature = permit.Signature
		}
		path, job := verifiedOfficialBackup(t, n, old)
		preserved = append(preserved, path)
		archive := filepath.Join(path, coldBackupArchive)
		switch id {
		case "prepared":
			job.State = "prepared"
			err = config.Write(filepath.Join(path, "job.json"), job)
		case "digest":
			job.Backup = domain.Hash("wrong")
			err = config.Write(filepath.Join(path, "job.json"), job)
		case "failed":
			err = config.Write(filepath.Join(path, "backup-result.json"), backupStreamResult{State: "failed"})
		case "missing-challenge":
			err = os.Remove(filepath.Join(path, "challenge.json"))
		case "linked":
			err = os.Link(archive, filepath.Join(path, "extra-link"))
		case "insecure":
			err = os.Chmod(archive, 0644)
		}
		if err != nil {
			t.Fatal(id, err)
		}
	}
	good, _ := verifiedOfficialBackup(t, n, previousOfficialPermit(t, permit, signer, "good"))
	if err := n.retireOfficialBackups(context.Background(), dir, current); err != nil {
		t.Fatal(err)
	}
	requireBackupEntry(t, good, coldBackupArchive, false)
	for _, path := range preserved {
		requireBackupEntry(t, path, coldBackupArchive, true)
		requireBackupEntry(t, path, backupRetirementFile, false)
	}
}

func TestOfficialBackupRetentionRequiresSafeReplacement(t *testing.T) {
	for _, failure := range []string{"cancelled", "server", "unverified", "signature", "digest", "missing", "empty", "invalid", "changed-job"} {
		t.Run(failure, func(t *testing.T) {
			n, rec, signer, key := nativeFixture(t)
			n.Policy.PruneOfficialWorkerBackups = new(true)
			permit := preparePermit(t, n, rec, signer, key)
			older, _ := verifiedOfficialBackup(t, n, previousOfficialPermit(t, permit, signer, "previous"))
			dir, current := verifiedOfficialBackup(t, n, permit)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			archive := filepath.Join(dir, coldBackupArchive)
			var err error
			switch failure {
			case "cancelled":
				cancel()
			case "server":
				n.Policy.Role = "foundation"
			case "unverified":
				current.State = "applying"
			case "signature":
				current.Permit.Signature = "invalid"
			case "digest":
				current.Backup = domain.Hash("changed")
			case "missing":
				err = os.Remove(archive)
			case "empty", "invalid":
				var data strings.Builder
				if failure == "empty" {
					w, err := age.Encrypt(&data, key.Recipient())
					if err != nil {
						t.Fatal(err)
					}
					if err := w.Close(); err != nil {
						t.Fatal(err)
					}
				} else {
					data.WriteString(strings.Repeat("x", 4096))
				}
				current.Backup = domain.Hash(data.String())
				err = os.WriteFile(archive, []byte(data.String()), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := config.Write(filepath.Join(dir, "job.json"), current); err != nil {
				t.Fatal(err)
			}
			if failure == "changed-job" {
				current.Fence = domain.Hash("changed")
			}
			if err := n.retireOfficialBackups(ctx, dir, current); err == nil && failure != "server" {
				t.Fatal("unsafe replacement accepted")
			}
			requireBackupEntry(t, older, coldBackupArchive, true)
			requireBackupEntry(t, older, backupRetirementFile, false)
		})
	}
}

func TestOfficialBackupRetentionRechecksKeeperAfterReceipt(t *testing.T) {
	n, rec, signer, key := nativeFixture(t)
	n.Policy.PruneOfficialWorkerBackups = new(true)
	permit := preparePermit(t, n, rec, signer, key)
	dir, current := verifiedOfficialBackup(t, n, permit)
	older, _ := verifiedOfficialBackup(t, n, previousOfficialPermit(t, permit, signer, "previous"))
	// The original keeper can still be read through an open descriptor
	// after it has disappeared from the expected recovery path.
	now := n.Now
	moved := false
	n.Now = func() time.Time {
		if _, err := os.Lstat(filepath.Join(older, backupRetirementFile)); err == nil && !moved {
			if err := os.Rename(dir, dir+".moved"); err != nil {
				t.Fatal(err)
			}
			moved = true
		}
		return now()
	}
	if err := n.retireOfficialBackups(context.Background(), dir, current); err == nil || !moved {
		t.Fatal("retirement did not stop after the keeper moved", err)
	}
	requireBackupEntry(t, older, coldBackupArchive, true)
}

func TestOfficialBackupRetentionHonorsOptOutAndRequiresClearFence(t *testing.T) {
	for _, mode := range []string{"disabled", "fenced"} {
		t.Run(mode, func(t *testing.T) {
			n, rec, signer, key := nativeFixture(t)
			if mode == "disabled" {
				n.Policy.PruneOfficialWorkerBackups = new(false)
			}
			rec.clearFence = mode != "fenced"
			permit := preparePermit(t, n, rec, signer, key)
			older, _ := verifiedOfficialBackup(t, n, previousOfficialPermit(t, permit, signer, "previous"))
			req := domain.UpgradeNativeRequest{Action: "prepare", ID: permit.Proposal.Challenge.ID, Permit: &permit}
			if _, err := n.Handle(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			req.Action = "apply"
			reply, err := n.Handle(context.Background(), req)
			if err != nil || reply.State != "verified" || reply.ResumeSafe != rec.clearFence {
				t.Fatal(reply, err)
			}
			requireBackupEntry(t, older, coldBackupArchive, true)
			requireBackupEntry(t, older, backupRetirementFile, false)
		})
	}
}

func TestOfficialRollbackPolicyEncoding(t *testing.T) {
	n, _, _, _ := nativeFixture(t)
	path := filepath.Join(filepath.Dir(n.Policy.StateDir), "policy.json")
	defaultHash := n.policyHash()
	for _, flag := range []*bool{nil, new(false), new(true)} {
		n.Policy.PruneOfficialWorkerBackups = flag
		if err := config.Write(path, n.Policy); err != nil {
			t.Fatal(err)
		}
		p, err := ReadPolicy(path)
		if err != nil || p.retireWorkerRollbacks() != (flag == nil || *flag) || nativePolicyHash(p) != n.policyHash() || (flag != nil && n.policyHash() == defaultHash) {
			t.Fatal("retention setting lost during policy read", err)
		}
	}
	if err := os.WriteFile(path, []byte(`{"prune_official_worker_backups":null}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPolicy(path); err == nil || !strings.Contains(err.Error(), "must be true or false") {
		t.Fatal("null treated as missing", err)
	}
	if (Policy{Role: "foundation"}).retireWorkerRollbacks() {
		t.Fatal("worker retention enabled on server")
	}
}

func TestLegacyOptOutCanVerifyButCannotPrune(t *testing.T) {
	n, _, record, job, _ := verificationFixture(t)
	n.Policy.PruneOfficialWorkerBackups = new(false)
	if n.Policy.retireWorkerRollbacks() || n.policyHash() == job.Permit.Proposal.Challenge.PolicySHA256 {
		t.Fatal("opt-out missing from new policy")
	}
	if _, err := n.verifyRollout(context.Background(), record); err != nil {
		t.Fatal("older omitted-false encoding stranded activation", err)
	}
	for _, mutate := range []func(*nativeJob){
		func(j *nativeJob) { j.State = "prepared" },
		func(j *nativeJob) { j.Permit.Proposal.Challenge.CurrentVersion = "0.3.93" },
		func(j *nativeJob) { j.Permit.Proposal.Challenge.PolicySHA256 = domain.Hash("wrong") },
	} {
		other := job
		mutate(&other)
		if n.verifiedPolicyMatches(other) {
			t.Fatal("unrelated receipt accepted as older verified opt-out")
		}
	}
}
