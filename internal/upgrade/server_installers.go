package upgrade

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"os"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/secure"
	"golang.org/x/sys/unix"
)

const installerZIP = "release.zip"

// An installer cache is distinct from rollback storage. Only prepare calls
// this code, under upgrade.lock, before admission or shutdown. A successful
// cleanup never substitutes for a fresh capacity check.
func (n *Native) recoverServerSpace(ctx context.Context, permit domain.UpgradePermit, check func() error, initial error, short *spaceShortfall) error {
	if n.Policy.KeepServerInstallerZIPs || (short.volume != "staging" && short.volume != "backup") {
		return initial
	}
	dir, err := os.Stat(n.Policy.StateDir)
	if err != nil {
		return initial
	}
	low, err := os.Stat(short.path)
	if err != nil || low.Sys().(*syscall.Stat_t).Dev != dir.Sys().(*syscall.Stat_t).Dev {
		return initial
	}
	enough := func() bool {
		var remaining *spaceShortfall
		return !errors.As(check(), &remaining) || remaining.path != short.path || remaining.volume != short.volume
	}
	if err := n.pruneServerInstallers(ctx, permit, enough); err != nil {
		log.Print("Server installer cleanup incomplete. Rechecking available space.")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return check()
}

// A normal upgrade removes at most one obsolete download. When a measured
// shortage would prevent the upgrade, reclaim oldest first and stop as soon
// as the original check passes. Limit both GitHub lookups and elapsed time.
func (n *Native) pruneServerInstallers(ctx context.Context, permit domain.UpgradePermit, enough func() bool) error {
	p, c := n.Policy, permit.Proposal.Challenge
	if p.Role != "foundation" || p.KeepServerInstallerZIPs {
		return nil
	}
	if c.Role != p.Role || c.TargetID != p.TargetID || c.InstanceID != p.InstanceID || c.TargetID != c.InstanceID ||
		c.Generation != 1 || c.PolicySHA256 != n.policyHash() || strings.HasPrefix(c.ID, "internal-") ||
		permit.Proposal.Release.Platform != runtime.GOOS+"-"+runtime.GOARCH || n.Catalog.HTTP == nil {
		return domain.Fail(domain.Denied, "server cleanup requires the exact official Foundation permit")
	}
	budget, limit := 12*time.Second, 3
	if enough != nil {
		budget, limit = time.Minute, 16
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	if err := protected(p.StateDir, uint32(os.Geteuid())); err != nil {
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
	device := uint64(info.Sys().(*syscall.Stat_t).Dev)
	authorized := func() bool { return n.Now().Unix()+30 < min(c.ExpiresAt, permit.ExpiresAt) }
	ca, err := secure.ReadPublic(p.CAFile, domain.MaxBody)
	if err != nil {
		return err
	}
	guard := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		current, err := os.Lstat(p.StateDir)
		if err != nil || !os.SameFile(info, current) || current.Mode().Perm()&0077 != 0 ||
			secure.CheckOwner(current) != nil || protected(p.StateDir, uint32(os.Geteuid())) != nil {
			return domain.Fail(domain.Conflict, "updater directory changed during server cleanup")
		}
		trust, err := secure.ReadPublic(p.CAFile, domain.MaxBody)
		if err != nil || !bytes.Equal(ca, trust) || VerifyPermit(permit, ca, n.Now()) != nil ||
			!authorized() || n.policyHash() != c.PolicySHA256 {
			return domain.Fail(domain.Conflict, "server cleanup approval expired or changed")
		}
		dir, err := openBackupJob(root, c.ID)
		if err != nil {
			return err
		}
		defer dir.Close()
		var challenge domain.UpgradeChallenge
		if _, err := dir.Lstat("job.json"); !os.IsNotExist(err) ||
			!decodeBackupMetadata(dir, "challenge.json", &challenge) || challenge != c {
			return domain.Fail(domain.Conflict, "server cleanup requires an unstarted local challenge")
		}
		version, commit, err := n.installed(ctx)
		if err != nil || version != c.CurrentVersion || commit != c.CurrentCommit {
			return domain.Fail(domain.Conflict, "installed server changed before cleanup")
		}
		return ctx.Err()
	}
	if err := guard(); err != nil {
		return err
	}
	entries, err := backupDirectoryEntries(root, 1024)
	if err != nil {
		return err
	}
	// Identify the actual predecessor from the signed transition to the
	// running server. A version gap cannot be inferred from tag ordering.
	read := func(name string) nativeJob {
		dir, err := openBackupJob(root, name)
		if err != nil {
			return nativeJob{}
		}
		defer dir.Close()
		job, _ := n.verifiedOfficialJob(dir, name, "", nativeJob{Permit: permit}, ca)
		return job
	}
	var running nativeJob
	var candidates []nativeJob
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := entry.Name()
		if !entry.IsDir() || name == c.ID || !domain.ValidOperation(name) || strings.HasPrefix(name, "internal-") {
			continue
		}
		job := read(name)
		if job.State != "verified" {
			continue
		}
		if job.Permit.Proposal.Release.Version == c.CurrentVersion {
			if running.State != "" {
				return domain.Fail(domain.Conflict, "ambiguous server upgrade history")
			}
			running = job
		} else if _, err := root.Lstat(name + "/" + installerZIP); err == nil {
			candidates = append(candidates, job)
		}
	}
	if running.State == "" {
		return nil
	}
	predecessor := running.Permit.Proposal.Challenge
	candidates = slices.DeleteFunc(candidates, func(old nativeJob) bool {
		order, err := CompareVersion(old.Permit.Proposal.Release.Version, predecessor.CurrentVersion)
		return err != nil || order >= 0 || old.Permit.IssuedAt >= running.Permit.IssuedAt
	})
	slices.SortFunc(candidates, func(a, b nativeJob) int {
		order, _ := CompareVersion(a.Permit.Proposal.Release.Version, b.Permit.Proposal.Release.Version)
		return order
	})
	// Reserve the last lookup for a more recent obsolete download so a
	// prefix of permanently unpublished releases cannot block every pass.
	if len(candidates) > limit {
		candidates[limit-1] = candidates[len(candidates)-1]
		candidates = candidates[:limit]
	}
	for _, old := range candidates {
		if enough != nil && enough() {
			break
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		name, release := old.Permit.Proposal.Challenge.ID, old.Permit.Proposal.Release
		dir, err := openBackupJob(root, name)
		if err != nil {
			continue
		}
		removed, err := removeServerInstaller(ctx, dir, device, n.Catalog, release, func() (bool, error) {
			if enough != nil && enough() {
				return false, nil
			}
			if err := guard(); err != nil {
				return false, err
			}
			if !sameInstallerDirectory(root, name, dir) || read(predecessor.ID) != running || read(name) != old {
				return false, domain.Fail(domain.Conflict, "server installation history changed before cleanup")
			}
			return true, ctx.Err()
		}, authorized)
		dir.Close()
		if err != nil {
			return err
		}
		if removed {
			log.Printf("Reclaimed verified Foundation installer ZIP for %s.", release.Version)
			if enough == nil {
				return nil
			}
		}
	}
	return nil
}

func sameInstallerDirectory(parent *os.Root, name string, pinned *os.Root) bool {
	linked, err := privateBackupDirectory(parent, name)
	current, currentErr := privateBackupDirectory(pinned, ".")
	return err == nil && currentErr == nil && os.SameFile(linked, current)
}

// A missing, replaced or unprovable file is never a cleanup target. Hash the
// ZIP against the signed and currently published digest, then compare every
// extracted leaf to the manifest inside that ZIP. Reopen all names just before
// unlink to detect replacements, hard links and changes during verification.
func removeServerInstaller(ctx context.Context, dir *os.Root, device uint64, catalog Catalog, release domain.UpgradeRelease, guard func() (bool, error), authorized func() bool) (bool, error) {
	file, id, err := openPrivateArtifact(dir, installerZIP)
	if err != nil {
		return false, nil
	}
	defer file.Close()
	if id.Device != device || id.Bytes != release.BundleBytes {
		return false, nil
	}
	bundle, err := openBackupJob(dir, "bundle")
	if err != nil {
		return false, nil
	}
	defer bundle.Close()
	published, err := catalog.Published(ctx, release.Version, release.Platform)
	if err != nil || published != release {
		return false, ctx.Err()
	}
	matches := func(f *os.File, size int64, expected string) bool {
		h := sha256.New()
		n, err := io.Copy(h, io.LimitReader(backupRead{ctx, f}, size+1))
		return err == nil && size == n && hex.EncodeToString(h.Sum(nil)) == expected
	}
	if !matches(file, id.Bytes, release.BundleSHA256) {
		return false, ctx.Err()
	}
	reader, err := zip.NewReader(file, id.Bytes)
	if err != nil {
		return false, nil
	}
	sums, err := bundleChecksums(reader, release)
	if err != nil {
		return false, nil
	}
	entries, err := backupDirectoryEntries(bundle, len(sums))
	if err != nil || len(entries) != len(sums) {
		return false, nil
	}
	files := make(map[string]backupFileIdentity, len(sums))
	for name, expected := range sums {
		f, member, err := openPrivateArtifact(bundle, name)
		if err != nil {
			return false, nil
		}
		ok := member.Bytes <= MaxBundleBytes && matches(f, member.Bytes, expected)
		if f.Close() != nil || !ok {
			return false, ctx.Err()
		}
		files[name] = member
	}
	if ok, err := guard(); !ok || err != nil {
		return false, err
	}
	unchanged := func(root *os.Root, name string, want backupFileIdentity) bool {
		f, actual, err := openPrivateArtifact(root, name)
		return err == nil && f.Close() == nil && actual == want
	}
	if !sameInstallerDirectory(dir, "bundle", bundle) {
		return false, nil
	}
	for name, member := range files {
		if !unchanged(bundle, name, member) {
			return false, nil
		}
	}
	handle, err := dir.Open(".")
	if err != nil {
		return false, err
	}
	defer handle.Close()
	if !unchanged(dir, installerZIP, id) || ctx.Err() != nil {
		return false, ctx.Err()
	}
	if !authorized() {
		return false, domain.Fail(domain.Conflict, "server cleanup approval expired")
	}
	if err := unix.Unlinkat(int(handle.Fd()), installerZIP, 0); err != nil {
		return false, err
	}
	return true, handle.Sync()
}
