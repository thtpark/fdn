package remote

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/creack/pty"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/process"
	"github.com/thtpark/fdn/internal/secure"
)

const ptyScrollbackLimit = 64 << 10

type ptyOwnerRecord struct {
	Active bool         `json:"active"`
	Owner  ownedProcess `json:"owner"`
}

type ptySharedTerminal struct {
	terminal domain.Terminal
	state    *local.State
	ownerKey string
	ptmx     *os.File
	identity ownedProcess
	done     chan struct{}

	mu         sync.Mutex
	scrollback []byte
	viewers    map[*ptyViewerEndpoint]struct{}
	exited     bool
	closed     bool
	closeOnce  sync.Once
	closeErr   error
}

type ptyViewerEndpoint struct {
	parent    *ptySharedTerminal
	pipeR     *io.PipeReader
	pipeW     *io.PipeWriter
	queue     chan []byte
	stopCh    chan struct{}
	writerEnd chan struct{}
	closeOnce sync.Once
}

func resolveInteractiveShell() []string {
	if candidate := os.Getenv("SHELL"); filepath.IsAbs(candidate) {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0111 != 0 {
			return []string{candidate, "-i"}
		}
	}
	if runtime.GOOS == "darwin" {
		if info, err := os.Stat("/bin/zsh"); err == nil && !info.IsDir() {
			return []string{"/bin/zsh", "-i"}
		}
	}
	return []string{"/bin/sh", "-i"}
}

func startPTYSharedTerminal(ctx context.Context, c config.Worker, state *local.State, terminal domain.Terminal, workspaceRef, key string) (*ptySharedTerminal, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	command := resolveInteractiveShell()
	dir, _ := os.UserHomeDir()
	if dir == "" {
		dir = c.StateDir
	}
	if terminal.Kind == "execution" {
		directory := filepath.Join(c.StateDir, "invocations", terminal.Generation)
		for _, name := range []string{"stdout.log", "stderr.log"} {
			file, err := waitExecutionLog(ctx, filepath.Join(directory, name))
			if err != nil {
				return nil, err
			}
			info, statErr := file.Stat()
			closeErr := file.Close()
			if statErr != nil || closeErr != nil {
				return nil, errors.Join(statErr, closeErr)
			}
			if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
				return nil, domain.Fail(domain.Denied, "execution output must remain a private regular file")
			}
			if err := secure.CheckOwner(info); err != nil {
				return nil, err
			}
		}
		command = []string{"tail", "-q", "-n", "+1", "-F", filepath.Join(directory, "stdout.log"), filepath.Join(directory, "stderr.log")}
		dir = directory
	} else if workspaceRef != "" {
		binding, err := state.Workspace(ctx, workspaceRef)
		if err != nil {
			return nil, err
		}
		dir = binding.Path
	}

	cmd := exec.Command(command[0], command[1:]...)
	cmd.Dir = dir
	cmd.Env = process.Environment("TERM=xterm-256color")
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 40, Cols: 120})
	if err != nil {
		return nil, err
	}
	identity, inspectErr := inspectProcess(cmd.Process.Pid)
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	if inspectErr != nil || identity == nil || !identity.valid() {
		closeErr := ptmx.Close()
		killErr := cmd.Process.Kill()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			killErr = errors.Join(killErr, domain.Fail(domain.Prerequisite, "PTY sharing terminal did not join after failed identity capture"))
		}
		return nil, &process.CleanupError{Err: errors.Join(inspectErr, closeErr, killErr, domain.Fail(domain.Prerequisite, "PTY sharing terminal lacks exact native process identity"))}
	}

	ownerKey := "sharing-pty-owner:" + domain.Hash(key)
	if err := state.Put(ctx, ownerKey, ptyOwnerRecord{Active: true, Owner: *identity}); err != nil {
		_ = ptmx.Close()
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		stopErr := identity.stop(stopCtx)
		cancel()
		return nil, errors.Join(err, stopErr)
	}

	t := &ptySharedTerminal{
		terminal: terminal,
		state:    state,
		ownerKey: ownerKey,
		ptmx:     ptmx,
		identity: *identity,
		done:     done,
		viewers:  map[*ptyViewerEndpoint]struct{}{},
	}
	go t.readLoop()
	return t, nil
}

func (t *ptySharedTerminal) alive() bool {
	select {
	case <-t.done:
		return false
	default:
	}
	stopped, err := t.identity.stopped()
	return err == nil && !stopped
}

