# Shared Alert Grouping and Coalescing Contract (v1)

This contract defines the shared alert semantic key, fixed five-minute grouping
window, delivery idempotency, safety preservation, and client rendering rules
for Foundation server (`thtpark/fdn`), Web Messages (`thtpark/fdn-ui-webapp`),
and Apple clients (Mac, iPhone, and iPad; linked task
`task_643deb56a396bd3b6c52b8471233e78b`).

Synthetic cross-client test vectors live in `testdata/alert-grouping-fixtures.json`.

## 1. Canonical Semantic Key

An alert group key is derived strictly from seven normalized UTF-8 fields.
Never match only body text, rendered strings, or volatile timestamps.

1. `recipient_scope`: `"recipient:<recipient_id>|scope:<access_scope>"` where
   `access_scope` is lowercase (`founder-only`, `project-delegate`,
   `self-service`, or `private`, defaulting to `private`).
2. `affected_agent_id`: Trimmed affected agent ID (or `""` when project-wide
   without a single affected worker).
3. `cause`: Lowercased, trimmed machine cause code (for example,
   `controller-error:unavailable`, `provider-reply-invalid`, `reply-overdue`,
   `work-stalled`, `task-escalation`, `recovery-review`, `project-attention`,
   `responsibility-handoff`, `authentication-refresh:codex`,
   `assistance-help:screen`).
4. `episode_key`: Stable episode family identifier (for example,
   `agent-health:gen:<generation>:task:<task_id>`,
   `agent-health:gen:<generation>:delivery:<hashed_delivery>`,
   `recovery-hold:<hold_digest>`, `notice:<protected_message_id>`). Never use a
   per-retry random incident ID for coalesced health episodes, and never place
   private message/room IDs unhashed into `episode_key` or `task_or_action`.
5. `task_or_action`: Trimmed task/project/hashed-delivery/action scope (or `""`).
6. `severity`: Normalized to `"info"` | `"warning"` | `"critical"`.
   - `critical`, `urgent`, `error`, `high` -> `"critical"`
   - `warning`, `warn`, `medium` -> `"warning"`
   - everything else -> `"info"`
7. `actionable_state`: Normalized to `"active"` | `"action-required"` |
   `"protected-handoff"` | `"resolved"`.
   - `resolved`, `recovered`, `settled` -> `"resolved"`
   - `protected-handoff`, `protected`, `handoff` -> `"protected-handoff"`
   - `action-required`, `actionable` -> `"action-required"`
   - everything else -> `"active"`

### Digest Encoding

Serialize the seven normalized strings as a compact JSON array with no spaces
and no HTML escaping (`<`, `>`, `&` kept literal):

```text
canonical = JSON.stringify([
  recipient_scope,
  affected_agent_id,
  cause,
  episode_key,
  task_or_action,
  severity,
  actionable_state
])
semantic_key = lowercase_hex(SHA256(UTF8(canonical)))
group_id     = "alertgrp_" + lowercase_hex(SHA256(UTF8(semantic_key + "|" + decimal(window_start_at))))[0:32]
```

## 2. Fixed Five-Minute Window and Idempotency

- Window duration: `AlertWindowSeconds = 300` seconds.
- Window bounds: `[window_start_at, window_start_at + 300)` (half-open; ends
  just before 300 seconds from the first occurrence).
  - An equivalent occurrence at `window_start_at + 299` coalesces into the
    existing window.
  - A genuine occurrence at `window_start_at + 300` (or later) opens a new
    window, a new alert message row, and a new logical notification.
- Event idempotency: `(semantic_key, event_id)` is durably recorded in
  `alert_event_receipts`. Replaying the same source event 100 times (even across
  restarts or past 300 seconds) counts once, never mutates counters/timestamps,
  and never starts a new window.
- Out-of-order arrivals:
  - An event falling inside an existing `[window_start_at, window_end_at)` joins
    that window and updates `first_seen_at`/`last_seen_at`/`occurrence_count`.
  - An earlier out-of-order event strictly before `window_start_at` whose
    five-minute window covers all existing events in that window (`last_seen_at
    < observed_at + 300`) and does not overlap a prior window absorbs cleanly
    into that group while keeping `group_id` and `message_id` stable.
