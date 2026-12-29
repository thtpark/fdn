package cli

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/upgrade"
)

// An omitted flag selects the existing immediate-permit workflow. An explicit
// empty, repeated or unusable value must never silently select that workflow.
type rolloutWindow int64

func (w *rolloutWindow) String() string { return (time.Duration(*w) * time.Second).String() }

func (w *rolloutWindow) Set(text string) error {
	d, err := time.ParseDuration(text)
	if err != nil || *w != 0 || d < 15*time.Minute || d > 24*time.Hour || d%time.Second != 0 {
		return domain.Fail(domain.Invalid, "specify one rollout window from 15m through 24h in whole seconds")
	}
	*w = rolloutWindow(d / time.Second)
	return nil
}

// Reconstruct only the immutable, public part of the retained plan. No private
// key, local file name or operator route belongs in the Foundation request.
func rolloutRequest(plan upgrade.Plan) (domain.UpgradeRolloutRequest, error) {
	req, err := primaryRolloutRequest(plan)
	if err == nil && plan.AutomaticWorkers {
		err = appendWorkerReleases(&req, plan.WorkerReleases)
	}
	return req, err
}

// The only installation in an automatic rollout is the server. Validate
// its original target and approval independently from the package list.
func primaryRolloutRequest(plan upgrade.Plan) (domain.UpgradeRolloutRequest, error) {
	req := domain.UpgradeRolloutRequest{
		Command: domain.Command{OperationID: plan.ID + ".rollout"}, ID: plan.ID, WindowSeconds: plan.RolloutWindowSeconds,
	}
	if plan.Version != 2 || !domain.ValidUpgradeRolloutID(plan.ID) || !domain.ValidOperation(plan.OperationID) ||
		!domain.ValidOperation(plan.InstanceID) || !domain.ValidOperation(plan.FounderID) ||
		req.WindowSeconds < 900 || req.WindowSeconds > 86400 ||
		len(plan.Items) == 0 || len(plan.Items) > 32 {
		return req, domain.Fail(domain.Invalid, "a delegated rollout requires a complete Foundation-routed plan and a bounded window")
	}
	if !plan.AutomaticWorkers && plan.WorkerReleases != nil {
		return req, domain.Fail(domain.Conflict, "worker packages require an explicit automatic approval")
	}
	if plan.AutomaticWorkers {
		server := plan.Items[0].Proposal
		if plan.RecoveryRolloutID != "" || plan.FollowServer || len(plan.Items) != 1 || server.Challenge.Role != "foundation" ||
			!upgrade.SupportsFollowServer(server.Challenge.CurrentVersion) || !upgrade.SupportsFollowServer(server.Release.Version) {
			return req, domain.Fail(domain.Invalid, "automatic worker updates require a single compatible Foundation server plan")
		}
		req.OperationID = plan.ID + ".automatic"
	} else if plan.FollowServer {
		server := plan.Items[0].Proposal.Challenge
		if plan.RecoveryRolloutID != "" || len(plan.Items) < 2 || server.Role != "foundation" || !upgrade.SupportsFollowServer(server.CurrentVersion) {
			return req, domain.Fail(domain.Invalid, "following Foundation requires a compatible server-first plan and at least one AI worker")
		}
		req.OperationID = plan.ID + ".follow"
	} else if plan.RecoveryRolloutID != "" {
		if !domain.ValidUpgradeRolloutID(plan.RecoveryRolloutID) || plan.RecoveryRolloutID == plan.ID {
			return req, domain.Fail(domain.Invalid, "the prior rollout must have a distinct valid ID")
		}
		req.OperationID = plan.ID + ".recover." + plan.RecoveryRolloutID
	}
	var targets upgrade.Targets
	seen, controls := map[string]bool{}, map[string]bool{}
	first := plan.Items[0].Proposal.Release
	for i, item := range plan.Items {
		target, p := item.Target, item.Proposal
		c := p.Challenge
		if err := upgrade.ValidateTarget(target); err != nil {
			return req, err
		}
		if err := upgrade.ValidateProposal(p); err != nil {
			return req, err
		}
		if !target.FoundationRoute() || !domain.ValidOperation(item.PreflightID) || controls[item.PreflightID] ||
			item.Permit != nil || item.MessageID != "" || item.Result != nil || seen[target.TargetID] ||
			c.ID != plan.ID+"."+strconv.Itoa(i) || c.InstanceID != plan.InstanceID ||
			c.TargetID != target.TargetID || c.Role != target.Role || c.TargetID == plan.FounderID ||
			c.Role == "foundation" && (plan.RecoveryRolloutID != "" || i != 0 || c.TargetID != plan.InstanceID || c.Generation != 1) ||
			p.Release.Platform != target.Platform || p.Release.Version != first.Version ||
			p.Release.Commit != first.Commit || p.BackupRecipient != plan.BackupRecipient {
			return req, domain.Fail(domain.Conflict, "upgrade items must be distinct, unsubmitted Foundation preflights for one exact server-first release")
		}
		seen[target.TargetID], controls[item.PreflightID] = true, true
		targets.Targets = append(targets.Targets, target)
		req.Proposals = append(req.Proposals, p)
		req.PreflightIDs = append(req.PreflightIDs, item.PreflightID)
	}
	raw, err := json.Marshal(targets)
	if err != nil {
		return req, err
	}
	if plan.TargetsSHA256 != domain.Hash(string(raw)) {
		return req, domain.Fail(domain.Conflict, "retained upgrade targets or routes changed after planning")
	}
	return req, nil
}

