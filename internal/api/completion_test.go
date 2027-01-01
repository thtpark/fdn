package api

import (
	"context"
	"net"
	"sync/atomic"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/evolution"
	"github.com/thtpark/fdn/internal/message"
)

func TestCompletionNativeContractAndFrozenReaders(t *testing.T) {
	ctx := t.Context()
	f := newAuthenticationAPIFixture(t)
	f.server.health.close()
	client := messageFixtureClient(t, f.server, f.founder.ID)
	routes := []domain.SupportRoute{{Capability: "Independent inspection", AgentIDs: []string{f.delegate.ID}, Automatic: false}}
	req := domain.ProjectChange{Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: f.project.Revision}, Reason: "Delegate routes inspection", SupportRoutes: &routes}
	project, err := Call[domain.Project](ctx, client, "POST", Path("projects", f.project.ID, "change"), req)
	if err != nil || len(project.SupportRoutes) != 1 {
		t.Fatal(project, err)
	}
	create := domain.TaskRequest{Command: domain.Command{OperationID: domain.NewID("op")}, ProjectID: f.project.ID, Title: "Prepare final report", Description: "Collect observations", AcceptanceCriteria: "Results confirmed", CompletionMode: domain.CompletionFinishIt, Coordination: &domain.TaskCoordination{OwnerID: f.target.ID}}
	parent, err := Call[domain.Task](ctx, client, "POST", "/v1/tasks", create)
	if err != nil || parent.CompletionMode != domain.CompletionFinishIt || parent.AssigneeID != f.target.ID {
		t.Fatal(parent, err)
	}
	add := domain.TaskChange{Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: parent.Revision}, Kind: "request-support", SupportRequest: &domain.SupportRequest{Capability: "Independent inspection", Outcome: "Inspect result", AcceptanceCriteria: "Record observations"}, Reason: "Needs equipment"}
	parent, err = Call[domain.Task](ctx, client, "POST", Path("tasks", parent.ID, "change"), add)
	if err != nil || len(parent.SupportRequests) != 1 || len(parent.PendingDependencies) != 1 {
		t.Fatal(parent, err)
	}
	child, err := Call[domain.Task](ctx, client, "GET", Path("tasks", parent.PendingDependencies[0]), nil)
	if err != nil || child.SupportFor == nil || child.SupportFor.OwnerID != parent.AssigneeID {
		t.Fatal(child, err)
	}
	for _, suffix := range []string{".v1", "." + task098} {
		raw, err := client.Message(ctx, message.Request{Operation: "query.tasks.by_id" + suffix, Target: parent.ID})
		if err != nil {
			t.Fatal(suffix, err)
		}
		var projected domain.Task
		if err := versionOneLimits.UnmarshalPayload(raw, &projected); err != nil || projected.CompletionMode != "" || projected.SupportRequests != nil || len(projected.PendingDependencies) != 1 {
			t.Fatal("invalid projection", suffix, projected, err)
		}
		for _, packet := range []message.Request{
			legacyPacket(t, "command.tasks"+suffix, "", create),
			legacyPacket(t, "command.tasks.by_id.change"+suffix, parent.ID, add),
			legacyPacket(t, "command.projects.by_id.change"+suffix, project.ID, req),
		} {
			if err := ValidateOrdinaryMessage(packet); err == nil {
				t.Fatal("new input accepted on frozen operation", packet.Operation)
			}
		}
	}
	for _, packet := range []message.Request{
		legacyPacket(t, "command.tasks.by_id.claim", parent.ID, domain.ClaimRequest{CompletionMode: domain.CompletionFinishIt}),
		legacyPacket(t, "command.tasks.by_id.settle.v1", parent.ID, domain.ReportRequest{SupportRequest: add.SupportRequest}),
	} {
		if err := ValidateOrdinaryMessage(packet); err == nil {
			t.Fatal("legacy command ignored support input", packet.Operation)
		}
	}
	req.ExpectedRevision = project.Revision
	req.OperationID = domain.NewID("op")
	routes = []domain.SupportRoute{}
	project, err = Call[domain.Project](ctx, client, "POST", Path("projects", project.ID, "change"), req)
	if err != nil || len(project.SupportRoutes) != 0 {
		t.Fatal("clear lost", project, err)
	}
}

func TestCompletionLegacyDiscoveryNoWriteFallback(t *testing.T) {
	ctx := t.Context()
	var writes atomic.Int32
	client := NewMessageClient("fixture://legacy-discovery", func(context.Context) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			s, err := message.AcceptSession(ctx, b, func(_ context.Context, r message.Request) ([]byte, error) {
				switch r.Operation {
				case "query.protocol":
					if r.Query["profile"] != evolution.LegacyProfile {
						return nil, domain.Fail(domain.Invalid, "unknown profile")
					}
					m, _ := evolution.Negotiate(evolution.LegacyProfile, "0.3.100", map[string]string{"0.3.99": "0.3.100"})
					return message.MarshalPayload(m)
				case "query.tasks.v1":
					return message.MarshalPayload(domain.Page[domain.Task]{})
				default:
					writes.Add(1)
					return nil, domain.Fail(domain.Denied, "unexpected write")
				}
			})
			if err == nil {
				<-s.Done()
			}
		}()
		return a, nil
	})
	defer client.Close()
	if _, err := Call[domain.Page[domain.Task]](ctx, client, "GET", "/v1/tasks", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Call[domain.Task](ctx, client, "POST", "/v1/tasks", domain.TaskRequest{CompletionMode: domain.CompletionReviewOnly}); err == nil || domain.AsFault(err).Code != domain.Prerequisite || writes.Load() != 0 {
		t.Fatal("new request reached old server", err, writes.Load())
	}
}
