package foundation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
)

type budgetAuditFault struct {
	fault *domain.Fault
	audit *domain.CreditBudgetAuditEvent
}

func (e *budgetAuditFault) Error() string {
	if e.fault != nil {
		return e.fault.Error()
	}
	return "credit budget operation failed"
}

func (e *budgetAuditFault) Unwrap() error { return e.fault }

func failBudgetAudit(fault error, ev domain.CreditBudgetAuditEvent) error {
	return &budgetAuditFault{fault: domain.AsFault(fault), audit: &ev}
}

func emptyAgentCreditBudget(agentID string) domain.AgentCreditBudget {
	b := domain.AgentCreditBudget{
		AgentID:  agentID,
		Revision: 1,
	}
	b.Normalize()
	return b
}

func loadAgentBudgetRow(ctx context.Context, q queryer, agentID string) (domain.AgentCreditBudget, bool, error) {
	var raw []byte
	err := q.QueryRowContext(ctx, "SELECT data FROM agent_credit_budgets WHERE agent_id = ?", agentID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return emptyAgentCreditBudget(agentID), false, nil
	}
	if err != nil {
		return domain.AgentCreditBudget{}, false, err
	}
	var b domain.AgentCreditBudget
	if err := json.Unmarshal(raw, &b); err != nil {
		return domain.AgentCreditBudget{}, false, err
	}
	b.Normalize()
	return b, true, nil
}

func saveAgentBudgetRow(ctx context.Context, tx *sql.Tx, b domain.AgentCreditBudget) error {
	b.Normalize()
	data, err := encode(b)
	if err != nil {
		return err
	}
	var daily, weekly, monthly sql.NullInt64
	if b.DailyMicroCredits != nil {
		daily = sql.NullInt64{Int64: *b.DailyMicroCredits, Valid: true}
	}
	if b.WeeklyMicroCredits != nil {
		weekly = sql.NullInt64{Int64: *b.WeeklyMicroCredits, Valid: true}
	}
	if b.MonthlyMicroCredits != nil {
		monthly = sql.NullInt64{Int64: *b.MonthlyMicroCredits, Valid: true}
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO agent_credit_budgets(
 agent_id, revision, daily_micro_credits, weekly_micro_credits, monthly_micro_credits,
 updated_at, updated_by, reason, data
) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(agent_id) DO UPDATE SET
 revision = excluded.revision,
 daily_micro_credits = excluded.daily_micro_credits,
 weekly_micro_credits = excluded.weekly_micro_credits,
 monthly_micro_credits = excluded.monthly_micro_credits,
 updated_at = excluded.updated_at,
 updated_by = excluded.updated_by,
 reason = excluded.reason,
 data = excluded.data
`, b.AgentID, b.Revision, daily, weekly, monthly, b.UpdatedAt, b.UpdatedBy, b.Reason, data)
	return err
}

func (s *Store) insertBudgetAuditTx(ctx context.Context, tx *sql.Tx, ev domain.CreditBudgetAuditEvent) error {
	if ev.ID == "" {
		ev.ID = domain.NewID("baud")
	}
	if ev.CreatedAt <= 0 {
		ev.CreatedAt = s.timestamp()
	}
	ev.Normalize()
	data, err := encode(ev)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `
INSERT INTO agent_credit_budget_audit(
 id, agent_id, actor_id, event_type, operation_scope, invocation_id,
 reservation_id, exception_id, blocking_period, created_at, data
) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, ev.ID, ev.AgentID, ev.ActorID, ev.EventType, ev.OperationScope, ev.InvocationID,
		ev.ReservationID, ev.ExceptionID, ev.BlockingPeriod, ev.CreatedAt, data)
	if err != nil {
		return err
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return err
	}
	ev.Sequence = seq
	updated, err := encode(ev)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE agent_credit_budget_audit SET data = ? WHERE sequence = ?", updated, seq)
	return err
}

func mutateBudget[T any](ctx context.Context, s *Store, actor, action string, command domain.Command, request any, fn func(*sql.Tx, domain.Agent) (T, error)) (T, error) {
	var zero T
	if !domain.ValidOperation(command.OperationID) {
		return zero, domain.Fail(domain.Invalid, "a valid operation_id is required")
	}
	requestBytes, err := encode(struct {
		Action string `json:"action"`
		Input  any    `json:"input"`
	}{action, request})
	if err != nil {
		return zero, err
	}
	fingerprint := domain.Hash(string(requestBytes))
	tx, finish, err := s.beginWrite(ctx)
	if err != nil {
		return zero, err
	}
	defer finish()
	var previousHash string
	var previous []byte
	err = tx.QueryRowContext(ctx, "SELECT fingerprint, result FROM operations WHERE actor_id = ? AND operation_id = ?", actor, command.OperationID).Scan(&previousHash, &previous)
	if err == nil {
		if previousHash != fingerprint {
			return zero, domain.Fail(domain.Conflict, "operation_id was already used for a different request")
		}
		if len(actor) > 6 && actor[:6] == "agent_" {
			if _, err := s.actor(ctx, tx, actor); err != nil {
				return zero, err
			}
		}
		return replayResult[T](ctx, tx, actor, previous, s.timestamp())
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return zero, err
	}
	if _, err = tx.ExecContext(ctx, "SAVEPOINT mutation"); err != nil {
		return zero, err
	}
	a, actorErr := s.actor(ctx, tx, actor)
	var result T
	var applyErr error
	if actorErr != nil {
		applyErr = actorErr
	} else {
		result, applyErr = fn(tx, a)
	}
	if applyErr != nil {
		var auditFault *budgetAuditFault
		var fault *domain.Fault
		if errors.As(applyErr, &auditFault) && auditFault != nil && auditFault.fault != nil {
			fault = auditFault.fault
		} else if !errors.As(applyErr, &fault) {
			return zero, applyErr
		}
		if _, err := tx.ExecContext(ctx, "ROLLBACK TO mutation"); err != nil {
			return zero, errors.Join(fault, err)
		}
		if auditFault != nil && auditFault.audit != nil {
			if err := s.insertBudgetAuditTx(ctx, tx, *auditFault.audit); err != nil {
				return zero, errors.Join(fault, err)
			}
		}
		if err := s.audit(ctx, tx, actor, action, string(fault.Code)); err != nil {
			return zero, errors.Join(fault, err)
		}
		if err := s.commit(ctx, tx); err != nil {
			return zero, errors.Join(fault, err)
		}
		return zero, fault
	}
	response, err := resultReceipt(result)
	if err != nil {
		return zero, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO operations(actor_id, operation_id, fingerprint, result) VALUES(?, ?, ?, ?)", actor, command.OperationID, fingerprint, response); err != nil {
		return zero, err
	}
	if err = s.audit(ctx, tx, actor, action, "accepted"); err != nil {
		return zero, err
	}
	if err = s.commit(ctx, tx); err != nil {
		return zero, err
	}
	return result, nil
}

