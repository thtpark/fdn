package foundation

import (
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func postDiscussion(t *testing.T, f *fixture, task, author, parent, body string) domain.Entry {
	t.Helper()
	entry, err := f.s.CreateEntry(t.Context(), author, task, domain.EntryRequest{
		Command: op(), Kind: "comment", ParentID: parent, Body: body,
	})
	if err != nil {
		t.Fatal(err)
	}
	return entry
}

func rejectPromotion(t *testing.T, f *fixture, taskID, actor string, req domain.TaskChange) {
	t.Helper()
	current, err := f.s.Task(t.Context(), actor, taskID)
	if err != nil {
		t.Fatal(err)
	}
	req.Command, req.Reason = op(), "premature action"
	req.ExpectedRevision = current.Revision
	switch req.Kind {
	case "approve", "clarity":
		req.SpecGeneration = current.SpecGeneration
	case "verify":
		req.SpecGeneration, req.ResultGeneration = current.SpecGeneration, current.ResultGeneration
	}
	_, err = f.s.ChangeTask(t.Context(), actor, taskID, req)
	assertCode(t, err, domain.Prerequisite)
	after, err := f.s.Task(t.Context(), actor, taskID)
	if err != nil || current.Revision != after.Revision || current.Status != after.Status {
		t.Fatalf("failed promotion changed task: %+v %v", after, err)
	}
}

func TestDelegatePromotionNeedsEveryNamedAnswer(t *testing.T) {
	f := newFixture(t)
	task := readinessTask(t, f)
	f.change(t, f.other.ID, task.ID, "status", func(r *domain.TaskChange) { r.Status = domain.Draft })
	post := func(actor, parent, body string) domain.Entry {
		return postDiscussion(t, f, task.ID, actor, parent, body)
	}
	one := post(f.other.ID, "", "@{Founder} Which region?")
	two := post(f.worker.ID, "", "How large？ @{Founder}")
	post(f.founder.ID, "", "Unrelated top-level comment")
	post(f.worker.ID, one.ID, "My preference is Europe.")
	_, err := f.s.AttentionReceipt(t.Context(), f.founder.ID, one.ID, domain.AttentionRequest{
		Command: op(), Generation: one.Generation, State: "handled",
	})
	if err != nil {
		t.Fatal(err)
	}
	todo := domain.TaskChange{Kind: "status", Status: domain.Todo}
	rejectPromotion(t, f, task.ID, f.other.ID, todo)
	post(f.founder.ID, one.ID, "Use the US.")
	rejectPromotion(t, f, task.ID, f.other.ID, todo)
	rejectPromotion(t, f, task.ID, f.other.ID, domain.TaskChange{Kind: "approve"})
	rejectPromotion(t, f, task.ID, f.worker.ID, domain.TaskChange{Kind: "clarity"})
	f.change(t, f.other.ID, task.ID, "status", func(r *domain.TaskChange) { r.Status = domain.Backlogged })
	rejectPromotion(t, f, task.ID, f.other.ID, todo)
	post(f.founder.ID, two.ID, "Ten.")
	// The fixture clock stays fixed. A previous answer must not resolve a
	// question that was changed in the same second.
	_, err = f.s.EditEntry(t.Context(), f.other.ID, one.ID, domain.EntryRequest{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: one.Revision},
		Body:    "@{Founder} Which US state?",
	})
	if err != nil {
		t.Fatal(err)
	}
	rejectPromotion(t, f, task.ID, f.other.ID, todo)
	post(f.founder.ID, one.ID, "California.")
	task = f.change(t, f.other.ID, task.ID, "status", func(r *domain.TaskChange) { r.Status = domain.Todo })
	if task.Readiness != nil || task.Clarity != nil {
		t.Fatal("reply granted approval")
	}
}

