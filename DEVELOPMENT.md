# Developing Foundation

This is the complete Go development entry point. No legacy checkout, Rust
toolchain, CouchDB server, VM, or container engine is required.

## Read in order

1. [AGENTS.md](AGENTS.md): operating and coding boundaries.
2. [SCHEMA.md](SCHEMA.md): identities, authority, persistence and fencing.
3. [COMMANDS.md](COMMANDS.md): actual CLI/API contracts and input examples.
4. [IMPROVEMENT.md](IMPROVEMENT.md): internal features, tools, hosted Git, builds and releases.
5. [DEPLOYMENT.md](DEPLOYMENT.md): native installation, upgrades and recovery.

## Toolchain and feedback loop

Use Go 1.27 or later. Race tests need the platform race-detector toolchain and C
compiler; release binaries are CGO-free. OpenSSH, `/bin/sh`, and standard native
archive tools support local integration/installer checks. Runtime Node/npm and
provider accounts are not test prerequisites.
Protocol regeneration/static checks also require protoc 36.2; CI installs its
checksum-pinned upstream compiler. The Go plugin is built from the module's
pinned protobuf dependency. Never generate protocol changes or run ad-hoc builds
against live installation/configuration/state paths. Separately admitted
internal build tasks compile only in owned source workspaces under the existing
worker slot, even when that computer also runs an installed Agent.

In 0.3.51, native mailbox/start-lease commands use the same enrolled local
identity authentication without opening runner SQLite. Keep that transport-only
boundary intact while services are stopped for a cold backup. Backup-root
deduplication follows protected canonical-path validation and preserves all
mandatory coverage, including configuration and CA files outside HOME.

Test staging and archive shortages separately, including a loss of space
during the start lease. Exercise real tar exclusions, compressed and
incompressible samples, a failed stream hidden by a process exit, and
buffered errors on close. A fresh successful installation and matching
archive evidence are prerequisites for official worker retention. Test
altered receipts, disabled retention and replay without touching live data.

```sh
go mod download
go test ./...
go run ./tools/protocol --check
mkdir -p bin
go build -o ./bin/ ./cmd/...
bash scripts/test.sh all
```

Install dependencies only after manifest changes or an actual missing-tool
failure. Use the smallest related suite during development, then all independent
suites before a release. Do not build an official GitHub release package locally
or on a deployed computer. Internal task payload compilation is not publication.
Do not run test services against an existing Foundation/state directory.

### Embedded iOS development

The public `mobile` facade and `mobile/capi` bridge build the actual CLI and a
limited foreground identity/service host into the sibling iOS app. The mobile
host has no controller, provider execution, task claims, native receivers or
worker-health publisher. Desktop binaries remain CGO-free; the app-linked
C archive needs CGO, Xcode and its SDKs. There is no `os.Exit`, process-global
HOME change, shell/CLI subprocess or HTTP relay in the mobile dispatch path.

Embedded SSH negotiates host-key algorithms authorized by the configured
endpoint's existing pins, not the library's unrelated default preference.
Reuse the known-host verifier for hostname patterns, hashed entries and
revocation; retain RSA-SHA2 and host-certificate CA handling. The actual
handshake must still verify the selected host key. A transport permission
denial alone is not proof that the enrolled device was revoked.

Cancelling a superseded read-only subscription must not cancel the shared
foreground observer. Reject already-cancelled interests before dispatch,
remove only that request's reply waiter and retain the same stream/binding.
Foreground shutdown still cancels and joins the owned observer. Human publishing
continues to require healthy live observation and authoritative manual mode.

From `../fdn-ui-ios`, `bash scripts/build-app.sh` builds source-bound arm64
iOS device/simulator and macOS-test XCFramework slices, generates the native
project with XcodeGen, and builds an unsigned simulator app. These are development
artifacts, not Foundation release packages or device/distribution qualification.
The Swift app shares the macOS `FoundationCore` DTOs, editors, thread projections,
manual policy, paging and durable exact proposals.
Entity parsing, name resolution and strict `foundation://entity/ID` routes are
shared as well. Both apps resolve visible references through existing read
queries, never message-read mutations or provider calls. Exact message/entry/run
pages work outside loaded list pages. The additive `run` observer query and
`task run RUN` command require compatible Foundation 0.3.36 CLI/server/proxies;
the mobile embedded read allowlist must include it. Preserve structured IDs,
code, unsafe-link rejection and exact write proposals when changing rendering.

Use temporary keys/state, native loopback fixtures, and a dedicated simulator.
Physical phone enrollment, Developer signing, protected-data/network/kill
acceptance and publication require separate authorization/evidence. Never copy
desktop keys or run the desktop `agent-service serve` controller on the phone.

## Running source with an isolated testing identity

For an explicitly authorized internal bootstrap, an already admitted coding
task can invoke `go run ./cmd/agent-cli build run BUILD_ID` from its exact clean
source. It inherits the controller's existing `FDN_WORKER_CONFIG`,
`FDN_WORK_TASK` and `FDN_WORK_RUN`, validates the live claim and uses that
computer's own proxy. This creates no identity, work slot, permission or signed
release. Do not use the development wrappers for this: they deliberately change
HOME and refresh their testing prefix. Independent build acceptance and exact
native installation permits remain mandatory. See [IMPROVEMENT.md](IMPROVEMENT.md)
for role-separated recipes, cross-build opt-in and target-native verification.

No separate manual build/install is needed:

```sh
./scripts/agent-cli.sh --version
./scripts/agent-cli.sh config init
./scripts/agent-identity.sh prepare --name LocalTest --output "$PWD/.local/.foundation/public-request.json"
# After explicit signed registration/profile approval:
./scripts/agent-identity.sh connect --profile "$PWD/.local/.foundation/public-profile.json"
./scripts/agent-identity.sh serve
# Other terminals, while that identity process is running:
./scripts/agent-cli.sh connect
./scripts/agent-service.sh serve
```

Go still compiles: the wrappers use Go's existing build/module caches and
automatically refresh all three development executables in `.local/.foundation/bin`,
then `exec` the selected executable so native signals, stdin, arguments and
exit codes survive. They stamp `VERSION-dev` and the actual commit/dirty source,
not a release identity. They never package a release.

