package foundation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

const groupedAlertSummaryMarker = "\n[Grouped alert: "

// AlertOccurrenceInput captures one server-generated alert occurrence routed
// through the persistent semantic-key coalescing and idempotency engine.
type AlertOccurrenceInput struct {
	MessageID        string
	SenderID         string
	RecipientID      string
	AccessScope      string
	AffectedAgentID  string
	Cause            string
	EpisodeKey       string
	TaskOrAction     string
	Severity         string
	ActionableState  string
	Kind             string
	Origin           string
	Urgent           bool
	EventID          string
	IncidentID       string
	ObservedAt       int64
	Summary          string
	Body             string
	TaskID           string
	ProjectID        string
	PreserveDistinct bool
}

// EmitAlert records one alert occurrence inside an atomic write transaction.
// It returns the persisted alert message and whether a new message row was created.
func (s *Store) EmitAlert(ctx context.Context, in AlertOccurrenceInput) (domain.Message, bool, error) {
	tx, finish, err := s.beginWrite(ctx)
	if err != nil {
		return domain.Message{}, false, err
	}
	defer finish()
	msg, created, err := s.emitAlertTx(ctx, tx, in)
	if err != nil {
		return domain.Message{}, false, err
	}
	if err := s.commit(ctx, tx); err != nil {
		return domain.Message{}, false, err
	}
	return msg, created, nil
}

