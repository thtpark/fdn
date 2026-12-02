package api

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/message"
)

const (
	relayChunkBytes        = 128 << 10
	MaxRelayEnvelopeBytes  = 256 << 10
	relayIdleReadPoll      = 15 * time.Second
	relayPrefetchThreshold = 4 << 10
)

type RelayOpen = domain.RelayOpen
type RelayChunk = domain.RelayChunk
type RelayWritten = domain.RelayWritten

type relayKind uint8

const (
	sessionRelay relayKind = iota
	sharingRelay
	additionRelay
)

type ownerRelayKey struct {
	actor    string
	binding  string
	instance string
	keyGen   int64
	ownerGen int64
}

type ownerRelayRegistry struct {
	mu     sync.Mutex
	owners map[ownerRelayKey]*relayPeer
	closed bool
}

func newOwnerRelayRegistry() *ownerRelayRegistry {
	return &ownerRelayRegistry{owners: map[ownerRelayKey]*relayPeer{}}
}

func (r *ownerRelayRegistry) acquire(server *Server, ownerCtx context.Context, actor domain.Agent, identity domain.CertificateIdentity) *relayPeer {
	if r == nil || ownerCtx == nil || identity.BindingID() == "" || identity.OwnerGeneration <= 0 {
		return nil
	}
	key := ownerRelayKey{
		actor:    actor.ID,
		binding:  identity.BindingID(),
		instance: identity.InstanceID,
		keyGen:   identity.Generation,
		ownerGen: identity.OwnerGeneration,
	}
	r.mu.Lock()
	if r.closed || ownerCtx.Err() != nil {
		r.mu.Unlock()
		return nil
	}
	if existing := r.owners[key]; existing != nil && existing.ctx.Err() == nil {
		r.mu.Unlock()
		return existing
	}
	peer := newRelayPeer(server, ownerCtx, actor)
	r.owners[key] = peer
	r.mu.Unlock()
	context.AfterFunc(ownerCtx, func() {
		r.mu.Lock()
		if r.owners[key] == peer {
			delete(r.owners, key)
		}
		r.mu.Unlock()
		peer.close()
	})
	return peer
}

func (r *ownerRelayRegistry) close() {
	r.mu.Lock()
	r.closed = true
	peers := make([]*relayPeer, 0, len(r.owners))
	for key, peer := range r.owners {
		peers = append(peers, peer)
		delete(r.owners, key)
	}
	r.mu.Unlock()
	for _, peer := range peers {
		peer.close()
	}
}

type relayPeer struct {
	server   *Server
	ctx      context.Context
	actor    domain.Agent
	shared   *relayPeer
	mu       sync.Mutex
	streams  map[string]*relayStream
	openings map[string]relayKind
}

type relayStream struct {
	net.Conn
	readMu       sync.Mutex
	writeMu      sync.Mutex
	authMu       sync.Mutex
	validated    bool
	validatedGen uint64
	expiresAt    int64
	kind         relayKind
	sessionID    string
	side         string
	selection    int64
	inputEpoch   int64
}

func newRelayPeer(server *Server, ctx context.Context, actor domain.Agent) *relayPeer {
	return &relayPeer{server: server, ctx: ctx, actor: actor, streams: map[string]*relayStream{}, openings: map[string]relayKind{}}
}

func (s *Server) newOwnerBoundRelayPeer(connCtx, ownerCtx context.Context, actor domain.Agent, identity domain.CertificateIdentity) *relayPeer {
	peer := newRelayPeer(s, connCtx, actor)
	if s.relayOwners != nil {
		peer.shared = s.relayOwners.acquire(s, ownerCtx, actor, identity)
	}
	return peer
}

func (p *relayPeer) hasTicket(ticket string) bool {
	if p == nil || ticket == "" {
		return false
	}
	p.mu.Lock()
	_, ok := p.streams[ticket]
	if !ok {
		_, ok = p.openings[ticket]
	}
	p.mu.Unlock()
	return ok
}

func (p *relayPeer) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for ticket, stream := range p.streams {
		_ = stream.Close()
		delete(p.streams, ticket)
	}
}

