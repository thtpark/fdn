package upgrade

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"filippo.io/age"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/secure"
)

// retireOfficialBackups runs under upgrade.lock only after a successful worker
// install has durably recorded its verified job. Both direct and mailbox-based
// official upgrades produce these same records. A receipt from the paired
// software bridge cannot authorize, or be retired by, this path.
func (n *Native) retireOfficialBackups(ctx context.Context, directory string, job nativeJob) error {
	p := n.Policy
	if p.Role != "agent" || !p.PruneOfficialWorkerBackups {
		return nil
	}
	permit := job.Permit
	c := permit.Proposal.Challenge
	if job.State != "verified" || !domain.ValidOperation(c.ID) || strings.HasPrefix(c.ID, "internal-") ||
		directory != filepath.Join(p.StateDir, c.ID) || c.InstanceID != p.InstanceID || c.TargetID != p.TargetID ||
		c.Role != p.Role || c.PolicySHA256 != n.policyHash() || permit.Proposal.Release.Platform != runtime.GOOS+"-"+runtime.GOARCH {
		return domain.Fail(domain.Conflict, "backup retention requires the verified local worker upgrade")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := protected(p.StateDir, uint32(os.Geteuid())); err != nil {
		return err
	}
	ca, err := secure.ReadPublic(p.CAFile, domain.MaxBody)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(p.StateDir)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := privateBackupDirectory(root, ".")
	if err != nil {
		return err
	}
	entries, err := backupDirectoryEntries(root, 1024)
	if err != nil {
		return err
	}
	legacy := p
	legacy.PruneOfficialWorkerBackups = false
	legacyHash := nativePolicyHash(legacy)
	plan := backupRetirementPlan{root: root}
	plan.prove = func(dir *os.Root, name string) backupCandidate {
		candidate := n.officialBackupCandidate(dir, name, legacyHash, job, ca)
		if candidate.digest == "" {
			return backupCandidate{}
		}
		// A descriptor pins the original directory even if it has been moved
		// out of the backup tree. Require both names to remain bound too.
		onPath, err := privateBackupDirectory(root, name)
		if err != nil {
			return backupCandidate{}
		}
		pinned, err := privateBackupDirectory(dir, ".")
		if err != nil || !os.SameFile(onPath, pinned) {
			return backupCandidate{}
		}
		return candidate
	}
	keeper, err := openBackupJob(root, c.ID)
	if err != nil {
		return err
	}
	defer keeper.Close()
	keep := plan.prove(keeper, c.ID)
	if keep.digest == "" {
		return domain.Fail(domain.Conflict, "current verified worker rollback is missing or inconsistent")
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := entry.Name()
		if !entry.IsDir() || name == c.ID || !domain.ValidOperation(name) || strings.HasPrefix(name, "internal-") {
			continue
		}
		dir, err := openBackupJob(root, name)
		if err != nil {
			continue
		}
		old := plan.prove(dir, name)
		dir.Close()
		if old.digest == "" {
			continue
		}
		// Avoid hashing the new archive at all if nothing can be retired.
		if keep.file.Bytes == 0 && !verifyBackupArchive(ctx, plan.root, &keep) {
			return errors.Join(ctx.Err(), domain.Fail(domain.Conflict, "current worker rollback could not be verified"))
		}
		if !verifyBackupArchive(ctx, plan.root, &old) {
			continue
		}
		dir, err = openBackupJob(root, name)
		if err != nil {
			return err
		}
		check := func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := protected(p.StateDir, uint32(os.Geteuid())); err != nil {
				return err
			}
			onPath, err := os.Lstat(p.StateDir)
			if err != nil || !os.SameFile(info, onPath) || onPath.Mode().Perm()&0077 != 0 || secure.CheckOwner(onPath) != nil {
				return domain.Fail(domain.Conflict, "worker backup root changed before retirement")
			}
			pinned, err := secure.ReadPublic(p.CAFile, domain.MaxBody)
			if err != nil || !bytes.Equal(ca, pinned) {
				return domain.Fail(domain.Conflict, "updater trust changed before retirement")
			}
			if err := plan.recheck(keeper, keep); err != nil {
				return err
			}
			return plan.recheck(dir, old)
		}
		receipt := backupRetirementReceipt{
			Backup:          retiredBackup{JournalSHA256: old.jobSHA, ArchiveSHA256: old.digest, Archive: old.file},
			TriggerPermitID: c.ID, TriggerPermitSHA: domain.Hash(permit.Signature),
		}
		if err := errors.Join(pruneBackup(dir, old, receipt, check), dir.Close()); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (n *Native) officialBackupCandidate(dir *os.Root, name, legacyHash string, current nativeJob, ca []byte) backupCandidate {
	var job nativeJob
	raw, err := readBackupMetadata(dir, "job.json")
	if err != nil || config.Decode(raw, &job) != nil || job.State != "verified" || !domain.ValidHash(job.Backup) {
		return backupCandidate{}
	}
	// Foundation has no worker session fence. Worker receipts always carry
	// the digest of the original, observed fence (including an idle one).
	if n.Policy.Role == "foundation" && job.Fence != "" || n.Policy.Role != "foundation" && !domain.ValidHash(job.Fence) {
		return backupCandidate{}
	}
	permit, trigger := job.Permit, current.Permit
	c, next := permit.Proposal.Challenge, trigger.Proposal.Challenge
	var retained domain.UpgradeChallenge
	var result backupStreamResult
	if c.ID != name || c.InstanceID != next.InstanceID || c.TargetID != next.TargetID || c.Role != next.Role ||
		c.Generation != next.Generation || (c.PolicySHA256 != next.PolicySHA256 && c.PolicySHA256 != legacyHash) ||
		permit.ActorID != trigger.ActorID || permit.ActorGeneration != trigger.ActorGeneration ||
		permit.Proposal.Release.Platform != trigger.Proposal.Release.Platform || permit.IssuedAt <= 0 || permit.IssuedAt > c.ExpiresAt ||
		verifyPermit(permit, ca, n.Now(), true) != nil ||
		!decodeBackupMetadata(dir, "challenge.json", &retained) || retained != c ||
		!decodeBackupMetadata(dir, "backup-result.json", &result) || result.State != "complete" || result.Error != "" {
		return backupCandidate{}
	}
	if name == next.ID {
		if job != current {
			return backupCandidate{}
		}
	} else {
		previous := permit.Proposal.Release
		order, err := CompareVersion(previous.Version, next.CurrentVersion)
		if err != nil || order > 0 || order == 0 && previous.Commit != next.CurrentCommit || permit.IssuedAt >= trigger.IssuedAt {
			return backupCandidate{}
		}
	}
	file, identity, err := openBackupArchive(dir)
	if err != nil {
		return backupCandidate{}
	}
	header, err := age.ExtractHeader(io.LimitReader(file, 4096))
	// A nonempty age v1 payload must contain more than a 16-byte nonce
	// and the final 16-byte authentication tag after its complete header.
	if file.Close() != nil || err != nil || !bytes.HasPrefix(header, []byte("age-encryption.org/v1\n-> X25519 ")) ||
		identity.Bytes <= int64(len(header))+32 {
		return backupCandidate{}
	}
	return backupCandidate{name: name, issuedAt: permit.IssuedAt, digest: job.Backup, jobSHA: domain.Hash(string(raw))}
}
