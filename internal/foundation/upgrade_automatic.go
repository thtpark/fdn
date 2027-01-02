package foundation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/upgrade"
)

// The current offer is a single, verified server release. No target list,
// pre-issued permits or expiring worker challenges are stored here.
const automaticKey = "upgrade-automatic-current"
const automaticClaim = "upgrade-automatic-claim:"

type automaticRelease struct {
	ID, InstanceID, FounderID, BindingID, BackupRecipient string
	FounderGeneration, BindingGeneration, FounderRevision int64
	Packages                                              []domain.UpgradeRelease
}

func splitAutomatic(req *domain.UpgradeRolloutRequest) ([]domain.UpgradeRelease, error) {
	invalid := domain.Fail(domain.Invalid, "automatic updates require one Foundation approval and the three native manifests for its exact release")
	if len(req.Proposals) != 3 || len(req.PreflightIDs) != 1 {
		return nil, invalid
	}
	primary := req.Proposals[0]
	if primary.Challenge.Role != "foundation" || !upgrade.SupportsFollowServer(primary.Release.Version) {
		return nil, invalid
	}
	platforms := map[string]bool{"linux-amd64": true, "linux-arm64": true, "darwin-arm64": true}
	var packages []domain.UpgradeRelease
	for _, p := range req.Proposals {
		r := p.Release
		p.Release = primary.Release
		if p != primary || !platforms[r.Platform] || r.Commit != primary.Release.Commit || r.Version != primary.Release.Version {
			return nil, invalid
		}
		if err := upgrade.ValidateRelease(r); err != nil {
			return nil, err
		}
		delete(platforms, r.Platform)
		packages = append(packages, r)
	}
	// The full body is bound by the immutable operation receipt. Only the server
	// has a challenge, maintenance step and post-activation verification here.
	req.Proposals = req.Proposals[:1:1]
	return packages, nil
}

func publishAutomatic(ctx context.Context, tx *sql.Tx, m domain.UpgradeMaintenance, r *rolloutIntent) error {
	p := m.Proposals[0]
	if len(m.Proposals) != 1 || p.Challenge.Role != "foundation" || len(r.VerificationIDs) != 1 ||
		p.Release.Version != domain.Version || p.Release.Commit != domain.Commit || !slices.Contains(r.AutomaticPackages, p.Release) {
		return domain.Fail(domain.Conflict, "verified release does not match the active Foundation build")
	}
	offer := automaticRelease{ID: m.ID, InstanceID: p.Challenge.InstanceID, FounderID: m.FounderID, FounderGeneration: m.FounderGeneration,
		BindingID: r.BindingID, BindingGeneration: r.BindingGeneration, FounderRevision: r.Revisions[m.FounderID],
		BackupRecipient: p.BackupRecipient, Packages: r.AutomaticPackages}
	raw, err := json.Marshal(offer)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", automaticKey, string(raw))
	return err
}