func computeAgentBudgetStatus(ctx context.Context, q queryer, agentID string, now int64) (domain.AgentCreditBudgetStatus, error) {
	budget, _, err := loadAgentBudgetRow(ctx, q, agentID)
	if err != nil {
		return domain.AgentCreditBudgetStatus{}, err
	}
	periods := make([]domain.PeriodCreditBalance, 0, len(domain.BudgetPeriods))
	var earliestStart int64 = math.MaxInt64
	for _, period := range domain.BudgetPeriods {
		key, windowStart, resetAt, err := domain.BudgetPeriodWindow(period, now)
		if err != nil {
			return domain.AgentCreditBudgetStatus{}, err
		}
		if windowStart < earliestStart {
			earliestStart = windowStart
		}
		bal := domain.PeriodCreditBalance{
			Period:            period,
			PeriodKey:         key,
			WindowStartAt:     windowStart,
			ResetAt:           resetAt,
			LimitMicroCredits: budget.LimitForPeriod(period),
			ByProvider:        []domain.ProviderCreditUsage{},
		}
		// Authoritative usage comes strictly from agent_usage_events, never
		// resettable agent_usage_state. Late reports settling a prior reservation
		// attribute to the reservation's reserved_at timestamp so an elapsed
		// period's late settlement never consumes a newly reset period's budget.
		// Non-authoritative display estimates attached to a still-active or
		// uncertain bounded reservation do not double-count on top of the retained
		// reserved bound; the reservation remains held until authoritative
		// settlement replaces it.
		aggRows, err := q.QueryContext(ctx, `
SELECT e.provider,
 COALESCE(SUM(e.micro_credits), 0),
 COALESCE(SUM(e.invocations), 0),
 COALESCE(SUM(e.input_tokens), 0),
 COALESCE(SUM(e.cached_input_tokens), 0),
 COALESCE(SUM(e.cache_write_tokens), 0),
 COALESCE(SUM(e.output_tokens), 0),
 COALESCE(SUM(e.reasoning_tokens), 0),
 COALESCE(SUM(e.total_tokens), 0),
 COALESCE(SUM(e.premium_requests_micro), 0),
 COALESCE(SUM(e.nano_aiu), 0),
 COALESCE(SUM(e.duration_ms), 0)
FROM agent_usage_events e
LEFT JOIN agent_credit_reservations r
 ON r.agent_id = e.agent_id AND r.invocation_id = e.invocation_id
WHERE e.agent_id = ?
 AND (r.id IS NULL OR r.status NOT IN ('active', 'uncertain') OR r.bounded = 0)
 AND COALESCE(r.reserved_at, e.recorded_at) >= ?
 AND COALESCE(r.reserved_at, e.recorded_at) < ?
GROUP BY e.provider
`, agentID, windowStart, resetAt)
		if err != nil {
			return domain.AgentCreditBudgetStatus{}, err
		}
		var usedTotal int64
		for aggRows.Next() {
			var provider string
			var rowTotals domain.CreditUsageTotals
			if err := aggRows.Scan(
				&provider,
				&rowTotals.MicroCredits, &rowTotals.Invocations,
				&rowTotals.InputTokens, &rowTotals.CachedInputTokens, &rowTotals.CacheWriteTokens,
				&rowTotals.OutputTokens, &rowTotals.ReasoningTokens, &rowTotals.TotalTokens,
				&rowTotals.PremiumRequestsMicro, &rowTotals.NanoAIU, &rowTotals.DurationMS,
			); err != nil {
				aggRows.Close()
				return domain.AgentCreditBudgetStatus{}, err
			}
			rowTotals.Normalize()
			sum, ok := domain.SafeAddInt64(usedTotal, rowTotals.MicroCredits)
			if !ok {
				sum = math.MaxInt64
			}
			usedTotal = sum
			bal.ByProvider = addProviderUsage(bal.ByProvider, provider, rowTotals)
		}
		if err := errors.Join(aggRows.Err(), aggRows.Close()); err != nil {
			return domain.AgentCreditBudgetStatus{}, err
		}
		bal.UsedMicroCredits = usedTotal

		var reservedTotal int64
		if err := q.QueryRowContext(ctx, `
SELECT COALESCE(SUM(reserved_micro_credits), 0)
FROM agent_credit_reservations
WHERE agent_id = ?
 AND status IN ('active', 'uncertain')
 AND reserved_at >= ?
 AND reserved_at < ?
`, agentID, windowStart, resetAt).Scan(&reservedTotal); err != nil {
			return domain.AgentCreditBudgetStatus{}, err
		}
		bal.ReservedMicroCredits = reservedTotal
		bal.Normalize()
		periods = append(periods, bal)
	}

	resRows, err := q.QueryContext(ctx, `
SELECT data FROM agent_credit_reservations
WHERE agent_id = ?
 AND status IN ('active', 'uncertain')
 AND reserved_at >= ?
ORDER BY reserved_at ASC, id ASC
`, agentID, earliestStart)
	if err != nil {
		return domain.AgentCreditBudgetStatus{}, err
	}
	reservations, err := scanJSON[domain.CreditReservation](resRows)
	if err != nil {
		return domain.AgentCreditBudgetStatus{}, err
	}
	for i := range reservations {
		reservations[i].Normalize()
	}

	excRows, err := q.QueryContext(ctx, `
SELECT data FROM agent_credit_exceptions
WHERE agent_id = ?
 AND status = 'active'
 AND expires_at > ?
ORDER BY expires_at ASC, id ASC
`, agentID, now)
	if err != nil {
		return domain.AgentCreditBudgetStatus{}, err
	}
	exceptions, err := scanJSON[domain.CreditBudgetException](excRows)
	if err != nil {
		return domain.AgentCreditBudgetStatus{}, err
	}
	for i := range exceptions {
		exceptions[i].Normalize()
	}

	return domain.AgentCreditBudgetStatus{
		AgentID:            agentID,
		ObservedAt:         now,
		Timezone:           domain.BudgetTimezoneUTC,
		Budget:             budget,
		HasActiveCap:       budget.HasActiveCap(),
		Periods:            periods,
		ActiveReservations: reservations,
		ActiveExceptions:   exceptions,
	}, nil
}

