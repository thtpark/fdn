package api

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/message"
)

func TestTaskPolicyOperationsFailClosedAndKeepMaintenance(t *testing.T) {
	for _, pattern := range []string{"GET /v1/ownership", "GET /v1/tasks", "GET /v1/tasks/{id}", "POST /v1/tasks", "POST /v1/tasks/{id}/change", "POST /v1/tasks/{id}/report", "GET /v1/projects", "GET /v1/projects/{id}", "POST /v1/projects", "POST /v1/projects/{id}/change", "POST /v1/project-creation-grants", "POST /v1/projects/{id}/delegates"} {
		name := operationName(pattern)
		base, ok := strings.CutSuffix(name, "."+message.TaskSchemaSHA256())
		if !ok {
			t.Fatal(name)
		}
		for _, supported := range []string{base, base + "." + taskPolicy095, name} {
			request := message.Request{Operation: supported}
			if strings.Contains(pattern, "{id}") {
				request.Target = "fixture"
			}
			if err := ValidateOrdinaryMessage(request); err != nil {
				t.Fatal(supported, err)
			}
			request.Payload = []byte{0xff}
			if err := ValidateOrdinaryMessage(request); err == nil || domain.AsFault(err).Code != domain.Invalid {
				t.Fatal(supported, err)
			}
		}
		unknown := base + "." + domain.Hash("stale")
		if err := ValidateOrdinaryMessage(message.Request{Operation: unknown, Payload: []byte{0xff}}); err == nil || domain.AsFault(err).Code != domain.Denied {
			t.Fatal(unknown, err)
		}
	}
	for _, pattern := range []string{"GET /v1/agents/{id}/model-options", "POST /v1/agents/{id}/model-options", "POST /v1/agents/{id}/preferences"} {
		name := operationName(pattern)
		base, ok := strings.CutSuffix(name, "."+message.CatalogSchemaSHA256())
		if !ok {
			t.Fatal(name)
		}
		if err := ValidateOrdinaryMessage(message.Request{Operation: base, Target: "fixture"}); err != nil {
			t.Fatal(base, err)
		}
		for _, old := range []string{base + "." + domain.Hash("stale")} {
			if err := ValidateOrdinaryMessage(message.Request{Operation: old, Payload: []byte{0xff}}); err == nil || domain.AsFault(err).Code != domain.Denied {
				t.Fatal(old, err)
			}
		}
	}
	if operationName("GET /v1/upgrades/context") != "query.upgrades.context" || operationName("GET /v1/upgrades/rollouts/{id}") != "query.upgrades.rollouts.by_id."+message.RolloutSchemaSHA256() {
		t.Fatal("existing receiver lost upgrade access")
	}
}

func TestPreCoordinationTaskContractDeniedOnSameSession(t *testing.T) {
	// The task policy shipped immediately before coordination support.
	const oldPolicy = "e6fb07433ec8d7d7e7c21916b0c99eaa77a6c7a452535563317fb36505b07459"
	ctx := t.Context()
	f := newAuthenticationAPIFixture(t)
	f.server.health.close()
	client := messageFixtureClient(t, f.server, f.delegate.ID)
	session, err := client.MessageSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, pattern := range []string{"GET /v1/tasks", "POST /v1/tasks", "POST /v1/tasks/{id}/change", "POST /v1/tasks/{id}/report"} {
		base, ok := strings.CutSuffix(operationName(pattern), "."+message.TaskSchemaSHA256())
		if !ok {
			t.Fatal("unversioned task operation", pattern)
		}
		request := message.Request{Operation: base + "." + oldPolicy, Payload: []byte{0xff}}
		if err := ValidateOrdinaryMessage(request); err == nil || domain.AsFault(err).Code != domain.Denied {
			t.Fatal("obsolete task operation reached ingress decoding", pattern, err)
		}
		if _, err := client.Message(ctx, request); err == nil || domain.AsFault(err).Code != domain.Denied {
			t.Fatal("obsolete task operation reached server decoding", pattern, err)
		}
	}
	if me, err := Call[domain.Agent](ctx, client, "GET", "/v1/me", nil); err != nil || me.ID != f.delegate.ID {
		t.Fatal("unrelated operation failed after task contract mismatch", err)
	}
	if current, err := client.MessageSession(ctx); err != nil || current != session {
		t.Fatal("task contract mismatch disconnected an existing session", err)
	}
}

func TestTaskCoordinationNativeCreateListAndClear(t *testing.T) {
	ctx := t.Context()
	f := newAuthenticationAPIFixture(t)
	f.server.health.close()
	client := messageFixtureClient(t, f.server, f.founder.ID)
	create := func(title string, policy *domain.TaskCoordination) domain.Task {
		t.Helper()
		task, err := Call[domain.Task](ctx, client, "POST", "/v1/tasks", domain.TaskRequest{
			Command:   domain.Command{OperationID: domain.NewID("op")},
			ProjectID: f.project.ID, Title: title, Description: "Fulfill the customer's order.",
			AcceptanceCriteria: "Record confirmation in the order log.", Coordination: policy,
		})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	prerequisite := create("Confirm stock", nil)
	policy := &domain.TaskCoordination{
		OwnerID: f.delegate.ID, DependsOn: []string{prerequisite.ID},
		EscalateAfterMinutes: 60, EscalateTo: f.founder.ID,
	}
	dispatch := create("Dispatch order", policy)
	if !reflect.DeepEqual(dispatch.Coordination, policy) || !slices.Equal(dispatch.PendingDependencies, policy.DependsOn) || dispatch.CoordinationSince == 0 {
		t.Fatal("create did not return the delivery policy and initial wait", dispatch)
	}
	list := func(filters string, want ...string) {
		t.Helper()
		tasks, err := Call[domain.Page[domain.Task]](ctx, client, "GET", "/v1/tasks?project="+f.project.ID+"&"+filters, nil)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, task := range tasks.Items {
			ids = append(ids, task.ID)
			if task.ID == dispatch.ID && !reflect.DeepEqual(task.Coordination, policy) {
				t.Fatal("list omitted the delivery policy", task)
			}
		}
		if !slices.Equal(ids, want) {
			t.Fatalf("filter %q returned %v, want %v", filters, ids, want)
		}
	}
	list("owner="+f.delegate.ID, dispatch.ID)
	list("depends_on="+prerequisite.ID, dispatch.ID)
	list("owner=" + f.founder.ID + "&depends_on=" + prerequisite.ID)

	// Omission must fail before a separate, explicit empty object can clear the policy.
	path := Path("tasks", dispatch.ID, "change")
	change := domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: dispatch.Revision},
		Kind:    "coordinate", Reason: "Transfer tracking to the warehouse.",
	}
	if _, err := Call[domain.Task](ctx, client, "POST", path, change); err == nil || domain.AsFault(err).Code != domain.Invalid {
		t.Fatal("omitted configuration accepted", err)
	}
	change.OperationID = domain.NewID("op")
	change.Coordination = &domain.TaskCoordination{}
	for range 2 {
		cleared, err := Call[domain.Task](ctx, client, "POST", path, change)
		if err != nil || cleared.Revision != dispatch.Revision+1 || cleared.Coordination != nil || len(cleared.PendingDependencies) != 0 || cleared.CoordinationSince != 0 {
			t.Fatal("clear or replay failed", cleared, err)
		}
	}
	list("owner=" + f.delegate.ID)
	list("depends_on=" + prerequisite.ID)
}
