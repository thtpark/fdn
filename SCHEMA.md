# Foundation data and authority contracts

Current API and application schema version: **2**. This document describes the
Go implementation contract, not a direct-database client protocol. Read
[COMMANDS.md](COMMANDS.md) for wire inputs and [DEVELOPMENT.md](DEVELOPMENT.md)
for migrations.
Native message protocol version is **2**. Server SQLite migration version is
**18**. Local-worker SQLite remains **1**. Existing SQL5-SQL17 databases advance
through ordered SQL18 after verified SQL10 filesystem materialization.
SQL18 adds `task_dependencies(task_id, prerequisite_id)`, the reverse index
`task_dependents` and a partial `tasks_outcome_owner` index. SQL17 binaries
cannot open SQL18. Existing tasks have no implicit policy or dependencies.
SQL17 indexes target preflights, maintenance reservations, executing upgrades,
active Founders and unleased permit hashes. SQL16 binaries cannot open SQL17.
Earlier server-state formats below SQL5 remain unsupported.
Deploy the server first. Version 2 requires account-bound public-key admission
and mutual TLS; legacy bearer credentials/invitations cannot authenticate or
create new runtime identities. Native multi-UID qualification is separate from
source-bound software tests and has not been performed.

## Optional operation recovery

The `recovery.proto` extension is negotiated separately from the frozen base.
The server retains one private snapshot and at most one pending recheck per
agent in settings, scoped to the active identity generation. Each of at most
32 items names one disposition by an opaque hash. A change to the retained
attempt, basis or retry deadline invalidates the prior control. Worker
timestamps order observations. Only fresh observations advance server receipt
time. Duplicate delivery cannot extend the 90-second freshness interval.

Only the authenticated subject reports its own observations. The subject and
Founder may read them. A recheck requires current Founder authority, an
eligible exact item and an active AI target. Authority, target revision,
expiry and eligibility are checked again on delivery. The receipt records a
request to scan. The worker retains all execution authority checks and the
private journal. No SQL or base protocol migration is required.

### Founder recovery for one worker

The separately negotiated `recover-work` and `recovery-status` operations
reuse the reason-only request, recovery snapshot and agent-operation receipt
contracts, with optional observation-time `mode` and `agent_revision` fields
appended to `OperationRecoveryReport` for `recovery-status`. A new worker
reports support only on the negotiated status path, reads/reconciles mode
authority before capturing local items, and never relabels pre-capture items
with later authority. The server rejects pre-pause, pre-resume or mismatched
status reports instead of stamping them with receipt-time mode authority.
The original `recovery` route caps reports at fields 1-3 for older peers and
revokes the work-recovery signal. Identity replacement invalidates the
snapshot. A worker may continue reporting to an older server.

Selection and enqueue share the original command transaction. The explicit
`work-recovery` and `idle-reset` kinds require a scope hash and current
issuer and worker generations. Older workers cannot mistake a guarded idle
reset for the explicit reset that may cancel work. A private operation
result identifies the step performed. A rejected reply's one-review grant
and its pending delivery receipt commit together on the worker. Re-delivery
cannot authorize another review. The grant does not replenish retries,
change task decisions or transfer a raw reply. No release pin or database
schema version changes.

## Internal contribution and delivery

Read [IMPROVEMENT.md](IMPROVEMENT.md). Shipped SQL12 retains its immutable
delivery tables (`repositories`, `delivery_artifacts`, `software_products`,
`software_builds`, `software_releases`, `software_inventory`,
`software_consumers`, `software_deployments`, `software_preflights`, plus
legacy `improvements`/`maintenance_reservations`). SQL13 appends realtime
Messenger rooms (`direct`, `group` and `project`), room messages (`reply_to_id`,
mentions, inline media and file attachments, per-member read receipts) and
per-recipient room response deliveries without rewriting SQL1-SQL12. SQL14
appends immutable per-invocation `agent_usage_events` and current per-agent
`agent_usage_state` counters/reset watermarks without rewriting SQL1-SQL13;
current usage summaries are team-readable while date-range queries and counter
resets are Founder-only. SQL15 appends `task_occurrences` (`UNIQUE(parent_id,
period_key)`) and retention sequence/time indexes without rewriting SQL1-SQL14.

`project_foundation` is built in whenever an active Founder exists and is
materialized transactionally on first write; name collisions never confer
authority. Self-healing, self-improvement and internal tools always start with
creating a `Task` (`project_foundation` or the tool's owning project, with
required `description` explaining what will be done and why, `acceptance_criteria`,
optional `related_task_id`, and server-only `incident_id` for deduplicated
health-episode draft proposals), never Adhoc standing readiness. Related
original tasks retain their own project, parent, approval/retry and acceptance.
Current Founder or appointed project delegates triage/assign tasks, adjust
`priority`/`importance` (without invalidating readiness or resetting retry
counters), approve readiness so agents can start working, and independently
verify completed tasks. Founder alone configures native rollout intent.

There is no separate maintenance-allowance, window or slice limit on
self-healing, self-improvement or internal tools: tasks run in unified
`priority`/`importance` order under the existing single local/server work slot.
Source and build changes invalidate task readiness; claims bind exact source
context. Actual integration precedes source acceptance and independently
accepted platform builds precede atomic release publication.

Git bundles are immutable complete SHA-256-verified files; branch changes and
operation receipts commit transactionally. Only the active assigned coding run
updates its approved actor work ref. Independent current verification binds
reported source/result, base/head and exact candidate. No raw Git command,
private filesystem path, force ref update or database write is accepted.
From 0.3.54, only Founder upstream imports write the protected
`refs/heads/upstream/BRANCH` tracking refs: forward-only, revision- and
base-bound, and recorded in a private `repository.upstream` history row.
They reuse the existing ref JSON and repository-merge payload; no SQL
migration or payload-schema change is involved. The upstream URL remains
Founder-local CLI state.

Explicit file submission transfers immutable registry custody without copying
private owner credentials or inventing an enrolled service actor. Original
owner provenance remains; mutation/deletion/re-sharing is denied thereafter.
Registry readership derives from current source/project authority or exact
native target permits. Byte storage and backup materialization reuse the
existing single Foundation file store, preserving SQL9 chunk/hash recovery,
receipts and identity quarantine.

Internal releases bind product/revision/source/platform/files/dependencies and
a separately provisioned distribution signature. Permission signatures and
fresh nonce start leases are separate from that signature. Preflight,
authorization, status and native completion remain exact Founder/target/
computer/key-generation-bound. Root maintenance can read or operate only its
approved Foundation instance. Queued is not installed; native verified results
do not clear unrelated fences or newer/manual mode intent.

New/existing tools share product records, but vendor/unknown provenance cannot
be re-signed as internally built software. Observations never establish
managed installation; only exact native receipts do. Consumer dependencies
pin release/platform/digest/purpose. Capability labels confer no tool,
authentication, OS, spending or plugin authority.

## Persistence and transaction boundaries

Foundation owns a private SQLite database, normally
`/var/lib/fdn/foundation.sqlite`. Agents use the inner HTTPS API over pinned SSH
stdio/Unix ingress, carrying bounded protobuf frames rather than HTTP; they cannot submit
arbitrary SQL, raw documents, bulk writes or replication traffic. The Go SQLite
driver uses WAL, `synchronous(FULL)`, foreign keys, a 10-second busy timeout,
immediate write transactions, and at most eight connections. Writes serialize;
SQLite is not distributed multi-master storage.

Each runner has an independent private `local.sqlite` under `state_dir`.
The identity service and runner use distinct state directories but the same
existing installing user's UID/HOME. That user owns the keys, profiles, provider
credentials and runner database. Application databases, configurations, locks,
state directories and owners are checked. Private directories/files and IPC
use 0700/0600; the user's existing HOME permissions are not changed.
`PRAGMA user_version` is local to each database. Server SQL5 is the minimum
existing database version; older and future unsupported versions fail closed.
Fresh empty databases use the immutable ordered initialization statements.
SQL6 appends shared notes and scoped-update triggers. SQL7 preserves identity
JSON and existing records while rebuilding account/challenge foreign keys for
multiple Founder device bindings, adding device-scoped request/key/receipt
metadata and independent Founder owner records. Shipped SQL1-SQL6 are unchanged.
SQL8 adds only history/observer indexes; shipped SQL1-SQL7 and private message
bytes, insertion order, receipts, identity/work records and history retention
remain unchanged. SQL9 appends deliberate publications/immutable versions and
private file metadata, chunks, grants and receipts without rewriting SQL1-SQL8.
SQL10 appends pinned file-store state and a durable ACL reconciliation journal.
Live payloads move from SQL9 chunks to one Foundation-owned filesystem store;
chunk hashes/progress, IDs, grants, receipts and recovery evidence remain.
Older binaries cannot open SQL10. Logical content deletion does not certify
physical erasure from backups/WAL/free pages or previously downloaded copies.

New user defaults are grouped under `$HOME/.foundation`: private `config`,
runner `state`, key `identity`, socket `run`, owned `workspaces`, managed `bin`
and `guidance`. Explicit configuration/native service paths are not rewritten.
Changing this filesystem layout needs no API, native message or SQL version
change and never re-enrolls an identity. Other layouts are not automatically
discovered; explicit current-format configuration paths remain valid.
External tool directories/environment settings and platform discovery/service
locations retain their own contracts.

Native coding children receive local `FDN_WORKER_CONFIG` from their already
loaded worker configuration. Worker CLI/service selection is explicit flag,
that local binding, then normal HOME default; Foundation server commands ignore
the binding. Text-only calls receive none and inherited unrelated values are
stripped. This local runtime context is not a DTO, new identity, state migration,
provider credential or project/OS authority.

Founder `agent add` is a client-side, current-user SSH installation saga, not
a new authority or schema. It uses existing transactional signed registration.
Its private local journal binds the original Founder/operation, exact target,
explicit direct/`--via-foundation` route, server instance/release, signed public request/profile and acknowledged native
stages. Unknown native effects retain a fence; receipt replay never installs a
different source or rotates keys. `agent add-status` reads only that local
evidence. The optional Founder-only `relay.agent-add.open` native operation opens
the exact literal worker IP/SSH port from Foundation, using connection-local
bounded tickets, capability-specific read/write/close operations and existing
relay chunks. Worker SSH authentication/encryption
and host pins remain end-to-end from Founder, not server-side login.
Each raw local proxy retains its admitted owner transport across renewal and
closes its exact ticket on disconnect; owner withdrawal/expiry still stops it.
The new typed payload changes the locked native fingerprint and requires
compatible programs, without a SQL/API/application-schema/native-version bump.
Existing local journals omit the route and retain the direct default.
`assistance status` reads the exact session retained by an assistance
open operation, with ordinary current party authorization; it never creates,
opens or retries a session. Neither status command changes SQL/API/native versions.

Screens require explicit current profiles with verified geometry and a matching
local backend. Per-worker `vnc_address`/`vnc_verified` are unsupported; only their
empty/false serialized slots are accepted when reading current baseline
configurations, and new writes omit them. No display environment implicitly
creates a whole-desktop profile or screen authorization.

### Server tables

| Table | Contract |
| --- | --- |
| `agents` | Immutable identity, display name, Founder/active/banned state, sponsor, timestamps, mode/revision, Founder mode-request attribution and optional independently revisioned Founder/self provider/model preferences; the historical credential-hash column is unused by authentication |
| `invitations` | Historical SQL storage retained by immutable schema definitions; no input type, runtime operation or receipt adapter exists |
| `agent_identities` | Original agent binding plus Founder-only additional `device_id` bindings, each with independent request, SSH user/UID, approved keys, generations and state; generated `agent_id` retains the owning actor foreign key |
| `identity_accounts` | Durable one-enrollment/one-UID/one-SSH-user reservation; historical `agent_id` column identifies the original agent binding or additional device binding, never another actor |
| `identity_keys` | Globally unique canonical public-key fingerprints, owning agent/device/generation/kind and retired-key reservations |
| `identity_requests` | Signed public request fingerprint and exact agent/device/key-generation replay binding |
| `identity_challenges` | Hashed one-time expiring activation nonce per enrollment binding/key generation |
| `identity_receipts` | Exact operation receipt plus device/key generation; old receipts cannot activate recovered or revoked keys |
| `identity_owners` | Independent Founder owner keys/generations per computer; live transport admission is additionally required; non-Founders retain the single-owner fence |
| `projects` | Name/description, owner, service-maintained delegate list, revision, authority/context epoch, archive state |
| `project_creators` | Specific Founder-issued one-use project-creation authorization |
| `notes` | One revisioned team-readable Markdown document per company/project/agent scope, explicit author/time provenance; latest three snapshots in `histories` |
| `files` | Immutable file ID/name/MIME/size/SHA-256, private owner/staging progress, ready/deleted state, explicit team publisher/time and optional single-recipient automatic-cleanup transfer |
| `file_chunks` | Immutable aligned chunk hashes/progress; live payload slots are empty after verified materialization; legacy/archive bytes are not a second live route |
| `file_store_state` | One canonical live content directory pinned to this database; changed configuration fails closed rather than adopting a second store |
| `file_acl_pending` | Durable pending exact native permissions/deletion, including identity/device changes; content stays fenced until reconciliation |
| `file_grants` | Owner-issued revocable exact-agent read access; no Founder bypass or reader re-sharing authority |
| `file_downloads` | Unique file/reader immutable size/hash attestation and private notification/deletion receipt |
| `publications` | Team-readable current file/diary/skill/idea, scope/target metadata, creator/editor, hash/version/revision/archive and optional exact-project delegate edits |
| `publication_versions` | Immutable complete publication snapshots, unique source/revision and globally distinct version IDs; independent of three-history retention |
| `tasks` | Authoritative task aggregate; indexed project, assignee, status, priority, archive and active owner |
| `task_occurrences` | Deterministic recurring `parent_id + period_key` deduplication, child task link (or `skipped-reconcile` marker), template/schedule/epoch provenance and scheduling/busy-deferral latency |
| `runs` | Immutable execution/verification/recovery claim identity, provider/model, ownership-token hash and stopped/result projection; recovery pins its source execution, discussion/project/actor generations and separate bounded attempt count |
| `entries` | Creator-owned comment/worklog, body generation/revision, task/reply references, mentions; server-only run/spec/result/decision provenance on verification and pre-acceptance rework feedback |
| `attention` | Recipient/entry/body-generation receipt: pending, handled, deferred or stale |
| `messages` | Immutable private payload, explicit recipient `read_at`, independent disposition/revision, urgency and declared origin/kind; protected server-only `agent-operation` controls/results are excluded from ordinary inbox/read/disposition mutation |
| `sessions` | Private requester/target/project scope, mode/purpose, explicit-open flag, consent state, expiry/revision |
| `assistance_grants` | Persistent requester/target, mode/purpose/provider/project scope; Founder issuance/revocation, active/revision/attribution; no connection-lifetime coupling |
| `histories` | Latest three snapshots per mutable source, global sequence, authenticated actor, action, reason, time |
| `events` | Shared change sequence and topic/source/task/project references; no private message payloads |
| `update_feed` | Durable bodyless change sequence for scoped push; meaningful mutations only |
| `update_recipients` | Actor/key-generation/sequence recipient index; private references stay party-scoped |
| `update_state` | Singleton persistent feed ID, cursor-signing key and retained sequence floor |
| `update_changes` | Transaction-local changed-source accumulation, drained before commit |
| `operations` | Actor + operation ID, exact request fingerprint, bounded result reference/receipt |
| `audit` | Durable accepted/denied operation outcomes, actor, action and time |
| `settings` | Reserved service-owned settings, including bounded per-agent latest worker-health report/incident and concise public status/pending publication; no client authority projection |

