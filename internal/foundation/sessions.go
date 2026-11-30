package foundation

import (
	"context"
	"database/sql"
	"slices"

	"github.com/thtpark/fdn/internal/domain"
)

const sessionLiveSQL = `(expires_at>? OR (expires_at=0 AND json_extract(data,'$.purpose') IN ('sharing','sharing-input') AND COALESCE(json_extract(data,'$.grant_id'),'')=''))`
const sessionOccupyingSQL = sessionLiveSQL + ` AND (COALESCE(json_extract(data,'$.purpose'),'')<>'sharing' OR COALESCE(json_extract(data,'$.input_requested_by'),'')<>'' OR COALESCE(json_extract(data,'$.input_granted'),0)<>0)`

func (s *Store) sessionAuthority(ctx context.Context, q queryer, session domain.Session) error {
	if session.InputLease() {
		return s.inputLeaseAuthority(ctx, q, session)
	}
	if session.Sharing() {
		return s.sharingSessionAuthority(ctx, q, session)
	}
	requester, err := activeIdentitySubject(ctx, q, session.RequesterID)
	if err != nil {
		return err
	}
	target, err := activeIdentitySubject(ctx, q, session.TargetID)
	if err != nil {
		return err
	}
	if _, err := assistanceScreen(target, session.Mode, session.ScreenID, session.ApplicationID, session.DesktopFallback); err != nil {
		return err
	}
	if session.GrantID != "" {
		grant, err := get[domain.AssistanceGrant](ctx, q, "assistance_grants", session.GrantID)
		if err != nil {
			return err
		}
		if grant.RequesterID != session.RequesterID || grant.TargetID != session.TargetID || grant.ProjectID != session.ProjectID ||
			grant.Mode != session.Mode || grant.Purpose != session.Purpose || (grant.Provider != "" && grant.Provider != session.Provider) ||
			grant.ScreenID != session.ScreenID || grant.ApplicationID != session.ApplicationID || grant.DesktopFallback != session.DesktopFallback {
			return domain.Fail(domain.Denied, "session is outside its persistent assistance authorization")
		}
		return s.grantAuthority(ctx, q, grant)
	}
	project, err := get[domain.Project](ctx, q, "projects", session.ProjectID)
	if err != nil {
		return err
	}
	if project.Archived || !authority(requester, project) {
		return domain.Fail(domain.Denied, "session requester no longer has project authority")
	}
	return nil
}

