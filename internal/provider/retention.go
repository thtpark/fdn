package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/process"
	"github.com/thtpark/fdn/internal/secure"
)

// Only a build we installed and recorded as automatic can ever be removed.
// Never adopt or probe untracked copies, including pre-ledger installations.
// Do not discover candidates by walking versions/ or ordering arbitrary
// names and timestamps.
type managedBuild struct {
	Name      string `json:"name"`
	Tree      string `json:"tree_sha256"`
	Automatic bool   `json:"automatic"`
}

type managedHistory struct {
	Current  managedBuild `json:"current"`
	Fallback managedBuild `json:"fallback"`
}

var managedName = regexp.MustCompile(`^([0-9]+\.[0-9]+\.[0-9]+(?:-[a-zA-Z0-9.-]+)?(?:\+[a-zA-Z0-9.-]+)?)-build_[a-f0-9]{32}$`)

func (m *Manager) retainAutomatic(ctx context.Context, root string, installed, previous Installed, idle func(context.Context) bool) {
	if ctx.Err() != nil || len(m.Config.ProviderPaths) > 0 || !idle(ctx) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	path := filepath.Join(root, "automatic-builds.json")
	var history managedHistory
	if err := config.Read(path, &history); err != nil && !os.IsNotExist(err) {
		return
	}
	versions := filepath.Join(root, "versions")
	if canonical, err := filepath.EvalSymlinks(versions); err != nil || canonical != versions {
		return
	}
	for _, p := range []string{root, versions} {
		info, err := os.Lstat(p)
		if err != nil || !privateBuildDir(info) {
			return
		}
	}
	store, err := os.OpenRoot(versions)
	if err != nil {
		return
	}
	defer store.Close()
	name := installed.Provider
	record := func(i Installed) (managedBuild, bool) {
		leaf := filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(i.Path))))
		match := managedName.FindStringSubmatch(leaf)
		if len(match) != 2 || match[1] != i.Version || i.Provider != name || !i.SignaturesVerified ||
			i.Path != filepath.Join(versions, leaf, "node_modules", ".bin", name) {
			return managedBuild{}, false
		}
		digest, ok := managedTree(ctx, store, leaf, name, i.Version)
		return managedBuild{Name: leaf, Tree: digest}, ok
	}
	current, ok := record(installed)
	if !ok {
		return
	}
	current.Automatic = true
	next := managedHistory{Current: current}
	prior := history.Current
	if prior.Automatic && managedName.MatchString(prior.Name) && previous.Path == filepath.Join(versions, prior.Name, "node_modules", ".bin", name) {
		verified, ok := record(previous)
		if ok && verified.Tree == prior.Tree && m.fallbackReady(ctx, previous) {
			next.Fallback = prior
		}
	}
	if !m.activeMatches(ctx, installed, idle) || config.Write(path, next) != nil {
		return
	}
	old := history.Fallback
	match := managedName.FindStringSubmatch(old.Name)
	if !next.Fallback.Automatic || !old.Automatic || len(match) != 2 || !domain.ValidHash(old.Tree) ||
		old.Name == current.Name || old.Name == prior.Name {
		return
	}
	candidate := filepath.Join(versions, old.Name)
	if !m.unreferencedBuild(ctx, candidate) {
		return
	}
	digest, ok := managedTree(ctx, store, old.Name, name, match[1])
	if !ok || digest != old.Tree || !m.activeMatches(ctx, installed, idle) {
		return
	}
	// Recheck the retained pair and receipt after the inventory and probes.
	var saved managedHistory
	if config.Read(path, &saved) != nil || saved != next {
		return
	}
	for _, keeper := range []managedBuild{current, prior} {
		tree, ok := managedTree(ctx, store, keeper.Name, name, managedName.FindStringSubmatch(keeper.Name)[1])
		if !ok || tree != keeper.Tree {
			return
		}
	}
	if !m.activeMatches(ctx, installed, idle) || !m.providerIdle(ctx, old.Name, name) {
		return
	}
	// Quarantine within the same pinned directory. Recheck its whole tree
	// before removal. A changed or interrupted retirement stays untouched.
	parked := ".retiring-" + domain.NewID("build")
	if store.Rename(old.Name, parked) != nil {
		return
	}
	if digest, ok := managedTree(ctx, store, parked, name, match[1]); !ok || digest != old.Tree || !m.activeMatches(ctx, installed, idle) {
		if _, err := store.Lstat(old.Name); os.IsNotExist(err) {
			_ = store.Rename(parked, old.Name)
		}
		return
	}
	_ = store.RemoveAll(parked)
}

