package watchdog

import (
	"context"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/secure"
)

const testID = "watchdog-worker"

func fixture(t *testing.T) (config.Worker, *local.State) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	c := config.DefaultWorker(filepath.Join(dir, "state"))
	path := filepath.Join(dir, "agent.json")
	if err := config.Write(path, c); err != nil {
		t.Fatal(err)
	}
	c, err := config.LoadWorker(path)
	if err != nil {
		t.Fatal(err)
	}
	db, err := local.Open(t.Context(), c.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.BindIdentity(t.Context(), testID); err != nil {
		t.Fatal(err)
	}
	idle := domain.WorkerHealth{
		Version: domain.WorkerHealthVersion, Sequence: 2, Mode: "ai", Phase: "idle",
		PhaseStartedAt: 12, ObservedAt: 12, StepStartedAt: 10, StepFinishedAt: 12, Authentication: "unknown",
	}
	if err := db.Put(t.Context(), "worker-health", map[string]any{"health": idle}); err != nil {
		t.Fatal(err)
	}
	if err := db.Put(t.Context(), "automation-control", map[string]any{"agent_id": testID, "mode": "ai", "revision": 1}); err != nil {
		t.Fatal(err)
	}
	return c, db
}

func approved(context.Context) (string, bool) { return testID, true }
func silent() bool                            { return true }

func TestWatchdogAdmission(t *testing.T) {
	for _, tc := range []string{
		"manual", "mode-changing", "authority", "other-agent", "busy", "maintenance", "reset",
		"session", "malformed", "invoking", "uncertain", "report-prepared", "outbox", "phase",
		"resumed", "recent-step", "budget", "damaged-budget", "eligible",
	} {
		t.Run(tc, func(t *testing.T) {
			c, db := fixture(t)
			check, still := approved, silent
			var err error
			switch tc {
			case "manual":
				c.Mode = "manual"
				err = config.Write(c.SourcePath(), c)
			case "mode-changing":
				err = db.Put(t.Context(), "automation-control", map[string]any{"agent_id": testID, "mode": "manual", "revision": 4})
			case "authority":
				check = func(context.Context) (string, bool) { return testID, false }
			case "other-agent":
				check = func(context.Context) (string, bool) { return "other", true }
			case "busy", "reset":
				name := "work.lock"
				if tc == "reset" {
					name = "runtime-reset.lock"
				}
				lock, e := secure.Acquire(filepath.Join(c.StateDir, name))
				if e != nil {
					t.Fatal(e)
				}
				defer lock.Close()
			case "maintenance":
				err = db.Put(t.Context(), "maintenance", map[string]bool{"active": true})
			case "session":
				err = db.Put(t.Context(), "session-fence", map[string]bool{"active": true})
			case "malformed":
				err = db.Put(t.Context(), "session-fence", map[string]bool{})
			case "invoking", "uncertain", "report-prepared":
				err = db.SaveJournal(t.Context(), local.Journal{ID: "in-flight", State: tc})
			case "outbox":
				err = db.Enqueue(t.Context(), local.Outbox{OperationID: "pending", Method: "POST", Path: "/test", Body: []byte(`{"operation_id":"pending"}`)})
			case "recent-step":
				now := time.Now().Unix()
				err = db.Put(t.Context(), "worker-health", map[string]any{"health": domain.WorkerHealth{
					Version: domain.WorkerHealthVersion, Sequence: 3, Mode: "ai", Phase: "idle", PhaseStartedAt: now,
					ObservedAt: now, StepStartedAt: now - 600, StepFinishedAt: now, Authentication: "unknown",
				}})
			case "phase":
				err = db.Put(t.Context(), "worker-health", map[string]any{"health": map[string]any{"phase": "invoking"}})
			case "resumed":
				still = func() bool { return false }
			case "budget":
				err = reserve(c.StateDir, time.Now().Unix())
			case "damaged-budget":
				err = secure.Write(filepath.Join(c.StateDir, historyName), []byte("{}"))
			}
			if err != nil {
				t.Fatal(err)
			}
			called := false
			err = guard(c, testID, check)(t.Context(), false, still, func(book func() error) error {
				if err := book(); err != nil {
					return err
				}
				called = true
				if lock, err := secure.Acquire(filepath.Join(c.StateDir, "work.lock")); err == nil {
					lock.Close()
					t.Fatal("work admitted during restart")
				}
				h, err := ReadHistory(c.StateDir)
				if err != nil || len(h.Attempts) != 1 {
					t.Fatalf("restart was not durably reserved: %+v %v", h, err)
				}
				return nil
			})
			if called != (tc == "eligible") || called && err != nil {
				t.Fatalf("intervened=%v, err=%v", called, err)
			}
		})
	}
}

