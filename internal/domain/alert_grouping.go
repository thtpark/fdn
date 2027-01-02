package domain

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
)

const (
	AlertGroupSchemaVersion = 1
	AlertWindowSeconds      = 300
	MaxAlertGroupDetails    = 16
	MaxAlertSummaryBytes    = 512
)

// AlertGroup describes the shared cross-client grouping and coalescing metadata
// attached to service alerts and protected handoff notices.
type AlertGroup struct {
	SchemaVersion   int               `json:"schema_version"`
	GroupID         string            `json:"group_id"`
	SemanticKey     string            `json:"semantic_key"`
	RecipientScope  string            `json:"recipient_scope"`
	AffectedAgentID string            `json:"affected_agent_id,omitempty"`
	Cause           string            `json:"cause"`
	EpisodeKey      string            `json:"episode_key"`
	TaskOrAction    string            `json:"task_or_action,omitempty"`
	Severity        string            `json:"severity"`
	ActionableState string            `json:"actionable_state"`
	OccurrenceCount int64             `json:"occurrence_count"`
	FirstSeenAt     int64             `json:"first_seen_at"`
	LastSeenAt      int64             `json:"last_seen_at"`
	WindowStartAt   int64             `json:"window_start_at"`
	WindowEndAt     int64             `json:"window_end_at"`
	LatestEventID   string            `json:"latest_event_id,omitempty"`
	Details         []AlertOccurrence `json:"details,omitempty"`
}

// AlertOccurrence retains a bounded, non-secret authorized source/audit detail
// record for one distinct occurrence inside an AlertGroup window.
type AlertOccurrence struct {
	EventID    string `json:"event_id"`
	IncidentID string `json:"incident_id,omitempty"`
	ObservedAt int64  `json:"observed_at"`
	Summary    string `json:"summary,omitempty"`
	TaskID     string `json:"task_id,omitempty"`
	ProjectID  string `json:"project_id,omitempty"`
}

// AlertRecipientScope encodes recipient and access scope deterministically.
func AlertRecipientScope(recipientID, accessScope string) string {
	recipient := strings.TrimSpace(recipientID)
	scope := strings.TrimSpace(strings.ToLower(accessScope))
	if scope == "" {
		scope = "private"
	}
	return "recipient:" + recipient + "|scope:" + scope
}

// NormalizeAlertSeverity maps alert severity to the canonical ordered set:
// info < warning < critical.
func NormalizeAlertSeverity(severity string) string {
	switch strings.TrimSpace(strings.ToLower(severity)) {
	case "critical", "urgent", "error", "high":
		return "critical"
	case "warning", "warn", "medium":
		return "warning"
	default:
		return "info"
	}
}

// NormalizeAlertActionableState maps actionable state to the canonical set.
func NormalizeAlertActionableState(state string) string {
	switch strings.TrimSpace(strings.ToLower(state)) {
	case "resolved", "recovered", "settled":
		return "resolved"
	case "protected-handoff", "protected", "handoff":
		return "protected-handoff"
	case "action-required", "actionable":
		return "action-required"
	default:
		return "active"
	}
}

// CanonicalAlertSemanticKey computes the cross-platform SHA-256 semantic key
// over the seven normative grouping dimensions. Never depends on body text or
// volatile timestamps.
func CanonicalAlertSemanticKey(recipientScope, affectedAgentID, cause, episodeKey, taskOrAction, severity, actionableState string) string {
	parts := []string{
		strings.TrimSpace(recipientScope),
		strings.TrimSpace(affectedAgentID),
		strings.TrimSpace(strings.ToLower(cause)),
		strings.TrimSpace(episodeKey),
		strings.TrimSpace(taskOrAction),
		NormalizeAlertSeverity(severity),
		NormalizeAlertActionableState(actionableState),
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(parts)
	canonical := strings.TrimSuffix(buf.String(), "\n")
	return Hash(canonical)
}

// AlertGroupID derives a stable group identifier from semantic key and window start.
func AlertGroupID(semanticKey string, windowStartAt int64) string {
	return "alertgrp_" + Hash(semanticKey + "|" + strconv.FormatInt(windowStartAt, 10))[:32]
}
