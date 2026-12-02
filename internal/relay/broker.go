package relay

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/foundation"
)

const relayPipeBuffer = 512 << 10

type slot struct {
	target    net.Conn
	requester net.Conn
	done      chan struct{}
	once      sync.Once
}

type endpoint struct {
	net.Conn
	close func()
	once  sync.Once
}

func (c *endpoint) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.close)
	return err
}

type Broker struct {
	store  *foundation.Store
	mu     sync.Mutex
	slots  map[string]*slot
	closed bool
}

func New(store *foundation.Store) *Broker {
	return &Broker{store: store, slots: map[string]*slot{}}
}

func (b *Broker) Open(ctx context.Context, actor, id, side string) (net.Conn, error) {
	watermark, err := b.store.Updates(ctx, actor, "", 1)
	if err != nil {
		return nil, err
	}
	session, err := b.store.SessionAccess(ctx, actor, id, side)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil, domain.Fail(domain.Unavailable, "relay is stopping")
	}
	s := b.slots[id]
	if s == nil {
		s = &slot{done: make(chan struct{})}
		b.slots[id] = s
	}
	if (side == "target" && s.target != nil) || (side == "requester" && s.requester != nil) {
		b.mu.Unlock()
		return nil, domain.Fail(domain.Conflict, "relay side is already connected")
	}
	local, peer := newBufferedConnPair(relayPipeBuffer)
	if side == "target" {
		s.target = peer
	} else {
		s.requester = peer
	}
	if s.target != nil && s.requester != nil {
		go b.bridge(id, s, s.target, s.requester)
	}
	b.mu.Unlock()
	go b.guard(ctx, actor, id, side, watermark.NextCursor, session, s)
	return &endpoint{Conn: local, close: func() { b.retire(id, s) }}, nil
}

func (b *Broker) guard(ctx context.Context, actor, id, side, cursor string, initial domain.Session, s *slot) {
	var cancel context.CancelFunc
	if initial.Permanent() {
		ctx, cancel = context.WithCancel(ctx)
	} else {
		ctx, cancel = context.WithDeadline(ctx, time.Unix(initial.ExpiresAt, 0))
	}
	defer cancel()
	stop := context.AfterFunc(ctx, func() { b.retire(id, s) })
	defer stop()
	go func() {
		select {
		case <-s.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	for {
		page, err := b.store.WaitUpdates(ctx, actor, cursor, 200)
		if err != nil {
			b.retire(id, s)
			return
		}
		cursor = page.NextCursor
		if len(page.Items) > 0 {
			current, err := b.store.SessionAccess(ctx, actor, id, side)
			if err != nil || (initial.Sharing() && (current.SelectionRevision != initial.SelectionRevision || current.InputEpoch != initial.InputEpoch)) {
				b.retire(id, s)
				return
			}
		}
	}
}

// Serve is the browser/business-fixture edge. Native relay traffic uses Open
// and bounded binary messages, not a WebSocket on Foundation's SSH ingress.
func (b *Broker) Serve(w http.ResponseWriter, r *http.Request, actor, id, side string) {
	stream, err := b.Open(r.Context(), actor, id, side)
	if err != nil {
		http.Error(w, "relay authority unavailable", domain.HTTPStatus(err))
		return
	}
	defer stream.Close()
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	ws := websocket.NetConn(r.Context(), conn, websocket.MessageBinary)
	conn.SetReadLimit(relayPipeBuffer)
	buf := make([]byte, 128<<10)
	bufBack := make([]byte, 128<<10)
	done := make(chan struct{}, 2)
	go func() { _, _ = io.CopyBuffer(stream, ws, buf); done <- struct{}{} }()
	go func() { _, _ = io.CopyBuffer(ws, stream, bufBack); done <- struct{}{} }()
	<-done
	_ = ws.Close()
	_ = stream.Close()
	<-done
}

func (b *Broker) bridge(id string, s *slot, target, requester net.Conn) {
	done := make(chan error, 2)
	go func() { _, err := io.CopyBuffer(target, requester, make([]byte, 128<<10)); done <- err }()
	go func() { _, err := io.CopyBuffer(requester, target, make([]byte, 128<<10)); done <- err }()
	first := <-done
	b.retire(id, s)
	second := <-done
	for _, err := range []error{first, second} {
		if err != nil && !IsClosed(err) {
			slog.Warn("relay stream ended", "code", domain.AsFault(err).Code)
		}
	}
}

func (b *Broker) retire(id string, s *slot) {
	s.once.Do(func() {
		b.mu.Lock()
		if b.slots[id] == s {
			delete(b.slots, id)
		}
		target, requester := s.target, s.requester
		close(s.done)
		b.mu.Unlock()
		if target != nil {
			_ = target.Close()
		}
		if requester != nil {
			_ = requester.Close()
		}
	})
}

func (b *Broker) Close() error {
	b.mu.Lock()
	b.closed = true
	slots := make(map[string]*slot, len(b.slots))
	for id, s := range b.slots {
		slots[id] = s
	}
	b.mu.Unlock()
	for id, s := range slots {
		b.retire(id, s)
	}
	return nil
}

func IsClosed(err error) bool {
	return errors.Is(err, net.ErrClosed) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe)
}

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "pipe" }

