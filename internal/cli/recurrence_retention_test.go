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

func TestRecurrenceAndRetentionCLIEmbeddedAndObserverContracts(t *testing.T) {
	ctx := context.Background()
	worker, file, _ := operationCLIFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/me":
			diagnosticsEnvelope(t, w, domain.Agent{ID: "agent_founder", Name: "Founder", Founder: true, Active: true, Mode: "manual", Revision: 1}, nil)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/tasks/task_parent/recurrence":
			diagnosticsEnvelope(t, w, domain.RecurrenceStatus{
				TaskID:           "task_parent",
				Configured:       true,
				Eligible:         true,
				SpecGeneration:   2,
				ScheduleRevision: 1,
				ProjectEpoch:     1,
				NextDueAt:        1796688000,
			}, nil)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/tasks/task_parent/occurrences":
			diagnosticsEnvelope(t, w, domain.Page[domain.TaskOccurrence]{
				Items: []domain.TaskOccurrence{{
					ID:          "occurrence_1",
					ParentID:    "task_parent",
					PeriodKey:   "weekly:2026-12-07",
					ChildTaskID: "task_child_1",
				}},
			}, nil)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/tasks/task_parent/occurrences":
			var req domain.TaskOccurrenceRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			diagnosticsEnvelope(t, w, domain.TaskOccurrence{
				ID:               "occurrence_1",
				ParentID:         "task_parent",
				PeriodKey:        req.PeriodKey,
				ChildTaskID:      "task_child_1",
				SpecGeneration:   req.SpecGeneration,
				ScheduleRevision: req.ScheduleRevision,
				ProjectEpoch:     req.ProjectEpoch,
			}, nil)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/retention":
			diagnosticsEnvelope(t, w, domain.RetentionReport{
				ObservedAt: 1796200000,
				Classes:    []domain.RetentionClassSummary{{Name: "events", Rows: 42, Prunable: true, RetentionPolicy: "bounded age/min-keep prune"}},
			}, nil)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/retention/prune":
			var req domain.RetentionPruneRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			diagnosticsEnvelope(t, w, domain.RetentionPruneOutcome{
				DryRun:          req.DryRun,
				EventsPruned:    10,
				OccurrencesKept: 3,
				After:           domain.RetentionReport{ObservedAt: 1796200000, Classes: []domain.RetentionClassSummary{}},
			}, nil)
		default:
			t.Errorf("unexpected CLI recurrence/retention path: %s %s", r.Method, r.URL.RequestURI())
		}
	})

	if resp, code := invoke(t, "agent", []string{"--config", file, "task", "recurrence", "task_parent"}, nil); code != 0 || !resp.OK {
		t.Fatalf("task recurrence failed: %+v code=%d", resp, code)
	}
	if resp, code := invoke(t, "agent", []string{"--config", file, "task", "occurrences", "task_parent", "--limit", "10"}, nil); code != 0 || !resp.OK {
		t.Fatalf("task occurrences failed: %+v code=%d", resp, code)
	}
	genInput := map[string]any{"period_key": "weekly:2026-12-07", "spec_generation": 2, "schedule_revision": 1, "project_epoch": 1}
	if resp, code := invoke(t, "agent", []string{"--config", file, "--operation-id", "op_gen_1", "task", "generate", "task_parent", "--input", "-"}, genInput); code != 0 || !resp.OK {
		t.Fatalf("task generate failed: %+v code=%d", resp, code)
	}
	if resp, code := invoke(t, "agent", []string{"--config", file, "retention", "status"}, nil); code != 0 || !resp.OK {
		t.Fatalf("retention status failed: %+v code=%d", resp, code)
	}
	pruneInput := map[string]any{"events_max_age_seconds": 86400, "dry_run": true, "reason": "Preview retention"}
	if resp, code := invoke(t, "agent", []string{"--config", file, "--operation-id", "op_prune_1", "retention", "prune", "--input", "-"}, pruneInput); code != 0 || !resp.OK {
		t.Fatalf("retention prune failed: %+v code=%d", resp, code)
	}
	if resp, code := invoke(t, "agent", []string{"--config", file, "work", "retention", "--dry-run"}, nil); code != 0 || !resp.OK {
		t.Fatalf("work retention failed: %+v code=%d", resp, code)
	}

	state, err := local.Open(ctx, worker.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	client, err := api.NewLocalClient(worker)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := config.Read(worker.CredentialFile, &client.Credential); err != nil {
		t.Fatal(err)
	}
	embedded, err := NewEmbedded(worker, state, client, func() any { return map[string]bool{"ready": true} })
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []observe.Query{
		{Kind: "taskRecurrence", ID: "task_parent"},
		{Kind: "taskOccurrences", ID: "task_parent", Limit: 10},
		{Kind: "retention"},
	} {
		if _, err := embedded.Snapshot(ctx, q); err != nil {
			t.Fatalf("embedded snapshot %s failed: %v", q.Kind, err)
		}
	}
	if _, err := embedded.Mutate(ctx, []string{"retention", "prune", "--input", "-"},
		json.RawMessage(`{"events_max_age_seconds":86400,"dry_run":true,"reason":"Mobile preview"}`), "op_mobile_prune", 0); err != nil {
		t.Fatalf("embedded retention prune failed: %v", err)
	}
}
