package upgrade

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/secure"
	"golang.org/x/sys/unix"
)

// Only the official prepare path invokes this, under upgrade.lock and before
// the start lease. A failed capacity check is the sole trigger. The final
// post-lease check, the writer reserve and interrupted-job handling stay intact.
func (n *Native) ensureUpgradeSpace(ctx context.Context, permit domain.UpgradePermit, check func() error) error {
	initial := check()
	var short *spaceShortfall
	p := n.Policy
	if !errors.As(initial, &short) {
		return initial
	}
	if p.Role == "foundation" {
		return n.recoverServerSpace(ctx, permit, check, initial, short)
	}
	if p.Role != "agent" {
		return initial
	}
	c := permit.Proposal.Challenge
	if c.Role != p.Role || c.InstanceID != p.InstanceID || c.TargetID != p.TargetID || c.PolicySHA256 != n.policyHash() || !domain.ValidOperation(c.ID) || strings.HasPrefix(c.ID, "internal-") {
		return initial
	}
	fence, err := n.waitIdle(ctx)
	if err != nil {
		return errors.Join(initial, err)
	}
	lock, err := n.lockApplication()
	if err != nil {
		return errors.Join(initial, err)
	}
	defer lock.Close()
	guard := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		ca, err := secure.ReadPublic(p.CAFile, domain.MaxBody)
		if err != nil {
			return err
		}
		if err = VerifyPermit(permit, ca, n.Now()); err != nil {
			return err
		}
		if n.Now().Unix()+30 >= min(c.ExpiresAt, permit.ExpiresAt) {
			return domain.Fail(domain.Conflict, "worker cleanup requires an unexpired upgrade approval")
		}
		gen, err := n.target(ctx)
		if err != nil {
			return err
		}
		version, commit, err := n.installed(ctx)
		if err != nil {
			return err
		}
		current, safe, err := n.idleState(ctx)
		if err != nil {
			return err
		}
		if !safe || current != fence || gen != c.Generation || version != c.CurrentVersion || commit != c.CurrentCommit {
			return domain.Fail(domain.Conflict, "worker changed or fenced during space recovery")
		}
		if n.Now().Unix()+30 >= min(c.ExpiresAt, permit.ExpiresAt) {
			return domain.Fail(domain.Conflict, "worker cleanup approval expired during inspection")
		}
		return nil
	}
	if err = guard(); err != nil {
		return errors.Join(initial, err)
	}
	// Release space on the deficient filesystem only. Never credit nominal
	// file sizes or assume that an unlink freed physical blocks.
	recovered := map[uint64]bool{}
	for {
		info, err := os.Stat(short.path)
		if err != nil {
			return err
		}
		device := uint64(info.Sys().(*syscall.Stat_t).Dev)
		if recovered[device] {
			return check()
		}
		recovered[device] = true
		var probeErr error
		enough := func() bool {
			if probeErr != nil {
				return true
			}
			err := n.requireSpace(short.path, short.volume, short.needed)
			var deficit *spaceShortfall
			if err != nil && !errors.As(err, &deficit) {
				probeErr = err
				return true
			}
			return err == nil
		}
		state, err := os.Stat(p.StateDir)
		if err != nil {
			return err
		}
		if uint64(state.Sys().(*syscall.Stat_t).Dev) == device && !enough() {
			if err = n.reclaimOldRollbacks(ctx, permit, guard, enough); err != nil {
				return err
			}
		}
		// A local Founder upgrade also uses an agent policy. Its OS account's
		// general developer caches do not belong to an unattended worker.
		if n.cleanCaches != nil && permit.ActorID != c.TargetID && !enough() {
			if err = n.cleanCaches(ctx, device, guard, enough); err != nil {
				return err
			}
		}
		if probeErr != nil {
			return probeErr
		}
		err = check()
		if !errors.As(err, &short) {
			return err
		}
	}
}

type cacheFamily struct {
	relative string
	levels   int
	newHash  func() hash.Hash
	suffix   string
}

// Only exact, content-addressed payloads in the installed user's build and
// package caches. Keep recent entries, configuration, action indexes, source
// trees, sign-ins, installed providers, package stores and workspace caches.
var reclaimableCaches = []cacheFamily{
	{".cache/go-build", 1, sha256.New, "-d"},
	{"Library/Caches/go-build", 1, sha256.New, "-d"},
	{".npm/_cacache/content-v2/sha512", 2, sha512.New, ""},
}

