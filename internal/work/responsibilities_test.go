package work

import (
	"context"
	"encoding/json"
	"io"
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
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/filestore"
	"github.com/thtpark/fdn/internal/foundation"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
	"github.com/thtpark/fdn/internal/testidentity"
)

type checkFixture struct {
	store          *foundation.Store
	clock          *atomic.Int64
	now            func() time.Time
	founder, owner domain.Agent
	project        domain.Project
	input          domain.ResponsibilityRequest
	item           domain.Responsibility
	conf           config.Worker
	state          *local.State
	client         *api.Client
	loseAck        bool
}

func newCheckFixture(t *testing.T, trigger string, names ...string) *checkFixture {
	t.Helper()
	f := &checkFixture{}
	ctx := context.Background()
	root := t.TempDir()
	store, err := foundation.OpenWithFiles(ctx, filepath.Join(root, "server", "foundation.sqlite"),
		foundation.FileStoreOptions{Permissions: filestore.PermissionFunc(func(context.Context, string, []uint32) error { return nil })})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	var clock atomic.Int64
	clock.Store(time.Now().Unix())
	now := func() time.Time { return time.Unix(clock.Load(), 0) }
	store.SetClock(now)
	founder, err := testidentity.Register(ctx, store, "", "Founder", 5501)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := testidentity.Register(ctx, store, founder.ID, "Owner", 5502)
	if err != nil {
		t.Fatal(err)
	}
	project, err := store.CreateProject(ctx, founder.ID, domain.ProjectRequest{Command: domain.Command{OperationID: "project-responsibility"}, Name: "Shipping"})
	if err != nil {
		t.Fatal(err)
	}
	input := domain.ResponsibilityRequest{Command: domain.Command{OperationID: "watch-responsibility"}, Title: "Watch delayed orders", Instructions: "Check for delayed orders. Flag a delay over 24 hours.", ProjectID: project.ID, OwnerID: owner.ID, IntervalMinutes: 30, Trigger: trigger, Tools: names}
	item, err := store.SetResponsibility(ctx, founder.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := api.NewAuthenticated(store, nil, func(r *http.Request) (domain.Agent, error) { return testidentity.Authenticate(store, r) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	httpServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Fdn-API-Version", strconv.Itoa(domain.APIVersion))
		srv.Handler().ServeHTTP(w, r)
	}))
	t.Cleanup(httpServer.Close)
	conf := config.DefaultWorker(filepath.Join(root, owner.ID))
	conf.Mode, conf.Provider, conf.Model = owner.Mode, "codex", "fixture-model"
	state, err := local.Open(ctx, conf.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { state.Close() })
	if _, err := state.RefreshInventory(ctx, nil); err != nil {
		t.Fatal(err)
	}
	inventory, err := state.SystemCapabilitiesInventory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = state.Put(ctx, "initial-review", inventory.Hash()); err != nil {
		t.Fatal(err)
	}
	tr := testidentity.Transport(httpServer.Client().Transport, owner.ID)
	client := &api.Client{BaseURL: httpServer.URL, Credential: config.Credential{AgentID: owner.ID}, HTTP: &http.Client{Transport: pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		response, err := tr.RoundTrip(r)
		if err == nil && f.loseAck && r.URL.Path == api.Path("responsibilities", item.ID, "report") && response.StatusCode == http.StatusOK {
			f.loseAck = false
			response.Body.Close()
			return nil, io.ErrUnexpectedEOF
		}
		return response, err
	})}}
	f.store, f.clock, f.now = store, &clock, now
	f.founder, f.owner, f.project = founder, owner, project
	f.input, f.item, f.conf, f.state, f.client = input, item, conf, state, client
	return f
}

