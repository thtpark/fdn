package cli

import (
	"context"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/upgrade"
)

// The compact endpoint returns the server and just the authenticated Founder.
// Older installations can still use their original read-only context. A new
// automatic approval always requires the compact endpoint itself to succeed.
func upgradeAuthority(ctx context.Context, client *api.Client, serverOnly, automatic bool) (domain.UpgradeContext, error) {
	if serverOnly {
		authority, err := api.Call[domain.UpgradeContext](ctx, client, "GET", "/v1/upgrades/server", nil)
		if err == nil {
			if len(authority.Agents) != 1 || upgradeFounder(authority) == "" || authority.Agents[0].ID != client.Credential.AgentID {
				return authority, domain.Fail(domain.Denied, "server details must identify the current active Founder")
			}
			return authority, nil
		}
		code := domain.AsFault(err).Code
		if automatic || code != domain.NotFound && code != domain.Invalid && code != domain.Denied {
			return authority, err
		}
	}
	authority, err := api.Call[domain.UpgradeContext](ctx, client, "GET", "/v1/upgrades/context", nil)
	if err != nil && domain.AsFault(err).Code == domain.NotFound {
		err = domain.Fail(domain.Prerequisite, "Foundation does not yet support Founder upgrades; install an upgrade-capable release and provision native policies once through an authorized operator")
	}
	return authority, err
}

func upgradeFounder(authority domain.UpgradeContext) string {
	for _, agent := range authority.Agents {
		if agent.Founder && agent.Active && !agent.Banned {
			return agent.ID
		}
	}
	return ""
}

// Count mutually exclusive observations from one Foundation snapshot. Never
// print a partial total on an unknown state or duplicate identity.
func upgradeFleet(ctx context.Context, client *api.Client, details bool) (any, error) {
	rows, err := api.Call[[]domain.ActivitySummary](ctx, client, "GET", "/v1/upgrades/fleet", nil)
	if err != nil {
		return nil, err
	}
	totals := map[string]int{"current": 0, "waiting": 0, "updating": 0, "verified": 0, "blocked": 0, "manual": 0}
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		if _, ok := totals[row.State]; !ok || !domain.ValidOperation(row.ContextKey) || row.ContextKey == client.Credential.AgentID || seen[row.ContextKey] {
			return nil, domain.Fail(domain.Conflict, "Foundation returned inconsistent worker update information")
		}
		seen[row.ContextKey] = true
		totals[row.State]++
	}
	if details {
		if rows == nil {
			return []domain.ActivitySummary{}, nil
		}
		// Older servers provide the same per-worker states. Only pass through
		// a recognized capacity measurement, never free-form controller text.
		for i := range rows {
			if rows[i].State != "blocked" || !upgrade.IsCapacityRefusal(rows[i].Text) {
				rows[i].Text = ""
			}
		}
		return rows, nil
	}
	totals["total"] = len(rows)
	return totals, nil
}

var workerPlatforms = [...]string{"linux-amd64", "linux-arm64", "darwin-arm64"}

// The primary package was already verified by Published for the server.
// Pin each other native bundle to that same immutable version and source.
func publishedWorkerReleases(ctx context.Context, catalog upgrade.Catalog, primary domain.UpgradeRelease) ([]domain.UpgradeRelease, error) {
	packages := make([]domain.UpgradeRelease, len(workerPlatforms))
	for i, platform := range workerPlatforms {
		if platform == primary.Platform {
			packages[i] = primary
			continue
		}
		release, err := catalog.Published(ctx, primary.Version, platform)
		if err != nil {
			return nil, err
		}
		packages[i] = release
	}
	return packages, nil
}

// Additional proposals carry manifests only. The server remains the sole
// preflight, installation step and receipt in the retained Founder plan.
func appendWorkerReleases(req *domain.UpgradeRolloutRequest, packages []domain.UpgradeRelease) error {
	if len(req.Proposals) != 1 || len(req.PreflightIDs) != 1 || len(packages) != len(workerPlatforms) {
		return domain.Fail(domain.Invalid, "automatic updates require one server and every supported native package")
	}
	server := req.Proposals[0]
	for i, release := range packages {
		if err := upgrade.ValidateRelease(release); err != nil {
			return err
		}
		if release.Platform != workerPlatforms[i] || release.Version != server.Release.Version || release.Commit != server.Release.Commit ||
			release.Platform == server.Release.Platform && release != server.Release {
			return domain.Fail(domain.Conflict, "worker packages must match the approved Foundation release and platform set")
		}
		if release.Platform != server.Release.Platform {
			manifest := server
			manifest.Release = release
			req.Proposals = append(req.Proposals, manifest)
		}
	}
	return nil
}
