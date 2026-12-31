package work

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/foundation"
	"github.com/thtpark/fdn/internal/provider"
)

type delegateQueueFixture struct {
	t                     *testing.T
	store                 *foundation.Store
	lead, worker, founder domain.Agent
	project               domain.Project
	engine                *Engine
	decide                func(Launch) provider.Reply
	calls                 int
}

func newDelegateQueue(t *testing.T) *delegateQueueFixture {
	t.Helper()
	return newDelegateQueueWithClock(t, nil)
}

func newDelegateQueueWithClock(t *testing.T, clock func() time.Time) *delegateQueueFixture {
	t.Helper()
	ctx := t.Context()
	store, founder, lead, worker, makeEngine := newDelegateFixtureWithClock(t, clock)
	at := store.NowUnix()
	if _, err := store.HeartbeatWithHealth(ctx, worker.ID, &domain.WorkerHealth{
		Version: domain.WorkerHealthVersion, Sequence: 1, ObservedAt: at, Mode: "ai", Provider: "codex", PreferredProvider: "codex",
		Phase: "idle", PhaseStartedAt: at, Authentication: "authenticated", AuthenticationObservedAt: at, Problems: []domain.HealthProblem{},
	}); err != nil {
		t.Fatal(err)
	}
	p, err := store.CreateProject(ctx, founder.ID, domain.ProjectRequest{Command: domain.Command{OperationID: "deliver"}, Name: "Customer requests"})
	if err != nil {
		t.Fatal(err)
	}
	p, err = store.Delegate(ctx, founder.ID, p.ID, domain.GrantRequest{Command: domain.Command{OperationID: "appoint", ExpectedRevision: p.Revision}, AgentID: lead.ID})
	if err != nil {
		t.Fatal(err)
	}
	f := &delegateQueueFixture{t: t, store: store, lead: lead, worker: worker, founder: founder, project: p}
	f.engine = makeEngine(lead, scriptedWorkExecutor{reply: func(inv provider.Invocation) (provider.Reply, error) {
		f.calls++
		var l Launch
		_, raw, _ := cutPromptContext(inv.Prompt)
		if err := json.Unmarshal([]byte(raw), &l); err != nil {
			t.Fatal(err)
		}
		if inv.Coding || l.DelegateReviewVersion != 1 || l.Project.ID != p.ID {
			t.Fatalf("unexpected review %s", l.Phase)
		}
		if f.decide != nil {
			return f.decide(l), nil
		}
		if l.Phase == "task-readiness" {
			return provider.Reply{Outcome: "clear", Summary: "Ready to work."}, nil
		}
		if l.Phase != "task-triage" || len(l.CandidateAgents) != 1 || l.CandidateAgents[0].ID != worker.ID {
			t.Fatalf("unexpected candidates %s %+v", l.Phase, l.CandidateAgents)
		}
		return provider.Reply{Outcome: "reviewed", Summary: "Assign the next item.", Triage: &provider.TaskTriageChoice{Decision: "accept", AssigneeID: worker.ID}}, nil
	}})
	return f
}

func (f *delegateQueueFixture) add(status domain.Status, priority int, assignee string, recurring bool) domain.Task {
	f.t.Helper()
	req := domain.TaskRequest{Command: domain.Command{OperationID: domain.NewID("create")}, ProjectID: f.project.ID, Title: "Reconcile orders", Description: "Verify requested orders.", AcceptanceCriteria: "Every order is accounted for.", Priority: priority, Provider: "codex", Model: "fixture-model", Repetitive: recurring}
	if recurring {
		req.Recurrence = &domain.RecurrenceRule{Cadence: domain.CadenceDaily, Interval: 1, Timezone: "UTC", Hour: 9, FirstEligibleAt: time.Now().Unix(), MissedPolicy: domain.MissedPolicySkip}
	}
	task, err := f.store.CreateTask(f.t.Context(), f.founder.ID, req)
	if err != nil {
		f.t.Fatal(err)
	}
	if assignee != "" {
		task = f.change(task, domain.TaskChange{Kind: "assign", AgentID: assignee, Provider: task.Provider, Model: task.Model})
	}
	if status != domain.Draft {
		task = f.change(task, domain.TaskChange{Kind: "status", Status: status})
	}
	return task
}

