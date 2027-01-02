package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
)

func TestPriorityCLIProjectsLabelsAndReplaysTheSameWireRequest(t *testing.T) {
	ctx := t.Context()
	state, err := local.Open(ctx, filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	task := domain.Task{ID: "task_sample", ProjectID: "project_sample", Revision: 1, Title: "Sample", Priority: 4, Importance: 2}
	client := &api.Client{Local: true, BaseURL: "https://identity.local", Credential: config.Credential{AgentID: "agent_owner"}}
	writes := 0
	client.HTTP = &http.Client{Transport: upgradeHTTPFixture(func(r *http.Request) (*http.Response, error) {
		var result any = task
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/tasks":
			if r.URL.Query().Has("priority-labels") {
				t.Fatal("presentation leaked into transport")
			}
			result = domain.Page[domain.Task]{Items: []domain.Task{task}, NextCursor: "next"}
		case r.Method == "GET" && r.URL.Path == "/v1/tasks/"+task.ID:
		case r.Method == "POST" && (r.URL.Path == "/v1/tasks" || r.URL.Path == "/v1/tasks/"+task.ID+"/change"):
			var req map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			if string(req["priority"]) != "4" {
				t.Fatal("expected rank 4", req)
			}
			if r.URL.Path == "/v1/tasks" {
				if string(req["project_id"]) != `"project_sample"` || string(req["importance"]) != "2" {
					t.Fatal("lost fields", req)
				}
			} else if string(req["expected_revision"]) != "1" || string(req["kind"]) != `"edit"` || req["importance"] != nil || req["description"] != nil {
				t.Fatal("priority-only edit changed other fields", req)
			}
			writes++
		default:
			t.Fatal(r.Method, r.URL)
		}
		w := httptest.NewRecorder()
		w.Header().Set("X-Fdn-API-Version", strconv.Itoa(domain.APIVersion))
		diagnosticsEnvelope(t, w, result, nil)
		return w.Result(), nil
	})}
	res := &resources{state: state, client: client}
	check := func(named bool, body string, args ...string) {
		t.Helper()
		a := &app{in: strings.NewReader(body), operation: "test-" + args[0]}
		if body != "" {
			args = append(args, "--input", "-")
		}
		if named {
			args = append(args, "--priority-labels")
		}
		value, err := a.taskCommand(ctx, res, args)
		if err != nil {
			t.Fatal(args, err)
		}
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Priority json.RawMessage `json:"priority"`
		}
		if args[0] == "list" {
			var page domain.Page[json.RawMessage]
			if err := json.Unmarshal(data, &page); err != nil || page.NextCursor != "next" || len(page.Items) != 1 {
				t.Fatal("lost page", err)
			}
			data = page.Items[0]
		}
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		want := "4"
		if named {
			want = `"P1"`
		}
		if string(got.Priority) != want {
			t.Fatal(args, string(data))
		}
	}
	// The second write on the same operation ID exercises proposal hash compatibility.
	for _, named := range []bool{false, true} {
		priority := "4"
		if named {
			priority = `"P1"`
		}
		check(named, "", "list")
		check(named, "", "show", task.ID)
		check(named, `{"priority":`+priority+`,"project_id":"project_sample","importance":2}`, "create")
		check(named, `{"kind":"edit","priority":`+priority+`,"expected_revision":1,"reason":"Urgent"}`, "change", task.ID)
	}
	if writes != 4 {
		t.Fatal(writes)
	}
}

func TestPriorityCLIRejectsUnknownInputAndKeepsOmissions(t *testing.T) {
	for _, body := range []string{`{"priority":"P0"}`, `{"priority":"P5"}`, `{"priority":"1"}`, `{"priority":"P1","unrelated":1}`} {
		a := &app{in: strings.NewReader(body)}
		if _, err := a.taskInput([]string{"--input", "-"}, &domain.TaskRequest{}); err == nil {
			t.Fatal(body)
		}
	}
	a := &app{in: strings.NewReader(`{"kind":"edit","importance":3}`)}
	var change domain.TaskChange
	if _, err := a.taskInput([]string{"--input", "-"}, &change); err != nil || change.Priority != nil || change.Importance == nil || *change.Importance != 3 {
		t.Fatal("omission", err)
	}
}

func TestPriorityCLILeavesOpaqueAndSparseFieldsIntact(t *testing.T) {
	const source = `{"priority":4,"future":{"priority":1,"value":9007199254740993}}`
	raw := json.RawMessage(source)
	got, err := taskResult(raw, true, nil)
	if err != nil || string(raw) != source {
		t.Fatal("stored receipt changed", err)
	}
	fields := got.(map[string]json.RawMessage)
	if len(fields) != 2 || string(fields["priority"]) != `"P1"` || string(fields["future"]) != `{"priority":1,"value":9007199254740993}` {
		t.Fatal("projection altered unrelated fields", fields)
	}
	for _, source := range []string{`{"priority":5}`, `{"id":"task_only"}`} {
		got, err := taskResult(json.RawMessage(source), true, nil)
		if err != nil || string(got.(json.RawMessage)) != source {
			t.Fatal("unknown rank was rewritten", err)
		}
	}
}
