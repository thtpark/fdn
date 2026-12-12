package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/secure"
	"github.com/thtpark/fdn/internal/upgrade"
)

const (
	maxKeepReleases      = 64
	maxCleanupSampleSize = 16
	largeBinaryThreshold = 2 << 20
)

type CleanupCategoryReport struct {
	Category     string   `json:"category"`
	Enabled      bool     `json:"enabled"`
	ItemsRemoved int      `json:"items_removed"`
	BytesFreed   int64    `json:"bytes_freed"`
	SamplePaths  []string `json:"sample_paths,omitempty"`
}

type CleanupReport struct {
	ObservedAt       int64                   `json:"observed_at"`
	DryRun           bool                    `json:"dry_run"`
	KeepReleases     int                     `json:"keep_releases"`
	ActiveReleases   []string                `json:"active_releases,omitempty"`
	RetainedReleases int                     `json:"retained_releases"`
	UpdaterPolicy    string                  `json:"updater_policy,omitempty"`
	TotalItems       int                     `json:"total_items"`
	TotalBytesFreed  int64                   `json:"total_bytes_freed"`
	Categories       []CleanupCategoryReport `json:"categories"`
}

func (c *CleanupCategoryReport) record(path string, bytes int64) {
	c.ItemsRemoved++
	c.BytesFreed += bytes
	if len(c.SamplePaths) < maxCleanupSampleSize {
		c.SamplePaths = append(c.SamplePaths, path)
	}
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(value string) error {
	*s = append(*s, value)
	return nil
}

func (a *app) cleanupCommand(ctx context.Context, r *resources, args []string) (any, error) {
	fs := flag.NewFlagSet("cleanup", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "report matching backup and build files without deleting")
	keepReleases := fs.Int("keep-releases", 0, "number of newest superseded releases in lib/fdn to retain (0..64)")
	prefixFlag := fs.String("prefix", "", "explicit Foundation archive installation prefix")
	updaterPolicyFlag := fs.String("updater-policy", "", "explicit native updater policy JSON")
	dev := fs.Bool("dev", false, "also clean .local Go caches, workspace .build/TestFlight outputs, and historical session backup/build bundles")
	xcode := fs.Bool("xcode", false, "also clean ~/Library/Developer/Xcode/{Archives,DerivedData}")
	all := fs.Bool("all", false, "enable all Foundation, --dev, and --xcode cleanup categories")
	var workspaceFlags stringSliceFlag
	fs.Var(&workspaceFlags, "workspace", "additional workspace directory for --dev/--all cleanup (repeatable)")
	if err := parse(fs, args); err != nil {
		return nil, err
	}
	if *keepReleases < 0 || *keepReleases > maxKeepReleases {
		return nil, domain.Fail(domain.Invalid, "--keep-releases must be between 0 and 64")
	}
	includeDev := *dev || *all
	includeXcode := *xcode || *all
	if len(workspaceFlags) > 0 && !includeDev {
		return nil, domain.Fail(domain.Invalid, "--workspace requires --dev or --all")
	}

	if *prefixFlag != "" {
		if err := validateCleanOwnedDir(*prefixFlag, "--prefix"); err != nil {
			return nil, err
		}
	}
	for _, ws := range workspaceFlags {
		if err := validateCleanOwnedDir(ws, "--workspace"); err != nil {
			return nil, err
		}
	}

	home, _ := os.UserHomeDir()
	configPath := filepath.Clean(a.configFile)
	if r.config.SourcePath() != "" {
		configPath = filepath.Clean(r.config.SourcePath())
	}

	var policy *upgrade.Policy
	var policyPath string
	if *updaterPolicyFlag != "" {
		if err := validateCleanAbsPath(*updaterPolicyFlag, "--updater-policy"); err != nil {
			return nil, err
		}
		var loaded upgrade.Policy
		if err := config.Read(*updaterPolicyFlag, &loaded); err != nil {
			return nil, err
		}
		if err := validateCleanAbsPath(loaded.StateDir, "updater state_dir"); err != nil {
			return nil, err
		}
		policy = &loaded
		policyPath = filepath.Clean(*updaterPolicyFlag)
	}

	prefixes := discoverCleanupPrefixes(*prefixFlag, configPath, r.config.StateDir, home, policy)
	if policy == nil && home != "" {
		if discovered, path := discoverUpdaterPolicy(home, configPath, prefixes); discovered != nil {
			policy = discovered
			policyPath = path
			if *prefixFlag == "" && policy.Prefix != "" && isOwnedRealDir(policy.Prefix) {
				prefixes = appendUniqueCleanPath(prefixes, policy.Prefix)
			}
		}
	}

	var locks []*secure.Lock
	defer func() {
		for _, l := range locks {
			_ = l.Close()
		}
	}()
	if !*dryRun && policy != nil && isOwnedPrivateDir(policy.StateDir) {
		for _, lockName := range []string{"upgrade.lock", "internal-updater.lock"} {
			lock, err := secure.Acquire(filepath.Join(policy.StateDir, lockName))
			if err != nil {
				if domain.AsFault(err).Code == domain.Conflict {
					return nil, domain.Fail(domain.Prerequisite, "cannot clean upgrade artifacts while an upgrade lock is occupied")
				}
				return nil, err
			}
			locks = append(locks, lock)
		}
	}

	report := CleanupReport{
		ObservedAt:    time.Now().UTC().Unix(),
		DryRun:        *dryRun,
		KeepReleases:  *keepReleases,
		UpdaterPolicy: policyPath,
	}

	relCat := CleanupCategoryReport{Category: "superseded_releases", Enabled: true}
	if err := cleanSupersededReleases(ctx, prefixes, policy, *keepReleases, *dryRun, &relCat, &report); err != nil {
		return nil, err
	}

	updCat := CleanupCategoryReport{Category: "updater_backups", Enabled: true}
	if err := cleanUpdaterBackups(ctx, policy, *dryRun, &updCat); err != nil {
		return nil, err
	}

	rolloutCat := CleanupCategoryReport{Category: "rollout_backups", Enabled: true}
	if err := cleanRolloutBackups(ctx, prefixes, *dryRun, &rolloutCat); err != nil {
		return nil, err
	}

	appCat := CleanupCategoryReport{Category: "previous_app", Enabled: true}
	if err := cleanPreviousAppBundles(ctx, home, *dryRun, &appCat); err != nil {
		return nil, err
	}

	devCat := CleanupCategoryReport{Category: "dev_artifacts", Enabled: includeDev}
	if includeDev {
		workspaces := discoverCleanupWorkspaces(ctx, r, prefixes, workspaceFlags)
		if err := cleanDevArtifacts(ctx, home, prefixes, workspaces, *dryRun, &devCat); err != nil {
			return nil, err
		}
	}

	xcodeCat := CleanupCategoryReport{Category: "xcode_caches", Enabled: includeXcode}
	if includeXcode && home != "" {
		if err := cleanXcodeCaches(ctx, home, *dryRun, &xcodeCat); err != nil {
			return nil, err
		}
	}

	report.Categories = []CleanupCategoryReport{relCat, updCat, rolloutCat, appCat, devCat, xcodeCat}
	for _, cat := range report.Categories {
		report.TotalItems += cat.ItemsRemoved
		report.TotalBytesFreed += cat.BytesFreed
	}
	return report, nil
}

func validateCleanAbsPath(path, label string) error {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" || strings.ContainsAny(path, "\x00\r\n\t") {
		return domain.Fail(domain.Invalid, label+" must be a clean absolute non-root path")
	}
	return nil
}

