package foundation

import (
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/database"
	"github.com/thtpark/fdn/internal/domain"
)

func coordinationTask(t *testing.T, f *fixture, project, title string, prerequisites ...string) domain.Task {
	t.Helper()
	task, err := f.s.CreateTask(t.Context(), f.founder.ID, domain.TaskRequest{
		Command: op(), ProjectID: project, Title: title,
		Description: "Complete the assigned work", AcceptanceCriteria: "Record independent evidence of delivery",
		Coordination: &domain.TaskCoordination{OwnerID: f.other.ID, DependsOn: prerequisites},
	})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func readCoordinated(t *testing.T, f *fixture, id string) domain.Task {
	t.Helper()
	got, err := f.s.Task(t.Context(), f.founder.ID, id)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func coordinate(t *testing.T, f *fixture, task domain.Task, ids ...string) (domain.Task, error) {
	t.Helper()
	return f.s.ChangeTask(t.Context(), f.founder.ID, task.ID, domain.TaskChange{
		Command: domain.Command{ExpectedRevision: task.Revision, OperationID: domain.NewID("op")},
		Kind:    "coordinate", Reason: "Wait for acceptance", Coordination: &domain.TaskCoordination{DependsOn: ids},
	})
}

func TestCoordinationReleaseHandoffUsesAcceptanceAndOwnerFeed(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	version := f.ready(t)
	publish := coordinationTask(t, f, version.ProjectID, "Publish the accepted version", version.ID)
	publish = f.change(t, f.founder.ID, publish.ID, "assign", func(c *domain.TaskChange) { c.AgentID = f.worker.ID })
	publish = f.change(t, f.founder.ID, publish.ID, "status", func(c *domain.TaskChange) { c.Status = domain.Backlogged })
	cursor := updateWatermark(t, f.s, f.other.ID)
	report := claimForVerificationPolicy(t, f, version)
	out, err := f.s.Report(ctx, f.worker.ID, version.ID, report)
	if err != nil || out.Task.Status != domain.Completed {
		t.Fatal(err, out.Task.Status)
	}
	wait := readCoordinated(t, f, publish.ID)
	if wait.Revision != publish.Revision || !slices.Equal(wait.PendingDependencies, []string{version.ID}) {
		t.Fatal("awaiting verification released downstream work", wait)
	}
	req := domain.TaskChange{Command: op(), Kind: "verify", Decision: "accept", Reason: "Reviewed the version", SpecGeneration: out.Task.SpecGeneration, ResultGeneration: out.Task.ResultGeneration}
	req.ExpectedRevision = out.Task.Revision
	f.now = f.now.Add(10 * time.Minute)
	for i := 0; i < 2; i++ {
		done, err := f.s.ChangeTask(ctx, f.founder.ID, version.ID, req)
		if err != nil || done.Status != domain.Done {
			t.Fatal(err, done.Status)
		}
	}
	ready := readCoordinated(t, f, publish.ID)
	if ready.DependencyRevision != ready.Revision || ready.Status != domain.Backlogged || ready.Revision != publish.Revision+1 || len(ready.PendingDependencies) != 0 ||
		ready.CoordinationSince != f.now.Unix() || ready.Readiness != nil || ready.AssigneeID != f.worker.ID || ready.Coordination.OwnerID != f.other.ID {
		t.Fatal("acceptance must wake once without granting approval or replacing owner", ready)
	}
	var count int
	for _, u := range updateReplay(t, f.s, f.other.ID, cursor).Items {
		if u.Topic == "task" && u.TaskID == ready.ID {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("owner got %d wakeups", count)
	}
	_, err = coordinate(t, f, publish)
	assertCode(t, err, domain.Conflict)
	// An owner can see the outcome despite delegating it, without acquiring
	// the lead's administrative permissions.
	_, err = f.s.ChangeTask(ctx, f.other.ID, ready.ID, domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: ready.Revision},
		Kind:    "assign", AgentID: f.other.ID, Reason: "Take over"})
	assertCode(t, err, domain.Denied)

	ready = f.change(t, f.founder.ID, ready.ID, "status", func(c *domain.TaskChange) { c.Status = domain.Todo })
	ready = f.change(t, f.worker.ID, ready.ID, "clarity", func(c *domain.TaskChange) { c.SpecGeneration = ready.SpecGeneration })
	ready = f.change(t, f.founder.ID, ready.ID, "approve", func(c *domain.TaskChange) { c.SpecGeneration = ready.SpecGeneration })
	f.change(t, f.founder.ID, version.ID, "withdraw", nil)
	blocked := readCoordinated(t, f, ready.ID)
	if blocked.DependencyRevision <= ready.DependencyRevision || blocked.Readiness != nil || blocked.Clarity != nil || !slices.Equal(blocked.PendingDependencies, []string{version.ID}) {
		t.Fatal("withdrawal retained approval", blocked)
	}
}

func TestCoordinationClaimsAndManualPause(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	order := f.ready(t)
	stock := coordinationTask(t, f, order.ProjectID, "Confirm inventory")
	held, err := coordinate(t, f, order, stock.ID)
	if err != nil || held.Readiness != nil || held.Clarity != nil || held.SpecGeneration != order.SpecGeneration+1 {
		t.Fatal(held, err)
	}
	for _, kind := range []string{"approve", "clarity"} {
		actor := f.founder.ID
		if kind == "clarity" {
			actor = f.worker.ID
		}
		_, err = f.s.ChangeTask(ctx, actor, held.ID, domain.TaskChange{Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: held.Revision}, Kind: kind, Reason: "check", SpecGeneration: held.SpecGeneration})
		assertCode(t, err, domain.Prerequisite)
	}
	_, err = f.s.Claim(ctx, f.worker.ID, held.ID, domain.ClaimRequest{Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: held.Revision}, SpecGeneration: held.SpecGeneration, TokenHash: domain.Hash(domain.NewToken()), Provider: "codex"})
	assertCode(t, err, domain.Prerequisite)
	f.change(t, f.founder.ID, held.ID, "status", func(c *domain.TaskChange) { c.Status = domain.Paused })
	// Reaching Done through an authorized skip policy counts as acceptance too.
	stock = f.change(t, f.founder.ID, stock.ID, "assign", func(c *domain.TaskChange) { c.AgentID = f.worker.ID; c.Provider = "codex" })
	stock = f.change(t, f.founder.ID, stock.ID, "verification-policy", func(c *domain.TaskChange) { c.SkipVerification = new(true) })
	stock = f.change(t, f.worker.ID, stock.ID, "workspace", func(c *domain.TaskChange) { c.WorkspaceRef = "workspace_stock" })
	stock = f.change(t, f.founder.ID, stock.ID, "status", func(c *domain.TaskChange) { c.Status = domain.Todo })
	stock = f.change(t, f.worker.ID, stock.ID, "clarity", func(c *domain.TaskChange) { c.SpecGeneration = stock.SpecGeneration })
	stock = f.change(t, f.founder.ID, stock.ID, "approve", func(c *domain.TaskChange) { c.SpecGeneration = stock.SpecGeneration })
	out, err := f.s.Report(ctx, f.worker.ID, stock.ID, claimForVerificationPolicy(t, f, stock))
	if err != nil || out.Task.Status != domain.Done {
		t.Fatal(err, out.Task.Status)
	}
	check := readCoordinated(t, f, held.ID)
	if check.Status != domain.Paused || len(check.PendingDependencies) > 0 || check.Readiness != nil {
		t.Fatal("clearing prerequisites must preserve manual pause", check)
	}
}

