package foundation

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
)

func emptyAgentCreditUsage(agentID string) domain.AgentCreditUsage {
	return domain.AgentCreditUsage{
		AgentID:    agentID,
		Revision:   1,
		Totals:     domain.CreditUsageTotals{Credits: "0"},
		ByProvider: []domain.ProviderCreditUsage{},
	}
}

func sortProviderBreakdowns(items []domain.ProviderCreditUsage) {
	slices.SortFunc(items, func(a, b domain.ProviderCreditUsage) int {
		if c := cmp.Compare(b.Totals.MicroCredits, a.Totals.MicroCredits); c != 0 {
			return c
		}
		if c := cmp.Compare(b.Totals.TotalTokens, a.Totals.TotalTokens); c != 0 {
			return c
		}
		return cmp.Compare(a.Provider, b.Provider)
	})
}

func addProviderUsage(items []domain.ProviderCreditUsage, provider string, delta domain.CreditUsageTotals) []domain.ProviderCreditUsage {
	for i := range items {
		if items[i].Provider == provider {
			items[i].Totals.Add(delta)
			sortProviderBreakdowns(items)
			return items
		}
	}
	delta.Normalize()
	items = append(items, domain.ProviderCreditUsage{Provider: provider, Totals: delta})
	sortProviderBreakdowns(items)
	return items
}

