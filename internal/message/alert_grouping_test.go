package message

import (
	"testing"

	"github.com/thtpark/fdn/internal/domain"
)

func TestAlertGroupingPayloadV2RoundTripAndLegacyV1Projection(t *testing.T) {
	want := domain.Message{
		ID:          "message_alert_v2_roundtrip",
		SenderID:    "agent_worker_a",
		RecipientID: "agent_founder",
		Origin:      "service",
		Kind:        "health",
		Urgent:      true,
		State:       "pending",
		CreatedAt:   1700000000,
		Revision:    1,
		Body:        "Grouped health alert payload",
		Alert: &domain.AlertGroup{
			SchemaVersion:   1,
			GroupID:         "alertgrp_0123456789abcdef0123456789abcdef",
			SemanticKey:     "8658ac31aa64d68c2d695327dbf128a86f40db568dfbd6ca8b4e878edbfeeba6",
			RecipientScope:  "recipient:agent_founder|scope:founder-only",
			AffectedAgentID: "agent_worker_a",
			Cause:           "controller-error:unavailable",
			EpisodeKey:      "agent-health:gen:1:task:task_1",
			TaskOrAction:    "task:task_1",
			Severity:        "warning",
			ActionableState: "active",
			OccurrenceCount: 42,
			FirstSeenAt:     1700000000,
			LastSeenAt:      1700000059,
			WindowStartAt:   1700000000,
			WindowEndAt:     1700000300,
			LatestEventID:   "evt_42",
			Details: []domain.AlertOccurrence{
				{
					EventID:    "evt_1",
					IncidentID: "incident_1",
					ObservedAt: 1700000000,
					Summary:    "first occurrence",
					TaskID:     "task_1",
					ProjectID:  "project_1",
				},
				{
					EventID:    "evt_42",
					IncidentID: "incident_42",
					ObservedAt: 1700000059,
					Summary:    "latest occurrence",
					TaskID:     "task_1",
					ProjectID:  "project_1",
				},
			},
		},
	}

	v2Limits := FieldLimits{"Go_Message": 26, "Go_AlertGroup": 17, "Go_AlertOccurrence": 6}
	v1Limits := FieldLimits{"Go_Message": 25}

	rawV2, err := v2Limits.MarshalPayload(want)
	if err != nil {
		t.Fatalf("v2 marshal failed: %v", err)
	}
	var gotV2 domain.Message
	if err := v2Limits.UnmarshalPayload(rawV2, &gotV2); err != nil {
		t.Fatalf("v2 unmarshal failed: %v", err)
	}
	if gotV2.Alert == nil || gotV2.Alert.GroupID != want.Alert.GroupID ||
		gotV2.Alert.OccurrenceCount != 42 || len(gotV2.Alert.Details) != 2 ||
		gotV2.Alert.Details[1].IncidentID != "incident_42" {
		t.Fatalf("v2 round-trip lost alert metadata: %+v", gotV2.Alert)
	}

	// Legacy v1 decoder must reject payloads carrying field 26.
	var rejected domain.Message
	if err := v1Limits.UnmarshalPayload(rawV2, &rejected); err == nil {
		t.Fatal("v1 decoder unexpectedly accepted field 26 (Alert)")
	}

	// Server projection with v1Limits strips field 26 so legacy clients decode cleanly.
	rawV1, err := v1Limits.MarshalPayload(want)
	if err != nil {
		t.Fatalf("v1 projection marshal failed: %v", err)
	}
	var gotV1 domain.Message
	if err := v1Limits.UnmarshalPayload(rawV1, &gotV1); err != nil {
		t.Fatalf("v1 unmarshal of projected payload failed: %v", err)
	}
	if gotV1.ID != want.ID || gotV1.Body != want.Body || gotV1.Alert != nil {
		t.Fatalf("v1 projection unexpectedly retained Alert or corrupted fields: %+v", gotV1)
	}
}