func TestWatchdogRollingBudget(t *testing.T) {
	c, _ := fixture(t)
	for _, tc := range []struct {
		at      int64
		allowed bool
	}{{6000, true}, {5999, false}, {6599, false}, {6600, true}, {7300, false}, {9599, false}, {9600, true}} {
		if err := reserve(c.StateDir, tc.at); (err == nil) != tc.allowed {
			t.Fatalf("%v: %v", tc, err)
		}
	}
}

// A real separate Go process, using the production descriptor and EOF path.
func TestWatchdogChildFixture(t *testing.T) {
	mode := os.Getenv("FDN_TEST_SUPERVISION")
	if mode == "" {
		return
	}
	if mode == "wrong-fd" {
		if _, _, err := Native(t.Context(), []string{childArg, "fixture"}); err == nil {
			t.Fatal("pipe accepted as a supervisor socket")
		}
		var info syscall.Stat_t
		if err := syscall.Fstat(3, &info); err != nil {
			t.Fatal("unrelated fd 3 was closed", err)
		}
		return
	}
	ctx, args, err := Native(t.Context(), []string{childArg, "fixture"})
	if err != nil || IsSupervisor(ctx) || strings.Join(args, " ") != "--config fixture serve" {
		t.Fatal(args, err)
	}
	ticks, stop := Heartbeats(ctx)
	defer stop()
	if ticks == nil {
		t.Fatal("missing pulse timer")
	}
	if mode == "stop" {
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGTERM)
		defer signal.Stop(signals)
		Pulse(ctx, true)
		select {
		case <-signals:
		case <-time.After(3 * time.Second):
			t.Fatal("native stop never delivered")
		}
		return
	}
	signal.Ignore(syscall.SIGTERM)
	Pulse(ctx, true)
	switch mode {
	case "frozen":
		time.Sleep(8 * time.Second)
		t.Fatal("watchdog did not stop this child")
	case "reading", "resume", "completed", "invalid-read", "busy-read":
		slot, err := secure.Acquire(filepath.Join(os.Getenv("FDN_WATCHDOG_STATE"), "work.lock"))
		if err != nil {
			t.Fatal(err)
		}
		defer slot.Close()
		for i := 0; i < 4; i++ {
			got, err := ReadOnly(ctx, func() (int, error) {
				switch mode {
				case "reading":
					time.Sleep(8 * time.Second)
					t.Fatal("stalled read was not stopped")
				case "resume":
					if i == 0 {
						time.Sleep(330 * time.Millisecond)
					}
				case "invalid-read", "busy-read":
					if i == 0 {
						time.Sleep(500 * time.Millisecond)
					}
				}
				return i, nil
			})
			if err != nil || got != i {
				t.Fatalf("read %d did not resume correctly: %d %v", i, got, err)
			}
		}
		// Even if the persisted health still says checking, the parent
		// must not stop ordinary work that has crossed the read barrier.
		time.Sleep(400 * time.Millisecond)
	case "busy":
		Pulse(ctx, false)
		time.Sleep(500 * time.Millisecond)
	case "pulsing":
		for i := 0; i < 12; i++ {
			time.Sleep(40 * time.Millisecond)
			ctx.Value(contextKey{}).(*controller).last = time.Time{}
			Pulse(ctx, true)
		}
	case "orphan":
		select {
		case <-ctx.Done():
		case <-time.After(3 * time.Second):
			t.Fatal("child survived supervisor exit")
		}
	}
}

