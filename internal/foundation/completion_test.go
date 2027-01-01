package foundation

import (
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func completionTask(t *testing.T, f *fixture, mode string) domain.Task {
	t.Helper()
	task := f.ready(t)
	task = f.change(t, f.founder.ID, task.ID, "completion-mode", func(r *domain.TaskChange) { r.CompletionMode = mode })
	if task.Readiness != nil || task.Clarity != nil {
		t.Fatal("mode must obtain fresh approval")
	}
	return readyForContribution(t, f, task)
}

func readyForContribution(t *testing.T, f *fixture, task domain.Task) domain.Task {
	t.Helper()
	if task.WorkspaceRef == "" {
		task = f.change(t, task.AssigneeID, task.ID, "workspace", func(r *domain.TaskChange) { r.WorkspaceRef = "workspace_fixture" })
	}
	if task.Status != domain.Todo {
		task = f.change(t, f.founder.ID, task.ID, "status", func(r *domain.TaskChange) { r.Status = domain.Todo })
	}
	task = f.change(t, task.AssigneeID, task.ID, "clarity", func(r *domain.TaskChange) { r.SpecGeneration = task.SpecGeneration })
	if task.Readiness == nil {
		task = f.change(t, f.founder.ID, task.ID, "approve", func(r *domain.TaskChange) { r.SpecGeneration = task.SpecGeneration })
	}
	return task
}

func supportOperation(t *testing.T, f *fixture, task domain.Task) domain.ReportRequest {
	t.Helper()
	token := domain.NewToken()
	r, err := f.s.Claim(t.Context(), task.AssigneeID, task.ID, domain.ClaimRequest{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: task.Revision}, CompletionMode: task.CompletionMode, SpecGeneration: task.SpecGeneration, Provider: "codex", TokenHash: domain.Hash(token)})
	if err != nil {
		t.Fatal(err)
	}
	return domain.ReportRequest{Command: op(), SpecGeneration: r.SpecGeneration, Token: token, RunID: r.ID, Outcome: "completed", Summary: "Measurement confirmed", Evidence: []string{"record of inspection"}}
}

func capabilityNeed() *domain.SupportRequest {
	return &domain.SupportRequest{Capability: "Instrument calibration", Outcome: "Confirm reference reading", AcceptanceCriteria: "Document the observed reading"}
}

