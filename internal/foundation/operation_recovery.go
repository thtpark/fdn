package foundation

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
)

// A single bounded, private snapshot and at most one pending wake per agent.
// Never use a worker's observation time to extend server-side freshness.
const recoveryPrefix = "health.recovery-snapshot:"

type recoveryRecord struct {
	WorkRecovery          bool                             `json:"work_recovery,omitempty"`
	ObservedMode          string                           `json:"observed_mode,omitempty"`
	ObservedAgentRevision int64                            `json:"observed_agent_revision,omitempty"`
	ModeRevision          int64                            `json:"mode_revision,omitempty"`
	PauseRevision         int64                            `json:"pause_revision,omitempty"`
	Snapshot              domain.OperationRecoverySnapshot `json:"snapshot"`
	Generation            int64                            `json:"generation"`
	Pending               *recoveryWake                    `json:"pending,omitempty"`
}

type recoveryWake struct {
	Receipt        domain.OperationRecheckReceipt `json:"receipt"`
	TargetRevision int64                          `json:"target_revision"`
	Issuer         string                         `json:"issuer"`
	Generation     int64                          `json:"generation"`
	ExpiresAt      int64                          `json:"expires_at"`
}

func (r *recoveryRecord) recheckable(id string) bool {
	for _, item := range r.Snapshot.Items {
		if item.ID == id && item.CanRecheck {
			return true
		}
	}
	return false
}

func (r *recoveryRecord) stale(now int64) bool {
	return r.Snapshot.ReceivedAt <= 0 || now-r.Snapshot.ReceivedAt > domain.HealthReportSeconds
}

func (r *recoveryRecord) matchesAIAuthority(target domain.Agent, auth agentModeAuthority) bool {
	return r.WorkRecovery &&
		r.Snapshot.ReceivedAt > 0 &&
		r.Snapshot.ReceivedAt >= target.ModeChangedAt &&
		r.ObservedMode == "ai" &&
		r.ObservedAgentRevision >= 1 &&
		r.ObservedAgentRevision <= target.Revision &&
		r.ObservedAgentRevision >= auth.ModeRevision &&
		r.ObservedAgentRevision > auth.PauseRevision &&
		r.ModeRevision == auth.ModeRevision &&
		r.PauseRevision == auth.PauseRevision
}

