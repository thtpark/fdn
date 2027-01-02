package foundation

import (
	"reflect"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func claimForVerificationPolicy(t *testing.T, f *fixture, task domain.Task) domain.ReportRequest {
	t.Helper()
	token := domain.NewToken()
	run, err := f.s.Claim(t.Context(), f.worker.ID, task.ID, domain.ClaimRequest{
		Command:        domain.Command{OperationID: op().OperationID, ExpectedRevision: task.Revision},
		SpecGeneration: task.SpecGeneration, TokenHash: domain.Hash(token), Provider: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	return domain.ReportRequest{Command: op(), RunID: run.ID, Token: token, SpecGeneration: run.SpecGeneration,
		Outcome: "completed", Summary: "Published the daily report", Evidence: []string{"report receipt"}}
}

func TestVerificationPolicyAuthorityAndExecution(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t)
	task := f.ready(t)
	if task.SkipVerification == nil || *task.SkipVerification {
		t.Fatal("ordinary tasks should await verification")
	}
	p, err := f.s.Project(ctx, f.founder.ID, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	p, err = f.s.Delegate(ctx, f.founder.ID, p.ID, domain.GrantRequest{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: p.Revision}, AgentID: f.other.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := domain.TaskChange{Command: op(), Kind: "verification-policy", Reason: "Daily reports need no separate signoff"}
	req.ExpectedRevision = task.Revision
	_, err = f.s.ChangeTask(ctx, f.other.ID, task.ID, req)
	assertCode(t, err, domain.Invalid)
	req.SkipVerification = new(true)
	_, err = f.s.ChangeTask(ctx, f.worker.ID, task.ID, req)
	assertCode(t, err, domain.Denied)
	edited := req
	edited.Kind, edited.Title = "edit", new("Renamed")
	_, err = f.s.ChangeTask(ctx, f.other.ID, task.ID, edited)
	assertCode(t, err, domain.Invalid)

	changed, err := f.s.ChangeTask(ctx, f.other.ID, task.ID, req)
	if err != nil || !changed.SkipsVerification() || changed.Readiness != nil || changed.Clarity != nil || changed.SpecGeneration != task.SpecGeneration+1 {
		t.Fatal("new policy must require fresh readiness and clarity", changed, err)
	}
	replay, err := f.s.ChangeTask(ctx, f.other.ID, task.ID, req)
	if err != nil || !reflect.DeepEqual(replay, changed) {
		t.Fatal("policy replay", replay, err)
	}
	req.SkipVerification = new(false)
	_, err = f.s.ChangeTask(ctx, f.other.ID, task.ID, req)
	assertCode(t, err, domain.Conflict)
	req.OperationID = op().OperationID
	_, err = f.s.ChangeTask(ctx, f.other.ID, task.ID, req)
	assertCode(t, err, domain.Conflict)
	f.change(t, f.worker.ID, task.ID, "clarity", func(r *domain.TaskChange) { r.SpecGeneration = changed.SpecGeneration })
	ready := f.change(t, f.other.ID, task.ID, "approve", func(r *domain.TaskChange) { r.SpecGeneration = changed.SpecGeneration })
	report := claimForVerificationPolicy(t, f, ready)
	rejectPromotion(t, f, task.ID, f.founder.ID, req)
	out, err := f.s.Report(ctx, f.worker.ID, task.ID, report)
	if err != nil || !out.Accepted || out.Stale || out.Task.Status != domain.Done || out.Task.Verification != nil ||
		out.Task.ResultGeneration != 1 || out.Task.Result == nil || out.Task.Result.RunID != report.RunID ||
		out.Task.Result.Summary != report.Summary || !reflect.DeepEqual(out.Task.Result.Evidence, report.Evidence) {
		t.Fatal("successful execution should retain its result without a verification approval", out, err)
	}
	again, err := f.s.Report(ctx, f.worker.ID, task.ID, report)
	if err != nil || !reflect.DeepEqual(out, again) {
		t.Fatal("report replay", again, err)
	}
	rejectPromotion(t, f, task.ID, f.founder.ID, req)
	_, err = f.s.Claim(ctx, f.other.ID, task.ID, reviewClaim(out.Task, p, domain.NewToken()))
	assertCode(t, err, domain.Prerequisite)
}

func TestVerificationPolicyOldTemplateAndFutureOccurrences(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t)
	p, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{Command: op(), Name: "Reports"})
	if err != nil {
		t.Fatal(err)
	}
	// A hosted project can have routine reports independent of any source/build.
	if _, err = f.s.CreateRepository(ctx, f.founder.ID, domain.RepositoryRequest{Command: op(), ProjectID: p.ID, Name: "app"}); err != nil {
		t.Fatal(err)
	}
	f.now = time.Date(2026, 12, 4, 6, 0, 0, 0, time.UTC)
	rule := domain.RecurrenceRule{Cadence: domain.CadenceDaily, Interval: 1, Timezone: "UTC", Hour: 7,
		FirstEligibleAt: f.now.Unix(), MissedPolicy: domain.MissedPolicyCatchUp, MaxCatchUp: 1,
		InheritReadiness: true, RequirePriorTerminal: true}
	parent := prepareRecurringParent(t, f, p, rule, f.founder.ID, nil, nil, nil)
	if parent.SkipVerification == nil || !*parent.SkipVerification || !parent.Policy.IndependentVerification {
		t.Fatal("unexpected template defaults", parent)
	}
	// Simulate a pre-option template with its existing approval.
	if _, err := f.s.db.ExecContext(ctx, "UPDATE tasks SET data=json_remove(data,'$.skip_verification') WHERE id=?", parent.ID); err != nil {
		t.Fatal(err)
	}
	generate := func(period string, skip bool) domain.Task {
		t.Helper()
		occ, err := f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, domain.TaskOccurrenceRequest{
			Command: op(), PeriodKey: period, SpecGeneration: parent.SpecGeneration,
			ScheduleRevision: parent.Recurrence.Revision, ProjectEpoch: p.Epoch,
		})
		if err != nil {
			t.Fatal("generate", err)
		}
		child, err := f.s.Task(ctx, f.worker.ID, occ.ChildTaskID)
		if err != nil || child.SkipVerification == nil || *child.SkipVerification != skip || !child.Policy.IndependentVerification {
			t.Fatal("child inherited incorrect policy", child, err)
		}
		return child
	}
	f.now = f.now.Add(2 * time.Hour)
	first := generate("daily:2026-12-04", true)
	f.now = f.now.Add(24 * time.Hour)
	st, err := f.s.RecurrenceStatus(ctx, f.worker.ID, parent.ID)
	if err != nil || st.BlockedCode != "prior-child-active" {
		t.Fatal("open first occurrence must block the second", st, err)
	}
	out, err := f.s.Report(ctx, f.worker.ID, first.ID, claimForVerificationPolicy(t, f, first))
	if err != nil || out.Task.Status != domain.Done || out.Task.Verification != nil {
		t.Fatal("skip did not finish the first occurrence", out, err)
	}
	parent = f.change(t, f.founder.ID, parent.ID, "verification-policy", func(r *domain.TaskChange) { r.SkipVerification = new(false) })
	f.change(t, f.founder.ID, parent.ID, "approve", func(r *domain.TaskChange) { r.SpecGeneration = parent.SpecGeneration })
	parent = f.change(t, f.worker.ID, parent.ID, "clarity", func(r *domain.TaskChange) { r.SpecGeneration = parent.SpecGeneration })
	second := generate("daily:2026-12-05", false)
	out, err = f.s.Report(ctx, f.worker.ID, second.ID, claimForVerificationPolicy(t, f, second))
	if err != nil || out.Task.Status != domain.Completed {
		t.Fatal("explicit false must leave the second occurrence awaiting verification", out, err)
	}
	previous, err := f.s.Task(ctx, f.founder.ID, first.ID)
	if err != nil || !previous.SkipsVerification() || previous.Status != domain.Done {
		t.Fatal("template change retroactively changed a prior occurrence", previous, err)
	}
}

func TestVerificationPolicyCreationAndGuards(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t)
	p, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{Command: op(), Name: "Reports"})
	if err != nil {
		t.Fatal(err)
	}
	create := domain.TaskRequest{Command: op(), ProjectID: p.ID, Title: "Daily report", Description: "Report progress",
		AcceptanceCriteria: "Summarize outstanding work", SkipVerification: new(true)}
	_, err = f.s.CreateTask(ctx, f.worker.ID, create)
	assertCode(t, err, domain.Denied)
	task, err := f.s.CreateTask(ctx, f.founder.ID, create)
	if err != nil || !task.SkipsVerification() {
		t.Fatal("explicit skip", task, err)
	}
	task = f.change(t, f.founder.ID, task.ID, "policy", func(r *domain.TaskChange) {
		r.Policy = &domain.ApprovalPolicy{RequiredActors: []string{f.founder.ID}}
	})
	if task.SkipVerification == nil || *task.SkipVerification {
		t.Fatal("adding a named approver must require review")
	}
	_, err = f.s.ChangeTask(ctx, f.founder.ID, task.ID, domain.TaskChange{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: task.Revision},
		Kind:    "verification-policy", Reason: "Cannot override named reviewer", SkipVerification: new(true),
	})
	assertCode(t, err, domain.Denied)
	for _, project := range []string{domain.AdhocProjectID, domain.FoundationProjectID} {
		create.ProjectID, create.Command = project, op()
		_, err = f.s.CreateTask(ctx, f.founder.ID, create)
		assertCode(t, err, domain.Denied)
	}
	create.ProjectID, create.Command, create.Repetitive, create.SkipVerification = p.ID, op(), true, new(false)
	parent, err := f.s.CreateTask(ctx, f.founder.ID, create)
	if err != nil || parent.SkipVerification == nil || *parent.SkipVerification {
		t.Fatal("explicit false on a repetitive task was lost", parent, err)
	}
	for _, protected := range []domain.Task{{Source: &domain.TaskSource{}}, {ResultSource: &domain.TaskSource{}}, {BuildID: "build_fixture"}} {
		protected.SkipVerification = new(true)
		if protected.SkipsVerification() {
			t.Fatal("source/build must always require independent verification")
		}
	}
}