func (s *Store) loadAgentUsageOptional(ctx context.Context, q queryer, agentID string) (*domain.AgentCreditUsage, error) {
	var raw []byte
	err := q.QueryRowContext(ctx, "SELECT data FROM agent_usage_state WHERE agent_id = ?", agentID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var usage domain.AgentCreditUsage
	if err := json.Unmarshal(raw, &usage); err != nil {
		return nil, err
	}
	usage.Totals.Normalize()
	if usage.ByProvider == nil {
		usage.ByProvider = []domain.ProviderCreditUsage{}
	}
	return &usage, nil
}

func loadAgentUsageRow(ctx context.Context, q queryer, agentID string) (domain.AgentCreditUsage, int64, bool, error) {
	var resetSeq int64
	var raw []byte
	err := q.QueryRowContext(ctx, "SELECT reset_sequence, data FROM agent_usage_state WHERE agent_id = ?", agentID).Scan(&resetSeq, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return emptyAgentCreditUsage(agentID), 0, false, nil
	}
	if err != nil {
		return domain.AgentCreditUsage{}, 0, false, err
	}
	var usage domain.AgentCreditUsage
	if err := json.Unmarshal(raw, &usage); err != nil {
		return domain.AgentCreditUsage{}, 0, false, err
	}
	usage.Totals.Normalize()
	if usage.ByProvider == nil {
		usage.ByProvider = []domain.ProviderCreditUsage{}
	}
	return usage, resetSeq, true, nil
}

func saveAgentUsageRow(ctx context.Context, tx *sql.Tx, usage domain.AgentCreditUsage, resetSeq int64) error {
	usage.Totals.Normalize()
	if usage.ByProvider == nil {
		usage.ByProvider = []domain.ProviderCreditUsage{}
	}
	data, err := encode(usage)
	if err != nil {
		return err
	}
	var resetBy sql.NullString
	if usage.ResetBy != "" {
		resetBy = sql.NullString{String: usage.ResetBy, Valid: true}
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO agent_usage_state(agent_id, revision, reset_sequence, reset_at, reset_by, reset_reason, updated_at, data)
VALUES(?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(agent_id) DO UPDATE SET
 revision = excluded.revision,
 reset_sequence = excluded.reset_sequence,
 reset_at = excluded.reset_at,
 reset_by = excluded.reset_by,
 reset_reason = excluded.reset_reason,
 updated_at = excluded.updated_at,
 data = excluded.data
`, usage.AgentID, usage.Revision, resetSeq, usage.ResetAt, resetBy, usage.ResetReason, usage.UpdatedAt, data)
	return err
}

func optionalUsageFieldMatches(existing, requested string) bool {
	return requested == "" || existing == requested
}

func sameUsageMetrics(existing domain.UsageEvent, req domain.UsageReportRequest, totalTokens int64) bool {
	return existing.InvocationID == req.InvocationID &&
		optionalUsageFieldMatches(existing.TaskID, req.TaskID) &&
		optionalUsageFieldMatches(existing.RunID, req.RunID) &&
		existing.Phase == req.Phase &&
		existing.Provider == req.Provider &&
		optionalUsageFieldMatches(existing.Model, req.Model) &&
		optionalUsageFieldMatches(existing.Outcome, req.Outcome) &&
		existing.CreditSource == req.CreditSource &&
		existing.TokenSource == req.TokenSource &&
		existing.Invocations == req.Invocations &&
		existing.InputTokens == req.InputTokens &&
		existing.CachedInputTokens == req.CachedInputTokens &&
		existing.CacheWriteTokens == req.CacheWriteTokens &&
		existing.OutputTokens == req.OutputTokens &&
		existing.ReasoningTokens == req.ReasoningTokens &&
		existing.TotalTokens == totalTokens &&
		existing.PremiumRequestsMicro == req.PremiumRequestsMicro &&
		existing.NanoAIU == req.NanoAIU &&
		existing.MicroCredits == req.MicroCredits
}

func rebuildAgentUsageDisplayTx(ctx context.Context, tx *sql.Tx, agentID string, now int64) (domain.AgentCreditUsage, error) {
	current, resetSeq, _, err := loadAgentUsageRow(ctx, tx, agentID)
	if err != nil {
		return domain.AgentCreditUsage{}, err
	}
	rows, err := tx.QueryContext(ctx, `
SELECT provider,
 COALESCE(SUM(micro_credits), 0),
 COALESCE(SUM(invocations), 0),
 COALESCE(SUM(input_tokens), 0),
 COALESCE(SUM(cached_input_tokens), 0),
 COALESCE(SUM(cache_write_tokens), 0),
 COALESCE(SUM(output_tokens), 0),
 COALESCE(SUM(reasoning_tokens), 0),
 COALESCE(SUM(total_tokens), 0),
 COALESCE(SUM(premium_requests_micro), 0),
 COALESCE(SUM(nano_aiu), 0),
 COALESCE(SUM(duration_ms), 0)
FROM agent_usage_events
WHERE agent_id = ? AND sequence > ?
GROUP BY provider
`, agentID, resetSeq)
	if err != nil {
		return domain.AgentCreditUsage{}, err
	}
	rebuilt := domain.AgentCreditUsage{
		AgentID:     agentID,
		Revision:    current.Revision,
		Totals:      domain.CreditUsageTotals{Credits: "0"},
		ByProvider:  []domain.ProviderCreditUsage{},
		LastUsedAt:  current.LastUsedAt,
		ResetAt:     current.ResetAt,
		ResetBy:     current.ResetBy,
		ResetReason: current.ResetReason,
		UpdatedAt:   now,
	}
	for rows.Next() {
		var provider string
		var delta domain.CreditUsageTotals
		if err := rows.Scan(
			&provider,
			&delta.MicroCredits, &delta.Invocations,
			&delta.InputTokens, &delta.CachedInputTokens, &delta.CacheWriteTokens,
			&delta.OutputTokens, &delta.ReasoningTokens, &delta.TotalTokens,
			&delta.PremiumRequestsMicro, &delta.NanoAIU, &delta.DurationMS,
		); err != nil {
			rows.Close()
			return domain.AgentCreditUsage{}, err
		}
		delta.Normalize()
		rebuilt.Totals.Add(delta)
		rebuilt.ByProvider = addProviderUsage(rebuilt.ByProvider, provider, delta)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return domain.AgentCreditUsage{}, err
	}
	rebuilt.Totals.Normalize()
	if err := saveAgentUsageRow(ctx, tx, rebuilt, resetSeq); err != nil {
		return domain.AgentCreditUsage{}, err
	}
	return rebuilt, nil
}

func (s *Store) RecordAgentUsage(ctx context.Context, actor, target string, req domain.UsageReportRequest) (domain.UsageReportOutcome, error) {
	return mutate(ctx, s, actor, "agent.usage-report:"+target, req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.UsageReportOutcome, error) {
		var out domain.UsageReportOutcome
		if err := domain.ValidateUsageReport(req); err != nil {
			return out, err
		}
		if a.ID != target {
			return out, domain.Fail(domain.Denied, "agents may only record their own credit usage")
		}
		binding := a.ID
		if ci, ok := ctx.Value(identityFenceKey{}).(domain.CertificateIdentity); ok {
			binding = ci.BindingID()
		}
		identity, err := get[domain.AgentIdentity](ctx, tx, "agent_identities", binding)
		if err != nil {
			return out, err
		}
		if identity.AgentID != a.ID || identity.Generation <= 0 || identity.State != "active" {
			return out, domain.Fail(domain.Denied, "credit usage reporter must be this computer's current enrolled identity")
		}

		totalTokens := req.TotalTokens
		if totalTokens == 0 && (req.InputTokens > 0 || req.CacheWriteTokens > 0 || req.OutputTokens > 0) {
			totalTokens = req.InputTokens + req.CacheWriteTokens + req.OutputTokens
		}

		var existingSeq int64
		var existingRaw []byte
		err = tx.QueryRowContext(ctx, "SELECT sequence, data FROM agent_usage_events WHERE agent_id = ? AND invocation_id = ?", a.ID, req.InvocationID).Scan(&existingSeq, &existingRaw)
		if err == nil {
			var existing domain.UsageEvent
			if err := json.Unmarshal(existingRaw, &existing); err != nil {
				return out, err
			}
			if sameUsageMetrics(existing, req, totalTokens) {
				state, _, _, err := loadAgentUsageRow(ctx, tx, a.ID)
				if err != nil {
					return out, err
				}
				return domain.UsageReportOutcome{Event: existing, Usage: state}, nil
			}
			// Allow a single authoritative billing report to supersede an earlier
			// non-authoritative display estimate for the same invocation without
			// double-counting usage or blocking exact reservation settlement.
			if !domain.AuthoritativeCreditSource(existing.CreditSource, existing.Provider) &&
				domain.AuthoritativeCreditSource(req.CreditSource, req.Provider) {
				if existing.Provider != req.Provider {
					return out, domain.Fail(domain.Conflict, "authoritative usage report provider does not match recorded invocation")
				}
				if existing.Phase != "" && existing.Phase != req.Phase {
					return out, domain.Fail(domain.Conflict, "authoritative usage report phase does not match recorded invocation")
				}
				if existing.TaskID != "" && req.TaskID != "" && existing.TaskID != req.TaskID {
					return out, domain.Fail(domain.Conflict, "authoritative usage report task_id does not match recorded invocation")
				}
				if existing.RunID != "" && req.RunID != "" && existing.RunID != req.RunID {
					return out, domain.Fail(domain.Conflict, "authoritative usage report run_id does not match recorded invocation")
				}
				now := s.timestamp()
				observedAt := req.ObservedAt
				if observedAt <= 0 || observedAt > now+60 {
					observedAt = now
				}
				upgraded := existing
				upgraded.BindingID = binding
				upgraded.KeyGeneration = identity.Generation
				if req.TaskID != "" {
					upgraded.TaskID = req.TaskID
				}
				if req.RunID != "" {
					upgraded.RunID = req.RunID
				}
				upgraded.Phase = req.Phase
				if req.Model != "" {
					upgraded.Model = req.Model
				}
				if req.Outcome != "" {
					upgraded.Outcome = req.Outcome
				}
				upgraded.CreditSource = req.CreditSource
				upgraded.TokenSource = req.TokenSource
				upgraded.Invocations = req.Invocations
				upgraded.InputTokens = req.InputTokens
				upgraded.CachedInputTokens = req.CachedInputTokens
				upgraded.CacheWriteTokens = req.CacheWriteTokens
				upgraded.OutputTokens = req.OutputTokens
				upgraded.ReasoningTokens = req.ReasoningTokens
				upgraded.TotalTokens = totalTokens
				upgraded.PremiumRequestsMicro = req.PremiumRequestsMicro
				upgraded.NanoAIU = req.NanoAIU
				upgraded.DurationMS = req.DurationMS
				upgraded.MicroCredits = req.MicroCredits
				upgraded.Credits = domain.FormatMicroCredits(req.MicroCredits)
				upgraded.ObservedAt = observedAt
				upgradedData, err := encode(upgraded)
				if err != nil {
					return out, err
				}
				if _, err := tx.ExecContext(ctx, `
UPDATE agent_usage_events SET
 binding_id = ?, key_generation = ?, task_id = ?, run_id = ?, phase = ?, model = ?, outcome = ?,
 credit_source = ?, token_source = ?, invocations = ?, input_tokens = ?, cached_input_tokens = ?,
 cache_write_tokens = ?, output_tokens = ?, reasoning_tokens = ?, total_tokens = ?,
 premium_requests_micro = ?, nano_aiu = ?, duration_ms = ?, micro_credits = ?, data = ?
WHERE sequence = ?
`,
					upgraded.BindingID, upgraded.KeyGeneration, upgraded.TaskID, upgraded.RunID,
					upgraded.Phase, upgraded.Model, upgraded.Outcome,
					upgraded.CreditSource, upgraded.TokenSource, upgraded.Invocations,
					upgraded.InputTokens, upgraded.CachedInputTokens, upgraded.CacheWriteTokens,
					upgraded.OutputTokens, upgraded.ReasoningTokens, upgraded.TotalTokens,
					upgraded.PremiumRequestsMicro, upgraded.NanoAIU, upgraded.DurationMS,
					upgraded.MicroCredits, upgradedData, existingSeq,
				); err != nil {
					return out, err
				}
				usage, err := rebuildAgentUsageDisplayTx(ctx, tx, a.ID, now)
				if err != nil {
					return out, err
				}
				if err := s.settleCreditReservationTx(ctx, tx, a.ID, upgraded, now); err != nil {
					return out, err
				}
				out = domain.UsageReportOutcome{Event: upgraded, Usage: usage}
				return out, s.event(ctx, tx, "agent-usage", a.ID, "", "")
			}
			return out, domain.Fail(domain.Conflict, "invocation credit usage was already recorded with different metrics")
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return out, err
		}

		now := s.timestamp()
		observedAt := req.ObservedAt
		if observedAt <= 0 || observedAt > now+60 {
			observedAt = now
		}
		event := domain.UsageEvent{
			ID:                   domain.NewID("usage"),
			AgentID:              a.ID,
			BindingID:            binding,
			KeyGeneration:        identity.Generation,
			InvocationID:         req.InvocationID,
			TaskID:               req.TaskID,
			RunID:                req.RunID,
			Phase:                req.Phase,
			Provider:             req.Provider,
			Model:                req.Model,
			Outcome:              req.Outcome,
			CreditSource:         req.CreditSource,
			TokenSource:          req.TokenSource,
			Invocations:          req.Invocations,
			InputTokens:          req.InputTokens,
			CachedInputTokens:    req.CachedInputTokens,
			CacheWriteTokens:     req.CacheWriteTokens,
			OutputTokens:         req.OutputTokens,
			ReasoningTokens:      req.ReasoningTokens,
			TotalTokens:          totalTokens,
			PremiumRequestsMicro: req.PremiumRequestsMicro,
			NanoAIU:              req.NanoAIU,
			DurationMS:           req.DurationMS,
			MicroCredits:         req.MicroCredits,
			Credits:              domain.FormatMicroCredits(req.MicroCredits),
			ObservedAt:           observedAt,
			RecordedAt:           now,
		}
		eventData, err := encode(event)
		if err != nil {
			return out, err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO agent_usage_events(
 id, agent_id, binding_id, key_generation, invocation_id, task_id, run_id, phase, provider, model, outcome,
 credit_source, token_source, invocations, input_tokens, cached_input_tokens, cache_write_tokens, output_tokens,
 reasoning_tokens, total_tokens, premium_requests_micro, nano_aiu, duration_ms, micro_credits, recorded_at, data
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`,
			event.ID, event.AgentID, event.BindingID, event.KeyGeneration, event.InvocationID,
			event.TaskID, event.RunID, event.Phase, event.Provider, event.Model, event.Outcome,
			event.CreditSource, event.TokenSource, event.Invocations,
			event.InputTokens, event.CachedInputTokens, event.CacheWriteTokens,
			event.OutputTokens, event.ReasoningTokens, event.TotalTokens,
			event.PremiumRequestsMicro, event.NanoAIU, event.DurationMS,
			event.MicroCredits, event.RecordedAt, eventData,
		); err != nil {
			return out, err
		}

		usage, resetSeq, _, err := loadAgentUsageRow(ctx, tx, a.ID)
		if err != nil {
			return out, err
		}
		delta := event.Totals()
		usage.Totals.Add(delta)
		usage.ByProvider = addProviderUsage(usage.ByProvider, event.Provider, delta)
		usage.LastUsedAt = now
		usage.UpdatedAt = now
		if err := saveAgentUsageRow(ctx, tx, usage, resetSeq); err != nil {
			return out, err
		}
		if err := s.settleCreditReservationTx(ctx, tx, a.ID, event, now); err != nil {
			return out, err
		}
		out = domain.UsageReportOutcome{Event: event, Usage: usage}
		return out, s.event(ctx, tx, "agent-usage", a.ID, "", "")
	})
}

