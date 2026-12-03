package local

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/secure"
)

// Retention inspects or safely prunes superseded settled ('done') local journals
// while strictly preserving pending, uncertain, rejected, outbox-referenced, and
// latest-per-task continuation journals.
func (s *State) Retention(ctx context.Context, prune bool, maxAgeSeconds int64, dryRun bool) (domain.LocalRetentionReport, error) {
	now := time.Now().UTC().Unix()
	report := domain.LocalRetentionReport{ObservedAt: now, DryRun: dryRun}
	if info, err := os.Stat(filepath.Join(s.Root, "local.sqlite")); err == nil {
		report.DatabaseBytes = info.Size()
	}
	if prune && !dryRun {
		lock, err := secure.Acquire(filepath.Join(s.Root, "work.lock"))
		if err != nil {
			return report, domain.Fail(domain.Prerequisite, "cannot prune local journals while work.lock is occupied")
		}
		defer lock.Close()
	}
	if prune && maxAgeSeconds < domain.MinRetentionAgeSeconds {
		return report, domain.Fail(domain.Invalid, "local journal retention max_age_seconds must be at least 3600 seconds")
	}

	outbox, err := s.Outbox(ctx)
	if err != nil {
		return report, err
	}
	report.OutboxItems = int64(len(outbox))
	outboxOps := make(map[string]bool, len(outbox))
	for _, item := range outbox {
		outboxOps[item.OperationID] = true
	}

	all, err := s.Journals(ctx, false)
	if err != nil {
		return report, err
	}
	report.TotalJournals = int64(len(all))

	// Keep the latest settled ('done') journal per task (and per keyless scope)
	// so task continuation and recovery inspection evidence remain intact.
	latestDoneByScope := make(map[string]string)
	for _, j := range all {
		if j.State == "done" {
			scope := j.TaskID
			if scope == "" {
				scope = "kind:" + j.Kind
			}
			latestDoneByScope[scope] = j.ID
		}
	}

	cutoff := now - maxAgeSeconds
	var prunableIDs []string
	for _, j := range all {
		pending := j.State != "done" && j.State != "stale" && j.State != "abandoned" && j.State != "reply-rejected" && j.State != "text-failed"
		if pending {
			report.PendingJournals++
		}
		scope := j.TaskID
		if scope == "" {
			scope = "kind:" + j.Kind
		}
		referencedInOutbox := j.Report != nil && outboxOps[j.Report.OperationID]
		isProtected := j.State != "done" || referencedInOutbox || latestDoneByScope[scope] == j.ID
		if isProtected {
			report.ProtectedJournals++
			continue
		}
		if maxAgeSeconds == 0 || j.CreatedAt < cutoff {
			prunableIDs = append(prunableIDs, j.ID)
		} else {
			report.ProtectedJournals++
		}
	}
	report.PrunableJournals = int64(len(prunableIDs))

	if prune && !dryRun && len(prunableIDs) > 0 {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return report, err
		}
		defer tx.Rollback()
		for _, id := range prunableIDs {
			var raw []byte
			if err := tx.QueryRowContext(ctx, "SELECT data FROM journals WHERE id = ? AND state = 'done'", id).Scan(&raw); err != nil {
				continue
			}
			var check Journal
			if json.Unmarshal(raw, &check) != nil || check.State != "done" {
				continue
			}
			res, err := tx.ExecContext(ctx, "DELETE FROM journals WHERE id = ? AND state = 'done'", id)
			if err != nil {
				return report, err
			}
			if n, err := res.RowsAffected(); err == nil {
				report.JournalsPruned += n
			}
		}
		if err := tx.Commit(); err != nil {
			return report, err
		}
	} else if prune && dryRun {
		report.JournalsPruned = int64(len(prunableIDs))
	}
	return report, nil
}
