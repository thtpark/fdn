package foundation

import (
	"context"

	"github.com/thtpark/fdn/internal/domain"
)

type upgradeReservation int

const (
	immediateUpgrade upgradeReservation = iota
	stagedUpgrade
	independentServerUpgrade
)

// Legacy server steps pause the fleet. Worker-only plans reserve just their
// own targets, including those whose permits have not yet been issued.
func overlapsMaintenance(proposals []domain.UpgradeProposal, c domain.UpgradeChallenge) bool {
	for _, p := range proposals {
		if c.Role == "foundation" || p.Challenge.Role == "foundation" || p.Challenge.TargetID == c.TargetID {
			return true
		}
	}
	return false
}

func activeMaintenance(ctx context.Context, q queryer, m domain.UpgradeMaintenance, now int64) (bool, error) {
	r, err := loadRollout(ctx, q, m.ID)
	if err != nil {
		return false, err
	}
	if r != nil {
		// The projection includes both next-challenge and queued start
		// deadlines. An executing job stays live until its actual result.
		view, err := rolloutView(ctx, q, m.FounderID, m.ID, now)
		return view.State == "running", err
	}
	for i, p := range m.Proposals {
		if p.Challenge.ExpiresAt > now {
			return true, nil
		}
		if i < len(m.MessageIDs) && m.MessageIDs[i] != "" {
			msg, err := get[domain.Message](ctx, q, "messages", m.MessageIDs[i])
			if err != nil {
				return false, err
			}
			if msg.Request != nil && msg.Request.State == "executing" {
				return true, nil
			}
		}
	}
	return false, nil
}

// Called inside the serial write transaction, before any pause or signature.
// Legacy submissions keep their existing semantics against each other.
func reserveUpgradeScope(ctx context.Context, tx queryer, proposals []domain.UpgradeProposal, reservation upgradeReservation, now int64) error {
	staged := reservation != immediateUpgrade
	busy := domain.Fail(domain.Conflict, "another active maintenance request covers this upgrade target")
	scope, permit, executing := "", "", ""
	args := []any{staged}
	permitArgs, executingArgs := []any{now}, []any{}
	if reservation == independentServerUpgrade {
		// The Foundation target is always first, even in older combined
		// plans. Restrict all three SQL17 indexes to server maintenance.
		scope = " AND " + maintenanceScope + "='' AND json_extract(value,'$.proposals[0].challenge.role')='foundation'"
		permit = " AND " + permitScope + "=''"
		executing = " AND " + executingScope + "=''"
	} else if len(proposals) == 1 && proposals[0].Challenge.Role == "agent" {
		id := proposals[0].Challenge.TargetID
		scope = " AND " + maintenanceScope + " IN ('',?)"
		permit = " AND " + permitScope + " IN ('',?)"
		executing = " AND " + executingScope + " IN ('',?)"
		args = append(args, id)
		permitArgs, executingArgs = append(permitArgs, id), []any{id}
	}
	rows, err := tx.QueryContext(ctx, `SELECT m.value FROM settings m
		WHERE m.key GLOB 'upgrade-maintenance:*' AND json_extract(m.value,'$.state')='paused'
		AND (? OR EXISTS (SELECT 1 FROM settings r WHERE r.key='upgrade-rollout:'||json_extract(m.value,'$.id')))`+scope, args...)
	if err != nil {
		return err
	}
	batches, err := scanJSON[domain.UpgradeMaintenance](rows)
	if err != nil {
		return err
	}
	for _, m := range batches {
		for _, p := range m.Proposals {
			if overlapsMaintenance(proposals, p.Challenge) {
				active, err := activeMaintenance(ctx, tx, m, now)
				if err != nil {
					return err
				}
				if active {
					return busy
				}
				break
			}
		}
	}
	if !staged {
		return nil
	}
	// Both standalone and batch-bound legacy permits can still have
	// start authority after a batch becomes terminal. Include the last
	// possible 30-second lease. Never expire an executing request.
	rows, err = tx.QueryContext(ctx, `SELECT value FROM settings p
		WHERE p.key GLOB 'upgrade-permit:*'
		AND NOT EXISTS (SELECT 1 FROM settings b JOIN settings r ON r.key='upgrade-rollout:'||b.value
			WHERE b.key='upgrade-maintenance-permit:'||substr(p.key,length('upgrade-permit:')+1))
		AND min(json_extract(value,'$.expires_at'),json_extract(value,'$.proposal.challenge.expires_at'))+30>?`+permit+`
		UNION ALL SELECT json_extract(data,'$.request.action.upgrade') FROM messages
		WHERE json_extract(data,'$.request.state')='executing' AND json_extract(data,'$.request.action.kind')='upgrade'`+executing, append(permitArgs, executingArgs...)...)
	if err != nil {
		return err
	}
	permits, err := scanJSON[domain.UpgradePermit](rows)
	if err != nil {
		return err
	}
	for _, p := range permits {
		if overlapsMaintenance(proposals, p.Proposal.Challenge) {
			return busy
		}
	}
	return nil
}
