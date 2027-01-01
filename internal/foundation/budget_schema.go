package foundation

// SQL19 adds per-agent daily/weekly/monthly credit budget caps, atomic
// pre-invocation credit reservations, Founder-only scoped exceptions, and
// durable budget audit history. Period accounting reads the immutable
// agent_usage_events ledger rather than resettable agent_usage_state counters.
const creditBudgetSchema = `
CREATE TABLE agent_credit_budgets (
 agent_id TEXT PRIMARY KEY REFERENCES agents(id),
 revision INTEGER NOT NULL CHECK(revision >= 1),
 daily_micro_credits INTEGER CHECK(daily_micro_credits IS NULL OR daily_micro_credits >= 0),
 weekly_micro_credits INTEGER CHECK(weekly_micro_credits IS NULL OR weekly_micro_credits >= 0),
 monthly_micro_credits INTEGER CHECK(monthly_micro_credits IS NULL OR monthly_micro_credits >= 0),
 updated_at INTEGER NOT NULL,
 updated_by TEXT NOT NULL REFERENCES agents(id),
 reason TEXT NOT NULL,
 data BLOB NOT NULL
);
CREATE TABLE agent_credit_reservations (
 id TEXT PRIMARY KEY,
 agent_id TEXT NOT NULL REFERENCES agents(id),
 invocation_id TEXT NOT NULL,
 operation_scope TEXT NOT NULL,
 status TEXT NOT NULL CHECK(status IN ('active','uncertain','settled','released')),
 bounded INTEGER NOT NULL CHECK(bounded IN (0,1)),
 reserved_micro_credits INTEGER NOT NULL CHECK(reserved_micro_credits >= 0),
 settled_micro_credits INTEGER NOT NULL DEFAULT 0 CHECK(settled_micro_credits >= 0),
 usage_event_id TEXT NOT NULL DEFAULT '',
 exception_id TEXT NOT NULL DEFAULT '',
 reserved_at INTEGER NOT NULL,
 updated_at INTEGER NOT NULL,
 data BLOB NOT NULL,
 UNIQUE(agent_id, invocation_id)
);
CREATE INDEX agent_credit_reservations_active ON agent_credit_reservations(agent_id, status, reserved_at);
CREATE INDEX agent_credit_reservations_scope ON agent_credit_reservations(agent_id, operation_scope, reserved_at);
CREATE TABLE agent_credit_exceptions (
 id TEXT PRIMARY KEY,
 agent_id TEXT NOT NULL REFERENCES agents(id),
 operation_scope TEXT NOT NULL,
 status TEXT NOT NULL CHECK(status IN ('active','consumed','revoked')),
 extra_micro_credits INTEGER NOT NULL CHECK(extra_micro_credits > 0),
 granted_by TEXT NOT NULL REFERENCES agents(id),
 granted_at INTEGER NOT NULL,
 expires_at INTEGER NOT NULL,
 reservation_id TEXT NOT NULL DEFAULT '',
 data BLOB NOT NULL
);
CREATE INDEX agent_credit_exceptions_lookup ON agent_credit_exceptions(agent_id, status, expires_at, id);
CREATE TABLE agent_credit_budget_audit (
 sequence INTEGER PRIMARY KEY AUTOINCREMENT,
 id TEXT NOT NULL UNIQUE,
 agent_id TEXT NOT NULL,
 actor_id TEXT NOT NULL,
 event_type TEXT NOT NULL,
 operation_scope TEXT NOT NULL DEFAULT '',
 invocation_id TEXT NOT NULL DEFAULT '',
 reservation_id TEXT NOT NULL DEFAULT '',
 exception_id TEXT NOT NULL DEFAULT '',
 blocking_period TEXT NOT NULL DEFAULT '',
 created_at INTEGER NOT NULL,
 data BLOB NOT NULL
);
CREATE INDEX agent_credit_budget_audit_agent ON agent_credit_budget_audit(agent_id, sequence DESC);
CREATE INDEX agent_credit_budget_audit_created ON agent_credit_budget_audit(created_at DESC, sequence DESC);
`
