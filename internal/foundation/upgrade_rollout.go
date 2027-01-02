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

// The immutable Founder scope is separate from the resolved proposals in the
// maintenance journal. A target may return a new challenge, never a new scope.
type rolloutIntent struct {
	// Only new server-only approvals have this marker. An older server may
	// already have paused workers, even when it recorded no active drain.
	IndependentServer bool                    `json:",omitempty"`
	DrainUntil        int64                   `json:",omitempty"`
	AutomaticPackages []domain.UpgradeRelease `json:",omitempty"`
	ChannelID         string                  `json:",omitempty"`
	Request           domain.UpgradeRolloutRequest
	BindingID         string
	BindingGeneration int64
	CreatedAt         int64
	Revisions         map[string]int64
	VerificationIDs   []string
	Followers         []rolloutFollower `json:",omitempty"`
	ParentID          string            `json:",omitempty"`
}

const rolloutPrefix = "upgrade-rollout:"
const rolloutControl = "upgrade-rollout-control:"
const rolloutNext = "upgrade-rollout-next:"

// Only the automatic route carries the additional Founder consent to
// publish worker packages. A plain server rollout must never grant it.
func (r *rolloutIntent) serverOnlyScope() bool {
	req := r.Request
	if r.DrainUntil != 0 || r.ChannelID != "" || r.ParentID != "" || len(r.Followers) != 0 ||
		len(r.Revisions) != 1 || len(req.PreflightIDs) != 1 || len(req.Proposals) != 1 ||
		req.Proposals[0].Challenge.Role != "foundation" {
		return false
	}
	switch req.OperationID {
	case req.ID + ".rollout":
		return len(r.AutomaticPackages) == 0
	case req.ID + ".automatic":
		return len(r.AutomaticPackages) == 3 && req.Proposals[0].Release == r.AutomaticPackages[0]
	}
	return false
}