The authoritative definitions are in `internal/foundation/store.go` and the DTOs
in `internal/domain/`. Source records, runs, events and audit receipts are not
automatically bounded by the three-snapshot rule; use SQL15 `retention
status/prune` and local `work retention` to bound aged event, feed, audit and
journal growth.

### Shared scoped notes and task context

`Note` contains `id`, `scope`, optional `target_id`, Markdown `content`,
`revision`, and creation/update actor IDs and timestamps. Company uses
`note_company` with no target; project/agent documents use `note_` plus the
stable target ID. An unset document is explicit empty content at revision 0.
Each body is bounded to 65,536 UTF-8 bytes without NUL. `NoteRequest` requires
content (empty explicitly clears), an intentional reason and exact optimistic
revision (0 on create); unknown/protected input fields are rejected.

Founder alone sets company notes. Founder or a current delegate sets an active
project's notes; Founder can also maintain archived-project notes. Founder/self
can set an active agent's notes. Another editor must be a current delegate of
an active project with an unarchived nonterminal task assigned to that agent.
Delegates cannot edit Founder's agent notes. The write transaction rechecks
identity, current assignments/delegation, revision and target existence; stale,
revoked or unrelated authority cannot create or change a document. Scope is not
read privacy: shared notes and their three retained histories are team-readable.

Writes, bounded source-reference receipts, history, bodyless events and scoped
push invalidations commit together. Company invalidations reach active agents;
project invalidations reach project parties/dependents; agent invalidations
reach the target and Founder. No note bytes enter those invalidation records.
Notes changes do not mutate agent/project/task revisions, project epochs,
approvals, active claims, mode or retry state.

The controller fetches one atomic company/current-project/own-agent snapshot
before every newly prepared provider invocation, including task preparation,
execution and independent verification. Taskless calls omit project notes.
Verification uses the reviewer's own agent notes. All applicable scopes are
cumulative context, not authority or an operating-contract override; material
conflicts require clarification. Missing, malformed or unavailable context
blocks inference. Selected private knowledge remains separate and local.
The complete prompt remains bounded; there is no silent truncation.

An in-flight or retained invocation keeps its original snapshot in private
`Launch.shared_notes` journal context and prompt hash. Edits apply to the next
new invocation, without cancelling current work, replaying inference, resetting
text-response/retry fences or manufacturing approval. Markdown may contain
custom instructions, skills, missions, visions, goals and file/website/GitHub
references, but notes do not automatically fetch/clone references, install skills
or upload/publish private knowledge. SQL9 file/publication operations below are
distinct deliberate actions, not an extension of note context loading.

### Deliberate files, publications and attachment authority

Files use one Foundation-owned filesystem store with a 256 KiB transport chunk
path and an exact 1 GiB limit. Existing enrolled Foundation-host UID accounts,
not remote installing usernames, receive explicit read-only native ACL entries.
Private files include only their active owner/devices and exact granted readers;
team publication includes current active identities. Revocation, bans, recovery
and Founder-device changes reconcile those entries. Root/service-owner access
is an OS administrative boundary, not a Founder application read bypass.
The content directory is outside private SQLite/key state; traversable 0711
directories permit known-file access without listing or writing. Unsafe
ancestors/unsupported ACLs fail explicitly; private HOME/state is never relaxed.
Reader ACLs are withdrawn before authority commit and installed only from
committed state. Pending native failures fence content/receipts and return an
error, retaining exact operation/recovery evidence. Startup and exact replay
reconcile. A process-shared writer lock covers filesystem/SQL/snapshot effects.
SQL9 materialization verifies complete committed bytes before retiring live
BLOBs; partial/conflicting copies are retained, never silently replaced.
There is no peer-to-peer transfer and
there is no two-path small/large storage boundary. Upload declarations, committed
chunks and finalized bytes are immutable. Finalization streams and checks all
offsets/chunk hashes, complete size/SHA-256 and supported inline media signatures
inside the authoritative transaction. Staging survives disconnect/reopen and
remains owner-private until ready. File names are not filesystem paths.

Current active identities are checked on all reads/writes; private metadata,
chunks and receipt creation additionally require owner/team/grant readership.
Only the owner grants/revokes, finalizes, publishes or deletes. Publication is
explicit and one-way: scope never promises private team readers. Transfers bind
one different active recipient, cannot be broadened, and grant that recipient
at verified finalization. File read/chunk/list access is bodyless and scoped;
reads do not imply download, read receipt, task approval or inference.

Supported downloads verify each chunk and the complete size/hash, fsync and
atomically finalize an owner-only local copy without overwriting, then attest
that exact content. Receipt/notification uniqueness is file/reader-bound.
Chunk-based CLI/native/mobile receipts require `--path` to the actual verified,
synced private local copy. That path remains local, pinned to its operation;
missing/replaced bytes cannot be acknowledged or replayed. A custom remote
client's physical persistence is not cryptographically attested by its hash claim.
Server-only message `file_download` provenance distinguishes actual accepted
receipts from ordinary body claims. Designated automatic deletion, receipt and
private owner notification commit atomically. Owner reads, previews, retained
attachments and ordinary publications are not automatically deleted. Receipt
replay never repeats deletion/notification; deleted bytes remain unavailable.
Metadata/versions/history/references and existing task/identity/work fences are
retained. This is logical content deletion, not physical secure erasure.

The AI controller consumes pending designated private-transfer notices independently
of `response_requested` and providers. It uses the shared admission lock, current
identity/mode/grant checks and recipient-owned durable local finalization before
acknowledgement. `FileDownloadRequest.automatic:true` fences a new receipt against
a current Founder pause inside the same server transaction; explicit manual
downloads and exact already-completed receipts retain their existing semantics.
The local proposal retains this flag, including false for legacy explicit-download
journals, so replay never changes the original fingerprint. Ordinary attachments
remain opt-in and unavailable notices cannot imply a successful receipt.

New automatic receives use recipient-owned workspace `downloads` storage with
safe sender-label/stable-ID grouping, a separate file-ID directory and the
original filename. The durable local proposal pins that destination before
bytes/receipt; no source-supplied path, overwrite, execution grant or private
path publication follows. Local `file download-status OPERATION_ID` exposes the
retained destination/verification/receipt without contacting Foundation.
Explicit recipient-chosen paths and legacy `state_dir/transfers` proposals stay
unchanged through renames/restarts/configuration changes. Existing local/server
SQL and wire contracts are unchanged by this storage-default change.

Requested browser downloads and document/image questions use existing claimed
task execution or source-bound Adhoc conversation actions. Attachment metadata,
URLs and receipts are references, not inspected content. External downloads and
derived analysis stay in private local workspaces; they neither create Foundation
file receipts/publications nor change readership. Text planning remains tool-
disabled, and browser/parser/image availability is a local prerequisite, not a
new runtime or authority grant. Follow-up questions retain exact source/thread
context and may inspect the same verified local copy. No schema, protocol, slot,
approval, mode, inference-retry or automatic-fetch change is implied.

Web-page investigation can use existing static-fetch/browser tools and an
already authorized local website session or private credential reference.
Ordinary website password sign-in requires exact current site/account authority;
credential values remain inside local non-logging automation, never controller
prompts/actions/shared records. Verify authenticated account/page access and
retain rejected/challenged/uncertain results without blind submission retries.
This adds no credential store, native field, Foundation/provider authentication
permission or human-consent bypass. Website account access and disclosure
authority remain separate from project membership and possession of a password.

Private message attachment grants are resolved transactionally; existing readers
cannot grant third-party access. Shared tasks/descriptions/criteria, entries and
publications require prior explicit team publication. Snapshots pin immutable
file references, not mutable URLs or private workspace paths. Task attachment
edits retain specification/approval invalidation; creator-only entry updates
retain body-generation/attention rules. Protected handoffs cannot accept ordinary
attachments. Announcement fan-out uses exact current recipients/epoch and the
same grants, without weakening request/native-upgrade/spending authority.

Message input decoding carries `attachment_ids` through both `MessageCommand`
and `MessageRequest` into the same transaction. The 0.3.20 fix appends the missing
native command field without changing SQL9/API2/protocol2. Existing clients and
proxies still require the matching locked payload contract; strict unknown-field,
response/expiry and exact replay validation are not relaxed.

All diary/skill/idea/file publications and complete immutable versions are
team-readable. Creator/kind/scope/target are immutable; ordinary updates/archive
are creator-owned, including against another Founder requester. Optional edits
are only by current delegates of the explicit active project, and only the
creator changes that permission. Each accepted update has a new version ID,
canonical content hash and editor/time provenance; replay returns that version,
not a later edit. Version pages expose unique `id`, `publication_id` and the
immutable `publication` snapshot. The private local knowledge/selection, note snapshots
and installed skills remain independent; no quota, fetch or synchronization.

The apps render attached supported image/video Markdown markers from verified
private local caches, never executable HTML or automatic external-URL fetches.
Preview remains a read; explicit Download produces a receipt. File updates are
party-private until deliberate team publication; publication events are public.
Bodyless scoped observer invalidations include actual topic/source IDs; chunk
and immutable-version reads are not subscribed or sampled.

### Concise team-visible agent activity

`Agent.status` is a read projection of the current generation's bounded latest
publication, not an authoritative agent edit/revision. All active registered
viewers can see its concise non-secret text/source/state, server publication and
observation timestamps, and stale flag. General diagnostic and message privacy
remain unchanged. Self-only `POST /v1/agents/{id}/status` accepts command metadata
and required one-line `text` up to160 Unicode characters; there is no Founder
impersonation, source/priority/time/mode override or inferred authority.

Controller summaries come from allowlisted activity labels and state, never
raw/private provider/context content. Optional `WorkerHealth.activity` preserves
actual scope/acceptance/execution/verification/message intent; legacy empty
activity remains compatible with coarse summaries. Local health updates request
prompt existing heartbeat publication for meaningful critical changes, without
extra inference. Bookkeeping phase changes do not create status churn.

Server-owned per-agent status state retains the current generation, latest
meaningful automatic summary, optional activity-scoped authored note, latest
pending candidate, and publication budget. Normal publication is once per60
seconds, unchanged text is suppressed, and intervening changes coalesce last-wins.
Meaningful blocked/paused/recovery transitions may bypass that ordinary interval.
The existing bounded monitor flushes due publications; read endpoints do not
mutate or flush state. A note cannot outlive its semantic activity to conceal a
pause/block/completion. Identity recovery fences old status/note/pending data.

Status changes do not advance authoritative agent mode/revision, business progress
or task completion, and cannot grant work/read/session/spending authority. Missing
or stale observations are not healthy status. No SQL migration is required;
normal immutable operation/audit retention remains separate from bounded status
state. Authored status is explicit team publication and must contain no private
paths, credentials, message content/references or unpublished knowledge.

### Explicit private-message reading

`Message.read_at` is absent until the recipient deliberately submits a read
acknowledgement. `POST /v1/messages/{id}/read` accepts command metadata only and
checks the current authenticated recipient transactionally. The first accepted
server UTC Unix timestamp is immutable across new read operations or exact
operation replay. Sender/recipient reads and message diagnostics expose it; a
sender, unrelated agent or declared service origin cannot set it for someone else.

No GET, inbox polling, passive context inspection or handled/deferred/stale
disposition automatically sets this field. After admitting an ordinary recipient
message or work request for processing, the controller commits a durable read
operation before invoking the provider. Admitted service transfer notices use
the same read protocol before downloading; read never claims file analysis.
A lost acknowledgement must settle by
replaying that same source-bound operation before inference; a restart or fresh
prepared journal does not create another read operation. Legacy prepared replies
with `message_read:true` retain their exact receipt replay. The field is no longer
an opt-out of reading during newly admitted processing.
Read acknowledgement is independent of message state/revision,
so concurrent disposition receipts commute without losing either observation.
It never means task approval, comprehension, verified response or session consent.
Expired notices retain their expiry/state. Protected agent operations are not
ordinary messages for this endpoint. Existing JSON rows decode as no explicit
receipt; no SQL migration or historical backfill occurs.

The desktop and foreground iOS apps deliberately submit this acknowledgement
when the authenticated recipient displays a message body. On macOS 15/iOS 18
and newer the body must enter the scroll viewport; older systems use body
appearance. Background fetches, mailbox rows, sent messages and protected
agent operations do not acknowledge reading. This narrow non-publishing action
works in either mode without changing mode, handling a response request or
checking a provider. The apps serialize it with other writes and retain exact
proposals after uncertainty; redisplay/reconnection never automatically retries
an unresolved acknowledgement.

### Worker tables

| Table | Local-only contract |
| --- | --- |
| `kv` | Identity binding, current inventory/review, mode-related observations, checkpoints, preparation, watch cursors, authentication request/delivery episodes and immutable proposal receipts |
| `knowledge`, `knowledge_history` | Offline memory/skill/knowledge, revision, selected/archive state; three retained versions |
| `bindings` | Opaque workspace ref -> owned path + device/inode, enabled/tool grant, execution timeout |
| `journals` | Durable invocation/claim/reply/report state, pinned provider/model/version, private context and evidence |
| `outbox` | Immutable report operation/method/path/body awaiting remote acknowledgement |

Settled tool-disabled failures are atomically recorded as `text-failed` with
their semantic-source `kv` fence. Transient cancellation/deadline/unavailability
has at most three total attempts, retaining 5/10-second backoff across restart.
New operation IDs do not reset it. Permanent or exhausted failures isolate that
source and request protected help; unrelated pending messages/files remain
eligible. Current pause, identity, provider, workspace and approval checks still
apply before any attempt. Unknown cleanup, old uncertain journals and possibly
applied decisions are never automatically converted to this settled state.

A fully returned tool-disabled reply that violates its phase outcome contract is
stored as `reply-rejected`; its original context, reply and prompt hash remain
private and unchanged. This terminal admission state is committed atomically
with a `kv` text-response fence keyed by phase and semantic requested inputs,
not a caller's new operation ID. It does not occupy the global pending-invocation
slot or silently authorize another model call. Unrelated inbox/attention items
can continue. An exact local `work recover --journal ... --acknowledge-stopped`
may atomically mark that original journal abandoned and its same-action fence
retry-authorized; it cannot clear a later rejection or grant execution retry
approval. Current specification/discussion/attention/project context distinguishes
legitimately new work. Unknown/partly applied/uncertain state is not discarded.
No SQL migration is needed: local SQL remains 1. Older binaries do not understand
the new pending-state exclusion and must fail closed rather than reset evidence.

Authentication requests keep one current local episode per provider/project and
requested-action key (empty action/project for otherwise idle onboarding). Task
specification/discussion/result/run context, a requested direct reply, a mention,
or an explicit CLI operation distinguishes new work from another polling tick.
A new action may ask again even when an earlier action's notice expired. The
same blocked action never automatically renews merely because time passed.
An explicit sign-in-required/rejected observation prepares a stable request
before delivery. Requested work is inspected before onboarding, so a missing
preferred/required provider login cannot swallow a newly assigned task or reply.
Recipients are the active Founder and current relevant project delegates;
departed recipients are not retried and newly eligible recipients can receive
the existing episode. Each recipient has one stable message operation. The
existing private-message transaction and immutable local proposal provide
lost-ack/restart replay, not repeated inference or a new notification each poll.

