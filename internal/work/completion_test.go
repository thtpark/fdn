package work

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/provider"
	"github.com/thtpark/fdn/internal/testidentity"
)

func inspectionRequest() *domain.SupportRequest {
	return &domain.SupportRequest{Capability: "Distance measurement", Outcome: "Measure the sample", AcceptanceCriteria: "Return the measured length with units."}
}

func TestSupportScopeAndCapabilityCandidates(t *testing.T) {
	owner := domain.Task{ID: "job", AssigneeID: "owner", Coordination: &domain.TaskCoordination{OwnerID: "owner"}, CompletionMode: domain.CompletionFinishIt}
	l := Launch{Phase: domain.ExecutionRun, AgentID: "owner", Task: &owner}
	r := provider.Reply{Outcome: "support", Summary: "Sample prepared.", SupportRequest: inspectionRequest()}
	if !l.validCompletion(r) {
		t.Fatal("owner cannot request support")
	}
	for _, phase := range []string{domain.VerificationRun, domain.RecoveryRun, "scope", "task-triage", "preflight"} {
		outside := l
		outside.Phase = phase
		if outside.validCompletion(r) {
			t.Fatal("support escaped into", phase)
		}
	}
	owner.Coordination.DependsOn = make([]string, domain.MaxTaskDependencies)
	if l.validCompletion(r) {
		t.Fatal("support allowed at the task dependency limit")
	}
	owner.Coordination.DependsOn = nil
	owner.AssigneeID = "other"
	if l.validCompletion(r) {
		t.Fatal("assignee and owner must match")
	}
	child := domain.Task{ID: "check", Priority: domain.RankP1, SupportFor: &domain.SupportLink{TaskID: "job", Capability: "distance measurement", OwnerID: "owner"}}
	project := domain.Project{SupportRoutes: []domain.SupportRoute{{Capability: "Distance measurement", AgentIDs: []string{"owner", "helper", "lead", "offline"}}}}
	var agents []domain.Agent
	for _, id := range []string{"unqualified", "owner", "helper", "lead", "offline"} {
		agents = append(agents, domain.Agent{ID: id, Active: true, Mode: "ai"})
	}
	agents[4].Status = &domain.AgentTextStatus{Stale: true}
	candidates := triageWorkers(agents, agents[3], project, child, nil)
	if len(candidates) != 1 || candidates[0].ID != "helper" {
		t.Fatal("wrong support pool", candidates)
	}
	launch := Launch{Phase: "task-triage", DelegateReviewVersion: 1, Task: &child, Project: &project, AgentID: "lead", CandidateAgents: agents}
	choice := &provider.TaskTriageChoice{Decision: "accept", AssigneeID: "helper"}
	reply := provider.Reply{Outcome: "reviewed", Summary: "Qualified helper available", Triage: choice}
	if err := validateTextPhase(launch, reply); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"owner", "unqualified", "lead"} {
		choice.AssigneeID = id
		if err := validateTextPhase(launch, reply); err == nil {
			t.Fatal("out-of-pool recorded choice applied", id)
		}
	}
	choice.AssigneeID = "helper"
	choice.Priority = domain.RankP4
	if err := validateTextPhase(launch, reply); err == nil {
		t.Fatal("triage changed inherited priority")
	}
}

