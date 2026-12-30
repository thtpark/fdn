package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/process"
	"github.com/thtpark/fdn/internal/secure"
)

type retentionRunner struct {
	active      string
	failedProbe string
	calls       int
	probes      []string
}

func (r *retentionRunner) Run(_ context.Context, s process.Spec) error {
	r.calls++
	switch s.Path {
	case "npm":
		if s.Args[0] != "install" {
			return nil
		}
		spec := s.Args[len(s.Args)-1]
		i := strings.LastIndex(spec, "@")
		pkg, version := spec[:i], spec[i+1:]
		name := filepath.Base(pkg)
		base := filepath.Join(s.Dir, "node_modules")
		for _, dir := range []string{filepath.Join(base, pkg), filepath.Join(base, ".bin")} {
			if err := os.MkdirAll(dir, 0755); err != nil {
				return err
			}
			if err := os.Chmod(dir, 0755); err != nil {
				return err
			}
		}
		lock, _ := json.Marshal(map[string]any{"packages": map[string]any{"node_modules/" + pkg: map[string]string{"version": version, "integrity": "sha512-fixture"}}})
		if err := os.WriteFile(filepath.Join(s.Dir, "package-lock.json"), lock, 0644); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(base, pkg, "cli"), []byte(version), 0755); err != nil {
			return err
		}
		return os.Symlink("../"+pkg+"/cli", filepath.Join(base, ".bin", name))
	case "/bin/ps":
		_, err := io.WriteString(s.Stdout, "idle\n"+r.active)
		return err
	}
	if !strings.Contains(s.Path, "/.stage-") {
		r.probes = append(r.probes, s.Path)
		if s.Dir == "" || s.Dir == os.Getenv("HOME") || !slices.Contains(s.Env, "HOME="+s.Dir) ||
			slices.Contains(s.Env, "CODEX_HOME=private") || filepath.Base(s.Path) == "copilot" && !slices.Contains(s.Args, "--no-auto-update") {
			return errors.New("fallback probe is not isolated")
		}
	}
	if s.Path == r.failedProbe {
		return errors.New("fixture rejected old build")
	}
	if slices.Contains(s.Args, "--help") {
		_, err := io.WriteString(s.Stdout, "--dangerously-bypass-approvals-and-sandbox --ask-for-approval --json --output-last-message --ephemeral --sandbox --skip-git-repo-check --available-tools --allow-all --disable-builtin-mcps --no-custom-instructions --no-ask-user --no-auto-update --output-format")
		return err
	}
	if !slices.Contains(s.Args, "--version") {
		return errors.New("unexpected provider action")
	}
	data, err := os.ReadFile(s.Path)
	if err != nil {
		return err
	}
	_, err = s.Stdout.Write(data)
	return err
}

type retentionFixture struct {
	m       *Manager
	r       *retentionRunner
	current Installed
	root    string
	idle    bool
}