func (m *Manager) activeMatches(ctx context.Context, installed Installed, idle func(context.Context) bool) bool {
	current, err := m.stillActive(installed.Provider, installed)
	return err == nil && current && ctx.Err() == nil && idle(ctx)
}

type fallbackRunner struct {
	process.Runner
	home, name string
}

func (r fallbackRunner) Run(ctx context.Context, spec process.Spec) error {
	args, err := NativeArguments(r.name, spec.Args)
	if err != nil {
		return err
	}
	spec.Args, spec.Dir = args, r.home
	spec.Env = []string{"HOME=" + r.home, "TMPDIR=" + r.home, "PATH=" + os.Getenv("PATH"), "CI=1", "GIT_TERMINAL_PROMPT=0", "NO_UPDATE_NOTIFIER=1"}
	return r.Runner.Run(ctx, spec)
}

func (m *Manager) fallbackReady(ctx context.Context, i Installed) bool {
	home, err := os.MkdirTemp("", "fdn-probe-")
	if err != nil {
		return false
	}
	defer os.RemoveAll(home)
	probe, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	check := *m
	check.Runner = fallbackRunner{m.Runner, home, i.Provider}
	version, err := check.capture(probe, i.Path, "", "--version")
	return err == nil && versionPattern.FindString(string(version)) == i.Version && check.compatibility(probe, i.Provider, i.Path) == nil
}

func privateBuildDir(info os.FileInfo) bool {
	return info.IsDir() && info.Mode().Perm()&0077 == 0 && secure.CheckOwner(info) == nil
}

