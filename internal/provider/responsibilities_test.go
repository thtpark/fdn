package provider

import (
	"slices"
	"testing"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
)

func TestResponsibilityProposalIsOptionalNarrowAndPhaseScoped(t *testing.T) {
	properties := func(phase string) map[string]any {
		return localReplySchema(phase, false, false)["properties"].(map[string]any)
	}
	if properties("responsibility")["follow_up"] == nil || properties("onboarding")["follow_up"] != nil {
		t.Fatal("local schema incorrectly scoped responsibility follow-ups")
	}
	draft := domain.ResponsibilityDraft{Title: "Review release", Description: "Check the latest build.", AcceptanceCriteria: "Record the independent review."}
	for _, f := range []*ResponsibilityFollowUp{nil, {TaskID: "task_release"}, {Draft: &draft}} {
		if err := (Reply{Outcome: "reviewed", Summary: "Needs review.", FollowUp: f}).Validate(); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []*ResponsibilityFollowUp{{}, {TaskID: "..//"}, {TaskID: "task_release", Draft: &draft}, {Draft: &domain.ResponsibilityDraft{Title: "Only a title"}}} {
		if err := (Reply{Outcome: "reviewed", Summary: "Needs review.", FollowUp: f}).Validate(); err == nil {
			t.Fatal("unsafe follow-up accepted", f)
		}
	}
}

func TestResponsibilityReadSelectionIsOnlyAListOfNames(t *testing.T) {
	selection := Reply{Outcome: "reviewed", Summary: "Inspect shipment delays.", ReadTools: []string{"orders", "warehouse_delays-2"}}
	if err := selection.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, names := range [][]string{{}, {"a", "b", "c", "d", "e"}, {"orders", "orders"}, {"../orders"}, {"orders --help"}} {
		bad := selection
		bad.ReadTools = names
		if err := bad.Validate(); err == nil || domain.AsFault(err).Code != domain.Provider {
			t.Fatalf("invalid selection %v returned %v", names, err)
		}
	}
	for _, extra := range []string{
		`{"outcome":"clear"}`, `{"follow_up":{"task_id":"task_one"}}`, `{"preferred_model":{"provider":"codex","reason":"switch"}}`,
		`{"decision":"accept"}`, `{"questions":[{"body":"Approve?"}]}`, `{"action":{"instructions":"Run this."}}`,
		`{"triage":{"decision":"defer"}}`, `{"checkpoint":"later"}`, `{"response_requested":false}`,
		`{"messages":["hello"]}`, `{"evidence":["done"]}`, `{"answer_ids":["answer"]}`, `{"safe_to_retry":true}`,
	} {
		bad := selection
		if err := config.Decode([]byte(extra), &bad); err != nil {
			t.Fatal(err)
		}
		if err := bad.Validate(); err == nil {
			t.Fatalf("selection accepted unrelated fields %s", extra)
		}
	}
}

func TestResponsibilityReadSelectionIsTextOnlyAndPhaseScoped(t *testing.T) {
	const raw = `{"outcome":"reviewed","summary":"Inspect orders.","read_tools":["orders","delays"],"evidence":[],"questions":[],"answer_ids":[],"safe_to_retry":false}`
	for _, tc := range []struct {
		phase                         string
		coding, conversation, allowed bool
	}{
		{"responsibility", false, false, true},
		{"responsibility", true, false, false},
		{"responsibility", false, true, false},
		{"verification", true, false, false},
		{"onboarding", false, false, false},
		{"message", false, true, false},
	} {
		props := localReplySchema(tc.phase, tc.coding, tc.conversation)["properties"].(map[string]any)
		if (props["read_tools"] != nil) != tc.allowed {
			t.Fatalf("incorrect local schema for %+v", tc)
		}
		prompt := "\nFDN_CONTEXT_JSON\n" + `{"phase":"` + tc.phase + `"`
		if tc.conversation {
			prompt += `,"conversation_id":"conversation_one"`
		}
		inv := Invocation{Prompt: prompt + "}", Coding: tc.coding}
		got, _, err := inv.decodeAntigravityReply(raw)
		if (err == nil) != tc.allowed || tc.allowed && !slices.Equal(got.ReadTools, []string{"orders", "delays"}) {
			t.Fatalf("unexpected reply for %+v: %+v, %v", tc, got, err)
		}
	}
}
