package foundation

import (
	"context"
	"database/sql"
	"errors"

	"github.com/thtpark/fdn/internal/domain"
)

// UpgradeRollout is a snapshot only. In particular, reading an uncertain
// submission never signs a permit, issues a preflight or repeats an install.
func (s *Store) UpgradeRollout(ctx context.Context, actor, id string) (domain.UpgradeRollout, error) {
	var zero domain.UpgradeRollout
	tx, err := s.readSnapshot(ctx)
	if err != nil {
		return zero, err
	}
	defer tx.Close()
	a, err := s.actor(ctx, tx, actor)
	if err != nil {
		return zero, err
	}
	if !a.Founder {
		return zero, domain.Fail(domain.Denied, "only the approving Founder may inspect a rollout")
	}
	return rolloutView(ctx, tx, actor, id, s.timestamp())
}

func rolloutView(ctx context.Context, q queryer, actor, id string, now int64) (domain.UpgradeRollout, error) {
	return readRolloutView(ctx, q, actor, id, now, true)
}

func readRolloutView(ctx context.Context, q queryer, actor, id string, now int64, includeFollowers bool) (domain.UpgradeRollout, error) {
	var view domain.UpgradeRollout
	if !domain.ValidUpgradeRolloutID(id) {
		return view, domain.Fail(domain.Invalid, "an exact upgrade rollout ID is required")
	}
	r, err := loadRollout(ctx, q, id)
	if err != nil {
		return view, err
	}
	if r == nil {
		return view, domain.Fail(domain.NotFound, "no Foundation rollout is recorded for this plan")
	}
	m, err := readMaintenance(ctx, q, id)
	if err != nil {
		return view, err
	}
	if m.FounderID != actor {
		return view, domain.Fail(domain.Denied, "upgrade rollout belongs to another Founder")
	}
	if len(m.MessageIDs) != len(r.Request.Proposals) || len(m.PermitHashes) != len(m.MessageIDs) || len(m.Proposals) != len(m.MessageIDs) {
		return view, domain.Fail(domain.Internal, "missing rollout target records")
	}
	view = domain.UpgradeRollout{ID: id, FounderID: actor, State: m.State, Reason: m.Reason, CreatedAt: r.CreatedAt,
		WindowSeconds: r.Request.WindowSeconds, ExpiresAt: r.expires(), Steps: make([]domain.UpgradeRolloutStep, len(m.MessageIDs))}
	if m.State == "paused" {
		view.State = "running"
	}
	if r.DrainUntil != 0 {
		if len(m.Proposals) != 1 || len(r.AutomaticPackages) != 3 || m.MessageIDs[0] != "" || m.PermitHashes[0] != "" {
			return view, domain.Fail(domain.Internal, "inconsistent server drain")
		}
		state := "waiting"
		if now > r.DrainUntil && view.State == "running" {
			view.State, view.Reason = "blocked", drainExpired
		}
		if view.State == "blocked" {
			state = "blocked"
		} else {
			view.Reason = drainWaiting
		}
		view.Steps[0] = domain.UpgradeRolloutStep{Proposal: r.Request.Proposals[0], State: state, Reason: view.Reason}
		return view, nil
	}
	if len(r.VerificationIDs) > 0 {
		if len(r.VerificationIDs) != len(m.MessageIDs) {
			return view, domain.Fail(domain.Internal, "incomplete final verification records")
		}
		if view.State == "running" {
			view.Reason = verifying
		}
	}
	for i, mid := range m.MessageIDs {
		step := domain.UpgradeRolloutStep{Proposal: r.Request.Proposals[i], MessageID: mid, PermitSHA256: m.PermitHashes[i], State: "waiting"}
		if mid != "" {
			msg, err := get[domain.Message](ctx, q, "messages", mid)
			if err != nil {
				return view, err
			}
			if msg.Request == nil || msg.Request.Action.Upgrade == nil || msg.RecipientID != step.Proposal.Challenge.TargetID ||
				msg.SenderID != actor || msg.Request.Action.Upgrade.Proposal != m.Proposals[i] || domain.Hash(msg.Request.Action.Upgrade.Signature) != step.PermitSHA256 {
				return view, domain.Fail(domain.Internal, "rollout evidence does not match the recorded request")
			}
			permit := msg.Request.Action.Upgrade
			step.State, step.Result, step.ChallengeID = msg.Request.State, msg.Request.UpgradeResult, permit.Proposal.Challenge.ID
			if step.State == "failed" || step.State == "deferred" || step.State == "declined" {
				step.Reason = msg.Request.Reason
			}
			if (step.State == "queued" || step.State == "accepted") && now+30 > min(view.ExpiresAt, permit.ExpiresAt, permit.Proposal.Challenge.ExpiresAt) {
				view.State, view.Reason = "blocked", "Start authority expired. Inspect the original request and temporary pauses before new maintenance."
			}
		} else if (i > 0 && m.MessageIDs[i-1] != "") || (i == 0 && r.ParentID != "") {
			if view.State == "blocked" {
				step.State, step.Reason = "blocked", view.Reason
			} else {
				var key string
				err := q.QueryRowContext(ctx, "SELECT value FROM settings WHERE key=?", rolloutNext+id+":"+step.Proposal.Challenge.TargetID).Scan(&key)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return view, err
				}
				if errors.Is(err, sql.ErrNoRows) && r.ParentID != "" {
					return view, domain.Fail(domain.Internal, "missing worker follow challenge")
				}
				if err == nil {
					control, err := readUpgradePreflight(ctx, q, key)
					if err != nil {
						return view, err
					}
					step.State = "preflight"
					if now >= control.ExpiresAt || now+30 > view.ExpiresAt {
						view.State, view.Reason = "blocked", "Next worker did not confirm its challenge within the approved window. Inspect the temporary pauses."
						step.State, step.Reason = view.State, view.Reason
					}
				}
			}
		}
		if len(r.VerificationIDs) > 0 {
			verification, err := readUpgradePreflight(ctx, q, r.VerificationIDs[i])
			if err != nil {
				return view, err
			}
			switch verification.State {
			case "queued":
				step.Reason = "Final verification pending."
				if m.State == "blocked" {
					step.Reason = "Final verification was not confirmed before the rollout stopped."
				} else if now >= verification.ExpiresAt && m.State == "paused" {
					view.State, view.Reason = "blocked", verifyExpired
					step.Reason = verifyExpired
				}
			case "completed":
				step.Reason = "Final verification passed."
				if !matchesRolloutProof(verification, m.Proposals[i], step.PermitSHA256, step.Result) {
					step.Reason = "Final verification differs from the installation receipt."
				}
			case "failed":
				step.Reason = "The activated receiver could not verify the installation and rollback."
			}
		}
		view.Steps[i] = step
	}
	if includeFollowers && len(r.Followers) != 0 {
		return r.fleetView(ctx, q, actor, view, now)
	}
	return view, nil
}
