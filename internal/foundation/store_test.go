package foundation

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

type fixture struct {
	s           *Store
	fileACL     *recordingFilePermissions
	now         time.Time
	founder     domain.Agent
	worker      domain.Agent
	other       domain.Agent
	keys        map[string]securityKeys
	activations map[string]domain.ActivateIdentityRequest
}

func op() domain.Command { return domain.Command{OperationID: domain.NewID("op")} }

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	permissions := &recordingFilePermissions{readers: make(map[string][]uint32)}
	s, err := OpenWithFiles(ctx, filepath.Join(t.TempDir(), "private", "foundation.sqlite"), FileStoreOptions{Permissions: permissions})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	f := &fixture{s: s, fileACL: permissions, now: time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC),
		keys: map[string]securityKeys{}, activations: map[string]domain.ActivateIdentityRequest{}}
	s.now = func() time.Time { return f.now }
	keys := securityPublic(t, "founder")
	identity, err := s.BootstrapIdentity(ctx, keys.public, op().OperationID)
	if err != nil {
		t.Fatal(err)
	}
	identity, activation := securityActivate(t, s, identity, keys, 4100)
	f.keys[identity.AgentID], f.activations[identity.AgentID] = keys, activation
	f.founder, err = s.Me(ctx, identity.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	f.worker = f.enroll(t, "worker")
	f.other = f.enroll(t, "other")
	return f
}