func validateCleanOwnedDir(path, label string) error {
	if err := validateCleanAbsPath(path, label); err != nil {
		return err
	}
	if !isOwnedRealDir(path) {
		return domain.Fail(domain.Denied, label+" must be an existing real directory owned by the current OS account")
	}
	return nil
}

func isOwnedRealDir(path string) bool {
	if path == "" || !filepath.IsAbs(path) {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	return secure.CheckOwner(info) == nil
}

func isOwnedPrivateDir(path string) bool {
	if path == "" || !filepath.IsAbs(path) {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0077 != 0 {
		return false
	}
	return secure.CheckOwner(info) == nil
}

func isOwnedNonSymlinkEntry(info os.FileInfo) bool {
	return info != nil && info.Mode()&os.ModeSymlink == 0 && secure.CheckOwner(info) == nil
}

func appendUniqueCleanPath(list []string, candidate string) []string {
	if candidate == "" || !filepath.IsAbs(candidate) {
		return list
	}
	clean := filepath.Clean(candidate)
	if clean == "/" || slices.Contains(list, clean) {
		return list
	}
	return append(list, clean)
}

func discoverCleanupPrefixes(explicit, configPath, stateDir, home string, policy *upgrade.Policy) []string {
	if explicit != "" {
		return []string{filepath.Clean(explicit)}
	}
	var candidates []string
	if policy != nil && policy.Prefix != "" {
		candidates = appendUniqueCleanPath(candidates, policy.Prefix)
	}
	if exePrefix := executableArchivePrefix(); exePrefix != "" {
		candidates = appendUniqueCleanPath(candidates, exePrefix)
	}
	if configPath != "" && filepath.Base(filepath.Dir(configPath)) == "config" {
		candidates = appendUniqueCleanPath(candidates, filepath.Dir(filepath.Dir(configPath)))
	}
	if stateDir != "" && filepath.Base(filepath.Clean(stateDir)) == "state" {
		candidates = appendUniqueCleanPath(candidates, filepath.Dir(filepath.Clean(stateDir)))
	}
	if home != "" {
		candidates = appendUniqueCleanPath(candidates, filepath.Join(home, config.UserDirectory))
	}
	var valid []string
	for _, c := range candidates {
		if isOwnedRealDir(c) {
			valid = append(valid, c)
		}
	}
	return valid
}

func executableArchivePrefix() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(exe)
	if err == nil {
		exe = resolved
	}
	binDir := filepath.Dir(exe)
	if filepath.Base(binDir) != "bin" {
		return ""
	}
	parent := filepath.Dir(binDir)
	// Either <prefix>/bin/agent-cli or <prefix>/lib/fdn/<release>/bin/agent-cli
	libFdn := filepath.Dir(parent)
	if filepath.Base(libFdn) == "fdn" && filepath.Base(filepath.Dir(libFdn)) == "lib" {
		return filepath.Dir(filepath.Dir(libFdn))
	}
	return parent
}

func discoverUpdaterPolicy(home, configPath string, prefixes []string) (*upgrade.Policy, string) {
	var unitGlobPatterns []string
	unitGlobPatterns = append(unitGlobPatterns,
		filepath.Join(home, "Library", "LaunchAgents", "org.foundation.*.plist"),
		filepath.Join(home, ".config", "systemd", "user", "fdn-*.service"),
	)
	var candidatePolicies []string
	for _, pattern := range unitGlobPatterns {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			continue
		}
		for _, unitPath := range matches {
			info, err := os.Lstat(unitPath)
			if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > 64<<10 || secure.CheckOwner(info) != nil {
				continue
			}
			data, err := os.ReadFile(unitPath)
			if err != nil {
				continue
			}
			for _, extracted := range extractUpdaterPolicyPaths(string(data)) {
				candidatePolicies = appendUniqueCleanPath(candidatePolicies, extracted)
			}
		}
	}
	for _, p := range candidatePolicies {
		if validateCleanAbsPath(p, "updater policy") != nil {
			continue
		}
		var loaded upgrade.Policy
		if config.Read(p, &loaded) != nil || validateCleanAbsPath(loaded.StateDir, "updater state_dir") != nil {
			continue
		}
		if !isOwnedRealDir(loaded.StateDir) {
			continue
		}
		matchesInstallation := (loaded.ConfigFile != "" && filepath.Clean(loaded.ConfigFile) == configPath) ||
			(loaded.Prefix != "" && slices.Contains(prefixes, filepath.Clean(loaded.Prefix)))
		if matchesInstallation {
			return &loaded, p
		}
	}
	return nil, ""
}

