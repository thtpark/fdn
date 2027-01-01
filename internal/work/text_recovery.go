package work

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
)

const autoRecoveryNoticesKey = "auto-recovery-notices"

type managedProviderChecker interface {
	CheckManaged(ctx context.Context, name string) (provider.Health, error)
}

type installedProviderLister interface {
	InstalledProviders() []string
}

type textFallbackCandidate struct {
	Provider string
	Path     string
	Version  string
	Model    string
	Health   provider.Health
	Reason   string
}

type autoRecoveryNoticeRecord struct {
	Key       string `json:"key"`
	SentAt    int64  `json:"sent_at"`
	ExpiresAt int64  `json:"expires_at"`
}

func (e *Engine) fullTextProviderSignature(ctx context.Context, c config.Worker, launch Launch, name, path, version, model string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "text-provider-v2:%s\x00%s\x00%s\x00%s\x00%s", name, path, c.ProviderPaths[name], version, model)
	for _, cand := range e.textFallbackCandidates(ctx, c, launch, name, path, model, version) {
		fmt.Fprintf(&b, "\nfallback:%s\x00%s\x00%s\x00%s\x00%s", cand.Reason, cand.Provider, cand.Path, cand.Version, cand.Model)
	}
	return domain.Hash(b.String())
}

func formatProviderLabel(name, model, version string) string {
	label := name
	if label == "" {
		label = "provider"
	}
	if version != "" && domain.ValidHealthVersion(version) {
		label += " " + version
	}
	if model != "" && healthModelPattern.MatchString(model) {
		label += " (" + model + ")"
	}
	return label
}

func taskPinsProvider(launch Launch) bool {
	return launch.Task != nil && launch.Attention == nil && launch.Phase != domain.VerificationRun && launch.Task.Provider != ""
}

func taskPinsModel(launch Launch) bool {
	return launch.Task != nil && launch.Attention == nil && launch.Phase != domain.VerificationRun && launch.Task.Model != ""
}

func providerAuthenticatedForUse(h provider.Health) bool {
	return h.Authentication == "authenticated" || h.Authentication == "credentials-present-unverified"
}

func (e *Engine) selectedReadOnly(ctx context.Context, c config.Worker, launch Launch) (provider.Health, string, bool) {
	if e.Executor == nil || e.Client == nil || !domain.ValidOperation(e.Client.Credential.AgentID) {
		return provider.Health{}, "", false
	}
	me, err := api.Call[domain.Agent](ctx, e.Client, "GET", "/v1/me", nil)
	if err != nil || me.ID != e.Client.Credential.AgentID {
		return provider.Health{}, "", false
	}
	name, model := preferredSelection(c, me)
	if launch.Recovery != nil {
		name, model = launch.Recovery.SourceRun.Provider, launch.Recovery.SourceRun.Model
	} else if task := launch.Task; task != nil && launch.Attention == nil && launch.Phase != domain.VerificationRun {
		if task.Provider != "" {
			if task.Provider != name {
				model = ""
			}
			name = task.Provider
		}
		if task.Model != "" {
			model = task.Model
		}
	}
	if !domain.CodingRun(launch.Phase) && c.PlanningModel != "" && name == c.Provider &&
		(launch.Task == nil || launch.Attention != nil || launch.Phase == domain.VerificationRun || launch.Task.Model == "") {
		model = c.PlanningModel
	}
	health, err := e.Executor.Check(ctx, name)
	if err != nil && !permissionFailure(err) {
		if cand, ok := e.selectProviderFallbackCandidate(ctx, c, name, model, launch.Task); ok {
			return cand.Health, cand.Model, true
		}
		return provider.Health{}, "", false
	}
	if err != nil || !providerAuthenticatedForUse(health) {
		return provider.Health{}, "", false
	}
	if model != "" && !slices.Contains(health.Models, model) {
		model = ""
	}
	return health, model, true
}