func TestFinishItDelegatedSupportSurvivesLostReceiptAndWakesOwner(t *testing.T) {
	ctx := t.Context()
	store, founder, lead, owner, makeEngine := newDelegateFixture(t)
	helper, err := testidentity.Register(ctx, store, founder.ID, "Inspector", 4103)
	if err != nil {
		t.Fatal(err)
	}
	project, err := store.Project(ctx, founder.ID, domain.FoundationProjectID)
	if err != nil {
		t.Fatal(err)
	}
	routes := []domain.SupportRoute{{Capability: inspectionRequest().Capability, AgentIDs: []string{owner.ID, helper.ID}}}
	project, err = store.ChangeProject(ctx, lead.ID, project.ID, domain.ProjectChange{
		Command: domain.Command{OperationID: "set-routes", ExpectedRevision: project.Revision}, Reason: "Route measurements for review.", SupportRoutes: &routes,
	})
	if err != nil {
		t.Fatal(err)
	}
	f := &delegateQueueFixture{t: t, store: store, founder: founder, lead: lead, worker: helper, project: project}
	decode := func(inv provider.Invocation) Launch {
		t.Helper()
		_, raw, _ := cutPromptContext(inv.Prompt)
		var l Launch
		if err := json.Unmarshal([]byte(raw), &l); err != nil {
			t.Fatal(err)
		}
		return l
	}
	f.engine = makeEngine(lead, scriptedWorkExecutor{reply: func(inv provider.Invocation) (provider.Reply, error) {
		f.calls++
		l := decode(inv)
		switch l.Phase {
		case "task-readiness":
			return provider.Reply{Outcome: "clear", Summary: "Approved scope and criteria."}, nil
		case "task-triage":
			if len(l.CandidateAgents) != 1 || l.CandidateAgents[0].ID != helper.ID || l.Task.SupportFor == nil || l.Task.Priority != domain.RankP1 {
				t.Fatal("invalid routing proposal", l.CandidateAgents, l.Task)
			}
			return provider.Reply{Outcome: "reviewed", Summary: "Assign the capable helper.", Triage: &provider.TaskTriageChoice{Decision: "accept", AssigneeID: helper.ID}}, nil
		case domain.VerificationRun:
			return provider.Reply{Outcome: "reviewed", Decision: "accept", Summary: "Independent check passed.", Evidence: []string{"Measurements agree."}}, nil
		}
		t.Fatal("unexpected delegate phase", l.Phase)
		return provider.Reply{}, nil
	}})
	parent := f.add(domain.Todo, domain.RankP1, owner.ID, false)
	parent = f.change(parent, domain.TaskChange{Kind: "completion-mode", CompletionMode: domain.CompletionFinishIt})
	f.step(parent.ID)
	calls := 0
	worker := makeEngine(owner, scriptedWorkExecutor{reply: func(inv provider.Invocation) (provider.Reply, error) {
		l := decode(inv)
		if l.Phase == "preflight" {
			return provider.Reply{Outcome: "clear", Summary: "Scope remains current."}, nil
		}
		if l.Phase != domain.ExecutionRun || !inv.Coding || !inv.AllowSupport || l.SystemCapabilities == nil || !strings.Contains(inv.Prompt, "support_request=") {
			t.Fatal("wrong owner context", l.Phase)
		}
		calls++
		if calls == 1 {
			return provider.Reply{Outcome: "support", Summary: "Sample prepared.", SupportRequest: inspectionRequest()}, nil
		}
		if l.Continuation == nil || l.Continuation.Outcome != "support" || len(l.Task.SupportRequests) != 1 || !strings.Contains(l.Task.SupportRequests[0].Evidence, "83 mm") {
			t.Fatal("missing prior results", l.Continuation, l.Task.SupportRequests)
		}
		return provider.Reply{Outcome: "completed", Summary: "Measurement incorporated.", Evidence: []string{"Sample meets tolerance."}}, nil
	}})
	// Lose the owner's first acknowledgement after the transaction commits.
	transport := worker.Client.HTTP.Transport
	dropped := false
	worker.Client.HTTP.Transport = pushRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		response, err := transport.RoundTrip(req)
		if err == nil && req.URL.Path == api.Path("tasks", parent.ID, "report") && !dropped && response.StatusCode == 200 {
			dropped = true
			response.Body.Close()
			return nil, errors.New("test lost receipt")
		}
		return response, err
	})
	prepare := func(engine *Engine, task domain.Task) error {
		t.Helper()
		acted, err := engine.prepare(ctx, engine.Config, f.read(task), false)
		if err == nil && !acted {
			t.Fatal("task did not advance", task.ID)
		}
		return err
	}
	if err := prepare(worker, parent); err != nil {
		t.Fatal(err)
	}
	if err := prepare(worker, parent); err == nil || !dropped {
		t.Fatal("missing lost support receipt", err)
	}
	worker.Client.HTTP.Transport = transport
	if acted, err := worker.reconcile(ctx, false); err != nil || !acted || calls != 1 {
		t.Fatal("support replay invoked the provider", err, calls)
	}
	waiting := f.read(parent)
	if waiting.ActiveRun != nil || len(waiting.SupportRequests) != 1 || waiting.AssigneeID != owner.ID || !slices.Equal(waiting.PendingDependencies, []string{waiting.SupportRequests[0].TaskID}) {
		t.Fatal("parent did not yield to support", waiting)
	}
	child := f.read(domain.Task{ID: waiting.SupportRequests[0].TaskID})
	if err := prepare(worker, parent); err == nil || calls != 1 {
		t.Fatal("pending support failed to gate execution")
	}
	// The P1 support draft must precede the lower priority readiness review.
	f.add(domain.Todo, domain.RankP4, helper.ID, false)
	f.step(child.ID)
	f.step(child.ID)
	supporter := makeEngine(helper, scriptedWorkExecutor{reply: func(inv provider.Invocation) (provider.Reply, error) {
		l := decode(inv)
		if l.Phase == "preflight" {
			return provider.Reply{Outcome: "clear", Summary: "Scope confirmed."}, nil
		}
		if l.Phase != domain.ExecutionRun || inv.AllowSupport || l.Task.SupportFor == nil || l.Task.SupportFor.TaskID != parent.ID {
			t.Fatal("incorrect support execution context")
		}
		return provider.Reply{Outcome: "completed", Summary: "Measured.", Evidence: []string{"83 mm"}}, nil
	}})
	for range 2 {
		if err := prepare(supporter, child); err != nil {
			t.Fatal(err)
		}
	}
	if err := prepare(worker, parent); err == nil {
		t.Fatal("unverified support unblocked parent")
	}
	if err := f.engine.verify(ctx, f.engine.Config, lead, f.read(child), false); err != nil {
		t.Fatal(err)
	}
	resumed := f.read(parent)
	if len(resumed.PendingDependencies) != 0 || resumed.SupportRequests[0].Status != domain.Done {
		t.Fatal("accepted support did not wake the owner", resumed)
	}
	if resumed.Readiness == nil {
		f.step(parent.ID)
	}
	for range 2 {
		if err := prepare(worker, parent); err != nil {
			t.Fatal(err)
		}
	}
	complete := f.read(parent)
	if complete.Status != domain.Completed || complete.AssigneeID != owner.ID || calls != 2 {
		t.Fatal("owner did not resume exactly once", complete.Status, calls)
	}
}

