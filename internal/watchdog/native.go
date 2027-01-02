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
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"

	"golang.org/x/sys/unix"
)

const (
	pulseInterval = 20 * time.Second
	stallTimeout  = 3 * time.Minute
	exitGrace     = 10 * time.Second
	childArg      = "--supervised-runner"
)

const (
	suspend byte = iota
	pulse
	reading
	finishedRead
)

type contextKey struct{}
type controller struct {
	conn    net.Conn
	last    time.Time
	resumed chan struct{}
	done    <-chan struct{}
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
	// If the private invocation is attempted without an inherited socket,
	// fd 3 may already be a Go runtime or signal descriptor. Do not adopt
	// (and later close) it before verifying the connected socket type.
	kind, err := unix.GetsockoptInt(3, unix.SOL_SOCKET, unix.SO_TYPE)
	if err != nil || kind != unix.SOCK_STREAM {
		return nil, nil, errors.New("missing supervisor channel")
	}
	peer, err := unix.Getpeername(3)
	if _, ok := peer.(*unix.SockaddrUnix); err != nil || !ok {
		return nil, nil, errors.New("invalid supervisor channel")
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
	c := &controller{conn: conn, resumed: make(chan struct{}), done: ctx.Done()}
	go func() {
		defer cancel() // EOF means the parent disappeared.
		var b [1]byte
		for {
			if _, err := io.ReadFull(conn, b[:]); err != nil || b[0] != finishedRead {
				return
			}
			select {
			case c.resumed <- struct{}{}:
			case <-ctx.Done():
				return
			}
		}
	}()
	context.AfterFunc(ctx, func() { _ = conn.Close() })
	return context.WithValue(ctx, contextKey{}, c), []string{"--config", args[1], "serve"}, nil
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
	if !armed {
		c.last = time.Time{}
		c.send(suspend)
	} else if time.Since(c.last) >= pulseInterval/2 {
		c.last = time.Now()
		c.send(pulse)
	}
}

func (c *controller) send(b byte) bool {
	if c.conn.SetWriteDeadline(time.Now().Add(time.Second)) == nil {
		if _, err := c.conn.Write([]byte{b}); err == nil {
			return true
		}
	}
	_ = c.conn.Close() // lost proof disarms supervision and cancels this runner
	return false
}

// ReadOnly brackets a single bounded, side-effect-free check by the scheduling
// loop while holding work.lock. The controller cannot proceed to a write or
// release the slot without its parent's acknowledgement or a service stop.
// Never use this from background goroutines, work execution or reconciliation.
func ReadOnly[T any](ctx context.Context, read func() (T, error)) (T, error) {
	c, _ := ctx.Value(contextKey{}).(*controller)
	if c == nil {
		return read()
	}
	var zero T
	if !c.send(reading) {
		return zero, context.Canceled
	}
	result, err := read()
	if !c.send(finishedRead) {
		return zero, context.Canceled
	}
	// Wait on the service, not the individual step. A cancelled step cannot
	// leave a stale acknowledgement for the next read.
	select {
	case <-c.done:
		return zero, context.Canceled
	case <-c.resumed:
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		c.last = time.Now()
		return result, err
	}
}

type observation struct {
	at              time.Time
	armed, readOnly bool
}

type supervisor struct {
	timeout, grace time.Duration
	last           atomic.Pointer[observation]
	transition     sync.Mutex
	recover        admission
	log            io.Writer
}

func (s *supervisor) observe(conn net.Conn) {
	defer conn.Close()
	defer s.last.Store(nil)
	var b [1]byte
	for {
		if _, err := io.ReadFull(conn, b[:]); err != nil || b[0] > finishedRead {
			return
		}
		s.last.Store(&observation{at: time.Now(), armed: b[0] != suspend, readOnly: b[0] == reading})
		if b[0] == finishedRead {
			// Serialize resuming work with the final decision to terminate.
			// While the parent checks admission, a reply invalidates the
			// observation immediately. Once committed, no reply can escape.
			s.transition.Lock()
			_, err := conn.Write(b[:])
			s.transition.Unlock()
			if err != nil {
				return
			}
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
		err := s.recover(ctx, o.readOnly, still, func(reserve func() error) error {
			s.transition.Lock()
			defer s.transition.Unlock()
			if !still() {
				return nil
			}
			if err := reserve(); err != nil {
				return err
			}
			if ctx.Err() != nil {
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
			return domain.Fail(domain.Unavailable, "watchdog stopped an unresponsive controller; native service restart required")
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
