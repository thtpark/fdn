package foundation

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/thtpark/fdn/internal/domain"
)

// RequestWorkRecovery chooses a single action inside the original command's
// transaction. A lost acknowledgement cannot advance to a stronger action.
func (s *Store) RequestWorkRecovery(ctx context.Context, actor, id string, req domain.AgentResetRequest, sign func(domain.AgentRestartPermit) (string, error)) (domain.AgentOperation, error) {
	op, err := mutate(ctx, s, actor, "agent-operation.recover-work:"+id, req.Command, req, func(tx *sql.Tx, founder domain.Agent) (domain.AgentOperation, error) {
		var zero domain.AgentOperation
		if !founder.Founder {
			return zero, domain.Fail(domain.Denied, "only Founder may recover an agent")
		}
		if err := domain.ValidateAgentResetRequest(req); err != nil {
			return zero, err
		}
		target, err := activeIdentitySubject(ctx, tx, id)
		if err != nil {
			return zero, err
		}
		if target.Founder || target.Mode != "ai" {
			return zero, domain.Fail(domain.Prerequisite, "select an active worker in AI mode")
		}
		now := s.timestamp()
		rec, err := readRecovery(ctx, tx, target)
		if err != nil {
			return zero, err
		}
		auth, err := readAgentModeAuthority(ctx, tx, target.ID)
		if err != nil {
			return zero, err
		}
		if !rec.WorkRecovery || rec.Snapshot.ReceivedAt == 0 || rec.Snapshot.ReceivedAt <= target.ModeChangedAt ||
			rec.Mode != "ai" || rec.ModeRevision != auth.ModeRevision || rec.PauseRevision != auth.PauseRevision {
			return zero, domain.Fail(domain.Prerequisite, "wait for a recovery observation from a compatible worker in its current mode")
		}
		if err := rec.currentTasks(ctx, tx); err != nil {
			return zero, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT data FROM messages WHERE recipient_id=? AND state='pending'
          AND json_extract(data,'$.kind')='agent-operation' AND json_extract(data,'$.agent_operation.expires_at')>?`, id, now)
		if err != nil {
			return zero, err
		}
		messages, err := scanJSON[domain.Message](rows)
		if err != nil {
			return zero, err
		}
		pending := false
		for _, message := range messages {
			existing, err := agentOperationFromMessage(message)
			if err != nil {
				return zero, err
			}
			if existing.State == "checking" {
				pending = true
				break
			}
			projected, err := projectAgentOperation(ctx, tx, existing, now)
			if err != nil {
				return zero, err
			}
			if !domain.AgentOperationTerminal(projected.State) {
				pending = true
				break
			}
		}
		if pending || (rec.Pending != nil && rec.Pending.ExpiresAt > now && rec.Pending.TargetRevision == target.Revision) {
			return zero, domain.Fail(domain.Conflict, "inspect the existing agent control before requesting recovery")
		}
		busy, err := s.healthSessionActive(ctx, tx, id, now)
		if err != nil {
			return zero, err
		}
		if busy {
			return zero, domain.Fail(domain.Prerequisite, "a live session owns the worker")
		}
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE archived=0 AND json_extract(data,'$.active_run.agent_id')=?)`, id).Scan(&busy); err != nil {
			return zero, err
		}
		if busy {
			return zero, domain.Fail(domain.Prerequisite, "a task run is still assigned to this worker; reconcile it before recovery")
		}
		a, err := s.assessHealth(ctx, tx, target, now)
		if err != nil {
			return zero, err
		}
		d := a.diagnostics
		h := d.Health
		if h != nil && (h.Mode != "ai" || h.PendingReports != 0 || h.JournalID != "" && len(rec.Snapshot.Items) == 0 || healthWorking(h) || h.Phase == "session" && h.Blocker != "session-fence") {
			return zero, domain.Fail(domain.Prerequisite, "inspect the active work, report or session before recovery")
		}
		queue := func(kind, session, fence string) (domain.AgentOperation, error) {
			return s.createAgentOperation(ctx, tx, founder, id, kind, req.Reason, session, fence)
		}
		if d.Stale || rec.stale(now) {
			// A native restart has its own independent provisioned receiver,
			// signed permit, lease, pause and result checks. Only offer it for
			// a recently lost, last-known idle worker, never an unknown run.
			if d.Reason == "heartbeat-missing" && h != nil && h.Phase == "idle" && h.Blocker == "" &&
				h.ActionID == "" && len(rec.Snapshot.Items) == 0 && now-rec.Snapshot.ReceivedAt <= 5*domain.HealthReportSeconds &&
				now-d.ReceivedAt <= 5*domain.HealthReportSeconds && sign != nil {
				return s.queueNativeRestart(ctx, tx, founder, id, req, sign)
			}
			return zero, domain.Fail(domain.Prerequisite, "worker evidence is stale; inspect diagnostics or use the explicit native restart control")
		}
		if h == nil {
			return zero, domain.Fail(domain.Prerequisite, "wait for a current health report")
		}
		if h.Blocker == "session-fence" || d.Reason == "session-fence" {
			f, err := recentClosedFence(ctx, tx, founder.ID, id, rec.Generation, now)
			if err != nil {
				return zero, err
			}
			if f != nil {
				return queue("session-recovery", f.SessionID, f.Fingerprint)
			}
			// A refresh is the only safe step without an exact inspection.
			return queue("diagnostics", "", "")
		}
		if !slices.Contains([]string{"", "controller-error", "work-prerequisite", "provider-reply-invalid", "retry-wait"}, h.Blocker) ||
			slices.Contains([]string{"login-required", "credentials-rejected", "sign-in-required"}, h.Authentication) {
			return zero, domain.Fail(domain.Prerequisite, "resolve the reported prerequisite before recovery")
		}
		if len(rec.Snapshot.Items) > 0 {
			// Never guess between multiple independent decisions. In
			// particular an exhausted budget is not an ordinary recheck.
			if len(rec.Snapshot.Items) != 1 {
				return zero, domain.Fail(domain.Conflict, "multiple isolated operations need individual inspection")
			}
			item := rec.Snapshot.Items[0]
			if !item.CanRecheck && item.State != "blocked" {
				return zero, domain.Fail(domain.Prerequisite, "the existing retry deadline has not passed")
			}
			return queue("work-recovery", "", item.ID)
		}
		if d.Reason == "controller-error" || d.Reason == "reply-overdue" {
			return queue("idle-reset", "", domain.IdleResetFence(target))
		}
		// Healthy and unclassified conditions are inspection-only.
		return queue("diagnostics", "", "")
	})
	return s.agentOperationResponse(ctx, actor, op, err, false)
}

