package api

import (
	"context"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/evolution"
	"github.com/thtpark/fdn/internal/foundation"
	"github.com/thtpark/fdn/internal/message"
)

func TestAlertGroupingS2V2NegotiationAndLegacyV1Projection(t *testing.T) {
	useServerArchive(t)
	f := newAuthenticationAPIFixture(t)
	f.server.health.close()
	ctx := t.Context()

	// Emit a coalesced 5-occurrence health alert for Founder from target.
	baseTS := time.Now().Unix()
	var alertMsg domain.Message
	for i := range 5 {
		var err error
		alertMsg, _, err = f.store.EmitAlert(ctx, foundation.AlertOccurrenceInput{
			SenderID:        f.target.ID,
			RecipientID:     f.founder.ID,
			AccessScope:     "founder-only",
			AffectedAgentID: f.target.ID,
			Cause:           "controller-error:unavailable",
			EpisodeKey:      "agent-health:gen:1:agent:" + f.target.ID,
			TaskOrAction:    "agent:" + f.target.ID,
			Severity:        "warning",
			ActionableState: "active",
			Kind:            "health",
			Origin:          "service",
			Urgent:          true,
			EventID:         domain.NewID("evt"),
			ObservedAt:      baseTS + int64(i),
			Summary:         "wire v2 test",
			Body:            "Wire v2 grouped alert",
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	founderClient := messageFixtureClient(t, f.server, f.founder.ID)

	// 1. Upgraded client negotiates AlertGroupingOffer (.v2) and receives full AlertGroup metadata.
	inbox, err := Call[domain.Page[domain.Message]](ctx, founderClient, "GET", "/v1/messages?limit=20", nil)
	if err != nil || len(inbox.Items) != 1 {
		t.Fatalf("GET /v1/messages failed: items=%d err=%v", len(inbox.Items), err)
	}
	if inbox.Items[0].Alert == nil || inbox.Items[0].Alert.OccurrenceCount != 5 ||
		inbox.Items[0].Alert.GroupID != alertMsg.Alert.GroupID {
		t.Fatalf("inbox .v2 lost alert metadata: %+v", inbox.Items[0].Alert)
	}

	historyPage, err := Call[domain.Page[domain.Message]](ctx, founderClient, "GET", "/v1/message-history?folder=received&state=all&limit=20", nil)
	if err != nil || len(historyPage.Items) != 1 || historyPage.Items[0].Alert == nil || historyPage.Items[0].Alert.OccurrenceCount != 5 {
		t.Fatalf("GET /v1/message-history .v2 lost alert metadata: %+v err=%v", historyPage.Items, err)
	}

	shown, err := Call[domain.Message](ctx, founderClient, "GET", "/v1/messages/"+alertMsg.ID, nil)
	if err != nil || shown.Alert == nil || shown.Alert.OccurrenceCount != 5 {
		t.Fatalf("GET /v1/messages/{id} .v2 lost alert metadata: %+v err=%v", shown.Alert, err)
	}

	readResp, err := Call[domain.Message](ctx, founderClient, "POST", "/v1/messages/"+alertMsg.ID+"/read", domain.MessageReadRequest{
		Command: domain.Command{OperationID: domain.NewID("op")},
	})
	if err != nil || readResp.Alert == nil || readResp.Alert.OccurrenceCount != 5 || readResp.ReadAt == 0 {
		t.Fatalf("POST /v1/messages/{id}/read .v2 lost alert/read state: %+v err=%v", readResp, err)
	}

	// Protected assistance help & authentication refresh also round-trip Alert metadata over .v2.
	targetClient := messageFixtureClient(t, f.server, f.target.ID)
	helpResp, err := Call[domain.AssistanceHelp](ctx, targetClient, "POST", "/v1/assistance/requests", domain.AssistanceHelpRequest{
		Command: domain.Command{OperationID: domain.NewID("op")},
		Mode:    "tmux", Purpose: "authentication", Provider: "codex", Reason: "Need login",
	})
	if err != nil || len(helpResp.Messages) == 0 || helpResp.Messages[0].Alert == nil || helpResp.Messages[0].Alert.ActionableState != "protected-handoff" {
		t.Fatalf("POST /v1/assistance/requests .v2 lost protected alert metadata: %+v err=%v", helpResp, err)
	}

	authResp, err := Call[domain.Message](ctx, founderClient, "POST", "/v1/agents/"+f.target.ID+"/authentication", domain.AuthenticationRefreshRequest{
		Command:  domain.Command{OperationID: domain.NewID("op")},
		Provider: "codex", Reason: "Refresh token",
	})
	if err != nil || authResp.Alert == nil || authResp.Alert.ActionableState != "protected-handoff" {
		t.Fatalf("POST /v1/agents/{id}/authentication .v2 lost protected alert metadata: %+v err=%v", authResp, err)
	}

	counts := f.server.MessageCounts()
	for _, op := range []string{
		"query.messages.v2",
		"query.message-history.v2",
		"query.messages.by_id.v2",
		"command.messages.by_id.read.v2",
		"command.assistance.requests.v2",
		"command.agents.by_id.authentication.v2",
	} {
		if counts[op] == 0 {
			t.Fatalf("expected upgraded client to invoke %s, counts=%v", op, counts)
		}
	}

	// 2. Direct bare v1 calls against the upgraded server strip field 26 so older v1 decoders succeed.
	a, b := net.Pipe()
	go func() {
		defer b.Close()
		_ = f.server.ServeTrustedMessages(ctx, b, f.founder.ID)
	}()
	legacySession, err := message.NewSession(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer legacySession.Close()

	rawV1Page, err := legacySession.Call(ctx, message.Request{Operation: "query.messages", Query: map[string]string{"limit": "20"}})
	if err != nil {
		t.Fatalf("legacy query.messages failed: %v", err)
	}
	var decodedV1Page domain.Page[domain.Message]
	if err := messageV1Limits.UnmarshalPayload(rawV1Page, &decodedV1Page); err != nil {
		t.Fatalf("legacy v1 decoder rejected projected query.messages payload: %v", err)
	}
	if len(decodedV1Page.Items) == 0 {
		t.Fatal("expected legacy query.messages to return messages")
	}
	for _, item := range decodedV1Page.Items {
		if item.Alert != nil {
			t.Fatalf("legacy v1 query.messages unexpectedly leaked field 26 Alert: %+v", item.Alert)
		}
	}

	rawV1Single, err := legacySession.Call(ctx, message.Request{Operation: "query.messages.by_id", Target: alertMsg.ID})
	if err != nil {
		t.Fatalf("legacy query.messages.by_id failed: %v", err)
	}
	var decodedV1Single domain.Message
	if err := messageV1Limits.UnmarshalPayload(rawV1Single, &decodedV1Single); err != nil {
		t.Fatalf("legacy v1 decoder rejected projected query.messages.by_id payload: %v", err)
	}
	if decodedV1Single.ID != alertMsg.ID || decodedV1Single.Alert != nil {
		t.Fatalf("unexpected legacy v1 single message: %+v", decodedV1Single)
	}
}

func TestAlertGroupingClientFallbackOnPreDiscoveryAndV1OnlyServer(t *testing.T) {
	t.Run("pre_discovery_server", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var gotOp atomic.Value
		client := NewMessageClient("fixture://prediscovery-alerts", func(context.Context) (net.Conn, error) {
			a, b := net.Pipe()
			go func() {
				s, err := message.AcceptSession(ctx, b, func(_ context.Context, r message.Request) ([]byte, error) {
					if r.Operation == "query.protocol" {
						return nil, domain.Fail(domain.Denied, "unknown operation")
					}
					gotOp.Store(r.Operation)
					return messageV1Limits.MarshalPayload(domain.Page[domain.Message]{
						Items: []domain.Message{{ID: "message_legacy_1", Kind: "health", Body: "Legacy alert"}},
					})
				})
				if err == nil {
					<-s.Done()
				}
			}()
			return a, nil
		})
		defer client.Close()

		page, err := Call[domain.Page[domain.Message]](ctx, client, "GET", "/v1/messages", nil)
		if err != nil || len(page.Items) != 1 || page.Items[0].ID != "message_legacy_1" {
			t.Fatalf("pre-discovery fallback failed: page=%+v err=%v", page, err)
		}
		if gotOp.Load() != "query.messages" {
			t.Fatalf("expected bare query.messages fallback, got %v", gotOp.Load())
		}
	})

	t.Run("v1_only_discovery_server", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var gotOp atomic.Value
		client := NewMessageClient("fixture://v1only-alerts", func(context.Context) (net.Conn, error) {
			a, b := net.Pipe()
			go func() {
				s, err := message.AcceptSession(ctx, b, func(_ context.Context, r message.Request) ([]byte, error) {
					if r.Operation == "query.protocol" {
						profile := r.Query["profile"]
						if profile == evolution.Profile {
							m, _ := evolution.Negotiate(evolution.Profile, "0.3.99", map[string]string{"0.3.99": ""})
							return message.MarshalPayload(m)
						}
						// Server knows discovery v1 but does NOT support AlertGroupingOffer.
						m := domain.ProtocolManifest{
							Bootstrap:   1,
							Release:     "0.3.99",
							Profile:     profile,
							Selected:    map[string]string{},
							Unsupported: strings.Split(profile, ","),
						}
						m.Digest = evolution.Digest(m)
						return message.MarshalPayload(m)
					}
					gotOp.Store(r.Operation)
					return messageV1Limits.MarshalPayload(domain.Page[domain.Message]{
						Items: []domain.Message{{ID: "message_v1_server", Kind: "health", Body: "V1 server alert"}},
					})
				})
				if err == nil {
					<-s.Done()
				}
			}()
			return a, nil
		})
		defer client.Close()

		page, err := Call[domain.Page[domain.Message]](ctx, client, "GET", "/v1/messages", nil)
		if err != nil || len(page.Items) != 1 || page.Items[0].ID != "message_v1_server" {
			t.Fatalf("v1-only discovery fallback failed: page=%+v err=%v", page, err)
		}
		if gotOp.Load() != "query.messages" {
			t.Fatalf("expected bare query.messages fallback on v1-only server, got %v", gotOp.Load())
		}
	})
}