func TestResponsibilityWorkerEvaluatesInSlotAndReplaysLostDraftReceipt(t *testing.T) {
	ctx := context.Background()
	f := newCheckFixture(t, "project")
	store, clock, now := f.store, f.clock, f.now
	founder, owner, project := f.founder, f.owner, f.project
	input, item, conf, state, client := f.input, f.item, f.conf, f.state, f.client
	calls := 0
	engine := New(conf, "", client, state, scriptedWorkExecutor{reply: func(inv provider.Invocation) (provider.Reply, error) {
		calls++
		var launch Launch
		_, raw, _ := cutPromptContext(inv.Prompt)
		if err := json.Unmarshal([]byte(raw), &launch); err != nil {
			t.Fatal(err)
		}
		if inv.Coding || inv.Workspace != "" || launch.Task != nil || launch.Phase != "responsibility" || launch.Responsibility == nil || launch.Responsibility.ID != item.ID || len(launch.SharedNotes) != 3 || len(launch.Knowledge) != 0 {
			t.Fatalf("check lacked its exact read-only context: %+v", launch)
		}
		if len(launch.Responsibility.RecentTasks) == 0 {
			return provider.Reply{Outcome: "clear", Summary: "No orders in the queue."}, nil
		}
		return provider.Reply{Outcome: "reviewed", Summary: "The shipment needs review.", FollowUp: &provider.ResponsibilityFollowUp{Draft: &domain.ResponsibilityDraft{Title: "Investigate delay", Description: "Identify the cause of the shipping delay.", AcceptanceCriteria: "Record the cause and resolution."}}}, nil
	}})
	engine.Now = now
	read := func() domain.Responsibility {
		current, err := store.Responsibility(ctx, founder.ID, item.ID)
		if err != nil {
			t.Fatal(err)
		}
		return current
	}
	check := func() {
		t.Helper()
		status, err := engine.Step(ctx, false)
		if err != nil || status.State != "responsibility" {
			t.Fatalf("expected a check, got %+v, %v", status, err)
		}
	}
	check()
	if current := read(); current.LastOutcome != "clear" || current.NextCheckAt != now().Unix()+1800 || calls != 1 || len(current.RecentTasks) != 0 {
		t.Fatal("clear check created work", current, calls)
	}
	clock.Add(8)
	schedule := &workDeadline{}
	if acted, err := engine.checkResponsibilities(context.WithValue(ctx, workDeadlineContext{}, schedule), conf, owner.ID, false); err != nil || acted || !schedule.at.Equal(time.Unix(read().NextCheckAt, 0)) {
		t.Fatal("timer did not retain the next check", schedule, err)
	}
	clock.Store(read().NextCheckAt)
	check()
	if calls != 1 || len(read().History) != 2 {
		t.Fatal("unchanged evidence invoked the provider", calls)
	}
	if _, err := store.CreateTask(ctx, founder.ID, domain.TaskRequest{Command: domain.Command{OperationID: "order-arrived"}, Title: "Order is 48 hours late", ProjectID: project.ID, Description: "Send the order.", AcceptanceCriteria: "Delivery confirmed."}); err != nil {
		t.Fatal(err)
	}
	if read().NextCheckAt != clock.Load()+60 {
		t.Fatal("project event did not advance the next check", read())
	}
	clock.Add(60)
	f.loseAck = true
	if _, err := engine.Step(ctx, false); err == nil || domain.AsFault(err).Code != domain.Unavailable || f.loseAck {
		t.Fatal("expected lost report acknowledgement", err)
	}
	if status, err := engine.Step(ctx, false); err != nil || status.State != "reconciled" {
		t.Fatal("replay failed", status, err)
	}
	current := read()
	if calls != 2 || current.LastOutcome != "attention" || current.LastTaskID == "" || len(current.RecentTasks) != 2 || len(current.History) != 3 {
		t.Fatal("unexpected follow-up after replay", current, calls)
	}
	draft, err := store.Task(ctx, founder.ID, current.LastTaskID)
	if err != nil || draft.Status != domain.Draft || draft.AssigneeID != "" || draft.Readiness != nil || draft.Verification != nil {
		t.Fatal("check granted authority", draft, err)
	}
	input.ID, input.OperationID, input.ExpectedRevision, input.Paused = item.ID, "pause-check", current.Revision, true
	if _, err := store.SetResponsibility(ctx, founder.ID, input); err != nil {
		t.Fatal(err)
	}
	clock.Add(1800)
	if acted, err := engine.checkResponsibilities(ctx, conf, owner.ID, false); err != nil || acted || calls != 2 {
		t.Fatal("paused check ran", acted, calls, err)
	}
}

