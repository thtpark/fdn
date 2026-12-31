package domain

import (
	"fmt"
	"strings"
	"testing"
)

func savedCodexFixture() ComputerModelOptions {
	c := ComputerModelOptions{ReceivedAt: 2000, Observation: catalogFixture()}
	c.Observation.Providers = append(c.Observation.Providers, ProviderModelCatalog{
		Provider: "codex", Authentication: "credentials-present-unverified", ObservedAt: 999,
		Models: []string{}, SuggestedModels: []string{"codex-test"},
	})
	return c
}

func TestSavedCodexSuggestionsAreSeparateAndExpire(t *testing.T) {
	c := savedCodexFixture()
	if err := ValidateProviderCatalog(c.Observation); err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{"", "codex-test"} {
		if c.Allows("codex", model, 2000) || !c.SuggestsCodex(model, 2089) ||
			c.SuggestsCodex(model, 2090) || c.SuggestsCodex(model, 1999) {
			t.Fatal("saved Codex suggestion escaped its authentication or freshness boundary")
		}
	}
	if c.SuggestsCodex("unknown", 2000) || !c.Allows("copilot", "model-a", 2000) {
		t.Fatal("wrong model or authenticated catalog disturbed")
	}
	c.Stale = true
	if c.SuggestsCodex("", 2000) {
		t.Fatal("stale report offered a saved login")
	}
	c.Stale = false
	c.Observation.Providers[1].SuggestedModels = nil
	if c.SuggestsCodex("", 2000) {
		t.Fatal("credential presence without model discovery offered a choice")
	}
}

func TestSavedCodexRejectsUnsafeOrContradictorySuggestions(t *testing.T) {
	for name, change := range map[string]func(*ProviderModelCatalog){
		"wrong provider": func(p *ProviderModelCatalog) { p.Provider = "local" },
		"authenticated":  func(p *ProviderModelCatalog) { p.Authentication = "authenticated" },
		"signed out":     func(p *ProviderModelCatalog) { p.Authentication = "login-required" },
		"catalog error":  func(p *ProviderModelCatalog) { p.ModelProblem = Unavailable },
		"probe error":    func(p *ProviderModelCatalog) { p.ProblemCode = Unavailable },
		"mixed lists":    func(p *ProviderModelCatalog) { p.Models = []string{"other"} },
		"duplicate":      func(p *ProviderModelCatalog) { p.SuggestedModels = []string{"a", "a"} },
		"unsafe":         func(p *ProviderModelCatalog) { p.SuggestedModels = []string{"raw\ntext"} },
		"credential":     func(p *ProviderModelCatalog) { p.SuggestedModels = []string{"sk-proj-fixture"} },
		"over budget": func(p *ProviderModelCatalog) {
			for i := range MaxProviderModels - 2 {
				p.SuggestedModels = append(p.SuggestedModels, fmt.Sprintf("model-%d", i))
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := savedCodexFixture()
			change(&c.Observation.Providers[1])
			if ValidateProviderCatalog(c.Observation) == nil || c.SuggestsCodex("", 2000) {
				t.Fatal("accepted unsafe saved-login model suggestions")
			}
		})
	}
}

func catalogFixture() ProviderCatalogObservation {
	return ProviderCatalogObservation{Version: ProviderCatalogVersion, ObservedAt: 1000,
		Providers: []ProviderModelCatalog{{Provider: "copilot", Version: "1.0.1", Authentication: "authenticated",
			ObservedAt: 999, Models: []string{"model-a", "model-b"}}}}
}

func TestProviderCatalogOptionsRequireFreshAuthenticatedComputerFacts(t *testing.T) {
	for _, auth := range []string{"authenticated", "credentials-present-unverified", "login-required", "unknown", "signed-in", "credentials-rejected"} {
		c := ComputerModelOptions{BindingID: "agent_worker", Generation: 1, ReceivedAt: 2000, Observation: catalogFixture()}
		c.Observation.Providers[0].Authentication = auth
		if auth != "authenticated" {
			c.Observation.Providers[0].Models = nil
		}
		if err := ValidateProviderCatalog(c.Observation); err != nil {
			t.Fatal(auth, err)
		}
		if c.Allows("copilot", "", 2001) != (auth == "authenticated") ||
			c.Allows("copilot", "model-a", 2001) != (auth == "authenticated") {
			t.Fatal("unverified or signed-out provider became selectable", auth)
		}
		if c.Allows("copilot", "not-in-catalog", 2001) || c.Allows("copilot", "", 2091) {
			t.Fatal("unknown model or stale observations became selectable", auth)
		}
	}
	c := ComputerModelOptions{BindingID: "agent_worker", Generation: 1, ReceivedAt: 2000, Observation: catalogFixture()}
	c.Observation.Providers[0].ModelProblem = Unavailable
	c.Observation.Providers[0].Models = nil
	if !c.Allows("copilot", "", 2001) || c.Allows("copilot", "model-a", 2001) {
		t.Fatal("catalog failure invented model options or hid explicit provider selection")
	}
}

func TestProviderCatalogRejectsUnsafeAndContradictoryObservations(t *testing.T) {
	for name, change := range map[string]func(*ProviderCatalogObservation){
		"unsupported provider":  func(o *ProviderCatalogObservation) { o.Providers[0].Provider = "unsupported" },
		"raw version":           func(o *ProviderCatalogObservation) { o.Providers[0].Version = "/private/provider" },
		"raw model":             func(o *ProviderCatalogObservation) { o.Providers[0].Models = []string{"private\ntranscript"} },
		"unverified options":    func(o *ProviderCatalogObservation) { o.Providers[0].Authentication = "credentials-present-unverified" },
		"failed auth":           func(o *ProviderCatalogObservation) { o.Providers[0].ProblemCode = Unavailable },
		"failed catalog":        func(o *ProviderCatalogObservation) { o.Providers[0].ModelProblem = Unavailable },
		"duplicate provider":    func(o *ProviderCatalogObservation) { o.Providers = append(o.Providers, o.Providers[0]) },
		"duplicate model":       func(o *ProviderCatalogObservation) { o.Providers[0].Models = []string{"model-a", "model-a"} },
		"oversized model":       func(o *ProviderCatalogObservation) { o.Providers[0].Models = []string{strings.Repeat("x", 257)} },
		"future provider clock": func(o *ProviderCatalogObservation) { o.Providers[0].ObservedAt++; o.Providers[0].ObservedAt++ },
		"unsupported schema":    func(o *ProviderCatalogObservation) { o.Version++ },
	} {
		t.Run(name, func(t *testing.T) {
			o := catalogFixture()
			change(&o)
			if err := ValidateProviderCatalog(o); err == nil || AsFault(err).Code != Invalid {
				t.Fatal("unsafe provider facts were accepted", err)
			}
		})
	}
}
