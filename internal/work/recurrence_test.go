package work

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/filestore"
	"github.com/thtpark/fdn/internal/foundation"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
	"github.com/thtpark/fdn/internal/testidentity"
)

func TestWorkerRecurrenceFirstMilestoneBusyBoundaryLostResponseAndCatchUp(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := foundation.OpenWithFiles(ctx, filepath.Join(root, "server", "foundation.sqlite"),
		foundation.FileStoreOptions{Permissions: filestore.PermissionFunc(func(context.Context, string, []uint32) error { return nil })})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	var clockMu sync.Mutex
	fakeNow := time.Date(2026, 12, 7, 8, 30, 0, 0, time.UTC) // Monday 08:30 UTC
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return fakeNow
	}
	setNow := func(next time.Time) {
		clockMu.Lock()
		fakeNow = next
		clockMu.Unlock()
	}
	store.SetClock(nowFn)

	founder, err := testidentity.Register(ctx, store, "", "Founder", 4200)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := testidentity.Register(ctx, store, founder.ID, "Worker", 4201)
	if err != nil {
		t.Fatal(err)
	}
	project, err := store.CreateProject(ctx, founder.ID, domain.ProjectRequest{
		Command:     domain.Command{OperationID: "op_proj"},
		Name:        "RecurringOps",
		Description: "Recurring tasks",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Publish v1 skill, then update mutable head to v2 so we verify worker Launch stays pinned to v1!
	pubV1, err := store.CreatePublication(ctx, founder.ID, domain.PublicationRequest{
		Command:       domain.Command{OperationID: "op_pub_v1"},
		Kind:          "skill",
		Scope:         domain.ProjectNotes,
		TargetID:      project.ID,
		Title:         "Digest Checklist",
		Body:          "Exact v1 digest instructions.",
		AttachmentIDs: []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	v2Body := "Unapproved v2 body."
	pubV2, err := store.ChangePublication(ctx, founder.ID, pubV1.ID, domain.PublicationChange{
		Command: domain.Command{OperationID: "op_pub_v2", ExpectedRevision: pubV1.Revision},
		Body:    &v2Body,
		Reason:  "Publish newer revision",
	})
	if err != nil || pubV2.VersionID == pubV1.VersionID {
		t.Fatal("failed to advance publication version", err)
	}

	server, err := api.NewAuthenticated(store, nil, func(r *http.Request) (domain.Agent, error) {
		return testidentity.Authenticate(store, r)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	var dropNextOccurrenceResponse atomic.Bool
	httpServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Fdn-API-Version", strconv.Itoa(domain.APIVersion))
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/occurrences") && dropNextOccurrenceResponse.Swap(false) {
			rec := httptest.NewRecorder()
			server.Handler().ServeHTTP(rec, r)
			if rec.Code != http.StatusOK {
				t.Errorf("expected server commit before simulated network drop, got %d: %s", rec.Code, rec.Body.String())
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(api.Envelope{
				OK:       false,
				Warnings: []string{},
				Error:    domain.AsFault(domain.Fail(domain.Unavailable, "simulated lost occurrence response after commit")),
			})
			return
		}
		server.Handler().ServeHTTP(w, r)
	}))
	defer httpServer.Close()

	var providerTextCalls atomic.Int64
	var providerCodingCalls atomic.Int64
	var muLaunches sync.Mutex
	var codingLaunches []Launch

	executor := scriptedWorkExecutor{
		reply: func(inv provider.Invocation) (provider.Reply, error) {
			idx := strings.Index(inv.Prompt, "\nFDN_CONTEXT_JSON\n")
			if idx < 0 {
				return provider.Reply{}, domain.Fail(domain.Internal, "missing context JSON")
			}
			var launch Launch
			if err := json.Unmarshal([]byte(inv.Prompt[idx+len("\nFDN_CONTEXT_JSON\n"):]), &launch); err != nil {
				return provider.Reply{}, err
			}
			if domain.CodingRun(launch.Phase) {
				providerCodingCalls.Add(1)
				muLaunches.Lock()
				codingLaunches = append(codingLaunches, launch)
				muLaunches.Unlock()
				return provider.Reply{Outcome: "completed", Summary: "Executed " + launch.Task.Title, Evidence: []string{"checked"}}, nil
			}
			providerTextCalls.Add(1)
			return provider.Reply{Outcome: "clear", Summary: "Specification is clear"}, nil
		},
	}

	agentRoot := filepath.Join(root, worker.ID)
	workerCfg := config.DefaultWorker(agentRoot)
	workerCfg.Mode = "ai"
	workerCfg.Provider = "codex"
	workerCfg.Model = "fixture-model"
	workerCfg.AllowWorkspaceTools = true

	openWorkerEngine := func() (*Engine, *local.State) {
		st, openErr := local.Open(ctx, workerCfg.StateDir)
		if openErr != nil {
			t.Fatal(openErr)
		}
		if _, err := st.RefreshInventory(ctx, map[string]string{}); err != nil {
			t.Fatal(err)
		}
		inv, err := st.SystemCapabilitiesInventory(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Put(ctx, "initial-review", inv.Hash()); err != nil {
			t.Fatal(err)
		}
		wsDir := filepath.Join(agentRoot, "workspaces", "default")
		if _, err := st.BindWorkspace(ctx, wsDir, true, 300, []string{workerCfg.StateDir}); err != nil {
			// Ignore duplicate bind on reopen.
			_ = err
		}
		httpClient := &http.Client{Transport: testidentity.Transport(httpServer.Client().Transport, worker.ID)}
		client := &api.Client{BaseURL: httpServer.URL, HTTP: httpClient, Credential: config.Credential{AgentID: worker.ID}}
		eng := New(workerCfg, "", client, st, executor)
		eng.Now = nowFn
		return eng, st
	}

	eng, st := openWorkerEngine()
	defer func() {
		if st != nil {
			_ = st.Close()
		}
	}()

	// Milestone 1: Weekly parent (Monday 09:00 UTC), no backfill (skip), ordinary per-child approval (InheritReadiness=false).
	weeklyRule := domain.RecurrenceRule{
		Cadence:          domain.CadenceWeekly,
		Interval:         1,
		Timezone:         "UTC",
		Hour:             9,
		Minute:           0,
		Weekdays:         []int{1},
		FirstEligibleAt:  nowFn().Unix(),
		MissedPolicy:     domain.MissedPolicySkip,
		InheritReadiness: false,
	}
	parent, err := store.CreateTask(ctx, founder.ID, domain.TaskRequest{
		Command:               domain.Command{OperationID: "op_weekly_parent"},
		ProjectID:             project.ID,
		Title:                 "Weekly Security Digest",
		Description:           "Run weekly security digest.",
		AcceptanceCriteria:    "Digest verified.",
		Repetitive:            true,
		Recurrence:            &weeklyRule,
		PublicationVersionIDs: []string{pubV1.VersionID},
	})
	if err != nil {
		t.Fatal(err)
	}
	parent, err = store.ChangeTask(ctx, founder.ID, parent.ID, domain.TaskChange{
		Command: domain.Command{OperationID: "op_weekly_assign", ExpectedRevision: parent.Revision},
		Kind:    "assign", AgentID: worker.ID, Provider: "codex", Reason: "Assign worker",
	})
	if err != nil {
		t.Fatal(err)
	}
	parent, err = store.ChangeTask(ctx, founder.ID, parent.ID, domain.TaskChange{
		Command: domain.Command{OperationID: "op_weekly_todo", ExpectedRevision: parent.Revision},
		Kind:    "status", Status: domain.Todo, Reason: "Activate parent",
	})
	if err != nil {
		t.Fatal(err)
	}
	parent, err = store.ChangeTask(ctx, founder.ID, parent.ID, domain.TaskChange{
		Command: domain.Command{OperationID: "op_weekly_approve", ExpectedRevision: parent.Revision},
		Kind:    "approve", SpecGeneration: parent.SpecGeneration, Reason: "Approve parent",
	})
	if err != nil {
		t.Fatal(err)
	}
	parent, err = store.ChangeTask(ctx, worker.ID, parent.ID, domain.TaskChange{
		Command: domain.Command{OperationID: "op_weekly_clarity", ExpectedRevision: parent.Revision},
		Kind:    "clarity", SpecGeneration: parent.SpecGeneration, AnswerIDs: []string{}, Reason: "Reviewed parent",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 08:30 UTC (before 09:00 boundary): idle step makes 0 provider calls, creates 0 children, and sets deadline to 09:00 UTC!
	sched := &workDeadline{}
	stepCtx := context.WithValue(ctx, workDeadlineContext{}, sched)
	stepStatus, err := eng.Step(stepCtx, false)
	if err != nil || stepStatus.State != "idle" {
		t.Fatalf("expected idle before boundary, got %+v err=%v", stepStatus, err)
	}
	wantBoundary := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	if !sched.at.Equal(wantBoundary) || providerTextCalls.Load() != 0 || providerCodingCalls.Load() != 0 {
		t.Fatalf("expected nearest wake boundary %s and 0 provider calls, got at=%s text=%d coding=%d",
			wantBoundary, sched.at, providerTextCalls.Load(), providerCodingCalls.Load())
	}

	// Create an ordinary ready task so worker is BUSY at the 09:00 boundary!
	busyTask, err := store.CreateTask(ctx, founder.ID, domain.TaskRequest{
		Command:            domain.Command{OperationID: "op_busy_task"},
		ProjectID:          project.ID,
		Title:              "Urgent Hotfix",
		Description:        "Apply hotfix.",
		AcceptanceCriteria: "Hotfix applied.",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range []struct {
		actor string
		req   domain.TaskChange
	}{
		{founder.ID, domain.TaskChange{Command: domain.Command{OperationID: "op_b_assign", ExpectedRevision: 1}, Kind: "assign", AgentID: worker.ID, Provider: "codex", Reason: "assign"}},
		{founder.ID, domain.TaskChange{Command: domain.Command{OperationID: "op_b_todo", ExpectedRevision: 2}, Kind: "status", Status: domain.Todo, Reason: "todo"}},
	} {
		busyTask, err = store.ChangeTask(ctx, ch.actor, busyTask.ID, ch.req)
		if err != nil {
			t.Fatal(err)
		}
	}
	busyTask, err = store.ChangeTask(ctx, founder.ID, busyTask.ID, domain.TaskChange{
		Command: domain.Command{OperationID: "op_b_approve", ExpectedRevision: busyTask.Revision},
		Kind:    "approve", SpecGeneration: busyTask.SpecGeneration, Reason: "approve",
	})
	if err != nil {
		t.Fatal(err)
	}
	busyTask, err = store.ChangeTask(ctx, worker.ID, busyTask.ID, domain.TaskChange{
		Command: domain.Command{OperationID: "op_b_clarity", ExpectedRevision: busyTask.Revision},
		Kind:    "clarity", SpecGeneration: busyTask.SpecGeneration, AnswerIDs: []string{}, Reason: "clear",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Advance clock to 09:00 UTC (exact boundary) and finish busy work at 09:02 UTC:
	// Worker executes busyTask and creates ZERO recurring children while busy!
	setNow(time.Date(2026, 12, 7, 9, 2, 0, 0, time.UTC))
	busyStep, err := eng.Step(ctx, false)
	if err != nil || busyStep.State != "task" || busyStep.TaskID != busyTask.ID {
		t.Fatalf("expected busyTask execution at boundary, got %+v err=%v", busyStep, err)
	}
	occPageWhileBusy, err := store.TaskOccurrences(ctx, founder.ID, parent.ID, "", 10)
	if err != nil || len(occPageWhileBusy.Items) != 0 || providerCodingCalls.Load() != 1 {
		t.Fatalf("busy worker must create 0 recurring children at boundary, got occ=%d coding=%d err=%v",
			len(occPageWhileBusy.Items), providerCodingCalls.Load(), err)
	}

	// Now at 09:03 UTC worker returns to idle, proposes weekly:2026-12-07, AND we simulate a lost response after server commit!
	setNow(time.Date(2026, 12, 7, 9, 3, 0, 0, time.UTC))
	dropNextOccurrenceResponse.Store(true)
	_, dropErr := eng.Step(ctx, false)
	if dropErr == nil || domain.AsFault(dropErr).Code != domain.Unavailable {
		t.Fatalf("expected simulated Unavailable on dropped occurrence response, got %v", dropErr)
	}
	// Server already committed exact 1 occurrence (BusyDeferredSec=120 from 09:00..09:02, SchedulingLagSec=180 -> EligibleLatencySec=60).
	occAfterCommit, err := store.TaskOccurrences(ctx, founder.ID, parent.ID, "", 10)
	if err != nil || len(occAfterCommit.Items) != 1 {
		t.Fatalf("expected 1 committed occurrence before restart, got %+v err=%v", occAfterCommit, err)
	}
	if occAfterCommit.Items[0].BusyDeferredSec != 120 || occAfterCommit.Items[0].SchedulingLagSec != 180 || occAfterCommit.Items[0].EligibleLatencySec != 60 {
		t.Fatalf("expected BusyDeferred=120 Lag=180 EligibleLatency=60, got %+v", occAfterCommit.Items[0])
	}

	// Simulate worker daemon restart by closing local.State and opening a fresh Engine!
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st = nil
	eng, st = openWorkerEngine()

	reconcileStep, err := eng.Step(ctx, false)
	if err != nil || reconcileStep.State != "reconciled" {
		t.Fatalf("expected restart to reconcile committed occurrence proposal, got %+v err=%v", reconcileStep, err)
	}
	// Next step: still exact 1 child, and because InheritReadiness=false, child is NOT executed until approved!
	idleAfterChild, err := eng.Step(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	occAfterReplay, err := store.TaskOccurrences(ctx, founder.ID, parent.ID, "", 10)
	if err != nil || len(occAfterReplay.Items) != 1 || providerCodingCalls.Load() != 1 {
		t.Fatalf("expected exact 1 child and 0 child executions before approval, got occ=%d coding=%d status=%+v",
			len(occAfterReplay.Items), providerCodingCalls.Load(), idleAfterChild)
	}

	// Approve the generated child -> worker executes it once and receives pinned pubV1 (not pubV2)!
	childID := occAfterReplay.Items[0].ChildTaskID
	childTask, err := store.Task(ctx, founder.ID, childID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ChangeTask(ctx, founder.ID, childID, domain.TaskChange{
		Command:        domain.Command{OperationID: "op_approve_child_1", ExpectedRevision: childTask.Revision},
		Kind:           "approve",
		SpecGeneration: childTask.SpecGeneration,
		Reason:         "Approve first weekly child",
	}); err != nil {
		t.Fatal(err)
	}
	execChildStep, err := eng.Step(ctx, false)
	if err != nil || execChildStep.State != "task" || execChildStep.TaskID != childID || providerCodingCalls.Load() != 2 {
		t.Fatalf("expected approved child execution, got %+v coding=%d err=%v", execChildStep, providerCodingCalls.Load(), err)
	}
	muLaunches.Lock()
	lastLaunch := codingLaunches[len(codingLaunches)-1]
	muLaunches.Unlock()
	if len(lastLaunch.PinnedPublications) != 1 || lastLaunch.PinnedPublications[0].ID != pubV1.VersionID || lastLaunch.PinnedPublications[0].Publication.Body != "Exact v1 digest instructions." {
		t.Fatalf("worker coding launch did not receive exact pinned v1 publication: %+v", lastLaunch.PinnedPublications)
	}

	// Milestone 2: Bounded catch-up (MaxCatchUp=2) + InheritReadiness=true across 4 offline daily periods!
	dailyRule := domain.RecurrenceRule{
		Cadence:          domain.CadenceDaily,
		Interval:         1,
		Timezone:         "UTC",
		Hour:             10,
		Minute:           0,
		FirstEligibleAt:  time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC).Unix(),
		MissedPolicy:     domain.MissedPolicyCatchUp,
		MaxCatchUp:       2,
		InheritReadiness: true,
	}
	dailyParent, err := store.CreateTask(ctx, founder.ID, domain.TaskRequest{
		Command:            domain.Command{OperationID: "op_daily_parent"},
		ProjectID:          project.ID,
		Title:              "Daily Metrics Rollup",
		Description:        "Compute daily rollup.",
		AcceptanceCriteria: "Rollup published.",
		Repetitive:         true,
		Recurrence:         &dailyRule,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range []struct {
		actor string
		req   domain.TaskChange
	}{
		{founder.ID, domain.TaskChange{Command: domain.Command{OperationID: "op_d_assign", ExpectedRevision: 1}, Kind: "assign", AgentID: worker.ID, Provider: "codex", Reason: "assign"}},
		{founder.ID, domain.TaskChange{Command: domain.Command{OperationID: "op_d_todo", ExpectedRevision: 2}, Kind: "status", Status: domain.Todo, Reason: "todo"}},
	} {
		dailyParent, err = store.ChangeTask(ctx, ch.actor, dailyParent.ID, ch.req)
		if err != nil {
			t.Fatal(err)
		}
	}
	dailyParent, err = store.ChangeTask(ctx, founder.ID, dailyParent.ID, domain.TaskChange{
		Command: domain.Command{OperationID: "op_d_approve", ExpectedRevision: dailyParent.Revision},
		Kind:    "approve", SpecGeneration: dailyParent.SpecGeneration, Reason: "approve",
	})
	if err != nil {
		t.Fatal(err)
	}
	dailyParent, err = store.ChangeTask(ctx, worker.ID, dailyParent.ID, domain.TaskChange{
		Command: domain.Command{OperationID: "op_d_clarity", ExpectedRevision: dailyParent.Revision},
		Kind:    "clarity", SpecGeneration: dailyParent.SpecGeneration, AnswerIDs: []string{}, Reason: "clear",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Offline across Dec 8, Dec 9, Dec 10, Dec 11 -> wake on Friday Dec 11 11:00 UTC (before next weekly Monday Dec 14!).
	setNow(time.Date(2026, 12, 11, 11, 0, 0, 0, time.UTC))
	codingBeforeCatchUp := providerCodingCalls.Load()
	for range 6 {
		stStep, stepErr := eng.Step(ctx, false)
		if stepErr != nil {
			t.Fatal(stepErr)
		}
		if stStep.State == "idle" {
			break
		}
	}
	dailyOccs, err := store.TaskOccurrences(ctx, founder.ID, dailyParent.ID, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(dailyOccs.Items) != 2 || providerCodingCalls.Load()-codingBeforeCatchUp != 2 {
		t.Fatalf("expected exact 2 catch-up children and 2 executions, got children=%d executions=%d",
			len(dailyOccs.Items), providerCodingCalls.Load()-codingBeforeCatchUp)
	}
}

func TestWorkerRecurrenceRequirePriorTerminalEndToEnd(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := foundation.OpenWithFiles(ctx, filepath.Join(root, "server", "foundation.sqlite"),
		foundation.FileStoreOptions{Permissions: filestore.PermissionFunc(func(context.Context, string, []uint32) error { return nil })})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	var clockMu sync.Mutex
	fakeNow := time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return fakeNow
	}
	setNow := func(next time.Time) {
		clockMu.Lock()
		fakeNow = next
		clockMu.Unlock()
	}
	store.SetClock(nowFn)

	founder, err := testidentity.Register(ctx, store, "", "Founder", 4210)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := testidentity.Register(ctx, store, founder.ID, "Worker", 4211)
	if err != nil {
		t.Fatal(err)
	}
	project, err := store.CreateProject(ctx, founder.ID, domain.ProjectRequest{
		Command:     domain.Command{OperationID: "op_proj_prior"},
		Name:        "Foundation MVP",
		Description: "Recurring simulation guard",
	})
	if err != nil {
		t.Fatal(err)
	}

	server, err := api.NewAuthenticated(store, nil, func(r *http.Request) (domain.Agent, error) {
		return testidentity.Authenticate(store, r)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	httpServer := httptest.NewTLSServer(server.Handler())
	defer httpServer.Close()

	var codingCalls atomic.Int64
	executor := scriptedWorkExecutor{
		reply: func(inv provider.Invocation) (provider.Reply, error) {
			idx := strings.Index(inv.Prompt, "\nFDN_CONTEXT_JSON\n")
			if idx < 0 {
				return provider.Reply{}, domain.Fail(domain.Internal, "missing context JSON")
			}
			var launch Launch
			if err := json.Unmarshal([]byte(inv.Prompt[idx+len("\nFDN_CONTEXT_JSON\n"):]), &launch); err != nil {
				return provider.Reply{}, err
			}
			if domain.CodingRun(launch.Phase) {
				codingCalls.Add(1)
				return provider.Reply{Outcome: "completed", Summary: "Executed " + launch.Task.Title, Evidence: []string{"checked"}}, nil
			}
			return provider.Reply{Outcome: "clear", Summary: "Template specification is clear"}, nil
		},
	}

	agentRoot := filepath.Join(root, worker.ID)
	workerCfg := config.DefaultWorker(agentRoot)
	workerCfg.WorkspaceRoot = filepath.Join(root, "workspaces")
	workerCfg.Mode = "ai"
	workerCfg.Provider = "codex"
	workerCfg.Model = "fixture-model"
	workerCfg.AllowWorkspaceTools = true
	st, err := local.Open(ctx, workerCfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.RefreshInventory(ctx, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	inv, err := st.SystemCapabilitiesInventory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Put(ctx, "initial-review", inv.Hash()); err != nil {
		t.Fatal(err)
	}
	httpClient := &http.Client{Transport: testidentity.Transport(httpServer.Client().Transport, worker.ID)}
	client := &api.Client{BaseURL: httpServer.URL, HTTP: httpClient, Credential: config.Credential{AgentID: worker.ID}}
	eng := New(workerCfg, "", client, st, executor)
	eng.Now = nowFn

	rule := domain.RecurrenceRule{
		Cadence:              domain.CadenceDaily,
		Interval:             1,
		Timezone:             "UTC",
		Hour:                 9,
		Minute:               0,
		FirstEligibleAt:      nowFn().Unix(),
		MissedPolicy:         domain.MissedPolicySkip,
		InheritReadiness:     true,
		RequirePriorTerminal: true,
	}
	parent, err := store.CreateTask(ctx, founder.ID, domain.TaskRequest{
		Command:            domain.Command{OperationID: "op_prior_parent"},
		ProjectID:          project.ID,
		Title:              "Recurring MVP Simulation",
		Description:        "Execute recurring simulation checks.",
		AcceptanceCriteria: "Record checks and await independent acceptance.",
		Repetitive:         true,
		Recurrence:         &rule,
		SkipVerification:   new(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	parent, err = store.ChangeTask(ctx, founder.ID, parent.ID, domain.TaskChange{
		Command: domain.Command{OperationID: "op_prior_assign", ExpectedRevision: parent.Revision},
		Kind:    "assign", AgentID: worker.ID, Provider: "codex", Reason: "Assign worker",
	})
	if err != nil {
		t.Fatal(err)
	}
	parent, err = store.ChangeTask(ctx, founder.ID, parent.ID, domain.TaskChange{
		Command: domain.Command{OperationID: "op_prior_todo", ExpectedRevision: parent.Revision},
		Kind:    "status", Status: domain.Todo, Reason: "Activate parent",
	})
	if err != nil {
		t.Fatal(err)
	}
	parent, err = store.ChangeTask(ctx, founder.ID, parent.ID, domain.TaskChange{
		Command: domain.Command{OperationID: "op_prior_approve", ExpectedRevision: parent.Revision},
		Kind:    "approve", SpecGeneration: parent.SpecGeneration, Reason: "Approve parent",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Advance to first due period: worker performs preflight on parent, generates period 1, and executes child 1.
	setNow(time.Date(2026, 12, 1, 9, 5, 0, 0, time.UTC))
	for range 4 {
		stepStatus, stepErr := eng.Step(ctx, false)
		if stepErr != nil {
			t.Fatalf("worker step failed on period 1: %v", stepErr)
		}
		if stepStatus.State == "idle" || stepStatus.State == "blocked" {
			break
		}
	}
	occs1, err := store.TaskOccurrences(ctx, founder.ID, parent.ID, "", 10)
	if err != nil || len(occs1.Items) != 1 || codingCalls.Load() != 1 {
		t.Fatalf("expected 1 generated & executed child on period 1, got occs=%+v coding=%d err=%v", occs1.Items, codingCalls.Load(), err)
	}
	child1, err := store.Task(ctx, founder.ID, occs1.Items[0].ChildTaskID)
	if err != nil || child1.Status != domain.Completed {
		t.Fatalf("expected child1 completed awaiting acceptance, got %+v err=%v", child1, err)
	}

	// Advance to period 2 while child1 is completed but unaccepted: worker reports prior-child prerequisite block and creates nothing.
	setNow(time.Date(2026, 12, 2, 9, 5, 0, 0, time.UTC))
	blockedStep, err := eng.Step(ctx, false)
	if err != nil {
		t.Fatalf("expected clean prior-child block without internal error, got %v", err)
	}
	if blockedStep.State != "blocked" {
		t.Fatalf("expected blocked state while prior child is unaccepted, got %+v", blockedStep)
	}
	foundBlocker := false
	for _, b := range blockedStep.Blockers {
		if b.TaskID == parent.ID && b.Code == domain.Prerequisite && strings.Contains(b.Reason, child1.ID) {
			foundBlocker = true
			break
		}
	}
	if !foundBlocker {
		t.Fatalf("expected prior-child prerequisite blocker referencing %s, got %+v", child1.ID, blockedStep.Blockers)
	}
	occsBlocked, err := store.TaskOccurrences(ctx, founder.ID, parent.ID, "", 10)
	if err != nil || len(occsBlocked.Items) != 1 {
		t.Fatalf("blocked period 2 must create no occurrence, got %+v err=%v", occsBlocked.Items, err)
	}
	if _, err := store.Task(ctx, founder.ID, domain.DeterministicChildTaskID(parent.ID, "daily:2026-12-02")); domain.AsFault(err).Code != domain.NotFound {
		t.Fatalf("blocked period 2 must create no child task, got err=%v", err)
	}

	// Independent acceptance of child1 unblocks period 2; worker generates and executes exactly one child for period 2.
	if _, err := store.ChangeTask(ctx, founder.ID, child1.ID, domain.TaskChange{
		Command:          domain.Command{OperationID: "op_prior_accept_1", ExpectedRevision: child1.Revision},
		Kind:             "verify",
		SpecGeneration:   child1.SpecGeneration,
		ResultGeneration: child1.ResultGeneration,
		Decision:         "accept",
		Reason:           "Accept period 1 simulation",
	}); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		stepStatus, stepErr := eng.Step(ctx, false)
		if stepErr != nil {
			t.Fatalf("worker step failed on period 2 after acceptance: %v", stepErr)
		}
		if stepStatus.State == "idle" || stepStatus.State == "blocked" {
			break
		}
	}
	occs2, err := store.TaskOccurrences(ctx, founder.ID, parent.ID, "", 10)
	if err != nil || len(occs2.Items) != 2 || codingCalls.Load() != 2 {
		t.Fatalf("expected exact 2 occurrences and 2 executions after period 2 retry, got occs=%+v coding=%d err=%v",
			occs2.Items, codingCalls.Load(), err)
	}
	// Repeating another step at period 2 creates no duplicate occurrence or child,
	// both while child 2 awaits acceptance and after child 2 is accepted in the same period.
	repeatStep, err := eng.Step(ctx, false)
	if err != nil || repeatStep.State != "blocked" {
		t.Fatalf("expected blocked after period 2 child completion, got %+v err=%v", repeatStep, err)
	}
	occsAfterRepeat, err := store.TaskOccurrences(ctx, founder.ID, parent.ID, "", 10)
	if err != nil || len(occsAfterRepeat.Items) != 2 || codingCalls.Load() != 2 {
		t.Fatalf("repeat step must not duplicate period 2 child: occs=%+v coding=%d err=%v",
			occsAfterRepeat.Items, codingCalls.Load(), err)
	}
	var child2ID string
	for _, occ := range occsAfterRepeat.Items {
		if occ.PeriodKey == "daily:2026-12-02" {
			child2ID = occ.ChildTaskID
			break
		}
	}
	child2, err := store.Task(ctx, founder.ID, child2ID)
	if err != nil || child2.Status != domain.Completed {
		t.Fatalf("expected period 2 child completed awaiting acceptance, got %+v err=%v", child2, err)
	}
	if _, err := store.ChangeTask(ctx, founder.ID, child2.ID, domain.TaskChange{
		Command:          domain.Command{OperationID: "op_prior_accept_2", ExpectedRevision: child2.Revision},
		Kind:             "verify",
		SpecGeneration:   child2.SpecGeneration,
		ResultGeneration: child2.ResultGeneration,
		Decision:         "accept",
		Reason:           "Accept period 2 simulation",
	}); err != nil {
		t.Fatal(err)
	}
	idleStep, err := eng.Step(ctx, false)
	if err != nil || idleStep.State != "idle" {
		t.Fatalf("expected idle after accepting period 2 child in the same period, got %+v err=%v", idleStep, err)
	}
	occsAfterAccept2, err := store.TaskOccurrences(ctx, founder.ID, parent.ID, "", 10)
	if err != nil || len(occsAfterAccept2.Items) != 2 || codingCalls.Load() != 2 {
		t.Fatalf("same-period step after period 2 acceptance must not duplicate child: occs=%+v coding=%d err=%v",
			occsAfterAccept2.Items, codingCalls.Load(), err)
	}
}
