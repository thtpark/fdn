package work

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
)

func responsibilityReaderFixture(t *testing.T, body string) config.ResponsibilityTool {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "private-reader")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+body+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return config.ResponsibilityTool{Name: "queue", OwnerID: "agent_owner", ProjectID: "project_queue", Executable: path}
}

func TestResponsibilityToolResolutionRequiresWholeAssignment(t *testing.T) {
	one := responsibilityReaderFixture(t, "echo first")
	two := responsibilityReaderFixture(t, "echo second")
	two.Name = "pending"
	two.Arguments = []string{"--new"}
	c := config.DefaultWorker(filepath.Join(t.TempDir(), "state"))
	c.ResponsibilityTools = []config.ResponsibilityTool{one, two}
	r := domain.Responsibility{OwnerID: one.OwnerID, ProjectID: one.ProjectID, Tools: []string{two.Name, one.Name}, Trigger: "tools"}
	grants, err := resolveResponsibilityTools(c, r)
	if err != nil || len(grants) != 2 || grants[0].Executable != two.Executable || grants[1].Executable != one.Executable {
		t.Fatal("did not resolve selected readers in declaration order", err)
	}
	grants[0].Arguments[0] = "changed"
	if c.ResponsibilityTools[1].Arguments[0] != "--new" {
		t.Fatal("resolution shared a mutable argument slice")
	}
	for name, edit := range map[string]func(*config.Worker, *domain.Responsibility){
		"disabled":      func(c *config.Worker, _ *domain.Responsibility) { c.AllowWorkspaceTools = false },
		"paused":        func(_ *config.Worker, r *domain.Responsibility) { r.Paused = true },
		"wrong-trigger": func(_ *config.Worker, r *domain.Responsibility) { r.Trigger = "project" },
		"extra-source":  func(_ *config.Worker, r *domain.Responsibility) { r.Repository = "org/repo" },
		"missing":       func(_ *config.Worker, r *domain.Responsibility) { r.Tools = []string{one.Name, "absent"} },
		"duplicate":     func(_ *config.Worker, r *domain.Responsibility) { r.Tools = []string{one.Name, one.Name} },
		"command":       func(_ *config.Worker, r *domain.Responsibility) { r.Tools = []string{"queue --all"} },
		"project":       func(_ *config.Worker, r *domain.Responsibility) { r.ProjectID = "project_other" },
		"owner":         func(_ *config.Worker, r *domain.Responsibility) { r.OwnerID = "agent_other" },
		"ambiguous": func(c *config.Worker, _ *domain.Responsibility) {
			c.ResponsibilityTools = append(c.ResponsibilityTools, one)
		},
		"missing-installation": func(c *config.Worker, _ *domain.Responsibility) { c.ResponsibilityTools[0].Executable += "-absent" },
	} {
		t.Run(name, func(t *testing.T) {
			worker, assignment := c, r
			worker.ResponsibilityTools = slices.Clone(c.ResponsibilityTools)
			edit(&worker, &assignment)
			if got, err := resolveResponsibilityTools(worker, assignment); err == nil || got != nil {
				t.Fatal("unsafe or partial grant returned", err)
			}
		})
	}
}

func TestResponsibilityToolFixedInputAndMinimalEnvironment(t *testing.T) {
	t.Setenv("PRIVATE_SEED", "sensitive")
	t.Setenv("FDN_WORKER_CONFIG", "sensitive")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "sensitive")
	t.Setenv("PATH", "./malicious")
	t.Setenv("HOME", t.TempDir())
	tool := responsibilityReaderFixture(t, `
[ "$#" = 1 ]
[ "$(pwd)" = / ]
[ "$PATH" = /usr/bin:/bin ]
[ -z "${PRIVATE_SEED-}${FDN_WORKER_CONFIG-}${GOOGLE_APPLICATION_CREDENTIALS-}" ]
if read -r line; then exit 9; fi
printf 'private error' >&2
printf '%s' "$1"
`)
	tool.Arguments = []string{"$(echo bad) * ; 'literal'"}
	got, err := runResponsibilityTool(t.Context(), tool)
	if err != nil || got != tool.Arguments[0] {
		t.Fatal("argument changed or environment leaked", got, err)
	}
}

func TestResponsibilityToolRejectsIncompleteObservations(t *testing.T) {
	for name, body := range map[string]string{
		"empty":        ":",
		"blank":        "printf '   '",
		"nul":          "printf 'x\\000y'",
		"invalid-utf8": "printf '\\377'",
		"overflow":     "printf '%08192d' 7; printf x",
		"failed":       "echo partial; echo sensitive >&2; exit 7",
	} {
		t.Run(name, func(t *testing.T) {
			tool := responsibilityReaderFixture(t, body)
			got, err := runResponsibilityTool(t.Context(), tool)
			if got != "" || err == nil || strings.Contains(err.Error(), "sensitive") || strings.Contains(err.Error(), tool.Executable) {
				t.Fatal("private or incomplete observation", len(got), err)
			}
		})
	}
	tool := responsibilityReaderFixture(t, "printf '%08192d' 7")
	if got, err := runResponsibilityTool(t.Context(), tool); err != nil || len(got) != 8192 {
		t.Fatal("exact limit was rejected", len(got), err)
	}
	tool.Executable += "-absent"
	if got, err := runResponsibilityTool(t.Context(), tool); err == nil || strings.Contains(err.Error(), tool.Executable) || got != "" {
		t.Fatal("launch error leaked local path", err)
	}
}

func TestResponsibilityToolCancellationDiscardsOutput(t *testing.T) {
	tool := responsibilityReaderFixture(t, "echo partial; exec sleep 30")
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	got, err := runResponsibilityTool(ctx, tool)
	if got != "" || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("interrupted observation returned evidence", got, err)
	}
}
