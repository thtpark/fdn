package api

import (
	"context"
	"encoding/json"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/evolution"
	"github.com/thtpark/fdn/internal/message"
)

func TestResponsibilityHandoffNegotiatedRoundTripAndLegacyProjection(t *testing.T) {
	f := newAuthenticationAPIFixture(t)
	f.server.health.close()
	ctx := t.Context()
	founder := messageFixtureClient(t, f.server, f.founder.ID)
	task, err := f.store.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
		Command: domain.Command{OperationID: domain.NewID("op")}, ProjectID: f.project.ID, Title: "Investigate mismatch",
		Coordination: &domain.TaskCoordination{OwnerID: f.delegate.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	const path = "/v1/responsibilities"
	req := domain.ResponsibilityRequest{
		Command: domain.Command{OperationID: domain.NewID("op")}, ProjectID: f.project.ID,
		OwnerID: f.delegate.ID, Title: "Check inventory", Instructions: "Flag discrepancies.",
		Trigger: "schedule", IntervalMinutes: 15,
	}
	created, err := Call[domain.Responsibility](ctx, founder, "POST", path, req)
	if err != nil {
		t.Fatal(err)
	}
	req.ID, req.OperationID, req.ExpectedRevision, req.OwnerID = created.ID, domain.NewID("op"), created.Revision, f.target.ID
	req.Handoff = &domain.ResponsibilityHandoffRequest{
		FromOwnerID: f.delegate.ID, ProjectEpoch: f.project.Epoch,
		Tasks: []domain.ResponsibilityHandoffTask{{TaskID: task.ID, ExpectedRevision: task.Revision}},
	}
	payload, err := message.MarshalPayload(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"v1", responsibility098} {
		legacy := message.Request{Operation: "command.responsibilities." + suffix, Payload: payload}
		if _, err := founder.Message(ctx, legacy); err == nil || domain.AsFault(err).Code != domain.Invalid {
			t.Fatal("handoff reached a frozen write contract", suffix, err)
		}
	}
	moved, err := Call[domain.Responsibility](ctx, founder, "POST", path, req)
	if err != nil || moved.Handoff == nil || len(moved.Handoff.Tasks) != 1 || moved.Handoff.Tasks[0].TaskID != task.ID ||
		moved.Handoff.Tasks[0].Revision != task.Revision+1 || moved.Handoff.Tasks[0].Disposition == "" {
		t.Fatal("handoff receipt was not preserved", moved, err)
	}
	detail := Path("responsibilities", created.ID)
	shown, err := Call[domain.Responsibility](ctx, founder, "GET", detail, nil)
	if err != nil || shown.Handoff == nil || !slices.Equal(shown.Handoff.Tasks, moved.Handoff.Tasks) {
		t.Fatal("lost detail", shown, err)
	}
	page, err := Call[domain.Page[domain.Responsibility]](ctx, founder, "GET", path, nil)
	if err != nil || len(page.Items) != 1 || page.Items[0].Handoff == nil || !slices.Equal(page.Items[0].Handoff.Tasks, moved.Handoff.Tasks) {
		t.Fatal("lost list item", page, err)
	}
	owner := messageFixtureClient(t, f.server, f.target.ID)
	checked, err := Call[domain.Responsibility](ctx, owner, "POST", detail+"/report", domain.ResponsibilityReport{
		Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: moved.Revision}, Outcome: "clear", Summary: "No new issues.",
	})
	if err != nil || checked.Handoff == nil || !slices.Equal(checked.Handoff.Tasks, moved.Handoff.Tasks) {
		t.Fatal("lost report receipt", checked, err)
	}
	counts := f.server.MessageCounts()
	if counts["query.protocol"] != 4 {
		t.Fatalf("want one base and one handoff probe per client, got %d", counts["query.protocol"])
	}
	for _, name := range strings.Split(evolution.ResponsibilityOffer, ",") {
		if counts[name] == 0 {
			t.Fatal("operation bypassed its advertised capability", name)
		}
	}
	for _, suffix := range []string{"", ".v1", "." + responsibility098} {
		for _, query := range []message.Request{
			{Operation: "query.responsibilities.by_id" + suffix, Target: created.ID},
			{Operation: "query.responsibilities" + suffix},
		} {
			data, err := founder.Message(ctx, query)
			if err != nil {
				t.Fatal(err)
			}
			if query.Target != "" {
				var old domain.Responsibility
				if err := versionOneLimits.UnmarshalPayload(data, &old); err != nil || old.Handoff != nil || old.ID != created.ID {
					t.Fatal("legacy detail contains new data", query, err)
				}
			} else {
				var old domain.Page[domain.Responsibility]
				if err := versionOneLimits.UnmarshalPayload(data, &old); err != nil || len(old.Items) != 1 || old.Items[0].Handoff != nil {
					t.Fatal("legacy page contains new data", query, err)
				}
			}
		}
	}
}

