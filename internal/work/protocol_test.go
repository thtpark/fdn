package work

import (
	"context"
	"encoding/json"
	"net"
	"sync/atomic"
	"testing"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/evolution"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/message"
)

func TestProtocolAcknowledgementAndOutboxSafety(t *testing.T) {
	f := newPushFixture(t)
	ctx := t.Context()
	manifest, _ := evolution.Negotiate(evolution.Profile, "0.3.99", map[string]string{"0.3.99": ""})
	var acks, reports atomic.Int32
	original := domain.ReportRequest{Command: domain.Command{OperationID: "op_result"}, RunID: "run_1", Token: domain.NewToken(), SpecGeneration: 3, Outcome: "completed", Summary: "saved result"}
	e := f.engine
	e.Client = api.NewMessageClient("fixture://recovery", func(context.Context) (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			s, err := message.AcceptSession(ctx, server, func(_ context.Context, r message.Request) ([]byte, error) {
				switch r.Operation {
				case "query.protocol":
					return message.MarshalPayload(manifest)
				case "command.protocol.ack":
					var req domain.ProtocolAck
					if err := message.UnmarshalPayload(r.Payload, &req); err != nil || req.Digest != manifest.Digest {
						t.Error("invalid acknowledgement", err)
					}
					if acks.Add(1) == 1 {
						return nil, domain.Fail(domain.Unavailable, "lost acknowledgement")
					}
					return message.MarshalPayload(req.Digest)
				case "command.tasks.by_id.settle.v2":
					var req domain.ReportRequest
					if err := message.UnmarshalPayload(r.Payload, &req); err != nil || req.OperationID != original.OperationID || req.Token != original.Token || req.RunID != original.RunID || req.Summary != original.Summary {
						t.Error("altered report", err)
					}
					receipt := domain.Settlement{OperationID: req.OperationID, RunID: req.RunID, TaskID: r.Target, State: "completed", Accepted: true}
					switch reports.Add(1) {
					case 1:
						return nil, domain.Fail(domain.Unavailable, "lost reply")
					case 2:
						receipt.RunID = "run_unrelated"
					}
					return message.MarshalPayload(receipt)
				default:
					t.Errorf("unexpected operation %s", r.Operation)
					return nil, domain.Fail(domain.Denied, "unexpected")
				}
			})
			if err == nil {
				<-s.Done()
			}
		}()
		return client, nil
	})
	defer e.Client.Close()
	e.Client.Credential.AgentID = f.me.ID
	for range 3 {
		if notices := e.observeProtocol(ctx); len(notices) != 1 || notices[0].RemovedIn != "next" {
			t.Fatal(notices)
		}
	}
	var digest string
	if _, err := e.State.Get(ctx, "protocol-receipt", &digest); err != nil || digest != manifest.Digest || acks.Load() != 2 {
		t.Fatal("receipt not durable", err, digest, acks.Load())
	}
	data, _ := json.Marshal(original)
	item := local.Outbox{Method: "POST", Path: "/v1/tasks/task_1/report", OperationID: original.OperationID, Body: data}
	if err := e.State.Enqueue(ctx, item); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := e.flushReports(ctx); err == nil {
			t.Fatal("lost or unrelated receipt acknowledged")
		}
		items, err := e.State.Outbox(ctx)
		if err != nil || len(items) != 1 || string(items[0].Body) != string(data) {
			t.Fatal("pending report changed", err)
		}
	}
	if err := e.flushReports(ctx); err != nil {
		t.Fatal(err)
	}
	if items, err := e.State.Outbox(ctx); err != nil || len(items) != 0 || reports.Load() != 3 || f.executor.invocations.Load() != 0 {
		t.Fatal("did not settle exactly once", err)
	}
}
