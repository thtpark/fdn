// Package watchdog supervises one local service runner. It has no remote signal
// API: the only process it can stop is its own unreaped child.
package watchdog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/thtpark/fdn/internal/config"

	"golang.org/x/sys/unix"
)

const (
	pulseInterval = 20 * time.Second
	stallTimeout  = 3 * time.Minute
	exitGrace     = 10 * time.Second
	childArg      = "--supervised-runner"
)

type contextKey struct{}
type controller struct {
	conn net.Conn
	last time.Time
}

// Native is called only by the service executable. Embedded, CLI and test
// engines never spawn processes. The internal runner receives one connected
// socket, never a PID, executable name or command from the network.
func Native(ctx context.Context, args []string) (context.Context, []string, error) {
	if len(args) == 0 || args[0] != childArg {
		return context.WithValue(ctx, contextKey{}, true), args, nil
	}
	if len(args) != 2 || args[1] == "" {
		return nil, nil, errors.New("invalid supervised runner")
	}
	parent := os.NewFile(3, "watchdog")
	if parent == nil {
		return nil, nil, errors.New("missing supervisor channel")
	}
	// FileConn duplicates the inherited socket with close-on-exec. Release the
	// inherited original before any provider, helper or terminal can start.
	conn, err := net.FileConn(parent)
	parent.Close()
	if err != nil {
		return nil, nil, err
	}
	if _, ok := conn.(*net.UnixConn); !ok {
		conn.Close()
		return nil, nil, errors.New("supervisor channel must be local")
	}
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		var b [1]byte
		_, _ = conn.Read(b[:]) // No commands. EOF means the parent disappeared.
		cancel()
	}()
	context.AfterFunc(ctx, func() { _ = conn.Close() })
	return context.WithValue(ctx, contextKey{}, &controller{conn: conn}), []string{"--config", args[1], "serve"}, nil
}

func IsSupervisor(ctx context.Context) bool {
	parent, _ := ctx.Value(contextKey{}).(bool)
	return parent
}

// Heartbeats are sent by the actual scheduling loop. The independent health
// publisher cannot accidentally keep a wedged controller looking healthy.
func Heartbeats(ctx context.Context) (ticks <-chan time.Time, stop func()) {
	if _, ok := ctx.Value(contextKey{}).(*controller); !ok {
		return nil, func() {}
	}
	ticker := time.NewTicker(pulseInterval)
	return ticker.C, ticker.Stop
}

// Pulse must only be called from the controller. Suspend monitoring across
// housekeeping that runs outside the work lock and may take arbitrarily long.
func Pulse(ctx context.Context, armed bool) {
	c, _ := ctx.Value(contextKey{}).(*controller)
	if c == nil || ctx.Err() != nil {
		return
	}
	var b byte
	if armed {
		if time.Since(c.last) < pulseInterval/2 {
			return
		}
		b = 1
		c.last = time.Now()
	} else {
		c.last = time.Time{}
	}
	if err := c.conn.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
		_ = c.conn.Close()
		return
	}
	if _, err := c.conn.Write([]byte{b}); err != nil {
		_ = c.conn.Close() // lost proof disarms supervision and cancels this runner
	}
}

type observation struct {
	at    time.Time
	armed bool
}

type supervisor struct {
	timeout, grace time.Duration
	last           atomic.Pointer[observation]
	recover        admission
	log            io.Writer
}

func (s *supervisor) observe(conn net.Conn) {
	var buf [128]byte
	for {
		n, err := conn.Read(buf[:])
		if n > 0 {
			s.last.Store(&observation{at: time.Now(), armed: buf[n-1] == 1})
		}
		if err != nil {
			s.last.Store(nil)
			return
		}
	}
}

// supervise joins the child even on shutdown. A successful child exit after a
// watchdog intervention must still fail the native unit to request a relaunch.
func (s *supervisor) supervise(ctx context.Context, cmd *exec.Cmd, conn net.Conn) error {
	defer conn.Close()
	go s.observe(conn)
	done := make(chan struct{})
	var exit error
	go func() {
		exit = cmd.Wait()
		close(done)
	}()
	ticker := time.NewTicker(s.timeout / 6)
	defer ticker.Stop()
	previous := ""
	for {
		select {
		case <-done:
			return exit
		case <-ctx.Done():
			// A native stop is never authority to force an automatic restart.
			_ = cmd.Process.Signal(syscall.SIGTERM)
			<-done
			return exit
		case <-ticker.C:
		}
		o := s.last.Load()
		if o == nil || !o.armed || time.Since(o.at) < s.timeout {
			previous = ""
			continue
		}
		still := func() bool { return ctx.Err() == nil && s.last.Load() == o }
		intervened := false
		err := s.recover(ctx, still, func() error {
			if !still() {
				return nil
			}
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				return err
			}
			intervened = true
			timer := time.NewTimer(s.grace)
			defer timer.Stop()
			select {
			case <-done:
			case <-timer.C:
				// Admission remains locked. Never target a PID from a record.
				_ = cmd.Process.Kill()
				<-done
			}
			return nil
		})
		if intervened {
			return errors.New("watchdog stopped an unresponsive idle controller; native service restart required")
		}
		if err != nil && previous != err.Error() {
			previous = err.Error()
			fmt.Fprintln(s.log, "watchdog: controller stalled, recovery deferred:", previous)
		}
	}
}

// Run leaves the installed binary as the native main process and delegates
// only its own serve loop to an identical binary. The manager retains its
// established crash policy, process group, user, and shutdown semantics.
func Run(ctx context.Context, original config.Worker, id string, check Check, log io.Writer) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	s := supervisor{timeout: stallTimeout, grace: exitGrace, recover: guard(original, id, check), log: log}
	cmd := exec.Command(executable, childArg, original.SourcePath())
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return s.launch(ctx, cmd)
}

func socketpair() (net.Conn, *os.File, error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		return nil, nil, err
	}
	unix.CloseOnExec(fds[0])
	unix.CloseOnExec(fds[1])
	monitor := os.NewFile(uintptr(fds[0]), "monitor")
	child := os.NewFile(uintptr(fds[1]), "controller")
	conn, err := net.FileConn(monitor)
	monitor.Close()
	if err != nil {
		child.Close()
		return nil, nil, err
	}
	return conn, child, nil
}

func (s *supervisor) launch(ctx context.Context, cmd *exec.Cmd) error {
	conn, child, err := socketpair()
	if err != nil {
		return err
	}
	cmd.ExtraFiles = []*os.File{child}
	if err := cmd.Start(); err != nil {
		child.Close()
		conn.Close()
		return err
	}
	child.Close()
	return s.supervise(ctx, cmd, conn)
}