func TestVerificationPolicyPreservesFeedbackAndStops(t *testing.T) {
	for _, tc := range []struct {
		name string
		want domain.Status
	}{{"feedback", domain.Todo}, {"question", domain.Completed}, {"stop", domain.Paused}, {"failure", domain.Paused}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			task := f.ready(t)
			task = f.change(t, f.founder.ID, task.ID, "verification-policy", func(r *domain.TaskChange) { r.SkipVerification = new(true) })
			f.change(t, f.founder.ID, task.ID, "approve", func(r *domain.TaskChange) { r.SpecGeneration = task.SpecGeneration })
			task = f.change(t, f.worker.ID, task.ID, "clarity", func(r *domain.TaskChange) { r.SpecGeneration = task.SpecGeneration })
			report := claimForVerificationPolicy(t, f, task)
			switch tc.name {
			case "feedback":
				postDiscussion(t, f, task.ID, f.founder.ID, "", "Please include blockers in the result.")
			case "question":
				postDiscussion(t, f, task.ID, f.other.ID, "", "@{Founder} Is the report public?")
			case "stop":
				f.change(t, f.founder.ID, task.ID, "stop", nil)
			case "failure":
				report.Outcome = "failed"
			}
			out, err := f.s.Report(t.Context(), f.worker.ID, task.ID, report)
			if err != nil || out.Task.Status != tc.want || out.Task.Verification != nil {
				t.Fatal("unsafe automatic completion", out, err)
			}
			rejectPromotion(t, f, task.ID, f.founder.ID, domain.TaskChange{Kind: "verification-policy", SkipVerification: new(false)})
		})
	}
}

