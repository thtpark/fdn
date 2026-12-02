package foundation

const usageSchema = `
CREATE TABLE agent_usage_events (
 sequence INTEGER PRIMARY KEY AUTOINCREMENT,
 id TEXT NOT NULL UNIQUE,
 agent_id TEXT NOT NULL REFERENCES agents(id),
 binding_id TEXT NOT NULL,
 key_generation INTEGER NOT NULL,
 invocation_id TEXT NOT NULL,
 task_id TEXT NOT NULL DEFAULT '',
 run_id TEXT NOT NULL DEFAULT '',
 phase TEXT NOT NULL,
 provider TEXT NOT NULL,
 model TEXT NOT NULL DEFAULT '',
 outcome TEXT NOT NULL DEFAULT '',
 credit_source TEXT NOT NULL CHECK(credit_source IN ('provider','estimated','local')),
 token_source TEXT NOT NULL CHECK(token_source IN ('provider','estimated','none')),
 invocations INTEGER NOT NULL CHECK(invocations >= 1),
 input_tokens INTEGER NOT NULL CHECK(input_tokens >= 0),
 cached_input_tokens INTEGER NOT NULL CHECK(cached_input_tokens >= 0),
 cache_write_tokens INTEGER NOT NULL CHECK(cache_write_tokens >= 0),
 output_tokens INTEGER NOT NULL CHECK(output_tokens >= 0),
 reasoning_tokens INTEGER NOT NULL CHECK(reasoning_tokens >= 0),
 total_tokens INTEGER NOT NULL CHECK(total_tokens >= 0),
 premium_requests_micro INTEGER NOT NULL DEFAULT 0 CHECK(premium_requests_micro >= 0),
 nano_aiu INTEGER NOT NULL DEFAULT 0 CHECK(nano_aiu >= 0),
 duration_ms INTEGER NOT NULL DEFAULT 0 CHECK(duration_ms >= 0),
 micro_credits INTEGER NOT NULL CHECK(micro_credits >= 0),
 recorded_at INTEGER NOT NULL,
 data BLOB NOT NULL,
 UNIQUE(agent_id, invocation_id)
);
CREATE INDEX agent_usage_events_agent_time ON agent_usage_events(agent_id, recorded_at DESC, sequence DESC);
CREATE INDEX agent_usage_events_time ON agent_usage_events(recorded_at DESC, sequence DESC);
CREATE INDEX agent_usage_events_agent_seq ON agent_usage_events(agent_id, sequence);

CREATE TABLE agent_usage_state (
 agent_id TEXT PRIMARY KEY REFERENCES agents(id),
 revision INTEGER NOT NULL,
 reset_sequence INTEGER NOT NULL,
 reset_at INTEGER NOT NULL,
 reset_by TEXT REFERENCES agents(id),
 reset_reason TEXT NOT NULL DEFAULT '',
 updated_at INTEGER NOT NULL,
 data BLOB NOT NULL
);
`
