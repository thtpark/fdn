package upgrade

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
)

// rolloutKeeper lives for one install or one verification/acknowledgement. The
// open file prevents inode reuse across the network round trip. Never persist
// this as an alternative to reading and hashing the actual encrypted bytes.
type rolloutKeeper struct {
	file                *os.File
	state, dir, archive os.FileInfo
	identity            backupFileIdentity
	trust               string
	verified            backupCandidate
	expectedReceipt     *nativeJob
}

// Read the prepared archive in full before activation. If the installer
// subsequently verifies the new services in this same call, the only
// permissible receipt change for reuse is prepared -> verified. A separate
// receiver still has to read the archive for the server's final proof.
func (n *Native) verifyForInstall(ctx context.Context, directory string, job nativeJob, ca []byte, pin *rolloutKeeper) error {
	if pin == nil {
		return n.verifyColdBackup(directory, job.Backup)
	}
	id := job.Permit.Proposal.Challenge.ID
	if job.State != "prepared" || !domain.ValidOperation(id) || directory != filepath.Join(n.Policy.StateDir, id) ||
		!domain.ValidHash(job.Backup) {
		return domain.Fail(domain.Conflict, "prepared rollback does not match its installation")
	}
	if err := protected(filepath.Join(directory, coldBackupArchive), uint32(os.Geteuid())); err != nil {
		return err
	}
	root, err := os.OpenRoot(n.Policy.StateDir)
	if err != nil {
		return err
	}
	defer root.Close()
	state, err := privateBackupDirectory(root, ".")
	if err != nil {
		return err
	}
	dir, err := openBackupJob(root, id)
	if err != nil {
		return err
	}
	defer dir.Close()
	raw, err := readBackupMetadata(dir, "job.json")
	var original nativeJob
	if err != nil || config.Decode(raw, &original) != nil || original != job {
		return domain.Fail(domain.Conflict, "prepared receipt changed before activation")
	}
	pin.pin(state, dir, ca)
	proof := backupCandidate{name: id, issuedAt: job.Permit.IssuedAt, digest: job.Backup, jobSHA: domain.Hash(string(raw))}
	if !verifyBackupArchive(ctx, root, &proof) || unchangedBackupCandidate(dir, proof) != nil {
		return errors.Join(ctx.Err(), domain.Fail(domain.Conflict, "prepared native cold-backup bytes or receipt changed before installation"))
	}
	pin.verified = proof
	job.State = "verified"
	pin.expectedReceipt = &job
	return nil
}

// Pin before the full read. Failure to pin is harmless: the normal verification
// still has to succeed, and retirement will require a second full read.
func (p *rolloutKeeper) pin(state os.FileInfo, dir *os.Root, ca []byte) {
	folder, err := privateBackupDirectory(dir, ".")
	if err != nil {
		return
	}
	file, id, err := openBackupArchive(dir)
	if err != nil {
		return
	}
	before, err := file.Stat()
	if err != nil || id.ChangedNS <= 0 || before.ModTime().IsZero() {
		file.Close()
		return
	}
	p.file, p.state, p.dir, p.archive = file, state, folder, before
	p.identity, p.trust = id, domain.Hash(string(ca))
}

func (p *rolloutKeeper) close() {
	if p.file != nil {
		p.file.Close()
		p.file = nil
	}
}

// Called only after the ACK, lock acquisition and fresh signed candidate checks.
// Re-open the private name through unchangedBackupCandidate to recheck owner,
// type, links, device, inode, size, nanosecond ctime and journal digest. Also
// compare mtime on the held descriptor, independently of the pathname.
func (p *rolloutKeeper) reuse(state os.FileInfo, dir *os.Root, ca []byte, current *backupCandidate) bool {
	if p == nil || p.file == nil || p.identity != p.verified.file ||
		!os.SameFile(p.state, state) || p.trust != domain.Hash(string(ca)) {
		return false
	}
	folder, err := privateBackupDirectory(dir, ".")
	if err != nil || !os.SameFile(p.dir, folder) {
		return false
	}
	candidate := *current
	candidate.file = p.identity
	want := p.verified
	if p.expectedReceipt != nil {
		raw, err := readBackupMetadata(dir, "job.json")
		var actual nativeJob
		if err != nil || config.Decode(raw, &actual) != nil || actual != *p.expectedReceipt {
			return false
		}
		want.jobSHA = domain.Hash(string(raw))
	}
	if candidate != want || unchangedBackupCandidate(dir, candidate) != nil {
		return false
	}
	now, err := p.file.Stat()
	if err != nil || !os.SameFile(p.archive, now) || now.Mode() != p.archive.Mode() ||
		now.Size() != p.archive.Size() || !now.ModTime().Equal(p.archive.ModTime()) {
		return false
	}
	*current = candidate
	return true
}
