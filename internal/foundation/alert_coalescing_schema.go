package foundation

const alertCoalescingSchema = `
CREATE TABLE alert_groups (
  group_id TEXT PRIMARY KEY,
  semantic_key TEXT NOT NULL,
  sender_id TEXT NOT NULL DEFAULT '',
  recipient_id TEXT NOT NULL,
  message_id TEXT NOT NULL UNIQUE,
  window_start_at INTEGER NOT NULL,
  window_end_at INTEGER NOT NULL,
  first_seen_at INTEGER NOT NULL,
  last_seen_at INTEGER NOT NULL,
  occurrence_count INTEGER NOT NULL,
  refresh_sequence INTEGER NOT NULL DEFAULT 0,
  data BLOB NOT NULL
);
CREATE UNIQUE INDEX alert_groups_key_window ON alert_groups(semantic_key, window_start_at);
CREATE INDEX alert_groups_key_latest ON alert_groups(semantic_key, window_start_at DESC);
CREATE INDEX alert_groups_recipient ON alert_groups(recipient_id, last_seen_at DESC);
CREATE INDEX alert_groups_refresh ON alert_groups(refresh_sequence);

CREATE TABLE alert_event_receipts (
  semantic_key TEXT NOT NULL,
  event_id TEXT NOT NULL,
  group_id TEXT NOT NULL,
  message_id TEXT NOT NULL,
  observed_at INTEGER NOT NULL,
  PRIMARY KEY (semantic_key, event_id)
);
CREATE INDEX alert_event_receipts_group ON alert_event_receipts(group_id, observed_at DESC);

CREATE TABLE alert_refresh_state (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  sequence INTEGER NOT NULL DEFAULT 0
);
INSERT INTO alert_refresh_state(id, sequence) VALUES(1, 0);
`