func loadRollout(ctx context.Context, q queryer, id string) (*rolloutIntent, error) {
	var raw string
	err := q.QueryRowContext(ctx, "SELECT value FROM settings WHERE key=?", rolloutPrefix+id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r rolloutIntent
	if err = json.Unmarshal([]byte(raw), &r); err != nil {
		return nil, err
	}
	if r.Request.ID != id || len(r.Request.Proposals) == 0 || len(r.Revisions) == 0 {
		return nil, domain.Fail(domain.Internal, "incomplete upgrade rollout evidence")
	}
	if r.IndependentServer && !r.serverOnlyScope() {
		return nil, domain.Fail(domain.Internal, "inconsistent independent server approval")
	}
	return &r, nil
}

func (r *rolloutIntent) expires() int64 { return r.CreatedAt + r.Request.WindowSeconds }

func (r *rolloutIntent) current(ctx context.Context, q queryer, m domain.UpgradeMaintenance) (domain.Agent, error) {
	if m.State != "paused" {
		return domain.Agent{}, domain.Fail(domain.Conflict, "upgrade rollout is no longer active")
	}
	if r.IndependentServer && (r.Request.ID != m.ID || len(m.PausedModes) != 0 ||
		!slices.Equal(r.Request.Proposals, m.Proposals) || r.Revisions[m.FounderID] == 0) {
		return domain.Agent{}, domain.Fail(domain.Denied, "the approved server scope changed")
	}
	if r.ChannelID != "" {
		live, err := loadAutomatic(ctx, q)
		if err != nil {
			return domain.Agent{}, err
		}
		if !live.covers(r.ChannelID, m.Proposals) {
			return domain.Agent{}, domain.Fail(domain.Denied, "the verified Foundation release changed")
		}
	}
	return r.authority(ctx, q, m)
}

func (r *rolloutIntent) authority(ctx context.Context, q queryer, m domain.UpgradeMaintenance) (domain.Agent, error) {
	founder, err := activeIdentitySubject(ctx, q, m.FounderID)
	if err != nil {
		return founder, err
	}
	binding, err := get[domain.AgentIdentity](ctx, q, "agent_identities", r.BindingID)
	if err != nil {
		return founder, err
	}
	gen, active, err := agentOperationIdentity(ctx, q, founder)
	if err != nil {
		return founder, err
	}
	if !active || !founder.Founder || founder.Mode != "manual" || gen != m.FounderGeneration ||
		binding.AgentID != founder.ID || binding.State != "active" || binding.Generation != r.BindingGeneration ||
		len(m.Proposals) != len(r.Request.Proposals) {
		return founder, domain.Fail(domain.Denied, "upgrade rollout authority or Founder device changed")
	}
	for id, revision := range r.Revisions {
		a, err := activeIdentitySubject(ctx, q, id)
		if err != nil {
			return founder, err
		}
		var modeRevision int64
		if err := q.QueryRowContext(ctx, "SELECT value FROM settings WHERE key=?", "mode-revision:"+id).Scan(&modeRevision); err != nil {
			return founder, err
		}
		if a.Mode != "manual" || a.Revision < revision || modeRevision != revision {
			return founder, domain.Fail(domain.Conflict, "an upgrade pause changed during the rollout")
		}
	}
	for _, paused := range m.PausedModes {
		if r.Revisions[paused.AgentID] != paused.Revision {
			return founder, domain.Fail(domain.Denied, "the temporary pause no longer matches its original mode revision")
		}
		key, err := get[domain.AgentIdentity](ctx, q, "agent_identities", paused.AgentID)
		if err != nil {
			return founder, err
		}
		if key.AgentID != paused.AgentID || key.State != "active" || key.Generation != paused.Generation {
			return founder, domain.Fail(domain.Denied, "a paused worker identity changed")
		}
	}
	for _, p := range r.Request.Proposals {
		if p.Challenge.Role != "agent" {
			continue
		}
		key, err := get[domain.AgentIdentity](ctx, q, "agent_identities", p.Challenge.TargetID)
		if err != nil {
			return founder, err
		}
		if key.AgentID != p.Challenge.TargetID || key.State != "active" || key.Generation != p.Challenge.Generation {
			return founder, domain.Fail(domain.Denied, "a rollout worker identity changed")
		}
	}
	return founder, nil
}

// StartUpgradeRollout records the complete consent, all temporary pauses and
// the first signed request in one commit. No client is needed to advance it.
func (s *Store) StartUpgradeRollout(ctx context.Context, actor string, req domain.UpgradeRolloutRequest, sign func(domain.UpgradePermit) (string, error)) (domain.UpgradeRollout, error) {
	return s.startRollout(ctx, actor, "", req, sign)
}

// RecoverUpgradeRollout authorizes a fresh plan, never a re-delivery of the
// prior request. The operation ID binds the route even on receipt replay.
func (s *Store) RecoverUpgradeRollout(ctx context.Context, actor, previous string, req domain.UpgradeRolloutRequest, sign func(domain.UpgradePermit) (string, error)) (domain.UpgradeRollout, error) {
	if !domain.ValidUpgradeRolloutID(previous) || previous == req.ID {
		return domain.UpgradeRollout{}, domain.Fail(domain.Invalid, "recovery requires a distinct original rollout")
	}
	return s.startRollout(ctx, actor, previous, req, sign)
}

func (s *Store) startRollout(ctx context.Context, actor, previous string, req domain.UpgradeRolloutRequest, sign func(domain.UpgradePermit) (string, error)) (domain.UpgradeRollout, error) {
	operation := req.ID + ".rollout"
	automatic := previous == "" && req.OperationID == req.ID+".automatic"
	follow := previous == "" && req.OperationID == req.ID+".follow"
	if previous != "" {
		operation = req.ID + ".recover." + previous
	} else if automatic {
		operation = req.ID + ".automatic"
	} else if follow {
		operation = req.ID + ".follow"
	}
	if req.OperationID != operation {
		return domain.UpgradeRollout{}, domain.Fail(domain.Invalid, "rollout operation does not bind the exact approval")
	}
	return mutate(ctx, s, actor, "upgrade.rollout", req.Command, req, func(tx *sql.Tx, founder domain.Agent) (domain.UpgradeRollout, error) {
		var zero domain.UpgradeRollout
		if !founder.Founder || founder.Mode != "manual" {
			return zero, domain.Fail(domain.Denied, "only a manual Founder may approve an upgrade rollout")
		}
		var packages []domain.UpgradeRelease
		if automatic {
			var err error
			packages, err = splitAutomatic(&req)
			if err != nil {
				return zero, err
			}
		}
		if !domain.ValidUpgradeRolloutID(req.ID) || req.ExpectedRevision != 0 ||
			req.WindowSeconds < 900 || req.WindowSeconds > 86400 || len(req.Proposals) == 0 || len(req.Proposals) > 32 || len(req.PreflightIDs) != len(req.Proposals) {
			return zero, domain.Fail(domain.Invalid, "rollout requires an exact plan, 1-32 matching target preflights and a 15-minute to 24-hour window")
		}
		r := rolloutIntent{AutomaticPackages: packages, Request: req, BindingID: actor, CreatedAt: s.timestamp(), Revisions: map[string]int64{actor: founder.Revision}}
		r.IndependentServer = r.serverOnlyScope()
		if cert, ok := ctx.Value(identityFenceKey{}).(domain.CertificateIdentity); ok {
			r.BindingID = cert.BindingID()
		}
		for i, p := range req.Proposals {
			rec, err := readUpgradePreflight(ctx, tx, req.PreflightIDs[i])
			if err != nil {
				return zero, err
			}
			if rec.FounderID != actor || rec.FounderBindingID != r.BindingID || rec.State != "completed" ||
				rec.ExpiresAt <= r.CreatedAt || rec.Request.Native.Action != "challenge" ||
				rec.Result == nil || rec.Result.Error != nil || rec.Result.Challenge == nil || *rec.Result.Challenge != p.Challenge ||
				rec.Request.Platform != p.Release.Platform || p.BackupRecipient != req.Proposals[0].BackupRecipient ||
				p.Challenge.TargetID == actor || (i > 0 && rec.FounderGeneration != r.BindingGeneration) {
				return zero, domain.Fail(domain.Conflict, "approval differs from a current Foundation-routed target challenge or recovery recipient")
			}
			if err := s.preflightCurrent(ctx, tx, rec); err != nil {
				return zero, err
			}
			if err := upgrade.ValidatePreflightResult(rec, *rec.Result, r.CreatedAt); err != nil {
				return zero, err
			}
			r.BindingGeneration = rec.FounderGeneration
		}
		if req.Proposals[0].Challenge.ExpiresAt < s.timestamp()+30 {
			return zero, domain.Fail(domain.Conflict, "the first native challenge has too little time for a start lease")
		}
		scope := stagedUpgrade
		if r.IndependentServer {
			scope = independentServerUpgrade
		}
		if err := reserveUpgradeScope(ctx, tx, req.Proposals, scope, r.CreatedAt); err != nil {
			return zero, err
		}
		m, err := s.stageMaintenance(ctx, tx, founder, domain.UpgradeMaintenanceRequest{ID: req.ID, Proposals: slices.Clone(req.Proposals)}, r.IndependentServer)
		if err != nil {
			return zero, err
		}
		if previous != "" {
			if err := inheritRolloutPauses(ctx, tx, previous, &r, &m); err != nil {
				return zero, err
			}
		}
		if !r.IndependentServer {
			if err := supersedeRolloutRecovery(ctx, tx, m.Proposals); err != nil {
				return zero, err
			}
			for _, a := range m.PausedModes {
				r.Revisions[a.AgentID] = a.Revision
			}
			for _, p := range m.Proposals {
				if err := upgradeQuiescent(ctx, tx, p.Challenge, r.CreatedAt); err != nil {
					return zero, err
				}
				if p.Challenge.Role == "agent" {
					a, err := activeIdentitySubject(ctx, tx, p.Challenge.TargetID)
					if err != nil {
						return zero, err
					}
					r.Revisions[a.ID] = a.Revision
				}
			}
		}
		// Older agents have no marker until their first mode request. Seed
		// them once in the same transaction as the approved pauses.
		for id, revision := range r.Revisions {
			if _, err := tx.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO NOTHING", "mode-revision:"+id, revision); err != nil {
				return zero, err
			}
			var marker int64
			if err := tx.QueryRowContext(ctx, "SELECT value FROM settings WHERE key=?", "mode-revision:"+id).Scan(&marker); err != nil {
				return zero, err
			}
			r.Revisions[id] = marker
		}
		if follow {
			if err := r.stageFollowers(ctx, tx, &m); err != nil {
				return zero, err
			}
		}
		if _, err := r.current(ctx, tx, m); err != nil {
			return zero, err
		}
		raw, err := json.Marshal(r)
		if err != nil {
			return zero, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES(?,?)", rolloutPrefix+m.ID, string(raw)); err != nil {
			return zero, err
		}
		if err = s.dispatchRollout(ctx, tx, founder, m, 0, sign); err != nil {
			return zero, err
		}
		return rolloutView(ctx, tx, actor, m.ID, s.timestamp())
	})
}