func TestWatchdogIndependentProcess(t *testing.T) {
	for _, mode := range []string{"normal", "frozen", "busy", "orphan", "stop", "pulsing", "wrong-fd", "reading", "resume", "completed", "invalid-read", "busy-read"} {
		t.Run(mode, func(t *testing.T) {
			c, db := fixture(t)
			check := approved
			switch mode {
			case "resume":
				check = func(context.Context) (string, bool) {
					time.Sleep(330 * time.Millisecond) // read completes during the live probe
					return testID, true
				}
				fallthrough
			case "completed", "reading", "busy-read":
				h := domain.WorkerHealth{
					Version: domain.WorkerHealthVersion, Sequence: 4, Mode: "ai", Phase: "checking",
					PhaseStartedAt: 10, ObservedAt: 10, StepStartedAt: 10, DeadlineAt: 130, Authentication: "unknown",
				}
				if err := db.Put(t.Context(), "worker-health", map[string]any{"health": h}); err != nil {
					t.Fatal(err)
				}
				if mode == "busy-read" {
					if err := db.SaveJournal(t.Context(), local.Journal{ID: "in-flight", State: "invoking"}); err != nil {
						t.Fatal(err)
					}
				}
			}
			s := supervisor{grace: 80 * time.Millisecond, timeout: 180 * time.Millisecond, log: io.Discard,
				recover: guard(c, testID, check)}
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWatchdogChildFixture$")
			cmd.Env = append(os.Environ(), "FDN_TEST_SUPERVISION="+mode, "FDN_WATCHDOG_STATE="+c.StateDir, "GORACE=atexit_sleep_ms=0")
			cmd.Stderr = os.Stderr
			if mode == "wrong-fd" {
				reader, writer, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				defer reader.Close()
				defer writer.Close()
				cmd.ExtraFiles = []*os.File{reader}
				if err := cmd.Run(); err != nil {
					t.Fatal(err)
				}
				return
			}
			if mode == "orphan" {
				peer, f, err := socketpair()
				if err != nil {
					t.Fatal(err)
				}
				defer peer.Close()
				defer f.Close()
				cmd.ExtraFiles = []*os.File{f}
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				f.Close()
				var data [1]byte
				if _, err = io.ReadFull(peer, data[:]); err != nil {
					t.Fatal(err)
				}
				peer.Close()
				if err := cmd.Wait(); err != nil {
					t.Fatal(err)
				}
				return
			}
			service, stop := context.WithCancel(ctx)
			defer stop()
			if mode == "stop" {
				go func() {
					for s.last.Load() == nil && service.Err() == nil {
						time.Sleep(time.Millisecond)
					}
					stop()
				}()
			}
			err := s.launch(service, cmd)
			h, e := ReadHistory(c.StateDir)
			if e != nil {
				t.Fatal(e)
			}
			attempts := len(h.Attempts)
			if mode == "frozen" || mode == "reading" {
				if err == nil || !strings.Contains(err.Error(), "watchdog stopped") || attempts != 1 || cmd.ProcessState == nil || cmd.ProcessState.Success() {
					t.Fatalf("failed recovery %d: %v", attempts, err)
				}
			} else if err != nil || attempts != 0 {
				t.Fatalf("healthy child interrupted %d: %v", attempts, err)
			}
		})
	}
}

func TestWatchdogDoesNotRunInEmbeddedContexts(t *testing.T) {
	if IsSupervisor(t.Context()) {
		t.Fatal("embedded runtime launched a supervisor")
	}
	ticks, stop := Heartbeats(t.Context())
	defer stop()
	if ticks != nil {
		t.Fatal("embedded context signalled")
	}
	ctx, args, err := Native(t.Context(), []string{"status"})
	if err != nil || !IsSupervisor(ctx) || len(args) != 1 || args[0] != "status" {
		t.Fatal(args, err)
	}
	if _, _, err := Native(t.Context(), []string{childArg}); err == nil {
		t.Fatal("bad invocation accepted")
	}
}
