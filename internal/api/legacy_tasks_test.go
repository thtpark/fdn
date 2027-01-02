package api

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/message"
)

// Pin the operation name used by installed 0.3.95 and 0.3.96 workers.
const worker096Suffix = ".8f003006ca9accecf61793204d486d1ef1975d2edf466458aa1ae10b6ced68f6"

func legacyPacket(t *testing.T, operation, target string, body any) message.Request {
	t.Helper()
	request := message.Request{Operation: operation, Target: target}
	if body != nil {
		data, err := message.MarshalPayload(body)
		if err != nil {
			t.Fatal(err)
		}
		request.Payload = data
	}
	return request
}

func legacyTaskCall[R any](t *testing.T, client *Client, request message.Request) R {
	t.Helper()
	if err := ValidateOrdinaryMessage(request); err != nil {
		t.Fatal(request.Operation, "identity proxy", err)
	}
	data, err := client.Message(t.Context(), request)
	if err != nil {
		t.Fatal(request.Operation, err)
	}
	// Use the receiving client's field bounds independently of registration.
	limits := message.FieldLimits{"Go_Task": 49, "Go_Project": 9}
	if strings.HasSuffix(request.Operation, worker096Suffix) {
		limits = message.FieldLimits{"Go_Task": 52, "Go_Project": 10}
	}
	var result R
	if err := limits.UnmarshalPayload(data, &result); err != nil {
		t.Fatal(request.Operation, "old client rejected response", err)
	}
	return result
}

func TestLegacyTaskReportDeliveryAndReplay(t *testing.T) {
	for version, suffix := range map[string]string{"base": "", "0.3.96": worker096Suffix} {
		t.Run(version, func(t *testing.T) {
			ctx := t.Context()
			f := newAuthenticationAPIFixture(t)
			f.server.health.close()
			founder := messageFixtureClient(t, f.server, f.founder.ID)
			worker := messageFixtureClient(t, f.server, f.target.ID)
			create := legacyPacket(t, "command.tasks"+suffix, "", domain.TaskRequest{
				Command: domain.Command{OperationID: domain.NewID("op")}, ProjectID: f.project.ID,
				Title: "Publish daily receipt", Description: "Record delivery", AcceptanceCriteria: "Receipt is saved",
			})
			task := legacyTaskCall[domain.Task](t, founder, create)
			if task.ID == "" || (task.SkipVerification != nil) != (suffix != "") {
				t.Fatal("task response did not match the worker contract", task)
			}
			if replay := legacyTaskCall[domain.Task](t, founder, create); replay.ID != task.ID || replay.Revision != task.Revision {
				t.Fatal("create replay lost idempotency")
			}
			// A current peer adds fields the worker cannot decode.
			task, err := f.store.ChangeTask(ctx, f.founder.ID, task.ID, domain.TaskChange{
				Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision},
				Kind:    "coordinate", Reason: "Assign tracking", Coordination: &domain.TaskCoordination{OwnerID: f.delegate.ID},
			})
			if err != nil || task.Coordination == nil {
				t.Fatal(task, err)
			}
			change := func(client *Client, input domain.TaskChange) {
				t.Helper()
				input.Command = domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision}
				input.Reason = "Prepare the receipt"
				task = legacyTaskCall[domain.Task](t, client, legacyPacket(t, "command.tasks.by_id.change"+suffix, task.ID, input))
			}
			change(founder, domain.TaskChange{Kind: "assign", AgentID: f.target.ID, Provider: "codex"})
			change(worker, domain.TaskChange{Kind: "workspace", WorkspaceRef: "workspace_fixture"})
			change(worker, domain.TaskChange{Kind: "status", Status: domain.Todo})
			change(worker, domain.TaskChange{Kind: "clarity", SpecGeneration: task.SpecGeneration})
			change(founder, domain.TaskChange{Kind: "approve", SpecGeneration: task.SpecGeneration})
			show := legacyTaskCall[domain.Task](t, worker, legacyPacket(t, "query.tasks.by_id"+suffix, task.ID, nil))
			list := message.Request{Operation: "query.tasks" + suffix, Query: map[string]string{"assignee": f.target.ID, "status": "todo"}}
			page := legacyTaskCall[domain.Page[domain.Task]](t, worker, list)
			if show.ID != task.ID || len(page.Items) != 1 || page.Items[0].ID != task.ID || show.Coordination != nil {
				t.Fatal("task lookup or list failed", show, page)
			}
			token := domain.NewToken()
			run, err := f.store.Claim(ctx, f.target.ID, task.ID, domain.ClaimRequest{
				Command:        domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision},
				SpecGeneration: task.SpecGeneration, TokenHash: domain.Hash(token), Provider: "codex",
			})
			if err != nil {
				t.Fatal(err)
			}
			ownership := message.Request{Operation: "query.ownership" + suffix}
			owned := legacyTaskCall[[]domain.Task](t, worker, ownership)
			if len(owned) != 1 || owned[0].ActiveRun == nil || owned[0].ActiveRun.ID != run.ID {
				t.Fatal("ownership lost active run", owned)
			}
			report := domain.ReportRequest{
				Command: domain.Command{OperationID: domain.NewID("op")}, RunID: run.ID, Token: token,
				SpecGeneration: run.SpecGeneration, Outcome: "completed", Summary: "Receipt saved", Evidence: []string{"receipt"},
			}
			packet := func(input domain.ReportRequest) message.Request {
				return legacyPacket(t, "command.tasks.by_id.report"+suffix, task.ID, input)
			}
			if _, err := founder.Message(ctx, packet(report)); err == nil || domain.AsFault(err).Code != domain.Denied {
				t.Fatal("wrong actor reported", err)
			}
			wrongToken := report
			wrongToken.Token = domain.NewToken()
			if _, err := worker.Message(ctx, packet(wrongToken)); err == nil || domain.AsFault(err).Code != domain.Denied {
				t.Fatal("invalid ownership token accepted", err)
			}
			result := legacyTaskCall[domain.ReportOutcome](t, worker, packet(report))
			if !result.Accepted || result.Stale || result.Run.ID != run.ID || result.Task.ID != task.ID ||
				result.Task.ResultGeneration != 1 || result.Task.ActiveRun != nil || result.Task.Coordination != nil {
				t.Fatal("report was not accepted or projected", result)
			}
			if replay := legacyTaskCall[domain.ReportOutcome](t, worker, packet(report)); !reflect.DeepEqual(replay, result) {
				t.Fatal("lost acknowledgement replay changed result")
			}
			receipt, err := Call[domain.Settlement](ctx, worker, "POST", Path("tasks", task.ID, "settle"), report)
			if err != nil || receipt.OperationID != report.OperationID || receipt.TaskID != task.ID || receipt.RunID != run.ID ||
				receipt.State != result.Run.State || receipt.Accepted != result.Accepted || receipt.Stale != result.Stale {
				t.Fatal("settlement did not replay the original report", receipt, err)
			}
			report.Summary = "Changed after delivery"
			if _, err := worker.Message(ctx, packet(report)); err == nil || domain.AsFault(err).Code != domain.Conflict {
				t.Fatal("changed report reused operation ID", err)
			}
			if held := legacyTaskCall[[]domain.Task](t, worker, ownership); len(held) != 0 {
				t.Fatal("ownership not released", held)
			}
			current, err := f.store.Task(ctx, f.target.ID, task.ID)
			if err != nil || current.Coordination == nil || current.Coordination.OwnerID != f.delegate.ID || current.Revision != result.Task.Revision {
				t.Fatal("legacy mutation changed coordination or committed twice", current, err)
			}
		})
	}
}

