package upgrade

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
)

const (
	spaceMiB int64 = 1 << 20
	// Separate the normal operating margin from the last-resort write cutoff.
	operatingReserve = 2048 * spaceMiB
	reportReserve    = 256 * spaceMiB
	sampleBytes      = 128 << 10
	maxSamples       = 256
)

type coldBackupPlan struct {
	roots, excluded       []string
	archiveBytes, reserve int64
	stagedArchive         bool
}

type spaceShortfall struct {
	volume            string
	available, needed int64
	path              string // local mount probe only, never included in the fault
}

func (s *spaceShortfall) Error() string {
	return fmt.Sprintf("Insufficient %s space before service shutdown (%d MiB available, %d MiB budgeted). Free space and request a fresh upgrade.", s.volume, s.available/spaceMiB, (s.needed+spaceMiB-1)/spaceMiB)
}

// IsCapacityRefusal recognizes the exact public pre-shutdown fault from an
// official worker. This is only a classifier. A server-side unused lease
// marker and unchanged authority are still required for recovery.
func IsCapacityRefusal(reason string) bool {
	volume, numbers, ok := strings.Cut(strings.TrimPrefix(reason, "Insufficient "), " space before service shutdown (")
	if !ok {
		return false
	}
	switch volume {
	case "backup", "staging", "installation", "package manager", "temporary", "application", "identity":
	default:
		return false
	}
	var have, need int64
	if _, err := fmt.Sscanf(numbers, "%d MiB available, %d MiB budgeted)", &have, &need); err != nil ||
		have < 0 || need <= have || need > math.MaxInt64/spaceMiB {
		return false
	}
	short := &spaceShortfall{volume: volume, available: have * spaceMiB, needed: need * spaceMiB}
	return reason == short.Error()
}

func diskFree(path string) (int64, error) {
	var s unix.Statfs_t
	if err := unix.Statfs(path, &s); err != nil {
		return 0, err
	}
	if s.Bsize <= 0 || uint64(s.Bavail) > math.MaxInt64/uint64(s.Bsize) {
		return 0, domain.Fail(domain.Prerequisite, "invalid available disk capacity")
	}
	return int64(s.Bavail) * int64(s.Bsize), nil
}

func (n *Native) requireSpace(path, volume string, need int64) error {
	free := diskFree
	if n.freeBytes != nil {
		free = n.freeBytes
	}
	have, err := free(path)
	if err != nil {
		return errors.Join(domain.Fail(domain.Prerequisite, "unable to measure free space before maintenance"), err)
	}
	if have < need {
		s := &spaceShortfall{volume, have, need, path}
		return errors.Join(domain.Fail(domain.Prerequisite, s.Error()), s)
	}
	return nil
}

func (n *Native) checkStagingSpace(directory string, bundle int64) error {
	if bundle <= 0 || bundle > math.MaxInt64/16 {
		return domain.Fail(domain.Invalid, "invalid staging size")
	}
	return n.requireSpace(directory, "staging", operatingReserve+max(1536*spaceMiB, 12*bundle))
}