func (s *Store) saveSession(ctx context.Context, tx *sql.Tx, session domain.Session, actor, action string) error {
	data, err := encode(session)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO sessions(id, data, requester_id, target_id, state, expires_at) VALUES(?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET data=excluded.data, state=excluded.state`, session.ID, data, session.RequesterID, session.TargetID, session.State, session.ExpiresAt)
	if err != nil {
		return err
	}
	return s.history(ctx, tx, session.ID, actor, action, session)
}

func (s *Store) RequestSession(ctx context.Context, actor string, req domain.SessionRequest) (domain.Session, error) {
	result, err := mutate(ctx, s, actor, "session.request", req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.Session, error) {
		session := domain.Session{ID: domain.NewID("session"), RequesterID: a.ID, TargetID: req.TargetID,
			ProjectID: req.ProjectID, TaskID: req.TaskID, Mode: req.Mode, Purpose: req.Purpose,
			Provider: req.Provider, Reason: req.Reason, State: "requested", ExpiresAt: req.ExpiresAt, Revision: 1, CreatedAt: s.timestamp(),
			ScreenID: req.ScreenID, ApplicationID: req.ApplicationID, DesktopFallback: req.DesktopFallback,
			TerminalID: req.TerminalID, SelectionRevision: req.SelectionRevision}
		session.GrantID = req.GrantID
		if session.Sharing() {
			return s.requestSharingSession(ctx, tx, a, req, session)
		}
		if req.LifetimeSeconds != 0 || req.TerminalID != "" || req.SelectionRevision != 0 {
			return session, domain.Fail(domain.Invalid, "unified sharing fields require purpose sharing")
		}
		target, err := activeIdentitySubject(ctx, tx, req.TargetID)
		if err != nil {
			return session, err
		}
		if !target.Founder && req.GrantID == "" {
			return session, domain.Fail(domain.Prerequisite, "autonomous targets require a persistent Founder-issued assistance grant, not a local human consent step")
		}
		if req.GrantID != "" {
			grant, err := get[domain.AssistanceGrant](ctx, tx, "assistance_grants", req.GrantID)
			if err != nil {
				return session, err
			}
			if grant.ExpiresAt != 0 {
				session.ExpiresAt = min(session.ExpiresAt, grant.ExpiresAt)
			}
		}
		if err := s.sessionAuthority(ctx, tx, session); err != nil {
			return session, err
		}
		if req.Mode != "tmux" && req.Mode != "vnc" {
			return session, domain.Fail(domain.Invalid, "session mode must be tmux or vnc")
		}
		if req.Purpose != "terminal" && req.Purpose != "authentication" {
			return session, domain.Fail(domain.Invalid, "session purpose must be terminal or authentication")
		}
		if req.Purpose == "authentication" && !domain.ValidProvider(req.Provider) {
			return session, domain.Fail(domain.Invalid, "authentication handoff requires a supported provider")
		}
		if req.Purpose == "terminal" && req.Provider != "" {
			return session, domain.Fail(domain.Invalid, "terminal sessions do not select a provider")
		}
		if err := domain.CheckText(req.Reason, "session reason", 8192, true); err != nil {
			return session, err
		}
		if req.ExpiresAt < s.timestamp()+60 || req.ExpiresAt > s.timestamp()+900 {
			return session, domain.Fail(domain.Invalid, "session expiry must be 60-900 seconds from now")
		}
		if req.HelpMessageID != "" {
			help, err := get[domain.Message](ctx, tx, "messages", req.HelpMessageID)
			if err != nil {
				return session, err
			}
			help = messageAt(help, s.timestamp())
			scope := help.Help
			if scope == nil || help.RecipientID != a.ID || help.SenderID != req.TargetID ||
				help.Origin != "service" || !slices.Contains([]string{"authentication", "permission", "session"}, help.Kind) ||
				help.ExpiresAt <= s.timestamp() || !slices.Contains([]string{"pending", "deferred"}, help.State) ||
				scope.Mode != req.Mode || scope.Purpose != req.Purpose || scope.Provider != req.Provider ||
				scope.ProjectID != req.ProjectID || scope.TaskID != req.TaskID || scope.ScreenID != req.ScreenID ||
				scope.ApplicationID != req.ApplicationID || scope.DesktopFallback != req.DesktopFallback {
				return session, domain.Fail(domain.Denied, "help message expired, resolved or no longer matches this exact assistance scope")
			}
		}
		if req.TaskID != "" {
			task, err := get[domain.Task](ctx, tx, "tasks", req.TaskID)
			if err != nil {
				return session, err
			}
			if task.ProjectID != req.ProjectID || task.AssigneeID != req.TargetID {
				return session, domain.Fail(domain.Denied, "task must relate this project and target worker")
			}
		}
		if session.GrantID != "" {
			session.State = "consented"
		}
		if err := s.protectAuthenticationScreen(ctx, tx, a, session); err != nil {
			return session, err
		}
		return session, s.saveSession(ctx, tx, session, a.ID, "request")
	})
	if result.Sharing() {
		result.ServerObservedAt = s.timestamp()
	}
	return result, err
}

func (s *Store) ChangeSession(ctx context.Context, actor, id string, req domain.SessionChange) (domain.Session, error) {
	return mutate(ctx, s, actor, "session."+req.Action+":"+id, req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.Session, error) {
		session, err := get[domain.Session](ctx, tx, "sessions", id)
		if err != nil {
			return session, err
		}
		if session.TargetID != a.ID && session.RequesterID != a.ID && !(a.Founder && (session.Sharing() || session.InputLease())) {
			return session, domain.Fail(domain.Denied, "session is private to requester and target")
		}
		if err := expect(session.Revision, req.ExpectedRevision); err != nil {
			return session, err
		}
		terminal := slices.Contains([]string{"denied", "revoked", "closed", "expired", "failed"}, session.State)
		if terminal {
			return session, domain.Fail(domain.Conflict, "session is already retired")
		}
		if req.Action != "close" && req.Action != "revoke" && req.Action != "fail" {
			if session.Expired(s.timestamp()) {
				return session, domain.Fail(domain.Prerequisite, "session expired; request fresh consent")
			}
			if err := s.sessionAuthority(ctx, tx, session); err != nil {
				return session, err
			}
		}
		switch req.Action {
		case "fail":
			if !session.Sharing() || a.ID != session.TargetID {
				return session, domain.Fail(domain.Denied, "only the target may report a failed sharing backend")
			}
			session.State = "failed"
		case "request-input", "grant-input", "revoke-input":
			if err := s.changeSharingInput(ctx, tx, a, &session, req.Action); err != nil {
				return session, err
			}
		case "open":
			if session.InputLease() {
				return session, domain.Fail(domain.Denied, "input leases do not open independent viewers")
			}
			if a.ID != session.RequesterID {
				return session, domain.Fail(domain.Denied, "only the requester explicitly opens access")
			}
			session.OpenRequested = true
		case "consent", "deny":
			if a.ID != session.TargetID {
				return session, domain.Fail(domain.Denied, "only the target records per-session consent")
			}
			if session.State != "requested" {
				return session, domain.Fail(domain.Conflict, "consent is already decided")
			}
			session.State = "consented"
			if req.Action == "deny" {
				session.State = "denied"
			}
		case "active":
			if a.ID != session.TargetID || !session.OpenRequested || session.State != "consented" {
				return session, domain.Fail(domain.Prerequisite, "target needs consent and an explicit requester open")
			}
			session.State = "active"
		case "revoke":
			session.State = "revoked"
		case "close":
			session.State = "closed"
		default:
			return session, domain.Fail(domain.Invalid, "unsupported session action")
		}
		if req.Action == "close" || req.Action == "revoke" || req.Action == "fail" {
			if err := s.closeSharingControl(ctx, tx, a.ID, &session); err != nil {
				return session, err
			}
		}
		session.Revision++
		return session, s.saveSession(ctx, tx, session, a.ID, req.Action)
	})
}

func (s *Store) Session(ctx context.Context, actor, id string) (domain.Session, error) {
	a, err := s.actor(ctx, s.db, actor)
	if err != nil {
		return domain.Session{}, err
	}
	session, err := get[domain.Session](ctx, s.db, "sessions", id)
	if err != nil {
		return session, err
	}
	if actor != session.RequesterID && actor != session.TargetID && !(a.Founder && (session.Sharing() || session.InputLease())) {
		return domain.Session{}, domain.Fail(domain.Denied, "session is private to requester and target")
	}
	if session.Expired(s.timestamp()) && slices.Contains([]string{"requested", "consented", "active"}, session.State) {
		session.State = "expired"
	}
	if session.Sharing() || session.InputLease() {
		session.ServerObservedAt = s.timestamp()
	}
	return session, nil
}

func (s *Store) SessionAccess(ctx context.Context, actor, id, side string) (domain.Session, error) {
	session, err := s.Session(ctx, actor, id)
	if err != nil {
		return session, err
	}
	if session.InputLease() {
		return session, domain.Fail(domain.Denied, "input leases have no separate relay; use the unified sharing viewer")
	}
	if (side == "target" && actor != session.TargetID) || (side == "requester" && actor != session.RequesterID) || (side != "target" && side != "requester") {
		return session, domain.Fail(domain.Denied, "wrong relay side")
	}
	if !session.OpenRequested || (session.State != "consented" && session.State != "active") {
		return session, domain.Fail(domain.Prerequisite, "relay requires unexpired consent and explicit requester open")
	}
	return session, s.sessionAuthority(ctx, s.db, session)
}

func (s *Store) Sessions(ctx context.Context, actor string) ([]domain.Session, error) {
	if _, err := s.actor(ctx, s.db, actor); err != nil {
		return nil, err
	}
	now := s.timestamp()
	rows, err := s.db.QueryContext(ctx, "SELECT data FROM sessions WHERE (target_id = ? OR requester_id = ?) AND state IN ('requested','consented','active') AND "+sessionLiveSQL+" ORDER BY id LIMIT 200", actor, actor, now)
	if err != nil {
		return nil, err
	}
	sessions, err := scanJSON[domain.Session](rows)
	for i := range sessions {
		if sessions[i].Sharing() || sessions[i].InputLease() {
			sessions[i].ServerObservedAt = now
		}
	}
	return sessions, err
}

func (s *Store) RetireSessions(ctx context.Context) error {
	tx, finish, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer finish()
	rows, err := tx.QueryContext(ctx, "SELECT data FROM sessions WHERE state IN ('consented','active')")
	if err != nil {
		return err
	}
	sessions, err := scanJSON[domain.Session](rows)
	if err != nil {
		return err
	}
	for _, session := range sessions {
		session.State = "closed"
		session.Revision++
		if err := s.saveSession(ctx, tx, session, "foundation", "restart-retirement"); err != nil {
			return err
		}
	}
	return s.commit(ctx, tx)
}
