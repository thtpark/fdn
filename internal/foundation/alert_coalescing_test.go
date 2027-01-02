package foundation

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/database"
	"github.com/thtpark/fdn/internal/domain"
)

type alertGroupingFixtureFile struct {
	SchemaVersion int `json:"schema_version"`
	WindowSeconds int `json:"window_seconds"`
	MaxDetails    int `json:"max_details"`
	CanonicalKeys []struct {
		Name                  string `json:"name"`
		RecipientScope        string `json:"recipient_scope"`
		AffectedAgentID       string `json:"affected_agent_id"`
		Cause                 string `json:"cause"`
		EpisodeKey            string `json:"episode_key"`
		TaskOrAction          string `json:"task_or_action"`
		Severity              string `json:"severity"`
		ActionableState       string `json:"actionable_state"`
		WindowStartAt         int64  `json:"window_start_at"`
		ExpectedCanonicalJSON string `json:"expected_canonical_json"`
		ExpectedSemanticKey   string `json:"expected_semantic_key"`
		ExpectedGroupID       string `json:"expected_group_id"`
	} `json:"canonical_keys"`
	Burst100 struct {
		AccessScope             string `json:"access_scope"`
		Cause                   string `json:"cause"`
		EpisodeKey              string `json:"episode_key"`
		TaskOrAction            string `json:"task_or_action"`
		Severity                string `json:"severity"`
		ActionableState         string `json:"actionable_state"`
		BaseTimestamp           int64  `json:"base_timestamp"`
		Count                   int    `json:"count"`
		SpanSeconds             int64  `json:"span_seconds"`
		ExpectedGroups          int    `json:"expected_groups"`
		ExpectedMessages        int    `json:"expected_messages"`
		ExpectedNotifications   int    `json:"expected_notifications"`
		ExpectedOccurrenceCount int64  `json:"expected_occurrence_count"`
		ExpectedFirstSeenAt     int64  `json:"expected_first_seen_at"`
		ExpectedLastSeenAt      int64  `json:"expected_last_seen_at"`
		ExpectedWindowEndAt     int64  `json:"expected_window_end_at"`
		ExpectedMaxDetails      int    `json:"expected_max_details"`
	} `json:"burst_100_distinct_in_60s"`
	Replay100 struct {
		AccessScope             string  `json:"access_scope"`
		Cause                   string  `json:"cause"`
		EpisodeKey              string  `json:"episode_key"`
		TaskOrAction            string  `json:"task_or_action"`
		Severity                string  `json:"severity"`
		ActionableState         string  `json:"actionable_state"`
		EventID                 string  `json:"event_id"`
		Timestamps              []int64 `json:"timestamps"`
		ExpectedGroups          int     `json:"expected_groups"`
		ExpectedMessages        int     `json:"expected_messages"`
		ExpectedNotifications   int     `json:"expected_notifications"`
		ExpectedOccurrenceCount int64   `json:"expected_occurrence_count"`
		ExpectedFirstSeenAt     int64   `json:"expected_first_seen_at"`
		ExpectedLastSeenAt      int64   `json:"expected_last_seen_at"`
	} `json:"replay_single_event_100x"`
	Boundary struct {
		AccessScope     string `json:"access_scope"`
		Cause           string `json:"cause"`
		EpisodeKey      string `json:"episode_key"`
		TaskOrAction    string `json:"task_or_action"`
		Severity        string `json:"severity"`
		ActionableState string `json:"actionable_state"`
		Events          []struct {
			EventID    string `json:"event_id"`
			ObservedAt int64  `json:"observed_at"`
		} `json:"events"`
		ExpectedWindows []struct {
			WindowStartAt   int64 `json:"window_start_at"`
			WindowEndAt     int64 `json:"window_end_at"`
			OccurrenceCount int64 `json:"occurrence_count"`
			FirstSeenAt     int64 `json:"first_seen_at"`
			LastSeenAt      int64 `json:"last_seen_at"`
		} `json:"expected_windows"`
	} `json:"boundary_299s_vs_300s"`
	OutOfOrder struct {
		AccessScope     string `json:"access_scope"`
		Cause           string `json:"cause"`
		EpisodeKey      string `json:"episode_key"`
		TaskOrAction    string `json:"task_or_action"`
		Severity        string `json:"severity"`
		ActionableState string `json:"actionable_state"`
		Events          []struct {
			EventID    string `json:"event_id"`
			ObservedAt int64  `json:"observed_at"`
		} `json:"events"`
		ExpectedGroups          int   `json:"expected_groups"`
		ExpectedOccurrenceCount int64 `json:"expected_occurrence_count"`
		ExpectedFirstSeenAt     int64 `json:"expected_first_seen_at"`
		ExpectedLastSeenAt      int64 `json:"expected_last_seen_at"`
		ExpectedWindowStartAt   int64 `json:"expected_window_start_at"`
		ExpectedWindowEndAt     int64 `json:"expected_window_end_at"`
	} `json:"out_of_order_events"`
}

func loadAlertGroupingFixtures(t *testing.T) alertGroupingFixtureFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "alert-grouping-fixtures.json"))
	if err != nil {
		t.Fatalf("read shared alert-grouping-fixtures.json: %v", err)
	}
	var out alertGroupingFixtureFile
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal shared alert-grouping-fixtures.json: %v", err)
	}
	return out
}

func recipientMessageNotificationCount(t *testing.T, s *Store, actorID string) int {
	t.Helper()
	var count int
	err := s.db.QueryRow(`
		SELECT COUNT(*)
		FROM update_recipients r
		JOIN update_feed f ON f.sequence = r.sequence
		WHERE r.actor_id = ? AND f.topic = 'message'`,
		actorID,
	).Scan(&count)
	if err != nil {
		t.Fatalf("count message notifications: %v", err)
	}
	return count
}

