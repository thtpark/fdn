package remote

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/secure"
)

func sharingPTYFixture(t *testing.T) (context.Context, config.Worker, *local.State, *nativeSharingBackend) {
	t.Helper()
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	c := config.DefaultWorker(filepath.Join(root, "state"))
	state, err := local.Open(ctx, c.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	backend := newNativeSharingBackend(ctx)
	backend.forcePTY = true
	t.Cleanup(func() { _ = backend.Close() })
	return ctx, c, state, backend
}

func TestPTYSharingFallbackWorksWithoutTmuxAndPreservesMultiViewerAndCleanup(t *testing.T) {
	ctx, c, state, backend := sharingPTYFixture(t)
	if backend.ModeName() != "pty" {
		t.Fatalf("expected pty mode, got %q", backend.ModeName())
	}
	inventory, err := backend.Inventory(ctx, c, state)
	if err != nil || len(inventory) != 1 || inventory[0].ID != "shell" {
		t.Fatalf("unexpected PTY inventory: %+v err=%v", inventory, err)
	}
	shell := inventory[0]

	first, err := backend.Open(ctx, c, state, domain.Session{ID: "pty_v1", TargetID: "agent_mac", Mode: "tmux", Purpose: "sharing"}, shell)
	if err != nil {
		t.Fatal(err)
	}
	second, err := backend.Open(ctx, c, state, domain.Session{ID: "pty_v2", TargetID: "agent_mac", Mode: "tmux", Purpose: "sharing"}, shell)
	if err != nil {
		first.Close()
		t.Fatal(err)
	}
	// Closing one viewer must not terminate the shared PTY shell.
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(second, "printf 'FDN_PTY_%s\\n' 'MULTI_VIEWER_OK'\n"); err != nil {
		t.Fatal(err)
	}
	readNativeSharing(t, second, "FDN_PTY_MULTI_VIEWER_OK")

	// Newly attaching viewer receives retained scrollback immediately.
	third, err := backend.Open(ctx, c, state, domain.Session{ID: "pty_v3", TargetID: "agent_mac", Mode: "tmux", Purpose: "sharing"}, shell)
	if err != nil {
		second.Close()
		t.Fatal(err)
	}
	readNativeSharing(t, third, "FDN_PTY_MULTI_VIEWER_OK")
	_ = second.Close()
	_ = third.Close()

	// Execution output mirror tails live stdout/stderr and closes on generation retirement.
	execMeta := domain.Terminal{ID: "execution", Name: "Execution output", Generation: "invocation_pty_exec", Kind: "execution"}
	if err := state.Put(ctx, "sharing-execution", execMeta); err != nil {
		t.Fatal(err)
	}
	execDir := filepath.Join(c.StateDir, "invocations", execMeta.Generation)
	for _, name := range []string{"stdout.log", "stderr.log"} {
		if err := secure.Create(filepath.Join(execDir, name), nil); err != nil {
			t.Fatal(err)
		}
	}
	logFile, err := os.OpenFile(filepath.Join(execDir, "stdout.log"), os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	if _, err := logFile.WriteString("FDN_PTY_EXEC_LIVE\n"); err != nil {
		t.Fatal(err)
	}
	execView, err := backend.Open(ctx, c, state, domain.Session{ID: "pty_exec", TargetID: "agent_mac", Mode: "tmux", Purpose: "sharing"}, execMeta)
	if err != nil {
		t.Fatal(err)
	}
	readNativeSharing(t, execView, "FDN_PTY_EXEC_LIVE")
	_ = execView.Close()

	// Simulate restart recovery on EndInput (restarted backend has empty in-memory managed map, recovers via retained ptyOwnerRecord).
	inputSession := domain.Session{ID: "pty_input_1", TargetID: "agent_mac", Mode: "tmux", Purpose: "sharing-input", TerminalID: shell.ID}
	if err := state.Put(ctx, sharingInputKey(inputSession.ID), sharingInputRecord{Session: inputSession, Terminal: shell}); err != nil {
		t.Fatal(err)
	}
	restarted := newNativeSharingBackend(ctx)
	restarted.forcePTY = true
	defer restarted.Close()
	if err := restarted.EndInput(ctx, c, state, inputSession); err != nil {
		t.Fatalf("EndInput after simulated restart failed: %v", err)
	}
	afterInventory, err := restarted.Inventory(ctx, c, state)
	if err != nil {
		t.Fatal(err)
	}
	if afterInventory[0].Generation == shell.Generation {
		t.Fatalf("EndInput did not rotate PTY shell generation: %s", afterInventory[0].Generation)
	}
}
