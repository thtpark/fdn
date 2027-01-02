package foundation

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
)

func (s *Store) SendMessage(ctx context.Context, actor string, req domain.MessageRequest) (domain.Message, error) {
	return mutate(ctx, s, actor, "message.send", req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.Message, error) {
		return s.sendMessage(ctx, tx, a, req)
	})
}

func (s *Store) sendMessage(ctx context.Context, tx *sql.Tx, a domain.Agent, req domain.MessageRequest) (domain.Message, error) {
	if req.RecipientID == a.ID {
		return domain.Message{}, domain.Fail(domain.Invalid, "messages to yourself are not allowed; choose another recipient")
	}
	if err := domain.CheckText(req.Body, "message body", 32768, len(req.AttachmentIDs) == 0); err != nil {
		return domain.Message{}, err
	}
	action, system, err := s.prepareMessageAction(ctx, tx, a, req)
	if err != nil {
		return domain.Message{}, err
	}
	if !system {
		if _, err := activeIdentitySubject(ctx, tx, req.RecipientID); err != nil {
			return domain.Message{}, err
		}
	}
	if !slices.Contains([]string{"human", "ai", "service"}, req.Origin) || !slices.Contains([]string{"direct", "request", "authentication", "permission", "session"}, req.Kind) {
		return domain.Message{}, domain.Fail(domain.Invalid, "message requires a supported declared origin and kind")
	}
	if req.Kind == "permission" && req.Origin != "service" {
		return domain.Message{}, domain.Fail(domain.Invalid, "permission handoffs require service origin")
	}
	if req.Kind != "direct" && req.Kind != "request" && req.ResponseRequest {
		return domain.Message{}, domain.Fail(domain.Invalid, "protected handoffs cannot request automatic AI responses")
	}
	now := s.timestamp()
	expiresAt := req.ExpiresAt
	if req.Kind == "authentication" || req.Kind == "permission" {
		if expiresAt == 0 {
			expiresAt = now + domain.AuthenticationRequestTTL
		}
		if expiresAt <= now || expiresAt > now+domain.AuthenticationRequestTTL {
			return domain.Message{}, domain.Fail(domain.Invalid, "authentication and permission message expiry must be in the next 900 seconds")
		}
	} else if expiresAt != 0 {
		return domain.Message{}, domain.Fail(domain.Invalid, "only authentication and permission messages may set an expiry")
	}
	m := domain.Message{ID: domain.NewOrderedID("message"), SenderID: a.ID, RecipientID: req.RecipientID, Body: req.Body,
		Origin: req.Origin, Kind: req.Kind, Urgent: req.Urgent, ResponseRequest: req.ResponseRequest, State: "pending", CreatedAt: now, ExpiresAt: expiresAt, Revision: 1}
	if req.Help != nil {
		if req.Origin != "service" || (req.Kind != "authentication" && req.Kind != "permission") ||
			req.Help.Mode != "tmux" || req.Help.ScreenID != "" || req.Help.ApplicationID != "" || req.Help.DesktopFallback ||
			(req.Help.Purpose != "authentication" && req.Help.Purpose != "terminal") ||
			(req.Help.Purpose == "authentication" && !domain.ValidProvider(req.Help.Provider)) ||
			(req.Help.Purpose == "terminal" && req.Help.Provider != "") {
			return m, domain.Fail(domain.Invalid, "protected local help requires an exact terminal/provider scope; screen help uses assistance request")
		}
		m.Help = req.Help
		m.ServerObservedAt = now
	}
	if len(req.AttachmentIDs) != 0 {
		if system || (req.Kind != "direct" && req.Kind != "request") {
			return m, domain.Fail(domain.Invalid, "attachments are limited to ordinary private agent messages")
		}
		m.Attachments, err = s.resolveAttachments(ctx, tx, a.ID, req.RecipientID, req.AttachmentIDs)
		if err != nil {
			return m, err
		}
	}
	if err := checkInlineAttachments(m.Body, m.Attachments); err != nil {
		return m, err
	}
	m.ThreadID, m.Request, m.Insistence = m.ID, action, req.Insistence
	if req.ReplyToID != "" {
		parent, err := get[domain.Message](ctx, tx, "messages", req.ReplyToID)
		if err != nil {
			return domain.Message{}, err
		}
		if parent.Kind == "agent-operation" || parent.AgentOperation != nil ||
			!((parent.SenderID == a.ID && parent.RecipientID == req.RecipientID) || (parent.RecipientID == a.ID && parent.SenderID == req.RecipientID)) {
			return domain.Message{}, domain.Fail(domain.Denied, "reply must stay between the original private message parties")
		}
		if req.Insistence && (parent.Request == nil || parent.SenderID != a.ID || action == nil) {
			return domain.Message{}, domain.Fail(domain.Denied, "only the issuer may insist through a new independently authorized request")
		}
		m.ThreadID, m.ReplyToID = parent.ThreadID, parent.ID
		if m.ThreadID == "" {
			m.ThreadID = parent.ID
		}
	} else if req.Insistence {
		return domain.Message{}, domain.Fail(domain.Invalid, "insistence requires a linked earlier request")
	}
	if req.Kind == "authentication" || req.Kind == "permission" {
		cause := "protected-" + req.Kind
		taskOrAction := "notice:" + m.ID
		summary := req.Kind + " handoff notice"
		if m.Help != nil && m.Help.Provider != "" {
			cause = req.Kind + ":" + m.Help.Provider
			taskOrAction = "provider:" + m.Help.Provider + ":notice:" + m.ID
			summary = req.Kind + " handoff for " + m.Help.Provider
		}
		attachProtectedAlertMeta(&m, "private", a.ID, cause, taskOrAction, summary)
	}
	if _, err := insertMessage(ctx, tx, m); err != nil {
		return m, err
	}
	if err := s.maintenanceMessage(ctx, tx, m); err != nil {
		return m, err
	}
	return m, s.recordReplyLoop(ctx, tx, m)
}

