package provider

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
)

func TestSupportReplyIsScopedAndSurvivesJSONReplay(t *testing.T) {
	request := domain.SupportRequest{Capability: "Certified scale", Outcome: "Measure mass", AcceptanceCriteria: "Include units and uncertainty"}
	valid := Reply{Outcome: "support", SupportRequest: &request, Summary: "Sample prepared and sealed", Evidence: []string{"Batch A ready"}}
	raw, err := json.Marshal(valid)
	if err != nil {
		t.Fatal(err)
	}
	var restored Reply
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	inv := Invocation{Coding: true, AllowSupport: true, Prompt: "\nFDN_CONTEXT_JSON\n{\"phase\":\"execution\"}"}
	if err := inv.validateReply(&restored); err != nil || restored.SupportRequest == nil || *restored.SupportRequest != request {
		t.Fatal("support reply", err)
	}
	inv.AllowSupport = false
	if err := inv.validateReply(&restored); err == nil {
		t.Fatal("unscoped support admitted")
	}
	for _, mutate := range []func(*Reply){
		func(r *Reply) { r.Outcome = "completed" },
		func(r *Reply) { r.SupportRequest = nil },
		func(r *Reply) { r.SupportRequest = &domain.SupportRequest{} },
		func(r *Reply) {
			r.SupportRequest = &domain.SupportRequest{Capability: strings.Repeat("a", 129), Outcome: "x", AcceptanceCriteria: "y"}
		},
		func(r *Reply) { r.Preferences = &PreferenceChoice{Provider: "local", Reason: "swap"} },
		func(r *Reply) { r.SafeToRetry = true },
		func(r *Reply) { r.Questions = []Question{{Body: "Confirm first?"}} },
		func(r *Reply) { r.Action = &ConversationAction{Instructions: "Do something else"} },
	} {
		bad := valid
		mutate(&bad)
		if err := bad.Validate(); err == nil {
			t.Fatal("invalid combined support instruction accepted", bad)
		}
	}
}

func TestSupportLocalSchemaOnlyOnOwnerExecution(t *testing.T) {
	for _, tc := range []struct {
		phase                               string
		coding, conversation, allowed, want bool
	}{
		{domain.ExecutionRun, true, false, true, true},
		{domain.ExecutionRun, true, false, false, false},
		{domain.ExecutionRun, false, false, true, false},
		{domain.ExecutionRun, true, true, true, false},
		{domain.VerificationRun, true, false, true, false},
		{"preflight", false, false, true, false},
	} {
		props := localInvocationSchema(tc.phase, tc.coding, tc.conversation, tc.allowed)["properties"].(map[string]any)
		support, ok := props["support_request"].(map[string]any)
		outcomes := props["outcome"].(map[string]any)["enum"].([]string)
		if ok != tc.want || slices.Contains(outcomes, "support") != tc.want {
			t.Fatal("support schema escaped phase", tc)
		}
		if ok && (support["additionalProperties"] != false || !slices.Equal(support["required"].([]string), []string{"capability", "outcome", "acceptance_criteria"})) {
			t.Fatal("request accepts unscoped fields", support)
		}
	}
}