// Read the original private journal and its server receipt before writing any
// new intent. The server checks the exact failure and pause ownership again
// inside the transaction that admits the new rollout.
func recoverySource(ctx context.Context, client *api.Client, authority domain.UpgradeContext, path string, fresh upgrade.Plan) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	var prior upgrade.Plan
	if err := config.Read(path, &prior); err != nil {
		return "", err
	}
	if prior.AutomaticWorkers || fresh.AutomaticWorkers || prior.State != "rollout-accepted" && prior.State != "rollout-submitting" ||
		prior.RecoveryKey != path+".agekey" || prior.InstanceID != fresh.InstanceID || prior.FounderID != fresh.FounderID ||
		prior.ID == fresh.ID || prior.OperationID == fresh.OperationID || prior.BackupRecipient == fresh.BackupRecipient ||
		!prior.FollowServer && len(prior.Items) != len(fresh.Items) {
		return "", domain.Fail(domain.Conflict, "use a fresh worker plan and key for the original Founder and Foundation")
	}
	if _, err := rolloutRequest(prior); err != nil {
		return "", err
	}
	if err := verifyUpgradeRecoveryKey(prior); err != nil {
		return "", err
	}
	nonces, controls := map[string]bool{}, map[string]bool{}
	for _, item := range prior.Items {
		nonces[item.Proposal.Challenge.Nonce], controls[item.PreflightID] = true, true
	}
	original := prior.Items
	if prior.FollowServer {
		if len(fresh.Items) != 1 || fresh.FollowServer {
			return "", domain.Fail(domain.Conflict, "recover one failed follower with a fresh single-worker plan")
		}
		target := fresh.Items[0].Target
		index := slices.IndexFunc(original, func(item upgrade.PlanItem) bool { return item.Target == target })
		release := prior.Items[0].Proposal.Release
		if index < 1 || authority.Version != release.Version || authority.Commit != release.Commit ||
			!slices.ContainsFunc(authority.Agents, func(a domain.Agent) bool {
				return a.ID == target.TargetID && !a.Founder && a.Active && !a.Banned && a.Mode == "manual"
			}) {
			return "", domain.Fail(domain.Conflict, "the installed Foundation or paused follower no longer matches the original approval")
		}
		original = original[index : index+1]
	}
	for i, item := range fresh.Items {
		old := original[i]
		c, expected := item.Proposal.Challenge, old.Proposal.Challenge
		expected.ID, expected.Nonce, expected.ExpiresAt = c.ID, c.Nonce, c.ExpiresAt
		if item.Target.Role != "agent" || item.Target != old.Target || item.Proposal.Release != old.Proposal.Release ||
			c != expected || nonces[c.Nonce] || controls[item.PreflightID] {
			return "", domain.Fail(domain.Conflict, "recovery requires fresh challenges for the same workers, order, generations, policies, sources and release")
		}
		nonces[c.Nonce] = true
	}
	record, err := readRollout(ctx, client, prior)
	if err != nil {
		return "", err
	}
	if prior.FollowServer {
		if err := validateFollowerRecovery(record, fresh.Items[0]); err != nil {
			return "", err
		}
		return prior.ID, nil
	}
	if record.State != "blocked" || record.Steps[0].State != "failed" {
		return "", domain.Fail(domain.Conflict, "the retained rollout does not show a blocked first-worker failure")
	}
	for _, step := range record.Steps[1:] {
		if step.MessageID != "" {
			return "", domain.Fail(domain.Conflict, "a later worker already received an upgrade request")
		}
	}
	return prior.ID, nil
}