func updateRoutes(t *testing.T, f *fixture, task domain.Task, automatic bool, ids ...string) {
	t.Helper()
	p, err := f.s.Project(t.Context(), f.founder.ID, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	routes := []domain.SupportRoute{{Capability: "Instrument CALIBRATION", AgentIDs: ids, Automatic: automatic}}
	req := domain.ProjectChange{Command: op(), Reason: "Delegate scheduled capacity", SupportRoutes: &routes}
	req.ExpectedRevision = p.Revision
	next, err := f.s.ChangeProject(t.Context(), f.founder.ID, p.ID, req)
	if err != nil || next.Epoch != p.Epoch || next.Revision != p.Revision+1 {
		t.Fatal(next, err)
	}
	_, err = f.s.ChangeProject(t.Context(), f.worker.ID, p.ID, req)
	assertCode(t, err, domain.Denied)
}

func supportFailure(t *testing.T, f *fixture, actor, id string, c domain.TaskChange, code domain.Code) {
	t.Helper()
	current := readCoordinated(t, f, id)
	c.Command = op()
	c.ExpectedRevision = current.Revision
	c.Reason = "test guard"
	_, err := f.s.ChangeTask(t.Context(), actor, id, c)
	assertCode(t, err, code)
	if readCoordinated(t, f, id).Revision != current.Revision {
		t.Fatal("rejected change advanced task")
	}
}

func TestFinishItExecutionYieldsAndResumesAfterIndependentAcceptance(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	task := completionTask(t, f, domain.CompletionFinishIt)
	updateRoutes(t, f, task, true, f.worker.ID, f.other.ID)
	publishHealth(t, f.s, f.other.ID, observedHealth(f.now.Unix()))
	report := supportOperation(t, f, task)
	report.Outcome, report.SupportRequest = "support", capabilityNeed()
	report.Checkpoint = "continue after measurement"
	result, err := f.s.Report(ctx, f.worker.ID, task.ID, report)
	if err != nil {
		t.Fatal(err)
	}
	waiting := result.Task
	if !result.Accepted || waiting.Status != domain.Todo || waiting.ActiveRun != nil || waiting.Failures != 0 || len(waiting.PendingDependencies) != 1 || waiting.AssigneeID != f.worker.ID || waiting.Coordination.OwnerID != f.worker.ID || waiting.Readiness == nil || waiting.Clarity != nil {
		t.Fatalf("yield: %+v", waiting)
	}
	replay, err := f.s.Report(ctx, f.worker.ID, task.ID, report)
	if err != nil || replay.Task.PendingDependencies[0] != waiting.PendingDependencies[0] {
		t.Fatal("report replay", err)
	}
	child := readCoordinated(t, f, waiting.PendingDependencies[0])
	if child.AssigneeID != f.other.ID || child.ParentID != task.ID || child.SupportFor == nil || child.Status != domain.Todo || child.Priority != task.Priority || child.Readiness != nil || child.SkipsVerification() {
		t.Fatalf("child: %+v", child)
	}
	_, err = f.s.Claim(ctx, f.worker.ID, task.ID, domain.ClaimRequest{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: waiting.Revision}, CompletionMode: task.CompletionMode, SpecGeneration: task.SpecGeneration, TokenHash: domain.Hash(domain.NewToken()), Provider: "codex"})
	assertCode(t, err, domain.Prerequisite)
	// Persist the owner, dependency edge and receipt through a real reopen.
	path := f.s.dbPath
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := OpenWithFiles(ctx, path, FileStoreOptions{Permissions: f.fileACL})
	if err != nil {
		t.Fatal(err)
	}
	f.s = restarted
	t.Cleanup(func() { restarted.Close() })
	restarted.SetClock(func() time.Time { return f.now })
	task = readCoordinated(t, f, task.ID)
	if len(task.SupportRequests) != 1 || task.SupportRequests[0].TaskID != child.ID || task.Coordination.OwnerID != f.worker.ID {
		t.Fatal("lost owner or request")
	}
	child = readyForContribution(t, f, child)
	reply := supportOperation(t, f, child)
	out, err := f.s.Report(ctx, child.AssigneeID, child.ID, reply)
	if err != nil || out.Task.Status != domain.Completed {
		t.Fatal(err, out.Task.Status)
	}
	if got := readCoordinated(t, f, task.ID); len(got.PendingDependencies) != 1 || got.SupportRequests[0].Evidence != "" {
		t.Fatal("unverified evidence released parent")
	}
	verify := domain.TaskChange{Kind: "verify", SpecGeneration: out.Task.SpecGeneration, ResultGeneration: out.Task.ResultGeneration, Decision: "accept"}
	supportFailure(t, f, child.AssigneeID, child.ID, verify, domain.Denied)
	f.change(t, f.founder.ID, child.ID, "verify", func(c *domain.TaskChange) {
		c.SpecGeneration = verify.SpecGeneration
		c.ResultGeneration = verify.ResultGeneration
		c.Decision = "accept"
	})
	task = readCoordinated(t, f, task.ID)
	if len(task.PendingDependencies) != 0 || task.Readiness == nil || task.AssigneeID != f.worker.ID || !strings.Contains(task.SupportRequests[0].Evidence, reply.Evidence[0]) {
		t.Fatalf("not resumed: %+v", task)
	}
	task = readyForContribution(t, f, task)
	done, err := f.s.Report(ctx, f.worker.ID, task.ID, supportOperation(t, f, task))
	if err != nil || done.Task.Status != domain.Completed || done.Task.AssigneeID != f.worker.ID {
		t.Fatal("parent verification skipped", err)
	}
}

