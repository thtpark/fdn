# S2 typed message sessions

Clients call `message.NewSession` on an already admitted connection.
Foundation calls `message.AcceptSession` for join and ordinary traffic.
Both require protocol 2. The server reads the offered Hello, selects an
exact reviewed base (0.3.84/85, 0.3.86, or 0.3.87 onward) and returns its
fingerprint before the Ready exchange. Arbitrary fingerprints are rejected.
The client verifies the exact expected reply. Local IPC and operator-only
maintenance keep the strict simultaneous exchange.

## Discovery and continuity

The independent `history.proto` contract serves bounded pages via
`query.version-history.v1`. Earlier `query.history.v1` requests keep their
ascending, complete range response or fail explicitly if the range is too large.
The frozen bootstrap and receipt types in `evolution.proto` import the base.
`query.protocol` accepts a named profile or explicit list of versioned
operations. A selection is valid only for the offered operation. An unknown
operation remains unavailable. A pre-discovery implementation can reject
the discovery read and continue using its original registered operation IDs.
No mutation is retried or redirected after a denial or uncertain delivery.

Registered v1 operations have independent names and bounded request and
reply fields. Older readers receive a projection of server results. Each
known legacy decoder rejects newer inputs recursively. A new required field
or changed meaning needs a new operation revision and lifecycle entry.
The server keeps lifecycle entries and the original report settlement path
for offline agents. A warning is not an installation or execution grant.

The session has no identity, authentication, operation authorization, discovery
timer, business poller, HTTP path, HTTP server, gRPC or net/rpc implementation.
An adapter must allowlist each `Operation`, bind its exact input/output types,
validate its narrow `Target`/`Query`, and apply current application authority.
Correlation IDs are connection-local and unrelated to durable operation IDs.

## Recovery observations

`recovery.proto` defines a separate offer for
`query.agents.by_id.recovery.v1`, `command.agents.by_id.recovery.v1` and
`command.agents.by_id.recheck.v1`. A client must negotiate all three before
using this extension. Reports carry bounded summaries and optional wake
acknowledgements. A recheck names an exact observation and returns a queued
receipt. No provider replies, credentials, executable instructions or
authorization to repeat effects cross this boundary. Existing heartbeat,
diagnostic and named profile contracts are unchanged.

A second optional offer pairs `command.agents.by_id.recover-work.v1` and
`command.agents.by_id.recovery-status.v1`. `Recovery_Go_OperationRecoveryReport`
appends optional observation-time `mode` (field 4) and `agent_revision`
(field 5) for `recovery-status.v1`, while `command.agents.by_id.recovery.v1`
stays capped at fields 1-3 so original peers exchange byte-identical payloads.
A compatible worker binds each status observation to its reconciled
observation-time mode authority before capturing items; the server rejects
stale or mismatched authority instead of relabeling delayed reports. A
compatible Founder may request one selected action using a reason only.
Original peers continue using their original routes. Unknown action kinds
carry no authority to execute a fallback.

## Upgrade rollout compatibility

The v0.3.90 base contract stays byte-identical so an existing receiver can
reconnect after a Foundation upgrade. The new rollout operations use
`rollout.proto`, which imports the base contract and adds only the rollout
request, status, step and their collection types. The CLI, Founder identity
service and Foundation server must agree on this extension to submit or read a
rollout. The binary operation names are `command.upgrades.rollouts.<sha256>`,
`query.upgrades.rollouts.by_id.<sha256>` and, from 0.3.92,
`command.upgrades.rollouts.by_id.recover.<sha256>`. The suffix is the full lowercase
SHA-256 hex digest of the generated `rollout.proto` file.

The identity proxy and server each require an exact registered operation name
before decoding. A missing or different digest is rejected without changing
the session or attempting an older operation. Workers continue to receive
existing preflight, request, lease and result messages. Those operations keep
their original names, fields and handshake checks.

## Task, provider and responsibility compatibility

Task and project methods also accept the reviewed unsuffixed base profile
and the exact 0.3.95/96 task policy digest. Scoped fields, provider choices,
dependencies and delegation rules remain enforced by the current handlers.
`command.tasks.by_id.settle.v1` uses the original report command and
returns only a receipt. The transaction identity is shared with earlier
report commands, including when a reply was lost before an upgrade.

Pre-discovery catalog calls without a suffix cannot request unverified
Codex choices or read the later model suggestions. Project responsibility
reads and existing result reports have bounded legacy aliases. Definition
writes require a contract that includes scoped tools. All extension digests
from 0.3.98 remain registered. Unrecognized suffixes are denied.

