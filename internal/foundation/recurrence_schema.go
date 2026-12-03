package foundation

const recurrenceRetentionSchema = `
CREATE TABLE task_occurrences (
 id TEXT PRIMARY KEY,
 parent_id TEXT NOT NULL REFERENCES tasks(id),
 period_key TEXT NOT NULL,
 child_task_id TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL DEFAULT 'generated' CHECK(status IN ('generated','skipped-reconcile')),
 spec_generation INTEGER NOT NULL,
 schedule_revision INTEGER NOT NULL,
 project_epoch INTEGER NOT NULL,
 assignee_id TEXT NOT NULL,
 window_start INTEGER NOT NULL,
 window_end INTEGER NOT NULL,
 due_at INTEGER NOT NULL,
 generated_at INTEGER NOT NULL,
 inherited_readiness INTEGER NOT NULL DEFAULT 0 CHECK(inherited_readiness IN (0,1)),
 data BLOB NOT NULL,
 CHECK((status = 'generated' AND child_task_id <> '') OR (status = 'skipped-reconcile' AND child_task_id = '')),
 UNIQUE(parent_id, period_key)
);
CREATE UNIQUE INDEX task_occurrences_unique_child ON task_occurrences(child_task_id) WHERE child_task_id <> '';
CREATE INDEX task_occurrences_parent_due ON task_occurrences(parent_id, due_at DESC, id DESC);
CREATE INDEX events_created_sequence ON events(created_at, sequence);
CREATE INDEX update_feed_created_sequence ON update_feed(created_at, sequence);
CREATE INDEX audit_created_sequence ON audit(created_at, sequence);
`