func TestFinishItOwnershipRoutingAndPriorityOverrides(t *testing.T) {
	f := newFixture(t)
	task := completionTask(t, f, domain.CompletionFinishIt)
	supportFailure(t, f, f.founder.ID, task.ID, domain.TaskChange{Kind: "assign", AgentID: f.other.ID}, domain.Denied)
	supportFailure(t, f, f.founder.ID, task.ID, domain.TaskChange{Kind: "coordinate", Coordination: &domain.TaskCoordination{OwnerID: f.other.ID}}, domain.Denied)
	supportFailure(t, f, f.other.ID, task.ID, domain.TaskChange{Kind: "request-support", SupportRequest: capabilityNeed()}, domain.Denied)
	supportFailure(t, f, f.worker.ID, task.ID, domain.TaskChange{Kind: "completion-mode", CompletionMode: "collaborative"}, domain.Denied)
	updateRoutes(t, f, task, false, f.other.ID)
	task = f.change(t, f.worker.ID, task.ID, "request-support", func(c *domain.TaskChange) { c.SupportRequest = capabilityNeed() })
	supportFailure(t, f, f.worker.ID, task.ID, domain.TaskChange{Kind: "request-support", SupportRequest: capabilityNeed()}, domain.Conflict)
	supportFailure(t, f, f.founder.ID, task.ID, domain.TaskChange{Kind: "completion-mode", CompletionMode: "collaborative"}, domain.Prerequisite)
	child := readCoordinated(t, f, task.PendingDependencies[0])
	if child.Status != domain.Draft || child.AssigneeID != "" || child.SupportFor.Escalation == "" {
		t.Fatal("manual scheduling was bypassed")
	}
	supportFailure(t, f, f.founder.ID, child.ID, domain.TaskChange{Kind: "assign", AgentID: f.worker.ID}, domain.Denied)
	supportFailure(t, f, f.founder.ID, child.ID, domain.TaskChange{Kind: "assign", AgentID: f.founder.ID}, domain.Denied)
	supportFailure(t, f, f.founder.ID, child.ID, domain.TaskChange{Kind: "coordinate", Coordination: &domain.TaskCoordination{OwnerID: f.other.ID, DependsOn: []string{task.ID}}}, domain.Invalid)
	child = f.change(t, f.founder.ID, child.ID, "assign", func(c *domain.TaskChange) { c.AgentID = f.other.ID })
	setPriority := func(id string, rank int) {
		f.change(t, f.founder.ID, id, "edit", func(c *domain.TaskChange) { c.Priority = &rank })
	}
	setPriority(task.ID, domain.RankP1)
	if cur := readCoordinated(t, f, child.ID); cur.Priority != domain.RankP1 || cur.AssigneeID != f.other.ID {
		t.Fatal("priority propagation failed")
	}
	setPriority(child.ID, domain.RankP4)
	setPriority(task.ID, domain.RankP2)
	if readCoordinated(t, f, child.ID).Priority != domain.RankP4 {
		t.Fatal("delegate override lost")
	}
	child = f.change(t, f.founder.ID, child.ID, "inherit-priority", nil)
	if child.Priority != domain.RankP2 || child.SupportFor.PriorityOverride {
		t.Fatal("inheritance not restored")
	}
	f.change(t, f.founder.ID, child.ID, "status", func(c *domain.TaskChange) { c.Status = domain.CancelledStatus })
	if len(readCoordinated(t, f, task.ID).PendingDependencies) != 1 {
		t.Fatal("cancellation counted as accepted")
	}
	supportFailure(t, f, f.worker.ID, task.ID, domain.TaskChange{Kind: "dismiss-support", SupportTaskID: child.ID}, domain.Denied)
	task = f.change(t, f.founder.ID, task.ID, "dismiss-support", func(c *domain.TaskChange) { c.SupportTaskID = child.ID })
	if len(task.PendingDependencies) != 0 || len(task.SupportRequests) != 0 || !readCoordinated(t, f, child.ID).SupportFor.Dismissed {
		t.Fatal("dismissal did not close support")
	}
}

func TestReviewOnlyLegacyClaimAndEvidenceFences(t *testing.T) {
	f := newFixture(t)
	task := completionTask(t, f, domain.CompletionReviewOnly)
	ctx := t.Context()
	_, err := f.s.Claim(ctx, f.worker.ID, task.ID, domain.ClaimRequest{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: task.Revision}, SpecGeneration: task.SpecGeneration, TokenHash: domain.Hash(domain.NewToken()), Provider: "codex"})
	assertCode(t, err, domain.Conflict)
	report := supportOperation(t, f, task)
	report.Evidence = nil
	_, err = f.s.Report(ctx, f.worker.ID, task.ID, report)
	assertCode(t, err, domain.Invalid)
	report.Evidence = []string{"section three"}
	if _, err = f.s.Report(ctx, f.worker.ID, task.ID, report); err != nil {
		t.Fatal(err)
	}
}

