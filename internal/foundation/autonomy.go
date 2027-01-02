package foundation

import (
	"context"
	"database/sql"
	"errors"

	"github.com/thtpark/fdn/internal/domain"
)

type agentModeAuthority struct {
	ModeRevision  int64 `json:"mode_revision"`
	PauseRevision int64 `json:"pause_revision"`
}

func readAgentModeAuthority(ctx context.Context, q queryer, id string) (agentModeAuthority, error) {
	var auth agentModeAuthority
	if err := q.QueryRowContext(ctx, "SELECT value FROM settings WHERE key=?", "mode-revision:"+id).Scan(&auth.ModeRevision); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return auth, err
	}
	if err := q.QueryRowContext(ctx, "SELECT value FROM settings WHERE key=?", "pause-revision:"+id).Scan(&auth.PauseRevision); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return auth, err
	}
	return auth, nil
}

func (s *Store) Agent(ctx context.Context, actor, id string) (domain.Agent, error) {
	if _, err := s.actor(ctx, s.db, actor); err != nil {
		return domain.Agent{}, err
	}
	a, err := get[domain.Agent](ctx, s.db, "agents", id)
	if err != nil {
		return a, err
	}
	return s.projectAgentStatus(ctx, s.db, a, s.timestamp())
}

func (s *Store) SetMode(ctx context.Context, actor, id string, req domain.ModeRequest) (domain.Agent, error) {
	target, err := mutate(ctx, s, actor, "agent.mode:"+id, req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.Agent, error) {
		if !a.Founder {
			return domain.Agent{}, domain.Fail(domain.Denied, "only Founder may explicitly pause or resume an agent; delegates cannot change automation mode")
		}
		target, err := activeIdentitySubject(ctx, tx, id)
		if err != nil {
			return target, err
		}
		if err := expect(target.Revision, req.ExpectedRevision); err != nil {
			return target, err
		}
		if req.Mode != "ai" && req.Mode != "manual" {
			return target, domain.Fail(domain.Invalid, "mode must be ai or manual")
		}
		if err := domain.CheckText(req.Reason, "mode request reason", 8192, true); err != nil {
			return target, err
		}
		return s.setAgentMode(ctx, tx, target, a.ID, req.Mode, req.Reason)
	})
	if err != nil {
		return target, err
	}
	return s.projectAgentStatus(ctx, s.db, target, s.timestamp())
}

func (s *Store) setAgentMode(ctx context.Context, tx *sql.Tx, target domain.Agent, founder, mode, reason string) (domain.Agent, error) {
	target.Mode, target.ModeRequestedBy, target.ModeReason, target.ModeChangedAt = mode, founder, reason, s.timestamp()
	target.Revision++
	data, err := encode(target)
	if err != nil {
		return target, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE agents SET data=? WHERE id=?", data, target.ID); err != nil {
		return target, err
	}
	// Certificate renewal also advances Agent.Revision. Keep the revision
	// of the latest mode request separately, even for same-second re-pauses.
	if _, err := tx.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", "mode-revision:"+target.ID, target.Revision); err != nil {
		return target, err
	}
	// A later resume or certificate renewal must not hide an intervening
	// pause from a worker delivering an execution result after an outage.
	if mode == "manual" {
		if _, err := tx.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", "pause-revision:"+target.ID, target.Revision); err != nil {
			return target, err
		}
	}
	if err := s.history(ctx, tx, target.ID, founder, "mode", target, reason); err != nil {
		return target, err
	}
	if err := s.observeAgentStatusMode(ctx, tx, target, s.timestamp()); err != nil {
		return target, err
	}
	return target, s.event(ctx, tx, "agent-mode", target.ID, "", "")
}