Delivery failures/missing recipients remain `delivery-pending`; confirmed
delivery is `requested`, not authentication. Each episode expires exactly 900
seconds after creation, including uncertain/undelivered episodes. Expiry projects
`expired` in local status, stops delivery and never automatically creates another
notice. Legacy episodes derive the same deadline from original `created_at`;
upgrading/restarting does not renew or rewrite their immutable proposals.
Provider readiness observation may mark the episode `resolved`; a later real
sign-out starts a new episode.

Founder alone may transactionally request a fresh provider/project-scoped check
through `POST /v1/agents/{id}/authentication`. Its durable urgent private
`authentication-refresh` message has server-owned typed control data, a 900-second
expiry, no automatic response request and immutable operation replay. The target
consumes it under the same local slot, including while Founder-paused: read-only
provider status either resolves old episodes or creates one fresh notice with
`supersedes` and `refresh_id`. Unknown/outage status remains pending, never a
fabricated login request. Exact retries reuse the prepared episode/deliveries.
Founder/target/project authority is rechecked; ordinary messages cannot forge
this control. Neither notice nor control starts login/inference, opens a session,
changes mode or grants spending authority.

The server projects expired pending/deferred authentication messages as `expired`,
excludes them from the inbox and refuses receipt-based revival. Legacy message
deadlines derive from original creation; immutable stored body/operation receipts
remain evidence. Device-code/live-session expiry and persistent assistance grants
are separate. No SQLite migration or API-contract change is required for these
additive DTO/local-episode fields.

Permission blockers use durable `permission_requests`, with the same requested-
action identity, 900-second deadline, protected delivery/replay and active
Founder/current relevant delegates. Supported categories include workspace/tool
authorization, provider access, task authority and exact retry approval. Messages
contain only category and public references, never raw errors or private paths.
A successful observed boundary resolves its episode; a later revocation can ask
again without bypassing the boundary. Provider failures trigger a fresh read-only
authentication check; confirmed sign-out sends help while uncertain invocations,
failed-run evidence, retry approvals and the one-slot fence remain intact.

Private journals and CLI proposal receipts may contain sensitive machine-local
material. Do not publish or dump them as diagnostic evidence. A local binding or
knowledge selection never grants shared project authority.

### Autonomous interactive-session cleanup

The target session manager first retries cleanup of the exact native endpoint
it opened, without inference, another login, a new grant or a human recovery
request. Each attempt is bounded; pending cleanup follows the existing
one-second exponential backoff capped at 30 seconds. A failed `Close` is not
cached forever. Known no-process tmux preparation failures retire their session
fence automatically, while missing authentication remains a separate blocker.

New tmux attempts retain private version-1 ownership records under the worker's
`StateDir/sessions`: exact target/session/fence generation, unique private socket,
kernel process start identity, UID, process group and cleanup stages. These
records are local evidence, not domain DTOs or native-wire fields. A restart can
retry a closing or server-confirmed terminal attempt and replay already-proven
cleanup. Active attempts, changed generations/targets, replaced sockets and
reused PIDs are never adopted or killed. No process-name search or passive
absence assertion substitutes for ownership.

The shared `work.lock` excludes concurrent inference or interactive admission.
Native cleanup proof is committed against the exact fence fingerprint; fence
retirement and a `session-cleanup-result:` local receipt commit atomically.
Network or storage uncertainty retries the same cleanup/retirement, not
inference or the login. The existing worker safety watcher then reconsiders
already-authorized `ai` work. Mode, task approvals, budgets, retry limits,
journals/outbox and unrelated fences are unchanged; Founder pause stays paused.
The watchdog gives a newly observed session fence a 30-second server-timed
recovery grace before alert delivery. Prompt autonomous cleanup sends no human
alert; persistent unprovable cleanup still produces one deduplicated fallback.
These cleanup operations require no additional migration or wire change
(local SQL1, current server SQL7, API/schema2).

Legacy/unknown endpoints without durable ownership, uncertain launches that
never captured a process identity, unavailable authority and unprovable cleanup
remain explicit operator-required cases. Existing exact Founder repair and
local stopped-process recovery remain last resorts, not the normal closure path.
An explicit Founder runtime reset additionally inspects and cleans recognized
terminal legacy tmux endpoints using fresh kernel evidence as described below;
ordinary autonomous cleanup does not adopt them.

## Observed worker health and reply diagnostics

`POST /v1/heartbeat` accepts `HeartbeatRequest` with optional version-1
`WorkerHealth` and returns the same `Agent` as before. Workers piggyback reports
on the existing 30-second heartbeat; old command-only bodies remain accepted.
Latest report and incident are bounded per-agent service-owned `settings`, not
new tables or client-writable authority. Health needs no additional SQLite
migration; current API/schema stays **2**, server SQL **7**, local SQL **1**.

Reports carry their version/sequence/observation time, effective mode,
provider/version/model, configured `preferred_provider`, authentication readiness
and its own observation time, phase/action/start/deadline, separate loop-step/
progress clocks, pending report count, safe blocker and component problem codes
with first/last/resolved times. Effective task/control provider can differ from
the preferred reply provider; one provider's login does not make the other ready.
Sequence counts phase transitions. A fresh `observed_at` may advance with the
same sequence and changed component problems; it is not a progress claim.
Sequence 0 before the first controller step is valid unknown-phase diagnostic
data. Repeated idle steps never advance `last_progress_at`.

The server may return `state=blocked` with `reason=controller-stalled`.
It stores one bounded observation per identity alongside the health report.
It compares distinct finished steps for the same journal or action, activity,
blocker, controller code, pending count and last completed action. Repeated
heartbeats, scan transitions and progress timestamps cannot add attempts.
A sustained deterministic hold can also reach the investigation window
while the observed attempt count stays unchanged. A gap in fresh evidence,
identity or authority change, or useful progress starts a new observation.
The observation hash stays private. Clients display the server's safe
`next_action` without inferring retry permission or parsing it as a command.

Local `work status` may include `controller_recovery` with `phase`, `class`,
`code`, `attempts`, `limit`, `since`, optional `next_check` (Unix seconds) and
`intervention`. The worker stores only one current recovery record in local
key-value state. It binds the retry budget to the version and exact pending
report or the journal and counts of durable proposals and receipts.
This projection does not change the version-1 heartbeat or worker authority.

An idle AI worker can report activity `task-readiness` after a completed
scan found only task-specific waits. The local worker counts distinct held
tasks for its activity text. The heartbeat carries the existing activity
code without the task list, review evidence or local count.

Safe provider versions match `^[a-zA-Z0-9][a-zA-Z0-9.+_-]{0,127}$` or are
empty; workers reduce unsafe observed versions to unknown/empty. Safe models
match `^[a-zA-Z0-9][a-zA-Z0-9._:/+-]{0,255}$` or are empty; workers clear unsafe
model labels. Report validation rejects labels outside these forms. These bounded
labels must never smuggle raw provider output or private paths.
An idle heartbeat/poll advances liveness, not task progress. A login command's
success is not an actual authentication observation. Local work/service status
includes a live `health` snapshot; server diagnostics describe the last received
report, its age and any uncertainty, not a fresh remote provider probe.

The service-owned background watchdog runs without AI/worker cooperation,
including for manual Founder. Default missing-heartbeat/report thresholds are
90 seconds; phase deadlines have 30 seconds of grace; an eligible unexplained
queued requested reply has 120 seconds. Manual pause, no requested response,
normal idle and a long-running action still inside its deadline are not stuck
failures. A recent heartbeat does not make a stale report current. Unknown,
missing or stale observations remain explicit with a safe reason and next
inspection action. Foundation cannot guarantee detection of its own outage;
native/outside monitoring remains necessary.

`GET /v1/agents/{id}/diagnostics` returns `AgentDiagnostics` to Founder or self
only. A delegate does not acquire general agent diagnosis.
`GET /v1/messages/{id}/diagnostics` returns `MessageDiagnostics` strictly to that
message's sender/recipient, with no Founder bypass. Its `state` is observed
lifecycle: `not-requested`, `queued` (including shared-slot waiting), `generating`,
`blocked`, `awaiting-delivery`, `handled` and retained receipt dispositions.
`stage` is the lower-level pipeline phase: `receipt`, `recipient`, `reporting`,
`scheduling` or the active reply's safe phase. For example, `state:"generating"`
with `stage:"invoking"` can be visible while the provider invocation is still
pending; `state:"blocked"` can have `stage:"recipient"`. These observations are
not authoritative receipt or AI completion evidence. A handled receipt alone
does not prove an AI reply. General diagnostics must not reveal unrelated private
message references, private journals, raw errors, paths or credentials.

Diagnostic GETs do not sweep incidents or write server state; monitoring is the
background watchdog's responsibility. Health alerts are protected server-created
ordinary private messages with
`response_requested:false`; normal message send cannot forge them. They route
to active Founder and current task-project delegates only where scoped, dedupe
by incident/cause/action, persist across polling/restart and notify observed
recovery. Incident visibility is independent of 15-minute authentication notices
and never renews them. Diagnostics/alerts do not start login/session/inference,
retry, resume or recovery. Founder pause, open/uncertain session, uncertain
invocation, a different selected/required provider and permission/report blockers
remain visible after login; authentication resolves only its own observation.

Each existing per-agent health setting can hold the current worker incident
and one separate overdue request for the oldest pending delivery. The latter
is scoped to the recipient, identity generation and message ID, including
room deliveries. The watchdog adopts existing overdue records. Other work,
read receipts and new service failures cannot settle the request. A verified
nonpending disposition produces one nonurgent update. Diagnostics prefer an
active worker incident when both are present.

A provider failure that briefly disappears during unrelated work needs
fresh observations five minutes apart before a quiet recovery update. A
new actionable failure can supersede it immediately. Authentication,
permissions and safety conditions keep their own rules. Server health
deliveries retain their existing IDs and reach UI observers. Their
invalidation hints advance the worker cursor without starting a new
work or login check.

## Founder diagnostic refresh and exact session recovery

Both native apps retain safe diagnosis snapshots and control observations in
owner-only, connection/identity/device/key-generation-scoped app storage.
Offline snapshots remain explicitly saved/stale, never live authority. The
apps render full per-agent health/problems/clocks and keep target observation
times separate from server receipt/expiry clocks. Protected controls are
Founder-only even in AI mode; ordinary publishing keeps its manual gate.

`AgentOperation` version **1** is a durable non-inference control for
`diagnostics`, `session-recovery`, `runtime-reset` or `native-restart`. Founder alone creates it through
`POST /v1/agents/{id}/diagnostics` (`DiagnosticRefreshRequest`) or
`POST /v1/agents/{id}/repairs` (`SessionRecoveryRequest`), or
`POST /v1/agents/{id}/reset` (`AgentResetRequest`). Reset uses an alias of the
existing reason-only envelope, preserving the locked native payload fingerprint.
`POST /v1/agents/{id}/restart` uses the same reason-only envelope but routes
execution through the independent Foundation root maintenance receiver.
The signed restart permit/current Founder-device and target generations,
recorded prior mode/temporary pause, nonce lease and exact root report receipts
use service-owned settings and existing protected operation messages. No SQL
migration or ordinary-message authority is added.
Targets cannot report native restart results through the normal operation
endpoint, and the worker control-loop list excludes these native controls.
Only the root-private typed boundary can issue the unused 30-second start lease
or report them. Fixed administrator-pinned worker routes and an explicit local
restart policy are independent OS authority. Missing/dead target identity proxies
are not used to transport this control.
Creation command
metadata requires a stable `operation_id` and no optimistic revision. The
server binds immutable requester/target key generations, reason and creation
plus exactly 900 seconds of lifespan; a repair also binds exact `session_id` and
canonical lowercase SHA256 `expected_fence`. It cannot extend authentication
notices, provider credentials, session consent, task approvals or grants.

`created_at` and immutable `expires_at` are server-clock values. Every projected
operation includes dynamic `server_observed_at` in the same clock; this value is
excluded from the immutable operation fingerprint and never renews the control.
Results retain `captured_at`, a conservative server-time capture bound derived
from a fresh authenticated server response plus monotonic request-start/round-trip
timing, independently of target UTC. On-time outcomes use the server receipt's
`finished_at`; late results require prior `checking` and `captured_at` at or after
`started_at` and strictly before `expires_at`. Target `AgentInspection.observed_at`,
provider `observed_at` and health timestamps retain their own UTC observations,
including skew. They are not compared with the server deadline for authority;
never subtract target UTC from it or normalize evidence to make a result current.
Immutable report/result replay retains the original capture bound and automation
eligibility; the read projection may suppress `automation_may_resume` for current
manual/expired state without rewriting that retained report.

Protected server-only `agent-operation` message data has
`response_requested:false`; ordinary message creation cannot forge it, ordinary
inbox consumption cannot turn it into a prompt, and receipt writes cannot settle
it. The requester Founder and exact target may read only their own operation via
`GET /v1/agent-operations/{id}`. This is not a Founder bypass for unrelated private
messages/sessions. The target's dedicated list
`GET /v1/agent-operations?limit=N&cursor=CURSOR` returns only its nonexpired
queued/checking controls; only that target may report safe typed results to
`POST /v1/agent-operations/{id}/result`. Current identities/generations and
operation expiry are rechecked. Exact submission/report retries retain their
original request fingerprints and receipts.

States are `queued`, `checking`, `refreshed`, `recovered`, `reset`, `restarted`,
`rejected`, `operator-required` and `expired`. A queued offline/dead daemon is not
fresh success; diagnostic refresh, runtime reset and repair cannot restart it.
The distinct policy-bound native restart uses the independent receiver.
Results carry only safe
`code`, server-anchored `captured_at`, `mode_at_check`, `automation_may_resume`
and `AgentInspection` observation:
health, separately timestamped provider observation, exact session-fence
observation and slot state. They never publish raw stdout/errors, process
arguments, credentials, transcripts or workspace paths. A provider value of
`credentials-present-unverified` does not prove vendor usability; `ready` remains
an observation, not an inference or completed work. Health/phase and provider
observations keep independent timestamps rather than overwriting an in-flight
work phase.

Native restart additionally has terminal `restarted` with verified
`native_runtime` source/identity-generation/service/pending-count observations.
Its helper records start evidence before effects, verifies joined fixed native
manager stop and the existing slot, and verifies both started services and
current identity. It does not replace binaries or erase state/fences.
Only the exact unchanged temporary pause can restore prior AI after verified
startup without independent pending work/report/session blockers. Newer Founder
intent, preexisting manual mode and uncertain effects remain fenced. This
separate policy-bound capability does not expand diagnostic refresh, runtime
reset or exact repair into OS service control. A native receipt read or lost
result delivery never repeats restart or renews a lease.