func (s *Store) dispatchRollout(ctx context.Context, tx *sql.Tx, founder domain.Agent, m domain.UpgradeMaintenance, i int, sign func(domain.UpgradePermit) (string, error)) error {
	if sign == nil {
		return domain.Fail(domain.Prerequisite, "rollout authorization signer unavailable")
	}
	p := m.Proposals[i]
	r, err := loadRollout(ctx, tx, m.ID)
	if err != nil {
		return err
	}
	permit, err := s.authorizeUpgrade(ctx, tx, founder, domain.UpgradeAuthorizationRequest{Proposal: p, MaintenanceID: m.ID}, r, sign)
	if err != nil {
		return err
	}
	if i == 0 && p.Challenge.Role == "agent" && needsRolloutVerification(p.Release.Version) {
		// Only a positive, still-unconsumed marker proves a start lease was
		// never returned. Old databases and unrelated receipts cannot opt in.
		hash := domain.Hash(permit.Signature)
		for _, target := range m.Proposals {
			if _, err = tx.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES(?,?)", unleasedRollout+target.Challenge.TargetID, hash); err != nil {
				return err
			}
		}
	}
	origin, body := "human", "Founder approved Foundation "+p.Release.Version+" in rollout "+m.ID+". Verify the signed request, local policy and current safety before installation."
	if r != nil && r.ChannelID != "" {
		origin, body = "service", "Worker claimed verified Foundation "+p.Release.Version+" for local installation."
	}
	_, err = s.sendMessage(ctx, tx, founder, domain.MessageRequest{
		RecipientID: p.Challenge.TargetID, Origin: origin, Kind: "request", ResponseRequest: true,
		Body:    body,
		Request: &domain.MessageAction{Kind: "upgrade", Upgrade: &permit, Dependencies: slices.Clone(m.MessageIDs[:i])},
	})
	return err
}

