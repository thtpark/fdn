package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func TestModelOptionsNativeAPIPreservesComputerAuthenticationAndReadPrivacy(t *testing.T) {
	f := newAuthenticationAPIFixture(t)
	path := Path("agents", f.target.ID, "model-options")
	now := time.Now().Unix()
	observation := domain.ProviderCatalogObservation{Version: domain.ProviderCatalogVersion, ObservedAt: now,
		Providers: []domain.ProviderModelCatalog{{Provider: "copilot", Version: "1.0.1", Authentication: "authenticated",
			ObservedAt: now, Models: []string{"native-authenticated-model"}}}}
	envelope, code := f.request(t, f.target, http.MethodPost, path, domain.ProviderCatalogRequest{
		Command: domain.Command{OperationID: "model-catalog-native"}, Observation: observation})
	if code != http.StatusOK || !envelope.OK {
		t.Fatal("native catalog publication failed", code, envelope.Error)
	}
	envelope, code = f.request(t, f.founder, http.MethodGet, path, nil)
	var options domain.AgentModelOptions
	if err := json.Unmarshal(envelope.Data, &options); err != nil || code != http.StatusOK || len(options.Computers) != 1 ||
		options.Computers[0].BindingID != f.target.ID || !options.Computers[0].Allows("copilot", "native-authenticated-model", options.ServerObservedAt) {
		t.Fatal("native catalog lost scoped authentication/model facts", options, code, err)
	}
	if _, code := f.request(t, f.founder, http.MethodPost, path, domain.ProviderCatalogRequest{
		Command: domain.Command{OperationID: "forged-model-catalog"}, Observation: observation}); code != http.StatusForbidden {
		t.Fatal("Founder impersonated a target-computer observation", code)
	}
	if _, code := f.request(t, f.target, http.MethodGet, path+"?raw=true", nil); code != http.StatusBadRequest {
		t.Fatal("model discovery accepted unsupported raw selectors", code)
	}
}