func (e *Engine) selectProviderFallbackCandidate(ctx context.Context, c config.Worker, name, model string, task *domain.Task) (textFallbackCandidate, bool) {
	if c.ProviderPaths[name] != "" {
		if managed, ok := e.Executor.(managedProviderChecker); ok {
			mh, err := managed.CheckManaged(ctx, name)
			if err == nil && mh.Path != "" && mh.Path != c.ProviderPaths[name] && providerAuthenticatedForUse(mh) {
				nextModel := model
				if nextModel != "" && !slices.Contains(mh.Models, nextModel) {
					nextModel = ""
				}
				return textFallbackCandidate{
					Provider: name, Path: mh.Path, Version: mh.Version, Model: nextModel, Health: mh, Reason: "managed-executable",
				}, true
			}
		}
	}
	if task == nil || task.Provider == "" {
		if lister, ok := e.Executor.(installedProviderLister); ok {
			for _, alt := range lister.InstalledProviders() {
				if alt == name {
					continue
				}
				ah, err := e.Executor.Check(ctx, alt)
				if err != nil && c.ProviderPaths[alt] != "" {
					if managed, ok := e.Executor.(managedProviderChecker); ok {
						ah, err = managed.CheckManaged(ctx, alt)
					}
				}
				if err == nil && ah.Path != "" && ah.Authentication == "authenticated" {
					return textFallbackCandidate{
						Provider: alt, Path: ah.Path, Version: ah.Version, Model: "", Health: ah, Reason: "alternate-authenticated-provider",
					}, true
				}
			}
		}
	}
	return textFallbackCandidate{}, false
}

func (e *Engine) textFallbackCandidates(ctx context.Context, c config.Worker, launch Launch, primaryProvider, primaryPath, primaryModel, primaryVersion string) []textFallbackCandidate {
	if e.Executor == nil {
		return nil
	}
	providerPinned := taskPinsProvider(launch)
	modelPinned := taskPinsModel(launch)
	seen := map[string]bool{
		primaryProvider + "\x00" + primaryPath + "\x00" + primaryModel: true,
	}
	var candidates []textFallbackCandidate
	add := func(cand textFallbackCandidate) {
		key := cand.Provider + "\x00" + cand.Path + "\x00" + cand.Model
		if seen[key] {
			return
		}
		seen[key] = true
		candidates = append(candidates, cand)
	}

	bestPath := primaryPath
	bestVersion := primaryVersion
	var bestHealth provider.Health
	hasBestHealth := false

	// 1. If an explicit provider_paths wrapper failed, check the verified managed installation for the same provider.
	if c.ProviderPaths[primaryProvider] != "" {
		if managed, ok := e.Executor.(managedProviderChecker); ok {
			mh, err := managed.CheckManaged(ctx, primaryProvider)
			if err == nil && mh.Path != "" && mh.Path != primaryPath && providerAuthenticatedForUse(mh) {
				bestPath, bestVersion, bestHealth, hasBestHealth = mh.Path, mh.Version, mh, true
				candModel := primaryModel
				if candModel != "" && !slices.Contains(mh.Models, candModel) {
					if !modelPinned {
						candModel = ""
					} else {
						candModel = "__pinned_unavailable__"
					}
				}
				if candModel != "__pinned_unavailable__" {
					add(textFallbackCandidate{
						Provider: primaryProvider, Path: mh.Path, Version: mh.Version, Model: candModel, Health: mh, Reason: "managed-executable",
					})
				}
			}
		}
	}

	// 2. If an explicit unpinned --model failed, delegate model selection to the same authenticated provider.
	if primaryModel != "" && !modelPinned && bestPath != "" {
		reason := "provider-default-model"
		if bestPath != primaryPath {
			reason = "managed-executable"
		}
		h := bestHealth
		if !hasBestHealth {
			h = provider.Health{Provider: primaryProvider, Path: bestPath, Version: bestVersion, Authentication: "authenticated"}
		}
		add(textFallbackCandidate{
			Provider: primaryProvider, Path: bestPath, Version: bestVersion, Model: "", Health: h, Reason: reason,
		})
	}

	// 3. If no task provider is pinned, fall back to another installed, verified-authenticated provider on this computer.
	if !providerPinned {
		if lister, ok := e.Executor.(installedProviderLister); ok {
			for _, alt := range lister.InstalledProviders() {
				if alt == primaryProvider {
					continue
				}
				ah, err := e.Executor.Check(ctx, alt)
				if err != nil && c.ProviderPaths[alt] != "" {
					if managed, ok := e.Executor.(managedProviderChecker); ok {
						ah, err = managed.CheckManaged(ctx, alt)
					}
				}
				if err == nil && ah.Path != "" && ah.Authentication == "authenticated" {
					add(textFallbackCandidate{
						Provider: alt, Path: ah.Path, Version: ah.Version, Model: "", Health: ah, Reason: "alternate-authenticated-provider",
					})
				}
			}
		}
	}
	return candidates
}