func (n *Native) reclaimWorkerCaches(ctx context.Context, device uint64, guard func() error, enough func() bool) error {
	p := n.Policy
	if p.Role != "agent" {
		return nil
	}
	uid, _, err := p.account()
	if err != nil {
		return err
	}
	var w config.Worker
	var id config.IdentityService
	if err = n.readConfig(p.ConfigFile, &w); err != nil {
		return err
	}
	if err = n.readConfig(p.IdentityConfig, &id); err != nil {
		return err
	}
	keep := []string{id.StateDir, id.Socket, p.StateDir, p.BinaryDir, p.Prefix, p.CAFile, p.ServiceOptions,
		p.ConfigFile, p.IdentityConfig, p.DistributionPublicKeyFile}
	for _, worker := range []config.Worker{w, id.Worker} {
		keep = append(keep, worker.StateDir, worker.WorkspaceRoot, worker.CredentialFile, worker.IdentitySocket, worker.CAFile)
		for _, v := range worker.ProviderPaths {
			keep = append(keep, v)
		}
	}
	for _, family := range reclaimableCaches {
		if enough() {
			break
		}
		path := filepath.Join(p.Home, family.relative)
		if info, err := os.Lstat(path); err != nil || !info.IsDir() || !cacheOutsideRequired(path, keep, p.BackupPaths) {
			continue
		}
		if err := guard(); err != nil {
			return err
		}
		sweep := cacheSweep{family: family, uid: uint32(uid), device: device, cutoff: n.Now().Add(-24 * time.Hour), enough: enough, guard: guard,
			home: p.Home, keep: keep, roots: p.BackupPaths}
		if err := sweep.scan(ctx, path, "", 0); err != nil {
			return err
		}
	}
	return nil
}

func cacheOutsideRequired(path string, keep, roots []string) bool {
	// A broader archive root may omit known regenerable children during a
	// snapshot. Deletion needs a stricter boundary in both directions.
	for _, paths := range [][]string{keep, roots} {
		for _, required := range paths {
			if required == "" {
				continue
			}
			if !filepath.IsAbs(required) || filepath.Clean(required) != required || cacheOverlap(path, required) {
				return false
			}
			// Configured workspaces and provider executables may be links. Even
			// when a leaf is missing, resolve any existing parent aliases first.
			base := required
			for {
				_, err := os.Lstat(base)
				if err == nil {
					break
				}
				if !os.IsNotExist(err) || filepath.Dir(base) == base {
					return false
				}
				base = filepath.Dir(base)
			}
			resolved, err := filepath.EvalSymlinks(base)
			if err != nil || cacheOverlap(path, filepath.Join(resolved, strings.TrimPrefix(required, base))) {
				return false
			}
		}
	}
	return true
}

func cacheOverlap(path, other string) bool {
	// Conservatively cover case-insensitive home volumes.
	path, other = strings.ToLower(path), strings.ToLower(other)
	return inside(path, other) || inside(other, path)
}

type cacheSweep struct {
	family      cacheFamily
	uid         uint32
	device      uint64
	cutoff      time.Time
	enough      func() bool
	guard       func() error
	lastCheck   time.Time
	scanned     int
	home        string
	keep, roots []string
	marker      os.FileInfo
}

const goCacheHeader = "This directory holds cached build artifacts from the Go build system."

func (s *cacheSweep) cacheMarker() os.FileInfo {
	root := filepath.Join(s.home, s.family.relative)
	path := filepath.Join(root, "README")
	goBuild := s.family.suffix == "-d"
	if !goBuild {
		path = filepath.Join(s.home, ".npm", "_cacache", "index-v5")
	}
	if protected(path, s.uid) != nil {
		return nil
	}
	marker, err := os.Lstat(path)
	if err != nil {
		return nil
	}
	stat := marker.Sys().(*syscall.Stat_t)
	if stat.Uid != s.uid || uint64(stat.Dev) != s.device {
		return nil
	}
	if !goBuild {
		if !marker.IsDir() {
			return nil
		}
		return marker
	}
	if !marker.Mode().IsRegular() || stat.Nlink != 1 || marker.Size() > 4096 {
		return nil
	}
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(marker, info) {
		return nil
	}
	var header [len(goCacheHeader)]byte
	if _, err := io.ReadFull(f, header[:]); err != nil || string(header[:]) != goCacheHeader {
		return nil
	}
	return marker
}