// readRollout already matched every original proposal and every typed receipt.
// The public step alone cannot prove that a start lease was never issued.
// Require the server's pre-lease determination and preserve the parent ID so
// the server can resolve and consume its own child's single-use marker.
func validateFollowerRecovery(record domain.UpgradeRollout, fresh upgrade.PlanItem) error {
	refuse := domain.Fail(domain.Conflict, "the server must confirm one pre-start capacity refusal and final verification of every other installation")
	if record.State != "blocked" || !strings.HasPrefix(record.Reason, "The first worker failed before Foundation issued a start lease.") {
		return refuse
	}
	found := false
	for _, step := range record.Steps {
		if step.ChallengeID == fresh.Proposal.Challenge.ID {
			return refuse
		}
		if step.Proposal.Challenge.TargetID == fresh.Target.TargetID {
			if found || step.State != "failed" || step.Result != nil || !upgrade.IsCapacityRefusal(step.Reason) {
				return refuse
			}
			found = true
		} else if step.State != "completed" || step.Reason != "Final verification passed." || step.Result == nil || !step.Result.ResumeSafe {
			return refuse
		}
	}
	if !found {
		return refuse
	}
	return nil
}

func submitRollout(ctx context.Context, client *api.Client, authority domain.UpgradeContext, catalog upgrade.Catalog, path string, plan upgrade.Plan, window rolloutWindow, recoverFrom string) (any, error) {
	plan.RolloutWindowSeconds = int64(window)
	endpoint := "/v1/upgrades/rollouts"
	if recoverFrom != "" {
		previous, err := recoverySource(ctx, client, authority, recoverFrom, plan)
		if err != nil {
			return nil, err
		}
		plan.RecoveryRolloutID = previous
		endpoint = api.Path("upgrades", "rollouts", previous, "recover")
	}
	req, err := primaryRolloutRequest(plan)
	if err != nil {
		return nil, err
	}
	active := make(map[string]domain.Agent)
	for _, agent := range authority.Agents {
		if agent.Active && !agent.Banned {
			active[agent.ID] = agent
		}
	}
	if active[plan.FounderID].Mode != "manual" {
		return nil, domain.Fail(domain.Denied, "only a manual Founder may approve a rollout")
	}
	releases := map[string]domain.UpgradeRelease{}
	for _, p := range req.Proposals {
		if p.Challenge.Role == "agent" && !active[p.Challenge.TargetID].Active {
			return nil, domain.Fail(domain.Conflict, "an approved target is no longer active")
		}
		if plan.FollowServer && p.Challenge.Role == "agent" {
			if worker := active[p.Challenge.TargetID]; worker.Founder || worker.Mode != "ai" {
				return nil, domain.Fail(domain.Conflict, "only active AI workers can follow the server update")
			}
		}
		if p.Challenge.Role == "foundation" && (p.Challenge.CurrentVersion != authority.Version || p.Challenge.CurrentCommit != authority.Commit) {
			return nil, domain.Fail(domain.Conflict, "Foundation source changed since planning")
		}
		release, ok := releases[p.Release.Platform]
		if !ok {
			release, err = catalog.Published(ctx, p.Release.Version, p.Release.Platform)
			if err != nil {
				return nil, err
			}
			releases[p.Release.Platform] = release
		}
		if release != p.Release {
			return nil, domain.Fail(domain.Conflict, "planned release differs from its published source or package")
		}
	}
	if plan.AutomaticWorkers {
		if plan.WorkerReleases != nil {
			return nil, domain.Fail(domain.Conflict, "automatic approval requires a fresh server-only plan")
		}
		plan.WorkerReleases, err = publishedWorkerReleases(ctx, catalog, req.Proposals[0].Release)
		if err != nil {
			return nil, err
		}
		if err := appendWorkerReleases(&req, plan.WorkerReleases); err != nil {
			return nil, err
		}
	}
	// Persist intent before the only mutating call. After a lost reply the
	// original rollout ID still supports a read without replaying approval.
	if err := verifyUpgradeRecoveryKey(plan); err != nil {
		return nil, err
	}
	plan.State = "rollout-submitting"
	if err := config.Write(path, plan); err != nil {
		return nil, err
	}
	record, err := api.Call[domain.UpgradeRollout](ctx, client, "POST", endpoint, req)
	if err == nil {
		err = validateRolloutRecord(plan, record)
	}
	if err != nil {
		fault := domain.AsFault(err)
		detail := fault.Message
		if fault.Code == domain.Unavailable || fault.Code == domain.Cancelled {
			detail = "Foundation may have received the rollout"
		}
		return nil, &domain.Fault{Code: fault.Code, Message: detail + ". Keep the original plan and run upgrade status --input PLAN. Do not resubmit."}
	}
	plan.State = "rollout-accepted"
	if err := config.Write(path, plan); err != nil {
		return nil, domain.Fail(domain.Conflict, "Foundation acknowledged the rollout but the local acknowledgement could not be saved. Use upgrade status and do not resubmit")
	}
	return map[string]any{"plan_state": plan.State, "rollout": record, "executed": false,
		"note": "Foundation accepted the sequence. Check upgrade status for each target's actual result."}, nil
}

