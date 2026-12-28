package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/process"
	"github.com/thtpark/fdn/internal/upgrade"
)

type receiverVersionProbe struct {
	t               *testing.T
	version, commit string
	partial         bool
	calls           int
}

func (r *receiverVersionProbe) Run(ctx context.Context, s process.Spec) error {
	r.t.Helper()
	if _, ok := ctx.Deadline(); !ok || len(s.Args) == 0 || s.Args[len(s.Args)-1] != "--version" {
		r.t.Fatal("handoff must only perform bounded version checks", s)
	}
	r.calls++
	version := r.version
	if r.partial && (filepath.Base(s.Path) == "agent-cli" || len(s.Args) > 1 && filepath.Base(s.Args[len(s.Args)-2]) == "agent-cli") {
		version = "0.3.91"
	}
	return json.NewEncoder(s.Stdout).Encode(map[string]any{"ok": true, "data": map[string]string{"version": version, "commit": r.commit}})
}

func receiverFixture(t *testing.T, role string) (*upgrade.Native, *receiverVersionProbe, string) {
	t.Helper()
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	probe := &receiverVersionProbe{t: t, version: "0.3.91", commit: strings.Repeat("a", 40)}
	root := t.TempDir()
	binary := "agent-service"
	if role == "foundation" {
		binary = "fdn-service"
	}
	path := filepath.Join(root, binary)
	if err := os.WriteFile(path, []byte("old service"), 0700); err != nil {
		t.Fatal(err)
	}
	return &upgrade.Native{Policy: upgrade.Policy{BinaryDir: root, User: account.Username, Home: account.HomeDir, Role: role}, Runner: probe}, probe, path
}

func TestMaintenanceReceiverDetectsPeerActivationWhileIdle(t *testing.T) {
	for _, role := range []string{"agent", "foundation"} {
		t.Run(role, func(t *testing.T) {
			n, probe, path := receiverFixture(t, role)
			source := receiverSource{native: n}
			old, commit := probe.version, probe.commit
			check := func(want bool, wantErr bool) {
				t.Helper()
				got, err := source.advanced(t.Context(), old, commit)
				if got != want || (err != nil) != wantErr {
					t.Fatalf("advanced=%v, err=%v", got, err)
				}
			}
			check(false, false)
			count := probe.calls
			check(false, false)
			if count == 0 || probe.calls != count {
				t.Fatal("unchanged receiver launched a repeated process")
			}
			if err := os.WriteFile(path+".new", []byte("new service"), 0700); err != nil {
				t.Fatal(err)
			}
			if role == "agent" {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path+".new", path); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Rename(path+".new", path); err != nil {
				t.Fatal(err)
			}
			probe.commit = strings.Repeat("b", 40)
			check(false, true) // a changed commit under one version is not an upgrade
			probe.version = "0.3.92"
			if role == "agent" {
				probe.partial = true
				check(false, true)
				probe.partial = false
			}
			check(true, false)
			staged := receiverSource{native: n}
			if changed, err := staged.advanced(t.Context(), "0.3.93", strings.Repeat("c", 40)); err != nil || changed {
				t.Fatal("newer bootstrap receiver yielded before installation", err)
			}
		})
	}
}

type pendingSoftwareResult struct {
	softwareReceiver // Unexpected Handle calls are test failures.
	result           domain.SoftwareResult
	acknowledged     bool
}

func (p *pendingSoftwareResult) PendingResults() ([]domain.SoftwareResult, error) {
	return []domain.SoftwareResult{p.result}, nil
}

func (p *pendingSoftwareResult) AcknowledgeResult(id, hash string) error {
	if p.acknowledged || id != p.result.PermitID || hash != p.result.PermitSHA256 {
		return errors.New("wrong or repeated acknowledgement")
	}
	p.acknowledged = true
	return nil
}

func TestMaintenanceReceiverHandoffPreservesPendingDelivery(t *testing.T) {
	n, probe, path := receiverFixture(t, "agent")
	origVersion, origCommit := domain.Version, domain.Commit
	defer func() { domain.Version, domain.Commit = origVersion, origCommit }()
	domain.Version, domain.Commit = probe.version, probe.commit
	app := &app{diagnostic: io.Discard}
	stepCount := 0
	bound, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	_, err := app.runMaintenanceReceiver(bound, n, false, func(_ context.Context) (bool, error) {
		stepCount++
		if stepCount != 1 {
			t.Fatal("previous source took a second request")
		}
		if err := os.WriteFile(path+".next", []byte("updated"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".next", path); err != nil {
			t.Fatal(err)
		}
		probe.version, probe.commit = "0.3.92", strings.Repeat("b", 40)
		return true, nil
	})
	if domain.AsFault(err).Code != domain.Unavailable || stepCount != 1 {
		t.Fatal("handoff did not yield to restart-on-failure supervisor", err)
	}
	domain.Version, domain.Commit = probe.version, probe.commit
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pending := &pendingSoftwareResult{result: domain.SoftwareResult{PermitID: "permit_fixture", PermitSHA256: strings.Repeat("f", 64), State: "verified"}}
	channel := func(_ context.Context, q domain.SoftwareMailboxRequest) (domain.SoftwareMailboxReply, error) {
		if q.Action != "result" || q.Result == nil || q.Result.Result != pending.result {
			t.Fatal("previous receiver's retained result must be delivered first")
		}
		cancel()
		return domain.SoftwareMailboxReply{}, nil
	}
	_, err = app.runMaintenanceReceiver(ctx, n, false, func(ctx context.Context) (bool, error) {
		stepCount++
		return softwareWorkerStep(ctx, pending, channel, n.Policy.StateDir)
	})
	if !errors.Is(err, context.Canceled) || stepCount != 2 || !pending.acknowledged {
		t.Fatal("unavailable observation prevented delivery of pending report", err)
	}
	calls := probe.calls
	_, err = app.runMaintenanceReceiver(t.Context(), n, true, func(_ context.Context) (bool, error) { stepCount++; return false, nil })
	if err != nil || stepCount != 3 || probe.calls != calls {
		t.Fatal("one-shot controls acquired supervisor behavior", err)
	}
}
