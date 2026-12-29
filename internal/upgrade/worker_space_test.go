package upgrade

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func TestWorkerSpaceReclaimsBeforeLeaseOnlyOnActualShortfall(t *testing.T) {
	for _, stage := range []string{"staging", "backup", "sufficient"} {
		t.Run(stage, func(t *testing.T) {
			n, rec, signer, key := nativeFixture(t)
			rec.clearFence = true
			permit := preparePermit(t, n, rec, signer, key)
			keeper, current := verifiedOfficialBackup(t, n, previousOfficialPermit(t, permit, signer, "keep"))
			older, _ := verifiedOfficialBackup(t, n, reclaimPredecessor(t, current.Permit, signer, "old", "0.3.0"))
			dir := filepath.Join(n.Policy.StateDir, permit.Proposal.Challenge.ID)
			n.freeBytes = func(path string) (int64, error) {
				_, active := os.Stat(filepath.Join(older, coldBackupArchive))
				_, staged := os.Stat(filepath.Join(dir, "bundle"))
				if path == dir && active == nil && (stage == "staging" || stage == "backup" && staged == nil) {
					return 11 * spaceMiB, nil
				}
				return 1 << 40, nil
			}
			n.cleanCaches = func(context.Context, uint64, func() error, func() bool) error {
				t.Fatal("unnecessary cache cleanup")
				return nil
			}
			lease := n.Lease
			issued := false
			n.Lease = func(ctx context.Context, req domain.UpgradeLeaseRequest) (domain.UpgradeLease, error) {
				requireBackupEntry(t, older, coldBackupArchive, stage == "sufficient")
				requireBackupEntry(t, keeper, coldBackupArchive, true)
				issued = true
				return lease(ctx, req)
			}
			v, err := n.Handle(context.Background(), domain.UpgradeNativeRequest{ID: permit.Proposal.Challenge.ID, Action: "prepare", Permit: &permit})
			if err != nil || !issued || v.State != "prepared" {
				t.Fatal(issued, v.State, err)
			}
		})
	}
}

func TestWorkerSpaceCacheFallbackRemeasuresAndStops(t *testing.T) {
	n, rec, signer, key := nativeFixture(t)
	rec.clearFence = true
	permit := preparePermit(t, n, rec, signer, key)
	keeper, _ := verifiedOfficialBackup(t, n, previousOfficialPermit(t, permit, signer, "keep"))
	room := false
	calls := 0
	n.freeBytes = func(string) (int64, error) {
		if room {
			return 1 << 40, nil
		}
		return spaceMiB, nil
	}
	n.cleanCaches = func(ctx context.Context, dev uint64, guard func() error, enough func() bool) error {
		calls++
		if err := guard(); err != nil {
			return err
		}
		if enough() {
			t.Fatal("shortage not detected")
		}
		requireBackupEntry(t, keeper, coldBackupArchive, true)
		room = true
		if !enough() {
			t.Fatal("expected fresh space measurement")
		}
		return nil
	}
	if err := n.ensureUpgradeSpace(context.Background(), permit, func() error { return n.checkStagingSpace(n.Policy.StateDir, 1024) }); err != nil || calls != 1 {
		t.Fatal(calls, err)
	}
}

func TestWorkerSpaceProtectsInvalidPermitAndActiveWork(t *testing.T) {
	n, rec, signer, key := nativeFixture(t)
	rec.clearFence = true
	permit := preparePermit(t, n, rec, signer, key)
	n.freeBytes = func(string) (int64, error) { return spaceMiB, nil }
	n.cleanCaches = func(context.Context, uint64, func() error, func() bool) error {
		t.Fatal("cleanup was not authorized")
		return nil
	}
	check := func() error { return n.checkStagingSpace(n.Policy.StateDir, 1024) }
	invalid := permit
	invalid.Signature = "invalid"
	if err := n.ensureUpgradeSpace(context.Background(), invalid, check); err == nil {
		t.Fatal("invalid permit")
	}
	rec.clearFence = false
	if err := n.ensureUpgradeSpace(context.Background(), permit, check); err == nil {
		t.Fatal("ignored fence")
	}
	rec.clearFence = true
	lock, err := n.lockApplication()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err = n.ensureUpgradeSpace(context.Background(), permit, check); err == nil {
		t.Fatal("occupied slot")
	}
}