func extractUpdaterPolicyPaths(unitContent string) []string {
	var paths []string
	// Handle macOS plist <string>--updater-policy</string><string>/path</string> and systemd flags
	if strings.Contains(unitContent, "<string>") {
		rest := unitContent
		var tokens []string
		for {
			start := strings.Index(rest, "<string>")
			if start < 0 {
				break
			}
			rest = rest[start+len("<string>"):]
			end := strings.Index(rest, "</string>")
			if end < 0 {
				break
			}
			tokens = append(tokens, strings.TrimSpace(rest[:end]))
			rest = rest[end+len("</string>"):]
		}
		for i := 0; i+1 < len(tokens); i++ {
			if tokens[i] == "--updater-policy" || tokens[i] == "--policy" {
				paths = appendUniqueCleanPath(paths, tokens[i+1])
			}
		}
	}
	fields := strings.Fields(unitContent)
	for i := 0; i < len(fields); i++ {
		tok := strings.Trim(fields[i], `"'`)
		if (tok == "--updater-policy" || tok == "--policy") && i+1 < len(fields) {
			paths = appendUniqueCleanPath(paths, strings.Trim(fields[i+1], `"'`))
		} else if after, ok := strings.CutPrefix(tok, "--updater-policy="); ok {
			paths = appendUniqueCleanPath(paths, strings.Trim(after, `"'`))
		} else if after, ok := strings.CutPrefix(tok, "--policy="); ok {
			paths = appendUniqueCleanPath(paths, strings.Trim(after, `"'`))
		}
	}
	return paths
}

