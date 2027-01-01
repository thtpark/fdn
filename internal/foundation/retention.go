package foundation

import (
	"context"
	"database/sql"
	"errors"
	"os"

	"github.com/thtpark/fdn/internal/domain"
)

func fileBytesIfPresent(path string) int64 {
	if path == "" {
		return 0
	}
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

func (s *Store) collectRetentionReport(ctx context.Context, q queryer) (domain.RetentionReport, error) {
	report := domain.RetentionReport{
		ObservedAt:    s.timestamp(),
		DatabaseBytes: fileBytesIfPresent(s.dbPath),
		WALBytes:      fileBytesIfPresent(s.dbPath + "-wal"),
		Classes:       make([]domain.RetentionClassSummary, 0, 11),
	}
	if err := q.QueryRowContext(ctx, "SELECT count(*), COALESCE(sum(uploaded_bytes), 0) FROM files WHERE state <> 'deleted'").Scan(&report.FileStoreFiles, &report.FileStoreBytes); err != nil {
		return report, err
	}
	if err := q.QueryRowContext(ctx, `SELECT floor_sequence,
COALESCE((SELECT seq FROM sqlite_sequence WHERE name='update_feed'), 0) FROM update_state WHERE id=1`).Scan(&report.UpdateFloorSeq, &report.UpdateMaxSeq); err != nil {
		return report, err
	}
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM tasks
WHERE archived=0 AND COALESCE(json_extract(data,'$.repetitive'),0)=1
AND COALESCE(json_extract(data,'$.recurrence.reconcile_required'),0)=1`).Scan(&report.ReconcileTasks); err != nil {
		return report, err
	}
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM agent_identities
WHERE COALESCE(json_extract(data,'$.state'),'')=?`, identityRestorePending).Scan(&report.QuarantinedAuth); err != nil {
		return report, err
	}

	var eventsSummary domain.RetentionClassSummary
	eventsSummary.Name = "events"
	eventsSummary.Prunable = true
	eventsSummary.RetentionPolicy = "bounded age/min-keep prune"
	if err := q.QueryRowContext(ctx, `SELECT count(*),
COALESCE(sum(length(topic)+length(source_id)+length(task_id)+length(project_id)+32),0),
COALESCE(min(created_at),0), COALESCE(max(created_at),0),
COALESCE(min(sequence),0), COALESCE(max(sequence),0) FROM events`).Scan(
		&eventsSummary.Rows, &eventsSummary.PayloadBytes, &eventsSummary.OldestAt,
		&eventsSummary.NewestAt, &eventsSummary.FloorSequence, &eventsSummary.MaxSequence); err != nil {
		return report, err
	}
	report.Classes = append(report.Classes, eventsSummary)

	var feedSummary domain.RetentionClassSummary
	feedSummary.Name = "update_feed"
	feedSummary.Prunable = true
	feedSummary.FloorSequence = report.UpdateFloorSeq
	feedSummary.RetentionPolicy = "bounded age/min-keep contiguous prefix prune advancing floor_sequence"
	if err := q.QueryRowContext(ctx, `SELECT count(*),
COALESCE(sum(length(topic)+length(source_id)+length(task_id)+length(project_id)+32),0),
COALESCE(min(created_at),0), COALESCE(max(created_at),0), COALESCE(max(sequence),0) FROM update_feed`).Scan(
		&feedSummary.Rows, &feedSummary.PayloadBytes, &feedSummary.OldestAt,
		&feedSummary.NewestAt, &feedSummary.MaxSequence); err != nil {
		return report, err
	}
	report.Classes = append(report.Classes, feedSummary)

	var auditSummary domain.RetentionClassSummary
	auditSummary.Name = "audit"
	auditSummary.Prunable = true
	auditSummary.RetentionPolicy = "bounded age/min-keep prune preserving recovery, reset, repair and restore fence records"
	if err := q.QueryRowContext(ctx, `SELECT count(*),
COALESCE(sum(length(actor_id)+length(action)+length(outcome)+24),0),
COALESCE(min(created_at),0), COALESCE(max(created_at),0),
COALESCE(min(sequence),0), COALESCE(max(sequence),0),
COALESCE(sum(CASE WHEN `+protectedAuditSQL+` THEN 1 ELSE 0 END),0) FROM audit`).Scan(
		&auditSummary.Rows, &auditSummary.PayloadBytes, &auditSummary.OldestAt,
		&auditSummary.NewestAt, &auditSummary.FloorSequence, &auditSummary.MaxSequence, &auditSummary.Protected); err != nil {
		return report, err
	}
	report.Classes = append(report.Classes, auditSummary)

	for _, spec := range []struct {
		name, query, policy string
		protectedAll        bool
	}{
		{"histories", "SELECT count(*), COALESCE(sum(length(snapshot)),0), COALESCE(min(created_at),0), COALESCE(max(created_at),0) FROM histories", "bounded automatically to latest 3 snapshots per mutable source", false},
		{"operations", "SELECT count(*), COALESCE(sum(length(result)+length(fingerprint)),0), 0, 0 FROM operations", "retained for idempotent command replay", true},
		{"runs", "SELECT count(*), COALESCE(sum(length(data)),0), 0, 0 FROM runs", "retained execution, verification and recovery evidence", true},
		{"task_occurrences", "SELECT count(*), COALESCE(sum(length(data)),0), COALESCE(min(generated_at),0), COALESCE(max(generated_at),0) FROM task_occurrences", "retained compact parent+period deduplication identities", true},
		{"tasks", "SELECT count(*), COALESCE(sum(length(data)),0), 0, 0 FROM tasks", "authoritative task records", false},
		{"messages", "SELECT count(*), COALESCE(sum(length(data)),0), 0, 0 FROM messages", "retained private message and operation threads", true},
		{"publication_versions", "SELECT count(*), COALESCE(sum(length(data)),0), 0, 0 FROM publication_versions", "immutable versioned shared publications", true},
		{"agent_usage_events", "SELECT count(*), COALESCE(sum(length(data)),0), COALESCE(min(recorded_at),0), COALESCE(max(recorded_at),0) FROM agent_usage_events", "immutable usage accounting ledger", true},
		{"agent_credit_reservations", "SELECT count(*), COALESCE(sum(length(data)),0), COALESCE(min(reserved_at),0), COALESCE(max(reserved_at),0) FROM agent_credit_reservations", "retained credit budget reservations and settlement history", true},
		{"agent_credit_budget_audit", "SELECT count(*), COALESCE(sum(length(data)),0), COALESCE(min(created_at),0), COALESCE(max(created_at),0) FROM agent_credit_budget_audit", "durable credit budget policy, block, exception and settlement audit", true},
	} {
		var summary domain.RetentionClassSummary
		summary.Name = spec.name
		summary.RetentionPolicy = spec.policy
		if err := q.QueryRowContext(ctx, spec.query).Scan(&summary.Rows, &summary.PayloadBytes, &summary.OldestAt, &summary.NewestAt); err != nil {
			return report, err
		}
		if spec.protectedAll {
			summary.Protected = summary.Rows
		}
		report.Classes = append(report.Classes, summary)
	}
	return report, nil
}