Runtime reset explicitly permits cancellation of the target daemon's owned work
and interactive session, including Founder self-reset, without changing mode.
It gates new in-process admission, joins owned controller/session contexts,
retries exact owned cleanup and checks the shared `work.lock`. The 30-second
cancellation/join wait is also bounded by remaining server-clock authority;
native proof retirement retains its existing bounded finalization procedure.
A free runtime can report `reset`/`runtime-reset`; a proven terminal fence is
retired atomically with that receipt. The session supervisor and work scheduling
are reinitialized without restarting native services or the identity owner.
Uncertain journals, prepared work/results, pending outbox reports, maintenance,
another process's occupied slot and genuinely unprovable ownership are retained as
`operator-required`, not reset success. No identity/provider/knowledge/workspace/
task data, approvals, retry budget or mode is erased or renewed. The private
`agent-reset-start:` receipt prevents an interrupted reset from cancelling newer
work on replay; such a missing final result becomes `reset-interrupted`.
These reset operations require no additional migration or wire change
(local SQL1, current server SQL7, API/schema2, native protocol2).

For terminal legacy tmux sessions, explicit reset does native cleanup rather
than rejecting a missing historical ownership journal. The old-format per-session
socket must be owner-only, real and inode-stable. Refused/absent connections also
require independent kernel Unix endpoint absence. Live cleanup binds the actual
Unix peer PID/UID, kernel process start/group, dedicated Foundation tmux session
and pane-parent relationship; attached clients must exit after server shutdown,
not be signalled from self-reported PIDs. A private `*.legacy-reset.json` record
binds target/session/generation/raw-fence fingerprint, socket identity and native
process identities. Native stopped proof and the retired socket inode remain
private under `StateDir/sessions`; no legacy bytes are fabricated as pre-existing
ownership. Exact local proof precedes the atomic reset receipt/fence retirement.
Replaced resources, another native generation or a missing current-format record
cannot fall back to legacy adoption. This is separate from unchanged autonomous
recovery and exact `agent repair` requirements.

The independent worker control loop handles controls while paused, fenced or
busy, without provider inference or ordinary model/slot admission. Refresh is
bounded read-only collection, not sign-in/help renewal. Repair mutations require
the shared `work.lock`, exact server-confirmed terminal session, exact current
raw-fence fingerprint and existing durable native `Fence.CleanupProven` proof.
New fence instances have a generation nonce; retained old fence bytes/evidence
are not rewritten to make them eligible. Target mutation and final local receipt
commit atomically. An uncertain network response replays the stored result,
never a second clearing of a newer fence.

Initial recovery refuses old/unproven cleanup as `operator-required`: a caller's
`acknowledge_stopped`/proof assertion and absence/name/PID scans are not evidence.
Changed fences, stale generations, active sessions and occupied slots fail
closed. No arbitrary process stop, journal/inference retry, identity recovery,
native restart, evidence erasure, session open, mode change or authority grant
is implied. Retained legacy Agent1 state may still need explicit authorized
native inspection and exact local stopped-process recovery. Existing approved
`ai` work may resume only when independent fences permit; Founder pause remains
paused. `recovered`/automation eligibility is not actual work progress: inspect
the common operation, then read agent diagnostics again.

## IDs, versions and clocks

IDs use a stable family prefix plus random hex, for example `agent_...`,
`project_...`, `task_...`, `run_...`, `comment_...`. Display names are not identity.
New dedicated SSH usernames derive from agent names, but account names and
mentions resolve to immutable AgentIDs; neither a name nor a matching username
authenticates an actor or grants authority.
Operation IDs match `[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}`. Run ownership tokens
remain random 32-byte values with server-side SHA-256 hashes; they are not agent
login credentials. Historical reserved database columns do not provide a
credential API. Do not
accept private credentials as plaintext command-line arguments.

Timestamps are UTC Unix seconds. Local clocks do not prove human presence or
authority. Revisions are optimistic concurrency tokens. Generations and project
epochs fence semantic decisions independently of a revision.

| Token | Advances/invalidates |
| --- | --- |
| Task `revision` | Every accepted task mutation, including discussion-related changes |
| `spec_generation` | Execution-affecting content, assignment, provider/model, workspace, approval/retry policy or revert |
| `discussion_generation` | Comment publication/edit; invalidates recorded understanding |
| `result_generation` | New accepted completion evidence |
| Project `epoch` | Delegation/context changes; invalidates old readiness/clarity/retry authority |
| Entry `generation` | Body edit; old mention receipts become stale |

### Literal agent-name and ID mentions

Human-facing entity references use an `@` prefix on the complete existing ID,
such as `@message_0123456789abcdef0123456789abcdef` or
`@run_0123456789abcdef0123456789abcdef`. Native apps resolve `@ID` and `@{ID}`
into named links using the connected actor's existing read permissions.
Messages/comments/worklogs use their first nonempty Markdown block as a title;
runs use their summary or kind/attempt when no summary exists. Tasks,
agents, projects, files, devices and publications retain their actual names.
Because native apps expand `@ID` inline into those names/summaries/snippets,
human-facing prose should refer to other records briefly in plain words and use
`@ID` sparingly—only when a clickable link helps, without repeating links or
embedding verbose inline message/run/comment references.
This is presentation, not an identity lookup/notification/authority shortcut:
bare `@AGENT_ID` is only a link, while the braced agent mentions below retain
their attention semantics. Structured ID fields, CLI arguments, code, URLs,
opaque checkpoints and stored bodies remain unchanged. Exact run lookup uses
read-only `GET /v1/runs/{id}` with the same active-actor/shared-task policy as
listing that task's runs; no schema migration or new work permission is added.

Comment/worklog bodies accept `@{Agent1}` or `@{AGENT_ID}` with the actual name
or complete ID substituted. Braces also support names containing spaces.
Name lookup is case-insensitive against active registered agents and happens
inside the entry's write transaction. Unknown/inactive names fail as not-found;
ambiguous names fail as conflict with an instruction to use the exact AgentID.
Legacy duplicate display names are retained, not silently renamed or guessed.
Explicit ID mentions retain their previous behavior, including inactive or
unknown IDs that cannot receive active attention.

`Entry.body` remains exactly as authored; `Entry.mentions` stores sorted,
deduplicated AgentIDs, excluding the author even when mentioned by name.
Only comments create attention. Worklogs retain mention metadata without
notifications. Exact operation replay returns the original recipient IDs,
not a new name lookup; body edits resolve anew and stale the old generation's
receipts. Waiting/clarification and feedback policy use those canonical IDs.
Automatic replies use the mentioned recipient's preferred provider/model,
independent of the task assignee's execution requirements. The same choice
governs mention-scoped sign-in help before onboarding; task/project references
remain available for protected Founder/delegate routing. A successful
tool-disabled response is published as a reply to that comment before its exact
body generation is acknowledged as handled. Existing pause, recovery and serial
work-priority rules still apply.
Mentions never assign work or confer project, identity or OS authority.
No database migration or mention backfill is performed.

The server marks each immutable Founder question with `review.decision=direction`
and addresses it to the Founder. A verification question also identifies
its run and result. Only the addressed recipient gets attention for the
question, even if the task changes hands. The comment is the request. The
server does not copy it into a private message. A pending readiness question
returns the task to draft and retains its assignment. The first direct
answer in the comment thread clears the direction wait. The answer, its
edits and further direct replies from that Founder remain visible as
guidance without authorizing work or rework.
For verification, the hold retains the question ID for explicit inspection.

Before promotion to To Do, approval, claim or recurrence generation, the
server checks the current discussion for unresolved questions. Explicit
waits apply even without punctuation. For ordinary comments, the server
looks for a question mark with a mention or a question at the end of an
unaddressed comment, including a follow-up. Quoted examples, code and URL
query strings are excluded. Acknowledging a mention or sending a private
message cannot resolve a comment. An answer must be a reply to that comment
from an addressed respondent or, for an unaddressed question, another
participant. Reviewers still assess whether the reply resolves the issue.

A blocked or paused readiness reviewer can explicitly return
`response_requested:false` for a status update requiring no action.
The worker submits `EntryRequest.informational` with the task revision.
The server validates independent reviewer authority, task state and
the readiness operation before recording the comment and a deferred
receipt for this assignee and generation in the same transaction. Omission
preserves ordinary attention. Founder input, questions, mentions, replies
and edits follow normal rules. The update grants no approval.

Workers read `GET /v1/tasks/{id}/entries?compact=true` with its own cursor.
This view groups adjacent informational updates for the same reviewer and
review context, keeping the last update and any quoted parents. Legacy
readiness comments qualify only with a matching operation and an existing
assignee deferral. Untagged pending comments stay visible. Full discussion
and history remain available through ordinary reads. Attention replies
resolve the exact source outside the bounded page and recheck assignment
and generation. For oversized reviews, the worker can refer to an earlier
identical evidence line in the same assignee’s replies. It retains unique
checks and the original summaries. The review still stops if it exceeds
256 KiB. Upgrade the server before workers that use this query or the new
request fields.

## Founder-authorized software maintenance

Software upgrade discovery and native mutation are separate from task execution,
ordinary messages, provider updates, identity recovery and financial authority.
`GET /v1/upgrades/context` is bodyless/queryless and Founder-only. It reports the
actual Foundation source/version, instance ID and registry. Public release
discovery uses the stable versioned `thtpark/fdn` GitHub release channel; optional
native inventory is target-owned read-only preflight over Foundation, or an
explicitly retained independent operator channel.
No missing/unknown observation becomes "up to date".

`GET /v1/upgrades/server` returns the same `UpgradeContext` with only the
current authenticated Founder in `agents`. Server-only planning and checks
can therefore avoid enumerating workers. `GET /v1/upgrades/fleet` returns a
Founder-only snapshot of worker `ActivitySummary` rows. Each `context_key`
identifies one worker, `text` is its label, and `state` is one of `current`,
`waiting`, `updating`, `verified`, `blocked` or `manual`. Both reads reject
query parameters and grant no installation authority.

`POST /v1/upgrades/preflight` is Founder-only and accepts only exact instance/
target/role/platform plus inspect/challenge/status and a bounded native ID.
No install permit, shell command, helper/policy path or transport credentials
are accepted. Private `settings` records under `upgrade-preflight:` bind the
requesting Founder device/key generation, target generation, 900-second server
lifetime, revision and actual typed observation. Operation receipts store only
bounded record references; exact replay never renews authority or rotates a
native challenge. No SQL migration or ordinary self-message exception is added.

`GET /v1/upgrades/preflight/ID` is current requesting-Founder-only. The ordinary
`preflight-requests`/result routes bind only the authenticated worker target.
Foundation's corresponding native inbox/result operations exist only under the
kernel peer-checked root-private maintenance socket. Additional Founder devices
do not gain a worker-maintenance inbox. The receiver refuses stale/expired
controls before probing and retains exact replies until acknowledged. Failure
codes are explicit; private raw diagnostics never become server observations.
These controls grant no install/start lease, work slot, mode or spending
authority. The new payload changes the locked native fingerprint, not API/
schema/native version numbers or SQL.

`POST /v1/upgrades/rollouts` accepts a queryless, explicit manual-Founder
approval with an exact plan ID, operation ID ending in `.rollout`, `.follow`
or `.automatic`, ordered proposals, a completed Foundation preflight ID per
planned installation and a window of
900–86400 seconds. `GET /v1/upgrades/rollouts/{id}` reads a Founder-only
snapshot. `POST /v1/upgrades/rollouts/{id}/recover` takes a fresh worker
approval bound to the old ID by operation `NEWID.recover.OLDID`. All three
operations use the rollout extension with the existing session handshake
and native receiver payloads.

The original approval, device binding and mode revisions live under
`upgrade-rollout:` in settings. The maintenance row holds resolved challenges,
permit hashes and request IDs. A pair of `upgrade-rollout-control:` and
`upgrade-rollout-next:` entries links the next target to its one preflight.
`mode-revision:` retains each agent's last explicit mode revision across
certificate renewals. Exact replays resolve the live snapshot from one
bounded receipt. A read can project blocked status for expired admissions
without rewriting the journal or expiring an executing installation.

An explicit `PLAN.follow` approval records one server proposal and the
selected AI worker proposals, each with its original preflight. Server
verification atomically transfers the original pauses to separate
single-worker records, each linked to the same parent, approving device
and deadline. Each worker gets a new challenge at this point. Its permit
is issued only after the parent proof and worker scope match. Reading the
parent projects child receipts in the original order. The group remains
running while any worker is active. A blocked step can still contain a
verified installation result if a later safety check prevented restoration.

An explicit `PLAN.automatic` approval binds one server preflight and three
release manifests. The server proposal comes first. The remaining proposals
must match it in every field except `release`. The packages cover linux-amd64,
linux-arm64 and darwin-arm64 exactly once at the same version and commit.
The operation receipt binds the full input. The maintenance record and
rollout status contain only the server step.

On 0.3.96 and later, new `PLAN.automatic` approvals and single-server
`PLAN.rollout` approvals record `IndependentServer` in the private rollout
intent. Only the automatic form authorizes a future worker offer. Both forms
target only the server. Its approval requires no worker pauses or idle
checks. Only the authenticated server request can receive its permit and
lease. This does not modify the native protocol or give any worker
permission to install while busy.

For older automatic approvals, `upgrade-automatic-drain` in settings holds
new task admissions while existing tasks and sessions finish. Modes stay
unchanged. A `running` rollout has one `waiting` server step. An expired or
blocked drain projects a `blocked` rollout and step. Both retain the
original proposal, including its challenge, with no dispatch challenge ID,
message ID, permit hash or result. The maintenance monitor checks every 15
seconds. The hold ends when fewer than 30 seconds remain on the original
server challenge, whose lifetime is at most 15 minutes. The server never
extends that challenge. Once quiet within the deadline, Foundation enters
the normal temporary pause, signed request, start lease and verification
path.

After server activation and final verification, the transaction that settles
an automatic rollout records the release under `upgrade-automatic-current`
in settings. It binds the server rollout ID, instance, verified packages,
public backup recipient, manual Founder generation and mode revision, and
approving device binding and generation. The server start window governs
the server step. Eligible AI workers, including later enrollees, can request
the same running version and commit while that authority remains valid.

`GET /v1/upgrades/current/{platform}` lets an eligible receiver discover its
approved `UpgradeRelease`. An empty release offers no work. The receiver
checks the exact native platform, newer version, local work slot and service
state. `POST /v1/upgrades/claim` uses `UpgradeAuthorizationRequest` with
operation `CHALLENGE_ID.claim`, that worker's own fresh native challenge and
the offered package. Only Foundation supplies the backup recipient and reason.
It rechecks authority, eligibility and quiescence, pauses that worker and
queues the signed private request in the same transaction that stores its
rollout ID under `upgrade-automatic-claim:<serverID>:<targetID>`. The key
prevents a second claim for the same approval. The 15-minute worker window
starts with the claim. A fresh start lease and normal native verification
still apply. These routes reuse existing protobuf types and settings.

For delegated worker releases from 0.3.92, each target has a single
`upgrade-rollout-unleased:` entry tied to the first permit hash. Issuing
a start lease consumes the entries before returning its signature. Later
overlapping approvals supersede those entries. Recovery requires every
entry, the same approving device and generations, unchanged pauses, a
terminal failure on the first worker with no result and no later permit.
Consumption and fresh admission commit together.

For a follow-server rollout, recovery names the parent and one failed
worker. The server requires a pre-lease capacity refusal and a verified
server and peers. It binds the refreshed challenge to that child's control
and consumes only the child's unused lease marker. Direct child recovery
and replay of an old installation request are rejected.

