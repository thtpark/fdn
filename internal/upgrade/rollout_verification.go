package upgrade

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/secure"
)

// RolloutVerifyPrefix reserves a status observation for a specific signed
// permit. It carries no install authority and cannot renew an expired permit.
const RolloutVerifyPrefix = "rollout-verify."

var errAwaitReceiver = domain.Fail(domain.Unavailable, "waiting for the activated receiver to verify its release")

// verifyRollout runs on the new receiver after all installations. Ordinary
// status queries stay inexpensive. All proof stays local except the original
// challenge, the two fingerprints and the current source and fence outcome.
func (n *Native) verifyRollout(ctx context.Context, record domain.UpgradePreflight) (domain.UpgradeNativeReply, error) {
	return n.verifyRolloutWithKeeper(ctx, record, nil)
}

func (n *Native) verifyRolloutWithKeeper(ctx context.Context, record domain.UpgradePreflight, keeper *rolloutKeeper) (domain.UpgradeNativeReply, error) {
	var empty domain.UpgradeNativeReply
	p, request := n.Policy, record.Request
	if err := p.Validate(); err != nil {
		return empty, err
	}
	if err := protected(p.StateDir, uint32(os.Geteuid())); err != nil {
		return empty, err
	}
	seconds := min(record.ExpiresAt-n.Now().Unix(), int64(domain.UpgradePreflightTTL))
	if seconds <= 0 {
		return empty, domain.Fail(domain.Conflict, "rollout verification is outside its observation window")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
	defer cancel()
	// Use the same lock order as the paired updater. The request-worker
	// already owns its process lock, independent of the services it checks.
	if p.EnableInternalSoftware {
		internal, err := secure.Acquire(filepath.Join(p.StateDir, "internal-updater.lock"))
		if err != nil {
			return empty, err
		}
		defer internal.Close()
	}
	lock, err := secure.Acquire(filepath.Join(p.StateDir, "upgrade.lock"))
	if err != nil {
		return empty, err
	}
	defer lock.Close()
	root, err := os.OpenRoot(p.StateDir)
	if err != nil {
		return empty, err
	}
	defer root.Close()
	info, err := privateBackupDirectory(root, ".")
	if err != nil {
		return empty, err
	}
	for _, path := range []string{"message-inflight.json", "restart-inflight.json"} {
		if _, err := root.Lstat(path); !os.IsNotExist(err) {
			return empty, domain.Fail(domain.Conflict, "pending native maintenance must settle before rollout verification")
		}
	}
	id := request.Native.ID
	dir, err := openBackupJob(root, id)
	if err != nil {
		return empty, err
	}
	defer dir.Close()
	var job nativeJob
	if !decodeBackupMetadata(dir, "job.json", &job) || job.State != "verified" {
		return empty, domain.Fail(domain.Conflict, "rollout lacks a verified native receipt")
	}
	permit := job.Permit
	c, release := permit.Proposal.Challenge, permit.Proposal.Release
	hash := domain.Hash(permit.Signature)
	// The binding generation may differ from the Founder's principal
	// generation for an approval from a separately enrolled device.
	if request.OperationID != RolloutVerifyPrefix+hash || permit.ActorID != record.FounderID ||
		record.FounderBindingID == record.FounderID && permit.ActorGeneration != record.FounderGeneration ||
		c.ID != id || c.InstanceID != p.InstanceID || c.TargetID != p.TargetID || c.Role != p.Role ||
		c.Generation != record.TargetGeneration || p.Role == "foundation" && c.Generation != 1 || !n.verifiedPolicyMatches(job) ||
		release.Platform != request.Platform {
		return empty, domain.Fail(domain.Denied, "rollout permit, target, policy or running receiver changed")
	}
	ca, err := secure.ReadPublic(p.CAFile, domain.MaxBody)
	if err != nil {
		return empty, err
	}
	// Reuse only the read side of the official archive checks. No pruning,
	// backup creation, service restart, admission or installation is possible.
	proof := n.officialBackupCandidate(dir, id, "", job, ca)
	if proof.digest != "" && (release.Version != domain.Version || release.Commit != domain.Commit) {
		// A transient source-probe error can leave the old process running
		// for another poll. Only the new image can settle this observation.
		if order, err := CompareVersion(release.Version, domain.Version); err == nil && order > 0 {
			return empty, errAwaitReceiver
		}
		return empty, domain.Fail(domain.Denied, "rollout receiver differs from the activated release")
	}
	if keeper != nil && proof.digest != "" {
		keeper.pin(info, dir, ca)
	}
	if proof.digest == "" || !verifyBackupArchive(ctx, root, &proof) {
		return empty, errors.Join(ctx.Err(), domain.Fail(domain.Conflict, "rollout encrypted backup or receipt is missing or changed"))
	}
	reply, err := n.verify(ctx, job)
	if err != nil {
		return empty, err
	}
	// Doctor and backup reads may be slow. Check that the files named on
	// disk still match the pinned evidence before reporting success.
	current, err := os.Lstat(p.StateDir)
	if err != nil || !os.SameFile(info, current) || protected(p.StateDir, uint32(os.Geteuid())) != nil {
		return empty, domain.Fail(domain.Conflict, "rollout evidence directory changed")
	}
	pinned, err := secure.ReadPublic(p.CAFile, domain.MaxBody)
	if err != nil || !bytes.Equal(ca, pinned) {
		return empty, domain.Fail(domain.Denied, "rollout trust changed during verification")
	}
	final, err := openBackupJob(root, id)
	if err != nil {
		return empty, err
	}
	defer final.Close()
	fresh := n.officialBackupCandidate(final, id, "", job, ca)
	fresh.file = proof.file
	if fresh != proof || unchangedBackupCandidate(final, proof) != nil {
		return empty, domain.Fail(domain.Conflict, "rollout receipt or backup changed during verification")
	}
	if !reply.ResumeSafe || n.Now().Unix() >= record.ExpiresAt {
		return empty, domain.Fail(domain.Conflict, "rollout verification is fenced or expired")
	}
	reply.Code, reply.Challenge = hash, &c
	if keeper != nil && ctx.Err() == nil {
		keeper.verified = proof
	}
	return reply, ctx.Err()
}