func TestAlertGroupingSharedContractFixtures(t *testing.T) {
	fx := loadAlertGroupingFixtures(t)
	if fx.WindowSeconds != domain.AlertWindowSeconds || fx.MaxDetails != domain.MaxAlertGroupDetails {
		t.Fatalf("fixture constants mismatch: %+v", fx)
	}

	// 1. Canonical semantic key + group ID vectors
	for _, vec := range fx.CanonicalKeys {
		key := domain.CanonicalAlertSemanticKey(
			vec.RecipientScope,
			vec.AffectedAgentID,
			vec.Cause,
			vec.EpisodeKey,
			vec.TaskOrAction,
			vec.Severity,
			vec.ActionableState,
		)
		if key != vec.ExpectedSemanticKey {
			t.Fatalf("vector %s semantic key got %s want %s", vec.Name, key, vec.ExpectedSemanticKey)
		}
		gid := domain.AlertGroupID(key, vec.WindowStartAt)
		if gid != vec.ExpectedGroupID {
			t.Fatalf("vector %s group id got %s want %s", vec.Name, gid, vec.ExpectedGroupID)
		}
	}

	// 2. Burst 100 distinct occurrences in 60s -> 1 message, 1 logical notification, count=100, bounded details=16
	t.Run("burst_100_distinct_in_60s", func(t *testing.T) {
		f := newFixture(t)
		ctx := context.Background()
		beforeNotif := recipientMessageNotificationCount(t, f.s, f.founder.ID)

		var firstMsgID string
		var createdCount int
		for i := 0; i < fx.Burst100.Count; i++ {
			ts := fx.Burst100.BaseTimestamp + int64(i)*fx.Burst100.SpanSeconds/int64(fx.Burst100.Count-1)
			msg, created, err := f.s.EmitAlert(ctx, AlertOccurrenceInput{
				SenderID:        f.worker.ID,
				RecipientID:     f.founder.ID,
				AccessScope:     fx.Burst100.AccessScope,
				AffectedAgentID: f.worker.ID,
				Cause:           fx.Burst100.Cause,
				EpisodeKey:      fx.Burst100.EpisodeKey,
				TaskOrAction:    fx.Burst100.TaskOrAction,
				Severity:        fx.Burst100.Severity,
				ActionableState: fx.Burst100.ActionableState,
				Kind:            "health",
				Origin:          "service",
				Urgent:          true,
				EventID:         fmt.Sprintf("evt_burst_%03d", i),
				IncidentID:      fmt.Sprintf("incident_burst_%03d", i),
				ObservedAt:      ts,
				Summary:         fmt.Sprintf("occurrence %d", i),
				Body:            fmt.Sprintf("Burst alert occurrence %d at %d", i, ts),
			})
			if err != nil {
				t.Fatalf("EmitAlert[%d]: %v", i, err)
			}
			if created {
				createdCount++
			}
			if firstMsgID == "" {
				firstMsgID = msg.ID
			} else if msg.ID != firstMsgID {
				t.Fatalf("occurrence %d created separate message %s want %s", i, msg.ID, firstMsgID)
			}
		}

		afterNotif := recipientMessageNotificationCount(t, f.s, f.founder.ID)
		if createdCount != fx.Burst100.ExpectedMessages {
			t.Fatalf("created messages got %d want %d", createdCount, fx.Burst100.ExpectedMessages)
		}
		if afterNotif-beforeNotif != fx.Burst100.ExpectedNotifications {
			t.Fatalf("logical notifications got %d want %d", afterNotif-beforeNotif, fx.Burst100.ExpectedNotifications)
		}

		got, err := f.s.Message(ctx, f.founder.ID, firstMsgID)
		if err != nil {
			t.Fatalf("load persisted message: %v", err)
		}
		if got.Alert == nil || got.Alert.OccurrenceCount != fx.Burst100.ExpectedOccurrenceCount ||
			got.Alert.FirstSeenAt != fx.Burst100.ExpectedFirstSeenAt ||
			got.Alert.LastSeenAt != fx.Burst100.ExpectedLastSeenAt ||
			got.Alert.WindowEndAt != fx.Burst100.ExpectedWindowEndAt ||
			len(got.Alert.Details) != fx.Burst100.ExpectedMaxDetails {
			t.Fatalf("unexpected burst alert state: %+v", got.Alert)
		}
		if got.Alert.Details[0].EventID != "evt_burst_000" || got.Alert.Details[len(got.Alert.Details)-1].EventID != "evt_burst_099" {
			t.Fatalf("details must preserve earliest + latest occurrences: first=%+v last=%+v",
				got.Alert.Details[0], got.Alert.Details[len(got.Alert.Details)-1])
		}
		if got.Revision != 1 {
			t.Fatalf("in-window coalescing must not bump message revision: got %d want 1", got.Revision)
		}
	})

	// 3. Replaying 1 source event 100x (including across the 300s mark) counts once and never opens a new window
	t.Run("replay_single_event_100x", func(t *testing.T) {
		f := newFixture(t)
		ctx := context.Background()
		beforeNotif := recipientMessageNotificationCount(t, f.s, f.founder.ID)

		var msgID string
		var createdCount int
		for i, ts := range fx.Replay100.Timestamps {
			msg, created, err := f.s.EmitAlert(ctx, AlertOccurrenceInput{
				SenderID:        f.worker.ID,
				RecipientID:     f.founder.ID,
				AccessScope:     fx.Replay100.AccessScope,
				AffectedAgentID: f.worker.ID,
				Cause:           fx.Replay100.Cause,
				EpisodeKey:      fx.Replay100.EpisodeKey,
				TaskOrAction:    fx.Replay100.TaskOrAction,
				Severity:        fx.Replay100.Severity,
				ActionableState: fx.Replay100.ActionableState,
				Kind:            "health",
				Origin:          "service",
				Urgent:          true,
				EventID:         fx.Replay100.EventID,
				ObservedAt:      ts,
				Summary:         "single event replay",
				Body:            "Replayed alert body",
			})
			if err != nil {
				t.Fatalf("EmitAlert replay[%d]: %v", i, err)
			}
			if created {
				createdCount++
			}
			if msgID == "" {
				msgID = msg.ID
			} else if msg.ID != msgID {
				t.Fatalf("replay[%d] opened new message %s want %s", i, msg.ID, msgID)
			}
		}

		afterNotif := recipientMessageNotificationCount(t, f.s, f.founder.ID)
		if createdCount != fx.Replay100.ExpectedMessages || afterNotif-beforeNotif != fx.Replay100.ExpectedNotifications {
			t.Fatalf("replay created=%d notif=%d", createdCount, afterNotif-beforeNotif)
		}
		got, err := f.s.Message(ctx, f.founder.ID, msgID)
		if err != nil {
			t.Fatalf("load replayed message: %v", err)
		}
		if got.Alert == nil || got.Alert.OccurrenceCount != fx.Replay100.ExpectedOccurrenceCount ||
			got.Alert.FirstSeenAt != fx.Replay100.ExpectedFirstSeenAt ||
			got.Alert.LastSeenAt != fx.Replay100.ExpectedLastSeenAt {
			t.Fatalf("replay mutated counters or timestamps: %+v", got.Alert)
		}
	})

	// 4. Exact 299s vs 300s fixed five-minute boundary [first, first+300)
	t.Run("boundary_299s_vs_300s", func(t *testing.T) {
		f := newFixture(t)
		ctx := context.Background()
		beforeNotif := recipientMessageNotificationCount(t, f.s, f.founder.ID)

		var msgIDs []string
		for _, ev := range fx.Boundary.Events {
			msg, created, err := f.s.EmitAlert(ctx, AlertOccurrenceInput{
				SenderID:        f.worker.ID,
				RecipientID:     f.founder.ID,
				AccessScope:     fx.Boundary.AccessScope,
				AffectedAgentID: f.worker.ID,
				Cause:           fx.Boundary.Cause,
				EpisodeKey:      fx.Boundary.EpisodeKey,
				TaskOrAction:    fx.Boundary.TaskOrAction,
				Severity:        fx.Boundary.Severity,
				ActionableState: fx.Boundary.ActionableState,
				Kind:            "health",
				Origin:          "service",
				Urgent:          true,
				EventID:         ev.EventID,
				ObservedAt:      ev.ObservedAt,
				Summary:         ev.EventID,
				Body:            "Boundary test " + ev.EventID,
			})
			if err != nil {
				t.Fatalf("EmitAlert %s: %v", ev.EventID, err)
			}
			if created {
				msgIDs = append(msgIDs, msg.ID)
			}
		}
		afterNotif := recipientMessageNotificationCount(t, f.s, f.founder.ID)
		if len(msgIDs) != len(fx.Boundary.ExpectedWindows) || afterNotif-beforeNotif != len(fx.Boundary.ExpectedWindows) {
			t.Fatalf("boundary windows got msgs=%d notifs=%d want %d", len(msgIDs), afterNotif-beforeNotif, len(fx.Boundary.ExpectedWindows))
		}
		for i, want := range fx.Boundary.ExpectedWindows {
			got, err := f.s.Message(ctx, f.founder.ID, msgIDs[i])
			if err != nil {
				t.Fatalf("load window %d: %v", i, err)
			}
			if got.Alert == nil || got.Alert.WindowStartAt != want.WindowStartAt ||
				got.Alert.WindowEndAt != want.WindowEndAt ||
				got.Alert.OccurrenceCount != want.OccurrenceCount ||
				got.Alert.FirstSeenAt != want.FirstSeenAt ||
				got.Alert.LastSeenAt != want.LastSeenAt {
				t.Fatalf("window %d mismatch: got %+v want %+v", i, got.Alert, want)
			}
		}
	})

	// 5. Out-of-order arrivals absorb cleanly while keeping group_id and message_id stable
	t.Run("out_of_order_events", func(t *testing.T) {
		f := newFixture(t)
		ctx := context.Background()
		beforeNotif := recipientMessageNotificationCount(t, f.s, f.founder.ID)

		var stableMsgID, stableGroupID string
		var createdCount int
		for _, ev := range fx.OutOfOrder.Events {
			msg, created, err := f.s.EmitAlert(ctx, AlertOccurrenceInput{
				SenderID:        f.worker.ID,
				RecipientID:     f.founder.ID,
				AccessScope:     fx.OutOfOrder.AccessScope,
				AffectedAgentID: f.worker.ID,
				Cause:           fx.OutOfOrder.Cause,
				EpisodeKey:      fx.OutOfOrder.EpisodeKey,
				TaskOrAction:    fx.OutOfOrder.TaskOrAction,
				Severity:        fx.OutOfOrder.Severity,
				ActionableState: fx.OutOfOrder.ActionableState,
				Kind:            "health",
				Origin:          "service",
				Urgent:          true,
				EventID:         ev.EventID,
				ObservedAt:      ev.ObservedAt,
				Summary:         ev.EventID,
				Body:            "Out-of-order " + ev.EventID,
			})
			if err != nil {
				t.Fatalf("EmitAlert %s: %v", ev.EventID, err)
			}
			if created {
				createdCount++
			}
			if stableMsgID == "" {
				stableMsgID = msg.ID
				stableGroupID = msg.Alert.GroupID
			} else if msg.ID != stableMsgID || msg.Alert.GroupID != stableGroupID {
				t.Fatalf("out-of-order event %s broke group stability: msg=%s/%s grp=%s/%s",
					ev.EventID, msg.ID, stableMsgID, msg.Alert.GroupID, stableGroupID)
			}
		}
		afterNotif := recipientMessageNotificationCount(t, f.s, f.founder.ID)
		if createdCount != fx.OutOfOrder.ExpectedGroups || afterNotif-beforeNotif != fx.OutOfOrder.ExpectedGroups {
			t.Fatalf("out-of-order created=%d notifs=%d", createdCount, afterNotif-beforeNotif)
		}
		got, err := f.s.Message(ctx, f.founder.ID, stableMsgID)
		if err != nil {
			t.Fatalf("load out-of-order message: %v", err)
		}
		if got.Alert == nil || got.Alert.OccurrenceCount != fx.OutOfOrder.ExpectedOccurrenceCount ||
			got.Alert.FirstSeenAt != fx.OutOfOrder.ExpectedFirstSeenAt ||
			got.Alert.LastSeenAt != fx.OutOfOrder.ExpectedLastSeenAt ||
			got.Alert.WindowStartAt != fx.OutOfOrder.ExpectedWindowStartAt ||
			got.Alert.WindowEndAt != fx.OutOfOrder.ExpectedWindowEndAt {
			t.Fatalf("out-of-order state mismatch: %+v", got.Alert)
		}
	})
}

