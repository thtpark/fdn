package cli

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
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
	req := domain.UpgradeRolloutRequest{
		Command: domain.Command{OperationID: plan.ID + ".rollout"}, ID: plan.ID, WindowSeconds: plan.RolloutWindowSeconds,
	}
	if plan.Version != 2 || !domain.ValidUpgradeRolloutID(plan.ID) || !domain.ValidOperation(plan.OperationID) ||
		!domain.ValidOperation(plan.InstanceID) || !domain.ValidOperation(plan.FounderID) ||
		req.WindowSeconds < 900 || req.WindowSeconds > 86400 ||
		len(plan.Items) == 0 || len(plan.Items) > 32 {
		return req, domain.Fail(domain.Invalid, "a delegated rollout requires a complete Foundation-routed plan and a bounded window")
	}
	if plan.RecoveryRolloutID != "" {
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
func recoverySource(ctx context.Context, client *api.Client, path string, fresh upgrade.Plan) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	var prior upgrade.Plan
	if err := config.Read(path, &prior); err != nil {
		return "", err
	}
	if prior.State != "rollout-accepted" && prior.State != "rollout-submitting" ||
		prior.RecoveryKey != path+".agekey" || prior.InstanceID != fresh.InstanceID || prior.FounderID != fresh.FounderID ||
		prior.ID == fresh.ID || prior.OperationID == fresh.OperationID || prior.BackupRecipient == fresh.BackupRecipient ||
		len(prior.Items) != len(fresh.Items) {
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
	for i, item := range fresh.Items {
		old := prior.Items[i]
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

func submitRollout(ctx context.Context, client *api.Client, authority domain.UpgradeContext, catalog upgrade.Catalog, path string, plan upgrade.Plan, window rolloutWindow, recoverFrom string) (any, error) {
	plan.RolloutWindowSeconds = int64(window)
	endpoint := "/v1/upgrades/rollouts"
	if recoverFrom != "" {
		previous, err := recoverySource(ctx, client, recoverFrom, plan)
		if err != nil {
			return nil, err
		}
		plan.RecoveryRolloutID = previous
		endpoint = api.Path("upgrades", "rollouts", previous, "recover")
	}
	req, err := rolloutRequest(plan)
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
		len(record.Steps) != len(plan.Items) || (record.State != "running" && record.State != "completed" && record.State != "blocked") {
		return domain.Fail(domain.Conflict, "rollout acknowledgement does not match the original plan and approval window")
	}
	seen := map[string]bool{}
	for i, step := range record.Steps {
		if step.Proposal != plan.Items[i].Proposal || i == 0 && step.ChallengeID != step.Proposal.Challenge.ID {
			return domain.Fail(domain.Conflict, "rollout target or approved release changed")
		}
		switch step.State {
		case "waiting", "preflight", "blocked":
			if step.MessageID != "" || step.ChallengeID != "" || step.PermitSHA256 != "" {
				return domain.Fail(domain.Conflict, "undispatched rollout step includes installation authority")
			}
		case "queued", "accepted", "executing", "declined", "deferred", "failed", "completed":
			if !domain.ValidOperation(step.ChallengeID) || !domain.ValidOperation(step.MessageID) || !domain.ValidHash(step.PermitSHA256) ||
				seen[step.ChallengeID] || seen[step.MessageID] || seen[step.PermitSHA256] ||
				i > 0 && (step.ChallengeID == step.Proposal.Challenge.ID || record.Steps[i-1].State != "completed" ||
					record.Steps[i-1].Result == nil || !record.Steps[i-1].Result.ResumeSafe) {
				return domain.Fail(domain.Conflict, "rollout dispatch lacks a distinct challenge, permit, request or verified predecessor")
			}
			seen[step.ChallengeID], seen[step.MessageID], seen[step.PermitSHA256] = true, true, true
		default:
			return domain.Fail(domain.Conflict, "rollout step has an unsupported state")
		}
		if record.State == "completed" && step.State != "completed" ||
			record.State != "blocked" && step.State == "completed" && (step.Result == nil || !step.Result.ResumeSafe) {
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
