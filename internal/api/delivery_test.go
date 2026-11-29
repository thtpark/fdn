package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
)

func TestImprovementNativeAuthorityShapesAndExactReplay(t *testing.T) {
	f := newAuthenticationAPIFixture(t)
	f.server.health.close()
	ctx := context.Background()
	founder := messageFixtureClient(t, f.server, f.founder.ID)
	worker := messageFixtureClient(t, f.server, f.target.ID)
	delegate := messageFixtureClient(t, f.server, f.delegate.ID)

	// Retired improvement/maintenance allowance endpoints are unavailable.
	for _, retired := range []string{"/v1/improvement-policy", "/v1/improvements", "/v1/maintenance-usage", "/v1/maintenance-reservations"} {
		if err := founder.Request(ctx, http.MethodGet, retired, nil, nil); err == nil {
			t.Fatal("retired improvement/maintenance endpoint remained active", retired)
		}
	}

	project, err := Call[domain.Project](ctx, founder, "GET", Path("projects", domain.FoundationProjectID), nil)
	if err != nil || project.Name != "Foundation" || project.OwnerID != f.founder.ID {
		t.Fatal("built-in Foundation project was not readable", project, err)
	}
	project, err = Call[domain.Project](ctx, founder, "POST", Path("projects", domain.FoundationProjectID, "delegates"), domain.GrantRequest{
		Command: domain.Command{OperationID: "delegate-foundation", ExpectedRevision: project.Revision}, AgentID: delegate.Credential.AgentID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Self-healing and self-improvement start directly with creating a task describing what will be done and why.
	if _, err := Call[domain.Task](ctx, worker, "POST", "/v1/tasks", domain.TaskRequest{
		Command: domain.Command{OperationID: "missing-description"}, ProjectID: project.ID, Title: "Incomplete self-improvement", AcceptanceCriteria: "Checks pass",
	}); err == nil || domain.AsFault(err).Code != domain.Invalid {
		t.Fatal("Foundation task without description was accepted", err)
	}

	req := domain.TaskRequest{
		Command:            domain.Command{OperationID: "native-self-improvement-task"},
		ProjectID:          project.ID,
		Title:              "Create a new internal validation tool",
		Description:        "Implement a deterministic native validator so internal pipelines verify payloads before staging.",
		AcceptanceCriteria: "Actual consumer behavior and failure shapes are checked independently.",
	}
	task, err := Call[domain.Task](ctx, worker, "POST", "/v1/tasks", req)
	if err != nil || task.Status != domain.Draft || task.Readiness != nil || !task.Policy.IndependentReadiness || !task.Policy.IndependentVerification {
		t.Fatal("native task intake granted self-approval or skipped draft state", task, err)
	}
	replayed, err := Call[domain.Task](ctx, worker, "POST", "/v1/tasks", req)
	if err != nil || replayed.ID != task.ID {
		t.Fatal("native exact replay created duplicate task", err)
	}

	// Worker cannot assign or adjust priority; delegate can assign, prioritize, and approve.
	prio := 4
	if _, err := Call[domain.Task](ctx, worker, "POST", Path("tasks", task.ID, "change"), domain.TaskChange{
		Command: domain.Command{OperationID: "worker-prio", ExpectedRevision: task.Revision}, Kind: "edit", Priority: &prio, Reason: "Self-prioritize",
	}); err == nil || domain.AsFault(err).Code != domain.Denied {
		t.Fatal("ordinary requester adjusted task priority", err)
	}
	task, err = Call[domain.Task](ctx, delegate, "POST", Path("tasks", task.ID, "change"), domain.TaskChange{
		Command: domain.Command{OperationID: "delegate-assign", ExpectedRevision: task.Revision}, Kind: "assign", AgentID: f.target.ID, Reason: "Assign to worker",
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err = Call[domain.Task](ctx, delegate, "POST", Path("tasks", task.ID, "change"), domain.TaskChange{
		Command: domain.Command{OperationID: "delegate-todo", ExpectedRevision: task.Revision}, Kind: "status", Status: domain.Todo, Reason: "Ready for preparation",
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err = Call[domain.Task](ctx, delegate, "POST", Path("tasks", task.ID, "change"), domain.TaskChange{
		Command: domain.Command{OperationID: "delegate-approve", ExpectedRevision: task.Revision}, Kind: "approve", SpecGeneration: task.SpecGeneration, Reason: "Approved clear scope",
	})
	if err != nil || task.Readiness == nil {
		t.Fatal("appointed delegate could not approve readiness", task, err)
	}
	task, err = Call[domain.Task](ctx, founder, "POST", Path("tasks", task.ID, "change"), domain.TaskChange{
		Command: domain.Command{OperationID: "founder-priority", ExpectedRevision: task.Revision}, Kind: "edit", Priority: &prio, Reason: "Raise priority without revoking readiness",
	})
	if err != nil || task.Priority != 4 || task.Readiness == nil {
		t.Fatal("Founder priority adjustment failed or cleared readiness", task, err)
	}

	for _, field := range []string{"incident_id", "created_by", "readiness", "spec_generation", "status", "revision"} {
		input := map[string]any{"operation_id": domain.NewID("op"), "project_id": project.ID,
			"title": "Invalid protected input", "description": "No forged provenance", "acceptance_criteria": "Must reject", field: "forged"}
		envelope, status := f.request(t, f.target, http.MethodPost, "/v1/tasks", input)
		if status != http.StatusBadRequest || envelope.OK {
			t.Fatal("raw protected task input was accepted", field, status, envelope)
		}
	}
}
