package work

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/filestore"
	"github.com/thtpark/fdn/internal/foundation"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
	"github.com/thtpark/fdn/internal/testidentity"
)

func TestDelegateReadinessOnlyRechecksNewInput(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := foundation.OpenWithFiles(ctx, filepath.Join(root, "server", "foundation.sqlite"),
		foundation.FileStoreOptions{Permissions: filestore.PermissionFunc(func(context.Context, string, []uint32) error { return nil })})
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(err)
	defer store.Close()
	founder, err := testidentity.Register(ctx, store, "", "Founder", 6100)
	must(err)
	reviewer, err := testidentity.Register(ctx, store, founder.ID, "Reviewer", 6101)
	must(err)
	worker, err := testidentity.Register(ctx, store, founder.ID, "Worker", 6102)
	must(err)
	project, err := store.Project(ctx, founder.ID, domain.FoundationProjectID)
	must(err)
	project, err = store.Delegate(ctx, founder.ID, project.ID, domain.GrantRequest{Command: domain.Command{OperationID: "delegate", ExpectedRevision: project.Revision}, AgentID: reviewer.ID})
	must(err)
	task, err := store.CreateTask(ctx, founder.ID, domain.TaskRequest{Command: domain.Command{OperationID: "task"}, ProjectID: project.ID, Title: "Readiness", Description: "Bound the reconnect window.", AcceptanceCriteria: "Test the retry budget."})
	must(err)
	current := func() domain.Task {
		t.Helper()
		next, err := store.Task(ctx, founder.ID, task.ID)
		must(err)
		return next
	}
	change := func(req domain.TaskChange) {
		t.Helper()
		req.Command = domain.Command{OperationID: domain.NewID("change"), ExpectedRevision: current().Revision}
		req.Reason = "Refine the task"
		_, err := store.ChangeTask(ctx, founder.ID, task.ID, req)
		must(err)
	}
	change(domain.TaskChange{Kind: "assign", AgentID: worker.ID})
	change(domain.TaskChange{Kind: "status", Status: domain.Todo})
	comment := func(body string) domain.Entry {
		t.Helper()
		entry, err := store.CreateEntry(ctx, worker.ID, task.ID, domain.EntryRequest{Command: domain.Command{OperationID: domain.NewID("feedback")}, Kind: "comment", Body: body})
		must(err)
		return entry
	}

	srv, err := api.NewAuthenticated(store, nil, func(r *http.Request) (domain.Agent, error) { return testidentity.Authenticate(store, r) })
	must(err)
	defer srv.Close()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Fdn-API-Version", strconv.Itoa(domain.APIVersion))
		srv.Handler().ServeHTTP(w, r)
	}))
	defer server.Close()
	tr := testidentity.Transport(server.Client().Transport, reviewer.ID)
	// The authority watcher shares this transport with the review. Drop exactly
	// one successful feedback acknowledgement, never a concurrent update read.
	var loseAck atomic.Bool
	transport := pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		response, err := tr.RoundTrip(r)
		if err == nil && r.Method == http.MethodPost && r.URL.Path == api.Path("tasks", task.ID, "entries") && response.StatusCode == http.StatusOK && loseAck.CompareAndSwap(true, false) {
			response.Body.Close()
			return nil, io.ErrUnexpectedEOF
		}
		return response, err
	})
	client := &api.Client{BaseURL: server.URL, HTTP: &http.Client{Transport: transport}, Credential: config.Credential{AgentID: reviewer.ID}}
	conf := config.DefaultWorker(filepath.Join(root, reviewer.ID))
	conf.Mode, conf.Provider, conf.Model = reviewer.Mode, "codex", "fixture-model"
	state, err := local.Open(ctx, conf.StateDir)
	must(err)
	defer state.Close()
	calls := 0
	outcome := "blocked"
	duringReview := false
	var respond *bool
	engine := New(conf, "", client, state, scriptedWorkExecutor{reply: func(inv provider.Invocation) (provider.Reply, error) {
		calls++
		if inv.Coding {
			t.Fatal("readiness cannot execute work")
		}
		if duringReview {
			duringReview = false
			comment("New evidence arrived during the review.")
		}
		if respond != nil {
			return provider.Reply{Outcome: outcome, Summary: "Waiting for the budget decision.", ResponseRequested: respond}, nil
		}
		return provider.Reply{Outcome: outcome, Summary: "Clarify the retry budget."}, nil
	}})
	must(engine.beginHealth(ctx, conf))
	check := func(want bool) {
		t.Helper()
		before := calls
		acted, _, err := engine.delegateStep(ctx, conf, false, reviewer)
		must(err)
		if acted != want || (calls == before+1) != want {
			t.Fatalf("expected review=%v, got acted=%v, calls=%d, task=%+v", want, acted, calls, current())
		}
	}

	check(true)
	check(false)
	if current().Readiness != nil || current().DiscussionGeneration != 1 {
		t.Fatal("blocked feedback granted approval or posted duplicate comments")
	}
	comment("Use two retries.")
	outcome = "paused"
	fyi := false
	respond = &fyi
	check(true)
	check(false)

	// A new question suspends review until its thread gets an answer.
	question := comment("Do we also need a timeout?")
	check(false)
	answer, err := store.CreateEntry(ctx, founder.ID, task.ID, domain.EntryRequest{
		Command: domain.Command{OperationID: domain.NewID("answer")}, Kind: "comment",
		ParentID: question.ID, Body: "Yes, specify a timeout.",
	})
	must(err)
	// The response is lost after the server accepts our feedback. Another
	// author updates the task before the exact journal is replayed.
	loseAck.Store(true)
	_, _, err = engine.delegateStep(ctx, conf, false, reviewer)
	if err == nil || loseAck.Load() || calls != 3 {
		t.Fatal("expected lost feedback acknowledgement", err, calls)
	}
	comment("Timeout is five seconds.")
	generation := current().DiscussionGeneration
	handled, err := engine.reconcile(ctx, false)
	must(err)
	if !handled || current().DiscussionGeneration != generation || calls != 3 {
		t.Fatal("replay repeated feedback or inference")
	}
	check(true)
	check(false)

	// Only the initial actionable request and the Founder's actual reply
	// should wake Worker, never a status update or its replay.
	attention, err := store.Attention(ctx, worker.ID, "", 200)
	must(err)
	if len(attention.Items) != 2 || (attention.Items[0].EntryID != answer.ID && attention.Items[1].EntryID != answer.ID) {
		t.Fatal("status-only feedback or replay changed actionable attention", attention)
	}
	respond = nil

	// A specification edit and a project epoch change independently invalidate
	// the review. Concurrent input arriving before our comment remains unread.
	spec := "The retry budget is two attempts."
	change(domain.TaskChange{Kind: "edit", AcceptanceCriteria: &spec})
	check(true)
	check(false)
	_, err = store.ChangeProject(ctx, founder.ID, project.ID, domain.ProjectChange{Command: domain.Command{OperationID: "epoch", ExpectedRevision: project.Revision}, Description: &spec, Reason: "Update the project scope"})
	must(err)
	duringReview = true
	check(true)
	check(true)
	check(false)
	if current().Readiness != nil {
		t.Fatal("paused review approved the task")
	}
	comment("Confirmed with the owner.")
	outcome = "clear"
	generation = current().DiscussionGeneration
	check(true)
	if current().Readiness == nil || current().DiscussionGeneration != generation {
		t.Fatal("clear should approve without posting feedback")
	}
	check(false)
}
