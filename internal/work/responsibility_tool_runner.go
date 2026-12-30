package work

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/process"
)

// Resolve the whole assignment before invoking any reader. A selection from the
// server or provider is a name only. It never supplies a path or arguments.
func resolveResponsibilityTools(c config.Worker, r domain.Responsibility) ([]config.ResponsibilityTool, error) {
	if !c.AllowWorkspaceTools || r.Paused || r.Trigger != "tools" || r.Repository != "" {
		return nil, domain.Fail(domain.Denied, "responsibility tool access is disabled")
	}
	if err := domain.ValidateResponsibilityTools(r.Tools); err != nil {
		return nil, err
	}
	if err := c.ValidateResponsibilityTools(); err != nil {
		return nil, err
	}
	var tools []config.ResponsibilityTool
	for _, name := range r.Tools {
		i := slices.IndexFunc(c.ResponsibilityTools, func(t config.ResponsibilityTool) bool {
			return t.Name == name && t.ProjectID == r.ProjectID && t.OwnerID == r.OwnerID
		})
		if i < 0 {
			return nil, domain.Fail(domain.Denied, "a responsibility tool is not configured for this project and owner")
		}
		tool := c.ResponsibilityTools[i]
		target, err := c.ResolveResponsibilityExecutable(tool.Executable)
		if err != nil {
			return nil, err
		}
		tool.Executable = target
		tool.Arguments = slices.Clone(tool.Arguments)
		tools = append(tools, tool)
	}
	return tools, nil
}

// The operator trusts each installed reader to enforce source access and emit
// only project-safe observations. This is a direct invocation, not a sandbox.
func runResponsibilityTool(ctx context.Context, tool config.ResponsibilityTool) (string, error) {
	if err := tool.Validate(); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	const limit = 8192
	out := process.NewBuffer(limit)
	env := []string{"PATH=/usr/bin:/bin", "CI=1", "GIT_TERMINAL_PROMPT=0"}
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME"} {
		if value := os.Getenv(key); filepath.IsAbs(value) {
			env = append(env, key+"="+value)
		}
	}
	// No stdin, terminal, inherited tokens or captured stderr. Even native
	// errors may include paths or arguments, so return only safe diagnostics.
	err := (process.Native{}).Run(ctx, process.Spec{
		Path: tool.Executable, Args: tool.Arguments, Dir: "/", Env: env, Stdout: out,
	})
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", errors.New("responsibility tool failed. Check its installation and read access")
	}
	data, err := out.Bytes()
	if err != nil || domain.CheckText(string(data), "observation", limit, true) != nil {
		return "", errors.New("responsibility tool must return nonempty UTF-8 text of at most 8192 bytes")
	}
	return string(data), nil
}