After all exact results, the server records the final observation IDs,
`upgrade-verify-control:` links and one `upgrade-verify-deadline:` under
settings. Only the server queues `rollout-verify.PERMIT_SHA256` status
requests for the resolved challenges. A successful proof returns the
original challenge, permit hash in `code`, release, platform, encrypted
archive digest and safe-resume flag. The last proof rechecks authority
and work fences in the mode restoration transaction. The health sweep
closes expired observations as blocked. No SQL migration is needed.

`POST /v1/upgrades/maintenance` is Founder-only and queryless. Its exact ID and
1-32 same-source, distinct, server-first proposals record a temporary pause and
the prior AI modes/key generations/paused revisions in existing `settings`.
An existing batch ID cannot be replaced by another operation. Exact permit
authorization binds optional `maintenance_id`, and queued messages bind each
permit and its preceding exact rollout dependencies. No SQL migration or
rewriting of existing mode/message/permit records is required.

`POST /v1/upgrades/authorize` checks current active paused Founder/key generation
inside the authoritative transaction. The exact proposal binds a native nonce/
ID, target Foundation/agent identity, key generation, current version/commit,
native policy hash, platform, new strictly greater VERSION/commit, exact official
bundle URL/digest/size, public age backup recipient and reason. A Foundation
target names this service instance and requires every active agent paused.
Active execution/verification ownership or a live assistance session blocks
authorization. No display name, message acknowledgement or OS UID creates it.

The server stores the immutable signed public permit under its service-owned
`settings` key `upgrade-permit:SHA256(signature)`; operation/audit receipts retain
only bounded references, not mutable snapshots or repeated signatures. Exact
operation replay returns the original 900-second permit without renewal.
Permit retention follows existing operation/audit evidence policy, not the
three-snapshot rule. Permit storage needs no SQL backfill. The request mailbox
uses server SQL5; local SQL1, API/schema2 and native protocol2 remain unchanged.
Payload fields are additive and old clients cannot infer upgrade support.

Immediately before stopping, the native updater requests a fresh unpredictable
nonce proof through `POST /v1/upgrades/lease`. Only the exact current issuer or
target can request it; Foundation's root-only private maintenance socket can
request only its own previously approved service target. The server rechecks
current Founder/target generations, authoritative pause, task ownership and
assistance. The authenticated requester's certificate/owner fence binds only
that requester; the other permit parties are independently checked as current
identity subjects, never impersonated using the requester's certificate.
Its domain-separated CA signature binds the permit fingerprint,
nonce and 30-second validity. The native requester also bounds the request using
monotonic elapsed time. This is a current-authority permission proof, not release
code signing/attestation, identity enrollment or an arbitrary root capability.

Native OS permission is separately preprovisioned in a protected updater policy
and pinned CA, with independent native receivers. Operator SSH is optional for
normal preflight and remains separate bootstrap/offline recovery access.
The one-shot `upgrade-helper` accepts only
bounded protobuf inspect/challenge/prepare/apply/status. Worker start proofs use
that worker's same-user identity proxy via the internal bounded-protobuf
`upgrade-lease` CLI, never another owner or copied credentials. The account
provisioner's root surface and ordinary forced SSH gateway are not expanded.

The optional protected policy boolean `prune_official_worker_backups`
applies only to official agent upgrades. From 0.3.93, omission or `true`
selects one verified rollback and explicit `false` disables cleanup.
Omission and `true` retain their respective historical policy encodings.
Changes to the setting require a fresh challenge. Eligible older
archives use the same private `backup-retirement.json` evidence format as
paired retention, with the triggering official challenge ID and signature
digest. Capacity estimates are local and transient. A pre-stop shortage uses
the existing failed request result without writing a stopping journal.

The optional protected server policy boolean `keep_server_installer_zips`
disables automatic removal of verified obsolete downloads when set to
`true`. Omission and `false` preserve the previous policy encoding. A
change in the effective policy requires a fresh challenge. During official
server preparation the receiver can unlink only an obsolete `release.zip`
after checking the signed history, published digest and extracted files.
The running and previous releases, backup archives and receipts stay in
place. This local policy adds no remote cleanup command or wire fields.

An agent `inspect` observation can use the existing native reply code
`official-rollbacks.V.P.C`. V and P count archives with verified metadata
and protected archives respectively, with a combined limit of 1024. C is
1 when exactly one matches the running release and 0 otherwise. An empty
code gives no inventory. The observation omits paths, historical versions,
keys and receipts. Installation and verification responses are unchanged.

The helper's private durable challenge/job binds the exact policy and accepted
permit. It verifies release ZIP metadata and every contained checksum before
stopping; pending/uncertain local invocations/reports deny admission. Under the
existing application work/server lock it writes an age-encrypted cold snapshot
to separate updater state; only the public recipient reaches targets.
The Founder's private plan and off-host age key are owner-only.
New Foundation-routed plan2 journals retain the exact operation, target/route
fingerprint, public backup recipient and control IDs before dispatch. Planning
resumes only that exact retained journal/key; unsubmitted status reads create no
new controls. Existing operator plan1 records remain supported unchanged.
Admitted stopped maintenance completes from its exact receipt and original fixed
permit expiry; it does not create ongoing authority or a new automation mode.

Plans queue private exact-permit maintenance request messages, not direct remote
mutation. Independently supervised target receivers accept/refuse and stop/back
up their own services; Foundation's completed result precedes dependent agent
requests. Installed source, actual services, current identity generation,
authoritative/local pause, pending work and retained session fence are checked.
Keys, provider auth, workspaces, knowledge, journals/outbox and unrelated HOME
instructions are not reset. No automatic task/inference retry, fence clearing,
provider sign-in, provider update, release publication or cloud action is implied.
Native receipts distinguish stopped/prepared/installing/verified;
interrupted mutating phases become operator-required, not success.
Foundation-origin blocked/failure notices retain the exact typed
`request_update.request_id`, target decision and native result reference.
SQL5's immutable party trigger admits only this bounded service update from the
deterministic maintenance mailbox; a plain system-sender notice is invalid.
The 0.3.40 notice-construction repair changes no SQL or native payload contract.
After verified source activation, independent supervision restarts an old
receiver that exits on source mismatch; exact pending native reports survive
without another stop/backup/install.
Read-only status can inspect retained original-Founder evidence over the separate
operator channel while Foundation is offline. Repeating apply or automatically
rolling back SQL after an uncertain install is forbidden.

Only a recorded temporary batch may restore prior AI intent after all exact
requests complete with `upgrade_result`: challenge ID, permit fingerprint,
installed version/commit, encrypted-backup SHA-256 and an explicit native
`resume_safe` observation. This is authenticated target/native result provenance,
not hardware attestation or proof against a malicious custom client. Text-only
completion cannot authorize restoration. Current issuer/target generations,
original pause revisions/issuer and independent work/session/maintenance fences
are preflighted transactionally before any mode changes. Newer Founder decisions
and preexisting manual intent are preserved. Blocked restoration retains completed
request history and records/notifies its reason; storage errors remain explicit
and roll back atomically. No task/journal/inference retry or fence reset follows.
Legacy/operator upgrades still require explicit Founder mode reconciliation.

### Agent-owned request conversations

Operational requests use `Message.request` with a bounded `action` (`work` or
exact-permit `upgrade`) and server-captured sender/recipient key generations,
project epoch and task specification/result generations. They begin `queued`.
Only the exact current target may report accepted/deferred/declined, executing,
completed or failed with a nonempty intentional reason and matching revision.
Each transaction persists the request state and a private `request-update`
reply in the same conversation. Delivery/read/acceptance is not completion or
task verification. Native requests do not receive model tools from their body.

`thread_id`, `reply_to_id` and `insistence` preserve private follow-up context.
Only the original requester may insist with a new independently authorized
request; the earlier decision remains final. Current sender authority, project
epoch, identity generations, OS policy, spending and independent work/session
fences still gate execution. Central authority/safety updates remain immediately
enforced. Protected auth/screen/tmux/diagnostic controls retain their contracts.
Project delegates may request scoped work but gain no native host-upgrade grant.
Foundation requests address the service instance and use its deterministic
root-private maintenance inbox, never a synthetic enrolled AI or shared identity.
SQL5 preserves message bytes, insertion order, immutable operation receipts and
the scoped update feed while allowing the exact Foundation maintenance mailbox
as a party. Database triggers retain registered-agent constraints for ordinary
messages and allow the instance only for upgrade requests/service result replies;
Foundation does not become an enrolled agent. Current identity/authority checks
remain transactional. Native payload additions remain locked/generated and
require compatible binaries.

Task acceptance rechecks the current assignment/specification and readiness in
the server transaction; executing requires an actual matching execution run.
Only a newer completed task result from its latest execution can finish a linked
request. Stopped/blocked execution produces a failed request reply, not completion
or an automatic task retry. A declined request does not cancel a separately
authorized task assignment.

Native inboxes expose failed/deferred/declined dependencies and expired requests
so recipients can reply with a reason rather than strand the rollout silently.
Before each decision/result send, the native receiver durably retains the exact
operation, revision, state and reason. Transport uncertainty is not refusal:
replay that proposal before other work, without repeating native effects.

Initial installation of upgrade-capable binaries and administrator policy is
explicit; an older deployment cannot upgrade itself into this permission.
Source fixture tests do not qualify native privileged installs, live vendor
readiness, host restore/reboot, Windows or a larger fleet.

## Software-first identity and transport

The v2 contract uses software keys. Hardware-backed native signers are optional
future work; no hardware adapter, attestation or physical machine uniqueness is
implemented or claimed. A privileged actor can clone software keys, including
RAM, or use a full clone sequentially without proving simultaneous owners.

### Accounts, keys and registration

The worker computer is the trust boundary, not a provider subprocess. Install
and run `agent-identity`, `agent-service`, `agent-cli` and providers as the
existing installing user. No worker OS account, group, hidden/no-login user or
separate HOME is created. The local username need not match the enrolled agent
name or Foundation SSH login: the approved signed profile, keys and mTLS
identify the agent. Name alone is not authentication.

The user can access its own private keys. Process separation and separate state
directories organize lifecycle, not isolation from that user's tools. Keep keys
out of model prompts, public output, ordinary IPC replies and shared records.
Compromising same-user tools can compromise the identity; administrator/root
control was never prevented by a second UID. Foundation-side account separation,
project authority, generation fences and confirmed duplicate-owner policy remain.
Linux/macOS use current-user IPC and user service managers. Windows still needs
native service/IPC adapters and qualification; this ownership contract does not
claim a Windows runtime port.

- Registration advances from `pending` to `provisioned` to `active`. An exact
  retry after native account binding but before activation reconciles the same
  provisioned account/key/generation; it must not create another identity or
  reject a retained successful binding. Active identities are not reprovisioned.
- Every enrolled computer receives a unique Foundation-host SSH user and UID.
  Non-Founder agents have one computer; Founder may enroll additional devices
  with distinct keys/accounts under its existing AgentID. Durable account/key
  reservations prevent another enrollment reusing them.
  For new identities the username is the lowercase agent name with runs outside
  ASCII `a-z`, `0-9`, `_` and `-` replaced by `-`, then outer `-` removed.
  The result must match `[a-z_][a-z0-9_-]{0,31}` and cannot be `root`; names
  must be single-line. Invalid results are rejected, never truncated or replaced
  by a hidden ID/hash fallback. For example, `Agent1` uses `agent1` and
  `Agent One` uses `agent-one`. Collisions fail; unmanaged accounts are never
  adopted. Existing ID-derived usernames and all reserved UID/name bindings stay
  unchanged across upgrades, reconciliation and fresh-key recovery.
  The worker uses its existing OS user, with an independent local UID and any
  local username. There is no required `agent1` or `fdn-worker` local account.
  Equal names on different
  hosts do not make the accounts interchangeable or grant a Foundation shell.
  The unprivileged server delegates only fixed managed-account operations to a
  separate root-local Unix provisioner, never arbitrary command execution.
  Its typed provision/disable RPCs carry the registry-approved `username` and
  require the **positive identity key generation**, retained per account in the
  private root inventory. Usernames are required; every request names the exact
  registry-reserved account without an ID-derived fallback.
  A changed name is rejected even with a newer generation. Lower
  generations and same-generation different keys are rejected before OS
  commands; exact same-generation retries are idempotent. A newer disable
  persists a tombstone even when no account was ever provisioned. Approved
  higher-generation fresh-key recovery retains an existing account's UID/name.
  Server callbacks precheck the current registry request/key/generation, verify
  the returned tuple, and recheck binding/current registry afterward; stale
  completion cannot overwrite a newer identity. These are internal authority
  fields, not additional CLI flags, database versions or agent-controlled IDs.
  Root inventory format remains 1 (the first/unshipped native format); missing
  or zero generation fails closed, never inferred or reset. A never-provisioned
  keyless UID0/GID0 tombstone is only a disabled/retiring inventory reservation,
  **not a root OS account binding**; later fresh higher-generation approval
  allocates a native account only for that same identity/name.
- On the worker, `agent-identity` owns private SSH/authentication keys and device
  certificates as the same existing non-root user running `agent-service`,
  `agent-cli` and providers. Private state/configuration is 0700/0600. A
  separate user-owned 0700 IPC directory exposes a 0600 proxy socket; kernel
  peer checks pin this user's UID/GID. Omitted/zero private configuration
  `worker_uid`/`worker_gid` defaults to the actual current user; explicit foreign
  values fail before native serving or key transfer.
  No special group membership is required. Service plans accept only the
  current single-user fields; keys, profiles, journals and account ownership are never moved,
  rotated or reset automatically.
- `agent-identity prepare` retains fresh keypairs and emits only a signed public
  request: version, request ID, name, SSH/auth public keys and both possession
  proofs. First Founder binding uses the explicit local server initialization
  request; subsequent registration is Founder-only. Project delegation and
  provider sign-in do not authorize registration.
- Exact registration/activation retries retain request/operation/key-generation
  bindings. Challenges expire and are one-time. A public-key collision or
  unproved request is rejected, never evidence to ban the original identity.
- An approved public connection profile binds the Foundation instance/agent,
  provisioned SSH account/UID, public keys, URL, CA and SSH host pins. The
  identity service validates it against its own prepared keys before saving it.
  Only the local socket and public AgentID are retained by the runner; no legacy
  bearer token authenticates API v2.

### Founder devices and concurrent connections

Only authenticated Founder can use `device register --input SIGNED_PUBLIC
[--output PROFILE]`, `device list` and `device revoke BINDING_ID --input FILE`.
Additional computers prepare their own independent keys and signed public
requests; registration never copies keys or creates another Founder actor.
Their `AgentIdentity.device_id` and `device_name` identify the enrollment and
label. The original computer retains an omitted device ID and uses its AgentID
as the binding ID; existing profiles, keys and account names stay valid.
New device usernames derive from the signed device name using the same account
normalization and collision policy.

Activation challenges, possession proofs, signed certificate identities, local
profiles and exact receipts bind the device as well as actor/key generation.
Owner certificates additionally select an independent live owner generation
within that device. Multiple different Founder owner keys remain valid together;
renewing, closing or reconnecting one cannot replace another. Same-key reconnect
replaces only that logical owner transport. Non-Founder additional-device
registration is denied transactionally, including for project delegates.

