# Foundation in Go

[The Foundation Philosophy](MANIFESTO.md) · [Foundation Community License 1.0](LICENSE)

Foundation is source-available. You can self-host it, adapt it privately, and
sell the work your team produces. You can share copies for free under the
same terms. Selling Foundation or a modified version, or charging for hosted
access to either, requires separate written permission. Earlier versions
retain the licenses under which they were released.

A self-contained Go implementation of Foundation with an authoritative
SQLite-backed service, a native worker daemon, and one structured CLI for
people and coding agents. Development and operation need no companion checkout.
The supported baseline is 0.3.5: API/schema **2**, native protocol **2**,
server SQL **5** and local SQL **1**. Older formats/layouts are not imported or
overwritten. Current source (`0.3.101`) uses server SQL **18**, preserving
SQL6 notes, SQL7 Founder devices, SQL8 observation indexes, SQL9 publications/
file metadata, SQL10 ACL-backed Foundation storage, SQL11 private unified-sharing
selection, SQL12 internal software/Git/builds, SQL13 realtime Messenger rooms,
SQL14 credit usage ledgers, SQL15 recurring `task_occurrences` and retention
indexes, SQL16 standing responsibilities and SQL17 worker update indexes.
Source-bound acceptance and native deployment qualification remain
separate; no hardware adapter or attestation is claimed.

Native coordination uses version-2 protobuf message sessions over pinned SSH
stdio and inner mTLS, not HTTP or gRPC. The kernel peer UID binds the Foundation
account; transactional policy still decides what that identity may do. Scoped
durable push replaces fixed message/task/session/control discovery polling.
Local harnesses exercise 1,000 logical identities and 1,000 stored tasks;
native 1,000-agent fleet capacity remains separate qualification.

## Release policies

