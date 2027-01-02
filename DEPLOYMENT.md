# Native deployment and operating runbook

Use the matching [skill](AGENTS.md), [command catalog](COMMANDS.md) and current
binary help. For end-to-end first-time setup of a Linux Foundation server over
SSH and the initial Founder agent on the current computer, see
[foundation-onboard](.agents/skills/foundation-onboard/SKILL.md). This guide is
complete without a development/legacy checkout.
Installation, enrollment, provider authentication, local tool permission, mode
and task approval are distinct states.

## Exact local archive recovery (0.3.53)

The paired internal archive updater uses the existing installer layout:
`PREFIX/lib/fdn/current`, with all four `PREFIX/bin` executable links unchanged.
It refuses unmanaged or foreign links and activates only its immutable staged
release. `PREFIX/current` is not a managed activation path.

An authorized local operator may use `agent-service software-recover` with an
explicit operation ID and the existing protected updater policy. The ordinary
stopping-only abort remains unchanged. For the original archive bridge defect
only, add `baseline_release_file` (an absolute local signed previous release
JSON file) and `expected_mode_revision` to the exact job ID, original journal
and permit SHA256 values and reason. Never supply stopped/source assertions.
The baseline file is the raw signed `SoftwareRelease` object, not the CLI/API
`{"ok":true,"data":...}` response envelope. Preserve its signed manifest,
signature and key ID; extracting the object does not establish trust.

Use only an independently qualified, published 0.3.53-or-later helper with this
supported recovery behavior and separate exact Founder authorization. A source
checkout, fixture result or old installed helper is not a deployment permit.
Before invocation, separately authorize and join the existing software receiver
and runner through their native supervisor, retaining the enrolled identity
transport for read-only identity, authority and fence checks and result delivery.
Do not delete lock files or interrupt unknown/live work to obtain a free slot.

The helper independently verifies current pinned trust, the original admitted
permission/challenge, platform/product/device/generation/policy, the complete
encrypted backup, all four signed old and staged new executable hashes, exact
canonical wrappers and unused auxiliary link, unchanged Founder manual intent,
and native/application/report/session locks. Only an original `installing` job
with unchanged managed activation can settle as `failed-before-managed-activation`.
Unknown, changed, activated, occupied or unprovable state is denied unchanged.

A self-Founder whose pre-existing manual state has no requester/timestamp must
still match the exact current revision, predate the original permit, and prove
the original issuing device and key generation through current local identity.
This exception never applies to non-Founders, foreign devices or newer intent.
Original identities may omit `device_id`: their canonical binding is `agent_id`;
separately keyed identities must match their exact `device_id`.
The signed baseline must name the same Foundation instance as the original
challenge and current protected policy, not merely the same product.

Recovery retains original journal and signed-baseline bytes, backup, payload,
auxiliary link and durable prepared/completed receipt. It reports a failed
result through the existing outbox/acknowledgement path; exact replay never
repeats native effects. It does not activate, back up, install, stop/start
services, change mode, clear independent fences or authorize a retry.
Observe both the local `failed-before-managed-activation` job/receipt and the
exact remotely acknowledged `failed` result. A delivery failure leaves the
failed result pending; replay only the same operation and unchanged input to
deliver/ACK it, never another installation. Recovery does not automatically
restart receivers/runners, resume AI or retry the original upgrade. Those actions
require their own current authority and unchanged independent prerequisites.
Source fixture results do not qualify real macOS recovery or deployment.

## Plan and prerequisites

Before writes, establish target machine/role, OS account/HOME, approved source/
version, cost/privilege boundaries, backup/recovery route and desired final mode.
Do not create billed cloud resources or alter a running host merely because a
sample command or a key file is available.

- Foundation: native Linux, dedicated unprivileged account (Debian default `fdn`,
  home/state `/var/lib/fdn`), signed distribution packages for OS prerequisites.
- Worker, including Founder's computer: the existing installing user runs
  `agent-identity`, `agent-service`, CLI and providers in its own HOME. No new
  OS account/group, hidden user or separate identity HOME is required. That
  user owns identity keys as well as provider and runner state.
- Foundation ingress: a unique managed SSH account/UID per enrolled computer,
  including each separately keyed Founder device, separate from the unprivileged `fdn` server account.
  A narrow, separately configured root Unix provisioner manages only this
  account/key/forced-command namespace; the server never runs as root.
- Runtime: no Go/Rust build toolchain, database daemon, Docker or tests on the
  target. Codex/Copilot management needs a supported native Node/npm runtime.
  Use a trusted distribution or checksum/signature-verified upstream runtime,
  not an unreviewed curl-to-root installer.
- Network: private agent-to-Foundation SSH with an individually pinned host key,
  each agent's own SSH key/account and a fixed stdio gateway. Inner TLS is
  mandatory on Unix API/join ingress; no API TCP listener or bearer bootstrap.
  Outbound provider HTTPS and explicitly authorized loopback desktop/relay
  endpoints are separate from Foundation enrollment.
- Keep cloud metadata credentials least-privileged; prefer no VM service account
  for workers. A dedicated Linux account does not isolate broad cloud metadata
  credentials. Preserve OS Login, organization policy and recovery access.
- GCE display attachment is separate from a desktop/VNC server. Enable the
  virtual display only on the requested worker; do not claim an enabled display
  provides a GUI, desktop consent or an authenticated VNC backend.

Use approved IAP/operator SSH where applicable. Authenticate host keys from
trusted provider/operator metadata, never accept an unknown key or scan it as a
trust-establishment shortcut. Signed registration reserves a dedicated
Foundation-host account; the narrow root provisioner applies only that managed
namespace. Never substitute a shared Foundation SSH account, copied bearer
credentials or relaxed TLS. Worker identity and tools intentionally share the
existing local user; Foundation authenticates the enrolled identity, not that
local username. Native Windows service/IPC adapters remain unimplemented.

## Obtain and verify the release

Only a PR merged into `release` creates real packages. Download the appropriate
Actions artifact and independently obtain the `SHA256SUMS` digest from the trusted
run/approved channel. Do not trust a digest downloaded beside an untrusted bundle.
Verify exact source/version/platform and every selected payload.

Targets: Linux amd64/arm64 and macOS arm64. Each artifact contains a native
archive with `agent-cli`, `agent-service`, `agent-identity` and `fdn-service`,
checksums and `release.json` with the build list. Linux adds Foundation/Agent
Debian packages; the worker payload includes CLI, runner and identity service.
Archive/package checksums cover those binaries, the guide and notices; extracted
Debian executables are also checked against the reproducible build bytes/modes.
Packages are unsigned/unattested; do not call them signed or notarized.

For a native archive:

```sh
sh scripts/install.sh --bundle /VERIFIED/ARTIFACT \
  --manifest-sha256 TRUSTED_DIGEST --prefix /usr/local \
  --acknowledge-stopped
```

The reviewed script comes from the same source as the verified release. It
privately copies/verifies listed inputs, rejects unsafe/missing archive contents,
retains immutable releases and switches one activation link. It does not reset
state, stop work, register services, enroll, authenticate or authorize inference.

On Debian, verify the selected role package against the trusted manifest, then
use `dpkg -i`. The Foundation package creates/checks its dedicated account/state
but never bootstraps or starts an unconfigured service. Role-specific
`/usr/share/doc/fdn-foundation/guide` and `/usr/share/doc/fdn-agent/guide` avoid
package ownership conflicts. The packaged Foundation unit expects ingress group
`fdn_ingress` and writable socket parent `/run/fdn-ingress`, distinct from its
`fdn` database group/state. Match the approved helper configuration, or explicitly
regenerate the reviewed unit for different actual names/paths; installation does
not itself provision ingress or start the root helper.

## Upgrade to 0.3.101

Upgrade directly from the published 0.3.99 release. The intermediate
0.3.100 milestone was prepared on main and never published. Its changes
ship with 0.3.101. Take a verified backup and upgrade the server first,
then workers and clients. Server SQL18 and local SQL1 are unchanged.
Servers on 0.3.96 or earlier still apply the SQL18 migration described below.

### Preserve in-flight work

Keep the original journals and pending reports. A worker can use its journal
as the checkpoint for a saved pause. It can serve unrelated work once the
server confirms settlement. If execution may have changed external state,
inspect those effects before retrying. A missing receipt requires delivery
of the original report. Model preference changes are optional and happen
after settlement.