func (s *Store) AgentCreditBudget(ctx context.Context, actor, target string) (result domain.AgentCreditBudgetStatus, err error) {
	snapshot, err := s.readSnapshot(ctx)
	if err != nil {
		return result, err
	}
	defer func() { err = errors.Join(err, snapshot.Close()) }()
	a, err := s.actor(ctx, snapshot, actor)
	if err != nil {
		return result, err
	}
	if !a.Founder && a.ID != target {
		return result, domain.Fail(domain.Denied, "only Founder or the agent itself may inspect its credit budget")
	}
	if _, err := get[domain.Agent](ctx, snapshot, "agents", target); err != nil {
		return result, err
	}
	return computeAgentBudgetStatus(ctx, snapshot, target, s.timestamp())
}

func (s *Store) SetAgentCreditBudget(ctx context.Context, actor, target string, req domain.CreditBudgetSetRequest) (domain.AgentCreditBudgetStatus, error) {
	return mutateBudget(ctx, s, actor, "agent.budget-set:"+target, req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.AgentCreditBudgetStatus, error) {
		var out domain.AgentCreditBudgetStatus
		if _, err := get[domain.Agent](ctx, tx, "agents", target); err != nil {
			return out, err
		}
		if !a.Founder {
			return out, failBudgetAudit(
				domain.Fail(domain.Denied, "only Founder may configure agent credit budgets"),
				domain.CreditBudgetAuditEvent{
					AgentID:             target,
					ActorID:             a.ID,
					EventType:           domain.BudgetAuditBudgetSetDenied,
					DailyMicroCredits:   domain.CloneInt64Ptr(req.DailyMicroCredits),
					WeeklyMicroCredits:  domain.CloneInt64Ptr(req.WeeklyMicroCredits),
					MonthlyMicroCredits: domain.CloneInt64Ptr(req.MonthlyMicroCredits),
					Reason:              req.Reason,
					CreatedAt:           s.timestamp(),
				},
			)
		}
		if err := domain.ValidateCreditBudgetSet(req); err != nil {
			return out, err
		}
		current, _, err := loadAgentBudgetRow(ctx, tx, target)
		if err != nil {
			return out, err
		}
		if err := expect(current.Revision, req.ExpectedRevision); err != nil {
			return out, err
		}
		now := s.timestamp()
		next := domain.AgentCreditBudget{
			AgentID:             target,
			Revision:            current.Revision + 1,
			DailyMicroCredits:   domain.CloneInt64Ptr(req.DailyMicroCredits),
			WeeklyMicroCredits:  domain.CloneInt64Ptr(req.WeeklyMicroCredits),
			MonthlyMicroCredits: domain.CloneInt64Ptr(req.MonthlyMicroCredits),
			UpdatedAt:           now,
			UpdatedBy:           a.ID,
			Reason:              req.Reason,
		}
		next.Normalize()
		if err := saveAgentBudgetRow(ctx, tx, next); err != nil {
			return out, err
		}
		if err := s.history(ctx, tx, "budget:"+target, a.ID, "budget-set", next, req.Reason); err != nil {
			return out, err
		}
		if err := s.insertBudgetAuditTx(ctx, tx, domain.CreditBudgetAuditEvent{
			AgentID:             target,
			ActorID:             a.ID,
			EventType:           domain.BudgetAuditBudgetSet,
			DailyMicroCredits:   domain.CloneInt64Ptr(next.DailyMicroCredits),
			WeeklyMicroCredits:  domain.CloneInt64Ptr(next.WeeklyMicroCredits),
			MonthlyMicroCredits: domain.CloneInt64Ptr(next.MonthlyMicroCredits),
			Reason:              req.Reason,
			CreatedAt:           now,
		}); err != nil {
			return out, err
		}
		if err := s.event(ctx, tx, "agent-budget", target, "", ""); err != nil {
			return out, err
		}
		if err := s.queueBudgetUpdateTx(ctx, tx, target); err != nil {
			return out, err
		}
		return computeAgentBudgetStatus(ctx, tx, target, now)
	})
}