const protectedAuditSQL = `(action IN ('identity.restore-quarantine','retention.prune') OR action LIKE 'recurrence.restore-fence:%' OR action LIKE 'identity.recover%' OR action LIKE 'agent.reset%' OR action LIKE 'agent.repair%')`

func (s *Store) RetentionStatus(ctx context.Context, actor string) (domain.RetentionReport, error) {
	snapshot, err := s.readSnapshot(ctx)
	if err != nil {
		return domain.RetentionReport{}, err
	}
	defer snapshot.Close()
	a, err := s.actor(ctx, snapshot, actor)
	if err != nil {
		return domain.RetentionReport{}, err
	}
	if !a.Founder {
		return domain.RetentionReport{}, domain.Fail(domain.Denied, "Founder authority is required to inspect server retention")
	}
	return s.collectRetentionReport(ctx, snapshot)
}

func (s *Store) RetentionStatusDirect(ctx context.Context) (domain.RetentionReport, error) {
	snapshot, err := s.readSnapshot(ctx)
	if err != nil {
		return domain.RetentionReport{}, err
	}
	defer snapshot.Close()
	return s.collectRetentionReport(ctx, snapshot)
}

func (s *Store) PruneRetention(ctx context.Context, actor string, req domain.RetentionPruneRequest) (domain.RetentionPruneOutcome, error) {
	normalized, err := req.Normalize()
	if err != nil {
		return domain.RetentionPruneOutcome{}, err
	}
	return mutate(ctx, s, actor, "retention.prune", normalized.Command, normalized, func(tx *sql.Tx, a domain.Agent) (domain.RetentionPruneOutcome, error) {
		if !a.Founder {
			return domain.RetentionPruneOutcome{}, domain.Fail(domain.Denied, "Founder authority is required to prune server retention classes")
		}
		return s.applyRetentionTx(ctx, tx, a.ID, normalized)
	})
}

