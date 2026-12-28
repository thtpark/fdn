package foundation

import (
	"context"
	"database/sql"
	"slices"

	"github.com/thtpark/fdn/internal/domain"
)

const unleasedRollout = "upgrade-rollout-unleased:"

// Each target can belong to at most one recoverable plan. A new approval,
// including an immediate permit, supersedes the old scope even if the worker
// is still manual. A server upgrade covers the whole fleet.
func supersedeRolloutRecovery(ctx context.Context, tx *sql.Tx, proposals []domain.UpgradeProposal) error {
	for _, p := range proposals {
		if p.Challenge.Role == "foundation" {
			_, err := tx.ExecContext(ctx, "DELETE FROM settings WHERE key GLOB ?", unleasedRollout+"*")
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM settings WHERE key=?", unleasedRollout+p.Challenge.TargetID); err != nil {
			return err
		}
	}
	return nil
}

// Only the first worker can fail before any installation in this sequence.
// Carry over exactly the pauses that the old rollout created. A pre-existing
// manual choice or a later mode request can never become permission to resume.
func inheritRolloutPauses(ctx context.Context, tx *sql.Tx, previous string, next *rolloutIntent, m *domain.UpgradeMaintenance) error {
	refuse := domain.Fail(domain.Conflict, "the original rollout does not prove an unchanged, pre-start worker failure")
	prior, err := loadRollout(ctx, tx, previous)
	if err != nil {
		return err
	}
	if prior == nil || next.BindingID != prior.BindingID || next.BindingGeneration != prior.BindingGeneration || len(m.PausedModes) != 0 {
		return refuse
	}
	old, err := readMaintenance(ctx, tx, previous)
	if err != nil {
		return err
	}
	n := len(m.Proposals)
	if old.State != "blocked" || old.ID != previous || old.FounderID != m.FounderID || old.FounderGeneration != m.FounderGeneration ||
		len(old.Proposals) != n || len(old.PermitHashes) != n || len(old.MessageIDs) != n || len(prior.Request.PreflightIDs) != n ||
		len(old.PausedModes) == 0 || !slices.Equal(old.Proposals, prior.Request.Proposals) ||
		old.MessageIDs[0] == "" || !domain.ValidHash(old.PermitHashes[0]) {
		return refuse
	}
	if _, err = prior.authority(ctx, tx, old); err != nil {
		return err
	}
	nonces := make(map[string]bool, 2*n)
	for _, p := range old.Proposals {
		nonces[p.Challenge.Nonce] = true
	}
	for i, p := range m.Proposals {
		was := old.Proposals[i]
		ch := p.Challenge
		if ch.Role != "agent" || p.Release != was.Release || p.BackupRecipient == was.BackupRecipient ||
			ch.ID == was.Challenge.ID || nonces[ch.Nonce] || next.Request.PreflightIDs[i] == prior.Request.PreflightIDs[i] ||
			i > 0 && (old.MessageIDs[i] != "" || old.PermitHashes[i] != "") {
			return refuse
		}
		nonces[ch.Nonce] = true
		ch.ID, ch.Nonce, ch.ExpiresAt = was.Challenge.ID, was.Challenge.Nonce, was.Challenge.ExpiresAt
		if ch != was.Challenge {
			return refuse
		}
	}
	msg, err := get[domain.Message](ctx, tx, "messages", old.MessageIDs[0])
	if err != nil {
		return err
	}
	r := msg.Request
	if msg.SenderID != m.FounderID || msg.RecipientID != old.Proposals[0].Challenge.TargetID ||
		r == nil || r.State != "failed" || r.UpgradeResult != nil || r.Action.Upgrade == nil ||
		r.Action.Upgrade.Proposal != old.Proposals[0] || domain.Hash(r.Action.Upgrade.Signature) != old.PermitHashes[0] {
		return refuse
	}
	// Consuming all single-use markers and recording the successor are one
	// transaction. Any failure (including signing) rolls back both.
	result, err := tx.ExecContext(ctx, "DELETE FROM settings WHERE key GLOB ? AND value=?", unleasedRollout+"*", old.PermitHashes[0])
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != int64(n) {
		return refuse
	}
	m.PausedModes = slices.Clone(old.PausedModes)
	return saveMaintenance(ctx, tx, *m)
}