// The payload is already staged. Charge the archive and installation allowance
// together only if they use the same filesystem. Never count space reclaimed by
// a future deletion, including the existing rollback.
func (n *Native) checkBackupSpace(dir string, plan *coldBackupPlan) error {
	// Charge shared devices once, including the last operating reserve.
	type allocation struct {
		path, kind string
		extra      int64
	}
	mounts := []allocation{{dir, "backup", plan.archiveBytes}}
	if n.Policy.Method == "debian" {
		mounts = append(mounts, allocation{n.Policy.BinaryDir, "installation", 1024 * spaceMiB}, allocation{"/var/lib/dpkg", "package manager", 128 * spaceMiB})
	} else {
		// PREFIX/bin contains links. Charge actual release bytes to
		// PREFIX/lib/fdn, which may be on a separate device.
		dest := archiveRoot(n.Policy.Prefix)
		for dest != n.Policy.Prefix {
			if _, err := os.Stat(dest); !os.IsNotExist(err) {
				break
			}
			dest = filepath.Dir(dest)
		}
		if plan.stagedArchive {
			// The paired installer has already extracted its release.
			mounts = append(mounts, allocation{dest, "activation", 0})
		} else {
			mounts = append(mounts, allocation{dest, "installation", 1024 * spaceMiB}, allocation{"/tmp", "temporary", 256 * spaceMiB})
		}
	}
	state, err := n.applicationState()
	if err != nil {
		return err
	}
	mounts = append(mounts, allocation{state, "application", 0})
	if n.Policy.Role == "agent" {
		var identity config.IdentityService
		if err := n.readConfig(n.Policy.IdentityConfig, &identity); err != nil {
			return err
		}
		mounts = append(mounts, allocation{identity.StateDir, "identity", 0})
	}
	devices := map[uint64]*allocation{}
	for _, charge := range mounts {
		info, err := os.Stat(charge.path)
		if err != nil {
			return err
		}
		dev := uint64(info.Sys().(*syscall.Stat_t).Dev)
		if devices[dev] == nil {
			devices[dev] = &allocation{charge.path, charge.kind, operatingReserve}
		}
		devices[dev].extra += charge.extra
	}
	for _, v := range devices {
		if v.path == dir {
			plan.reserve = v.extra - plan.archiveBytes
		}
		if err := n.requireSpace(v.path, v.kind, v.extra); err != nil {
			return err
		}
	}
	return nil
}

// Exclude only regenerable children of a broader worker backup. Explicit
// policy roots, identities, application state and configuration always win.
func (n *Native) cacheFilter() (func(string) bool, error) {
	p := n.Policy
	if p.Role != "agent" {
		return func(string) bool { return false }, nil
	}
	var worker config.Worker
	var identity config.IdentityService
	if err := n.readConfig(p.ConfigFile, &worker); err != nil {
		return nil, err
	}
	if err := n.readConfig(p.IdentityConfig, &identity); err != nil {
		return nil, err
	}
	required := []string{worker.StateDir, identity.StateDir, p.ConfigFile, p.IdentityConfig, p.CAFile, p.ServiceOptions}
	// Full directory names, never shell globs or generic .build/.cache trees.
	fixed := map[string]bool{}
	for _, rel := range []string{
		".cache/go-build", ".cache/ccache", ".cache/sccache", "Library/Caches/go-build",
		"Library/Caches/clang/ModuleCache", "Library/Caches/sccache",
		"Library/Developer/Xcode/DerivedData/ModuleCache.noindex",
		"Library/Developer/Xcode/DerivedData/SDKStatCaches.noindex",
		"Library/Developer/Xcode/DerivedData/CompilationCache.noindex",
	} {
		fixed[filepath.Join(p.Home, rel)] = true
	}
	workspace := worker.WorkspaceRoot
	if !filepath.IsAbs(workspace) || !inside(p.Home, workspace) || workspace == p.Home {
		workspace = ""
	}
	return func(path string) bool {
		known := fixed[path]
		if !known && workspace != "" {
			switch filepath.Base(path) {
			case "go-cache", "clang-cache", "ModuleCache.noindex", "Intermediates.noindex", "go-build", ".vite", "cache":
				if !inside(workspace, path) {
					return false
				}
			default:
				return false
			}
			for _, suffix := range []string{
				"/.build/go-cache", "/.build/clang-cache", "/.build/out/ModuleCache.noindex",
				"/.build/out/Intermediates.noindex", "/.local/Library/Caches/go-build",
				"/.local/.cache/go-build", "/node_modules/.vite", "/.next/cache",
			} {
				if strings.HasSuffix(path, suffix) {
					known = true
					break
				}
			}
		}
		if !known || strings.ContainsAny(path, "*?[]\\\r\n") {
			return false
		}
		for _, root := range required {
			if inside(path, root) || inside(root, path) {
				return false
			}
		}
		for _, root := range p.BackupPaths {
			if inside(path, root) {
				return false
			}
		}
		// Never mask a repository, a replaced link or an uncertain path.
		if actual, err := filepath.EvalSymlinks(path); err != nil || actual != path {
			return false
		}
		if info, err := os.Lstat(path); err != nil || !info.IsDir() {
			return false
		}
		_, err := os.Lstat(filepath.Join(path, ".git"))
		return os.IsNotExist(err)
	}, nil
}