type releaseDirCandidate struct {
	name    string
	path    string
	modTime time.Time
}

func cleanSupersededReleases(ctx context.Context, prefixes []string, policy *upgrade.Policy, keep int, dryRun bool, cat *CleanupCategoryReport, report *CleanupReport) error {
	for _, prefix := range prefixes {
		if err := ctx.Err(); err != nil {
			return err
		}
		libRoot := filepath.Join(prefix, "lib", "fdn")
		activeTarget := resolveActiveArchiveRelease(libRoot)
		if activeTarget != "" {
			report.ActiveReleases = appendUniqueCleanPath(report.ActiveReleases, activeTarget)
			activeName := filepath.Base(activeTarget)
			entries, err := os.ReadDir(libRoot)
			if err != nil {
				return err
			}
			var candidates []releaseDirCandidate
			for _, entry := range entries {
				name := entry.Name()
				if name == "current" || name == activeName || strings.HasPrefix(name, ".") {
					continue
				}
				full := filepath.Join(libRoot, name)
				info, err := os.Lstat(full)
				if err != nil || !info.IsDir() || !isOwnedNonSymlinkEntry(info) {
					continue
				}
				if !looksLikeFoundationReleaseDir(name, full) {
					continue
				}
				candidates = append(candidates, releaseDirCandidate{name: name, path: full, modTime: info.ModTime()})
			}
			slices.SortFunc(candidates, func(a, b releaseDirCandidate) int {
				if !a.modTime.Equal(b.modTime) {
					if a.modTime.After(b.modTime) {
						return -1
					}
					return 1
				}
				return strings.Compare(b.name, a.name)
			})
			keepCount := min(keep, len(candidates))
			report.RetainedReleases += keepCount
			for _, cand := range candidates[keepCount:] {
				if err := ctx.Err(); err != nil {
					return err
				}
				size := treeBytes(ctx, cand.path)
				if !dryRun {
					if err := os.RemoveAll(cand.path); err != nil {
						return err
					}
				}
				cat.record(cand.path, size)
			}

			// Clean obsolete pre-lib/fdn <prefix>/releases/internal-release_* when bin/* uses lib/fdn/current
			legacyReleasesDir := filepath.Join(prefix, "releases")
			if isOwnedRealDir(legacyReleasesDir) && !prefixBinUsesDirectory(prefix, legacyReleasesDir) {
				entries, _ := os.ReadDir(legacyReleasesDir)
				removedLegacy := false
				for _, entry := range entries {
					if !strings.HasPrefix(entry.Name(), "internal-release_") {
						continue
					}
					full := filepath.Join(legacyReleasesDir, entry.Name())
					info, err := os.Lstat(full)
					if err != nil || !info.IsDir() || !isOwnedNonSymlinkEntry(info) {
						continue
					}
					size := treeBytes(ctx, full)
					if !dryRun {
						if err := os.RemoveAll(full); err != nil {
							return err
						}
					}
					removedLegacy = true
					cat.record(full, size)
				}
				legacyLink := filepath.Join(prefix, "current")
				if linkInfo, err := os.Lstat(legacyLink); err == nil && linkInfo.Mode()&os.ModeSymlink != 0 && secure.CheckOwner(linkInfo) == nil {
					if target, err := os.Readlink(legacyLink); err == nil && strings.Contains(target, "internal-release_") {
						resolvedTarget := target
						if !filepath.IsAbs(resolvedTarget) {
							resolvedTarget = filepath.Join(prefix, resolvedTarget)
						}
						_, statErr := os.Stat(resolvedTarget)
						if errors.Is(statErr, os.ErrNotExist) || (dryRun && removedLegacy) {
							if !dryRun {
								_ = os.Remove(legacyLink)
							}
							cat.record(legacyLink, 0)
						}
					}
				}
			}
		}
	}

	if policy != nil && policy.StateDir != "" {
		updaterRoot := filepath.Dir(policy.StateDir)
		if isOwnedRealDir(updaterRoot) {
			entries, _ := os.ReadDir(updaterRoot)
			for _, entry := range entries {
				if !strings.HasPrefix(entry.Name(), "bootstrap-release_") {
					continue
				}
				full := filepath.Join(updaterRoot, entry.Name())
				info, err := os.Lstat(full)
				if err != nil || !info.IsDir() || !isOwnedNonSymlinkEntry(info) {
					continue
				}
				size := treeBytes(ctx, full)
				if !dryRun {
					if err := os.RemoveAll(full); err != nil {
						return err
					}
				}
				cat.record(full, size)
			}
		}
	}
	return nil
}