func loadAutomatic(ctx context.Context, q queryer) (*automaticRelease, error) {
	var raw string
	err := q.QueryRowContext(ctx, "SELECT value FROM settings WHERE key=?", automaticKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var offer automaticRelease
	if err = json.Unmarshal([]byte(raw), &offer); err != nil {
		return nil, err
	}
	var instance string
	err = q.QueryRowContext(ctx, "SELECT value FROM settings WHERE key='instance_id'").Scan(&instance)
	if err != nil {
		return nil, err
	}
	if offer.InstanceID != instance || len(offer.Packages) != 3 || !domain.ValidUpgradeRolloutID(offer.ID) {
		return nil, nil
	}
	for _, p := range offer.Packages {
		if p.Version != domain.Version || p.Commit != domain.Commit {
			return nil, nil
		}
	}
	return &offer, nil
}

func (o *automaticRelease) claimKey(actor string) string { return automaticClaim + o.ID + ":" + actor }

func (o *automaticRelease) covers(id string, proposals []domain.UpgradeProposal) bool {
	return o != nil && o.ID == id && len(proposals) == 1 && slices.Contains(o.Packages, proposals[0].Release) && o.BackupRecipient == proposals[0].BackupRecipient
}

// Reuse the rollout's issuer, device and mode checks, without reading the
// original cutover journal (which may include thousands of past pauses).
func (o *automaticRelease) issuer(ctx context.Context, q queryer) (domain.Agent, error) {
	r := rolloutIntent{BindingID: o.BindingID, BindingGeneration: o.BindingGeneration, Revisions: map[string]int64{o.FounderID: o.FounderRevision}}
	return r.authority(ctx, q, domain.UpgradeMaintenance{FounderID: o.FounderID, FounderGeneration: o.FounderGeneration})
}

// A newer server may start while a worker is already installing the previous
// release. Only a completed, signed claim that consumed its start lease can
// finish under the original approval. Discovery, dispatch and new leases
// always require the current offer. The native backup proof, identities,
// mode revisions and safe resumption checks still apply at closeout.
func (r *rolloutIntent) completionAuthority(ctx context.Context, q queryer, m domain.UpgradeMaintenance) (domain.Agent, error) {
	if r.ChannelID == "" {
		return r.current(ctx, q, m)
	}
	if m.State != "paused" || m.ID != r.Request.ID || len(m.Proposals) != 1 ||
		!slices.Equal(m.Proposals, r.Request.Proposals) || m.Proposals[0].Challenge.Role != "agent" {
		return domain.Agent{}, domain.Fail(domain.Denied, "the original worker claim changed")
	}
	worker := m.Proposals[0].Challenge.TargetID
	offer := automaticRelease{ID: r.ChannelID}
	var admitted bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM settings WHERE key=? AND value=?)
 AND NOT EXISTS(SELECT 1 FROM settings WHERE key=?)`, offer.claimKey(worker), m.ID, unleasedRollout+worker).Scan(&admitted); err != nil {
		return domain.Agent{}, err
	}
	if !admitted {
		return domain.Agent{}, domain.Fail(domain.Denied, "worker upgrade has no admitted native claim")
	}
	live, err := loadAutomatic(ctx, q)
	if err != nil {
		return domain.Agent{}, err
	}
	if live == nil || live.ID != r.ChannelID {
		// During a cutover the previous offer is no longer discoverable.
		// Reconstruct only the package scope of that already verified plan.
		parent, err := loadRollout(ctx, q, r.ChannelID)
		if err != nil {
			return domain.Agent{}, err
		}
		if parent == nil || parent.Request.OperationID != r.ChannelID+".automatic" || len(parent.AutomaticPackages) != 3 ||
			parent.BindingID != r.BindingID || parent.BindingGeneration != r.BindingGeneration ||
			parent.Revisions[m.FounderID] != r.Revisions[m.FounderID] {
			return domain.Agent{}, domain.Fail(domain.Denied, "the original server approval changed")
		}
		view, err := readRolloutView(ctx, q, m.FounderID, r.ChannelID, r.CreatedAt, false)
		if err != nil {
			return domain.Agent{}, err
		}
		if view.State != "completed" || !verifiedServer(view) {
			return domain.Agent{}, domain.Fail(domain.Denied, "the original server approval lacks verification")
		}
		live = &automaticRelease{ID: r.ChannelID, Packages: parent.AutomaticPackages, BackupRecipient: parent.Request.Proposals[0].BackupRecipient}
	}
	if !live.covers(r.ChannelID, m.Proposals) {
		return domain.Agent{}, domain.Fail(domain.Denied, "the approved worker package or backup recipient changed")
	}
	return r.authority(ctx, q, m)
}

func workerOffer(ctx context.Context, q queryer, a domain.Agent, platform string, now int64) (*automaticRelease, domain.UpgradeRelease, error) {
	var zero domain.UpgradeRelease
	if !domain.ValidUpgradePlatform(platform) {
		return nil, zero, domain.Fail(domain.Invalid, "unsupported worker platform")
	}
	if cert, ok := ctx.Value(identityFenceKey{}).(domain.CertificateIdentity); ok && cert.DeviceID != "" {
		return nil, zero, domain.Fail(domain.Denied, "additional devices cannot claim worker maintenance")
	}
	if a.Founder || a.Mode != "ai" {
		return nil, zero, nil
	}
	o, err := loadAutomatic(ctx, q)
	if err != nil || o == nil {
		return nil, zero, err
	}
	var claimed bool
	if err = q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM settings WHERE key=?)", o.claimKey(a.ID)).Scan(&claimed); err != nil || claimed {
		return nil, zero, err
	}
	if held, err := drainingServer(ctx, q, now); held || err != nil {
		return nil, zero, err
	}
	for _, p := range o.Packages {
		if p.Platform == platform {
			return o, p, nil
		}
	}
	return nil, zero, nil
}

func (s *Store) CurrentWorkerUpgrade(ctx context.Context, actor, platform string) (domain.UpgradeRelease, error) {
	var zero domain.UpgradeRelease
	tx, err := s.readSnapshot(ctx)
	if err != nil {
		return zero, err
	}
	defer tx.Close()
	a, err := s.actor(ctx, tx, actor)
	if err != nil {
		return zero, err
	}
	o, release, err := workerOffer(ctx, tx, a, platform, s.timestamp())
	if o != nil {
		if _, err = o.issuer(ctx, tx); err != nil {
			return zero, err
		}
	}
	return release, err
}

// A worker supplies only its own fresh native challenge and the exact offer.
// Resolve all authority, the backup recipient and the one-machine pause here,
// in the same serialized transaction as the reservation and signed request.
func (s *Store) ClaimWorkerUpgrade(ctx context.Context, actor string, req domain.UpgradeAuthorizationRequest, sign func(domain.UpgradePermit) (string, error)) (domain.UpgradePermit, error) {
	return mutate(ctx, s, actor, "upgrade.worker-claim", req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.UpgradePermit, error) {
		var zero domain.UpgradePermit
		p := req.Proposal
		c := p.Challenge
		id, ok := strings.CutSuffix(c.ID, ".0")
		now := s.timestamp()
		if !ok || !domain.ValidUpgradeRolloutID(id) || req.OperationID != c.ID+".claim" || req.ExpectedRevision != 0 || req.MaintenanceID != "" || p.BackupRecipient != "" || p.Reason != "" ||
			c.Role != "agent" || c.TargetID != a.ID || c.ExpiresAt < now+30 || c.ExpiresAt > now+900 {
			return zero, domain.Fail(domain.Invalid, "worker claim requires its own fresh native challenge without authority overrides")
		}
		o, release, err := workerOffer(ctx, tx, a, p.Release.Platform, now)
		if err != nil {
			return zero, err
		}
		if o == nil || p.Release != release || c.InstanceID != o.InstanceID {
			return zero, domain.Fail(domain.Conflict, "no unclaimed verified Foundation release matches this worker")
		}
		founder, err := o.issuer(ctx, tx)
		if err != nil {
			return zero, err
		}
		p.BackupRecipient = o.BackupRecipient
		p.Reason = "Worker requested the verified Foundation release " + o.ID
		if err := upgrade.ValidateProposal(p); err != nil {
			return zero, err
		}
		if err := upgradeQuiescent(ctx, tx, c, now); err != nil {
			return zero, err
		}
		proposals := []domain.UpgradeProposal{p}
		if err = reserveUpgradeScope(ctx, tx, proposals, stagedUpgrade, now); err != nil {
			return zero, err
		}
		m, err := s.pauseUpgradeMaintenance(ctx, tx, founder, domain.UpgradeMaintenanceRequest{ID: id, Proposals: proposals})
		if err != nil {
			return zero, err
		}
		if len(m.PausedModes) != 1 || m.PausedModes[0].AgentID != a.ID {
			return zero, domain.Fail(domain.Conflict, "worker no longer eligible for automatic maintenance")
		}
		if err = supersedeRolloutRecovery(ctx, tx, proposals); err != nil {
			return zero, err
		}
		r := rolloutIntent{ChannelID: o.ID, BindingID: o.BindingID, BindingGeneration: o.BindingGeneration, CreatedAt: now,
			Revisions: map[string]int64{o.FounderID: o.FounderRevision, a.ID: m.PausedModes[0].Revision},
			Request:   domain.UpgradeRolloutRequest{ID: id, Command: req.Command, Proposals: proposals, WindowSeconds: 900}}
		if _, err = r.current(ctx, tx, m); err != nil {
			return zero, err
		}
		raw, err := json.Marshal(r)
		if err != nil {
			return zero, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES(?,?),(?,?)", rolloutPrefix+id, string(raw), o.claimKey(a.ID), id); err != nil {
			return zero, err
		}
		if err = s.dispatchRollout(ctx, tx, founder, m, 0, sign); err != nil {
			return zero, err
		}
		m, err = readMaintenance(ctx, tx, id)
		if err != nil {
			return zero, err
		}
		msg, err := get[domain.Message](ctx, tx, "messages", m.MessageIDs[0])
		if err != nil {
			return zero, err
		}
		return *msg.Request.Action.Upgrade, nil
	})
}
