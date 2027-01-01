package api

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/evolution"
	"github.com/thtpark/fdn/internal/history"
	"github.com/thtpark/fdn/internal/history/archive"
	"github.com/thtpark/fdn/internal/message"
)

func useServerArchive(t *testing.T) {
	original := history.Open
	history.Open = archive.Load
	t.Cleanup(func() { history.Open = original })
}

func TestDiscoveryWireHistoryAndReceipt(t *testing.T) {
	useServerArchive(t)
	f := newAuthenticationAPIFixture(t)
	f.server.health.close()
	client := messageFixtureClient(t, f.server, f.target.ID)
	ctx := t.Context()
	manifest, err := client.Discover(ctx)
	if err != nil || manifest.Release != history.Latest() || manifest.Selected["query.tasks"] != "query.tasks.v2" || len(manifest.Notices) == 0 {
		t.Fatal("profile", manifest, err)
	}
	for _, op := range manifest.Selected {
		if f.server.operations[op] == nil || messageCatalog()[op] == nil {
			t.Fatalf("discovery advertised unknown %s", op)
		}
	}
	// Returned maps are owned by the caller, never by the cached selector.
	manifest.Selected["query.tasks"] = "command.tasks.v1"
	for range 2 {
		if _, err := Call[domain.Page[domain.Task]](ctx, client, "GET", "/v1/tasks", nil); err != nil {
			t.Fatal(err)
		}
	}
	if counts := f.server.MessageCounts(); counts["query.tasks.v2"] != 2 || counts["query.protocol"] != 1 {
		t.Fatal("wrong dispatch or discovery count", counts["query.tasks.v2"], counts["query.protocol"])
	}
	h, err := Call[domain.VersionHistory](ctx, client, "GET", "/v1/history?from=0.3.96&to=0.3.98", nil)
	if err != nil || len(h.Entries) != 2 || h.Entries[0].Status != "unpublished" {
		t.Fatal(h, err)
	}
	if _, err = Call[domain.VersionHistory](ctx, client, "GET", "/v1/history?from=0.3.98&to=0.3.95", nil); err == nil || domain.AsFault(err).Code != domain.Invalid {
		t.Fatal(err)
	}
	ack := domain.ProtocolAck{Command: domain.Command{OperationID: domain.NewID("op")}, Digest: manifest.Digest, Profile: evolution.Profile}
	for range 2 {
		if got, err := Call[string](ctx, client, "POST", "/v1/protocol/ack", ack); err != nil || got != manifest.Digest {
			t.Fatal(got, err)
		}
	}
	ack.Digest = domain.Hash("different")
	if _, err := Call[string](ctx, client, "POST", "/v1/protocol/ack", ack); err == nil || domain.AsFault(err).Code != domain.Conflict {
		t.Fatal("unrecognized manifest acknowledgement", err)
	}
	for _, bad := range []string{"/v1/protocol?profile=query.tasks.v1&profile=x", "/v1/history?start=1"} {
		if err := client.Request(ctx, "GET", bad, nil, nil); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestDiscoveryDoesNotRetryOrRedirectWrites(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var writes atomic.Int32
	client := NewMessageClient("fixture://evolution", func(context.Context) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			s, err := message.AcceptSession(ctx, b, func(_ context.Context, r message.Request) ([]byte, error) {
				if r.Operation == "query.protocol" {
					m, _ := evolution.Negotiate(evolution.Profile, "0.3.99", map[string]string{"0.3.99": ""})
					return message.MarshalPayload(m)
				}
				writes.Add(1)
				if r.Operation != "command.tasks.v2" {
					t.Errorf("unexpected fallback to %s", r.Operation)
				}
				return nil, domain.Fail(domain.Denied, "unauthorized")
			})
			if err == nil {
				<-s.Done()
			}
		}()
		return a, nil
	})
	defer client.Close()
	_, err := Call[domain.Task](ctx, client, "POST", "/v1/tasks", domain.TaskRequest{})
	if err == nil || domain.AsFault(err).Code != domain.Denied || writes.Load() != 1 {
		t.Fatal("write retry or incorrect error", writes.Load(), err)
	}
}