func TestCoordinationGraphRejectsInvalidEdges(t *testing.T) {
	f := newFixture(t)
	start := f.ready(t)
	a := coordinationTask(t, f, start.ProjectID, "Prepare", start.ID)
	b := coordinationTask(t, f, start.ProjectID, "Dispatch", a.ID, start.ID)
	other := f.ready(t)
	for _, ids := range [][]string{{start.ID}, {a.ID}, {b.ID}, {other.ID}, {b.ID, b.ID}} {
		_, err := coordinate(t, f, start, ids...)
		assertCode(t, err, domain.Invalid)
	}
	_, err := coordinate(t, f, start, "task_missing")
	assertCode(t, err, domain.NotFound)
	if got := readCoordinated(t, f, start.ID); got.Coordination != nil || got.Revision != start.Revision || got.Readiness == nil {
		t.Fatal("rejected change altered source")
	}
	f.change(t, f.founder.ID, a.ID, "status", func(c *domain.TaskChange) { c.Status = domain.CancelledStatus })
	_, err = coordinate(t, f, start, a.ID)
	assertCode(t, err, domain.Invalid)
	got := readCoordinated(t, f, b.ID)
	if len(got.PendingDependencies) != 2 {
		t.Fatal("cancelled work satisfied a prerequisite")
	}
	changed, err := coordinate(t, f, got, start.ID)
	if err != nil || !slices.Equal(changed.PendingDependencies, []string{start.ID}) || changed.Coordination.OwnerID != f.other.ID {
		t.Fatal(err, changed)
	}
	list, err := f.s.Tasks(t.Context(), f.founder.ID, domain.ListQuery{DependsOn: a.ID})
	if err != nil || len(list.Items) != 0 {
		t.Fatal("stale edges", list, err)
	}
}

func TestCoordinationSerializesOppositeEdges(t *testing.T) {
	f := newFixture(t)
	a := f.ready(t)
	b := coordinationTask(t, f, a.ProjectID, "Parallel task")
	var wg sync.WaitGroup
	var errs [2]error
	for i, pair := range [][2]domain.Task{{a, b}, {b, a}} {
		wg.Go(func() { _, errs[i] = coordinate(t, f, pair[0], pair[1].ID) })
	}
	wg.Wait()
	if errs[0] == nil {
		assertCode(t, errs[1], domain.Invalid)
	} else {
		assertCode(t, errs[0], domain.Invalid)
		if errs[1] != nil {
			t.Fatal(errs[1])
		}
	}
}