The wrappers set the testing HOME to this checkout's ignored `.local`.
Foundation-owned files are grouped beneath `HOME/.foundation`: `config` holds
the two private configurations, `state` holds runner data, `identity` holds keys,
`run` holds the IPC socket, and `workspaces`, `bin`, and `guidance` hold their
respective managed files. The same layout applies outside development with the
actual HOME; system server paths remain explicit and unchanged.

The wrappers do not set or clear XDG, Codex, GitHub, Cloud SDK, SSH-agent or
credential environment settings. Existing values remain available; otherwise
each tool chooses its own defaults for the selected HOME. Those external tool
directories are not Foundation state and are not moved into `.foundation`.
This is not an OS sandbox or a guarantee of isolated provider authentication:
inherited overrides or OS credential stores may still provide access. Go's
existing build/module caches remain shared.

Existing current-layout identity configuration is not overwritten.
Other locations are neither scanned nor adopted; explicit `--config` paths
remain respected without rewriting defaults. Symlinked or other-user-
writable test directories fail before adoption. Keep `.local` out of Git and
never copy a running production identity into it. Additional Founder computers
use their own fresh signed `device register` enrollment; replacing Founder's
original keys still needs root-local fresh-key recovery. Wrappers do not enroll,
rename agents, reset journals/fences, publish or deploy.
Use these foreground wrappers for development, not installed native service
registration. Native managers continue to bind the actual OS user's HOME.

## Code map and extension seams

| Area | Location | Responsibility |
| --- | --- | --- |
| Entrypoints/commands | `cmd/`, `internal/cli/` | Flags, bounded input, envelopes, private write proposals, native operations |
| Contracts | `internal/domain/` | IDs, DTOs, generations, errors and limits |
| Server authority | `internal/foundation/` | Transactional policy, enrollment, projects, tasks, reports, discussions, messages/sessions |
| Shared files/publications | `internal/foundation/shared_files.go`, `publications.go`, `attachments.go` | Private immutable chunks/grants/receipts, explicit team publication, versioned diaries/skills/ideas and attachment audience checks |
| Persistence | `internal/database/` | Private SQLite, WAL/full sync, migrations and integrity |
| Transport and identity | `internal/api/`, `internal/pki/`, `internal/transport/`, `internal/ingress/`, `internal/device/`, `internal/identityservice/`, `cmd/agent-identity/` | Signed public registration, pinned SSH stdio, peer-UID/mTLS binding, protected identity proxy and owner control |
| Binary message contract | `internal/message/`, `tools/protocol/` | Locked protobuf schema, bounded framing, duplex commands/queries/updates, priority ping/cancel and reproducible generation |
| Worker durability | `internal/local/`, `internal/work/` | Identity binding, knowledge, inventory, workspace authorization, serial controller, journals/outbox |
| Provider/process boundary | `internal/provider/`, `internal/process/` | Capability/auth probes, staged updates, stdin prompts, cancellation and bounded private output |
| Human sessions | `internal/remote/`, `internal/relay/` | Explicit open + consent, expiring relays, native endpoint/viewer control |
| Native deployment | `internal/platform/`, `cmd/agent-identity/`, `internal/distribution/`, `tools/package/`, `scripts/` | Existing-user paired service plan/install/status, user systemd/LaunchAgents, recording lifecycle tests, deterministic packages and trusted installation |
| Embedded guidance | Root guidance package, `.agents/skills/`, root Markdown | Same versioned knowledge in source, binaries, packages, prompts and worker homes |

Keep policy in the server's transactions, not just friendly CLI validation.
Use the existing `process.Runner`, provider executor, recording native adapters,
and real loopback fixtures for boundary tests. Do not introduce a generic plugin,
queue, broker, configuration framework or second database merely in anticipation
of a future need.

## Making a behavior change

Internal improvement/delivery uses [IMPROVEMENT.md](IMPROVEMENT.md),
`internal/gitrepo`, `internal/software` and the Foundation delivery tables.
Keep Go-only bounded bundle parsing, original source fingerprints, ref CAS,
explicit registry custody and private root/native capabilities together.
The four executable ZIP format and official merged-release/acceptance guards
remain unchanged; source archive/Git bundle/manifest are companion assets.
Internal builds use approved recipes under existing work, not fabricated
Actions events or compilation by an updater.

Test new/existing tools, task-first self-healing/self-improvement/incident
intake, delegate triage/readiness and priority ordering without maintenance
limits, exact Git source/integration, build output shapes, signing,
adoption/consumer compatibility, server-first rollout, backup/uncertain replay
and unchanged modes/identities. Typed DTO changes require current native ledger
generation. Server SQL18 is ordered after immutable SQL17. Local SQL1 and
API/native versions remain separate.

Provider/model defaults use the existing agent JSON record and independent
preference revisions/receipts, not the authority revision or a new SQL schema.
Wire Founder CLI/native/proxy/mobile controls, per-invocation selection and
pre-onboarding requested-auth checks together. Task preferences override agent
defaults; unavailable models delegate to the same provider before invocation,
without replaying uncertain inference or changing pinned journals. Read-only
Provider catalogs need bounded framing/pagination and joined cancellation.
App model choices use only fresh authenticated observations from the chosen
enrolled computer. Default writes permit Founder or self, preserve task pins
and authority, and retain exact catalog/preference proposals after uncertainty.
Antigravity uses the official standalone CLI/ACP, fixed empty-tool text and
documented coding-tool profiles, never an IDE launcher or credential extraction.
Test raw permission requests, client/MCP/tool denial, exact session/model output,
independent release digests, safe extraction and retained native activation.
Adhoc action plans separate public title/scope/criteria and public reports from
private instructions/results. Lifecycle worklogs commit with the corresponding
task/run mutation and preserve full bounded evidence without advancing discussion.
Block self-message sends transactionally and in shared/native app composers;
do not erase history or turn protected server controls into ordinary messages.

Native capacity discovery uses `internal/local/system_capabilities.go` and the
existing private inventory. Onboarding receives that snapshot and its original
observations; computer reporting projects the same static OS/CPU/total-resource
facts through `internal/local/environment*.go`,
`internal/foundation/environments.go`, the worker heartbeat loop and the
foreground mobile lifecycle. Refresh only live memory/storage usage, runtime
version and version-only executable observations during publication. Embedded
initialization skips desktop tool/network discovery and all subprocesses.
Legacy enrichment re-reads inventory transactionally and preserves its ID,
timestamp, observations, unknown counts and exact historical initial-review
hash. Metadata is outside that hash; explicit `inventory refresh` recaptures the
capacity and creates a new review basis. Live usage exceeding retained totals
requires an explicit refresh, never a silent clamp or automatic review reset.
Keep private observations/paths out of the safe projection. Source/installed
and running binary versions must not be conflated.
`internal/foundation/announcements.go` reuses the existing private message table
and exact receipts; announcement requests use existing autonomous Adhoc action
admission. Test raw Founder/delegate scope, recipient/epoch changes, revocation,
lost acknowledgements, and the destructive/spending/native-upgrade boundaries.