func insertMessage(ctx context.Context, tx *sql.Tx, m domain.Message) (domain.Message, error) {
	data, err := encode(m)
	if err != nil {
		return m, err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO messages(id, data, sender_id, recipient_id, state, urgent) VALUES(?, ?, ?, ?, ?, ?)", m.ID, data, m.SenderID, m.RecipientID, m.State, m.Urgent)
	return m, err
}

// Only the help transaction assigns this namespace; clients cannot choose IDs.
func assistanceHelpMessage(m domain.Message) bool {
	return m.Kind == "session" && m.Origin == "service" && strings.HasPrefix(m.ID, "message_help_")
}

func messageAt(m domain.Message, now int64) domain.Message {
	if m.Help != nil {
		m.ServerObservedAt = now
	}
	if m.Kind == "authentication" || m.Kind == "authentication-refresh" || m.Kind == "permission" || assistanceHelpMessage(m) {
		if m.ExpiresAt == 0 {
			m.ExpiresAt = m.CreatedAt + domain.AuthenticationRequestTTL
		}
		if m.ExpiresAt <= now && (m.State == "pending" || m.State == "deferred") {
			m.State = "expired"
		}
	}
	return m
}

func (s *Store) Message(ctx context.Context, actor, id string) (domain.Message, error) {
	if _, err := s.actor(ctx, s.db, actor); err != nil {
		return domain.Message{}, err
	}
	m, err := get[domain.Message](ctx, s.db, "messages", id)
	if err != nil {
		return m, err
	}
	if m.SenderID != actor && m.RecipientID != actor {
		return domain.Message{}, domain.Fail(domain.Denied, "message is private to its sender and recipient")
	}
	if m.Kind == "agent-operation" || m.AgentOperation != nil {
		return domain.Message{}, domain.Fail(domain.Denied, "protected runtime controls require the agent-operation endpoint")
	}
	return messageAt(m, s.timestamp()), nil
}

func (s *Store) Inbox(ctx context.Context, actor, cursor string, limit int, urgent bool) (domain.Page[domain.Message], error) {
	page := domain.Page[domain.Message]{Items: []domain.Message{}}
	if _, err := s.actor(ctx, s.db, actor); err != nil {
		return page, err
	}
	limit, err := limitSize(limit)
	if err != nil {
		return page, err
	}
	key := "inbox"
	if urgent {
		key += ":urgent"
	}
	last, err := readCursor(cursor, actor, key)
	if err != nil {
		return page, err
	}
	now := s.timestamp()
	query := `SELECT data FROM messages WHERE recipient_id = ? AND state = 'pending' AND id > ?
AND COALESCE(json_extract(data, '$.kind'), '') <> 'agent-operation'
AND ((COALESCE(json_extract(data, '$.kind'), '') NOT IN ('authentication', 'authentication-refresh', 'permission')
AND NOT (COALESCE(json_extract(data, '$.kind'), '') = 'session' AND COALESCE(json_extract(data, '$.origin'), '') = 'service' AND substr(id, 1, 13) = 'message_help_'))
OR COALESCE(NULLIF(json_extract(data, '$.expires_at'), 0), json_extract(data, '$.created_at') + ?) > ?)`
	if urgent {
		query += " AND urgent = 1"
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY id LIMIT ?", actor, last, domain.AuthenticationRequestTTL, now, limit+1)
	if err != nil {
		return page, err
	}
	page.Items, err = scanJSON[domain.Message](rows)
	if err != nil {
		return page, err
	}
	for i := range page.Items {
		page.Items[i] = messageAt(page.Items[i], now)
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		page.NextCursor = makeCursor(actor, key, page.Items[limit-1].ID)
	}
	return page, nil
}

func (s *Store) ReceiveMessage(ctx context.Context, actor, id string, req domain.MessageReceipt) (domain.Message, error) {
	return mutate(ctx, s, actor, "message.receipt:"+id, req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.Message, error) {
		m, err := get[domain.Message](ctx, tx, "messages", id)
		if err != nil {
			return m, err
		}
		if m.RecipientID != a.ID {
			return m, domain.Fail(domain.Denied, "only the recipient changes disposition")
		}
		if m.Request != nil {
			return domain.Message{}, domain.Fail(domain.Denied, "operational requests require an explicit decision/result with a reason, not a handled receipt")
		}
		if m.Kind == "agent-operation" || m.AgentOperation != nil {
			return domain.Message{}, domain.Fail(domain.Denied, "ordinary receipts cannot change a protected agent operation")
		}
		if err := expect(m.Revision, req.ExpectedRevision); err != nil {
			return m, err
		}
		if !slices.Contains([]string{"handled", "deferred", "stale", "pending"}, req.State) {
			return m, domain.Fail(domain.Invalid, "invalid receipt state")
		}
		if m.State == "handled" || m.State == "stale" {
			return m, domain.Fail(domain.Conflict, "final receipts cannot reopen")
		}
		if messageAt(m, s.timestamp()).State == "expired" && req.State != "stale" {
			return m, domain.Fail(domain.Conflict, "expired protected messages cannot be handled or reopened; a fresh request is required")
		}
		if req.State == "pending" && m.State != "deferred" {
			return m, domain.Fail(domain.Invalid, "only deferred messages can return to pending")
		}
		m.State = req.State
		m.Revision++
		data, err := encode(m)
		if err != nil {
			return m, err
		}
		_, err = tx.ExecContext(ctx, "UPDATE messages SET data = ?, state = ? WHERE id = ?", data, m.State, m.ID)
		return m, err
	})
}
