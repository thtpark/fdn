package provider

import (
	"testing"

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
