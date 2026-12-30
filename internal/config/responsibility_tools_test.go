package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
)

func TestResponsibilityToolsWorkerConfiguration(t *testing.T) {
	c := DefaultWorker(filepath.Join(t.TempDir(), "state"))
	grant := ResponsibilityTool{
		Name: "queue_depth", OwnerID: "agent_owner", ProjectID: "project_orders", Description: "Current number of orders waiting",
		Executable: "/opt/readers/orders", Arguments: []string{"--queue", "pending"},
	}
	other := grant
	other.OwnerID = "agent_replacement"
	c.ResponsibilityTools = []ResponsibilityTool{grant, other}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "private", "agent.json")
	if err := Write(path, c); err != nil {
		t.Fatal(err)
	}
	reloaded, err := LoadWorker(path)
	if err != nil || !reflect.DeepEqual(reloaded.ResponsibilityTools, c.ResponsibilityTools) {
		t.Fatal("local tool bindings failed to round trip", err)
	}
	c.ResponsibilityTools = []ResponsibilityTool{grant, grant}
	if err := c.Validate(); err == nil {
		t.Fatal("ambiguous grants accepted")
	}
	for name, alter := range map[string]func(*ResponsibilityTool){
		"tool-name":     func(g *ResponsibilityTool) { g.Name = "order --all" },
		"other-agent":   func(g *ResponsibilityTool) { g.OwnerID = "*" },
		"empty-project": func(g *ResponsibilityTool) { g.ProjectID = "" },
		"adhoc":         func(g *ResponsibilityTool) { g.ProjectID = domain.AdhocProjectID },
		"description":   func(g *ResponsibilityTool) { g.Description = strings.Repeat("x", 513) },
		"relative":      func(g *ResponsibilityTool) { g.Executable = "reader" },
		"unclean":       func(g *ResponsibilityTool) { g.Executable = "/opt/../reader" },
		"control":       func(g *ResponsibilityTool) { g.Executable = "/opt/reader\n" },
		"workspace":     func(g *ResponsibilityTool) { g.Executable = filepath.Join(c.WorkspaceRoot, "reader") },
		"private-state": func(g *ResponsibilityTool) { g.Executable = filepath.Join(c.StateDir, "reader") },
		"nul":           func(g *ResponsibilityTool) { g.Arguments = []string{"a\x00b"} },
		"many":          func(g *ResponsibilityTool) { g.Arguments = make([]string, 65) },
		"argument-size": func(g *ResponsibilityTool) { g.Arguments = []string{strings.Repeat("x", 4097)} },
		"total-size": func(g *ResponsibilityTool) {
			g.Arguments = make([]string, 9)
			for i := range g.Arguments {
				g.Arguments[i] = strings.Repeat("x", 4096)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			profile := grant
			alter(&profile)
			worker := c
			worker.ResponsibilityTools = []ResponsibilityTool{profile}
			if err := worker.Validate(); err == nil {
				t.Fatal("invalid grant accepted")
			}
		})
	}
}

func TestResponsibilityToolDoesNotResolveWorkspacePrograms(t *testing.T) {
	root := t.TempDir()
	c := DefaultWorker(filepath.Join(root, "state"))
	if err := os.Mkdir(c.WorkspaceRoot, 0700); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(c.WorkspaceRoot, "reader")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(executable, alias); err != nil {
		t.Fatal(err)
	}
	unsafe := filepath.Join(root, "unsafe")
	if err := os.WriteFile(unsafe, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(unsafe, 0777); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{alias, executable, root, unsafe, filepath.Join(root, "absent")} {
		if got, err := c.ResolveResponsibilityExecutable(path); got != "" || err == nil || strings.Contains(err.Error(), root) {
			t.Fatal("unsafe target or private path in diagnostic", err)
		}
	}
}

func TestResponsibilityToolProfileBounds(t *testing.T) {
	c := DefaultWorker(filepath.Join(t.TempDir(), "state"))
	for i := range 64 {
		c.ResponsibilityTools = append(c.ResponsibilityTools, ResponsibilityTool{Name: "source" + strconv.Itoa(i), ProjectID: "project_one", OwnerID: "agent_one", Executable: "/opt/read"})
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.ResponsibilityTools = append(c.ResponsibilityTools, ResponsibilityTool{Name: "extra", ProjectID: "project_one", OwnerID: "agent_one", Executable: "/opt/read"})
	if err := c.Validate(); err == nil {
		t.Fatal("accepted 65 tool profiles")
	}
	c.ResponsibilityTools = c.ResponsibilityTools[:64]
	for i := range c.ResponsibilityTools {
		c.ResponsibilityTools[i].Arguments = []string{strings.Repeat("x", 4096)}
	}
	if err := c.Validate(); err == nil {
		t.Fatal("accepted oversized aggregate tool configuration")
	}
}