func (s *Store) AgentUsage(ctx context.Context, actor, target string) (result domain.AgentCreditUsage, err error) {
	snapshot, err := s.readSnapshot(ctx)
	if err != nil {
		return result, err
	}
	defer func() { err = errors.Join(err, snapshot.Close()) }()
	if _, err := s.actor(ctx, snapshot, actor); err != nil {
		return result, err
	}
	if _, err := get[domain.Agent](ctx, snapshot, "agents", target); err != nil {
		return result, err
	}
	usage, _, _, err := loadAgentUsageRow(ctx, snapshot, target)
	return usage, err
}

func (s *Store) ResetAgentUsage(ctx context.Context, actor, target string, req domain.UsageResetRequest) (domain.AgentCreditUsage, error) {
	return mutate(ctx, s, actor, "agent.usage-reset:"+target, req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.AgentCreditUsage, error) {
		var result domain.AgentCreditUsage
		if !a.Founder {
			return result, domain.Fail(domain.Denied, "only Founder may reset agent credit usage")
		}
		if err := domain.ValidateUsageReset(req); err != nil {
			return result, err
		}
		if _, err := get[domain.Agent](ctx, tx, "agents", target); err != nil {
			return result, err
		}
		current, _, _, err := loadAgentUsageRow(ctx, tx, target)
		if err != nil {
			return result, err
		}
		if err := expect(current.Revision, req.ExpectedRevision); err != nil {
			return result, err
		}
		var maxSeq int64
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(sequence), 0) FROM agent_usage_events WHERE agent_id = ?", target).Scan(&maxSeq); err != nil {
			return result, err
		}
		now := s.timestamp()
		result = domain.AgentCreditUsage{
			AgentID:     target,
			Revision:    current.Revision + 1,
			Totals:      domain.CreditUsageTotals{Credits: "0"},
			ByProvider:  []domain.ProviderCreditUsage{},
			ResetAt:     now,
			ResetBy:     a.ID,
			ResetReason: req.Reason,
			UpdatedAt:   now,
		}
		if err := saveAgentUsageRow(ctx, tx, result, maxSeq); err != nil {
			return result, err
		}
		if err := s.history(ctx, tx, "usage:"+target, a.ID, "usage-reset", result, req.Reason); err != nil {
			return result, err
		}
		return result, s.event(ctx, tx, "agent-usage", target, "", "")
	})
}