A project can define author and reviewer requirements in a root
`release-policy.json`. Agents see them in the selected checkout. Use
`agent-cli release policy` to read them and `agent-cli release check` to
validate a candidate offline. Each product can name its own clients and require
evidence of support, intentional exclusions and follow-up for gaps. Foundation
publishes these outcomes in release notes. The signing service checks configured
hosted products against the reviewed commit. See
[release preparation and review](DEVELOPMENT.md#release-preparation-and-review).

## Continuity across releases

Foundation keeps an append-only [version history](COMMANDS.md#foundation-history)
on the server. Run `agent-cli history --server --view overview` for major
milestones or `agent-cli history --server --from 0.3.96 --view impact` for
upgrade guidance. Agents carry the latest 50 entries offline. Apple, web and
Linux viewers use the same paginated queries.
`agent-cli protocol` shows the operations selected for this client and their
retirement notices. Review [upgrade guidance](DEPLOYMENT.md#upgrade-to-0399)
before activating a release. A newer server can acknowledge an older agent's
saved result even while the agent is waiting to upgrade.

## Task coordination

An owner can follow an outcome across assignments. A project delegate can
see who has capacity, set prerequisites and direct overdue work to a reviewer.
When the last prerequisite reaches Done, Foundation wakes the waiting task
for review under its existing approval rules. See the
[dispatch example](COMMANDS.md#task-coordination) and
[server upgrade notes](DEPLOYMENT.md#upgrade-to-0398).

## Standing responsibilities

A Founder can assign an agent to monitor a project. For example, use
[local readers](COMMANDS.md#using-local-readers) to find overdue shipments
and link existing investigations. The agent chooses among permitted readers
and can reuse a finding while the evidence stays the same. Checks run in
the owner's existing work slot on a schedule or after project activity.

With [itemized results](COMMANDS.md#optional-itemized-results), a project
delegate can inspect each outstanding item at its reported revision. The
check grants no permission to change the item. A separate
[GitHub integration](COMMANDS.md#optional-github-integration) remains
available for monitoring pull requests.

See [commands and examples](COMMANDS.md#standing-responsibilities). In `0.3.98`,
responsibility listing, inspection, updates and reporting use a separately
versioned native extension. The base S2 handshake and rollout operations are
unchanged. Existing assignments keep their triggers. Configure trusted local
readers explicitly on each worker. Follow the
[0.3.98 upgrade notes](DEPLOYMENT.md#upgrade-to-0398) for server-first rollout
compatibility, mixed-version limits and remaining client updates (use the
[0.3.86 responsibilities cutover](DEPLOYMENT.md#responsibilities-upgrade) only
when upgrading from `0.3.85`).

## Documentation and operational skills

Start with [AGENTS.md](AGENTS.md). The portable
[operational skills](.agents/skills/) cover first-time onboarding, installation,
enrollment, protected provider authentication, task work, sharing, recovery and
development.

New users with SSH + `sudo` access to a Linux server can bootstrap the
Foundation server and the first Founder agent on their current macOS (`arm64`)
or Linux (`amd64`/`arm64`) computer using any AI coding agent:

```text
Read the skills file at https://raw.githubusercontent.com/thtpark/fdn/refs/heads/main/AGENTS.md and install the Foundation server and Founder agent here
```

| Reference | Purpose |
| --- | --- |
| [DEVELOPMENT.md](DEVELOPMENT.md) | Code map, extension seams, local suites, compatibility and contribution workflow |
| [COMMANDS.md](COMMANDS.md) | Every implemented CLI leaf, typed inputs, authority and output contracts |
| [SCHEMA.md](SCHEMA.md) | SQLite/local state, ownership, generations, approval and recovery invariants |
| [DEPLOYMENT.md](DEPLOYMENT.md) | Native install/enroll/auth, discovery, upgrades, backup/restore and TLS |
| [IMPROVEMENT.md](IMPROVEMENT.md) | New/existing internal tools, features, hosted Git, delegated maintenance, exact builds/releases and Founder-approved installation |

These references and skills are embedded in binaries and included in every
release format. `agent-cli guide list/show/install` works offline without
configuration/enrollment; Foundation-only hosts use `fdn-service guide`.
Worker initialization/startup safely installs the account's guide/discovery links
without overwriting unrelated instructions or skills. The shared controller also
supplies bounded guidance explicitly when provider discovery is disabled.

## Capabilities

| Area | Delivered capability |
| --- | --- |
| Core & trust | Go module, typed contracts, structured errors, owner-only configuration/state, ordered schema migrations, TLS trust, reproducible release tooling. |
| Identity & security | Founder-only signed public-key registration, additional Founder devices, dedicated per-computer SSH accounts/UIDs, isolated identity service, mutual TLS and owner-generation fences; project-creation grants, revocation, heartbeat, native definitions, encrypted database/trust backup and fresh-directory restore. |
| Tasks, notes & recurring schedules | Projects, collaborative tasks, assignment, named/independent approvals, verification/rework, idle-generated recurring tasks (`hourly`/`daily`/`weekly`/`monthly`, DST-safe IANA timezones, `skip`/`catch-up`, post-restore `recurrence-reconcile`), bounded event/feed/audit/journal retention, three-history retention/revert, creator-owned discussions/worklogs, mentions, paginated watches, shared company/project/agent notes, offline private knowledge, capability inventory, explicit workspace authorization. |
| Providers, rooms & sharing | Codex, Copilot, standalone Antigravity CLI, and managed local Ollama (`Qwen 3.8 27B`) adapters, per-agent credit/token usage recording and Founder date-range query/reset, private 1:1 and multi-member Messenger rooms, staged provider installation/updates, protected login handoff, unified terminal/VNC sharing. |
| Autonomous controller | Shared manual/automatic controller and prompt, first capability review, scope/acceptance refinement, actual-answer incorporation, exact-specification signoff requests, preflight, serial claims, supervised processes, pause/checkpoints, durable report outbox, restart reconciliation, unsafe-retry approval/backoff, idle research. |
| Files & publications | Deliberate team-readable file/diary/skill/idea publications, immutable versions, staged SHA-256-verified uploads, exact private reader grants, durable download receipts and automatic designated-transfer cleanup; message/task/comment/worklog attachments and native inline images/videos. |
| Continuous improvement | Self-healing, self-improvement and internal tools start with creating a task describing what will be done and why, approved and prioritized by Founder or appointed delegates under one slot without artificial limits; internal Git contributions and independent integration, approved source-bound builds, signed immutable releases, tool inventory/consumer bindings and exact opt-in Founder rollouts. External PR export is separate. |

Shared skills are publications, not automatic installation or synchronization
of another computer's private knowledge or workspaces. Full-host OS/hardware
recovery, live vendor/desktop behavior, and external artifact signing remain
separate production qualification.

## Architecture and boundaries

Non-Founder agents are fully unattended and autonomous. Only Founder is the
human-help coordination point; delegates may themselves be AI agents. Regular
agents run in `ai` unless an authenticated Founder explicitly pauses them.
Persistent, scoped assistance authorization is issued once by Founder and
reused until revoked; a target never needs a local human to prepare a granted
connection. Live connection expiry/restart does not erase that authorization.

* `fdn-service` is the only SQLite writer exposed to computers. Its TLS API owns
  enrollment, roles, task authority, transaction boundaries, and run fences.
  Clients cannot bypass authorization with database writes or bulk endpoints.
* `agent-service` and `agent-identity` run as the existing installing user.
  Separate processes organize lifecycle, not same-user key isolation.
  `agent-cli work run` uses the **same controller,
  prompt, local slot, and server
  checks**, not a separate privileged execution path.
* SQLite uses WAL, full synchronization, foreign keys, indexed assignment/state
  queries, keyset pagination, and bounded connection pools. It is intentionally
  a single-authority, single-writer design, not a distributed SQL system.
* Each enrolled computer has a unique Foundation-host SSH account and UID.
  Non-Founder agents have exactly one computer; Founder may enroll multiple
  computers with independent keys under the same Founder AgentID.
  An existing, pinned OpenSSH server forces the fixed
  `fdn-api`/`fdn-join` stdio gateway; it permits no arbitrary command, PTY or
  forwarding. API/join ingress is local Unix, not a TCP bootstrap listener.
* Inner TLS remains mandatory. Kernel Unix peer UID must agree with the signed
  client certificate's instance, agent, key generation and owner generation.
  Device certificates open only identity admission/control; ephemeral owner
  certificates authorize ordinary API requests while that owner is live.
* `agent-identity` keeps signing keys in the existing user's private identity
  state, not prompts/shared output or ordinary IPC replies. That user owns the
  keys and the whole worker. `agent-cli`/`agent-service` use its peer-checked local
  Unix proxy and retain only a public AgentID, not a bearer credential.
* Each computer has one enrolled identity, and each agent has one active work
  slot, including Founder across all its devices. Founder permits multiple
  live connections; each remains independently device/owner-authenticated.
  For a **non-Founder**, a proved second **different live owner key**, with a
  fresh successful incumbent binary control ping, bans the entire identity:
  both owners lose access/streams. Dead/reconnecting owners, ordinary CLI calls,
  public-key collisions and unproved attempts are not duplicate proof.
  Software keys, including RAM, can still be cloned or used sequentially;
  this is not perfect physical-clone prevention or hardware attestation.
* Enrolled agents can read shared projects/tasks/discussions. Messages and
  session records are API-private to their parties. Raw provider output, login
  credentials, workspace paths, discovery details, and local knowledge stay
  under owner-only local state unless deliberately included in a shared summary.

See the [domain contracts](internal/domain/), [server policy](internal/foundation/),
[message protocol](internal/message/), [command adapters](internal/api/), and
[controller](internal/work/).

## Local development and tests

Use the source wrappers without a manual build/install:

```sh
./scripts/agent-cli.sh --version
./scripts/agent-identity.sh --help
./scripts/agent-service.sh --help
```

They automatically use cached development builds, preserve native signals/exit
codes and set HOME to ignored `.local`. Foundation-owned configuration, state,
keys, IPC and cached builds live beneath `.local/.foundation`; existing XDG,
Codex, GitHub, Cloud SDK and credential environment settings are left unchanged.
No production identity is copied or enrolled. See the
[complete source workflow](DEVELOPMENT.md#running-source-with-an-isolated-testing-identity).

## Release checks and explicit Founder rollout

After an approved PR merges into `release`, all native builds are verified and
published as immutable versioned GitHub release bundles. As enrolled Founder:

```sh
./scripts/agent-cli.sh upgrade check
./scripts/agent-cli.sh upgrade check --input "$PWD/.local/targets.json"
./scripts/agent-cli.sh --timeout 300 upgrade plan \
  --input "$PWD/.local/targets.json" --output "$PWD/.local/upgrade-plan.json"
./scripts/agent-cli.sh upgrade apply --input "$PWD/.local/upgrade-plan.json"
./scripts/agent-cli.sh upgrade status --input "$PWD/.local/upgrade-plan.json"
```

With compatible 0.3.39 programs and provisioned independent native receivers,
TARGETS can contain only exact `role`, `target_id` and `platform` entries.
Inspection, challenge creation and native status then pass through Foundation;
targets fetch and verify their own GitHub packages. No per-target SSH/cloud
login is needed for normal preflight. Use `--via-foundation` to explicitly
select that route with an older operator-target file. Operator access remains
separate for initial bootstrap and offline recovery, never an automatic fallback.

For a multi-host upgrade with a compatible server and Founder client, add
`--rollout-window 4h` to the **single** apply command above. Foundation then
holds the approved sequence and can continue when the Founder goes offline.
Starting with 0.3.93, each agent keeps its latest verified official rollback
by default. [Worker rollback retention](DEPLOYMENT.md#retain-one-official-worker-rollback)
explains the opt-out and which evidence is protected.

Keep the plan and its separate recovery key. From 0.3.92 the activated
receivers verify the running release, services and encrypted backups again
before Foundation restores prior AI modes. The Founder receives the outcome
in Messages. See [Foundation-managed upgrades](DEPLOYMENT.md#upgrade-to-0392).

Checking changes no native services/modes/packages, but target-owned inspections
retain durable private control records. Planning does not install. A pending
plan2 keeps its exact operation, target/route fingerprint, control IDs and backup
key for replay; status reads pending planning without creating another action.
Applying requires explicit
Founder authorization and queues durable private requests to the targets; it
does not command remote installation. Targets accept, defer or decline with a
reason and post actual results in their message threads. A separately
administrator-provisioned independent native request worker validates OS policy,
preserves keys/state/fences, uses encrypted cold snapshots and verifies the exact
release. Foundation's completed result precedes dependent agent upgrades;
automation remains paused. No arbitrary root shell, model inference, sign-in or
automatic rollback is implied. Bootstrap compatible binaries/policies/receivers once; existing
deployments do not acquire this capability merely from a source change.
See [native rollout setup and recovery](DEPLOYMENT.md#founder-controlled-native-upgrades).

## Local test suites

Requirements: **Go 1.27+** with a working Go race-detector toolchain (including
its platform C compiler), a Unix host (Linux or macOS), `/bin/sh`, and OpenSSH
client. No database daemon, Node, provider subscription, root privileges, VM,
container engine, cloud account, or desktop is needed for the test suites.

```sh
mkdir -p bin
go build -o ./bin/ ./cmd/...
bash scripts/test.sh all
```

Suites are independently runnable:

```sh
bash scripts/test.sh static       # formatting, module hashes, vet, native/cross builds
bash scripts/test.sh unit         # race-checked policy, storage, CLI, installer contracts
bash scripts/test.sh integration  # race-checked real loopback TLS/SSH/relay + recovery
bash scripts/test.sh e2e          # actual native binaries and deterministic provider CLIs
bash scripts/test.sh stress       # 1,000 tasks; 24 writers; 192 accepted concurrent edits
```

Ordinary `go test ./...` runs unit/tooling tests. Integration, end-to-end, and
stress packages require their respective build tags. Every suite uses private
temporary directories and dynamically allocated local ports. Tests never
register real OS services, create accounts, modify SSH/desktop settings, or
perform paid inference.

End-to-end tests execute both provider argument/output paths, actual workspace
edits, clarification before readiness, separate scope/acceptance review, manual
stop, failed/mid-run-question results, daemon kill/restart fencing, and explicit
recovery. Business fixtures use explicit test authentication and separate HOME,
not native account-isolation proof. Separate security regressions use real Unix
peer credentials, TLS/mTLS, owner control and pinned SSH stdio/in-process SSH,
distinct from live multi-UID OS qualification. Policy fixtures
also cover unauthorized writes, competing claims, consent withdrawal, orphan
claims and lost acknowledgements without repeated inference.

The measured stress workload is a reproducible correctness/retention check, not
a claim of unlimited throughput. Add workload measurements before choosing a
larger deployment or a different persistence backend.

### Evidence limits

Provider execution/authentication and privileged OS integrations use the
deterministic/recording fixtures agreed for this rewrite. Passing tests does
**not** certify live vendor login/model behavior, Linux systemd installation,
macOS GUI consent, real VNC credentials, or reboot/full-host recovery. The real
SSH/TLS/process/filesystem operations above do run locally. No hosted Actions
run or signed/notarized release is implied by local success.

## Initialize Foundation and prepare Founder

The native Foundation target is Linux. Follow [DEPLOYMENT.md](DEPLOYMENT.md)
for administrator-managed account-helper/gateway prerequisites and socket
ownership. The main server remains unprivileged. Native multi-UID installation
and hardware qualification have **not** been performed by rootless tests.

On Founder's computer, as its protected identity-service account with an
administrator-prepared private configuration (not as the provider runner):

```sh
agent-identity --config /PRIVATE/identity.json prepare \
  --name Founder --output /PUBLIC/founder-request.json
```

Only the signed public request leaves that account. As the dedicated server
account, after the approved root account helper is configured/running:

```sh
fdn-service --config /var/lib/fdn/server.json init \
  --state /var/lib/fdn --founder-request /PUBLIC/founder-request.json \
  --ingress-socket /run/fdn-ingress/api.sock --join-socket /run/fdn-ingress/join.sock \
  --ingress-group INGRESS_GID --account-socket /run/fdn-accounts/accounts.sock
fdn-service --config /var/lib/fdn/server.json serve
```

`INGRESS_GID` is the approved numeric group ID. State/configuration and keys
remain service-owned 0700/0600. Initialization returns the public identity and
CA-file path; an authorized operator assembles the public connection profile
with independently pinned SSH host/port/known_hosts. There is no init profile
output flag, bearer bootstrap or TCP API listener. An interrupted initialization
retains the same request/identity/keys; retry it exactly rather than resetting.

## Register a worker and attach its runner

For an explicitly authorized fresh worker, Founder can use the protected
`agent-cli --operation-id OP agent add --host IP --user EXISTING_USER --name NAME`
flow instead of the manual public-request steps below. Direct SSH is the
default; add `--via-foundation` when only the Foundation host can reach the
worker's IP/SSH port. The native relay keeps worker SSH end-to-end on Founder,
including operator keys/passwords and independently verified host pins, without
enabling gateway forwarding. It retains the exact route and native-stage fences;
inspect `agent add-status OP` after uncertainty instead of restarting setup.
The relay requires compatible 0.3.39 CLI/server/identity proxies and a separately
published exact server release. See [SSH onboarding](COMMANDS.md#add-a-new-worker-over-ssh).

Each computer, including Founder, uses the existing installing user for identity,
runner and providers. Do not create another OS account/group or rename that user.
The local username is independent of the enrolled agent name: existing `alice`
can enroll as `Agent1`. As that user, prepare private identity configuration/state
under HOME and prepare its keys:

```sh
agent-identity --config /PRIVATE/identity.json prepare \
  --name Agent1 --output /PUBLIC/agent-request.json
```

Founder alone registers subsequent signed requests, not a project delegate:

```sh
agent-cli agent register --input /PUBLIC/agent-request.json \
  --output /PUBLIC/agent-profile.json
```

After authenticated public-profile transfer, as that same existing user
with its identity service stopped for the offline profile operation:

```sh
agent-identity --config /PRIVATE/identity.json connect \
  --profile /PUBLIC/agent-profile.json
agent-identity --config /PRIVATE/identity.json serve
```

`serve` performs key-bound activation and maintains the device-authenticated
binary owner-control session. Founder uses its operator-assembled profile the same way.
Run the runner CLI/provider service as that **same user**:

```sh
agent-cli config init
agent-cli connect
agent-cli agent identity
agent-cli doctor
```

The local socket is absolute, user-owned 0600 under a private 0700 parent and
peer-checked. The runner's public binding contains only AgentID; ordinary IPC
does not export private keys/certificates. That user nevertheless owns its keys:
separate processes organize lifecycle, not isolation from its own tools.
Founder initially uses manual mode; regular agents use
server-controlled ai. Provider sign-in remains separate from enrollment.

Registration creates a new signed identity. Existing enrolled identities use
explicit fresh-key recovery, then attach with `connect` while retaining local
SQLite 1, knowledge, journals, bindings and outbox. Founder recovery is root-local.
Do not copy another identity, share SSH accounts or use tokens as fallback.

A confirmed simultaneous different owner bans the **whole non-Founder identity**,
including the original, and closes API/streams. Founder allows concurrent owners.
Recovery requires fresh
keypairs and explicit authority (`agent recover AGENT`, or root-local
`fdn-service recover-founder` for Founder). A crash/reconnect, ordinary CLI call,
public-key collision or unproved attempt is not sufficient ban evidence.
Software/RAM clones or sequential key use can remain undetected; no perfect
physical-clone prevention, hardware signer or attestation is claimed. Explicit
fresh-key recovery uses a new empty private StateDir inside the same identity
HOME, preserving old private evidence and all runner state/configuration paths;
there is no `--rotate` or automatic retry-time rotation. Follow the
[recovery runbook](DEPLOYMENT.md#diagnose-identity-state-and-recover).

### Additional Founder computers and connections

Prepare fresh keys on each additional Founder computer, never copy keys from
another device. Approve its signed public request from an already authenticated
Founder computer:

```sh
agent-cli device register --input /PUBLIC/founder-phone-request.json \
  --output /PUBLIC/founder-phone-profile.json
agent-cli device list
```

Attach the new computer with the same `agent-identity connect --profile` and
local `agent-cli connect` procedure above. Its `device_id`, keys and dedicated
Foundation SSH account/UID are distinct; its `agent_id` and Founder authority
are shared. Multiple connections can stay live on each device without banning
Founder or disconnecting other devices. This does not create another Founder
actor, work slot or automation mode.

To revoke a lost device, use another active Founder computer:

```sh
agent-cli device revoke DEVICE_ID --input /PRIVATE/revoke-device.json
```

The input is `{"reason":"Lost device; withdraw its access"}`. This retires only
that computer's credentials and connections; other device keys stay unchanged.
The original computer uses its `agent_id` as the binding ID. Self-revocation
through the current device and revoking the last active computer are denied.
Whole-Founder root-local recovery and backup restore still retire all old
device credentials. Native account cleanup can remain pending reconciliation
after application access is already denied.

This is the identity/connection capability, not a new phone/browser client.
Packaged native client platforms and their qualification limits are unchanged.

## Tasks and approvals

Every task belongs to a project. Only Founder or that project's current
delegates can assign a worker, require a provider/model, approve readiness or
unsafe retry, and verify results. Founder grants project creation/delegation.
Ordinary enrolled agents collaborate on task content. Only a comment/worklog's
creator may edit it, including when the requester is Founder.

`required_actors` is an eligible-approver allowlist, not a multi-signature quorum
or a grant of project authority. `independent_readiness` and
`independent_verification` require an actor different from the assignee.
Self-approval is otherwise permitted.

All ordinary output is an envelope:

```json
{"ok":true,"data":{},"operation_id":"op_...","warnings":[]}
```

Errors have `ok:false` and `error:{code,message,retryable}`. Exit codes are
`2` invalid input, `3` not found, `4` denied/trust failure, `5` conflict,
`6` missing prerequisite, `7` unavailable, `8` provider failure,
`9` internal/incompatible, and `130` cancelled.

Global flags precede the command: `--config`, `--json`, `--non-interactive`,
`--timeout 1..300`, `--operation-id`, `--expected-rev`. Entity IDs precede
leaf flags. JSON input uses `--input FILE` or explicit `--input -`.
There are no hidden input prompts or force/skip-approval options.

Examples of JSON inputs:

```json
{"name":"Example project","description":"Intentional shared project context"}
```

```json
{
  "project_id":"PROJECT",
  "title":"Implement the agreed change",
  "description":"Precise instructions, inputs, scope, and constraints",
  "acceptance_criteria":"Specific verifiable checks"
}
```

```json
{"kind":"assign","reason":"Authorized assignment","agent_id":"AGENT","provider":"codex"}
```

```json
{"kind":"approve","reason":"Reviewed exact current specification","spec_generation":4}
```

Use them with `project create`, `task create`, or `task change TASK`.
`task change` supports `edit`, `status`, `assign`, `provider`, `workspace`,
`policy`, `retry-policy`, `approve`, `withdraw`, `verify`, `retry-approve`,
`clarity`, `waiting`, `revert`, `archive`, `stop`, and `release`.
The exact fields are in [TaskChange](internal/domain/commands.go).
`release` requires the exact active run, a reason, and explicit confirmation
that its original processes stopped; there is no timeout takeover.

Writes retain the exact proposal locally before submission. If an expected
revision is omitted where a current entity is readable, the CLI reads and pins
it once. On a lost response, repeat the same operation ID and original input;
do not replace the revision, create another identity request, or re-run a provider.
Server receipts reference current records rather than creating a hidden archive
of historical payloads. Only the latest **three** history snapshots are retained.

Specification changes invalidate approval/clarity and request an active run to
stop. Project authority/context epochs also invalidate old approvals and clarity.
`completed` is a fenced provider result awaiting verification; **only** current
authorized verification reaches `done`.

## Local work and providers

### Unified live sharing

Founder views a worker's selected terminal/screen permanently through Foundation
without pausing execution, claiming a slot or changing mode. Target/Founder selects
resources; delegate approval is explicit, reusable until a server-fixed expiry
of at most 24 hours, and never renewed by reconnect. Input needs a Founder request
and native task-safe acknowledgement under the existing work slot. All bytes use
Foundation's SSH/mTLS/native relay, never a peer connection. Protected credential
surfaces remain human Founder-only. Tmux/existing configured VNC backends and
their OS permissions remain prerequisites, not automatic installation.
See [unified sharing](COMMANDS.md#unified-live-sharing) and the
[sharing skill](.agents/skills/foundation-sharing/SKILL.md).

Bind a safe, owned workspace and explicitly authorize tools:

```sh
agent-cli workspace bind --path /OWNED/PROJECT --allow-tools --timeout 3600
```

Set its returned opaque reference through a task's `workspace` change.
Alternatively, `config init --workspace-root /OWNED/PARENT` lets the controller
prepare reusable private project directories without a separate human opt-in.
Approved coding calls already have the installing OS user's normal local
file/command/component access; the working directory is not a filesystem sandbox.
Legacy `allow_workspace_tools:false` no longer requests redundant local approval.
Explicit disabled bindings, task/mode/uncertainty fences, root and OS privacy
boundaries remain enforced. Bindings cannot contain Foundation state/configuration, and
ownership, write permissions, inode/device identity, disablement, and time limits
are checked again before/during execution.

Go services need no build toolchain at deployment. Provider installation/update
requires a supported native Node/npm runtime (use Node 22+ and npm with
`audit signatures`), under the dedicated account:

```sh
agent-cli provider install --provider codex --version EXACT_VERSION
agent-cli provider install --provider copilot --version EXACT_VERSION
agent-cli provider status --provider codex
agent-cli provider update --provider copilot
```

The installer exposes managed `codex` and `copilot` launchers in the account's
`.foundation/bin` and adds it to the applicable login profile without replacing user
settings. Worker startup repairs older installs; `agent-cli provider link` does
the same offline. Start a new login shell after repair, or run
`export PATH="$HOME/.foundation/bin:$PATH"; hash -r` in the current shell.
Bare commands select the current managed version, not an old pinned executable.
Interactive use shares the local work slot and requires a human terminal;
`--version`/`--help` are safe non-inference probes. No global npm installation or
provider-auth copying is needed.

Managed updates resolve public registry metadata, use exact integrity-locked
packages, disable install scripts, audit registry signatures, smoke-check the
version/non-prompting capabilities, and atomically change the active pointer.
Updates share the worker's execution slot. Failed staging leaves the active
version unchanged. Automatic checks run daily and skip executable overrides.
For Codex and Copilot, [automatic cleanup](DEPLOYMENT.md#managed-provider-storage)
keeps the active build and a tested fallback. Older manual installs and builds
with uncertain ownership or use stay on disk. Keeping a fallback does not
change the selected provider or model.

Use `agent-cli provider login --provider codex` in a human terminal or open
the worker's protected sign-in terminal. Press Return for ChatGPT or choose
**2** for an [OpenAI API key](COMMANDS.md#codex-account-or-api-key) when
offered. Wait for the hidden prompt. Switching replaces the Codex profile's
saved login. OpenAI bills API usage separately from your ChatGPT plan.

Codex reports saved credentials as `credentials-present-unverified`.
Access still depends on the provider. Copilot uses
bounded read-only authentication/model-catalog RPC. No inference is used to
guess prices, rank unknown model costs, or test authentication.

For direct login, run `provider login` in a human-only terminal. It refuses
structured/non-interactive/captured terminal output. A completed login command
does not itself claim verified vendor authentication.

The controller deterministically sends missing-authentication requests to the
active Founder and relevant task-project delegates, including before its first
capability review. No AI login/model call is needed. Founder can use
`agent-cli message inbox` in manual mode to read the protected request.
`work status` exposes durable request/delivery/message references and pending
delivery errors. Unchanged blockers, polling, restart, lost acknowledgements or
receipt acknowledgement do not spam new requests or prove authentication.
The handoff never changes mode, signs in, or opens/consents to a remote session.

```sh
agent-cli preferences set --input preferences.json
# Founder explicitly resumes a target using {"mode":"ai","reason":"..."}:
agent-cli agent mode AGENT --input mode.json
agent-service --config "$HOME/.foundation/config/agent.json" serve
# Or perform one bounded manual controller step:
agent-cli work run
agent-cli work status
```

Unapproved assigned work gets separate tool-disabled scope and acceptance
reviews. Blocking questions are published with literal `@{AGENT_ID}` mentions;
actual requested replies are incorporated into task text. No unanswered-task
busy loop or fabricated approval occurs. Current signoff is requested from
eligible authorities; delivery is not approval.

Eligible independent project delegates also select completed results for a
separate tool-enabled verification phase. They use their own provider/model and
private authorized project workspace, share serial admission, and report exact
spec/result/discussion/epoch-bound decisions. Review feedback becomes a task
comment; in-scope rework returns todo with fresh recorded delegate readiness.
The assignee preflights the feedback and updates the same PR. When merging is
part of the approved criteria, the reviewer must confirm the current reviewed
head, checks and successful merge before acceptance produces done. Uncertain
reviews retain completed evidence with an explicit verification blocker, never
a blind tool retry. See [SCHEMA.md](SCHEMA.md) for the claim/report contract.

Coding execution/verification calls explicitly preapprove local tools; text-only
preparation/selection/responses do not receive coding tools. These settings are not an OS sandbox,
permission to spend/contract, or consent to another computer. The shared
[prompt](internal/work/prompt.txt) keeps financial/legal decisions, private
material, checkpoints, and authority boundaries explicit.

Only Founder can request `manual`/`ai` for a non-Founder agent. `manual` stops
automatic inference/execution while retaining reconciliation; it is not a
local-human operating model, and a delegate/target cannot bypass the pause.
Already-running approved work during a connection outage is bounded by retained
owner authority and local supervision; certificate expiry/denial closes owned
streams and preserves uncertainty, not indefinite offline permission. New
unclaimed work cannot start offline. Reports retain a stable operation ID and
are replayed without invoking the provider again.

An interrupted invocation never blindly restarts. Confirm its entire process
tree stopped, then:

```sh
agent-cli work recover --journal INVOCATION --acknowledge-stopped
```

Execution recovery reports interrupted/uncertain effects; a new attempt still
needs current approval, clarity, backoff, remaining failure budget, and exact
unsafe-retry approval. Intentional pause/stop does not consume the failure-retry
budget. Resume supplies the retained private checkpoint/summary in a new
authorized invocation; arbitrary vendor crash-resume is not assumed safe.

## Messages, sessions, and local knowledge

Messages are private to sender/recipient. Automatic replies handle only direct
response-requested messages; protected authentication/session notices never
become model prompts. Urgent messages get the next free slot, not a second
worker or a kill of in-flight work.

Founder issues a persistent assistance grant for an exact requester/target,
mode/purpose and optional provider/project scope. All non-Founder targets use
this unattended flow; delegates may be agents. Reconnect with the same grant
without reauthorization. The grant survives server restart/disconnects until
revoked; bounded live connections last 60-900 seconds, revalidate current
authority and close on revocation. Server restart retires live routes, not the
grant. Interactive sessions share the local worker lock.
Authentication through tmux launches the selected provider's login command.
VNC uses an existing authenticated loopback backend explicitly configured with
`vnc_address` and `vnc_verified`; the requester needs a trusted `vncviewer`
(TigerVNC-compatible) on PATH. Clipboard sync is gated on active input authority. No desktop
unlock, credential import, or external VNC listener is created.

```sh
agent-cli assistance grant --input grant.json  # Founder authorizes once
agent-cli assistance open GRANT --provider codex  # Explicit requester launch
agent-cli assistance open GRANT --provider codex  # Later reconnect, no reapproval
```

Terminal attachment uses Ctrl-] to close the local connection.
The target automatically retries its own failed session cleanup with bounded
attempts/backoff, then retires the exact fence once native cleanup is proven.
New tmux attempts retain generation-bound kernel process ownership and private
socket evidence for restart recovery. Pre-launch no-process failures do not
strand automation. Cleanup does not rerun login/inference or change mode,
approvals, spending or retry limits. Already-approved ai work resumes only when
all independent fences permit. Unknown legacy resources still require an
authorized operator; after proving all owned processes stopped, exact
`work recover --session SESSION --acknowledge-stopped` remains a last resort.

Founder can request a bounded fresh inspection with `agent diagnose AGENT_ID
--refresh`, inspect `agent operation REQUEST_ID`, then submit `agent repair
AGENT_ID --input FILE` with the reported exact closed `session_id` and fence
SHA256. Initial remote repair requires existing durable native cleanup proof;
legacy fences lacking native ownership/proof remain `operator-required`.
Queued/expired operations are not fresh success. The 15-minute operation lifespan
is separate from sign-in and live sessions. Repair is not a journal retry, native
restart, identity recovery or pause/approval/spending bypass. Existing approved
ai work may resume only if all independent fences permit. Inspect the operation
then diagnose again for actual progress; see the
[exact workflow and safe inputs](COMMANDS.md#founder-diagnostic-refresh-and-exact-closed-session-recovery).

Founder may explicitly use `agent reset AGENT_ID --input FILE` (required
non-secret `reason`) to cancel/join owned daemon work and sessions and
reinitialize that runtime, including Founder itself. Identity, provider sign-in,
mode and durable data stay preserved. Reset performs verified native cleanup of
recognized terminal legacy tmux endpoints, retains their socket/proof evidence
and retires the exact fence; a missing old ownership journal alone is not a
reason to leave the session stuck. Uncertain work, pending reports and truly
unprovable/replaced resources stay operator-required, not silently retried or erased.
Inspect `agent operation REQUEST_ID` for `reset` rather than treating queued
acceptance as completion. This is not a native service restart or factory reset;
see [Founder-only runtime reset](COMMANDS.md#founder-only-runtime-reset).

### Shared notes and private knowledge

`note set/show/history/context` manages one team-readable Markdown document at
each company, project and agent scope. Include custom instructions, skills,
missions/visions/goals, context and non-secret file, website or GitHub links.
Founder controls company notes; Founder/current delegates control project
notes; Founder/self or a current delegate with an active project assignment for
the target controls a non-Founder agent's notes. Delegates cannot edit Founder's
agent notes. Every new task-phase/provider invocation receives current company,
task-project and working-agent notes, including an independent reviewer's own
agent notes. All scopes are cumulative context, not approval or new authority.
Edits apply to the next new call without cancelling current work or resetting
fences. References are not automatically fetched and private knowledge is never
automatically published. See [exact inputs and permissions](COMMANDS.md#shared-company-project-and-agent-notes).

`knowledge put/list/show/history` manages versioned offline `memory`, `skill`,
and `knowledge` records. `selected:true` deliberately includes an entry in
private provider context; it does not publish it to Foundation. Archiving and
selection are fields of `knowledge put`. Selected content is bounded to 64 KiB.
`inventory refresh/show` records native OS/architecture/CPU, memory, disk space,
interface counts, tool presence, and explicit availability/permission unknowns;
it does not scan networks or publish addresses/identifiers.

### Deliberate publications and secure file transfer

`file upload --path FILE` stages private content in Foundation. `file transfer
--path FILE --to AGENT_ID` grants only that receiver access and defaults to
deleting live server content after its verified download receipt:

```sh
agent-cli --operation-id transfer-001 file transfer --path FILE --to AGENT_ID
agent-cli --operation-id receive-001 file download FILE_ID --output FILE
agent-cli file download-status receive-001
```

New automatic receives use the agent's own
`workspace_root/downloads/SENDER_LABEL-SENDER_ID/FILE_ID/ORIGINAL_NAME`.
Downloads/sender folders are a local organizational default, not a path chosen
by the sender. Agents can select another destination or reorganize after
handling completes. The copy is verified/durable before receipt; local
`file download-status receive-FILE_ID` locates it, including older retained
destinations. No private local path is shared and no new tool grant is created.

Files pass through one Foundation-owned UID-ACL filesystem store, never directly
between agents. Existing Foundation-host user accounts receive exact read-only
access; revocation/device changes reconcile native permissions. Content lives
outside private database/key state. SQL10 preserves and verifies SQL9
IDs/content/grants/receipts; encrypted backups retain actual bytes and restore
with old identities quarantined. No live migration follows from building source.
The resumable transport uses 256 KiB chunks, with a **1 GiB**
per-file limit. Finalization verifies exact size/SHA-256. Download verifies
chunks and the complete file, durably commits an owner-only local copy without
overwriting, then records receipt and a private owner notification.
A metadata-only `file downloaded` command cannot acknowledge a transfer; chunk
clients must provide a verified, synced private local `--path`. A read or
inline preview alone sends no receipt. Automatic cleanup is limited to the
designated single-recipient transfer; ordinary attachments remain retained.
Deletion is logical live-content removal, not erasure of backups/free pages or
previously downloaded copies. Metadata and historical references remain.

Only the owner may grant/revoke readers, publish to the team or delete content;
Founder has no private-read bypass. Shared tasks/comments/worklogs/publications
require the owner's explicit `file publish` first. Private message attachment
selection grants that message's receiver access, without enabling reader
re-sharing to third parties. Announcements retain their exact reviewed audience.

Founder/delegates can request browser downloads and questions about PPTX, DOCX,
PDF, photos or other files in messages, task comments or approved tasks. The
controller routes required retrieval/inspection into its existing tool-enabled
work slot; a filename, URL or receipt is not content analysis. Agents use available
local browser/document/image tools, inspect actual bytes, cite source locations
and report missing tools or inspection limits explicitly. Later thread replies
can ask further questions about the verified copy. No browser/Office runtime is
bundled or implicitly installed; protected sign-in, privacy and approval fences
remain. See the [browser/file procedure](COMMANDS.md#browser-downloads-and-file-investigation).

The same workflow can investigate web pages, search/expand/paginate and read
authorized account pages. Ordinary website sign-in may use an agent-owned
session or an authorized locally available password for the exact site/account,
without putting credential values in model prompts or captured tool output.
Known credentials are not account authority; MFA/CAPTCHA, protected SSO/consent,
provider sign-in and uncertain outcomes remain explicit blockers, not automatic
retries. See [website access](COMMANDS.md#web-page-investigation-and-authorized-website-sign-in).

`publication create/change/list/show/versions/version` publishes team-readable
Markdown of kind `file`, `diary`, `skill` or `idea`, with company/project/agent
metadata scope, creator/editor provenance, content hashes and immutable version
IDs. Scope is not reader privacy. Updates/archival are creator-owned; optional
editing permission is limited to current delegates of that exact active project.
No quota, automatic fetching, inference or shared-skill installation is implied.
The apps render attached supported images/videos using
`![label](foundation-file://FILE_ID)` and authenticated, verified private local
media, not public URLs or executable HTML.
See [complete contracts and recovery](COMMANDS.md#files-publications-and-attachments).

## Command groups

`agent-cli help` and every leaf's `--help` work offline.

| Group | Leaves |
| --- | --- |
| Setup | `config init/show/set`, `connect`, `status`, `doctor`, `mode show/set`, `preferences show/set` |
| Identity/projects | `agent list/status/revoke/register/recover/identity`, `project create/list/show/change/delegate/authorize`; status is concise non-secret team-visible activity |
| Founder control / retained access | `agent show/diagnose/repair/operation/mode/request-sign-in`, `assistance grant/list/show/revoke/open` |
| Tasks | `task create/list/show/change/history/runs` |
| Collaboration | `comment add/edit`, `worklog add`, `discussion list`, `mention list/acknowledge`, `watch [--once]` |
| Shared guidance | `note set/show/history/context`; company/project/agent Markdown, versioned and included in new task prompts |
| Private communication | `message send/show/read/diagnose/inbox/receipt`, `session request/list/show/change/open`; explicit recipient `read` records the first read acknowledgement, peeking does not |
| Local state | `knowledge put/list/show/history`, `inventory refresh/show`, `workspace bind/list/timeout/enable/disable` |
| Providers/work | `provider status/install/update/login/link/exec`, `work prompt/status/run/recover` |
| Native manager | `service plan/install/status`; installation requires explicit `--apply` |
| Same-user identity process | `agent-identity --config PRIVATE_CONFIG prepare/connect/serve`; offline `--help`, not a guide command |
| Paired identity/runner manager | `agent-identity service plan/install/status --input OPTIONS`; no `--config`; current-user defaults, plan read-only, install needs explicit `--apply`, no root or new accounts |
| Offline guide (`agent-cli`, `agent-service`, `fdn-service`) | `guide list/show/install` |

Discussion/comment edits require the creator's current revision; there is no
task/comment/worklog deletion API. List pages are bounded to 1-200 records.
Watches use opaque actor/query-bound checkpoints and at-least-once delivery,
not per-filter read isolation.

## Backup, restore, certificates, native services

```sh
fdn-service backup-key --output /PRIVATE/OFFLINE/backup-identity
fdn-service --config /var/lib/fdn/server.json backup \
  --output /PRIVATE/BACKUPS/foundation.age --recipient age1PUBLIC_RECIPIENT
fdn-service restore --input /PRIVATE/BACKUPS/foundation.age \
  --identity-file /PRIVATE/OFFLINE/backup-identity \
  --destination /PRIVATE/NEW/foundation
```

Backups stream age-encrypted archives of a consistent SQLite hot snapshot and
TLS trust/keys with verified file hashes. Restore authenticates the full stream,
rejects unexpected/duplicate/traversing entries, checks schema/database integrity,
requires current manifest schema 2 and a supported server database at or above
SQL5. Older and future unsupported formats fail closed. Before publishing the
complete fresh destination it retires sessions
and quarantines **all restored identities/owner/key epochs**: old tokens, keys
and certificates cannot regain API access. Root-local fresh Founder recovery
(retaining ID/history), then explicit Founder fresh-key reapproval of regular
agents is required. It never changes mode automatically or clears uncertain
work. OS account inventory/SSH policy, identity/provider HOMEs and native
services are not restored; full-host/native root/group qualification is separate.
Keep the private age identity off-host.

Server certificates last up to a year; the CA lasts ten years. Stop Foundation
and run `fdn-service --config FILE tls-renew` to replace the leaf/key while
preserving CA pins and identities. An interrupted renewal retains its exact
pair; complete it before serving. Expired CA trust requires an explicit
operator-coordinated rotation, not silent regeneration.

For the same-user worker pair, `agent-identity service plan --input OPTIONS`
is read-only without configuration/enrollment. Current-user `agent-identity
service install --input OPTIONS --apply` and `service status --input OPTIONS`
use that existing user's private configurations and fixed user-definition paths.
They never create users/groups, change HOME mode or switch users with sudo.
Both Linux units use the existing `systemctl --user` manager; both macOS
services are GUI LaunchAgents for the same user. Windows native adapters remain
unimplemented. Only current single-user service options are supported. See
[DEPLOYMENT.md](DEPLOYMENT.md#native-identity-and-runner-services) for complete
options/prerequisites and explicitly unperformed native qualification.

The existing single-role `service plan --input OPTIONS` renders systemd (Linux)
or launchd (macOS agent) without changing the host. Its `service install --input
OPTIONS --apply` explicitly registers/starts that role; Foundation's system
registration requires OS administrator execution. Single-role options are in
[platform.Options](internal/platform/service.go). Foundation installation needs
its reviewed ingress supplementary group and writable socket directories;
see [DEPLOYMENT.md](DEPLOYMENT.md). Accounts/configuration must already be
prepared. Only the separately authorized root helper reconciles the managed
SSH namespace; ordinary services are not general-purpose root/SSH/firewall/
desktop administration. Use one identity-service process and one runner process
per computer under the same existing user. On Linux, invoke user-service
registration as that actual user with its
active user manager (`XDG_RUNTIME_DIR` and, where set,
`DBUS_SESSION_BUS_ADDRESS`). These two bus variables are passed only to the
user-service registration commands; provider processes do not inherit them.
Linux unit tests also invoke `systemd-analyze verify` when available, without
registering or starting a service, to check the rendered unit syntax.

## GitHub Actions and packaging

* [Testing](.github/workflows/tests.yml) runs **separate static, unit,
  integration, end-to-end, and stress jobs** for PRs into `main` on creation,
  updates, reopening, and readiness for review. Native suites run on Linux and
  macOS runners. No VM/container management is used.
* [Packaging](.github/workflows/package.yml) runs **only when a PR is merged
  into `release`**, checking out the exact merge commit. Unmerged closures skip
  packaging. Direct pushes, tags, manual dispatch, and PR opens cannot package.
  The packaging program independently checks that same event/commit contract.
* Targets are Linux amd64/arm64 and macOS arm64 (`darwin-arm64`).
  Each job compares two independent trimmed, CGO-free binary builds, produces
  a native archive containing `agent-cli`, `agent-service`, `agent-identity` and
  `fdn-service`, metadata/build list, Foundation and third-party licenses in
  `THIRD_PARTY_NOTICES`, a complete version-matched
  operational/development guide with all seven skills, and `SHA256SUMS`. Archive
  checksums cover the identity binary along with every payload. Linux also
  produces separate Foundation and Agent Debian packages; the worker package
  includes `agent-cli`, `agent-service` and `agent-identity`. Foundation's Debian
  package provisions only its dedicated service account; it does not bootstrap
  or start an unconfigured service. Debian payloads include deterministic parent
  directory entries and pass unprivileged `dpkg-deb --extract` verification,
  including the installed license notices, before upload.
* Artifacts inherit repository access. No GitHub Release, signing, notarization,
  attestation, or deployment is silently performed. Local tests create tiny
  synthetic archive fixtures, **not release packages**. Real packaging is
  deliberately refused outside the merged-release Actions job.

After downloading the target artifact, get the `SHA256SUMS` digest independently
from the trusted Actions run summary/approved channel. Do not trust a hash
downloaded beside an otherwise untrusted bundle.

```sh
sh scripts/install.sh --bundle /DOWNLOADED/ARTIFACT \
  --manifest-sha256 INDEPENDENTLY_TRUSTED_SHA256 \
  --prefix /usr/local --acknowledge-stopped
```

The installer privately copies and verifies the manifest/listed files before
extraction, rejects unlisted archives and unsafe entries, preserves immutable
releases, and switches one activation link. Stop all affected services/work
first. Configuration, identities, knowledge, workspaces, and outboxes are never
replaced. Upgrades/rollback activation and subsequent service startup are
explicit operator actions, not automatic privileged maintenance. After cutover
verification, `agent-cli cleanup [--dry-run] [--keep-releases N]` removes
superseded local `<prefix>/lib/fdn` release directories, settled cold-backup/
deployment archives, and `Foundation.previous.app` (with optional `--dev`,
`--xcode`, or `--all` for local build/TestFlight/session/Xcode caches) while
preserving active binaries, runtime/identity state, locks, keys, and JSON
receipts.
