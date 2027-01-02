package remote

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/creack/pty"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/display"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/process"
	"github.com/thtpark/fdn/internal/provider"
	"github.com/thtpark/fdn/internal/secure"
)

type Native struct {
	Runner    process.Runner
	Command   []string
	Directory string
}

const nativeStartupTimeout = 3 * time.Second

// Installed targets run the same protected method selector as a local login.
// Keep native account login for older CLIs and unpaired development binaries.
func authenticationCommand(plan provider.LoginPlan, name, configPath, executable string) (string, []string) {
	if (name == "antigravity" || plan.OpenAIKey) && configPath != "" && executable != "" {
		cli := filepath.Join(filepath.Dir(executable), "agent-cli")
		if info, err := os.Stat(cli); err == nil && info.Mode().IsRegular() && info.Mode()&0111 != 0 {
			return cli, []string{"--config", configPath, "provider", "login", "--provider", name, "--session-admitted"}
		}
	}
	return plan.Path, plan.Args
}

func (n Native) Open(ctx context.Context, s domain.Session, c config.Worker) (io.ReadWriteCloser, error) {
	return n.OpenOwned(ctx, s, c, domain.NewID("native"))
}

func (n Native) OpenOwned(ctx context.Context, s domain.Session, c config.Worker, generation string) (io.ReadWriteCloser, error) {
	if s.Mode == "vnc" {
		return display.Open(ctx, c, s)
	}
	if err := ctx.Err(); err != nil {
		return nil, &startupFailure{error: err, clean: true}
	}
	if s.Mode != "tmux" {
		return nil, &startupFailure{error: domain.Fail(domain.Invalid, "unsupported session endpoint"), clean: true}
	}
	path, socket, err := sessionNativePaths(c, s.ID, generation)
	if err != nil {
		return nil, &startupFailure{error: err, clean: true}
	}
	if _, err := os.Lstat(socket); !errors.Is(err, os.ErrNotExist) {
		return nil, domain.Fail(domain.Conflict, "native session namespace already exists or cannot be inspected")
	}
	directory := c.StateDir
	if n.Directory != "" {
		directory = n.Directory
	}
	socketArgument, socketDirectory := tmuxSocketLocation(socket)
	args := []string{"-S", socketArgument, "-f", "/dev/null", "new-session", "-s", "foundation"}
	if socketDirectory != "" {
		args = append(args, "-c", directory)
	}
	if s.Purpose == "authentication" {
		plan, err := provider.New(c).PlanLogin(ctx, s.Provider)
		if err != nil {
			return nil, &startupFailure{error: err, clean: true}
		}
		exe, _ := os.Executable()
		path, native := authenticationCommand(plan, s.Provider, c.SourcePath(), exe)
		args = append(append(args, path), native...)
	} else if len(n.Command) != 0 {
		args = append(args, n.Command...)
	}
	record := nativeSession{Version: 1, SessionID: s.ID, TargetID: s.TargetID, Generation: generation, State: "launching"}
	data, err := json.Marshal(record)
	if err != nil {
		return nil, &startupFailure{error: err, clean: true}
	}
	if err := secure.Create(path, data); err != nil {
		return nil, &startupFailure{error: err, clean: !errors.Is(err, os.ErrExist)}
	}
	cmd := exec.Command("tmux", args...)
	extraEnv := []string{"TERM=xterm-256color"}
	if c.SourcePath() != "" {
		extraEnv = append(extraEnv, config.WorkerConfigEnvironment+"="+c.SourcePath())
	}
	if s.Purpose == "authentication" {
		extraEnv = append(extraEnv, "FDN_SESSION_ADMITTED=1")
	}
	cmd.Env = process.Environment(extraEnv...)
	cmd.Dir = directory
	if socketDirectory != "" {
		cmd.Dir = socketDirectory
	}
	terminal, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 40, Cols: 120})
	if err != nil {
		if cmd.Process == nil {
			record.State = "cleaned"
			saveErr := writeNativeSession(path, record)
			return nil, &startupFailure{error: errors.Join(err, saveErr), clean: saveErr == nil}
		}
		return nil, err
	}
	// Capture the kernel identity before Wait can reap a fast-exiting client.
	client, inspectErr := inspectProcess(cmd.Process.Pid)
	done := make(chan struct{})
	var waitErr error
	go func() { waitErr = cmd.Wait(); close(done) }()
	endpoint := &nativeTerminal{File: terminal, cmd: cmd, done: done, socket: socket, path: path, record: record, native: n}
	if inspectErr != nil || client == nil || !client.valid() {
		return endpoint, errors.Join(inspectErr, domain.Fail(domain.Prerequisite, "native session client ownership was not durably captured"))
	}
	endpoint.record.Client = client
	endpoint.record.State = "running"
	if err := writeNativeSession(path, endpoint.record); err != nil {
		return endpoint, err
	}
	startup, cancelStartup := context.WithTimeout(ctx, nativeStartupTimeout)
	defer cancelStartup()
	startupError := func(cause error) error {
		if err := ctx.Err(); err != nil {
			return errors.Join(cause, err)
		}
		if err := startup.Err(); err != nil {
			return errors.Join(domain.Fail(domain.Prerequisite, "native session readiness was not proven before the startup deadline"), cause, err)
		}
		return cause
	}
	var readinessErr error
	for {
		server, err := n.serverIdentity(startup, socket)
		if err != nil {
			return endpoint, startupError(err)
		}
		if server != nil {
			if endpoint.record.Server == nil {
				endpoint.record.Server = server
				if err := writeNativeSession(path, endpoint.record); err != nil {
					return endpoint, err
				}
			} else if *server != *endpoint.record.Server {
				return endpoint, domain.Fail(domain.Conflict, "native session server ownership changed during startup")
			}
			_, readinessErr = n.tmux(startup, socket, "has-session", "-t", "=foundation")
			if readinessErr == nil {
				return endpoint, startupError(nil)
			}
			var exit *exec.ExitError
			var cleanup *process.CleanupError
			if errors.As(readinessErr, &cleanup) || !errors.As(readinessErr, &exit) || exit.ExitCode() != 1 {
				return endpoint, startupError(readinessErr)
			}
		}
		select {
		case <-startup.Done():
			return endpoint, startupError(readinessErr)
		case <-done:
			return endpoint, errors.Join(domain.Fail(domain.Prerequisite, "native session client exited before session readiness was proven"), waitErr)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

type nativeTerminal struct {
	*os.File
	cmd    *exec.Cmd
	done   <-chan struct{}
	socket string
	path   string
	record nativeSession
	native Native
	mu     sync.Mutex
	closed bool
}

func (t *nativeTerminal) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cleanupErr := t.native.cleanNativeSession(ctx, t.path, t.socket, &t.record)
	closeErr := t.File.Close()
	if errors.Is(closeErr, os.ErrClosed) {
		closeErr = nil
	}
	if cleanupErr != nil || closeErr != nil {
		return errors.Join(cleanupErr, closeErr)
	}
	select {
	case <-t.done:
		t.closed = true
		return nil
	case <-ctx.Done():
		return &process.CleanupError{Err: domain.Fail(domain.Prerequisite, "owned terminal client has not completed shutdown")}
	}
}