func (plan *coldBackupPlan) tarArgs() []string {
	args := []string{"-czf", "-"}
	if len(plan.excluded) > 0 && runtime.GOOS == "linux" {
		args = append(args, "--anchored", "--no-wildcards")
	}
	for _, path := range plan.excluded {
		args = append(args, "--exclude="+path)
	}
	args = append(args, "--")
	return append(args, plan.roots...)
}

// Sample evenly by logical bytes instead of giving a tiny file and a large
// database equal weight. Double spacing as the tree grows, retaining at most
// maxSamples references and reading at most 32 MiB, with no temporary archive.
type backupSample struct {
	root   *os.Root
	path   string
	info   fs.FileInfo
	offset int64
}
type backupSurvey struct {
	links                          map[[2]uint64]bool
	logical, headers, next, stride int64
	samples                        []backupSample
}

func (s *backupSurvey) add(root *os.Root, path string, info fs.FileInfo) error {
	if info.Size() < 0 || info.Size() > 1<<60 || s.logical+s.headers > 1<<60 {
		return domain.Fail(domain.Prerequisite, "backup size outside supported range")
	}
	s.headers += int64(1024 + len(path))
	if !info.Mode().IsRegular() {
		return nil
	}
	// A single tar process writes hard-linked file data only once.
	if file, ok := info.Sys().(*syscall.Stat_t); ok && file.Nlink > 1 {
		if s.links == nil {
			s.links = make(map[[2]uint64]bool)
		}
		key := [2]uint64{uint64(file.Dev), uint64(file.Ino)}
		if s.links[key] {
			return nil
		}
		s.links[key] = true
	}
	if s.stride == 0 {
		s.stride = 4 * spaceMiB
		s.next = s.stride / 2
	}
	end := s.logical + info.Size()
	for s.next < end {
		if len(s.samples) == maxSamples {
			for i := 0; i < maxSamples/2; i++ {
				s.samples[i] = s.samples[2*i]
			}
			s.samples = s.samples[:maxSamples/2]
			s.stride *= 2
		}
		s.samples = append(s.samples, backupSample{root, path, info, s.next - s.logical})
		s.next += s.stride
	}
	s.logical = end
	return nil
}

type compressedCount int64

func (c *compressedCount) Write(b []byte) (int, error) {
	*c += compressedCount(len(b))
	return len(b), nil
}

// Treat a changed/unreadable sample as incompressible. Do not follow links,
// read devices, retain bytes or expose names in an upgrade response.
func (s backupSample) percent(buf []byte, z *gzip.Writer) int64 {
	open := os.OpenFile
	if s.root != nil {
		open = s.root.OpenFile
	}
	f, err := open(s.path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 100
	}
	defer f.Close()
	now, err := f.Stat()
	if err != nil || !now.Mode().IsRegular() || !os.SameFile(now, s.info) || now.Size() != s.info.Size() || !now.ModTime().Equal(s.info.ModTime()) {
		return 100
	}
	size := min(int64(len(buf)), now.Size())
	start := max(int64(0), min(s.offset-size/2, now.Size()-size))
	if _, err = f.ReadAt(buf[:size], start); err != nil {
		return 100
	}
	var count compressedCount
	z.Reset(&count)
	if _, err = z.Write(buf[:size]); err != nil {
		return 100
	}
	if z.Close() != nil {
		return 100
	}
	return min(int64(100), (int64(count)*100+size-1)/size)
}