func recentClosedFence(ctx context.Context, tx *sql.Tx, requester, target string, generation, now int64) (*domain.SessionFenceObservation, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM messages WHERE recipient_id=? AND state='handled'
      AND json_extract(data,'$.agent_operation.kind')='diagnostics'
      AND json_extract(data,'$.agent_operation.requester_id')=?
      AND json_extract(data,'$.agent_operation.target_generation')=?
      AND json_extract(data,'$.agent_operation.expires_at')>?
      ORDER BY json_extract(data,'$.agent_operation.finished_at') DESC,id DESC LIMIT 1`, target, requester, generation, now).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	op, err := getAgentOperation(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	_, allowed, err := agentOperationParties(ctx, tx, op)
	if err != nil || !allowed || op.State != "refreshed" || op.Result == nil || op.Result.Observation == nil ||
		op.Result.CapturedAt < op.CreatedAt || now-op.Result.CapturedAt > domain.HealthReportSeconds {
		return nil, err
	}
	obs := op.Result.Observation
	f := obs.SessionFence
	if f == nil || obs.WorkSlot != "free" || f.RecoveryState != "recoverable" || !f.CleanupProven {
		return nil, nil
	}
	if _, err := agentOperationSession(ctx, tx, target, f.SessionID, now); err != nil {
		return nil, err
	}
	return f, nil
}