// Hash the complete immutable installation, including names, owner-checked
// inode identities, permissions, link targets and bytes. A local edit, hard
// link, replaced directory, extra file or changed executable invalidates it.
func managedTree(ctx context.Context, store *os.Root, leaf, name, version string) (string, bool) {
	info, err := store.Lstat(leaf)
	if err != nil || !privateBuildDir(info) {
		return "", false
	}
	tree, err := store.OpenRoot(leaf)
	if err != nil {
		return "", false
	}
	defer tree.Close()
	top, err := tree.Stat(".")
	if err != nil || !os.SameFile(info, top) {
		return "", false
	}
	pkg, err := packageName(name)
	if err != nil {
		return "", false
	}
	bin := filepath.Join("node_modules", ".bin", name)
	dest, err := tree.Readlink(bin)
	if err != nil || filepath.IsAbs(dest) || !strings.HasPrefix(filepath.Join(filepath.Dir(bin), dest), "node_modules/"+pkg+"/") {
		return "", false
	}
	exe, err := tree.Stat(bin)
	if err != nil || !exe.Mode().IsRegular() || exe.Mode().Perm()&0111 == 0 {
		return "", false
	}
	hash := sha256.New()
	var lock []byte
	var size int64
	err = fs.WalkDir(tree.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		st, err := entry.Info()
		if err != nil {
			return err
		}
		native := st.Sys().(*syscall.Stat_t)
		mode := st.Mode()
		if !strings.Contains(path, "/") {
			switch path {
			case ".", "node_modules", "package.json", "package-lock.json":
			case "user.npmrc", "global.npmrc":
				if !mode.IsRegular() || st.Size() != 0 {
					return fs.ErrInvalid
				}
			default:
				return fs.ErrInvalid
			}
		}
		if secure.CheckOwner(st) != nil || native.Dev != top.Sys().(*syscall.Stat_t).Dev ||
			mode&(os.ModeSetuid|os.ModeSetgid) != 0 || !st.IsDir() && native.Nlink != 1 {
			return fs.ErrInvalid
		}
		fmt.Fprintf(hash, "%q:%d:%d:%d:%d:%d\n", path, native.Dev, native.Ino, mode, st.Size(), st.ModTime().UnixNano())
		if mode&os.ModeSymlink != 0 {
			dest, err := tree.Readlink(path)
			if err != nil || filepath.Base(filepath.Dir(path)) != ".bin" || filepath.IsAbs(dest) {
				return fs.ErrInvalid
			}
			to, err := tree.Stat(path)
			if err != nil || !to.Mode().IsRegular() {
				return fs.ErrInvalid
			}
			fmt.Fprintf(hash, "%q\n", dest)
			return nil
		}
		if mode.Perm()&0022 != 0 {
			return fs.ErrInvalid
		}
		if st.IsDir() {
			return nil
		}
		if !mode.IsRegular() || st.Size() < 0 || st.Size() > (2<<30)-size {
			return fs.ErrInvalid
		}
		size += st.Size()
		f, err := tree.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		actual, err := f.Stat()
		if err != nil || !os.SameFile(st, actual) || st.Size() != actual.Size() {
			return fs.ErrInvalid
		}
		if path == "package-lock.json" {
			if st.Size() > 16<<20 {
				return fs.ErrInvalid
			}
			lock, err = io.ReadAll(io.LimitReader(f, st.Size()))
			if err != nil || int64(len(lock)) != st.Size() {
				return fs.ErrInvalid
			}
			hash.Write(lock)
			return nil
		}
		_, err = io.CopyN(hash, f, st.Size())
		return err
	})
	if err != nil {
		return "", false
	}
	var manifest struct {
		Packages map[string]struct{ Version, Integrity string }
	}
	if json.Unmarshal(lock, &manifest) != nil {
		return "", false
	}
	dependency := manifest.Packages["node_modules/"+pkg]
	if dependency.Version != version || !strings.HasPrefix(dependency.Integrity, "sha512-") {
		return "", false
	}
	return hex.EncodeToString(hash.Sum(nil)), true
}

// A managed launch is serialized by work.lock. Check direct uses, including
// the independent background capability probes, without persisting arguments.
func (m *Manager) providerIdle(ctx context.Context, build, name string) bool {
	out := process.NewBuffer(4 << 20)
	err := m.Runner.Run(ctx, process.Spec{Path: "/bin/ps", Args: []string{"-U", strconv.Itoa(os.Geteuid()), "-ww", "-o", "command="}, Env: []string{"LC_ALL=C"}, Stdout: out, Stderr: io.Discard})
	data, readErr := out.Bytes()
	// A relative launcher such as ./node_modules/.bin/codex may omit
	// the build ID. Keep the old tree if we cannot distinguish versions.
	return err == nil && readErr == nil && len(bytes.TrimSpace(data)) > 0 &&
		!bytes.Contains(data, []byte(build)) && !bytes.Contains(data, []byte(name))
}

func (m *Manager) unreferencedBuild(ctx context.Context, candidate string) bool {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) || home == "/" || !strings.HasPrefix(candidate, home+"/") {
		return false
	}
	// Only inspect directory entries and link targets. Never open user files.
	for _, root := range []string{home, m.Config.WorkspaceRoot, "/usr/local/bin"} {
		if root == "" || root != home && strings.HasPrefix(root, home+"/") {
			continue
		}
		info, err := os.Lstat(root)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !info.IsDir() || !filepath.IsAbs(root) || filepath.Clean(root) == "/" {
			return false
		}
		err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if path == candidate {
				return fs.SkipDir
			}
			if entry.Type()&os.ModeSymlink == 0 {
				return nil
			}
			dest, err := filepath.EvalSymlinks(path)
			if os.IsNotExist(err) {
				return nil
			}
			if err != nil {
				return err
			}
			if dest == candidate || strings.HasPrefix(dest, candidate+"/") {
				return fs.ErrInvalid
			}
			return nil
		})
		if err != nil {
			return false
		}
	}
	return true
}