func TestResponsibilityNegotiationNeverDropsHandoffOrRetriesWrites(t *testing.T) {
	for _, tc := range []struct {
		name, operation string
	}{
		{"pre-discovery", "command.responsibilities." + responsibility098},
		{"v1 only", "command.responsibilities.v1"},
		{"v2 write denied", "command.responsibilities.v2"},
		{"v2 discovery denied", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			var probes, writes atomic.Int32
			client := NewMessageClient("fixture://responsibilities", func(context.Context) (net.Conn, error) {
				a, b := net.Pipe()
				go func() {
					session, err := message.AcceptSession(ctx, b, func(_ context.Context, r message.Request) ([]byte, error) {
						if r.Operation == "query.protocol" {
							probes.Add(1)
							profile := r.Query["profile"]
							if tc.name == "pre-discovery" || tc.name == "v2 discovery denied" && profile == evolution.ResponsibilityOffer {
								return nil, domain.Fail(domain.Denied, "unavailable")
							}
							m, err := evolution.Negotiate(profile, "1.0.0", nil)
							if err != nil {
								return nil, err
							}
							if profile == evolution.ResponsibilityOffer && tc.name == "v1 only" {
								m.Selected = map[string]string{}
								m.Unsupported = strings.Split(profile, ",")
								slices.Sort(m.Unsupported)
								m.Digest = evolution.Digest(m)
							}
							return message.MarshalPayload(m)
						}
						writes.Add(1)
						if r.Operation != tc.operation {
							t.Errorf("unexpected dispatch %q", r.Operation)
						}
						return nil, domain.Fail(domain.Denied, "write rejected")
					})
					if err == nil {
						<-session.Done()
					}
				}()
				return a, nil
			})
			defer client.Close()
			req := domain.ResponsibilityRequest{Command: domain.Command{OperationID: domain.NewID("op")}, Handoff: &domain.ResponsibilityHandoffRequest{FromOwnerID: "prior"}}
			raw, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			err = client.Request(ctx, "POST", "/v1/responsibilities", json.RawMessage(raw), nil)
			if tc.name == "v2 write denied" {
				if domain.AsFault(err).Code != domain.Denied || writes.Load() != 1 {
					t.Fatal("write repeated or lost", err, writes.Load())
				}
				return
			}
			if tc.name == "v2 discovery denied" {
				if domain.AsFault(err).Code != domain.Denied || writes.Load() != 0 {
					t.Fatal("failure downgraded discovery", err, writes.Load())
				}
				return
			}
			if domain.AsFault(err).Code != domain.Prerequisite || writes.Load() != 0 {
				t.Fatal("handoff was silently dropped", err, writes.Load())
			}
			req.Handoff = nil
			err = client.Request(ctx, "POST", "/v1/responsibilities", req, nil)
			if domain.AsFault(err).Code != domain.Denied || writes.Load() != 1 {
				t.Fatal("ordinary legacy write lost or repeated", err, writes.Load())
			}
			if n := probes.Load(); tc.name == "pre-discovery" && n != 1 || tc.name == "v1 only" && n != 2 {
				t.Fatal("uncached negotiation", n)
			}
		})
	}
}