func (s *Store) PruneRetentionDirect(ctx context.Context, req domain.RetentionPruneRequest) (domain.RetentionPruneOutcome, error) {
	normalized, err := req.Normalize()
	if err != nil {
		return domain.RetentionPruneOutcome{}, err
	}
	return transact(ctx, s, "local-maintenance", "retention.prune", normalized.OperationID, normalized, func(tx *sql.Tx) (domain.RetentionPruneOutcome, error) {
		return s.applyRetentionTx(ctx, tx, "local-maintenance", normalized)
	})
}

func minKeepCeilingSeq(ctx context.Context, tx *sql.Tx, table string, minKeep int) (bool, int64, error) {
	if minKeep <= 0 {
		return false, 0, nil
	}
	var seq int64
	err := tx.QueryRowContext(ctx, "SELECT sequence FROM "+table+" ORDER BY sequence DESC LIMIT 1 OFFSET ?", minKeep-1).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return true, 0, nil
	}
	return true, seq, err
}

func (s *Store) applyRetentionTx(ctx context.Context, tx *sql.Tx, actor string, req domain.RetentionPruneRequest) (domain.RetentionPruneOutcome, error) {
	now := s.timestamp()
	outcome := domain.RetentionPruneOutcome{DryRun: req.DryRun}

	if req.EventsMaxAgeSeconds > 0 {
		cutoff := now - req.EventsMaxAgeSeconds
		hasCeiling, ceilingSeq, err := minKeepCeilingSeq(ctx, tx, "events", req.EventsMinKeep)
		if err != nil {
			return outcome, err
		}
		if !hasCeiling || ceilingSeq > 0 {
			rows, err := tx.QueryContext(ctx, `SELECT sequence FROM events
WHERE created_at < ? AND (? = 0 OR sequence < ?)
ORDER BY sequence ASC LIMIT ?`, cutoff, boolInt(hasCeiling), ceilingSeq, req.MaxRowsPerClass)
			if err != nil {
				return outcome, err
			}
			var ids []int64
			for rows.Next() {
				var seq int64
				if err := rows.Scan(&seq); err != nil {
					rows.Close()
					return outcome, err
				}
				ids = append(ids, seq)
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				return outcome, err
			}
			outcome.EventsPruned = int64(len(ids))
			if !req.DryRun && len(ids) > 0 {
				if _, err := tx.ExecContext(ctx, "DELETE FROM events WHERE sequence <= ? AND created_at < ?", ids[len(ids)-1], cutoff); err != nil {
					return outcome, err
				}
			}
		}
	}

	if req.UpdateFeedMaxAgeSeconds > 0 {
		cutoff := now - req.UpdateFeedMaxAgeSeconds
		hasCeiling, ceilingSeq, err := minKeepCeilingSeq(ctx, tx, "update_feed", req.UpdateFeedMinKeep)
		if err != nil {
			return outcome, err
		}
		if !hasCeiling || ceilingSeq > 0 {
			rows, err := tx.QueryContext(ctx, `SELECT sequence, created_at FROM update_feed
ORDER BY sequence ASC LIMIT ?`, req.MaxRowsPerClass)
			if err != nil {
				return outcome, err
			}
			var lastSeq int64
			var count int64
			for rows.Next() {
				var seq, createdAt int64
				if err := rows.Scan(&seq, &createdAt); err != nil {
					rows.Close()
					return outcome, err
				}
				if createdAt >= cutoff || (hasCeiling && seq >= ceilingSeq) {
					break
				}
				lastSeq = seq
				count++
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				return outcome, err
			}
			outcome.UpdateFeedPruned = count
			if !req.DryRun && count > 0 {
				if _, err := tx.ExecContext(ctx, "DELETE FROM update_feed WHERE sequence <= ?", lastSeq); err != nil {
					return outcome, err
				}
				if _, err := tx.ExecContext(ctx, "UPDATE update_state SET floor_sequence = MAX(floor_sequence, ?) WHERE id = 1", lastSeq); err != nil {
					return outcome, err
				}
			}
		}
	}

	if req.AuditMaxAgeSeconds > 0 {
		cutoff := now - req.AuditMaxAgeSeconds
		hasCeiling, ceilingSeq, err := minKeepCeilingSeq(ctx, tx, "audit", req.AuditMinKeep)
		if err != nil {
			return outcome, err
		}
		if !hasCeiling || ceilingSeq > 0 {
			rows, err := tx.QueryContext(ctx, `SELECT sequence FROM audit
WHERE created_at < ? AND (? = 0 OR sequence < ?) AND NOT `+protectedAuditSQL+`
ORDER BY sequence ASC LIMIT ?`, cutoff, boolInt(hasCeiling), ceilingSeq, req.MaxRowsPerClass)
			if err != nil {
				return outcome, err
			}
			var ids []int64
			for rows.Next() {
				var seq int64
				if err := rows.Scan(&seq); err != nil {
					rows.Close()
					return outcome, err
				}
				ids = append(ids, seq)
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				return outcome, err
			}
			outcome.AuditPruned = int64(len(ids))
			if !req.DryRun && len(ids) > 0 {
				if _, err := tx.ExecContext(ctx, `DELETE FROM audit
WHERE sequence <= ? AND created_at < ? AND NOT `+protectedAuditSQL, ids[len(ids)-1], cutoff); err != nil {
					return outcome, err
				}
			}
		}
	}

	if !req.DryRun && (outcome.EventsPruned > 0 || outcome.UpdateFeedPruned > 0 || outcome.AuditPruned > 0) {
		if err := s.audit(ctx, tx, actor, "retention.prune", "accepted"); err != nil {
			return outcome, err
		}
	}

	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM task_occurrences").Scan(&outcome.OccurrencesKept); err != nil {
		return outcome, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT
(SELECT count(*) FROM audit WHERE `+protectedAuditSQL+`) +
(SELECT count(*) FROM runs)`).Scan(&outcome.RecoveryFencesKept); err != nil {
		return outcome, err
	}
	after, err := s.collectRetentionReport(ctx, tx)
	if err != nil {
		return outcome, err
	}
	if req.DryRun && outcome.UpdateFeedPruned > 0 {
		outcome.NewUpdateFloorSeq = after.UpdateFloorSeq
	} else {
		outcome.NewUpdateFloorSeq = after.UpdateFloorSeq
	}
	outcome.After = after
	return outcome, nil
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
