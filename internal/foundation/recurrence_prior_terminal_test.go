package foundation

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func prepareRecurringParentForAssignee(t *testing.T, f *fixture, project domain.Project, assigneeID, title string, rule domain.RecurrenceRule, approverID string) domain.Task {
	t.Helper()
	ctx := context.Background()
	parent, err := f.s.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
		Command:            op(),
		ProjectID:          project.ID,
		Title:              title,
		Description:        "Run recurring simulation checks.",
		AcceptanceCriteria: "Record reproducible checks and verification evidence.",
		Repetitive:         true,
		Recurrence:         &rule,
		SkipVerification:   new(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	assign := domain.TaskChange{Command: op(), Kind: "assign", AgentID: assigneeID, Provider: "codex", Reason: "Assign recurring worker"}
	assign.ExpectedRevision = parent.Revision
	parent, err = f.s.ChangeTask(ctx, f.founder.ID, parent.ID, assign)
	if err != nil {
		t.Fatal(err)
	}
	ws := domain.TaskChange{Command: op(), Kind: "workspace", WorkspaceRef: "ws_recurring_" + assigneeID[len(assigneeID)-6:], Reason: "Bind worker workspace"}
	ws.ExpectedRevision = parent.Revision
	parent, err = f.s.ChangeTask(ctx, assigneeID, parent.ID, ws)
	if err != nil {
		t.Fatal(err)
	}
	todo := domain.TaskChange{Command: op(), Kind: "status", Status: domain.Todo, Reason: "Activate recurring template"}
	todo.ExpectedRevision = parent.Revision
	parent, err = f.s.ChangeTask(ctx, f.founder.ID, parent.ID, todo)
	if err != nil {
		t.Fatal(err)
	}
	approve := domain.TaskChange{Command: op(), Kind: "approve", SpecGeneration: parent.SpecGeneration, Reason: "Approve recurring template"}
	approve.ExpectedRevision = parent.Revision
	parent, err = f.s.ChangeTask(ctx, approverID, parent.ID, approve)
	if err != nil {
		t.Fatal(err)
	}
	clarity := domain.TaskChange{Command: op(), Kind: "clarity", SpecGeneration: parent.SpecGeneration, AnswerIDs: []string{}, Reason: "Reviewed recurring template"}
	clarity.ExpectedRevision = parent.Revision
	parent, err = f.s.ChangeTask(ctx, assigneeID, parent.ID, clarity)
	if err != nil {
		t.Fatal(err)
	}
	return parent
}

func assertTasksTableHasNoParentIDColumn(t *testing.T, f *fixture) {
	t.Helper()
	rows, err := f.s.db.QueryContext(context.Background(), "PRAGMA table_info(tasks)")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dfltValue any
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			t.Fatal(err)
		}
		columns[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if columns["parent_id"] {
		t.Fatal("test schema unexpectedly contains tasks.parent_id column")
	}
	if !columns["data"] || !columns["project_id"] || !columns["status"] || !columns["archived"] {
		t.Fatalf("unexpected tasks table columns: %+v", columns)
	}
}

type recurrenceRowCounts struct {
	totalTasks        int
	parentChildren    int
	totalOccurrences  int
	parentOccurrences int
}

func snapshotRecurrenceRowCounts(t *testing.T, f *fixture, parentID string) recurrenceRowCounts {
	t.Helper()
	ctx := context.Background()
	var c recurrenceRowCounts
	if err := f.s.db.QueryRowContext(ctx, "SELECT count(*) FROM tasks").Scan(&c.totalTasks); err != nil {
		t.Fatal(err)
	}
	if err := f.s.db.QueryRowContext(ctx, "SELECT count(*) FROM tasks WHERE json_extract(data, '$.parent_id') = ?", parentID).Scan(&c.parentChildren); err != nil {
		t.Fatal(err)
	}
	if err := f.s.db.QueryRowContext(ctx, "SELECT count(*) FROM task_occurrences").Scan(&c.totalOccurrences); err != nil {
		t.Fatal(err)
	}
	if err := f.s.db.QueryRowContext(ctx, "SELECT count(*) FROM task_occurrences WHERE parent_id = ?", parentID).Scan(&c.parentOccurrences); err != nil {
		t.Fatal(err)
	}
	return c
}

func assertBlockedRecurrenceCreatesNothing(t *testing.T, f *fixture, workerID string, parent domain.Task, projectEpoch int64, periodKey, wantCode, wantReasonContains string) {
	t.Helper()
	ctx := context.Background()
	before := snapshotRecurrenceRowCounts(t, f, parent.ID)

	status, err := f.s.RecurrenceStatus(ctx, workerID, parent.ID)
	if err != nil {
		t.Fatalf("RecurrenceStatus(%s): %v", periodKey, err)
	}
	if status.Eligible || status.BlockedCode != wantCode {
		t.Fatalf("expected blocked status %q for %s, got %+v", wantCode, periodKey, status)
	}
	if wantReasonContains != "" && !strings.Contains(status.BlockedReason, wantReasonContains) {
		t.Fatalf("expected blocked reason %q to contain %q", status.BlockedReason, wantReasonContains)
	}

	_, err = f.s.GenerateTaskOccurrence(ctx, workerID, parent.ID, domain.TaskOccurrenceRequest{
		Command:          op(),
		PeriodKey:        periodKey,
		SpecGeneration:   parent.SpecGeneration,
		ScheduleRevision: parent.Recurrence.Revision,
		ProjectEpoch:     projectEpoch,
	})
	assertCode(t, err, domain.Prerequisite)

	after := snapshotRecurrenceRowCounts(t, f, parent.ID)
	if after != before {
		t.Fatalf("blocked generation for %s mutated counts: before=%+v after=%+v", periodKey, before, after)
	}
	_, err = f.s.Task(ctx, f.founder.ID, domain.DeterministicChildTaskID(parent.ID, periodKey))
	assertCode(t, err, domain.NotFound)

	var occForPeriod int
	if err := f.s.db.QueryRowContext(ctx, "SELECT count(*) FROM task_occurrences WHERE parent_id = ? AND period_key = ?", parent.ID, periodKey).Scan(&occForPeriod); err != nil {
		t.Fatal(err)
	}
	if occForPeriod != 0 {
		t.Fatalf("blocked generation created %d occurrence rows for %s", occForPeriod, periodKey)
	}
}

func createPreparedStandaloneTask(t *testing.T, f *fixture, projectID, assigneeID, title, relatedTaskID string) domain.Task {
	t.Helper()
	ctx := context.Background()
	task, err := f.s.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
		Command:            op(),
		ProjectID:          projectID,
		Title:              title,
		Description:        "Unrelated task description.",
		AcceptanceCriteria: "Unrelated task criteria.",
		RelatedTaskID:      relatedTaskID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if assigneeID != "" {
		task = f.change(t, f.founder.ID, task.ID, "assign", func(c *domain.TaskChange) {
			c.AgentID = assigneeID
			c.Provider = "codex"
		})
		task = f.change(t, assigneeID, task.ID, "workspace", func(c *domain.TaskChange) {
			c.WorkspaceRef = "ws_unrelated_" + assigneeID[len(assigneeID)-6:]
		})
	}
	task = f.change(t, f.founder.ID, task.ID, "status", func(c *domain.TaskChange) {
		c.Status = domain.Todo
	})
	if assigneeID != "" {
		task = f.change(t, f.founder.ID, task.ID, "approve", func(c *domain.TaskChange) {
			c.SpecGeneration = task.SpecGeneration
		})
		task = f.change(t, assigneeID, task.ID, "clarity", func(c *domain.TaskChange) {
			c.SpecGeneration = task.SpecGeneration
			c.AnswerIDs = []string{}
		})
	}
	return task
}

func TestRecurrenceRequirePriorTerminalLifecycleAndIsolation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	assertTasksTableHasNoParentIDColumn(t, f)

	worker2 := f.enroll(t, "worker2")
	otherRunner := f.enroll(t, "other-runner")

	project, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{
		Command:     op(),
		Name:        "Foundation MVP",
		Description: "Recurring simulation checks",
	})
	if err != nil {
		t.Fatal(err)
	}
	otherProject, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{
		Command:     op(),
		Name:        "Separate Project",
		Description: "Unrelated project",
	})
	if err != nil {
		t.Fatal(err)
	}

	f.now = time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	rule := domain.RecurrenceRule{
		Cadence:              domain.CadenceDaily,
		Interval:             1,
		Timezone:             "UTC",
		Hour:                 9,
		Minute:               0,
		FirstEligibleAt:      f.now.Unix(),
		MissedPolicy:         domain.MissedPolicySkip,
		InheritReadiness:     true,
		RequirePriorTerminal: true,
	}
	parent := prepareRecurringParentForAssignee(t, f, project, f.worker.ID, "Webapp Simulation", rule, f.founder.ID)
	siblingParent := prepareRecurringParentForAssignee(t, f, project, worker2.ID, "Apple Simulation", rule, f.founder.ID)

	// Unrelated non-terminal tasks across statuses and projects must never block parent.
	createPreparedStandaloneTask(t, f, project.ID, "", "Unrelated todo in same project", "")
	createPreparedStandaloneTask(t, f, project.ID, "", "Related-only task referencing parent", parent.ID)
	unrelatedPaused := createPreparedStandaloneTask(t, f, project.ID, "", "Unrelated paused task", "")
	f.change(t, f.founder.ID, unrelatedPaused.ID, "status", func(c *domain.TaskChange) { c.Status = domain.Paused })
	createPreparedStandaloneTask(t, f, otherProject.ID, "", "Unrelated todo in other project", "")

	unrelatedRunning := createPreparedStandaloneTask(t, f, project.ID, otherRunner.ID, "Unrelated running task", "")
	unrelatedRunTok := domain.NewToken()
	unrelatedClaim := domain.ClaimRequest{Command: op(), SpecGeneration: unrelatedRunning.SpecGeneration, TokenHash: domain.Hash(unrelatedRunTok), Provider: "codex"}
	unrelatedClaim.ExpectedRevision = unrelatedRunning.Revision
	if _, err := f.s.Claim(ctx, otherRunner.ID, unrelatedRunning.ID, unrelatedClaim); err != nil {
		t.Fatal(err)
	}

	unrelatedCompleted := createPreparedStandaloneTask(t, f, project.ID, f.other.ID, "Unrelated completed unaccepted task", "")
	unrelatedCompTok := domain.NewToken()
	unrelatedCompClaim := domain.ClaimRequest{Command: op(), SpecGeneration: unrelatedCompleted.SpecGeneration, TokenHash: domain.Hash(unrelatedCompTok), Provider: "codex"}
	unrelatedCompClaim.ExpectedRevision = unrelatedCompleted.Revision
	unrelatedCompRun, err := f.s.Claim(ctx, f.other.ID, unrelatedCompleted.ID, unrelatedCompClaim)
	if err != nil {
		t.Fatal(err)
	}
	unrelatedCompOut, err := f.s.Report(ctx, f.other.ID, unrelatedCompleted.ID, domain.ReportRequest{
		Command: op(), RunID: unrelatedCompRun.ID, Token: unrelatedCompTok,
		SpecGeneration: unrelatedCompleted.SpecGeneration, Outcome: "completed",
		Summary: "Completed unrelated task", Evidence: []string{"checked"},
	})
	if err != nil || unrelatedCompOut.Task.Status != domain.Completed {
		t.Fatalf("expected unrelated task completed awaiting acceptance, got %+v err=%v", unrelatedCompOut, err)
	}

	// 1. First occurrence succeeds on the actual schema with require_prior_terminal=true.
	f.now = time.Date(2026, 12, 1, 9, 5, 0, 0, time.UTC)
	status1, err := f.s.RecurrenceStatus(ctx, f.worker.ID, parent.ID)
	if err != nil {
		t.Fatalf("first RecurrenceStatus failed: %v", err)
	}
	if !status1.Eligible || status1.BlockedCode != "" || status1.DuePeriod == nil || status1.DuePeriod.PeriodKey != "daily:2026-12-01" {
		t.Fatalf("expected eligible first period daily:2026-12-01, got %+v", status1)
	}
	req1 := domain.TaskOccurrenceRequest{
		Command:          op(),
		PeriodKey:        "daily:2026-12-01",
		SpecGeneration:   parent.SpecGeneration,
		ScheduleRevision: parent.Recurrence.Revision,
		ProjectEpoch:     project.Epoch,
	}
	occ1, err := f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, req1)
	if err != nil {
		t.Fatalf("first GenerateTaskOccurrence failed: %v", err)
	}
	child1, err := f.s.Task(ctx, f.founder.ID, occ1.ChildTaskID)
	if err != nil || child1.ParentID != parent.ID || child1.Status != domain.Todo {
		t.Fatalf("unexpected first child: %+v err=%v", child1, err)
	}

	// Deduplication holds on period 1 (same operation replays; competing operation conflicts).
	countsAfter1 := snapshotRecurrenceRowCounts(t, f, parent.ID)
	replayed1, err := f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, req1)
	if err != nil || replayed1.ID != occ1.ID || replayed1.ChildTaskID != occ1.ChildTaskID {
		t.Fatalf("period 1 replay mismatch: got %+v want %+v err=%v", replayed1, occ1, err)
	}
	competing1 := req1
	competing1.Command = op()
	_, err = f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, competing1)
	assertCode(t, err, domain.Conflict)
	if got := snapshotRecurrenceRowCounts(t, f, parent.ID); got != countsAfter1 {
		t.Fatalf("period 1 deduplication mutated counts: got %+v want %+v", got, countsAfter1)
	}

	// 2. Advance to period 2: child1 blocks ONLY its own parent; siblingParent remains unaffected.
	f.now = time.Date(2026, 12, 2, 9, 5, 0, 0, time.UTC)
	siblingStatus, err := f.s.RecurrenceStatus(ctx, worker2.ID, siblingParent.ID)
	if err != nil || !siblingStatus.Eligible || siblingStatus.BlockedCode != "" || siblingStatus.DuePeriod == nil || siblingStatus.DuePeriod.PeriodKey != "daily:2026-12-02" {
		t.Fatalf("parent's unfinished child must not block sibling parent, got %+v err=%v", siblingStatus, err)
	}
	siblingOcc, err := f.s.GenerateTaskOccurrence(ctx, worker2.ID, siblingParent.ID, domain.TaskOccurrenceRequest{
		Command:          op(),
		PeriodKey:        "daily:2026-12-02",
		SpecGeneration:   siblingParent.SpecGeneration,
		ScheduleRevision: siblingParent.Recurrence.Revision,
		ProjectEpoch:     project.Epoch,
	})
	if err != nil || siblingOcc.ChildTaskID == "" {
		t.Fatalf("sibling parent generation failed while parent's child was active: %+v err=%v", siblingOcc, err)
	}

	// Pending (todo, backlogged, draft) child blocks parent and creates neither child nor occurrence.
	assertBlockedRecurrenceCreatesNothing(t, f, f.worker.ID, parent, project.Epoch, "daily:2026-12-02", "prior-child-active", child1.ID)

	child1 = f.change(t, f.founder.ID, child1.ID, "status", func(c *domain.TaskChange) { c.Status = domain.Backlogged })
	assertBlockedRecurrenceCreatesNothing(t, f, f.worker.ID, parent, project.Epoch, "daily:2026-12-02", "prior-child-active", child1.ID)

	child1 = f.change(t, f.founder.ID, child1.ID, "status", func(c *domain.TaskChange) { c.Status = domain.Draft })
	assertBlockedRecurrenceCreatesNothing(t, f, f.worker.ID, parent, project.Epoch, "daily:2026-12-02", "prior-child-active", child1.ID)

	child1 = f.change(t, f.founder.ID, child1.ID, "status", func(c *domain.TaskChange) { c.Status = domain.Todo })

	// Running (in-progress) under parent's own worker blocks without creating records.
	tokWorker := domain.NewToken()
	claimWorker := domain.ClaimRequest{Command: op(), SpecGeneration: child1.SpecGeneration, TokenHash: domain.Hash(tokWorker), Provider: "codex"}
	claimWorker.ExpectedRevision = child1.Revision
	runWorker, err := f.s.Claim(ctx, f.worker.ID, child1.ID, claimWorker)
	if err != nil {
		t.Fatal(err)
	}
	assertBlockedRecurrenceCreatesNothing(t, f, f.worker.ID, parent, project.Epoch, "daily:2026-12-02", "assignee-busy", "")

	// Paused child (worker idle) blocks with prior-child-active and creates nothing.
	pauseOut, err := f.s.Report(ctx, f.worker.ID, child1.ID, domain.ReportRequest{
		Command: op(), RunID: runWorker.ID, Token: tokWorker,
		SpecGeneration: child1.SpecGeneration, Outcome: "paused", SafeToRetry: true,
		Summary: "Paused for follow-up",
	})
	if err != nil || pauseOut.Task.Status != domain.Paused {
		t.Fatalf("expected paused child1, got %+v err=%v", pauseOut, err)
	}
	child1 = pauseOut.Task
	assertBlockedRecurrenceCreatesNothing(t, f, f.worker.ID, parent, project.Epoch, "daily:2026-12-02", "prior-child-active", child1.ID)

	// Running (in-progress) under another worker while parent's assignee is idle hits prior-child-active directly.
	child1 = f.change(t, f.founder.ID, child1.ID, "assign", func(c *domain.TaskChange) {
		c.AgentID = f.other.ID
		c.Provider = "codex"
	})
	child1 = f.change(t, f.other.ID, child1.ID, "workspace", func(c *domain.TaskChange) { c.WorkspaceRef = "ws_child1_other" })
	child1 = f.change(t, f.founder.ID, child1.ID, "approve", func(c *domain.TaskChange) { c.SpecGeneration = child1.SpecGeneration })
	child1 = f.change(t, f.other.ID, child1.ID, "clarity", func(c *domain.TaskChange) {
		c.SpecGeneration = child1.SpecGeneration
		c.AnswerIDs = []string{}
	})
	tokOther := domain.NewToken()
	claimOther := domain.ClaimRequest{Command: op(), SpecGeneration: child1.SpecGeneration, TokenHash: domain.Hash(tokOther), Provider: "codex"}
	claimOther.ExpectedRevision = child1.Revision
	runOther, err := f.s.Claim(ctx, f.other.ID, child1.ID, claimOther)
	if err != nil {
		t.Fatal(err)
	}
	child1, err = f.s.Task(ctx, f.founder.ID, child1.ID)
	if err != nil || child1.Status != domain.Running {
		t.Fatalf("expected child1 running under other agent, got %+v err=%v", child1, err)
	}
	assertBlockedRecurrenceCreatesNothing(t, f, f.worker.ID, parent, project.Epoch, "daily:2026-12-02", "prior-child-active", child1.ID)

	// Completed but unaccepted child blocks with prior-child-active and creates nothing.
	compOut, err := f.s.Report(ctx, f.other.ID, child1.ID, domain.ReportRequest{
		Command: op(), RunID: runOther.ID, Token: tokOther,
		SpecGeneration: child1.SpecGeneration, Outcome: "completed",
		Summary: "Completed simulation run", Evidence: []string{"verified report"},
	})
	if err != nil || compOut.Task.Status != domain.Completed {
		t.Fatalf("expected completed child1, got %+v err=%v", compOut, err)
	}
	child1 = compOut.Task
	assertBlockedRecurrenceCreatesNothing(t, f, f.worker.ID, parent, project.Epoch, "daily:2026-12-02", "prior-child-active", child1.ID)

	// 3. Accept child1 (done): retrying the SAME period creates exactly one child and one occurrence, even on repeated requests.
	child1 = f.change(t, f.founder.ID, child1.ID, "verify", func(c *domain.TaskChange) {
		c.SpecGeneration = child1.SpecGeneration
		c.ResultGeneration = child1.ResultGeneration
		c.Decision = "accept"
	})
	if child1.Status != domain.Done {
		t.Fatalf("expected done child1, got %s", child1.Status)
	}

	// Note: siblingParent's child and all unrelated non-terminal tasks are still active and must not block parent.
	status2, err := f.s.RecurrenceStatus(ctx, f.worker.ID, parent.ID)
	if err != nil || !status2.Eligible || status2.BlockedCode != "" || status2.DuePeriod == nil || status2.DuePeriod.PeriodKey != "daily:2026-12-02" {
		t.Fatalf("expected daily:2026-12-02 eligible after acceptance, got %+v err=%v", status2, err)
	}
	beforeRetry2 := snapshotRecurrenceRowCounts(t, f, parent.ID)
	req2 := domain.TaskOccurrenceRequest{
		Command:          op(),
		PeriodKey:        "daily:2026-12-02",
		SpecGeneration:   parent.SpecGeneration,
		ScheduleRevision: parent.Recurrence.Revision,
		ProjectEpoch:     project.Epoch,
	}
	occ2, err := f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, req2)
	if err != nil {
		t.Fatalf("retry of daily:2026-12-02 after acceptance failed: %v", err)
	}
	afterRetry2 := snapshotRecurrenceRowCounts(t, f, parent.ID)
	if afterRetry2.totalTasks != beforeRetry2.totalTasks+1 ||
		afterRetry2.parentChildren != beforeRetry2.parentChildren+1 ||
		afterRetry2.totalOccurrences != beforeRetry2.totalOccurrences+1 ||
		afterRetry2.parentOccurrences != beforeRetry2.parentOccurrences+1 {
		t.Fatalf("expected exactly +1 child and +1 occurrence after acceptance: before=%+v after=%+v", beforeRetry2, afterRetry2)
	}

	// Repeated request with same operation_id replays the exact occurrence; new operation_id conflicts.
	replayed2, err := f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, req2)
	if err != nil || replayed2.ID != occ2.ID || replayed2.ChildTaskID != occ2.ChildTaskID {
		t.Fatalf("repeated same-op request did not return same occurrence: got %+v want %+v err=%v", replayed2, occ2, err)
	}
	competing2 := req2
	competing2.Command = op()
	_, err = f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, competing2)
	assertCode(t, err, domain.Conflict)
	if got := snapshotRecurrenceRowCounts(t, f, parent.ID); got != afterRetry2 {
		t.Fatalf("repeated period 2 requests created extra records: got %+v want %+v", got, afterRetry2)
	}
	statusAfter2, err := f.s.RecurrenceStatus(ctx, f.worker.ID, parent.ID)
	if err != nil || statusAfter2.Eligible || statusAfter2.BlockedCode != "prior-child-active" ||
		!strings.Contains(statusAfter2.BlockedReason, occ2.ChildTaskID) ||
		statusAfter2.DuePeriod != nil || statusAfter2.TotalGenerated != 2 ||
		statusAfter2.LastOccurrence == nil || statusAfter2.LastOccurrence.ID != occ2.ID {
		t.Fatalf("unexpected recurrence status after generating period 2: %+v err=%v", statusAfter2, err)
	}

	// 4. Cancelled child does not block the next period.
	child2 := f.change(t, f.founder.ID, occ2.ChildTaskID, "status", func(c *domain.TaskChange) { c.Status = domain.CancelledStatus })
	if child2.Status != domain.CancelledStatus {
		t.Fatalf("expected cancelled child2, got %s", child2.Status)
	}
	f.now = time.Date(2026, 12, 3, 9, 5, 0, 0, time.UTC)
	status3, err := f.s.RecurrenceStatus(ctx, f.worker.ID, parent.ID)
	if err != nil || !status3.Eligible || status3.BlockedCode != "" || status3.DuePeriod == nil || status3.DuePeriod.PeriodKey != "daily:2026-12-03" {
		t.Fatalf("cancelled child must not block daily:2026-12-03, got %+v err=%v", status3, err)
	}
	occ3, err := f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, domain.TaskOccurrenceRequest{
		Command:          op(),
		PeriodKey:        "daily:2026-12-03",
		SpecGeneration:   parent.SpecGeneration,
		ScheduleRevision: parent.Recurrence.Revision,
		ProjectEpoch:     project.Epoch,
	})
	if err != nil {
		t.Fatalf("period 3 generation after cancelled child failed: %v", err)
	}

	// 5. Wont-do child (and archived terminal child) does not block the next period.
	child3 := f.change(t, f.founder.ID, occ3.ChildTaskID, "status", func(c *domain.TaskChange) { c.Status = domain.WontDo })
	if child3.Status != domain.WontDo {
		t.Fatalf("expected wont-do child3, got %s", child3.Status)
	}
	f.change(t, f.founder.ID, child1.ID, "archive", nil)

	f.now = time.Date(2026, 12, 4, 9, 5, 0, 0, time.UTC)
	status4, err := f.s.RecurrenceStatus(ctx, f.worker.ID, parent.ID)
	if err != nil || !status4.Eligible || status4.BlockedCode != "" || status4.DuePeriod == nil || status4.DuePeriod.PeriodKey != "daily:2026-12-04" {
		t.Fatalf("wont-do child must not block daily:2026-12-04, got %+v err=%v", status4, err)
	}
	occ4, err := f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, domain.TaskOccurrenceRequest{
		Command:          op(),
		PeriodKey:        "daily:2026-12-04",
		SpecGeneration:   parent.SpecGeneration,
		ScheduleRevision: parent.Recurrence.Revision,
		ProjectEpoch:     project.Epoch,
	})
	if err != nil {
		t.Fatalf("period 4 generation after wont-do child failed: %v", err)
	}
	if occ4.ChildTaskID == occ3.ChildTaskID {
		t.Fatalf("expected distinct child for period 4: %+v", occ4)
	}
}