1. State the exact contract and failure/recovery cases. Find the existing helper
   and tests before adding logic.
2. Add/update DTOs and narrow validation; reject unknown JSON fields and invalid
   input explicitly. Do not accept protected fields in ordinary edits.
3. Apply server policy and durable state changes in the existing transaction.
   Retain immutable operation fingerprints and bounded receipts.
4. Wire CLI, API/client, controller/manual path, native packaging, and related
   docs/skills as applicable. A supported command must be in executable help and
   the complete [command reference](COMMANDS.md).
5. Add exact authorization, version/race, replay and privacy regressions. Failure
   must remain observable; never replace it with an empty list/default success.
6. Verify the smallest suite, then all required suites. Record what was actually
   exercised and what remains unqualified.

Interactive cleanup is target-owned and autonomous before operator escalation.
Keep native ownership records generation-bound and private, validate kernel
process start identity/UID/group before signals, and retry only the same owned
resources with bounded cleanup and backoff. Commit cleanup proof and retirement
against exact fence fingerprints with durable receipts. Never recover by
guessing a PID, adopting a socket, rewriting legacy evidence or replaying
inference/login. Preserve Founder pause and every independent work fence.

The controller owns execution/verification admission and reports. A provider
adapter supplies structured observations/results; it does not receive authority
to accept its own work or start another AI worker. Independent delegated review
uses the same durable coding journal/claim/report/outbox path, its own local
provider/workspace, and current server-bound result/discussion/project fences.
New scenarios should extend deterministic test-provider plans and isolated Git/
Git-host fixtures rather than add task-title, provider or repository branches
to production policy. All providers must prove non-prompting local
approval behavior before enabling coding; text calls must remain tool-disabled.

Task reconciliation is a separate tool-enabled `recovery` run, not a text retry
or a replay of the interrupted execution. Native joined-process journals,
unchanged readiness/source/workspace/provider and the original failure budget
are required before admission. Concrete `reconciled` evidence can retire only
that execution's unsafe-retry fence; it cannot complete or verify the task.
One automatic reconciliation per interrupted run and three per specification
bound model calls. Current project authority may authorize one exact corrective
`recovery-review` for a settled inadequate recovery, retaining every prior run
and spent count. An exact claim that never invoked a provider releases
only its unused reservation. Unknown cleanup/effects and exhausted budgets
stay fenced. Test handled-source continuation, thread-only task resolution,
requester/executor mode separation, lost acknowledgements and real retained
file outputs. This contract does not provide an OS read-only sandbox or prove
exactly-once external effects.

The recovery context supplies controller-verified inspection admission, joined
cleanup, remaining failure budget and the exact paired CLI. Zero retries with
zero failures is not exhaustion. `work recovery-inspect` records private,
invocation-bound file hashes, directory observations and explicit failures;
`expected_absent` verifies fresh output destinations without treating missing
inputs as success. Reconciled files/absent outputs are rechecked before reporting.
Providers return its `inspection_id` and either checked reconciliation or an
observed structured blocker. Metadata-only refusals, foreign receipts and changed
inputs remain failed/fenced with the rejected reply retained. Preparation's
tool-disabled sandbox is not a restriction on later admitted coding. This uses
existing task-change/report wire types, not a new native schema or SQL migration.

Routine certificate renewal validates the new native connection before publishing
it. Blocking `query.updates`/`query.events` reads move to that replacement with
their exact original cursor/query while the local caller stays subscribed.
Only cancellation caused by that normal retirement permits a read reissue, and
the owner generation and uninterrupted owner lifetime must still match. Return
the actual server response, never a manufactured empty page. Other admitted
calls drain on the retired transport; never replay a mutation or inference.
Expiry without a validated successor, owner loss, revocation, caller cancellation
and unexpected transport failure still terminate affected calls.

A claimed execution, verification or recovery that has already started may
survive a temporary transport outage. Keep the invocation limits and local
mode and workspace checks. Invalidate revoked work and recheck ownership,
project authority and approval on reconnect even if the cursor is unchanged.
Save the exact result before network accounting. A stale report cannot
complete a newer task, and a lost acknowledgement must not repeat inference.
Other authority subscriptions fail closed. Settled, unapplied tool-disabled
failures use atomic source-scoped `text-failed` journals and a maximum of
three transient attempts with retained 5/10-second backoff. Do not treat
unproved cleanup, old uncertainty, applied decisions or coding execution as
safe text retries. Test unrelated file/message catch-up after pause and
preserve original evidence and exhausted budgets across restart.

Coding invocations retain the exact loaded worker configuration through the
local `FDN_WORKER_CONFIG` tool environment. Never inherit another binding,
export it to text-only calls, embed it in model prompts/argv/public DTOs, move
state to a default layout, or use it as identity/project authority. Worker CLI
explicit flags take precedence; Foundation server commands ignore the variable.
The native-child e2e test must execute the real CLI against an explicit-path
fixture, not substitute a direct in-process API call for that boundary.
Managed Codex exec uses capability-checked `--json` events and its exact
`--output-last-message` file. Keep stdout/stderr/final-reply bounds unchanged;
real overflow remains an explicit failure, never successful truncation.
Copilot uses capability-checked `--output-format json`, not human `--silent`
text: native presentation can wrap JSON string contents even with Markdown
rendering disabled. Select only the last complete root `assistant.message`,
followed by the terminal `result` with explicit zero `exitCode`. Reasoning-boundary
chunks share `apiCallId`, not `messageId`; validate their order but do not
concatenate separate messages or select subagent output.
Ignore metadata/deltas/tool output as reply candidates, reject failed or
incomplete streams, and retain the normal strict reply-schema/phase validation.
Never repair wrapped text, accept an earlier message after an incomplete final
message, rewrite a retained reply, or retry a fenced source merely after upgrade.

