package provider

import (
	"fmt"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
)

func TestTaskDependencyChoiceOnlyAllowsBoundedStandaloneDeferral(t *testing.T) {
	props := localReplySchema("task-triage", false, false)["properties"].(map[string]any)
	triage := props["triage"].(map[string]any)["properties"].(map[string]any)
	if triage["depends_on"].(map[string]any)["maxItems"] != domain.MaxTaskDependencies ||
		localReplySchema("task-readiness", false, false)["properties"].(map[string]any)["triage"] != nil {
		t.Fatal("incorrect prerequisite schema or phase")
	}
	ids := []string{"task_first", "task_second"}
	reply := Reply{Outcome: "reviewed", Summary: "Wait for both tasks.", Triage: &TaskTriageChoice{Decision: "defer", DependsOn: ids}}
	if err := reply.Validate(); err != nil {
		t.Fatal(err)
	}
	over := make([]string, domain.MaxTaskDependencies+1)
	for i := range over {
		over[i] = fmt.Sprintf("task_%d", i)
	}
	for _, choice := range []TaskTriageChoice{
		{Decision: "accept", AssigneeID: "worker", DependsOn: ids},
		{Decision: "decline", DependsOn: ids},
		{Decision: "defer", Priority: 1, DependsOn: ids},
		{Decision: "defer", DependsOn: []string{"task_first", "task_first"}},
		{Decision: "defer", DependsOn: []string{"../"}},
		{Decision: "defer", DependsOn: over},
	} {
		bad := reply
		bad.Triage = &choice
		if bad.Validate() == nil {
			t.Fatal("accepted invalid dependency deferral", choice)
		}
	}
	reply.Questions = []Question{{Body: "Is this correct?"}}
	if reply.Validate() == nil {
		t.Fatal("mixed a direction request and a dependency change")
	}
}