func (e *Engine) autoUnblockTextResponse(ctx context.Context, c config.Worker, launch Launch, block TextResponseBlock) (bool, string, error) {
	if block.State != "blocked" || block.Failure != "interrupted" || e.Executor == nil || e.Client == nil {
		return false, "", nil
	}
	// Neither automatic recovery path can authorize this legacy record.
	// Do not probe providers on each scan while it awaits explicit review.
	if block.ProviderSignature == "" && block.Stage == "" {
		return false, "", nil
	}
	journal, err := e.State.Journal(ctx, block.JournalID)
	if err != nil {
		if domain.AsFault(err).Code == domain.NotFound {
			return false, "", nil
		}
		return false, "", err
	}
	if journal.State != "text-failed" {
		return false, "", nil
	}
	health, model, ok := e.selectedReadOnly(ctx, c, launch)
	if !ok {
		return false, "", nil
	}
	currentSig := e.fullTextProviderSignature(ctx, c, launch, health.Provider, health.Path, health.Version, model)
	reason := ""
	switch {
	case block.ProviderSignature != "" && currentSig != block.ProviderSignature:
		reason = "provider/model configuration updated to " + formatProviderLabel(health.Provider, model, health.Version)
	case block.ProviderSignature == "" && block.Stage != "":
		// Pre-0.3.73 text-failed blocks did not record executable/fallback signatures; allow one
		// signature-bound probe so upgraded workers self-heal without manual SSH recovery.
		reason = "re-evaluating legacy " + block.Stage + " fence with " + formatProviderLabel(health.Provider, model, health.Version)
	default:
		return false, "", nil
	}

	block.State = "retry-authorized"
	block.ResolvedAt = e.Now().UTC().Unix()
	block.AutoRecoveredBy = reason
	journal.State = "abandoned"
	journal.Problem = "controller confirmed unapplied text-failed state and authorized automatic retry (" + reason + "); original private evidence retained"
	if err := e.State.SaveTextResponse(ctx, journal, block.ActionHash, block); err != nil {
		return false, "", err
	}
	if err := e.resolvePermission(ctx, "text-response:"+journal.ID, "provider-response"); err != nil {
		return false, "", err
	}
	e.Log.Info("automatically unblocked unapplied text-failed source", "journal", journal.ID, "phase", launch.Phase, "reason", reason)
	return true, reason, nil
}

