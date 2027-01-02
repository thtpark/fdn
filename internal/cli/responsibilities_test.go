package cli

import (
	"context"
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
	"github.com/thtpark/fdn/internal/observe"
)

func TestResponsibilityCLIAndEmbeddedFounderReuseExactProposal(t *testing.T) {
	ctx := context.Background()
	worker := config.DefaultWorker(filepath.Join(t.TempDir(), "state"))
	state, err := local.Open(ctx, worker.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	const id = "responsibility_a"
	record := domain.Responsibility{ID: id, OwnerID: "agent_a", ProjectID: "project_a", Revision: 8, Paused: true}
	var writes, reads int
	mode := "manual"
	client := &api.Client{Local: true, BaseURL: "https://identity.local", Credential: config.Credential{AgentID: "agent_founder"}}
	client.HTTP = &http.Client{Transport: upgradeHTTPFixture(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		w.Header().Set("X-Fdn-API-Version", strconv.Itoa(domain.APIVersion))
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/me":
			diagnosticsEnvelope(t, w, domain.Agent{ID: client.Credential.AgentID, Founder: true, Active: true, Mode: mode}, nil)
		case "GET /v1/responsibilities":
			reads++
			if r.URL.Query().Encode() != "cursor=opaque&limit=10&owner=agent_a&project=project_a" {
				t.Fatal("responsibility filters lost", r.URL)
			}
			diagnosticsEnvelope(t, w, domain.Page[domain.Responsibility]{Items: []domain.Responsibility{record}}, nil)
		case "GET /v1/responsibilities/" + id:
			reads++
			diagnosticsEnvelope(t, w, record, nil)
		case "POST /v1/responsibilities":
			writes++
			var req domain.ResponsibilityRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID != id || !req.Paused || req.OperationID != "pause-a" || req.ExpectedRevision != 7 {
				t.Fatal("changed exact proposal", req, err)
			}
			diagnosticsEnvelope(t, w, record, nil)
		default:
			t.Fatal("unexpected request", r.Method, r.URL)
		}
		return w.Result(), nil
	})}
	embedded, err := NewEmbedded(worker, state, client, func() any { return nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []observe.Query{
		{Kind: "responsibilities", Owner: record.OwnerID, Project: record.ProjectID, Limit: 10, Cursor: "opaque"},
		{Kind: "responsibility", ID: id},
	} {
		if data, err := embedded.Snapshot(ctx, q); err != nil || !strings.Contains(string(data), id) {
			t.Fatal("embedded responsibility read failed", q, string(data), err)
		}
	}
	args := []string{"responsibility", "set", "--input", "-"}
	body := json.RawMessage(`{"id":"responsibility_a","owner_id":"agent_a","project_id":"project_a","title":"Check status","instructions":"Review interactions.","trigger":"schedule","interval_minutes":30,"paused":true}`)
	for range 2 {
		if _, err := embedded.Mutate(ctx, args, body, "pause-a", 7); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := embedded.Mutate(ctx, args, body, "pause-a", 8); err == nil || domain.AsFault(err).Code != domain.Conflict {
		t.Fatal("reused operation with different revision", err)
	}
	mode = "ai"
	if _, err := embedded.Mutate(ctx, args, body, "pause-b", 7); err == nil || domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatal("embedded edit skipped manual mode check", err)
	}
	for _, input := range [][]string{{"list", "--actor", "agent_b"}, {"list", "--limit", "101"}, {"show"}, {"show", "a", "b"}, {"show", "../me"}, {"report"}} {
		if _, err := (&app{}).responsibilityCommand(ctx, &embedded.res, input); err == nil || domain.AsFault(err).Code != domain.Invalid {
			t.Fatal("invalid responsibility command accepted", input, err)
		}
	}
	if writes != 2 || reads != 2 {
		t.Fatal("unexpected extra proposal or revision fetch", writes, reads)
	}
}

func TestResponsibilityToolProfilesLocalConfigOnly(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	file := filepath.Join(root, "config", "agent.json")
	if out, code := invoke(t, "agent", []string{"--config", file, "config", "init", "--state", filepath.Join(root, "state")}, nil); code != 0 {
		t.Fatal(out.Error)
	}
	args := []string{"--config", file, "config", "set", "--input", "-"}
	profile := config.ResponsibilityTool{
		Name: "inventory", ProjectID: "project_example", OwnerID: "agent_example",
		Executable: "/usr/local/bin/check-inventory", Arguments: []string{"--pending"},
	}
	patch := map[string]any{"responsibility_tools": []config.ResponsibilityTool{profile}}
	check := func(input any, count int, wantSuccess bool) {
		t.Helper()
		if out, code := invoke(t, "agent", args, input); (code == 0) != wantSuccess {
			t.Fatal(input, code, out.Error)
		}
		c, err := config.LoadWorker(file)
		if err != nil || len(c.ResponsibilityTools) != count || (count > 0 && (c.ResponsibilityTools[0].Name != profile.Name || c.ResponsibilityTools[0].Format != profile.Format)) {
			t.Fatal("incorrect local tool profiles", c.ResponsibilityTools, err)
		}
	}
	check(patch, 1, true)
	profile.Format = config.ObservationItemsV1
	check(map[string]any{"responsibility_tools": []config.ResponsibilityTool{profile}}, 1, true)
	bad := profile
	bad.Format = "unsupported"
	check(map[string]any{"responsibility_tools": []config.ResponsibilityTool{bad}}, 1, false)
	check(map[string]any{"poll_seconds": 60}, 1, true)
	check(map[string]any{"responsibility_tools": []config.ResponsibilityTool{profile, profile}}, 1, false)
	check(map[string]any{"responsibility_tools": []config.ResponsibilityTool{}}, 0, true)
	body, _ := json.Marshal(patch)
	if _, err := (&Embedded{}).Mutate(t.Context(), args[2:], body, "set-tools", 0); err == nil || domain.AsFault(err).Code != domain.Denied {
		t.Fatal("remote profile editing must stay outside the embedded write capability", err)
	}
}
