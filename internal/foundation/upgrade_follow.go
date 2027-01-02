package foundation

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/upgrade"
)

// A .follow approval is one exact server-first plan. Its initial transaction
// authenticates *every* preflight and reserves the entire fleet. Only the server
// receives a permit. No receiver can authorize itself from a version string.
type rolloutFollower struct {
	Proposal    domain.UpgradeProposal
	PreflightID string
	ChildID     string
}

func (r *rolloutIntent) stageFollowers(ctx context.Context, tx *sql.Tx, m *domain.UpgradeMaintenance) error {
	req := &r.Request
	if len(req.Proposals) < 2 || req.Proposals[0].Challenge.Role != "foundation" || !upgrade.SupportsFollowServer(req.Proposals[0].Release.Version) {
		return domain.Fail(domain.Invalid, "following an update requires a verifiable server installation and at least one AI worker")
	}
	for i, p := range req.Proposals[1:] {
		if p.Challenge.Role != "agent" || !slices.ContainsFunc(m.PausedModes, func(a domain.UpgradePausedMode) bool {
			return a.AgentID == p.Challenge.TargetID && a.Generation == p.Challenge.Generation && a.PriorMode == "ai"
		}) {
			return domain.Fail(domain.Conflict, "only currently enrolled AI workers can follow an approved server update")
		}
		r.Followers = append(r.Followers, rolloutFollower{Proposal: p, PreflightID: req.PreflightIDs[i+1]})
	}
	// Keep every original pause with the server through final verification.
	req.Proposals, req.PreflightIDs = req.Proposals[:1], req.PreflightIDs[:1]
	m.Proposals, m.MessageIDs, m.PermitHashes = m.Proposals[:1], m.MessageIDs[:1], m.PermitHashes[:1]
	return saveMaintenance(ctx, tx, *m)
}

