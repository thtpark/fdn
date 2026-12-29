package cli

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/backup"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/message"
	"github.com/thtpark/fdn/internal/process"
	"github.com/thtpark/fdn/internal/secure"
	"github.com/thtpark/fdn/internal/upgrade"
)

func (a *app) upgradeCommand(ctx context.Context, r *resources, args []string) (any, error) {
	return a.upgradeWith(ctx, r, args, upgrade.NewCatalog(), process.Native{})
}

func (a *app) upgradeWith(ctx context.Context, r *resources, args []string, catalog upgrade.Catalog, runner process.Runner) (any, error) {
	if len(args) == 0 {
		return nil, domain.Fail(domain.Invalid, "upgrade requires check, plan, apply or status")
	}
	if args[0] == "status" {
		fs := flag.NewFlagSet("upgrade status", flag.ContinueOnError)
		input := fs.String("input", "", "private retained native upgrade plan")
		viaFoundation := fs.Bool("via-foundation", false, "request fresh target-owned status through Foundation")
		operator := fs.Bool("operator", false, "use only the retained independently pinned operator route, including while Foundation is offline")
		if err := parse(fs, args[1:]); err != nil {
			return nil, err
		}
		var plan upgrade.Plan
		if *input == "" || *input == "-" {
			return nil, domain.Fail(domain.Invalid, "upgrade status requires the retained private --input PLAN")
		}
		if err := config.Read(*input, &plan); err != nil {
			return nil, err
		}
		var credential config.Credential
		if err := config.Read(r.config.CredentialFile, &credential); err != nil {
			return nil, err
		}
		if (plan.Version != 1 && plan.Version != 2) || plan.FounderID != credential.AgentID || len(plan.Items) == 0 || len(plan.Items) > 32 || *viaFoundation && *operator {
			return nil, domain.Fail(domain.Denied, "status requires the original Founder's retained private plan; it grants no upgrade authority")
		}
		client := r.client
		validated := false
		ensureClient := func() error {
			if client == nil {
				var err error
				client, err = api.NewLocalClient(r.config)
				if err != nil {
					return err
				}
				client.Credential = credential
			}
			return nil
		}
		ensureFounder := func() error {
			if err := ensureClient(); err != nil {
				return err
			}
			if !validated {
				founder, err := api.Call[domain.Agent](ctx, client, "GET", "/v1/me", nil)
				if err != nil {
					return err
				}
				if founder.ID != plan.FounderID || !founder.Founder {
					return domain.Fail(domain.Denied, "native status requires the plan's current authenticated Founder")
				}
				validated = true
			}
			return nil
		}
		if r.client == nil {
			defer func() {
				if client != nil {
					client.Close()
				}
			}()
		}
		if plan.RolloutWindowSeconds != 0 || plan.RecoveryRolloutID != "" || strings.HasPrefix(plan.State, "rollout-") {
			if *operator {
				return nil, domain.Fail(domain.Denied, "a delegated rollout is tracked only through its Foundation record")
			}
			if err := ensureClient(); err != nil {
				return nil, err
			}
			return rolloutStatus(ctx, client, plan)
		}
		if plan.Version == 2 && (plan.State == "planning" || plan.State == "planned") && !*operator {
			observations := []domain.UpgradePreflight{}
			notRequested := []string{}
			for _, item := range plan.Items {
				if item.PreflightID == "" {
					notRequested = append(notRequested, item.Target.TargetID)
					continue
				}
				if err := ensureFounder(); err != nil {
					return nil, err
				}
				record, err := api.Call[domain.UpgradePreflight](ctx, client, "GET", api.Path("upgrades", "preflight", item.PreflightID), nil)
				if err != nil {
					return nil, err
				}
				if record.Request.TargetID != item.Target.TargetID || record.Request.InstanceID != plan.InstanceID ||
					record.Request.Role != item.Target.Role || record.Request.Platform != item.Target.Platform {
					return nil, domain.Fail(domain.Denied, "retained native preflight belongs to another exact target")
				}
				observations = append(observations, record)
			}
			return map[string]any{"plan_state": plan.State, "preflight_results": observations, "not_requested_targets": notRequested,
				"authority": "retained planning observations only; no target action was requested by this status read"}, nil
		}
		var results []domain.UpgradeNativeReply
		for _, item := range plan.Items {
			target := item.Target
			if *viaFoundation {
				target.ViaFoundation = true
			}
			native := domain.UpgradeNativeRequest{Action: "status", ID: item.Proposal.Challenge.ID}
			var reply domain.UpgradeNativeReply
			var err error
			if *operator || !target.FoundationRoute() {
				reply, err = upgrade.CallNative(ctx, runner, target, native)
			} else {
				if err := ensureFounder(); err != nil {
					return nil, err
				}
				reply, err = a.callUpgradeNative(ctx, client, plan.InstanceID, target, native, runner, nil)
			}
			if err != nil {
				return nil, err
			}
			results = append(results, reply)
		}
		return map[string]any{"plan_state": plan.State, "native_results": results,
			"authority": "native observations and retained plan only; inspection never grants installation or retry authority"}, nil
	}
	authority, err := api.Call[domain.UpgradeContext](ctx, r.client, "GET", "/v1/upgrades/context", nil)
	if err != nil {
		if domain.AsFault(err).Code == domain.NotFound {
			return nil, domain.Fail(domain.Prerequisite, "Foundation does not yet support Founder upgrades; install an upgrade-capable release and provision native policies once through an authorized operator")
		}
		return nil, err
	}
	fs := flag.NewFlagSet("upgrade "+args[0], flag.ContinueOnError)
	input := fs.String("input", "", "private operator targets or retained upgrade plan")
	var window rolloutWindow
	var recoverFrom string
	if args[0] == "apply" {
		fs.Var(&window, "rollout-window", "delegate this exact sequence to Foundation for 15m through 24h")
		fs.Func("recover-from", "private prior plan whose first worker failed before receiving a start lease", func(path string) error {
			if recoverFrom != "" || path == "" || path == "-" {
				return domain.Fail(domain.Invalid, "specify one retained recovery plan")
			}
			recoverFrom = path
			return nil
		})
	}
	output := ""
	if args[0] == "plan" {
		fs.StringVar(&output, "output", "", "new private immutable-source plan")
	}
	platform := ""
	viaFoundation := false
	if args[0] == "check" || args[0] == "plan" {
		fs.BoolVar(&viaFoundation, "via-foundation", false, "request target-owned preflight through Foundation without per-target operator SSH")
	}
	if args[0] == "check" {
		if viaFoundation && *input == "" {
			return nil, domain.Fail(domain.Invalid, "Foundation-routed inventory requires an explicit --input TARGETS")
		}
		fs.StringVar(&platform, "platform", runtime.GOOS+"-"+runtime.GOARCH, "native release platform")
	}
	if err := parse(fs, args[1:]); err != nil {
		return nil, err
	}
	if recoverFrom != "" && window == 0 {
		return nil, domain.Fail(domain.Invalid, "--recover-from requires --rollout-window on a fresh worker plan")
	}
	if args[0] == "check" {
		release, err := catalog.Latest(ctx, platform)
		if err != nil {
			return nil, err
		}
		comparison, compareErr := upgrade.CompareVersion(authority.Version, release.Version)
		if compareErr != nil {
			return nil, compareErr
		}
		if comparison == 0 && authority.Commit != release.Commit {
			return nil, domain.Fail(domain.Conflict, "published release has the same VERSION but different immutable source")
		}
		results := []map[string]any{}
		if *input != "" {
			if *input == "-" {
				return nil, domain.Fail(domain.Invalid, "upgrade inventory requires a private target file, not stdin")
			}
			var targets upgrade.Targets
			if err := config.Read(*input, &targets); err != nil {
				return nil, err
			}
			if len(targets.Targets) == 0 || len(targets.Targets) > 32 {
				return nil, domain.Fail(domain.Invalid, "software inventory requires 1-32 exact Foundation-routed or explicit operator targets")
			}
			candidates := map[string]domain.UpgradeRelease{platform: release}
			for i, target := range targets.Targets {
				if viaFoundation {
					target.ViaFoundation = true
				}
				candidate, ok := candidates[target.Platform]
				if !ok {
					candidate, err = catalog.Latest(ctx, target.Platform)
					if err != nil {
						return nil, err
					}
					candidates[target.Platform] = candidate
				}
				reply, err := a.callUpgradeNative(ctx, r.client, authority.InstanceID, target,
					domain.UpgradeNativeRequest{Action: "inspect", ID: a.operation + "." + strconv.Itoa(i)}, runner, nil)
				if err != nil {
					return nil, err
				}
				if reply.Challenge == nil || reply.Challenge.InstanceID != authority.InstanceID || reply.Challenge.TargetID != target.TargetID ||
					reply.Challenge.Role != target.Role || reply.State != "observed" {
					return nil, domain.Fail(domain.Denied, "native software inventory belongs to another configured target")
				}
				order, err := upgrade.CompareVersion(reply.Version, candidate.Version)
				if err != nil {
					return nil, err
				}
				if order == 0 && reply.Commit != candidate.Commit {
					return nil, domain.Fail(domain.Conflict, "native inventory has the same VERSION but different immutable source")
				}
				row := map[string]any{"target_id": target.TargetID, "role": target.Role,
					"version": reply.Version, "commit": reply.Commit, "latest": candidate, "upgrade_available": order < 0}
				if verified, protected, current, ok := upgrade.ParseRollbackInventory(reply.Code); ok && target.Role == "agent" {
					row["official_rollbacks"], row["protected_archives"], row["current_rollback"] = verified, protected, current
				}
				results = append(results, row)
			}
		}
		return map[string]any{"latest": release, "foundation_version": authority.Version,
			"foundation_commit": authority.Commit, "foundation_upgrade_available": comparison < 0,
			"local_version": domain.Version, "local_commit": domain.Commit,
			"targets":                 results,
			"local_development_build": domain.Version == "dev" || strings.HasSuffix(domain.Version, "-dev")}, nil
	}
	if *input == "" || *input == "-" {
		return nil, domain.Fail(domain.Invalid, "upgrade planning/application requires a private --input FILE for durable exact replay")
	}
	inputPath, err := filepath.Abs(*input)
	if err != nil {
		return nil, err
	}
	founder := ""
	for _, agent := range authority.Agents {
		if agent.Founder && agent.Active && !agent.Banned {
			founder = agent.ID
		}
	}
	if args[0] == "plan" {
		if output == "" {
			return nil, domain.Fail(domain.Invalid, "upgrade plan requires --output FILE; no upgrade is automatically applied")
		}
		path, err := filepath.Abs(output)
		if err != nil {
			return nil, err
		}
		var targets upgrade.Targets
		if err := config.Read(inputPath, &targets); err != nil {
			return nil, err
		}
		if len(targets.Targets) == 0 || len(targets.Targets) > 32 {
			return nil, domain.Fail(domain.Invalid, "one explicit rollout contains 1-32 native targets")
		}
		foundationRoute := false
		for i := range targets.Targets {
			if viaFoundation {
				targets.Targets[i].ViaFoundation = true
			}
			foundationRoute = foundationRoute || targets.Targets[i].FoundationRoute()
		}
		if foundationRoute {
			return a.planUpgradeViaFoundation(ctx, r, authority, targets, path, catalog, runner)
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			return nil, domain.Fail(domain.Conflict, "upgrade plan output already exists or cannot be inspected; it was not overwritten")
		}
		plan := upgrade.Plan{Version: 1, ID: domain.NewID("upgrade"), InstanceID: authority.InstanceID,
			FounderID: founder, State: "planned", RecoveryKey: path + ".agekey", Items: []upgrade.PlanItem{}}
		recipient, err := backup.Keygen(plan.RecoveryKey)
		if err != nil {
			return nil, err
		}
		slices.SortStableFunc(targets.Targets, func(a, b upgrade.Target) int {
			if a.Role == b.Role {
				return 0
			}
			if a.Role == "foundation" {
				return -1
			}
			return 1
		})
		seen := map[string]bool{}
		candidates := map[string]domain.UpgradeRelease{}
		var releaseVersion, releaseCommit string
		for i, target := range targets.Targets {
			if err := upgrade.ValidateTarget(target); err != nil {
				return nil, err
			}
			if seen[target.TargetID] {
				return nil, domain.Fail(domain.Invalid, "duplicate native upgrade target")
			}
			seen[target.TargetID] = true
			id := plan.ID + "." + strconv.Itoa(i)
			reply, err := upgrade.CallNative(ctx, runner, target, domain.UpgradeNativeRequest{Action: "challenge", ID: id})
			if err != nil {
				return nil, err
			}
			if reply.Challenge == nil || reply.Challenge.TargetID != target.TargetID ||
				reply.Challenge.InstanceID != plan.InstanceID || reply.Challenge.Role != target.Role {
				return nil, domain.Fail(domain.Denied, "native helper returned a challenge for another computer or Foundation instance")
			}
			release, found := candidates[target.Platform]
			if !found {
				release, err = catalog.Latest(ctx, target.Platform)
				if err != nil {
					return nil, err
				}
				candidates[target.Platform] = release
			}
			if releaseVersion == "" {
				releaseVersion, releaseCommit = release.Version, release.Commit
			} else if release.Version != releaseVersion || release.Commit != releaseCommit {
				return nil, domain.Fail(domain.Conflict, "published release changed during planning; no mixed-source rollout was prepared")
			}
			proposal := domain.UpgradeProposal{Challenge: *reply.Challenge, Release: release,
				BackupRecipient: recipient, Reason: "Founder explicitly requested the exact current release and native target"}
			if err := upgrade.ValidateProposal(proposal); err != nil {
				return nil, err
			}
			plan.Items = append(plan.Items, upgrade.PlanItem{Target: target, Proposal: proposal})
		}
		if err := config.Write(path, plan); err != nil {
			return nil, err
		}
		return map[string]any{"plan_file": path, "recovery_key_file": plan.RecoveryKey, "plan": plan,
			"applied": false, "note": "native challenge/backup recipient prepared; no packages, services or modes changed"}, nil
	}
	if args[0] != "apply" {
		return nil, domain.Fail(domain.Invalid, "unknown upgrade command")
	}
	var plan upgrade.Plan
	if err := config.Read(inputPath, &plan); err != nil {
		return nil, err
	}
	if (plan.Version != 1 && plan.Version != 2) || !domain.ValidOperation(plan.ID) || plan.InstanceID != authority.InstanceID ||
		plan.FounderID != founder || len(plan.Items) == 0 || len(plan.Items) > 32 {
		return nil, domain.Fail(domain.Denied, "upgrade plan does not belong to this current Founder/Foundation")
	}
	if plan.State != "planned" || plan.RolloutWindowSeconds != 0 || plan.RecoveryRolloutID != "" {
		return nil, domain.Fail(domain.Conflict, "upgrade plan was already submitted; use upgrade status after uncertainty, never rerun installation")
	}
	if window != 0 && (plan.FounderID != r.client.Credential.AgentID || plan.RecoveryKey != inputPath+".agekey") {
		return nil, domain.Fail(domain.Denied, "use the original Founder's private routed plan and its matching recovery key")
	}
	if err := verifyUpgradeRecoveryKey(plan); err != nil {
		return nil, err
	}
	lock, err := secure.Acquire(filepath.Join(r.config.StateDir, "upgrade.lock"))
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	// Serialize both apply paths with planning and check for a submission
	// that finished while this process was validating its first snapshot.
	if plan.Version == 2 {
		planLock, err := secure.Acquire(inputPath + ".lock")
		if err != nil {
			return nil, err
		}
		defer planLock.Close()
		var retained upgrade.Plan
		if err := config.Read(inputPath, &retained); err != nil {
			return nil, err
		}
		if !reflect.DeepEqual(retained, plan) {
			return nil, domain.Fail(domain.Conflict, "upgrade plan changed during validation, inspect upgrade status")
		}
	}
	if window != 0 {
		return submitRollout(ctx, r.client, authority, catalog, inputPath, plan, window, recoverFrom)
	}
	maintenance := domain.UpgradeMaintenanceRequest{Command: domain.Command{OperationID: plan.ID + ".maintenance"}, ID: plan.ID}
	for _, item := range plan.Items {
		maintenance.Proposals = append(maintenance.Proposals, item.Proposal)
	}
	if _, err := api.Call[domain.UpgradeMaintenance](ctx, r.client, "POST", "/v1/upgrades/maintenance", maintenance); err != nil {
		return nil, err
	}
	for i := range plan.Items {
		item := &plan.Items[i]
		req := domain.UpgradeAuthorizationRequest{Command: domain.Command{OperationID: plan.ID + ".authorize." + strconv.Itoa(i)}, Proposal: item.Proposal, MaintenanceID: plan.ID}
		permit, err := api.Call[domain.UpgradePermit](ctx, r.client, "POST", "/v1/upgrades/authorize", req)
		if err != nil {
			return nil, err
		}
		item.Permit = &permit
	}
	plan.State = "submitted"
	if err := config.Write(inputPath, plan); err != nil {
		return nil, err
	}
	dependencies := []string{}
	for i := range plan.Items {
		item := &plan.Items[i]
		request := domain.MessageRequest{Command: domain.Command{OperationID: plan.ID + ".request." + strconv.Itoa(i)},
			RecipientID: item.Target.TargetID, Body: "Founder requests the exact approved software release " + item.Proposal.Release.Version +
				". Review current authority, safety and native policy; report actual completion/failure. Only this temporary maintenance pause may restore prior AI intent after the entire exact rollout is verified; newer Founder pauses and independent fences remain unchanged.",
			Origin: "human", Kind: "request", ResponseRequest: true,
			Request: &domain.MessageAction{Kind: "upgrade", Upgrade: item.Permit, Dependencies: slices.Clone(dependencies)}}
		queued, err := api.Call[domain.Message](ctx, r.client, "POST", "/v1/messages", request)
		if err != nil {
			return nil, err
		}
		if queued.Request == nil || queued.Request.State != "queued" {
			return nil, domain.Fail(domain.Prerequisite, "target maintenance request was not durably queued")
		}
		item.MessageID = queued.ID
		dependencies = append(dependencies, queued.ID)
		if err := config.Write(inputPath, plan); err != nil {
			return nil, err
		}
	}
	plan.State = "queued"
	return map[string]any{"plan": plan, "executed": false,
		"note": "durable private requests queued; targets decide and report actual completion/failure. Queued is not installed. Inspect each message thread; only unchanged temporary pauses may restore prior AI intent after the entire exact rollout is verified."}, config.Write(inputPath, plan)
}