func TestAlertCoalescingBeforeVsAfterFlappingHealthBurst(t *testing.T) {
	// Reproduces the observed production flapping controller-error burst:
	// alternating active controller-error + resolved within-phase-deadline across
	// 15s sweeps inside a 5-minute window, where each flap previously generated a
	// fresh incident_* ID, persisted alert row, and logical push notification.
	f := newFixture(t)
	task := f.ready(t)
	beforeNotif := recipientMessageNotificationCount(t, f.s, f.founder.ID)

	const cycles = 10 // 10 active + 10 resolved = 20 distinct source health occurrences in 290s
	seq := int64(1)
	for i := 0; i < cycles; i++ {
		hActive := observedHealth(f.now.Unix())
		hActive.Sequence = seq
		seq++
		hActive.Phase = "blocked"
		hActive.Activity = "execution"
		hActive.ActionKind = "task"
		hActive.ActionID = task.ID
		hActive.TaskID = task.ID
		hActive.BlockedSinceAt = f.now.Unix()
		hActive.Problems = []domain.HealthProblem{{
			Component:   "controller",
			Code:        domain.Unavailable,
			FirstSeenAt: f.now.Unix(),
			LastSeenAt:  f.now.Unix(),
		}}
		publishHealth(t, f.s, f.worker.ID, hActive)
		sweepHealth(t, f.s)
		f.now = f.now.Add(14 * time.Second)

		hOK := observedHealth(f.now.Unix())
		hOK.Sequence = seq
		seq++
		hOK.Phase = "invoking"
		hOK.Activity = "execution"
		hOK.ActionKind = "task"
		hOK.ActionID = task.ID
		hOK.TaskID = task.ID
		hOK.DeadlineAt = f.now.Unix() + 300
		publishHealth(t, f.s, f.worker.ID, hOK)
		hOther := observedHealth(f.now.Unix())
		hOther.Sequence = seq
		publishHealth(t, f.s, f.other.ID, hOther)
		sweepHealth(t, f.s)
		f.now = f.now.Add(14 * time.Second)
	}

	msgs := healthMessages(t, f.s, f.worker.ID, f.founder.ID)
	afterNotif := recipientMessageNotificationCount(t, f.s, f.founder.ID)

	// Before fix: 20 unique occurrences -> 20 persisted messages -> 20 notifications.
	// After fix: 20 unique occurrences -> 2 persisted grouped messages (1 active + 1 resolved)
	// and 2 logical notifications in the 5-minute window, with exact counts (10 active, 10 resolved).
	if len(msgs) != 2 {
		t.Fatalf("expected 2 grouped messages (active + resolved) for 20 flapping occurrences, got %d: %+v", len(msgs), msgs)
	}
	if afterNotif-beforeNotif != 2 {
		t.Fatalf("expected 2 logical notifications for 20 flapping occurrences, got %d", afterNotif-beforeNotif)
	}
	var activeCount, resolvedCount int64
	for _, m := range msgs {
		if m.Alert == nil {
			t.Fatalf("missing alert metadata on health message %s", m.ID)
		}
		if m.Alert.ActionableState == "resolved" {
			resolvedCount = m.Alert.OccurrenceCount
		} else {
			activeCount = m.Alert.OccurrenceCount
		}
	}
	if activeCount != cycles || resolvedCount != cycles {
		t.Fatalf("expected active=%d resolved=%d occurrences, got active=%d resolved=%d", cycles, cycles, activeCount, resolvedCount)
	}
	t.Logf("flapping burst comparison: unique_occurrences=%d before_messages=%d after_messages=%d before_notifications=%d after_notifications=%d active_count=%d resolved_count=%d",
		cycles*2, cycles*2, len(msgs), cycles*2, afterNotif-beforeNotif, activeCount, resolvedCount)
}