func TestReviewOnlyClaimsAndReportsEvidenceWithoutAWorkspace(t *testing.T) {
	ctx := t.Context()
	store, founder, lead, worker, makeEngine := newDelegateFixture(t)
	project, err := store.Project(ctx, founder.ID, domain.FoundationProjectID)
	if err != nil {
		t.Fatal(err)
	}
	f := &delegateQueueFixture{t: t, store: store, founder: founder, lead: lead, worker: worker, project: project}
	task := f.add(domain.Todo, domain.RankP2, worker.ID, false)
	task = f.change(task, domain.TaskChange{Kind: "completion-mode", CompletionMode: domain.CompletionReviewOnly})
	task = f.change(task, domain.TaskChange{Kind: "approve", SpecGeneration: task.SpecGeneration})
	calls := 0
	engine := makeEngine(worker, scriptedWorkExecutor{reply: func(inv provider.Invocation) (provider.Reply, error) {
		var l Launch
		contract, raw, _ := cutPromptContext(inv.Prompt)
		if err := json.Unmarshal([]byte(raw), &l); err != nil {
			t.Fatal(err)
		}
		calls++
		if inv.Coding || inv.AllowSupport || inv.Workspace != "" || inv.Timeout <= 0 || !strings.Contains(contract, "Tools remain disabled") || l.Task.Description != task.Description || l.ReleasePolicy != nil {
			t.Fatal("unexpected review authority or missing review evidence", l.Phase, inv.Workspace)
		}
		if l.Phase == "preflight" {
			return provider.Reply{Outcome: "clear", Summary: "Review the supplied records."}, nil
		}
		if l.Phase != domain.ExecutionRun {
			t.Fatalf("unexpected review stage %s", l.Phase)
		}
		return provider.Reply{Outcome: "completed", Summary: "I found a missing record.", Evidence: []string{"The report omitted order 42."}}, nil
	}})
	for range 2 {
		if acted, err := engine.prepare(ctx, engine.Config, f.read(task), false); err != nil || !acted {
			t.Fatal("review stalled", err)
		}
	}
	done := f.read(task)
	if calls != 2 || done.WorkspaceRef != "" || done.Status != domain.Completed || done.Result == nil || len(done.Result.Evidence) != 1 || done.Description != task.Description || done.SpecGeneration != task.SpecGeneration {
		t.Fatal("review escaped its bounds", calls, done)
	}
}

