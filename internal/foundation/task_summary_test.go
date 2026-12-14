package foundation

import (
	"context"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
)

func TestTaskSummaryCountsAllLanesAndFiltersWithoutPagination(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	firstProject, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{
		Command:     op(),
		Name:        "Primary Project",
		Description: "Primary project for summary checks",
	})
	if err != nil {
		t.Fatal(err)
	}
	otherProject, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{
		Command:     op(),
		Name:        "Second Project",
		Description: "Secondary project for summary filter checks",
	})
	if err != nil {
		t.Fatal(err)
	}
	opRev := func(rev int64) domain.Command {
		return domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: rev}
	}

	makeTask := func(projectID, title string, status domain.Status, assignee string, archive bool) domain.Task {
		t.Helper()
		task, err := f.s.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
			Command:            op(),
			ProjectID:          projectID,
			Title:              title,
			Description:        "Description for " + title,
			AcceptanceCriteria: "Criteria for " + title,
			Priority:           2,
			Importance:         2,
		})
		if err != nil {
			t.Fatal(err)
		}
		if assignee != "" {
			task, err = f.s.ChangeTask(ctx, f.founder.ID, task.ID, domain.TaskChange{
				Command: opRev(task.Revision),
				Kind:    "assign",
				Reason:  "assign test worker",
				AgentID: assignee,
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		if status != domain.Draft {
			task, err = f.s.ChangeTask(ctx, f.founder.ID, task.ID, domain.TaskChange{
				Command: opRev(task.Revision),
				Kind:    "status",
				Reason:  "set test status",
				Status:  status,
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		if archive {
			task, err = f.s.ChangeTask(ctx, f.founder.ID, task.ID, domain.TaskChange{
				Command: opRev(task.Revision),
				Kind:    "archive",
				Reason:  "archive closed task",
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		return task
	}

	makeTask(firstProject.ID, "Draft task", domain.Draft, "", false)
	makeTask(firstProject.ID, "Backlog task", domain.Backlogged, f.worker.ID, false)
	makeTask(firstProject.ID, "Todo task", domain.Todo, f.worker.ID, false)
	makeTask(firstProject.ID, "Cancelled task", domain.CancelledStatus, "", false)
	makeTask(firstProject.ID, "Archived cancelled task", domain.CancelledStatus, "", true)
	makeTask(otherProject.ID, "Other project todo", domain.Todo, f.founder.ID, false)

	// One completed task awaiting verification via normal claim+report flow
	ready := f.ready(t)
	token := domain.NewToken()
	run, err := f.s.Claim(ctx, f.worker.ID, ready.ID, domain.ClaimRequest{
		Command:        opRev(ready.Revision),
		SpecGeneration: ready.SpecGeneration,
		Provider:       "codex",
		TokenHash:      domain.Hash(token),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Report(ctx, f.worker.ID, ready.ID, domain.ReportRequest{
		Command:        op(),
		RunID:          run.ID,
		Token:          token,
		SpecGeneration: ready.SpecGeneration,
		Outcome:        "completed",
		Summary:        "Completed work awaiting verification",
		Evidence:       []string{"unit checks passed"},
	}); err != nil {
		t.Fatal(err)
	}

	all, err := f.s.TaskSummary(ctx, f.founder.ID, domain.ListQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if all.Total != 6 || all.Backlog != 2 || all.Todo != 2 || all.InProgress != 0 || all.AwaitingVerification != 1 || all.Done != 0 || all.Closed != 1 {
		t.Fatalf("unexpected overall task summary: %+v", all)
	}
	if all.ByStatus[string(domain.Draft)] != 1 || all.ByStatus[string(domain.Backlogged)] != 1 || all.ByStatus[string(domain.Completed)] != 1 {
		t.Fatalf("unexpected by_status counts: %+v", all.ByStatus)
	}

	withArchived, err := f.s.TaskSummary(ctx, f.founder.ID, domain.ListQuery{IncludeArchived: true})
	if err != nil {
		t.Fatal(err)
	}
	if withArchived.Total != 7 || withArchived.Closed != 2 {
		t.Fatalf("unexpected include_archived task summary: %+v", withArchived)
	}

	byProject, err := f.s.TaskSummary(ctx, f.founder.ID, domain.ListQuery{ProjectID: otherProject.ID})
	if err != nil {
		t.Fatal(err)
	}
	if byProject.Total != 1 || byProject.Todo != 1 || byProject.ProjectID != otherProject.ID {
		t.Fatalf("unexpected project-filtered summary: %+v", byProject)
	}

	byAssignee, err := f.s.TaskSummary(ctx, f.founder.ID, domain.ListQuery{AssigneeID: f.worker.ID})
	if err != nil {
		t.Fatal(err)
	}
	if byAssignee.Total != 3 || byAssignee.Backlog != 1 || byAssignee.Todo != 1 || byAssignee.AwaitingVerification != 1 {
		t.Fatalf("unexpected assignee-filtered summary: %+v", byAssignee)
	}
}