func TestSavedCodexNativeTransportRoundTripAndAuthority(t *testing.T) {
	f := newAuthenticationAPIFixture(t)
	f.server.health.close()
	ctx := context.Background()
	founder := messageFixtureClient(t, f.server, f.founder.ID)
	delegate := messageFixtureClient(t, f.server, f.delegate.ID)
	target := messageFixtureClient(t, f.server, f.target.ID)

	modelPath := Path("agents", f.target.ID, "model-options")
	prefPath := Path("agents", f.target.ID, "preferences")
	now := time.Now().Unix()
	obs := domain.ProviderCatalogObservation{
		Version: domain.ProviderCatalogVersion, ObservedAt: now,
		Providers: []domain.ProviderModelCatalog{{
			Provider: "codex", Version: "0.180.0", Authentication: "credentials-present-unverified",
			ObservedAt: now, Models: []string{}, SuggestedModels: []string{"codex-suggested", "codex-alt"},
		}},
	}
	published, err := Call[domain.ComputerModelOptions](ctx, target, http.MethodPost, modelPath, domain.ProviderCatalogRequest{
		Command: domain.Command{OperationID: domain.NewID("op")}, Observation: obs,
	})
	if err != nil || len(published.Observation.Providers) != 1 ||
		!slices.Equal(published.Observation.Providers[0].SuggestedModels, []string{"codex-suggested", "codex-alt"}) {
		t.Fatal("native catalog publish lost suggested Codex model IDs", published, err)
	}

	founderOpts, err := Call[domain.AgentModelOptions](ctx, founder, http.MethodGet, modelPath, nil)
	if err != nil || len(founderOpts.Computers) != 1 ||
		founderOpts.Computers[0].Allows("codex", "codex-suggested", founderOpts.ServerObservedAt) ||
		!founderOpts.Computers[0].SuggestsCodex("codex-suggested", founderOpts.ServerObservedAt) ||
		!slices.Equal(founderOpts.Computers[0].Observation.Providers[0].SuggestedModels, []string{"codex-suggested", "codex-alt"}) {
		t.Fatal("Founder native model-options lost saved Codex suggestions", founderOpts, err)
	}
	for _, nonFounder := range []*Client{target, delegate} {
		opts, err := Call[domain.AgentModelOptions](ctx, nonFounder, http.MethodGet, modelPath, nil)
		if err != nil || len(opts.Computers) != 1 || len(opts.Computers[0].Observation.Providers[0].SuggestedModels) != 0 {
			t.Fatal("non-Founder native model-options exposed saved Codex suggestions", opts, err)
		}
	}

	providerName, modelName := "codex", "codex-suggested"
	binding := domain.ProviderCatalogBinding{
		BindingID: published.BindingID, Generation: published.Generation, AllowUnverifiedCodex: true,
	}
	unopted := domain.ProviderCatalogBinding{
		BindingID: published.BindingID, Generation: published.Generation, AllowUnverifiedCodex: false,
	}
	if _, err := Call[domain.ProviderPreferences](ctx, target, http.MethodPost, prefPath, domain.AgentPreferencesRequest{
		Command:  domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: 1},
		Provider: &providerName, Model: &modelName, Reason: "Unauthorized opt-in", Catalog: &binding,
	}); domain.AsFault(err).Code != domain.Denied {
		t.Fatal("non-Founder opted into saved Codex preferences over native transport", err)
	}
	if _, err := Call[domain.ProviderPreferences](ctx, founder, http.MethodPost, prefPath, domain.AgentPreferencesRequest{
		Command:  domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: 1},
		Provider: &providerName, Model: &modelName, Reason: "Missing opt-in", Catalog: &unopted,
	}); domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatal("Founder preference succeeded without explicit allow_unverified_codex", err)
	}
	prefReq := domain.AgentPreferencesRequest{
		Command:  domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: 1},
		Provider: &providerName, Model: &modelName, Reason: "Explicit Founder saved Codex choice", Catalog: &binding,
	}
	savedPref, err := Call[domain.ProviderPreferences](ctx, founder, http.MethodPost, prefPath, prefReq)
	if err != nil || savedPref.Provider != providerName || savedPref.Model != modelName || savedPref.Revision != 2 {
		t.Fatal("Founder native preference binding failed", savedPref, err)
	}
	replayedPref, err := Call[domain.ProviderPreferences](ctx, founder, http.MethodPost, prefPath, prefReq)
	if err != nil || replayedPref != savedPref {
		t.Fatal("Founder native preference replay diverged", replayedPref, err)
	}

	task, err := Call[domain.Task](ctx, founder, http.MethodPost, "/v1/tasks", domain.TaskRequest{
		Command: domain.Command{OperationID: domain.NewID("op")}, ProjectID: f.project.ID,
		Title: "Native saved Codex task binding", Description: "Check Founder catalog opt-in over S2.",
		AcceptanceCriteria: "Native transport preserves allow_unverified_codex.",
	})
	if err != nil {
		t.Fatal(err)
	}
	taskChangePath := Path("tasks", task.ID, "change")
	if _, err := Call[domain.Task](ctx, delegate, http.MethodPost, taskChangePath, domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision},
		Kind:    "assign", AgentID: f.target.ID, Provider: providerName, Model: modelName,
		Reason: "Delegate cannot opt in", Catalog: &binding,
	}); domain.AsFault(err).Code != domain.Denied {
		t.Fatal("delegate opted into saved Codex on task assign over native transport", err)
	}
	if _, err := Call[domain.Task](ctx, founder, http.MethodPost, taskChangePath, domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision},
		Kind:    "assign", AgentID: f.target.ID, Provider: providerName, Model: modelName,
		Reason: "Missing explicit opt-in", Catalog: &unopted,
	}); domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatal("Founder task assign succeeded without explicit allow_unverified_codex", err)
	}
	task, err = Call[domain.Task](ctx, founder, http.MethodPost, taskChangePath, domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision},
		Kind:    "assign", AgentID: f.target.ID, Provider: providerName, Model: modelName,
		Reason: "Founder explicit saved Codex assign", Catalog: &binding,
	})
	if err != nil || task.AssigneeID != f.target.ID || task.Provider != providerName || task.Model != modelName {
		t.Fatal("Founder native task assign with saved Codex binding failed", task, err)
	}
	task, err = Call[domain.Task](ctx, founder, http.MethodPost, taskChangePath, domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision},
		Kind:    "provider", Provider: providerName, Model: "",
		Reason: "Founder explicit saved Codex provider default", Catalog: &binding,
	})
	if err != nil || task.Provider != providerName || task.Model != "" {
		t.Fatal("Founder native task provider update with saved Codex binding failed", task, err)
	}
}