func (f *fixture) enroll(t *testing.T, name string) domain.Agent {
	t.Helper()
	ctx := context.Background()
	keys := securityPublic(t, name)
	req := domain.RegisterIdentityRequest{Command: op(), Identity: keys.public}
	identity, err := f.s.RegisterIdentity(ctx, f.founder.ID, req)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := f.s.RegisterIdentity(ctx, f.founder.ID, req)
	if err != nil || replayed.AgentID != identity.AgentID {
		t.Fatal("lost registration acknowledgment replay", err)
	}
	agents, err := f.s.Agents(ctx, f.founder.ID)
	if err != nil {
		t.Fatal(err)
	}
	identity, activation := securityActivate(t, f.s, identity, keys, 4100+int64(len(agents)-1))
	f.keys[identity.AgentID], f.activations[identity.AgentID] = keys, activation
	agent, err := f.s.Me(ctx, identity.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	return agent
}

func (f *fixture) change(t *testing.T, actor, id, kind string, set func(*domain.TaskChange)) domain.Task {
	t.Helper()
	task, err := f.s.Task(context.Background(), actor, id)
	if err != nil {
		t.Fatal(err)
	}
	req := domain.TaskChange{Command: op(), Kind: kind, Reason: "test decision"}
	req.ExpectedRevision = task.Revision
	if set != nil {
		set(&req)
	}
	task, err = f.s.ChangeTask(context.Background(), actor, id, req)
	if err != nil {
		t.Fatalf("%s: %v", kind, err)
	}
	return task
}

func (f *fixture) ready(t *testing.T) domain.Task {
	t.Helper()
	ctx := context.Background()
	project, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{Command: op(), Name: "project"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := f.s.CreateTask(ctx, f.worker.ID, domain.TaskRequest{Command: op(), ProjectID: project.ID, Title: "write a file", Description: "Write the requested fixture file", AcceptanceCriteria: "File contains the requested text"})
	if err != nil {
		t.Fatal(err)
	}
	if task.Revision != 1 {
		t.Fatal("creation returned an uncommitted revision", task.Revision)
	}
	task = f.change(t, f.founder.ID, task.ID, "assign", func(r *domain.TaskChange) { r.AgentID = f.worker.ID; r.Provider = "codex" })
	task = f.change(t, f.worker.ID, task.ID, "workspace", func(r *domain.TaskChange) { r.WorkspaceRef = "workspace_fixture" })
	task = f.change(t, f.worker.ID, task.ID, "status", func(r *domain.TaskChange) { r.Status = domain.Todo })
	task = f.change(t, f.worker.ID, task.ID, "clarity", func(r *domain.TaskChange) { r.SpecGeneration = task.SpecGeneration })
	return f.change(t, f.founder.ID, task.ID, "approve", func(r *domain.TaskChange) { r.SpecGeneration = task.SpecGeneration })
}

func assertCode(t *testing.T, err error, code domain.Code) {
	t.Helper()
	if err == nil || domain.AsFault(err).Code != code {
		t.Fatalf("want %s; got %v", code, err)
	}
}

func TestApproveWithoutWorkspaceAllowsAssigneeInitialBindWithoutInvalidatingReadiness(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	project, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{Command: op(), Name: "assignee-workspace"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := f.s.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
		Command: op(), ProjectID: project.ID, Title: "assignee-owned workspace",
		Description: "Assignee selects and binds its own local workspace.", AcceptanceCriteria: "Executes without manual Founder workspace binding.",
	})
	if err != nil {
		t.Fatal(err)
	}
	task = f.change(t, f.founder.ID, task.ID, "assign", func(r *domain.TaskChange) { r.AgentID = f.worker.ID; r.Provider = "codex" })
	task = f.change(t, f.founder.ID, task.ID, "status", func(r *domain.TaskChange) { r.Status = domain.Todo })
	if task.WorkspaceRef != "" {
		t.Fatalf("expected empty workspace_ref after assignment, got %q", task.WorkspaceRef)
	}
	approved := f.change(t, f.founder.ID, task.ID, "approve", func(r *domain.TaskChange) { r.SpecGeneration = task.SpecGeneration })
	if approved.Readiness == nil || approved.WorkspaceRef != "" {
		t.Fatalf("expected approval to succeed without pre-bound workspace: %+v", approved)
	}
	bound := f.change(t, f.worker.ID, task.ID, "workspace", func(r *domain.TaskChange) { r.WorkspaceRef = "workspace_assignee_default" })
	if bound.WorkspaceRef != "workspace_assignee_default" || bound.SpecGeneration != approved.SpecGeneration || bound.Readiness == nil {
		t.Fatalf("assignee initial workspace bind invalidated existing readiness: %+v", bound)
	}
	bound = f.change(t, f.worker.ID, task.ID, "clarity", func(r *domain.TaskChange) { r.SpecGeneration = bound.SpecGeneration })
	run, err := f.s.Claim(ctx, f.worker.ID, task.ID, domain.ClaimRequest{
		Command:        domain.Command{OperationID: op().OperationID, ExpectedRevision: bound.Revision},
		SpecGeneration: bound.SpecGeneration, Provider: "codex", TokenHash: domain.Hash(domain.NewToken()),
	})
	if err != nil || run.State != "running" {
		t.Fatalf("expected claim to succeed after assignee bound workspace: %+v %v", run, err)
	}
	_, err = f.s.Report(ctx, f.worker.ID, task.ID, domain.ReportRequest{
		Command: op(), RunID: run.ID, Token: "invalid_short_token", Outcome: "paused", Summary: "check",
	})
	assertCode(t, err, domain.Denied)
}

func TestProjectEpochAndRetainedReasons(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	task := f.ready(t)
	project, err := f.s.Project(ctx, f.founder.ID, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	description := "changed project context"
	req := domain.ProjectChange{Command: op(), Description: &description, Reason: "new constraints require current approval"}
	req.ExpectedRevision = project.Revision
	if _, err := f.s.ChangeProject(ctx, f.worker.ID, project.ID, req); err == nil {
		t.Fatal("ordinary worker edited protected project context")
	}
	project, err = f.s.ChangeProject(ctx, f.founder.ID, project.ID, req)
	if err != nil {
		t.Fatal(err)
	}
	claim := domain.ClaimRequest{Command: op(), SpecGeneration: task.SpecGeneration, TokenHash: domain.Hash(domain.NewToken()), Provider: "codex"}
	claim.ExpectedRevision = task.Revision
	if _, err := f.s.Claim(ctx, f.worker.ID, task.ID, claim); err == nil {
		t.Fatal("old project epoch authorized execution")
	}
	history, err := f.s.Histories(ctx, f.worker.ID, project.ID)
	if err != nil || history[0].Reason != req.Reason {
		t.Fatal("change rationale not retained", err)
	}
	title := "latest content"
	task = f.change(t, f.worker.ID, task.ID, "edit", func(r *domain.TaskChange) { r.Title = &title })
	history, err = f.s.Histories(ctx, f.worker.ID, task.ID)
	if err != nil || history[0].Reason != "test decision" {
		t.Fatal("task rationale not retained", err)
	}
	var largest int
	if err := f.s.db.QueryRow("SELECT max(length(result)) FROM operations").Scan(&largest); err != nil {
		t.Fatal(err)
	}
	if largest > 512 {
		t.Fatal("idempotency receipts duplicated mutable history payloads", largest)
	}
}

func TestEnrollmentAuthorityAndRevocation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	request := domain.RegisterIdentityRequest{Command: op(), Identity: securityPublic(t, "not-authorized").public}
	_, err := f.s.RegisterIdentity(ctx, f.worker.ID, request)
	assertCode(t, err, domain.Denied)
	project, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{Command: op(), Name: "delegated"})
	if err != nil {
		t.Fatal(err)
	}
	g := domain.GrantRequest{Command: op(), AgentID: f.worker.ID}
	g.ExpectedRevision = project.Revision
	project, err = f.s.Delegate(ctx, f.founder.ID, project.ID, g)
	if err != nil {
		t.Fatal(err)
	}
	request.Command = op()
	_, err = f.s.RegisterIdentity(ctx, f.worker.ID, request)
	assertCode(t, err, domain.Denied)
	g = domain.GrantRequest{Command: op(), AgentID: f.worker.ID, Revoke: true}
	g.ExpectedRevision = project.Revision
	if _, err := f.s.Delegate(ctx, f.founder.ID, project.ID, g); err != nil {
		t.Fatal(err)
	}
	request.Command = op()
	_, err = f.s.RegisterIdentity(ctx, f.worker.ID, request)
	assertCode(t, err, domain.Denied)
	if _, err := f.s.Revoke(ctx, f.founder.ID, f.worker.ID, domain.AgentRequest{Command: op()}); err != nil {
		t.Fatal(err)
	}
	_, err = f.s.Me(ctx, f.worker.ID)
	assertCode(t, err, domain.Denied)
	_, err = f.s.Agents(ctx, f.worker.ID)
	assertCode(t, err, domain.Denied)
	_, err = f.s.Revoke(ctx, f.other.ID, f.founder.ID, domain.AgentRequest{Command: op()})
	assertCode(t, err, domain.Denied)
}

