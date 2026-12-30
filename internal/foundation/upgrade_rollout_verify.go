package foundation

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/upgrade"
)

// The new receiver starts after activation. This works even if the server
// accepted a server-first sequence on the previous release.
func needsRolloutVerification(version string) bool {
	cmp, err := upgrade.CompareVersion(version, "0.3.92")
	return err == nil && cmp >= 0
}

const (
	verifyControl  = "upgrade-verify-control:"
	verifyDeadline = "upgrade-verify-deadline:"
	verifyExpired  = "Final verification expired. Inspect the deployment and original pauses. No installation was repeated."
	verifying      = "All installations reported success. Waiting for the activated receivers to verify services and encrypted backups."
)

func verificationRequest(m domain.UpgradeMaintenance, i int) domain.UpgradePreflightRequest {
	p := m.Proposals[i]
	c := p.Challenge
	return domain.UpgradePreflightRequest{
		Command:    domain.Command{OperationID: upgrade.RolloutVerifyPrefix + m.PermitHashes[i]},
		InstanceID: c.InstanceID, TargetID: c.TargetID, Role: c.Role, Platform: p.Release.Platform,
		Native: domain.UpgradeNativeRequest{Action: "status", ID: c.ID},
	}
}

// Start all checks together, after the final result. A slow install on the
// last machine cannot consume the first machine's verification lifetime.
func (s *Store) queueRolloutVerification(ctx context.Context, tx *sql.Tx, founder domain.Agent, m domain.UpgradeMaintenance, r *rolloutIntent) error {
	if _, err := tx.ExecContext(ctx, "SAVEPOINT final_checks"); err != nil {
		return err
	}
	now := s.timestamp()
	for i := range m.Proposals {
		request := verificationRequest(m, i)
		control, err := s.queueUpgradePreflight(ctx, tx, founder, r.BindingID, request, now, r.ChannelID != "" || len(r.AutomaticPackages) > 0)
		if err != nil {
			// Preserve the last installation receipt on an admission failure.
			if _, rollback := tx.ExecContext(ctx, "ROLLBACK TO final_checks"); rollback != nil {
				return rollback
			}
			if _, release := tx.ExecContext(ctx, "RELEASE final_checks"); release != nil {
				return release
			}
			return err
		}
		r.VerificationIDs = append(r.VerificationIDs, control.ID)
		if _, err = tx.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES(?,?)", verifyControl+control.ID, m.ID); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE settings SET value=? WHERE key=?", string(raw), rolloutPrefix+m.ID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES(?,?)", verifyDeadline+m.ID, now+domain.UpgradePreflightTTL); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "RELEASE final_checks")
	return err
}

// Re-enter completion from the target-owned outbox, never from a status read.
// Original requests and their dependencies are checked again before resuming.
func (s *Store) finishRolloutVerification(ctx context.Context, tx *sql.Tx, control domain.UpgradePreflight) error {
	var id string
	if err := tx.QueryRowContext(ctx, "SELECT value FROM settings WHERE key=?", verifyControl+control.ID).Scan(&id); err != nil {
		return err
	}
	m, err := readMaintenance(ctx, tx, id)
	if err != nil || m.State != "paused" {
		return err
	}
	r, err := loadRollout(ctx, tx, id)
	if err != nil {
		return err
	}
	if r == nil || !slices.Contains(r.VerificationIDs, control.ID) || len(m.MessageIDs) == 0 {
		return domain.Fail(domain.Internal, "unexpected final upgrade verification record")
	}
	last, err := get[domain.Message](ctx, tx, "messages", m.MessageIDs[len(m.MessageIDs)-1])
	if err != nil {
		return err
	}
	return s.completeMaintenance(ctx, tx, last)
}

func (s *Store) verifyRollout(ctx context.Context, tx *sql.Tx, founder domain.Agent, m domain.UpgradeMaintenance, r *rolloutIntent, results []*domain.UpgradeResult) (bool, error) {
	if len(r.VerificationIDs) == 0 {
		return false, s.queueRolloutVerification(ctx, tx, founder, m, r)
	}
	if len(r.VerificationIDs) != len(results) || len(results) != len(m.Proposals) {
		return false, domain.Fail(domain.Conflict, "Final verification records are incomplete.")
	}
	ready := true
	now := s.timestamp()
	for i, id := range r.VerificationIDs {
		control, err := readUpgradePreflight(ctx, tx, id)
		if err != nil {
			return false, err
		}
		if now >= control.ExpiresAt {
			return false, domain.Fail(domain.Conflict, verifyExpired)
		}
		p := m.Proposals[i]
		if control.ID != id || control.FounderID != m.FounderID || control.FounderBindingID != r.BindingID ||
			control.FounderGeneration != r.BindingGeneration || control.TargetGeneration != p.Challenge.Generation ||
			control.Request != verificationRequest(m, i) {
			return false, domain.Fail(domain.Conflict, "Final verification no longer matches the approved target and authority.")
		}
		if control.State == "queued" {
			ready = false
			continue
		}
		if !matchesRolloutProof(control, p, m.PermitHashes[i], results[i]) {
			return false, domain.Fail(domain.Conflict, "Final verification failed for "+p.Challenge.TargetID+". Inspect the target services, rollback and retained receipt.")
		}
	}
	return ready, nil
}

func matchesRolloutProof(control domain.UpgradePreflight, p domain.UpgradeProposal, permitHash string, installed *domain.UpgradeResult) bool {
	proof := control.Result
	return control.State == "completed" && proof != nil && proof.Error == nil && proof.State == "verified" &&
		proof.ResumeSafe && proof.Challenge != nil && *proof.Challenge == p.Challenge &&
		proof.Code == permitHash && installed != nil && proof.BackupSHA256 == installed.BackupSHA256 &&
		proof.Platform == p.Release.Platform && proof.Version == p.Release.Version && proof.Commit == p.Release.Commit
}

// A permanently offline receiver cannot deliver its failed observation.
// Use the existing health sweep to record one blocked outcome and notify the
// Founder. This path has no ability to start work, install, or change modes.
func (s *Store) expireRolloutChecks(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT key FROM settings WHERE key GLOB 'upgrade-verify-deadline:*' AND CAST(value AS INTEGER)<=? LIMIT 32`, s.timestamp())
	if err != nil {
		return err
	}
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			rows.Close()
			return err
		}
		keys = append(keys, k)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(keys) == 0 {
		return nil
	}
	tx, finish, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer finish()
	for _, k := range keys {
		m, err := readMaintenance(ctx, tx, strings.TrimPrefix(k, verifyDeadline))
		if err != nil {
			return err
		}
		if m.State != "paused" {
			continue
		}
		if len(m.MessageIDs) == 0 {
			return domain.Fail(domain.Internal, "upgrade verification missing its request")
		}
		last, err := get[domain.Message](ctx, tx, "messages", m.MessageIDs[len(m.MessageIDs)-1])
		if err != nil {
			return err
		}
		if err = s.finishMaintenance(ctx, tx, m, last, "blocked", verifyExpired); err != nil {
			return err
		}
	}
	return s.commit(ctx, tx)
}