func parseUsageCursor(cursor string) (recordedAt, seq int64, err error) {
	recStr, seqStr, ok := strings.Cut(cursor, ":")
	if !ok || recStr == "" || seqStr == "" {
		return 0, 0, domain.Fail(domain.Invalid, "invalid usage pagination cursor")
	}
	recordedAt, err1 := strconv.ParseInt(recStr, 10, 64)
	seq, err2 := strconv.ParseInt(seqStr, 10, 64)
	if err1 != nil || err2 != nil || recordedAt <= 0 || seq <= 0 {
		return 0, 0, domain.Fail(domain.Invalid, "invalid usage pagination cursor")
	}
	return recordedAt, seq, nil
}

func (s *Store) QueryUsage(ctx context.Context, actor, startRaw, endRaw, targetAgent, cursor string, limit int) (result domain.UsageQueryResult, err error) {
	snapshot, err := s.readSnapshot(ctx)
	if err != nil {
		return result, err
	}
	defer func() { err = errors.Join(err, snapshot.Close()) }()
	reader, err := s.actor(ctx, snapshot, actor)
	if err != nil {
		return result, err
	}
	if !reader.Founder {
		return result, domain.Fail(domain.Denied, "only Founder may query credit usages by date range")
	}
	startAt, err := domain.ParseUsageDateBound(startRaw, false)
	if err != nil {
		return result, err
	}
	endAt, err := domain.ParseUsageDateBound(endRaw, true)
	if err != nil {
		return result, err
	}
	if startAt > endAt {
		return result, domain.Fail(domain.Invalid, "usage query start must be on or before end")
	}
	if limit == 0 {
		limit = 50
	}
	if limit < 1 || limit > 200 || len(cursor) > 128 {
		return result, domain.Fail(domain.Invalid, "usage query limit must be 1-200")
	}

	agentNames := make(map[string]string)
	if targetAgent != "" {
		if !domain.ValidOperation(targetAgent) {
			return result, domain.Fail(domain.Invalid, "invalid usage query agent ID")
		}
		target, err := get[domain.Agent](ctx, snapshot, "agents", targetAgent)
		if err != nil {
			return result, err
		}
		agentNames[target.ID] = target.Name
	} else {
		rows, err := snapshot.QueryContext(ctx, "SELECT data FROM agents ORDER BY id")
		if err != nil {
			return result, err
		}
		agents, err := scanJSON[domain.Agent](rows)
		if err != nil {
			return result, err
		}
		for _, a := range agents {
			agentNames[a.ID] = a.Name
		}
	}

	var cursorTime, cursorSeq int64
	if cursor != "" {
		cursorTime, cursorSeq, err = parseUsageCursor(cursor)
		if err != nil {
			return result, err
		}
	}

	result = domain.UsageQueryResult{
		StartAt:          startAt,
		EndAt:            endAt,
		AgentID:          targetAgent,
		ServerObservedAt: s.timestamp(),
		Totals:           domain.CreditUsageTotals{Credits: "0"},
		ByAgent:          []domain.AgentPeriodUsage{},
		ByProvider:       []domain.ProviderCreditUsage{},
		Events:           []domain.UsageEvent{},
	}

	where := "WHERE recorded_at >= ? AND recorded_at <= ?"
	args := []any{startAt, endAt}
	if targetAgent != "" {
		where += " AND agent_id = ?"
		args = append(args, targetAgent)
	}

	// Aggregate by (agent_id, provider) across the full date range using the indexed columns.
	aggRows, err := snapshot.QueryContext(ctx, `
SELECT agent_id, provider,
 COALESCE(SUM(micro_credits), 0),
 COALESCE(SUM(invocations), 0),
 COALESCE(SUM(input_tokens), 0),
 COALESCE(SUM(cached_input_tokens), 0),
 COALESCE(SUM(cache_write_tokens), 0),
 COALESCE(SUM(output_tokens), 0),
 COALESCE(SUM(reasoning_tokens), 0),
 COALESCE(SUM(total_tokens), 0),
 COALESCE(SUM(premium_requests_micro), 0),
 COALESCE(SUM(nano_aiu), 0),
 COALESCE(SUM(duration_ms), 0),
 COALESCE(MAX(recorded_at), 0)
FROM agent_usage_events `+where+`
GROUP BY agent_id, provider
`, args...)
	if err != nil {
		return result, err
	}
	defer aggRows.Close()

	byAgentMap := make(map[string]*domain.AgentPeriodUsage)
	for aggRows.Next() {
		var agentID, provider string
		var rowTotals domain.CreditUsageTotals
		var lastUsed int64
		if err := aggRows.Scan(
			&agentID, &provider,
			&rowTotals.MicroCredits, &rowTotals.Invocations,
			&rowTotals.InputTokens, &rowTotals.CachedInputTokens, &rowTotals.CacheWriteTokens,
			&rowTotals.OutputTokens, &rowTotals.ReasoningTokens, &rowTotals.TotalTokens,
			&rowTotals.PremiumRequestsMicro, &rowTotals.NanoAIU, &rowTotals.DurationMS,
			&lastUsed,
		); err != nil {
			return result, err
		}
		rowTotals.Normalize()
		result.Totals.Add(rowTotals)
		result.ByProvider = addProviderUsage(result.ByProvider, provider, rowTotals)

		entry := byAgentMap[agentID]
		if entry == nil {
			name := agentNames[agentID]
			if name == "" {
				name = agentID
			}
			entry = &domain.AgentPeriodUsage{
				AgentID:    agentID,
				AgentName:  name,
				Totals:     domain.CreditUsageTotals{Credits: "0"},
				ByProvider: []domain.ProviderCreditUsage{},
			}
			byAgentMap[agentID] = entry
		}
		entry.Totals.Add(rowTotals)
		entry.ByProvider = addProviderUsage(entry.ByProvider, provider, rowTotals)
		if lastUsed > entry.LastUsedAt {
			entry.LastUsedAt = lastUsed
		}
	}
	if err := aggRows.Err(); err != nil {
		return result, err
	}

	for _, entry := range byAgentMap {
		result.ByAgent = append(result.ByAgent, *entry)
	}
	slices.SortFunc(result.ByAgent, func(a, b domain.AgentPeriodUsage) int {
		if c := cmp.Compare(b.Totals.MicroCredits, a.Totals.MicroCredits); c != 0 {
			return c
		}
		if c := cmp.Compare(b.Totals.TotalTokens, a.Totals.TotalTokens); c != 0 {
			return c
		}
		return cmp.Compare(a.AgentID, b.AgentID)
	})

	// Fetch paginated individual usage events ordered newest-first.
	eventWhere := where
	eventArgs := append([]any(nil), args...)
	if cursor != "" {
		eventWhere += " AND (recorded_at < ? OR (recorded_at = ? AND sequence < ?))"
		eventArgs = append(eventArgs, cursorTime, cursorTime, cursorSeq)
	}
	eventArgs = append(eventArgs, limit+1)
	evRows, err := snapshot.QueryContext(ctx, `
SELECT sequence, recorded_at, data
FROM agent_usage_events `+eventWhere+`
ORDER BY recorded_at DESC, sequence DESC
LIMIT ?
`, eventArgs...)
	if err != nil {
		return result, err
	}
	defer evRows.Close()

	type seqEvent struct {
		seq        int64
		recordedAt int64
		event      domain.UsageEvent
	}
	var fetched []seqEvent
	for evRows.Next() {
		var item seqEvent
		var raw []byte
		if err := evRows.Scan(&item.seq, &item.recordedAt, &raw); err != nil {
			return result, err
		}
		if err := json.Unmarshal(raw, &item.event); err != nil {
			return result, err
		}
		item.event.Credits = domain.FormatMicroCredits(item.event.MicroCredits)
		fetched = append(fetched, item)
	}
	if err := evRows.Err(); err != nil {
		return result, err
	}
	if len(fetched) > limit {
		last := fetched[limit-1]
		result.NextCursor = fmt.Sprintf("%d:%d", last.recordedAt, last.seq)
		fetched = fetched[:limit]
	}
	for _, item := range fetched {
		result.Events = append(result.Events, item.event)
	}
	return result, nil
}
