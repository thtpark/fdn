package message

import (
	"math"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
)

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
}

func TestResponsibilityPayloadBoundedListAndDetail(t *testing.T) {
	// The maximum list page must still fit the native node and byte budgets
	// when every assignment has a full history and long summaries.
	item := domain.Responsibility{
		ID: "responsibility_fixture", ProjectID: "project_fixture", OwnerID: "agent_current",
		Title: strings.Repeat("t", 160), Instructions: strings.Repeat("i", 8192),
		Trigger: "project", IntervalMinutes: 15, Revision: math.MaxInt64,
		LastCheckedAt: 1800000000, NextCheckAt: 1800000900,
		LastOutcome: "attention", LastSummary: strings.Repeat("s", 4096),
		LastTaskID: "task_fixture", Fingerprint: strings.Repeat("f", 64),
	}
	for i := range 8 {
		item.History = append(item.History, domain.ResponsibilityCheck{
			CheckedAt: item.LastCheckedAt - int64(i)*900, OwnerID: "agent_previous",
			Outcome: "attention", Summary: item.LastSummary, TaskID: item.LastTaskID,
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