func (t *ptySharedTerminal) readLoop() {
	buf := make([]byte, 4096)
	for {
		n, err := t.ptmx.Read(buf)
		if n > 0 {
			chunk := bytes.Clone(buf[:n])
			t.mu.Lock()
			t.scrollback = append(t.scrollback, chunk...)
			if len(t.scrollback) > ptyScrollbackLimit {
				t.scrollback = bytes.Clone(t.scrollback[len(t.scrollback)-ptyScrollbackLimit:])
			}
			for viewer := range t.viewers {
				viewer.enqueue(chunk)
			}
			t.mu.Unlock()
		}
		if err != nil {
			t.mu.Lock()
			t.exited = true
			for viewer := range t.viewers {
				viewer.closeFromParent()
			}
			clear(t.viewers)
			t.mu.Unlock()
			return
		}
	}
}

func (t *ptySharedTerminal) attach() (io.ReadWriteCloser, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil, domain.Fail(domain.Conflict, "PTY sharing terminal has closed")
	}
	pipeR, pipeW := io.Pipe()
	viewer := &ptyViewerEndpoint{
		parent:    t,
		pipeR:     pipeR,
		pipeW:     pipeW,
		queue:     make(chan []byte, 64),
		stopCh:    make(chan struct{}),
		writerEnd: make(chan struct{}),
	}
	if len(t.scrollback) > 0 {
		viewer.queue <- bytes.Clone(t.scrollback)
	}
	if t.exited {
		close(viewer.stopCh)
	} else {
		t.viewers[viewer] = struct{}{}
	}
	go viewer.writeLoop()
	return viewer, nil
}

func (t *ptySharedTerminal) detach(v *ptyViewerEndpoint) {
	t.mu.Lock()
	delete(t.viewers, v)
	t.mu.Unlock()
}

func (t *ptySharedTerminal) close(ctx context.Context) error {
	t.closeOnce.Do(func() {
		t.mu.Lock()
		t.closed = true
		for viewer := range t.viewers {
			viewer.closeFromParent()
		}
		clear(t.viewers)
		t.mu.Unlock()

		ptmxErr := t.ptmx.Close()
		if errors.Is(ptmxErr, os.ErrClosed) {
			ptmxErr = nil
		}
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		stopErr := t.identity.stop(stopCtx)
		select {
		case <-t.done:
		case <-stopCtx.Done():
			stopErr = errors.Join(stopErr, stopCtx.Err())
		}
		var stateErr error
		if stopErr == nil && t.state != nil && t.ownerKey != "" {
			stateErr = t.state.Put(stopCtx, t.ownerKey, ptyOwnerRecord{Active: false, Owner: t.identity})
		}
		t.closeErr = errors.Join(ptmxErr, stopErr, stateErr)
	})
	return t.closeErr
}

func recoverRetainedPTYOwner(ctx context.Context, state *local.State, key string) (bool, error) {
	ownerKey := "sharing-pty-owner:" + domain.Hash(key)
	var record ptyOwnerRecord
	found, err := state.Get(ctx, ownerKey, &record)
	if err != nil || !found {
		return false, err
	}
	if !record.Active {
		return true, nil
	}
	stopCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := record.Owner.stop(stopCtx); err != nil {
		return true, err
	}
	return true, state.Put(stopCtx, ownerKey, ptyOwnerRecord{Active: false, Owner: record.Owner})
}

func (v *ptyViewerEndpoint) enqueue(chunk []byte) {
	select {
	case <-v.stopCh:
		return
	default:
	}
	select {
	case v.queue <- chunk:
	default:
		// Slow viewer falls behind; close this viewer pipe rather than stalling the PTY producer.
		v.closeFromParent()
	}
}

func (v *ptyViewerEndpoint) writeLoop() {
	defer close(v.writerEnd)
	defer v.pipeW.Close()
	for {
		select {
		case chunk := <-v.queue:
			if _, err := v.pipeW.Write(chunk); err != nil {
				return
			}
		case <-v.stopCh:
			for {
				select {
				case chunk := <-v.queue:
					if _, err := v.pipeW.Write(chunk); err != nil {
						return
					}
				default:
					return
				}
			}
		}
	}
}

func (v *ptyViewerEndpoint) closeFromParent() {
	v.closeOnce.Do(func() {
		close(v.stopCh)
	})
}

func (v *ptyViewerEndpoint) Read(p []byte) (int, error) {
	return v.pipeR.Read(p)
}

func (v *ptyViewerEndpoint) Write(p []byte) (int, error) {
	return v.parent.ptmx.Write(p)
}

func (v *ptyViewerEndpoint) Close() error {
	v.parent.detach(v)
	v.closeFromParent()
	err := v.pipeR.Close()
	if errors.Is(err, os.ErrClosed) {
		err = nil
	}
	<-v.writerEnd
	return err
}
