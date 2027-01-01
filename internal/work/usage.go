package work

import (
	"context"
	"slices"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
)

const pendingUsageReportsKey = "pending-usage-reports"
const maxPendingUsageReports = 512

func normalizeUsagePhase(phase string) string {
	if domain.ValidUsagePhase(phase) {
		return phase
	}
	if domain.CodingRun(phase) {
		return domain.ExecutionRun
	}
	return "message"
}

func resolveInvocationOutcome(reply provider.Reply, invokeErr error, ctxErr error) string {
	if invokeErr == nil && domain.ValidUsageOutcome(reply.Outcome) && reply.Outcome != "" {
		return reply.Outcome
	}
	if ctxErr != nil {
		return "stopped"
	}
	return "failed"
}

func (e *Engine) recordInvocationUsage(
	ctx context.Context,
	j local.Journal,
	promptLen int,
	reply provider.Reply,
	observed *provider.ObservedUsage,
	invokeErr error,
	runCtxErr error,
	duration time.Duration,
) bool {
	if e.State == nil {
		return false
	}
	u := observed
	if u == nil && reply.ObservedUsage != nil {
		copyVal := *reply.ObservedUsage
		u = &copyVal
	}
	durationMS := max(0, duration.Milliseconds())
	synthesized := false
	if u == nil {
		if invokeErr != nil || runCtxErr != nil {
			return false
		}
		replyLen := len(reply.Summary)
		for _, ev := range reply.Evidence {
			replyLen += len(ev)
		}
		synth := provider.SynthesizeInvocationUsage(j.Provider, j.Model, promptLen, replyLen, durationMS)
		u = &synth
		synthesized = true
	}

	model := u.Model
	if model == "" {
		model = j.Model
	}
	if model != "" && !domain.ValidModelID(model) {
		model = ""
	}
	totalTokens := u.TotalTokens
	if totalTokens == 0 && (u.InputTokens > 0 || u.CacheWriteTokens > 0 || u.OutputTokens > 0) {
		totalTokens = u.InputTokens + u.CacheWriteTokens + u.OutputTokens
	}
	creditSource := u.CreditSource
	if !slices.Contains([]string{domain.CreditSourceProvider, domain.CreditSourceEstimated, domain.CreditSourceLocal}, creditSource) {
		if j.Provider == "local" {
			creditSource = domain.CreditSourceLocal
		} else {
			creditSource = domain.CreditSourceEstimated
		}
	}
	tokenSource := u.TokenSource
	if !slices.Contains([]string{domain.TokenSourceProvider, domain.TokenSourceEstimated, domain.TokenSourceNone}, tokenSource) {
		if totalTokens > 0 {
			tokenSource = domain.TokenSourceEstimated
		} else {
			tokenSource = domain.TokenSourceNone
		}
	}
	microCredits := u.MicroCredits
	authoritativeFinal := false
	if j.Provider == "local" {
		creditSource = domain.CreditSourceLocal
		microCredits = 0
		authoritativeFinal = true
	} else {
		authoritativeFinal = invokeErr == nil &&
			runCtxErr == nil &&
			!synthesized &&
			!u.Partial &&
			domain.AuthoritativeCreditSource(creditSource, j.Provider)
		if !authoritativeFinal {
			// Partial or non-final telemetry from a failed, timed-out, stopped,
			// or unproved-cleanup invocation cannot settle the reserved credit
			// bound. Retain the observed metrics as non-authoritative so the
			// full reservation stays uncertain until final billing arrives once.
			creditSource = domain.CreditSourceEstimated
		}
	}

	req := domain.UsageReportRequest{
		Command:              domain.Command{OperationID: j.ID + ".usage"},
		InvocationID:         j.ID,
		TaskID:               j.TaskID,
		RunID:                j.RunID,
		Phase:                normalizeUsagePhase(j.Kind),
		Provider:             j.Provider,
		Model:                model,
		Outcome:              resolveInvocationOutcome(reply, invokeErr, runCtxErr),
		CreditSource:         creditSource,
		TokenSource:          tokenSource,
		Invocations:          max(1, u.Invocations),
		InputTokens:          max(0, u.InputTokens),
		CachedInputTokens:    max(0, u.CachedInputTokens),
		CacheWriteTokens:     max(0, u.CacheWriteTokens),
		OutputTokens:         max(0, u.OutputTokens),
		ReasoningTokens:      max(0, u.ReasoningTokens),
		TotalTokens:          max(0, totalTokens),
		PremiumRequestsMicro: max(0, u.PremiumRequestsMicro),
		NanoAIU:              max(0, u.NanoAIU),
		DurationMS:           max(0, u.DurationMS),
		MicroCredits:         max(0, microCredits),
		ObservedAt:           e.Now().UTC().Unix(),
	}
	if err := domain.ValidateUsageReport(req); err != nil {
		if e.Log != nil {
			e.Log.Warn("skipping invalid invocation usage report", "invocation", j.ID, "error", err)
		}
		return false
	}
	if err := e.enqueueUsageReport(ctx, req); err != nil {
		if e.Log != nil {
			e.Log.Warn("failed to persist invocation usage report locally", "invocation", j.ID, "error", err)
		}
		return false
	}
	// The coding result still has to reach the private journal. A slow or
	// offline Foundation must not exhaust its save deadline sending usage.
	// flushReports sends accounting after the task receipt is durable.
	if !domain.CodingRun(j.Kind) {
		e.flushUsageReports(ctx)
	}
	return authoritativeFinal
}

func (e *Engine) enqueueUsageReport(ctx context.Context, req domain.UsageReportRequest) error {
	var pending []domain.UsageReportRequest
	if _, err := e.State.Get(ctx, pendingUsageReportsKey, &pending); err != nil {
		return err
	}
	for _, existing := range pending {
		if existing.OperationID == req.OperationID || existing.InvocationID == req.InvocationID {
			return nil
		}
	}
	pending = append(pending, req)
	if len(pending) > maxPendingUsageReports {
		pending = pending[len(pending)-maxPendingUsageReports:]
	}
	return e.State.Put(ctx, pendingUsageReportsKey, pending)
}

func (e *Engine) flushUsageReports(ctx context.Context) {
	if e.State == nil || e.Client == nil {
		return
	}
	var pending []domain.UsageReportRequest
	found, err := e.State.Get(ctx, pendingUsageReportsKey, &pending)
	if err != nil || !found || len(pending) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	agentID := e.Client.Credential.AgentID
	if agentID == "" {
		me, meErr := api.Call[domain.Agent](ctx, e.Client, "GET", "/v1/me", nil)
		if meErr != nil || me.ID == "" {
			return
		}
		agentID = me.ID
	}
	var remaining []domain.UsageReportRequest
	changed := false
	for i, req := range pending {
		_, callErr := api.Call[domain.UsageReportOutcome](ctx, e.Client, "POST", api.Path("agents", agentID, "usage"), req)
		if callErr == nil {
			changed = true
			continue
		}
		code := domain.AsFault(callErr).Code
		if code == domain.Conflict || code == domain.Invalid {
			// Already recorded or permanently rejected; drop rather than head-of-line blocking.
			changed = true
			continue
		}
		remaining = append(remaining, pending[i:]...)
		break
	}
	if changed {
		_ = e.State.Put(ctx, pendingUsageReportsKey, remaining)
	}
}