func resolveActiveArchiveRelease(libRoot string) string {
	if !isOwnedRealDir(libRoot) {
		return ""
	}
	currentLink := filepath.Join(libRoot, "current")
	info, err := os.Lstat(currentLink)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return ""
	}
	target, err := os.Readlink(currentLink)
	if err != nil || target == "" {
		return ""
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(libRoot, target)
	}
	target = filepath.Clean(target)
	if filepath.Dir(target) != filepath.Clean(libRoot) || filepath.Base(target) == "current" {
		return ""
	}
	if !isOwnedRealDir(target) {
		return ""
	}
	return target
}

func looksLikeFoundationReleaseDir(name, dirPath string) bool {
	if strings.HasPrefix(name, "fdn-") || strings.HasPrefix(name, "internal-") {
		return true
	}
	for _, marker := range []string{filepath.Join("bin", "agent-cli"), "manifest.sha256"} {
		if info, err := os.Lstat(filepath.Join(dirPath, marker)); err == nil && info.Mode().IsRegular() {
			return true
		}
	}
	return false
}

func prefixBinUsesDirectory(prefix, candidateRoot string) bool {
	cleanRoot := filepath.Clean(candidateRoot) + string(filepath.Separator)
	for _, binName := range []string{"agent-cli", "agent-service", "agent-identity", "fdn-service"} {
		binPath := filepath.Join(prefix, "bin", binName)
		if target, err := os.Readlink(binPath); err == nil {
			if !filepath.IsAbs(target) {
				target = filepath.Join(prefix, "bin", target)
			}
			if strings.HasPrefix(filepath.Clean(target)+string(filepath.Separator), cleanRoot) {
				return true
			}
		}
	}
	return false
}

func cleanUpdaterBackups(ctx context.Context, policy *upgrade.Policy, dryRun bool, cat *CleanupCategoryReport) error {
	if policy == nil || !isOwnedPrivateDir(policy.StateDir) {
		return nil
	}
	entries, err := os.ReadDir(policy.StateDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := entry.Name()
		if !strings.Contains(name, ".native.") {
			continue
		}
		jobDir := filepath.Join(policy.StateDir, name)
		if !isOwnedPrivateDir(jobDir) {
			continue
		}
		if !isSettledNativeUpdaterJob(jobDir, strings.HasPrefix(name, "internal-")) {
			continue
		}
		for _, artifact := range []string{"before-upgrade.tar.age", "payload.tar.gz"} {
			artifactPath := filepath.Join(jobDir, artifact)
			size, ok := inspectSingleOwnedPrivateFile(artifactPath)
			if !ok {
				continue
			}
			if !dryRun {
				root, err := os.OpenRoot(jobDir)
				if err != nil {
					return err
				}
				removeErr := root.Remove(artifact)
				closeErr := root.Close()
				if err := errors.Join(removeErr, closeErr); err != nil {
					return err
				}
				_ = secure.SyncDir(jobDir)
			}
			cat.record(artifactPath, size)
		}
	}
	return nil
}

func isSettledNativeUpdaterJob(jobDir string, requireAck bool) bool {
	raw, err := secure.Read(filepath.Join(jobDir, "job.json"), domain.MaxBody)
	if err != nil {
		return false
	}
	var meta struct {
		State string `json:"state"`
	}
	if json.Unmarshal(raw, &meta) != nil {
		return false
	}
	switch meta.State {
	case "verified", "failed-before-managed-activation", "aborted-before-install":
	default:
		return false
	}
	if requireAck {
		ackSize, ok := inspectSingleOwnedPrivateFile(filepath.Join(jobDir, "ack"))
		if !ok || ackSize == 0 {
			return false
		}
	}
	return true
}

