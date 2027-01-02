package upgrade

import (
	"encoding/json"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
)

type Policy struct {
	EnableInternalSoftware     bool     `json:"enable_internal_software,omitempty"`
	InternalProductID          string   `json:"internal_product_id,omitempty"`
	DistributionPublicKeyFile  string   `json:"distribution_public_key_file,omitempty"`
	Role                       string   `json:"role"`
	Name                       string   `json:"name"`
	InstanceID                 string   `json:"instance_id"`
	TargetID                   string   `json:"target_id"`
	CAFile                     string   `json:"ca_file"`
	StateDir                   string   `json:"state_dir"`
	Method                     string   `json:"method"`
	Prefix                     string   `json:"prefix,omitempty"`
	BinaryDir                  string   `json:"binary_dir"`
	User                       string   `json:"user"`
	Home                       string   `json:"home"`
	ConfigFile                 string   `json:"config_file"`
	IdentityConfig             string   `json:"identity_config,omitempty"`
	ServiceOptions             string   `json:"service_options,omitempty"`
	BackupPaths                []string `json:"backup_paths"`
	KeepServerInstallerZIPs    bool     `json:"keep_server_installer_zips,omitempty"`
	PruneOfficialWorkerBackups *bool    `json:"prune_official_worker_backups,omitempty"`
	PruneObsoleteBackups       bool     `json:"prune_obsolete_backups,omitempty"`
	AllowNativeRestart         bool     `json:"allow_native_restart,omitempty"`
	RestartTargets             []Target `json:"restart_targets,omitempty"`
}

var nativeName = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

func inside(parent, child string) bool {
	relative, err := filepath.Rel(parent, child)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func protected(path string, owner uint32) error {
	for current := path; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}

		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || (stat.Uid != 0 && stat.Uid != owner) || info.Mode()&os.ModeSymlink != 0 ||
			info.Mode().Perm()&0022 != 0 || (current != path && !info.IsDir()) {
			return domain.Fail(domain.Denied, "updater policy/configuration/binaries require protected real paths owned by the updater or root")
		}
		if current == filepath.Dir(current) {
			return nil
		}
	}
}

// A worker keeps its latest proven official rollback by default. A protected
// explicit false opts out. Omitted and true retain their existing encoding.
func (p Policy) retireWorkerRollbacks() bool {
	return p.Role == "agent" && (p.PruneOfficialWorkerBackups == nil || *p.PruneOfficialWorkerBackups)
}

// Before 0.3.93, explicit false and omission had the same encoding. An old
// installer can therefore leave that fingerprint on an opted-out worker.
// Accept it only to observe a completed installation, never to apply a
// permit, recover a partial job or retire an archive.
func (n *Native) verifiedPolicyMatches(job nativeJob) bool {
	c := job.Permit.Proposal.Challenge
	if c.PolicySHA256 == n.policyHash() {
		return true
	}
	p := n.Policy
	if job.State != "verified" || p.PruneOfficialWorkerBackups == nil || *p.PruneOfficialWorkerBackups {
		return false
	}
	order, err := CompareVersion(c.CurrentVersion, "0.3.93")
	p.PruneOfficialWorkerBackups = nil
	return err == nil && order < 0 && c.PolicySHA256 == nativePolicyHash(p)
}