- Bounded notifications and live observer refresh: Within any rolling
  five-minute window for one `(recipient, semantic_key)`, the server creates at
  most one persisted alert message and emits at most one logical
  `update_feed`/`update_recipients` notification (`topic = "message"`). In-place
  repeat counter updates do not bump `revision` or insert duplicate
  `update_feed` rows; instead they advance a bounded `alert_groups`
  `refresh_sequence` that wakes only scoped `alert-refresh` / matching-source
  observers (such as live `inbox`, `messageHistory`, and `message` views) so
  continuously connected clients observe updated occurrence counts and latest
  timestamps without reconnecting, polling, or waking unrelated consumers.
- Quiet periods emit zero reminders.
- Bounded audit details: `details` keeps at most 16 `AlertOccurrence` items per
  group (retaining the earliest trigger plus the 15 most recent non-secret
  occurrences).

## 3. Meaningful Changes and Safety Preservation

The following always produce a distinct `semantic_key` and deliver immediately
without being blocked by any noisy key:

- New affected agent
- Different cause or distinct episode (such as new identity generation or new
  recovery hold)
- Severity escalation (`info` -> `warning` -> `critical`)
- New required action (`actionable_state` transition)
- Recovery / resolution (`actionable_state = "resolved"`, `severity = "info"`)
- Separate recipient or access scope (strict recipient isolation)

Protected handoffs (`kind` in `authentication`, `authentication-refresh`,
`permission`, and `session` with `message_help_*` IDs) always keep:

- Exact original notice IDs
- Exact fixed `expires_at` (900 seconds; never extended by grouping/delivery)
- Distinct non-coalesced rows (`episode_key = "notice:<message_id>"`,
  `actionable_state = "protected-handoff"`)
- Intact protected controls (`help`, `authentication_refresh`) and existing
  approval/retry rules

Grouping grants no authority and discards no pending action.

## 4. Wire Contract and Backward Compatibility

- `domain.Message` adds optional field #26 `alert` (`*AlertGroup`).
- Frozen S2 base `payload.proto` remains byte-identical (fields 1..25).
- Upgraded S2 clients negotiate `AlertGroupingOffer` (`.v2` message operations)
  defined by `internal/message/alert_grouping.proto`. Legacy v1 callers receive
  `Go_Message` projected to fields 1..25.
- Older persisted messages without `alert` metadata remain readable. Clients
  must render legacy ungrouped alerts cleanly:
  - Coalesce legacy ungrouped `kind == "health"` messages only when an explicit
    legacy producer shape identifies `(recipient, affected_agent, cause,
    episode/task/project scope, urgency, resolved_state)` inside
    `[first_created_at, first_created_at + 300)`. Keep unidentified legacy
    service notices and distinct responsibility handoffs on separate rows rather
    than merging unrelated records or attributing self-addressed notices
    (`sender_id == recipient_id`) to the recipient.
  - Preserve legacy group identity (`group_id`) across live updates when an
    earlier equivalent record arrives inside the same five-minute window so
    active selection, expansion state, and keyboard focus remain intact.
  - Never merge distinct legacy protected handoffs (`authentication`,
    `authentication-refresh`, `permission`, `session` / `help` / `help_scope`).

## 5. Client Rendering Invariants (Web and Apple)

- Render one stable row per alert group showing:
  - Occurrence count
  - First and latest timestamps
  - Current severity / actionable state
  - Expandable authorized details (keyboard and screen-reader accessible)
  - Reachable distinct controls for every protected/actionable item
- Deduplicate source messages by `id` across overlapping pages, refresh,
  out-of-order updates, and reconnect. Never sum `occurrence_count` across
  repeated snapshots of the same `message.id` or `group_id`.
- Preserve stable ordering, active selection, expansion state, and unread state
  across updates and reconnect.
- Passive viewing (listing, selecting, expanding/collapsing) must never
  acknowledge, mark read, or resolve an alert.
- Clearly distinguish unread alert item counts from alert group counts (and
  keep both distinct from room unread counts).
