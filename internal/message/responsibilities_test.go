package message

import (
	"math"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/message/payloadschema"
)

func TestResponsibilityToolsContract(t *testing.T) {
	s, err := payloadschema.ResponsibilityContract()
	if err != nil || s != responsibilityContract || domain.Hash(s) != ResponsibilitySchemaSHA256() {
		t.Fatal("stale responsibility tools extension", err)
	}
	for _, field := range []string{
		`import "internal/message/payload.proto";`,
		"List_String tools = 19;", "List_String tools = 13;",
		"repeated Tools_Go_Responsibility items = 1;", "Tools_List_Go_Responsibility items = 1;",
	} {
		if !strings.Contains(s, field) {
			t.Fatal("responsibility extension missing", field)
		}
	}
	if strings.Contains(s, "message Go_Responsibility") || strings.Contains(payloadContract, "List_String tools = ") {
		t.Fatal("tool names belong only in the versioned responsibility messages")
	}
}

func TestResponsibilityPayloadPreservesDraftPresenceAndTaskLinks(t *testing.T) {
	cmd := domain.Command{OperationID: "check.fixture", ExpectedRevision: math.MaxInt64}
	report := domain.ResponsibilityReport{
		Command: cmd, Fingerprint: strings.Repeat("a", 64), Outcome: "attention",
		Summary: "Review the change to the launch criteria.", TaskID: "task_fixture",
	}
	roundTrip(t, report)
	report.TaskID = ""
	// An omitted draft, an invalid empty proposal and a new proposal must
	// remain distinguishable to the server after protobuf decoding.
	report.Draft = &domain.ResponsibilityDraft{}
	roundTrip(t, report)
	report.Draft = &domain.ResponsibilityDraft{
		Title: "Review launch criteria", Description: "Check the amended limits.",
		AcceptanceCriteria: "Record a review of each change.",
	}
	roundTrip(t, report)

	roundTrip(t, domain.ResponsibilityRequest{
		Command: cmd, ID: "responsibility_fixture", ProjectID: "project_fixture",
		OwnerID: "agent_fixture", Trigger: "github", Repository: "example/project",
		IntervalMinutes: 30, Paused: true, Reason: "Waiting on a policy decision.",
		Title: "Oversee changes", Instructions: "Flag updates to the launch criteria.",
	})
	roundTrip(t, domain.ResponsibilityRequest{
		Command: cmd, OwnerID: "agent_fixture", ProjectID: "project_fixture",
		Trigger: "tools", Tools: []string{"inventory", "health-report"}, IntervalMinutes: 15,
		Title: "Review inventory", Instructions: "Flag unhealthy devices.",
	})
}

func TestResponsibilityPayloadBoundedListAndDetail(t *testing.T) {
	// The maximum list page must still fit the native node and byte budgets
	// when every assignment has a full history and long summaries.
	item := domain.Responsibility{
		ID: "responsibility_fixture", ProjectID: "project_fixture", OwnerID: "agent_current",
		Title: strings.Repeat("t", 160), Instructions: strings.Repeat("i", 8192),
		Trigger: "tools", IntervalMinutes: 15, Revision: math.MaxInt64,
		LastCheckedAt: 1800000000, NextCheckAt: 1800000900,
		LastOutcome: "attention", LastSummary: strings.Repeat("s", 4096),
		LastTaskID: "task_fixture", Fingerprint: strings.Repeat("f", 64),
	}
	for _, name := range []string{"a", "b", "c", "d"} {
		item.Tools = append(item.Tools, strings.Repeat(name, 64))
	}
	for i := range 8 {
		item.History = append(item.History, domain.ResponsibilityCheck{
			CheckedAt: item.LastCheckedAt - int64(i)*900, OwnerID: "agent_previous",
			Outcome: "attention", Summary: item.LastSummary, TaskID: item.LastTaskID,
		})
	}
	item.Handoff = &domain.ResponsibilityHandoff{
		FromOwnerID: "agent_previous", ProjectEpoch: 9, Revision: 7, More: true,
	}
	for range domain.MaxHandoffTasks {
		item.Handoff.Tasks = append(item.Handoff.Tasks, domain.ResponsibilityHandoffItem{
			TaskID: "task_" + strings.Repeat("a", 32), Revision: math.MaxInt64, Disposition: "execution-review",
		})
	}
	page := domain.Page[domain.Responsibility]{NextCursor: "cursor_fixture"}
	for range 100 {
		page.Items = append(page.Items, item)
	}
	roundTrip(t, page)

	item.RecentTasks = []domain.ResponsibilityTask{{
		ID: "task_fixture", Title: "Review changes", Status: "completed",
		Revision: math.MaxInt64, UpdatedAt: 1800000001,
		AssigneeID: "agent_author", Summary: "Ready for verification.",
	}}
	roundTrip(t, item)
}

func TestHandoffMessageProjection(t *testing.T) {
	v1 := FieldLimits{"Go_Responsibility": 19, "Go_ResponsibilityRequest": 13}
	req := domain.ResponsibilityRequest{
		OwnerID: "agent_next",
		Handoff: &domain.ResponsibilityHandoffRequest{
			FromOwnerID: "agent_prior", ProjectEpoch: 2,
			Tasks: []domain.ResponsibilityHandoffTask{{TaskID: "task_first", ExpectedRevision: 7, MoveAssignment: true}},
		},
	}
	roundTrip(t, req)
	data, err := MarshalPayload(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := v1.UnmarshalPayload(data, &domain.ResponsibilityRequest{}); err == nil {
		t.Fatal("an older method silently discarded a handoff request")
	}
	data, err = v1.MarshalPayload(domain.Responsibility{
		OwnerID: req.OwnerID, Handoff: &domain.ResponsibilityHandoff{FromOwnerID: "agent_prior"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var result domain.Responsibility
	if err := UnmarshalPayload(data, &result); err != nil || result.OwnerID != req.OwnerID || result.Handoff != nil {
		t.Fatal(result, err)
	}
}