func (p Policy) Validate() error {
	if p.KeepServerInstallerZIPs && p.Role != "foundation" {
		return domain.Fail(domain.Invalid, "server installer retention requires a Foundation updater")
	}
	if p.PruneOfficialWorkerBackups != nil && *p.PruneOfficialWorkerBackups && p.Role != "agent" {
		return domain.Fail(domain.Invalid, "official worker backup retention requires an agent updater")
	}
	if p.PruneObsoleteBackups && !p.EnableInternalSoftware {
		return domain.Fail(domain.Invalid, "obsolete backup retirement requires the paired internal software updater")
	}
	if p.EnableInternalSoftware && (!domain.ValidOperation(p.InternalProductID) || !filepath.IsAbs(p.DistributionPublicKeyFile) ||
		filepath.Clean(p.DistributionPublicKeyFile) != p.DistributionPublicKeyFile) {
		return domain.Fail(domain.Invalid, "internal Foundation updating requires an exact product and independently pinned distribution public key")
	}
	if len(p.RestartTargets) > 32 || p.Role != "foundation" && len(p.RestartTargets) != 0 ||
		p.Role != "agent" && p.AllowNativeRestart {
		return domain.Fail(domain.Invalid, "native restart policy must bind one worker or bounded Foundation operator routes")
	}
	seen := make(map[string]bool)
	for _, target := range p.RestartTargets {
		if err := ValidateTarget(target); err != nil {
			return err
		}
		if target.Role != "agent" || seen[target.TargetID] {
			return domain.Fail(domain.Invalid, "native restart routes must name distinct enrolled worker computers")
		}
		seen[target.TargetID] = true
	}
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return domain.Fail(domain.Prerequisite, "native upgrading is implemented only for Linux and macOS")
	}
	if (p.Role != "foundation" && p.Role != "agent") || !nativeName.MatchString(p.Name) ||
		p.InstanceID == "" || p.TargetID == "" || p.User == "" || p.User == "root" ||
		(p.Method != "debian" && p.Method != "archive") || len(p.BackupPaths) == 0 || len(p.BackupPaths) > 16 {
		return domain.Fail(domain.Invalid, "updater policy requires an exact role, identity, existing service user, installation method and bounded backup paths")
	}
	if p.Role == "foundation" && (runtime.GOOS != "linux" || p.TargetID != p.InstanceID) ||
		p.Method == "debian" && (runtime.GOOS != "linux" || p.BinaryDir != "/usr/bin" || os.Geteuid() != 0) {
		return domain.Fail(domain.Denied, "Foundation/Debian upgrades require separately provisioned native Linux administrator policy")
	}
	if p.Role == "foundation" && os.Geteuid() != 0 || p.Role == "agent" && runtime.GOOS == "darwin" && os.Geteuid() == 0 {
		return domain.Fail(domain.Denied, "Foundation updater requires explicit root policy; macOS worker updater runs as the existing installing user")
	}
	if p.Method == "archive" && (p.Prefix == "" || p.BinaryDir != filepath.Join(p.Prefix, "bin")) {
		return domain.Fail(domain.Invalid, "archive upgrades require the exact managed prefix/bin activation path")
	}
	paths := []string{p.CAFile, p.StateDir, p.BinaryDir, p.Home, p.ConfigFile}
	if p.Role == "agent" {
		paths = append(paths, p.IdentityConfig, p.ServiceOptions)
	}
	for _, path := range append(paths, p.BackupPaths...) {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" || strings.ContainsAny(path, "\x00\r\n\t") {
			return domain.Fail(domain.Invalid, "updater paths must be clean absolute single-line non-root paths")
		}
	}
	for _, path := range p.BackupPaths {
		if inside(path, p.StateDir) || inside(p.StateDir, path) {
			return domain.Fail(domain.Invalid, "updater evidence must be outside application backup paths")
		}
	}
	account, err := user.Lookup(p.User)
	if err != nil {
		return err
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil || uid <= 0 || account.HomeDir != p.Home || os.Geteuid() != 0 && os.Geteuid() != uid {
		return domain.Fail(domain.Denied, "updater policy must bind the actual existing non-root service account and HOME")
	}
	return nil
}

func ReadPolicy(path string) (Policy, error) {
	var policy Policy
	if err := protected(path, uint32(os.Geteuid())); err != nil {
		return policy, err
	}
	// Distinguish an omitted setting from malformed input. Decoding null
	// directly into *bool would accidentally enable archive removal.
	input := struct {
		*Policy
		Retention json.RawMessage `json:"prune_official_worker_backups"`
		KeepZIPs  json.RawMessage `json:"keep_server_installer_zips"`
	}{Policy: &policy}
	if err := config.Read(path, &input); err != nil {
		return policy, err
	}
	if input.KeepZIPs != nil {
		var keep *bool
		if err := json.Unmarshal(input.KeepZIPs, &keep); err != nil || keep == nil {
			return policy, domain.Fail(domain.Invalid, "server installer retention must be true or false")
		}
		policy.KeepServerInstallerZIPs = *keep
	}
	if input.Retention != nil {
		if err := json.Unmarshal(input.Retention, &policy.PruneOfficialWorkerBackups); err != nil || policy.PruneOfficialWorkerBackups == nil {
			return policy, domain.Fail(domain.Invalid, "official worker backup retention must be true or false")
		}
	}
	if err := policy.Validate(); err != nil {
		return policy, err
	}
	if err := protected(filepath.Dir(policy.StateDir), uint32(os.Geteuid())); err != nil {
		return policy, err
	}
	if policy.Method == "archive" {
		if err := protected(policy.Prefix, uint32(os.Geteuid())); err != nil {
			return policy, err
		}
	}
	for _, path := range []string{policy.CAFile, policy.ConfigFile, policy.IdentityConfig, policy.ServiceOptions, policy.DistributionPublicKeyFile} {
		if path != "" {
			uid, _, err := policy.account()
			if err != nil {
				return policy, err
			}
			if err := protected(path, uint32(uid)); err != nil {
				return policy, err
			}
		}
	}
	return policy, nil
}

func (p Policy) account() (int, int, error) {
	account, err := user.Lookup(p.User)
	if err != nil {
		return 0, 0, err
	}
	uid, uerr := strconv.Atoi(account.Uid)
	gid, gerr := strconv.Atoi(account.Gid)
	return uid, gid, errors.Join(uerr, gerr)
}