func (s *Store) GrantCreditBudgetException(ctx context.Context, actor, target string, req domain.CreditBudgetExceptionRequest) (domain.CreditBudgetException, error) {
	return mutateBudget(ctx, s, actor, "agent.budget-exception-grant:"+target, req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.CreditBudgetException, error) {
		var out domain.CreditBudgetException
		if _, err := get[domain.Agent](ctx, tx, "agents", target); err != nil {
			return out, err
		}
		now := s.timestamp()
		if !a.Founder {
			return out, failBudgetAudit(
				domain.Fail(domain.Denied, "only Founder may grant credit budget exceptions"),
				domain.CreditBudgetAuditEvent{
					AgentID:           target,
					ActorID:           a.ID,
					EventType:         domain.BudgetAuditExceptionDenied,
					OperationScope:    req.OperationScope,
					Periods:           slices.Clone(req.AffectedPeriods),
					ExtraMicroCredits: domain.Int64Ptr(req.ExtraMicroCredits),
					ExpiresAt:         req.ExpiresAt,
					Reason:            req.Reason,
					CreatedAt:         now,
				},
			)
		}
		if err := domain.ValidateCreditBudgetExceptionRequest(req, now); err != nil {
			return out, err
		}
		periods, err := domain.NormalizeBudgetPeriods(req.AffectedPeriods)
		if err != nil {
			return out, err
		}
		exc := domain.CreditBudgetException{
			ID:                domain.NewID("bexc"),
			AgentID:           target,
			OperationScope:    req.OperationScope,
			AffectedPeriods:   periods,
			ExtraMicroCredits: req.ExtraMicroCredits,
			Reason:            req.Reason,
			Status:            domain.ExceptionStatusActive,
			GrantedBy:         a.ID,
			GrantedAt:         now,
			ExpiresAt:         req.ExpiresAt,
		}
		exc.Normalize()
		data, err := encode(exc)
		if err != nil {
			return out, err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO agent_credit_exceptions(
 id, agent_id, operation_scope, status, extra_micro_credits,
 granted_by, granted_at, expires_at, reservation_id, data
) VALUES(?, ?, ?, ?, ?, ?, ?, ?, '', ?)
`, exc.ID, exc.AgentID, exc.OperationScope, exc.Status, exc.ExtraMicroCredits,
			exc.GrantedBy, exc.GrantedAt, exc.ExpiresAt, data); err != nil {
			return out, err
		}
		if err := s.insertBudgetAuditTx(ctx, tx, domain.CreditBudgetAuditEvent{
			AgentID:           target,
			ActorID:           a.ID,
			EventType:         domain.BudgetAuditExceptionGranted,
			OperationScope:    exc.OperationScope,
			ExceptionID:       exc.ID,
			Periods:           slices.Clone(exc.AffectedPeriods),
			ExtraMicroCredits: domain.Int64Ptr(exc.ExtraMicroCredits),
			ExpiresAt:         exc.ExpiresAt,
			Reason:            exc.Reason,
			CreatedAt:         now,
		}); err != nil {
			return out, err
		}
		if err := s.event(ctx, tx, "agent-budget", target, "", ""); err != nil {
			return out, err
		}
		if err := s.queueBudgetUpdateTx(ctx, tx, target); err != nil {
			return out, err
		}
		return exc, nil
	})
}

func (s *Store) RevokeCreditBudgetException(ctx context.Context, actor, target string, req domain.CreditBudgetExceptionRevokeRequest) (domain.CreditBudgetException, error) {
	return mutateBudget(ctx, s, actor, "agent.budget-exception-revoke:"+target, req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.CreditBudgetException, error) {
		var out domain.CreditBudgetException
		if err := domain.ValidateCreditBudgetExceptionRevoke(req); err != nil {
			return out, err
		}
		if _, err := get[domain.Agent](ctx, tx, "agents", target); err != nil {
			return out, err
		}
		now := s.timestamp()
		if !a.Founder {
			return out, failBudgetAudit(
				domain.Fail(domain.Denied, "only Founder may revoke credit budget exceptions"),
				domain.CreditBudgetAuditEvent{
					AgentID:     target,
					ActorID:     a.ID,
					EventType:   domain.BudgetAuditExceptionDenied,
					ExceptionID: req.ExceptionID,
					Reason:      req.Reason,
					CreatedAt:   now,
				},
			)
		}
		exc, err := get[domain.CreditBudgetException](ctx, tx, "agent_credit_exceptions", req.ExceptionID)
		if err != nil {
			return out, err
		}
		if exc.AgentID != target {
			return out, domain.Fail(domain.NotFound, "credit budget exception not found for target agent")
		}
		if exc.Status == domain.ExceptionStatusConsumed {
			return out, domain.Fail(domain.Conflict, "credit budget exception was already consumed")
		}
		if exc.Status == domain.ExceptionStatusRevoked {
			return out, domain.Fail(domain.Conflict, "credit budget exception was already revoked")
		}
		exc.Status = domain.ExceptionStatusRevoked
		exc.RevokedBy = a.ID
		exc.RevokedAt = now
		exc.RevokeReason = req.Reason
		exc.Normalize()
		data, err := encode(exc)
		if err != nil {
			return out, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE agent_credit_exceptions SET status = ?, data = ? WHERE id = ?", exc.Status, data, exc.ID); err != nil {
			return out, err
		}
		if err := s.insertBudgetAuditTx(ctx, tx, domain.CreditBudgetAuditEvent{
			AgentID:           target,
			ActorID:           a.ID,
			EventType:         domain.BudgetAuditExceptionRevoked,
			OperationScope:    exc.OperationScope,
			ExceptionID:       exc.ID,
			Periods:           slices.Clone(exc.AffectedPeriods),
			ExtraMicroCredits: domain.Int64Ptr(exc.ExtraMicroCredits),
			Reason:            req.Reason,
			CreatedAt:         now,
		}); err != nil {
			return out, err
		}
		if err := s.event(ctx, tx, "agent-budget", target, "", ""); err != nil {
			return out, err
		}
		if err := s.queueBudgetUpdateTx(ctx, tx, target); err != nil {
			return out, err
		}
		return exc, nil
	})
}

func (s *Store) queueBudgetUpdateTx(ctx context.Context, tx *sql.Tx, agentID string) error {
	data, err := encode(struct {
		AgentID string `json:"agent_id"`
	}{AgentID: agentID})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO update_changes(source_table,source_id,after_data) VALUES('agent-budget',?,?)", agentID, data)
	return err
}

func sameReservationRequest(existing domain.CreditReservation, req domain.CreditReservationRequest, bounded bool, requestedMicro int64) bool {
	if existing.InvocationID != req.InvocationID ||
		existing.OperationScope != req.OperationScope ||
		existing.TaskID != req.TaskID ||
		existing.RunID != req.RunID ||
		existing.Phase != req.Phase ||
		existing.Provider != req.Provider ||
		existing.Model != req.Model ||
		existing.Bounded != bounded ||
		existing.ReservedMicroCredits != requestedMicro {
		return false
	}
	if req.ExceptionID != "" && existing.ExceptionID != req.ExceptionID {
		return false
	}
	return true
}

func evaluateActiveCaps(periods []domain.PeriodCreditBalance, requestedMicro int64, exc *domain.CreditBudgetException) []domain.PeriodCreditBalance {
	var blocked []domain.PeriodCreditBalance
	for _, p := range periods {
		if p.LimitMicroCredits == nil {
			continue
		}
		remaining := int64(0)
		if p.RemainingMicroCredits != nil {
			remaining = *p.RemainingMicroCredits
		}
		extra := int64(0)
		if exc != nil && slices.Contains(exc.AffectedPeriods, p.Period) {
			extra = exc.ExtraMicroCredits
		}
		available, ok := domain.SafeAddInt64(remaining, extra)
		if !ok {
			available = math.MaxInt64
		}
		if requestedMicro > available {
			blocked = append(blocked, p)
		}
	}
	return blocked
}

func tightestBlockedPeriod(blocked []domain.PeriodCreditBalance) domain.PeriodCreditBalance {
	best := blocked[0]
	bestRem := int64(math.MaxInt64)
	if best.RemainingMicroCredits != nil {
		bestRem = *best.RemainingMicroCredits
	}
	for _, p := range blocked[1:] {
		rem := int64(math.MaxInt64)
		if p.RemainingMicroCredits != nil {
			rem = *p.RemainingMicroCredits
		}
		if rem < bestRem {
			best = p
			bestRem = rem
		}
	}
	return best
}

func formatBlockedPeriodsMessage(prefix string, blocked []domain.PeriodCreditBalance, requested *int64, scope string) string {
	parts := make([]string, 0, len(blocked))
	for _, p := range blocked {
		rem := int64(0)
		if p.RemainingMicroCredits != nil {
			rem = *p.RemainingMicroCredits
		}
		parts = append(parts, fmt.Sprintf("%s (remaining %s credits / %d micro-credits)", p.Period, domain.FormatMicroCredits(rem), rem))
	}
	msg := prefix + ": " + strings.Join(parts, "; ")
	if requested != nil {
		msg += fmt.Sprintf("; requested %s credits / %d micro-credits", domain.FormatMicroCredits(*requested), *requested)
	}
	if scope != "" {
		msg += "; operation_scope=" + scope
	}
	return msg
}

func (s *Store) ReserveAgentCredits(ctx context.Context, actor, target string, req domain.CreditReservationRequest) (domain.CreditReservationOutcome, error) {
	return mutateBudget(ctx, s, actor, "agent.budget-reserve:"+target, req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.CreditReservationOutcome, error) {
		var out domain.CreditReservationOutcome
		if err := domain.ValidateCreditReservationRequest(req); err != nil {
			return out, err
		}
		if a.ID != target {
			return out, domain.Fail(domain.Denied, "agents may only reserve credit allowance for themselves")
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
			return out, domain.Fail(domain.Denied, "credit reservation requires this computer's current enrolled identity")
		}

		bounded := req.Provider == "local" || req.Bounded
		requestedMicro := int64(0)
		if req.Provider != "local" && req.Bounded && req.MaxMicroCredits != nil {
			requestedMicro = *req.MaxMicroCredits
		}
		now := s.timestamp()

		var existingRaw []byte
		err = tx.QueryRowContext(ctx, "SELECT data FROM agent_credit_reservations WHERE agent_id = ? AND invocation_id = ?", a.ID, req.InvocationID).Scan(&existingRaw)
		if err == nil {
			var existing domain.CreditReservation
			if err := json.Unmarshal(existingRaw, &existing); err != nil {
				return out, err
			}
			if !sameReservationRequest(existing, req, bounded, requestedMicro) {
				return out, domain.Fail(domain.Conflict, "credit reservation already exists for this invocation with different parameters")
			}
			existing.Normalize()
			status, err := computeAgentBudgetStatus(ctx, tx, a.ID, now)
			if err != nil {
				return out, err
			}
			return domain.CreditReservationOutcome{Reservation: existing, Budget: status}, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return out, err
		}

		status, err := computeAgentBudgetStatus(ctx, tx, a.ID, now)
		if err != nil {
			return out, err
		}

		var selectedException *domain.CreditBudgetException
		if req.ExceptionID != "" {
			exc, excErr := get[domain.CreditBudgetException](ctx, tx, "agent_credit_exceptions", req.ExceptionID)
			if excErr != nil {
				if domain.AsFault(excErr).Code == domain.NotFound {
					return out, failBudgetAudit(
						domain.Fail(domain.NotFound, "credit budget exception not found"),
						domain.CreditBudgetAuditEvent{
							AgentID:               a.ID,
							ActorID:               a.ID,
							EventType:             domain.BudgetAuditExceptionRejected,
							OperationScope:        req.OperationScope,
							InvocationID:          req.InvocationID,
							ExceptionID:           req.ExceptionID,
							Provider:              req.Provider,
							RequestedMicroCredits: domain.Int64Ptr(requestedMicro),
							Reason:                "exception not found",
							CreatedAt:             now,
						},
					)
				}
				return out, excErr
			}
			rejectExc := func(code domain.Code, msg string) (domain.CreditReservationOutcome, error) {
				return out, failBudgetAudit(
					domain.Fail(code, msg),
					domain.CreditBudgetAuditEvent{
						AgentID:               a.ID,
						ActorID:               a.ID,
						EventType:             domain.BudgetAuditExceptionRejected,
						OperationScope:        req.OperationScope,
						InvocationID:          req.InvocationID,
						ExceptionID:           exc.ID,
						Provider:              req.Provider,
						Periods:               slices.Clone(exc.AffectedPeriods),
						RequestedMicroCredits: domain.Int64Ptr(requestedMicro),
						ExtraMicroCredits:     domain.Int64Ptr(exc.ExtraMicroCredits),
						ExpiresAt:             exc.ExpiresAt,
						Reason:                msg,
						CreatedAt:             now,
					},
				)
			}
			if exc.AgentID != a.ID {
				return rejectExc(domain.Denied, "credit budget exception belongs to a different agent")
			}
			if exc.OperationScope != req.OperationScope {
				return rejectExc(domain.Denied, "credit budget exception does not match operation scope "+req.OperationScope)
			}
			if exc.Status == domain.ExceptionStatusConsumed {
				return rejectExc(domain.Conflict, "credit budget exception was already consumed and cannot be replayed")
			}
			if exc.Status == domain.ExceptionStatusRevoked {
				return rejectExc(domain.Conflict, "credit budget exception was revoked")
			}
			if exc.ExpiresAt <= now {
				return rejectExc(domain.Prerequisite, "credit budget exception has expired")
			}
			selectedException = &exc
		}

		// Under any active cap, a billable invocation whose upper bound cannot be
		// bounded must block before spending.
		if status.HasActiveCap && req.Provider != "local" && !bounded {
			var capped []domain.PeriodCreditBalance
			for _, p := range status.Periods {
				if p.LimitMicroCredits != nil {
					capped = append(capped, p)
				}
			}
			tightest := tightestBlockedPeriod(capped)
			blockingPeriods := make([]string, len(capped))
			for i, p := range capped {
				blockingPeriods[i] = p.Period
			}
			rem := int64(0)
			if tightest.RemainingMicroCredits != nil {
				rem = *tightest.RemainingMicroCredits
			}
			reason := req.Reason
			if reason == "" {
				reason = "cost cannot be bounded for billable provider under active credit cap"
			}
			msg := formatBlockedPeriodsMessage("cannot bound cost for billable provider "+req.Provider+" under active credit budget", capped, nil, req.OperationScope)
			return out, failBudgetAudit(
				domain.Fail(domain.Prerequisite, msg),
				domain.CreditBudgetAuditEvent{
					AgentID:               a.ID,
					ActorID:               a.ID,
					EventType:             domain.BudgetAuditReservationBlocked,
					OperationScope:        req.OperationScope,
					InvocationID:          req.InvocationID,
					ExceptionID:           req.ExceptionID,
					Provider:              req.Provider,
					BlockingPeriod:        tightest.Period,
					BlockingPeriods:       blockingPeriods,
					RemainingMicroCredits: domain.Int64Ptr(rem),
					Reason:                reason,
					CreatedAt:             now,
				},
			)
		}

		if status.HasActiveCap && req.Provider != "local" {
			var blocked []domain.PeriodCreditBalance
			if selectedException != nil {
				blocked = evaluateActiveCaps(status.Periods, requestedMicro, selectedException)
			} else {
				blocked = evaluateActiveCaps(status.Periods, requestedMicro, nil)
				if len(blocked) > 0 {
					rows, err := tx.QueryContext(ctx, `
SELECT data FROM agent_credit_exceptions
WHERE agent_id = ? AND operation_scope = ? AND status = 'active' AND expires_at > ?
ORDER BY expires_at ASC, id ASC
`, a.ID, req.OperationScope, now)
					if err != nil {
						return out, err
					}
					candidates, err := scanJSON[domain.CreditBudgetException](rows)
					if err != nil {
						return out, err
					}
					for i := range candidates {
						if len(evaluateActiveCaps(status.Periods, requestedMicro, &candidates[i])) == 0 {
							selectedException = &candidates[i]
							blocked = nil
							break
						}
					}
				}
			}
			if len(blocked) > 0 {
				tightest := tightestBlockedPeriod(blocked)
				blockingPeriods := make([]string, len(blocked))
				for i, p := range blocked {
					blockingPeriods[i] = p.Period
				}
				rem := int64(0)
				if tightest.RemainingMicroCredits != nil {
					rem = *tightest.RemainingMicroCredits
				}
				excID := ""
				if selectedException != nil {
					excID = selectedException.ID
				}
				msg := formatBlockedPeriodsMessage("credit budget exceeded", blocked, &requestedMicro, req.OperationScope)
				return out, failBudgetAudit(
					domain.Fail(domain.Prerequisite, msg),
					domain.CreditBudgetAuditEvent{
						AgentID:               a.ID,
						ActorID:               a.ID,
						EventType:             domain.BudgetAuditReservationBlocked,
						OperationScope:        req.OperationScope,
						InvocationID:          req.InvocationID,
						ExceptionID:           excID,
						Provider:              req.Provider,
						BlockingPeriod:        tightest.Period,
						BlockingPeriods:       blockingPeriods,
						RequestedMicroCredits: domain.Int64Ptr(requestedMicro),
						RemainingMicroCredits: domain.Int64Ptr(rem),
						Reason:                msg,
						CreatedAt:             now,
					},
				)
			}
		}

		res := domain.CreditReservation{
			ID:                   domain.NewID("cres"),
			AgentID:              a.ID,
			InvocationID:         req.InvocationID,
			OperationScope:       req.OperationScope,
			TaskID:               req.TaskID,
			RunID:                req.RunID,
			Phase:                req.Phase,
			Provider:             req.Provider,
			Model:                req.Model,
			Status:               domain.ReservationStatusActive,
			Bounded:              bounded,
			ReservedMicroCredits: requestedMicro,
			Reason:               req.Reason,
			ReservedAt:           now,
			UpdatedAt:            now,
		}
		if selectedException != nil {
			res.ExceptionID = selectedException.ID
			res.ExceptionPeriods = slices.Clone(selectedException.AffectedPeriods)
			res.ExceptionExtraMicroCredits = selectedException.ExtraMicroCredits

			selectedException.Status = domain.ExceptionStatusConsumed
			selectedException.ConsumedAt = now
			selectedException.ReservationID = res.ID
			selectedException.InvocationID = res.InvocationID
			selectedException.Normalize()
			excData, err := encode(*selectedException)
			if err != nil {
				return out, err
			}
			upd, err := tx.ExecContext(ctx, `
UPDATE agent_credit_exceptions
SET status = ?, reservation_id = ?, data = ?
WHERE id = ? AND status = 'active'
`, selectedException.Status, res.ID, excData, selectedException.ID)
			if err != nil {
				return out, err
			}
			if affected, _ := upd.RowsAffected(); affected != 1 {
				return out, domain.Fail(domain.Conflict, "credit budget exception was already consumed")
			}
			if err := s.insertBudgetAuditTx(ctx, tx, domain.CreditBudgetAuditEvent{
				AgentID:              a.ID,
				ActorID:              a.ID,
				EventType:            domain.BudgetAuditExceptionConsumed,
				OperationScope:       res.OperationScope,
				InvocationID:         res.InvocationID,
				ReservationID:        res.ID,
				ExceptionID:          selectedException.ID,
				Provider:             res.Provider,
				Periods:              slices.Clone(selectedException.AffectedPeriods),
				ReservedMicroCredits: domain.Int64Ptr(res.ReservedMicroCredits),
				ExtraMicroCredits:    domain.Int64Ptr(selectedException.ExtraMicroCredits),
				Reason:               selectedException.Reason,
				CreatedAt:            now,
			}); err != nil {
				return out, err
			}
		}
		res.Normalize()
		resData, err := encode(res)
		if err != nil {
			return out, err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO agent_credit_reservations(
 id, agent_id, invocation_id, operation_scope, status, bounded,
 reserved_micro_credits, settled_micro_credits, usage_event_id, exception_id,
 reserved_at, updated_at, data
) VALUES(?, ?, ?, ?, ?, ?, ?, 0, '', ?, ?, ?, ?)
`, res.ID, res.AgentID, res.InvocationID, res.OperationScope, res.Status, boolInt(res.Bounded),
			res.ReservedMicroCredits, res.ExceptionID, res.ReservedAt, res.UpdatedAt, resData); err != nil {
			return out, err
		}
		if err := s.insertBudgetAuditTx(ctx, tx, domain.CreditBudgetAuditEvent{
			AgentID:               a.ID,
			ActorID:               a.ID,
			EventType:             domain.BudgetAuditReservationCreated,
			OperationScope:        res.OperationScope,
			InvocationID:          res.InvocationID,
			ReservationID:         res.ID,
			ExceptionID:           res.ExceptionID,
			Provider:              res.Provider,
			RequestedMicroCredits: domain.Int64Ptr(requestedMicro),
			ReservedMicroCredits:  domain.Int64Ptr(res.ReservedMicroCredits),
			Reason:                res.Reason,
			CreatedAt:             now,
		}); err != nil {
			return out, err
		}
		if err := s.event(ctx, tx, "agent-budget", a.ID, res.TaskID, ""); err != nil {
			return out, err
		}
		updated, err := computeAgentBudgetStatus(ctx, tx, a.ID, now)
		if err != nil {
			return out, err
		}
		return domain.CreditReservationOutcome{Reservation: res, Budget: updated}, nil
	})
}