func (e *Engine) tryRecoverTextInvocation(
	invocationCtx, saveCtx context.Context,
	c config.Worker,
	j *local.Journal,
	launch Launch,
	primaryPath, prompt string,
	initialTimeout, stallTimeout, maxTimeout time.Duration,
	primaryErr error,
) (bool, error) {
	stage := provider.ProviderFailureStage(primaryErr)
	if stage != provider.StageProcessFailed && stage != provider.StageProtocol {
		return false, nil
	}
	candidates := e.textFallbackCandidates(invocationCtx, c, launch, j.Provider, primaryPath, j.Model, j.ProviderVersion)
	if len(candidates) == 0 {
		return false, nil
	}

	origProvider, origModel, origVersion := j.Provider, j.Model, j.ProviderVersion
	orig := *j
	orig.State = "text-failed"
	orig.TextActionHash = textActionHash(launch)
	orig.Problem = fmt.Sprintf("tool-disabled planning failed (%s) before any reply was applied; attempting bounded automatic fallback; original private evidence retained", stage)
	if err := e.State.SaveJournal(saveCtx, orig); err != nil {
		return false, nil
	}

	for _, cand := range candidates {
		if invocationCtx.Err() != nil {
			return false, nil
		}
		if len(prompt) > domain.MaxPromptBytesForModel(cand.Provider, cand.Model) {
			continue
		}
		candJournal := local.Journal{
			ID:                   domain.NewID("invocation"),
			Kind:                 launch.Phase,
			State:                "prepared",
			Provider:             cand.Provider,
			ProviderVersion:      cand.Version,
			Model:                cand.Model,
			Context:              j.Context,
			PromptHash:           j.PromptHash,
			CreatedAt:            e.Now().UTC().Unix(),
			TaskID:               j.TaskID,
			SpecGeneration:       j.SpecGeneration,
			DiscussionGeneration: j.DiscussionGeneration,
		}
		var capturedUsage *provider.ObservedUsage
		candInv := provider.Invocation{
			ID: candJournal.ID, Provider: cand.Provider, Path: cand.Path, Model: cand.Model,
			Preparation: launch.isPreparation(),
			Prompt:      prompt, Timeout: initialTimeout, StallTimeout: stallTimeout, MaxTimeout: maxTimeout,
			OnProgress: func(deadline time.Time) { _ = e.extendInvocationDeadline(invocationCtx, candJournal.ID, deadline) },
			OnUsage:    func(u provider.ObservedUsage) { copyVal := u; capturedUsage = &copyVal },
			Started:    func(pid int) error { candJournal.PID = pid; return e.State.SaveJournal(invocationCtx, candJournal) },
		}
		if err := e.reserveInvocationBudget(invocationCtx, launch, &candJournal, &candInv); err != nil {
			continue
		}
		candJournal.State = "invoking"
		if err := e.State.SaveJournal(invocationCtx, candJournal); err != nil {
			candJournal.State = "prepared"
			e.releaseUnusedReservation(saveCtx, &candJournal, "fallback invocation journal save failed before launch")
			return false, nil
		}
		_ = e.providerHealth(invocationCtx, cand.Provider, cand.Model, cand.Health, nil)
		_ = e.phaseHealth(invocationCtx, "invoking", &launch, candJournal.ID, max(1, int(initialTimeout/time.Second)), true)

		startedInvoke := e.Now()
		reply, invokeErr := e.Executor.Invoke(invocationCtx, candInv)
		invokeDuration := e.Now().Sub(startedInvoke)
		if invokeErr == nil {
			if validateErr := reply.Validate(); validateErr != nil {
				invokeErr = provider.WithFailureStage(provider.StageReplyInvalid, validateErr)
			} else if phaseErr := validateTextPhase(launch, reply); phaseErr != nil {
				invokeErr = provider.WithFailureStage(provider.StageReplyInvalid, phaseErr)
			}
		}
		if !e.recordInvocationUsage(saveCtx, candJournal, len(prompt), reply, capturedUsage, invokeErr, invocationCtx.Err(), invokeDuration) {
			e.markReservationUncertain(saveCtx, &candJournal, "fallback text invocation ended without authoritative final usage telemetry")
		}
		if checkCleanup(invokeErr) {
			candJournal.State = "uncertain"
			candJournal.Problem = "fallback text invocation interrupted with unproved cleanup; confirm its process stopped before recovery"
			saveErr := e.State.SaveJournal(saveCtx, candJournal)
			*j = candJournal
			return true, errors.Join(invokeErr, saveErr, e.invocationBlocked(saveCtx, c, candJournal, launch, invokeErr))
		}
		if invokeErr != nil {
			candStage := provider.ProviderFailureStage(invokeErr)
			candJournal.State = "text-failed"
			candJournal.Problem = fmt.Sprintf("automatic fallback candidate (%s) failed (%s); original private evidence retained", cand.Reason, candStage)
			_ = e.State.SaveJournal(saveCtx, candJournal)
			continue
		}

		data, err := json.Marshal(reply)
		if err != nil {
			return true, err
		}
		candJournal.Reply, candJournal.State = data, "reply-prepared"
		if err := e.State.SaveJournal(saveCtx, candJournal); err != nil {
			return true, err
		}
		if err := e.resolvePermission(saveCtx, launch.ActionKey, "provider-permission"); err != nil {
			return true, err
		}
		*j = candJournal
		if err := e.applyText(saveCtx, j, launch, reply); err != nil {
			return true, err
		}
		e.Log.Info("tool-disabled planning auto-recovered via fallback",
			"original_journal", orig.ID, "recovered_journal", candJournal.ID,
			"reason", cand.Reason, "provider", cand.Provider, "model", cand.Model)
		e.notifyAutoRecovery(saveCtx, launch, origProvider, origModel, origVersion, string(stage), cand)
		return true, nil
	}
	return false, nil
}