func TestLegacyProjectPolicy(t *testing.T) {
	f := newAuthenticationAPIFixture(t)
	f.server.health.close()
	founder := messageFixtureClient(t, f.server, f.founder.ID)
	worker := messageFixtureClient(t, f.server, f.target.ID)
	grant := domain.GrantRequest{
		Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: f.project.Revision},
		AgentID: f.target.ID, VerificationOnly: true,
	}
	request := legacyPacket(t, "command.projects.by_id.delegates"+worker096Suffix, f.project.ID, grant)
	if _, err := worker.Message(t.Context(), request); err == nil || domain.AsFault(err).Code != domain.Denied {
		t.Fatal("unprivileged reviewer grant accepted", err)
	}
	project := legacyTaskCall[domain.Project](t, founder, request)
	if !slices.Contains(project.Verifiers, f.target.ID) {
		t.Fatal("policy peer lost verifier grant", project)
	}
	update := legacyPacket(t, "command.projects.by_id.change", f.project.ID, domain.ProjectChange{
		Command:     domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: project.Revision},
		Description: new("Receipt tracking"), Reason: "Update project description",
	})
	changed := legacyTaskCall[domain.Project](t, founder, update)
	list := legacyTaskCall[[]domain.Project](t, founder, message.Request{Operation: "query.projects"})
	after := legacyTaskCall[domain.Project](t, founder, legacyPacket(t, "query.projects.by_id"+worker096Suffix, f.project.ID, nil))
	if len(list) == 0 || changed.Verifiers != nil || after.Description != "Receipt tracking" || !slices.Contains(after.Verifiers, f.target.ID) {
		t.Fatal("project update lost policy or exposed it to a pre-policy peer", changed, after)
	}
}

func TestLegacyTaskContractsRejectNewFieldsAndQueries(t *testing.T) {
	f := newAuthenticationAPIFixture(t)
	f.server.health.close()
	client := messageFixtureClient(t, f.server, f.founder.ID)
	reject := func(request message.Request) {
		t.Helper()
		if err := ValidateOrdinaryMessage(request); err == nil || domain.AsFault(err).Code != domain.Invalid {
			t.Fatal("identity accepted unsupported legacy payload", request.Operation, err)
		}
		if _, err := client.Message(t.Context(), request); err == nil || domain.AsFault(err).Code != domain.Invalid {
			t.Fatal("server accepted unsupported legacy payload", request.Operation, err)
		}
	}
	for _, suffix := range []string{"", worker096Suffix} {
		for _, filter := range []string{"owner", "depends_on"} {
			reject(message.Request{Operation: "query.tasks" + suffix, Query: map[string]string{filter: "unexpected"}})
		}
		reject(legacyPacket(t, "command.tasks"+suffix, "", domain.TaskRequest{Coordination: &domain.TaskCoordination{}}))
		reject(legacyPacket(t, "command.tasks.by_id.change"+suffix, "task", domain.TaskChange{Coordination: &domain.TaskCoordination{}}))
		reject(legacyPacket(t, "command.tasks.by_id.change"+suffix, "task", domain.TaskChange{
			Catalog: &domain.ProviderCatalogBinding{AllowUnverifiedCodex: true},
		}))
	}
	reject(legacyPacket(t, "command.tasks", "", domain.TaskRequest{SkipVerification: new(false)}))
	reject(legacyPacket(t, "command.tasks", "", domain.TaskRequest{ManagementEvidence: []string{}}))
	reject(legacyPacket(t, "command.tasks.by_id.change", "task", domain.TaskChange{SkipVerification: new(false)}))
	reject(legacyPacket(t, "command.projects.by_id.delegates", f.project.ID, domain.GrantRequest{VerificationOnly: true}))
}