func (s *Store) UpdateCreditReservation(ctx context.Context, actor, target string, req domain.CreditReservationUpdateRequest) (domain.CreditReservation, error) {
	return mutateBudget(ctx, s, actor, "agent.budget-reservation-state:"+target, req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.CreditReservation, error) {
		var out domain.CreditReservation
		if err := domain.ValidateCreditReservationUpdate(req); err != nil {
			return out, err
		}
		if !a.Founder && a.ID != target {
			return out, domain.Fail(domain.Denied, "only Founder or the owning agent may update credit reservation state")
		}
		if a.ID == target && !a.Founder {
			binding := a.ID
			if ci, ok := ctx.Value(identityFenceKey{}).(domain.CertificateIdentity); ok {
				binding = ci.BindingID()
			}
			identity, err := get[domain.AgentIdentity](ctx, tx, "agent_identities", binding)
			if err != nil {
				return out, err
			}
			if identity.AgentID != a.ID || identity.Generation <= 0 || identity.State != "active" {
				return out, domain.Fail(domain.Denied, "credit reservation update requires this computer's current enrolled identity")
			}
		}
		res, err := get[domain.CreditReservation](ctx, tx, "agent_credit_reservations", req.ReservationID)
		if err != nil {
			return out, err
		}
		if res.AgentID != target {
			return out, domain.Fail(domain.NotFound, "credit reservation not found for target agent")
		}
		if req.InvocationID != "" && res.InvocationID != req.InvocationID {
			return out, domain.Fail(domain.Conflict, "credit reservation does not match invocation_id")
		}
		if res.Status == domain.ReservationStatusSettled {
			return out, domain.Fail(domain.Conflict, "settled credit reservation cannot change state")
		}
		if res.Status == req.Status {
			res.Normalize()
			return res, nil
		}
		if req.Status == domain.ReservationStatusReleased && res.Status != domain.ReservationStatusActive {
			return out, domain.Fail(domain.Conflict, "uncertain credit reservation cannot be released without settled usage")
		}
		if req.Status == domain.ReservationStatusUncertain && res.Status != domain.ReservationStatusActive {
			return out, domain.Fail(domain.Conflict, "released credit reservation cannot be marked uncertain")
		}
		now := s.timestamp()
		res.Status = req.Status
		res.Reason = req.Reason
		res.UpdatedAt = now
		res.Normalize()
		data, err := encode(res)
		if err != nil {
			return out, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE agent_credit_reservations SET status = ?, updated_at = ?, data = ? WHERE id = ?", res.Status, res.UpdatedAt, data, res.ID); err != nil {
			return out, err
		}
		eventType := domain.BudgetAuditReservationUncertain
		if res.Status == domain.ReservationStatusReleased {
			eventType = domain.BudgetAuditReservationReleased
		}
		if err := s.insertBudgetAuditTx(ctx, tx, domain.CreditBudgetAuditEvent{
			AgentID:              res.AgentID,
			ActorID:              a.ID,
			EventType:            eventType,
			OperationScope:       res.OperationScope,
			InvocationID:         res.InvocationID,
			ReservationID:        res.ID,
			ExceptionID:          res.ExceptionID,
			Provider:             res.Provider,
			ReservedMicroCredits: domain.Int64Ptr(res.ReservedMicroCredits),
			Reason:               req.Reason,
			CreatedAt:            now,
		}); err != nil {
			return out, err
		}
		if err := s.event(ctx, tx, "agent-budget", res.AgentID, res.TaskID, ""); err != nil {
			return out, err
		}
		return res, nil
	})
}