func (f *delegateQueueFixture) change(task domain.Task, req domain.TaskChange) domain.Task {
	f.t.Helper()
	req.Command = domain.Command{OperationID: domain.NewID("change"), ExpectedRevision: task.Revision}
	req.Reason = "Update the next work item."
	updated, err := f.store.ChangeTask(f.t.Context(), f.founder.ID, task.ID, req)
	if err != nil {
		f.t.Fatal(err)
	}
	return updated
}

func (f *delegateQueueFixture) read(task domain.Task) domain.Task {
	f.t.Helper()
	updated, err := f.store.Task(f.t.Context(), f.founder.ID, task.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return updated
}

func (f *delegateQueueFixture) step(id string) time.Time {
	f.t.Helper()
	before := f.calls
	due := &workDeadline{}
	acted, got, err := f.engine.delegateStep(context.WithValue(f.t.Context(), workDeadlineContext{}, due), f.engine.Config, false, f.lead)
	if err != nil || acted != (id != "") || got != id || (f.calls > before) != acted || f.calls > before+1 {
		f.t.Fatalf("want %q, got %q, acted %v, calls %d, err %v", id, got, acted, f.calls-before, err)
	}
	return due.at
}

func TestDelegateRoutesUnassignedToDoAndPrioritizesDeferredWork(t *testing.T) {
	f := newDelegateQueue(t)
	low := f.add(domain.Backlogged, 1, "", false)
	high := f.add(domain.Backlogged, 4, f.worker.ID, false)
	todo := f.add(domain.Todo, 2, "", false)
	f.step(todo.ID)
	got := f.read(todo)
	if got.AssigneeID != f.worker.ID || got.Readiness != nil || got.Provider != todo.Provider || got.Model != todo.Model {
		t.Fatalf("assignment changed pins or approved: %+v", got)
	}
	f.step(todo.ID)
	if approval := f.read(todo).Readiness; approval == nil || approval.ActorID != f.lead.ID {
		t.Fatal("independent approval absent")
	}
	f.step("") // One worker with approved work already queued.
	f.change(f.read(todo), domain.TaskChange{Kind: "status", Status: domain.CancelledStatus})
	f.step(high.ID)
	if next := f.read(high); next.Status != domain.Todo || next.AssigneeID != f.worker.ID || next.Readiness != nil {
		t.Fatal("wrong promotion", next)
	}
	f.step(high.ID)
	f.step("")
	if f.read(low).Revision != low.Revision {
		t.Fatal("overfilled queue")
	}
}

func TestDelegateDeferralPersistsWithoutFeedbackLoop(t *testing.T) {
	f := newDelegateQueue(t)
	task := f.add(domain.Draft, 3, "", false)
	f.decide = func(l Launch) provider.Reply {
		return provider.Reply{Outcome: "reviewed", Summary: "Wait for the next delivery window.", Triage: &provider.TaskTriageChoice{Decision: "defer"}}
	}
	f.step(task.ID)
	initial := f.read(task)
	if initial.Status != domain.Backlogged {
		t.Fatal("not deferred")
	}
	now := f.engine.Now()
	wake := f.step("")
	if wake.Before(now.Add(11 * time.Hour)) {
		t.Fatalf("expected scheduled revisit, got %v", wake)
	}
	f.engine = New(f.engine.Config, "", f.engine.Client, f.engine.State, f.engine.Executor)
	f.step("") // New engine, same local state.
	f.engine.Now = func() time.Time { return wake.Add(time.Second) }
	f.step(task.ID)
	f.step("")
	if after := f.read(task); after.Revision != initial.Revision || after.DiscussionGeneration != initial.DiscussionGeneration {
		t.Fatal("unchanged deferral generated feedback", after)
	}
	if _, err := f.store.CreateEntry(t.Context(), f.founder.ID, task.ID, domain.EntryRequest{Command: domain.Command{OperationID: "new-info"}, Kind: "comment", Body: "The next delivery window has opened."}); err != nil {
		t.Fatal(err)
	}
	f.decide = nil
	f.step(task.ID)
	if f.read(task).Status != domain.Todo {
		t.Fatal("new evidence did not wake triage")
	}
}

func TestDelegateRenewsStaleReadinessAndHonorsRecurringGuards(t *testing.T) {
	f := newDelegateQueue(t)
	own := f.add(domain.Todo, 4, f.lead.ID, false)
	active := f.add(domain.Todo, 2, f.worker.ID, true)
	paused := f.add(domain.Todo, 4, f.worker.ID, true)
	rule := *paused.Recurrence
	rule.Paused, rule.Revision = true, 0
	f.change(paused, domain.TaskChange{Kind: "recurrence", Recurrence: &rule})
	f.step(active.ID)
	approved := f.read(active)
	if !currentReadiness(approved, f.project) {
		t.Fatal("missing first approval")
	}
	f.step("")
	body := "New project scope."
	next, err := f.store.ChangeProject(t.Context(), f.founder.ID, f.project.ID, domain.ProjectChange{Command: domain.Command{OperationID: "epoch", ExpectedRevision: f.project.Revision}, Description: &body, Reason: "Update scope."})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.store.ChangeTask(t.Context(), f.lead.ID, active.ID, domain.TaskChange{Command: domain.Command{OperationID: "stale", ExpectedRevision: approved.Revision}, Kind: "approve", SpecGeneration: approved.SpecGeneration, ProjectEpoch: f.project.Epoch, Reason: "Review from old project."})
	if err == nil || domain.AsFault(err).Code != domain.Conflict {
		t.Fatal("stale project accepted", err)
	}
	f.step(active.ID)
	if got := f.read(active); !currentReadiness(got, next) || got.Readiness.ActorID != f.lead.ID || got.ActiveRun != nil {
		t.Fatal("approval not renewed", got)
	}
	f.step("")
	if f.read(own).Readiness != nil || f.read(paused).Readiness != nil {
		t.Fatal("self approval or paused schedule")
	}
}

func TestDelegateBacklogRequiresIndependentCapacity(t *testing.T) {
	me := domain.Agent{ID: "lead", Active: true, Mode: "ai"}
	roster := []domain.Agent{me, {ID: "founder", Active: true, Founder: true, Mode: "ai"}, {ID: "paused", Active: true, Mode: "manual"}, {ID: "stale", Active: true, Mode: "ai", Status: &domain.AgentTextStatus{Stale: true}}, {ID: "busy", Active: true, Mode: "ai", Status: &domain.AgentTextStatus{State: "working"}}, {ID: "no-status", Active: true, Mode: "ai"}, {ID: "full", Active: true, Mode: "ai", Status: &domain.AgentTextStatus{State: "idle"}}, {ID: "worker", Active: true, Mode: "ai", Status: &domain.AgentTextStatus{State: "idle"}}}
	load := map[string]delegateLoad{"full": {queued: 1}}
	task := domain.Task{Status: domain.Backlogged}
	workers := triageWorkers(roster, me, domain.Project{}, task, load)
	if len(workers) != 1 || workers[0].ID != "worker" {
		t.Fatal("wrong candidates", workers)
	}
	launch := Launch{Phase: "task-triage", DelegateReviewVersion: 1, AgentID: me.ID, Task: &task, CandidateAgents: workers}
	for _, id := range []string{"lead", "founder", "foreign", "worker"} {
		reply := provider.Reply{Outcome: "reviewed", Triage: &provider.TaskTriageChoice{Decision: "accept", AssigneeID: id}}
		if err := validateTextPhase(launch, reply); (err == nil) != (id == "worker") {
			t.Fatal("unsafe routing", id, err)
		}
	}
	task.AssigneeID = "busy"
	if len(triageWorkers(roster, me, domain.Project{}, task, load)) != 0 {
		t.Fatal("stole an existing assignment")
	}
	for _, tcase := range []domain.Task{{Repetitive: true}, {Repetitive: true, Recurrence: &domain.RecurrenceRule{ReconcileRequired: true}}, {UnsafeRetry: true}, {ManagementKey: "active"}, {Waiting: &domain.Waiting{Kind: "direction"}}, {ActiveRun: &domain.ActiveRun{}}} {
		tcase.Description, tcase.AcceptanceCriteria = "Do the work.", "Check the work."
		if delegateReviewable(tcase) {
			t.Fatal("held task was eligible", tcase)
		}
	}
}

func TestDelegatePullAfterFreshIdleReport(t *testing.T) {
	load := delegateLoad{queued: 2, latest: 200}
	status := &domain.AgentTextStatus{State: "idle", ObservedAt: 200 + domain.HealthReportSeconds}
	if load.canPull(status) {
		t.Fatal("queued new backlog before observing the existing assignment")
	}
	status.ObservedAt++
	if !load.canPull(status) {
		t.Fatal("local task hold starved other work")
	}
	status.Stale = true
	if load.canPull(status) {
		t.Fatal("stale heartbeat was treated as capacity")
	}
	status.Stale = false
	load.running = true
	if load.canPull(status) {
		t.Fatal("active run was ignored")
	}
}

func TestDelegateReviewSkipsOversizedDiscussion(t *testing.T) {
	f := newDelegateQueue(t)
	held := f.add(domain.Todo, 4, f.worker.ID, false)
	next := f.add(domain.Todo, 1, f.worker.ID, false)
	for range 5 {
		if _, err := f.store.CreateEntry(t.Context(), f.founder.ID, held.ID, domain.EntryRequest{
			Command: domain.Command{OperationID: domain.NewID("op")}, Kind: "comment", Body: strings.Repeat("d", 60000),
		}); err != nil {
			t.Fatal(err)
		}
	}
	f.step(next.ID)
	if f.read(held).Readiness != nil || !currentReadiness(f.read(next), f.project) {
		t.Fatal("one oversized context stalled independent reviews")
	}
}

func TestDelegateReviewsUseOwnPlanningSelection(t *testing.T) {
	f := newPushFixture(t)
	c := f.engine.Config
	c.Provider, c.Model, c.PlanningModel = "codex", "default", "planner"
	exec := &selectionExecutor{models: []string{"default", "planner", "pinned"}}
	f.engine.Executor = exec
	task := &domain.Task{Provider: "copilot", Model: "pinned"}
	for _, phase := range []string{"task-triage", "task-readiness", domain.ExecutionRun} {
		health, model, err := f.engine.selected(t.Context(), c, Launch{Phase: phase, Task: task, DelegateReviewVersion: 1})
		want, name := "planner", "codex"
		if phase == domain.ExecutionRun {
			want, name = "pinned", "copilot"
		}
		if err != nil || model != want || health.Provider != name || task.Provider != "copilot" || task.Model != "pinned" {
			t.Fatalf("%s used %s/%s, error %v", phase, health.Provider, model, err)
		}
	}
}

func TestDelegateDoesNotRaceNamedInitialSignoff(t *testing.T) {
	f := newDelegateQueue(t)
	task := f.add(domain.Todo, 4, f.worker.ID, false)
	task = f.change(task, domain.TaskChange{Kind: "policy", Policy: &domain.ApprovalPolicy{
		RequiredActors:       []string{f.founder.ID, f.lead.ID},
		IndependentReadiness: true, IndependentVerification: true,
	}})
	now := time.Unix(task.UpdatedAt, 0)
	f.engine.Now = func() time.Time { return now }
	// While the named requester and assignee are refining the initial spec,
	// another task can move ahead. A pending signoff cannot stall the queue.
	other := f.add(domain.Todo, 2, f.worker.ID, true)
	f.step(other.ID)
	due := f.step("")
	if due.IsZero() || !due.After(now) || f.read(task).Readiness != nil {
		t.Fatal("initial review was not deferred", due)
	}
	now = due.Add(time.Second)
	f.step(task.ID)
	if !currentReadiness(f.read(task), f.project) {
		t.Fatal("unattended eligible signoff never returned to the delegate")
	}
}

func TestNamedApprovalDuringPreparationAvoidsRedundantReview(t *testing.T) {
	f := newDelegateQueue(t)
	task := f.add(domain.Todo, 4, f.worker.ID, false)
	task = f.change(task, domain.TaskChange{Kind: "policy", Policy: &domain.ApprovalPolicy{
		RequiredActors:       []string{f.founder.ID, f.lead.ID},
		IndependentReadiness: true, IndependentVerification: true,
	}})
	due := f.step("")
	task = f.change(task, domain.TaskChange{Kind: "approve", SpecGeneration: task.SpecGeneration})
	f.engine.Now = func() time.Time { return due.Add(time.Second) }
	f.step("")
	if f.calls != 0 || f.read(task).Readiness.ActorID != f.founder.ID {
		t.Fatal("delegate superseded the named approver")
	}
}