func (p *relayPeer) call(ctx context.Context, request message.Request) ([]byte, error) {
	if len(request.Query) != 0 || len(request.Payload) > MaxRelayEnvelopeBytes {
		return nil, domain.Fail(domain.Invalid, "relay accepts only bounded typed messages")
	}
	if request.Operation == AgentAdditionRelayOperation {
		return p.openAgentAddition(ctx, request)
	}
	addition := strings.HasPrefix(request.Operation, AgentAdditionRelayPrefix+".")
	if addition {
		if p.shared != nil && p.shared.hasTicket(request.Target) {
			return nil, domain.Fail(domain.Denied, "relay ticket belongs to another transport capability")
		}
		return p.callTarget(ctx, request, true)
	}
	if p.shared != nil {
		if request.Target != "" && p.hasTicket(request.Target) {
			return nil, domain.Fail(domain.Denied, "relay ticket belongs to another transport capability")
		}
		return p.shared.callTarget(ctx, request, false)
	}
	return p.callTarget(ctx, request, false)
}

func (p *relayPeer) callTarget(ctx context.Context, request message.Request, addition bool) ([]byte, error) {
	operation := request.Operation
	if addition {
		operation = "relay." + strings.TrimPrefix(operation, AgentAdditionRelayPrefix+".")
	}
	if operation == "relay.open" {
		if request.Target != "" {
			return nil, domain.Fail(domain.Invalid, "relay open does not accept a target override")
		}
		var input RelayOpen
		if err := message.UnmarshalPayload(request.Payload, &input); err != nil {
			return nil, err
		}
		if !domain.ValidOperation(input.Ticket) {
			return nil, domain.Fail(domain.Invalid, "relay ticket is invalid")
		}
		genBefore := p.server.Store.CommitGeneration()
		session, err := p.server.Store.SessionAccess(ctx, p.actor.ID, input.SessionID, input.Side)
		if err != nil {
			return nil, err
		}
		kind := sessionRelay
		if session.Sharing() {
			kind = sharingRelay
		}
		return p.open(ctx, input.Ticket, &relayStream{
			kind: kind, sessionID: session.ID, side: input.Side,
			selection: session.SelectionRevision, inputEpoch: session.InputEpoch,
			validated: true, validatedGen: genBefore, expiresAt: session.ExpiresAt,
		}, func() (net.Conn, error) {
			return p.server.Relay.Open(p.ctx, p.actor.ID, input.SessionID, input.Side)
		})
	}
	if !domain.ValidOperation(request.Target) {
		return nil, domain.Fail(domain.Invalid, "relay ticket is invalid")
	}
	if operation == "relay.close" && len(request.Payload) != 0 {
		return nil, domain.Fail(domain.Invalid, "relay close does not accept a body")
	}
	p.mu.Lock()
	stream := p.streams[request.Target]
	if stream != nil && (stream.kind == additionRelay) != addition {
		p.mu.Unlock()
		return nil, domain.Fail(domain.Denied, "relay ticket belongs to another transport capability")
	}
	if operation == "relay.close" {
		delete(p.streams, request.Target)
	}
	p.mu.Unlock()
	if operation == "relay.close" {
		if stream != nil {
			if err := stream.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				return nil, domain.Fail(domain.Unavailable, "relay cleanup remains pending")
			}
		}
		return message.MarshalPayload(true)
	}
	if stream == nil {
		return nil, domain.Fail(domain.Denied, "relay ticket is not owned by this connection")
	}
	validate := func() error {
		if stream.kind == additionRelay {
			if err := p.additionFounder(ctx); err != nil {
				_ = stream.Close()
				return err
			}
			return nil
		}
		if stream.kind != sharingRelay {
			return nil
		}
		gen := p.server.Store.CommitGeneration()
		now := p.server.Store.NowUnix()
		stream.authMu.Lock()
		cachedValid := stream.validated && stream.validatedGen == gen && (stream.expiresAt == 0 || now < stream.expiresAt)
		stream.authMu.Unlock()
		if cachedValid {
			return nil
		}
		current, err := p.server.Store.SessionAccess(ctx, p.actor.ID, stream.sessionID, stream.side)
		if err != nil || current.SelectionRevision != stream.selection || current.InputEpoch != stream.inputEpoch {
			_ = stream.Close()
			if err != nil {
				return err
			}
			return domain.Fail(domain.Conflict, "sharing resource/input generation changed; reconnect the same viewer")
		}
		stream.authMu.Lock()
		stream.validated = true
		stream.validatedGen = gen
		stream.expiresAt = current.ExpiresAt
		stream.authMu.Unlock()
		return nil
	}
	if err := validate(); err != nil {
		return nil, err
	}
	switch operation {
	case "relay.read":
		if len(request.Payload) != 0 {
			return nil, domain.Fail(domain.Invalid, "relay read does not accept a body")
		}
		stream.readMu.Lock()
		defer stream.readMu.Unlock()
		if ctx.Err() != nil {
			return nil, domain.Fail(domain.Cancelled, "relay read was cancelled")
		}
		pollDeadline := time.Now().Add(relayIdleReadPoll)
		callerDeadline, hasCallerDeadline := ctx.Deadline()
		if hasCallerDeadline && callerDeadline.Before(pollDeadline) {
			pollDeadline = callerDeadline
		}
		_ = stream.SetReadDeadline(pollDeadline)
		stop := cancelRelayIO(ctx, func() { _ = stream.SetReadDeadline(time.Now()) })
		defer stop()
		data := make([]byte, relayChunkBytes)
		n, err := stream.Read(data)
		if err != nil && errors.Is(err, os.ErrDeadlineExceeded) && n == 0 && ctx.Err() == nil &&
			(!hasCallerDeadline || time.Now().Before(callerDeadline)) {
			if err := validate(); err != nil {
				return nil, err
			}
			return message.MarshalPayload(RelayChunk{})
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, domain.Fail(domain.Unavailable, "authorized relay read ended")
		}
		if err := validate(); err != nil {
			return nil, err
		}
		return message.MarshalPayload(RelayChunk{Data: data[:n], EOF: errors.Is(err, io.EOF)})
	case "relay.write":
		var input RelayChunk
		if err := message.UnmarshalPayload(request.Payload, &input); err != nil {
			return nil, err
		}
		if len(input.Data) > relayChunkBytes || input.EOF {
			return nil, domain.Fail(domain.Invalid, "relay write exceeds its chunk contract")
		}
		stream.writeMu.Lock()
		defer stream.writeMu.Unlock()
		if ctx.Err() != nil {
			return nil, domain.Fail(domain.Cancelled, "relay write was cancelled")
		}
		if deadline, ok := ctx.Deadline(); ok {
			_ = stream.SetWriteDeadline(deadline)
		} else {
			_ = stream.SetWriteDeadline(time.Time{})
		}
		stop := cancelRelayIO(ctx, func() { _ = stream.SetWriteDeadline(time.Now()) })
		defer stop()
		n, err := stream.Write(input.Data)
		if err != nil {
			return nil, domain.Fail(domain.Unavailable, "authorized relay write ended")
		}
		return message.MarshalPayload(RelayWritten{Written: n})
	default:
		return nil, domain.Fail(domain.Denied, "unknown relay message")
	}
}