Use `agent diagnose` to distinguish `controller-stalled` from `work-stalled`.
The first reports repeated attempts without useful progress. The second
tracks eligible work waiting in the queue. A live heartbeat can accompany
either condition. Use `work status` for local attempt counts and see
[Repeated controller failures](#repeated-controller-failures) for limits.
Only add `controller_limits` after updating the reader of that configuration.
Remove it before downgrading.

Tool-disabled reviews have a persistent three-attempt budget with five-
and ten-second delays. Execution requests for recurring work must target
an approved occurrence. The optional `work_supervision` server thresholds
default to 300, 600 and 1200 seconds. Compatible peers negotiate
`query.agents.by_id.recovery.v1`, `command.agents.by_id.recovery.v1` and
`command.agents.by_id.recheck.v1`. A Founder recheck requests a normal
eligibility scan, expires after 90 seconds and preserves existing holds.

### Check coordination and release tooling

- Responsibility v2 supports open linked work and atomic Founder handoffs
  for up to 32 tasks using current revisions and project epoch. Version 1
  reads remain available. Older servers reject unsupported handoff writes.
- P1 has rank 4 and P4 has rank 1. Stored values stay unchanged. Use
  `--priority-labels` for named CLI priorities and review tasks created by
  older clients that labeled rank 1 highest.
- Upgrade both server and workers before enabling `"format": "items-v1"`
  in reader bindings. Remove that field before downgrading. Plain readers
  remain supported. General coordination works without a particular source
  hosting provider.
- Upgrade policy checkers and signing tools before adopting
  `client_compatibility` or `reliability`. For this release every declared
  change needs a matching recovery assessment and passing fault tests.
  Run the checks in [Release preparation and review](DEVELOPMENT.md#release-preparation-and-review)
  on the exact candidate. Follow the 0.3.100 notes below for report
  negotiation, installer retention and fleet details.

## Upgrade to 0.3.100

Prepare a verified backup before upgrading and follow the existing server-first
rollout. Foundation stays on SQL18 and workers stay on local SQL1; no new
database migration runs. From 0.3.96 or earlier, the server still applies the
SQL18 upgrade described below.

- **Retired negotiated operation**: `command.tasks.by_id.report.v1` (warned in
  0.3.99) retires from `foundation-1` negotiation in 0.3.100. Negotiating
  workers settle pending task reports through `command.tasks.by_id.settle.v1`
  and query task details separately. Pre-negotiation legacy report delivery and
  the pinned 0.3.84–0.3.98 client replay paths remain available.
- **Release policy checker requirement**: `release-policy.json` now declares
  `client_compatibility` (`releases/clients/<version>.json`). Older 0.3.99
  policy checkers and hosted signing services reject the new field. Upgrade
  checking and signing tools before promoting products that adopt
  `client_compatibility`, or run `go run ./cmd/agent-cli release check` from
  the candidate checkout during preparation. Do not remove policy requirements
  to pass an older checker. Hosted checker and signing deployment stays
  separate.
- **Server installer ZIP cleanup**: during a fresh approved official server
  upgrade, compatible 0.3.100 receivers reclaim verified obsolete
  `release.zip` downloads while preserving the running release, its actual
  predecessor, extracted installers, receipts and backups. Set
  `keep_server_installer_zips` to `true` in the protected server policy before
  planning if you need to retain all downloaded ZIPs. Status reads remain
  read-only.
- **Founder fleet drill-down**: `agent-cli upgrade fleet --details` returns
  per-worker rollout states and validated capacity refusal text for the current
  blocked claim while keeping default `upgrade fleet` counts unchanged and
  filtering private maintenance fault text. Against older servers, `--details`
  returns per-worker states with empty text.

## Upgrade to 0.3.99

Prepare a verified recovery copy of the current installation and its
matching state. Follow the existing server-first approval process with
automatic workers enabled. The server stays on SQL18 and agents on SQL1.
From 0.3.96 the destination also performs the SQL18 migration described
below. The approving Founder authorizes the current verified release.
A release entry or a shared converter gives no installation authority.

Older S2 clients from the reviewed 0.3.84, 0.3.86 and 0.3.87 base families can
reconnect for common operations. Active identities and current transport
credentials are still required. A 0.3.96 worker with a pending result should
replay that exact operation. Confirm the server receipt and empty pending
queue before the worker claims its update. Never clear the queue or generate
a second result. Authorizing a direct jump requires the supervised receiver
introduced in 0.3.94 or a one-time installation of compatible supervision.
Unrecognized base protocols still need a compatible installation.

The receiver checks the approved package and available state, preserves its
cold backup and verifies the installed binaries and offline worker state
before starting services. A failed conversion rolls back the SQLite
transaction. A later activation failure may require restoration of matching
state and binaries. Preserve all original evidence for recovery.

## Upgrade to 0.3.98

This release includes the responsibility readers and model preferences
prepared for 0.3.97. You can upgrade directly from 0.3.96. Take a verified
pre-upgrade backup and retain its recovery key. Upgrade the server first.
SQL18 indexes direct task dependencies and outcome owners without changing
existing task JSON. SQL17 binaries cannot open SQL18. Rollback requires
restoring the matching pre-upgrade state with its compatible binaries.

[Task coordination](COMMANDS.md#task-coordination) is opt-in. Existing tasks
gain no owner, waits or notifications automatically. Project and task operations
require the new `task_policy.proto` extension on both peers, including when
upgrading from a 0.3.97 build. Update the CLI, identity proxy, service and
embedded clients before using these operations. The S2 session handshake,
maintenance and rollout operations and local SQL1 remain unchanged.

Upgrade Foundation from 0.3.96 using the standard server-first rollout (the
automatic server update in the Founder app or a
[server-only plan](COMMANDS.md#let-workers-request-the-verified-release)). A
0.3.96 server starts its own verified installation without waiting for workers
to be idle or online, and AI workers with automatic updates enabled follow
when idle after server verification. Servers still on 0.3.94 or 0.3.95 keep
their existing drain-before-cutover behavior. Update the local Founder CLI and
`agent-identity` as well.

### Native extension compatibility and mixed-version limits

0.3.98 includes the separately versioned `responsibility_tools.proto` extension for
`GET /v1/responsibilities`, `GET /v1/responsibilities/{id}`,
`POST /v1/responsibilities` and `POST /v1/responsibilities/{id}/report`. Both
the identity proxy and server reject legacy or mismatched extension names
before decoding. Upgrade the server, identity proxies (`agent-identity`),
workers (`agent-service`), CLI (`agent-cli`) and clients using responsibility
operations to matching 0.3.98 builds before assigning or reporting `tools`
responsibilities; responsibility operations between mismatched versions are
unavailable during the transition.

This patch also carries the accepted post-0.3.96 `main` changes without
altering the base S2 or rollout contracts:

- **Saved Codex model suggestions** (`provider_catalog.proto` and updated
  `task_policy.proto`): separates saved Codex `suggested_models` from
  provider-authenticated `models` with Founder-only `allow_unverified_codex`
  opt-in. Upgrade server, identity proxies, workers, CLI and clients together
  before calling model-options, preference, project or task operations across
  mismatched versions.
- **Interactive login and worker/sharing fixes**: protected Codex login shows
  the selected login method without echoing credentials, tool-disabled task
  preparation and preflight tolerate oversized unused `checkpoint` fields, and
  browser VNC attachment skips post-cancel sharing access checks after
  cancellation.

### Local reader prerequisites

Existing standing responsibility assignments keep their current triggers and
gain **no** reader access from upgrading. Upgrading neither installs nor
enables any local reader and supplies no external credentials.

Before Founder assigns a `tools` responsibility (one to four reader names),
the worker operator must explicitly enable `allow_workspace_tools: true` and
bind each named read-only program for that exact `project_id` and `owner_id`
in `responsibility_tools` via `agent-cli config set` (the array replaces all
bindings on that worker). Each executable must be a canonical absolute regular
file outside worker state and writable workspaces, owned by the worker user or
root without set-ID or group/world write bits, and return 1–8,192 bytes of
stable UTF-8 output within 20 seconds under fixed arguments and a scrubbed
environment. See [local reader configuration](COMMANDS.md#using-local-readers)
and the [optional itemized reader rollout](#optional-itemized-reader-rollout).

### Remaining client updates and separate rollout

Merging 0.3.98 on `main` prepares source. Publication of `v0.3.98` through
the release branch and live host upgrades remain separate authorized steps.
Client repositories need the corresponding transport updates.

- **Web and Electron (`thtpark/fdn-ui-webapp`)**: update the bundled 0.3.98
  CLI/core transport binaries for matching responsibility, provider-catalog and
  task-policy extensions, and add UI controls for `tools` responsibilities
  separately.
- **Apple clients (`thtpark/fdn-ui-ios`, `thtpark/fdn-ui-macos`)**: rebuild
  against the 0.3.98 embedded runtime (`mobile/capi`) for matching native
  extension support, and add native UI controls separately.

## Upgrade to 0.3.96

Use the automatic server update in the Founder app or the
[server-only plan](COMMANDS.md#let-workers-request-the-verified-release).
The server **currently running** decides when it can start. A 0.3.94 or
0.3.95 server still waits for active task and assistance sessions before
installing its replacement. Keep its existing approval and recovery key.
An expired, undispatched wait requires a fresh approval after checking
the original status. Do not replay an uncertain submission.

Once 0.3.96 is running, new server-only rollouts with or without automatic
worker updates no longer wait for agents to be idle or online. Foundation
starts its own signed installation, takes a cold backup and checks the
running release. The installer does not change worker modes. Expect a brief
service interruption. With automatic updates enabled, each AI worker updates
after server verification, when it is idle and has reconciled outstanding
reports. Check the server and workers separately.

Workers gain offline execution when their own software reaches 0.3.96. Older
workers can stop on disconnect. Started execution, verification and recovery
runs with a local workspace can continue through a temporary outage within
their original limits. A provider or tool that needs a network connection
can still fail. New claims, approvals, hosted files and remote control need
Foundation. The worker retains the exact result locally until it can report.
Do not restart the worker or repeat an invocation just because the server
has no new progress. Reconcile revoked or changed work before another
attempt. No database migration or task protocol change from 0.3.95 is
required.

## Upgrade to 0.3.95

Upgrade Foundation from 0.3.94 using the established server approval and
automatic worker update flow. Update the local Founder CLI and identity
service as well. Check each participant's running version before using
project and task controls. Task and project operations require matching
0.3.95 contracts. The previous maintenance handshake, preflight and update
operations stay available so older receivers can update. There is no new
database migration. Do not downgrade a live database containing new policy
or management records to an older service.

Review existing delegates and add verification-only coverage where needed.
Existing recurring templates default to skipping separate review for future
eligible occurrences. Set an explicit false value for schedules that must
retain review. No existing completed result is automatically accepted.

## Upgrade to 0.3.94

Use the [existing delegated rollout](#upgrade-to-0392) for the transition
from 0.3.93. Include the server and selected workers explicitly. Upgrade
the local Founder CLI and identity service on the approving device and
confirm that each independent receiver has loaded the new build.

Server SQL17 indexes maintenance reservations, preflights by target, executing
upgrades, active Founders and unleased permit hashes. Local SQL1, the native
message protocol and the protobuf payloads stay unchanged. **SQL16 binaries
cannot open SQL17.**
Preserve the verified pre-upgrade encrypted rollback and its recovery key.
A return to SQL16 requires a compatible pre-migration database.

A manual Founder can [approve automatic worker updates](COMMANDS.md#let-workers-request-the-verified-release)
with a single server target. Servers running 0.3.94 or 0.3.95 require fleet-wide quiescence during server
cutover. While the server step is `waiting`, new task starts are held.
Running tasks and sessions can finish with agent modes unchanged. The
monitor checks every 15 seconds. The original server challenge has a
maximum lifetime of 15 minutes and must retain 30 seconds for the start
lease. Foundation never renews that challenge. An expired wait releases
the hold and leaves the server step blocked for inspection.

When the system is quiet, Foundation applies the temporary cutover pauses
and issues the signed request. Once the new server verifies and releases
the temporary pauses, each eligible AI worker can claim its own matching
package while idle.
The original server window bounds the server start. Worker discovery
continues for this exact live release while the approving authority stays
current, including for later enrollees. Keep the independent receivers
running and retain the original Founder key for worker rollback archives.
Use `upgrade status --input PLAN` for the server and `upgrade fleet` for
worker counts. A completed server step alone cannot confirm worker success.

## Independent worker updates

Upgrade an older server with the existing delegated procedure. Once the
server and Founder CLI support [following the server](COMMANDS.md#let-workers-follow-a-verified-server),
the Founder can approve one server-first plan with `--follow-server`.
Only the chosen AI workers can follow it. Each worker answers its own
challenge after server verification, runs its own installer and resumes
independently on success. Keep all target supervisors running. There is no
requirement for a connected Founder to advance the remote installations.
Keep the private plan and key on the approving device. A separate local
Founder installation still needs that device.

## Upgrade to 0.3.93

Follow the [delegated procedure](#upgrade-to-0392) from 0.3.92. The server
stays at SQL 16 and the native message contract is unchanged.

Review [worker backup retention](#retain-one-official-worker-rollback)
before upgrading. The default now keeps one verified official rollback on
each agent, including local Founder agent installations. To retain all,
set `prune_official_worker_backups` to `false` in the protected policy
before planning. Keep enough space for the previous and new rollback
together during installation.

## Upgrade to 0.3.92

Use the [delegated rollout procedure](#upgrade-to-0391) with an explicit
`--rollout-window`. Upgrade Foundation first or include it as the first step.
The new server handles final checks for delegated releases from 0.3.92 onward.
The server database stays at SQL 16. Existing immediate and operator plans
keep their original behavior.

After the last installation result, Foundation sends all included receivers
a read-only check in parallel. The source, services, signed receipt and
encrypted archive must agree with the installation result. Each receiver
reads its own archive locally. The check verifies the encrypted bytes
against their recorded digest. A restore drill is separate. The Founder
can disconnect after approval and read the final private notice later.
A completed step alone does not mean the rollout has finished.

- The checks have 15 minutes together, starting from the last installation
  report. They can finish after the start window closes. A failed check,
  changed authority or timeout leaves the workers paused for inspection.
  A missing report never triggers another installation.
- Supervise the independent `request-worker` and, where configured,
  `software-worker` with restart on failure or always. Point the supervisor
  at the managed executable path that follows activation. From this release
  either receiver detects a newer installed build between operations.
  An older idle companion receiver can need one supervised restart to
  load this behavior. Check pending work and preserve all outboxes first.
- For a blocked worker-only rollout, first read the original plan's status
  and fix the cause. Only a failure of the first worker before Foundation
  issued any start lease can qualify for [a fresh recovery approval](COMMANDS.md#recovering-a-worker-rollout).
  Both approvals need compatible 0.3.92 or newer server support. Prior
  failures without that evidence, interrupted installs and changed pauses
  require separate Founder reconciliation. Never resubmit the old plan.

## Upgrade to 0.3.91

Server SQL remains at 16. Existing session version 2 and its base payload
contract stay unchanged. For the first transition from 0.3.90, use the
existing approved process to upgrade the server and verify it independently.
Update the Founder's CLI and identity proxy before using the new commands.
Existing workers can answer the same preflights and installation messages.
The improved receipt recovery takes effect on each receiver once it runs
the new executable. Verify independent supervision and the active build.

For a multi-target rollout, check current work and storage, retain one
verified rollback, then prepare a fresh Foundation-routed plan. Submit it
once with an explicit approval window, for example
`agent-cli upgrade apply --input /PRIVATE/plan.json --rollout-window 4h`.
Foundation stores the exact approval and starts the first step atomically.
Once accepted, the Founder can close the laptop. Every target must still
reach Foundation and its release source. After a server upgrade the new
service and its independent receiver must come back to report the result.

- The server goes first when included. Foundation reserves the whole fleet
  for that sequence. Worker-only sequences reserve all their listed targets.
- Each next worker must confirm its source, identity, generation, platform
  and policy again. Only the challenge ID, nonce and expiry can change.
- The window bounds new starts. Expired authority, missing or unsafe
  evidence and changed permissions stop advancement. An already executing
  step remains reserved while its result is unknown.
- Reconnect and run `agent-cli upgrade status --input /PRIVATE/plan.json`.
  Read the last result before intervening. Preserve any private backup key,
  inflight journal and receipt. A disconnected receiver can recheck a proven
  installation and deliver its result. It never retries an interrupted
  mutation. Uncertain local effects still require operator inspection.
- Restoration requires every verified, resume-safe result and unchanged
  authority and mode requests. Same-generation certificate renewal preserves
  a pause. A new manual decision supersedes it, even in the same second.

Existing submissions retain their original deadlines and recovery rules.
This feature cannot adopt a failed batch or extend its permits.

## Upgrade to 0.3.90

From 0.3.89, server SQL stays at 16 and the native session protocol stays at 2.
Upgrade the server first, then verify each worker before starting the next.
Check free space and preserve the last verified rollback before this upgrade.
The new safeguards apply to operations run by the updated receivers.
Verify that each independently supervised receiver uses the new executable.

- The receiver checks [disk space before shutdown](#disk-space-before-native-shutdown)
  and protects the operating reserve while writing an encrypted backup.
  On a confirmed space failure, an official worker can restart its identity
  service to report the failure while keeping the runner stopped.
- Server verification waits for startup, then checks the database, TLS,
  schema and running services before recording success.
- [Worker rollback retention](#retain-one-official-worker-rollback) requires
  an explicit policy setting. It preserves uncertain archives and recovery keys.
- [Managed provider storage](#managed-provider-storage) keeps the active
  Codex or Copilot build and a tested fallback. Only automatically installed
  builds with verified history qualify for cleanup.

## Upgrade to 0.3.89

From 0.3.88, server SQL stays at 16 and the native session payload contract
is unchanged. Upgrade the server first for alert-lifetime handling, then
upgrade workers for reply scheduling, task-hold isolation and effective
coding time limits.

- **Alert lifetimes**: the server tracks the oldest overdue direct or room
  reply independently of worker activity in each existing per-agent health
  setting, adopting legacy overdue records and settling only after a
  verified nonpending disposition with one nonurgent `reply-request-settled`
  update (read receipts alone do not settle it). Transient provider failures
  require fresh observations across a five-minute quiet period before a
  quiet recovery update, while new actionable failures supersede immediately.
  Server health notices keep stable IDs and remain visible to clients
  without triggering a new worker scan or login check.
- **Reply scheduling and task holds**: workers alternate overdue eligible
  replies with productive task scans while preserving urgent work,
  quarantines and authorization checks. Task-specific holds stay separate
  from worker availability. Local work status counts distinct held tasks.
  Retained mentions and research reviews without a provider failure stage
  stay fenced at their original source. Workers skip expensive preparation
  for spent retry budgets and matching recovery results.
- **Effective coding time limits**: coding runs record `coding_limits`
  (effective first window, inactivity limit and hard ceiling in seconds) in
  private journals and provider context, distinguishing active streaming
  timeouts from silent stalls during recovery inspection.

Existing runtime policy, database state, retry budgets, work approvals,
recovery holds, account logins and deployment settings stay unchanged, and
changing a timeout never authorizes a retry. For older versions, check the
coordination requirements below first.

## Upgrade to 0.3.88

From 0.3.87, server SQL stays at 16 and the native session payload contract
is unchanged. Upgrade the server first for recurring tasks and discussions,
then upgrade workers for clarification handling and the protected Codex
login chooser. Existing Codex logins remain active. A human can opt into
separately billed API access on a worker with a compatible Codex CLI.
See [Codex account or API key](COMMANDS.md#codex-account-or-api-key).
For older versions, check the coordination requirements below first.

## Upgrade to 0.3.87

Server SQL stays at 16. The S2 payload fingerprint changes for readiness
updates and explicit verification requeues. A 0.3.86 peer cannot connect
to a 0.3.87 peer. Use the coordinated protocol cutover below. Prepare every
paired host and verify its encrypted backup before switching the server.
Check that the server accepts new connections before activating workers.
Verify the installed identities, maintenance receivers, responsibility reads
and prior modes. Rebuild embedded clients against the same contract.

## Responsibilities upgrade

In 0.3.98, the `tools` trigger uses a separately versioned contract for listing,
showing, setting and reporting responsibilities. This release also migrates
the server to SQL18. Upgrade the server,
identity proxies, workers and clients using those operations to matching
builds before assigning readers. Responsibility operations between mismatched
versions are unavailable during the transition. Existing assignments keep
their triggers. No reader is installed or enabled by upgrading. See the
[0.3.98 upgrade notes](#upgrade-to-0398) and
[local reader configuration](COMMANDS.md#using-local-readers).

0.3.86 adds SQL16 and changes the S2 payload fingerprint. Upgrading only
the server first would disconnect 0.3.85 receivers before they can fetch
their own permits. A standard queued `upgrade apply` alone cannot perform
this transition. Never relax the exact payload check to let a peer through.

Use the coordinated protocol cutover described below. Confirm an operator
path to every receiver, including the Founder computer, and obtain the
matching release and retained private plan. Record current modes, stop
admission and let active work drain. Prepare each paired target with its
own fresh authorization and verified encrypted backup while the old
server can still issue leases. Stop before server activation if any target
cannot be prepared. Then activate the prepared server and matching workers,
restart their compatible receivers, and verify the original receipts,
identity, installed versions, work status and responsibility reads before
restoring eligible temporary pauses. Update embedded clients to the same
contract. An older service cannot open SQL16. Preserve uncertain outcomes
for operator inspection.

### Optional itemized reader rollout

Existing assignments and watches keep their triggers. Plain readers keep
their aggregate results. The
[`items-v1` format](COMMANDS.md#optional-itemized-results) uses the existing
protocol fields and settings table. It requires no SQL migration.

1. Upgrade the server and then each participating worker to versions that
   support itemized results. Older servers reject itemized fingerprints.
2. Verify that the reader returns only outstanding items and uses stable,
   project-safe IDs and revisions. Add `"format": "items-v1"` to its local
   binding. Preserve all other bindings when replacing the array.
3. Inspect the next result with `agent-cli responsibility show ID`. For
   separate inspections, the owner must be a project delegate and every
   reader selected in that check must use the itemized format.

Remove the local `format` field before downgrading a worker. Readers
without this field return to aggregate reporting, even if they emit JSON.

## Founder-controlled native upgrades

For internal releases and new/existing tools, read
[IMPROVEMENT.md](IMPROVEMENT.md). Product registration and shared capability
metadata do not enroll a native installer. Provision trust and receiver
permissions separately, under the existing account and administrator boundaries.

- Configure the server's protected `distribution_key_file` using an independent
  Ed25519 key, not its enrollment/permission CA. Pin the corresponding public
  key in each approved native product policy.
- General-product policies identify exact instance, target/binding/generation,
  product/kind/platform, existing user/UID/HOME, protected receiver state,
  managed prefix, `public_key_file`, `ca_file`, method and backup paths.
  Methods are archive, user-service and explicit administrator-enrolled Debian.
  No arbitrary download URL, root hook, service command or caller helper path
  is granted by a software request.
- Existing installations require an explicitly verified current/adoption
  baseline, native receipt/source hashes, ownership and manager compatibility.
  Unknown state remains unmanaged; source discovery is not takeover authority.
- For Foundation/Agent paired services, explicitly extend the existing updater
  policy with `enable_internal_software`, `internal_product_id` and
  `distribution_public_key_file`; use `--updater-policy`, not a relabeled
  general tool policy. Preserve its Role/Name, actual user/HOME, binary/config/
  identity/service bindings and all backup paths including the actual file store.
- Supervise `software-worker` separately from every service it may stop, with
  restart-on-failure/always. `software-helper` is the narrow one-shot interface.
  The worker persists preflight replies and native outbox before acknowledgement.
  Lost delivery does not repeat stop/backup/install or renew permission.

```sh
# Independently provisioned native operator context:
fdn-service software-worker --updater-policy /APPROVED/foundation-updater.json
# Existing installing user's receiver for a normal internal product:
agent-service software-worker --policy /APPROVED/product-policy.json
```

Founder uses `software plan/apply/status` against exact immutable releases and
computer bindings. Planning/queued/staged are distinct from actual installation.
The exact native permit lasts at most 15 minutes; the unpredictable start proof
is 30 seconds. Stage every verified byte before stopping the hosting Foundation.
Keep the private plan/off-host age identity, encrypted cold snapshots, source/
policy receipts, work/session/report fences and newer/manual mode intent.
Ordinary tasks, product publication, shell approval and OS administrator access
do not replace Foundation project/Founder installation authority.

New native components/policies require a separately authorized bootstrap.
Passing source fixtures cannot qualify actual root/user managers, multi-UID
isolation, production installation, restore or a full fleet.

Local development can run from source using
[the isolated source wrappers](DEVELOPMENT.md#running-source-with-an-isolated-testing-identity).
The normal release path is:

1. Fix and test code; send a reviewed PR into `main`.
2. Increment VERSION for new immutable contents and send the qualified source
   through a separately tested PR into `release`. Never push directly or
   force-push to `release`; merge only after that PR's required checks pass.
3. Only that actual merge builds packages. After every platform succeeds,
   the guarded publisher checks exact source/checksums and completed pre-merge
   acceptance, uploads all bundles as a draft `vVERSION` GitHub release, then
   publishes. Existing tags/releases are never rebound or overwritten.
4. As enrolled Founder, discover, prepare an exact plan and explicitly apply:

   ```sh
   agent-cli upgrade check
   agent-cli upgrade check --input /PRIVATE/targets.json
   agent-cli --timeout 300 upgrade plan --input /PRIVATE/targets.json --output /PRIVATE/plan.json
   agent-cli upgrade apply --input /PRIVATE/plan.json
   agent-cli upgrade status --input /PRIVATE/plan.json
   ```

`check` is read-only with respect to services, modes, packages and work. From
0.3.39, native inspection/challenge/status can create durable private preflight
records and run entirely through Foundation's authenticated connection. No
per-target operator SSH or cloud login is needed after compatible native
receivers/policies have been bootstrapped. Plan generates native challenges and
an off-host age key beside its private journal, without stopping services or
installing. Apply still needs both current Founder authority and independent
preprovisioned OS permission on each target. Updater policy is **not** installed
by an ordinary agent request.
Bootstrap an upgrade-capable server/worker release once through an authorized
operator; old binaries and the previous Actions-artifact-only channel cannot
upgrade themselves into these capabilities. No source change implies that a
new release, helper policy or rollout is already deployed.

### Provision a narrow native policy once

An OS administrator reviews and installs an owner-only policy file plus an
independently obtained **public** Foundation CA. A Linux package updater runs
under its own root-controlled state outside the application/backup paths.
It never uses the identity-account provisioner as a generic root command runner.

Example Foundation Debian policy (substitute the actual instance ID and
preexisting paths; the CA file contains no private key):

```json
{
  "role": "foundation",
  "name": "foundation",
  "instance_id": "instance_ACTUAL",
  "target_id": "instance_ACTUAL",
  "ca_file": "/etc/fdn/updater-ca.pem",
  "state_dir": "/var/lib/fdn-updater",
  "method": "debian",
  "binary_dir": "/usr/bin",
  "user": "fdn",
  "home": "/var/lib/fdn",
  "config_file": "/var/lib/fdn/server.json",
  "backup_paths": [
    "/var/lib/fdn-files",
    "/var/lib/fdn-accounts",
    "/etc/fdn",
    "/etc/systemd/system/fdn-accounts.service",
    "/usr/bin/fdn-service"
  ]
}
```

For a Debian worker use `role:"agent"`, its exact stable `target_id`, installation
`name`, existing `user`/`home`, runner `config_file`, `identity_config` and
`service_options`. `method:"debian"` fixes `binary_dir` to `/usr/bin` and requires
explicit Linux root execution. Add the actual existing native definitions,
provider credential paths and old role binaries to `backup_paths`. The helper
also includes the configured application/identity state and private configs in
its cold snapshot. Additional paths must exist; do not list the filesystem root
or include updater evidence inside a snapshot of itself.
From SQL10 the exact configured `file_dir` must be pinned in Foundation's
`backup_paths`; a database-only cold backup is unsafe. Provision the directory
and policy before cutover, preserving existing content/ACL/recovery evidence.

For a managed native archive, `method:"archive"` requires `prefix` and
`binary_dir: PREFIX/bin`, using the existing immutable archive installer and
fixed managed activation links. macOS worker updaters run as the existing
installing user and restart its two GUI LaunchAgents, not root/system daemons.
The two definitions must already exist at their standard paths. Foundation
upgrading remains Linux-only; this is not Windows support.

Policies/configurations/CA pins must have real protected ancestors, with no
symlink or group/other-write substitution. The policy is private to the updater
account (root for Debian); targets use the actual existing non-root service
user/HOME. No worker account/group or key rotation is introduced. Changing a
native policy invalidates its previously prepared challenge hash.

#### Disk space before native shutdown

Updated official and paired receivers check staging space before downloading
the package. Before stopping services they inventory the validated backup
roots, count hard-linked file data once and sample at most 32 MiB in memory
to estimate gzip compression. Small sets use their full size. The forecast
includes metadata, five percentage points of compression uncertainty, 10%
for growth and 64 MiB of overhead. It creates no extra archive. Actual sizes
can differ, especially when files change while the service is still running.

The receiver budgets at least 1.5 GiB or twelve times the download for
staging. After extraction it uses the space still available, with a 2 GiB
operating reserve per filesystem. Debian installations allow 1 GiB for
binaries and 128 MiB for package records. Official archive installations
allow 1 GiB on the release volume and 256 MiB for temporary files. Paired
archive installations check the signed expanded size on the release volume
before extraction and activate that staged copy by switching a link.
The backup writer rechecks remaining space at intervals of at most 8 MiB.
The existing rollback stays in place throughout preparation.

During a fresh, signed official Foundation server upgrade, a compatible
receiver normally removes at most one obsolete `release.zip` before staging.
If staging or backup space is short, it can remove more on that filesystem.
It rechecks free space after each deletion and stops when the budget fits.
Each pass starts with the oldest eligible downloads and reserves the final
lookup for a more recent eligible release if the inventory exceeds the limit.
Routine cleanup allows three lookups and 12 seconds. A shortage allows
16 lookups and one minute per check. If space is still short, the receiver
refuses the upgrade before stopping services.

The receiver keeps the running version and its actual predecessor from
signed installation history, including when releases were skipped. It
requires a verified job, a matching published GitHub asset, the correct
ZIP digest and an intact extracted bundle. Missing or ambiguous proof
preserves the file. Cleanup leaves backups, extracted files, logs, receipts
and incomplete attempts in place. Reading status never triggers cleanup.
To keep all downloads, set `keep_server_installer_zips` to `true` in the
compatible server's protected policy before requesting a new plan. Earlier
receivers need enough space to install the first release with this feature.

Workers omit only recognized compiler caches under the service HOME and
selected generated subdirectories in the configured workspace, including
`.build/go-cache`, `.build/clang-cache`, `node_modules/.vite` and `.next/cache`.
General build trees, dependencies, Git checkouts, application and identity
state, configurations and explicit backup roots stay covered. Pin any cache
directory that must be preserved in `backup_paths`. Server backup coverage
is unchanged.

When an official worker receiver with space recovery installed detects a
shortage, it first confirms the exact signed approval, current source,
identity, original pause, idle work slot and clear session fence. Under the
maintenance locks it can retire superseded official rollbacks oldest first
on the affected filesystem. The same retention policy and digest checks
apply. The verified rollback for the running build must stay intact.
The helper leaves incomplete archives, unknown files and recovery keys alone.

If space is still short, the worker can reclaim old content-addressed Go
build outputs and npm download blobs in its service account's standard
caches. Entries must match their content digest and have no recorded use
or modification in the last 24 hours. The helper skips linked files, pinned
roots, workspaces, provider installations, credentials and local Founder
caches. It remeasures actual available space and stops when the budget fits.
Reading status, installing paired software and server maintenance cannot
trigger this worker cleanup. A receiver on 0.3.93 or earlier still needs
enough space to install the first release containing this behavior.

If capacity is insufficient before shutdown, inspect the required and
available MiB in the failed request. Services stay in their prior states.
If an official worker runs short during encryption or archiving, the live
helper may restart only its original identity service to deliver the failure.
This requires matching local records, original binaries and identity, stopped
services, a clear unchanged session fence and exclusive application locks.
It must prove the archive process finished or never started. The worker stays
paused. Preserve partial archives and receipts and inspect the original status
before any new plan. Never replay an interrupted installation. Paired jobs
continue to use their separate pre-install recovery procedure.

#### Retain one official worker rollback

From 0.3.93, an omitted `prune_official_worker_backups` on an agent has
the same retention behavior as `true`. Explicit `false` preserves all
archives. The setting applies only to official agent upgrades. It does
not cover the Foundation server or paired software. Use a fresh plan
after changing policy. The Founder checks the private age key against
the proposed recipient. Keep the key off the target and test recovery
independently. The worker verifies encrypted bytes and signed provenance.

The installer keeps the previous rollback until a new verified result
is durable and the session fence is clear. For delegated upgrades, the
activated receiver also checks retention after Foundation acknowledges
the exact successful verification. This covers the first upgrade from
an older installer. Reading status cannot start cleanup. The rollout
receipt confirms the installation and the new backup. Cleanup can take
longer and its failure never replays installation.

During a single installation or verification and acknowledgement, the
receiver can retain the open, fully hashed archive for the retention check.
The activated receiver still reads the archive independently for its final
proof. Both checks bind the same file, directory, trust and receipt. A
restart or lost acknowledgement requires a fresh read before cleanup.
This optimization never skips hashing an older
archive before deletion.

The new and older archives must match their recorded digests, job and
challenge records, target, generation, policy and signed permits. Omitted
and enabled retention are compatible for these historical comparisons.
The receiver records a private retirement intent before unlinking each
eligible archive. Uncertain records, incomplete backups, keys and receipts
stay put. If cleanup is interrupted, inspect retained evidence. Never
remove the sole usable recovery point to make space for its replacement.

#### Retire obsolete paired-upgrade backups

With an independently provisioned 0.3.55-or-newer paired internal receiver,
an OS administrator can set `"prune_obsolete_backups": true` in its existing
protected updater policy. Omit the field to retain all archives, as before.
Older receivers do not support the option; provision the compatible signed
receiver first, and do not give an old receiver a policy it cannot read.
Enabling it changes the native policy fingerprint. Use a fresh Founder
challenge and permit, not an earlier queued or prepared operation.

On fresh preparation, the receiver inspects only its own paired internal jobs.
It stages the exact signed payload and verifies historical evidence before
requesting the fresh start lease. After the lease is accepted, but before
stopping services, it removes only these `before-upgrade.tar.age` files:

- A failed partial with a completed pre-install abort, the exact acknowledged
  failed result, and bytes matching the original recovery receipt.
- An older acknowledged, verified archive, and only if a strictly newer
  acknowledged, verified archive for the same target is present and matches
  its recorded digest. A missing or corrupt newest archive cannot justify
  removing older verified recovery points.

The historical target, product, generation, signed permit and policy must match;
the same policy with the option omitted is eligible. Unknown, active,
unacknowledged, linked or changed archives are left alone. Complete snapshots
of failed installations, official-upgrade and general-product archives,
original receipts, release bytes, keys and logs are not deleted. The receiver
records a private `backup-retirement.json` intent before unlinking each proven
archive. An interrupted intent alone does not establish deletion; check the
exact file and receipt. Each opted-in archive installation stages to its own
immutable directory under the same managed `lib/fdn` root. A fresh approved
plan after a proved pre-admission refusal does not overwrite or adopt the old
plan's payload. There is no remote delete command.

The upgrade still must write and verify its own full cold backup. The
newest verified archive remains on disk while that happens, and there must be
room to stage the payload and take the new snapshot after cleanup. If space
is still insufficient, inspect the original result and arrange storage rather
than skipping the backup, deleting the last known recovery point or replaying an
uncertain upgrade.

Provision only the exact operator entrypoint needed, for example a reviewed
sudoers rule allowing this **fixed complete command**, not arbitrary service
arguments, policy paths, shell commands or a general installer:

```text
/usr/bin/fdn-service upgrade-helper --policy /etc/fdn/updater.json
```

Use the corresponding `agent-service` command on workers. A helper accepts only
bounded protobuf `inspect`, `challenge`, `prepare`, `apply`, `status`; arbitrary
commands, paths or package URLs cannot be supplied in that protocol.
Inspection and status do not confer install authority.

### Configure Foundation-routed targets

The normal private target file needs only exact enrolled references:

```json
{
  "targets": [
    {"role": "foundation", "target_id": "instance_ACTUAL", "platform": "linux-amd64"},
    {"role": "agent", "target_id": "agent_ACTUAL", "platform": "linux-amd64"}
  ]
}
```

`upgrade check --input TARGETS`, `upgrade plan --input TARGETS --output PLAN`
and submitted-plan `upgrade status --input PLAN` use target-owned native
preflight. `--via-foundation` explicitly overrides an older file's operator
route without transmitting its SSH credentials or local policy/helper paths.
Only active Founder can create a fixed 15-minute control. It binds the issuing
Founder computer/key generation, target generation, instance, role/platform and
exact inspect/challenge/status ID. The native receiver uses its own fixed
protected policy and refuses expired/revoked/wrong-target controls before
probing. Preflight cannot prepare/apply, stop work, issue a permit/start lease,
rotate keys or start inference.

Plan2 retains the original operation, target/route fingerprint, public backup
recipient and control IDs before awaiting remote observations. Resume only the
same operation/targets/output/key; status on an unsubmitted plan reads those
controls without dispatch. Queued/offline is not observed or current. Keep the
private journal and age key after uncertainty.

### Optional operator targets for bootstrap and offline recovery

Example private target file, using an already opened loopback IAP tunnel to
Foundation's SSH port (not an API listener):

```json
{
  "targets": [
    {
      "role": "foundation",
      "target_id": "instance_ACTUAL",
      "platform": "linux-amd64",
      "ssh": {
        "host": "127.0.0.1",
        "port": 2222,
        "user": "operator",
        "identity_file": "/PRIVATE/operator-key",
        "known_hosts_file": "/PRIVATE/known-hosts"
      },
      "helper": "/usr/bin/fdn-service",
      "policy_file": "/etc/fdn/updater.json",
      "sudo": true
    }
  ]
}
```

Add worker entries with role `agent`, exact AgentID and target native platform,
separate operator endpoint as needed, and `agent-service` helper. Operator keys
are separate from Foundation signing keys. Authenticate each host pin out of band;
never accept unknown keys or route the helper through the forced `fdn-api`/
`fdn-join` account. The client deliberately ignores ordinary SSH configuration,
agents and proxy settings. A plan targets 1-32 computers; split larger changes
into explicit bounded maintenance batches rather than infer fleet qualification.

### Authority, backups and failure handling

The server transaction requires current Founder and paused enrolled target key
generations, exact native source/policy hash and no active task ownership or live
assistance. Foundation upgrades require every active agent paused. Its signed
permit is fixed for 15 minutes; exact replay never extends it.
Immediately before stopping, a helper proves a fresh nonce to the server and
requires its 30-second signed start lease. Workers obtain it through their own
peer-checked identity proxy; Foundation uses the root-only private maintenance
socket. The lease rechecks current parties, key generations, pause and work.
It authorizes admitting the exact maintenance job, not arbitrary future restarts.
Expiry/revocation before admission fails explicitly. Admitted stopped jobs use
their durable receipt and original expiry; they do not regain work authority.

Every helper downloads only the exact pinned repository asset and verifies its
GitHub API ZIP digest, contained manifest, native platform/version/commit and all
payload hashes before stopping. Package/file replacement uses only the policy's
fixed native role/method. Development builds, same-version replacement, source
mismatches, downgrade and arbitrary download origins are rejected.

Stopped-process cold snapshots are age-encrypted using the plan's public
recipient. The private key remains beside the Founder's private plan, never on a
target or in messages/model output. Native snapshots can include server CA keys,
identity state and provider authentication: provision this capability only for
the trusted Founder and keep both backups and recovery key owner-only.
These snapshots and retained immutable releases are recovery evidence, not an
automatically qualified whole-host restore or safe SQL rollback.

Upgrade submission queues private request/result conversations. Each recipient
decides at a safe opportunity, then stops/backs up its own services. Foundation's
completed result precedes dependent agent requests. Actual version/
identity/fence/service checks remain target-owned. From 0.3.19, `upgrade apply`
records a scoped temporary pause and restores only prior AI intent after the
entire exact rollout has typed verified source/backup results and no independent
admission/fence blocker. Current key generations and the exact unchanged pause
must match; preexisting manual intent and newer Founder decisions remain intact.
Failed/uncertain/text-only results, native session fences and legacy/operator
cutovers require explicit Founder reconciliation. A blocked restoration never
changes a completed installation report into failure: Founder gets a private
non-inference reason. Sign-in, scope approval and all work/retry fences remain separate.
Busy/uncertain invocations/reports, changed identities/policy/source, missing
native services and expired permits fail closed. No task retry, fence clearing,
provider upgrade, cloud operation, financial permission or release publication
is implied by a software update request.

After a server installation, the official upgrade receiver waits up to five
minutes for the private maintenance listener to answer a read-only preflight
query. The listener opens after the server initializes its file store. The
receiver then runs `fdn-service doctor` once with a five-minute limit and
checks the running services before and after it. A missing database, TLS or
schema confirmation leaves the install unverified. These checks neither
renew an installation authorization nor extend a caller's shorter deadline.

### Independent native message receiver

Provision one independently supervised maintenance process per fixed policy:

```sh
# Explicit authorized native administrator context, outside the units it stops:
fdn-service request-worker --policy /etc/fdn/updater.json
# Worker counterpart under the policy's authorized updater account:
agent-service request-worker --policy /etc/fdn/updater.json
```

### Supervised worker restart policy

Compatible 0.3.41 source adds a separate Founder-signed service restart, not
upgrade/reset/repair authority. An administrator must deliberately enable
`allow_native_restart:true` in the target's existing protected `role:"agent"`
policy and allow only the fixed `agent-service restart-helper --policy FILE`
operator command. The helper uses that policy's existing installing user,
HOME, private configurations and paired native units; no new OS account,
identity, application slot, package or provider spending is introduced.

The Foundation root maintenance policy optionally pins up to 32
`restart_targets`, using the existing `Target` shape. Example entry (replace
with independently authorized, host-pinned native values):

```json
{
  "role": "agent",
  "target_id": "agent_ACTUAL",
  "platform": "linux-amd64",
  "helper": "/usr/bin/agent-service",
  "policy_file": "/etc/fdn/updater.json",
  "sudo": true,
  "ssh": {
    "host": "10.0.0.2",
    "port": 22,
    "user": "operator",
    "identity_file": "/etc/fdn/restart/operator-key",
    "known_hosts_file": "/etc/fdn/restart/known-hosts"
  }
}
```

Only Foundation's already independently supervised root receiver coordinates
these requests. It works while the target's identity/runner are down; its
operator keys never enter an app, request, provider prompt or public result.
Use an authorized native operator account, never the forced `fdn-api`/`fdn-join`
account. On macOS the fixed helper runs as the existing installing user and
uses that user's already installed GUI LaunchAgents, not root/system services.
No SSH password/host-key prompt, direct app-to-worker route or automatic policy
installation is supported.

The helper accepts bounded protobuf `inspect`, `apply` and `status` only.
Signatures, target key generation, unchanged policy/source and a fresh
nonce-bound server start lease are checked before bounded native effects.
The existing work slot must be free after the actual paired manager stop.
No socket, journal, database, approval or retry fence is removed.
Native start/result receipts and original pending reports stay private and
durable; uncertain service effects cannot be blindly rerun.

The temporary pause can restore only the unchanged recorded prior AI intent
after exact service/identity verification and no independent pending-work/
report/session fence. Preexisting manual mode and newer Founder decisions win.
Failed/expired/uncertain controls require explicit inspection; restarting is
not authentication, task completion or full-host recovery.

Changing either protected policy invalidates old native challenges. Update
server, proxies, clients and independently supervised helpers compatibly;
the additional typed payload changes the locked fingerprint but no SQL/schema/
API/native version number. Policy provisioning and native deployment retain
their separate administrator/Founder authorization.

`--once` inspects/processes at most one available request for bounded checks.
Compatible receivers also service the narrow private preflight inbox without
provider/work-slot admission. Foundation uses the root-private maintenance
socket; workers use their own peer-checked adapter. Exact preflight observations
are persisted before acknowledgement and are replayed without another probe or
challenge rotation. An existing installation's pending maintenance report takes
priority over new preflight.

Configure the independent supervisor to restart on failure (or always). After a
verified activation changes its fixed service binary's source, the old receiver
exits with its pending outbox intact; its new process completes the exact
receipt/report. It never repeats installation to recover a lost report.
Do not invoke this receiver as a child of the identity/runner/Foundation/account
service it must stop. Its private `request-worker.lock` prevents duplicate
receivers; retained `message-inflight.json` and native receipts preserve uncertain
effects. The inflight record retains the exact report before sending, including
its operation/revision/reason and typed verified source/backup/resume-safety
result when completed. Lost or unavailable acknowledgements remain pending
delivery, never a new refusal or permission to repeat installation. Replay the
same report first when the mailbox returns. A restart can report an exact verified
native receipt; an interrupted admission without one fails with a reason and
requires review. Native evidence stays under the administrator's existing policy state.
The Foundation receiver uses only the peer-checked root-private maintenance
socket. Agent receivers use the target's own same-user inbox adapter. Neither
starts a new application identity or exports private keys to a sender.

This receiver performs no AI inference. It accepts only the exact authenticated
Founder permit for that target, refuses invalid authority with a result reason,
waits on preceding result messages, and leaves global mode unchanged.
Failed/deferred/declined prerequisites produce a target defer reply rather than
leaving dependent requests queued indefinitely. Ordinary
model-reviewed work requests wait while paused and use the serial controller,
current task approval/workspace/spending limits. Insistence is a new linked
request, never a force or permission/retry reset. A queued request may expire
before native admission; only an explicit newly authorized request can renew
its proposal. Request/result protocol changes require a compatible coordinated
software rollout; installing source changes does not deploy receivers.

For an explicitly authorized coordinated protocol cutover, the fixed native
helpers may prepare paused targets while the old server can still issue their
fresh start leases, then apply the exact prepared server before dependent
workers. Preserve every signed permit, queued request, cold backup and native
receipt. Restart compatible independently supervised receivers afterward.
From 0.3.27, a receiver can complete its original queued request from the exact
already-verified native receipt without another stop, backup, install or start
lease. A different permit cannot adopt it. This is receipt reconciliation, not
permission to retry an interrupted or merely prepared installation.

From 0.3.46, a paired native job whose services were stopped and whose encrypted
cold backup is durably `prepared` may finish that **same admitted job** after
the 15-minute admission window. The helper rechecks the exact original
permit/challenge/policy, the currently valid pinned CA and signature, and the
actual owner-only cold-backup bytes/digest before installation. It does not
renew a permit, request another lease, repeat backup/stop, adopt a different
proposal or resume uncertain `stopping`/`installing` effects. Missing, changed,
linked or non-private backup evidence requires operator inspection.
Generic tool `prepared` means payload staging **before admission**, so its
first native effects still require an unexpired permit and fresh start lease.

After a lost response, use the same private `upgrade status --input PLAN`.
It works from retained original-Founder evidence plus the separate operator
channel even while Foundation is offline. `prepared` means stopped and backed up,
not installed. `operator-required` plus the original mutating `code` requires
inspection; never blindly repeat apply, erase journals, replace a plan in place
or automatically roll back an upgraded database.

Native tests use synthetic bundles, recording managers and isolated actual-user
files; they do not register host services, upgrade a live host, prove reboot
recovery, certify production security or perform paid inference.

## Ensure operating knowledge is installed

`agent-cli`, `agent-service` and `fdn-service` expose `guide list/show/install`
offline. The isolated `agent-identity` binary instead has offline `--help` for
private `prepare`/`connect`/`serve` and paired `service plan/install/status`.
Run guide installation as the actual owner:

```sh
agent-cli guide install
agent-cli guide show AGENTS.md
agent-cli guide show .agents/skills/foundation-work/SKILL.md
```

Foundation-only hosts can use `fdn-service guide install` and equivalent show
commands. A non-login Foundation service account is not a coding agent; install
the guide separately for the authorized operator account that uses an AI.

Worker `config init` and daemon startup also install/update their own guide.
The managed guide lives below `$HOME/.foundation/guidance`, with immutable
content/source manifests and an atomic `current` link. Portable/Codex discovery
uses `$HOME/.agents/skills`; Copilot discovery also uses `$HOME/.copilot/skills`.
A managed section in HOME's `AGENTS.md` points to the current guide. Existing
instructions and unrelated skills survive. Unmanaged name collisions or changed
managed content cause an explicit conflict, not an overwrite.

Discovery differs by provider/version. The controller additionally embeds bounded
operating guidance in manual and daemon prompts; tool-disabled calls cannot
fetch files and still receive the contract. Skills guide behavior, never grant
authority, run tools, or authenticate automatically.

## Prepare protected accounts and ingress

This is the API/schema 2 software-first implementation contract, not evidence
of a completed native installation. Rootless/recording tests do not qualify
real multi-UID users, sshd, systemd/launchd or reboot behavior. No hardware
adapter, attestation or perfect physical-clone prevention is implemented.

An authorized administrator prepares the unprivileged Foundation account,
private state, ingress group/socket parents and immutable gateway binary.
Workers use their existing installing users, without account provisioning.
Every identity, including
Founder, also gets its **own** Foundation-host SSH account/UID. Never share that
SSH account with another identity or give it a normal shell.

### Agent names and OS accounts

The worker's existing username does not matter. For example, local user `alice`
can install/run both processes and enroll as `Agent1`; Foundation reserves
`agent1` for that identity's SSH ingress on the Foundation host. No local
`agent1`, `fdn-worker` or `fdni_agent1` account is created. UIDs are local to each
host and do not need to match.

| Role | Example account | Boundary |
| --- | --- | --- |
| Worker identity and provider/tool runner | Existing `alice` | Same user/HOME owns keys, workspaces and provider login; owner-only IPC |
| Foundation SSH ingress for Agent1 | `agent1` | Dedicated local UID; forced API/join only, no ordinary shell |
| Foundation server | `fdn` | Separate unprivileged service/database account |

New registration lowercases the agent name, replaces runs outside ASCII
`a-z`, `0-9`, `_`, `-` with `-`, and removes outer `-`. The result must match
`[a-z_][a-z0-9_-]{0,31}` and cannot be `root`; the display name must be one line.
`Agent One` therefore uses `agent-one`. Invalid/oversized names and reserved or
unmanaged account collisions fail explicitly; nothing is truncated, silently
hashed, adopted or renamed. The signed profile's `identity.ssh_user` is the
authoritative chosen Foundation login.

Existing local users are retained and existing Foundation UID/name
reservations, including `fdna_...`, are retained during upgrade/recovery. Do not
rename a live account or move its HOME/state merely to match the new convention.
Matching spellings are for separate hosts, not permission to reuse a runner or
server account as SSH ingress on the same host. Upgrade the root account helper
with the server before new named registrations; the narrow RPCs now carry the
approved username. No database reset, account migration or deployment is implied.

The administrator configures the narrow root account service and forced gateway
before initialization. These are distinct protected configurations:

| Configuration | Fields / boundary |
| --- | --- |
| Account service | Root-owned `platform.AccountServiceConfig`: `socket`, explicit `apply:true`, `accounts` (`platform.AccountOptions`); Unix caller must be the pinned server UID |
| Forced gateway | Root-owned `ingress.ProxyOptions`: `api_socket`, `join_socket`, `server_uid`; selects only the fixed API/join stream under the calling agent UID |

`accounts` uses these exact fields: `state_dir` (private root inventory,
distinct from Foundation state), `policy_dir` (root-controlled public policy),
`gateway_binary` (immutable root-owned absolute binary), `api_socket`,
`join_socket`, `server_uid`, `server_group`, `server_gid`, `ingress_group`,
`ingress_gid`, reserved `uid_min`/`uid_max`, `sshd_config` and `sshd_service`.
Pin the actual server UID/database group, a different ingress-only group and an
approved noncolliding UID range; do not infer them from a display name. The
administrator must include `policy_dir/sshd.conf` in the selected sshd config;
managed account activation checks effective sshd policy before enabling access
and reloads only the explicitly selected native SSH service.

The helper's internal typed provision request is `agent_id`, `username`,
`public_key`, positive key `generation` and optional `reactivate`; disable is
`agent_id`, `username` and positive `generation`. Omission of username preserves
the old ID-derived request convention only; the server supplies the exact
registry-approved username on new requests. These are server-to-root Unix RPC fields, **not new CLI
flags or root methods**. Private inventory retains each generation: stale
lower-generation or same-generation different-key work is rejected before any
OS command; exact same-generation replay is idempotent. A newer disable leaves
a retained tombstone even if the account was never created, preventing an old
queued provision from resurrecting it. Explicit higher-generation fresh-key
recovery retains a provisioned account's UID/name. Registry/request/key/generation
and returned/post-bind/current tuples are checked by the server around the RPC.
Do not repair a generation mismatch by editing inventory, replaying an old key
or guessing a higher generation; use the authorized reconciliation/recovery
route and preserve both inventories/evidence. Root inventory format remains 1
(first/unshipped native format), but every retained account requires positive
int64 `generation`; missing/zero values are rejected, not inferred or reset.
Keyless UID0/GID0 disabled/retiring tombstones for never-provisioned identities
are **not root OS bindings**. Their later fresh higher-generation approval can
allocate only the same identity/name; already provisioned UID/name stay retained.

Use current native types/help, not a generic root runner. The root inventory is
private; gateway policy and authorized public keys are root-controlled. The
account-helper socket is accessible only to the server's own group/UID, not the
agent ingress group. The ingress-only group
must differ from the server's primary database group. The root helper grants
only the pinned server UID supplementary ingress membership and prepares the
protected server-owned/setgid socket parents. Each tunnel account uses only
its ingress primary group, with no database/supplementary groups. Restart with
fresh OS groups or use an explicitly reviewed systemd supplementary-group
definition before init/serve: editing a group file does not change a running
process's groups. Root-reviewed sshd policy
forces `fdn-service gateway --input ROOT_CONFIG`, permits only public-key
`fdn-api`/`fdn-join` stdio, and forbids arbitrary commands, PTYs and all
forwarding. The gateway cannot select root maintenance.

When the gateway configuration omits `max_duration` or sets it to zero,
`fdn-api` streams last at most one hour and `fdn-join` streams last at most
24 hours. The identity service renews 15-minute owner certificates over the
same join connection and normally rotates its device certificate before the
24-hour limit. Closing the join connection every hour would interrupt active
work. An explicit shorter limit still applies. Both routes retain the default
one-minute idle timeout and 64 MiB limit per direction. A temporary network
interruption can be tolerated by an already running execution. Loss of
authority still stops affected work, including during a device rotation.

```sh
# Explicit authorized root operation on Foundation, after reviewing ROOT_CONFIG:
fdn-service accounts serve --input /ROOT/PROTECTED/accounts.json
```

The main server never runs as root. Its API/join listeners use controlled group
Unix sockets with inner TLS. The separate maintenance socket stays below private
0700 state with mode 0600 and accepts root-local recovery only. Do not expose any
of them through TCP, a general-purpose forwarding account or a bearer fallback.

## Prepare Founder and initialize Foundation

As the existing installing user, prepare a private configuration with absolute
`state_dir`/`socket`, distinct identity/runner state and an IPC directory under
that user's HOME. There is no `agent-identity config init` command.
Private `worker_uid`/`worker_gid` may be omitted/zero: native execution derives
the actual user's UID/GID and rejects explicit foreign/legacy values or root.
Private state/configuration is 0700/0600; IPC parent/socket is 0700/0600 with
kernel peer UID/GID checks. Do not create accounts/groups or change HOME mode.

As Founder's existing worker user, with the identity service stopped:

```sh
agent-identity --config /PRIVATE/identity.json prepare \
  --name Founder --output /PUBLIC/founder-request.json
```

Transfer **only the signed public request** through an authenticated channel.
The private SSH/authentication keys stay in that user's private identity state.
They are not exported by preparation or ordinary IPC. As the
unprivileged Foundation account, while the approved root account helper runs:

```sh
fdn-service --config /var/lib/fdn/server.json init \
  --state /var/lib/fdn --founder-request /PUBLIC/founder-request.json \
  --ingress-socket /run/fdn-ingress/api.sock --join-socket /run/fdn-ingress/join.sock \
  --ingress-group INGRESS_GID --account-socket /run/fdn-accounts/accounts.sock
fdn-service --config /var/lib/fdn/server.json doctor
```

`INGRESS_GID` is numeric. Server state/configuration/keys remain 0700/0600.
Initialization returns `initialized`, `changed`, `config`, `ca_file` and the
public `identity`; it has **no** profile-output flag. An authorized operator
assembles an integrity-protected public `config.ConnectionProfile` with that
identity, CA PEM from `ca_file`, `url`, independently pinned `ssh_host`,
`ssh_port` and `known_hosts`. Never establish a host pin by accepting an unknown
key. The URL is the inner TLS origin, not a public TCP/bootstrap endpoint.

From 0.3.21, the separate `file_dir` defaults to `STATE-files`, normally
`/var/lib/fdn-files`. Debian provisioning creates it owned by `fdn`, mode 0711;
custom native layouts require administrator preparation. Ancestors must allow
reader traversal without relaxing private state/HOME. Only exact enrolled
Foundation-host UIDs receive read ACLs on content; no world/group read or write.
Use `init --file-dir ABS` for an explicit new installation path and the same
`file_dir` in service options. `ReadWritePaths` includes only state, this content
directory and configured ingress parents. Existing databases pin their live
content root; a configuration edit cannot adopt another store.
SQL10 startup verifies/materializes SQL9 content and reconciles exact readers
before serving. Back up first and stop old writers for a separately authorized
cutover. Native ACL/materialization failures are blockers, not successful
upgrades. Do not retry blindly, delete old chunks/evidence or downgrade SQL10.

If provisioning is unavailable, initialization retains its config, PKI, receipt
and pending identity and reports a prerequisite failure. Retry the exact
initialization or reconcile through `serve`; do not delete preparation records,
create another Founder or turn on bearer bootstrap.

Use reviewed native service options (absolute paths, role `foundation`, user
`fdn`, OS `linux`, `ingress_group` set to the approved ingress-only group name,
and `ingress_dirs` containing the actual API/join parent paths, e.g. `["/run/fdn-ingress"]`)
to plan and explicitly register the unprivileged server. These fields are
required for native installation: `SupplementaryGroups` supplies ingress access
and `ReadWritePaths` permits socket creation under `ProtectSystem=strict`.

```sh
fdn-service --config /var/lib/fdn/server.json service plan --input service.json
# Explicit OS administrator execution:
fdn-service --config /var/lib/fdn/server.json service install \
  --input service.json --apply
```

Verify actual manager/process owner, source/version, SQLite integrity, Unix
socket ownership/modes, root-helper caller restrictions and pinned SSH/inner TLS.
Registration acceptance is not final health or native qualification.

## Register signed worker keys and attach the runner

### Founder-operated IP/SSH onboarding

Foundation 0.3.15 adds `agent-cli agent add --host IP --user EXISTING_USER
--name NAME [--port PORT --identity-file ABS --via-foundation]`. Run it in an explicitly opened
human terminal as authenticated Founder, preserving `--operation-id` for
inspection. The macOS app's Add agent form hosts that same command in its
protected terminal; non-Founder clients expose no Add agent control and the
CLI/server independently deny enrollment.

Direct SSH requires this IP/port to be reachable from the Founder computer.
From 0.3.39, `--via-foundation` instead uses the existing pinned SSH/mTLS native
transport to relay SSH through Foundation; the Foundation host must be able to
reach the worker. Worker SSH authentication and independent host-key checks stay
end-to-end on Founder. Operator private keys/passwords are never transferred to
the server. Only active Founder can open this bounded native relay; the
root-controlled gateway still accepts only API/join stdio and forbids sshd
forwarding. No extra TCP listener, bastion OS account or root policy change is
required. This is not reverse bootstrap for a worker unreachable from both
computers. New workers still need their own outbound Foundation connection.
The selected route is retained with the operation, never automatically changed.

The new typed relay payload changes the native payload fingerprint. Deploy
compatible server/CLI/identity proxies together under separate upgrade
authorization; API/schema/native version numbers and SQL remain unchanged.

The target must have no existing `.foundation` state and must already provide
its current user's Linux user manager or macOS GUI login domain. This is native
**user** installation, never root/server provisioning or OS-account creation.
Independently verify the first SSH host key; passwords/passphrases stay in the
human PTY. The exact published server version/source is downloaded, verified and
installed in the canonical `~/.foundation/lib/fdn/current` managed archive
layout, not rebuilt on the worker or replaced with latest/Actions artifacts. Keys
remain on the target and only signed public requests/profiles cross SSH. Stage 6
also provisions a user-scoped `method:"archive"` updater policy under
`~/.foundation-updater/<name>/policy.json` (outside backup paths) and starts the
independent `org.foundation.maintenance.<name>` LaunchAgent or
`fdn-maintenance-<name>.service` `request-worker` receiver so subsequent
Founder-authorized `upgrade plan/apply` rollouts require no SSH access.

`agent add-status OPERATION_ID` distinguishes installed, enrolled and connected.
An uncertain native stage requires retained-evidence/operator inspection, not
restarting the wizard, adopting partial state or generating replacement keys.
The raw `agent add-relay OP` helper transports only the original Founder's exact
unfinished relayed operation; it never installs or retries a native stage.
Provider readiness, sign-in, screen/desktop prerequisites, workspace permissions
and approved work remain separate. New workers start in normal ai mode without
an implicit pause; native startup retains the existing controller gates.
Existing workers use the manual registration/
recovery/upgrade procedures below instead of this fresh-install path.

### Explicit public-request registration

For Founder, use the operator-assembled public profile. For a subsequent
computer, its existing installing user first runs `prepare --name Agent1
--output PUBLIC_REQUEST` using its own private service configuration. Founder
alone approves that request:

```sh
agent-cli agent register --input /PUBLIC/agent-request.json \
  --output /PUBLIC/agent-profile.json
```

Delegates cannot register agents, even if they can authorize project work.
Public requests/profiles contain no private keys, but must retain authenticated
provenance/integrity. Exact retries preserve the same request/operation/keys;
public-key collisions and unproved attempts are rejected without banning an
existing owner. A display name or provider login is not enrollment.

As the target's existing worker user, with the identity service stopped for the
offline profile operation:

```sh
agent-identity --config /PRIVATE/identity.json connect \
  --profile /PUBLIC/agent-profile.json
agent-identity --config /PRIVATE/identity.json serve
```

`connect` validates/saves the approved profile; `serve` performs fresh key-bound
activation, obtains the device certificate and maintains `/v1/identity/owner`
over the join channel. Ephemeral owner certificates authorize ordinary API;
the kernel ingress UID, instance/agent/key/owner generations must all agree.
The proxy never returns these certificates/private keys in ordinary IPC replies.
The same OS user owns the files; this is not isolation from its own tools.

As that **same existing user**, initialize the runner's local proxy binding:

```sh
agent-cli --config /PRIVATE/agent.json config init \
  --state /PRIVATE/runner-state --identity-socket /OWNED_HOME/.local/state/fdn-ipc/identity.sock \
  --workspace-root /OWNED/workspaces
agent-cli --config /PRIVATE/agent.json connect
agent-cli --config /PRIVATE/agent.json agent identity
agent-cli --config /PRIVATE/agent.json doctor
```

The runner retains only public AgentID. Verify matching identity/role/account
bindings, owner state and current authoritative mode. Founder starts manual;
regular agents run ai unless Founder explicitly pauses them. Installation,
provider sign-in and local workspace-tool grants are still separate.

## Native identity and runner services

There are two processes under the **same existing installing user**:
`agent-identity --config PRIVATE_CONFIG serve` and
`agent-service --config RUNNER_CONFIG serve`. Their paired lifecycle
uses **no `--config` or enrollment**:

```sh
agent-identity service plan --input /PROTECTED/identity-services.json
# As the existing installing user, without sudo:
agent-identity service install --input /PROTECTED/identity-services.json --apply
agent-identity service status --input /PROTECTED/identity-services.json
```

`plan` is read-only; `install` requires explicit `--apply` as the existing user;
`status` uses that same user without root or an apply flag. Input is a protected options file,
not stdin. This is different from the runner-only `agent-cli service` interface.
Neither command creates accounts/groups, changes the user's HOME permissions,
sets a no-login shell, enables linger or switches users. The user's native
manager/login domain must already be available.

New user-owned files share one private `$HOME/.foundation` directory:
`config/{agent,identity}.json`, runner `state`, key `identity`, IPC `run`,
`workspaces`, managed command `bin`, and `guidance`. `config init` selects that
runner state, workspace root and identity socket by default. Identity private
commands still require their explicit configuration. Native service definitions,
shell login profiles and tool discovery links retain their platform-required
locations. System Foundation server/account state does not move.
Explicit current-format paths remain valid and are not rewritten.

`platform.IdentityServiceOptions` uses these exact JSON fields:

| Fields | Contract |
| --- | --- |
| `os`, `name` | Native `linux`/`darwin` (OS defaults to current); stable installation name, not an OS account selector |
| `user`, `uid`, `gid`, `home` | Optional defaults from the actual OS account; native install/status must match that existing non-root user, independently of agent name |
| `identity_binary`, `worker_binary` | Protected absolute paired `agent-identity`/`agent-service` binaries in the same directory; owned by the user or root |
| `identity_config`, `worker_config` | Preexisting owner-only 0600 files under the same existing HOME; planned state/socket bindings must agree |
| `state_dir`, `worker_state_dir` | Distinct private 0700 directories under that HOME; identity key state can be a fresh generation-specific directory |
| `socket_dir` | Distinct user-owned 0700 IPC parent under that HOME, separate from state directories; proxy socket 0600 |
| `identity_definition`, `worker_definition` | Exact per-user native paths below; no system-service/root write targets |

No special account marker, named primary group, supplementary membership or
private 0700 HOME is required. The existing HOME remains unchanged. Configurations
and private state must already exist as this user; missing/untrusted state is an
explicit failure. Service options accept only the current single-user fields;
they never create accounts, move keys or change ownership. Older layouts and
server databases below SQL5 fail closed unchanged.

| Native OS | Exact definition paths (`NAME`, `HOME` are plan values) |
| --- | --- |
| Linux identity | `HOME/.config/systemd/user/fdn-identity-NAME.service` |
| Linux runner | `HOME/.config/systemd/user/fdn-worker-NAME.service` |
| macOS identity | `HOME/Library/LaunchAgents/org.foundation.identity.NAME.plist` |
| macOS runner | `HOME/Library/LaunchAgents/org.foundation.runner.NAME.plist` |

Linux registers **both** with `systemctl --user` and the actual user's existing
bus. A missing manager/bus fails before service-definition writes; optional
logout persistence is a separately authorized native prerequisite. No
`loginctl enable-linger`, system `user@UID` start, root helper or `runuser` is
invoked by installation.

macOS registers **both** LaunchAgents in `gui/UID` as the existing logged-in
user. It creates no hidden account or LaunchDaemon and invokes no `sudo` or
`launchctl asuser`. Missing GUI/login domains are explicit prerequisites;
registration grants no desktop/TCC consent. From 0.3.52, the GUI availability
probe discards unparsed whole-domain stdout, so large valid domains do not
hit the parsed-unit capture limit. Its 30-second deadline, real command-failure
checks and 8 KiB stderr bound remain enforced before definition writes.
Parsed service status retains its strict 64 KiB capture/parsing bound.
Recording fixtures do not qualify
live native manager, desktop or reboot behavior. Windows service/IPC support
is still separate, unimplemented work.

After explicit registration, verify status and the runner's own identity/health:

```sh
agent-cli --config /PRIVATE/agent.json agent identity
agent-cli --config /PRIVATE/agent.json doctor
```

Mode is the single automatic-work control. Ordinary `ai` mode is not spending
permission, provider authentication, readiness or a workspace tool grant.
Configure/approve each independently. Set an explicit local workspace grant
with `workspace bind --path OWNED_DIR --allow-tools`, or authorize generated
owned project directories through `--allow-workspace-tools`.

All non-Founder workers are unattended: no workflow may wait for a person at
the target. Only an authenticated Founder request may pause/resume their global
mode. From Founder use `agent mode AGENT --input FILE` with mode and reason;
the worker mirrors the server decision and handles cancellation automatically.
Targets and delegates cannot self-set manual or bypass it with manual work.
`mode set ai|manual` is now Founder-only for its own mode, not a local worker
override. Real OS emergency stops remain OS actions, not a fabricated mode grant.

Upgrade Foundation before workers: API/schema is 2, native message protocol 2,
server SQLite migration 7 (SQL6 notes and SQL7 Founder device bindings from SQL5),
local SQLite remains 1. Existing server databases must already be SQL5 or a
newer supported version; older state is rejected without modification.
New enrollment uses signed `agent register`, while `connect` attaches that
same enrolled identity through its private proxy. Current configurations,
knowledge, journals, bindings and outbox are retained. Never copy another
computer's keys or reset its database to bypass an incompatibility.
Note-aware workers require the server's note-context query; missing context is
a visible prerequisite failure, not permission to work without company/project/
agent guidance. Existing in-flight journals retain their original snapshots.
An older SQL5/SQL6 binary cannot open SQL7; preserve a compatible recovery point
rather than assuming an automatic database rollback.

The binary transport is a clean cutover, not an HTTP compatibility window.
Replace all four compatible binaries and their guide, then verify the actual
Foundation, identity-service and runner versions before resuming approved work.
Native coordination uses protobuf sessions over SSH/mTLS/Unix IPC, including
owner control, relays and narrow root maintenance/provisioning. Existing HTTPS
origin settings identify TLS trust/server naming; they do not expose an HTTP
service. Browser-facing and third-party vendor protocols remain separate.
Keep current certificate/owner-generation proofs until OS-only admission has
passed independent native stale-session/recovery qualification. A source build
or an authorized clean deployment does not by itself justify an unidentified
state-directory wipe.

Existing Founder defaults to manual, regular agents to ai. An unexplained old
local manual pause is blocked rather than silently resumed; Founder explicitly
reconciles it. Old servers without authoritative mode/identity metadata cannot
run a new worker.

## Concise public activity status

Use `agent list`, `agent show AGENT_ID` or the current caller's `status` to inspect
`status.text`, source/state, publication/observation timestamps and stale flag.
All active agents can see this intentional non-secret publication; it does not
broaden private diagnostics/messages or certify health/completion. Local `work
status` also provides immediate safe `activity_text` while publication is
coalesced.

Controller summaries require no inference: “Reviewing task scope”, “Replying to a
message”, “Waiting for clarification”, “Paused by Founder”. Normal text changes
publish no more than once per60 seconds, unchanged text is suppressed and rapid
changes coalesce to the latest. Meaningful blocked/paused/recovery transitions
can publish promptly through the existing health transport/monitor. Bookkeeping
polls and idle heartbeats do not indicate business progress.

For deliberate self-authored progress during authorized tool-enabled work:

```json
{"text":"Checking parser edge cases"}
```

```sh
agent-cli --config /PRIVATE/agent.json --operation-id progress-001 \
  agent status --input FILE
```

Only the same enrolled agent may publish; no target/priority/time/mode override
exists, including for Founder. Keep text single-line, concise (max160 characters)
and safe for the whole team. Empty text restores automatic wording. Authored notes
are scoped to current activity and cannot hide a later pause/block/completion.
`pending`/`next_update_at` is throttled publication, not a failed model/task call.
Do not repeatedly publish identical text, call models just for status, or disclose
credentials, private paths, message details or raw logs. Status does not grant
permissions, acknowledge reading, or resume automation. Preserve missing/stale
observations and use authorized diagnostics for the real blocker.

## Explicit message read acknowledgements

Peeking is not acknowledging reading. `message show`, `message inbox`,
`message diagnose`, delivery and reply handling remain passive with respect to
`read_at`. When the recipient deliberately finishes reading, use its own enrolled
identity and a stable operation:

```sh
agent-cli --config /PRIVATE/recipient-agent.json \
  --operation-id message-read-001 message read MESSAGE_ID
```

The first server UTC read timestamp appears to the message parties in `message
show`/`message diagnose`; no timestamp means no explicit acknowledgement, not
proof of unreadness. No timestamp input, reset, sender override, state change,
reply request or historical backfill exists. A tool-disabled direct-message model
can explicitly return optional `message_read:true`; omitted/false stays a peek,
even when it sends a reply. The controller must not manufacture that decision.
Install the server/read endpoint and matched identity proxy before updated
workers; a lost acknowledgement retains/replays the exact prepared result rather
than triggering another model call. This is not task approval, comprehension or
session consent.

## Read-only worker and reply diagnostics

Use the existing enrolled identity and private configuration:

```sh
agent-cli --config /PRIVATE/agent.json agent diagnose AGENT_ID
agent-cli --config /PRIVATE/agent.json message diagnose MESSAGE_ID
agent-cli --config /PRIVATE/agent.json work status
agent-cli --config /PRIVATE/agent.json service status
```

The private identity proxy must forward both diagnostic GET routes and the exact
Founder/target operation routes described below. An authorized future rollout
must include the matching `agent-identity` service as well as CLI/runner/server;
an older proxy's route denial is not a provider sign-in failure. Never work around
it by relaxing transport controls or copying identity credentials. These source
changes alone do not deploy or restart any service.

General agent diagnosis is Founder/self only; project delegation alone does not
grant it. A message diagnosis is private to its sender/recipient, even when
Founder asks. Both default diagnose commands accept exactly one ID and fetch saved
observations without provider probes or actions; only agent diagnosis additionally
accepts the explicit Founder-only `--refresh` write below. Use scoped alert messages for
delegate triage, not another conversation's message IDs or private worker data.

Inspect `health`, observation/receipt age, effective mode/provider/model and
configured `preferred_provider`, timestamped authentication readiness,
phase/action/start/deadline, separate loop/progress clocks, pending reports,
blockers and safe timestamped component problem codes. Sequence counts phase
transitions, not polling; a fresh snapshot can keep the same sequence. Sequence
0 before a first controller step remains unknown, not healthy. Idle polling and
heartbeats do not prove task progress. A finished login command is not a readiness
observation; a current observation for one provider does not authenticate another.
Unknown/stale data needs the reported inspection step, not a green fallback.

Workers piggyback optional version-1 health on their 30-second heartbeat; old
heartbeat bodies and the `Agent` result remain compatible. The server's non-AI
watchdog runs without worker cooperation, including for manual Founder. Defaults
are 90 seconds without heartbeat/report, a phase deadline plus 30 seconds, and
120 seconds for an eligible unexplained queued requested reply. Founder pause,
normal idle, no requested response and work within its declared deadline are not
stuck failures. Differentiate no requested response, queued/shared-slot waiting,
generating, blocked, awaiting delivery and handled through observed lifecycle
`state`, not lower-level `stage`. For example, `state:"generating"` and
`stage:"invoking"` can appear while the provider invocation is still pending,
with a worker heartbeat reporting the matching action/deadline; blocked recipient
observations use `state:"blocked"`, `stage:"recipient"`. Neither field proves an
authoritative receipt or AI completion. A handled receipt alone does not establish
an AI reply; inspect the private conversation and actual receipt when authorized.

### Repeated controller failures

An execution pause can omit private resume notes. The worker checkpoints
against the durable journal and keeps a pause without a question or usable
checkpoint unsafe to retry. A malformed unapplied result settles as a
fenced failure. The worker preserves any partial writes and keeps ownership
until the matching accepted or stale receipt arrives. Check whether the
task alone is paused before intervening on the agent.

The worker and server each accept optional `controller_limits` in their
own configuration. Defaults are shown below. Omitted or zero fields select
the corresponding default. Set an override from 1 through 32. Install a
reader supporting this option before adding it to a strict configuration.

```json
{"controller_limits":{"deterministic":3,"transient":5,"prerequisite":3,"infrastructure":2}}
```

The worker shares an attempt count across errors on one unchanged operation.
A second failed attempt starts a five-second delay, doubling to 160 seconds.
At the limit, deterministic replays stop. Transient outages, missing
prerequisites and infrastructure faults move to five-minute checks. An
uncertain provider process always requires evidence of shutdown. Retry
limits cannot grant permission to run it again. A new version can recheck
saved work under the same claim and receipt rules.

The server counts only distinct observed failed steps. It can also report
`controller-stalled` if the same deterministic hold persists across fresh
observations for `work_supervision.investigate_after_seconds` (default 300).
This catches workers that already stopped replaying. The server does not
dispatch work or infer missing attempts. Older workers can report the same
existing health fields, but require an upgrade for local retry limits.

Inspect `work status` and the matching task, pending reports and run history.
Restore missing prerequisites or service health before rechecking. If a
receipt is missing, verify delivery of the original operation. Explicit
`work run` can recheck retained work and can also start eligible work when
nothing remains pending. Use it only with authorization. Keep the original
journal and outbox. Verify uncertain effects before any new attempt.

### Health notifications

Protected health alerts/recovery notices are ordinary server-created private
messages with `response_requested:false`. They route to active Founder/current
task delegates only where scoped, dedupe by incident/cause/action, survive
polling/restart and notify observed recovery. They cannot be forged through
`message send`. Health incidents are independent of 15-minute sign-in notices:
monitoring does not renew those notices or start login, a session, inference,
retry, resume or recovery. After sign-in, Founder pause, open/uncertain sessions,
uncertain invocation, a different selected/required provider and permission/report
blockers still require their own authorized resolution. Never erase journals,
clear fences or reboot active work to make a health check pass.

If Foundation itself is down, its watchdog cannot guarantee detection/delivery.
Keep native service/process and outside control-plane monitoring; no successful
local diagnostic or fixture result is live Agent1/deployment qualification.

### Independent controller watchdog

After the worker upgrade, the installed `agent-service serve` remains the
native systemd or launchd service. It supervises one direct child of the same
binary under the same account. No extra unit, listener, credential, provider,
or project setup is needed. The child runs the controller and holds the
existing daemon lock. It cancels on loss of the private parent socket.
An ordinary service stop forwards termination to the child and joins it.
Embedded clients and one-off CLI commands do not create a watchdog.

The scheduling loop signals its parent while it advances and every 20 seconds
while idle. These signals do not count as work progress. Supervision starts
with the first loop signal. Unlocked provider housekeeping suspends the
check. After three minutes of silence the parent checks every 30 seconds.
It requires the same local configuration and identity, fresh authenticated
non-Founder AI authority, no owned claims or active target sessions, and
exclusive mode, reset, upgrade and configuration locks. Pending journals
or reports, session fences, maintenance, manual mode, unknown evidence
and an unavailable server prevent intervention.

The parent normally requires a completed idle or controller-error step
and an exclusive work lock. It also detects a freeze during the controller's
read-only identity, ownership and session checks. For those checks the child
already holds the work lock. It cannot proceed to other work until the
parent acknowledges that the read finished. Intervention requires an
expired checking deadline, no active action and an uninterrupted read.
Other occupied work slots require independent inspection, including any
provider execution, claim, report or reconciliation in progress.

For a confirmed safe stall, the parent records the attempt durably before
requesting termination. After ten seconds it may force-stop only its own
unresponsive child while still excluding new work. The parent joins the
child and exits with failure so the existing native manager relaunches the
service. A manually launched foreground service needs a new launch on exit.
The watchdog never signals a stored PID, changes mode, clears a hold,
retires a journal, approves work or resets retry counters.

At most two watchdog restarts are allowed per rolling hour, at least ten
minutes apart. `agent-service status` and `agent-cli work status` show
`watchdog.restart_attempts` as Unix seconds when attempts exist. Each
entry records when the watchdog reserved a restart. A malformed private
`controller-watchdog.json` blocks automatic restarts. Inspect the service
log and verify fresh controller health and new work progress after a restart.
Use Founder diagnostics when the guard cannot establish safe recovery.

### Supervise queues independently of worker heartbeats

Foundation checks for outstanding work decisions, due standing assignments
and ready tasks on each server health sweep. A `work-stalled` incident uses
server time from the first observation of waiting work. The clock resets on
a completed action or a changed queue target. Repeated attempts, phase updates
and output from a provider do not count as completion. Manual pauses, live
invocations, active sessions and safety holds keep their own monitoring rules.

The default thresholds need no configuration change. To customize them after
the server upgrade, add this optional object to the server configuration.
Set all three values in increasing order, in positive seconds from the same
observation. The service reads them at startup.

```json
{
  "work_supervision": {
    "investigate_after_seconds": 300,
    "notify_after_seconds": 600,
    "escalate_after_seconds": 1200
  }
}
```

At five minutes the server records a diagnostic. At ten minutes it checks
independent delegate coverage and privately notifies an available delegate
when authorized. If the queue still has no progress at twenty minutes, it
escalates to another eligible delegate or the active Founder. Delegate
coverage notices route to the recipient controller for one deduplicated,
server-scoped inspection task while keeping ordinary informational health
notices suppressed; Founder escalations remain informational. A blocked,
paused, busy or unobserved delegate cannot receive this notice. Each
notice is recorded with the observation so restarting the service cannot
repeat it. These observations grant no approval, retry or reassignment.

Send task execution requests only for eligible individual tasks. For a
recurring schedule, select the current occurrence. The server checks readiness,
assignment and blockers both before delivery and when the recipient accepts.
The recipient can still defer or decline an older ineligible request.

### Phase-invalid task reviews and independent inbox progress

A provider can finish a tool-disabled scope review yet return the wrong outcome
(e.g. `reviewed`, which belongs to onboarding/verification, instead of
`clear`/`blocked`/`paused`). This is a response-contract failure, not sign-out or
proof that execution occurred. The controller preserves the original response
and exposes its `reply-rejected` journal in `work status` `text_response_blocks`.
In AI mode an unapplied tool-disabled review can receive two bounded
corrections within the existing three-attempt planning budget. A permanent
or exhausted failure sends a protected `provider-response` notice. Other
eligible work can continue while this operation waits.

Inspect the exact private journal reference and current work. Only after native
confirmation that its owned processes stopped, an authorized operator can use
`agent-cli work recover --journal EXACT_INVOCATION --acknowledge-stopped` for one
explicit fresh review authorization. Preserve rejected evidence; do not coerce
outcomes, delete state or change a task merely to make the fence disappear.
Founder session repair does not recover journals or authorize this retry. Keep
mode and existing task/spending approvals unchanged. A restarted poll/new work-run
operation is not fresh retry authority, and uncertain/possibly applied work keeps
its original stricter fence.

### Automatic session recovery before operator escalation

The target normally cleans up its own interactive endpoint and retires the
matching fence without a human interruption. Transient cleanup failures are
retried with bounded native calls and 1-30-second exponential backoff. The
server waits 30 seconds from its first observation before sending a session-fence
health alert, allowing transient recovery without interrupting Founder. The
worker holds the same work slot while recovering, so no inference or second
session overlaps uncertain cleanup. No-process tmux startup failures retain the
real startup error but do not strand a session fence.

New tmux attempts record target/session/fence generation, private socket and
kernel process ownership before use. A restarted manager can replay cleanup for
a closing or server-confirmed terminal attempt; recorded native exit evidence
also handles stale sockets. Changed process start identity, UID/group,
generation, target or socket type blocks adoption. A genuinely active session
is not stopped merely because automation wants to run.

After proving cleanup, the exact fingerprint is retired atomically with a
private receipt and the worker reconsiders eligible ai work. There is no login/
model retry, mode change, approval/budget reset, identity recovery or native
service restart. Founder pause remains paused.

Only unknown/legacy ownership, incomplete launch identity, unavailable current
authority or persistently unprovable cleanup needs operator escalation. Preserve
native ownership records, fences and journals during upgrades/recovery; never
delete a lock or manufacture a cleanup assertion. The procedure below is the
explicit fallback, not the normal operating requirement.

### Founder refresh and exact closed-session recovery

Use the existing Founder configuration; no keys or credentials move to the target:

```sh
agent-cli --config /PRIVATE/founder-agent.json \
  --operation-id diagnostic-refresh-001 agent diagnose AGENT_ID --refresh
agent-cli --config /PRIVATE/founder-agent.json agent operation REFRESH_REQUEST_ID
```

Submission returns a durable operation, initially `queued`, not a fresh successful
check. `REFRESH_REQUEST_ID` is the returned `data.id`, not the envelope's stable
write `operation_id`. Both refresh and repair use the same `agent operation`
lookup; there is no wait/provider/inference/shell option or separate inspect path.
`checking` is still pending; `refreshed` is a bounded safe observation,
`recovered` is exact fence retirement, and `rejected`, `operator-required` or
`expired` require following the safe result rather than claiming recovery.
Every operation expires at its immutable server-clock creation time plus 900
seconds. `server_observed_at` projects current server time on lookup;
`result.captured_at` retains a conservative server-time capture bound from a fresh
server response and monotonic request-start/round-trip timing, separate from target
UTC inspection/provider/health observations. Use the server-clock capture/expiry
fields, not skewed target observation times, for operation freshness/lifespan.
Reading an operation never renews it or changes its immutable fingerprint. These
clocks are distinct from sign-in-notice expiry, provider readiness and live-session
lifetimes. Offline/dead daemons can leave the operation queued until expired;
there is no remote native restart authority.

The independent non-inference worker control loop handles controls even while
paused/fenced/busy, without normal model admission. Provider observation is
freshly timestamped separately from in-flight health/phase. Credentials present
but unverified do not establish vendor usability; `ready` is an observation,
not a paid inference or work-progress test. Refresh renews no sign-in notice,
starts no login/session/model and changes no mode or grants.

For a reported closed-session fence, inspect the fresh operation's
`result.observation.session_fence`. Copy the exact `session_id` and `fingerprint`
into a private JSON input (`expected_fence` is the copied lowercase SHA256):

```json
{
  "session_id": "SESSION_ID_FROM_REFRESH",
  "expected_fence": "SHA256_FROM_REFRESH",
  "reason": "Recover the exact observed closed session"
}
```

```sh
agent-cli --config /PRIVATE/founder-agent.json \
  --operation-id closed-session-repair-001 agent repair AGENT_ID \
  --input /PRIVATE/session-recovery.json
agent-cli --config /PRIVATE/founder-agent.json agent operation REPAIR_REQUEST_ID
agent-cli --config /PRIVATE/founder-agent.json agent diagnose AGENT_ID
```

The target independently rechecks the exact current fence, key generations,
server-confirmed terminal session and free shared `work.lock`, using existing
durable native `CleanupProven` evidence. No remote `--acknowledge-stopped` or
caller assertion of proof is accepted. Clearing the matching eligible fence and
recording the final local receipt are atomic; network uncertainty replays that
receipt, not another mutation. Keep the original operation ID/input unchanged.

**Legacy limitation:** old/unproven fences without native ownership records return
`operator-required`. Process absence/name/PID scans are not substituted for native
proof. The original Agent1 fence may still require explicit authorized native
inspection and the existing exact local session stopped-process acknowledgement.
Automatic cleanup never invents missing legacy ownership. It does not clear journals,
retry inference, stop arbitrary processes, erase evidence, recover identity or
restart a native service. Active sessions, busy slots, changed fingerprints and
stale generations fail closed. `agent recover` still means fresh-key identity
recovery.

Recovery never bypasses Founder pause or changes task/spending/retry authority.
Previously approved `ai` work may resume only if all independent fences permit;
manual remains manual. After the operation finishes, diagnose again and observe
actual progress rather than interpreting `automation_may_resume` as execution.
Protected server-only controls/results (`response_requested:false`) cannot be
forged/settled by ordinary message send/receipt and confer no unrelated private
session/message access. Safe results omit stdout/raw errors, process arguments,
credentials and workspace paths. See the complete
[command contract](COMMANDS.md#founder-diagnostic-refresh-and-exact-closed-session-recovery).

## Founder runtime reset

For an explicitly requested runtime reset, use the installed Founder CLI's
`agent reset AGENT_ID --input FILE` with a non-secret `reason`, stable operation
ID and the same retained input after uncertainty. Only Founder may submit it;
Founder can also target itself. Inspect `agent operation REQUEST_ID` and then
`agent diagnose AGENT_ID`; queued acceptance is not execution.

Reset cancels/joins work and sessions owned by the responsive target daemon,
retries exact owned cleanup and reinitializes its in-process supervisor/work
scheduling. It preserves identity, provider sign-in, mode, notes, workspaces,
history, journals/outbox and retry authority. It is not a native service restart,
factory reset, reenrollment or login. Recognized terminal legacy tmux endpoints
receive native cleanup during reset: the target verifies the private exact
socket/inode and kernel endpoint ownership, stops only verified native resources,
preserves the retired socket and records new exact cleanup proof before clearing
the fence. It does not merely require an ownership journal that old versions
never wrote. Linux requires `/proc` and macOS bounded `/usr/sbin/lsof` plus native
Unix peer checks; missing inspection capability fails explicitly.
Foreign/replaced or genuinely unprovable resources, another process's occupied
slot, uncertainty, prepared results, undelivered reports and maintenance remain
`operator-required`; no evidence is deleted to force success. An offline
daemon cannot run reset and the fixed 15-minute request may expire.

The final success state is `reset`; a started reset without a final durable
receipt returns `reset-interrupted` on replay rather than cancelling newer work.
The [complete command contract](COMMANDS.md#founder-only-runtime-reset) explains
inputs, preserved state, bounded cleanup, exact replay and evidence limits.
Reset requires a version supporting this command, route and target control.
Its reason-only payload preserves the current native handshake fingerprint.

## Providers and protected handoffs

Install exact approved versions or explicitly update through the CLI. Managed
Codex/Copilot staging disables install scripts, locks integrity and verifies npm
registry signatures. Antigravity stages only the official standalone CLI asset,
checks its independent GitHub SHA256/platform/version and extracts one native
executable; it is not claimed npm-signed or attested. All adapters must pass
required capability checks before activation; failures retain the prior source.
Do not bypass checks with a guessed executable or Antigravity IDE launcher.

Read `provider status`. Codex credentials-present-unverified is not proof of
live authentication and is excluded from authenticated app choices. Copilot
uses bounded read-only auth/model RPC; Antigravity uses only ACP session admission,
model metadata and close. None of these status checks invokes paid inference.

Providers are installed in private version directories, not globally with npm.
Install/update and daemon startup expose stable `codex`/`copilot`/`agy` commands in the
account's `.foundation/bin` and preserve a managed PATH block in its login profile.
Verify the actual login shell with `command -v codex`, `command -v copilot`,
`codex --version`, and `copilot --version`, not only absolute managed paths.
For older installations run `agent-cli --config FILE provider link` as the worker
and reconnect (or export `.foundation/bin` in the current shell). Never use global
reinstallation or another account's credentials to fix a PATH omission.
Launchers resolve the active version on each call; interactive native sessions
share the local slot and require the human's terminal. Version/help probes are
non-inference checks.
Copilot's self-updater stays disabled in native and remote login launches; all
version changes use Foundation's verified provider install/update path.

### Managed provider storage

With `automatic_provider_updates` enabled, an AI worker can retire one
superseded Codex or Copilot build after a successful automatic update.
The worker keeps the active build and checks the previous build's exact
version and required command options before removing anything. It never
switches back automatically.

Each provider has an owner-only `automatic-builds.json` beside `active.json`.
It records installation directory names, fingerprints and whether the
worker installed each build automatically. A build must move from current
to fallback in this record before a later update can remove it. Existing
copies without this history and explicit installs remain protected. A
directory name or modification time alone cannot authorize removal.

Cleanup holds the work slot. Pending work or reports, maintenance or session
fences, executable overrides, a changed installation, a detected link or
process using the provider, or an inconclusive check can leave extra copies.
Cleanup also skips workers with workspace bindings outside the scanned
home and workspace roots, including disabled bindings.
An interrupted cleanup may leave a private `.retiring-*` directory for
operator inspection. Keep uncertain copies until their ownership and use
are known. Cleanup leaves sign-ins, workspaces, provider caches and native
upgrade backups alone. Explicit `provider install` and `provider update`
do not run this cleanup.

### Protected sign-in

Before sign-in, inspect mode/current work and spending authority. Founder is the
human-help coordinator; never expect a local human at a non-Founder worker.
Delegates may be AI agents and can arrange authorized automated steps, but must
route human-only credential/consent actions to Founder. If authentication could
unlock unapproved inference, Founder explicitly requests manual mode on the
target and later explicitly resumes it. No delegate or target changes mode.
For Codex, use the [protected login chooser](COMMANDS.md#codex-account-or-api-key)
on the worker. Return selects account sign-in. Option 2, when available,
accepts an OpenAI API key at the hidden prompt. Codex stores it in the
worker's native profile, replacing that profile's previous login. API usage
is billed separately. Keep the same OS account and `CODEX_HOME` for sign-in
and work. The key never belongs in a deployment plan or Foundation message.
Copilot prefers device-code login and keeps self-update disabled.
Antigravity offers a masked Gemini key or Google OAuth. The terminal
checks supported login flags first. A failed probe starts no login.

Displaying the provider's sign-in screen, public verification URL and one-time
prompt to the authorized human through the approved terminal/session is allowed;
that expected sign-in display is not itself a privacy violation. Public generic
verification URLs/instructions may be included in help messages. This is not
permission to publish tokens, passwords, cookies, credential files, secret-bearing
URLs or unredacted credential transcripts; keep one-time codes in the human-only
flow and never copy another account's credentials. Only the human completes
credential/consent steps. Display permission does not authorize login/inference.

Missing authentication is not only a local log entry. Before a selected
provider invocation (including initial capability review), the controller
durably requests sign-in from the active Founder and any relevant task-project
delegates. The protected private message contains the target/provider/request
references, supported human-terminal commands and explicit consent/spending
boundaries. It expires 15 minutes after creation; unchanged polling, delivery
or restart does not extend it. A new requested action can ask again under its
own stable action key. Assigned work, requested messages and mentions are checked
before onboarding, so an expired computer-local notice cannot hide a new task. It does not need a model, create a session,
assume target consent, change mode or perform login.

Read the request from Founder's `message inbox` or `message show MESSAGE` using
Founder's own identity, including when Founder is manual. Agent1's `work status`
shows `authentication_requests`, delivery/message references and any unresolved
delivery failure. The same episode/proposal replays after reconnect or a lost
acknowledgement instead of spamming new requests. Unknown provider status stays
an explicit diagnostic, not a guessed sign-in request. Acknowledgement is not
authentication; a successful readiness observation resolves the local episode
without editing the recipient's old message receipt.

After expiry—or to switch accounts/API keys on an already signed-in provider—Founder
uses `agent request-sign-in AGENT --input FILE`, supplying `provider`
(`codex`, `copilot` or `antigravity`), a non-secret `reason` and optional matching
`project_id`. Use a stable new operation ID for this intentional refresh; reuse it
for an uncertain retry. The server queues a protected urgent control, also valid
for 15 minutes. The unattended target processes it under its own identity,
including in manual mode, probes the provider read-only, and sends a fresh
superseding sign-in handoff notice unless provider status is unknown/unavailable.
Check the control's receipt and the target's work status; an offline/fenced target
may need another explicit request after control expiry.
Workspace/provider-access/task-authority/retry-approval blockers also send
protected `permission` help to Founder/current relevant project delegates, with
public references and no raw errors/private paths. Inspect `permission_requests`
in work status. New requested actions can ask again; pending deliveries retain
the same operation. After a provider fails mid-work, an explicit sign-out in a
fresh readiness probe produces help, but uncertainty/report/retry fences remain.
No login, provider/device-code renewal, mode change, model call or assistance
session is initiated. Assistance authorization remains separate: delegate grants
expire within 24 hours, while Founder-only legacy human-help grants may persist.
Live connections and provider codes have their own expiry.

Founder authorizes assistance once with `assistance grant --input FILE`. Scope
is the exact requester/target, tmux/VNC, authentication/terminal purpose, optional
provider, and optional project. Explicit computer-local grants work before a
project exists; project-scoped grants additionally require current project
authority. The requester may be an AI delegate, not a presumed human.

Founder-only legacy human-help grants may have no timed expiry. Non-Founder
requesters require explicit duration_seconds 1..86400; old unbounded delegate
records are preserved but cannot authorize access. No session consumes or renews
an approval. Reuse
`assistance open GRANT --provider codex` on the authorized requester's computer
without reauthorization; the unattended target prepares the granted session.
Only the protected UI itself requires Founder-coordinated human participation.
Opening is a launch action, not another consent/authorization decision.

Live connections remain bounded to 60-900 seconds, close on expiry/revocation,
and recheck active identities, scope and current project authority. Restart
closes routes, not the grant. Closing a connection does not revoke future access;
`assistance revoke GRANT --input FILE` does. Broad terminal access needs its own
explicit purpose grant; authentication permission is not a shell grant. Existing
no-grant per-session consent is retained only for Founder targets.

For ongoing execution use [unified sharing](COMMANDS.md#unified-live-sharing),
not legacy interactive assistance. Founder viewing requires no grant or mode
change; a delegate needs a server-fixed approval of at most 24 hours. Install
tmux through the authorized native operator and configure actual screen capture/
authenticated loopback VNC profiles. For unattended VNC, optionally provision a
same-user 0600 plaintext 1..8 byte password file and reference its absolute path
as `vnc_password_file` on that screen. It is not an encrypted vncpasswd database.
Foundation authenticates the backend locally and relays only authorized view data.
Do not disclose the file/value to requester agents or put it in shared notes.
No viewer may install/unlock a desktop or change OS capture permission.

From 0.3.28, long current state paths keep their existing private socket/record
namespace. tmux binds/connects using the socket basename from its owned parent
directory when the absolute address would exceed the native Unix limit; the
requested shell/workspace directory is preserved explicitly. No identity,
state, workspace or old ownership evidence is moved, renamed or cleared.

### Display-equipped agents and browser VNC

VNC is conditional on an actual physical/virtual desktop, never on a VM display
hardware flag alone. `screen list` and the published public screen inventory must
report actual ready screens before VNC is requested. Headless agents keep an
empty screen inventory; do not silently create a desktop on them. A headless
Founder can still coordinate/view another agent through an SSH-forwarded browser
viewer without gaining its application identity.

As an authorized OS operator, prepare a native desktop and authenticated
loopback-only VNC backend under the same dedicated runner account that owns the
apps/provider state. Keep the identity-service account/HOME/keys separate. Use
trusted signed OS packages, not downloaded root scripts. Linux can use distinct
virtual desktops or monitor-scoped capture; macOS needs an existing authorized
desktop and any native screen-recording/accessibility consent. Never unlock
someone else's desktop or automate OS permission/credential prompts.

From 0.3.44, screen inventory reads native display geometry and passive listening
socket metadata (`ss` on Linux, native `lsof` on macOS), never opening an RFB
connection, authenticating or reading pixels. Even incomplete banner probes consume
TigerVNC authentication attempts and can cause exponential backend lockouts.
Keep backend authentication and its blacklist enabled. Only an explicitly opened
view connects and validates the RFB protocol before launching its selected app;
the target performs at most one configured VNCAuth submission for that stream.
Listener metadata is not proof of successful authentication. Qualify that separately
through an authorized human or an opaque target-local credential probe. Existing
lockouts need an actual quiet expiry or a separately authorized backend recovery,
not repeated connections, password guesses or weakened security.

Configure one explicit `screens` profile per usable display: stable id/name,
geometry, scope screen/desktop, verified loopback VNC address, native display
binding and a bounded list of application IDs with absolute approved executable
and argument arrays. `config set --input FILE` accepts the profiles. Local paths,
Xauthority and backend authentication stay private. Xauthority remains a bounded
0600 regular file owned by the runner, not root or the identity service. Native
service inspection validates against the planned runner UID; do not change file
ownership to satisfy a root invocation. Place/launch each app on its own screen
when native support allows; share only the selected screen. If capture
cannot isolate it, label scope desktop and require desktop_fallback in the
Founder grant/session instead of silently exposing more screens.

Targets use `assistance request --input FILE` for VNC or tmux human help. VNC
requests name the screen/application, reason, purpose authentication/terminal and
optional project/task. Founder/current delegates receive protected notices; only
Founder issues the matching retained grant and the human explicitly opens it.
Requests alone never launch a screen/app, open access, sign in or start inference.

The browser viewer uses trusted locally installed noVNC assets (for example a
signed distribution's novnc package on the requester) through `--assets-dir`.
`assistance open GRANT --viewer browser --listen 127.0.0.1:PORT` binds only loopback;
forward the same PORT over the authorized operator SSH connection to the human's
localhost. Agent RFB bytes remain inside Foundation's existing authenticated
SSH/mTLS relay. No external VNC/web/API listener or CDN is needed. The bootstrap
URL is a short-lived access capability and stays in the human terminal, unlike a
public provider verification link; do not put it in shared messages/model logs.
Clipboard transfer is gated on active input authority. `--viewer native` is available for an
existing trusted local viewer. Expiry/revocation/disconnect cleans up the viewer
and relay; uncertain process state remains fenced.

Granting access does not install/unlock a desktop. Messages are never grants.
Actual display/backend/window placement and browser-client qualification remain
separate from synthetic source tests and must be verified on each equipped host.

## Upgrade and rollback

1. Capture version, identity references, mode, service state, pending journals/
   reports/session fences and current work. Do not record secret contents.
2. Verify release source/digests and schema compatibility. Obtain an approved
   backup/recovery point. Resolve active operations before replacing binaries.
3. Stop/join the native worker/service; preserve configuration, credentials,
   providers, private knowledge, workspaces, bindings, guides and outbox. A mode
   change is not implied; only Founder explicitly requests any maintenance
   pause/resumption, and the worker applies that authoritative decision.
4. Install the new verified package/bundle. Do not overwrite immutable releases
   with different content or reset HOME/state. Refresh the operator's guide and
   let worker startup refresh its own discoverable guide.
5. Start the service; verify exact version/process owner, unchanged identity/
   mode, TLS/tunnels, knowledge/guide hashes, pending recovery state and health.
   A failed startup stays failed; do not clear fences to make a check green.
6. Reboot/reconnect only within authorization. Report observed results and
   pending auth/approval separately from successful installation.

The current CLI has no general `upgrade`/automatic rollback command. Native
package/activation changes are explicit OS operations. A binary rollback must
not read a future schema; use an approved compatible binary or a deliberate
fresh-directory restore. Do not destroy newer uncertain evidence.

## Backup, restore and TLS lifecycle

```sh
fdn-service backup-key --output /PRIVATE/OFFLINE/backup-identity
fdn-service --config /var/lib/fdn/server.json backup \
  --output /PRIVATE/BACKUPS/foundation.age --recipient age1PUBLIC_RECIPIENT
fdn-service restore --input /PRIVATE/BACKUPS/foundation.age \
  --identity-file /PRIVATE/OFFLINE/backup-identity --destination /PRIVATE/NEW/foundation
```

The age archive contains a consistent SQLite snapshot, TLS CA/keys and a hash/
size manifest. Keep the private age identity off the backup host. Restore
authenticates the full archive, rejects unexpected/duplicate/traversing entries
and verifies schema/integrity before publishing a fresh directory. Supported
backup-manifest `schema_version` values are **1 and 2**; known prior SQL is
migrated to server SQL **4**, while future manifest versions above 2 and future
SQL remain rejected. Manifest schema is not SQLite `PRAGMA user_version`.

**Restore is not identity reactivation.** Before publication it retires sessions
and quarantines **all** restored identities, invalidating owner/key epochs so
old tokens, certificates, keys, challenges or leases cannot resurrect access.
Active/uncertain work remains fenced; recurring templates are fenced with
`reconcile_required:true` until project authority runs `task change` kind
`recurrence-reconcile` (`effective_from_at` and optional `skip_period_keys`) so
pre-restore external effects are never silently rerun; histories/IDs and retained mode values are
not reset. Quarantine is not a `manual`/`ai` mode change. Native reconciliation
must not provision restored old/empty keys merely because the database reopened.

Before starting the restored server, explicitly bind its fresh configuration to
the approved native ingress/account sockets, non-root ingress group, service
owner and matching native definition. A restored configuration is not proof of
working host groups/socket policy or permission to enable TCP/bearer fallback.
Then, on that Foundation, authorized root must use private Unix
`recover-founder --input NEW_PUBLIC --reason REASON` to reapprove fresh Founder
keys, retaining its original enrolled AgentID/history. Zero or multiple existing
Founders, or a missing current identity binding, fail closed.
Then active Founder explicitly reapproves each regular identity with fresh signed
keys and its approved public profile using the documented identity recovery
path. Do not copy old credentials back to resume access.
Keep affected workers stopped until identity/work/mode decisions are reconciled;
recovery never automatically changes mode or grants task retry/readiness.

Restore does not recreate root account inventory/groups/SSH policy, identity or
provider HOMEs, native services or workspaces. Reconcile those only through
approved native setup with retained evidence. No full-host recovery or native
root/group qualification is implied; this enhanced restore path still needs
final integrated/all-suite verification.

Cloud disk snapshots and retained disks contain sensitive state and incur
storage costs. Verify exact source disk IDs/status and access boundaries before
retirement. A snapshot is not a successful restore drill.

Leaf certificates last up to one year under a ten-year CA. Stop Foundation and
use `fdn-service --config FILE tls-renew`; complete a retained partial renewal
before serving. This preserves CA pins/identities. Expired/compromised CA trust
needs an explicit coordinated rotation, never automatic trust regeneration.

## Enroll and revoke additional Founder computers

Upgrade Foundation and its root account helper before enrolling additional
devices. Use matching device-aware clients; existing original-device keys,
profiles, account names/UIDs and runner state do not need replacement.

1. On the additional computer, as its existing installing user, prepare a
   distinct private identity state/configuration and fresh signed public request
   with `agent-identity prepare --name "Founder Phone" --output PUBLIC_REQUEST`.
   Choose a distinct device name whose normalized SSH username is available.
   Never export or copy private keys from another Founder computer.
2. From an already authenticated Founder computer, approve exactly that signed
   request with `agent-cli device register --input PUBLIC_REQUEST --output
   PUBLIC_PROFILE`. This retains the existing Founder AgentID/role and creates a
   distinct device ID, key binding and dedicated Foundation SSH account/UID.
   Preserve the exact operation on uncertainty; an ordinary `agent register`
   would create another agent, not a Founder device.
3. Transfer only the integrity-approved public profile/request. On the new
   computer, use its own `agent-identity --config PRIVATE_CONFIG connect --profile
   PUBLIC_PROFILE`, then `serve` and local `agent-cli connect`. Multiple devices
   and multiple owner connections can stay live together without Founder auto-ban.
   Every connection still requires its own current device/owner certificate and
   matching Unix UID. All Founder devices share one agent work slot and mode.
4. Inspect `agent-cli device list`. To revoke a lost or unwanted computer, from
   another active Founder device use `agent-cli device revoke BINDING_ID --input
   FILE` with `{"reason":"Withdraw this computer's access"}`. Use `device_id` for
   an additional computer, or `agent_id` for the original binding. Current-device
   self-revocation and revoking the last active computer are denied.
5. Verify the selected binding is revoked and other devices still authenticate.
   Application access/streams stop immediately; managed SSH account cleanup may
   remain pending native reconciliation. Old request/operation replay cannot
   reactivate it. Re-enrollment needs fresh keys and another explicit approval.

Whole-Founder root-local recovery and backup restore still retire every old
device credential. Device enrollment adds no mobile/browser client, provider
sign-in, extra task slot or per-device health/reset/upgrade target API; native
platform and multi-UID qualification limits are unchanged.

## Diagnose identity state and recover

Start with `doctor`, `agent identity`, `service status`, `work status`, current
mode, authorized `agent diagnose AGENT_ID`/`message diagnose MESSAGE_ID`,
protected identity-service/proxy health and redacted native logs. Verify
actual peer UID/group, certificate purpose/instance/agent/key/owner generations
and host/CA pins without reading private keys. A singleton conflict is a live
owner to inspect, not a stale file to delete. A restart may reconcile prepared
reports without inference; it never clears a ban or uncertain work fence.

Only two different live non-Founder owner keys proving possession plus a fresh
successful incumbent binary control ping trigger whole-identity auto-ban.
**Both original and contender lose API and streams.** Founder permits multiple
authenticated device/owner connections. Stale/crashed owners,
same-key reconnects, ordinary CLI traffic, public collisions and unproved
attempts do not establish that condition. Preserve redacted audit/evidence;
never select a winner, delete keys or automatically unban on reconnect.

### Fresh-key identity recovery without deleting runner state

There is no `--rotate` flag and normal `prepare`/reconnect/restart must not rotate
keys. For an explicitly authorized recovery:

1. Use the authorized native manager to stop the identity service and safely
   stop/join affected runner work. Preserve its old private StateDir, retained
   evidence and **all** runner state, credentials/public binding, journals,
   outbox, knowledge, bindings, provider HOME and workspaces. Never delete keys
   or runner journals to make the recovery appear fresh.
2. Choose a new **empty**, user-owned 0700 StateDir **inside the same existing
   user's HOME**, separate from the stable private configuration and IPC parent. Keep
   that 0600 config file path, account UID/GID/HOME, IPC endpoint and every runner
   path unchanged. Update its `state_dir` and the service OPTIONS `state_dir` to
   the new subdirectory only; retain the old state protected and untouched.
   The service uses the existing HOME for its stable working directory, so this
   supported workflow does not adopt accounts or require deleting old state.
3. As the existing worker user, while its identity service remains stopped, prepare
   the new signed public request:

   ```sh
   agent-identity --config /PRIVATE/identity.json prepare \
     --name NAME --output /PUBLIC/new-request.json
   ```

4. Obtain the explicit Founder/root recovery below, validate/transfer its new
   public profile, then use `agent-identity --config PRIVATE_CONFIG connect
   --profile NEW_PUBLIC_PROFILE` as that same user. Restart the exact
   native identity/runner services through the approved OS manager; attach the
   same original runner with `agent-cli connect` and check identity/status.
   Recovery neither resets journals nor authorizes an uncertain task retry.

Recover a non-Founder only after Founder explicitly approves that new signed
request with fresh SSH/authentication keypairs:

```sh
agent-cli agent recover AGENT --input /PUBLIC/new-request.json \
  --reason "Approved fresh-key recovery" --output /PUBLIC/new-profile.json
```

Founder itself requires authorized root execution on the Foundation host through
private Unix maintenance, not an agent gateway/API exemption:

```sh
fdn-service --config /var/lib/fdn/server.json recover-founder \
  --input /PUBLIC/new-founder-request.json --reason "Approved local Founder recovery"
```

Reprovision the retained account binding and approve/transfer the new public
profile; attach only the matching original runner. Old keys, certificates,
owner generations and old receipts remain invalid. Recovery is not task retry,
readiness or permission to resume unknown effects. Full software/RAM clones or
sequential use can still evade simultaneous-owner detection; optional future
hardware signing/attestation is not implemented. Native root-recovery drills
have not been performed by fixture tests.

For an uncertain invocation, first confirm its entire owned process tree
stopped, preserve evidence, then use
`work recover --journal INVOCATION --acknowledge-stopped`. Interactive cleanup
uses the exact `--session SESSION` variant. New attempts still require all
current authority/spec/clarity/budget/backoff/unsafe-retry gates. No timeout
automatically transfers ownership.

Report final machine/role, version/source, identity references, native/service/
network/guide checks, actual auth/mode/work state, retained recovery evidence,
and the smallest outstanding human decision. Never publish raw credential,
provider, journal or private workspace material.
