package work

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/device"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/filestore"
	"github.com/thtpark/fdn/internal/foundation"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
	"github.com/thtpark/fdn/internal/testidentity"
)

type supportEscalationFixture struct {
	t          *testing.T
	root       string
	dbPath     string
	nowUnix    atomic.Int64
	store      *foundation.Store
	apiServer  *api.Server
	httpServer *httptest.Server
	founder    domain.Agent
	owner      domain.Agent
	helper     domain.Agent
	backup     domain.Agent
	delegate1  domain.Agent
	delegate2  domain.Agent
	project    domain.Project
	engines    map[string]*Engine
	seq        map[string]int64
}

func (f *supportEscalationFixture) now() time.Time {
	return time.Unix(f.nowUnix.Load(), 0).UTC()
}

func (f *supportEscalationFixture) setNow(t time.Time) {
	f.nowUnix.Store(t.Unix())
}

func (f *supportEscalationFixture) advance(d time.Duration) {
	f.nowUnix.Add(int64(d / time.Second))
}

func newSupportEscalationFixture(t *testing.T, twoDelegates bool) *supportEscalationFixture {
	t.Helper()
	ctx := t.Context()
	root := t.TempDir()
	f := &supportEscalationFixture{
		t:       t,
		root:    root,
		dbPath:  filepath.Join(root, "server", "foundation.sqlite"),
		engines: map[string]*Engine{},
		seq:     map[string]int64{},
	}
	f.setNow(time.Date(2027, 1, 3, 12, 0, 0, 0, time.UTC))
	f.startServer(t)

	var err error
	f.founder, err = testidentity.Register(ctx, f.store, "", "Founder", 4400)
	if err != nil {
		t.Fatal(err)
	}
	f.owner, err = testidentity.Register(ctx, f.store, f.founder.ID, "Owner", 4401)
	if err != nil {
		t.Fatal(err)
	}
	f.helper, err = testidentity.Register(ctx, f.store, f.founder.ID, "Helper", 4402)
	if err != nil {
		t.Fatal(err)
	}
	f.backup, err = testidentity.Register(ctx, f.store, f.founder.ID, "Backup", 4403)
	if err != nil {
		t.Fatal(err)
	}
	dA, err := testidentity.Register(ctx, f.store, f.founder.ID, "DelegateA", 4404)
	if err != nil {
		t.Fatal(err)
	}
	var dB domain.Agent
	if twoDelegates {
		dB, err = testidentity.Register(ctx, f.store, f.founder.ID, "DelegateB", 4405)
		if err != nil {
			t.Fatal(err)
		}
	}

	p, err := f.store.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{
		Command: domain.Command{OperationID: domain.NewID("proj")},
		Name:    "Instrumentation",
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err = f.store.Delegate(ctx, f.founder.ID, p.ID, domain.GrantRequest{
		Command: domain.Command{OperationID: domain.NewID("del"), ExpectedRevision: p.Revision},
		AgentID: dA.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if twoDelegates {
		p, err = f.store.Delegate(ctx, f.founder.ID, p.ID, domain.GrantRequest{
			Command: domain.Command{OperationID: domain.NewID("del"), ExpectedRevision: p.Revision},
			AgentID: dB.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		var ordered []domain.Agent
		for _, id := range p.Delegates {
			if id == dA.ID {
				ordered = append(ordered, dA)
			} else if id == dB.ID {
				ordered = append(ordered, dB)
			}
		}
		if len(ordered) != 2 {
			t.Fatalf("expected 2 delegates in order, got %+v", p.Delegates)
		}
		f.delegate1, f.delegate2 = ordered[0], ordered[1]
	} else {
		f.delegate1 = dA
	}

	routes := []domain.SupportRoute{{
		Capability: "Instrument calibration",
		AgentIDs:   []string{f.helper.ID, f.backup.ID},
		Automatic:  false,
	}}
	p, err = f.store.ChangeProject(ctx, f.founder.ID, p.ID, domain.ProjectChange{
		Command:       domain.Command{OperationID: domain.NewID("routes"), ExpectedRevision: p.Revision},
		Reason:        "Configure calibration helpers",
		SupportRoutes: &routes,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.project = p

	t.Cleanup(func() {
		for _, eng := range f.engines {
			if eng != nil && eng.State != nil {
				_ = eng.State.Close()
			}
		}
		f.stopServer()
	})
	return f
}

func (f *supportEscalationFixture) startServer(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	store, err := foundation.OpenWithFiles(ctx, f.dbPath, foundation.FileStoreOptions{
		Permissions: filestore.PermissionFunc(func(context.Context, string, []uint32) error { return nil }),
	})
	if err != nil {
		t.Fatal(err)
	}
	store.SetClock(func() time.Time { return f.now() })
	server, err := api.NewAuthenticated(store, nil, func(r *http.Request) (domain.Agent, error) {
		return testidentity.Authenticate(store, r)
	})
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	httpServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Fdn-API-Version", strconv.Itoa(domain.APIVersion))
		server.Handler().ServeHTTP(w, r)
	}))
	f.store, f.apiServer, f.httpServer = store, server, httpServer
	for id, eng := range f.engines {
		eng.Client.BaseURL = httpServer.URL
		eng.Client.HTTP.Transport = testidentity.Transport(httpServer.Client().Transport, id)
	}
}

func (f *supportEscalationFixture) stopServer() {
	if f.httpServer != nil {
		f.httpServer.Close()
		f.httpServer = nil
	}
	if f.apiServer != nil {
		f.apiServer.Close()
		f.apiServer = nil
	}
	if f.store != nil {
		_ = f.store.Close()
		f.store = nil
	}
}

func (f *supportEscalationFixture) reopenServer(t *testing.T) {
	t.Helper()
	f.stopServer()
	f.startServer(t)
}

func (f *supportEscalationFixture) openEngine(t *testing.T, agent domain.Agent, exec provider.Executor) *Engine {
	t.Helper()
	ctx := t.Context()
	if prev := f.engines[agent.ID]; prev != nil && prev.State != nil {
		_ = prev.State.Close()
	}
	agentRoot := filepath.Join(f.root, agent.ID)
	c := config.DefaultWorker(agentRoot)
	c.Mode = agent.Mode
	c.Provider = "codex"
	c.Model = "fixture-model"
	c.AutomaticProviderUpdates = false
	st, err := local.Open(ctx, c.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	var reviewed string
	found, err := st.Get(ctx, "initial-review", &reviewed)
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		inv, err := st.RefreshInventory(ctx, map[string]string{})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Put(ctx, "initial-review", inv.Hash()); err != nil {
			t.Fatal(err)
		}
	}
	httpClient := &http.Client{Transport: testidentity.Transport(f.httpServer.Client().Transport, agent.ID)}
	client := &api.Client{BaseURL: f.httpServer.URL, HTTP: httpClient, Credential: config.Credential{AgentID: agent.ID}}
	eng := New(c, "", client, st, exec)
	eng.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	eng.Now = func() time.Time { return f.now() }
	f.engines[agent.ID] = eng
	return eng
}

func (f *supportEscalationFixture) publishHealth(t *testing.T, agentID string, mutate func(*domain.WorkerHealth)) {
	t.Helper()
	f.seq[agentID]++
	at := f.now().Unix()
	h := domain.WorkerHealth{
		Version: domain.WorkerHealthVersion, Sequence: f.seq[agentID], ObservedAt: at,
		Mode: "ai", PreferredProvider: "codex", Provider: "codex", ProviderVersion: "1.0.0", Model: "fixture-model",
		Authentication: "authenticated", AuthenticationObservedAt: at,
		Phase: "idle", PhaseStartedAt: at, LastProgressAt: at, Problems: []domain.HealthProblem{},
	}
	if mutate != nil {
		mutate(&h)
	}
	if _, err := f.store.HeartbeatWithHealth(t.Context(), agentID, &h); err != nil {
		t.Fatal(err)
	}
}

func (f *supportEscalationFixture) publishAllHealthy(t *testing.T) {
	t.Helper()
	f.publishHealth(t, f.owner.ID, nil)
	f.publishHealth(t, f.helper.ID, nil)
	f.publishHealth(t, f.backup.ID, nil)
	f.publishHealth(t, f.delegate1.ID, nil)
	if f.delegate2.ID != "" {
		f.publishHealth(t, f.delegate2.ID, nil)
	}
}

func (f *supportEscalationFixture) pullUpdates(t *testing.T, eng *Engine) ([]domain.Update, bool) {
	t.Helper()
	ctx := t.Context()
	cp, err := eng.updateCheckpoint(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	page, err := api.Call[domain.Page[domain.Update]](ctx, eng.Client, http.MethodGet, updatePath(cp.Cursor, false), nil)
	if err != nil {
		t.Fatal(err)
	}
	wake := make(chan struct{}, 1)
	if err := eng.receiveUpdates(ctx, page, cp.Cursor == "", wake, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-wake:
		return page.Items, true
	default:
		return page.Items, false
	}
}

func (f *supportEscalationFixture) inboxByKind(t *testing.T, actor, kind string) []domain.Message {
	t.Helper()
	page, err := f.store.Inbox(t.Context(), actor, "", 100, false)
	if err != nil {
		t.Fatal(err)
	}
	var out []domain.Message
	for _, m := range page.Items {
		if m.Origin == "service" && m.Kind == kind {
			out = append(out, m)
		}
	}
	return out
}

func (f *supportEscalationFixture) supportInbox(t *testing.T, actor string) []domain.Message {
	t.Helper()
	var out []domain.Message
	for _, m := range f.inboxByKind(t, actor, "health") {
		if domain.IsSupportMessageID(m.ID) {
			out = append(out, m)
		}
	}
	return out
}

func (f *supportEscalationFixture) createAssignedSupport(t *testing.T, assignHelper, approveChild bool) (domain.Task, domain.Task) {
	t.Helper()
	ctx := t.Context()
	parent, err := f.store.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
		Command:            domain.Command{OperationID: domain.NewID("parent")},
		ProjectID:          f.project.ID,
		Title:              "Calibrate reference sensor",
		Description:        "Deliver a verified calibration certificate.",
		AcceptanceCriteria: "Reference reading confirmed and documented.",
		Priority:           domain.RankP1,
		Importance:         3,
		Provider:           "codex",
		Model:              "fixture-model",
	})
	if err != nil {
		t.Fatal(err)
	}
	parent, err = f.store.ChangeTask(ctx, f.founder.ID, parent.ID, domain.TaskChange{
		Command:  domain.Command{OperationID: domain.NewID("assign-parent"), ExpectedRevision: parent.Revision},
		Kind:     "assign",
		AgentID:  f.owner.ID,
		Provider: "codex",
		Model:    "fixture-model",
		Reason:   "Assign parent owner",
	})
	if err != nil {
		t.Fatal(err)
	}
	parent, err = f.store.ChangeTask(ctx, f.founder.ID, parent.ID, domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("todo-parent"), ExpectedRevision: parent.Revision},
		Kind:    "status",
		Status:  domain.Todo,
		Reason:  "Move parent to todo",
	})
	if err != nil {
		t.Fatal(err)
	}
	parent, err = f.store.ChangeTask(ctx, f.founder.ID, parent.ID, domain.TaskChange{
		Command:        domain.Command{OperationID: domain.NewID("finish-it"), ExpectedRevision: parent.Revision},
		Kind:           "completion-mode",
		CompletionMode: domain.CompletionFinishIt,
		Reason:         "Owner sees calibration through to completion",
	})
	if err != nil {
		t.Fatal(err)
	}
	parent, err = f.store.ChangeTask(ctx, f.founder.ID, parent.ID, domain.TaskChange{
		Command:        domain.Command{OperationID: domain.NewID("approve-parent"), ExpectedRevision: parent.Revision},
		Kind:           "approve",
		SpecGeneration: parent.SpecGeneration,
		ProjectEpoch:   f.project.Epoch,
		Reason:         "Parent ready",
	})
	if err != nil {
		t.Fatal(err)
	}
	parent, err = f.store.ChangeTask(ctx, f.owner.ID, parent.ID, domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("req-support"), ExpectedRevision: parent.Revision},
		Kind:    "request-support",
		Reason:  "Need independent instrument reading",
		SupportRequest: &domain.SupportRequest{
			Capability:         "Instrument calibration",
			Outcome:            "Confirm reference reading",
			AcceptanceCriteria: "Document observed reference value with units.",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(parent.SupportRequests) != 1 {
		t.Fatalf("expected 1 support request, got %+v", parent.SupportRequests)
	}
	child, err := f.store.Task(ctx, f.founder.ID, parent.SupportRequests[0].TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if assignHelper {
		child, err = f.store.ChangeTask(ctx, f.founder.ID, child.ID, domain.TaskChange{
			Command:  domain.Command{OperationID: domain.NewID("assign-child"), ExpectedRevision: child.Revision},
			Kind:     "assign",
			AgentID:  f.helper.ID,
			Provider: "codex",
			Model:    "fixture-model",
			Reason:   "Assign manual calibration helper",
		})
		if err != nil {
			t.Fatal(err)
		}
		child, err = f.store.ChangeTask(ctx, f.founder.ID, child.ID, domain.TaskChange{
			Command: domain.Command{OperationID: domain.NewID("todo-child"), ExpectedRevision: child.Revision},
			Kind:    "status",
			Status:  domain.Todo,
			Reason:  "Queue manual support task",
		})
		if err != nil {
			t.Fatal(err)
		}
		if approveChild {
			child, err = f.store.ChangeTask(ctx, f.founder.ID, child.ID, domain.TaskChange{
				Command:        domain.Command{OperationID: domain.NewID("approve-child"), ExpectedRevision: child.Revision},
				Kind:           "approve",
				SpecGeneration: child.SpecGeneration,
				ProjectEpoch:   f.project.Epoch,
				Reason:         "Approve support task",
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	parent, err = f.store.Task(ctx, f.founder.ID, parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	return parent, child
}

func (f *supportEscalationFixture) createReadyTask(t *testing.T, assignee string) domain.Task {
	t.Helper()
	ctx := t.Context()
	task, err := f.store.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
		Command:            domain.Command{OperationID: domain.NewID("task")},
		ProjectID:          f.project.ID,
		Title:              "Audit telemetry log",
		Description:        "Audit telemetry log integrity.",
		AcceptanceCriteria: "Integrity verified.",
		Priority:           domain.RankP2,
		Provider:           "codex",
		Model:              "fixture-model",
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err = f.store.ChangeTask(ctx, f.founder.ID, task.ID, domain.TaskChange{
		Command:  domain.Command{OperationID: domain.NewID("assign"), ExpectedRevision: task.Revision},
		Kind:     "assign",
		AgentID:  assignee,
		Provider: "codex",
		Model:    "fixture-model",
		Reason:   "Assign work",
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err = f.store.ChangeTask(ctx, f.founder.ID, task.ID, domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("todo"), ExpectedRevision: task.Revision},
		Kind:    "status",
		Status:  domain.Todo,
		Reason:  "Queue work",
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err = f.store.ChangeTask(ctx, f.founder.ID, task.ID, domain.TaskChange{
		Command:        domain.Command{OperationID: domain.NewID("approve"), ExpectedRevision: task.Revision},
		Kind:           "approve",
		SpecGeneration: task.SpecGeneration,
		ProjectEpoch:   f.project.Epoch,
		Reason:         "Approve work",
	})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func supportInspectionExecutor(calls *atomic.Int64, phases *[]string) provider.Executor {
	return scriptedWorkExecutor{reply: func(inv provider.Invocation) (provider.Reply, error) {
		calls.Add(1)
		var l Launch
		_, raw, _ := cutPromptContext(inv.Prompt)
		if err := json.Unmarshal([]byte(raw), &l); err != nil {
			return provider.Reply{}, err
		}
		if phases != nil {
			*phases = append(*phases, l.Phase)
		}
		if l.Phase == "scope" || l.Phase == "acceptance" || l.Phase == "preflight" {
			return provider.Reply{Outcome: "clear", Summary: "Support coordination scope clear."}, nil
		}
		if l.Phase == domain.ExecutionRun {
			return provider.Reply{
				Outcome:  "completed",
				Summary:  "Reviewed support escalation, project routes and holds without altering parent ownership or releasing blocked support.",
				Evidence: []string{"verified support escalation and available project capability routes"},
			}, nil
		}
		return provider.Reply{Outcome: "responded", Summary: "Unexpected phase: " + l.Phase}, nil
	}}
}

func TestSupportEscalationCancelledChildControllerFollowUpAndRestartDedup(t *testing.T) {
	f := newSupportEscalationFixture(t, true)
	ctx := t.Context()
	f.publishAllHealthy(t)

	parent, child := f.createAssignedSupport(t, true, true)

	var calls1, calls2 atomic.Int64
	var phases1, phases2 []string
	exec1 := supportInspectionExecutor(&calls1, &phases1)
	exec2 := supportInspectionExecutor(&calls2, &phases2)
	eng1 := f.openEngine(t, f.delegate1, exec1)
	eng2 := f.openEngine(t, f.delegate2, exec2)
	engFounder := f.openEngine(t, f.founder, scriptedWorkExecutor{reply: func(provider.Invocation) (provider.Reply, error) {
		t.Fatal("founder engine must not run inference")
		return provider.Reply{}, nil
	}})

	// Establish initial update cursors before cancellation.
	f.pullUpdates(t, eng1)
	f.pullUpdates(t, eng2)
	f.pullUpdates(t, engFounder)

	// Verify updateRoutes keeps ordinary health notices non-inferencing while routing support notices to work.
	if got := updateRoutes(domain.Update{Topic: "message", SourceID: domain.HealthMessageID("inc_1", "active", f.delegate1.ID)}, f.delegate1.ID); got != 0 {
		t.Fatalf("ordinary health notice should route to 0, got %v", got)
	}
	if got := updateRoutes(domain.Update{Topic: "message", SourceID: domain.SupportMessageID("inc_1", f.delegate1.ID)}, f.delegate1.ID); got != updateWork {
		t.Fatalf("support notice should route to updateWork, got %v", got)
	}

	// Cancel the supporting child -> actionable support escalation emitted to active AI delegates.
	eng1.nextManagementAt.Store(f.now().Add(5 * time.Minute).Unix())
	eng2.nextManagementAt.Store(f.now().Add(5 * time.Minute).Unix())
	child, err := f.store.ChangeTask(ctx, f.founder.ID, child.ID, domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("cancel-child"), ExpectedRevision: child.Revision},
		Kind:    "status",
		Status:  domain.CancelledStatus,
		Reason:  "Supporter cancelled before completion",
	})
	if err != nil {
		t.Fatal(err)
	}

	msgs1 := f.supportInbox(t, f.delegate1.ID)
	msgs2 := f.supportInbox(t, f.delegate2.ID)
	if len(msgs1) != 1 || len(msgs2) != 1 || msgs1[0].ResponseRequest || msgs2[0].ResponseRequest {
		t.Fatalf("expected 1 support notice per delegate, got d1=%+v d2=%+v", msgs1, msgs2)
	}
	msg1, msg2 := msgs1[0], msgs2[0]

	updates1, woke1 := f.pullUpdates(t, eng1)
	if !woke1 || eng1.nextManagementAt.Load() != 0 {
		t.Fatalf("support notice did not wake delegate1 or reset management cooldown: woke=%v next=%d updates=%+v", woke1, eng1.nextManagementAt.Load(), updates1)
	}
	if !slices.ContainsFunc(updates1, func(u domain.Update) bool { return u.Topic == "message" && u.SourceID == msg1.ID }) {
		t.Fatalf("update feed missed support notice %s: %+v", msg1.ID, updates1)
	}

	// Ordinary message scan skips support notices (no inference, no interactive reply).
	if acted, err := eng1.messages(ctx, eng1.Config, true, false); err != nil || acted {
		t.Fatalf("scanMessages should skip support notice, got acted=%v err=%v", acted, err)
	}
	if calls1.Load() != 0 {
		t.Fatalf("unexpected inference during message scan: %d", calls1.Load())
	}

	// Delegate1's Step schedules exactly ONE scoped follow-up task and atomically expires delegate2's notice.
	st1, err := eng1.Step(ctx, false)
	if err != nil || st1.State != "task" || st1.TaskID == "" {
		t.Fatalf("delegate1 failed to schedule support follow-up: st=%+v err=%v", st1, err)
	}
	insp, err := f.store.Task(ctx, f.delegate1.ID, st1.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	wantKey := domain.SupportEscalationKey(f.project, msg1.ID, f.delegate1.ID)
	if insp.ManagementKey != wantKey || insp.RelatedTaskID != child.ID || insp.IncidentID == "" ||
		insp.AssigneeID != f.delegate1.ID || insp.Priority != domain.RankP1 || insp.Importance < 3 ||
		insp.SkipVerification == nil || !*insp.SkipVerification {
		t.Fatalf("unexpected support follow-up task: %+v", insp)
	}
	gotMsg1, err := f.store.Message(ctx, f.delegate1.ID, msg1.ID)
	if err != nil || gotMsg1.State != "deferred" {
		t.Fatalf("expected msg1=deferred after task creation, got %+v err=%v", gotMsg1, err)
	}
	gotMsg2, err := f.store.Message(ctx, f.delegate2.ID, msg2.ID)
	if err != nil || gotMsg2.State != "stale" {
		t.Fatalf("expected sibling msg2=stale after delegate1 claimed episode, got %+v err=%v", gotMsg2, err)
	}

	// Delegate2's Step must create ZERO tasks and make ZERO provider calls.
	eng2.nextManagementAt.Store(0)
	if st2, err := eng2.Step(ctx, false); err != nil || st2.TaskID != "" {
		t.Fatalf("delegate2 duplicated follow-up after episode claim: st=%+v err=%v", st2, err)
	}
	if calls2.Load() != 0 {
		t.Fatalf("delegate2 invoked provider after sibling claim: %d", calls2.Load())
	}

	// Restart BOTH server SQLite store and delegate engines before execution; unchanged scans must not duplicate.
	f.reopenServer(t)
	eng1 = f.openEngine(t, f.delegate1, exec1)
	eng2 = f.openEngine(t, f.delegate2, exec2)
	f.publishAllHealthy(t)
	if err := f.store.SweepHealth(ctx); err != nil {
		t.Fatal(err)
	}
	eng1.nextManagementAt.Store(0)
	if dupID, err := eng1.manageProject(ctx, f.delegate1, nil); err != nil || dupID != "" {
		t.Fatalf("restart caused duplicate follow-up: dupID=%q err=%v", dupID, err)
	}

	// Delegate1 executes its single scoped follow-up (preflight + execution); msg1 transitions deferred -> handled.
	for i := range 2 {
		st, err := eng1.Step(ctx, false)
		if err != nil || st.State != "task" || st.TaskID != insp.ID {
			t.Fatalf("delegate1 follow-up step %d failed: st=%+v err=%v", i, st, err)
		}
	}
	inspAfter, err := f.store.Task(ctx, f.delegate1.ID, insp.ID)
	if err != nil || inspAfter.Status != domain.Done {
		t.Fatalf("expected completed follow-up task, got %+v err=%v", inspAfter, err)
	}
	gotMsg1, err = f.store.Message(ctx, f.delegate1.ID, msg1.ID)
	if err != nil || gotMsg1.State != "handled" {
		t.Fatalf("expected msg1=handled after claim/execution, got %+v err=%v", gotMsg1, err)
	}
	if !slices.Contains(phases1, domain.ExecutionRun) {
		t.Fatalf("expected delegate1 execution phase, got %+v", phases1)
	}

	// Cancelled support NEVER released the parent; owner, priority, and pending dependency stay intact.
	parentAfter, err := f.store.Task(ctx, f.founder.ID, parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if parentAfter.AssigneeID != f.owner.ID || parentAfter.Priority != domain.RankP1 ||
		parentAfter.CompletionMode != domain.CompletionFinishIt ||
		!slices.Contains(parentAfter.PendingDependencies, child.ID) {
		t.Fatalf("cancelled support released or altered parent: %+v", parentAfter)
	}

	// Repeated sweeps and another full restart must not duplicate follow-ups or invoke providers again.
	callsAfterDone := calls1.Load()
	f.reopenServer(t)
	eng1 = f.openEngine(t, f.delegate1, exec1)
	eng2 = f.openEngine(t, f.delegate2, exec2)
	f.advance(2 * time.Minute)
	f.publishAllHealthy(t)
	if err := f.store.SweepHealth(ctx); err != nil {
		t.Fatal(err)
	}
	eng1.nextManagementAt.Store(0)
	eng2.nextManagementAt.Store(0)
	if st, err := eng1.Step(ctx, false); err != nil || st.TaskID != "" {
		t.Fatalf("delegate1 duplicated work after completion+restart: st=%+v err=%v", st, err)
	}
	if st, err := eng2.Step(ctx, false); err != nil || st.TaskID != "" {
		t.Fatalf("delegate2 duplicated work after completion+restart: st=%+v err=%v", st, err)
	}
	if calls1.Load() != callsAfterDone || calls2.Load() != 0 {
		t.Fatalf("unexpected extra provider calls after completion+restart: d1=%d (want %d) d2=%d", calls1.Load(), callsAfterDone, calls2.Load())
	}

	// Explicit authorized dismissal + replacement remains available and preserves historical record & invariants.
	parentAfter, err = f.store.ChangeTask(ctx, f.delegate1.ID, parentAfter.ID, domain.TaskChange{
		Command:       domain.Command{OperationID: domain.NewID("dismiss"), ExpectedRevision: parentAfter.Revision},
		Kind:          "dismiss-support",
		SupportTaskID: child.ID,
		Reason:        "Dismiss cancelled support before requesting replacement",
	})
	if err != nil {
		t.Fatal(err)
	}
	histChild, err := f.store.Task(ctx, f.founder.ID, child.ID)
	if err != nil || histChild.Status != domain.CancelledStatus || histChild.SupportFor == nil || !histChild.SupportFor.Dismissed {
		t.Fatalf("dismissed historical child not preserved: %+v err=%v", histChild, err)
	}
	parentAfter, err = f.store.ChangeTask(ctx, f.delegate1.ID, parentAfter.ID, domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("replace"), ExpectedRevision: parentAfter.Revision},
		Kind:    "request-support",
		Reason:  "Replace cancelled calibration support",
		SupportRequest: &domain.SupportRequest{
			Capability:         "Instrument calibration",
			Outcome:            "Confirm reference reading",
			AcceptanceCriteria: "Document observed reference value with units.",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(parentAfter.SupportRequests) != 1 || parentAfter.SupportRequests[0].TaskID == child.ID {
		t.Fatalf("expected replacement support child, got %+v", parentAfter.SupportRequests)
	}
	replacement, err := f.store.Task(ctx, f.founder.ID, parentAfter.SupportRequests[0].TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if replacement.Priority != domain.RankP1 || !replacement.Policy.IndependentReadiness || !replacement.Policy.IndependentVerification || replacement.SkipsVerification() {
		t.Fatalf("replacement support lost inherited priority or independent gates: %+v", replacement)
	}
}

func TestSupportEscalationUnavailableManualHelperControllerFollowUp(t *testing.T) {
	t.Run("paused-helper-skips-readiness-and-triggers-single-follow-up", func(t *testing.T) {
		f := newSupportEscalationFixture(t, false)
		ctx := t.Context()
		f.publishAllHealthy(t)

		// Leave child readiness UNAPPROVED so we also verify delegateReviewable does NOT approve an unavailable helper.
		parent, child := f.createAssignedSupport(t, true, false)

		var calls atomic.Int64
		var phases []string
		exec := supportInspectionExecutor(&calls, &phases)
		eng := f.openEngine(t, f.delegate1, exec)
		f.pullUpdates(t, eng)

		// Pause helper -> SweepHealth escalates unavailable manual supporter.
		if _, err := f.store.SetMode(ctx, f.founder.ID, f.helper.ID, domain.ModeRequest{
			Command: domain.Command{OperationID: domain.NewID("pause-helper"), ExpectedRevision: f.helper.Revision},
			Mode:    "manual",
			Reason:  "Helper unavailable for calibration",
		}); err != nil {
			t.Fatal(err)
		}
		eng.nextManagementAt.Store(f.now().Add(5 * time.Minute).Unix())
		if err := f.store.SweepHealth(ctx); err != nil {
			t.Fatal(err)
		}

		msgs := f.supportInbox(t, f.delegate1.ID)
		if len(msgs) != 1 || msgs[0].State != "pending" {
			t.Fatalf("expected 1 pending support notice, got %+v", msgs)
		}
		msg := msgs[0]
		updates, woke := f.pullUpdates(t, eng)
		if !woke || eng.nextManagementAt.Load() != 0 || !slices.ContainsFunc(updates, func(u domain.Update) bool { return u.Topic == "message" && u.SourceID == msg.ID }) {
			t.Fatalf("unavailable manual supporter notice did not wake delegate: woke=%v next=%d updates=%+v", woke, eng.nextManagementAt.Load(), updates)
		}

		// Step 1 schedules follow-up (and does NOT approve readiness for the unavailable helper).
		st1, err := eng.Step(ctx, false)
		if err != nil || st1.State != "task" || st1.TaskID == "" {
			t.Fatalf("expected scheduled follow-up task, got st=%+v err=%v", st1, err)
		}
		insp, err := f.store.Task(ctx, f.delegate1.ID, st1.TaskID)
		if err != nil || insp.RelatedTaskID != child.ID || insp.ManagementKey != domain.SupportEscalationKey(f.project, msg.ID, f.delegate1.ID) {
			t.Fatalf("unexpected follow-up task: %+v err=%v", insp, err)
		}
		childMid, err := f.store.Task(ctx, f.founder.ID, child.ID)
		if err != nil || childMid.Readiness != nil || childMid.AssigneeID != f.helper.ID {
			t.Fatalf("delegate should not approve or alter unavailable support child during escalation: %+v err=%v", childMid, err)
		}

		// Steps 2-3 execute the single follow-up through the controller.
		for i := range 2 {
			st, err := eng.Step(ctx, false)
			if err != nil || st.State != "task" || st.TaskID != insp.ID {
				t.Fatalf("follow-up execution step %d failed: st=%+v err=%v", i, st, err)
			}
		}
		inspAfter, err := f.store.Task(ctx, f.delegate1.ID, insp.ID)
		if err != nil || inspAfter.Status != domain.Done {
			t.Fatalf("expected completed follow-up, got %+v err=%v", inspAfter, err)
		}
		gotMsg, err := f.store.Message(ctx, f.delegate1.ID, msg.ID)
		if err != nil || gotMsg.State != "handled" {
			t.Fatalf("expected handled notice, got %+v err=%v", gotMsg, err)
		}
		if !slices.Contains(phases, domain.ExecutionRun) {
			t.Fatalf("expected ExecutionRun phase, got %+v", phases)
		}

		// Repeated unchanged sweeps and full restart must produce ZERO duplicate follow-ups.
		callsDone := calls.Load()
		f.reopenServer(t)
		eng = f.openEngine(t, f.delegate1, exec)
		f.advance(2 * time.Minute)
		f.publishHealth(t, f.owner.ID, nil)
		f.publishHealth(t, f.backup.ID, nil)
		f.publishHealth(t, f.delegate1.ID, nil)
		if err := f.store.SweepHealth(ctx); err != nil {
			t.Fatal(err)
		}
		eng.nextManagementAt.Store(0)
		if st, err := eng.Step(ctx, false); err != nil || st.TaskID != "" {
			t.Fatalf("unchanged unavailable supporter duplicated follow-up after restart: st=%+v err=%v", st, err)
		}
		if calls.Load() != callsDone {
			t.Fatalf("unexpected extra provider calls: got %d want %d", calls.Load(), callsDone)
		}

		// Explicit authorized reassignment to backup clears escalation, keeps Readiness=nil and parent blocked.
		childAfter, err := f.store.Task(ctx, f.founder.ID, child.ID)
		if err != nil {
			t.Fatal(err)
		}
		childAfter, err = f.store.ChangeTask(ctx, f.delegate1.ID, childAfter.ID, domain.TaskChange{
			Command:  domain.Command{OperationID: domain.NewID("reassign-backup"), ExpectedRevision: childAfter.Revision},
			Kind:     "assign",
			AgentID:  f.backup.ID,
			Provider: "codex",
			Model:    "fixture-model",
			Reason:   "Reassign calibration support to live backup helper",
		})
		if err != nil {
			t.Fatal(err)
		}
		if childAfter.AssigneeID != f.backup.ID || childAfter.Readiness != nil || childAfter.SupportFor.Escalation != "" || childAfter.Priority != domain.RankP1 {
			t.Fatalf("reassigned support child lost invariants: %+v", childAfter)
		}
		parentAfter, err := f.store.Task(ctx, f.founder.ID, parent.ID)
		if err != nil || parentAfter.AssigneeID != f.owner.ID || !slices.Contains(parentAfter.PendingDependencies, child.ID) {
			t.Fatalf("reassignment prematurely released parent or changed owner: %+v err=%v", parentAfter, err)
		}
	})

	t.Run("helper-removed-from-capability-route-triggers-single-follow-up", func(t *testing.T) {
		f := newSupportEscalationFixture(t, false)
		ctx := t.Context()
		f.publishAllHealthy(t)

		_, child := f.createAssignedSupport(t, true, true)

		var calls atomic.Int64
		var phases []string
		exec := supportInspectionExecutor(&calls, &phases)
		eng := f.openEngine(t, f.delegate1, exec)
		f.pullUpdates(t, eng)

		// Remove helper from the capability route while helper itself stays online.
		routes := []domain.SupportRoute{{
			Capability: "Instrument calibration",
			AgentIDs:   []string{f.backup.ID},
			Automatic:  false,
		}}
		p, err := f.store.ChangeProject(ctx, f.founder.ID, f.project.ID, domain.ProjectChange{
			Command:       domain.Command{OperationID: domain.NewID("shrink-route"), ExpectedRevision: f.project.Revision},
			Reason:        "Helper no longer calibrated for instrument route",
			SupportRoutes: &routes,
		})
		if err != nil {
			t.Fatal(err)
		}
		f.project = p
		if err := f.store.SweepHealth(ctx); err != nil {
			t.Fatal(err)
		}

		msgs := f.supportInbox(t, f.delegate1.ID)
		if len(msgs) != 1 || msgs[0].State != "pending" {
			t.Fatalf("expected 1 support notice after route removal, got %+v", msgs)
		}
		st1, err := eng.Step(ctx, false)
		if err != nil || st1.State != "task" || st1.TaskID == "" {
			t.Fatalf("delegate did not schedule follow-up after route removal: st=%+v err=%v", st1, err)
		}
		inspID := st1.TaskID
		for range 2 {
			st, err := eng.Step(ctx, false)
			if err != nil || st.State != "task" || st.TaskID != inspID {
				t.Fatalf("follow-up execution after route removal failed: st=%+v err=%v", st, err)
			}
		}
		insp, err := f.store.Task(ctx, f.delegate1.ID, inspID)
		if err != nil || insp.Status != domain.Done || insp.RelatedTaskID != child.ID {
			t.Fatalf("expected completed follow-up for out-of-route helper, got %+v err=%v", insp, err)
		}
		if !slices.Contains(phases, domain.ExecutionRun) {
			t.Fatalf("expected ExecutionRun phase, got %+v", phases)
		}

		// Repeated sweeps + restart produce ZERO duplicates.
		callsDone := calls.Load()
		f.reopenServer(t)
		eng = f.openEngine(t, f.delegate1, exec)
		f.advance(2 * time.Minute)
		f.publishAllHealthy(t)
		if err := f.store.SweepHealth(ctx); err != nil {
			t.Fatal(err)
		}
		eng.nextManagementAt.Store(0)
		if st, err := eng.Step(ctx, false); err != nil || st.TaskID != "" {
			t.Fatalf("route-removal escalation duplicated after restart: st=%+v err=%v", st, err)
		}
		if calls.Load() != callsDone {
			t.Fatalf("unexpected extra provider calls: got %d want %d", calls.Load(), callsDone)
		}
	})
}

func TestSupportEscalationLostAcknowledgementsDeduplicate(t *testing.T) {
	t.Run("lost-task-create-ack", func(t *testing.T) {
		f := newSupportEscalationFixture(t, false)
		ctx := t.Context()
		f.publishAllHealthy(t)
		_, child := f.createAssignedSupport(t, true, true)

		if _, err := f.store.ChangeTask(ctx, f.founder.ID, child.ID, domain.TaskChange{
			Command: domain.Command{OperationID: domain.NewID("cancel"), ExpectedRevision: child.Revision},
			Kind:    "status",
			Status:  domain.CancelledStatus,
			Reason:  "Cancelled support",
		}); err != nil {
			t.Fatal(err)
		}
		msgs := f.supportInbox(t, f.delegate1.ID)
		if len(msgs) != 1 {
			t.Fatalf("expected 1 support notice, got %+v", msgs)
		}
		msg := msgs[0]

		var calls atomic.Int64
		var dropped atomic.Bool
		exec := supportInspectionExecutor(&calls, nil)
		eng := f.openEngine(t, f.delegate1, exec)
		base := eng.Client.HTTP.Transport
		eng.Client.HTTP.Transport = pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			resp, err := base.RoundTrip(r)
			if err == nil && r.Method == http.MethodPost && r.URL.Path == "/v1/tasks" && dropped.CompareAndSwap(false, true) {
				_ = resp.Body.Close()
				return nil, io.ErrUnexpectedEOF
			}
			return resp, err
		})

		// First Step drops the HTTP response after the server commits the follow-up task.
		// Step absorbs manageProject transport errors into status.Blockers without crashing the loop.
		stDrop, err := eng.Step(ctx, false)
		if err != nil || stDrop.TaskID != "" || len(stDrop.Blockers) == 0 {
			t.Fatalf("expected blocker on dropped task create ack, got st=%+v err=%v", stDrop, err)
		}
		if !dropped.Load() {
			t.Fatal("expected POST /v1/tasks response drop to trigger")
		}
		gotMsg, err := f.store.Message(ctx, f.delegate1.ID, msg.ID)
		if err != nil || gotMsg.State != "deferred" {
			t.Fatalf("expected server notice deferred after committed create, got %+v err=%v", gotMsg, err)
		}

		// Simulate controller restart before retrying; Step must pick up the existing follow-up without duplicating it.
		eng = f.openEngine(t, f.delegate1, exec)
		var inspID string
		for i := range 3 {
			st, err := eng.Step(ctx, false)
			if err != nil {
				t.Fatalf("step %d after lost create ack failed: %v", i, err)
			}
			if st.TaskID != "" {
				if inspID == "" {
					inspID = st.TaskID
				} else if inspID != st.TaskID {
					t.Fatalf("duplicate follow-up task created: %s vs %s", inspID, st.TaskID)
				}
			}
		}
		if inspID == "" {
			t.Fatal("expected existing follow-up task to execute after lost create ack")
		}
		insp, err := f.store.Task(ctx, f.delegate1.ID, inspID)
		if err != nil || insp.Status != domain.Done {
			t.Fatalf("expected completed follow-up after lost create ack, got %+v err=%v", insp, err)
		}
		gotMsg, err = f.store.Message(ctx, f.delegate1.ID, msg.ID)
		if err != nil || gotMsg.State != "handled" {
			t.Fatalf("expected handled notice after execution, got %+v err=%v", gotMsg, err)
		}
		page, err := f.store.Tasks(ctx, f.founder.ID, domain.ListQuery{ProjectID: f.project.ID, Limit: 50})
		if err != nil || len(page.Items) != 3 { // parent + child + 1 follow-up
			t.Fatalf("expected exactly 3 tasks (no duplicate follow-up), got %d err=%v", len(page.Items), err)
		}
	})

	t.Run("lost-report-ack", func(t *testing.T) {
		f := newSupportEscalationFixture(t, false)
		ctx := t.Context()
		f.publishAllHealthy(t)
		_, child := f.createAssignedSupport(t, true, true)

		if _, err := f.store.ChangeTask(ctx, f.founder.ID, child.ID, domain.TaskChange{
			Command: domain.Command{OperationID: domain.NewID("cancel"), ExpectedRevision: child.Revision},
			Kind:    "status",
			Status:  domain.CancelledStatus,
			Reason:  "Cancelled support",
		}); err != nil {
			t.Fatal(err)
		}

		var calls atomic.Int64
		var dropped atomic.Bool
		exec := supportInspectionExecutor(&calls, nil)
		eng := f.openEngine(t, f.delegate1, exec)

		// Step 1: schedule follow-up. Step 2: preflight.
		st1, err := eng.Step(ctx, false)
		if err != nil || st1.TaskID == "" {
			t.Fatalf("schedule failed: st=%+v err=%v", st1, err)
		}
		inspID := st1.TaskID
		st2, err := eng.Step(ctx, false)
		if err != nil || st2.TaskID != inspID {
			t.Fatalf("preflight failed: st=%+v err=%v", st2, err)
		}

		// Drop the HTTP response on POST /v1/tasks/{inspID}/report AFTER the server commits it.
		base := eng.Client.HTTP.Transport
		eng.Client.HTTP.Transport = pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			resp, err := base.RoundTrip(r)
			if err == nil && r.Method == http.MethodPost && r.URL.Path == api.Path("tasks", inspID, "report") && dropped.CompareAndSwap(false, true) {
				_ = resp.Body.Close()
				return nil, io.ErrUnexpectedEOF
			}
			return resp, err
		})

		if _, err := eng.Step(ctx, false); err == nil {
			t.Fatal("expected transport error on dropped report ack")
		}
		if !dropped.Load() {
			t.Fatal("expected POST /report response drop to trigger")
		}
		callsAfterDrop := calls.Load()

		// Restart engine; outbox replay reconciles the already-committed report with ZERO extra provider calls and ZERO duplicate tasks.
		eng = f.openEngine(t, f.delegate1, exec)
		eng.nextManagementAt.Store(0)
		for range 2 {
			if _, err := eng.Step(ctx, false); err != nil {
				t.Fatalf("step after lost report ack failed: %v", err)
			}
		}
		if calls.Load() != callsAfterDrop {
			t.Fatalf("lost report ack re-ran provider inference: got %d want %d", calls.Load(), callsAfterDrop)
		}
		insp, err := f.store.Task(ctx, f.delegate1.ID, inspID)
		if err != nil || insp.Status != domain.Done {
			t.Fatalf("expected Done follow-up after lost report ack, got %+v err=%v", insp, err)
		}
		page, err := f.store.Tasks(ctx, f.founder.ID, domain.ListQuery{ProjectID: f.project.ID, Limit: 50})
		if err != nil || len(page.Items) != 3 {
			t.Fatalf("expected exactly 3 tasks after lost report ack, got %d err=%v", len(page.Items), err)
		}
	})
}

func TestSupportEscalationControllerGatesOccupiedSlotAndInformationalHealth(t *testing.T) {
	setupCancelled := func(t *testing.T) (*supportEscalationFixture, domain.Task, domain.Task, domain.Message, *Engine, *atomic.Int64) {
		t.Helper()
		f := newSupportEscalationFixture(t, false)
		ctx := t.Context()
		f.publishAllHealthy(t)
		parent, child := f.createAssignedSupport(t, true, true)
		var calls atomic.Int64
		eng := f.openEngine(t, f.delegate1, supportInspectionExecutor(&calls, nil))
		child, err := f.store.ChangeTask(ctx, f.founder.ID, child.ID, domain.TaskChange{
			Command: domain.Command{OperationID: domain.NewID("cancel"), ExpectedRevision: child.Revision},
			Kind:    "status",
			Status:  domain.CancelledStatus,
			Reason:  "Cancelled support",
		})
		if err != nil {
			t.Fatal(err)
		}
		msgs := f.supportInbox(t, f.delegate1.ID)
		if len(msgs) != 1 || msgs[0].State != "pending" {
			t.Fatalf("expected 1 pending support notice, got %+v", msgs)
		}
		return f, parent, child, msgs[0], eng, &calls
	}

	t.Run("paused-delegate", func(t *testing.T) {
		f, _, _, msg, eng, calls := setupCancelled(t)
		ctx := t.Context()
		if _, err := f.store.SetMode(ctx, f.founder.ID, f.delegate1.ID, domain.ModeRequest{
			Command: domain.Command{OperationID: domain.NewID("pause"), ExpectedRevision: f.delegate1.Revision},
			Mode:    "manual",
			Reason:  "Founder paused delegate",
		}); err != nil {
			t.Fatal(err)
		}
		eng.Config.Mode = "manual"
		if st, err := eng.Step(ctx, false); err != nil || st.TaskID != "" {
			t.Fatalf("paused delegate scheduled follow-up: st=%+v err=%v", st, err)
		}
		if calls.Load() != 0 {
			t.Fatalf("paused delegate invoked provider: %d", calls.Load())
		}
		got, err := f.store.Message(ctx, f.delegate1.ID, msg.ID)
		if err != nil || got.State != "pending" {
			t.Fatalf("paused delegate mutated support notice: %+v err=%v", got, err)
		}
		_, err = f.store.CreateTask(ctx, f.delegate1.ID, domain.TaskRequest{
			Command:       domain.Command{OperationID: domain.NewID("forged"), ExpectedRevision: f.project.Revision},
			ProjectID:     f.project.ID,
			ManagementKey: domain.SupportEscalationKey(f.project, msg.ID, f.delegate1.ID),
		})
		if domain.AsFault(err).Code != domain.Denied {
			t.Fatalf("expected Denied for paused delegate direct create, got %v", err)
		}
	})

	t.Run("stale-and-rotated-delegate", func(t *testing.T) {
		f, _, _, msg, eng, calls := setupCancelled(t)
		ctx := t.Context()
		// Age delegate heartbeat past 90s while keeping other agents fresh.
		f.advance(2 * time.Minute)
		f.publishHealth(t, f.owner.ID, nil)
		f.publishHealth(t, f.helper.ID, nil)
		eng.nextManagementAt.Store(0)
		if id, err := eng.manageProject(ctx, f.delegate1, nil); err != nil || id != "" {
			t.Fatalf("stale recipient scheduled follow-up: id=%q err=%v", id, err)
		}
		if calls.Load() != 0 {
			t.Fatalf("stale recipient invoked provider: %d", calls.Load())
		}

		// Rotate delegate identity generation; notice bound to generation 1 must stay rejected.
		pub, _, priv, err := device.Generate("DelegateRotated")
		if err != nil {
			t.Fatal(err)
		}
		recovered, err := f.store.RecoverIdentity(ctx, f.founder.ID, f.delegate1.ID, domain.RecoverIdentityRequest{
			Command:  domain.Command{OperationID: domain.NewID("recover")},
			Reason:   "Key rotation test",
			Identity: pub,
		})
		if err != nil {
			t.Fatal(err)
		}
		if recovered.Generation < 2 {
			t.Fatalf("expected rotated generation >= 2, got %d", recovered.Generation)
		}
		if _, err := f.store.BindIdentityAccount(ctx, recovered.BindingID(), recovered.SSHUser, 4404, recovered.SSHFingerprint); err != nil {
			t.Fatal(err)
		}
		ch, err := f.store.ChallengeIdentity(ctx, 4404)
		if err != nil {
			t.Fatal(err)
		}
		signer, err := device.ParseSigner(priv)
		if err != nil {
			t.Fatal(err)
		}
		proof, err := device.SignChallenge(signer, ch)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.ActivateIdentity(ctx, 4404, domain.ActivateIdentityRequest{
			Command: domain.Command{OperationID: domain.NewID("act")},
			Nonce:   ch.Nonce,
			Proof:   proof,
		}); err != nil {
			t.Fatal(err)
		}
		f.publishHealth(t, f.delegate1.ID, nil)
		_, err = f.store.CreateTask(ctx, f.delegate1.ID, domain.TaskRequest{
			Command:       domain.Command{OperationID: domain.NewID("oldgen"), ExpectedRevision: f.project.Revision},
			ProjectID:     f.project.ID,
			ManagementKey: domain.SupportEscalationKey(f.project, msg.ID, f.delegate1.ID),
		})
		if domain.AsFault(err).Code != domain.Conflict {
			t.Fatalf("expected Conflict for rotated delegate generation, got %v", err)
		}
	})

	t.Run("revoked-unauthorized-delegate", func(t *testing.T) {
		f, _, _, msg, eng, calls := setupCancelled(t)
		ctx := t.Context()
		if _, err := f.store.Delegate(ctx, f.founder.ID, f.project.ID, domain.GrantRequest{
			Command: domain.Command{OperationID: domain.NewID("revoke"), ExpectedRevision: f.project.Revision},
			AgentID: f.delegate1.ID,
			Revoke:  true,
		}); err != nil {
			t.Fatal(err)
		}
		eng.nextManagementAt.Store(0)
		if st, err := eng.Step(ctx, false); err != nil || st.TaskID != "" {
			t.Fatalf("revoked delegate scheduled follow-up: st=%+v err=%v", st, err)
		}
		if calls.Load() != 0 {
			t.Fatalf("revoked delegate invoked provider: %d", calls.Load())
		}
		_, err := f.store.CreateTask(ctx, f.delegate1.ID, domain.TaskRequest{
			Command:       domain.Command{OperationID: domain.NewID("forged"), ExpectedRevision: f.project.Revision + 1},
			ProjectID:     f.project.ID,
			ManagementKey: domain.SupportEscalationKey(f.project, msg.ID, f.delegate1.ID),
		})
		if domain.AsFault(err).Code != domain.Denied {
			t.Fatalf("expected Denied for revoked delegate, got %v", err)
		}
	})

	t.Run("occupied-slot-waits-then-admits", func(t *testing.T) {
		f, _, _, msg, eng, calls := setupCancelled(t)
		ctx := t.Context()
		other := f.createReadyTask(t, f.delegate1.ID)
		other, err := f.store.ChangeTask(ctx, f.delegate1.ID, other.ID, domain.TaskChange{
			Command:      domain.Command{OperationID: domain.NewID("ws"), ExpectedRevision: other.Revision},
			Kind:         "workspace",
			WorkspaceRef: "workspace_busy_slot",
			Reason:       "Bind busy workspace",
		})
		if err != nil {
			t.Fatal(err)
		}
		other, err = f.store.ChangeTask(ctx, f.delegate1.ID, other.ID, domain.TaskChange{
			Command:        domain.Command{OperationID: domain.NewID("clarity"), ExpectedRevision: other.Revision},
			Kind:           "clarity",
			SpecGeneration: other.SpecGeneration,
			Reason:         "Clarity for busy task",
		})
		if err != nil {
			t.Fatal(err)
		}
		runToken := domain.NewToken()
		run, err := f.store.Claim(ctx, f.delegate1.ID, other.ID, domain.ClaimRequest{
			Command:        domain.Command{OperationID: domain.NewID("claim"), ExpectedRevision: other.Revision},
			SpecGeneration: other.SpecGeneration,
			TokenHash:      domain.Hash(runToken),
			Provider:       "codex",
		})
		if err != nil {
			t.Fatal(err)
		}

		// While slot is occupied, manageProject must not create the follow-up and notice must stay pending.
		eng.nextManagementAt.Store(0)
		if id, err := eng.manageProject(ctx, f.delegate1, nil); err != nil || id != "" {
			t.Fatalf("occupied slot created follow-up prematurely: id=%q err=%v", id, err)
		}
		if calls.Load() != 0 {
			t.Fatalf("occupied slot invoked provider: %d", calls.Load())
		}
		got, err := f.store.Message(ctx, f.delegate1.ID, msg.ID)
		if err != nil || got.State != "pending" {
			t.Fatalf("occupied slot mutated support notice: %+v err=%v", got, err)
		}

		// Finish the active run so the slot frees up; delegate now admits and executes ONE follow-up.
		if _, err := f.store.Report(ctx, f.delegate1.ID, other.ID, domain.ReportRequest{
			Command:        domain.Command{OperationID: domain.NewID("rep"), ExpectedRevision: other.Revision + 1},
			RunID:          run.ID,
			Token:          runToken,
			SpecGeneration: other.SpecGeneration,
			Outcome:        "completed",
			Summary:        "Audit finished.",
			Evidence:       []string{"log verified"},
		}); err != nil {
			t.Fatal(err)
		}
		// Mark other Done so delegateStep does not spend the slot verifying it first.
		otherAfter, err := f.store.Task(ctx, f.founder.ID, other.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.ChangeTask(ctx, f.founder.ID, otherAfter.ID, domain.TaskChange{
			Command:          domain.Command{OperationID: domain.NewID("verify"), ExpectedRevision: otherAfter.Revision},
			Kind:             "verify",
			Decision:         "accept",
			SpecGeneration:   otherAfter.SpecGeneration,
			ResultGeneration: otherAfter.ResultGeneration,
			Reason:           "Accept audit",
		}); err != nil {
			t.Fatal(err)
		}
		f.publishHealth(t, f.delegate1.ID, nil)
		eng.nextManagementAt.Store(0)

		st1, err := eng.Step(ctx, false)
		if err != nil || st1.State != "task" || st1.TaskID == "" {
			t.Fatalf("freed slot did not admit support follow-up: st=%+v err=%v", st1, err)
		}
		inspID := st1.TaskID
		for range 2 {
			st, err := eng.Step(ctx, false)
			if err != nil || st.State != "task" || st.TaskID != inspID {
				t.Fatalf("admitted follow-up step failed: st=%+v err=%v", st, err)
			}
		}
		insp, err := f.store.Task(ctx, f.delegate1.ID, inspID)
		if err != nil || insp.Status != domain.Done {
			t.Fatalf("expected Done follow-up after slot cleared, got %+v err=%v", insp, err)
		}
		got, err = f.store.Message(ctx, f.delegate1.ID, msg.ID)
		if err != nil || got.State != "handled" {
			t.Fatalf("expected handled notice after slot cleared, got %+v err=%v", got, err)
		}
	})

	t.Run("resolved-before-start-retires-unstarted", func(t *testing.T) {
		f := newSupportEscalationFixture(t, false)
		ctx := t.Context()
		f.publishAllHealthy(t)
		_, child := f.createAssignedSupport(t, true, true)
		var calls atomic.Int64
		eng := f.openEngine(t, f.delegate1, supportInspectionExecutor(&calls, nil))

		// Pause helper -> SweepHealth escalates -> delegate schedules follow-up (never started yet).
		pausedHelper, err := f.store.SetMode(ctx, f.founder.ID, f.helper.ID, domain.ModeRequest{
			Command: domain.Command{OperationID: domain.NewID("pause-helper"), ExpectedRevision: f.helper.Revision},
			Mode:    "manual",
			Reason:  "Temporary maintenance",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.store.SweepHealth(ctx); err != nil {
			t.Fatal(err)
		}
		msgs := f.supportInbox(t, f.delegate1.ID)
		if len(msgs) != 1 {
			t.Fatalf("expected 1 support notice, got %+v", msgs)
		}
		msg := msgs[0]
		st1, err := eng.Step(ctx, false)
		if err != nil || st1.TaskID == "" {
			t.Fatalf("expected scheduled follow-up, got st=%+v err=%v", st1, err)
		}
		inspID := st1.TaskID

		// Helper resumes and publishes fresh health before delegate starts -> SweepHealth expires notice to stale.
		if _, err := f.store.SetMode(ctx, f.founder.ID, f.helper.ID, domain.ModeRequest{
			Command: domain.Command{OperationID: domain.NewID("resume-helper"), ExpectedRevision: pausedHelper.Revision},
			Mode:    "ai",
			Reason:  "Helper back online",
		}); err != nil {
			t.Fatal(err)
		}
		f.advance(30 * time.Second)
		f.publishAllHealthy(t)
		if err := f.store.SweepHealth(ctx); err != nil {
			t.Fatal(err)
		}
		gotMsg, err := f.store.Message(ctx, f.delegate1.ID, msg.ID)
		if err != nil || gotMsg.State != "stale" {
			t.Fatalf("expected stale notice after helper resumed, got %+v err=%v", gotMsg, err)
		}

		// Delegate's Step runs staleInspection and retires the unstarted follow-up with ZERO provider calls.
		if _, err := eng.Step(ctx, false); err != nil {
			t.Fatal(err)
		}
		insp, err := f.store.Task(ctx, f.delegate1.ID, inspID)
		if err != nil || insp.Status != domain.CancelledStatus || insp.Attempts != 0 {
			t.Fatalf("expected retired unstarted follow-up (Cancelled, 0 attempts), got %+v err=%v", insp, err)
		}
		if calls.Load() != 0 {
			t.Fatalf("retired follow-up must not invoke provider: %d", calls.Load())
		}
		gotChild, err := f.store.Task(ctx, f.founder.ID, child.ID)
		if err != nil || gotChild.Status != domain.Todo || gotChild.SupportFor.Escalation != "" {
			t.Fatalf("recovered child should remain Todo with cleared escalation, got %+v err=%v", gotChild, err)
		}
	})

	t.Run("informational-health-and-unsafe-retry-stay-non-inferencing", func(t *testing.T) {
		f := newSupportEscalationFixture(t, false)
		ctx := t.Context()
		f.publishAllHealthy(t)
		eng := f.openEngine(t, f.delegate1, scriptedWorkExecutor{reply: func(provider.Invocation) (provider.Reply, error) {
			t.Fatal("informational health notice must not trigger provider inference")
			return provider.Reply{}, nil
		}})
		f.pullUpdates(t, eng)

		// Unassigned manual support child emits ordinary informational HealthMessageID.
		_, child := f.createAssignedSupport(t, true, true)
		// Claim and fail child with SafeToRetry=false -> UnsafeRetry hold emits informational HealthMessageID (owned by HoldKey, NOT support notice).
		child, err := f.store.ChangeTask(ctx, f.helper.ID, child.ID, domain.TaskChange{
			Command:      domain.Command{OperationID: domain.NewID("ws-child"), ExpectedRevision: child.Revision},
			Kind:         "workspace",
			WorkspaceRef: "workspace_helper",
			Reason:       "Bind helper workspace",
		})
		if err != nil {
			t.Fatal(err)
		}
		child, err = f.store.ChangeTask(ctx, f.helper.ID, child.ID, domain.TaskChange{
			Command:        domain.Command{OperationID: domain.NewID("clarity-child"), ExpectedRevision: child.Revision},
			Kind:           "clarity",
			SpecGeneration: child.SpecGeneration,
			Reason:         "Clarity reviewed",
		})
		if err != nil {
			t.Fatal(err)
		}
		tok := domain.NewToken()
		run, err := f.store.Claim(ctx, f.helper.ID, child.ID, domain.ClaimRequest{
			Command:        domain.Command{OperationID: domain.NewID("claim-child"), ExpectedRevision: child.Revision},
			SpecGeneration: child.SpecGeneration,
			TokenHash:      domain.Hash(tok),
			Provider:       "codex",
		})
		if err != nil {
			t.Fatal(err)
		}
		eng.nextManagementAt.Store(f.now().Add(5 * time.Minute).Unix())
		if _, err := f.store.Report(ctx, f.helper.ID, child.ID, domain.ReportRequest{
			Command:        domain.Command{OperationID: domain.NewID("fail-child"), ExpectedRevision: child.Revision + 1},
			RunID:          run.ID,
			Token:          tok,
			SpecGeneration: child.SpecGeneration,
			Outcome:        "failed",
			Summary:        "Uncertain external calibration write.",
			SafeToRetry:    false,
		}); err != nil {
			t.Fatal(err)
		}

		// Verify all health notices are informational HealthMessageID (zero SupportMessageID).
		healthMsgs := f.inboxByKind(t, f.delegate1.ID, "health")
		if len(healthMsgs) == 0 {
			t.Fatal("expected informational health notices")
		}
		for _, m := range healthMsgs {
			if !domain.IsHealthMessageID(m.ID) || domain.IsSupportMessageID(m.ID) {
				t.Fatalf("expected ordinary HealthMessageID only, got %+v", m)
			}
			if got := updateRoutes(domain.Update{Topic: "message", SourceID: m.ID}, f.delegate1.ID); got != 0 {
				t.Fatalf("informational health notice %s routed to %v", m.ID, got)
			}
		}

		// Pull updates: informational health notice must NOT reset nextManagementAt; messages() and manageProject() must make 0 provider calls and create 0 support tasks.
		f.pullUpdates(t, eng)
		if eng.nextManagementAt.Load() == 0 {
			t.Fatal("informational health notice must not reset management cooldown")
		}
		if acted, err := eng.messages(ctx, eng.Config, true, false); err != nil || acted {
			t.Fatalf("scanMessages acted on informational health notice: acted=%v err=%v", acted, err)
		}
		// Even if manageProject runs immediately (within the 5-minute HoldKey private recovery window), 0 tasks are created and UnsafeRetry stays intact.
		eng.nextManagementAt.Store(0)
		if id, err := eng.manageProject(ctx, f.delegate1, nil); err != nil || id != "" {
			t.Fatalf("informational health / fresh UnsafeRetry hold created unexpected follow-up: id=%q err=%v", id, err)
		}
		afterChild, err := f.store.Task(ctx, f.founder.ID, child.ID)
		if err != nil || !afterChild.UnsafeRetry || afterChild.Failures != 1 || afterChild.RetryApproval != nil {
			t.Fatalf("UnsafeRetry hold or retry accounting was disturbed: %+v err=%v", afterChild, err)
		}
		if !strings.Contains(healthMsgs[len(healthMsgs)-1].Body, child.ID) {
			t.Fatalf("expected child ID in health notice body: %s", healthMsgs[len(healthMsgs)-1].Body)
		}
	})
}
