package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/observe"
)

func TestTaskSummaryCLIAndEmbeddedObserverRead(t *testing.T) {
	ctx := context.Background()
	worker, file, requests := operationCLIFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/task-summary" {
			t.Error("unexpected task summary request", r.Method, r.URL.String())
		}
		diagnosticsEnvelope(t, w, domain.TaskSummary{
			ProjectID:            r.URL.Query().Get("project"),
			AssigneeID:           r.URL.Query().Get("assignee"),
			IncludeArchived:      r.URL.Query().Get("include_archived") == "true",
			Total:                9,
			Backlog:              2,
			Todo:                 3,
			InProgress:           1,
			AwaitingVerification: 2,
			Done:                 1,
			Closed:               0,
			ByStatus: map[string]int{
				"draft":       1,
				"backlogged":  1,
				"todo":        3,
				"in-progress": 1,
				"completed":   2,
				"done":        1,
			},
			ServerObservedAt: 1730000000,
		}, nil)
	})

	envelope, code := invoke(t, "agent", []string{"--config", file, "task", "summary", "--project", "project_1", "--assignee", "agent_1", "--include-archived"}, nil)
	if code != 0 || !envelope.OK {
		t.Fatal("task summary failed", envelope, code)
	}
	var summary domain.TaskSummary
	if err := json.Unmarshal(envelope.Data, &summary); err != nil {
		t.Fatal(err)
	}
	if summary.Total != 9 || summary.AwaitingVerification != 2 || summary.ProjectID != "project_1" || !summary.IncludeArchived {
		t.Fatalf("unexpected CLI summary output: %+v", summary)
	}

	state, err := local.Open(ctx, worker.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { state.Close() })
	client, err := api.NewLocalClient(worker)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	if err := config.Read(worker.CredentialFile, &client.Credential); err != nil {
		t.Fatal(err)
	}
	embedded, err := NewEmbedded(worker, state, client, func() any {
		return map[string]any{"runtime": "foreground-founder", "ready": true}
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := embedded.Snapshot(ctx, observe.Query{Kind: "taskSummary", Project: "project_1"})
	if err != nil {
		t.Fatal(err)
	}
	var embeddedSummary domain.TaskSummary
	if err := json.Unmarshal(raw, &embeddedSummary); err != nil {
		t.Fatal(err)
	}
	if embeddedSummary.Total != 9 || embeddedSummary.ProjectID != "project_1" {
		t.Fatalf("unexpected embedded summary output: %+v", embeddedSummary)
	}

	for _, req := range requests() {
		if req.method != http.MethodGet || len(req.body) != 0 {
			t.Fatal("task summary performed an unexpected mutation", req)
		}
	}
}
