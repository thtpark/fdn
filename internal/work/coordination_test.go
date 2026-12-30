package work

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
)

func completedPackingTask(t *testing.T, f *delegateQueueFixture) domain.Task {
	t.Helper()
	pack := f.add(domain.Todo, 2, f.worker.ID, false)
	change := func(req domain.TaskChange) {
		t.Helper()
		req.Command = domain.Command{OperationID: domain.NewID("packing"), ExpectedRevision: pack.Revision}
		req.Reason = "Prepare shipment"
		var err error
		pack, err = f.store.ChangeTask(t.Context(), f.worker.ID, pack.ID, req)
		if err != nil {
			t.Fatal(err)
		}
	}
	change(domain.TaskChange{Kind: "workspace", WorkspaceRef: "workspace_packing"})
	change(domain.TaskChange{Kind: "clarity", SpecGeneration: pack.SpecGeneration})
	f.step(pack.ID)
	pack = f.read(pack)
	token := domain.NewToken()
	run, err := f.store.Claim(t.Context(), f.worker.ID, pack.ID, domain.ClaimRequest{
		Command:        domain.Command{OperationID: "claim-packing", ExpectedRevision: pack.Revision},
		SpecGeneration: pack.SpecGeneration, TokenHash: domain.Hash(token), Provider: pack.Provider, Model: pack.Model,
	})
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := f.store.Report(t.Context(), f.worker.ID, pack.ID, domain.ReportRequest{
		Command: domain.Command{OperationID: "report-packing"}, RunID: run.ID, Token: token, SpecGeneration: pack.SpecGeneration,
		Outcome: "completed", Summary: "Parcel packed", Evidence: []string{"Parcel weight verified."},
	})
	if err != nil || outcome.Task.Status != domain.Completed {
		t.Fatal(outcome.Task.Status, err)
	}
	return outcome.Task
}

// The packing task is complete but awaits inspection. A delegate attaches
// it to dispatch and can still route unrelated work. Only acceptance wakes
// dispatch, which still needs its own independent readiness decision.
func TestDelegateWaitsForAcceptedOutcomeAndRevisitsImmediately(t *testing.T) {
	f := newDelegateQueue(t)
	now := time.Now()
	f.store.SetClock(func() time.Time { return now })
	pack := completedPackingTask(t, f)
	dispatch := f.add(domain.Backlogged, 4, f.worker.ID, false)
	dispatch = f.change(dispatch, domain.TaskChange{Kind: "coordinate", Coordination: &domain.TaskCoordination{
		OwnerID: f.founder.ID, EscalateAfterMinutes: 45, EscalateTo: f.lead.ID,
	}})
	f.decide = func(l Launch) provider.Reply {
		w := l.CandidateWorkload[f.worker.ID]
		if l.Task.ID != dispatch.ID || len(l.DependencyCandidates) != 1 || l.DependencyCandidates[0].ID != pack.ID || !w.CanPull || w.AwaitingVerification != 1 || w.Running {
			t.Fatal("incorrect routing context", l.DependencyCandidates, l.CandidateWorkload)
		}
		return provider.Reply{Outcome: "reviewed", Summary: "Dispatch needs an accepted parcel.", Triage: &provider.TaskTriageChoice{Decision: "defer", DependsOn: []string{pack.ID}}}
	}
	f.step(dispatch.ID)
	wait := f.read(dispatch)
	if wait.Status != domain.Backlogged || wait.Revision != dispatch.Revision+1 || wait.Coordination == nil || wait.Coordination.OwnerID != f.founder.ID ||
		wait.Coordination.EscalateAfterMinutes != 45 || wait.Coordination.EscalateTo != f.lead.ID || !slices.Equal(wait.PendingDependencies, []string{pack.ID}) {
		t.Fatal("expected a single additive change preserving policy", wait)
	}
	f.decide = nil
	f.step("")
	// Even if a previous deferral is retained for the held revision, the
	// server event will reference a new revision once the dependency clears.
	stale := backlogDeferral{Revision: wait.Revision, Epoch: f.project.Epoch, RevisitAt: f.engine.Now().Add(12 * time.Hour).Unix()}
	if err := f.engine.State.Put(t.Context(), "backlog-deferral:"+dispatch.ID, stale); err != nil {
		t.Fatal(err)
	}
	other := f.add(domain.Todo, 1, f.worker.ID, false)
	f.step(other.ID)
	f.change(f.read(other), domain.TaskChange{Kind: "status", Status: domain.CancelledStatus})
	f.step("")
	accept := domain.TaskChange{Kind: "verify", Decision: "accept", SpecGeneration: pack.SpecGeneration, ResultGeneration: pack.ResultGeneration}
	accepted := f.change(pack, accept)
	resumed := f.read(dispatch)
	if len(resumed.PendingDependencies) != 0 || resumed.Revision <= wait.Revision || resumed.Status != domain.Backlogged || resumed.Readiness != nil {
		t.Fatal("the event should wake the delegate, without approving or moving work", resumed)
	}
	f.step(dispatch.ID)
	if task := f.read(dispatch); task.Status != domain.Todo || task.Coordination.OwnerID != f.founder.ID || task.Readiness != nil {
		t.Fatal("activation changed accountability or readiness", task)
	}
	// The dependency can reopen and resolve before the next scan, with no
	// change to the specification, discussion or even the wall-clock second.
	f.step(dispatch.ID)
	approved := f.read(dispatch)
	if approved.Readiness == nil {
		t.Fatal("expected initial approval")
	}
	reopened := f.change(accepted, domain.TaskChange{Kind: "withdraw"})
	if tsk := f.read(dispatch); tsk.Readiness != nil || len(tsk.PendingDependencies) != 1 {
		t.Fatal("stale readiness survived prerequisite withdrawal", tsk)
	}
	f.change(reopened, accept)
	again := f.read(dispatch)
	if again.SpecGeneration != approved.SpecGeneration || again.CoordinationSince != approved.CoordinationSince ||
		again.DependencyRevision <= approved.DependencyRevision || again.Readiness != nil {
		t.Fatal("wait transition should invalidate the old review only", again)
	}
	f.step(dispatch.ID)
	renewed := f.read(dispatch)
	if renewed.Readiness == nil || renewed.Readiness.OperationID == approved.Readiness.OperationID {
		t.Fatal("delegate did not renew independent review after prerequisite reacceptance")
	}
	// Direct withdrawal is not a dependency transition or a fresh invitation.
	f.change(renewed, domain.TaskChange{Kind: "withdraw"})
	f.step("")
}

