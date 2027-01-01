package work

import (
	"context"
	"strings"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
)

func budgetOperationScope(ctx context.Context, launch Launch) string {
	key := requestedAction(ctx, launch)
	scope := ""
	switch {
	case key != "" && launch.Task != nil && launch.Phase != "":
		if strings.HasPrefix(key, launch.Phase+":") {
			scope = key
		} else {
			scope = launch.Phase + ":" + key
		}
	case key != "":
		scope = key
	case launch.Phase != "":
		scope = launch.Phase
	default:
		scope = "invocation"
	}
	if domain.ValidBudgetScope(scope) {
		return scope
	}
	prefix := launch.Phase
	if prefix == "" || !domain.ValidBudgetScope(prefix) {
		prefix = "invocation"
	}
	return prefix + ":" + domain.Hash(scope)[:32]
}

func (e *Engine) budgetAgentID(ctx context.Context) string {
	if e.Client == nil {
		return ""
	}
	if e.Client.Credential.AgentID != "" {
		return e.Client.Credential.AgentID
	}
	me, err := api.Call[domain.Agent](ctx, e.Client, "GET", "/v1/me", nil)
	if err != nil {
		return ""
	}
	return me.ID
}

func (e *Engine) invocationBound(ctx context.Context, inv provider.Invocation) provider.InvocationBound {
	if inv.Provider == "local" {
		return provider.InvocationBound{
			Bounded:         true,
			MaxMicroCredits: 0,
			Reason:          "local provider consumes zero credits",
		}
	}
	if bounder, ok := e.Executor.(provider.CostBounder); ok {
		return bounder.BoundInvocation(ctx, inv)
	}
	return provider.InvocationBound{
		Bounded: false,
		Reason:  inv.Provider + " provider does not enforce a hard per-invocation credit ceiling",
	}
}

func (e *Engine) reserveInvocationBudget(ctx context.Context, launch Launch, j *local.Journal, inv *provider.Invocation) error {
	if e.Client == nil {
		return nil
	}
	// Settle any pending locally queued usage reports first so unused reserved
	// margins from finished invocations are reconciled before reserving again.
	e.flushUsageReports(ctx)

	agentID := e.budgetAgentID(ctx)
	if agentID == "" {
		return domain.Fail(domain.Unavailable, "could not resolve enrolled agent identity for credit budget reservation")
	}
	bound := e.invocationBound(ctx, *inv)
	req := domain.CreditReservationRequest{
		Command:        domain.Command{OperationID: j.ID + ".reserve"},
		InvocationID:   j.ID,
		OperationScope: budgetOperationScope(ctx, launch),
		TaskID:         j.TaskID,
		RunID:          j.RunID,
		Phase:          normalizeUsagePhase(j.Kind),
		Provider:       j.Provider,
		Model:          j.Model,
		Bounded:        bound.Bounded,
		Reason:         bound.Reason,
	}
	if j.Provider == "local" {
		req.Bounded = true
		req.MaxMicroCredits = domain.Int64Ptr(0)
	} else if bound.Bounded {
		req.MaxMicroCredits = domain.Int64Ptr(bound.MaxMicroCredits)
	}
	outcome, err := api.Call[domain.CreditReservationOutcome](ctx, e.Client, "POST", api.Path("agents", agentID, "budget", "reservations"), req)
	if err != nil {
		if e.State != nil && (j.State == "prepared" || j.State == "claim-prepared" || j.State == "") {
			j.State = "abandoned"
			j.Problem = err.Error()
			_ = e.State.SaveJournal(context.WithoutCancel(ctx), *j)
		}
		if domain.AsFault(err).Code == domain.Prerequisite {
			_ = e.blockHealth(context.WithoutCancel(ctx), "work-prerequisite")
			if bound.Bounded {
				e.scheduleBudgetResetWake(ctx, agentID, bound.MaxMicroCredits)
			}
		}
		return err
	}
	j.ReservationID = outcome.Reservation.ID
	if outcome.Reservation.Bounded {
		inv.MaxMicroCredits = outcome.Reservation.ReservedMicroCredits
	}
	if e.State != nil {
		if err := e.State.SaveJournal(ctx, *j); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) updateInvocationReservation(ctx context.Context, j *local.Journal, status, reason string) {
	if e.Client == nil || j == nil || j.ReservationID == "" {
		return
	}
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	agentID := e.budgetAgentID(callCtx)
	if agentID == "" {
		return
	}
	req := domain.CreditReservationUpdateRequest{
		Command:       domain.Command{OperationID: j.ID + ".res." + status},
		ReservationID: j.ReservationID,
		InvocationID:  j.ID,
		Status:        status,
		Reason:        reason,
	}
	if _, err := api.Call[domain.CreditReservation](callCtx, e.Client, "POST", api.Path("agents", agentID, "budget", "reservation-state"), req); err != nil {
		if e.Log != nil && domain.AsFault(err).Code != domain.Conflict {
			e.Log.Warn("failed to update credit reservation state", "invocation", j.ID, "reservation", j.ReservationID, "status", status, "error", err)
		}
	}
}

func (e *Engine) markReservationUncertain(ctx context.Context, j *local.Journal, reason string) {
	e.updateInvocationReservation(ctx, j, domain.ReservationStatusUncertain, reason)
}

func (e *Engine) releaseUnusedReservation(ctx context.Context, j *local.Journal, reason string) {
	if j == nil || j.ReservationID == "" || j.PID != 0 || j.State == "invoking" || j.State == "uncertain" {
		return
	}
	e.updateInvocationReservation(ctx, j, domain.ReservationStatusReleased, reason)
}

func (e *Engine) scheduleBudgetResetWake(ctx context.Context, agentID string, requestedMicro int64) {
	if e.Client == nil || agentID == "" || requestedMicro <= 0 {
		return
	}
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	status, err := api.Call[domain.AgentCreditBudgetStatus](callCtx, e.Client, "GET", api.Path("agents", agentID, "budget"), nil)
	if err != nil || !status.HasActiveCap {
		return
	}
	var wakeAt int64
	for _, p := range status.Periods {
		if p.LimitMicroCredits == nil || p.RemainingMicroCredits == nil {
			continue
		}
		if *p.RemainingMicroCredits >= requestedMicro {
			continue
		}
		if *p.LimitMicroCredits < requestedMicro {
			// A period reset alone cannot satisfy a request exceeding the cap itself.
			return
		}
		if p.ResetAt > wakeAt {
			wakeAt = p.ResetAt
		}
	}
	if wakeAt > 0 {
		deferWorkUntil(ctx, time.Unix(wakeAt, 0))
	}
}