func TestVerificationPolicyHostedSourceRequiresReview(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	task := f.ready(t)
	task = f.change(t, f.founder.ID, task.ID, "verification-policy", func(r *domain.TaskChange) { r.SkipVerification = new(true) })
	repo, err := f.s.CreateRepository(ctx, f.founder.ID, domain.RepositoryRequest{Command: op(), ProjectID: task.ProjectID, Name: "tool"})
	if err != nil {
		t.Fatal(err)
	}
	source := &domain.TaskSource{RepositoryID: repo.ID, Ref: "refs/heads/work/" + f.worker.ID + "/feature"}
	request := domain.TaskRequest{Command: op(), ProjectID: task.ProjectID, Title: task.Title, Description: task.Description,
		AcceptanceCriteria: task.AcceptanceCriteria, Source: source, Repetitive: true, SkipVerification: new(true)}
	_, err = f.s.CreateTask(ctx, f.founder.ID, request)
	assertCode(t, err, domain.Denied)
	request.Command, request.SkipVerification = op(), nil
	template, err := f.s.CreateTask(ctx, f.founder.ID, request)
	if err != nil || template.SkipVerification == nil || *template.SkipVerification {
		t.Fatal("a source template cannot skip review", template, err)
	}
	task = f.change(t, f.founder.ID, task.ID, "source", func(r *domain.TaskChange) { r.Source = source })
	if task.SkipVerification == nil || *task.SkipVerification {
		t.Fatal("pinning a source must require review")
	}
	_, err = f.s.ChangeTask(ctx, f.founder.ID, task.ID, domain.TaskChange{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: task.Revision},
		Kind:    "verification-policy", SkipVerification: new(true), Reason: "Override source review",
	})
	assertCode(t, err, domain.Denied)
}