func formatRoomTextFailureNotice(agentID string, source domain.RoomMessage, journal local.Journal, stage string, rejected bool) string {
	providerLabel := formatProviderLabel(journal.Provider, journal.Model, journal.ProviderVersion)
	var what string
	switch stage {
	case string(provider.StageProcessFailed):
		what = fmt.Sprintf("Could not reply to @%s yet — `%s` exited with an execution error (`provider-process-failed`) before generating a response.", source.ID, providerLabel)
	case string(provider.StageProtocol):
		what = fmt.Sprintf("Could not reply to @%s yet — `%s` hit a CLI protocol mismatch (`provider-protocol-error`).", source.ID, providerLabel)
	case string(provider.StageStalled):
		what = fmt.Sprintf("Could not reply to @%s yet — `%s` produced no output before its stall timeout (`provider-stalled`).", source.ID, providerLabel)
	case string(provider.StageTimeoutStreaming):
		what = fmt.Sprintf("Could not reply to @%s yet — `%s` hit its invocation time ceiling while streaming (`provider-timeout-streaming`).", source.ID, providerLabel)
	case string(provider.StageReplyInvalid):
		what = fmt.Sprintf("Could not reply to @%s yet — `%s` returned an invalid structured reply (`provider-reply-invalid`).", source.ID, providerLabel)
	default:
		what = fmt.Sprintf("Could not reply to @%s yet — planning stopped after %d attempts before generating a response.", source.ID, maxTextAttempts)
	}

	targetRef := agentID
	if targetRef == "" {
		targetRef = "AGENT_ID"
	}
	if rejected {
		return what + "\n\n" +
			fmt.Sprintf("Next step: switch to a stronger model (`agent-cli agent preferences %s --input FILE`) and have an operator authorize a fresh review on the host with `agent-cli work recover --journal %s --acknowledge-stopped`.", targetRef, journal.ID)
	}
	return what + "\n\n" +
		fmt.Sprintf("Your message is retained and will retry automatically as soon as this agent's provider or model configuration changes. Founder can switch models remotely (`agent-cli agent preferences %s --input FILE`), or an operator can check `agent-cli provider status` (`provider_paths` / `agent-cli provider update`) or run `agent-cli work recover --journal %s --acknowledge-stopped` on the host.", targetRef, journal.ID)
}