func (p *relayPeer) open(ctx context.Context, ticket string, stream *relayStream, dial func() (net.Conn, error)) ([]byte, error) {
	limit, count := 4, 0
	if stream.kind == sharingRelay {
		limit = 32
	}
	p.mu.Lock()
	for _, current := range p.streams {
		if current.kind == stream.kind {
			count++
		}
	}
	for _, kind := range p.openings {
		if kind == stream.kind {
			count++
		}
	}
	_, opening := p.openings[ticket]
	if count >= limit || p.streams[ticket] != nil || opening {
		p.mu.Unlock()
		return nil, domain.Fail(domain.Conflict, "relay admission is occupied or at its connection bound")
	}
	p.openings[ticket] = stream.kind
	p.mu.Unlock()
	conn, err := dial()
	p.mu.Lock()
	delete(p.openings, ticket)
	if err == nil && ctx.Err() == nil && p.ctx.Err() == nil {
		stream.Conn = conn
		p.streams[ticket] = stream
	} else if conn != nil {
		_ = conn.Close()
	}
	p.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil || p.ctx.Err() != nil {
		return nil, domain.Fail(domain.Cancelled, "relay admission was cancelled")
	}
	return message.MarshalPayload(ticket)
}

func cancelRelayIO(ctx context.Context, cancel func()) func() {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		cancel()
		close(done)
	})
	return func() {
		if !stop() {
			<-done
		}
	}
}

