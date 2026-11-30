package provider

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/process"
)

func ensureFoundationCLIPath(environment []string, extraDirs ...string) []string {
	var candidates []string
	for _, dir := range extraDirs {
		if dir != "" && filepath.IsAbs(dir) {
			if info, err := os.Stat(filepath.Join(dir, "agent-cli")); err == nil && !info.IsDir() {
				candidates = append(candidates, filepath.Clean(dir))
			}
		}
	}
	if executable, err := os.Executable(); err == nil && executable != "" {
		dir := filepath.Dir(executable)
		if info, statErr := os.Stat(filepath.Join(dir, "agent-cli")); statErr == nil && !info.IsDir() {
			candidates = append(candidates, filepath.Clean(dir))
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dir := filepath.Join(home, config.UserDirectory, "bin")
		if info, statErr := os.Stat(filepath.Join(dir, "agent-cli")); statErr == nil && !info.IsDir() {
			candidates = append(candidates, filepath.Clean(dir))
		}
	}
	if len(candidates) == 0 {
		return environment
	}
	pathIndex := -1
	var existing []string
	for i, item := range environment {
		if value, ok := strings.CutPrefix(item, "PATH="); ok {
			pathIndex = i
			if value != "" {
				existing = strings.Split(value, string(os.PathListSeparator))
			}
			break
		}
	}
	var prepend []string
	for _, dir := range candidates {
		if !slices.Contains(existing, dir) && !slices.Contains(prepend, dir) {
			prepend = append(prepend, dir)
		}
	}
	if len(prepend) == 0 {
		return environment
	}
	combined := strings.Join(append(prepend, existing...), string(os.PathListSeparator))
	if pathIndex >= 0 {
		out := slices.Clone(environment)
		out[pathIndex] = "PATH=" + combined
		return out
	}
	return append(slices.Clone(environment), "PATH="+combined)
}

func configuredScreenEnvironment(c config.Worker, existing []string) []string {
	hasKey := func(prefix string) bool {
		return slices.ContainsFunc(existing, func(item string) bool { return strings.HasPrefix(item, prefix) })
	}
	var chosen *config.Screen
	for i := range c.Screens {
		s := &c.Screens[i]
		if !s.VNCVerified || !config.LocalDisplay(s.Display) {
			continue
		}
		if s.XAuthority != "" && config.CheckXAuthority(s.XAuthority) != nil {
			continue
		}
		if chosen == nil || (s.Primary && !chosen.Primary) {
			chosen = s
		}
	}
	if chosen == nil {
		return existing
	}
	out := slices.Clone(existing)
	if !hasKey("DISPLAY=") {
		out = append(out, "DISPLAY="+chosen.Display)
	}
	if !hasKey("XAUTHORITY=") && chosen.XAuthority != "" {
		out = append(out, "XAUTHORITY="+chosen.XAuthority)
	}
	if !hasKey("FDN_SCREEN_ID=") && chosen.ID != "" {
		out = append(out, "FDN_SCREEN_ID="+chosen.ID)
	}
	return out
}

func invocationEnvironment(c config.Worker, invocation Invocation) []string {
	environment := process.Environment()
	if !invocation.Coding {
		return environment
	}
	environment = ensureFoundationCLIPath(environment)
	environment = configuredScreenEnvironment(c, environment)
	if c.SourcePath() != "" {
		environment = append(environment, config.WorkerConfigEnvironment+"="+c.SourcePath())
	}
	if invocation.TaskID != "" && invocation.RunID != "" {
		environment = append(environment, "FDN_WORK_TASK="+invocation.TaskID, "FDN_WORK_RUN="+invocation.RunID)
	}
	return environment
}
