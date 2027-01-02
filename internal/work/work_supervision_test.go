package work

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

type supervisionFixture struct {
	t          *testing.T
	root       string
	dbPath     string
	nowUnix    atomic.Int64
	store      *foundation.Store
	apiServer  *api.Server
	httpServer *httptest.Server
	founder    domain.Agent
	worker     domain.Agent
	delegate1  domain.Agent
	delegate2  domain.Agent
	project    domain.Project
	engines    map[string]*Engine
	seq        map[string]int64
}

func (f *supervisionFixture) now() time.Time {
	return time.Unix(f.nowUnix.Load(), 0).UTC()
}

func (f *supervisionFixture) setNow(t time.Time) {
	f.nowUnix.Store(t.Unix())
}

func (f *supervisionFixture) advance(d time.Duration) {
	f.nowUnix.Add(int64(d / time.Second))
}

func newSupervisionFixture(t *testing.T, twoDelegates bool) *supervisionFixture {
	t.Helper()
	ctx := t.Context()
	root := t.TempDir()
	f := &supervisionFixture{
		t:       t,
		root:    root,
		dbPath:  filepath.Join(root, "server", "foundation.sqlite"),
		engines: map[string]*Engine{},
		seq:     map[string]int64{},
	}
	f.setNow(time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC))
	f.startServer(t)
	var err error
	f.founder, err = testidentity.Register(ctx, f.store, "", "Founder", 4300)
	if err != nil {
		t.Fatal(err)
	}
	f.worker, err = testidentity.Register(ctx, f.store, f.founder.ID, "Worker", 4301)
	if err != nil {
		t.Fatal(err)
	}
	dA, err := testidentity.Register(ctx, f.store, f.founder.ID, "DelegateA", 4302)
	if err != nil {
		t.Fatal(err)
	}
	var dB domain.Agent
	if twoDelegates {
		dB, err = testidentity.Register(ctx, f.store, f.founder.ID, "DelegateB", 4303)
		if err != nil {
			t.Fatal(err)
		}
	}
	p, err := f.store.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{
		Command: domain.Command{OperationID: domain.NewID("proj")},
		Name:    "Operations",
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

func (f *supervisionFixture) startServer(t *testing.T) {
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

func (f *supervisionFixture) stopServer() {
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

func (f *supervisionFixture) reopenServer(t *testing.T) {
	t.Helper()
	f.stopServer()
	f.startServer(t)
}

func (f *supervisionFixture) openEngine(t *testing.T, agent domain.Agent, exec provider.Executor) *Engine {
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

func (f *supervisionFixture) publishHealth(t *testing.T, agentID string, mutate func(*domain.WorkerHealth)) {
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

func (f *supervisionFixture) pullUpdates(t *testing.T, eng *Engine) ([]domain.Update, bool) {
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

func (f *supervisionFixture) createReadyTask(t *testing.T, assignee string) domain.Task {
	t.Helper()
	ctx := t.Context()
	task, err := f.store.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
		Command:            domain.Command{OperationID: domain.NewID("task")},
		ProjectID:          f.project.ID,
		Title:              "Process settlement batch",
		Description:        "Process the pending settlement batch.",
		AcceptanceCriteria: "Batch verified and logged.",
		Priority:           2,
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
		Reason:  "Move to todo",
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err = f.store.ChangeTask(ctx, f.founder.ID, task.ID, domain.TaskChange{
		Command:        domain.Command{OperationID: domain.NewID("approve"), ExpectedRevision: task.Revision},
		Kind:           "approve",
		SpecGeneration: task.SpecGeneration,
		ProjectEpoch:   f.project.Epoch,
		Reason:         "Ready for work",
	})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func (f *supervisionFixture) inboxByKind(t *testing.T, actor, kind string) []domain.Message {
	t.Helper()
	page, err := f.store.Inbox(t.Context(), actor, "", 100, true)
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

func inspectionExecutor(calls *atomic.Int64, phases *[]string) provider.Executor {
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
			return provider.Reply{Outcome: "clear", Summary: "Inspection scope clear."}, nil
		}
		if l.Phase == domain.ExecutionRun {
			return provider.Reply{
				Outcome:  "completed",
				Summary:  "Checked stalled worker health and coordinated coverage without touching original task holds.",
				Evidence: []string{"inspected worker diagnostics and task state"},
			}, nil
		}
		return provider.Reply{Outcome: "responded", Summary: "Unexpected phase"}, nil
	}}
}

func TestStallSupervisionRoutesDelegateAndAlternateInspectionsAcrossRestarts(t *testing.T) {
	f := newSupervisionFixture(t, true)
	ctx := t.Context()
	workerTask := f.createReadyTask(t, f.worker.ID)

	secretResp, err := f.store.SetResponsibility(ctx, f.founder.ID, domain.ResponsibilityRequest{
		Command:         domain.Command{OperationID: domain.NewID("resp")},
		ProjectID:       f.project.ID,
		OwnerID:         f.delegate1.ID,
		Title:           "Confidential escalation rubric",
		Instructions:    "Private responsibility details must never appear in notices or inspection tasks.",
		Trigger:         "schedule",
		IntervalMinutes: 60,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ReportResponsibility(ctx, f.delegate1.ID, secretResp.ID, domain.ResponsibilityReport{
		Command: domain.Command{OperationID: domain.NewID("resp-clear"), ExpectedRevision: secretResp.Revision},
		Outcome: "clear",
		Summary: "Current check complete.",
	}); err != nil {
		t.Fatal(err)
	}

	var calls1, calls2 atomic.Int64
	var phases1, phases2 []string
	exec1 := inspectionExecutor(&calls1, &phases1)
	exec2 := inspectionExecutor(&calls2, &phases2)
	eng1 := f.openEngine(t, f.delegate1, exec1)
	eng2 := f.openEngine(t, f.delegate2, exec2)
	engFounder := f.openEngine(t, f.founder, scriptedWorkExecutor{reply: func(provider.Invocation) (provider.Reply, error) {
		t.Fatal("founder engine must not run inference")
		return provider.Reply{}, nil
	}})

	// Establish initial update cursors before stall detection.
	f.pullUpdates(t, eng1)
	f.pullUpdates(t, eng2)
	f.pullUpdates(t, engFounder)

	lastAction := f.now().Unix() - 30
	sweep := func() {
		t.Helper()
		f.publishHealth(t, f.worker.ID, func(h *domain.WorkerHealth) {
			h.Phase, h.Blocker, h.BlockedSinceAt = "blocked", "work-prerequisite", f.now().Unix()
			h.LastActionAt = lastAction
		})
		f.publishHealth(t, f.delegate1.ID, nil)
		f.publishHealth(t, f.delegate2.ID, nil)
		if err := f.store.SweepHealth(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// T=0m and T=5m: incident recorded, no notice yet.
	sweep()
	f.advance(5 * time.Minute)
	sweep()
	if msgs := f.inboxByKind(t, f.delegate1.ID, "health"); len(msgs) != 0 {
		t.Fatalf("premature supervision notice at 5m: %+v", msgs)
	}

	// T=10m: delegate1 receives a routed supervision notice.
	eng1.nextManagementAt.Store(f.now().Add(5 * time.Minute).Unix())
	f.advance(5 * time.Minute)
	sweep()

	msgs1 := f.inboxByKind(t, f.delegate1.ID, "health")
	if len(msgs1) != 1 || !domain.IsSupervisionMessageID(msgs1[0].ID) || msgs1[0].ResponseRequest {
		t.Fatalf("expected one supervision notice for delegate1, got %+v", msgs1)
	}
	msg1 := msgs1[0]
	if strings.Contains(msg1.Body, secretResp.Title) || strings.Contains(msg1.Body, secretResp.ID) {
		t.Fatalf("supervision notice leaked private responsibility: %s", msg1.Body)
	}
	updates1, woke1 := f.pullUpdates(t, eng1)
	if !woke1 || eng1.nextManagementAt.Load() != 0 {
		t.Fatalf("supervision notice did not wake delegate1 or clear management cooldown: woke=%v next=%d updates=%+v", woke1, eng1.nextManagementAt.Load(), updates1)
	}
	if !slices.ContainsFunc(updates1, func(u domain.Update) bool { return u.Topic == "message" && u.SourceID == msg1.ID }) {
		t.Fatalf("update feed missed supervision notice %s: %+v", msg1.ID, updates1)
	}

	// Ordinary message scan skips supervision notices (no inference, no reply).
	if acted, err := eng1.messages(ctx, eng1.Config, true, false); err != nil || acted {
		t.Fatalf("scanMessages should skip supervision notice, got acted=%v err=%v", acted, err)
	}
	if calls1.Load() != 0 {
		t.Fatalf("unexpected inference during message scan: %d", calls1.Load())
	}

	// Delegate1's Step schedules exactly one scoped inspection task and transitions msg1 pending -> deferred.
	status1, err := eng1.Step(ctx, false)
	if err != nil || status1.State != "task" || status1.TaskID == "" {
		t.Fatalf("delegate1 failed to schedule inspection: status=%+v err=%v", status1, err)
	}
	insp1, err := f.store.Task(ctx, f.delegate1.ID, status1.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	wantKey1 := domain.SupervisionKey(f.project, msg1.ID, f.delegate1.ID)
	if insp1.ManagementKey != wantKey1 || insp1.RelatedTaskID != workerTask.ID || insp1.IncidentID == "" ||
		insp1.AssigneeID != f.delegate1.ID || insp1.SkipVerification == nil || !*insp1.SkipVerification {
		t.Fatalf("unexpected inspection task %+v", insp1)
	}
	if strings.Contains(insp1.Title+insp1.Description, secretResp.Title) || strings.Contains(insp1.Title+insp1.Description, secretResp.ID) || strings.Contains(insp1.Description, msg1.ID) {
		t.Fatalf("inspection task leaked private details: %+v", insp1)
	}
	gotMsg1, err := f.store.Message(ctx, f.delegate1.ID, msg1.ID)
	if err != nil || gotMsg1.State != "deferred" {
		t.Fatalf("expected msg1=deferred after task creation, got %+v err=%v", gotMsg1, err)
	}

	// Restart BOTH server SQLite store and delegate1 local state; repeated sweeps and manageProject must not duplicate.
	f.reopenServer(t)
	eng1 = f.openEngine(t, f.delegate1, exec1)
	eng2 = f.openEngine(t, f.delegate2, exec2)
	engFounder = f.openEngine(t, f.founder, scriptedWorkExecutor{reply: func(provider.Invocation) (provider.Reply, error) {
		t.Fatal("founder engine must not run inference")
		return provider.Reply{}, nil
	}})
	sweep()
	eng1.nextManagementAt.Store(0)
	if dupID, err := eng1.manageProject(ctx, f.delegate1, nil); err != nil || dupID != "" {
		t.Fatalf("restart caused duplicate inspection: dupID=%q err=%v", dupID, err)
	}

	// Delegate1 executes its single scoped inspection (preflight + execution); msg1 transitions deferred -> handled.
	for i := range 2 {
		st, err := eng1.Step(ctx, false)
		if err != nil || st.State != "task" || st.TaskID != insp1.ID {
			t.Fatalf("delegate1 inspection step %d failed: st=%+v err=%v", i, st, err)
		}
	}
	insp1After, err := f.store.Task(ctx, f.delegate1.ID, insp1.ID)
	if err != nil || insp1After.Status != domain.Done {
		t.Fatalf("expected completed inspection task, got %+v err=%v", insp1After, err)
	}
	gotMsg1, err = f.store.Message(ctx, f.delegate1.ID, msg1.ID)
	if err != nil || gotMsg1.State != "handled" {
		t.Fatalf("expected msg1=handled after claim/execution, got %+v err=%v", gotMsg1, err)
	}
	if !slices.Contains(phases1, domain.ExecutionRun) {
		t.Fatalf("expected delegate1 execution phase, got %+v", phases1)
	}

	// Worker's original task remains completely untouched (not executed, not accepted, readiness preserved).
	origAfter, err := f.store.Task(ctx, f.founder.ID, workerTask.ID)
	if err != nil || origAfter.Status != domain.Todo || origAfter.Attempts != 0 || origAfter.ActiveRun != nil || origAfter.Result != nil {
		t.Fatalf("stalled worker task was altered by supervision: %+v err=%v", origAfter, err)
	}

	// T=20m: worker still stalled; alternate delegate2 receives its own supervision notice and runs a distinct inspection.
	eng2.nextManagementAt.Store(f.now().Add(5 * time.Minute).Unix())
	f.advance(10 * time.Minute)
	sweep()

	msgs2 := f.inboxByKind(t, f.delegate2.ID, "health")
	if len(msgs2) != 1 || !domain.IsSupervisionMessageID(msgs2[0].ID) {
		t.Fatalf("expected alternate supervision notice for delegate2, got %+v", msgs2)
	}
	msg2 := msgs2[0]
	_, woke2 := f.pullUpdates(t, eng2)
	if !woke2 || eng2.nextManagementAt.Load() != 0 {
		t.Fatalf("supervision notice did not wake delegate2: woke=%v next=%d", woke2, eng2.nextManagementAt.Load())
	}
	st2, err := eng2.Step(ctx, false)
	if err != nil || st2.State != "task" || st2.TaskID == "" || st2.TaskID == insp1.ID {
		t.Fatalf("delegate2 did not schedule distinct inspection: st=%+v err=%v", st2, err)
	}
	insp2ID := st2.TaskID
	for i := range 2 {
		st, err := eng2.Step(ctx, false)
		if err != nil || st.State != "task" || st.TaskID != insp2ID {
			t.Fatalf("delegate2 inspection step %d failed: st=%+v err=%v", i, st, err)
		}
	}
	gotMsg2, err := f.store.Message(ctx, f.delegate2.ID, msg2.ID)
	if err != nil || gotMsg2.State != "handled" {
		t.Fatalf("expected msg2=handled, got %+v err=%v", gotMsg2, err)
	}
	if !slices.Contains(phases2, domain.ExecutionRun) {
		t.Fatalf("expected delegate2 execution phase, got %+v", phases2)
	}

	// Further sweeps after restart produce zero duplicates and no unnecessary Founder escalation.
	f.reopenServer(t)
	eng1 = f.openEngine(t, f.delegate1, exec1)
	eng2 = f.openEngine(t, f.delegate2, exec2)
	f.advance(10 * time.Minute)
	sweep()
	for _, m := range f.inboxByKind(t, f.founder.ID, "health") {
		if strings.Contains(m.Body, "waiting work") || strings.Contains(m.Body, "work-stalled") {
			t.Fatalf("unexpected Founder work-stalled escalation when two delegates covered: %+v", m)
		}
	}
	page, err := f.store.Tasks(ctx, f.founder.ID, domain.ListQuery{ProjectID: f.project.ID, Limit: 50})
	if err != nil || len(page.Items) != 3 { // workerTask + insp1 + insp2
		t.Fatalf("expected exactly 3 tasks (worker + 2 inspections), got %d err=%v", len(page.Items), err)
	}

	// Verify Founder escalation uses ordinary HealthMessageID and remains suppressed by updateRoutes/scanMessages.
	t.Run("founder-escalation-stays-informational", func(t *testing.T) {
		sf := newSupervisionFixture(t, false)
		sf.createReadyTask(t, sf.worker.ID)
		fEng := sf.openEngine(t, sf.founder, scriptedWorkExecutor{reply: func(provider.Invocation) (provider.Reply, error) {
			t.Fatal("informational health notice must not invoke provider")
			return provider.Reply{}, nil
		}})
		sf.pullUpdates(t, fEng)
		baseAction := sf.now().Unix() - 30
		stepSweep := func() {
			sf.publishHealth(t, sf.worker.ID, func(h *domain.WorkerHealth) {
				h.Phase, h.Blocker, h.BlockedSinceAt = "blocked", "work-prerequisite", sf.now().Unix()
				h.LastActionAt = baseAction
			})
			sf.publishHealth(t, sf.delegate1.ID, nil)
			if err := sf.store.SweepHealth(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		stepSweep()
		sf.advance(10 * time.Minute)
		stepSweep()
		fEng.nextManagementAt.Store(sf.now().Add(5 * time.Minute).Unix())
		sf.advance(10 * time.Minute)
		stepSweep()

		fMsgs := sf.inboxByKind(t, sf.founder.ID, "health")
		if len(fMsgs) != 1 || !domain.IsHealthMessageID(fMsgs[0].ID) {
			t.Fatalf("expected ordinary HealthMessageID for Founder escalation, got %+v", fMsgs)
		}
		_, woke := sf.pullUpdates(t, fEng)
		if woke || fEng.nextManagementAt.Load() == 0 {
			t.Fatalf("ordinary informational health notice must stay suppressed: woke=%v next=%d", woke, fEng.nextManagementAt.Load())
		}
		if acted, err := fEng.messages(t.Context(), fEng.Config, true, false); err != nil || acted {
			t.Fatalf("ordinary health notice should be skipped by scanMessages: acted=%v err=%v", acted, err)
		}
	})
}

func TestStallSupervisionSuppressesPausedBusyUnauthorizedAndStaleRecipients(t *testing.T) {
	setupStall := func(t *testing.T) (*supervisionFixture, domain.Task, domain.Message, *Engine, *atomic.Int64) {
		t.Helper()
		f := newSupervisionFixture(t, false)
		workerTask := f.createReadyTask(t, f.worker.ID)
		var calls atomic.Int64
		eng := f.openEngine(t, f.delegate1, inspectionExecutor(&calls, nil))
		lastAction := f.now().Unix() - 30
		for _, delta := range []time.Duration{0, 10 * time.Minute} {
			f.advance(delta)
			f.publishHealth(t, f.worker.ID, func(h *domain.WorkerHealth) {
				h.Phase, h.Blocker, h.BlockedSinceAt = "blocked", "work-prerequisite", f.now().Unix()
				h.LastActionAt = lastAction
			})
			f.publishHealth(t, f.delegate1.ID, nil)
			if err := f.store.SweepHealth(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		msgs := f.inboxByKind(t, f.delegate1.ID, "health")
		if len(msgs) != 1 || !domain.IsSupervisionMessageID(msgs[0].ID) {
			t.Fatalf("expected pending supervision notice, got %+v", msgs)
		}
		return f, workerTask, msgs[0], eng, &calls
	}

	t.Run("paused", func(t *testing.T) {
		f, _, msg, eng, calls := setupStall(t)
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
			t.Fatalf("paused delegate must not schedule supervision inspection: st=%+v err=%v", st, err)
		}
		if calls.Load() != 0 {
			t.Fatalf("paused delegate invoked provider: %d", calls.Load())
		}
		got, err := f.store.Message(ctx, f.delegate1.ID, msg.ID)
		if err != nil || got.State != "pending" {
			t.Fatalf("paused delegate mutated supervision notice: %+v err=%v", got, err)
		}
	})

	t.Run("busy", func(t *testing.T) {
		f, _, msg, eng, calls := setupStall(t)
		ctx := t.Context()
		otherTask := f.createReadyTask(t, f.delegate1.ID)
		otherTask, err := f.store.ChangeTask(ctx, f.delegate1.ID, otherTask.ID, domain.TaskChange{
			Command:      domain.Command{OperationID: domain.NewID("ws"), ExpectedRevision: otherTask.Revision},
			Kind:         "workspace",
			WorkspaceRef: "workspace_busy",
			Reason:       "Bind busy workspace",
		})
		if err != nil {
			t.Fatal(err)
		}
		otherTask, err = f.store.ChangeTask(ctx, f.delegate1.ID, otherTask.ID, domain.TaskChange{
			Command:        domain.Command{OperationID: domain.NewID("clarity"), ExpectedRevision: otherTask.Revision},
			Kind:           "clarity",
			SpecGeneration: otherTask.SpecGeneration,
			Reason:         "Clarity for busy task",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.Claim(ctx, f.delegate1.ID, otherTask.ID, domain.ClaimRequest{
			Command:        domain.Command{OperationID: domain.NewID("claim"), ExpectedRevision: otherTask.Revision},
			SpecGeneration: otherTask.SpecGeneration,
			TokenHash:      domain.Hash("busy-slot"),
			Provider:       "codex",
		}); err != nil {
			t.Fatal(err)
		}
		eng.nextManagementAt.Store(0)
		if id, err := eng.manageProject(ctx, f.delegate1, nil); err != nil || id != "" {
			t.Fatalf("busy delegate must not create supervision task: id=%q err=%v", id, err)
		}
		if calls.Load() != 0 {
			t.Fatalf("busy delegate invoked provider: %d", calls.Load())
		}
		got, err := f.store.Message(ctx, f.delegate1.ID, msg.ID)
		if err != nil || got.State != "pending" {
			t.Fatalf("busy delegate mutated supervision notice: %+v err=%v", got, err)
		}
	})

	t.Run("unauthorized", func(t *testing.T) {
		f, _, msg, eng, calls := setupStall(t)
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
			t.Fatalf("revoked delegate must not schedule inspection: st=%+v err=%v", st, err)
		}
		if calls.Load() != 0 {
			t.Fatalf("revoked delegate invoked provider: %d", calls.Load())
		}
		_, err := f.store.CreateTask(ctx, f.delegate1.ID, domain.TaskRequest{
			Command:       domain.Command{OperationID: domain.NewID("forged"), ExpectedRevision: f.project.Revision + 1},
			ProjectID:     f.project.ID,
			ManagementKey: domain.SupervisionKey(f.project, msg.ID, f.delegate1.ID),
		})
		if domain.AsFault(err).Code != domain.Denied {
			t.Fatalf("expected Denied for revoked delegate, got %v", err)
		}
	})

	t.Run("stale-recipient", func(t *testing.T) {
		f, _, msg, eng, _ := setupStall(t)
		ctx := t.Context()
		// Age delegate heartbeat past 90s while keeping worker fresh.
		f.advance(2 * time.Minute)
		f.publishHealth(t, f.worker.ID, func(h *domain.WorkerHealth) {
			h.Phase, h.Blocker, h.BlockedSinceAt = "blocked", "work-prerequisite", f.now().Unix()
			h.LastActionAt = f.now().Unix() - 900
		})
		eng.nextManagementAt.Store(0)
		if id, err := eng.manageProject(ctx, f.delegate1, nil); err != nil || id != "" {
			t.Fatalf("stale recipient must not create inspection: id=%q err=%v", id, err)
		}
		// Rotate delegate identity generation; old notice bound to previous generation must remain rejected.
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
		if _, err := f.store.BindIdentityAccount(ctx, recovered.BindingID(), recovered.SSHUser, 4302, recovered.SSHFingerprint); err != nil {
			t.Fatal(err)
		}
		ch, err := f.store.ChallengeIdentity(ctx, 4302)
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
		if _, err := f.store.ActivateIdentity(ctx, 4302, domain.ActivateIdentityRequest{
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
			ManagementKey: domain.SupervisionKey(f.project, msg.ID, f.delegate1.ID),
		})
		if domain.AsFault(err).Code != domain.Conflict {
			t.Fatalf("expected Conflict for rotated recipient generation, got %v", err)
		}
	})

	t.Run("resolved-stall-retires-unstarted-inspection", func(t *testing.T) {
		f, _, msg, eng, calls := setupStall(t)
		ctx := t.Context()
		st, err := eng.Step(ctx, false)
		if err != nil || st.State != "task" || st.TaskID == "" {
			t.Fatalf("expected scheduled inspection, got st=%+v err=%v", st, err)
		}
		inspID := st.TaskID

		// Worker completes an action and server sweeps -> notice expires to stale.
		f.advance(1 * time.Minute)
		f.publishHealth(t, f.worker.ID, func(h *domain.WorkerHealth) {
			h.Phase = "idle"
			h.LastActionAt = f.now().Unix()
		})
		f.publishHealth(t, f.delegate1.ID, nil)
		if err := f.store.SweepHealth(ctx); err != nil {
			t.Fatal(err)
		}
		gotMsg, err := f.store.Message(ctx, f.delegate1.ID, msg.ID)
		if err != nil || gotMsg.State != "stale" {
			t.Fatalf("expected stale supervision notice after stall resolved, got %+v err=%v", gotMsg, err)
		}

		// Delegate's Step runs staleInspection and retires the unstarted inspection with zero provider calls.
		if _, err := eng.Step(ctx, false); err != nil {
			t.Fatal(err)
		}
		insp, err := f.store.Task(ctx, f.delegate1.ID, inspID)
		if err != nil || insp.Status != domain.CancelledStatus || insp.Attempts != 0 {
			t.Fatalf("expected retired cancelled inspection with 0 attempts, got %+v err=%v", insp, err)
		}
		if calls.Load() != 0 {
			t.Fatalf("retired inspection must not invoke provider: %d", calls.Load())
		}
	})

	t.Run("preserves-worker-holds", func(t *testing.T) {
		f, workerTask, _, eng, _ := setupStall(t)
		ctx := t.Context()
		heldTask := f.createReadyTask(t, f.worker.ID)
		heldTask, err := f.store.ChangeTask(ctx, f.worker.ID, heldTask.ID, domain.TaskChange{
			Command:      domain.Command{OperationID: domain.NewID("ws"), ExpectedRevision: heldTask.Revision},
			Kind:         "workspace",
			WorkspaceRef: "workspace_held",
			Reason:       "Bind held workspace",
		})
		if err != nil {
			t.Fatal(err)
		}
		heldTask, err = f.store.ChangeTask(ctx, f.worker.ID, heldTask.ID, domain.TaskChange{
			Command:        domain.Command{OperationID: domain.NewID("clarity"), ExpectedRevision: heldTask.Revision},
			Kind:           "clarity",
			SpecGeneration: heldTask.SpecGeneration,
			Reason:         "Clarity for held task",
		})
		if err != nil {
			t.Fatal(err)
		}
		heldToken := domain.NewToken()
		run, err := f.store.Claim(ctx, f.worker.ID, heldTask.ID, domain.ClaimRequest{
			Command:        domain.Command{OperationID: domain.NewID("claim"), ExpectedRevision: heldTask.Revision},
			SpecGeneration: heldTask.SpecGeneration,
			TokenHash:      domain.Hash(heldToken),
			Provider:       "codex",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.Report(ctx, f.worker.ID, heldTask.ID, domain.ReportRequest{
			Command:        domain.Command{OperationID: domain.NewID("rep"), ExpectedRevision: heldTask.Revision + 1},
			RunID:          run.ID,
			Token:          heldToken,
			SpecGeneration: heldTask.SpecGeneration,
			Outcome:        "failed",
			Summary:        "Uncertain side effect retained.",
			SafeToRetry:    false,
		}); err != nil {
			t.Fatal(err)
		}
		// Run delegate supervision inspection end-to-end.
		st, err := eng.Step(ctx, false)
		if err != nil || st.State != "task" || st.TaskID == "" {
			t.Fatalf("expected inspection creation, got st=%+v err=%v", st, err)
		}
		for range 2 {
			if _, err := eng.Step(ctx, false); err != nil {
				t.Fatal(err)
			}
		}
		afterHeld, err := f.store.Task(ctx, f.founder.ID, heldTask.ID)
		if err != nil || !afterHeld.UnsafeRetry || afterHeld.RetryApproval != nil {
			t.Fatalf("supervision cleared worker unsafe-retry hold: %+v err=%v", afterHeld, err)
		}
		afterOrig, err := f.store.Task(ctx, f.founder.ID, workerTask.ID)
		if err != nil || afterOrig.Status != domain.Todo || afterOrig.Attempts != 0 {
			t.Fatalf("supervision altered worker original task: %+v err=%v", afterOrig, err)
		}
	})
}

func (f *supervisionFixture) createInheritedOccurrenceRequest(t *testing.T, approver string) (domain.Task, domain.Task, domain.Message) {
	t.Helper()
	ctx := t.Context()
	parent, err := f.store.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
		Command:            domain.Command{OperationID: domain.NewID("parent")},
		ProjectID:          f.project.ID,
		Title:              "Daily reconciliation schedule",
		Description:        "Reconcile daily ledgers.",
		AcceptanceCriteria: "Ledger balance matches.",
		Priority:           2,
		Provider:           "codex",
		Model:              "fixture-model",
		Repetitive:         true,
		Recurrence: &domain.RecurrenceRule{
			Cadence:          domain.CadenceDaily,
			Interval:         1,
			Timezone:         "UTC",
			Hour:             9,
			FirstEligibleAt:  f.now().Add(-24 * time.Hour).Unix(),
			MissedPolicy:     domain.MissedPolicyCatchUp,
			MaxCatchUp:       2,
			InheritReadiness: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	parent, err = f.store.ChangeTask(ctx, f.founder.ID, parent.ID, domain.TaskChange{
		Command:  domain.Command{OperationID: domain.NewID("assign"), ExpectedRevision: parent.Revision},
		Kind:     "assign",
		AgentID:  f.worker.ID,
		Provider: "codex",
		Model:    "fixture-model",
		Reason:   "Assign recurring schedule",
	})
	if err != nil {
		t.Fatal(err)
	}
	parent, err = f.store.ChangeTask(ctx, f.founder.ID, parent.ID, domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("todo"), ExpectedRevision: parent.Revision},
		Kind:    "status",
		Status:  domain.Todo,
		Reason:  "Activate schedule",
	})
	if err != nil {
		t.Fatal(err)
	}
	parent, err = f.store.ChangeTask(ctx, f.worker.ID, parent.ID, domain.TaskChange{
		Command:        domain.Command{OperationID: domain.NewID("clarity"), ExpectedRevision: parent.Revision},
		Kind:           "clarity",
		SpecGeneration: parent.SpecGeneration,
		Reason:         "Clarity reviewed on recurring schedule",
	})
	if err != nil {
		t.Fatal(err)
	}
	parent, err = f.store.ChangeTask(ctx, approver, parent.ID, domain.TaskChange{
		Command:        domain.Command{OperationID: domain.NewID("approve"), ExpectedRevision: parent.Revision},
		Kind:           "approve",
		SpecGeneration: parent.SpecGeneration,
		ProjectEpoch:   f.project.Epoch,
		Reason:         "Approve recurring template",
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := f.store.RecurrenceStatus(ctx, f.worker.ID, parent.ID)
	if err != nil || st.DuePeriod == nil {
		t.Fatalf("expected due occurrence period, got %+v err=%v", st, err)
	}
	occ, err := f.store.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, domain.TaskOccurrenceRequest{
		Command:          domain.Command{OperationID: domain.NewID("occ")},
		PeriodKey:        st.DuePeriod.PeriodKey,
		SpecGeneration:   parent.SpecGeneration,
		ScheduleRevision: parent.Recurrence.Revision,
		ProjectEpoch:     f.project.Epoch,
	})
	if err != nil {
		t.Fatal(err)
	}
	child, err := f.store.Task(ctx, f.founder.ID, occ.ChildTaskID)
	if err != nil || child.ParentID != parent.ID || child.Readiness == nil || !child.Readiness.Inherited {
		t.Fatalf("expected child with inherited readiness, got %+v err=%v", child, err)
	}
	msg, err := f.store.SendMessage(ctx, f.founder.ID, domain.MessageRequest{
		Command:         domain.Command{OperationID: domain.NewID("req")},
		RecipientID:     f.worker.ID,
		Body:            "Please review and accept this daily occurrence.",
		Origin:          "human",
		Kind:            "request",
		Urgent:          true,
		ResponseRequest: true,
		Request:         &domain.MessageAction{Kind: "work", ProjectID: f.project.ID, TaskID: child.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	return parent, child, msg
}

func TestInheritedOccurrenceRequestReopensOnParentApprovalWithoutChildEdit(t *testing.T) {
	f := newSupervisionFixture(t, false)
	ctx := t.Context()
	parent, child, msg := f.createInheritedOccurrenceRequest(t, f.founder.ID)

	// Reassign parent to delegate1 so parent task updates do NOT target worker by assignee;
	// updates_commit must still route parent updates to worker via task_occurrences.
	parent, err := f.store.ChangeTask(ctx, f.founder.ID, parent.ID, domain.TaskChange{
		Command:  domain.Command{OperationID: domain.NewID("reassign-parent"), ExpectedRevision: parent.Revision},
		Kind:     "assign",
		AgentID:  f.delegate1.ID,
		Provider: "codex",
		Model:    "fixture-model",
		Reason:   "Reassign parent template",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Withdraw ONLY parent readiness; child stays completely untouched.
	parent, err = f.store.ChangeTask(ctx, f.founder.ID, parent.ID, domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("withdraw"), ExpectedRevision: parent.Revision},
		Kind:    "withdraw",
		Reason:  "Temporarily withdraw template approval",
	})
	if err != nil {
		t.Fatal(err)
	}
	childBefore, err := f.store.Task(ctx, f.founder.ID, child.ID)
	if err != nil || childBefore.Revision != child.Revision || childBefore.Readiness == nil || !childBefore.Readiness.Inherited {
		t.Fatalf("child should remain unchanged after parent withdrawal: %+v err=%v", childBefore, err)
	}

	var providerCalls atomic.Int64
	var requestPosts atomic.Int64
	exec := scriptedWorkExecutor{reply: func(inv provider.Invocation) (provider.Reply, error) {
		providerCalls.Add(1)
		return provider.Reply{Outcome: "responded", RequestDecision: "accept", Summary: "Accepting occurrence."}, nil
	}}
	workerEng := f.openEngine(t, f.worker, exec)
	wrapTransport := func(eng *Engine) {
		base := eng.Client.HTTP.Transport
		eng.Client.HTTP.Transport = pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodPost && r.URL.Path == api.Path("messages", msg.ID, "request") {
				requestPosts.Add(1)
			}
			return base.RoundTrip(r)
		})
	}
	wrapTransport(workerEng)
	f.pullUpdates(t, workerEng)

	// First pass: provider proposes accept, preflight/server isolates the wait without executing or accepting.
	if _, err := workerEng.messages(ctx, workerEng.Config, true, false); err != nil {
		t.Fatal(err)
	}
	if providerCalls.Load() != 1 || requestPosts.Load() != 0 {
		t.Fatalf("expected 1 review call and 0 rejected posts (preflight isolated), got calls=%d posts=%d", providerCalls.Load(), requestPosts.Load())
	}
	journals1, err := workerEng.State.Journals(ctx, false)
	if err != nil || len(journals1) != 1 || journals1[0].State != "reply-rejected" {
		t.Fatalf("expected 1 retained reply-rejected journal, got %+v err=%v", journals1, err)
	}
	j1 := journals1[0]
	items, err := workerEng.recoveryItems(ctx)
	if err != nil || len(items) != 1 || items[0].State != "waiting" || !items[0].CanRecheck || items[0].TaskID != child.ID {
		t.Fatalf("expected 1 waiting recovery item for child, got %+v err=%v", items, err)
	}

	// Unchanged prerequisites: child comment/worklog, parent worklog, parent pause/unpause while unapproved,
	// worker restart, and Founder recheck must all stay blocked with ZERO repeated inference or writes.
	if _, err := f.store.CreateEntry(ctx, f.founder.ID, child.ID, domain.EntryRequest{
		Command: domain.Command{OperationID: domain.NewID("comment")},
		Kind:    "comment",
		Body:    "Status note without open questions.",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.CreateEntry(ctx, f.founder.ID, child.ID, domain.EntryRequest{
		Command: domain.Command{OperationID: domain.NewID("worklog")},
		Kind:    "worklog",
		Body:    "Child worklog note.",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.CreateEntry(ctx, f.founder.ID, parent.ID, domain.EntryRequest{
		Command: domain.Command{OperationID: domain.NewID("pworklog")},
		Kind:    "worklog",
		Body:    "Parent worklog note.",
	}); err != nil {
		t.Fatal(err)
	}
	pausedRule := *parent.Recurrence
	pausedRule.Revision = 0
	pausedRule.ReconcileRequired = false
	pausedRule.Paused = true
	parent, err = f.store.ChangeTask(ctx, f.founder.ID, parent.ID, domain.TaskChange{
		Command:    domain.Command{OperationID: domain.NewID("pause-rec"), ExpectedRevision: parent.Revision},
		Kind:       "recurrence",
		Recurrence: &pausedRule,
		Reason:     "Pause while unapproved",
	})
	if err != nil {
		t.Fatal(err)
	}
	pausedRule.Paused = false
	parent, err = f.store.ChangeTask(ctx, f.founder.ID, parent.ID, domain.TaskChange{
		Command:    domain.Command{OperationID: domain.NewID("unpause-rec"), ExpectedRevision: parent.Revision},
		Kind:       "recurrence",
		Recurrence: &pausedRule,
		Reason:     "Unpause while still unapproved",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Restart worker local state and trigger Founder recheck while parent is still unapproved.
	workerEng = f.openEngine(t, f.worker, exec)
	wrapTransport(workerEng)
	if err := workerEng.recheckRecovery(ctx, items[0].ID); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if acted, err := workerEng.messages(ctx, workerEng.Config, true, false); err != nil || acted {
			t.Fatalf("unchanged prerequisite must stay isolated: acted=%v err=%v", acted, err)
		}
	}
	if providerCalls.Load() != 1 || requestPosts.Load() != 0 {
		t.Fatalf("unchanged prerequisites triggered repeated calls/writes: calls=%d posts=%d", providerCalls.Load(), requestPosts.Load())
	}
	j1After, err := workerEng.State.Journal(ctx, j1.ID)
	if err != nil || j1After.State != "reply-rejected" || !bytes.Equal(j1After.Reply, j1.Reply) {
		t.Fatalf("original proposal was mutated or dropped: %+v err=%v", j1After, err)
	}

	// Restore ONLY parent approval without editing child -> update_feed wakes worker and fresh review accepts M.
	childPreApprove, err := f.store.Task(ctx, f.founder.ID, child.ID)
	if err != nil {
		t.Fatal(err)
	}
	parent, err = f.store.ChangeTask(ctx, f.founder.ID, parent.ID, domain.TaskChange{
		Command:        domain.Command{OperationID: domain.NewID("reapprove"), ExpectedRevision: parent.Revision},
		Kind:           "approve",
		SpecGeneration: parent.SpecGeneration,
		ProjectEpoch:   f.project.Epoch,
		Reason:         "Restore template readiness",
	})
	if err != nil {
		t.Fatal(err)
	}
	childPostApprove, err := f.store.Task(ctx, f.founder.ID, child.ID)
	if err != nil || childPostApprove.Revision != childPreApprove.Revision || childPostApprove.Readiness.At != childPreApprove.Readiness.At {
		t.Fatalf("child should remain unedited by parent approval: before=%+v after=%+v err=%v", childPreApprove, childPostApprove, err)
	}

	// Real server update_feed wakes the child's worker even though parent is assigned to delegate1.
	updates, woke := f.pullUpdates(t, workerEng)
	if !woke || !slices.ContainsFunc(updates, func(u domain.Update) bool { return u.Topic == "task" && u.SourceID == parent.ID }) {
		t.Fatalf("parent approval did not wake child occurrence worker: woke=%v updates=%+v", woke, updates)
	}

	// Fresh review runs (new journal j2, NOT replaying j1) and accepts the queued work request.
	if acted, err := workerEng.messages(ctx, workerEng.Config, true, false); err != nil || !acted {
		t.Fatalf("restored parent approval did not permit fresh review: acted=%v err=%v", acted, err)
	}
	if providerCalls.Load() != 2 || requestPosts.Load() != 1 {
		t.Fatalf("expected 1 fresh review and 1 accepted request write, got calls=%d posts=%d", providerCalls.Load(), requestPosts.Load())
	}
	gotMsg, err := f.store.Message(ctx, f.founder.ID, msg.ID)
	if err != nil || gotMsg.Request == nil || gotMsg.Request.State != "accepted" {
		t.Fatalf("expected accepted request after parent approval restored, got %+v err=%v", gotMsg, err)
	}
	// Original proposal j1 is retained untouched; a distinct j2 applied the new decision.
	j1Final, err := workerEng.State.Journal(ctx, j1.ID)
	if err != nil || j1Final.State != "reply-rejected" || !bytes.Equal(j1Final.Reply, j1.Reply) {
		t.Fatalf("original proposal was replayed or modified: %+v err=%v", j1Final, err)
	}
	allJournals, err := workerEng.State.Journals(ctx, false)
	if err != nil || len(allJournals) != 2 {
		t.Fatalf("expected 2 distinct journals (original rejected + fresh accepted), got %+v err=%v", allJournals, err)
	}
	if live, err := workerEng.recoveryItems(ctx); err != nil || len(live) != 0 {
		t.Fatalf("resolved wait still listed in recoveryItems: %+v err=%v", live, err)
	}
	if err := workerEng.recheckRecovery(ctx, items[0].ID); domain.AsFault(err).Code != domain.Conflict {
		t.Fatalf("stale recheck ID should return Conflict, got %v", err)
	}
}

func TestInheritedOccurrencePrerequisiteWaitPreservesRetryBudgetAndServerRejections(t *testing.T) {
	t.Run("retry-budget-preserved-across-prerequisite-restart-and-recheck", func(t *testing.T) {
		f := newSupervisionFixture(t, false)
		ctx := t.Context()
		parent, child, msg := f.createInheritedOccurrenceRequest(t, f.founder.ID)

		var step atomic.Int64
		exec := scriptedWorkExecutor{reply: func(inv provider.Invocation) (provider.Reply, error) {
			n := step.Add(1)
			switch n {
			case 1, 2:
				// Malformed request replies (missing request_decision) spend 2 of 3 planning attempts.
				return provider.Reply{Outcome: "responded", Summary: "Malformed reply"}, nil
			case 3:
				// Valid accept hits withdrawn parent prerequisite wait.
				return provider.Reply{Outcome: "responded", RequestDecision: "accept", Summary: "Accepting occurrence"}, nil
			default:
				// 3rd malformed reply after parent approval restores must immediately exhaust the 3-attempt budget.
				return provider.Reply{Outcome: "responded", Summary: "Third malformed reply"}, nil
			}
		}}
		workerEng := f.openEngine(t, f.worker, exec)

		// Burn 2 planning attempts (retry-wait at attempts 1 and 2).
		for attempt := 1; attempt <= 2; attempt++ {
			if _, err := workerEng.messages(ctx, workerEng.Config, true, false); domain.AsFault(err).Code != domain.Provider {
				t.Fatalf("attempt %d: expected Provider fault for malformed reply, got %v", attempt, err)
			}
			items, err := workerEng.recoveryItems(ctx)
			if err != nil || len(items) != 1 || items[0].State != "retry-wait" || items[0].Attempts != attempt {
				t.Fatalf("attempt %d: expected retry-wait with Attempts=%d, got %+v err=%v", attempt, attempt, items, err)
			}
			f.setNow(time.Unix(items[0].NextRetryAt, 0))
		}

		// Withdraw parent readiness; 3rd invocation returns valid accept -> isolated as prerequisite wait preserving Attempts=2.
		parent, err := f.store.ChangeTask(ctx, f.founder.ID, parent.ID, domain.TaskChange{
			Command: domain.Command{OperationID: domain.NewID("withdraw"), ExpectedRevision: parent.Revision},
			Kind:    "withdraw",
			Reason:  "Withdraw template before accept",
		})
		if err != nil {
			t.Fatal(err)
		}
		if acted, err := workerEng.messages(ctx, workerEng.Config, true, false); err != nil || acted {
			t.Fatalf("expected prerequisite fence on 3rd invocation: acted=%v err=%v", acted, err)
		}
		items, err := workerEng.recoveryItems(ctx)
		if err != nil || len(items) != 1 || items[0].State != "waiting" || !items[0].CanRecheck || items[0].Attempts != 2 || items[0].TaskID != child.ID {
			t.Fatalf("expected prerequisite wait preserving Attempts=2, got %+v err=%v", items, err)
		}

		// Restart worker, change operation ID, and run Founder recheck while parent stays unapproved: budget stays 2, zero calls.
		workerEng = f.openEngine(t, f.worker, exec)
		if err := workerEng.recheckRecovery(ctx, items[0].ID); err != nil {
			t.Fatal(err)
		}
		for _, opCtx := range []context.Context{ctx, WithRequestedAction(ctx, domain.NewID("manual"))} {
			if acted, err := workerEng.messages(opCtx, workerEng.Config, true, false); err != nil || acted || step.Load() != 3 {
				t.Fatalf("unchanged wait should not invoke provider: acted=%v err=%v calls=%d", acted, err, step.Load())
			}
		}

		// Restore ONLY parent readiness -> fresh review runs, returns 3rd malformed reply -> immediately exhausts (3/3).
		if _, err := f.store.ChangeTask(ctx, f.founder.ID, parent.ID, domain.TaskChange{
			Command:        domain.Command{OperationID: domain.NewID("reapprove"), ExpectedRevision: parent.Revision},
			Kind:           "approve",
			SpecGeneration: parent.SpecGeneration,
			ProjectEpoch:   f.project.Epoch,
			Reason:         "Restore template readiness",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := workerEng.messages(ctx, workerEng.Config, true, false); domain.AsFault(err).Code != domain.Provider {
			t.Fatalf("expected Provider fault on 3rd malformed reply, got %v", err)
		}
		if step.Load() != 4 {
			t.Fatalf("expected 4th invocation after parent approval restored, got %d", step.Load())
		}
		finalItems, err := workerEng.recoveryItems(ctx)
		if err != nil || len(finalItems) != 1 || finalItems[0].State != "blocked" || finalItems[0].CanRecheck || finalItems[0].Attempts != maxTextAttempts {
			t.Fatalf("expected exhausted blocked budget (3/3), got %+v err=%v", finalItems, err)
		}

		// Restart + 24h elapsed + operation-ID change + recheck attempt must NOT reset the exhausted budget.
		f.advance(24 * time.Hour)
		workerEng = f.openEngine(t, f.worker, exec)
		if err := workerEng.recheckRecovery(ctx, finalItems[0].ID); domain.AsFault(err).Code != domain.Conflict {
			t.Fatalf("recheck must reject exhausted budget, got %v", err)
		}
		for _, opCtx := range []context.Context{ctx, WithRequestedAction(ctx, domain.NewID("manual"))} {
			if acted, err := workerEng.messages(opCtx, workerEng.Config, true, false); err != nil || acted || step.Load() != 4 {
				t.Fatalf("exhausted budget reset after restart or operation-ID change: acted=%v err=%v calls=%d", acted, err, step.Load())
			}
		}
		gotMsg, err := f.store.Message(ctx, f.founder.ID, msg.ID)
		if err != nil || gotMsg.Request == nil || gotMsg.Request.State != "queued" {
			t.Fatalf("request should remain queued after exhausted failure: %+v err=%v", gotMsg, err)
		}
	})

	t.Run("server-rejected-parent-withdraw-and-recurrence-pause-without-child-edit", func(t *testing.T) {
		f := newSupervisionFixture(t, false)
		ctx := t.Context()
		parent, child, msg := f.createInheritedOccurrenceRequest(t, f.founder.ID)
		childRev := child.Revision

		// Trigger a real TOCTOU server Prerequisite rejection: preflightAcceptance sees approved
		// parent, then right before POST /v1/messages/{id}/request commits, parent is paused.
		var calls, posts atomic.Int64
		var pauseOnce atomic.Bool
		exec := scriptedWorkExecutor{reply: func(provider.Invocation) (provider.Reply, error) {
			calls.Add(1)
			return provider.Reply{Outcome: "responded", RequestDecision: "accept", Summary: "Accepting occurrence"}, nil
		}}
		workerEng := f.openEngine(t, f.worker, exec)
		wrap := func(eng *Engine) {
			base := eng.Client.HTTP.Transport
			eng.Client.HTTP.Transport = pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPost && r.URL.Path == api.Path("messages", msg.ID, "request") {
					posts.Add(1)
					if pauseOnce.CompareAndSwap(false, true) {
						rule := *parent.Recurrence
						rule.Revision, rule.ReconcileRequired = 0, false
						rule.Paused = true
						updated, err := f.store.ChangeTask(ctx, f.founder.ID, parent.ID, domain.TaskChange{
							Command:    domain.Command{OperationID: domain.NewID("pause-toctou"), ExpectedRevision: parent.Revision},
							Kind:       "recurrence",
							Recurrence: &rule,
							Reason:     "Pause template between preflight and request commit",
						})
						if err != nil {
							return nil, err
						}
						parent = updated
					}
				}
				return base.RoundTrip(r)
			})
		}
		wrap(workerEng)

		// First attempt hits server validApproval Prerequisite rejection and isolates via waitForPrerequisite.
		if acted, err := workerEng.messages(ctx, workerEng.Config, true, false); err != nil || acted {
			t.Fatalf("expected server Prerequisite rejection to isolate wait: acted=%v err=%v", acted, err)
		}
		if calls.Load() != 1 || posts.Load() != 1 {
			t.Fatalf("expected 1 review and 1 server-rejected post, got calls=%d posts=%d", calls.Load(), posts.Load())
		}
		items, err := workerEng.recoveryItems(ctx)
		if err != nil || len(items) != 1 || items[0].State != "waiting" || !items[0].CanRecheck {
			t.Fatalf("expected waiting recovery item, got %+v err=%v", items, err)
		}

		// While parent stays paused (even though both parent.Readiness and child.Readiness are still set!):
		// restart + recheck + repeated polls cause ZERO repeated calls or writes.
		workerEng = f.openEngine(t, f.worker, exec)
		wrap(workerEng)
		f.pullUpdates(t, workerEng)
		if err := workerEng.recheckRecovery(ctx, items[0].ID); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			if acted, err := workerEng.messages(ctx, workerEng.Config, true, false); err != nil || acted {
				t.Fatalf("paused parent wait must stay isolated: acted=%v err=%v", acted, err)
			}
		}
		if calls.Load() != 1 || posts.Load() != 1 {
			t.Fatalf("unchanged paused parent caused repeated calls/writes: calls=%d posts=%d", calls.Load(), posts.Load())
		}

		// Unpause ONLY parent without re-approving it yet: recurrence changes invalidate parent readiness,
		// so the worker must remain isolated with zero extra calls/posts.
		rule := *parent.Recurrence
		rule.Revision, rule.ReconcileRequired = 0, false
		rule.Paused = false
		parent, err = f.store.ChangeTask(ctx, f.founder.ID, parent.ID, domain.TaskChange{
			Command:    domain.Command{OperationID: domain.NewID("unpause-rec"), ExpectedRevision: parent.Revision},
			Kind:       "recurrence",
			Recurrence: &rule,
			Reason:     "Resume schedule before re-approving template",
		})
		if err != nil {
			t.Fatal(err)
		}
		if acted, err := workerEng.messages(ctx, workerEng.Config, true, false); err != nil || acted || calls.Load() != 1 || posts.Load() != 1 {
			t.Fatalf("unapproved unpaused parent must remain isolated: acted=%v err=%v calls=%d posts=%d", acted, err, calls.Load(), posts.Load())
		}
		f.pullUpdates(t, workerEng)

		// Now restore ONLY parent readiness approval (without editing child).
		parent, err = f.store.ChangeTask(ctx, f.founder.ID, parent.ID, domain.TaskChange{
			Command:        domain.Command{OperationID: domain.NewID("reapprove-parent"), ExpectedRevision: parent.Revision},
			Kind:           "approve",
			SpecGeneration: parent.SpecGeneration,
			ProjectEpoch:   f.project.Epoch,
			Reason:         "Restore template readiness after unpause",
		})
		if err != nil {
			t.Fatal(err)
		}
		cAfter, err := f.store.Task(ctx, f.founder.ID, child.ID)
		if err != nil || cAfter.Revision != childRev {
			t.Fatalf("child should remain unedited: before=%d after=%d err=%v", childRev, cAfter.Revision, err)
		}

		// Server update_feed wakes the child occurrence worker for the parent approval update.
		updates, woke := f.pullUpdates(t, workerEng)
		if !woke || !slices.ContainsFunc(updates, func(u domain.Update) bool { return u.Topic == "task" && u.SourceID == parent.ID }) {
			t.Fatalf("parent re-approval did not wake child occurrence worker: woke=%v updates=%+v", woke, updates)
		}

		// Fresh review runs and accepts M (original j1 retained, never replayed).
		if acted, err := workerEng.messages(ctx, workerEng.Config, true, false); err != nil || !acted {
			t.Fatalf("re-approved parent did not reopen request: acted=%v err=%v", acted, err)
		}
		if calls.Load() != 2 || posts.Load() != 2 {
			t.Fatalf("expected fresh review and accepted write, got calls=%d posts=%d", calls.Load(), posts.Load())
		}
		gotMsg, err := f.store.Message(ctx, f.founder.ID, msg.ID)
		if err != nil || gotMsg.Request == nil || gotMsg.Request.State != "accepted" {
			t.Fatalf("expected accepted request after parent unpause, got %+v err=%v", gotMsg, err)
		}
		if err := workerEng.recheckRecovery(ctx, items[0].ID); !errors.Is(err, domain.AsFault(err)) || domain.AsFault(err).Code != domain.Conflict {
			t.Fatalf("old recheck ID must fail with Conflict, got %v", err)
		}
	})
}