func inspectSingleOwnedPrivateFile(path string) (int64, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0077 != 0 {
		return 0, false
	}
	if secure.CheckOwner(info) != nil {
		return 0, false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 {
		return 0, false
	}
	return info.Size(), true
}

var foundationReleaseBinaries = map[string]bool{
	"agent-cli":           true,
	"agent-service":       true,
	"agent-identity":      true,
	"fdn-service":         true,
	"fdn-accounts":        true,
	"fdn-restart-agent":   true,
	"git-remote-fdn":      true,
	"THIRD_PARTY_NOTICES": true,
	"fixture-provider":    true,
	"fixture-observer":    true,
}

func isProtectedMetadataOrKey(name string) bool {
	if name == "known_hosts" {
		return true
	}
	low := strings.ToLower(name)
	for _, ext := range []string{".agekey", ".lock", ".json", ".pem", ".key", ".pub", ".p8", ".cer", ".certsigningrequest", ".mobileprovision", ".p12", ".md"} {
		if strings.HasSuffix(low, ext) {
			return true
		}
	}
	return strings.Contains(low, "key") || strings.Contains(low, "identity")
}

func isBackupOrReleasePayload(path string, info os.FileInfo, includeInstallers bool) bool {
	name := info.Name()
	if isProtectedMetadataOrKey(name) {
		return false
	}
	if foundationReleaseBinaries[name] {
		return true
	}
	low := strings.ToLower(name)
	for _, ext := range []string{".age", ".tar", ".tar.gz", ".tgz", ".zip", ".deb", ".bundle"} {
		if strings.HasSuffix(low, ext) {
			return true
		}
	}
	if includeInstallers {
		for _, ext := range []string{".ipa", ".pkg", ".dmg"} {
			if strings.HasSuffix(low, ext) {
				return true
			}
		}
	}
	if info.Size() >= largeBinaryThreshold && hasCompiledExecutableMagic(path) {
		return true
	}
	return false
}

func hasCompiledExecutableMagic(path string) bool {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer file.Close()
	var magic [4]byte
	if _, err := io.ReadFull(file, magic[:]); err != nil {
		return false
	}
	switch {
	case bytes.Equal(magic[:], []byte{0x7f, 'E', 'L', 'F'}):
		return true
	case bytes.Equal(magic[:], []byte{0xcf, 0xfa, 0xed, 0xfe}),
		bytes.Equal(magic[:], []byte{0xfe, 0xed, 0xfa, 0xcf}),
		bytes.Equal(magic[:], []byte{0xce, 0xfa, 0xed, 0xfe}),
		bytes.Equal(magic[:], []byte{0xfe, 0xed, 0xfa, 0xce}),
		bytes.Equal(magic[:], []byte{0xca, 0xfe, 0xba, 0xbe}):
		return true
	default:
		return false
	}
}

func cleanRolloutBackups(ctx context.Context, prefixes []string, dryRun bool, cat *CleanupCategoryReport) error {
	var roots []string
	for _, prefix := range prefixes {
		roots = appendUniqueCleanPath(roots, filepath.Join(prefix, "upgrade-records"))
		roots = appendUniqueCleanPath(roots, filepath.Join(prefix, "maintenance"))
		parent := filepath.Dir(prefix)
		if filepath.Base(parent) == ".local" {
			roots = appendUniqueCleanPath(roots, filepath.Join(parent, "deployments"))
		}
	}
	for _, root := range roots {
		if !isOwnedRealDir(root) {
			continue
		}
		if err := pruneBackupAndPayloadTree(ctx, root, false, false, dryRun, cat); err != nil {
			return err
		}
	}
	return nil
}

func pruneBackupAndPayloadTree(ctx context.Context, root string, includeInstallers, includeXCResults bool, dryRun bool, cat *CleanupCategoryReport) error {
	var visit func(dir string, depth int) error
	visit = func(dir string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		// Never descend into or alter git checkouts or worktrees.
		if depth > 0 {
			for _, entry := range entries {
				if entry.Name() == ".git" {
					return nil
				}
			}
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := entry.Name()
			full := filepath.Join(dir, name)
			info, err := os.Lstat(full)
			if err != nil || !isOwnedNonSymlinkEntry(info) {
				continue
			}
			if info.IsDir() {
				if name == "__pycache__" || (includeXCResults && (strings.HasSuffix(name, ".xcresult") || strings.HasSuffix(name, ".xcarchive"))) {
					size := treeBytes(ctx, full)
					if !dryRun {
						if err := os.RemoveAll(full); err != nil {
							return err
						}
					}
					cat.record(full, size)
					continue
				}
				if err := visit(full, depth+1); err != nil {
					return err
				}
				if !dryRun && depth >= 1 {
					// Prune emptied bundle subdirectories while leaving top-level root intact.
					if remaining, err := os.ReadDir(full); err == nil && len(remaining) == 0 {
						_ = os.Remove(full)
					}
				}
				continue
			}
			if !info.Mode().IsRegular() {
				continue
			}
			if isBackupOrReleasePayload(full, info, includeInstallers) {
				size := info.Size()
				if !dryRun {
					if err := os.Remove(full); err != nil {
						return err
					}
				}
				cat.record(full, size)
			}
		}
		return nil
	}
	return visit(root, 0)
}

func cleanPreviousAppBundles(ctx context.Context, home string, dryRun bool, cat *CleanupCategoryReport) error {
	var appDirs []string
	if home != "" {
		appDirs = appendUniqueCleanPath(appDirs, filepath.Join(home, "Applications"))
	}
	appDirs = appendUniqueCleanPath(appDirs, "/Applications")
	for _, appDir := range appDirs {
		if err := ctx.Err(); err != nil {
			return err
		}
		prevApp := filepath.Join(appDir, "Foundation.previous.app")
		curApp := filepath.Join(appDir, "Foundation.app")
		if !isOwnedRealDir(prevApp) {
			continue
		}
		// Only remove Foundation.previous.app when active Foundation.app is present.
		if curInfo, err := os.Stat(curApp); err != nil || !curInfo.IsDir() {
			continue
		}
		size := treeBytes(ctx, prevApp)
		if !dryRun {
			if err := os.RemoveAll(prevApp); err != nil {
				return err
			}
		}
		cat.record(prevApp, size)
	}
	return nil
}

func discoverCleanupWorkspaces(ctx context.Context, r *resources, prefixes []string, explicit []string) []string {
	var workspaces []string
	for _, ws := range explicit {
		if isOwnedRealDir(ws) {
			workspaces = appendUniqueCleanPath(workspaces, ws)
		}
	}
	if r != nil && r.state != nil {
		if bindings, err := r.state.Bindings(ctx); err == nil {
			for _, b := range bindings {
				if isOwnedRealDir(b.Path) {
					workspaces = appendUniqueCleanPath(workspaces, b.Path)
				}
			}
		}
	}
	for _, prefix := range prefixes {
		localDir := filepath.Dir(prefix)
		if filepath.Base(localDir) != ".local" {
			continue
		}
		repoDir := filepath.Dir(localDir)
		if isOwnedRealDir(repoDir) {
			workspaces = appendUniqueCleanPath(workspaces, repoDir)
			parentDir := filepath.Dir(repoDir)
			if entries, err := os.ReadDir(parentDir); err == nil {
				for _, entry := range entries {
					if strings.HasPrefix(entry.Name(), "fdn-ui-") {
						sibling := filepath.Join(parentDir, entry.Name())
						if isOwnedRealDir(sibling) {
							workspaces = appendUniqueCleanPath(workspaces, sibling)
						}
					}
				}
			}
		}
	}
	return workspaces
}

func cleanDevArtifacts(ctx context.Context, home string, prefixes, workspaces []string, dryRun bool, cat *CleanupCategoryReport) error {
	// 1. Stale Go build caches inside <repo>/.local
	for _, prefix := range prefixes {
		localDir := filepath.Dir(prefix)
		if filepath.Base(localDir) != ".local" || !isOwnedRealDir(localDir) {
			continue
		}
		for _, rel := range []string{filepath.Join("Library", "Caches"), "readonly-vnc-go-cache"} {
			cacheDir := filepath.Join(localDir, rel)
			if !isOwnedRealDir(cacheDir) {
				continue
			}
			size := treeBytes(ctx, cacheDir)
			if !dryRun {
				if err := os.RemoveAll(cacheDir); err != nil {
					return err
				}
			}
			cat.record(cacheDir, size)
		}
	}

	// 2. Workspace SwiftPM .build directories and .local TestFlight outputs
	for _, ws := range workspaces {
		if err := ctx.Err(); err != nil {
			return err
		}
		buildDir := filepath.Join(ws, ".build")
		if isOwnedRealDir(buildDir) {
			size := treeBytes(ctx, buildDir)
			if !dryRun {
				if err := os.RemoveAll(buildDir); err != nil {
					return err
				}
			}
			cat.record(buildDir, size)
		}
		wsLocal := filepath.Join(ws, ".local")
		if isOwnedRealDir(wsLocal) && !isFoundationRuntimeLocalDir(wsLocal) {
			if err := cleanWorkspaceLocalBuildOutputs(ctx, wsLocal, dryRun, cat); err != nil {
				return err
			}
		}
	}

	// 3. Historical Copilot session-state/*/files backup archives, binaries, and xcresults
	if home != "" {
		sessionRoot := filepath.Join(home, ".copilot", "session-state")
		if isOwnedRealDir(sessionRoot) {
			activeSession := strings.TrimSpace(os.Getenv("COPILOT_SESSION_ID"))
			entries, err := os.ReadDir(sessionRoot)
			if err != nil {
				return err
			}
			for _, entry := range entries {
				if err := ctx.Err(); err != nil {
					return err
				}
				if activeSession != "" && entry.Name() == activeSession {
					continue
				}
				filesDir := filepath.Join(sessionRoot, entry.Name(), "files")
				if !isOwnedRealDir(filesDir) {
					continue
				}
				if err := pruneBackupAndPayloadTree(ctx, filesDir, true, true, dryRun, cat); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func isFoundationRuntimeLocalDir(localDir string) bool {
	for _, marker := range []string{config.UserDirectory, filepath.Join("config", "agent.json"), ".git"} {
		if _, err := os.Lstat(filepath.Join(localDir, marker)); err == nil {
			return true
		}
	}
	return false
}

func isProtectedWorkspaceLocalEntry(name string) bool {
	if isProtectedMetadataOrKey(name) || name == "asc-issuer-id.txt" {
		return true
	}
	low := strings.ToLower(name)
	if strings.HasSuffix(low, "-delivery-uuid.txt") {
		return true
	}
	return strings.Contains(low, "auth") || strings.Contains(low, "cert")
}

func isWorkspaceTestFlightArtifact(name string, isDir bool) bool {
	low := strings.ToLower(name)
	for _, suffix := range []string{".xcarchive", ".xcresult", ".ipa", ".dsym", ".app"} {
		if strings.HasSuffix(low, suffix) {
			return true
		}
	}
	if isDir && (strings.HasPrefix(low, "testflight") || strings.HasPrefix(low, "fdnfounderview")) {
		return true
	}
	if !isDir && (strings.HasPrefix(low, "testflight") || strings.HasPrefix(low, "fdnfounderview")) &&
		(strings.HasSuffix(low, ".log") || strings.HasSuffix(low, ".png")) {
		return true
	}
	return false
}

func cleanWorkspaceLocalBuildOutputs(ctx context.Context, wsLocal string, dryRun bool, cat *CleanupCategoryReport) error {
	entries, err := os.ReadDir(wsLocal)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := entry.Name()
		if isProtectedWorkspaceLocalEntry(name) {
			continue
		}
		full := filepath.Join(wsLocal, name)
		info, err := os.Lstat(full)
		if err != nil || !isOwnedNonSymlinkEntry(info) {
			continue
		}
		if info.IsDir() {
			if isFoundationRuntimeLocalDir(full) || !isWorkspaceTestFlightArtifact(name, true) {
				continue
			}
			size := treeBytes(ctx, full)
			if !dryRun {
				if err := os.RemoveAll(full); err != nil {
					return err
				}
			}
			cat.record(full, size)
			continue
		}
		if info.Mode().IsRegular() && isWorkspaceTestFlightArtifact(name, false) {
			size := info.Size()
			if !dryRun {
				if err := os.Remove(full); err != nil {
					return err
				}
			}
			cat.record(full, size)
		}
	}
	return nil
}

func cleanXcodeCaches(ctx context.Context, home string, dryRun bool, cat *CleanupCategoryReport) error {
	for _, sub := range []string{"Archives", "DerivedData"} {
		root := filepath.Join(home, "Library", "Developer", "Xcode", sub)
		if !isOwnedRealDir(root) {
			continue
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			full := filepath.Join(root, entry.Name())
			info, err := os.Lstat(full)
			if err != nil || !isOwnedNonSymlinkEntry(info) {
				continue
			}
			size := treeBytes(ctx, full)
			if !dryRun {
				if err := os.RemoveAll(full); err != nil {
					return err
				}
			}
			cat.record(full, size)
		}
	}
	return nil
}

func treeBytes(ctx context.Context, target string) int64 {
	info, err := os.Lstat(target)
	if err != nil {
		return 0
	}
	if !info.IsDir() {
		if info.Mode().IsRegular() {
			return info.Size()
		}
		return 0
	}
	var total int64
	var walk func(dir string)
	walk = func(dir string) {
		if ctx.Err() != nil {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, entry := range entries {
			full := filepath.Join(dir, entry.Name())
			st, err := os.Lstat(full)
			if err != nil || st.Mode()&os.ModeSymlink != 0 {
				continue
			}
			if st.IsDir() {
				walk(full)
			} else if st.Mode().IsRegular() {
				total += st.Size()
			}
		}
	}
	walk(target)
	return total
}