func (s *Store) emitAlertTx(ctx context.Context, tx *sql.Tx, in AlertOccurrenceInput) (domain.Message, bool, error) {
	if in.RecipientID == "" || in.SenderID == "" {
		return domain.Message{}, false, domain.Fail(domain.Invalid, "alert requires sender and recipient")
	}
	observedAt := in.ObservedAt
	if observedAt <= 0 {
		observedAt = s.timestamp()
	}
	kind := in.Kind
	if kind == "" {
		kind = "health"
	}
	origin := in.Origin
	if origin == "" {
		origin = "service"
	}
	severity := domain.NormalizeAlertSeverity(in.Severity)
	actionableState := domain.NormalizeAlertActionableState(in.ActionableState)
	recipientScope := domain.AlertRecipientScope(in.RecipientID, in.AccessScope)
	cause := strings.TrimSpace(strings.ToLower(in.Cause))
	if cause == "" {
		cause = kind
	}
	episodeKey := strings.TrimSpace(in.EpisodeKey)
	if episodeKey == "" {
		episodeKey = "default"
	}
	taskOrAction := strings.TrimSpace(in.TaskOrAction)
	affectedAgent := strings.TrimSpace(in.AffectedAgentID)

	semanticKey := domain.CanonicalAlertSemanticKey(
		recipientScope,
		affectedAgent,
		cause,
		episodeKey,
		taskOrAction,
		severity,
		actionableState,
	)

	eventID := strings.TrimSpace(in.EventID)
	if eventID == "" {
		eventID = domain.NewID("alertevt")
	}

	// Idempotency check: replaying an identical source event never increments
	// counters, never creates a message, and never opens a new window.
	var receiptMessageID string
	err := tx.QueryRowContext(ctx,
		"SELECT message_id FROM alert_event_receipts WHERE semantic_key = ? AND event_id = ?",
		semanticKey, eventID,
	).Scan(&receiptMessageID)
	if err == nil {
		msg, err := get[domain.Message](ctx, tx, "messages", receiptMessageID)
		if err != nil {
			return domain.Message{}, false, err
		}
		return msg, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return domain.Message{}, false, err
	}

	occurrence := domain.AlertOccurrence{
		EventID:    eventID,
		IncidentID: strings.TrimSpace(in.IncidentID),
		ObservedAt: observedAt,
		Summary:    boundAlertSummary(in.Summary),
		TaskID:     strings.TrimSpace(in.TaskID),
		ProjectID:  strings.TrimSpace(in.ProjectID),
	}

	if !in.PreserveDistinct {
		existing, shifted, found, err := findMatchingAlertWindow(ctx, tx, semanticKey, observedAt)
		if err != nil {
			return domain.Message{}, false, err
		}
		if found {
			return coalesceIntoAlertWindow(ctx, tx, existing, shifted, observedAt, semanticKey, occurrence)
		}
	}

	// Start a new fixed five-minute window: [observedAt, observedAt + 300).
	windowStart := observedAt
	windowEnd := observedAt + domain.AlertWindowSeconds
	groupID := domain.AlertGroupID(semanticKey, windowStart)
	// Ensure group_id is unique even if PreserveDistinct or pathological skew occurs.
	var dupGroup string
	if err := tx.QueryRowContext(ctx, "SELECT group_id FROM alert_groups WHERE group_id = ?", groupID).Scan(&dupGroup); err == nil {
		groupID = domain.NewID("alertgrp")
	} else if !errors.Is(err, sql.ErrNoRows) {
		return domain.Message{}, false, err
	}

	msgID := in.MessageID
	if msgID == "" {
		stateSuffix := "active"
		if actionableState == "resolved" {
			stateSuffix = "resolved"
		}
		msgID = domain.HealthMessageID(domain.NewID("incident"), stateSuffix, in.RecipientID)
	} else {
		var existingMsg string
		err := tx.QueryRowContext(ctx, "SELECT id FROM messages WHERE id = ?", msgID).Scan(&existingMsg)
		if err == nil {
			// Avoid primary-key collision when a fresh window opens for a caller-provided ID.
			stateSuffix := "active"
			if actionableState == "resolved" {
				stateSuffix = "resolved"
			}
			msgID = domain.HealthMessageID(domain.NewID("incident"), stateSuffix, in.RecipientID)
		} else if !errors.Is(err, sql.ErrNoRows) {
			return domain.Message{}, false, err
		}
	}

	group := domain.AlertGroup{
		SchemaVersion:   domain.AlertGroupSchemaVersion,
		GroupID:         groupID,
		SemanticKey:     semanticKey,
		RecipientScope:  recipientScope,
		AffectedAgentID: affectedAgent,
		Cause:           cause,
		EpisodeKey:      episodeKey,
		TaskOrAction:    taskOrAction,
		Severity:        severity,
		ActionableState: actionableState,
		OccurrenceCount: 1,
		FirstSeenAt:     observedAt,
		LastSeenAt:      observedAt,
		WindowStartAt:   windowStart,
		WindowEndAt:     windowEnd,
		LatestEventID:   eventID,
		Details:         []domain.AlertOccurrence{occurrence},
	}

	msg := domain.Message{
		ID:              msgID,
		SenderID:        in.SenderID,
		RecipientID:     in.RecipientID,
		Body:            in.Body,
		Origin:          origin,
		Kind:            kind,
		Urgent:          in.Urgent,
		ResponseRequest: false,
		State:           "pending",
		CreatedAt:       observedAt,
		Revision:        1,
		Alert:           &group,
	}
	if _, err := insertMessage(ctx, tx, msg); err != nil {
		return domain.Message{}, false, err
	}
	groupBytes, err := encode(group)
	if err != nil {
		return domain.Message{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO alert_groups(
		group_id, semantic_key, sender_id, recipient_id, message_id,
		window_start_at, window_end_at, first_seen_at, last_seen_at,
		occurrence_count, refresh_sequence, data
	) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`,
		group.GroupID, group.SemanticKey, in.SenderID, in.RecipientID, msg.ID,
		group.WindowStartAt, group.WindowEndAt, group.FirstSeenAt, group.LastSeenAt,
		group.OccurrenceCount, groupBytes,
	); err != nil {
		return domain.Message{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO alert_event_receipts(
		semantic_key, event_id, group_id, message_id, observed_at
	) VALUES(?, ?, ?, ?, ?)`,
		group.SemanticKey, eventID, group.GroupID, msg.ID, observedAt,
	); err != nil {
		return domain.Message{}, false, err
	}
	return msg, true, nil
}

type storedAlertWindow struct {
	groupID         string
	messageID       string
	windowStartAt   int64
	windowEndAt     int64
	firstSeenAt     int64
	lastSeenAt      int64
	occurrenceCount int64
	data            []byte
}

func findMatchingAlertWindow(ctx context.Context, tx *sql.Tx, semanticKey string, observedAt int64) (storedAlertWindow, bool, bool, error) {
	var w storedAlertWindow
	// Primary match: fixed window [window_start_at, window_end_at) ending just before 300s.
	err := tx.QueryRowContext(ctx, `SELECT group_id, message_id, window_start_at, window_end_at, first_seen_at, last_seen_at, occurrence_count, data
FROM alert_groups
WHERE semantic_key = ? AND window_start_at <= ? AND ? < window_end_at
ORDER BY window_start_at DESC LIMIT 1`,
		semanticKey, observedAt, observedAt,
	).Scan(&w.groupID, &w.messageID, &w.windowStartAt, &w.windowEndAt, &w.firstSeenAt, &w.lastSeenAt, &w.occurrenceCount, &w.data)
	if err == nil {
		return w, false, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return w, false, false, err
	}

	// Out-of-order earlier arrival: if an event arrives earlier than an existing
	// window's start, and every event already in that window fits strictly inside
	// [observedAt, observedAt + 300) without overlapping any preceding window,
	// absorb it into that window and shift the window start back to observedAt.
	limitEnd := observedAt + domain.AlertWindowSeconds
	err = tx.QueryRowContext(ctx, `SELECT g.group_id, g.message_id, g.window_start_at, g.window_end_at, g.first_seen_at, g.last_seen_at, g.occurrence_count, g.data
FROM alert_groups g
WHERE g.semantic_key = ?
  AND g.window_start_at > ?
  AND g.window_start_at < ?
  AND g.last_seen_at < ?
  AND NOT EXISTS (
    SELECT 1 FROM alert_groups prev
    WHERE prev.semantic_key = g.semantic_key
      AND prev.window_start_at < g.window_start_at
      AND prev.window_end_at > ?
  )
ORDER BY g.window_start_at ASC LIMIT 1`,
		semanticKey, observedAt, limitEnd, limitEnd, observedAt,
	).Scan(&w.groupID, &w.messageID, &w.windowStartAt, &w.windowEndAt, &w.firstSeenAt, &w.lastSeenAt, &w.occurrenceCount, &w.data)
	if err == nil {
		return w, true, true, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return w, false, false, nil
	}
	return w, false, false, err
}

func coalesceIntoAlertWindow(ctx context.Context, tx *sql.Tx, existing storedAlertWindow, shifted bool, observedAt int64, semanticKey string, occ domain.AlertOccurrence) (domain.Message, bool, error) {
	var group domain.AlertGroup
	if err := json.Unmarshal(existing.data, &group); err != nil {
		return domain.Message{}, false, fmt.Errorf("decode stored alert group: %w", err)
	}
	prevLast := group.LastSeenAt
	group.OccurrenceCount++
	if observedAt < group.FirstSeenAt || group.FirstSeenAt == 0 {
		group.FirstSeenAt = observedAt
	}
	if observedAt > group.LastSeenAt {
		group.LastSeenAt = observedAt
	}
	if shifted {
		group.WindowStartAt = observedAt
		group.WindowEndAt = observedAt + domain.AlertWindowSeconds
	}
	if observedAt >= prevLast || group.LatestEventID == "" {
		group.LatestEventID = occ.EventID
	}
	group.Details = mergeAlertDetails(group.Details, occ)

	groupBytes, err := encode(group)
	if err != nil {
		return domain.Message{}, false, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE alert_refresh_state SET sequence = sequence + 1 WHERE id = 1"); err != nil {
		return domain.Message{}, false, err
	}
	var refreshSeq int64
	if err := tx.QueryRowContext(ctx, "SELECT sequence FROM alert_refresh_state WHERE id = 1").Scan(&refreshSeq); err != nil {
		return domain.Message{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE alert_groups
SET window_start_at = ?, window_end_at = ?, first_seen_at = ?, last_seen_at = ?, occurrence_count = ?, refresh_sequence = ?, data = ?
WHERE group_id = ?`,
		group.WindowStartAt, group.WindowEndAt, group.FirstSeenAt, group.LastSeenAt, group.OccurrenceCount, refreshSeq, groupBytes, group.GroupID,
	); err != nil {
		return domain.Message{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO alert_event_receipts(
		semantic_key, event_id, group_id, message_id, observed_at
	) VALUES(?, ?, ?, ?, ?)`,
		semanticKey, occ.EventID, group.GroupID, existing.messageID, observedAt,
	); err != nil {
		return domain.Message{}, false, err
	}

	msg, err := get[domain.Message](ctx, tx, "messages", existing.messageID)
	if err != nil {
		return domain.Message{}, false, err
	}
	msg.Alert = &group
	msg.Body = withGroupedAlertSummary(msg.Body, group)
	msgBytes, err := encode(msg)
	if err != nil {
		return domain.Message{}, false, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE messages SET data = ? WHERE id = ?", msgBytes, msg.ID); err != nil {
		return domain.Message{}, false, err
	}
	return msg, false, nil
}

func mergeAlertDetails(existing []domain.AlertOccurrence, added domain.AlertOccurrence) []domain.AlertOccurrence {
	merged := make([]domain.AlertOccurrence, 0, len(existing)+1)
	for _, item := range existing {
		if item.EventID == added.EventID {
			return existing
		}
		merged = append(merged, item)
	}
	merged = append(merged, added)
	slices.SortFunc(merged, func(a, b domain.AlertOccurrence) int {
		if a.ObservedAt != b.ObservedAt {
			if a.ObservedAt < b.ObservedAt {
				return -1
			}
			return 1
		}
		return strings.Compare(a.EventID, b.EventID)
	})
	if len(merged) <= domain.MaxAlertGroupDetails {
		return merged
	}
	// Preserve the earliest trigger alongside the most recent details so audit
	// evidence remains bounded without losing the first occurrence.
	bounded := make([]domain.AlertOccurrence, 0, domain.MaxAlertGroupDetails)
	bounded = append(bounded, merged[0])
	bounded = append(bounded, merged[len(merged)-(domain.MaxAlertGroupDetails-1):]...)
	return bounded
}

func withGroupedAlertSummary(body string, group domain.AlertGroup) string {
	base := body
	if idx := strings.Index(base, groupedAlertSummaryMarker); idx >= 0 {
		base = base[:idx]
	}
	if group.OccurrenceCount <= 1 {
		return base
	}
	return fmt.Sprintf("%s%s%d occurrences from %s to %s; latest event %s]",
		base,
		groupedAlertSummaryMarker,
		group.OccurrenceCount,
		time.Unix(group.FirstSeenAt, 0).UTC().Format(time.RFC3339),
		time.Unix(group.LastSeenAt, 0).UTC().Format(time.RFC3339),
		group.LatestEventID,
	)
}

func boundAlertSummary(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= domain.MaxAlertSummaryBytes {
		return s
	}
	return strings.TrimSpace(s[:domain.MaxAlertSummaryBytes])
}

// attachProtectedAlertMeta constructs non-coalescing structured AlertGroup
// metadata for protected handoff notices (authentication, authentication-refresh,
// permission, and assistance help sessions). Distinct notice IDs, fixed expiry,
// and protected controls remain untouched.
func attachProtectedAlertMeta(m *domain.Message, accessScope, affectedAgentID, cause, taskOrAction, summary string) {
	if m == nil {
		return
	}
	severity := "warning"
	if m.Urgent {
		severity = "critical"
	}
	observedAt := m.CreatedAt
	recipientScope := domain.AlertRecipientScope(m.RecipientID, accessScope)
	episodeKey := "notice:" + m.ID
	if taskOrAction == "" {
		taskOrAction = episodeKey
	}
	semanticKey := domain.CanonicalAlertSemanticKey(
		recipientScope,
		affectedAgentID,
		cause,
		episodeKey,
		taskOrAction,
		severity,
		"protected-handoff",
	)
	m.Alert = &domain.AlertGroup{
		SchemaVersion:   domain.AlertGroupSchemaVersion,
		GroupID:         domain.AlertGroupID(semanticKey, observedAt),
		SemanticKey:     semanticKey,
		RecipientScope:  recipientScope,
		AffectedAgentID: strings.TrimSpace(affectedAgentID),
		Cause:           strings.TrimSpace(strings.ToLower(cause)),
		EpisodeKey:      episodeKey,
		TaskOrAction:    strings.TrimSpace(taskOrAction),
		Severity:        severity,
		ActionableState: "protected-handoff",
		OccurrenceCount: 1,
		FirstSeenAt:     observedAt,
		LastSeenAt:      observedAt,
		WindowStartAt:   observedAt,
		WindowEndAt:     observedAt + domain.AlertWindowSeconds,
		LatestEventID:   m.ID,
		Details: []domain.AlertOccurrence{{
			EventID:    m.ID,
			ObservedAt: observedAt,
			Summary:    boundAlertSummary(summary),
		}},
	}
}

// isCoalescedAlertCounterUpdate identifies an in-place update on an existing
// coalesced alert row that only advances occurrence counters/timestamps/details
// inside the same active five-minute window without changing state, severity,
// actionable status, or receipts. Suppressing update_feed fanout for these
// updates enforces at most one logical notification per recipient/key per window.
func isCoalescedAlertCounterUpdate(before, after domain.Message) bool {
	if before.Alert == nil || after.Alert == nil {
		return false
	}
	if before.ID != after.ID || before.SenderID != after.SenderID || before.RecipientID != after.RecipientID ||
		before.Kind != after.Kind || before.Origin != after.Origin || before.State != after.State ||
		before.Urgent != after.Urgent || before.ReadAt != after.ReadAt || before.ExpiresAt != after.ExpiresAt ||
		before.Revision != after.Revision {
		return false
	}
	ba, aa := before.Alert, after.Alert
	return ba.GroupID == aa.GroupID &&
		ba.SemanticKey == aa.SemanticKey &&
		ba.Severity == aa.Severity &&
		ba.ActionableState == aa.ActionableState &&
		aa.OccurrenceCount > ba.OccurrenceCount
}

func healthAlertSeverity(cause, state string) string {
	if state == "resolved" {
		return "info"
	}
	switch strings.TrimSpace(strings.ToLower(cause)) {
	case "invocation-uncertain", "session-fence", "authentication-required",
		"offline", "unobserved", "work-stalled", "work-stalled-escalated",
		"task-escalation", "recovery-review", "controller-stalled",
		"phase-deadline-exceeded":
		return "critical"
	default:
		return "warning"
	}
}

func healthAlertActionableState(cause, state string) string {
	if state == "resolved" {
		return "resolved"
	}
	switch strings.TrimSpace(strings.ToLower(cause)) {
	case "authentication-required", "invocation-uncertain", "session-fence",
		"work-stalled", "work-stalled-escalated", "task-escalation",
		"recovery-review", "project-attention", "responsibility-handoff":
		return "action-required"
	default:
		return "active"
	}
}

func healthEpisodeSemanticScope(agentID string, episode *healthEpisode) (episodeKey, taskOrAction string) {
	if episode.TaskID != "" {
		taskOrAction = "task:" + episode.TaskID
		episodeKey = fmt.Sprintf("agent-health:gen:%d:task:%s", episode.Generation, episode.TaskID)
		return episodeKey, taskOrAction
	}
	if strings.HasPrefix(episode.ActionKey, "message:") {
		// Hash private message/room delivery identifiers so no private ID ever
		// leaks into alert metadata while distinct overdue deliveries remain separate.
		hashed := domain.Hash("delivery:" + episode.ActionKey)[:16]
		taskOrAction = "delivery:" + hashed
		episodeKey = fmt.Sprintf("agent-health:gen:%d:delivery:%s", episode.Generation, hashed)
		return episodeKey, taskOrAction
	}
	if episode.ActionKey != "" && episode.ActionKey != domain.Hash(":") {
		prefix := episode.ActionKey
		if len(prefix) > 16 {
			prefix = prefix[:16]
		}
		taskOrAction = "action:" + prefix
		episodeKey = fmt.Sprintf("agent-health:gen:%d:action:%s", episode.Generation, prefix)
		return episodeKey, taskOrAction
	}
	taskOrAction = "agent:" + agentID
	episodeKey = fmt.Sprintf("agent-health:gen:%d:agent:%s", episode.Generation, agentID)
	return episodeKey, taskOrAction
}