Responsibility handoffs use a separate offer of the four responsibility
operations at revision 2. The original `foundation-1` profile and base
descriptor stay unchanged. Version 1 caps definitions at field 19 and
requests at field 13. Version 2 appends the receipt at field 20 and the
transfer plan at field 14. A client with an older server can still use
ordinary responsibility operations. It rejects a handoff before sending
an unsupported write. A failed write never triggers another attempt
through a different profile.

## API and lifetime

* `Call(ctx, Request)` multiplexes both directions. Calls run concurrently and
  may complete out of order. A non-nil remote error is a redacted `*domain.Fault`
  preserving a recognized code and retryability, never the original message.
  A successful empty result is an explicit protobuf `Result.payload` variant.
* `PublicError(err)` is an explicit exception for an **already-public**
  `domain.Fault` message approved by the calling boundary. It snapshots the
  recognized fault's message/code/retryability, not any surrounding error text.
  Unmarked domain faults and arbitrary backend errors remain redacted. Invalid
  UTF-8, NUL-containing or over-1,024-byte messages remain redacted, not truncated.
  Nil stays nil, and the local error chain is preserved. This opt-in also works
  for terminal `Shutdown` faults; it is not a private-text sanitizer.
* `Ping(ctx)` only exchanges priority ping/pong frames; it never invokes a
  handler. There are no automatic pings.
* `Close()` closes immediately, cancels incoming handler contexts and fails
  pending calls. It is idempotent.
* `Shutdown(err)` gives a small typed terminal fault priority, then closes. A
  responsive peer sees `Denied` rather than EOF for a permission-denied shutdown.
  Delivery cannot be guaranteed over an already broken or nonreading connection.
  It is safe to call from this session's own handler: terminal writing does not
  wait for handlers, and handler-context cancellation happens after that attempt.
* `Done()` closes on termination. `Err()` is nil before termination/shutdown
  begins and retains its first cause.
* The context passed to `NewSession` owns the **whole session**, not just the
  handshake. A caller's `Call`/`Ping` context only owns that operation.

An expired/cancelled call returns promptly locally. Its cancellation is never
sent before its request. Remote cancellation/deadline notification and the
cancelled result do not wait for a business handler to exit. An uncooperative
handler **retains its admission slot until it actually exits**; Go code is not
forcibly terminated. Cancelled, already-written calls remain counted as pending
until their cancellation result arrives or the connection closes.

Calls and pings each have a strictly increasing, direction-local ID sequence.
Skipped IDs are permitted; repeated/decreasing request IDs, unsolicited/duplicate
results and pongs fail closed. A late/duplicate cancel for a previously admitted
call is harmless and idempotent.

## Binary payload contract

`MarshalPayload` / `UnmarshalPayload` use standard protobuf descriptors,
`dynamicpb` and the standard deterministic protobuf binary marshaler. Neither
function JSON-marshals application data. Both generated schemas compile together
and use `payloadschema/fields.json` as their explicit field-number ledger. No
hash, map iteration order, or current Go declaration order assigns runtime
field numbers.

All current domain DTOs and `domain.Page[T]` are supported, including embedded
`Command`, string aliases, nested DTOs, exact signed/unsigned 64-bit integers,
presence-bearing pointers, byte slices, lists, and string-keyed maps. Floats,
interfaces (including `map[string]any`), arrays, functions, channels, unsafe
types, and unregistered structs are rejected even when their values are empty.
A local input overlay can embed one registered DTO and explicitly shadow an
existing JSON-named field with a protobuf-compatible type/pointer. It inherits
the field number, explicit fields win over embedded fields, and no new/protected
fields are admitted this way.

Public transport DTOs are registered in `domain`, not API/configuration/platform
packages: local status/profile/health, message commands with optional expiry,
relay chunks, generation-fenced account operations, and bodyless update hints.
`domain.Page[domain.Update]` and root update lists use the same collection rules.

The deterministic schema rules are:

| Go value | Protobuf node |
| --- | --- |
| string / alias | `String { optional string value = 1; }` |
| bool | `Bool { optional bool value = 1; }` |
| signed integers | `Signed { optional sint64 value = 1; }` |
| unsigned integers | `Unsigned { optional uint64 value = 1; }` |
| bytes / retained `json.RawMessage` snapshot | `Bytes { optional bytes value = 1; }` |
| registered struct | `Go_Name`, message fields with ledger-assigned IDs |
| `domain.Page[T]` | `Page_T { List_T items = 1; String next_cursor = 2; }` |
| list | `List_T { repeated T items = 1; bool present = 2; }` |
| map | `Map_T { repeated Map_T_Entry items = 1; bool present = 2; }` |
| map entry | `optional string key = 1; T value = 2;` |
| pointer in a list/map | `Pointer_T { T value = 1; }` |