func (e *Engine) postRoomTextFailureNotice(ctx context.Context, launch Launch, journal local.Journal, stage string, rejected bool) {
	if launch.Room == nil || launch.RoomMessage == nil || e.Client == nil || !domain.ValidOperation(e.Client.Credential.AgentID) {
		return
	}
	source := *launch.RoomMessage
	if source.RoomID == "" || source.ID == "" || source.SenderID == e.Client.Credential.AgentID {
		return
	}
	operation := journal.ID + ".room-error"
	targetPath := api.Path("rooms", source.RoomID, "messages")
	noResponse := false
	request := domain.RoomMessageRequest{
		Command:         domain.Command{OperationID: operation},
		Body:            formatRoomTextFailureNotice(e.Client.Credential.AgentID, source, journal, stage, rejected),
		Origin:          "ai",
		ReplyToID:       source.ID,
		ResponseRequest: &noResponse,
	}
	var retained proposal
	if found, err := e.State.Get(ctx, "proposal:"+operation, &retained); err != nil {
		e.Log.Warn("cannot inspect retained room error notice", "journal", journal.ID, "code", domain.AsFault(err).Code)
		return
	} else if found {
		if retained.Method != "POST" || retained.Path != targetPath || json.Unmarshal(retained.Body, &request) != nil {
			return
		}
	}
	if _, err := commit[domain.RoomMessage](ctx, e, "POST", targetPath, request); err != nil {
		e.Log.Warn("cannot deliver room error notice", "room", source.RoomID, "journal", journal.ID, "code", domain.AsFault(err).Code)
	}
}

func (e *Engine) shouldSendAutoRecoveryNotice(ctx context.Context, key string) (bool, error) {
	now := e.Now().UTC().Unix()
	var records []autoRecoveryNoticeRecord
	if _, err := e.State.Get(ctx, autoRecoveryNoticesKey, &records); err != nil {
		return false, err
	}
	active := make([]autoRecoveryNoticeRecord, 0, len(records)+1)
	for _, r := range records {
		if r.ExpiresAt > now {
			if r.Key == key {
				return false, nil
			}
			active = append(active, r)
		}
	}
	if len(active) >= 64 {
		active = active[len(active)-63:]
	}
	active = append(active, autoRecoveryNoticeRecord{
		Key:       key,
		SentAt:    now,
		ExpiresAt: now + domain.AuthenticationRequestTTL,
	})
	return true, e.State.Put(ctx, autoRecoveryNoticesKey, active)
}

func (e *Engine) notifyAutoRecovery(ctx context.Context, launch Launch, origProvider, origModel, origVersion, stage string, cand textFallbackCandidate) {
	if e.Client == nil || !domain.ValidOperation(e.Client.Credential.AgentID) {
		return
	}
	episodeKey := domain.Hash(fmt.Sprintf("auto-recovery-v1:%s:%s:%s:%s:%s:%s:%s",
		e.Client.Credential.AgentID, origProvider, origModel, stage, cand.Reason, cand.Provider, cand.Model))
	send, err := e.shouldSendAutoRecoveryNotice(ctx, episodeKey)
	if err != nil || !send {
		return
	}

	origLabel := formatProviderLabel(origProvider, origModel, origVersion)
	candLabel := formatProviderLabel(cand.Provider, cand.Model, cand.Version)
	var actionDetail, followUp string
	switch cand.Reason {
	case "managed-executable":
		actionDetail = fmt.Sprintf("bypassed the failing `provider_paths.%s` override and completed using verified managed `%s`", origProvider, candLabel)
		followUp = fmt.Sprintf("Recommended cleanup: remove or update `provider_paths.%s` in this worker's config so primary calls use the managed binary directly.", origProvider)
	case "provider-default-model":
		actionDetail = fmt.Sprintf("retried without the rejected `--model %s` flag and completed using `%s` default model selection", origModel, candLabel)
		followUp = fmt.Sprintf("Recommended cleanup: update preferred model settings with `agent-cli agent preferences %s --input FILE` so future calls do not request `%s`.", e.Client.Credential.AgentID, origModel)
	case "alternate-authenticated-provider":
		actionDetail = fmt.Sprintf("switched to already-authenticated `%s` on this computer and completed without interruption", candLabel)
		followUp = fmt.Sprintf("Recommended cleanup: inspect `%s` with `agent-cli provider status` on the host or update `agent-cli agent preferences %s --input FILE`.", origProvider, e.Client.Credential.AgentID)
	default:
		actionDetail = fmt.Sprintf("completed via `%s` (%s)", candLabel, cand.Reason)
		followUp = fmt.Sprintf("Inspect `agent-cli agent diagnose %s` if primary provider settings still need adjustment.", e.Client.Credential.AgentID)
	}

	scopeLine := fmt.Sprintf("Phase: `%s`", launch.Phase)
	if launch.Task != nil && domain.ValidOperation(launch.Task.ID) {
		scopeLine += fmt.Sprintf(" · Task: @%s", launch.Task.ID)
	}
	body := fmt.Sprintf("Auto-recovered `@%s` after `%s` failed (`%s`): %s.\n%s\n%s",
		e.Client.Credential.AgentID, origLabel, stage, actionDetail, scopeLine, followUp)
	e.deliverAutoRecoveryBody(ctx, launch.Task, episodeKey, body)
}