// Failed admission must not unwind a preceding target's verified result.
// A database failure remains a transaction error, never a false acknowledgement.
func (s *Store) blockRollout(ctx context.Context, tx *sql.Tx, m domain.UpgradeMaintenance, previous domain.Message, cause error) error {
	var fault *domain.Fault
	if !errors.As(cause, &fault) || fault.Code == domain.Internal {
		return cause
	}
	if len(m.Proposals) == 1 && m.Proposals[0].Challenge.Role == "agent" && m.MessageIDs[0] == "" {
		return s.finishMaintenance(ctx, tx, m, previous, "blocked", fault.Message+" This worker remains paused.")
	}
	return s.finishMaintenance(ctx, tx, m, previous, "blocked", fault.Message+" No further installations or mode changes were requested.")
}

// Called only after completeMaintenance has checked all typed results through i-1.
func (s *Store) nextRolloutChallenge(ctx context.Context, tx *sql.Tx, m domain.UpgradeMaintenance, r *rolloutIntent, i int, previous domain.Message) error {
	if (i == 0 && r.ParentID == "") || (i > 0 && m.MessageIDs[i-1] != previous.ID) || m.PermitHashes[i] != "" {
		return domain.Fail(domain.Conflict, "unexpected rollout cursor")
	}
	if r.expires() < s.timestamp()+30 {
		return s.blockRollout(ctx, tx, m, previous, domain.Fail(domain.Conflict, "The Founder-approved rollout window ended."))
	}
	founder, err := r.current(ctx, tx, m)
	if err != nil {
		return s.blockRollout(ctx, tx, m, previous, err)
	}
	p := r.Request.Proposals[i]
	if p != m.Proposals[i] || p.Challenge.Role != "agent" {
		return s.blockRollout(ctx, tx, m, previous, domain.Fail(domain.Conflict, "Approved rollout scope changed."))
	}
	request := domain.UpgradePreflightRequest{
		Command: domain.Command{OperationID: domain.NewID("op")}, InstanceID: p.Challenge.InstanceID,
		TargetID: p.Challenge.TargetID, Role: "agent", Platform: p.Release.Platform,
		Native: domain.UpgradeNativeRequest{Action: "challenge", ID: domain.NewID("upgrade") + ".0"},
	}
	if err := upgrade.ValidatePreflight(request); err != nil {
		return s.blockRollout(ctx, tx, m, previous, err)
	}
	control, err := s.queueUpgradePreflight(ctx, tx, founder, r.BindingID, request, s.timestamp(), false)
	if err != nil {
		return s.blockRollout(ctx, tx, m, previous, err)
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES(?,?),(?,?)", rolloutControl+control.ID, m.ID, rolloutNext+m.ID+":"+p.Challenge.TargetID, control.ID)
	return err
}

func (s *Store) admitRolloutStep(ctx context.Context, tx *sql.Tx, control domain.UpgradePreflight, sign func(domain.UpgradePermit) (string, error)) error {
	var id string
	err := tx.QueryRowContext(ctx, "SELECT value FROM settings WHERE key=?", rolloutControl+control.ID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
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
	if m.State != "paused" {
		return nil
	}
	i := slices.Index(m.MessageIDs, "")
	if r == nil || i < 0 || i >= len(r.Request.Proposals) || m.PermitHashes[i] != "" {
		return domain.Fail(domain.Conflict, "unexpected rollout preflight cursor")
	}
	var predecessor string
	if i == 0 {
		predecessor, err = r.verifiedParent(ctx, tx, m, s.timestamp())
		if err != nil {
			return err
		}
	} else {
		predecessor = m.MessageIDs[i-1]
	}
	prev, err := get[domain.Message](ctx, tx, "messages", predecessor)
	if err != nil {
		return err
	}
	block := func(reason string) error {
		return s.blockRollout(ctx, tx, m, prev, domain.Fail(domain.Conflict, reason))
	}
	if control.State != "completed" || control.Result == nil || control.Result.Challenge == nil || control.FounderID != m.FounderID ||
		control.FounderBindingID != r.BindingID || control.FounderGeneration != r.BindingGeneration {
		return block("The next worker could not confirm its fresh native challenge.")
	}
	if s.timestamp()+30 > min(r.expires(), control.Result.Challenge.ExpiresAt) {
		return block("The Founder-approved rollout window ended.")
	}
	founder, err := r.current(ctx, tx, m)
	if err != nil {
		return s.blockRollout(ctx, tx, m, prev, err)
	}
	p := r.Request.Proposals[i]
	var expectedControl string
	if err := tx.QueryRowContext(ctx, "SELECT value FROM settings WHERE key=?", rolloutNext+id+":"+p.Challenge.TargetID).Scan(&expectedControl); err != nil {
		return err
	}
	if expectedControl != control.ID {
		return block("The returned challenge is not the approved next preflight.")
	}
	next := *control.Result.Challenge
	expected := p.Challenge
	if p != m.Proposals[i] || next.Nonce == expected.Nonce || next.ID == expected.ID || control.Result.Platform != p.Release.Platform {
		return block("The next worker did not return a distinct challenge for the approved platform.")
	}
	expected.ID, expected.Nonce, expected.ExpiresAt = next.ID, next.Nonce, next.ExpiresAt
	if next != expected {
		return block("The worker identity, installed source or native policy changed before admission.")
	}
	// Only the per-step challenge changes. Never renew or replace a permit.
	if _, err = tx.ExecContext(ctx, "SAVEPOINT rollout_step"); err != nil {
		return err
	}
	m.Proposals[i].Challenge = next
	if err = saveMaintenance(ctx, tx, m); err == nil {
		err = s.dispatchRollout(ctx, tx, founder, m, i, sign)
	}
	if err != nil {
		if _, rollbackErr := tx.ExecContext(ctx, "ROLLBACK TO rollout_step"); rollbackErr != nil {
			return rollbackErr
		}
		m.Proposals[i] = p
		return s.blockRollout(ctx, tx, m, prev, err)
	}
	_, err = tx.ExecContext(ctx, "RELEASE rollout_step")
	return err
}

// Enforce the distinct consent deadline and pause evidence at the last live
// authority check, even for a permit issued just before the deadline.
func (s *Store) checkRolloutStart(ctx context.Context, q queryer, p domain.UpgradePermit, now int64, transitioningID string) error {
	var id string
	hash := domain.Hash(p.Signature)
	err := q.QueryRowContext(ctx, "SELECT value FROM settings WHERE key=?", "upgrade-maintenance-permit:"+hash).Scan(&id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var r *rolloutIntent
	if id != "" {
		r, err = loadRollout(ctx, q, id)
		if err != nil {
			return err
		}
	}
	// A lease is the final admission check. Message transitions alone do
	// not grant a lease or change the scope of a previously recorded plan.
	if transitioningID == "" && (r == nil || !r.IndependentServer) {
		if err := upgradeQuiescent(ctx, q, p.Proposal.Challenge, now); err != nil {
			return err
		}
	}
	if r == nil {
		err := reserveUpgradeScope(ctx, q, []domain.UpgradeProposal{p.Proposal}, immediateUpgrade, now)
		if err != nil && domain.AsFault(err).Code == domain.Conflict {
			return domain.Fail(domain.Denied, "this target is reserved by a current rollout")
		}
		return err
	}
	m, err := readMaintenance(ctx, q, id)
	if err != nil {
		return err
	}
	i := slices.Index(m.PermitHashes, hash)
	if now+30 > min(r.expires(), p.ExpiresAt, p.Proposal.Challenge.ExpiresAt) || i < 0 || m.MessageIDs[i] == "" || m.Proposals[i] != p.Proposal {
		return domain.Fail(domain.Denied, "rollout start is expired or outside the approved sequence")
	}
	if _, err = r.current(ctx, q, m); err != nil {
		if fault := domain.AsFault(err); fault.Code == domain.Conflict || fault.Code == domain.NotFound {
			return domain.Fail(domain.Denied, "rollout authority or a temporary pause changed")
		}
		return err
	}
	if transitioningID != "" {
		if transitioningID != m.MessageIDs[i] {
			return domain.Fail(domain.Denied, "rollout admission belongs to another request")
		}
		return nil
	}
	msg, err := get[domain.Message](ctx, q, "messages", m.MessageIDs[i])
	if err != nil {
		return err
	}
	if msg.Request == nil || msg.Request.State != "executing" || msg.Request.Action.Upgrade == nil || *msg.Request.Action.Upgrade != p {
		return domain.Fail(domain.Denied, "rollout permit is not the admitted executing request")
	}
	return nil
}
