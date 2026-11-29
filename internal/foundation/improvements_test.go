package foundation

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func TestFoundationProjectTaskFirstIntakeApprovalAndPriority(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	ordinary, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{Command: op(), Name: "Foundation", Description: "An existing ordinary project"})
	if err != nil {
		t.Fatal(err)
	}
	project, err := f.s.Project(ctx, f.worker.ID, domain.FoundationProjectID)
	if err != nil || project.ID == ordinary.ID || project.OwnerID != f.founder.ID || len(project.Delegates) != 0 {
		t.Fatal("built-in Foundation project adopted an ordinary project or granted delegate authority", project, err)
	}
	projects, err := f.s.Projects(ctx, f.worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundFoundation := false
	for _, item := range projects {
		if item.ID == domain.FoundationProjectID {
			foundFoundation = true
		}
	}
	if !foundFoundation {
		t.Fatal("project list omitted built-in Foundation project", projects)
	}

	// Internal tool project follows the exact same task-first mechanism as project_foundation.
	toolProject, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{Command: op(), Name: "Internal Deploy Tool"})
	if err != nil {
		t.Fatal(err)
	}
	_, _, bundleData := deliverySource(t)
	bundleFile := readyFile(t, f, f.founder.ID, bundleData, "", false)
	toolRepo, err := f.s.CreateRepository(ctx, f.founder.ID, domain.RepositoryRequest{Command: op(), ProjectID: toolProject.ID, Name: "deploy-tool", BundleFileID: bundleFile.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.CreateSoftwareProduct(ctx, f.founder.ID, domain.SoftwareProductRequest{
		Command: op(), ProjectID: toolProject.ID, RepositoryID: toolRepo.ID, Name: "deploy-cli",
		Kind: "cli", Provenance: "internal", RecipePath: "build.json", License: "Internal fixture", Reason: "Register internal tool",
	}); err != nil {
		t.Fatal(err)
	}

	primary := f.ready(t)
	for _, targetProjectID := range []string{domain.FoundationProjectID, toolProject.ID} {
		// Missing description (what will be done and why) or acceptance_criteria is rejected.
		_, err = f.s.CreateTask(ctx, f.worker.ID, domain.TaskRequest{
			Command: op(), ProjectID: targetProjectID, Title: "Missing why and what", AcceptanceCriteria: "Checks pass",
		})
		assertCode(t, err, domain.Invalid)
		_, err = f.s.CreateTask(ctx, f.worker.ID, domain.TaskRequest{
			Command: op(), ProjectID: targetProjectID, Title: "Missing criteria", Description: "Explain what will be done and why",
		})
		assertCode(t, err, domain.Invalid)
		req := domain.TaskRequest{
			Command:            op(),
			ProjectID:          targetProjectID,
			Title:              "Improve reliability in " + targetProjectID,
			Description:        "Refactor validation and error reporting so unattended runs surface exact causes.",
			AcceptanceCriteria: "Unit tests and independent verification confirm exact error codes.",
			RelatedTaskID:      primary.ID,
			Priority:           3,
		}
		task, err := f.s.CreateTask(ctx, f.worker.ID, req)
		if err != nil || task.Status != domain.Draft || task.Readiness != nil || task.RelatedTaskID != primary.ID ||
			!task.Policy.IndependentReadiness || !task.Policy.IndependentVerification || task.ParentID != "" {
			t.Fatal("task-first intake did not enforce draft state, related linkage or independent review", task, err)
		}
		replayed, err := f.s.CreateTask(ctx, f.worker.ID, req)
		if err != nil || replayed.ID != task.ID {
			t.Fatal("task creation replay duplicated intake", err)
		}

		// Original task in another project is untouched.
		currentPrimary, err := f.s.Task(ctx, f.worker.ID, primary.ID)
		if err != nil || currentPrimary.ProjectID != primary.ProjectID || currentPrimary.Status != primary.Status || currentPrimary.SpecGeneration != primary.SpecGeneration {
			t.Fatal("related task creation mutated original task", currentPrimary, err)
		}

		// Appointed delegate approves and prioritizes.
		currentProj, err := f.s.Project(ctx, f.founder.ID, targetProjectID)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(currentProj.Delegates, ","), f.other.ID) {
			grant := domain.GrantRequest{Command: op(), AgentID: f.other.ID}
			grant.ExpectedRevision = currentProj.Revision
			if _, err := f.s.Delegate(ctx, f.founder.ID, targetProjectID, grant); err != nil {
				t.Fatal(err)
			}
		}

		// Worker cannot assign, adjust priority, self-approve, or claim before Founder/delegate approval.
		assignWorker := domain.TaskChange{Command: op(), Kind: "assign", AgentID: f.worker.ID, Reason: "Self-assign"}
		assignWorker.ExpectedRevision = task.Revision
		_, err = f.s.ChangeTask(ctx, f.worker.ID, task.ID, assignWorker)
		assertCode(t, err, domain.Denied)

		task = f.change(t, f.other.ID, task.ID, "assign", func(q *domain.TaskChange) { q.AgentID = f.worker.ID; q.Provider = "codex" })
		task = f.change(t, f.worker.ID, task.ID, "workspace", func(q *domain.TaskChange) { q.WorkspaceRef = "workspace_" + targetProjectID })
		task = f.change(t, f.worker.ID, task.ID, "status", func(q *domain.TaskChange) { q.Status = domain.Todo })
		task = f.change(t, f.worker.ID, task.ID, "clarity", func(q *domain.TaskChange) { q.SpecGeneration = task.SpecGeneration })

		highPrio := 4
		prioByWorker := domain.TaskChange{Command: op(), Kind: "edit", Priority: &highPrio, Reason: "Worker cannot reprioritize"}
		prioByWorker.ExpectedRevision = task.Revision
		_, err = f.s.ChangeTask(ctx, f.worker.ID, task.ID, prioByWorker)
		assertCode(t, err, domain.Denied)

		selfApprove := domain.TaskChange{Command: op(), Kind: "approve", SpecGeneration: task.SpecGeneration, Reason: "Self cannot approve"}
		selfApprove.ExpectedRevision = task.Revision
		_, err = f.s.ChangeTask(ctx, f.worker.ID, task.ID, selfApprove)
		assertCode(t, err, domain.Denied)

		weaken := domain.TaskChange{Command: op(), Kind: "policy", Policy: &domain.ApprovalPolicy{}, Reason: "Remove independent checks"}
		weaken.ExpectedRevision = task.Revision
		_, err = f.s.ChangeTask(ctx, f.other.ID, task.ID, weaken)
		assertCode(t, err, domain.Denied)

		unapprovedClaim := domain.ClaimRequest{Command: op(), SpecGeneration: task.SpecGeneration, TokenHash: domain.Hash(domain.NewToken()), Provider: "codex"}
		unapprovedClaim.ExpectedRevision = task.Revision
		_, err = f.s.Claim(ctx, f.worker.ID, task.ID, unapprovedClaim)
		assertCode(t, err, domain.Prerequisite)

		// Delegate approves readiness, then adjusts priority/importance without invalidating readiness!
		task = f.change(t, f.other.ID, task.ID, "approve", func(q *domain.TaskChange) { q.SpecGeneration = task.SpecGeneration })
		approvedSpec := task.SpecGeneration
		highImp := 3
		task = f.change(t, f.other.ID, task.ID, "edit", func(q *domain.TaskChange) {
			q.Priority = &highPrio
			q.Importance = &highImp
		})
		if task.Priority != 4 || task.Importance != 3 || task.SpecGeneration != approvedSpec || task.Readiness == nil || task.Clarity == nil {
			t.Fatal("delegate priority adjustment invalidated readiness or specification", task)
		}

		// Agent can immediately claim and execute multiple tasks with no maintenance-allowance limit.
		token := domain.NewToken()
		claim := domain.ClaimRequest{Command: op(), SpecGeneration: task.SpecGeneration, TokenHash: domain.Hash(token), Provider: "codex"}
		claim.ExpectedRevision = task.Revision
		run, err := f.s.Claim(ctx, f.worker.ID, task.ID, claim)
		if err != nil {
			t.Fatal("approved task failed to claim without maintenance reservation", err)
		}
		outcome, err := f.s.Report(ctx, f.worker.ID, task.ID, domain.ReportRequest{
			Command: op(), RunID: run.ID, Token: token, SpecGeneration: task.SpecGeneration,
			Outcome: "completed", Summary: "Completed approved work", Evidence: []string{"verified tests"},
		})
		if err != nil || outcome.Task.Status != domain.Completed {
			t.Fatal("execution report failed", outcome, err)
		}
		task = f.change(t, f.other.ID, task.ID, "verify", func(q *domain.TaskChange) {
			q.SpecGeneration, q.ResultGeneration, q.Decision = outcome.Task.SpecGeneration, outcome.Task.ResultGeneration, "accept"
		})
		if task.Status != domain.Done {
			t.Fatal("independent delegate verification did not complete task", task)
		}
	}
}