func TestSupportAutomaticRoutingRebalancesUnstartedWorkOnly(t *testing.T) {
	f := newFixture(t)
	task := completionTask(t, f, domain.CompletionFinishIt)
	backup := f.enroll(t, "backup")
	updateRoutes(t, f, task, true, f.worker.ID, f.other.ID, backup.ID)
	// A configured but offline pool is not an execution grant.
	task = f.change(t, f.worker.ID, task.ID, "request-support", func(r *domain.TaskChange) { r.SupportRequest = capabilityNeed() })
	id := task.PendingDependencies[0]
	if task.SupportRequests[0].Escalation == "" || task.SupportRequests[0].AssigneeID != "" {
		t.Fatal("unavailable pool incorrectly assigned")
	}
	sweep := func() domain.Task {
		t.Helper()
		if err := f.s.sweepProjectHealth(t.Context()); err != nil {
			t.Fatal(err)
		}
		return readCoordinated(t, f, id)
	}
	before := sweep()
	if sweep().Revision != before.Revision {
		t.Fatal("unchanged wait produced another notice")
	}
	publishHealth(t, f.s, f.other.ID, observedHealth(f.now.Unix()))
	child := sweep()
	if child.AssigneeID != f.other.ID || child.Status != domain.Todo || child.Readiness != nil || child.SupportFor.Escalation != "" {
		t.Fatal(child)
	}
	child = readyForContribution(t, f, child)
	f.now = f.now.Add(time.Hour)
	publishHealth(t, f.s, backup.ID, observedHealth(f.now.Unix()))
	moved := sweep()
	if moved.AssigneeID != backup.ID || moved.HandoffCount != 1 || moved.Readiness != nil || moved.WorkspaceRef != "" || moved.SpecGeneration == child.SpecGeneration {
		t.Fatalf("reassignment retained authority: %+v", moved)
	}
	task = readCoordinated(t, f, task.ID)
	if task.SupportRequests[0].AssigneeID != backup.ID || task.Coordination.OwnerID != f.worker.ID {
		t.Fatal("owner was lost")
	}
	moved = readyForContribution(t, f, moved)
	report := supportOperation(t, f, moved)
	f.now = f.now.Add(time.Hour)
	healthy := observedHealth(f.now.Unix())
	healthy.Sequence = 2
	publishHealth(t, f.s, f.other.ID, healthy)
	if live := sweep(); live.AssigneeID != backup.ID || live.ActiveRun == nil {
		t.Fatal("moved admitted run")
	}
	supportFailure(t, f, f.founder.ID, task.ID, domain.TaskChange{Kind: "dismiss-support", SupportTaskID: moved.ID}, domain.Prerequisite)
	if _, err := f.s.Report(t.Context(), backup.ID, moved.ID, report); err != nil {
		t.Fatal(err)
	}
	if got := sweep(); got.AssigneeID != backup.ID || got.Status != domain.Completed {
		t.Fatal("moved pending verification")
	}
}

func TestSupportStaleReportAndUnschedulableRequestAreFenced(t *testing.T) {
	for _, stale := range []bool{false, true} {
		f := newFixture(t)
		task := completionTask(t, f, domain.CompletionFinishIt)
		r := supportOperation(t, f, task)
		r.Outcome, r.SupportRequest = "support", capabilityNeed()
		if stale {
			f.change(t, f.founder.ID, task.ID, "status", func(c *domain.TaskChange) { c.Status = domain.Paused })
		} else {
			r.SupportRequest.Outcome = ""
		}
		result, err := f.s.Report(t.Context(), task.AssigneeID, task.ID, r)
		if err != nil || result.Stale != stale || result.Task.ActiveRun != nil || !result.Task.UnsafeRetry || len(result.Task.SupportRequests) != 0 || result.Task.Status != domain.Paused {
			t.Fatal("failed to retain the hold", result, err)
		}
		if !stale && (result.Task.Readiness != nil || result.Task.Failures != 1) {
			t.Fatal("automatic retry without authority")
		}
	}
}