func TestDependencyWaitSkipsPreparationAndApprovalWithoutHoldingOtherTasks(t *testing.T) {
	f := newDelegateQueue(t)
	prior := f.add(domain.Todo, 2, f.worker.ID, false)
	f.change(prior, domain.TaskChange{Kind: "status", Status: domain.Paused})
	wait := f.add(domain.Todo, 4, f.worker.ID, false)
	wait = f.change(wait, domain.TaskChange{Kind: "coordinate", Coordination: &domain.TaskCoordination{DependsOn: []string{prior.ID}}})
	if acted, err := f.engine.prepare(t.Context(), f.engine.Config, wait, false); acted || err == nil || domain.AsFault(err).Code != domain.Prerequisite || f.calls != 0 {
		t.Fatal("worker should not invoke a provider", acted, err, f.calls)
	}
	f.step("")
	next := f.add(domain.Backlogged, 1, "", false)
	f.decide = func(l Launch) provider.Reply {
		w := l.CandidateWorkload[f.worker.ID]
		if !w.CanPull || w.ReadyToDo != 0 || w.DependencyWaitsToDo != 1 || w.Paused != 1 || w.Running {
			t.Fatal("miscounted task waits", w)
		}
		return provider.Reply{Outcome: "reviewed", Summary: "Proceed with independent order.", Triage: &provider.TaskTriageChoice{Decision: "accept", AssigneeID: f.worker.ID}}
	}
	f.step(next.ID)
	if f.read(wait).Readiness != nil || f.read(wait).Revision != wait.Revision {
		t.Fatal("approved or changed waiting work")
	}
}

func TestDelegateDependencyCandidatesAreBoundedAndScoped(t *testing.T) {
	p := domain.Project{ID: "project"}
	task := domain.Task{ID: "self", ProjectID: p.ID, Status: domain.Draft, Description: "Track an order", AcceptanceCriteria: "Customer received order",
		Coordination: &domain.TaskCoordination{OwnerID: "owner", DependsOn: []string{"confirmed"}}}
	board := delegateBoard{load: map[string]delegateLoad{}, recent: map[string][]dependencyCandidate{}}
	tasks := []domain.Task{
		{ID: "cycle", ProjectID: p.ID, Status: domain.Todo, UpdatedAt: 499, PendingDependencies: []string{task.ID}},
		{ID: "outside", ProjectID: "different", Status: domain.Todo, UpdatedAt: 500},
		{ID: "archived", ProjectID: p.ID, Status: domain.Todo, UpdatedAt: 501, ArchivedAt: 1},
		{ID: "template", ProjectID: p.ID, Status: domain.Todo, UpdatedAt: 502, Repetitive: true},
	}
	for i := range 48 {
		tasks = append(tasks, domain.Task{ID: fmt.Sprintf("task_%d", i), ProjectID: p.ID, Status: domain.Todo, UpdatedAt: int64(i)})
	}
	board.observe(p, tasks, domain.Todo)
	launch := Launch{Phase: "task-triage", DelegateReviewVersion: 1, Project: &p, Task: &task, CandidateAgents: []domain.Agent{{ID: "member"}}}
	board.populate(&launch)
	if len(launch.DependencyCandidates) != maxDependencyCandidates || launch.DependencyCandidates[0].ID != "task_47" {
		t.Fatal(launch.DependencyCandidates)
	}
	choice := provider.Reply{Outcome: "reviewed", Summary: "Wait for the supplied prerequisite.", Triage: &provider.TaskTriageChoice{Decision: "defer"}}
	for _, ids := range [][]string{{"self"}, {"confirmed"}, {"cycle"}, {"outside"}, {"archived"}, {"template"}, {"task_47", "task_47"}, {"task_0"}} {
		choice.Triage.DependsOn = ids
		if validateTextPhase(launch, choice) == nil {
			t.Fatal("accepted unbound prerequisites", ids)
		}
	}
	choice.Triage.DependsOn = []string{"task_47"}
	if err := validateTextPhase(launch, choice); err != nil {
		t.Fatal(err)
	}
	policy, err := launch.deferOn(choice.Triage.DependsOn)
	if err != nil || policy.OwnerID != "owner" || !slices.Equal(policy.DependsOn, []string{"confirmed", "task_47"}) || len(task.Coordination.DependsOn) != 1 {
		t.Fatal("replacement lost policy or mutated launch", policy, err)
	}
	choice.Triage.Decision = "accept"
	choice.Triage.AssigneeID = "member"
	if validateTextPhase(launch, choice) == nil {
		t.Fatal("allowed assignment combined with dependency defer")
	}
	choice.Triage.Decision = "defer"
	choice.Triage.AssigneeID = ""
	launch.DelegateReviewVersion = 0
	if validateTextPhase(launch, choice) == nil {
		t.Fatal("legacy launch granted new operation")
	}
}