func (s *backupSurvey) estimate(ctx context.Context) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	percent := int64(100)
	if len(s.samples) >= 16 {
		var sum int64
		buf := make([]byte, sampleBytes)
		z := gzip.NewWriter(io.Discard)
		for _, sample := range s.samples {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
			sum += sample.percent(buf, z)
		}
		count := int64(len(s.samples))
		// Allow for sampling error, age framing, metadata and concurrent growth.
		percent = min(int64(100), (sum+count-1)/count+5)
	}
	projected := (s.logical+99)/100*percent + s.headers
	return projected + projected/10 + 64*spaceMiB, nil
}

func (n *Native) planColdBackup(ctx context.Context) (*coldBackupPlan, error) {
	roots, err := n.backupPaths()
	if err != nil {
		return nil, err
	}
	exclude, err := n.cacheFilter()
	if err != nil {
		return nil, err
	}
	plan := &coldBackupPlan{roots: roots}
	var survey backupSurvey
	// Keep even long paths within the native command argument limit.
	budget := 32 * 1024
	for _, root := range roots {
		info, err := os.Lstat(root)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			if err := survey.add(nil, root, info); err != nil {
				return nil, err
			}
			continue
		}
		// Keep the same directory descriptor for sampling. WalkDir never
		// descends through links and Root confines later lookups to this root.
		tree, err := os.OpenRoot(root)
		if err != nil {
			return nil, err
		}
		defer tree.Close()
		pinned, err := tree.Stat(".")
		if err != nil || !os.SameFile(info, pinned) {
			return nil, domain.Fail(domain.Conflict, "backup root changed during inventory")
		}
		err = fs.WalkDir(tree.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
			path := filepath.Join(root, rel)
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if d.IsDir() && path != root && len(path)+16 <= budget && exclude(path) {
				plan.excluded = append(plan.excluded, path)
				budget -= len(path) + 16
				return filepath.SkipDir
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			return survey.add(tree, rel, info)
		})
		if err != nil {
			return nil, errors.Join(domain.Fail(domain.Prerequisite, "cannot inventory required backup files before shutdown"), err)
		}
	}
	plan.archiveBytes, err = survey.estimate(ctx)
	return plan, err
}

func (n *Native) backupArgs(paths []string, plan *coldBackupPlan) ([]string, error) {
	if plan == nil {
		return (&coldBackupPlan{roots: paths}).tarArgs(), nil
	}
	if !slices.Equal(plan.roots, paths) {
		return nil, domain.Fail(domain.Conflict, "backup roots changed since space check")
	}
	filter, err := n.cacheFilter()
	if err != nil {
		return nil, err
	}
	actual := *plan
	actual.excluded = nil
	for _, path := range plan.excluded {
		// A volatile cache may have vanished. Omit the flag, so anything
		// recreated before tar starts will be included in the snapshot.
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			continue
		}
		if !filter(path) {
			return nil, domain.Fail(domain.Conflict, "backup coverage changed since space check")
		}
		actual.excluded = append(actual.excluded, path)
	}
	return actual.tarArgs(), nil
}

// Bound how many more bytes may be written before checking the live volume.
// This leaves room for the failure receipts even if the forecast was too low.
type backupSpaceWriter struct {
	dst           io.Writer
	dir           string
	free          func(string) (int64, error)
	reserve, left int64
}

func (w *backupSpaceWriter) Write(data []byte) (int, error) {
	if int64(len(data)) > w.left {
		free, err := w.free(w.dir)
		if err != nil {
			return 0, err
		}
		floor := max(reportReserve, w.reserve)
		if free < floor+int64(len(data)) {
			return 0, syscall.ENOSPC
		}
		w.left = min(8*spaceMiB, free-floor)
	}
	n, err := w.dst.Write(data)
	w.left -= int64(n)
	return n, err
}
