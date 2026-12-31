package provider

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

type catalogExecutor struct {
	calls []string
	codex *Health
}

func (e *catalogExecutor) Check(_ context.Context, name string) (Health, error) {
	e.calls = append(e.calls, name)
	switch name {
	case "copilot":
		return Health{Provider: name, Version: "1.0.1", Authentication: "authenticated", Models: []string{"authenticated-model"}}, nil
	case "codex":
		if e.codex != nil {
			return *e.codex, nil
		}
		return Health{Provider: name, Version: "1.0.1", Authentication: "credentials-present-unverified", Models: []string{"not-an-authenticated-option"}}, nil
	default:
		return Health{}, domain.Fail(domain.Prerequisite, "PRIVATE_PROVIDER_PATH")
	}
}

func TestSavedCodexSuggestionsDoNotCompromiseAuthenticatedCatalog(t *testing.T) {
	codex := &Health{Provider: "codex", Authentication: "credentials-present-unverified",
		Models: []string{"available", "available", "sk-test", "raw\nlog", "other"}}
	executor := &catalogExecutor{codex: codex}
	check := func(want []string) {
		t.Helper()
		catalog, err := CollectCatalog(t.Context(), executor, func() time.Time { return time.Unix(1000, 0) })
		if err != nil {
			t.Fatal(err)
		}
		c := catalog.Providers[0]
		if len(c.Models) != 0 || !slices.Equal(c.SuggestedModels, want) ||
			!slices.Equal(catalog.Providers[1].Models, []string{"authenticated-model"}) {
			t.Fatal("unexpected saved Codex or authenticated models")
		}
	}
	check([]string{"available", "other"})
	codex.ModelCatalogError = "private fixture failure"
	check(nil)
	codex.ModelCatalogError = ""
	codex.Authentication = "login-required"
	check(nil)
	codex.Authentication = "credentials-present-unverified"
	codex.Models = nil
	for i := range domain.MaxProviderModels {
		codex.Models = append(codex.Models, fmt.Sprintf("model-%d", i))
	}
	check(nil)
}

func (*catalogExecutor) Invoke(context.Context, Invocation) (Reply, error) {
	return Reply{}, errors.New("catalog must never invoke a model")
}

func TestReadOnlyCatalogIncludesOnlyAuthenticatedOptionsAndSafeFailures(t *testing.T) {
	executor := &catalogExecutor{}
	catalog, err := CollectCatalog(context.Background(), executor, func() time.Time { return time.Unix(1000, 0) })
	if err != nil || len(catalog.Providers) != len(domain.ProviderNames()) {
		t.Fatal("read-only provider observation failed", catalog, err)
	}
	for _, p := range catalog.Providers {
		if p.Provider == "copilot" {
			if len(p.Models) != 1 || p.Models[0] != "authenticated-model" {
				t.Fatal("authenticated model catalog was omitted", p)
			}
		} else if len(p.Models) != 0 {
			t.Fatal("unverified/missing provider became a model option", p)
		}
	}
	if catalog.Providers[2].ProblemCode != domain.Prerequisite || catalog.Providers[2].Authentication != "unknown" {
		t.Fatal("missing provider was hidden or treated as authenticated")
	}
}