func TestCompletionModesAreExplicitAndScoped(t *testing.T) {
	f := newFixture(t)
	existing := f.ready(t)
	if existing.CompletionMode != "" || existing.Coordination != nil {
		t.Fatal("ordinary tasks changed")
	}
	req := domain.TaskRequest{Command: op(), ProjectID: existing.ProjectID, Title: "Complete outcome", Description: "Finish within scope", AcceptanceCriteria: "Evidence", CompletionMode: domain.CompletionFinishIt}
	if _, err := f.s.CreateTask(t.Context(), f.founder.ID, req); err == nil {
		t.Fatal("accepted empty owner")
	}
	req.Coordination = &domain.TaskCoordination{OwnerID: f.worker.ID}
	if _, err := f.s.CreateTask(t.Context(), f.worker.ID, req); err == nil {
		t.Fatal("unprivileged mode change")
	}
	req.Command = op()
	task, err := f.s.CreateTask(t.Context(), f.founder.ID, req)
	if err != nil || task.AssigneeID != f.worker.ID || task.Priority != domain.DefaultTaskRank || task.Readiness != nil {
		t.Fatal(task, err)
	}
	task = f.change(t, f.founder.ID, task.ID, "completion-mode", func(c *domain.TaskChange) { c.CompletionMode = domain.CompletionCollaborative })
	task = f.change(t, f.founder.ID, task.ID, "assign", func(c *domain.TaskChange) { c.AgentID = f.other.ID })
	if task.AssigneeID != f.other.ID || task.CompletionMode != "" || task.HandoffCount != 1 {
		t.Fatal(task)
	}
	task.CompletionMode = domain.CompletionReviewOnly
	task.Source = &domain.TaskSource{Ref: "writable"}
	assertCode(t, validateContent(task, true), domain.Invalid)
}

func TestSupportAvailabilityAndPriorityAwareLoad(t *testing.T) {
	f := newFixture(t)
	owner := completionTask(t, f, domain.CompletionFinishIt)
	helper := f.enroll(t, "available")
	blocked := f.enroll(t, "offline")
	updateRoutes(t, f, owner, true, blocked.ID, f.other.ID, helper.ID)
	for _, id := range []string{helper.ID, f.other.ID, blocked.ID} {
		h := observedHealth(f.now.Unix())
		if id == blocked.ID {
			h.Authentication = "login-required"
		}
		publishHealth(t, f.s, id, h)
	}
	extra := coordinationTask(t, f, owner.ProjectID, "Already queued")
	extra = f.change(t, f.founder.ID, extra.ID, "assign", func(c *domain.TaskChange) { c.AgentID = f.other.ID })
	extra = f.change(t, f.founder.ID, extra.ID, "edit", func(c *domain.TaskChange) { c.Priority = new(domain.RankP1) })
	f.change(t, f.founder.ID, extra.ID, "status", func(c *domain.TaskChange) { c.Status = domain.Todo })
	owner = f.change(t, f.worker.ID, owner.ID, "request-support", func(c *domain.TaskChange) { c.SupportRequest = capabilityNeed() })
	if got := owner.SupportRequests[0].AssigneeID; got != helper.ID {
		t.Fatal("selected occupied or blocked worker", got)
	}
}

func TestSupportPageCursorKeepsAllSummaries(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	// Seed a presentation-only fixture inside the test database. No worker
	// ever claims it. Crossing the framing limit must split at a task boundary.
	n := domain.MaxPageSupportSummaries/domain.MaxTaskDependencies + 2
	project, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{Command: op(), Name: "Dense assistance page"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.s.db.ExecContext(ctx, `WITH RECURSIVE page(n) AS (
 VALUES(1) UNION ALL SELECT n+1 FROM page WHERE n<?),
 links(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM links WHERE i<?)
 INSERT INTO tasks(id,data,project_id,assignee_id,status,priority,archived)
 SELECT printf('task_%032d',n),json_object('id',printf('task_%032d',n),'project_id',?,'support_requests',
 json((SELECT json_group_array(json_object('task_id',printf('task_%032d',i))) FROM links))),?,'','todo',2,0 FROM page`, n, domain.MaxTaskDependencies, project.ID, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	q := domain.ListQuery{ProjectID: project.ID, Limit: 200}
	total := 0
	last := ""
	for {
		page, err := f.s.Tasks(ctx, f.founder.ID, q)
		if err != nil || len(page.Items) == 0 || len(page.Items)*domain.MaxTaskDependencies > domain.MaxPageSupportSummaries {
			t.Fatal("page size", len(page.Items), err)
		}
		for _, task := range page.Items {
			if task.ID <= last || len(task.SupportRequests) != domain.MaxTaskDependencies {
				t.Fatal("lost task or summary")
			}
			total++
			last = task.ID
		}
		if page.NextCursor == "" {
			break
		}
		q.Cursor = page.NextCursor
	}
	if total != n {
		t.Fatal("missing outcomes", total)
	}
}
