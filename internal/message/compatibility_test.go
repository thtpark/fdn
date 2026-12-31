package message

import (
	"context"
	"encoding/hex"
	"net"
	"os"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/message/wire"
)

func TestAcceptHistoricalSession(t *testing.T) {
	for _, tc := range []struct {
		schema  string
		version uint32
		allowed bool
	}{
		{payload084, 2, true}, {payload086, 2, true}, {hex.EncodeToString(payloadHash[:]), 2, true},
		{strings.Repeat("f", 64), 2, false}, {payload084, 3, false},
	} {
		t.Run(tc.schema[:8], func(t *testing.T) {
			a, b := net.Pipe()
			defer a.Close()
			defer b.Close()
			result := make(chan error, 1)
			go func() {
				s, err := AcceptSession(t.Context(), a, func(ctx context.Context, r Request) ([]byte, error) { return nil, nil })
				if err == nil {
					defer s.Close()
				}
				result <- err
			}()
			data, _ := hex.DecodeString(tc.schema)
			hello := &wire.Envelope{Body: &wire.Envelope_Hello{Hello: &wire.Hello{Version: tc.version, PayloadSchemaSha256: data}}}
			peer, err := exchange(b, hello)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.allowed {
				if peer.GetTerminal().GetCode() != wire.Fault_DENIED {
					t.Fatalf("unknown peer accepted: %v", peer)
				}
				requireCode(t, <-result, domain.Denied)
				return
			}
			if peer.GetHello().GetVersion() != ProtocolVersion || hex.EncodeToString(peer.GetHello().GetPayloadSchemaSha256()) != tc.schema {
				t.Fatalf("wrong agreement: %v", peer)
			}
			ready, err := exchange(b, &wire.Envelope{Body: &wire.Envelope_Ready{Ready: &wire.Ready{}}})
			if err != nil || ready.GetReady() == nil {
				t.Fatal("handshake failed", err)
			}
			if err := <-result; err != nil {
				t.Fatal(err)
			}
		})
	}
}

// New revisions are added separately so saved receipts and the v1 discovery
// control plane never depend on the shape of a new business object.
func TestBootstrapSchemaStaysFrozen(t *testing.T) {
	data, err := os.ReadFile("evolution.proto")
	if err != nil {
		t.Fatal(err)
	}
	if domain.Hash(string(data)) != "71e7fbe6b81257c2d79b91429d66c30e174677face0e0943c9f70dd5b943a4d1" {
		t.Fatal("preserve evolution.proto v1 and add a versioned extension for a different shape")
	}
}

func TestHistorySchemaStaysFrozen(t *testing.T) {
	data, err := os.ReadFile("history.proto")
	if err != nil {
		t.Fatal(err)
	}
	if domain.Hash(string(data)) != "16df7da21f9c8ef114bbd1d248d9862458396b3abba18ff873aff35d8b573a33" {
		t.Fatal("preserve the paged history contract for earlier readers")
	}
}
