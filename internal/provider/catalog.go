package provider

import (
	"context"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func CollectCatalog(ctx context.Context, executor Executor, now func() time.Time) (domain.ProviderCatalogObservation, error) {
	catalog := domain.ProviderCatalogObservation{Version: domain.ProviderCatalogVersion, Providers: []domain.ProviderModelCatalog{}}
	remaining := domain.MaxProviderModels
	for _, name := range domain.ProviderNames() {
		if err := ctx.Err(); err != nil {
			return catalog, err
		}
		probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		health, err := executor.Check(probeCtx, name)
		cancel()
		if ctx.Err() != nil {
			return catalog, ctx.Err()
		}
		observation := domain.ProviderModelCatalog{Provider: name, Authentication: "unknown", ObservedAt: now().UTC().Unix(), Models: []string{}}
		if err != nil {
			observation.ProblemCode = domain.AsFault(err).Code
		} else {
			if !domain.ValidProviderAuthentication(health.Authentication) || !domain.ValidHealthVersion(health.Version) {
				observation.Authentication = "unknown"
				observation.ProblemCode = domain.Invalid
			} else {
				observation.Authentication, observation.Version = health.Authentication, health.Version
				if health.ModelCatalogError != "" {
					observation.ModelProblem = domain.Unavailable
				} else if health.Authentication == "authenticated" {
					observation.Models = append(observation.Models, health.Models...)
					remaining -= len(observation.Models)
				} else if name == "codex" && health.Authentication == "credentials-present-unverified" {
					seen := make(map[string]bool)
					for _, id := range health.Models {
						if domain.ValidCodexSuggestion(id) && !seen[id] {
							observation.SuggestedModels = append(observation.SuggestedModels, id)
							seen[id] = true
						}
					}
				}
			}
		}
		catalog.Providers = append(catalog.Providers, observation)
	}
	// Suggestions must never displace authenticated providers from the report.
	for i := range catalog.Providers {
		if p := &catalog.Providers[i]; len(p.SuggestedModels) > max(remaining, 0) {
			p.SuggestedModels = nil
			p.ModelProblem = domain.Unavailable
		}
	}
	catalog.ObservedAt = now().UTC().Unix()
	return catalog, domain.ValidateProviderCatalog(catalog)
}