func TestResponsibilityChecksHaveScopedRepliesAndStableSignals(t *testing.T) {
	tasks := []domain.ResponsibilityTask{{ID: "task_one", Revision: 1}, {ID: "task_two", Revision: 3}}
	r := domain.Responsibility{ID: "responsibility_one", OwnerID: "agent_one", ProjectID: "project_one", Trigger: "project", Revision: 1, RecentTasks: tasks}
	project := domain.Project{ID: r.ProjectID}
	hash := func() string { return responsibilitySignal(r, project, nil, "") }
	first := hash()
	slices.Reverse(tasks)
	if first != hash() {
		t.Fatal("presentation order triggered new inference")
	}
	tasks[0].Revision++
	if first == hash() {
		t.Fatal("changed task was missed")
	}
	launch := Launch{Phase: "responsibility", AgentID: r.OwnerID, Project: &project, Responsibility: &responsibilityContext{Responsibility: r, Signal: hash()}}
	good := provider.Reply{Outcome: "reviewed", Summary: "Already tracked", FollowUp: &provider.ResponsibilityFollowUp{TaskID: "task_two"}}
	if err := validateTextPhase(launch, good); err != nil {
		t.Fatal(err)
	}
	if err := validateTextPhase(Launch{Phase: "onboarding"}, good); err == nil {
		t.Fatal("proposal leaked to another phase")
	}
	for _, bad := range []provider.Reply{
		{Outcome: "reviewed", Summary: "Invented task", FollowUp: &provider.ResponsibilityFollowUp{TaskID: "task_absent"}},
		{Outcome: "reviewed", Summary: "Approved", Decision: "accept"},
		{Outcome: "clear", Summary: "Unexpected action", FollowUp: good.FollowUp},
		{Outcome: "clear", Summary: "Changed provider", Preferences: &provider.PreferenceChoice{Provider: "codex"}},
		{Outcome: "blocked", Summary: strings.Repeat("x", 4097)},
	} {
		if err := validateTextPhase(launch, bad); err == nil {
			t.Fatalf("accepted invalid check %#v", bad)
		}
	}
	launch2 := launch
	second := *launch.Responsibility
	second.ID = "responsibility_two"
	launch2.Responsibility = &second
	if textActionHash(launch) == textActionHash(launch2) {
		t.Fatal("unrelated checks share a retry fence")
	}
}

func TestResponsibilitySelectionHonorsOwnerAndDoesNotStarveOrdinaryWork(t *testing.T) {
	f := newPushFixture(t)
	e := f.engine
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	e.Now = func() time.Time { return now }
	legacy := true
	first := domain.Responsibility{ID: "responsibility_oldest", OwnerID: f.me.ID, ProjectID: f.project.ID, NextCheckAt: now.Unix() - 3, Trigger: "schedule", IntervalMinutes: 5, Revision: 1}
	other, paused, bad, second := first, first, first, first
	other.OwnerID = "agent_other"
	paused.Paused = true
	bad.IntervalMinutes = 1
	second.ID = "responsibility_next"
	second.NextCheckAt = now.Unix()
	second.Trigger = "github"
	second.Repository = "invalid repo"
	reports := 0
	e.Client.HTTP.Transport = pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/v1/responsibilities":
			if legacy {
				return f.response(nil, domain.Fail(domain.Denied, "old server"))
			}
			if r.URL.Query().Get("owner") != f.me.ID {
				t.Fatal("wrong owner filter")
			}
			if r.URL.Query().Get("cursor") == "" {
				return f.response(domain.Page[domain.Responsibility]{Items: []domain.Responsibility{other, paused, second}, NextCursor: "next"}, nil)
			}
			return f.response(domain.Page[domain.Responsibility]{Items: []domain.Responsibility{first}}, nil)
		case api.Path("responsibilities", first.ID):
			return f.response(bad, nil)
		case api.Path("responsibilities", second.ID):
			return f.response(second, nil)
		case api.Path("responsibilities", second.ID, "report"):
			var report domain.ResponsibilityReport
			if err := json.NewDecoder(r.Body).Decode(&report); err != nil || report.Outcome != "blocked" || report.Draft != nil || report.TaskID != "" {
				t.Fatal("expected a blocked observation without tasks", report, err)
			}
			reports++
			return f.response(second, nil)
		default:
			return f.RoundTrip(r)
		}
	})
	if acted, err := e.checkResponsibilities(ctx, e.Config, f.me.ID, false); acted || err != nil {
		t.Fatal("legacy server blocked ordinary work", err)
	}
	legacy = false
	if acted, err := e.checkResponsibilities(ctx, e.Config, f.me.ID, false); !acted || err == nil || domain.AsFault(err).Code != domain.Invalid {
		t.Fatal("invalid schedule was accepted", err)
	}
	if acted, err := e.checkResponsibilities(ctx, e.Config, f.me.ID, false); acted || err != nil {
		t.Fatal("cooldown failed to yield an ordinary work turn", err)
	}
	now = now.Add(5 * time.Second)
	if acted, err := e.checkResponsibilities(ctx, e.Config, f.me.ID, false); !acted || err != nil || reports != 1 || f.executor.invocations.Load() != 0 {
		t.Fatal("next assignment was starved, ran a model or failed to report blocked", err, reports)
	}
	if updateRoutes(domain.Update{Topic: "responsibility"}, f.me.ID) != updateWork {
		t.Fatal("responsibility edits need to wake the work slot")
	}
}