func (s *Store) settleCreditReservationTx(ctx context.Context, tx *sql.Tx, agentID string, event domain.UsageEvent, now int64) error {
	var raw []byte
	err := tx.QueryRowContext(ctx, "SELECT data FROM agent_credit_reservations WHERE agent_id = ? AND invocation_id = ?", agentID, event.InvocationID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		budget, found, budgetErr := loadAgentBudgetRow(ctx, tx, agentID)
		if budgetErr != nil {
			return budgetErr
		}
		if !found && !budget.HasActiveCap() && event.MicroCredits == 0 {
			return nil
		}
		if err := s.insertBudgetAuditTx(ctx, tx, domain.CreditBudgetAuditEvent{
			AgentID:            agentID,
			ActorID:            agentID,
			EventType:          domain.BudgetAuditUsageSettled,
			InvocationID:       event.InvocationID,
			Provider:           event.Provider,
			ActualMicroCredits: domain.Int64Ptr(event.MicroCredits),
			Reason:             "usage settled without prior reservation",
			CreatedAt:          now,
		}); err != nil {
			return err
		}
		return s.event(ctx, tx, "agent-budget", agentID, event.TaskID, "")
	}
	if err != nil {
		return err
	}
	var res domain.CreditReservation
	if err := json.Unmarshal(raw, &res); err != nil {
		return err
	}
	if res.Status == domain.ReservationStatusSettled {
		return nil
	}
	if !domain.AuthoritativeCreditSource(event.CreditSource, event.Provider) {
		if res.Status == domain.ReservationStatusActive {
			res.Status = domain.ReservationStatusUncertain
			res.Reason = "usage report is estimated or partial rather than authoritative final billing; retaining reserved bound"
			res.UpdatedAt = now
			res.Normalize()
			updated, err := encode(res)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
UPDATE agent_credit_reservations
SET status = ?, updated_at = ?, data = ?
WHERE id = ?
`, res.Status, res.UpdatedAt, updated, res.ID); err != nil {
				return err
			}
			if err := s.insertBudgetAuditTx(ctx, tx, domain.CreditBudgetAuditEvent{
				AgentID:              agentID,
				ActorID:              agentID,
				EventType:            domain.BudgetAuditReservationUncertain,
				OperationScope:       res.OperationScope,
				InvocationID:         event.InvocationID,
				ReservationID:        res.ID,
				ExceptionID:          res.ExceptionID,
				Provider:             event.Provider,
				ReservedMicroCredits: domain.Int64Ptr(res.ReservedMicroCredits),
				Reason:               res.Reason,
				CreatedAt:            now,
			}); err != nil {
				return err
			}
			return s.event(ctx, tx, "agent-budget", agentID, event.TaskID, "")
		}
		return nil
	}
	previousStatus := res.Status
	res.Status = domain.ReservationStatusSettled
	res.SettledMicroCredits = event.MicroCredits
	res.UsageEventID = event.ID
	res.UpdatedAt = now
	res.Normalize()
	updated, err := encode(res)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE agent_credit_reservations
SET status = ?, settled_micro_credits = ?, usage_event_id = ?, updated_at = ?, data = ?
WHERE id = ?
`, res.Status, res.SettledMicroCredits, res.UsageEventID, res.UpdatedAt, updated, res.ID); err != nil {
		return err
	}
	if err := s.insertBudgetAuditTx(ctx, tx, domain.CreditBudgetAuditEvent{
		AgentID:              agentID,
		ActorID:              agentID,
		EventType:            domain.BudgetAuditUsageSettled,
		OperationScope:       res.OperationScope,
		InvocationID:         event.InvocationID,
		ReservationID:        res.ID,
		ExceptionID:          res.ExceptionID,
		Provider:             event.Provider,
		ReservedMicroCredits: domain.Int64Ptr(res.ReservedMicroCredits),
		ActualMicroCredits:   domain.Int64Ptr(event.MicroCredits),
		Reason:               "reservation settled by authoritative recorded usage",
		CreatedAt:            now,
	}); err != nil {
		return err
	}
	if err := s.event(ctx, tx, "agent-budget", agentID, event.TaskID, ""); err != nil {
		return err
	}
	if previousStatus == domain.ReservationStatusUncertain {
		return s.queueBudgetUpdateTx(ctx, tx, agentID)
	}
	return nil
}

func (s *Store) QueryCreditBudgetAudit(ctx context.Context, actor, target, eventType, rawCursor string, limit int) (page domain.Page[domain.CreditBudgetAuditEvent], err error) {
	snapshot, err := s.readSnapshot(ctx)
	if err != nil {
		return page, err
	}
	defer func() { err = errors.Join(err, snapshot.Close()) }()
	reader, err := s.actor(ctx, snapshot, actor)
	if err != nil {
		return page, err
	}
	if !reader.Founder {
		return page, domain.Fail(domain.Denied, "only Founder may query credit budget audit history")
	}
	if _, err := get[domain.Agent](ctx, snapshot, "agents", target); err != nil {
		return page, err
	}
	if eventType != "" && !domain.ValidBudgetAuditEventType(eventType) {
		return page, domain.Fail(domain.Invalid, "unsupported credit budget audit event_type")
	}
	limit, err = limitSize(limit)
	if err != nil {
		return page, err
	}
	queryTag := "budget-audit:" + target + ":" + eventType
	lastRaw, err := readCursor(rawCursor, actor, queryTag)
	if err != nil {
		return page, err
	}
	var lastSeq int64
	if lastRaw != "" {
		lastSeq, err = strconv.ParseInt(lastRaw, 10, 64)
		if err != nil || lastSeq <= 0 {
			return page, domain.Fail(domain.Invalid, "invalid budget audit cursor")
		}
	}

	where := "WHERE agent_id = ?"
	args := []any{target}
	if eventType != "" {
		where += " AND event_type = ?"
		args = append(args, eventType)
	}
	if lastSeq > 0 {
		where += " AND sequence < ?"
		args = append(args, lastSeq)
	}
	args = append(args, limit+1)
	rows, err := snapshot.QueryContext(ctx, `
SELECT sequence, data FROM agent_credit_budget_audit `+where+`
ORDER BY sequence DESC
LIMIT ?
`, args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()

	items := []domain.CreditBudgetAuditEvent{}
	var seqs []int64
	for rows.Next() {
		var seq int64
		var raw []byte
		if err := rows.Scan(&seq, &raw); err != nil {
			return page, err
		}
		var ev domain.CreditBudgetAuditEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			return page, err
		}
		ev.Sequence = seq
		ev.Normalize()
		items = append(items, ev)
		seqs = append(seqs, seq)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if len(items) > limit {
		page.NextCursor = makeCursor(actor, queryTag, strconv.FormatInt(seqs[limit-1], 10))
		items = items[:limit]
	}
	page.Items = items
	return page, nil
}
