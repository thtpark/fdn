package foundation

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func publishCatalog(t *testing.T, f *fixture, auth string) domain.ComputerModelOptions {
	t.Helper()
	models := []string{}
	if auth == "authenticated" {
		models = []string{"available-model"}
	}
	c, err := f.s.PublishProviderCatalog(context.Background(), f.worker.ID, domain.ProviderCatalogRequest{
		Command: op(), Observation: domain.ProviderCatalogObservation{Version: domain.ProviderCatalogVersion,
			ObservedAt: f.now.Unix(), Providers: []domain.ProviderModelCatalog{{Provider: "copilot", Version: "1.0.1",
				ObservedAt: f.now.Unix(), Authentication: auth, Models: models}}}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func publishSavedCodex(t *testing.T, f *fixture) domain.ProviderCatalogBinding {
	t.Helper()
	c, err := f.s.PublishProviderCatalog(t.Context(), f.worker.ID, domain.ProviderCatalogRequest{
		Command: op(), Observation: domain.ProviderCatalogObservation{Version: domain.ProviderCatalogVersion,
			ObservedAt: f.now.Unix(), Providers: []domain.ProviderModelCatalog{{Provider: "codex",
				ObservedAt: f.now.Unix(), Authentication: "credentials-present-unverified",
				Models: []string{}, SuggestedModels: []string{"codex-test"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	return domain.ProviderCatalogBinding{BindingID: c.BindingID, Generation: c.Generation, AllowUnverifiedCodex: true}
}

func TestSavedCodexRequiresFounderAndExactFreshBinding(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	binding := publishSavedCodex(t, f)
	for _, actor := range []string{f.worker.ID, f.other.ID, f.founder.ID} {
		options, err := f.s.AgentModelOptions(ctx, actor, f.worker.ID)
		if err != nil || len(options.Computers) != 1 {
			t.Fatal(err)
		}
		c := options.Computers[0]
		if c.Allows("codex", "codex-test", options.ServerObservedAt) ||
			c.SuggestsCodex("codex-test", options.ServerObservedAt) != (actor == f.founder.ID) {
			t.Fatal("saved choices escaped Founder scope or looked authenticated")
		}
	}
	request := func() domain.AgentPreferencesRequest {
		b := binding
		cmd := op()
		cmd.ExpectedRevision = 1
		return domain.AgentPreferencesRequest{Command: cmd, Provider: preferenceText("codex"),
			Model: preferenceText("codex-test"), Reason: "Explicit saved Codex selection", Catalog: &b}
	}
	_, err := f.s.SetAgentPreferences(ctx, f.worker.ID, f.worker.ID, request())
	assertCode(t, err, domain.Denied)
	for name, change := range map[string]func(*domain.AgentPreferencesRequest){
		"no explicit consent": func(r *domain.AgentPreferencesRequest) { r.Catalog.AllowUnverifiedCodex = false },
		"different computer":  func(r *domain.AgentPreferencesRequest) { r.Catalog.BindingID = f.other.ID },
		"wrong generation":    func(r *domain.AgentPreferencesRequest) { r.Catalog.Generation++ },
		"wrong provider":      func(r *domain.AgentPreferencesRequest) { r.Provider = preferenceText("copilot") },
		"wrong model":         func(r *domain.AgentPreferencesRequest) { r.Model = preferenceText("invented-model") },
	} {
		t.Run(name, func(t *testing.T) {
			r := request()
			change(&r)
			if _, err := f.s.SetAgentPreferences(ctx, f.founder.ID, f.worker.ID, r); err == nil {
				t.Fatal("unexpected acceptance")
			}
		})
	}
	req := request()
	saved, err := f.s.SetAgentPreferences(ctx, f.founder.ID, f.worker.ID, req)
	if err != nil || saved.Provider != "codex" || saved.Model != "codex-test" || saved.Revision != 2 {
		t.Fatal(saved, err)
	}
	f.now = f.now.Add(91 * time.Second)
	replayed, err := f.s.SetAgentPreferences(ctx, f.founder.ID, f.worker.ID, req)
	if err != nil || replayed != saved {
		t.Fatal("changed receipt", err)
	}
	next := request()
	next.ExpectedRevision = saved.Revision
	_, err = f.s.SetAgentPreferences(ctx, f.founder.ID, f.worker.ID, next)
	assertCode(t, err, domain.Prerequisite)
}

func TestSavedCodexTaskChoicesRequireFounderAndCurrentSuggestions(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	task := f.ready(t)
	binding := publishSavedCodex(t, f)
	project, err := f.s.Project(ctx, f.founder.ID, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	grant := domain.GrantRequest{Command: op(), AgentID: f.other.ID}
	grant.ExpectedRevision = project.Revision
	if _, err = f.s.Delegate(ctx, f.founder.ID, project.ID, grant); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"assign", "provider"} {
		req := domain.TaskChange{Command: op(), Kind: kind, Reason: "Set saved Codex selection", Provider: "codex", Catalog: &binding}
		req.ExpectedRevision = task.Revision
		if kind == "assign" {
			req.AgentID = f.worker.ID
			req.Model = "codex-test"
		}
		_, err = f.s.ChangeTask(ctx, f.other.ID, task.ID, req)
		assertCode(t, err, domain.Denied)
		req.OperationID = domain.NewID("op")
		task, err = f.s.ChangeTask(ctx, f.founder.ID, task.ID, req)
		if err != nil || task.Provider != "codex" || task.Model != req.Model || task.Readiness != nil {
			t.Fatal(kind, "failed to bind saved Codex choice", err)
		}
	}
	publishCatalog(t, f, "login-required")
	req := domain.TaskChange{Command: op(), Kind: "provider", Reason: "Check sign-out", Provider: "codex", Catalog: &binding}
	req.ExpectedRevision = task.Revision
	_, err = f.s.ChangeTask(ctx, f.founder.ID, task.ID, req)
	assertCode(t, err, domain.Prerequisite)
}

func TestProviderCatalogPinsAuthenticatedSelectionToCurrentComputerAndModel(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	c := publishCatalog(t, f, "authenticated")
	options, err := f.s.AgentModelOptions(ctx, f.founder.ID, f.worker.ID)
	if err != nil || len(options.Computers) != 1 || options.Computers[0].BindingID != f.worker.ID ||
		options.Computers[0].Generation != c.Generation || !options.Computers[0].Allows("copilot", "available-model", options.ServerObservedAt) {
		t.Fatal("catalog lost the enrolled computer or authenticated models", options, err)
	}
	provider, model := "copilot", "available-model"
	req := domain.AgentPreferencesRequest{Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: 1},
		Provider: &provider, Model: &model, Reason: "Choose a currently authenticated model",
		Catalog: &domain.ProviderCatalogBinding{BindingID: c.BindingID, Generation: c.Generation}}
	saved, err := f.s.SetAgentPreferences(ctx, f.worker.ID, f.worker.ID, req)
	if err != nil || saved.Model != model || saved.UpdatedBy != f.worker.ID {
		t.Fatal("self-selected authenticated default failed", saved, err)
	}
	for name, change := range map[string]func(*domain.AgentPreferencesRequest){
		"wrong computer":   func(r *domain.AgentPreferencesRequest) { r.Catalog.BindingID = f.other.ID },
		"wrong generation": func(r *domain.AgentPreferencesRequest) { r.Catalog.Generation++ },
		"not in catalog":   func(r *domain.AgentPreferencesRequest) { r.Model = preferenceText("absent-model") },
	} {
		t.Run(name, func(t *testing.T) {
			next := req
			next.OperationID, next.ExpectedRevision = domain.NewID("op"), saved.Revision
			binding := *req.Catalog
			next.Catalog = &binding
			change(&next)
			if _, err := f.s.SetAgentPreferences(ctx, f.founder.ID, f.worker.ID, next); err == nil {
				t.Fatal("invalid model selection was accepted")
			}
		})
	}
	publishCatalog(t, f, "login-required")
	req.OperationID, req.ExpectedRevision = domain.NewID("op"), saved.Revision
	_, err = f.s.SetAgentPreferences(ctx, f.worker.ID, f.worker.ID, req)
	assertCode(t, err, domain.Prerequisite)
	current, err := f.s.AgentPreferences(ctx, f.founder.ID, f.worker.ID)
	if err != nil || current != saved {
		t.Fatal("signed-out selection altered a saved default", current, err)
	}
}

func TestProviderCatalogReplayDoesNotRenewOldAuthenticationOrEraseEvidence(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	c := publishCatalog(t, f, "authenticated")
	f.now = f.now.Add(91 * time.Second)
	repeated, err := f.s.PublishProviderCatalog(ctx, f.worker.ID, domain.ProviderCatalogRequest{Command: op(), Observation: c.Observation})
	if err != nil || repeated.ReceivedAt != c.ReceivedAt || !repeated.Stale {
		t.Fatal("a cached observation renewed authentication freshness", repeated, err)
	}
	options, err := f.s.AgentModelOptions(ctx, f.founder.ID, f.worker.ID)
	if err != nil || len(options.Computers) != 1 || !options.Computers[0].Stale ||
		options.Computers[0].Allows("copilot", "available-model", options.ServerObservedAt) ||
		!reflect.DeepEqual(options.Computers[0].Observation, c.Observation) {
		t.Fatal("stale catalog was selected or its diagnostic evidence erased", options, err)
	}
	_, err = f.s.AgentModelOptions(ctx, f.worker.ID, f.founder.ID)
	assertCode(t, err, domain.Denied)
}