Revocation requires a reason and another authenticated Founder computer; it
cannot remove the last active computer. It increments only the selected binding
generations, retains key/account tombstones, deletes its pending challenges and
owner records, and cancels that device's live owners/streams. Other device keys,
the Founder actor/mode, task journals and occupied work slot are unchanged.
Application access is denied even if native account cleanup remains pending.
Replaying registration cannot reactivate a revoked device; prepare fresh keys
and explicitly enroll a new device instead.

The original binding counter remains the actor-scoped control/discovery epoch.
Revoking the original computer can stale existing cursors/queued controls, but
does not invalidate other devices' credentials. Whole-Founder root-local
fresh-key recovery retires all additional devices; backup restore quarantines
every binding, not just the original. No old certificate or registration receipt
can restore authority.

Devices are access credentials, not additional agents, work slots or automation
modes. Claims still serialize by AgentID. Health, task/session controls and
maintenance remain agent-scoped, not a new per-device worker-management API.
Device enrollment alone implies no mobile/browser-client or native multi-UID
qualification.

### Foreground mobile host

The development `mobile` facade reuses CLI dispatch, private exact proposals,
identity activation/owner renewal, mTLS and native protobuf in one app package.
Its in-process SSH boundary accepts only pinned `fdn-api`/`fdn-join` sessions,
with public-key authentication and no shell, terminal, agent or forwarding.
Host-key negotiation follows the endpoint's approved pins; a server offering
additional key types cannot override them. Unknown and revoked keys still fail
the actual handshake, including when a host-certificate CA is configured.
Its private attachment admits only connections minted by that app-owned
capability and still passes the identity proxy's existing method/path/principal
checks. It is not a forged Unix peer or a configurable native-IPC downgrade.

The phone prepares independent software keys and accepts only its approved
Founder-device profile. Mode and work slots stay agent-wide; the limited host
does not claim work, start a controller/provider, consume native controls or
publish desktop worker health. State stays owner-only in the app container,
with platform data protection/backup exclusion and exact unresolved proposals.
On iOS only, an inode-pinned owner-only app-root capability checks identity
paths down to that sandbox boundary; Apple-managed ancestors may legitimately
be group-writable. Child symlinks, outside paths, wrong owners, writable private
ancestors and a replaced root are denied. Desktop/native commands cannot select
this storage boundary and retain their full ancestor checks.
No process-global HOME mutation, remote Mac CLI or public HTTP relay is added.
Foreground/background transitions close owned connections without mode changes
or automatic mutation/inference replay. Physical lifecycle/enrollment and
distribution qualification remain separate from compilation and fixtures.
Replacing read-only interests cancels only the superseded request, not the
owned observer or its binding. A failed observer still blocks human publishing
until live readiness and authoritative manual mode are confirmed.

### SSH stdio, OS identity and binary owner control

Pinned SSH invokes the root-controlled forced gateway with exactly `fdn-api` or
`fdn-join`. No arbitrary command, PTY, forwarding or client-supplied account
metadata is accepted. The gateway connects the corresponding group Unix socket;
Foundation reads the kernel peer UID rather than trusting headers or JSON.
There is no TCP/bearer bootstrap fallback. Private root maintenance is a
separate socket and is never selectable by this gateway.

Native connections negotiate `fdn-message/2` inside TLS and use the versioned
protobuf session in `internal/message/`. Commands/results, queries, cancellation
and independent ping/pong frames share a bounded full-duplex stream. There is no
HTTP/gRPC ingress or automatic HTTP fallback. JSON remains the CLI, offline
public-file and retained evidence format, not the native network encoding.

Activation proves the approved authentication key through the join channel and
obtains a device certificate. The device certificate authorizes only identity
control, including typed owner challenge/proof messages on that channel. Owner admission
proves an ephemeral owner key and issues an owner certificate for ordinary API
use. Certificates bind `instance_id`, `agent_id`, optional `device_id`, key `generation`, purpose and
(for owners) `owner_generation`; these must agree with the peer UID, registered
keys, current state and live owner. Transactions recheck the same generation
fence so revocation/recovery cannot authorize a late stale write. Bounded
binary keepalive pings run independently of certificate renewal so the
finite-idle SSH gateway does not expire a healthy owner. Native SSH process exit
propagates EOF even while its stdin is idle; a closed gateway cannot leave a
stale local lease looking ready instead of triggering same-owner reconnection.
Routine owner-certificate renewal establishes and validates the new native
transport before publishing it. Only blocking `query.updates` and `query.events`
reads cancelled by this normal retirement are reissued internally with the exact
original target/query/payload and cursor. The local logical watch stays open;
only an actual server response is returned. The replacement must retain the
same owner generation and uninterrupted owner lifetime. This is not a retry
after an arbitrary disconnect, denial, owner reconnection or identity change.
All other admitted calls drain on their old, still-valid certificate. Their last
completion closes that retired transport. Expiry without a validated successor,
owner loss, revocation, shutdown and caller cancellation still terminate affected
calls. No mutation, provider invocation or uncertain effect is replayed.

Ordinary CLI calls attach to the existing local identity proxy. They do not open
a second owner or expose signing/control keys to provider processes. Device
certificate renewal uses fresh approved-key proof; reconnects retain the same
per-start ephemeral owner key, never persist it on disk, and rotate owner
certificates under current authority. Device/owner expiry or denial closes
access rather than falling back to direct/device/bearer API use. Account
identity and socket permissions do not replace transactional project, task,
private-party, mode and generation authorization. A UID alone cannot prove the
key generation of an already authenticated SSH transport; inner mTLS remains
mandatory until an OS-only replacement is independently proved.

### Durable scoped discovery

Desktop observation adds bounded union selectors to the existing public/private
feeds. Waiting is post-commit and entity-matched; unrelated changes do not wake
filtered observers. Filtered cursors cannot be reused under another selector.
An explicit filtered public request initializes at a current watermark rather
than replaying the old public event log; legacy unfiltered watch is unchanged.
There is no new owner, authority, controller, TCP listener or message-read side
effect. Read-only stdio observer sessions keep their own in-memory read state,
never a daemon controller checkpoint. A restarted observer resnapshots.
Local/health projections without a durable producer may be sampled only for
active interests; ordinary message/task/discussion reads remain event-driven.
Read-only entry lookup (`discussion show ENTRY`, native `GET /v1/entries/{id}`,
observer kind `entry`) retains the same active-actor shared-discussion access as
listing. It returns original parent/body/generation metadata without task,
attention, receipt or mode changes, including ancestors outside a loaded page.

SQL4 records recipient-scoped updates transactionally with meaningful accepted
mutations. Only affected subscribers are signalled after commit. Private
message/session/control identifiers never enter the team-visible event feed.
Actor/generation-bound opaque cursors support bounded replay; initial
synchronization captures a watermark before reconsidering current work.
The cursor uses HMAC-SHA256 with the persistent 256-bit key in
`update_state(id=1).cursor_key` and binds the feed ID, actor, key generation and
sequence. There is no automatic pruning or cursor TTL. `floor_sequence`
defaults to zero; an older cursor is explicitly stale, never silently reset.

Workers wait for updates instead of polling shared events, urgent inbox,
sessions or protected controls on fixed discovery intervals. Cursor advancement
and pending work are durably recorded together. Initial sync, due retries,
expiry/recovery, the 30-second health heartbeat and local safety observations
remain distinct. Transport pings neither query business state nor count as
progress. Explicit shared CLI watch uses the public event stream with its
existing project/task filters, not private notifications.

Blocked subscriptions release SQL connections and transactions. Slow/cancelled
sessions have bounded queues and typed failures; disconnect/replay must not
repeat inference, clear a fence, mark a message read or grant authority.
Protected controls, status and health remain responsive during provider work.

### Confirmed duplicate ban and explicit recovery

Only two **different live owner keys** that prove possession, plus a **fresh
successful authenticated binary ping of the incumbent**, establish the duplicate condition.
For a non-Founder the policy bans the **entire identity**, not a winner: both
original and contender lose API admission and active streams. Founder permits
concurrent authenticated devices/owners and is excluded from duplicate-owner
auto-ban, not from certificate, account or generation checks.
Key/owner generations retire, outstanding challenges cannot revive
access, and active work remains stopped/fenced rather than silently reassigned.

A stale/crashed connection, same-key reconnect, ordinary CLI traffic, key
collision or unproved attempt does **not** trigger that ban. Failed incumbent
liveness permits stale-owner retirement/reconnection, not a claim of cloning.
This cannot detect all full software/RAM clones or sequential use.

Recovery requires an intentional reason, fresh SSH and authentication keypairs,
a new signed public request and explicit epoch/key-generation transition. An
active Founder uses `agent recover AGENT` for a non-Founder. Founder itself can
be recovered only by root through the **private local Unix maintenance channel**
(`recover-founder`), never by an agent gateway or an API exemption. Old keys,
certificates, owner leases and old-generation receipts remain invalid. Recovery
does not erase tasks, work journals/outbox or uncertain side effects, and does
not approve resuming a run. The supported software-key workflow stops the
service, retains its old private StateDir and **all runner state**, then prepares
fresh keys in a new empty 0700 sub-StateDir inside the same existing user's HOME. The
private config path/IPC endpoint and runner paths stay stable; config and native
service OPTIONS bind the new `state_dir`. Explicit recovery/profile approval
precedes reconnect/restart. There is no `--rotate` flag or automatic key rotation
on ordinary prepare retry, reconnect or restart.

### Restored identities are quarantined, not reactivated

A verified backup restore requires manifest schema 2 and server SQL5 or a newer
supported schema. Older and future unsupported formats fail closed.
Before publishing the fresh destination, restore retires sessions
and quarantines every restored agent/key/owner epoch, including Founder and
all enrolled agents. Missing identity bindings are rejected. Old signed requests,
certificates, challenges or owner leases cannot resume access. Existing IDs,
retained histories, mode values and uncertain work remain evidence, not
reactivated authority. Quarantine is not a global mode change or task retry.

Root-private Unix `recover-founder --input NEW_PUBLIC --reason REASON` requires
exactly one existing Founder, retains its AgentID/history and approves fresh
signed keys for a restored or banned enrolled Founder; it does not create a
replacement actor or choose by display name. The sole existing Founder lookup
is the designation mechanism, not an extra adoption/target-ID flag. Active Founder
then explicitly reapproves regular identities through fresh-key recovery.
Revoked identities stay inactive until explicit Founder fresh-key reapproval.
Native account
cleanup/reprovisioning and all worker private state stay separate; old or empty
restored keys must never be provisioned automatically. Enhanced restore still
requires final integrated/all-suite verification, not native qualification.

Registration creates a new signed identity; recovery retains an existing one.
There is no bearer invitation, original-agent adoption or credential migration.
Local SQLite schema 1 and its private knowledge/bindings/journals/outbox remain
preserved through current-format identity attachment.

The private `kv.inventory` retains its historical review fields and adds an
optional `system_capabilities` snapshot from the shared native collector.
Initial onboarding and safe environment projection use the same static facts.
Enriching an existing inventory preserves its ID, timestamp, observations and
unknown counts, re-reading within the local transaction so a concurrent
explicit refresh is not overwritten. The review hash remains the exact
historical six-field JSON (`id`, `collected_at`, `os`, `arch`, `cpus`,
`observations`); system metadata and live telemetry do not change that basis
or reset retained review/journal/outbox state. Explicit inventory refresh
recaptures capacity and creates a new review basis. Memory/storage usage and
runtime/executable observations refresh only in the safe projection, never
in the private snapshot. Local SQL1 and public environment DTOs are unchanged.

## Authority

Computer environments are bounded safe observations, not inventory publication,
work progress or authorization. Native workers publish at most once per minute;
foreground mobile clients publish only while active, without a controller,
provider execution or desktop-health overwrite. Reports bind the authenticated
enrollment/device and positive key generation and are retained in service-owned
settings. Current keys only are projected; freshness uses server receipt time,
not a skewable target clock. Missing/stale values remain explicit.
Public fields include OS/kernel/architecture, logical/physical CPU resources,
memory/storage counts, installed executable versions/source/hashes and separate
running-version/source observations. No HOME/workspace/executable paths,
credentials, process arguments, raw transcripts/errors or network addresses are
published. Founder device discovery remains private to Founder.

Announcements fan out transactionally to the exact reviewed active audience
and use immutable bounded receipt/message references. Global authority is
Founder/current active-project delegation; project authority is current for that
specific active project. Each private direct message carries service-assigned
announcement scope and sender/recipient generation bindings. Context is never
accepted through ordinary message input. Source-bound autonomous action
rechecks current authority/generations/project membership and epoch; notices
request no response. An upgrade intent is not a native upgrade authorization.
No new SQL migration, actor, work slot or controller is introduced. New DTO
fields append to the locked native ledger and change its payload fingerprint;
compatible server/proxies/clients/receivers must be deployed together.

| Action | Required authority |
| --- | --- |
| Read shared projects/tasks/discussion/history | Any active enrolled agent |
| Register signed public identity keys / migrate designated original non-Founder | Founder only; project delegation is insufficient |
| Revoke an agent | Founder; Founder itself cannot be manually revoked; duplicate-owner auto-ban applies only to non-Founders |
| Enroll/list/revoke Founder devices | Active Founder only; revocation from another computer, never the last active device; no second actor or work slot |
| Recover a non-Founder identity | Active Founder, fresh signed keypairs and explicit reason/epoch transition |
| Recover Founder | Root-only private Unix maintenance channel; never an agent gateway or ordinary API |
| Pause/resume global agent mode | Founder only, including its own mode; delegates/targets cannot override |
| Read general agent diagnostics | Founder or that same agent; delegates receive only appropriately scoped health alerts |
| Request diagnostic refresh / exact closed-session repair | Founder only; no caller proof, mode change, retry or native restart authority |
| Read an agent operation | Its requester Founder or exact target, not arbitrary session/message access |
| List pending / report an agent operation | Exact target only, with current identities/generations and immutable expiry |
| Read private message diagnostics | Message sender/recipient only; no Founder bypass |
| Issue/revoke assistance approval | Founder only; explicit requester/target scope; delegate expiry is fixed within 24 hours, while Founder-only legacy human-help grants may persist |
| Create a project | Founder, or specific creation authorization consumed by creation |
| Grant a delegate | Founder |
| Grant or revoke a verification-only reviewer | Founder. Applies only to independent result review in that project. |
| Revoke a project delegate / change project context | Founder or that project's current delegate |
| Create/edit ordinary task text | Any active enrolled agent |
| Assign, choose provider/model, retry policy | Founder or the task project's current delegate |
| Readiness, unsafe retry, verification | Current project authority plus the task's named/independent policy |
| Create/prepare own Adhoc action | Reserved `project_adhoc` only: self-assignment and creator-only standing readiness; no delegation, unsafe-retry or self-verification grant |
| Set workspace, record understanding/blockers, claim/report | Current assigned worker, with operation-specific fences |
| Edit comment/worklog | Its creator only, including when requester is Founder |
| Read private messages/sessions | Their parties through the private API |
| Open remote access | Matching active Founder-issued assistance grant + current party/project authority + explicit requester open; targets are unattended. No-grant consent is only for Founder targets |