func rolloutStatus(ctx context.Context, client *api.Client, plan upgrade.Plan) (any, error) {
	if plan.State != "rollout-submitting" && plan.State != "rollout-accepted" {
		return nil, domain.Fail(domain.Conflict, "unexpected rollout journal state")
	}
	if _, err := rolloutRequest(plan); err != nil {
		return nil, err
	}
	record, err := readRollout(ctx, client, plan)
	if err != nil {
		return nil, err
	}
	return map[string]any{"plan_state": plan.State, "rollout": record}, nil
}

func readRollout(ctx context.Context, client *api.Client, plan upgrade.Plan) (domain.UpgradeRollout, error) {
	record, err := api.Call[domain.UpgradeRollout](ctx, client, "GET", api.Path("upgrades", "rollouts", plan.ID), nil)
	if err != nil {
		if domain.AsFault(err).Code == domain.NotFound {
			return record, domain.Fail(domain.NotFound, "Foundation has no visible rollout for this plan. Keep the plan and check status again. Do not resubmit")
		}
		return record, err
	}
	return record, validateRolloutRecord(plan, record)
}

func validateRolloutRecord(plan upgrade.Plan, record domain.UpgradeRollout) error {
	if record.ID != plan.ID || record.FounderID != plan.FounderID || record.WindowSeconds != plan.RolloutWindowSeconds ||
		record.CreatedAt <= 0 || record.ExpiresAt-record.CreatedAt != plan.RolloutWindowSeconds ||
		len(record.Steps) != len(plan.Items) || plan.FollowServer && len(record.Steps) < 2 ||
		(record.State != "running" && record.State != "completed" && record.State != "blocked") {
		return domain.Fail(domain.Conflict, "rollout acknowledgement does not match the original plan and approval window")
	}
	seen := map[string]bool{}
	if plan.FollowServer {
		// Workers answer fresh challenges. None may reuse an original challenge,
		// even one belonging to another worker whose dispatch is still pending.
		for _, item := range plan.Items[1:] {
			seen[item.Proposal.Challenge.ID] = true
		}
	}
	for i, step := range record.Steps {
		// During a server drain the original challenge remains in the
		// approved proposal. Dispatch IDs appear only after work finishes.
		drain := plan.AutomaticWorkers && len(plan.Items) == 1 && step.Proposal.Challenge.Role == "foundation" && step.Result == nil &&
			(record.State == "running" && step.State == "waiting" || record.State == "blocked" && step.State == "blocked")
		if step.Proposal != plan.Items[i].Proposal || i == 0 && !drain && step.ChallengeID != step.Proposal.Challenge.ID {
			return domain.Fail(domain.Conflict, "rollout target or approved release changed")
		}
		if plan.FollowServer {
			// All workers depend on the verified server, never one another. The
			// server's installation receipt alone precedes its final verification.
			if i > 0 && step.State != "waiting" && step.State != "blocked" {
				server := record.Steps[0]
				if server.State != "completed" || server.Result == nil || !server.Result.ResumeSafe || server.Reason != "Final verification passed." {
					return domain.Fail(domain.Conflict, "worker admission preceded final server verification")
				}
			}
			if record.State == "completed" && step.Reason != "Final verification passed." ||
				record.State == "blocked" && step.State == "executing" {
				return domain.Fail(domain.Conflict, "follow-server status is terminal before all admitted targets settled")
			}
		}
		switch step.State {
		case "waiting", "preflight", "blocked":
			if step.MessageID != "" || step.ChallengeID != "" || step.PermitSHA256 != "" {
				return domain.Fail(domain.Conflict, "undispatched rollout step includes installation authority")
			}
		case "queued", "accepted", "executing", "declined", "deferred", "failed", "completed":
			if !domain.ValidOperation(step.ChallengeID) || !domain.ValidOperation(step.MessageID) || !domain.ValidHash(step.PermitSHA256) ||
				seen[step.ChallengeID] || seen[step.MessageID] || seen[step.PermitSHA256] ||
				!plan.FollowServer && i > 0 && (step.ChallengeID == step.Proposal.Challenge.ID || record.Steps[i-1].State != "completed" ||
					record.Steps[i-1].Result == nil || !record.Steps[i-1].Result.ResumeSafe) {
				return domain.Fail(domain.Conflict, "rollout dispatch lacks a distinct challenge, permit, request or verified predecessor")
			}
			seen[step.ChallengeID], seen[step.MessageID], seen[step.PermitSHA256] = true, true, true
		default:
			return domain.Fail(domain.Conflict, "rollout step has an unsupported state")
		}
		// A blocked child can have an unsafe installation result while another
		// worker is still running. Keep that failure visible, never call it success.
		needsProof := record.State != "blocked" && !(plan.FollowServer && i > 0 && record.State == "running" && step.Reason != "Final verification passed.")
		if record.State == "completed" && step.State != "completed" ||
			needsProof && step.State == "completed" && (step.Result == nil || !step.Result.ResumeSafe) {
			return domain.Fail(domain.Conflict, "rollout lacks a verified and safe result for a completed target")
		}
		if result := step.Result; result != nil {
			if step.State != "completed" || result.ChallengeID != step.ChallengeID || result.PermitSHA256 != step.PermitSHA256 ||
				result.Version != step.Proposal.Release.Version || result.Commit != step.Proposal.Release.Commit || !domain.ValidHash(result.BackupSHA256) {
				return domain.Fail(domain.Conflict, "rollout result differs from the admitted challenge, permit, release or encrypted backup")
			}
		}
	}
	return nil
}