func TestWorkerSpaceSkipsFounderAccountCaches(t *testing.T) {
	n, rec, signer, key := nativeFixture(t)
	rec.clearFence = true
	permit := preparePermit(t, n, rec, signer, key)
	permit.ActorID = permit.Proposal.Challenge.TargetID
	var err error
	permit.Signature, err = SignPermit(permit, signer)
	if err != nil {
		t.Fatal(err)
	}
	n.freeBytes = func(string) (int64, error) { return spaceMiB, nil }
	n.cleanCaches = func(context.Context, uint64, func() error, func() bool) error {
		t.Fatal("scanned the Founder's developer caches")
		return nil
	}
	check := func() error { return n.checkStagingSpace(n.Policy.StateDir, 1024) }
	var short *spaceShortfall
	if err = n.ensureUpgradeSpace(context.Background(), permit, check); !errors.As(err, &short) {
		t.Fatal(err)
	}
}

// HOME in these tests is always a synthetic native fixture directory.
func markTestCache(t *testing.T, home string, kind cacheFamily) string {
	t.Helper()
	path := filepath.Join(home, ".npm", "_cacache", "index-v5")
	if kind.suffix == "-d" {
		path = filepath.Join(home, kind.relative, "README")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(goCacheHeader+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	} else if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCacheSweepVerifiesContentsAndPreservesUncertainFiles(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("non-root caches only")
	}
	for _, kind := range reclaimableCaches {
		t.Run(filepath.Base(kind.relative), func(t *testing.T) {
			n, _, _, _ := nativeFixture(t)
			home := filepath.Dir(n.Policy.StateDir)
			root := filepath.Join(home, kind.relative)
			markTestCache(t, home, kind)
			put := func(label string) string {
				h := kind.newHash()
				h.Write([]byte(label))
				name := hex.EncodeToString(h.Sum(nil))
				path := filepath.Join(root, name[:2], name+kind.suffix)
				if kind.levels == 2 {
					path = filepath.Join(root, name[:2], name[2:4], name[4:])
				}
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(label), 0600); err != nil {
					t.Fatal(err)
				}
				return path
			}
			valid, bad, linked, fresh, sym, busy := put("expired"), put("bad"), put("hardlinked"), put("recent"), put("symbolic"), put("busy")
			if err := os.WriteFile(bad, []byte("different"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(linked, linked+".other"); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(sym); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(fresh, sym); err != nil {
				t.Fatal(err)
			}
			held, err := os.Open(busy)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Close()
			if err = syscall.Flock(int(held.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				t.Fatal(err)
			}
			past := time.Now().Add(-72 * time.Hour)
			for _, name := range []string{valid, bad, linked, busy} {
				if err = os.Chtimes(name, past, past); err != nil {
					t.Fatal(err)
				}
			}
			info, _ := os.Stat(root)
			sweep := cacheSweep{home: home, family: kind, uid: uint32(os.Getuid()), device: uint64(info.Sys().(*syscall.Stat_t).Dev), cutoff: time.Now().Add(-24 * time.Hour), guard: func() error { return nil }, enough: func() bool { return false }}
			if err = sweep.scan(context.Background(), root, "", 0); err != nil {
				t.Fatal(err)
			}
			if _, err = os.Stat(valid); !os.IsNotExist(err) {
				t.Fatal("eligible old cache retained", err)
			}
			for _, p := range []string{linked, bad, fresh, sym, busy} {
				if _, err = os.Lstat(p); err != nil {
					t.Fatal("changed protected file", err)
				}
			}
			if cacheOutsideRequired(root, []string{filepath.Dir(root)}, nil) || cacheOutsideRequired(root, nil, []string{valid}) ||
				cacheOutsideRequired(root, nil, []string{filepath.Dir(root)}) {
				t.Fatal("protected path considered eligible")
			}
			alias := filepath.Join(home, "alias")
			if err := os.Symlink(root, alias); err != nil {
				t.Fatal(err)
			}
			if cacheOutsideRequired(root, []string{alias}, nil) || cacheOutsideRequired(root, nil, []string{filepath.Join(alias, "absent")}) {
				t.Fatal("protected alias considered eligible")
			}
		})
	}
}

func TestCacheSweepRejectsChangedAuthorityBeforeUnlink(t *testing.T) {
	n, _, _, _ := nativeFixture(t)
	home := filepath.Dir(n.Policy.StateDir)
	root := filepath.Join(home, reclaimableCaches[0].relative)
	markTestCache(t, home, reclaimableCaches[0])
	b := []byte("payload")
	digest := sha256.Sum256(b)
	name := hex.EncodeToString(digest[:])
	path := filepath.Join(root, name[:2], name+"-d")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(root)
	revoked := errors.New("revoked")
	sweep := cacheSweep{home: home, family: reclaimableCaches[0], uid: uint32(os.Getuid()), device: uint64(info.Sys().(*syscall.Stat_t).Dev), cutoff: time.Now().Add(time.Hour), guard: func() error { return revoked }, enough: func() bool { return false }}
	if err := sweep.scan(context.Background(), root, "", 0); !errors.Is(err, revoked) {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerSpaceRequiresCacheMarkersAndRepositoryFreeAncestors(t *testing.T) {
	for _, family := range reclaimableCaches {
		t.Run(filepath.Base(family.relative), func(t *testing.T) {
			n, _, _, _ := nativeFixture(t)
			// Use the actual worker cleaner, with every candidate path rooted in
			// the synthetic fixture. No process-level HOME or real cache is used.
			home := filepath.Dir(n.Policy.StateDir)
			n.Policy.Home = home
			root := filepath.Join(home, family.relative)
			data := []byte("old cached artifact")
			h := family.newHash()
			h.Write(data)
			name := hex.EncodeToString(h.Sum(nil))
			blob := filepath.Join(root, name[:2], name+family.suffix)
			if family.levels == 2 {
				blob = filepath.Join(root, name[:2], name[2:4], name[4:])
			}
			if err := os.MkdirAll(filepath.Dir(blob), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(blob, data, 0600); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(root)
			if err != nil {
				t.Fatal(err)
			}
			device := uint64(info.Sys().(*syscall.Stat_t).Dev)
			run := func(wantRemoved bool, onCheck func()) {
				t.Helper()
				past := time.Now().Add(-72 * time.Hour)
				if err := os.Chtimes(blob, past, past); err != nil {
					t.Fatal(err)
				}
				guard := func() error {
					if onCheck != nil {
						onCheck()
					}
					return nil
				}
				if err := n.reclaimWorkerCaches(context.Background(), device, guard, func() bool { return false }); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Lstat(blob); os.IsNotExist(err) != wantRemoved {
					t.Fatal("unexpected cache disposition", wantRemoved, err)
				}
			}
			run(false, nil) // No trusted marker.
			marker := markTestCache(t, home, family)
			repo := filepath.Join(home, strings.Split(family.relative, "/")[0], ".git")
			if err := os.WriteFile(repo, []byte("gitdir: elsewhere"), 0600); err != nil {
				t.Fatal(err)
			}
			run(false, nil)
			if err := os.Remove(repo); err != nil {
				t.Fatal(err)
			}
			checks := 0
			run(false, func() {
				// During the guard between hashing the bytes and unlinking,
				// replace the marker with another of the same type.
				checks++
				if checks != 2 {
					return
				}
				if err := os.Rename(marker, marker+".previous"); err != nil {
					t.Fatal(err)
				}
				markTestCache(t, home, family)
			})
			if checks != 2 {
				t.Fatal("marker replacement hook did not run")
			}
			run(true, nil)
		})
	}
}
