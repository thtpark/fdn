package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/observe"
)

func TestTaskCoordinationCLIAndEmbeddedObserverFilters(t *testing.T) {
	ctx := t.Context()
	worker := config.DefaultWorker(filepath.Join(t.TempDir(), "state"))
	state, err := local.Open(ctx, worker.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()

	want := domain.Page[domain.Task]{NextCursor: "next", Items: []domain.Task{{
		ID: "task_dispatch", ProjectID: "project_fulfillment", AssigneeID: "agent_worker", Status: domain.Todo,
		Coordination: &domain.TaskCoordination{
			OwnerID: "agent_owner", DependsOn: []string{"task_invoice", "task_stock"},
			EscalateAfterMinutes: 15, EscalateTo: "agent_delegate",
		},
		PendingDependencies: []string{"task_stock"}, CoordinationSince: 1000, EscalatedAt: 1900, DependencyRevision: 3,
	}}}
	const filters = "assignee=agent_worker&cursor=opaque&depends_on=task_stock&include_archived=true&limit=10&owner=agent_owner&project=project_fulfillment&status=todo"
	var reads int
	client := &api.Client{Local: true, BaseURL: "https://identity.local", Credential: config.Credential{AgentID: "agent_founder"}}
	client.HTTP = &http.Client{Transport: upgradeHTTPFixture(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/tasks" || r.URL.Query().Encode() != filters {
			t.Fatal("unexpected task request", r.Method, r.URL)
		}
		reads++
		w := httptest.NewRecorder()
		w.Header().Set("X-Fdn-API-Version", strconv.Itoa(domain.APIVersion))
		diagnosticsEnvelope(t, w, want, nil)
		return w.Result(), nil
	})}
	embedded, err := NewEmbedded(worker, state, client, func() any { return nil })
	if err != nil {
		t.Fatal(err)
	}
	got, err := (&app{}).taskCommand(ctx, &embedded.res, []string{
		"list", "--owner", "agent_owner", "--depends-on", "task_stock", "--assignee", "agent_worker",
		"--project", "project_fulfillment", "--status", "todo", "--limit", "10", "--cursor", "opaque", "--include-archived",
	})
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("CLI coordination page: %+v %v", got, err)
	}
	q := observe.Query{
		Kind: "tasks", Owner: "agent_owner", DependsOn: "task_stock", Assignee: "agent_worker",
		Project: "project_fulfillment", Status: "todo", Cursor: "opaque", Limit: 10, Archived: true,
	}
	raw, err := embedded.Snapshot(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	var page domain.Page[domain.Task]
	if err := json.Unmarshal(raw, &page); err != nil || !reflect.DeepEqual(page, want) || reads != 2 {
		t.Fatalf("observer coordination page after %d reads: %+v %v", reads, page, err)
	}
}