func TestReadinessQuestionReturnsToDraftUntilFreshReview(t *testing.T) {
	f := newFixture(t)
	task := readinessTask(t, f)
	task = f.change(t, f.other.ID, task.ID, "ask-founder", func(r *domain.TaskChange) {
		r.SpecGeneration, r.Reason = task.SpecGeneration, "Please choose a location"
	})
	if task.Status != domain.Draft || task.AssigneeID != f.worker.ID || task.Waiting == nil {
		t.Fatalf("readiness left a question in the execution queue: %+v", task)
	}
	rejectPromotion(t, f, task.ID, f.other.ID, domain.TaskChange{Kind: "status", Status: domain.Todo})
	postDiscussion(t, f, task.ID, f.founder.ID, task.Waiting.QuestionIDs[0], "Use California.")
	task, err := f.s.Task(t.Context(), f.founder.ID, task.ID)
	if err != nil || task.Waiting != nil || task.Status != domain.Draft || task.Readiness != nil {
		t.Fatal("reply bypassed fresh review", task, err)
	}
	f.change(t, f.other.ID, task.ID, "status", func(r *domain.TaskChange) { r.Status = domain.Todo })
}

func TestUnassignedDraftHoldsUntargetedFounderAndAgentQuestions(t *testing.T) {
	f := newFixture(t)
	p, err := f.s.CreateProject(t.Context(), f.founder.ID, domain.ProjectRequest{Command: op(), Name: "Discussion"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.s.Delegate(t.Context(), f.founder.ID, p.ID, domain.GrantRequest{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: p.Revision}, AgentID: f.other.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := f.s.CreateTask(t.Context(), f.founder.ID, domain.TaskRequest{
		Command: op(), ProjectID: p.ID, Title: "Report on the outage", Description: "Identify the root cause.", AcceptanceCriteria: "Include timeline.",
	})
	if err != nil || task.AssigneeID != "" {
		t.Fatal("expected an unassigned draft", task, err)
	}
	todo := domain.TaskChange{Kind: "status", Status: domain.Todo}
	question := postDiscussion(t, f, task.ID, f.founder.ID, "", "What is the problem?")
	postDiscussion(t, f, task.ID, f.founder.ID, question.ID, "Following up.")
	postDiscussion(t, f, task.ID, f.other.ID, "", "A top-level note.")
	rejectPromotion(t, f, task.ID, f.other.ID, todo)
	second := postDiscussion(t, f, task.ID, f.worker.ID, "", "Which deployment？")
	postDiscussion(t, f, task.ID, f.other.ID, question.ID, "The production queue stopped.")
	f.change(t, f.other.ID, task.ID, "assign", func(r *domain.TaskChange) { r.AgentID = f.worker.ID })
	rejectPromotion(t, f, task.ID, f.other.ID, todo)
	followUp := postDiscussion(t, f, task.ID, f.founder.ID, second.ID, "The December deployment. Which service failed?")
	rejectPromotion(t, f, task.ID, f.other.ID, todo)
	postDiscussion(t, f, task.ID, f.worker.ID, followUp.ID, "The queue service.")
	updated := f.change(t, f.other.ID, task.ID, "status", func(r *domain.TaskChange) { r.Status = domain.Todo })
	if updated.Readiness != nil || updated.Clarity != nil {
		t.Fatal("task was implicitly approved")
	}
}

func TestOpenQuestionDoesNotReopenCompletedWork(t *testing.T) {
	f := newFixture(t)
	task, p := verificationFixture(t, f)
	q := postDiscussion(t, f, task.ID, f.other.ID, "", "@{Founder} Is the launch public?")
	postDiscussion(t, f, task.ID, f.founder.ID, "", "A separate note.")
	held, err := f.s.Task(t.Context(), f.founder.ID, task.ID)
	if err != nil || held.Status != domain.Completed || held.Readiness == nil || held.Readiness.OperationID != task.Readiness.OperationID {
		t.Fatal("question triggered rework or automatic approval", err)
	}
	_, err = f.s.Claim(t.Context(), f.other.ID, task.ID, reviewClaim(held, p, domain.NewToken()))
	assertCode(t, err, domain.Prerequisite)
	rejectPromotion(t, f, task.ID, f.other.ID, domain.TaskChange{Kind: "verify", Decision: "rework"})
	title := "Rewritten launch requirements"
	rejectPromotion(t, f, task.ID, f.other.ID, domain.TaskChange{Kind: "edit", Title: &title})
	rejectPromotion(t, f, task.ID, f.other.ID, domain.TaskChange{Kind: "assign", AgentID: f.other.ID})
	postDiscussion(t, f, task.ID, f.founder.ID, q.ID, "Private only.")
	answered, err := f.s.Task(t.Context(), f.founder.ID, task.ID)
	if err != nil || answered.Status != domain.Completed || answered.Verification != nil {
		t.Fatal("direct answer authorized rework or accepted a result", err)
	}
	f.change(t, f.other.ID, task.ID, "verify", func(r *domain.TaskChange) {
		r.SpecGeneration, r.ResultGeneration, r.Decision = answered.SpecGeneration, answered.ResultGeneration, "rework"
	})
}

func TestRecurringTemplateNeedsQuestionsResolvedBeforeNewOccurrence(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	p, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{Command: op(), Name: "Reports"})
	if err != nil {
		t.Fatal(err)
	}
	f.now = time.Date(2026, 12, 4, 6, 0, 0, 0, time.UTC)
	rule := domain.RecurrenceRule{Cadence: domain.CadenceDaily, Interval: 1, Timezone: "UTC",
		Hour: 7, FirstEligibleAt: f.now.Unix(), MissedPolicy: domain.MissedPolicyCatchUp, MaxCatchUp: 1}
	parent := prepareRecurringParent(t, f, p, rule, f.founder.ID, nil, nil, nil)
	f.now = f.now.Add(2 * time.Hour)
	q := postDiscussion(t, f, parent.ID, f.worker.ID, "", "@{Founder} Which audience?")
	// A parent reviewed on an older release can have apparently current
	// clarity despite a still-open ordinary comment. Do not issue a child.
	legacy, err := f.s.Task(ctx, f.worker.ID, parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	legacy.Clarity = parent.Clarity
	legacy.Clarity.DiscussionGeneration = legacy.DiscussionGeneration
	status, err := f.s.evaluateParentRecurrence(ctx, f.s.db, p, legacy, f.now.Unix())
	if err != nil || status.Eligible || status.BlockedCode != "waiting" {
		t.Fatal("legacy clarity skipped the question check", status, err)
	}
	req := domain.TaskOccurrenceRequest{Command: op(), PeriodKey: "daily:2026-12-04", SpecGeneration: parent.SpecGeneration,
		ScheduleRevision: parent.Recurrence.Revision, ProjectEpoch: p.Epoch}
	rejectPromotion(t, f, parent.ID, f.worker.ID, domain.TaskChange{Kind: "clarity"})
	_, err = f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, req)
	assertCode(t, err, domain.Prerequisite)
	postDiscussion(t, f, parent.ID, f.founder.ID, q.ID, "Send to me.")
	f.change(t, f.worker.ID, parent.ID, "clarity", func(req *domain.TaskChange) { req.SpecGeneration = parent.SpecGeneration })
	req.Command = op()
	occ, err := f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, req)
	if err != nil || occ.ChildTaskID == "" {
		t.Fatal("answered discussion should allow a reviewed occurrence", err)
	}
}

func TestClarificationAnswersStayBoundToEachRespondent(t *testing.T) {
	f := newFixture(t)
	task := f.ready(t)
	q1 := postDiscussion(t, f, task.ID, f.worker.ID, "", "@{Founder} Choose a region.")
	q2 := postDiscussion(t, f, task.ID, f.worker.ID, "", "@{other} Choose a device.")
	f.change(t, f.worker.ID, task.ID, "waiting", func(r *domain.TaskChange) {
		r.SpecGeneration = task.SpecGeneration
		r.Waiting = &domain.Waiting{Kind: "clarification", Reason: "Missing scope",
			QuestionIDs: []string{q1.ID, q2.ID}, RequestedIDs: []string{f.founder.ID, f.other.ID}}
	})
	wrong := postDiscussion(t, f, task.ID, f.other.ID, q1.ID, "US.")
	right := postDiscussion(t, f, task.ID, f.other.ID, q2.ID, "Tablet.")
	rejectPromotion(t, f, task.ID, f.worker.ID, domain.TaskChange{Kind: "clarity", AnswerIDs: []string{wrong.ID, right.ID}})
	answer := postDiscussion(t, f, task.ID, f.founder.ID, q1.ID, "US.")
	f.change(t, f.worker.ID, task.ID, "clarity", func(r *domain.TaskChange) {
		r.SpecGeneration, r.AnswerIDs = task.SpecGeneration, []string{answer.ID, right.ID}
	})
}

func TestClarificationFollowUpCannotReplaceUnansweredQuestions(t *testing.T) {
	f := newFixture(t)
	task := f.ready(t)
	post := func(actor, parent, body string) domain.Entry {
		return postDiscussion(t, f, task.ID, actor, parent, body)
	}
	first := post(f.worker.ID, "", "@{Founder} Please choose the scope. @{other} for context.")
	second := post(f.worker.ID, "", "@{Founder} Confirm the deadline.")
	wait := func(ids ...string) *domain.Waiting {
		return &domain.Waiting{Kind: "clarification", Reason: "Clarify scope", QuestionIDs: ids, RequestedIDs: []string{f.founder.ID}}
	}
	ask := func(ids ...string) {
		f.change(t, f.worker.ID, task.ID, "waiting", func(r *domain.TaskChange) {
			r.SpecGeneration, r.Waiting = task.SpecGeneration, wait(ids...)
		})
	}
	block := func(next *domain.Waiting) {
		rejectPromotion(t, f, task.ID, f.worker.ID, domain.TaskChange{Kind: "waiting", SpecGeneration: task.SpecGeneration, Waiting: next})
	}
	ask(first.ID)
	block(wait(second.ID))
	redirect := wait(first.ID)
	redirect.RequestedIDs = []string{f.other.ID}
	block(redirect)
	ask(first.ID, second.ID) // New questions can be added without dropping any.
	post(f.other.ID, first.ID, "Only mobile.")
	block(wait(second.ID))
	old := post(f.founder.ID, first.ID, "Only mobile.")
	_, err := f.s.EditEntry(t.Context(), f.worker.ID, first.ID, domain.EntryRequest{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: first.Revision},
		Body:    "@{Founder} Confirm which mobile platforms.",
	})
	if err != nil {
		t.Fatal(err)
	}
	block(wait(second.ID))
	answer := post(f.founder.ID, second.ID, "Friday.")
	rejectPromotion(t, f, task.ID, f.worker.ID, domain.TaskChange{Kind: "clarity", AnswerIDs: []string{old.ID, answer.ID}})
	post(f.founder.ID, first.ID, "iOS.")
	third := post(f.worker.ID, "", "@{Founder} Confirm the test device.")
	ask(third.ID) // Follow up once all the prior questions have been answered.
	current := post(f.founder.ID, third.ID, "Phone.")
	resolved := f.change(t, f.worker.ID, task.ID, "clarity", func(r *domain.TaskChange) {
		r.SpecGeneration, r.AnswerIDs = task.SpecGeneration, []string{current.ID}
	})
	if resolved.Status != domain.Todo || resolved.Waiting != nil {
		t.Fatalf("completed review did not clear the hold: %+v", resolved)
	}
}