// Called inside the transaction accepting the activated server's final proof.
// Transfer each selected pause to a disjoint one-worker rollout. A receiver
// claims its own fresh challenge, permit and start lease independently, even if
// the Founder goes offline or a different worker fails. The clock never resets.
func (s *Store) startFollowers(ctx context.Context, tx *sql.Tx, founder domain.Agent, m domain.UpgradeMaintenance, r *rolloutIntent, trigger domain.Message, candidates []domain.Agent) error {
	if len(r.VerificationIDs) != 1 || len(m.MessageIDs) != 1 || m.MessageIDs[0] != trigger.ID || r.Request.OperationID != m.ID+".follow" {
		return domain.Fail(domain.Internal, "unexpected follow-server approval")
	}
	if s.timestamp()+30 > r.expires() {
		return s.blockRollout(ctx, tx, m, trigger, domain.Fail(domain.Conflict, "The approved worker start window ended before server verification."))
	}
	selected := make(map[string]domain.UpgradePausedMode)
	for _, child := range r.Followers {
		id := child.Proposal.Challenge.TargetID
		i := slices.IndexFunc(m.PausedModes, func(p domain.UpgradePausedMode) bool { return p.AgentID == id })
		if child.ChildID != "" || i < 0 || !slices.ContainsFunc(candidates, func(a domain.Agent) bool { return a.ID == id }) {
			return s.blockRollout(ctx, tx, m, trigger, domain.Fail(domain.Conflict, "A worker no longer has its original temporary pause."))
		}
		selected[id] = m.PausedModes[i]
	}
	for _, a := range candidates {
		if _, ok := selected[a.ID]; !ok {
			if _, err := s.setAgentMode(ctx, tx, a, m.FounderID, "ai", "Verified server update "+m.ID+" completed. Restoring prior AI intent."); err != nil {
				return err
			}
		}
	}
	for i, f := range r.Followers {
		id := domain.NewID("upgrade")
		pause := selected[f.Proposal.Challenge.TargetID]
		child := domain.UpgradeMaintenance{ID: id, FounderID: m.FounderID, FounderGeneration: m.FounderGeneration,
			State: "paused", Proposals: []domain.UpgradeProposal{f.Proposal}, PausedModes: []domain.UpgradePausedMode{pause},
			MessageIDs: make([]string, 1), PermitHashes: make([]string, 1)}
		intent := rolloutIntent{ParentID: m.ID, BindingID: r.BindingID, BindingGeneration: r.BindingGeneration, CreatedAt: r.CreatedAt,
			Revisions: map[string]int64{founder.ID: r.Revisions[founder.ID], pause.AgentID: pause.Revision},
			Request: domain.UpgradeRolloutRequest{ID: id, Command: r.Request.Command, WindowSeconds: r.Request.WindowSeconds,
				Proposals: child.Proposals, PreflightIDs: []string{f.PreflightID}}}
		raw, err := json.Marshal(intent)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES(?,?)", rolloutPrefix+id, string(raw)); err != nil {
			return err
		}
		if err = saveMaintenance(ctx, tx, child); err != nil {
			return err
		}
		r.Followers[i].ChildID = id
		if err = s.nextRolloutChallenge(ctx, tx, child, &intent, 0, trigger); err != nil {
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
	return s.finishMaintenance(ctx, tx, m, trigger, "completed", followersStarted)
}

const (
	followersStarted = "Server verified. Each selected worker now checks its own installation request."
	followerCapacity = "This worker ran out of space before its start lease. It remains paused. Check the group status after the other installations finish."
)

// The parent approval is immutable. Recheck its final verification and exact
// association before admitting the fresh challenge returned by a follower.
func (r *rolloutIntent) verifiedParent(ctx context.Context, q queryer, m domain.UpgradeMaintenance, now int64) (string, error) {
	bad := domain.Fail(domain.Conflict, "the worker is missing its verified server approval")
	if !domain.ValidUpgradeRolloutID(r.ParentID) || len(r.Request.Proposals) != 1 || len(r.Request.PreflightIDs) != 1 {
		return "", bad
	}
	parent, err := loadRollout(ctx, q, r.ParentID)
	if err != nil {
		return "", err
	}
	if parent == nil || parent.Request.OperationID != r.ParentID+".follow" || parent.BindingID != r.BindingID || parent.BindingGeneration != r.BindingGeneration || parent.CreatedAt != r.CreatedAt || parent.expires() != r.expires() ||
		!slices.Contains(parent.Followers, rolloutFollower{ChildID: m.ID, Proposal: r.Request.Proposals[0], PreflightID: r.Request.PreflightIDs[0]}) {
		return "", bad
	}
	view, err := readRolloutView(ctx, q, m.FounderID, r.ParentID, now, false)
	if err != nil {
		return "", err
	}
	if view.State != "completed" || !verifiedServer(view) {
		return "", bad
	}
	return view.Steps[0].MessageID, nil
}

func verifiedServer(v domain.UpgradeRollout) bool {
	if len(v.Steps) != 1 {
		return false
	}
	step := v.Steps[0]
	return step.Proposal.Challenge.Role == "foundation" && step.State == "completed" && step.Reason == "Final verification passed." && step.Result != nil && step.Result.ResumeSafe
}

// Status is a projection only. A failure does not hide sibling activity and
// terminal success requires every activated receiver's own proof.
func (r *rolloutIntent) fleetView(ctx context.Context, q queryer, actor string, view domain.UpgradeRollout, now int64) (domain.UpgradeRollout, error) {
	bad := domain.Fail(domain.Internal, "inconsistent worker follow records")
	serverDone := view.State == "completed"
	if serverDone && !verifiedServer(view) {
		return view, bad
	}
	running, blocked := false, 0
	var recovery string
	for _, f := range r.Followers {
		if !serverDone {
			if f.ChildID != "" {
				return view, bad
			}
			state := "waiting"
			if view.State == "blocked" {
				state = "blocked"
			}
			view.Steps = append(view.Steps, domain.UpgradeRolloutStep{State: state, Proposal: f.Proposal})
			continue
		}
		child, err := readRolloutView(ctx, q, actor, f.ChildID, now, false)
		if err != nil {
			return view, err
		}
		if len(child.Steps) != 1 || child.Steps[0].Proposal != f.Proposal || child.CreatedAt != view.CreatedAt || child.ExpiresAt != view.ExpiresAt {
			return view, bad
		}
		step := child.Steps[0]
		switch child.State {
		case "running":
			running = true
		case "blocked":
			blocked++
			if child.Reason == followerCapacity && step.State == "failed" && step.Result == nil && upgrade.IsCapacityRefusal(step.Reason) {
				recovery = recoverBeforeLease
			}
			if step.State == "completed" || step.State == "queued" || step.State == "accepted" {
				// A successful disk check does not override a changed pause,
				// and expired start authority must not look like a queue.
				step.Reason = "Blocked. " + child.Reason
			} else if step.Reason == "" {
				step.Reason = child.Reason
			}
		case "completed":
			if step.State != "completed" || step.Reason != "Final verification passed." {
				return view, bad
			}
		default:
			return view, bad
		}
		view.Steps = append(view.Steps, step)
	}
	if serverDone {
		switch {
		case running:
			view.State, view.Reason = "running", "Workers are updating independently after server verification."
		case blocked == 1 && recovery != "":
			view.State, view.Reason = "blocked", recovery
		case blocked > 0:
			view.State, view.Reason = "blocked", "One or more workers need attention. Inspect their individual receipts."
		default:
			view.Reason = "Server and worker installations verified."
		}
	}
	return view, nil
}
