package provider

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestTaskPriorityTriageSchemaAndLegacyJournal(t *testing.T) {
	props := localReplySchema("task-triage", false, false)["properties"].(map[string]any)
	triage := props["triage"].(map[string]any)["properties"].(map[string]any)
	priority := triage["priority"].(map[string]any)
	if priority["type"] != "string" || !slices.Equal(priority["enum"].([]string), []string{"P1", "P2", "P3", "P4"}) {
		t.Fatal("unexpected priority choices", priority)
	}
	// A new provider's named choice and a numeric decision retained before
	// upgrade must result in identical proposal bytes.
	const old = `{"decision":"accept","assignee_id":"agent_worker","priority":4,"importance":2}`
	const named = `{"decision":"accept","assignee_id":"agent_worker","priority":"P1","importance":2}`
	for _, data := range []string{old, named} {
		var choice TaskTriageChoice
		if err := json.Unmarshal([]byte(data), &choice); err != nil {
			t.Fatal(err)
		}
		reply := Reply{Outcome: "reviewed", Summary: "Handle first", Triage: &choice}
		if err := reply.Validate(); err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(choice)
		if err != nil || string(got) != old {
			t.Fatal("journal rank changed", string(got), err)
		}
	}
}
