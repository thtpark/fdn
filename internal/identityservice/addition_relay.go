package identityservice

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/message"
)

type additionRelayProxy struct {
	service *Service
	mu      sync.Mutex
	lease   *ownerLease
	ticket  string
	closed  bool
}

func (p *additionRelayProxy) call(ctx context.Context, request message.Request) ([]byte, bool, error) {
	if !strings.HasPrefix(request.Operation, api.AgentAdditionRelayPrefix+".") {
		return nil, false, nil
	}
	p.mu.Lock()
	if request.Operation == api.AgentAdditionRelayOperation {
		if p.closed || p.lease != nil {
			p.mu.Unlock()
			return nil, true, domain.Fail(domain.Conflict, "this local connection already admitted an agent addition relay")
		}
		var input domain.AgentAdditionRelayOpen
		if err := message.UnmarshalPayload(request.Payload, &input); err != nil {
			p.mu.Unlock()
			return nil, true, err
		}
		if !domain.ValidOperation(input.Ticket) {
			p.mu.Unlock()
			return nil, true, domain.Fail(domain.Invalid, "agent addition relay ticket is invalid")
		}
		lease, err := p.service.acquireOwnerLease()
		if err != nil {
			p.mu.Unlock()
			return nil, true, err
		}
		// Keep connection-local tickets on their admitted owner transport across renewal.
		p.lease, p.ticket = lease, input.Ticket
	} else if p.closed || p.lease == nil || request.Target != p.ticket {
		p.mu.Unlock()
		return nil, true, domain.Fail(domain.Denied, "agent addition relay ticket belongs to another local connection")
	}
	lease := p.lease
	p.mu.Unlock()
	result, err, _ := callOwnerMessage(ctx, lease, request)
	return result, true, err
}

func (p *additionRelayProxy) close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	lease, ticket := p.lease, p.ticket
	p.mu.Unlock()
	if lease == nil {
		return nil
	}
	defer lease.release()
	if lease.context.Err() != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := lease.client.Message(ctx, message.Request{Operation: api.AgentAdditionRelayPrefix + ".close", Target: ticket})
	return err
}

type sessionRelayProxy struct {
	service *Service
	mu      sync.Mutex
	tickets map[string]struct{}
	opening map[string]struct{}
	closed  bool
}

func newSessionRelayProxy(service *Service) *sessionRelayProxy {
	return &sessionRelayProxy{
		service: service,
		tickets: make(map[string]struct{}),
		opening: make(map[string]struct{}),
	}
}

func (p *sessionRelayProxy) call(ctx context.Context, request message.Request) ([]byte, bool, error) {
	switch request.Operation {
	case "relay.open", "relay.read", "relay.write", "relay.close":
	default:
		return nil, false, nil
	}
	if request.Operation == "relay.open" {
		if request.Target != "" {
			return nil, true, domain.Fail(domain.Invalid, "relay open does not accept a target override")
		}
		var input domain.RelayOpen
		if err := message.UnmarshalPayload(request.Payload, &input); err != nil {
			return nil, true, err
		}
		if !domain.ValidOperation(input.Ticket) {
			return nil, true, domain.Fail(domain.Invalid, "relay ticket is invalid")
		}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, true, domain.Fail(domain.Cancelled, "local relay connection is closing")
		}
		_, active := p.tickets[input.Ticket]
		_, pending := p.opening[input.Ticket]
		if active || pending {
			p.mu.Unlock()
			return nil, true, domain.Fail(domain.Conflict, "relay admission is occupied or at its connection bound")
		}
		p.opening[input.Ticket] = struct{}{}
		p.mu.Unlock()

		result, err := p.service.forwardOwnerMessage(ctx, request)
		p.mu.Lock()
		delete(p.opening, input.Ticket)
		closing := p.closed
		if err == nil && !closing {
			p.tickets[input.Ticket] = struct{}{}
		}
		p.mu.Unlock()
		if err == nil && closing {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), time.Second)
			_, _ = p.service.forwardOwnerMessage(cleanupCtx, message.Request{Operation: "relay.close", Target: input.Ticket})
			cancel()
			return nil, true, domain.Fail(domain.Cancelled, "local relay connection is closing")
		}
		return result, true, err
	}
	if !domain.ValidOperation(request.Target) {
		return nil, true, domain.Fail(domain.Invalid, "relay ticket is invalid")
	}
	if request.Operation == "relay.close" && len(request.Payload) != 0 {
		return nil, true, domain.Fail(domain.Invalid, "relay close does not accept a body")
	}
	p.mu.Lock()
	_, owned := p.tickets[request.Target]
	if !owned || (p.closed && request.Operation != "relay.close") {
		p.mu.Unlock()
		return nil, true, domain.Fail(domain.Denied, "relay ticket belongs to another local connection")
	}
	if request.Operation == "relay.close" {
		delete(p.tickets, request.Target)
	}
	p.mu.Unlock()
	result, err := p.service.forwardOwnerMessage(ctx, request)
	return result, true, err
}

func (p *sessionRelayProxy) close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	tickets := make([]string, 0, len(p.tickets))
	for ticket := range p.tickets {
		tickets = append(tickets, ticket)
		delete(p.tickets, ticket)
	}
	p.mu.Unlock()
	var closeErr error
	for _, ticket := range tickets {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_, err := p.service.forwardOwnerMessage(ctx, message.Request{Operation: "relay.close", Target: ticket})
		cancel()
		if err != nil && domain.AsFault(err).Code != domain.Denied && domain.AsFault(err).Code != domain.Unavailable {
			closeErr = err
		}
	}
	return closeErr
}