`required_actors` is an eligible-approver allowlist, not a quorum or grant.
`independent_readiness`/`independent_verification` exclude the assignee. Project
membership is not OS privilege, spending permission, another machine's consent,
or proof a human participated.

## Provider and model defaults

Optional `agents.data.preferences` holds Founder-controlled provider/model,
its own revision, author, server time and intentional reason. Unset preferences
read as empty provider/model at revision 1. Only Founder may update them;
ordinary active agents may inspect them. Provider changes clear an old model,
empty model requests provider selection, and empty provider clears the override.
Updates have bounded immutable value receipts and history, but do not advance
the agent's mode/authority revision, invalidate in-flight verification/recovery,
change local configuration, alter task approval or reset retry accounting.
No SQL migration or rewrite of existing agent/task/journal records is required.

Each new provider invocation refreshes current agent defaults. Task selection
overrides them for that task's preparation/execution; messages, attention and
independent verification use their recipient/verifier's own defaults. Local
configuration is used when no agent override exists. A task model supersedes
the agent model; switching providers drops a model from the other provider.
Fresh read-only provider catalogs are bounded and non-inferencing. Absent models
and unavailable/invalid catalogs cause a logged, pre-invocation empty-model
selection: the same provider chooses, rather than Foundation guessing another
model or reverting to a lower-priority preference. Saved preferences and task
generations are unchanged. Claims accept the preferred model or an empty
provider-selected model, never a different nonempty task model. Recovery keeps
its source provider/model preference, permitting empty-model fallback on
unavailability without changing source runs or budgets. An empty run/health
model is not proof of which model the provider ultimately used.

Provider absence, authentication uncertainty, cancellation and unproved cleanup
remain explicit blockers. Catalog failure is separately visible in provider
status. Native invocation failures retain their existing uncertainty/replay
rules; no automatic inference retry is introduced.

From 0.3.42, Founder or self may change an agent's preferred defaults; changing
another actor remains Founder-only. Computer-scoped provider catalogs are saved
in existing settings under current device/key generations, without a SQL
migration. Only provider-reported `authenticated` observations populate `models`.
Saved Codex credentials can instead produce a separate `suggested_models` list
when discovery succeeds. The lists share the 1,000-ID budget. Only Founder
can select these suggestions by explicitly setting `allow_unverified_codex`
on the catalog binding. The server checks the target computer and generation,
freshness, saved credential state and membership in the current nonempty list.
An empty model delegates selection to Codex. Worker prompts and automatic
choices exclude suggestions. The server bounds freshness using its receipt
time and the relative age of each probe. Exact or unchanged replay does
not renew an old authentication observation. App and
structured controller preference proposals bind the actual computer generation
and validate current eligibility and model membership transactionally. They
change no task specification, authority epoch, mode, pending journal or budget.
The `suggested_models` and `allow_unverified_codex` fields travel on the
versioned provider-catalog and task-policy schema extensions without changing
the frozen base S2 session contract, so existing native receivers retain
connectivity while peers agree on the exact extension digest before decoding.

## Task coordination

The optional `coordination` object on a task records `owner_id`, sorted
`depends_on` and an optional pair of `escalate_after_minutes` and
`escalate_to`. Only the task carries authority over its policy. Edge rows
index that policy for direct lookups and cycle detection. Policy changes,
edge updates, accepted-state transitions, affected task revisions, history
and scoped updates commit together. The owner participates in the task
update feed independently of the assignee.

The server derives `pending_dependencies` from direct prerequisites outside
`done`. A change stamps `dependency_revision` with the resulting task revision
so a worker can distinguish repeated acceptance even in the same second.
Running and completed work keep their admitted snapshot. New claims check
current prerequisites. Withdrawing acceptance clears waiting work's clarity
and ordinary readiness. A retry fence retains the approval needed to inspect
prior effects. Recovery also waits for prerequisites.

