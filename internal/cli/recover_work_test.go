package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/evolution"
	"github.com/thtpark/fdn/internal/local"
)

type recoveryRoundTrip func(*http.Request) (*http.Response, error)

func (f recoveryRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRecoverWorkEmbeddedAndCLI(t *testing.T) {
	ctx := t.Context()
	cfg := config.DefaultWorker(filepath.Join(t.TempDir(), "state"))
	state, err := local.Open(ctx, cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	target := domain.NewID("agent")
	actor := domain.Agent{ID: domain.NewID("agent"), Active: true, Founder: true, Mode: "ai"}
	client := &api.Client{Local: true, Credential: config.Credential{AgentID: actor.ID}, BaseURL: "https://fixture.invalid", HTTP: &http.Client{}}
	var supported, discovered bool
	var writes int
	client.HTTP.Transport = recoveryRoundTrip(func(r *http.Request) (*http.Response, error) {
		response := httptest.NewRecorder()
		response.Header().Set("X-Fdn-API-Version", strconv.Itoa(domain.APIVersion))
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/me":
			diagnosticsEnvelope(t, response, actor, nil)
		case "GET /v1/protocol":
			if r.URL.Query().Get("profile") != evolution.RecoverWorkOffer {
				t.Fatal("incorrect discovery", r.URL)
			}
			if !supported {
				diagnosticsEnvelope(t, response, nil, domain.AsFault(domain.Fail(domain.Denied, "old peer")))
				break
			}
			manifest, err := evolution.Negotiate(evolution.RecoverWorkOffer, "fixture", nil)
			if err != nil {
				t.Fatal(err)
			}
			diagnosticsEnvelope(t, response, manifest, nil)
			discovered = true
		case "POST " + api.Path("agents", target, "recover-work"):
			var req domain.AgentResetRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.OperationID != "recover-fixture" || req.Reason != "Recover one worker" || !discovered || !actor.Founder {
				t.Fatal("bad recovery request", req, err)
			}
			writes++
			diagnosticsEnvelope(t, response, domain.AgentOperation{Version: domain.AgentOperationVersion, ID: "agent_operation_fixture", TargetID: target, State: "queued", Kind: "work-recovery", ExpectedFence: domain.Hash("one")}, nil)
		default:
			t.Fatal("unexpected remote call", r.Method, r.URL)
		}
		return response.Result(), nil
	})
	embedded, err := NewEmbedded(cfg, state, client, func() any { return nil })
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"agent", "recover-work", target, "--input", "-"}
	mutate := func(body string) (json.RawMessage, error) {
		return embedded.Mutate(ctx, args, json.RawMessage(body), "recover-fixture", 0)
	}
	const reason = `{"reason":"Recover one worker"}`
	if _, err := mutate(reason); err == nil || writes != 0 {
		t.Fatal("unsupported peer received a write", err)
	}
	supported = true
	actor.Founder = false
	if _, err := mutate(reason); err == nil || writes != 0 {
		t.Fatal("non Founder received control", err)
	}
	actor.Founder = true
	if _, err := mutate(`{"reason":"Recover one worker","force":true}`); err == nil || writes != 0 {
		t.Fatal("accepted extra authority", err)
	}
	data, err := mutate(reason)
	var result domain.AgentOperation
	if err != nil || json.Unmarshal(data, &result) != nil || result.TargetID != target || result.State != "queued" || writes != 1 {
		t.Fatal("missing typed receipt", string(data), err, writes)
	}
}