func TestRecurrenceRequirePriorTerminalDisabledAllowsOverlapAndPreservesDeduplication(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	assertTasksTableHasNoParentIDColumn(t, f)

	project, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{
		Command:     op(),
		Name:        "Overlap Project",
		Description: "Verify require_prior_terminal=false",
	})
	if err != nil {
		t.Fatal(err)
	}

	f.now = time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	rule := domain.RecurrenceRule{
		Cadence:              domain.CadenceDaily,
		Interval:             1,
		Timezone:             "UTC",
		Hour:                 9,
		Minute:               0,
		FirstEligibleAt:      f.now.Unix(),
		MissedPolicy:         domain.MissedPolicySkip,
		InheritReadiness:     true,
		RequirePriorTerminal: false,
	}
	parent := prepareRecurringParentForAssignee(t, f, project, f.worker.ID, "Unchecked Simulation", rule, f.founder.ID)

	generateDay := func(day int, periodKey string) (domain.TaskOccurrence, domain.TaskOccurrenceRequest) {
		t.Helper()
		f.now = time.Date(2026, 12, day, 9, 5, 0, 0, time.UTC)
		st, err := f.s.RecurrenceStatus(ctx, f.worker.ID, parent.ID)
		if err != nil || !st.Eligible || st.BlockedCode != "" || st.DuePeriod == nil || st.DuePeriod.PeriodKey != periodKey {
			t.Fatalf("expected %s eligible with require_prior_terminal=false, got %+v err=%v", periodKey, st, err)
		}
		req := domain.TaskOccurrenceRequest{
			Command:          op(),
			PeriodKey:        periodKey,
			SpecGeneration:   parent.SpecGeneration,
			ScheduleRevision: parent.Recurrence.Revision,
			ProjectEpoch:     project.Epoch,
		}
		occ, err := f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, req)
		if err != nil {
			t.Fatalf("GenerateTaskOccurrence(%s) failed with require_prior_terminal=false: %v", periodKey, err)
		}
		return occ, req
	}

	// Day 1 -> child1 stays pending (todo).
	occ1, _ := generateDay(1, "daily:2026-12-01")

	// Day 2 succeeds despite pending child1; pause child2.
	occ2, _ := generateDay(2, "daily:2026-12-02")
	f.change(t, f.founder.ID, occ2.ChildTaskID, "status", func(c *domain.TaskChange) { c.Status = domain.Paused })

	// Day 3 succeeds despite pending child1 + paused child2; complete child3 without accepting it.
	occ3, _ := generateDay(3, "daily:2026-12-03")
	child3, err := f.s.Task(ctx, f.founder.ID, occ3.ChildTaskID)
	if err != nil {
		t.Fatal(err)
	}
	tok3 := domain.NewToken()
	claim3 := domain.ClaimRequest{Command: op(), SpecGeneration: child3.SpecGeneration, TokenHash: domain.Hash(tok3), Provider: "codex"}
	claim3.ExpectedRevision = child3.Revision
	run3, err := f.s.Claim(ctx, f.worker.ID, child3.ID, claim3)
	if err != nil {
		t.Fatal(err)
	}
	compOut3, err := f.s.Report(ctx, f.worker.ID, child3.ID, domain.ReportRequest{
		Command: op(), RunID: run3.ID, Token: tok3,
		SpecGeneration: child3.SpecGeneration, Outcome: "completed",
		Summary: "Completed without verification", Evidence: []string{"logs"},
	})
	if err != nil || compOut3.Task.Status != domain.Completed {
		t.Fatalf("expected child3 completed awaiting acceptance, got %+v err=%v", compOut3, err)
	}

	// Day 4 succeeds despite pending + paused + completed-unaccepted prior children; run child4 under f.other.
	occ4, _ := generateDay(4, "daily:2026-12-04")
	child4 := f.change(t, f.founder.ID, occ4.ChildTaskID, "assign", func(c *domain.TaskChange) {
		c.AgentID = f.other.ID
		c.Provider = "codex"
	})
	child4 = f.change(t, f.other.ID, child4.ID, "workspace", func(c *domain.TaskChange) { c.WorkspaceRef = "ws_child4_other" })
	child4 = f.change(t, f.founder.ID, child4.ID, "approve", func(c *domain.TaskChange) { c.SpecGeneration = child4.SpecGeneration })
	child4 = f.change(t, f.other.ID, child4.ID, "clarity", func(c *domain.TaskChange) {
		c.SpecGeneration = child4.SpecGeneration
		c.AnswerIDs = []string{}
	})
	tok4 := domain.NewToken()
	claim4 := domain.ClaimRequest{Command: op(), SpecGeneration: child4.SpecGeneration, TokenHash: domain.Hash(tok4), Provider: "codex"}
	claim4.ExpectedRevision = child4.Revision
	if _, err := f.s.Claim(ctx, f.other.ID, child4.ID, claim4); err != nil {
		t.Fatal(err)
	}

	// Day 5 succeeds despite all four non-terminal prior children (todo, paused, completed, in-progress).
	occ5, req5 := generateDay(5, "daily:2026-12-05")
	if occ1.ChildTaskID == occ5.ChildTaskID {
		t.Fatalf("expected distinct children across periods")
	}

	// Deduplication still holds when require_prior_terminal is off.
	counts := snapshotRecurrenceRowCounts(t, f, parent.ID)
	if counts.parentChildren != 5 || counts.parentOccurrences != 5 {
		t.Fatalf("expected 5 children and 5 occurrences, got %+v", counts)
	}
	replayed5, err := f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, req5)
	if err != nil || replayed5.ID != occ5.ID || replayed5.ChildTaskID != occ5.ChildTaskID {
		t.Fatalf("replay mismatch on day 5: got %+v want %+v err=%v", replayed5, occ5, err)
	}
	competing5 := req5
	competing5.Command = op()
	_, err = f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, competing5)
	assertCode(t, err, domain.Conflict)
	if got := snapshotRecurrenceRowCounts(t, f, parent.ID); got != counts {
		t.Fatalf("deduplication failed with require_prior_terminal=false: got %+v want %+v", got, counts)
	}
}