func managedFixture(t *testing.T, name string) *retentionFixture {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", "private")
	c := config.DefaultWorker(filepath.Join(home, "state"))
	r := &retentionRunner{}
	m := &Manager{Config: c, Runner: r}
	manual, err := m.Install(context.Background(), name, "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	return &retentionFixture{m, r, manual, filepath.Join(c.StateDir, "providers", name), true}
}

func (f *retentionFixture) upgrade(t *testing.T, v string) Installed {
	t.Helper()
	installed, err := f.m.installNPM(context.Background(), f.current.Provider, v, &f.current, func(context.Context) bool {
		if lock, err := secure.Acquire(filepath.Join(f.m.Config.StateDir, "work.lock")); err == nil {
			lock.Close()
			t.Fatal("retention ran without work.lock")
		}
		return f.idle
	})
	if err != nil || installed.Version != v {
		t.Fatal(installed, err)
	}
	f.current = installed
	return installed
}

func TestAutomaticProviderBuildRetention(t *testing.T) {
	for _, name := range []string{"copilot", "codex"} {
		t.Run(name, func(t *testing.T) {
			f := managedFixture(t, name)
			manual := f.current
			old := f.upgrade(t, "1.1.0")
			if len(f.r.probes) != 0 {
				t.Fatal("probed an untracked manual build")
			}
			previous := f.upgrade(t, "1.2.0")
			current := f.upgrade(t, "1.3.0")
			if !slices.Contains(f.r.probes, previous.Path) {
				t.Fatal("fallback was not tested")
			}
			if _, err := os.Stat(old.Path); !os.IsNotExist(err) {
				t.Fatal("obsolete build retained", err)
			}
			for _, i := range []Installed{manual, previous, current} {
				if data, err := os.ReadFile(i.Path); err != nil || string(data) != i.Version {
					t.Fatal("lost retained build", i.Version, err)
				}
			}
			var history managedHistory
			if err := config.Read(filepath.Join(f.root, "automatic-builds.json"), &history); err != nil || !strings.Contains(current.Path, history.Current.Name) || !strings.Contains(previous.Path, history.Fallback.Name) {
				t.Fatal(history, err)
			}
			if path, err := f.m.ResolveManaged(name); err != nil || path != current.Path {
				t.Fatal(path, err)
			}
		})
	}
}

func TestAutomaticProviderRetentionProtectsUncertainTrees(t *testing.T) {
	for _, reason := range []string{"busy", "process", "relative launch", "override", "softlink", "hardlink", "edited", "fallback failed", "fallback edited", "unknown ledger", "manual change"} {
		t.Run(reason, func(t *testing.T) {
			f := managedFixture(t, "codex")
			old := f.upgrade(t, "1.1.0")
			keep := f.upgrade(t, "1.2.0")
			dir := filepath.Dir(f.m.Config.StateDir)
			var err error
			switch reason {
			case "busy":
				f.idle = false
			case "process":
				f.r.active = old.Path
			case "relative launch":
				f.r.active = "node ./node_modules/.bin/codex"
			case "override":
				f.m.Config.ProviderPaths["copilot"] = old.Path
			case "softlink":
				err = os.Symlink(old.Path, filepath.Join(dir, "pin"))
			case "hardlink":
				var real string
				if real, err = filepath.EvalSymlinks(old.Path); err == nil {
					err = os.Link(real, filepath.Join(dir, "pin"))
				}
			case "edited":
				err = os.WriteFile(old.Path, []byte("edit!"), 0700)
			case "fallback failed":
				f.r.failedProbe = keep.Path
			case "fallback edited":
				err = os.WriteFile(keep.Path, []byte("edit!"), 0700)
			case "unknown ledger":
				err = os.WriteFile(filepath.Join(f.root, "automatic-builds.json"), []byte("broken"), 0600)
			case "manual change":
				f.current, err = f.m.Install(context.Background(), "codex", "1.2.1")
			}
			if err != nil {
				t.Fatal(err)
			}
			current := f.upgrade(t, "1.3.0")
			if reason == "fallback edited" && slices.Contains(f.r.probes, keep.Path) {
				t.Fatal("probed an edited executable")
			}
			for _, i := range []Installed{old, keep, current} {
				if _, err := os.Stat(i.Path); err != nil {
					t.Fatal("lost protected copy", i.Path, err)
				}
			}
		})
	}
}

func TestAutomaticProviderRefreshDefersOnBusySlot(t *testing.T) {
	f := managedFixture(t, "codex")
	f.current.UpdatedAt = 10
	path := filepath.Join(f.root, "active.json")
	if err := config.Write(path, f.current); err != nil {
		t.Fatal(err)
	}
	slot, err := secure.Acquire(filepath.Join(f.m.Config.StateDir, "work.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Close()
	if err := f.m.refreshActive("codex", f.current); err != nil {
		t.Fatal(err)
	}
	var got Installed
	if err := config.Read(path, &got); err != nil || got != f.current {
		t.Fatal(got, err)
	}
}

func TestAutomaticProviderRefreshDoesNotOverwriteNewerActivation(t *testing.T) {
	f := managedFixture(t, "codex")
	stale := f.current
	latest, err := f.m.Install(context.Background(), "codex", "2.0.0")
	if err != nil {
		t.Fatal(err)
	}
	calls := f.r.calls
	if err := f.m.refreshActive("codex", stale); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.installNPM(context.Background(), "codex", "1.1.0", &stale, nil); err != nil {
		t.Fatal(err)
	}
	if path, err := f.m.ResolveManaged("codex"); err != nil || path != latest.Path || f.r.calls != calls {
		t.Fatal("stale update replaced current release", path, err)
	}
}