### Founder desktop onboarding

Founder desktop onboarding is implemented by `internal/cli/agent_add.go`,
reusing the published release catalog, signed registration and paired existing-
user services. Direct SSH remains the default; explicit `--via-foundation`
uses the Founder-only `relay.agent-add.open` native capability, not sshd forwarding.
Its raw `agent add-relay OP` ProxyCommand is bound to the original Founder's
unfinished exact target/route journal and keeps operator SSH/passwords in the
protected human PTY. Keep the local proxy's ticket on its admitted owner
transport across renewal and close it on disconnect. The typed payload changes
the locked fingerprint and needs compatible programs, not a new identity owner,
SQL migration or API/schema/native version number. Test uncertain
native-stage fences and actual native service status, not merely downloaded
files or accepted registration. Exercise actual OpenSSH through the raw helper,
including worker host-key rejection and literal percent/quote-bearing local paths.
The macOS wrapper's protected terminal/browser
must remain separate from captured JSON processes and durable non-secret
proposals. Do not start a live installation or login during local development.

### Saved diagnostics and bounded Founder controls

The shared Swift diagnostics view shows complete safe per-agent health,
stale/offline/missing state, separate clocks, provider observations and component
problems. Persist safe snapshots only in original connection/identity/device/
generation-scoped private app storage. Cache reads never grant authority.
Wire protected refresh/repair/reset/restart through the existing exact proposal
path in both apps and the narrow in-memory mobile dispatch; Founder controls
work in AI or manual mode, ordinary publication does not gain that exemption.
Recovery re-reads the exact unexpired diagnostic with monotonic request timing.
Queued/unknown submissions remain explicit and reuse their original operation.

Durable public connection profiles retain canonical `provisioned` or `active`
state; neither is proof of current runtime authority. Native restart reads that
retained identity/generation without rewriting it and still requires the fresh
server-signed active-target permit/nonce lease plus post-start identity checks.
Retired/unsupported profiles remain denied.

Native restart is a separate 0.3.41 policy-bound operation. Its Foundation root
receiver uses administrator-pinned worker helper routes independently of dead
target identity services. Retain exact signatures, device/target generations,
nonce lease, native start/result receipts, slot/join proof and original outbox.
Never route it through ordinary worker report ingress or make reset/repair a
service restart. Only unchanged verified temporary pauses may restore prior AI;
newer/manual intent and pending work/report/session fences win. Add typed locked
payloads without rewriting shipped SQL, and require compatible supervisors.

Worker health piggybacks version 1 on the existing heartbeat; it does not grant
mode/work/retry/recovery authority or require a new SQLite migration. Keep phase
transition sequence, fresh snapshot time, loop liveness and real work progress
separate; repeated idle steps must not advance progress. Include effective
provider/model versus configured reply preference and timestamped actual auth
observations, not a sign-in command's exit status. Project delegates receive
scoped server-created health messages, not general access to another agent or
unrelated private message diagnostics. Redact private journals/raw errors/paths.

Test the oldest pending reply across idle, blocked, busy and restart
boundaries. Repeated observations must yield a single urgent alert for
that delivery. Check exact disposition for both room and direct requests,
concurrent service incidents, distinct new work and protected controls.
Verify that ordinary task holds allow independent work and that the
scheduler skips exhausted recovery calls before fetching their context.

Focused CLI regressions cover typed bodyless GET routes, strict arity, existing
enrollment and error envelopes, unknown/stale observations without a healthy
fallback, offline help and command discovery. Run them with embedded guidance
contracts using `go test -race -count=1 . ./internal/cli`. Server/watchdog and
worker semantics need their owning package tests; CLI fixtures do not prove
live Agent1 recovery, external outage detection, provider auth or deployment.

Keep `agent diagnose AGENT` as bodyless cached GET; only explicit `--refresh`
submits a durable Founder-only operation through the existing CLI proposal path.
`agent repair AGENT --input FILE` binds exact session/fresh fence SHA256, not a
remote stopped-process assertion. Both use `agent operation REQUEST_ID` for
safe eventual state/results. Queued/checking/offline/expired is not fresh success.
The operation's fixed 900-second server-clock lifespan is separate from
authentication and session lifetimes. Keep dynamic `server_observed_at` outside
immutable fingerprints, and the retained conservative server-time result
`captured_at` separate from skewable target inspection/provider/health UTC
observations. Derive the bound from a fresh server response and monotonic
request-start/round-trip timing, not target wall time. Source changes do not
imply deployment or a version bump.

The independent non-inference worker control loop must remain responsive while
paused/fenced/busy without overwriting in-flight health/phase. Recovery is exact
terminal-session, current-generation/current-fence and existing native
`CleanupProven` only, under `work.lock` with atomic mutation/receipt replay.
Legacy/unproven fences require an operator, not force, process-name/PID absence,
evidence erasure or a guessed native restart. A recovered fence does not change
mode/approval/spending/retry authority or promise Agent1 resumed. Test strict
input/flags, immutable replay, protected control/result privacy, real Unix-proxy
method/depth/query/header boundaries and embedded help/guidance. Keep raw output,
errors, credentials, process arguments and workspace paths out of safe results.

## Release preparation and review

Read `release-policy.json` in the actual checkout. It contains separate
author and reviewer checklists. A coding run receives a bounded copy from
the selected workspace. For a nested or later-cloned repository inspect the
target directly. Treat the policy as reference data. Do not execute its text.

