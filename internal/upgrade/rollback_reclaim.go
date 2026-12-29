package upgrade

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/secure"
)

type rollbackPressure struct {
	permit domain.UpgradePermit
	guard  func() error
	enough func() bool
}

var errRollbackSpaceRecovered = errors.New("rollback retirement no longer needed")

func oldestRollbackFirst(a, b backupCandidate) int {
	if order := cmp.Compare(a.issuedAt, b.issuedAt); order != 0 {
		return order
	}
	return cmp.Compare(a.name, b.name)
}

// Called only for an actual shortage under the native maintenance locks,
// before stopping services. The incoming permit has no backup yet. Only an
// earlier verified installation of the exact running source can be the keeper.
func (n *Native) reclaimOldRollbacks(ctx context.Context, permit domain.UpgradePermit, guard func() error, enough func() bool) error {
	if !n.Policy.retireWorkerRollbacks() {
		return nil
	}
	if guard == nil || enough == nil {
		return domain.Fail(domain.Invalid, "rollback cleanup requires a live worker and capacity check")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if enough() {
		return nil
	}
	keeper, err := n.currentRollbackForReclaim(ctx, permit)
	if err != nil || keeper.State != "verified" {
		return err
	}
	pressure := &rollbackPressure{permit: permit, enough: enough}
	pressure.guard = func() error {
		if err := guard(); err != nil {
			return err
		}
		fresh, err := n.currentRollbackForReclaim(ctx, permit)
		if err != nil {
			return err
		}
		if fresh != keeper {
			return domain.Fail(domain.Conflict, "current worker rollback changed during space recovery")
		}
		return ctx.Err()
	}
	dir := filepath.Join(n.Policy.StateDir, keeper.Permit.Proposal.Challenge.ID)
	// No pin from verification: hash both keeper and old archives from disk.
	return n.retireVerifiedRollbacks(ctx, dir, keeper, nil, pressure)
}

func (n *Native) currentRollbackForReclaim(ctx context.Context, permit domain.UpgradePermit) (nativeJob, error) {
	var none, keeper nativeJob
	p, c := n.Policy, permit.Proposal.Challenge
	if err := p.Validate(); err != nil {
		return none, err
	}
	if !p.retireWorkerRollbacks() || c.Role != p.Role || c.InstanceID != p.InstanceID || c.TargetID != p.TargetID ||
		strings.HasPrefix(c.ID, "internal-") || c.PolicySHA256 != n.policyHash() ||
		permit.Proposal.Release.Platform != runtime.GOOS+"-"+runtime.GOARCH || permit.IssuedAt <= 0 || permit.IssuedAt > c.ExpiresAt {
		return none, domain.Fail(domain.Denied, "space recovery requires the exact official worker permit")
	}
	if err := protected(p.StateDir, uint32(os.Geteuid())); err != nil {
		return none, err
	}
	ca, err := secure.ReadPublic(p.CAFile, domain.MaxBody)
	if err != nil {
		return none, err
	}
	if err := VerifyPermit(permit, ca, n.Now()); err != nil {
		return none, err
	}
	root, err := os.OpenRoot(p.StateDir)
	if err != nil {
		return none, err
	}
	defer root.Close()
	if _, err := privateBackupDirectory(root, "."); err != nil {
		return none, err
	}
	request, err := openBackupJob(root, c.ID)
	if err != nil {
		return none, err
	}
	defer request.Close()
	var challenge domain.UpgradeChallenge
	if _, err := request.Lstat("job.json"); !os.IsNotExist(err) ||
		!decodeBackupMetadata(request, "challenge.json", &challenge) || challenge != c {
		return none, domain.Fail(domain.Conflict, "space recovery requires an unstarted local challenge")
	}
	entries, err := backupDirectoryEntries(root, 1024)
	if err != nil {
		return none, err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return none, err
		}
		name := entry.Name()
		if name == c.ID || !entry.IsDir() || !domain.ValidOperation(name) || strings.HasPrefix(name, "internal-") {
			continue
		}
		dir, err := openBackupJob(root, name)
		if err != nil {
			return none, nil
		}
		var job nativeJob
		valid := decodeBackupMetadata(dir, "job.json", &job)
		previous, release := job.Permit.Proposal.Challenge, job.Permit.Proposal.Release
		if !valid || job.State != "verified" || release.Version != c.CurrentVersion || release.Commit != c.CurrentCommit ||
			previous.InstanceID != c.InstanceID || previous.Role != c.Role || previous.TargetID != c.TargetID {
			dir.Close()
			continue
		}
		_, intent := dir.Lstat(backupRetirementFile)
		matches := keeper.State == "" && os.IsNotExist(intent) && previous.Generation == c.Generation &&
			previous.PolicySHA256 == c.PolicySHA256 && release.Platform == permit.Proposal.Release.Platform &&
			job.Permit.ActorID == permit.ActorID && job.Permit.ActorGeneration == permit.ActorGeneration &&
			job.Permit.IssuedAt < permit.IssuedAt && n.officialBackupCandidate(dir, name, "", job, ca).digest != ""
		dir.Close()
		if !matches {
			return none, nil
		}
		keeper = job
	}
	if keeper.State == "" {
		return none, nil
	}
	version, commit, err := n.installed(ctx)
	if err != nil || version != c.CurrentVersion || commit != c.CurrentCommit {
		return none, errors.Join(err, domain.Fail(domain.Conflict, "worker source changed before space recovery"))
	}
	generation, err := n.target(ctx)
	if err != nil || generation != c.Generation {
		return none, errors.Join(err, domain.Fail(domain.Conflict, "worker identity changed before space recovery"))
	}
	return keeper, nil
}