type messageRelay struct {
	client        *Client
	prefix        string
	ctx           context.Context
	cancel        context.CancelFunc
	ticket        string
	mu            sync.RWMutex
	readMu        sync.Mutex
	writeMu       sync.Mutex
	pending       []byte
	readResult    chan relayReadResult
	eof           bool
	readDeadline  time.Time
	writeDeadline time.Time
	readIO        *relayIO
	writeIO       *relayIO
	once          sync.Once
	closeErr      error
}

type relayReadResult struct {
	chunk RelayChunk
	err   error
}

type relayIO struct {
	cancel   context.CancelCauseFunc
	timer    *time.Timer
	deadline time.Time
	finished bool
}

func DialMessageRelay(ctx context.Context, client *Client, sessionID, side string) (net.Conn, error) {
	if side != "requester" && side != "target" {
		return nil, domain.Fail(domain.Invalid, "relay side is invalid")
	}
	ticket := domain.NewID("relay")
	return dialMessageRelay(ctx, client, "relay.open", ticket, RelayOpen{SessionID: sessionID, Side: side, Ticket: ticket})
}

func dialMessageRelay(ctx context.Context, client *Client, operation, ticket string, input any) (net.Conn, error) {
	ctx, cancel := context.WithCancel(ctx)
	prefix := strings.TrimSuffix(operation, ".open")
	data, err := message.MarshalPayload(input)
	if err == nil {
		data, err = client.Message(ctx, message.Request{Operation: operation, Payload: data})
	}
	if err == nil {
		var acknowledged string
		if err = message.UnmarshalPayload(data, &acknowledged); err == nil && acknowledged != ticket {
			err = domain.Fail(domain.Denied, "relay admission acknowledged a different connection ticket")
		}
	}
	if err != nil {
		cancel()
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		_, closeErr := client.Message(cleanup, message.Request{Operation: prefix + ".close", Target: ticket})
		stop()
		err = errors.Join(err, closeErr)
		return nil, err
	}
	return &messageRelay{client: client, prefix: prefix, ctx: ctx, cancel: cancel, ticket: ticket}, nil
}

func (c *messageRelay) startReadLocked() {
	if c.readResult != nil {
		return
	}
	result := make(chan relayReadResult, 1)
	c.readResult = result
	// A local read deadline must not discard bytes consumed by an in-flight
	// remote read. Keep its one bounded result for the next caller.
	go func() {
		data, err := c.client.Message(c.ctx, message.Request{Operation: c.prefix + ".read", Target: c.ticket})
		var chunk RelayChunk
		if err == nil {
			err = message.UnmarshalPayload(data, &chunk)
		}
		result <- relayReadResult{chunk: chunk, err: err}
	}()
}

func (c *messageRelay) Read(output []byte) (int, error) {
	if len(output) == 0 {
		return 0, nil
	}
	c.readMu.Lock()
	defer c.readMu.Unlock()
	if len(c.pending) > 0 {
		n := copy(output, c.pending)
		c.pending = c.pending[n:]
		return n, nil
	}
	if c.eof {
		return 0, io.EOF
	}
	ctx, finish := c.beginIO(true)
	defer finish()
	for {
		if ctx.Err() != nil {
			if errors.Is(context.Cause(ctx), os.ErrDeadlineExceeded) {
				return 0, os.ErrDeadlineExceeded
			}
			return 0, ctx.Err()
		}
		c.startReadLocked()
		var received relayReadResult
		select {
		case received = <-c.readResult:
			c.readResult = nil
		case <-ctx.Done():
			if errors.Is(context.Cause(ctx), os.ErrDeadlineExceeded) {
				return 0, os.ErrDeadlineExceeded
			}
			return 0, ctx.Err()
		}
		if received.err != nil {
			return 0, received.err
		}
		chunk := received.chunk
		if len(chunk.Data) > relayChunkBytes {
			return 0, domain.Fail(domain.Unavailable, "relay returned an oversized chunk")
		}
		if len(chunk.Data) == 0 && !chunk.EOF {
			continue
		}
		c.eof = chunk.EOF
		n := copy(output, chunk.Data)
		c.pending = chunk.Data[n:]
		if c.prefix == "relay" && !c.eof && len(chunk.Data) >= relayPrefetchThreshold && c.ctx.Err() == nil {
			c.startReadLocked()
		}
		if n == 0 && c.eof {
			return 0, io.EOF
		}
		return n, nil
	}
}