func TestDiscoveryRejectsSubstitutionAndBindsToSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var attempt atomic.Int32
	var operations atomic.Int32
	client := NewMessageClient("fixture://profile", func(context.Context) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			s, err := message.AcceptSession(ctx, b, func(_ context.Context, r message.Request) ([]byte, error) {
				if r.Operation != "query.protocol" {
					operations.Add(1)
					return message.MarshalPayload(domain.Page[domain.Task]{})
				}
				m, _ := evolution.Negotiate(evolution.Profile, "0.3.99", map[string]string{"0.3.99": ""})
				switch attempt.Add(1) {
				case 1:
					m.Selected["query.tasks"] = "command.tasks.v1"
					m.Digest = evolution.Digest(m)
				case 3:
					return nil, domain.Fail(domain.Denied, "discovery denied")
				}
				return message.MarshalPayload(m)
			})
			if err == nil {
				<-s.Done()
			}
		}()
		return a, nil
	})
	defer client.Close()
	readTasks := func() error { return client.Request(ctx, "GET", "/v1/tasks", nil, nil) }
	if err := readTasks(); err == nil || operations.Load() != 0 {
		t.Fatal("substitution reached dispatch")
	}
	if err := readTasks(); err != nil || operations.Load() != 1 {
		t.Fatal(err)
	}
	session, err := client.MessageSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	session.Close()
	if err := readTasks(); err == nil || domain.AsFault(err).Code != domain.Denied || operations.Load() != 1 {
		t.Fatal("downgrade after renewal", err, operations.Load())
	}
}

func TestDiscoveryForLegacyServerUsesOnlyOriginalName(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var probes, reads atomic.Int32
	client := NewMessageClient("fixture://old", func(context.Context) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			s, err := message.NewSession(ctx, b, func(_ context.Context, r message.Request) ([]byte, error) {
				if r.Operation == "query.protocol" {
					probes.Add(1)
					return nil, domain.Fail(domain.Denied, "unknown operation")
				}
				if r.Operation != "query.tasks."+task098 {
					t.Errorf("unexpected operation %q", r.Operation)
				}
				reads.Add(1)
				return message.MarshalPayload(domain.Page[domain.Task]{})
			})
			if err == nil {
				<-s.Done()
			}
		}()
		return a, nil
	})
	defer client.Close()
	for range 2 {
		if _, err := Call[domain.Page[domain.Task]](ctx, client, "GET", "/v1/tasks", nil); err != nil {
			t.Fatal(err)
		}
	}
	if probes.Load() != 1 || reads.Load() != 2 {
		t.Fatal(probes.Load(), reads.Load())
	}
}

func TestDiscoveryPagedHistory(t *testing.T) {
	useServerArchive(t)
	f := newAuthenticationAPIFixture(t)
	f.server.health.close()
	client := messageFixtureClient(t, f.server, f.target.ID)
	ctx := t.Context()
	query := func(path string) (domain.HistoryPage, error) {
		return Call[domain.HistoryPage](ctx, client, "GET", "/v1/version-history?"+path, nil)
	}
	p, err := query("from=0.3.95&to=0.3.99&limit=2")
	if err != nil || p.Partial || p.Earliest != "0.1.0" || len(p.Entries) != 2 || p.Total != 4 || p.Entries[0].Version != "0.3.99" || p.NextCursor == "" {
		t.Fatal(p, err)
	}
	next, err := query("from=0.3.95&to=0.3.99&limit=2&cursor=" + p.NextCursor)
	if err != nil || len(next.Entries) != 2 || next.Entries[0].Version != "0.3.97" || next.NextCursor != "" {
		t.Fatal(next, err)
	}
	if f.server.MessageCounts()["query.version-history.v1"] != 2 {
		t.Fatal("history page did not use negotiated operation")
	}
	for _, bad := range []string{"view=abc", "limit=101", "limit=0", "limit=-1", "search=x", "foo=bar", "view=impact&view=overview", "cursor=" + p.NextCursor} {
		if _, err = query(bad); err == nil {
			t.Error("accepted bad page", bad)
		}
	}
}