func TestDependencyWaitBlocksRecoveryEvenWithRetainedReadiness(t *testing.T) {
	e := &Engine{Now: time.Now}
	task := domain.Task{
		Status: domain.Paused, LastRunID: "run_held", UnsafeRetry: true,
		Readiness: &domain.Approval{}, Waiting: &domain.Waiting{Kind: "retry"},
		PendingDependencies: []string{"task_required"},
	}
	if err := e.scheduledRecoveryEligibility(t.Context(), task); err == nil || domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatal("admitted recovery while a prerequisite was open", err)
	}
	task.PendingDependencies = nil
	if err := e.scheduledRecoveryEligibility(t.Context(), task); err != nil {
		t.Fatal("resolved prerequisite still blocked recovery review", err)
	}
}

func TestDelegateWorkloadCountsVerifierSeparatelyFromAssignee(t *testing.T) {
	p := domain.Project{ID: "project"}
	board := delegateBoard{load: map[string]delegateLoad{}, recent: map[string][]dependencyCandidate{}}
	task := domain.Task{
		ID: "inspection", ProjectID: p.ID, Status: domain.Completed, AssigneeID: "packer",
		ActiveRun: &domain.ActiveRun{Kind: domain.VerificationRun, AgentID: "inspector"},
	}
	board.observe(p, []domain.Task{task}, domain.Completed)
	idle := &domain.AgentTextStatus{State: "idle"}
	launch := Launch{CandidateAgents: []domain.Agent{{ID: "packer", Status: idle}, {ID: "inspector", Status: idle}}}
	board.populate(&launch)
	packer := launch.CandidateWorkload["packer"]
	reviewer := launch.CandidateWorkload["inspector"]
	if !packer.CanPull || packer.AwaitingVerification != 1 || packer.Running || reviewer.CanPull || !reviewer.Running {
		t.Fatal("a live review claim must take precedence over an older idle observation", launch.CandidateWorkload)
	}
}

// The task can lose its prerequisite while the worker is reviewing the
// instructions or replaying a prepared reply, even in the same clock tick.
func TestDependencyWaitRetiresStalePreflight(t *testing.T) {
	f := newDelegateQueue(t)
	now := time.Now()
	f.store.SetClock(func() time.Time { return now })
	pack := completedPackingTask(t, f)
	accept := domain.TaskChange{Kind: "verify", Decision: "accept", SpecGeneration: pack.SpecGeneration, ResultGeneration: pack.ResultGeneration}
	pack = f.change(pack, accept)
	task := f.add(domain.Todo, 2, f.lead.ID, false)
	task = f.change(task, domain.TaskChange{Kind: "coordinate", Coordination: &domain.TaskCoordination{DependsOn: []string{pack.ID}}})
	task = f.change(task, domain.TaskChange{Kind: "approve", SpecGeneration: task.SpecGeneration})
	launch := Launch{Phase: "preflight", AgentID: f.lead.ID, Project: &f.project, Task: &task}
	reply := provider.Reply{Outcome: "clear", Summary: "Ready for dispatch."}
	pack = f.change(pack, domain.TaskChange{Kind: "withdraw"})
	for _, state := range []string{"reply-prepared", "applying"} {
		if state == "applying" {
			f.change(pack, accept)
		}
		before := f.read(task)
		j := local.Journal{ID: domain.NewID("invocation"), Kind: launch.Phase, State: state, TaskID: task.ID}
		err := f.engine.applyText(t.Context(), &j, launch, reply)
		if err == nil || domain.AsFault(err).Code != domain.Conflict || j.State != "stale" {
			t.Errorf("%s review should retire as stale, got %s with %v", state, j.State, err)
		}
		if current := f.read(task); current.Revision != before.Revision || current.Clarity != nil {
			t.Fatal("stale review modified the task", current)
		}
	}
	if pending, err := f.engine.State.Journals(t.Context(), true); err != nil || len(pending) != 0 {
		t.Fatal("a stale preflight must not hold the worker slot", pending, err)
	}
}