func TestCoordinationSQL18Migration(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "private", "foundation.sqlite")
	old, err := database.Open(ctx, path, serverSchemas()[:17], 5)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = old.Exec(`INSERT INTO projects (id,data) VALUES ('old','{"id":"old"}');
INSERT INTO tasks (id,data,project_id,assignee_id,status,priority,archived)
 VALUES ('retained','{"id":"retained","status":"todo"}','old','','todo',2,0)`); err != nil {
		t.Fatal(err)
	}
	if err = old.Close(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		db, err := database.Open(ctx, path, serverSchemas(), 5)
		if err != nil {
			t.Fatal(err)
		}
		var data string
		var edges int
		if err = db.QueryRow(`SELECT data,(SELECT count(*) FROM task_dependencies) FROM tasks WHERE id='retained'`).Scan(&data, &edges); err != nil || edges != 0 || data != `{"id":"retained","status":"todo"}` {
			t.Fatal(err, data, edges)
		}
		if err = db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if old, err = database.Open(ctx, path, serverSchemas()[:17], 5); err == nil {
		old.Close()
		t.Fatal("SQL17 must refuse SQL18")
	}
}

func TestCoordinationAcceptanceUpdatesEachDirectWaiterOnceAcrossPages(t *testing.T) {
	f := newFixture(t)
	source := f.ready(t)
	out, err := f.s.Report(t.Context(), f.worker.ID, source.ID, claimForVerificationPolicy(t, f, source))
	if err != nil || out.Task.Status != domain.Completed {
		t.Fatal(err, out.Task.Status)
	}
	other := coordinationTask(t, f, source.ProjectID, "Independent inspection")
	var waiters []domain.Task
	for i := range 75 {
		ids := []string{source.ID}
		if i%2 != 0 {
			ids = append(ids, other.ID)
		}
		waiters = append(waiters, coordinationTask(t, f, source.ProjectID, "Fulfil an order", ids...))
	}
	indirect := coordinationTask(t, f, source.ProjectID, "Confirm receipt", waiters[0].ID)
	cursor := updateWatermark(t, f.s, f.other.ID)
	acceptPrerequisite(t, f, out.Task)
	updates := make(map[string]int)
	for _, u := range updateReplay(t, f.s, f.other.ID, cursor).Items {
		if u.Topic == "task" {
			updates[u.TaskID]++
		}
	}
	for i, waiter := range waiters {
		var want []string
		if i%2 != 0 {
			want = []string{other.ID}
		}
		now := readCoordinated(t, f, waiter.ID)
		if updates[now.ID] != 1 || now.Revision != waiter.Revision+1 ||
			now.DependencyRevision != now.Revision || !slices.Equal(now.PendingDependencies, want) {
			t.Fatalf("waiter %d had %d updates, revision %d and pending %v", i, updates[now.ID], now.Revision, now.PendingDependencies)
		}
	}
	if updates[indirect.ID] != 0 || readCoordinated(t, f, indirect.ID).Revision != indirect.Revision {
		t.Fatal("a prerequisite's acceptance touched an indirect waiter")
	}
}

func TestCoordinationOwnerSurvivesReassignmentWithoutGainingAuthority(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	project := f.ready(t).ProjectID
	req := domain.TaskRequest{Command: op(), ProjectID: project, Title: "Book a venue",
		Description: "Reserve the meeting room", AcceptanceCriteria: "Confirmation received",
		Coordination: &domain.TaskCoordination{OwnerID: f.worker.ID}}
	_, err := f.s.CreateTask(ctx, f.other.ID, req)
	assertCode(t, err, domain.Denied)
	req.Command, req.Coordination = op(), &domain.TaskCoordination{}
	task, err := f.s.CreateTask(ctx, f.other.ID, req)
	if err != nil || task.Coordination == nil || task.Coordination.OwnerID != f.other.ID {
		t.Fatal("proposer should own the outcome", task, err)
	}
	for _, assignee := range []string{f.founder.ID, f.worker.ID} {
		task = f.change(t, f.founder.ID, task.ID, "assign", func(c *domain.TaskChange) { c.AgentID = assignee })
		if task.Coordination == nil || task.Coordination.OwnerID != f.other.ID || task.AssigneeID != assignee {
			t.Fatal("reassignment lost the owner", task)
		}
	}
	_, err = f.s.ChangeTask(ctx, f.other.ID, task.ID, domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision},
		Kind:    "coordinate", Reason: "Transfer ownership", Coordination: &domain.TaskCoordination{OwnerID: f.worker.ID}})
	assertCode(t, err, domain.Denied)
}
