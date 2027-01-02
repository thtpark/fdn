package provider

import (
	"context"
	"regexp"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

// LoginPlan contains only public arguments. Only the human terminal may
// select the optional Codex flow and supply a key on the native process's stdin.
type LoginPlan struct {
	Path      string
	Args      []string
	OpenAIKey bool
}

func (m *Manager) LoginCommand(ctx context.Context, name string) (string, []string, error) {
	plan, err := m.PlanLogin(ctx, name)
	return plan.Path, plan.Args, err
}

// PlanLogin probes capabilities without starting sign-in or reading credentials.
func (m *Manager) PlanLogin(ctx context.Context, name string) (LoginPlan, error) {
	if err := ctx.Err(); err != nil {
		return LoginPlan{}, err
	}
	if name == "local" {
		return LoginPlan{}, domain.Fail(domain.Prerequisite, "local models run on this computer without vendor sign-in; use agent-cli local-model init")
	}
	path, err := m.Resolve(name)
	if err != nil {
		return LoginPlan{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if name == "antigravity" {
		if err := m.antigravityCompatibility(ctx, path); err != nil {
			return LoginPlan{}, err
		}
		return LoginPlan{Path: path, Args: []string{"acp", "--login", "--disable-telemetry"}}, nil
	}
	probe, err := NativeArguments(name, []string{"login", "--help"})
	if err != nil {
		return LoginPlan{}, err
	}
	help, err := m.capture(ctx, path, "", probe...)
	if ctx.Err() != nil {
		return LoginPlan{}, ctx.Err()
	}
	if err != nil {
		return LoginPlan{}, domain.Fail(domain.Prerequisite, "provider login capability probe failed; no sign-in was started")
	}
	flag := "--device-auth"
	if name == "copilot" {
		flag = "--device-code"
	}
	args := []string{"login"}
	pattern := regexp.MustCompile(`(?:^|[\s\[])` + regexp.QuoteMeta(flag) + `(?:$|[\s=,\]])`)
	if pattern.Match(help) {
		args = append(args, flag)
	}
	args, err = NativeArguments(name, args)
	if err != nil {
		return LoginPlan{}, err
	}
	return LoginPlan{Path: path, Args: args, OpenAIKey: name == "codex" && codexStdinKey.Match(help)}, nil
}

// Require a standalone switch, never a similarly named or value-taking flag.
var codexStdinKey = regexp.MustCompile(`(?m)(?:^[ \t]*(?:Options:[ \t]+)?|\[)--with-api-key(?:[ \t]*\r?$|\]|[ \t]+[^<\s=])`)