func TestTaskHistoryConcurrencyAndIdempotency(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	task := f.ready(t)
	originalSpec := task.SpecGeneration
	title := "revised"
	req := domain.TaskChange{Command: op(), Kind: "edit", Reason: "clarification", Title: &title}
	req.ExpectedRevision = task.Revision
	next, err := f.s.ChangeTask(ctx, f.other.ID, task.ID, req)
	if err != nil {
		t.Fatal(err)
	}
	if next.SpecGeneration != originalSpec+1 || next.Readiness != nil || next.Clarity != nil || next.Revision != task.Revision+1 {
		t.Fatal("approval/revision invalidation", next)
	}
	replayed, err := f.s.ChangeTask(ctx, f.other.ID, task.ID, req)
	if err != nil || replayed.Revision != next.Revision {
		t.Fatal("idempotency", err)
	}
	req.Reason = "different"
	_, err = f.s.ChangeTask(ctx, f.other.ID, task.ID, req)
	assertCode(t, err, domain.Conflict)
	req.Command = op()
	req.ExpectedRevision = task.Revision
	_, err = f.s.ChangeTask(ctx, f.other.ID, task.ID, req)
	assertCode(t, err, domain.Conflict)
	history, err := f.s.Histories(ctx, f.worker.ID, task.ID)
	if err != nil || len(history) != 3 {
		t.Fatal("history retention", len(history), err)
	}
	seq := history[2].Sequence
	next = f.change(t, f.worker.ID, task.ID, "revert", func(r *domain.TaskChange) { r.HistorySequence = seq })
	if next.Readiness != nil || next.SpecGeneration != originalSpec+2 {
		t.Fatal("revert resurrected authority")
	}
	_, err = f.s.Histories(ctx, f.worker.ID, "session_private")
	assertCode(t, err, domain.Denied)
}