Root pointers are dereferenced and nil root pointers are errors. A struct pointer
field uses the child's node directly: missing means nil; a present zero child
means an explicit zero edit. Container/byte nodes preserve nil versus non-nil
empty values, including root `[]domain.Task{}` and an empty `Page.Items`.
Container-node `present=false` forbids items. Map keys are unique and sorted on
encode. Root/nested container instantiations follow the same named templates.
The checked-in contracts materialize all current domain types and their common
root list/map/page forms.

Raw JSON requests/proposals must be strict-decoded into the operation's exact
input DTO **before** marshaling. `json.RawMessage` is only a declared bytes value
for retained snapshots; it is not a whole-request JSON compatibility tunnel.
Existing JSON journal/fingerprint formats are not changed by this package.

Unknown fields are rejected recursively, including server-owned/protected fields
not in the exact request descriptor. Duplicate singular fields/oneof variants,
invalid enum/boolean values, numeric overflow, malformed data and duplicate map
keys are errors. Decode failure does not partially mutate the target.

## Bounds and failure behavior

| Bound | Value |
| --- | --- |
| Request payload | 1 MiB |
| Response/codec payload | 32 MiB |
| Frame | 32 MiB + 16 KiB, unsigned 4-byte big-endian length prefix |
| Handler concurrency | 16 per session, no waiting handler queue |
| Pending calls / pings | 64 / 16 per direction |
| Business writer queue | 16 frames and 64 MiB |
| Reserved control queue | 64 small frames; terminal has a separate slot |
| Metadata | 128-byte operation, 256-byte target, 16 query entries / 8 KiB |
| Query key/value | 64 / 512 bytes |
| Opted-in public fault message | 1,024 UTF-8 bytes; no NUL |
| Payload nesting / collection / wire-field budget | 32 / 4,096 items / 65,536 |
| Schema cache | 1,024 concrete root types per process |
| Handshake / partial-frame reads | 5 seconds; fully idle reads have no timeout |
| Each write / terminal write | 400 / 200 milliseconds |
| Shutdown hard bound | 700 milliseconds |

Local admission/queue saturation returns `Unavailable`, not default data or
success. Incoming saturation returns a typed fault without blocking the reader.
If a response/control cannot be queued, the session attempts a bounded terminal
`Unavailable` fault rather than silently dropping it.

One reader and one bounded writer are independent of handler execution.
Cancellation, faults and ping/pong have reserved priority; after eight control
frames, an available business frame gets a turn. A frame already being written
cannot be preempted; a stalled write closes the session within its write bound.
Large/bulk transfers needing longer writes belong on a separate purpose-bound
stream, not this liveness-sensitive session.

These are per-connection resource bounds. Focused isolated tests do **not**
qualify 1,000 live identities or update p95/p99 fleet SLOs; durable update routing,
adapters, deployment and fleet benchmarking are outside this package.

## Reproduction and tests

From the repository root, with protobuf module **v1.36.12** and **protoc 36.2**:

```sh
go run ./tools/protocol --check
go test -race -count=1 ./internal/message
```

To deliberately add domain fields, run `go run ./tools/protocol --update-fields`
and then `go run ./tools/protocol`. Existing IDs are retained. Removed fields are
reserved and IDs are never recycled. Review the generated contract as a clean
version change. Normal generation/check builds the pinned Go plugin locally in
`tools/protocol/.work`, verifies generated wire code and compiles `payload.proto`,
`rollout.proto`, `task_policy.proto`, `provider_catalog.proto`, `responsibility_tools.proto`,
`evolution.proto` and `history.proto` together. It installs nothing globally and removes its work
directory. When the environment requires project-local scratch space, set
`TMPDIR`/`GOTMPDIR` to an existing, separate project-owned directory before
invoking Go.

The package tests cover every current domain DTO, deterministic schema output,
integer extremes, empty collections, edit presence/shadowing, malformed/protected
fields, duplicate IDs, full-duplex callers, idle ping, blocked-call cancellation,
deadline propagation, error redaction, pending-call failure, typed terminal denial,
exact opted-in public messages, version/schema rejection, handler/pending/queue
admission and stalled writes.
