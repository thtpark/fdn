package identityservice

import (
	"context"
	"crypto/tls"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/message"
)

func TestAgentAdditionRelayPinsOwnerAcrossRenewalAndCleansUpDisconnectedProxy(t *testing.T) {
	f := newFixture(t)
	f.now = time.Now().UTC()
	f.remote.now = f.now
	f.options.RenewInterval = 30 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var clients atomic.Int64
	var connections sync.WaitGroup
	var retired sync.Map
	opened, cleaned := make(chan int64, 4), make(chan int64, 4)
	tickets := make(chan string, 4)
	f.remote.client = func(c config.Worker, _ tls.Certificate) (*api.Client, error) {
		number := clients.Add(1)
		return api.NewMessageClient(c.URL, func(context.Context) (net.Conn, error) {
			left, right := net.Pipe()
			connections.Go(func() {
				defer left.Close()
				defer retired.Store(number, true)
				var mu sync.Mutex
				ticket := ""
				session, err := message.NewSession(ctx, left, func(_ context.Context, request message.Request) ([]byte, error) {
					if request.Operation == "query.me" {
						return message.MarshalPayload(domain.Agent{ID: f.profile.Identity.AgentID, Active: true})
					}
					mu.Lock()
					defer mu.Unlock()
					if request.Operation == api.AgentAdditionRelayOperation {
						var input domain.AgentAdditionRelayOpen
						if err := message.UnmarshalPayload(request.Payload, &input); err != nil {
							return nil, err
						}
						ticket = input.Ticket
						opened <- number
						tickets <- ticket
						return message.MarshalPayload(ticket)
					}
					if ticket == "" || request.Target != ticket {
						return nil, domain.Fail(domain.Denied, "ticket belongs to another owner connection")
					}
					switch request.Operation {
					case api.AgentAdditionRelayPrefix + ".read":
						return message.MarshalPayload(domain.RelayChunk{Data: []byte("owner-bound SSH bytes"), EOF: true})
					case api.AgentAdditionRelayPrefix + ".write":
						var chunk domain.RelayChunk
						if err := message.UnmarshalPayload(request.Payload, &chunk); err != nil {
							return nil, err
						}
						return message.MarshalPayload(domain.RelayWritten{Written: len(chunk.Data)})
					case api.AgentAdditionRelayPrefix + ".close":
						cleaned <- number
						return message.MarshalPayload(true)
					default:
						return nil, domain.Fail(domain.Denied, "unexpected relay operation")
					}
				})
				if err != nil {
					return
				}
				defer session.Close()
				<-session.Done()
			})
			return right, nil
		}), nil
	}
	_, stop := startService(t, f, rootlessBoundary{})
	defer func() {
		stop()
		cancel()
		connections.Wait()
	}()
	client, err := api.NewLocalClient(config.Worker{IdentitySocket: f.config.Socket})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	stream, err := api.DialAgentAdditionRelay(ctx, client, "add_fixture", "192.0.2.10", 2222)
	if err != nil {
		t.Fatal(err)
	}
	var original int64
	select {
	case original = <-opened:
	case <-time.After(3 * time.Second):
		t.Fatal("local identity proxy did not open the native onboarding relay")
	}
	other, err := api.NewLocalClient(config.Worker{IdentitySocket: f.config.Socket})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := other.Message(ctx, message.Request{
		Operation: api.AgentAdditionRelayPrefix + ".read", Target: <-tickets,
	}); domain.AsFault(err).Code != domain.Denied {
		t.Fatal("another local peer borrowed an onboarding ticket on the shared owner transport", err)
	}
	eventually(t, "owner did not renew during the onboarding stream", func() bool { return clients.Load() > original })
	if _, closed := retired.Load(original); closed {
		t.Fatal("owner renewal closed an admitted onboarding transport")
	}
	if _, err := stream.Write([]byte("encrypted SSH")); err != nil {
		t.Fatal("renewal moved a ticket to another owner transport", err)
	}
	got := make([]byte, 64)
	if n, err := stream.Read(got); err != nil || string(got[:n]) != "owner-bound SSH bytes" {
		t.Fatal("renewal changed the pinned relay read", err)
	}
	if _, err := api.DialAgentAdditionRelay(ctx, client, "add_other", "192.0.2.11", 22); domain.AsFault(err).Code != domain.Conflict {
		t.Fatal("one raw proxy admitted multiple onboarding streams", err)
	}
	client.Close()
	select {
	case number := <-cleaned:
		if number != original {
			t.Fatal("proxy cleanup targeted the renewed transport instead of its original ticket")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("disconnecting the raw proxy leaked its remote worker connection")
	}
	eventually(t, "closed onboarding proxy retained the retired owner lease", func() bool {
		_, closed := retired.Load(original)
		return closed
	})
}

func TestSessionRelaySurvivesOwnerRenewalsIsolatesLocalPeersAndClosesOnDisconnect(t *testing.T) {
	f := newFixture(t)
	f.now = time.Now().UTC()
	f.remote.now = f.now
	f.options.RenewInterval = 30 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var clients atomic.Int64
	var connections sync.WaitGroup
	var sharedMu sync.Mutex
	sharedTickets := map[string]bool{}
	cleaned := make(chan string, 4)

	f.remote.client = func(c config.Worker, _ tls.Certificate) (*api.Client, error) {
		clients.Add(1)
		return api.NewMessageClient(c.URL, func(context.Context) (net.Conn, error) {
			left, right := net.Pipe()
			connections.Go(func() {
				defer left.Close()
				session, err := message.NewSession(ctx, left, func(_ context.Context, request message.Request) ([]byte, error) {
					if request.Operation == "query.me" {
						return message.MarshalPayload(domain.Agent{ID: f.profile.Identity.AgentID, Active: true})
					}
					sharedMu.Lock()
					defer sharedMu.Unlock()
					switch request.Operation {
					case "relay.open":
						var input domain.RelayOpen
						if err := message.UnmarshalPayload(request.Payload, &input); err != nil {
							return nil, err
						}
						sharedTickets[input.Ticket] = true
						return message.MarshalPayload(input.Ticket)
					case "relay.read":
						if !sharedTickets[request.Target] {
							return nil, domain.Fail(domain.Denied, "unknown relay ticket")
						}
						return message.MarshalPayload(domain.RelayChunk{Data: []byte("vnc-frame")})
					case "relay.write":
						if !sharedTickets[request.Target] {
							return nil, domain.Fail(domain.Denied, "unknown relay ticket")
						}
						var chunk domain.RelayChunk
						if err := message.UnmarshalPayload(request.Payload, &chunk); err != nil {
							return nil, err
						}
						return message.MarshalPayload(domain.RelayWritten{Written: len(chunk.Data)})
					case "relay.close":
						if sharedTickets[request.Target] {
							delete(sharedTickets, request.Target)
							cleaned <- request.Target
						}
						return message.MarshalPayload(true)
					default:
						return nil, domain.Fail(domain.Denied, "unexpected relay operation")
					}
				})
				if err != nil {
					return
				}
				defer session.Close()
				<-session.Done()
			})
			return right, nil
		}), nil
	}

	_, stop := startService(t, f, rootlessBoundary{})
	defer func() {
		stop()
		cancel()
		connections.Wait()
	}()

	viewer, err := api.NewLocalClient(config.Worker{IdentitySocket: f.config.Socket})
	if err != nil {
		t.Fatal(err)
	}
	defer viewer.Close()
	initialClients := clients.Load()
	stream, err := api.DialMessageRelay(ctx, viewer, "session_vnc", "requester")
	if err != nil {
		t.Fatal(err)
	}

	otherLocalPeer, err := api.NewLocalClient(config.Worker{IdentitySocket: f.config.Socket})
	if err != nil {
		t.Fatal(err)
	}
	defer otherLocalPeer.Close()
	sharedMu.Lock()
	var openedTicket string
	for ticket := range sharedTickets {
		openedTicket = ticket
	}
	sharedMu.Unlock()
	if _, err := otherLocalPeer.Message(ctx, message.Request{Operation: "relay.read", Target: openedTicket}); domain.AsFault(err).Code != domain.Denied {
		t.Fatalf("another local Unix peer borrowed an active VNC relay ticket: %v", err)
	}

	eventually(t, "owner did not rotate across multiple renewals", func() bool { return clients.Load() >= initialClients+2 })
	if _, err := stream.Write([]byte{5, 0, 0, 10, 0, 20}); err != nil {
		t.Fatalf("VNC pointer write failed after owner certificate renewal: %v", err)
	}
	buf := make([]byte, 32)
	if n, err := stream.Read(buf); err != nil || string(buf[:n]) != "vnc-frame" {
		t.Fatalf("VNC frame read failed after owner certificate renewal: %v", err)
	}

	viewer.Close()
	select {
	case ticket := <-cleaned:
		if ticket != openedTicket {
			t.Fatalf("closed unexpected ticket %q, want %q", ticket, openedTicket)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("disconnecting local viewer did not clean up its remote relay ticket")
	}
}
