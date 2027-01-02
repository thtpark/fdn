package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/thtpark/fdn/internal/domain"
)

// ResponsibilityTool binds a public name and purpose to a locally trusted,
// read-only program. Only its name and description are provider-facing.
// Arguments must be static and non-secret. Use the program's local credential store.
type ResponsibilityTool struct {
	Format      string   `json:"format,omitempty"`
	Name        string   `json:"name"`
	ProjectID   string   `json:"project_id"`
	OwnerID     string   `json:"owner_id"`
	Description string   `json:"description,omitempty"`
	Executable  string   `json:"executable"`
	Arguments   []string `json:"arguments,omitempty"`
}

const ObservationItemsV1 = "items-v1"

func (t ResponsibilityTool) Validate() error {
	if t.Format != "" && t.Format != ObservationItemsV1 {
		return domain.Fail(domain.Invalid, "unknown responsibility reader output format")
	}
	if err := domain.ValidateResponsibilityTools([]string{t.Name}); err != nil {
		return err
	}
	if !domain.ValidOperation(t.ProjectID) || t.ProjectID == domain.AdhocProjectID || !domain.ValidOperation(t.OwnerID) {
		return domain.Fail(domain.Invalid, "responsibility tools require an exact project and owner")
	}
	if err := domain.CheckText(t.Description, "responsibility tool description", 512, false); err != nil {
		return err
	}
	if !filepath.IsAbs(t.Executable) || t.Executable == "/" || filepath.Clean(t.Executable) != t.Executable ||
		strings.ContainsAny(t.Executable, "\r\n") || domain.CheckText(t.Executable, "executable", 4096, true) != nil {
		return domain.Fail(domain.Invalid, "responsibility tools require a canonical absolute executable path")
	}
	if len(t.Arguments) > 64 {
		return domain.Fail(domain.Invalid, "a responsibility tool accepts at most 64 fixed arguments")
	}
	size := 0
	for _, arg := range t.Arguments {
		if err := domain.CheckText(arg, "responsibility tool argument", 4096, false); err != nil {
			return err
		}
		size += len(arg)
	}
	if size > 32768 {
		return domain.Fail(domain.Invalid, "responsibility tool arguments exceed 32768 bytes")
	}
	return nil
}

func (c Worker) ValidateResponsibilityTools() error {
	if len(c.ResponsibilityTools) == 0 {
		return nil
	}
	if len(c.ResponsibilityTools) > 64 {
		return domain.Fail(domain.Invalid, "a worker supports at most 64 responsibility tools")
	}
	seen := make(map[[3]string]bool)
	for _, t := range c.ResponsibilityTools {
		if err := t.Validate(); err != nil {
			return err
		}
		key := [3]string{t.ProjectID, t.OwnerID, t.Name}
		if seen[key] {
			return domain.Fail(domain.Invalid, "responsibility tool names must be unique for each project and owner")
		}
		seen[key] = true
		if pathWithin(c.WorkspaceRoot, t.Executable) || pathWithin(c.StateDir, t.Executable) {
			return domain.Fail(domain.Invalid, "install responsibility tools outside worker state and workspaces")
		}
	}
	// Preserve room for other worker settings in the bounded configuration file.
	if raw, err := json.MarshalIndent(c.ResponsibilityTools, "  ", "  "); err != nil || len(raw) > 256<<10 {
		return domain.Fail(domain.Invalid, "responsibility tool configuration exceeds 256 KiB")
	}
	return nil
}

// ResolveResponsibilityExecutable checks the installed target when the assignment
// runs. An unavailable tool should block its check, not unrelated worker startup.
func (c Worker) ResolveResponsibilityExecutable(path string) (string, error) {
	unavailable := domain.Fail(domain.Denied, "responsibility tool installation is missing or unsafe")
	target, err := filepath.EvalSymlinks(path)
	if err != nil || !filepath.IsAbs(target) {
		return "", unavailable
	}
	info, err := os.Stat(target)
	if err != nil {
		return "", unavailable
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 || info.Mode().Perm()&0022 != 0 ||
		info.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 || (stat.Uid != 0 && stat.Uid != uint32(os.Geteuid())) {
		return "", unavailable
	}
	for _, root := range []string{c.WorkspaceRoot, c.StateDir} {
		resolved, err := filepath.EvalSymlinks(root)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || pathWithin(resolved, target) {
			return "", unavailable
		}
	}
	return target, nil
}