func TestApprovalAndSingleClaimAndVerification(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	task := f.ready(t)
	req := domain.TaskChange{Command: op(), Kind: "approve", Reason: "forged", SpecGeneration: task.SpecGeneration}
	req.ExpectedRevision = task.Revision
	_, err := f.s.ChangeTask(ctx, f.worker.ID, task.ID, req)
	assertCode(t, err, domain.Denied)
	token := domain.NewToken()
	claim := domain.ClaimRequest{Command: op(), SpecGeneration: task.SpecGeneration, TokenHash: domain.Hash(token), Provider: "codex"}
	claim.ExpectedRevision = task.Revision
	var wg sync.WaitGroup
	var mu sync.Mutex
	var winner domain.Run
	success := 0
	for range 8 {
		wg.Go(func() {
			local := claim
			local.Command = op()
			local.ExpectedRevision = task.Revision
			run, err := f.s.Claim(ctx, f.worker.ID, task.ID, local)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				success++
				winner = run
			} else if domain.AsFault(err).Code != domain.Conflict {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if success != 1 {
		t.Fatal("claims admitted", success)
	}
	report := domain.ReportRequest{Command: op(), RunID: winner.ID, Token: token, SpecGeneration: task.SpecGeneration, Outcome: "completed", Summary: "fixture written", Evidence: []string{"fixture test passed"}}
	out, err := f.s.Report(ctx, f.worker.ID, task.ID, report)
	if err != nil || !out.Accepted || out.Task.Status != domain.Completed {
		t.Fatal(out, err)
	}
	replay, err := f.s.Report(ctx, f.worker.ID, task.ID, report)
	if err != nil || replay.Task.ResultGeneration != 1 {
		t.Fatal("report duplicated", err)
	}
	task = out.Task
	req = domain.TaskChange{Command: op(), Kind: "verify", Reason: "checks passed", SpecGeneration: task.SpecGeneration, ResultGeneration: task.ResultGeneration, Decision: "accept"}
	req.ExpectedRevision = task.Revision
	_, err = f.s.ChangeTask(ctx, f.worker.ID, task.ID, req)
	assertCode(t, err, domain.Denied)
	task, err = f.s.ChangeTask(ctx, f.founder.ID, task.ID, req)
	if err != nil || task.Status != domain.Done {
		t.Fatal(task, err)
	}
}

func TestDiscussionMentionsAndBlockingAnswers(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	task := f.ready(t)
	q, err := f.s.CreateEntry(ctx, f.worker.ID, task.ID, domain.EntryRequest{Command: op(), Kind: "comment", Body: "Which value? @{Founder} @{" + f.founder.ID + "}"})
	if err != nil || len(q.Mentions) != 1 {
		t.Fatal(q, err)
	}
	attention, err := f.s.Attention(ctx, f.founder.ID, "", 1)
	if err != nil || len(attention.Items) != 1 {
		t.Fatal(attention, err)
	}
	task = f.change(t, f.worker.ID, task.ID, "waiting", func(r *domain.TaskChange) {
		r.SpecGeneration = task.SpecGeneration
		r.Waiting = &domain.Waiting{Kind: "clarification", Reason: "missing value", RequestedIDs: []string{f.founder.ID}, QuestionIDs: []string{q.ID}}
	})
	req := domain.TaskChange{Command: op(), Kind: "clarity", Reason: "guess", SpecGeneration: task.SpecGeneration}
	req.ExpectedRevision = task.Revision
	_, err = f.s.ChangeTask(ctx, f.worker.ID, task.ID, req)
	assertCode(t, err, domain.Prerequisite)
	answer, err := f.s.CreateEntry(ctx, f.founder.ID, task.ID, domain.EntryRequest{Command: op(), Kind: "comment", ParentID: q.ID, Body: "Use the documented fixture value."})
	if err != nil {
		t.Fatal(err)
	}
	task = f.change(t, f.worker.ID, task.ID, "clarity", func(r *domain.TaskChange) { r.SpecGeneration = task.SpecGeneration; r.AnswerIDs = []string{answer.ID} })
	if task.Waiting != nil || task.Clarity == nil {
		t.Fatal("clarity not resolved")
	}
	edit := domain.EntryRequest{Command: op(), Body: "No mention anymore"}
	edit.ExpectedRevision = q.Revision
	_, err = f.s.EditEntry(ctx, f.founder.ID, q.ID, edit)
	assertCode(t, err, domain.Denied)
	if _, err = f.s.EditEntry(ctx, f.worker.ID, q.ID, edit); err != nil {
		t.Fatal(err)
	}
	_, err = f.s.AttentionReceipt(ctx, f.founder.ID, q.ID, domain.AttentionRequest{Command: op(), Generation: q.Generation, State: "handled"})
	assertCode(t, err, domain.Conflict)
}

func TestUnsafeRetryAndStaleReports(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	task := f.ready(t)
	token := domain.NewToken()
	claim := domain.ClaimRequest{Command: op(), SpecGeneration: task.SpecGeneration, TokenHash: domain.Hash(token), Provider: "codex"}
	claim.ExpectedRevision = task.Revision
	run, err := f.s.Claim(ctx, f.worker.ID, task.ID, claim)
	if err != nil {
		t.Fatal(err)
	}
	report := domain.ReportRequest{Command: op(), RunID: run.ID, Token: token, SpecGeneration: run.SpecGeneration, Outcome: "interrupted", Summary: "uncertain process exit"}
	out, err := f.s.Report(ctx, f.worker.ID, task.ID, report)
	if err != nil {
		t.Fatal(err)
	}
	task = out.Task
	req := domain.TaskChange{Command: op(), Kind: "clarity", Reason: "retry", SpecGeneration: task.SpecGeneration}
	req.ExpectedRevision = task.Revision
	_, err = f.s.ChangeTask(ctx, f.worker.ID, task.ID, req)
	assertCode(t, err, domain.Prerequisite)
	f.now = f.now.Add(time.Minute)
	task = f.change(t, f.founder.ID, task.ID, "retry-approve", func(r *domain.TaskChange) { r.SpecGeneration = task.SpecGeneration; r.RunID = run.ID; r.Attempt = 2 })
	task = f.change(t, f.worker.ID, task.ID, "clarity", func(r *domain.TaskChange) { r.SpecGeneration = task.SpecGeneration })
	claim.Command = op()
	claim.ExpectedRevision = task.Revision
	run, err = f.s.Claim(ctx, f.worker.ID, task.ID, claim)
	if err != nil || run.Attempt != 2 {
		t.Fatal(run, err)
	}
	desc := "changed after launch"
	task = f.change(t, f.founder.ID, task.ID, "edit", func(r *domain.TaskChange) { r.Description = &desc })
	report.Command = op()
	report.RunID = run.ID
	report.Outcome = "completed"
	out, err = f.s.Report(ctx, f.worker.ID, task.ID, report)
	if err != nil || !out.Stale || out.Accepted || out.Task.Status == domain.Completed || out.Task.ActiveRun != nil {
		t.Fatal(out, err)
	}
}

func TestPrivateMessagesSessionConsentAndExpiry(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	message, err := f.s.SendMessage(ctx, f.founder.ID, domain.MessageRequest{Command: op(), RecipientID: f.worker.ID, Body: "private", Origin: "human", Kind: "direct", Urgent: true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.s.Message(ctx, f.other.ID, message.ID)
	assertCode(t, err, domain.Denied)
	task := f.ready(t)
	grant, err := f.s.CreateAssistance(ctx, f.founder.ID, domain.AssistanceGrantRequest{Command: op(), RequesterID: f.founder.ID, TargetID: f.worker.ID, ProjectID: task.ProjectID, Mode: "tmux", Purpose: "terminal", Reason: "authorize once for this requester/target"})
	if err != nil {
		t.Fatal(err)
	}
	session, err := f.s.RequestSession(ctx, f.founder.ID, domain.SessionRequest{Command: op(), GrantID: grant.ID, TargetID: f.worker.ID, ProjectID: task.ProjectID, TaskID: task.ID, Mode: "tmux", Purpose: "terminal", Reason: "help", ExpiresAt: f.now.Unix() + 90})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.s.SessionAccess(ctx, f.worker.ID, session.ID, "target")
	assertCode(t, err, domain.Prerequisite)
	change := domain.SessionChange{Command: op(), Action: "open"}
	change.ExpectedRevision = session.Revision
	session, err = f.s.ChangeSession(ctx, f.founder.ID, session.ID, change)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.SessionAccess(ctx, f.worker.ID, session.ID, "target"); err != nil {
		t.Fatal(err)
	}
	if err = f.s.RetireSessions(ctx); err != nil {
		t.Fatal(err)
	}
	_, err = f.s.SessionAccess(ctx, f.worker.ID, session.ID, "target")
	assertCode(t, err, domain.Prerequisite)
}

func TestStoreSetClockConcurrentWithTimestampAndSweepHealth(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	base := f.now.UTC().Truncate(time.Second).Unix()
	f.s.SetClock(func() time.Time { return time.Unix(base, 0).UTC() })

	var wg sync.WaitGroup
	errs := make(chan error, 1)
	stop := make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				if got := f.s.NowUnix(); got < base {
					select {
					case errs <- domain.Fail(domain.Internal, "observed timestamp predated installed clock"):
					default:
					}
					return
				}
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range 8 {
			if err := f.s.SweepHealth(ctx); err != nil {
				select {
				case errs <- err:
				default:
				}
				return
			}
		}
	}()
	for i := int64(1); i <= 64; i++ {
		next := base + i
		f.s.SetClock(func() time.Time { return time.Unix(next, 0).UTC() })
	}
	close(stop)
	wg.Wait()
	select {
	case err := <-errs:
		t.Fatal(err)
	default:
	}
	if got := f.s.NowUnix(); got != base+64 {
		t.Fatalf("unexpected final store timestamp: got=%d want=%d", got, base+64)
	}
}