func TestIncidentSelfHealingCreatesDeduplicatedUnapprovedDraftTask(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	related := f.ready(t)
	h := observedHealth(f.now.Unix())
	h.Phase, h.ActionKind, h.ActionID, h.TaskID = "invoking", "task", related.ID, related.ID
	h.PhaseStartedAt, h.LastProgressAt, h.DeadlineAt = h.ObservedAt-400, h.ObservedAt-400, h.ObservedAt-35
	publishHealth(t, f.s, f.worker.ID, h)
	sweepHealth(t, f.s)

	page, err := f.s.Tasks(ctx, f.founder.ID, domain.ListQuery{ProjectID: domain.FoundationProjectID, Limit: 10})
	if err != nil || len(page.Items) != 1 {
		t.Fatal("eligible health incident did not create one draft task in project_foundation", page, err)
	}
	incidentTask := page.Items[0]
	if incidentTask.Status != domain.Draft || incidentTask.Readiness != nil || incidentTask.AssigneeID != "" ||
		incidentTask.IncidentID == "" || incidentTask.RelatedTaskID != related.ID ||
		strings.TrimSpace(incidentTask.Description) == "" || strings.TrimSpace(incidentTask.AcceptanceCriteria) == "" ||
		!incidentTask.Policy.IndependentReadiness || !incidentTask.Policy.IndependentVerification {
		t.Fatal("incident task had unexpected state, missing description/criteria or self-approval", incidentTask)
	}

	// Subsequent sweeps for the same active episode must not create duplicate tasks.
	f.now = f.now.Add(10 * time.Second)
	h.ObservedAt += 10
	publishHealth(t, f.s, f.worker.ID, h)
	sweepHealth(t, f.s)
	page, err = f.s.Tasks(ctx, f.founder.ID, domain.ListQuery{ProjectID: domain.FoundationProjectID, Limit: 10})
	if err != nil || len(page.Items) != 1 {
		t.Fatal("repeated health sweep duplicated the incident task", page, err)
	}

	// Priority edit on a failed/unsafe task must never clear UnsafeRetry or reset failure counters.
	incidentTask = f.change(t, f.founder.ID, incidentTask.ID, "assign", func(q *domain.TaskChange) { q.AgentID = f.worker.ID; q.Provider = "codex" })
	incidentTask = f.change(t, f.worker.ID, incidentTask.ID, "workspace", func(q *domain.TaskChange) { q.WorkspaceRef = "workspace_heal" })
	incidentTask = f.change(t, f.worker.ID, incidentTask.ID, "status", func(q *domain.TaskChange) { q.Status = domain.Todo })
	incidentTask = f.change(t, f.worker.ID, incidentTask.ID, "clarity", func(q *domain.TaskChange) { q.SpecGeneration = incidentTask.SpecGeneration })
	incidentTask = f.change(t, f.founder.ID, incidentTask.ID, "approve", func(q *domain.TaskChange) { q.SpecGeneration = incidentTask.SpecGeneration })
	token := domain.NewToken()
	claim := domain.ClaimRequest{Command: op(), SpecGeneration: incidentTask.SpecGeneration, TokenHash: domain.Hash(token), Provider: "codex"}
	claim.ExpectedRevision = incidentTask.Revision
	run, err := f.s.Claim(ctx, f.worker.ID, incidentTask.ID, claim)
	if err != nil {
		t.Fatal(err)
	}
	failed, err := f.s.Report(ctx, f.worker.ID, incidentTask.ID, domain.ReportRequest{
		Command: op(), RunID: run.ID, Token: token, SpecGeneration: incidentTask.SpecGeneration,
		Outcome: "failed", Summary: "Simulated failure with uncertain side effects", SafeToRetry: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	p3 := 3
	reprioritized := f.change(t, f.founder.ID, failed.Task.ID, "edit", func(q *domain.TaskChange) { q.Priority = &p3 })
	if !reprioritized.UnsafeRetry || reprioritized.Attempts != 1 || reprioritized.Failures != 1 || reprioritized.Priority != 3 {
		t.Fatal("priority adjustment reset retry/failure fences", reprioritized)
	}
}
