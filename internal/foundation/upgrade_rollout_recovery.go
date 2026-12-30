package foundation

import (
	"context"
	"database/sql"
	"slices"

	"github.com/thtpark/fdn/internal/domain"
)

const unleasedRollout = "upgrade-rollout-unleased:"

// Keep the literal predicate identical to SQL17's partial index. Only the
// permit digest varies, including for a single permit covering many workers.
const unleasedScope = "key GLOB '" + unleasedRollout + "*'"
const consumeUnleased = "DELETE FROM settings WHERE " + unleasedScope + " AND value=?"

// Each target can belong to at most one recoverable plan. A new approval,
// including an immediate permit, supersedes the old scope even if the worker
// is still manual. Only legacy fleet-wide server approvals use this path.
func supersedeRolloutRecovery(ctx context.Context, tx *sql.Tx, proposals []domain.UpgradeProposal) error {
	for _, p := range proposals {
		if p.Challenge.Role == "foundation" {
			_, err := tx.ExecContext(ctx, "DELETE FROM settings WHERE "+unleasedScope)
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
	if prior == nil || prior.ParentID != "" || prior.ChannelID != "" || next.BindingID != prior.BindingID || next.BindingGeneration != prior.BindingGeneration || len(m.PausedModes) != 0 {
		return refuse
	}
	if len(prior.Followers) != 0 {
		prior, err = prior.failedFollower(ctx, tx, *m, next, refuse)
		if err != nil {
			return err
		}
		previous = prior.Request.ID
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
	result, err := tx.ExecContext(ctx, consumeUnleased, old.PermitHashes[0])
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

// Resolve a fresh one-worker plan through the original fleet approval only.
// The second, activated challenge must be exactly the one Foundation queued
// after server verification. Never substitute it on disk or accept a child
// ID directly. The common checks above consume its never-leased marker.
func (r *rolloutIntent) failedFollower(ctx context.Context, tx *sql.Tx, m domain.UpgradeMaintenance, next *rolloutIntent, refuse error) (*rolloutIntent, error) {
	if len(m.Proposals) != 1 || len(next.Request.PreflightIDs) != 1 {
		return nil, refuse
	}
	view, err := rolloutView(ctx, tx, m.FounderID, r.Request.ID, next.CreatedAt)
	if err != nil {
		return nil, err
	}
	if view.State != "blocked" || view.Reason != recoverBeforeLease || len(view.Steps) != len(r.Followers)+1 {
		return nil, refuse
	}
	fresh := m.Proposals[0].Challenge
	i := slices.IndexFunc(r.Followers, func(f rolloutFollower) bool { return f.Proposal.Challenge.TargetID == fresh.TargetID })
	if i < 0 || view.Steps[i+1].State != "failed" {
		return nil, refuse
	}
	f := r.Followers[i]
	child, err := loadRollout(ctx, tx, f.ChildID)
	if err != nil {
		return nil, err
	}
	if child == nil || child.ParentID != r.Request.ID || len(child.Followers) != 0 {
		return nil, refuse
	}
	if _, err = child.verifiedParent(ctx, tx, domain.UpgradeMaintenance{ID: f.ChildID, FounderID: m.FounderID}, next.CreatedAt); err != nil {
		return nil, err
	}
	var controlID string
	if err := tx.QueryRowContext(ctx, "SELECT value FROM settings WHERE key=?", rolloutNext+f.ChildID+":"+fresh.TargetID).Scan(&controlID); err != nil {
		return nil, err
	}
	control, err := readUpgradePreflight(ctx, tx, controlID)
	if err != nil {
		return nil, err
	}
	original := f.Proposal.Challenge
	if control.State != "completed" || control.Result == nil || control.Result.Challenge == nil ||
		control.FounderID != m.FounderID || control.FounderBindingID != r.BindingID || control.FounderGeneration != r.BindingGeneration ||
		fresh.Nonce == original.Nonce || fresh.ID == original.ID || next.Request.PreflightIDs[0] == f.PreflightID {
		return nil, refuse
	}
	actual := *control.Result.Challenge
	if actual.ID == original.ID || actual.Nonce == original.Nonce || actual.ID != view.Steps[i+1].ChallengeID {
		return nil, refuse
	}
	original.ID, original.Nonce, original.ExpiresAt = actual.ID, actual.Nonce, actual.ExpiresAt
	if actual != original {
		return nil, refuse
	}
	// Compare the old maintenance record to its resolved approval in memory.
	child.Request.Proposals[0].Challenge = actual
	child.Request.PreflightIDs[0] = controlID
	return child, nil
}