func (c *messageRelay) Write(input []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	ctx, finish := c.beginIO(false)
	defer finish()
	written := 0
	for len(input) > 0 {
		chunk := input[:min(len(input), relayChunkBytes)]
		data, err := message.MarshalPayload(RelayChunk{Data: chunk})
		if err != nil {
			return written, err
		}
		data, err = c.client.Message(ctx, message.Request{Operation: c.prefix + ".write", Target: c.ticket, Payload: data})
		if err != nil {
			closeErr := c.Close()
			if errors.Is(context.Cause(ctx), os.ErrDeadlineExceeded) {
				return written, errors.Join(os.ErrDeadlineExceeded, closeErr)
			}
			return written, errors.Join(err, closeErr)
		}
		var result RelayWritten
		if err := message.UnmarshalPayload(data, &result); err != nil {
			return written, err
		}
		if result.Written < 1 || result.Written > len(chunk) {
			return written, domain.Fail(domain.Unavailable, "relay returned an invalid write receipt")
		}
		written += result.Written
		input = input[result.Written:]
	}
	return written, nil
}

func (c *messageRelay) beginIO(read bool) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(c.ctx)
	operation := &relayIO{cancel: cancel}
	c.mu.Lock()
	if read {
		c.readIO = operation
		c.setDeadline(operation, c.readDeadline)
	} else {
		c.writeIO = operation
		c.setDeadline(operation, c.writeDeadline)
	}
	c.mu.Unlock()
	return ctx, func() {
		c.mu.Lock()
		operation.finished = true
		if operation.timer != nil {
			operation.timer.Stop()
		}
		if read && c.readIO == operation {
			c.readIO = nil
		} else if !read && c.writeIO == operation {
			c.writeIO = nil
		}
		c.mu.Unlock()
		cancel(nil)
	}
}

func (c *messageRelay) setDeadline(operation *relayIO, deadline time.Time) {
	if operation == nil {
		return
	}
	operation.deadline = deadline
	if operation.timer != nil {
		operation.timer.Stop()
		operation.timer = nil
	}
	if deadline.IsZero() {
		return
	}
	operation.timer = time.AfterFunc(max(time.Until(deadline), 0), func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if !operation.finished && !operation.deadline.IsZero() && !operation.deadline.After(time.Now()) {
			operation.cancel(os.ErrDeadlineExceeded)
		}
	})
}

func (c *messageRelay) Close() error {
	c.once.Do(func() {
		c.cancel()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), time.Second)
		_, c.closeErr = c.client.Message(ctx, message.Request{Operation: c.prefix + ".close", Target: c.ticket})
		cancel()
	})
	return c.closeErr
}

type relayAddress string

func (a relayAddress) Network() string { return "ssh-message" }
func (a relayAddress) String() string  { return string(a) }
func (c *messageRelay) LocalAddr() net.Addr {
	return relayAddress("local")
}
func (c *messageRelay) RemoteAddr() net.Addr {
	return relayAddress("foundation")
}
func (c *messageRelay) SetDeadline(deadline time.Time) error {
	c.mu.Lock()
	c.readDeadline, c.writeDeadline = deadline, deadline
	c.setDeadline(c.readIO, deadline)
	c.setDeadline(c.writeIO, deadline)
	c.mu.Unlock()
	return nil
}
func (c *messageRelay) SetReadDeadline(deadline time.Time) error {
	c.mu.Lock()
	c.readDeadline = deadline
	c.setDeadline(c.readIO, deadline)
	c.mu.Unlock()
	return nil
}
func (c *messageRelay) SetWriteDeadline(deadline time.Time) error {
	c.mu.Lock()
	c.writeDeadline = deadline
	c.setDeadline(c.writeIO, deadline)
	c.mu.Unlock()
	return nil
}
