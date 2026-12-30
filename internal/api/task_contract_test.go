package api

import (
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
		for _, old := range []string{base, base + "." + domain.Hash("stale")} {
			if err := ValidateOrdinaryMessage(message.Request{Operation: old, Payload: []byte{0xff}}); err == nil || domain.AsFault(err).Code != domain.Denied {
				t.Fatal(old, err)
			}
		}
	}
	for _, pattern := range []string{"GET /v1/agents/{id}/model-options", "POST /v1/agents/{id}/model-options", "POST /v1/agents/{id}/preferences"} {
		name := operationName(pattern)
		base, ok := strings.CutSuffix(name, "."+message.CatalogSchemaSHA256())
		if !ok {
			t.Fatal(name)
		}
		for _, old := range []string{base, base + "." + domain.Hash("stale")} {
			if err := ValidateOrdinaryMessage(message.Request{Operation: old, Payload: []byte{0xff}}); err == nil || domain.AsFault(err).Code != domain.Denied {
				t.Fatal(old, err)
			}
		}
	}
	if operationName("GET /v1/upgrades/context") != "query.upgrades.context" || operationName("GET /v1/upgrades/rollouts/{id}") != "query.upgrades.rollouts.by_id."+message.RolloutSchemaSHA256() {
		t.Fatal("existing receiver lost upgrade access")
	}
}