1. Compare against the previous published release. Change VERSION and all
   affected build recipes together. Write the journal entry as `unreleased`
   during development. Describe the change in `summary` and the reason in
   `rationale`. Record `compatibility` as `compatible`, `deprecating`, `breaking`
   or `mixed`. For the latter three, supply actionable `migrations`. Include the
   exact old and replacement operations when announcing or retiring a feature.
   Add the matching [client assessment](#client-compatibility-assessments)
   and [reliability assessment](#reliability-assessments).
   Compare the declared consumers and capabilities against the actual diff.
   Revisit prior gaps and report those that still need implementation.
2. Before a release PR, mark the final record `prepared`. Run
   `go run ./tools/history --release`, commit the generated files and run
   `go run ./tools/history --check --release --notes`. This prints the
   release notes from the reviewed record and client assessment. The source
   status means the candidate is prepared. It never claims an upload succeeded.
3. Use `agent-cli release check --root . --product foundation`. With a previous
   CLI use `go run ./cmd/agent-cli release check --root . --product foundation`.
   Run the static and unit suites and historical clients below. Check every
   required fault test result on this revision. Review the actual diff,
   warnings, migration instructions and checks. Verify each client claim
   against the cited source, version or test. Passing a structural check
   does not establish the accuracy of the notes or grant any release authority.
4. Only after the required release PR acceptance and merge, the workflow
   rechecks all native and source jobs and generates the GitHub release notes.
   After the draft goes live, confirmation reads the actual non-draft release,
   publication time and resolved tag commit. A matching release produces the
   `publication-receipt` workflow artifact and job summary. If confirmation
   fails, check for an existing public release before any retry. Reconcile
   the receipt separately. Never recreate a release to repair a receipt.

### Other products

The version 1 policy is an optional UTF-8 JSON file of at most 8 KiB.
For example, this repository-independent declaration describes a single product.

```json
{
  "schema": 1,
  "products": [{
    "id": "inventory",
    "version_file": "VERSION",
    "history_file": "docs/releases.jsonl",
    "require_compatibility": true,
    "client_compatibility": {
      "directory": "reviews/inventory",
      "clients": ["counter", "scanner", "catalog"]
    },
    "requirements": [
      {"role": "author", "text": "Explain any inventory import changes."},
      {"role": "reviewer", "text": "Test an import from the preceding release."}
    ]
  }]
}
```

The history file ends with a single JSON line for the matching build version,
for example `{"version":"1.2.0","status":"prepared","summary":"Accept supplier IDs in imports.","rationale":"Warehouses can reconcile duplicated SKUs.","compatibility":"compatible"}`.
Require explicit compatibility and rationale by setting
`require_compatibility`. A policy can declare distinct `recipes` arrays of
tracked build recipe paths for different products. Every platform submitted
for one promotion must resolve to the same policy product. One product with
no recipe list covers the repository. Use ordinary relative paths, regular
files and unique product IDs. Keep private data out of checklists.

### Client compatibility assessments

Each product chooses the consumers that matter to it. Foundation requires this
assessment in its own release policy. Other products can opt in by adding
`client_compatibility` to the product as in the inventory example above.

Commit one JSON file per candidate in that directory, named
`<version>.json`. For this example, `reviews/inventory/1.2.0.json` contains
the following evidence.

```json
{
  "product": "inventory",
  "version": "1.2.0",
  "changes": [{
    "id": "supplier-ids",
    "summary": "Accept supplier identifiers when importing products.",
    "clients": [
      {"client": "counter", "status": "supported", "evidence": "Counter 4.0 passed the supplier import fixture."},
      {"client": "scanner", "status": "excluded", "evidence": "The scanner only reads existing barcodes."},
      {"client": "catalog", "status": "gap", "evidence": "Catalog 2.1 discards supplier identifiers.", "next_step": "Preserve supplier IDs in the catalog importer and rerun the fixture."}
    ]
  }]
}
```

Each change must cover the declared list exactly once. `supported` cites
evidence, including whether support was tested, published or only observed
in source. `excluded` explains why this client is intentionally out of scope.
`gap` records missing support and requires a concrete `next_step`. These
outcomes are separate from protocol compatibility. A client may still
connect successfully while missing a new capability. Documented gaps are
visible to reviewers and do not automatically determine release approval.

Use 1–32 client IDs and 1–64 changes. Client and change IDs use the product
ID syntax and must be unique ignoring case. Client references match exact
spelling. Keep the file within 64 KiB, each description on one line within
1,024 bytes, and paths within 240 bytes with at most 80 bytes per component
including the filename extension. Use separate directories per product.
The checker reads only the current version's file alongside the history
record, including when verifying the pinned repository bundle. The assessment
stays outside the immutable history and the embedded client archive.

Existing products without a client list retain their previous checks.
Older checkers reject unfamiliar policy fields. Upgrade the checking and
signing tools before adopting the field, or use the current checkout's
checker during release preparation. Never remove requirements to pass an
older check.

### Reliability assessments

Foundation requires one contract for every change in the candidate's client
assessment, including client gaps and read-only capabilities. Compare both
inventories to the actual diff. A checker cannot discover omitted capabilities
or tell whether a fault test exercises the described failure.

Other products with `client_compatibility` can opt in by adding
`"reliability":{"schema":1,"directory":"reviews/resilience"}` to their
product. Use a separate directory per product and assessment. For the
inventory example, commit `reviews/resilience/1.2.0.json` alongside the
client assessment. A contract might look like this.

```json
{
  "schema": 1,
  "product": "inventory",
  "version": "1.2.0",
  "changes": [{
    "id": "supplier-ids",
    "interruption": "The supplier row can commit before the importer receives a receipt.",
    "replay": "Reuse the import key and reject a different payload under that key.",
    "recovery": "Read the original receipt before retrying the import.",
    "scope_release": "Hold only this row until reconciliation. Other suppliers can proceed.",
    "upgrade": "Continue reading historical entries without supplier IDs.",
    "failure_tests": [{
      "source": "checks/import.spec",
      "case": "lost_receipt",
      "fault": "Drop the receipt after the row commits.",
      "expected": "The retry returns the original receipt and only one row exists."
    }]
  }]
}
```

Match every client change ID exactly once. Explain partial effects, which
retries are safe or forbidden, how to reconcile uncertainty, what can resume
and when, and how older versions or saved work behave. For pure reads,
explain what happens to partial output and any resources held. Cite 1–8
automated fault tests per change and name the observable assertion for each.
Keep descriptions distinct within each contract, on one line and at most
1,024 bytes. The assessment has a 64 KiB limit and can reference up to 64
regular UTF-8 source files of 256 KiB each. Test case IDs use product ID
syntax. Cite a case identifier present in the referenced source.

The CLI and hosted promotion checker validate the selected version's data
and source references offline. Neither executes test references or accepts
a declared success flag. Products supply their own trusted acceptance
checks. Keep old evidence with the reviewed source for that release.
Existing policies without `reliability` keep their previous checks. Upgrade
strict readers before adoption.

For Foundation, use `releases/reliability/<version>.json` and cite top-level
unit tests that run on both supported CI platforms. Run
`bash scripts/test.sh unit` on the reviewed revision. The unit suite pipes
fresh test events to `go run ./tools/history --check --test-events`. The
verifier matches the declared function, package and case, requires a run
followed by a pass, and rejects missing, skipped, duplicate or failing cases.
A skipped subtest under a required case also fails the check. The normal
suite exit status remains mandatory. Check the injected fault and assertion
in source and review passing acceptance results before release.

## Schema and compatibility changes

Every release appends a single JSON record to
`internal/history/archive/releases.jsonl` in increasing version order. Include
`version`, `status`, a concise `summary` of what changed and why, and
`migrations` for any behavior that requires upgrade guidance. Record decisions,
experiments and lessons in the release where they changed the product. Omit
private instance data. Preserve gaps and unpublished milestones. A pending
`unreleased` record can be finalized in place at the same version. Correct
older records by appending an explanation to a subsequent release.

Run `go run ./tools/history` after editing the journal, VERSION or deprecations.
Commit the generated server chapters, recent client bundle and compact
retirement index together. Larger timelines automatically generate multiple
overview levels. Supply reviewed summaries in `tools/history/main.go` for
important intervals. The generator uses representative release text for other
spans. Run `go run ./tools/history --check` to verify the generated files.
PR checks compare the journal with the target branch and packaging checks the
exact release commit. Only `fdn-service` should link the full archive.

The original source timeline is based on VERSION changes, v* tags, the
0.3.24 investigation in e9ddc49 and the 0.3.48 through 0.3.52 pilot notes
in debce54. No source identifies 0.3.37. Tags alone establish no artifact
availability. Keep source milestones separate from published versions.

New applications use the same timeline, the immutable discovery profile
and independent operation versions. Document incompatible behavior, its successor and the migration
in `internal/evolution` before removing it in the following release.
Keep retired notices available to returning clients. Preserve the bootstrap,
the authentication boundary and result settlement independently of task
features. Add a new schema file and operation for incompatible payloads.

Run `bash scripts/test-historical-clients.sh` after the static suite with
complete Git history. This CI check runs pinned previous native clients
against an authenticated in-memory server, including stale revisions,
report rejection, exact replay and newer task metadata. Add the outgoing
release to the matrix when its contract changes. Keep the old probes.
A successful fixture does not certify a deployed network or an Apple device.


Founder-only runtime reset reuses protected agent operations and the existing
reason-only wire envelope. Keep current key generations/expiry, joined owned
work and session cancellation, one-slot admission, exact replay and retained
uncertainty. A reset must not erase journals/outbox, retry authority, identities,
provider sign-in or mode. An interrupted reset must not cancel newer work on
restart. Test Founder self-reset and denial through raw API/Unix proxy as well
as the CLI; it is not an OS-service restart or a force-clear capability.
Recognized terminal legacy tmux endpoints require actual bounded native cleanup,
not a blanket missing-journal refusal. Preserve exact socket/inode evidence,
kernel peer/start/group and pane-parent checks, independent kernel endpoint
absence, private generation-bound proof and atomic matching-fence retirement.
Ordinary automatic recovery and exact repair retain their existing restrictions.
Test a real orphan Unix socket through the compiled reset command and assert
the fence is inactive, the original inode preserved and replay leaves newer
resources untouched. An `operator-required` result is not a successful reset.

Server, local-worker and guidance formats have separate responsibilities.
`PRAGMA user_version` tracks each SQLite schema. The current API/schema contract
version is **2**; native message protocol is **2**, server SQLite migration is
**18**, local SQLite remains **1**, and the locked payload schema is verified
with `go run ./tools/protocol --check`. Existing SQL5 is the server-state floor;
SQL5 databases upgrade transactionally, while a SQL5 binary cannot open a SQL6
database and a SQL6 binary cannot open SQL7. SQL6 adds notes, SQL7 adds Founder
device bindings and independent live Founder owner generations, and SQL8 adds
observer/history indexes; SQL9 appends shared publications/private files while
preserving all business records and shipped SQL1-SQL8. SQL10 adds a pinned
filesystem content store and durable exact-UID ACL reconciliation; SQL11 adds
private unified-sharing selection; SQL12 adds internal software/Git/builds;
SQL13 adds Messenger rooms; SQL14 adds credit usage ledgers; SQL15 adds
recurring `task_occurrences` and retention indexes. SQL16 adds responsibilities
and deduplicated task links. SQL17 indexes target preflights, maintenance
reservations, executing upgrades, active Founders and unleased permit hashes.
Preserve SQL16 state and exercise both fresh and migrated databases.
SQL16 binaries cannot open SQL17. SQL18 indexes task dependencies and
outcome owners. Exercise SQL17 restart and upgrade, graph races, re-review
after withdrawal, escalation deduplication and task contract negotiation.
SQL17 binaries cannot open SQL18.
Run the responsibility suites across store, native message, worker, CLI
and client layers. Use simulated providers and local reader fixtures.
Test optional integrations separately with recorded or synthetic metadata.
No live API or inference account is required.

For a `tools` responsibility, keep the controller in charge of observations.
Only the selection turn may return `read_tools`. Tool results are untrusted
input to a separate text review. Preserve provider isolation, exact owner
and project bindings, the single work slot and journal replay. Test both
single-reader and model-selected checks with local fixtures. Check grant
revocation, failed and unchanged reads, new findings, and lost report
acknowledgements. Exercise [`items-v1`](COMMANDS.md#optional-itemized-results)
with empty, reordered, malformed, duplicate and oversized lists. Cover mixed
selections, plain JSON compatibility, item-specific deduplication and stale
or missing proofs. Change the reported item set between inspection creation
and claim to exercise the receipt check. Keep service-specific ranking
and actions out of the inspection path. Regenerate the responsibility
operation schema with `go run ./tools/protocol` and verify the frozen
session contract.
SQL9 migration/backup rehydration must verify durable bytes before BLOB retirement.
Snapshots hold the process-shared writer lock and re-embed verified file bytes
only in an isolated archive DB, preserving manifest2 recovery/quarantine.
Read [SCHEMA.md](SCHEMA.md) before changing either database.

SQL11 appends private unified-sharing selection/inventory without rewriting
SQL1-SQL10. Logical views are outside execution admission; input child leases
retain `work.lock` and exact native cleanup proof. Test live viewing during an
actual blocked invocation, same-session resource switching, fixed 24-hour
approval/revocation, protected UI and target-acknowledged input. Native RFB must
filter both directions at the target, force shared connections, keep backend
credentials local and reject unsupported/encrypted encodings rather than trust
viewer flags. Execution mirrors stream bounded private stdout/stderr without
changing provider stdin/non-prompting batch behavior. Do not adopt unmanaged
terminals or treat skipped real-tmux tests as native qualification.
Native tmux startup must verify the exact `foundation` session after recording
its owned server, before another viewer can attach. Server discovery alone is
not session readiness. Startup uses a three-second context, bounded by any
earlier caller deadline, including the native readiness queries. Unready
deadlines, nonzero client exits and unexpected query failures are explicit errors,
with exact ownership retained for cleanup.

- Add ordered, idempotence-tested migrations; do not rewrite a shipped migration.
- File content/version identities and aligned chunks are immutable. Keep staged
  recovery, exact size/hash finalization, private grants and unique verified
  receipt/notification/deletion atomic. Test raw private access without Founder
  bypass, explicit publication before shared attachments, revocation, corrupted/
  interrupted downloads, local path safety and both sides of 10,485,760 bytes
  on the single storage path. Private source/cache/proposals stay local.
  Native app uploads retain exact pending chunk operations and bounded receipt
  journals; file/version IDs must stay distinct for generic UI paging.
  Inline media uses local verified thumbnails/native players, not HTTP viewers,
  executable HTML or automatic third-party fetching. Keep local knowledge and
  note invocation snapshots independent. SQLite backups include file rows;
  refuse unrestorable sources rather than bypass the current entry limit.
- Scoped Markdown notes live in SQL6, separate from private local knowledge.
  Keep company/project/self snapshots atomic, editing authority transactional
  and project-assignment-bounded, and every new text/coding invocation wired to
  the same refresh path. Edits must not cancel pinned calls, alter approval/
  project epochs or reset recovery/retry fences. Preserve references as text;
  never implicitly fetch files, websites, repositories or private knowledge.
- Reject databases newer than the binary rather than resetting them. Restore
  requires manifest schema 2 and a supported SQL5-or-newer server database,
  and quarantines all restored identity/owner/key epochs before publication.
  Test root-private enrolled-Founder recovery preserving ID/history, regular
  fresh-key reapproval, retired credential denial and unchanged mode/work fences.
- Test migration of representative prior state, unknown/future versions, crash
  recovery and reopen/integrity. Preserve existing identities, operation IDs,
  generations, private bindings, knowledge, journals and outbox.
- Do not assume binary rollback can read an upgraded schema. Define and verify
  a compatibility/restore path before deployment.
- Version an incompatible API/DTO and document upgrade order. Do not add a hidden
  success-shaped fallback for an older client. Existing server SQL below 5 is
  rejected unchanged; immutable shipped statements still initialize an empty
  database. Registration creates a new signed identity; recovery retains an
  enrolled identity. Preserve worker SQLite1, knowledge, journals, outbox and bindings.
- Keep long-term keys in private state owned by the existing installing user,
  never provider prompts or shared output. The runner and identity process use
  the same UID/HOME; no new local account/group or UID-based key compartment is
  required. Test current-user defaults independently of the enrolled agent name,
  unchanged HOME permissions, private 0700/0600 IPC, user native-manager calls
  without sudo/runuser and strict current single-user option decoding.
  Validate Foundation ingress peer UID against certificate instance/agent/key/
  owner generations and recheck the fence inside authoritative transactions.
  New SSH account names use the shared agent-name normalization; existing
  reserved names/UIDs never change. The server supplies the approved username
  to the root helper, which rejects changed names and unmanaged account adoption.
  Resolve literal name mentions transactionally into stable recipient IDs;
  retain original bodies, exact-replay recipients and body-generation receipts.
  The root provisioner is a fixed local account operation surface, not a root
  command runner; the forced SSH gateway selects only API or join stdio.
  Root provision/disable RPCs carry positive identity key generation, retained
  with per-account inventory/tombstones. Test stale/same-generation-key-change
  rejection before OS commands, exact retries, disable-before-provision, fresh
  higher-generation UID/name retention and current registry/returned/post-bind
  tuple checks; do not add a generation override CLI or reset root inventory.
- Duplicate-owner tests must prove different live non-Founder owner keys and a
  fresh incumbent authenticated binary ping before the whole-identity ban.
  Same-key reconnect, dead owner, CLI traffic and unproved attempts must not
  ban. Founder permits independent device keys and multiple live owner sessions,
  with device-bound proofs/certificates, scoped revocation and one shared work
  slot. Test renewal/closure isolation, original-computer revocation, per-device
  account generations, SQL6 preservation and all-device recovery/quarantine.
  Recovery rotates keys/generations explicitly and cannot revive old
  certificates or work authority. Software/RAM cloning and sequential use
  remain possible; optional future native hardware signing is not implemented.

## Documentation and skills are runtime assets

Root Markdown and `.agents/skills/*/SKILL.md` are canonical, not copies generated
from a second repository. The embedded catalog records source/version and file
hashes. Every native archive and Debian role package includes the same guide.

Use `agent-cli guide list/show/install` without network or enrollment. Worker
initialization/startup installs a managed guide in the actual account's HOME and
links the skills into both `.agents/skills` and `.copilot/skills`. Existing home
instructions and unrelated skills must survive. The shared manual/daemon prompt
explicitly includes bounded operating guidance because provider discovery is
not assumed when custom instructions/tools are disabled.

When changing guidance, test frontmatter, links, command coverage, private-home
preservation, immutable guide verification, release contents and prompt delivery.
Do not put a real token, private path, cloud key, deployment inventory, provider
transcript or user-specific authorization into shipped documentation.

## Pull requests and release evidence

Never push directly to `release`, including force pushes or refspecs such as
`HEAD:release`. Every change to that branch must go through an authorized pull
request, with all required checks passing before merge. Do not bypass this
workflow through an administrator override.

PRs into `main` or `release` run separate static, unit, integration,
native-binary end-to-end and stress jobs; Linux/macOS runs qualify their own
sources. Release PRs must pass this acceptance before merge; packaging is not
a substitute for those checks. Check names distinguish the target branch, and
the acceptance run identifies the initiating PR, target branch and exact head;
a successful same-head sibling PR cannot authorize publication. Packaging runs only
for merged PRs into `release`, on the exact merge commit. Version changes must
produce new immutable releases.

Both unit jobs exercise the 1,000-worker lifecycle at normal speed and the
100-worker case under race detection. The stress job repeats all 1,000 workers
under race detection with a separate deadline. These tests simulate native
receipts and measure server work. They do not time real backup or installation.

The release jobs build all four binaries (`agent-cli`, `agent-service`,
`agent-identity`, `fdn-service`) twice, compare hashes, create native archives
and Linux Debian role packages, verify Debian executable/guide extraction and
include notices, guidance and checksums. The worker Debian payload includes
`agent-identity` alongside its runner/CLI; archive installer validation and
activation must require/link all four binaries. The operator independently obtains the manifest digest
from the trusted Actions result before deployment. Packages are unsigned and
unattested unless that policy is explicitly changed and implemented.

After every native target succeeds, the guarded publication job downloads
only that run's artifacts, verifies the exact source/version/checksums and
pre-merge release acceptance, then creates immutable `vVERSION` GitHub release
assets `fdn-VERSION-PLATFORM.zip`. It publishes the draft only after all assets
exist. Existing releases/tags are never overwritten or rebound. `tools/publish`
bundles verified artifacts and never rebuilds. The upgrade channel uses GitHub's
independently served asset digest, then every checksum in the contained manifest;
it has no fallback to expiring Actions artifacts or unsigned arbitrary URLs.

`agent-cli upgrade check/plan/apply/status/fleet` separates release discovery, exact
source approval and native OS effects. The API authenticates Founder and signs
bounded permits; each native helper needs separately administrator-provisioned
policy and the pinned Foundation CA. Minimal targets route read-only
inspect/challenge/status through a durable private preflight inbox; explicit
operator targets remain a bootstrap/offline option, never an automatic fallback.
Bind the exact Founder device/target generations, instance/platform, fixed
server lifetime and original operation. Keep controls out of ordinary message/
provider/work-slot processing and never accept caller helper paths or permits.
Plan2 persists target/route fingerprints, control IDs and the same off-host
recovery key before waiting; test lost responses and read-only pending status.
A fresh nonce-bound
30-second start lease rechecks current parties, key generations, pause and work
before any stop; the accepted exact maintenance job then proceeds from its
durable receipt under the original 15-minute authorization. These are permission
signatures, not release code signing/attestation. Never extend the account
provisioner into a generic updater/root shell.

Operational execution requests are private message conversations with explicit
target decisions and progress/results. Upgrade submission queues exact permits;
it must never call remote prepare/install from the sender CLI. Native consumers
are separately supervised outside the services they stop; Foundation uses the
root-private deterministic handler, agents their own peer-checked inbox.
Receivers persist preflight observations before acknowledgement and prioritize
an original pending maintenance report. Their independent supervisor must
restart on failure/always; after activation changes the fixed installed source,
the old receiver exits without discarding its exact pending report or repeating
native effects. Compatible 0.3.39 programs must be bootstrapped once through an
authorized operator; an old receiver cannot implement a new transport merely
because a release asset exists.
Preserve current authority/generation/project epochs, task approval/spending/
pause/session fences, exact prepared decisions and non-forcing insistence.
Keep immediate central safety/authority state and narrow auth/diagnostic controls.

Test delegated upgrade approval as one transaction, including a failed
signature and a lost POST response. Exercise server restarts, an offline
Founder, a sequence longer than 15 minutes, stale approvals, expired or
overlapping steps and exact read-only replay. Advance only on native evidence.
Check that certificate renewal preserves the mode decision while a new
same-mode request supersedes it. Keep the common receiver payload contract
stable and verify the operation-specific rollout schema separately.
Exercise a restart during final verification, lost replies, stale sources,
changed encrypted bytes, missing receivers and independent session fences.
Verify a single blocked notice and preservation of every install receipt.
Test recovery with a fresh approval before the first lease and reject it
after a lease, mode change or overlapping approval. Check both supervised
receivers between steps with an intact outbox and a staged newer process.

For follow-server approvals, check that no worker receives a fresh challenge
before the activated server verifies. Exercise simultaneous installations,
out-of-order completion, one blocked worker alongside a successful peer,
expiry, restart and single-worker recovery using the parent plan. Exercise
storage pressure with isolated fixtures. Assert changes in measured free
space, preservation of the current rollback and rejection of active work,
ambiguous archives, stale permits, symlinks and changed cache markers.
Check both the shared archive read and the fresh read after a lost reply.

For `--automatic-workers`, test one server plan and a distinct official
package for each platform at the exact same version and commit. Ensure a
lost approval response leaves the original key, ID, manifests and read-only
status intact. A server-only check or apply should read `/v1/upgrades/server`
without a registry fetch. Verify that `upgrade fleet` counts one snapshot
from `/v1/upgrades/fleet` without per-worker preflights.

Exercise `/v1/upgrades/current/{platform}` and `/v1/upgrades/claim` before
and after server verification, after the server start deadline, with a later
enrollee, after a Founder authority change and after a server source change.
Exercise server approval, dispatch and verification with busy or offline
workers and open sessions. No worker may hold a new server-only rollout or
be paused by it. Only automatic rollouts publish worker offers. Preserve
earlier approved scopes. Each later worker claim checks and pauses only its
own target. Test simultaneous claims, duplicate operations, lost replies,
blocked workers and expired permits. Inspect private requests and final
native proofs independently. Keep the existing native protobuf contract and
SQL settings records.

Current temporary maintenance batches bind prior AI intent to exact permits,
rollout messages and typed native source/backup results. Only unchanged pauses
may restore AI; text-only/failed results and independent fences remain explicit
blockers without rewriting completed installation history. Automatic private
transfer receipt handling precedes onboarding/providers under the existing work
slot and durable shared CLI/worker downloader. Test mode/grant interruption,
atomic automatic-receipt pause checks and legacy exact journal replay.
New automatic receives finalize readable original filenames in private workspace
downloads before receipt. Sender grouping is only organization, never authority.
Keep pinned/recipient-chosen and legacy destinations unchanged on replay; local
download-status exposes private journal paths without a transport or tool grant.

Test helper process/filesystem/network effects through existing injected runners,
temporary homes and synthetic release bytes. No local test registers services,
uses cloud credentials, changes a production identity or invokes paid inference.

No hosted job result is implied by a passing local run. No model execution,
desktop control or privileged service registration is implied by fixture results.