func TestReviewOnlyRejectsWritesAndUnsafeRecovery(t *testing.T) {
	task := domain.Task{CompletionMode: domain.CompletionReviewOnly}
	spec := "An unapproved rewrite"
	for _, phase := range []string{"scope", "acceptance", "preflight"} {
		launch := Launch{Phase: phase, Task: &task}
		if err := validateTextPhase(launch, provider.Reply{Outcome: "clear", Summary: "Checked", Description: &spec}); err == nil {
			t.Fatal("review-only permitted a specification change", phase)
		}
		if err := validateTextPhase(launch, provider.Reply{Outcome: "clear", Summary: "Checked", Preferences: &provider.PreferenceChoice{Provider: "local", Reason: "change preferences"}}); err == nil {
			t.Fatal("review-only permitted preference change", phase)
		}
		contract, err := launch.phasePrompt()
		if err != nil || !strings.Contains(contract, "Tools remain disabled") || strings.Contains(contract, "later tool-enabled execution") {
			t.Fatal("inconsistent review preparation", phase, err)
		}
	}
	launch := Launch{Phase: domain.ExecutionRun, Task: &task}
	if launch.validCompletion(provider.Reply{Outcome: "completed", Summary: "Looks good."}) {
		t.Fatal("review requires concrete evidence")
	}
	if err := (&Engine{}).taskRecoveryEligibility(t.Context(), task); err == nil || !strings.Contains(err.Error(), "review-only") {
		t.Fatal("inspection recovery allowed", err)
	}
	old := domain.Task{}
	if contentHash(task) == contentHash(old) {
		t.Fatal("old preparation survives a mode change")
	}
}

func TestCoordinatedCommentsCannotBypassTaskControls(t *testing.T) {
	for _, task := range []domain.Task{{CompletionMode: domain.CompletionReviewOnly}, {CompletionMode: domain.CompletionFinishIt}, {SupportFor: &domain.SupportLink{TaskID: "parent"}}} {
		launch := Launch{Phase: "attention", Task: &task}
		reply := provider.Reply{Outcome: "responded", Summary: "I will track this in the current task."}
		if err := validateTextPhase(launch, reply); err != nil {
			t.Fatal("ordinary discussion blocked", err)
		}
		reply.Action = &provider.ConversationAction{Title: "Replacement", Description: "Start separate work", AcceptanceCriteria: "Accepted", Instructions: "Do it directly"}
		if err := validateTextPhase(launch, reply); err == nil {
			t.Fatal("comment could trigger a parallel action")
		}
	}
}