// The key stays on the Founder host. Check every recipient before the first
// maintenance request, including legacy plans without a plan-level recipient.
func verifyUpgradeRecoveryKey(plan upgrade.Plan) error {
	recipient, err := backup.PublicRecipient(plan.RecoveryKey)
	if err != nil {
		return domain.Fail(domain.Prerequisite, "a valid retained off-host age recovery key is required before upgrading")
	}
	if (plan.Version == 2 || plan.BackupRecipient != "") && recipient != plan.BackupRecipient {
		return domain.Fail(domain.Conflict, "the retained recovery key does not match this upgrade plan")
	}
	for _, item := range plan.Items {
		if recipient != item.Proposal.BackupRecipient {
			return domain.Fail(domain.Conflict, "the retained recovery key must match every planned backup recipient")
		}
	}
	return nil
}

func (a *app) upgradeHelper(ctx context.Context, args []string) (any, error) {
	a.nativeOutput = true
	fs := flag.NewFlagSet("upgrade-helper", flag.ContinueOnError)
	policyPath := fs.String("policy", "", "administrator-provisioned native updater policy")
	if err := parse(fs, args); err != nil {
		return nil, err
	}

	if *policyPath == "" {
		return nil, domain.Fail(domain.Invalid, "upgrade-helper requires --policy FILE and one bounded protobuf request on stdin")
	}
	policy, err := upgrade.ReadPolicy(*policyPath)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(a.in, domain.MaxBody+1))
	if err != nil {
		return nil, err
	}
	if len(data) > domain.MaxBody {
		return nil, domain.Fail(domain.Invalid, "native upgrade request exceeds its size bound")
	}
	var request domain.UpgradeNativeRequest
	if err := message.UnmarshalPayload(data, &request); err != nil {
		return nil, err
	}
	reply, nativeErr := upgrade.NewNative(policy).Handle(ctx, request)
	if nativeErr != nil {
		reply.Error = domain.AsFault(nativeErr)
	}
	encoded, err := message.MarshalPayload(reply)
	if err != nil {
		return nil, err
	}
	_, writeErr := a.out.Write(encoded)
	return nil, errors.Join(nativeErr, writeErr)
}

func (a *app) upgradeLease(ctx context.Context, r *resources, args []string) (any, error) {
	a.nativeOutput = true
	if err := requireArgs(args, 0); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(a.in, domain.MaxBody+1))
	if err != nil {
		return nil, err
	}
	if len(data) > domain.MaxBody {
		return nil, domain.Fail(domain.Invalid, "native start-lease request is oversized")
	}
	var request domain.UpgradeLeaseRequest
	if err := message.UnmarshalPayload(data, &request); err != nil {
		return nil, err
	}
	lease, leaseErr := api.Call[domain.UpgradeLease](ctx, r.client, "POST", "/v1/upgrades/lease", request)
	reply := domain.UpgradeNativeReply{State: "start-authorized", Lease: &lease}
	if leaseErr != nil {
		reply.Error, reply.Lease = domain.AsFault(leaseErr), nil
	}
	payload, err := message.MarshalPayload(reply)
	if err != nil {
		return nil, err
	}
	_, writeErr := a.out.Write(payload)
	return nil, errors.Join(leaseErr, writeErr)
}