type pipeDeadline struct {
	mu     sync.Mutex
	timer  *time.Timer
	cancel chan struct{}
}

func makePipeDeadline() pipeDeadline {
	return pipeDeadline{cancel: make(chan struct{})}
}

func (d *pipeDeadline) set(t time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.timer != nil && !d.timer.Stop() {
		<-d.cancel
	}
	d.timer = nil
	closed := isClosedChan(d.cancel)
	if t.IsZero() {
		if closed {
			d.cancel = make(chan struct{})
		}
		return
	}
	if dur := time.Until(t); dur > 0 {
		if closed {
			d.cancel = make(chan struct{})
		}
		d.timer = time.AfterFunc(dur, func() {
			close(d.cancel)
		})
		return
	}
	if !closed {
		close(d.cancel)
	}
}

func (d *pipeDeadline) wait() chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cancel
}

func isClosedChan(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

type oneWayBuffer struct {
	mu          sync.Mutex
	buf         []byte
	head        int
	size        int
	readClosed  bool
	writeClosed bool
	readWake    chan struct{}
	writeWake   chan struct{}
}

func newOneWayBuffer(capacity int) *oneWayBuffer {
	return &oneWayBuffer{
		buf:       make([]byte, capacity),
		readWake:  make(chan struct{}),
		writeWake: make(chan struct{}),
	}
}

func (b *oneWayBuffer) notifyReadLocked() {
	close(b.readWake)
	b.readWake = make(chan struct{})
}

func (b *oneWayBuffer) notifyWriteLocked() {
	close(b.writeWake)
	b.writeWake = make(chan struct{})
}

func (b *oneWayBuffer) read(p []byte, deadline *pipeDeadline) (int, error) {
	if len(p) == 0 {
		b.mu.Lock()
		closed := b.readClosed
		b.mu.Unlock()
		if closed {
			return 0, net.ErrClosed
		}
		return 0, nil
	}
	for {
		b.mu.Lock()
		if b.readClosed {
			b.mu.Unlock()
			return 0, net.ErrClosed
		}
		if b.size > 0 {
			n := min(len(p), b.size)
			first := min(n, len(b.buf)-b.head)
			copy(p[:first], b.buf[b.head:b.head+first])
			if first < n {
				copy(p[first:n], b.buf[:n-first])
			}
			b.head = (b.head + n) % len(b.buf)
			b.size -= n
			b.notifyWriteLocked()
			b.mu.Unlock()
			return n, nil
		}
		if b.writeClosed {
			b.mu.Unlock()
			return 0, io.EOF
		}
		dl := deadline.wait()
		if isClosedChan(dl) {
			b.mu.Unlock()
			return 0, os.ErrDeadlineExceeded
		}
		wake := b.readWake
		b.mu.Unlock()
		select {
		case <-wake:
		case <-dl:
			return 0, os.ErrDeadlineExceeded
		}
	}
}

func (b *oneWayBuffer) write(p []byte, deadline *pipeDeadline, ownClosed *sync.Once) (int, error) {
	_ = ownClosed
	written := 0
	for {
		b.mu.Lock()
		if b.writeClosed {
			b.mu.Unlock()
			return written, net.ErrClosed
		}
		if b.readClosed {
			b.mu.Unlock()
			return written, io.ErrClosedPipe
		}
		dl := deadline.wait()
		if isClosedChan(dl) {
			b.mu.Unlock()
			return written, os.ErrDeadlineExceeded
		}
		if len(p) == 0 {
			b.mu.Unlock()
			return written, nil
		}
		if free := len(b.buf) - b.size; free > 0 {
			n := min(len(p), free)
			tail := (b.head + b.size) % len(b.buf)
			first := min(n, len(b.buf)-tail)
			copy(b.buf[tail:tail+first], p[:first])
			if first < n {
				copy(b.buf[:n-first], p[first:n])
			}
			b.size += n
			written += n
			p = p[n:]
			b.notifyReadLocked()
			if len(p) == 0 {
				b.mu.Unlock()
				return written, nil
			}
		}
		wake := b.writeWake
		b.mu.Unlock()
		select {
		case <-wake:
		case <-dl:
			return written, os.ErrDeadlineExceeded
		}
	}
}

func (b *oneWayBuffer) closeRead() {
	b.mu.Lock()
	if !b.readClosed {
		b.readClosed = true
		b.notifyReadLocked()
		b.notifyWriteLocked()
	}
	b.mu.Unlock()
}

func (b *oneWayBuffer) closeWrite() {
	b.mu.Lock()
	if !b.writeClosed {
		b.writeClosed = true
		b.notifyReadLocked()
		b.notifyWriteLocked()
	}
	b.mu.Unlock()
}

type bufferedPipeConn struct {
	rx            *oneWayBuffer
	tx            *oneWayBuffer
	readDeadline  pipeDeadline
	writeDeadline pipeDeadline
	closeOnce     sync.Once
}

func newBufferedConnPair(capacity int) (net.Conn, net.Conn) {
	aToB := newOneWayBuffer(capacity)
	bToA := newOneWayBuffer(capacity)
	left := &bufferedPipeConn{rx: bToA, tx: aToB, readDeadline: makePipeDeadline(), writeDeadline: makePipeDeadline()}
	right := &bufferedPipeConn{rx: aToB, tx: bToA, readDeadline: makePipeDeadline(), writeDeadline: makePipeDeadline()}
	return left, right
}

func (c *bufferedPipeConn) Read(p []byte) (int, error) {
	return c.rx.read(p, &c.readDeadline)
}

func (c *bufferedPipeConn) Write(p []byte) (int, error) {
	return c.tx.write(p, &c.writeDeadline, &c.closeOnce)
}

func (c *bufferedPipeConn) Close() error {
	c.closeOnce.Do(func() {
		c.rx.closeRead()
		c.tx.closeWrite()
	})
	return nil
}

func (c *bufferedPipeConn) LocalAddr() net.Addr  { return pipeAddr{} }
func (c *bufferedPipeConn) RemoteAddr() net.Addr { return pipeAddr{} }

func (c *bufferedPipeConn) SetDeadline(t time.Time) error {
	c.readDeadline.set(t)
	c.writeDeadline.set(t)
	return nil
}

func (c *bufferedPipeConn) SetReadDeadline(t time.Time) error {
	c.readDeadline.set(t)
	return nil
}

func (c *bufferedPipeConn) SetWriteDeadline(t time.Time) error {
	c.writeDeadline.set(t)
	return nil
}