func TestAlertCoalescingConcurrencyRetriesAndRestartDurability(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "private", "foundation.sqlite")
	permissions := &recordingFilePermissions{readers: make(map[string][]uint32)}
	s, err := OpenWithFiles(ctx, dbPath, FileStoreOptions{Permissions: permissions})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	// Bootstrap founder + worker
	founderKeys := securityPublic(t, "founder")
	founderID, err := s.BootstrapIdentity(ctx, founderKeys.public, op().OperationID)
	if err != nil {
		t.Fatal(err)
	}
	founderID, _ = securityActivate(t, s, founderID, founderKeys, 4100)
	workerKeys := securityPublic(t, "worker")
	workerID, err := s.RegisterIdentity(ctx, founderID.AgentID, domain.RegisterIdentityRequest{
		Command: op(), Identity: workerKeys.public,
	})
	if err != nil {
		t.Fatal(err)
	}
	workerID, _ = securityActivate(t, s, workerID, workerKeys, 4101)

	beforeNotif := recipientMessageNotificationCount(t, s, founderID.AgentID)
	baseTS := now.Unix()

	// 10 goroutines concurrently emit 100 distinct events, each replayed 3x (300 total EmitAlert calls)
	const workers = 10
	const totalEvents = 100
	const replaysPerEvent = 3
	errCh := make(chan error, workers*totalEvents)
	var wg sync.WaitGroup
	for g := 0; g < workers; g++ {
		g := g
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := g; i < totalEvents; i += workers {
				for r := 0; r < replaysPerEvent; r++ {
					_, _, err := s.EmitAlert(ctx, AlertOccurrenceInput{
						SenderID:        workerID.AgentID,
						RecipientID:     founderID.AgentID,
						AccessScope:     "founder-only",
						AffectedAgentID: workerID.AgentID,
						Cause:           "controller-error:unavailable",
						EpisodeKey:      "agent-health:gen:1:task:task_concurrent",
						TaskOrAction:    "task:task_concurrent",
						Severity:        "warning",
						ActionableState: "active",
						Kind:            "health",
						Origin:          "service",
						Urgent:          true,
						EventID:         fmt.Sprintf("evt_conc_%03d", i),
						ObservedAt:      baseTS + int64(i%60),
						Summary:         fmt.Sprintf("concurrent occurrence %d", i),
						Body:            fmt.Sprintf("Concurrent burst event %d", i),
					})
					if err != nil {
						errCh <- err
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent EmitAlert error: %v", err)
	}

	inbox, err := s.Inbox(ctx, founderID.AgentID, "", 50, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(inbox.Items) != 1 || inbox.Items[0].Alert == nil || inbox.Items[0].Alert.OccurrenceCount != totalEvents {
		t.Fatalf("expected 1 coalesced alert with count=%d, got items=%d alert=%+v",
			totalEvents, len(inbox.Items), inbox.Items)
	}
	firstMsgID := inbox.Items[0].ID
	firstGroupID := inbox.Items[0].Alert.GroupID
	if gotNotif := recipientMessageNotificationCount(t, s, founderID.AgentID) - beforeNotif; gotNotif != 1 {
		t.Fatalf("expected 1 logical notification across 300 concurrent attempts, got %d", gotNotif)
	}

	// Simulate server restart: close and reopen SQLite store
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenWithFiles(ctx, dbPath, FileStoreOptions{Permissions: permissions})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reopened.now = func() time.Time { return now }

	// Replay an existing event after restart -> must count 0 extra
	msgReplay, created, err := reopened.EmitAlert(ctx, AlertOccurrenceInput{
		SenderID:        workerID.AgentID,
		RecipientID:     founderID.AgentID,
		AccessScope:     "founder-only",
		AffectedAgentID: workerID.AgentID,
		Cause:           "controller-error:unavailable",
		EpisodeKey:      "agent-health:gen:1:task:task_concurrent",
		TaskOrAction:    "task:task_concurrent",
		Severity:        "warning",
		ActionableState: "active",
		Kind:            "health",
		Origin:          "service",
		Urgent:          true,
		EventID:         "evt_conc_042",
		ObservedAt:      baseTS + 200,
		Summary:         "post-restart replay",
		Body:            "Post-restart replay",
	})
	if err != nil || created || msgReplay.ID != firstMsgID || msgReplay.Alert.OccurrenceCount != totalEvents {
		t.Fatalf("post-restart replay failed idempotency: created=%v msg=%+v err=%v", created, msgReplay, err)
	}

	// New distinct occurrence inside the persisted 5-minute window (+250s) -> increments to 101, same message, still 1 notif
	msgInWin, created, err := reopened.EmitAlert(ctx, AlertOccurrenceInput{
		SenderID:        workerID.AgentID,
		RecipientID:     founderID.AgentID,
		AccessScope:     "founder-only",
		AffectedAgentID: workerID.AgentID,
		Cause:           "controller-error:unavailable",
		EpisodeKey:      "agent-health:gen:1:task:task_concurrent",
		TaskOrAction:    "task:task_concurrent",
		Severity:        "warning",
		ActionableState: "active",
		Kind:            "health",
		Origin:          "service",
		Urgent:          true,
		EventID:         "evt_conc_101",
		ObservedAt:      baseTS + 250,
		Summary:         "post-restart in-window",
		Body:            "Post-restart in-window",
	})
	if err != nil || created || msgInWin.ID != firstMsgID || msgInWin.Alert.GroupID != firstGroupID || msgInWin.Alert.OccurrenceCount != totalEvents+1 {
		t.Fatalf("post-restart in-window coalescing failed: created=%v msg=%+v err=%v", created, msgInWin, err)
	}
	if gotNotif := recipientMessageNotificationCount(t, reopened, founderID.AgentID) - beforeNotif; gotNotif != 1 {
		t.Fatalf("post-restart in-window update emitted duplicate notification: %d", gotNotif)
	}

	// Genuine occurrence at exact +300s after restart -> opens a new window and 2nd notification
	msgNextWin, created, err := reopened.EmitAlert(ctx, AlertOccurrenceInput{
		SenderID:        workerID.AgentID,
		RecipientID:     founderID.AgentID,
		AccessScope:     "founder-only",
		AffectedAgentID: workerID.AgentID,
		Cause:           "controller-error:unavailable",
		EpisodeKey:      "agent-health:gen:1:task:task_concurrent",
		TaskOrAction:    "task:task_concurrent",
		Severity:        "warning",
		ActionableState: "active",
		Kind:            "health",
		Origin:          "service",
		Urgent:          true,
		EventID:         "evt_conc_102",
		ObservedAt:      baseTS + domain.AlertWindowSeconds,
		Summary:         "post-restart new window",
		Body:            "Post-restart new window",
	})
	if err != nil || !created || msgNextWin.ID == firstMsgID || msgNextWin.Alert.OccurrenceCount != 1 {
		t.Fatalf("post-restart +300s occurrence failed to open new window: created=%v msg=%+v err=%v", created, msgNextWin, err)
	}
	if gotNotif := recipientMessageNotificationCount(t, reopened, founderID.AgentID) - beforeNotif; gotNotif != 2 {
		t.Fatalf("expected 2 logical notifications across two windows, got %d", gotNotif)
	}
}

func TestAlertCoalescingMeaningfulChangesQuietPeriodAndProtectedSafety(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	baseTS := f.now.Unix()
	task := f.ready(t)

	// Start a noisy 50-occurrence burst for worker A
	var noisyMsgID string
	for i := 0; i < 50; i++ {
		msg, _, err := f.s.EmitAlert(ctx, AlertOccurrenceInput{
			SenderID:        f.worker.ID,
			RecipientID:     f.founder.ID,
			AccessScope:     "founder-only",
			AffectedAgentID: f.worker.ID,
			Cause:           "controller-error:unavailable",
			EpisodeKey:      "agent-health:gen:1:task:" + task.ID,
			TaskOrAction:    "task:" + task.ID,
			Severity:        "warning",
			ActionableState: "active",
			Kind:            "health",
			Origin:          "service",
			Urgent:          true,
			EventID:         fmt.Sprintf("evt_noisy_%02d", i),
			ObservedAt:      baseTS + int64(i),
			Summary:         "noisy burst",
			Body:            "Noisy burst",
		})
		if err != nil {
			t.Fatal(err)
		}
		noisyMsgID = msg.ID
	}

	// Meaningful changes inside the same 5-minute window must deliver immediately
	// without being blocked by the noisy key.
	meaningfulCases := []struct {
		name string
		in   AlertOccurrenceInput
	}{
		{
			name: "new_affected_agent",
			in: AlertOccurrenceInput{
				SenderID: f.other.ID, RecipientID: f.founder.ID, AccessScope: "founder-only",
				AffectedAgentID: f.other.ID, Cause: "controller-error:unavailable",
				EpisodeKey: "agent-health:gen:1:task:" + task.ID, TaskOrAction: "task:" + task.ID,
				Severity: "warning", ActionableState: "active", Kind: "health", Origin: "service", Urgent: true,
				EventID: "evt_new_agent", ObservedAt: baseTS + 60, Body: "Worker B error",
			},
		},
		{
			name: "different_cause",
			in: AlertOccurrenceInput{
				SenderID: f.worker.ID, RecipientID: f.founder.ID, AccessScope: "founder-only",
				AffectedAgentID: f.worker.ID, Cause: "provider-reply-invalid",
				EpisodeKey: "agent-health:gen:1:task:" + task.ID, TaskOrAction: "task:" + task.ID,
				Severity: "warning", ActionableState: "active", Kind: "health", Origin: "service", Urgent: true,
				EventID: "evt_diff_cause", ObservedAt: baseTS + 61, Body: "Different cause",
			},
		},
		{
			name: "different_episode",
			in: AlertOccurrenceInput{
				SenderID: f.worker.ID, RecipientID: f.founder.ID, AccessScope: "founder-only",
				AffectedAgentID: f.worker.ID, Cause: "controller-error:unavailable",
				EpisodeKey: "agent-health:gen:2:task:" + task.ID, TaskOrAction: "task:" + task.ID,
				Severity: "warning", ActionableState: "active", Kind: "health", Origin: "service", Urgent: true,
				EventID: "evt_diff_episode", ObservedAt: baseTS + 62, Body: "New identity generation episode",
			},
		},
		{
			name: "severity_escalation",
			in: AlertOccurrenceInput{
				SenderID: f.worker.ID, RecipientID: f.founder.ID, AccessScope: "founder-only",
				AffectedAgentID: f.worker.ID, Cause: "controller-error:unavailable",
				EpisodeKey: "agent-health:gen:1:task:" + task.ID, TaskOrAction: "task:" + task.ID,
				Severity: "critical", ActionableState: "active", Kind: "health", Origin: "service", Urgent: true,
				EventID: "evt_escalation", ObservedAt: baseTS + 63, Body: "Escalated to critical",
			},
		},
		{
			name: "required_action",
			in: AlertOccurrenceInput{
				SenderID: f.worker.ID, RecipientID: f.founder.ID, AccessScope: "founder-only",
				AffectedAgentID: f.worker.ID, Cause: "controller-error:unavailable",
				EpisodeKey: "agent-health:gen:1:task:" + task.ID, TaskOrAction: "task:" + task.ID,
				Severity: "warning", ActionableState: "action-required", Kind: "health", Origin: "service", Urgent: true,
				EventID: "evt_action_req", ObservedAt: baseTS + 64, Body: "Human action required",
			},
		},
		{
			name: "recovery",
			in: AlertOccurrenceInput{
				SenderID: f.worker.ID, RecipientID: f.founder.ID, AccessScope: "founder-only",
				AffectedAgentID: f.worker.ID, Cause: "controller-error:unavailable",
				EpisodeKey: "agent-health:gen:1:task:" + task.ID, TaskOrAction: "task:" + task.ID,
				Severity: "info", ActionableState: "resolved", Kind: "health", Origin: "service", Urgent: false,
				EventID: "evt_recovery", ObservedAt: baseTS + 65, Body: "Recovered",
			},
		},
	}

	seenIDs := map[string]bool{noisyMsgID: true}
	for _, tc := range meaningfulCases {
		msg, created, err := f.s.EmitAlert(ctx, tc.in)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !created || seenIDs[msg.ID] {
			t.Fatalf("%s was suppressed or merged into an existing message: created=%v id=%s", tc.name, created, msg.ID)
		}
		seenIDs[msg.ID] = true
	}

	// Recipient isolation: delegate receives their own independent message and cannot read Founder's alert.
	delegateMsg, created, err := f.s.EmitAlert(ctx, AlertOccurrenceInput{
		SenderID: f.worker.ID, RecipientID: f.other.ID, AccessScope: "project-delegate",
		AffectedAgentID: f.worker.ID, Cause: "controller-error:unavailable",
		EpisodeKey: "agent-health:gen:1:task:" + task.ID, TaskOrAction: "task:" + task.ID,
		Severity: "warning", ActionableState: "active", Kind: "health", Origin: "service", Urgent: true,
		EventID: "evt_delegate_isolated", ObservedAt: baseTS + 66, Body: "Delegate alert",
	})
	if err != nil || !created || seenIDs[delegateMsg.ID] {
		t.Fatalf("recipient isolation failed: created=%v msg=%+v err=%v", created, delegateMsg, err)
	}
	if _, err := f.s.Message(ctx, f.other.ID, noisyMsgID); err == nil {
		t.Fatal("delegate unexpectedly read Founder's private alert")
	}

	// Protected handoffs: distinct IDs, exact 900s fixed expiry, intact controls, never coalesced.
	expiry1 := baseTS + 900
	perm1, err := f.s.SendMessage(ctx, f.worker.ID, domain.MessageRequest{
		Command: op(), RecipientID: f.founder.ID, Origin: "service", Kind: "permission",
		Urgent: true, ExpiresAt: expiry1, Body: "Permission request 1",
	})
	if err != nil {
		t.Fatal(err)
	}
	perm2, err := f.s.SendMessage(ctx, f.worker.ID, domain.MessageRequest{
		Command: op(), RecipientID: f.founder.ID, Origin: "service", Kind: "permission",
		Urgent: true, ExpiresAt: expiry1, Body: "Permission request 2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if perm1.ID == perm2.ID || perm1.ExpiresAt != expiry1 || perm2.ExpiresAt != expiry1 ||
		perm1.Alert == nil || perm2.Alert == nil ||
		perm1.Alert.GroupID == perm2.Alert.GroupID ||
		perm1.Alert.ActionableState != "protected-handoff" || perm2.Alert.ActionableState != "protected-handoff" {
		t.Fatalf("distinct permission handoffs were altered or coalesced: p1=%+v p2=%+v", perm1, perm2)
	}

	authRefresh, err := f.s.RequestAuthentication(ctx, f.founder.ID, f.worker.ID, domain.AuthenticationRefreshRequest{
		Command: op(), Provider: "codex", Reason: "Need fresh token",
	})
	if err != nil {
		t.Fatal(err)
	}
	if authRefresh.ExpiresAt != f.now.Unix()+900 || authRefresh.AuthenticationRefresh == nil ||
		authRefresh.Alert == nil || authRefresh.Alert.ActionableState != "protected-handoff" ||
		authRefresh.Alert.EpisodeKey != "notice:"+authRefresh.ID {
		t.Fatalf("authentication-refresh handoff lost expiry/controls/alert metadata: %+v", authRefresh)
	}

	help1, err := f.s.RequestAssistanceHelp(ctx, f.worker.ID, domain.AssistanceHelpRequest{
		Command: op(), Mode: "tmux", Purpose: "authentication", Provider: "codex", Reason: "Codex login needed",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(help1.Messages) == 0 || help1.Messages[0].ExpiresAt != f.now.Unix()+900 || help1.Messages[0].Help == nil ||
		help1.Messages[0].Alert == nil || help1.Messages[0].Alert.ActionableState != "protected-handoff" ||
		help1.Messages[0].Alert.EpisodeKey != "notice:"+help1.Messages[0].ID {
		t.Fatalf("assistance help handoff lost expiry/controls/alert metadata: %+v", help1)
	}

	// Quiet period with healthy heartbeats and no stalled work produces zero reminders across multiple 5-minute sweeps.
	var quietSeq int64 = 1
	publishHealthy := func() {
		for _, id := range []string{f.worker.ID, f.other.ID} {
			h := observedHealth(f.now.Unix())
			h.Sequence = quietSeq
			h.LastActionKind = "task"
			h.LastActionID = task.ID
			h.LastActionAt = f.now.Unix()
			publishHealth(t, f.s, id, h)
		}
		quietSeq++
	}
	publishHealthy()
	sweepHealth(t, f.s)
	quietBeforeMsgs, err := f.s.MessageHistory(ctx, f.founder.ID, "received", "all", "", "", 200)
	if err != nil {
		t.Fatal(err)
	}
	quietBeforeNotifs := recipientMessageNotificationCount(t, f.s, f.founder.ID)
	for range 4 {
		f.now = f.now.Add(5 * time.Minute)
		publishHealthy()
		sweepHealth(t, f.s)
	}
	quietAfterMsgs, err := f.s.MessageHistory(ctx, f.founder.ID, "received", "all", "", "", 200)
	if err != nil {
		t.Fatal(err)
	}
	quietAfterNotifs := recipientMessageNotificationCount(t, f.s, f.founder.ID)
	if len(quietAfterMsgs.Items) != len(quietBeforeMsgs.Items) || quietAfterNotifs != quietBeforeNotifs {
		for _, m := range quietAfterMsgs.Items {
			t.Logf("msg id=%s kind=%s from=%s body=%q", m.ID, m.Kind, m.SenderID, m.Body)
		}
		t.Fatalf("quiet period generated unexpected reminders: msgs %d->%d notifs %d->%d",
			len(quietBeforeMsgs.Items), len(quietAfterMsgs.Items), quietBeforeNotifs, quietAfterNotifs)
	}
}

func TestAlertCoalescingSQL19MigrationPreservesLegacyMessages(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "private", "foundation.sqlite")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}

	// 1. Initialize an SQL18 database and seed a legacy ungrouped health message (no Alert field).
	oldDB, err := database.Open(ctx, dbPath, serverSchemas()[:18], 5)
	if err != nil {
		t.Fatal(err)
	}
	var oldVer int
	if err := oldDB.QueryRowContext(ctx, "PRAGMA user_version").Scan(&oldVer); err != nil || oldVer != 18 {
		t.Fatalf("expected SQL18, got %d err=%v", oldVer, err)
	}
	now := int64(1700004000)
	founder := domain.Agent{ID: "agent_legacy_founder", Name: "Founder", Founder: true, Active: true, Mode: "manual", Revision: 1, CreatedAt: now}
	worker := domain.Agent{ID: "agent_legacy_worker", Name: "Worker", Active: true, Mode: "ai", Revision: 1, CreatedAt: now}
	legacyMsg := domain.Message{
		ID:          "message_legacy_ungrouped_1",
		SenderID:    worker.ID,
		RecipientID: founder.ID,
		Origin:      "service",
		Kind:        "health",
		Urgent:      true,
		State:       "pending",
		CreatedAt:   now,
		Revision:    1,
		Body:        "Foundation server health observation for agent_legacy_worker: active incident (incident_old_1). Reason: provider-reply-invalid.",
	}
	fb, _ := json.Marshal(founder)
	wb, _ := json.Marshal(worker)
	mb, _ := json.Marshal(legacyMsg)
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO agents(id,data,credential_hash,active) VALUES(?,?,?,?)", []any{founder.ID, fb, "legacy_hash_founder", 1}},
		{"INSERT INTO agents(id,data,credential_hash,active) VALUES(?,?,?,?)", []any{worker.ID, wb, "legacy_hash_worker", 1}},
		{"INSERT INTO messages(id,data,sender_id,recipient_id,state,urgent) VALUES(?,?,?,?,?,?)",
			[]any{legacyMsg.ID, mb, legacyMsg.SenderID, legacyMsg.RecipientID, "pending", 1}},
	} {
		if _, err := oldDB.ExecContext(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := oldDB.Close(); err != nil {
		t.Fatal(err)
	}

	// 2. Open with current SQL19 Store and verify migration, legacy read compatibility, and new coalescing.
	permissions := &recordingFilePermissions{readers: make(map[string][]uint32)}
	store, err := OpenWithFiles(ctx, dbPath, FileStoreOptions{Permissions: permissions})
	if err != nil {
		t.Fatalf("SQL18->SQL19 migration failed: %v", err)
	}
	defer store.Close()

	var newVer int
	if err := store.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&newVer); err != nil || newVer != len(serverSchemas()) {
		t.Fatalf("expected SQL%d after migration, got %d err=%v", len(serverSchemas()), newVer, err)
	}
	gotLegacy, err := store.Message(ctx, founder.ID, legacyMsg.ID)
	if err != nil {
		t.Fatalf("legacy ungrouped message unreadable after SQL19 migration: %v", err)
	}
	if gotLegacy.Body != legacyMsg.Body || gotLegacy.Alert != nil || gotLegacy.State != "pending" {
		t.Fatalf("legacy ungrouped message altered after SQL19 migration: %+v", gotLegacy)
	}

	// New alerts coalesce cleanly after upgrade without disturbing legacy messages.
	for i := 0; i < 3; i++ {
		_, _, err := store.EmitAlert(ctx, AlertOccurrenceInput{
			SenderID:        worker.ID,
			RecipientID:     founder.ID,
			AccessScope:     "founder-only",
			AffectedAgentID: worker.ID,
			Cause:           "provider-reply-invalid",
			EpisodeKey:      "agent-health:gen:1:agent:" + worker.ID,
			TaskOrAction:    "agent:" + worker.ID,
			Severity:        "warning",
			ActionableState: "active",
			Kind:            "health",
			Origin:          "service",
			Urgent:          true,
			EventID:         fmt.Sprintf("evt_post_mig_%d", i),
			ObservedAt:      now + 1000 + int64(i),
			Summary:         "post-migration alert",
			Body:            "Post-migration alert",
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	inbox, err := store.Inbox(ctx, founder.ID, "", 20, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(inbox.Items) != 2 {
		t.Fatalf("expected legacy ungrouped message + 1 new grouped message, got %d", len(inbox.Items))
	}

	// 3. Older SQL18 binary must fail closed when attempting to open SQL19.
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Open(ctx, dbPath, serverSchemas()[:18], 5); err == nil {
		t.Fatal("SQL18 schema unexpectedly opened an SQL19 database")
	}
}