func (s *cacheSweep) inCache(path string) bool {
	if !filepath.IsAbs(s.home) || filepath.Clean(s.home) != s.home || s.home == "/" || !inside(s.home, path) {
		return false
	}
	for dir := path; ; dir = filepath.Dir(dir) {
		for _, marker := range []string{".git", ".hg", ".svn"} {
			if _, err := os.Lstat(filepath.Join(dir, marker)); !os.IsNotExist(err) {
				return false
			}
		}
		if dir == s.home {
			return true
		}
	}
}

func (s *cacheSweep) scan(ctx context.Context, path, prefix string, level int) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if protected(path, s.uid) != nil || !s.inCache(path) {
		return nil
	}
	if level == 0 {
		if path != filepath.Join(s.home, s.family.relative) || !cacheOutsideRequired(path, s.keep, s.roots) {
			return nil
		}
		s.marker = s.cacheMarker()
		if s.marker == nil {
			return nil
		}
	}
	dir, err := os.OpenFile(path, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil
	}
	defer dir.Close()
	st, err := dir.Stat()
	if err != nil || st.Sys().(*syscall.Stat_t).Uid != s.uid || uint64(st.Sys().(*syscall.Stat_t).Dev) != s.device {
		return nil
	}
	for {
		items, readErr := dir.ReadDir(128)
		for _, entry := range items {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			s.scanned++
			if s.scanned > 250000 || s.enough() {
				return nil
			}
			name := entry.Name()
			if level < s.family.levels {
				if entry.IsDir() && len(name) == 2 && hexName(name) {
					if err := s.scan(ctx, filepath.Join(path, name), prefix+name, level+1); err != nil {
						return err
					}
				}
				continue
			}
			if !entry.Type().IsRegular() {
				continue
			}
			raw, ok := strings.CutSuffix(name, s.family.suffix)
			if !ok || !hexName(raw) {
				continue
			}
			if s.family.levels == 1 {
				if !strings.HasPrefix(raw, prefix) {
					continue
				}
			} else {
				raw = prefix + raw
			}
			if len(raw) != s.family.newHash().Size()*2 {
				continue
			}
			expected, _ := hex.DecodeString(raw)
			if err := s.removeBlob(ctx, dir, st, name, expected); err != nil {
				return err
			}
		}
		if readErr != nil {
			return nil
		}
	}
}

func hexName(name string) bool {
	if name == "" || strings.ToLower(name) != name {
		return false
	}
	_, err := hex.DecodeString(name)
	return err == nil
}

func (s *cacheSweep) removeBlob(ctx context.Context, dir *os.File, folder os.FileInfo, name string, digest []byte) error {
	d := int(dir.Fd())
	var before, after unix.Stat_t
	if unix.Fstatat(d, name, &before, unix.AT_SYMLINK_NOFOLLOW) != nil || before.Mode&unix.S_IFMT != unix.S_IFREG || before.Mode&0022 != 0 || before.Uid != s.uid || uint64(before.Dev) != s.device || before.Nlink != 1 || before.Size <= 0 || before.Size > 512*spaceMiB || before.Mtim.Sec >= s.cutoff.Unix() || before.Atim.Sec >= s.cutoff.Unix() {
		return nil
	}
	fd, err := unix.Openat(d, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	if unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB) != nil || unix.Fstat(fd, &after) != nil || before.Dev != after.Dev || before.Ino != after.Ino || before.Ctim != after.Ctim {
		return nil
	}
	h := s.family.newHash()
	size, err := io.Copy(h, io.LimitReader(file, before.Size+1))
	if err != nil || size != before.Size || !bytes.Equal(h.Sum(nil), digest) {
		return nil
	}
	if time.Since(s.lastCheck) > time.Second {
		if err = s.guard(); err != nil {
			return err
		}
		if !cacheOutsideRequired(filepath.Join(s.home, s.family.relative), s.keep, s.roots) {
			return domain.Fail(domain.Conflict, "protected worker paths changed during cache cleanup")
		}
		s.lastCheck = time.Now()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if s.enough() {
		return nil
	}
	current, err := os.Lstat(dir.Name())
	if err != nil || !os.SameFile(current, folder) || protected(dir.Name(), s.uid) != nil ||
		!s.inCache(dir.Name()) || !os.SameFile(s.marker, s.cacheMarker()) {
		return nil
	}
	if unix.Fstatat(d, name, &after, unix.AT_SYMLINK_NOFOLLOW) != nil || before.Dev != after.Dev || before.Ino != after.Ino || before.Ctim != after.Ctim || before.Mtim != after.Mtim || before.Size != after.Size || after.Nlink != 1 {
		return nil
	}
	return unix.Unlinkat(d, name, 0)
}
