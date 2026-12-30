package work

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/local"
)

func TestProviderRetentionRequiresCoveredWorkspaceBindings(t *testing.T) {
	for _, tc := range []struct {
		name, project string
		covered       bool
	}{
		{"inside home", "home/project", true},
		{"inside external workspace root", "projects/one", true},
		{"home prefix sibling", "home-other/project", false},
		{"workspace prefix sibling", "projects-other/one", false},
		{"external workspace", "separate/project", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			home := filepath.Join(root, "home")
			t.Setenv("HOME", home)
			c := config.DefaultWorker(filepath.Join(home, "state"))
			c.WorkspaceRoot = filepath.Join(root, "projects")
			state, err := local.Open(ctx, c.StateDir)
			if err != nil {
				t.Fatal(err)
			}
			defer state.Close()
			e := New(c, "", nil, state, nil)
			project := filepath.Join(root, tc.project)
			if err := os.MkdirAll(project, 0700); err != nil {
				t.Fatal(err)
			}
			b, err := state.BindWorkspace(ctx, project, true, 60, nil)
			if err != nil {
				t.Fatal(err)
			}
			if e.providerRetentionReady(ctx, c) != tc.covered {
				t.Fatal("incorrect cleanup decision for enabled binding")
			}
			if err := state.EnableWorkspace(ctx, b.Ref, false); err != nil {
				t.Fatal(err)
			}
			if e.providerRetentionReady(ctx, c) != tc.covered {
				t.Fatal("incorrect cleanup decision for disabled binding")
			}
			if tc.covered {
				moved := filepath.Join(root, "moved")
				if err := os.Rename(project, moved); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(moved, project); err != nil {
					t.Fatal(err)
				}
				if e.providerRetentionReady(ctx, c) {
					t.Fatal("followed workspace redirect outside scanned roots")
				}
			}
		})
	}
}

func TestProviderRetentionRequiresCurrentQuietWorker(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	c := config.DefaultWorker(filepath.Join(root, "worker"))
	state, err := local.Open(ctx, c.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	path := filepath.Join(root, "config", "worker.json")
	if err := config.Write(path, c); err != nil {
		t.Fatal(err)
	}
	e := New(c, path, nil, state, nil)
	if !e.providerRetentionReady(ctx, c) {
		t.Fatal("unblocked worker refused cleanup")
	}
	for _, key := range []string{"session-fence", "maintenance"} {
		if err := state.Put(ctx, key, map[string]bool{"active": true}); err != nil {
			t.Fatal(err)
		}
		if e.providerRetentionReady(ctx, c) {
			t.Fatal("ignored", key)
		}
		if err := state.Put(ctx, key, map[string]bool{"active": false}); err != nil {
			t.Fatal(err)
		}
	}
	changed := c
	changed.ProviderPaths = map[string]string{"copilot": filepath.Join(root, "override")}
	if err := config.Write(path, changed); err != nil {
		t.Fatal(err)
	}
	if e.providerRetentionReady(ctx, c) {
		t.Fatal("ignored new override")
	}
	if err := config.Write(path, c); err != nil {
		t.Fatal(err)
	}
	if !e.providerRetentionReady(ctx, c) {
		t.Fatal("settled state refused")
	}
	report := local.Outbox{OperationID: "pending-report", Body: []byte(`{"operation_id":"pending-report"}`), Method: "POST", Path: "/test"}
	if err := state.Enqueue(ctx, report); err != nil {
		t.Fatal(err)
	}
	if e.providerRetentionReady(ctx, c) {
		t.Fatal("ignored pending report")
	}
	if err := state.Acknowledge(ctx, report.OperationID); err != nil {
		t.Fatal(err)
	}
	if !e.providerRetentionReady(ctx, c) {
		t.Fatal("acknowledged report incorrectly blocks cleanup")
	}
	if err := state.SaveJournal(ctx, local.Journal{ID: "pending", Kind: "text", State: "invoking"}); err != nil {
		t.Fatal(err)
	}
	if e.providerRetentionReady(ctx, c) {
		t.Fatal("ignored pending invocation")
	}
}
