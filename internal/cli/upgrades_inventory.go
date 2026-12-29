package cli

import (
	"context"
	"slices"
	"strconv"
	"sync"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/process"
	"github.com/thtpark/fdn/internal/upgrade"
)

// Only independent Foundation inspections may overlap. Keep the verified
// observation and the operation ID at the original index even if replies
// arrive out of order. Operator and mixed routes retain serial dispatch.
func (a *app) upgradeInventory(ctx context.Context, client *api.Client, instance string, targets []upgrade.Target, release domain.UpgradeRelease, catalog upgrade.Catalog, runner process.Runner) ([]map[string]any, error) {
	results := make([]map[string]any, len(targets))
	candidates := map[string]domain.UpgradeRelease{release.Platform: release}
	for _, target := range targets {
		if err := upgrade.ValidateTarget(target); err != nil {
			return nil, err
		}
		if _, ok := candidates[target.Platform]; !ok {
			candidate, err := catalog.Latest(ctx, target.Platform)
			if err != nil {
				return nil, err
			}
			candidates[target.Platform] = candidate
		}
	}
	err := inspectUpgradeTargets(ctx, targets, func(ctx context.Context, i int) error {
		target := targets[i]
		candidate := candidates[target.Platform]
		reply, err := a.callUpgradeNative(ctx, client, instance, target,
			domain.UpgradeNativeRequest{Action: "inspect", ID: a.operation + "." + strconv.Itoa(i)}, runner, nil)
		if err != nil {
			return err
		}
		if reply.Challenge == nil || reply.Challenge.InstanceID != instance || reply.Challenge.TargetID != target.TargetID ||
			reply.Challenge.Role != target.Role || reply.State != "observed" {
			return domain.Fail(domain.Denied, "native software inventory belongs to another configured target")
		}
		order, err := upgrade.CompareVersion(reply.Version, candidate.Version)
		if err != nil {
			return err
		}
		if order == 0 && reply.Commit != candidate.Commit {
			return domain.Fail(domain.Conflict, "native inventory has the same VERSION but different immutable source")
		}
		row := map[string]any{"target_id": target.TargetID, "role": target.Role,
			"version": reply.Version, "commit": reply.Commit, "latest": candidate, "upgrade_available": order < 0}
		if verified, protected, current, ok := upgrade.ParseRollbackInventory(reply.Code); ok && target.Role == "agent" {
			row["official_rollbacks"], row["protected_archives"], row["current_rollback"] = verified, protected, current
		}
		results[i] = row
		return nil
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

const inventoryConcurrency = 4

func independentUpgradeTargets(targets []upgrade.Target) bool {
	return len(targets) > 1 && !slices.ContainsFunc(targets, func(t upgrade.Target) bool { return !t.FoundationRoute() })
}

func inspectUpgradeTargets(ctx context.Context, targets []upgrade.Target, inspect func(context.Context, int) error) error {
	if !independentUpgradeTargets(targets) {
		for i := range targets {
			if err := inspect(ctx, i); err != nil {
				return err
			}
		}
		return nil
	}
	// A failed observation invalidates the batch. Stop polling siblings,
	// preserve the first underlying error and await all journal writes.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var first error
	var once sync.Once
	var group sync.WaitGroup
	jobs := make(chan int, len(targets))
	for i := range targets {
		jobs <- i
	}
	close(jobs)
	for range min(inventoryConcurrency, len(targets)) {
		group.Go(func() {
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				if err := inspect(ctx, i); err != nil {
					once.Do(func() { first = err; cancel() })
					return
				}
			}
		})
	}
	group.Wait()
	if first != nil {
		return first
	}
	if ctx.Err() != nil {
		return domain.Fail(domain.Unavailable, "upgrade preflight cancelled before all targets reported")
	}
	return nil
}