// A worker may retain older evidence after its linked task closes. Keep it
// local to the record, but do not offer actions on closed or absent work.
func (r *recoveryRecord) currentTasks(ctx context.Context, tx queryer) error {
	ids := make([]string, 0, len(r.Snapshot.Items))
	for _, it := range r.Snapshot.Items {
		if it.TaskID != "" {
			ids = append(ids, it.TaskID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	data, err := encode(ids)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM tasks WHERE id IN (SELECT value FROM json_each(?))
        AND archived=0 AND status NOT IN (?,?,?)`, string(data), domain.Done, domain.WontDo, domain.CancelledStatus)
	if err != nil {
		return err
	}
	defer rows.Close()
	open := make(map[string]bool, len(ids))
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		open[id] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	r.Snapshot.Items = slices.DeleteFunc(slices.Clone(r.Snapshot.Items), func(v domain.OperationRecovery) bool {
		return v.TaskID != "" && !open[v.TaskID]
	})
	return nil
}

func readRecovery(ctx context.Context, tx queryer, a domain.Agent) (recoveryRecord, error) {
	gen, active, err := healthIdentity(ctx, tx, a)
	if err != nil {
		return recoveryRecord{}, err
	}
	if !active {
		return recoveryRecord{}, domain.Fail(domain.Denied, "inactive recovery identity")
	}
	record, err := healthSetting[recoveryRecord](ctx, tx, recoveryPrefix+a.ID)
	if err != nil {
		return recoveryRecord{}, err
	}
	if record.Generation != gen || record.Snapshot.AgentID != a.ID {
		record = recoveryRecord{Generation: gen, Snapshot: domain.OperationRecoverySnapshot{AgentID: a.ID, Items: []domain.OperationRecovery{}}}
	}
	return record, nil
}

func (s *Store) OperationRecovery(ctx context.Context, actor, target string) (domain.OperationRecoverySnapshot, error) {
	var empty domain.OperationRecoverySnapshot
	tx, err := s.readSnapshot(ctx)
	if err != nil {
		return empty, err
	}
	defer tx.Close()
	viewer, err := s.actor(ctx, tx, actor)
	if err != nil {
		return empty, err
	}
	if !viewer.Founder && viewer.ID != target {
		return empty, domain.Fail(domain.Denied, "operation recovery is private to the affected agent and Founder")
	}
	a, err := activeIdentitySubject(ctx, tx, target)
	if err != nil {
		return empty, err
	}
	r, err := readRecovery(ctx, tx, a)
	if err != nil {
		return empty, err
	}
	now := s.timestamp()
	if err := r.currentTasks(ctx, tx); err != nil {
		return empty, err
	}
	out := r.Snapshot
	out.Stale = r.stale(now)
	queued := r.Pending != nil && now < r.Pending.ExpiresAt && r.Pending.TargetRevision == a.Revision
	for i := range out.Items {
		item := &out.Items[i]
		item.WaitingCount = len(out.Items)
		item.CanRecheck = item.CanRecheck && !out.Stale && viewer.Founder && a.Mode == "ai" && !queued
		if queued && item.ID == r.Pending.Receipt.RecoveryID {
			item.NextAction = "Recheck queued. Waiting for the worker to inspect this operation."
		}
	}
	return out, nil
}

func validateRecoveryReport(in domain.OperationRecoveryReport, capable bool) error {
	if in.ObservedAt <= 0 || len(in.Items) > domain.MaxRecoveryItems || in.AcknowledgedID != "" && !domain.ValidOperation(in.AcknowledgedID) {
		return domain.Fail(domain.Invalid, "invalid recovery observation or acknowledgement")
	}
	if capable {
		if (in.Mode != "ai" && in.Mode != "manual") || in.AgentRevision < 1 {
			return domain.Fail(domain.Invalid, "recovery status requires observation-time mode and agent revision")
		}
	} else if in.Mode != "" || in.AgentRevision != 0 {
		return domain.Fail(domain.Invalid, "legacy recovery report does not accept mode authority fields")
	}
	seen := map[string]bool{}
	for _, v := range in.Items {
		if !domain.ValidHash(v.ID) || seen[v.ID] || !domain.ValidOperation(v.Phase) || len(v.Phase) > 64 ||
			!slices.Contains([]string{"retry-wait", "waiting", "blocked"}, v.State) ||
			v.TaskID != "" && (!strings.HasPrefix(v.TaskID, "task_") || !domain.ValidOperation(v.TaskID)) ||
			v.BlockedSinceAt <= 0 || v.BlockedSinceAt > in.ObservedAt || v.NextRetryAt < 0 ||
			v.Attempts < 1 || v.WaitingCount < 0 || v.Attempts > 1_000_000 || v.WaitingCount > domain.MaxRecoveryItems {
			return domain.Fail(domain.Invalid, "invalid recovery status or repeated operation")
		}
		if v.CanRecheck && (v.State == "blocked" || v.NextRetryAt > in.ObservedAt ||
			v.State == "retry-wait" && (v.NextRetryAt == 0 || v.Attempts >= domain.MaxPlanningAttempts)) {
			return domain.Fail(domain.Invalid, "recheck offered on a blocked, exhausted or premature operation")
		}
		if err := domain.CheckText(v.Reason, "recovery reason", 512, true); err != nil {
			return err
		}
		if err := domain.CheckText(v.NextAction, "next action", 512, true); err != nil {
			return err
		}
		seen[v.ID] = true
	}
	return nil
}

// Reports have heartbeat semantics. Duplicates can return an outstanding wake
// but do not freshen the clock. Never dispatch instructions from a snapshot.
func (s *Store) ReportOperationRecovery(ctx context.Context, actor, target string, in domain.OperationRecoveryReport) (domain.OperationRecheckReceipt, error) {
	return s.reportOperationRecovery(ctx, actor, target, in, false)
}

// Only this explicitly negotiated operation attests that the current worker
// understands work-recovery. Legacy and downgraded reporters revoke it.
func (s *Store) ReportRecoverableWork(ctx context.Context, actor, target string, in domain.OperationRecoveryReport) (domain.OperationRecheckReceipt, error) {
	return s.reportOperationRecovery(ctx, actor, target, in, true)
}
func (s *Store) reportOperationRecovery(ctx context.Context, actor, target string, in domain.OperationRecoveryReport, capable bool) (domain.OperationRecheckReceipt, error) {
	var out domain.OperationRecheckReceipt
	if actor != target {
		return out, domain.Fail(domain.Denied, "only the target may report recovery observations")
	}
	if err := validateRecoveryReport(in, capable); err != nil {
		return out, err
	}
	tx, finish, err := s.beginWrite(ctx)
	if err != nil {
		return out, err
	}
	defer finish()
	a, err := s.actor(ctx, tx, actor)
	if err != nil {
		return out, err
	}
	r, err := readRecovery(ctx, tx, a)
	if err != nil {
		return out, err
	}
	auth, err := readAgentModeAuthority(ctx, tx, a.ID)
	if err != nil {
		return out, err
	}
	now := s.timestamp()
	if capable {
		if in.AgentRevision > a.Revision || in.AgentRevision < auth.ModeRevision ||
			(a.Mode == "ai" && in.AgentRevision <= auth.PauseRevision) || in.Mode != a.Mode {
			return out, domain.Fail(domain.Conflict, "recovery observation predates or does not match current agent mode authority")
		}
		if in.AgentRevision < r.ObservedAgentRevision {
			return out, domain.Fail(domain.Conflict, "recovery observation is out of order")
		}
	}
	sameObserved := in.ObservedAt == r.Snapshot.ObservedAt
	sameRevision := !capable || in.AgentRevision == r.ObservedAgentRevision
	if in.ObservedAt < r.Snapshot.ObservedAt || (sameObserved && sameRevision && (!slices.Equal(in.Items, r.Snapshot.Items) || (capable && r.WorkRecovery && in.Mode != r.ObservedMode))) {
		return out, domain.Fail(domain.Conflict, "recovery observation is out of order")
	}
	fresh := in.ObservedAt > r.Snapshot.ObservedAt || (capable && in.AgentRevision > r.ObservedAgentRevision)
	if !capable {
		r.WorkRecovery = false
		r.ObservedMode = ""
		r.ModeRevision = 0
		r.PauseRevision = 0
	}
	if fresh {
		r.WorkRecovery = capable
		if capable {
			r.ObservedMode = in.Mode
			r.ObservedAgentRevision = in.AgentRevision
			r.ModeRevision = auth.ModeRevision
			r.PauseRevision = auth.PauseRevision
		}
		r.Snapshot = domain.OperationRecoverySnapshot{AgentID: actor, ObservedAt: in.ObservedAt, ReceivedAt: now, Items: append([]domain.OperationRecovery{}, in.Items...)}
	}
	out.AgentID, out.State = actor, "observed"
	if p := r.Pending; p != nil {
		current := r
		if err := current.currentTasks(ctx, tx); err != nil {
			return out, err
		}
		eligible := in.AcknowledgedID != p.Receipt.RequestID && p.ExpiresAt > now && !r.stale(now) && a.Mode == "ai" && p.TargetRevision == a.Revision && current.recheckable(p.Receipt.RecoveryID)
		if eligible {
			issuer, err := get[domain.Agent](ctx, tx, "agents", p.Issuer)
			if err != nil {
				return out, err
			}
			generation, active, err := healthIdentity(ctx, tx, issuer)
			if err != nil {
				return out, err
			}
			eligible = issuer.Founder && active && p.Generation == generation
		}
		if eligible {
			out = p.Receipt
		} else {
			r.Pending = nil
		}
	}
	if err := saveHealthSetting(ctx, tx, recoveryPrefix+actor, r); err != nil {
		return out, err
	}
	return out, s.commit(ctx, tx)
}

func (s *Store) RequestOperationRecheck(ctx context.Context, actor, target string, in domain.OperationRecheck) (domain.OperationRecheckReceipt, error) {
	return mutate(ctx, s, actor, "operation-recheck:"+target, in.Command, in, func(tx *sql.Tx, viewer domain.Agent) (domain.OperationRecheckReceipt, error) {
		var out domain.OperationRecheckReceipt
		if !viewer.Founder {
			return out, domain.Fail(domain.Denied, "only Founder may request a worker recheck")
		}
		if !domain.ValidHash(in.RecoveryID) || in.ExpectedRevision != 0 {
			return out, domain.Fail(domain.Invalid, "recheck requires the exact recovery ID and no revision override")
		}
		if err := domain.CheckText(in.Reason, "nonsecret recheck reason", 512, true); err != nil {
			return out, err
		}
		generation, active, err := healthIdentity(ctx, tx, viewer)
		if err != nil {
			return out, err
		}
		if !active {
			return out, domain.Fail(domain.Denied, "inactive recheck issuer")
		}
		a, err := activeIdentitySubject(ctx, tx, target)
		if err != nil {
			return out, err
		}
		r, err := readRecovery(ctx, tx, a)
		if err != nil {
			return out, err
		}
		now := s.timestamp()
		current := r
		if err := current.currentTasks(ctx, tx); err != nil {
			return out, err
		}
		if r.stale(now) || !current.recheckable(in.RecoveryID) || a.Mode != "ai" {
			return out, domain.Fail(domain.Conflict, "recovery is stale or no longer eligible. Refresh agent recovery.")
		}
		if r.Pending != nil && now < r.Pending.ExpiresAt && r.Pending.TargetRevision == a.Revision {
			return out, domain.Fail(domain.Conflict, "a recheck is already queued for this worker")
		}
		out = domain.OperationRecheckReceipt{RequestID: domain.NewID("recheck"), RecoveryID: in.RecoveryID, AgentID: target, State: "queued"}
		r.Pending = &recoveryWake{Receipt: out, Issuer: actor, Generation: generation, ExpiresAt: now + domain.HealthReportSeconds, TargetRevision: a.Revision}
		if err := saveHealthSetting(ctx, tx, recoveryPrefix+target, r); err != nil {
			return out, err
		}
		if err := s.history(ctx, tx, recoveryPrefix+target, actor, "operation-recheck", out, in.Reason); err != nil {
			return out, err
		}
		return out, nil
	})
}