func (e *Engine) notifyUnblockedTextRecovery(ctx context.Context, launch Launch, reason string, recovered local.Journal) {
	if e.Client == nil || !domain.ValidOperation(e.Client.Credential.AgentID) || reason == "" {
		return
	}
	episodeKey := domain.Hash(fmt.Sprintf("auto-unblock-v1:%s:%s:%s:%s",
		e.Client.Credential.AgentID, launch.Phase, reason, recovered.Provider+":"+recovered.Model))
	send, err := e.shouldSendAutoRecoveryNotice(ctx, episodeKey)
	if err != nil || !send {
		return
	}
	scopeLine := fmt.Sprintf("Phase: `%s`", launch.Phase)
	if launch.Task != nil && domain.ValidOperation(launch.Task.ID) {
		scopeLine += fmt.Sprintf(" · Task: @%s", launch.Task.ID)
	}
	body := fmt.Sprintf("Auto-recovered previously blocked `%s` work on @%s (%s) and completed with `%s`.\n%s",
		launch.Phase, e.Client.Credential.AgentID, reason,
		formatProviderLabel(recovered.Provider, recovered.Model, recovered.ProviderVersion), scopeLine)
	e.deliverAutoRecoveryBody(ctx, launch.Task, episodeKey, body)
}

func (e *Engine) deliverAutoRecoveryBody(ctx context.Context, task *domain.Task, episodeKey, body string) {
	projectID, taskID := "", ""
	if task != nil && domain.ValidOperation(task.ID) && domain.ValidOperation(task.ProjectID) {
		projectID, taskID = task.ProjectID, task.ID
	}
	scope := PermissionRequest{
		AgentID:   e.Client.Credential.AgentID,
		ProjectID: projectID,
		TaskID:    taskID,
	}
	recipients, err := e.permissionRecipients(ctx, &scope, task)
	if err != nil {
		e.Log.Warn("cannot resolve auto-recovery notification recipients", "code", domain.AsFault(err).Code)
		return
	}
	for _, recipient := range recipients {
		if recipient == e.Client.Credential.AgentID {
			continue
		}
		opID := "auto-recovery." + domain.Hash(episodeKey + ":" + recipient)[:32]
		req := domain.MessageRequest{
			Command:         domain.Command{OperationID: opID},
			RecipientID:     recipient,
			Body:            strings.TrimSpace(body),
			Origin:          "service",
			Kind:            "direct",
			ResponseRequest: false,
		}
		var retained proposal
		if found, readErr := e.State.Get(ctx, "proposal:"+opID, &retained); readErr == nil && found {
			if retained.Method != "POST" || retained.Path != "/v1/messages" || json.Unmarshal(retained.Body, &req) != nil {
				continue
			}
		}
		if _, sendErr := commit[domain.Message](ctx, e, "POST", "/v1/messages", req); sendErr != nil {
			e.Log.Warn("cannot deliver auto-recovery notification", "recipient", recipient, "code", domain.AsFault(sendErr).Code)
		}
	}
}