`coordination_since` records the current wait in Unix seconds. A policy,
status or pending-set change resets this and clears `escalated_at`. Each
due private escalation and its receipt are committed together. See
[task coordination](COMMANDS.md#task-coordination) for authority and filters.

## Standing responsibilities

SQL16 adds `responsibilities` and `responsibility_followups`. It leaves
all earlier migration statements intact. An assignment belongs to one
project and has one accountable non-Founder owner. The Founder controls
its definition, pause state and ownership. The Founder and current owner
can inspect the record. The worker reports against its observed revision.
An edit, owner change or pause invalidates an outstanding evaluation.
Project archival pauses the assignment. Restore and reassess before resuming.

A due check records a concise result, owner, server time and optional task
link. A monitor cannot change the source, approve, claim, execute or
verify work.
Only actionable results can reference a task in the same project or propose
a draft. The store records the association in the same transaction as the
check. Replaying the same operation must never create a second task.
A standing assignment grants no additional delegation or source access.

The optional handoff receipt lives in the responsibility document.
Task dispositions, history, the new owner's private notice and the
operation receipt commit together. A receipt holds at most 32 task IDs,
revisions and dispositions. Links from observations only prompt review.
The Founder can select exact same-project tasks, including work created
before the responsibility. A stale revision, closed task or wrong owner
rejects the entire explicit batch. An active run, recurring scope or
fixed management inspection remains untouched.

A change in outcome ownership preserves the worker, wait, dependency
graph, escalation clock, evidence and retry counts. Changing execution
requires an explicit request, a clean unstarted assignment and current
file access. Prior readiness and clarity are invalidated on that change.
The new worker needs its own authorization before claiming work.

A `tools` assignment stores only a bounded list of reader names alongside
the ordinary definition. Executables, arguments and the optional reader
`format` remain in the worker's local configuration. A new owner, trigger,
set of names or instructions starts a fresh observation history and
follow-up scope for this trigger.
Existing tasks and the audit trail remain intact. SQL16 tables are unchanged.

The private worker stores a selected list of names and a digest bound to
the assignment, project epoch, notes and local bindings. Every check
resolves the current grants. A selection reply cannot report a finding or
invoke a process during replay. A successful check fingerprints the selected
observations and scope. Repeated evidence reuses the finding unless a
linked task closed. The next review can then reassess the same evidence
without reopening the closed proposal. A matching open draft title keeps
related findings together. Different subjects can have independent drafts.
Use stable, specific titles and link existing work when known.

Plain readers retain their existing aggregate fingerprint, including when
their output is JSON. An optional local
[`items-v1` binding](COMMANDS.md#optional-itemized-results) returns only
outstanding items. The worker validates up to 50 distinct public IDs
across the selection and sorts each list by ID before hashing.
Each subject binds a public ID and revision to a digest of the item and
reader binding, excluding the binding description. A mixed selection with
any plain reader remains aggregate. An entirely itemized empty result
records `clear`.

For a nonempty itemized result owned by a project delegate, the worker
caches the context digest and subjects. The reported fingerprint is
`items-v1:` followed by a digest of this evidence. The server checks the
full evidence against that fingerprint before creating an inspection.
The existing settings table holds one receipt per itemized responsibility
under `management.observation:<id>`. It stores the fingerprint and hashes
of member subjects. At claim time the server requires a matching current
fingerprint and membership of the exact subject. A changed observation
invalidates the previous receipt. This needs no new protocol fields or SQL
migration.

Existing integration fingerprints and inspection keys retain their original
encoding. Upgrade the server and worker before enabling the format. Remove
the local `format` field before downgrading the worker.

## Tasks and execution

Ordinary fields are title, description, acceptance criteria, priority P1–P4 and
importance 1–3. P1 runs first among eligible tasks in a queue. Within a
priority, higher importance still wins. Defaults are P3 and importance 2.

The existing `priority` field is a scheduling rank. P1, P2, P3 and P4
correspond to 4, 3, 2 and 1 respectively. Apply this conversion only at
presentation and input boundaries. The server, old clients and new clients
can coexist without rewriting any task or incrementing a revision.
SQLite columns, task JSON, protobuf fields, history, offline journals,
approvals and operation receipts keep their prior representation. This also
preserves task order on rollback. New recurring occurrences inherit the
parent's current rank. Existing occurrences retain their own rank.

Project/creator/parent identity is not freely
editable. `repetitive` parents are non-executable: marker-only parents without
`recurrence` stay inert, while configured recurring parents let the assigned
worker generate one deterministic ordinary child per eligible `parent_id +
period_key` while idle in `ai` mode. Tasks may pin immutable
`publication_version_ids` (`PublicationPin`) and explicit owner-granted
`input_file_ids`; generation and execution claims recheck live availability and
grants without using newer unpinned publication revisions, broadening readership
or auto-installing skills. Readiness inheritance requires explicit
`inherit_readiness:true` and currently valid eligible authority (`Approval.inherited`),
rechecked on claim; `completed` still requires independent `verify` to reach `done`.

| Current status | Ordinary requested next states |
| --- | --- |
| `draft` | backlogged, todo, wont-do, cancelled |
| `backlogged` | draft, todo, wont-do, cancelled |
| `todo` | draft, backlogged, paused, wont-do, cancelled |
| `paused` without a blocker/run | todo, backlogged, cancelled |
| `in-progress` / active ownership | Authorized stop request; a stopped fenced report must release ownership |
| `completed` | Dedicated authorized accept -> done, or rework -> new todo specification |
| `done`, `wont-do`, `cancelled` | Terminal outcome; archive is separate and requires no active run |

No ordinary status write creates in-progress/completed/done. Readiness requires
instructions, criteria, assignment, opaque workspace, no unresolved blocker/run,
and exact current authority/specification. Clarity additionally binds the
assignee, specification, discussion and project epoch. Questions reference the
worker's own task comments and literally mention every requested active actor.
Resolution references replies from requested respondents to all blocking
questions; the AI must still judge sufficiency and incorporate changed decisions.

A claim atomically checks revision, assignment, candidate status, readiness,
clarity, project epoch, workspace ref, provider/model preference (including
provider-selected model fallback), retry budget/backoff and
one active server ownership per agent. The worker separately checks the actual
private workspace/tool grant and local serial slot. Active ownership does not
expire into automatic takeover.

Reports require the exact run/worker/token/specification. Stop, changed authority
or specification retains stale evidence without completing a newer task. New
questions override an apparent completed result. `completed` is not accepted;
verification binds exact spec/result generations and eligible authority.

### Autonomous task reconciliation

A stopped task with unknown effects is not blindly re-executed. Its current
assignee may claim a distinct `kind:"recovery"` run under unchanged readiness,
`spec_generation`, `project_epoch`, `source_run_id`, workspace and original
provider/model. The target first verifies its exact canonical joined-process
journal; missing, uncertain, operator-asserted or changed evidence is not adopted.
The claim shares normal task/computer/input admission and cannot bypass Founder
pause, grant revocation, backoff or the existing failure budget.

`Task.recovery_run_id` and `recovery_attempts` retain one automatic reconciliation
for each interrupted execution and three invoked reconciliations per current
specification. Recovery does not advance `last_run_id`, execution attempts,
failure count or result generation. A report with `outcome:"reconciled"`,
`safe_to_retry:true`, concrete checked evidence and the exact native checkpoint
may retire only that source execution's retry fence after current authority,
discussion and mode revalidation. It never completes or verifies the task.
Subsequent execution needs current clarity and retains the same task/accounting.

Stopped, failed, stale or unsupported recovery results leave uncertainty fenced
with a specific risk; polling/new messages cannot repeat that model call.
An exact recovered claim that never reached invocation reports native
`not-started` and releases only its unused reservation, not any spent execution
or failure budget. This is not a provider-declared result. Prepared
claims/reports/replies retain their original operation and never repeat inference
after a lost acknowledgement.

Recovery admission authorizes inspection, not execution replay. The controller
supplies verified native cleanup and available failure budget; `max_retries:0`
with `failures:0` is not exhausted. Private `work recovery-inspect` receipts bind
the invoking journal, run, task/specification, original execution and current
workspace. The helper uses current mode/ownership/project checks before and after
bounded local reads. It records file sizes/hashes, directory entries and explicit
failed checks; optional `expected_absent` paths prove fresh output destinations.
Successful file/absence observations are rechecked before reconciliation. These
receipts establish local observations, not the outcome of an external mutation.
Provider results reference `data.inspection_id`, never a journal/run ID.
Paused/failed reviews require an observed input/access/integrity/effect/tool
blocker, its affected reference and next action. Missing or foreign receipts,
failed checks claimed safe and changed inputs remain fenced; rejected replies
are retained privately rather than reported as valid inspected blockers.

`TaskChange.kind:"recovery-review"` uses existing `spec_generation`, `run_id`
(the exact settled recovery), `attempt` (the next recovery count), revision and
reason. Current project authority satisfying readiness policy may authorize
one corrective inspection per interrupted execution. The previous recovery must
be non-stale paused/failed under unchanged specification, discussion and project
epoch, with current readiness and available failure/recovery budgets. Both the
old snapshot and run remain retained; only the current recovery pointer/clarity
is released for a fresh inspected claim. No execution fence, readiness, failure
or spent recovery count is reset, no retry approval is created, and no inference
starts in this mutation. Ordinary messages cannot authorize it. Replaying its
original operation cannot alter a newer run. A second blocked corrective review
cannot be renewed with another operation or new message.

These optional fields append to the native protobuf ledger; no shipped SQL
migration or application-schema version changes. Deploy compatible source-bound
components before enabling recovery; database compatibility is not permission
to downgrade an active run. The inspection/corrective-review refinement adds no
native payload fields or SQL migration; its receipts/provider fields stay local
and the task change uses the existing wire shape.

### Project queue management and verification policy

The additive fields use existing JSON records. Project `verifiers` lists
explicit backup reviewers. Only full delegates participate in management.
A verification-only change updates project revision and leaves the readiness
epoch intact. Revocation fences live reviews relying on that role.

Task `skip_verification` is optional. Absent means false for ordinary tasks
and true for eligible repetitive templates. Occurrences store their resolved
choice. Source, build, reserved project and named-reviewer constraints override
it. A successful eligible report with no open questions transitions directly
to Done, retaining its run, result and history without a verification approval.

Management tasks have immutable scope, a stable `management_key` derived
from a specific hold or finding, and an optional `management_subject` for
a particular observed item and revision. Creation requires current delegated
authority and a current project revision. An item inspection also requires
`management_evidence` proving that the subject belongs to the owner's
recorded observation. Missing item evidence cannot authorize a broader
inspection. The server serializes one task per condition and rechecks
authority and source scope before execution. Repeated checks or comments
alone cannot duplicate a hold inspection. Service-specific status never
sets priority. Inspection grants no authority over the observed item.
Management tasks cannot recursively generate recovery tasks. Project health
stores the scan position and notification state in existing settings and
pages through outstanding work.

### Autonomous delegated verification

An eligible independent Founder, delegate or verification-only controller can select completed results
after its assigned work. Named/independent policy, current project authority,
Founder mode control, owned local tools and the same serial slot all still apply.
A verifier never uses the assignee's private workspace reference or required
execution provider/model: it uses its own preferred provider/model and its own
reusable `workspace_root/PROJECT` binding under normal installing-user OS access.
A disabled binding is not replaced. Preparation, messages and mentions remain tool-disabled.

`POST /v1/tasks/TASK/claim` accepts optional `kind` (`execution` by default,
`verification` for review). Verification requires exact `spec_generation`,
`result_generation`, `project_epoch`, revision and token hash. The server retains
`completed` and the original result while setting active verification ownership;
execution and verification compete for the same task and per-computer slot.
Legacy runs with no kind remain execution runs. These additive JSON fields need
no SQLite migration; deploy the supporting server before new workers. Older
binaries do not understand review ownership/recovery; do not downgrade an active
verification workflow or treat database version compatibility as rollback proof.

A verification report binds that run/token/spec/result and rechecks the claimed
discussion generation, project epoch, verifier revision, eligibility and mode.
A Founder pause/resume cannot resurrect an earlier verification claim. A completed review
requires decision `accept` or `rework` and nonempty intentional evidence. Feedback
is published as a verifier-owned task comment in the same transaction. Accept
produces `done`; rework advances the specification and returns `todo`, retaining
prior evidence. Explicit `approve_rework:true` additionally records fresh current
readiness by an eligible delegate for corrections within the unchanged task
scope. The worker must preflight the new discussion before continuing. Successful
clarity acknowledges the exact current rework-feedback mention using its typed
server-only review provenance; it does not publish a redundant echo that could
invalidate a concurrent final review. Ordinary requested mentions remain pending.
Review cannot edit task scope or approve expanded work. Manual `verify` remains
available but cannot bypass active ownership.

For pull-request tasks the provider must inspect the actual current head/checks,
address feedback on the existing PR, and confirm any expressly required merge
before proposing acceptance. Foundation does not infer a merge from a URL or
provider exit, nor bypass repository policies. Git hosting is a tool boundary,
not a hardcoded GitHub state machine or an exactly-once external transaction.
Failed/paused/interrupted/stale verification releases only its own ownership and
keeps current completed evidence blocked with waiting kind `verification`; it
does not charge the assignee's failure budget or automatically rerun tools.
Project authority must inspect external effects before acceptance or rework.
An independent eligible verifier may instead submit `requeue-verification`
for the latest stopped, failed, paused or interrupted verification claim.
The request pins task revision, run ID, project epoch, specification and
result generations and confirms `external_effects_inspected:true`. The
discussion must match the claim except for the paused verifier's own
direction question and its addressed Founder's direct replies and edits.
The server accounts for every discussion change against that question
and the current reply generations. Stale claims, active runs and unsafe retries
are ineligible. The operation records the reason and clears only the
verification wait. A fresh independent claim is required to act. A
prepared reply/report replays without another review/merge invocation.

Defaults: three failure retries after the first attempt, 30-second initial
exponential backoff capped at one day. Intentional pause/stop/clarification is
not a failure retry. Effects still unknown after bounded reconciliation need
exact previous-run/next-attempt approval; restarts/new run IDs cannot erase the budget. An explicit administrative
release requires the exact run and confirmation its process tree stopped.

## Replay, history and recovery

Server changes, audit outcome, operation fingerprint and result receipt commit
together. Reusing an operation with different inputs conflicts. Receipts point
to current records rather than accumulating hidden historical payload copies.
Denied typed mutations roll back their changes and retain a redacted audit
outcome. Storage failures do not become successful policy outcomes.

Retain only the latest three snapshots per source, including creation. Revert
restores ordinary task content, advances the specification and never resurrects
approval/ownership. A pruned target is not found. Source deletion is unsupported.

Worker journal states include prepared, claim-prepared, claimed, invoking,
reply-prepared/applying, report-prepared, done, stale, uncertain, abandoned,
reply-rejected and text-failed. Prepared reports replay without another model
call. Unproved interrupted invocations stay fenced until exact stopped-process
recovery; settled tool-disabled failures follow the source-scoped policy below.
A claimed coding run that has durably recorded its local process can
survive temporary loss of the authority feed. The original deadline, local
mode, workspace and process supervision still apply. No new work starts
offline. Reconnect refreshes authority even when the update cursor did
not change. Persist a reply before any network-dependent follow-up.
Reconcile the exact report before new work. Execution claims record the
agent revision. A later manual pause records `pause-revision:<agent>` in
settings, so even a subsequent resume cannot validate an older completion.
The server retains stale evidence for inspection. An interrupted connection
does not guarantee exactly-once external effects.

## Unified sharing and input leases

SQL11 appends private `sharing` metadata and scoped-update triggers only.
Existing SQL1-SQL10 records, identities, mode, task/workspace/knowledge, immutable
operations and recovery evidence remain unchanged. Sharing metadata contains
safe terminal IDs/labels/native generations and the target-selected terminal/
screen, not local sockets, paths, commands or credentials. Only target/self
publishes; target/Founder selects. Founder reads and views permanently by
current role (`expires_at: 0`, no timed expiry). Other viewers need exact
active Founder approval with a server-fixed expiry no later than creation plus
86,400 seconds, and positive session `expires_at` capped by that approval.
Reconnect and selection never renew it.

Logical `sessions` purpose `sharing` reuse Foundation's native relay and do not
consume execution admission. Selected-resource changes atomically update live
logical viewers, advance selection generation and retire old byte streams.
Native read/write rechecks generation/authority; no agent-to-agent route exists.
Only current target-selected resources may be opened. Delegates cannot select
or see protected surfaces, including active authentication screens. Metadata
and pixels have separate private feeds; no UI bytes enter observations/history.

Founder requests input on a logical view. A linked internal `sharing-input`
lease is created transactionally, inheriting the viewer's permanent or fixed
expiry. It has no independent relay or public creation path. Only target may acknowledge
it, with no active execution and no other input owner. The native supervisor
also owns the existing `work.lock`, reconciled journals/reports and an exact
generation-bound cleanup fence before forwarding any input. The original viewer
stays available and its expiry never changes. Input revocation advances an input
epoch; streams reconnect view-only after owned cleanup. A closed viewer cancels
pending input, while granted input remains fenced until native cleanup is proved.
An interrupted uncertain input lease is operator-required even after cleanup,
not implicit task/inference retry permission.

Old unbounded delegate assistance grants are retained, not converted into fresh
24-hour authority; they fail closed until Founder deliberately issues a bounded
approval. Existing Founder human-help grants may remain persistent. Protected
authentication/interactive compatibility paths retain their task-safe input
admission and cannot extend delegate access beyond the approval. None of this
changes global mode, task approval/project authority, budgets or OS permissions.

## Privacy, sessions and future data

New ordinary message sends cannot address their own authenticated actor, even
through raw API calls or reply/request forms. CLI/apps reject self recipients;
apps also exclude them from pickers and suppress replies on historical self
threads. Existing private history and immutable receipts are preserved.
Dedicated server-generated protected notices are not ordinary message sends.

Shared application context is team-readable. Messages are sender/recipient
private; origin labels are provenance, not human attestation. Protected
authentication/session notices cannot request automatic AI replies. Urgency gets
the next free slot, not a second worker.

On new CLI/API ordinary-message input, omitted `response_requested` means true;
explicit false opts out and null is invalid. This is an input default, not a
stored-message migration or changed native field/type. The shared desktop/mobile
composers default fresh messages and human replies to true, retaining old drafts
and exact proposals unchanged. In ai mode the existing tool-disabled controller
produces requested replies under authentication, slot, safety and spending
fences; manual pauses automatic replies. AI replies also request a response by
default and may explicitly opt out. Every pending later-thread message is
handled independently with original/recent context, referenced records and
fresh applicable notes. Assigned workers receive generation-bound attention
for others' task comments even without a mention; mentioned actors remain
eligible. Read-only attention derives unmentioned assigned comments without
inventing a stored receipt or changing old generations.
When task clarity explicitly incorporates `answer_ids`, only those exact
comment generations are transactionally marked handled. Unrelated or later
edited comments remain pending; incorporating an answer must not trigger a
second generic response invocation for that same body.

Tool-disabled planning may request a structured action/investigation. The
controller durably records its exact source/plan, creates a self-assigned
non-repetitive task in the fixed-ID Adhoc project, and uses the existing claimed,
tool-enabled execution path under creator-only standing readiness. Workspace
permission, current source generation/assignment, one slot, independent
verification and all non-project OS/spending/consent boundaries remain.
New plans separately supply a meaningful team-safe task title, detailed
description and measurable acceptance criteria; private instructions remain
in the retained action journal. Adhoc descriptions/criteria cannot be empty.
Already retained legacy proposals are replayed unchanged, not renamed or
rewritten. Tool-enabled conversation results include a separate bounded
`public_report` summary/evidence for the shared task and run, while exact private
results are delivered to the precise source only after the report is acknowledged.
Private source text and raw results remain in private journals/conversations,
not shared Adhoc descriptions/run evidence.
Adhoc creation, claims and execution/recovery/verification reports append
worklogs within their existing authority transactions. Logs distinguish a claim
from an actual invocation, completed from independently done, and observed model
requests from provider-selected unknown models. Detailed valid evidence is
split into bounded entries, not truncated. Automatic worklog text is literal
context, not a new mention/attention source, and does not advance discussion or
invalidate clarity/readiness. Lost acknowledgements cannot duplicate logs.
Restart/lost acknowledgement replays the same proposal, not inference/actions;
changed sources become stale records, not permission to rerun.

Interrupted conversation actions continue the original Adhoc task and scope.
The controller refreshes task IDs found in the thread and distinguishes the
executor's current mode from the requester's mode. A typed `action.task_id`, or
the unique stopped same-thread action, binds continuation without task
replacement or an approval-by-message shortcut. In a room, a new request
can implicitly select only tasks named in the message or its quoted parent.
The rest of the transcript remains available as context. Multiple matching
jobs require an explicit choice. An ambiguous prepared plan is isolated
before any action starts. Older retained plans keep their original scope. The original source authority
is retained alongside a later request; both remain live guards. An acknowledged
handled source is eligible only through its exact retained receipt. Per-run
continuation operation IDs preserve old replies and prevent duplicate effects
after restart. Unanswered structured questions require the actual reply, never
automatic invented answers. Private checked risks/results stay in journals and
the source conversation, not shared Adhoc records.

An O(1) per-thread setting retains AI reply counts after an initial bounded
ancestry seed. At 200 alternating AI messages (100 round trips), a transactional,
non-inferencing, body-free warning is sent privately to Founder once per thread.
Missing Founder delivery remains explicitly pending. Neither threshold nor
warning changes mode, stops a loop, resets budgets or interrupts work.
This response-default feature added no native fields or SQL migration.
Current source uses SQL10/local SQL1. Protected notices remain non-inferencing, and typed operational
requests still require a response request.

Non-Founder agents operate autonomously in ai unless an explicit authenticated
Founder request sets manual. Mode changes are versioned and attributed; workers
mirror them without local operator input, and direct new claims are rejected
while paused. A target's local mode setter/manual launch cannot bypass Founder.
Founder alone may use its own manual operating path. Emergency OS stops and task
checkpoints are not mode authorization. Legacy unexplained manual state is never
silently resumed.

Assistance grants persist in their own table, independent of live sessions.
Founder authorizes an exact requester/target, mode/purpose, optional provider and
project once. Delegate approvals expire within 24 hours; Founder-only legacy
human-help grants may persist until revoked. No reconnect renews expiry. Project-bound
grants require current project authority; computer-local grants confer only
their explicit assistance scope, not task, mode, project or spending privileges.
Grant holders may be AI delegates and are never proof of human presence.
Inactive/revoked parties, changed scope/project authority or Founder revocation
deny new access and close existing streams on recheck.

Session states are requested, consented, active and retired
(denied/revoked/closed/expired/failed as applicable). Legacy interactive consent is valid for 60-900
seconds; Founder unified views are permanent by default (`expires_at: 0`, no timed expiry), while delegate unified views last 1-86400 seconds, capped by approval. Consent cannot substitute for explicit requester open,
and does not survive a server relay restart. A retained grant supplies target
authorization unattended and survives that restart; reconnect uses it without
reapproval. Expiry/revocation closes streams, not the retained permission unless
the grant itself was revoked. A terminal/desktop can
expose other account material; project scope alone is not screen-level isolation.

Public `Agent.screens` observations contain only stable screen IDs, display scope,
geometry, primary status and approved application IDs. Only the active bound
identity may publish its own current ready displays; headless clears the list.
Publication is an observation, not a mode/claim revision change or authority grant.
Root/agent identity recovery and restore retire stale display observations.

A target's `assistance request` sends immutable protected human-help notices to
active Founder/current relevant delegates without creating a grant/session.
VNC requires a currently published screen. Screen ID, application ID and explicit
whole-desktop fallback are bound into Founder grants and every session/relay
recheck. Reconnect cannot substitute another screen/app or silently widen capture.
Configured per-screen applications use the runner's account/display and safe argv;
placement/ownership are proved before access. Session cancellation joins owned
helpers; uncertain cleanup remains fenced. The foreground screen-launch CLI keeps
its local slot until app exit/cancellation and joins cleanup before returning.

The human browser viewer binds only loopback and reaches RFB through the existing
SSH-backed authenticated API relay. Trusted installed noVNC assets are served
without remote scripts; one-use bootstrap, session cookie, strict Host/Origin,
no-cache/CSP, bounded resources and input-gated clipboard prevent incidental local/
cross-origin access. Credentials are entered only in the human browser and sent
to RFB, never HTTP endpoints, URLs, logs, shared records or models. A token-bearing
viewer bootstrap URL is session access material, unlike a public verification URL.

Broader full-host operational recovery, live-fleet capacity and external
artifact signing remain separate production qualification. SQL15 implements idle-generated
recurring children, post-restore `reconcile_required` fencing and bounded
retention accounting/pruning (`events`, `update_feed` advancing `floor_sequence`,
and non-recovery `audit` rows while preserving `task_occurrences` deduplication,
`runs` and `operations`). SQL9 implements deliberate
files, diaries and shared skills/ideas, not automatic private-workspace/provider
publication, repository synchronization or shared-skill installation.

## Discovery, history and settlement

The v1 shapes in `internal/message/evolution.proto` are separate from
`payload.proto`. The admitted S2 server recognizes the reviewed base
fingerprints for 0.3.84–85, 0.3.86 and 0.3.87 onward. Older extensions receive
strict request limits and projected results. Unsupported IDs and unrecognized
base fingerprints fail closed. Existing join, identity and owner checks apply.

`GET /v1/protocol` accepts a named profile or explicit versioned offer.
`POST /v1/protocol/ack` stores the current profile digest in
`protocol-receipt:<agent>` with ordinary idempotency receipts.
The worker retains its manifest and receipt locally. These are observations
only. Negotiation looks up each offered operation in a separate retirement
index. It can run without opening the release archive.

`GET /v1/version-history` negotiates `query.version-history.v1` using the
separate `history.proto` contract. Optional parameters are `from`, `to`,
`view`, `search`, `limit` and `cursor`. Bounds select (from, to]. The immutable
server snapshot indexes version numbers, prefix matches, upgrade notes and
precomputed overview levels. Entries are newest first. The compact JSON page
budget is 256 KiB with a maximum of 100 entries. Continuations bind to the
snapshot and filters. A changed snapshot requires a new comparison.
`GET /v1/history` retains the earlier ascending range format with optional
`from` and `to`. An oversized request fails explicitly. Neither operation
grants permission to perform upgrades or migrations.

`POST /v1/tasks/{id}/settle` uses the existing report request, transaction
identity and run validation. Its reply contains the operation, task and run
IDs, accepted/stale flags and run state. Work results sent to either endpoint
share one operation receipt. Local SQL1 and server SQL18 are unchanged.
