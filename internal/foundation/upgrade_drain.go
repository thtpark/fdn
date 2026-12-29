package foundation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/upgrade"
)

const (
	drainKey     = "upgrade-automatic-drain"
	drainWaiting = "Waiting for active work and assistance to finish."
	drainExpired = "The server challenge expired while waiting for active work. No installation started or modes changed."
)

// 0.3.94/0.3.95 may have persisted a waiting approval. Only that earlier
// scope holds new starts. New automatic approvals never create a drain.
// Expiry is effective even if the monitor is down.
func drainingServer(ctx context.Context, q queryer, now int64) (bool, error) {
	var held bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM settings d JOIN settings r
 ON r.key='upgrade-rollout:'||d.value WHERE d.key=? AND json_extract(r.value,'$.DrainUntil')>=?)`, drainKey, now).Scan(&held)
	return held, err
}

func serverBusy(ctx context.Context, q queryer, now int64) (bool, error) {
	var busy bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE json_extract(data,'$.active_run') IS NOT NULL)
 OR EXISTS(SELECT 1 FROM sessions WHERE state IN ('consented','active') AND `+sessionOccupyingSQL+`)`, now).Scan(&busy)
	return busy, err
}

// AdvanceServerDrain is called only by the server monitor. No polling client
// can issue a signature or renew an expired challenge. The marker, pauses,
// permit and delivery all change in the same commit or not at all.
func (s *Store) AdvanceServerDrain(ctx context.Context, sign func(domain.UpgradePermit) (string, error)) error {
	var expected string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM settings WHERE key=?", drainKey).Scan(&expected)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	tx, finish, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer finish()
	var id string
	err = tx.QueryRowContext(ctx, "SELECT value FROM settings WHERE key=?", drainKey).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && id != expected {
		return nil
	}
	if err != nil {
		return err
	}
	r, err := loadRollout(ctx, tx, id)
	if err != nil {
		return err
	}
	m, err := readMaintenance(ctx, tx, id)
	if err != nil {
		return err
	}
	if r == nil || r.DrainUntil == 0 || r.Request.OperationID != id+".automatic" || len(r.AutomaticPackages) != 3 ||
		len(r.Request.Proposals) != 1 || len(r.Request.PreflightIDs) != 1 || !slices.Equal(m.Proposals, r.Request.Proposals) ||
		m.Proposals[0].Challenge.Role != "foundation" || len(m.PausedModes) != 0 || len(m.PermitHashes) != 1 || m.PermitHashes[0] != "" ||
		len(m.MessageIDs) != 1 || m.MessageIDs[0] != "" || m.State != "paused" || m.ID != id {
		return domain.Fail(domain.Internal, "invalid pending server upgrade record")
	}
	now := s.timestamp()
	if now <= r.DrainUntil {
		// A revoked approval should release the hold on the very next
		// check, even if the work that caused it is still in progress.
		if _, err = r.current(ctx, tx, m); err == nil {
			if busy, err := serverBusy(ctx, tx, now); err != nil || busy {
				return err
			}
		}
	}
	if _, err = tx.ExecContext(ctx, "SAVEPOINT cutover"); err != nil {
		return err
	}
	if err = s.startDrainedServer(ctx, tx, r, m, sign); err != nil {
		var fault *domain.Fault
		if !errors.As(err, &fault) || fault.Code == domain.Internal || fault.Code == domain.Unavailable {
			return err
		}
		if _, err = tx.ExecContext(ctx, "ROLLBACK TO cutover"); err != nil {
			return err
		}
		m.State, m.Reason = "blocked", fault.Message
		if err = saveMaintenance(ctx, tx, m); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM settings WHERE key=?", drainKey); err != nil {
		return err
	}
	return s.commit(ctx, tx)
}

func (s *Store) startDrainedServer(ctx context.Context, tx *sql.Tx, r *rolloutIntent, m domain.UpgradeMaintenance, sign func(domain.UpgradePermit) (string, error)) error {
	p := m.Proposals[0]
	now := s.timestamp()
	if now > r.DrainUntil || now+30 > min(p.Challenge.ExpiresAt, r.expires()) {
		return domain.Fail(domain.Conflict, drainExpired)
	}
	founder, err := r.current(ctx, tx, m)
	if err != nil {
		return err
	}
	rec, err := readUpgradePreflight(ctx, tx, r.Request.PreflightIDs[0])
	if err != nil {
		return err
	}
	if rec.FounderID != founder.ID || rec.FounderBindingID != r.BindingID || rec.FounderGeneration != r.BindingGeneration ||
		rec.State != "completed" || rec.ExpiresAt <= now || rec.Request.Native.Action != "challenge" || rec.Request.Platform != p.Release.Platform ||
		rec.Result == nil || rec.Result.Error != nil || rec.Result.Challenge == nil || *rec.Result.Challenge != p.Challenge {
		return domain.Fail(domain.Conflict, "the original server challenge is no longer current")
	}
	if err = s.preflightCurrent(ctx, tx, rec); err != nil {
		return err
	}
	if err = upgrade.ValidatePreflightResult(rec, *rec.Result, now); err != nil {
		return err
	}
	m, err = s.pauseMaintenanceTargets(ctx, tx, m, true, nil)
	if err != nil {
		return err
	}
	if err = supersedeRolloutRecovery(ctx, tx, m.Proposals); err != nil {
		return err
	}
	for _, paused := range m.PausedModes {
		r.Revisions[paused.AgentID] = paused.Revision
	}
	if _, err = r.current(ctx, tx, m); err != nil {
		return err
	}
	if s.timestamp()+30 > min(p.Challenge.ExpiresAt, r.expires()) {
		return domain.Fail(domain.Conflict, drainExpired)
	}
	r.DrainUntil = 0
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE settings SET value=? WHERE key=?", string(raw), rolloutPrefix+m.ID); err != nil {
		return err
	}
	return s.dispatchRollout(ctx, tx, founder, m, 0, sign)
}
