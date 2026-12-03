# Foundation implementation plan

This standalone plan preserves the original product goals while describing the
actual Go boundaries. It is not permission to provision resources, infer
approvals, run models, or publish sensitive data.

## Product and architecture decisions

### Idle-generated recurring tasks, pinned publication inheritance, and retention/restore reconciliation (0.3.80 source)

SQL15 appends `task_occurrences` (`UNIQUE(parent_id, period_key)`) and
timestamp-sequence retention indexes without rewriting SQL1-SQL14. Marker-only
`repetitive` parents without a `recurrence` schedule stay inert. Configured
recurring parents keep work instructions in ordinary task fields while storing
explicit `cadence` (`hourly`, `daily`, `weekly`, `monthly`), `interval`, IANA
`timezone` (with deterministic spring-forward and fall-back DST resolution),
`first_eligible_at`, `missed_policy` (`skip` by default, or bounded `catch-up`
1-32), `edit_effect` (`next-period`), and opt-in `inherit_readiness`. Tasks and
recurring parents can pin immutable `publication_version_ids` and explicit
owner-granted `input_file_ids`; child generation and execution claims recheck
live attachment/publication/grant availability without silently using newer
publication revisions, broadening readership, or installing skills. Assigned
workers propose one deterministic child per eligible period only while idle in
`ai` mode, wake locally at the nearest due boundary without polling, record
scheduling lag versus busy-slot deferral, and replay committed proposals across
restarts. Restored snapshots fence recurring templates with `reconcile_required`
until explicit `recurrence-reconcile`, and Founder/local `retention status/prune`
plus `work retention` bound event/feed/audit/journal growth without erasing
occurrence deduplication or recovery evidence.

### Agent credit usage recording, app display, and Founder date-range query/reset (0.3.78 source)

Workers automatically capture per-invocation credit and token telemetry across
Codex (`turn.completed`), Copilot (`session.usage_checkpoint`, `assistant.usage`
and `result.usage`), Antigravity ACP (`usage_update` and `session/prompt`
`usage`), and Local Ollama (`prompt_eval_count` and `eval_count`, recorded at
0 cloud credits), queuing durable idempotent reports in local state and
publishing to SQL14 `agent_usage_events` and `agent_usage_state`.
Current cumulative credit usage summaries are team-readable on `Agent` records
and `agent-cli agent usage AGENT_ID`, and displayed in both macOS and iOS apps.
Founder alone can query historical credit usages by date range (`agent-cli agent
usage-query --start START --end END [--agent AGENT]`) and reset any agent's
current displayed usage counter (`agent-cli agent usage-reset AGENT --input FILE`)
without erasing historical ledger entries.

### Managed local Qwen 3.8 27B provider and Founder-requested initialization (0.3.56 source)

Workers support `provider:"local"` alongside Codex, Copilot and Antigravity.
`agent-cli local-model init` initializes `qwen3.8:27b` locally or queues a
Founder-only 60-minute `local-model-init` `AgentOperation` (`POST /v1/agents/{id}/local-models`).
Targets probe NVIDIA VRAM (falling back to physical RAM) before downloading the
digest-verified runtime and model weights: `--quantized` / `--quantization`
selects `q8_0` (>=36 GiB) or `q4_K_M` (>=22 GiB), while unquantized `bf16`
requires >=64 GiB. Verified weights publish `authenticated` `model-options` and
can immediately set the agent's preferred model (`--set-preference`), waking
eligible `ai` onboarding/work without cloud provider login.

### Internal continuous improvement and tools (0.3.45+ source)

Self-healing, self-improvement, incident-derived draft tasks and new/existing
internal tools share one owning-project/task/contribution/build/release flow,
starting directly with creating a task that describes what will be done and why.
The reserved Founder-owned Foundation project does not inherit Adhoc authority.
Founder and current appointed delegates triage, adjust task priorities and
approve readiness/verification under the single work slot without artificial
maintenance-allowance limits.
External contribution remains a separate Founder-approved optional action.

Hosted Git is immutable bundle-backed transport and transactional exact refs,
without running agent-supplied server Git commands. Source-bound build recipes
and independently accepted platform outputs feed separately signed immutable
internal releases. Existing files enter deliberate registry custody in the same
file store. Product inventory/consumer bindings distinguish observation,
verified source and managed installation; unknown/vendor tools are not adopted
or internally re-signed by discovery alone.

Native delivery reuses exact Founder/device/generation, fixed expiry/nonce,
independent policy/receiver, encrypted backup, server-first dependency and
uncertain receipt boundaries. New SQL12 and typed source support require
compatible bootstrap, not automatic live activation. Source fixture results
are not native service/root rollout, physical isolation, provider quality,
artifact notarization or full-host/fleet qualification.
See [IMPROVEMENT.md](IMPROVEMENT.md) and [TEST_PLAN.md](TEST_PLAN.md).

### Authenticated model choices and Antigravity CLI (0.3.42 source)

Both apps offer only fresh authenticated models from the chosen enrolled
computer, excluding unverified credentials, signed-out providers and stale
reports. Founder can request an agent-selected default through an ordinary
private message. Agents may deliberately change their own preferred defaults,
including prior Founder choices, with independent revisions and exact replay;
task/provider/model pins, mode, authority and work/retry fences remain intact.

The official standalone Antigravity CLI is a third provider through native ACP
stdio, with read-only authentication/model discovery, fixed tool-disabled text
and bounded nonprompting coding profiles. Versioned native assets require
independent GitHub digests and safe extraction; IDE launchers, arbitrary URLs,
GUI automation, native self-update adoption and credential copying are denied.
Health producers, heartbeat storage and fresh inspection preserve all ten
supported safe components, including environment failures.
Additive DTOs require a compatible source cutover, not SQL migration or automatic
publication/deployment. Fixtures and native help/admission probes are not paid
inference, authenticated-vendor or full-host production qualification.

### Per-agent app diagnostics and supervised native restart (0.3.41 source)

Both apps expose readable per-agent diagnostics at any time, including explicit
private saved snapshots when disconnected. Complete health/clocks/problems and
operation states replace generic field-count views. Founder-only fresh inspection,
exact proven closed-session recovery and runtime reset reuse durable proposal/
replay and server authority; other roles retain only self diagnostics.

A distinct signed native restart reaches a dead target identity/worker via the
independent Foundation root maintenance receiver and administrator-pinned worker
routes. It verifies fixed policy/source/generations, fresh nonce admission,
joined manager stop/shared slot and restarted services/current identity. Keys,
sign-in, state, journals, history, budgets and uncertain fences remain.
Only unchanged verified temporary pauses may restore prior AI; preexisting
manual/newer intent and independent pending-work/report/session fences win.
Lost responses/results reuse native receipts/outbox, not another restart.
Typed payload additions require a compatible coordinated release and explicit
native policy provisioning, not SQL migration or automatic deployment.

### Typed Foundation maintenance failure notices (0.3.40 source)

Foundation-origin blocked/refused maintenance notices include the existing
typed request-update source/state/result descriptor. This preserves the SQL5
maintenance-party guard instead of relaxing or rewriting immutable schema.
Previously a plain system-sender notice violated that guard and left an exact
native decline report pending. Isolated declined/deferred/failed regressions
require both notices, idempotent acknowledgement and unchanged manual mode.
No SQL/API/native payload change or retry/resumption authority is added;
0.3.39 clients/receivers remain protocol-compatible with the patch.

### Foundation-routed native upgrade preflight (0.3.39 source)

Founder `upgrade check/plan/status` supports exact minimal role/identity/platform
targets through the existing authenticated Foundation connection, without
per-target SSH or a cloud login. `--via-foundation` explicitly selects that
route for retained operator configurations. Independent preprovisioned native
receivers handle only typed inspect/challenge/status; ordinary worker ingress
cannot impersonate Foundation's root-private maintenance receiver or supply
helper/policy paths. The original signed install/start-lease and target-owned
GitHub verification/backup flow remains unchanged.

Durable private preflight controls use existing settings/reference receipts,
bind Founder device/target generations and a fixed 15-minute server lifetime,
and report explicit actual observations or failure. They are not ordinary
messages, task/provider calls, work slots, mode changes or install authority.
Plan2 journals retain exact operations/routes/control IDs and the same off-host
recovery key across uncertainty. Unsubmitted status reads dispatch nothing.
Receivers preserve pending observations, prioritize original maintenance outbox
delivery and exit for independent supervisor restart after activated source
changes. No native effect is repeated for receipt delivery.

Compatible binaries/policies/receivers require an authorized initial bootstrap;
old 0.3.36 installations cannot acquire a new control protocol from GitHub
metadata alone. Explicit operator plan1/offline recovery remains supported.
The new typed payload changes the locked fingerprint, not SQL or API/schema/
native version numbers. Source tests are not live service/OS qualification.

### Foundation-routed worker SSH onboarding (0.3.39 source)

Founder can opt into `agent add --via-foundation` when the new worker IP/SSH
port is reachable from Foundation rather than the Founder computer. Direct
remains the default, with no automatic fallback. The exact route is retained in
the existing local saga; old journals remain direct and route changes conflict.
Worker SSH stays end-to-end on Founder through a narrowly typed, Founder-only
native relay. The gateway still permits only API/join stdio, without forwarding,
new TCP listeners, server-side operator credentials or worker OS-account changes.
The internal raw proxy helper accepts only the original Founder's unfinished
retained operation. Its identity proxy pins the connection-local ticket to its
original owner transport across renewal and closes it after local disconnect.
All existing native-stage uncertainty, signed enrollment, exact release and
normal AI/work/spending gates remain. This is not reverse/NAT bootstrap.

The macOS 0.4.8 source exposes the explicit option only with a capable local CLI.
The new typed payload changes the locked native fingerprint; deploy compatible
server, CLI and identity proxies together under separate authorization. SQL and
API/schema/native version numbers remain unchanged. Deterministic authority,
chunk/bound/cancellation, real Unix-proxy renewal/disconnect and actual OpenSSH
host-pin regressions are source evidence, not native rollout qualification.

### Named native entity references (0.3.36 source)

macOS and iOS share readable `@ID`/`@{ID}` links with exact entity routing.
Legacy bare IDs also render as links in prose; code and technical JSON remain
literal. Entity names come from authorized reads, with message/comment/worklog
titles derived from their content and runs from summaries or kind/attempt.
Messages, discussion entries and runs have exact-record pages, independent of
list filters/pagination. Malformed routes cannot become executable actions.
The read-only `task run RUN`, native API and observer query add no schema,
claim, notification or work authority. Provider instructions mark human-facing
references but preserve structured IDs, CLI arguments and retained journals.
Source validation is separate from native upgrades, signing and deployment.

### Preferred models, useful Adhoc evidence and self-message prevention (0.3.35)

Founder can read/set agent provider/model defaults through the CLI and both
apps. Defaults have independent revisions and exact receipts, apply to new
invocations without changing mode/authority or local configuration, and yield
to task preferences. Bounded read-only Codex/Copilot catalogs permit a logged
provider-selected model when a preference cannot be used; provider/authentication
and uncertain-invocation fences remain.
New Adhoc plans carry team-safe meaningful titles, detailed descriptions and
criteria, with separate public reports and transactional lifecycle worklogs.
Private instructions/results remain private, legacy proposals replay unchanged,
and completion still needs independent verification. Ordinary self-message
sends are rejected server-side and in the apps without deleting history.
Additive native DTOs require compatible binaries but no SQL migration.
Deterministic local/native/app tests are source evidence, not live-provider,
physical-device or rollout qualification. A Jira-style task-board redesign is
not part of this source change.

### Bounded task reconciliation and conversation continuation (0.3.34)

Proven joined interruptions enter a distinct bounded recovery run under current
task readiness. Checked retained progress can permit same-task continuation;
unknown effects, unproved cleanup, changed source/authority/mode and exhausted
budgets remain fenced. One reconciliation per interrupted run and three per
specification bound automatic calls. Native never-invoked claims release only
unused reservations. Thread-only task resolution, requester/executor mode
separation, retained original-source guards and per-cycle reply operations
prevent replacement tasks, vague guard loops and duplicate effects after a lost
acknowledgement. Synthetic exact-size nested ZIP/XLSX and native process-join
tests verify actual output and conservative blocked states. Optional protobuf
fields are additive; no SQL migration, live task retry, publication or rollout
is implied by source acceptance.

The unreleased inspection refinement supplies controller-verified inspection
admission/budget and a paired CLI, requires native source-bound inspection
receipts and observed blockers, distinguishes expected new-output absence from
missing inputs, and keeps preparation's sandbox separate from later coding.
An exact authority-bound `recovery-review` permits one corrective review without
resetting spent counts or clearing execution uncertainty. Metadata-only refusals,
foreign receipts, changed files and unresolved effects remain fenced. This
refinement uses the existing native task-change/report shapes; no new native
payload fields or SQL migration are added. Opt-in real-provider synthetic
validation remains separate from default deterministic suites and deployment.

### Renewal-safe authority watches (0.3.33)

Validated owner renewal hands off only blocking update/event reads, preserving
the exact cursor and logical caller across old certificate expiry. The owner
generation and uninterrupted owner lifetime must match; no mutation, inference
or uncertain effect is replayed. Other calls retain normal drain/expiry rules.
Genuine loss of authority or transport remains a safety stop, reported as an
authority-channel interruption instead of a generic provider failure. Native
mTLS/Unix expiry regressions and mutation/revocation/caller-cancellation tests
cover the source behavior; isolated live-provider reproductions are separate
from default CI and do not qualify a deployed fleet.

### Native coding-tool configuration binding (0.3.31)

Coding children receive the already loaded exact worker configuration through
local `FDN_WORKER_CONFIG`, making bare worker CLI/service tools use their own
installation even when its configuration is not at the HOME default. Explicit
flags win; Foundation server commands ignore that worker context. Inherited
unrelated values are stripped and text-only calls receive none. No paths enter
provider prompts/argv/public DTOs, and no configuration/identity/state is
discovered, copied or moved. A real compiled-CLI child regression verifies the
native boundary rather than a fixture's direct API substitute.
Retained live provider evidence also showed a valid final reply rejected after
Codex's human diagnostic stream exceeded its cap. Managed Codex exec calls use
the capability-checked JSON event mode and still read the exact final-response
file. Actual output overflow remains failure; no log cap is raised or truncated
into success. Native-owner ping/revocation fixtures use real buffered Unix
sockets, retaining the unchanged production framing/admission deadlines.
The release's independent repeated Linux cleanup gate also exposed a native
PID-observation race: only proved disappearance of the exact old kernel group
can complete cleanup despite changed PID metadata. A live/replaced group or
permission/I/O failure remains fenced and is never adopted or signalled.

### Routine renewal and bounded inbox catch-up (0.3.30)

Owner-certificate renewal drains admitted native calls while new requests use
the renewed transport; expiry/revocation/owner loss still cancel immediately.
Settled tool-disabled failures before any reply application no longer globally
fence unrelated work. Only transient interruptions use a persistent per-source
budget of three total attempts with 5/10-second backoff, current authority and
pause checks. Exhausted/permanent sources retain evidence and protected help
without starving other messages/files. Genuine process uncertainty, coding
effects and possibly applied decisions keep exact recovery/retry requirements.
Tests cover the actual binary renewal failure and paused-file catch-up with
real verified private fixture bytes; these are not live-provider qualification.

### Logical sharing views after owned transport cancellation (0.3.29)

Expected cancellation/deadline errors from an owned byte-stream teardown leave
the authorized logical viewer reconnectable at its original expiry. They do
not become a failed session merely because the surrounding supervisor is still
running. Explicit closure, current authority, revocation, protected surfaces and
native cleanup/input fences remain independently enforced.

### Native terminal long state paths (0.3.28)

tmux creation, observation, passive attachment and owned cleanup use a relative
socket address from the same private parent when an absolute address exceeds
the platform Unix limit. Canonical socket/ownership records and user state stay
unchanged; explicit pane working-directory selection preserves approved
workspace behavior. Real long-path regressions check native output, kernel
ownership and cleanup. Existing unproven launch evidence is not erased or
declared safe by this change; native rollout qualification remains separate.

### Verified native maintenance receipt reconciliation (0.3.27)

The independent request receiver recognizes the exact signed permit's already
verified native receipt while completing its original queued request. It records
the normal target decision/result lifecycle without repeating service stops,
backups, installation or native start admission. A changed permit remains a
conflict. This supports an explicitly authorized coordinated strict-protocol
cutover; it does not retry unknown/prepared work, renew expiry, change mode or
grant new OS authority. Native rollout qualification remains separate from
source fixtures and must be recorded from actual observed outcomes.

### Unified selected-resource sharing source work (0.3.26)

SQL11 adds private target-owned terminal inventory/selection. Founder opens
logical terminal/VNC views during execution by role; delegates require explicit
server-fixed approvals of at most 24 hours, reusable only until original expiry.
Target/Founder selection updates the same view without renewing it. All bytes
cross Foundation's authenticated native relay; no peer routing is introduced.
Execution output uses owner-only bounded live logs and managed read-only tmux
mirrors, without converting batch providers into interactive inference.
Linked input leases require a Founder request and task-safe target acknowledgement
under the existing work slot and cleanup fences. Protected credential UI remains
human Founder-only. RFB filtering, target-owned VNCAuth, CLI/observation/mobile and
shared app controls are source implementations, not live OS/backend/provider,
secret-isolation, security or fleet qualification. Real native prerequisites and
any skipped/blocked qualification must be reported separately.

### Web pages and scoped website sign-in source work (0.3.25)

The existing-tools workflow also covers actual web-page inspection, ordinary
navigation/search/filter/pagination and authorized authenticated pages. Known-
password ordinary website sign-in or reuse of an agent-owned session is allowed
under exact current site/account authority, with credentials read only by a local
non-logging routine and sanitized content returned to the model. Password
possession alone grants no account/disclosure authority. Verify the authenticated
account/page rather than a form submission or HTTP status, and never blindly
repeat rejected, challenged or uncertain login effects. Foundation/provider
authentication, MFA/CAPTCHA, protected SSO/consent and human sessions keep their
existing boundaries. This adds no credential store, managed browser, native/schema
change or live website/credential-isolation qualification.

### Browser/file investigation with existing tools source work (0.3.24)

Ordinary Founder/delegate messages, relevant task comments and approved tasks
can request browser downloads and questions about PPTX/DOCX/PDF/photos. Tool-
disabled planning preserves the source, questions and required browser method
in a source-bound action; actual inspection uses the existing claimed work slot.
Copilot coding permits page retrieval with `web_fetch`, not browser automation.
Agents use available local browser/parser/image tools, verify downloaded bytes,
cite content locations, distinguish text from visual evidence and report missing
tools or unsupported content instead of guessing from metadata/receipts.
Follow-up questions reuse verified local copies and the exact thread context.
No managed browser/Office runtime, implicit installation, new controller,
automatic URL fetch, schema/protocol/authority change or live-browser/model
qualification is implied. Private files are never automatically sent to external
converters or exposed through shared task records.

### Human help and normal local access source work (0.3.22)

Typed protected help-message actions open an exact unexpired scope from desktop
and foreground iOS. Existing active grants are reused; a missing grant requires
explicit Founder review/authorization before opening. Server-side session
creation rejects expired/resolved notices and changed parties/provider/project/
task/screen scope. Phone terminal bytes use a binary-only app-private bridge;
VNC uses trusted bundled assets, ephemeral loopback browser state and existing
pinned SSH/mTLS relay. No credential UI enters JSON, transcripts or clipboard.
Foreground teardown closes owned sessions without changing automation mode.
Current task status stays at the top level across tabs/scrolling in both apps.
Approved coding calls use normal installing-user filesystem/command/component
access without a redundant workspace opt-in; explicit disabled bindings,
task/mode/uncertainty/OS/financial authority remain. Text-only controller calls
remain tool-disabled. Source/build fixtures are not a live rollout or physical
phone/provider sign-in/privacy qualification.

### Shared capacity and environment source work (0.3.17)

Startup capacity discovery and environment reporting use one native collector
and the existing private inventory. Onboarding receives detailed stable system
facts alongside its original observations/hash. Native and embedded reports
project that snapshot and refresh only live memory/storage usage, runtime and
Foundation executable details; embedded initialization performs no desktop
tool/network discovery or subprocesses. Legacy inventories are enriched
transactionally without changing historical review hashes, unknown counts,
identity, knowledge, journals or exact-operation evidence. Explicit inventory
refresh creates a new review basis; periodic telemetry does not invoke AI or
rewrite it. Live usage exceeding a retained total blocks reporting pending an
explicit refresh. Public environment DTOs, the locked native payload contract,
API/native versions and SQL8/localSQL1 remain unchanged. This is local source/
fixture work, not a live deployment or provider/fleet qualification.

### Monitoring and scoped announcements source work (0.3.16)

Both apps display current reported computer OS/CPU/memory/storage and Foundation
executable details with independent device/key binding, installed versus running
source and server-timed stale/missing states. Native workers and foreground
mobile hosts publish safe observations without private paths, provider probes
or new slots/controllers.
Founder/current delegates preview exact global/project broadcast audiences and
send notices, autonomous action requests or upgrade intents. Each recipient has
an ordinary private durable thread and exact replay; authority changes fence
source-bound actions. Existing nondestructive permissions remain usable without
per-message signoff. Destructive changes/new costs require case-by-case Founder
approval; software replacement retains exact signed native upgrade authority.
API/native versions and SQL8/localSQL1 remain; additive DTO ledger/fingerprint
changes require compatible binaries. Publication/live rollout are separate.

### Founder desktop onboarding source work (0.3.15)

The macOS app adds a Founder-only Add agent form and fresh sign-in requests,
plus a protected native PTY/tmux terminal and an embedded ephemeral VNC browser.
`agent add` performs explicit fresh-worker SSH bootstrap using the existing OS
account, independently confirmed host pin and exact published server release.
Only signed public enrollment material crosses machines; installation,
registration, connected native services and provider authentication stay
distinct. `agent add-status` and `assistance status` inspect retained outcomes
without retrying uncertain native work, creating sessions or starting login.
There is no server/root installer, live-state adoption, Founder-device
enrollment, new controller, inference authority or schema/protocol change.
Local fixtures and a development bundle do not qualify live SSH, provider,
desktop/VNC, native reboot or distribution behavior.

### Response-by-default source work (0.3.14)

Fresh ordinary CLI/API messages and desktop/mobile human replies request a
response unless explicitly disabled. Existing AI-mode text replies use the
recipient's provider/model and serial controller; manual mode and independent
authentication/safety/spending gates remain unchanged. AI replies can request
subsequent replies; at 100 round trips Founder receives one informational
warning, not an interruption or cutoff. The controller loads relevant original/
recent thread and task context and handles later messages independently.
Assigned/mentioned task comments use exact generation-bound attention.

Further retrieval/actions use durable source-bound plans and self-assigned
Adhoc records under narrow standing readiness, then the existing tool-enabled
claimed execution path. Applicable skills/context and actual checks are
referenced in the source reply only after the real report is acknowledged.
Private requests/results are not copied into shared task records. There is no
new controller/slot, blind inference/action retry, SQL migration or native
payload field/type. Existing stored messages, drafts, proposals, mode, OS,
spending, verification and uncertainty fences remain. Publication/deployment
are separate from source/fixture acceptance.

### Foreground mobile source work (0.3.13)

The `mobile` facade/C bridge embeds bounded CLI reads/manual dispatch and the
identity service's owner/renewal/proxy into an app-linked foreground host.
Pinned in-process SSH replaces only the mobile subprocess boundary; mTLS,
purpose/owner generations, protobuf and proxy method/path restrictions remain.
An app-private capability attachment avoids sandbox Unix-socket path limits,
without claiming kernel peer credentials for an in-process channel. Desktop
native entrypoints retain their kernel-checked sockets and OpenSSH subprocess.

There is no second controller, work slot, provider inference, native receiver,
desktop-health overwrite, background daemon, Mac relay or copied key. Swift
uses the same core manual policy, threads and exact proposal/replay store.
The native development app and compile/fixture/simulator evidence do not imply
physical-device enrollment, signing, production or App Store qualification.

### Desktop observation source work (0.3.12)

The local desktop wrapper adds private historical message/thread pagination and
one read-only `agent-cli observe` stdio session. It reuses bounded, authorized
private/shared feeds with entity selectors and current-watermark snapshots.
SQL8 appends query indexes without changing shipped SQL1-SQL7 or business data.
Ordinary business changes invalidate only matching subscribed reads; remaining
local/health sampling is inside the observer and active-interest-only.
Read-only `discussion show ENTRY` and observer `entry` reads resolve original
comment ancestors outside loaded pages; worklogs remain distinct records.
There is no UI polling loop, new controller/owner, direct UI database access,
HTTP listener, inference or automatic mutation retry implied. Existing human
writes retain their operation IDs, revisions and uncertain-outcome evidence.
Live enrollment, source-bound release and physical mobile qualification remain
separate gates.

- One computer per non-Founder identity and one active work slot per agent.
  Founder may enroll independent keyed computers and retain multiple live
  connections under the same actor; this never creates additional work slots. The
  existing installing OS user owns identity keys, provider state and runner work;
  identity and runner processes share its UID/HOME without new users/groups.
- Every non-Founder is autonomous/unattended; only Founder coordinates human
  needs and explicitly pauses/resumes global mode. Delegates may be AI agents.
- Persistent scoped Founder-issued assistance authorization survives restarts
  and live-connection expiry; targets need no human or repeated consent.
- One authoritative binary TLS message service and embedded SQLite; agents never write the
  server database directly. Service-controlled policy applies to every client.
- Pinned SSH forced stdio (`fdn-api`/`fdn-join`) into local Unix ingress plus
  inner mTLS; no API TCP listener, bearer bootstrap or token-only runtime.
- A dedicated Foundation SSH account/UID per enrolled computer, including each Founder device;
  kernel peer UID must agree with certificate instance/agent/key/owner epochs.
- Founder-only signed public registration; private software keys stay in the
  installing user's private identity state, never provider prompts/shared records.
  Process separation is lifecycle organization, not same-user key isolation.
- Confirmed different simultaneous non-Founder owner keys plus a fresh incumbent binary control
  ping ban the entire identity, including the original. Founder is exempt from
  duplicate-owner auto-ban, not account/certificate/generation checks. Stale/dead
  reconnects, ordinary CLI traffic, collisions and unproved attempts do not ban.
- Recovery is explicit with fresh keys/generations; Founder recovery is only
  root-local private Unix maintenance, not an agent gateway capability.
- Software-first account/key isolation, not physical clone prevention: full
  software/RAM clones and sequential use remain possible. Native hardware
  signing is optional future work; no adapter or attestation is implemented.
- Founder/project delegation controls assignment and current readiness/result
  approval; local tool permission and financial/legal authority stay separate.
- Human and automatic launches use one controller/prompt and identical fences.
- Agent-owned local memory, skills and knowledge precede shared publication.
- Deliberately published company/project/agent Markdown notes carry shared
  instructions, missions/goals, skills and references. Founder/current scoped
  authority/self control edits; every new task call receives the applicable
  snapshot without publishing private memory or automatically fetching resources.
- Clarification is productive question/answer/specification refinement, followed
  by exact-current signoff. Questions can also pause active work safely.
- Keep three snapshots per mutable source, never hidden unbounded history in
  receipts. Source/audit/event/run retention is a separate future policy.
- Private material stays local. Deliberately published future files/diaries/
  skills/ideas are team-readable; no promised per-file read isolation.
- Current targets: native Linux Foundation, Linux/macOS ARM64 agents; release
  binaries for Linux amd64/arm64 and macOS arm64.

## Delivered phases and ongoing acceptance

| Phase | Implemented Go scope | Verification boundary |
| --- | --- | --- |
| 1 | Module/contracts/configuration, private storage, migrations, TLS, reproducible packages | Local suites and source-bound CI; unsigned/unattested artifacts |
| 2 | Signed public registration/recovery, agent-named Foundation SSH accounts with retained legacy names/UIDs, same-existing-user identity/runner services, Unix/mTLS/owner fences, grants/revocation, heartbeat, native adapters, encrypted backup/restore | Software security integration acceptance is ongoing; local fixtures are not native Foundation multi-UID/deployment/reboot qualification or Windows runtime support |
| 3 | Projects/tasks, approval/verification, histories/revert, discussions with agent-name/ID mentions and watch, shared company/project/agent Markdown notes, local knowledge/inventory/workspaces | Raw API policy/races, pinned per-call note context and offline persistence |
| 4 | Codex/Copilot adapters/install/update, protected authentication, private messages, consented tmux/VNC relays | Synthetic inference; real local streams; no implicit live-provider/desktop certification |
| 5 | Onboarding, separate scope/acceptance review, actual-answer refinement, signoff, serial execution and independent delegated verification/rework, pause/retry/recovery/outbox, idle research | Native binary and isolated Git/PR fixtures, exact-result authority, crash/lost-ack/restart fences; completed != accepted; no live vendor/GitHub qualification |
| 6 | Explicit versioned file/diary/skill/idea publications, private staged file uploads/grants, verified download receipts/automatic designated-transfer cleanup, message/task/discussion attachments and native inline media | Raw API, storage/hash/privacy/migration/replay/path tests plus native shared-client fixtures; no deployment, physical-device or erasure/capacity qualification |
| Operational continuity | Six portable skills, full development/operating guide, offline binary access, package/home discovery and explicit prompt context | Current-source guide/catalog/install/prompt checks; preserve user data and modes |

The first usable vertical slice is installation, fresh Founder and worker
enrollment, project/task creation, authorized assignment/readiness, approved
execution and separate verification. Missing provider authentication remains an
explicit prerequisite, not success or an empty-work result.

## Read-only worker health and stuck-work diagnostics

Operational execution coordination is message-first: private typed requests,
recipient-owned acceptance/refusal/defer reasons, linked non-forcing follow-ups
and actual result replies. Work still uses existing approved task execution;
exact native upgrades use independent policy-bound request receivers, including
a deterministic Foundation handler. Central safety/authority records remain
immediate. Source fixtures do not imply receiver provisioning, protocol rollout
or a live upgraded request workflow.

The supported inspection leaves are `agent-cli agent diagnose AGENT_ID` and
`agent-cli message diagnose MESSAGE_ID`, using typed authenticated read-only
endpoints. General agent diagnosis is Founder/self; message diagnosis remains
strictly party-private. Local work/service status includes a timestamped `health`
snapshot, with effective provider/model versus configured reply preference,
phase/deadline and separate liveness/progress clocks. Missing/stale/unknown data
and non-authentication blockers remain visible, including after sign-in.

Workers optionally piggyback version-1 observations on existing 30-second
heartbeats; old bodies and the `Agent` response remain compatible. Bounded
service-owned latest-report/incident settings need no new migration (API/schema
2, server SQL 5, local SQL 1). The non-AI server watchdog monitors missing
heartbeat/report (90 seconds), deadline plus grace (30 seconds) and eligible
unexplained queued replies (120 seconds), including manual Founder. It does not
classify pause/no-response-requested/idle/in-deadline work as stuck. Protected
scoped alert/recovery messages persist and dedupe independently of 15-minute
sign-in notices; none of this starts login/session/inference/retry/resume/recovery.
Native/outside monitoring is still required for a Foundation outage.

CLI/guidance acceptance is limited to the focused source checks documented in
[TEST_PLAN.md](TEST_PLAN.md#diagnostics-cli-and-guidance-acceptance). Server/worker
regressions are separate, and no live Agent1, deployment, inference or release
qualification is implied.

## Founder on-demand inspection and exact closed-session recovery

The source adds `agent diagnose AGENT --refresh` and
`agent repair AGENT --input FILE`, with one common
`agent operation REQUEST_ID` state/result lookup. Unflagged diagnosis remains
saved read-only GET, and `agent recover` remains identity recovery. Founder-only
version-1 controls bind requester/target generations and immutable 900-second
expiry; protected server-only messages/results cannot be forged through ordinary
message send/receipt and do not become model prompts. Queued/checking/offline or
expired controls are not fresh success. Operation lifespan is separate from
provider/sign-in-notice/live-session deadlines. Dynamic `server_observed_at` and
server-anchored result `captured_at` distinguish server capture/expiry from target
inspection/provider/health UTC observations; skew cannot renew control authority.
The dynamic server projection is excluded from immutable fingerprints.

The dedicated non-inference worker loop performs bounded safe refresh checks
while paused/fenced/busy. Provider observation remains separate from in-flight
health; credentials present but unverified do not prove usability, and ready is
observed rather than inference-tested. Exact recovery requires the current
server-confirmed terminal session/fence SHA256, current generations, shared
`work.lock` and pre-existing durable native `CleanupProven` evidence, with atomic
local mutation/receipt and exact result replay after network uncertainty.

Old/unproven fences without native ownership return `operator-required`; native operator action
may still be needed for retained Agent1 state. No name/PID absence proof,
arbitrary process stop, journal/inference retry, pause bypass, identity recovery,
evidence erasure, session open, sign-in renewal, native restart or new spending/
task authority is provided. Already-approved ai work may resume only when all
independent fences permit; inspect operation then diagnostics for actual progress.
CLI/proxy/guidance fixture checks are separate from server/worker acceptance and
from live Agent1, native deployment, release or vendor qualification. No deployment
or version bump is part of this source-only work.

## Autonomous target-owned interactive recovery

Founder-only `agent reset AGENT_ID --input FILE` now adds an explicit
identity-preserving runtime control, including Founder self-reset. It cancels
and joins the daemon's owned controller/session work, retries owned cleanup and
reinitializes its in-process supervisor/scheduling. It keeps mode, identity,
authentication, notes, workspaces, history, journals/outbox and retry authority.
Recognized terminal legacy tmux endpoints now receive bounded target-native
cleanup under reset's joined slot: exact private socket/inode, kernel peer/start/
group and pane-parent checks, native stopped proof and preserved retired inode
precede atomic matching-fence retirement. Missing historical ownership journals
alone do not strand reset. Independent uncertainty, replaced endpoints,
unavailable kernel inspection and genuinely unprovable resources still remain
operator-required; automatic cleanup and exact repair do not gain this scope.
The existing protected operation protocol supplies fixed expiry/generations and
exact result replay; a started interrupted reset never cancels newer work again.
This is not native service restart, factory reset, deployment or provider login.
The reason-only native payload and all SQL/protocol versions stay unchanged.

Routine session cleanup now precedes operator escalation. The manager retries
the exact endpoint it opened with bounded native calls and 1-30-second backoff;
failed closes are retryable, and proved no-process tmux preparation failures
retire their own fences. New tmux ownership records bind target/session/fence
generation, private socket, UID, process group and kernel process start identity.
Closing or server-confirmed terminal attempts can recover after a daemon restart
without adopting another process or launching login again.

Cleanup proof uses exact fingerprint comparison; retirement and its private
local receipt are atomic. Existing local-safety updates wake eligible ai work
without mode/approval/budget/retry changes or inference replay. The server
suppresses human session-fence alerts for a 30-second server-timed recovery
grace, so transient cleanup does not interrupt Founder. Authentication and
other essential blockers keep their existing separate rules.

Legacy missing ownership, an incomplete launch identity, unavailable authority,
active sessions, busy/uncertain work and unprovable cleanup remain explicit
stops. No source fixture proves live Agent1 recovery or deployment. Local SQL1,
server SQL7, API/schema2, native protocol2 and the locked payload schema are
unchanged by these local ownership records.

## Current acceptance gate: software-first identity security

API/schema contract **2**, server SQL migration **7** and preserved local SQL
**1** are the current implementation target. This is mandatory security work,
not an optional hardware milestone or permission to bypass existing project/
work policies. Source integration and exact test outcomes must be confirmed
before marking this gate complete.

- Current signed public preparation/Founder registration and enrolled-identity
  recovery; no bearer invitation, token-only runtime or public TCP bootstrap.
- Root-local narrow account provisioning, unique Foundation-host SSH UID for
  every agent including Founder, protected forced stdio and separate private
  Founder-maintenance channel; main server remains unprivileged. Internal
  provision/disable carries positive retained key generation: reject stale or
  same-generation changed keys, preserve exact replay/disable tombstones and
  UID/name during fresh-key recovery, and fence registry/returned/post-bind
  tuples. No new root method/CLI flag; native-source race/vet replay-hardening
  reruns were reported passing, but final all-suite acceptance remains pending.
- Same-existing-user identity service and runner with separate private state;
  runner stores public AgentID and uses a peer-checked owner-only local proxy.
  Supported `agent-identity service plan/install/status --input OPTIONS` uses
  current-user defaults and two user service definitions, with explicit `--apply`
  and no root, hidden users, group provisioning or privileged switching.
  Only current single-user service fields are accepted; foreign accounts fail.
  Fresh-key recovery uses an empty sub-StateDir in the same user's HOME while
  retaining old evidence and all runner state; no automatic rotation.
  Device/ephemeral owner mTLS still agrees with Foundation ingress peer and epochs.
- Fresh proved simultaneous different non-Founder owners ban the whole identity
  and close API/streams; crash/reconnect/CLI/public collisions/unproved
  attempts do not ban. Explicit fresh-key recovery retains work/evidence fences.
- Founder-only `device register/list/revoke` preserves one actor while assigning
  independent keys/SSH accounts and concurrent owner generations. Device
  revocation leaves other computers connected; whole-Founder recovery/restore
  retires all old device credentials. SQL7 preserves current SQL5/SQL6 state.
  This adds no phone/browser client or per-device worker-management API.
- Rootless/recording/in-process SSH and real Unix/TLS regressions are separate
  from business fixtures with injected authentication/separate HOME. Coordinator-
  confirmed strict Unix/attachment source results do not finish all-suite
  acceptance after subsequent restore/lifecycle changes; see
  [TEST_PLAN.md](TEST_PLAN.md) and [SCENARIOS.md](tests/e2e/SCENARIOS.md).
- Current backup manifest schema2 and supported server SQL5-or-newer are required;
  obsolete and future unknown formats
  fail closed. Restore quarantines ALL identity/owner/key epochs before
  publication. Root-private fresh-key recovery recovers the sole enrolled
  restored/banned Founder retaining ID/history, then active Founder explicitly
  reapproves regulars. No old credential resurrection or automatic mode change;
  enhanced restore and final all-suite acceptance remain pending.
- `agent-identity` belongs in reproducible builds, every native archive,
  checksum-covered payloads, Debian worker packages and installer activation.
  Test synthetic payloads; no actual local release packaging or deployment.

**Explicitly unperformed:** native multi-UID filesystem/users/groups, installed
sshd/systemd/launchd, root recovery/reboot and hardware qualification. Software
keys/RAM and sequential use remain clonable. Optional future native hardware
signing does not change the software-first acceptance requirement; no hardware
adapter or attestation is part of this implementation.

## SSH-native messages and scoped push: source implementation

The version 0.3.0 worktree implements the following slices from the 0.2.11
`ae390a55` baseline. Native protobuf protocol is **2**, application/schema is
**2**, server SQL is **4**, and local SQL remains **1**. See
[CAPACITY.md](CAPACITY.md) for the approved profile and measured outcomes, not
an inferred production capacity claim. Full source-suite/release and actual
native deployment qualification remain separate gates.

The clean internal transport cutover intentionally adds no native HTTP
compatibility layer. Existing JSON business fixtures remain explicit test
adapters; normal processes use only binary SSH/mTLS/Unix sessions. Kernel-based
principals and current certificate/owner-generation proofs are retained.
An OS-only replacement for those proofs is **not** claimed or enabled.

### Observed local acceptance

On 2026-10-25, the 0.3.0 worktree based on `ae390a55` passed
`bash scripts/test.sh all` with Go 1.27.1 on darwin/arm64: static/module/vet and
three-target builds, all race-enabled unit/integration checks, actual compiled
binary e2e workflows and stress. Protocol generation checks are in the static
suite. This is local evidence, not a claim of Linux runtime CI or a release.

All S0-S7 source slices below are implemented and locally qualified. The
unchanged 1,000-logical-identity harness additionally passed ordinary and race
builds: final update p95/p99 10.324/11.202 ms ordinary and
159.452/169.139 ms with race; cancellation p99 0.491/1.366 ms. Earlier failing
race tails and the actual writer-admission fix remain recorded in
[CAPACITY.md](CAPACITY.md).

No live system was wiped, restarted or redeployed. Release packaging/rollout
still requires its authorized source-bound workflow and verified Foundation/
agent machine, account and state-path inventory. Browser/vendor HTTP edges,
native multi-UID/sshd/service/reboot and OS-only key-generation admission remain
separate qualification; they must not be inferred from this source gate.

### Target architecture and scope

- Use persistent, bidirectional SSH stdio streams as the communication backbone.
  Replace internal HTTP/JSON and WebSocket exchanges with bounded, typed protobuf
  messages; do not introduce gRPC, an HTTP replacement framework, or a broker.
- `agent-cli` and `agent-service` attach through peer-checked local Unix IPC to
  the separate `agent-identity` service. That service owns keys and upstream
  connections; CLI attachment never creates another identity owner.
- Foundation derives the connecting principal from the fixed gateway's kernel
  peer UID and registered account. Never accept a claimed UID/AgentID as proof.
  OS permissions govern account/socket admission; Foundation transactions still
  enforce project, task, private-party, approval, mode and generation authority.
- Commands/results, explicit queries/snapshots, scoped updates, cancellation,
  checkpoints and keepalives share a small application message protocol.
  Request/reply behavior does not require a general RPC framework.
- One logical agent session may use separate purpose-bound SSH streams.
  Owner liveness and cancellation must not wait behind desktop/bulk bytes or
  inference. Do not assume the current native SSH adapter multiplexes all
  traffic onto one physical SSH connection.
- Cover ordinary business traffic, local IPC, activation/owner control, private
  maintenance, account provisioning and remote relay transport. Browser-facing
  viewer HTTP/WebSocket and external vendor/download protocols are separate
  edges, not internal coordination transports.
- Keep SQLite, existing domain policy and retained JSON persistence/evidence.
  This is not a database replacement, general replication system, new automation
  switch, shell-command-per-action design, or authority to deploy.

### Ordered delivery and dependencies

Each row records the bounded implementation/review slice and its exit gate.
S1 and S2 can proceed independently after S0; S6 need not block push development.

| Slice | Depends on | Deliverable and exit gate |
| --- | --- | --- |
| S0: specification and baseline | None | Freeze protocol/security/compatibility contracts, agree workload and numeric SLOs, then capture an isolated current-source baseline |
| S1: OS principal and session fences | S0 | Prove kernel-bound admission, stale-session rejection, recovery and duplicate-owner behavior; explicitly decide whether inner mTLS can be retired |
| S2: typed message session | S0 | Reproducible protobuf generation, bounded framing, multiplexed command/result/update handling, cancellation, backpressure and version tests |
| S3: server and identity adapters | S1, S2 | End-to-end binary commands/queries through existing policy, with legacy operation/outbox replay and strict IPC capability separation |
| S4: durable scoped updates | S3 | Transactional change records, post-commit wakeups, private routing, consistent snapshot/replay and reconnect/slow-consumer proofs |
| S5: worker and CLI cutover | S4 | Replace discovery pollers with durable update admission and existing serial execution; preserve CLI output, health, pause and recovery behavior |
| S6: remaining internal transports | S3 | Migrate purpose-bound relays and narrow maintenance/provisioning surfaces without expanding their authority |
| S7: qualification and retirement | S5, S6 | Pass compatibility, failure and fleet acceptance; retire internal HTTP only after all callers migrate; prepare a separately authorized release |

### S0: freeze contracts and measure the real baseline

Inventory every internal caller and control path, including manual commands,
cached diagnostics, explicit refresh/repair, help delivery, health monitoring,
native maintenance and relays. Distinguish temporary compatibility adapters
from the final HTTP-free internal transport.

Agree frame/queue/in-flight limits, deadlines, connection/recovery limits,
notification and cancellation p95/p99 SLOs, fairness and the idle traffic budget
before implementation. Follow [CAPACITY.md](CAPACITY.md) for connected/active
counts, workload, state growth and measurement conditions. Include the separate
five-second control poll and busy-run guards, not just shared-event polling.

Define protocol and application compatibility separately from SQL migration
versions. Specify presence/default semantics, typed failures, cursor validity
and the server-first upgrade/retirement path. Authentication failures and
incompatible versions must never silently fall back to another protocol.

### S1: establish OS-backed admission without weakening current security

Preserve dedicated Foundation accounts/UID reservations, pinned SSH, fixed
gateway commands, no arbitrary shell/PTY/forwarding, protected Unix socket
permissions and owner-only same-user worker IPC. Replace HTTP path/method
allowlists with equally narrow typed-message capability checks.

Define how an admitted SSH transport is bound to the approved key generation,
instance, purpose and owner session. A UID, client-claimed generation, or lookup
of the registry's latest generation alone is insufficient. Prove that a
previously authenticated SSH transport cannot open newly accepted channels after
revocation/fresh-key recovery. Removing an authorized key or locking an account
does not prove existing transports have stopped; account/UID reuse is forbidden.

Keep the current ephemeral-owner possession proof and same-owner reconnect
semantics. Replace WebSocket liveness only with an equivalently fresh,
authenticated binary challenge/response. Different proved live owner keys plus
fresh incumbent liveness must still ban the whole non-Founder identity;
ordinary CLI connections, stale owners and unproved attempts must not.
Founder device enrollments and concurrent owners retain all other generation,
account and proof checks and share the same agent work slot.

**Security gate:** retain current inner mTLS/generation proofs until the proposed
OS-backed replacement proves those guarantees. Binary messaging and HTTP removal
can proceed with mTLS retained; SSH-only authentication is a separate acceptance
gate, not a UID-only fallback. Separate-HOME and injected-UID fixtures do not
qualify actual native multi-UID/session-revocation behavior.

### S2-S3: implement the narrow protocol and preserve logical operations

Use a bounded length-prefixed protobuf envelope with explicit protocol
negotiation and typed command/result/query/update/control variants. Keep
connection-scoped correlation IDs distinct from durable operation IDs and update
cursors. Pin generation tooling and verify generated-source reproducibility.

Define field presence for edits, numeric/enum validation and unknown-field/version
policy. Reject unsupported or privileged message kinds explicitly. Bound frame
allocation, decoded collections, queues, in-flight requests and stalled writes;
test truncation, malformed lengths, disconnects and cancellation. Multiple local
CLI clients must not collide or interfere with the service's pending requests.

Reuse [domain contracts](internal/domain/) and [transactional policy](internal/foundation/).
Do not implement policy only in a generated client or accept mutable server-owned
fields through a general-purpose payload. Keep private owner/signing/control
operations inaccessible to runner IPC; no generic privileged invocation method.

Preserve existing logical action/request fingerprints, receipts and errors.
Protobuf bytes must not become a new fingerprint that invalidates retained
operations. Test cross-transport replay, including lost acknowledgements and
same-operation/different-input conflicts. Translate retained local HTTP
method/path/body proposals and outbox records into their exact known typed
operations without rewriting the original evidence or invoking a model again.

Keep current databases, identities, knowledge, journals, fences and configuration
bindings. Add ordered server migrations only for new durable structures; do not
rewrite shipped schemas. Prefer existing local durability structures; if a new
format/schema is necessary, version and compatibility-test it explicitly.

### S4: make durable, relevant updates the normal discovery path

Append change records in the same transaction as accepted business mutations;
notify in-memory subscribers only after commit. Rollbacks and exact operation
replays must not create phantom or duplicate business changes. Waiting sessions
must not hold SQL transactions/connections or query on each keepalive tick.

Cover task/specification/assignment/result changes, project authority, discussion
and attention generations, private messages/read/disposition, sessions/grants,
mode/revocation and protected agent operations. Notify both former and current
affected assignees/delegates/owners where authority changes. Do not broadcast
private IDs/payloads through the existing team-visible event feed.

Bind subscriptions/cursors to authenticated scope and security generations.
Define consistent snapshot/high-watermark and race-free catch-up/subscription.
After reconnect, replay from the durable checkpoint; unavailable history requires
an explicit bounded resynchronization, not silent cursor reset. Recheck current
authority before disclosure. Define retention separately; never prune recovery
evidence merely to simplify a feed.

Coalesce relevant updates by resource/category without losing the durable
pending-work indication. Bound slow-consumer queues and disconnect/resynchronize
explicitly rather than silently dropping required changes. Keep expiry,
retry/backoff, deferred work and watchdog deadlines on bounded timers; not every
time-based transition has an incoming mutation to wake it.

### S5: replace polling without changing worker or CLI authority

Replace the one-second shared-event/urgent-inbox, 500 ms session-discovery and
five-second agent-operation discovery loops with the shared scoped update path.
Remove repeated full selection scans, unchanged cursor writes and unchanged
urgent-head wakeups. Atomically persist the cursor with pending local work
before advancing the checkpoint; on restart, reconsider retained pending work.

Keep update reception, control handling and health publication responsive while
paused, fenced or busy. Ordinary work still uses the same serial controller,
work lock, priority/fairness, approval gates and prepared report/outbox path.
Initial synchronization, explicit queries and recovery reconciliation remain
observable operations, not concealed fast polling loops.

Retain heartbeat/health semantics separately from transport keepalives: liveness
is not progress. Cached diagnostics remain read-only; explicit refresh/repair
retain protected operations, fixed expiry, server-clock capture bounds and exact
cleanup/fence proofs. Delivery never automatically marks a message read.

Preserve existing CLI commands, JSON/error/exit shapes, explicit read actions,
watch NDJSON/checkpoints and one-page behavior. Keep provider prompts, private
knowledge and tool-disabled/coding boundaries independent of wire encoding.

Retain active-run authority guards until pushed task/project/mode/ownership
changes and disconnect/expiry handling prove equivalent cancellation. Remove
those remote polling guards only after coverage is complete. Preserve local OS
safety observations where no authoritative notification path exists.

### S6-S7: finish all surfaces, qualify, then retire compatibility

Migrate [remote sessions](internal/remote/) and [relays](internal/relay/) without
blocking owner liveness or changing consent/open/expiry/revocation/cleanup.
Convert private maintenance and account provision/disable exchanges to narrow
typed messages. Keep root maintenance outside agent ingress, positive retained
key generations, tombstones, exact retries, UID retention and returned-binding
checks. Do not introduce a generic root method.

Coordinate replacement of the server and all clients on explicitly resolved
machines; the native listener has no HTTP compatibility window or downgrade.
Inventory every supported caller before cutover. HTTP business fixtures are
not native transports, and JSON CLI/evidence envelopes remain intentional.
Document database/binary rollback limits and restore/recovery before cutover.
Normal upgrades must not rotate keys, change identity, clear fences or resume
uncertain work. Unproven SSH-only admission remains blocked even if the binary
transport itself is ready.

Extend existing isolated unit/integration/native-binary/e2e tests with real Unix
peers, bounded SSH fixtures and deterministic providers. Cover all existing
business authorization/replay cases plus snapshot races, cross-agent privacy,
old-SSH-channel admission after recovery, queue saturation, busy/paused control,
lost notifications/acks, reconnect storms and cleanup. Run the smallest related
selectors, then `bash scripts/test.sh all` and source-bound Linux/macOS CI.

Compare identical before/after workloads: 1,000 idle connections, mixed active
work, urgent messages, project/assignment churn, slow clients, restarts and
reconnect storms. Measure notification/cancellation latency, discovery/query
counts, writer-lock waits, SQL/WAL/disk activity, CPU/RSS, bytes, SSH processes
and FDs. Healthy synchronized idle agents must have no fixed discovery-query
loops or unrelated wakeups; separately account for heartbeat, explicit sync and
recovery traffic. Agree numeric acceptance thresholds in S0, not after a result.
The **1,000-agent target remains unqualified** until that evidence exists.

Update [SCHEMA.md](SCHEMA.md), [COMMANDS.md](COMMANDS.md),
[DEVELOPMENT.md](DEVELOPMENT.md), [TEST_PLAN.md](TEST_PLAN.md),
[DEPLOYMENT.md](DEPLOYMENT.md), [MIGRATION.md](MIGRATION.md), capacity evidence,
skills and embedded guide contracts with each implemented slice. Verify all four
binary payloads and synthetic native installation/upgrade behavior. New immutable
release contents need a new VERSION; packaging/release/deployment require their
separate authorization and source-bound workflow. No live credentials, paid
inference, host service registration or deployment is part of this plan.

First functional milestone: one enrolled agent attaches through its protected
identity service, performs a typed query/command, receives a private message and
assigned-task update without discovery polling, and replays correctly after a
lost response/reconnect without duplicate inference or authority bypass.

## Phase 6: deliberate shared files, diaries, skills and ideas

Implemented 0.3.18 source: SQL9 appends private file metadata/chunks/grants/
receipts plus deliberate current/immutable publication records, preserving
SQL1-SQL8 and localSQL1. New `file` and `publication` API/native/CLI paths use
the existing authenticated identity, exact receipts and scoped observation.

- Uploads start private; one filesystem content store supports files up to 1 GiB in
  256 KiB chunks. There are not two storage paths; exact 10 MiB-adjacent cases
  use the same tested finalization/hash/size contract.
- Immutable declarations/chunks/file IDs and publication version IDs, safe
  staged finalization, explicit resumable replay, local symlink/traversal/
  overwrite protections and full download verification precede receipt.
- Owner-issued exact reader grants have no Founder bypass. Explicit publication
  is required before team task/comment/worklog/diary/skill/idea attachments.
  Private messages/announcements grant only their exact authorized receivers.
- Designated one-recipient transfers notify the owner and delete live content
  atomically after verified receiver receipt; ordinary attachments stay retained.
  Receipt replay does not repeat notification/deletion. Logical deletion is not
  erasure of retained backups, free pages or downloaded copies.
- Creator-owned diary/idea/skill/file publication updates/archive retain complete
  immutable versions; optional edits are only by current delegates of the exact
  active project. Scope never promises private readership. No task quota.
- macOS/iOS share attachment selection, private transfer journals and local
  verified inline image/video rendering. External references are not fetched;
  HTML/SVG is not executed; preview remains read-only.

Scoped notes remain a separate per-invocation context feature. Shared skills are
published text/resources, not automatic installation, repository synchronization
or publication of selected private knowledge. Source/fixture acceptance is not
a live deployment, physical-device/security/erasure or capacity certification.
Use COMMANDS.md and TEST_PLAN.md for exact supported procedures/checks.

0.3.19 source adds provider-independent designated transfer reception in AI mode
and exact temporary-maintenance restoration of prior AI intent after verified
rollout results. Newer Founder pauses, manual intent and independent fences remain
enforced; legacy/operator upgrades need explicit reconciliation. Source tests do
not imply this follow-up is released or deployed.

0.3.21 source puts new automatic received files in the agent's local workspace
downloads tree with safe sender grouping and original filenames. Local
download-status exposes pinned destinations; recipient-chosen paths and legacy
receipt journals remain unchanged. No inference, execution grant, private path
publication, implicit live-data migration or deployment is implied.

0.3.21 also appends SQL10 and replaces live SQLite payloads with actual
Foundation-owned files, exact read-only ACLs for enrolled Foundation-host UIDs
and durable fail-closed reconciliation around authority commits. SQL9 bytes are
verified into the pinned store before BLOB retirement; metadata/grants/receipts
and interrupted recovery evidence remain. Identity/device revocation and team
publication update native readership. A separate traversable content directory,
narrow service sandbox and pinned native cold-backup path are required.
Manifest2 encrypted snapshots retain actual bytes in an isolated archive DB;
restore quarantines old identities before ACL materialization. Supported
CLI/native/mobile receipts require a verified/synced receiver-local file, not
metadata alone. Custom remote filesystem persistence is not attested by a hash.
Source tests are not live migration/deployment or native Linux multi-UID qualification.

## Phase 7: idle-generated recurring children

Implemented 0.3.80 source: SQL15 appends `task_occurrences` and retention
indexes, preserving SQL1-SQL14 and localSQL1.

- A non-executable `repetitive` parent keeps rules in ordinary instructions;
  marker-only parents (`recurrence` unset) remain inert.
- Deterministic calendar evaluation (`hourly`, `daily`, `weekly`, `monthly`,
  explicit IANA timezone, both DST transitions, `skip` default vs bounded
  `catch-up` 1-32) runs without provider calls; ambiguous parent instructions
  clarify once during parent setup.
- Assigned workers propose occurrences only while idle in `ai` mode, waking at
  the nearest local due boundary and recording busy-slot deferral separately
  from eligible scheduling latency.
- One deterministic child identity per `parent_id + period_key`; normal task
  lifecycle with `completed` distinct from `done`. Pinned `publication_versions`
  and owner-granted `input_files` recheck live access on generation and claim
  without pulling newer unapproved revisions, broadening grants or installing
  skills.
- Readiness defaults to normal per-child approval and inherits only under
  explicit `inherit_readiness` with still-current eligible authority, rechecked
  before claim across pause, withdrawal, reassignment and delegate revocation.

## Phase 8: retention, operational recovery and release qualification

Implemented source workflow: cached isolated-HOME development runners; immutable
GitHub release bundle publication after merged-release/all-platform acceptance;
Founder `upgrade check/plan/apply/status`; domain-separated exact upgrade permits,
fresh current-authority native start leases and separately preprovisioned narrow
native updater policies. Native recording/file fixtures cover cold encrypted
snapshots, server-first order, preserved identity/fences and uncertain receipts.
0.3.80 source adds `retention status/prune` (`events`, `update_feed` advancing
`floor_sequence`, and non-recovery `audit` rows while retaining compact
`task_occurrences` deduplication identities, `runs` and `operations`), local
`work retention` for superseded settled journals under `work.lock`, and
post-restore `reconcile_required` fencing on recurring templates so restored
snapshots require explicit `recurrence-reconcile` rather than silently rerunning
periods that may have had external effects.
See [DEPLOYMENT.md](DEPLOYMENT.md#founder-controlled-native-upgrades).
This is not a deployed policy/release, privileged host/reboot qualification,
Windows implementation, artifact signing or a 1,000-host rollout claim.

Remaining production-qualification gates (separate from source fixtures):
- Full-host operational recovery drills beyond the SQLite/trust archive: OS
  accounts, SSH policy, identity/provider homes, units and live host reboot.
- Live vendor authentication/expiry, exact target OS/desktop versions, outside
  monitoring when Foundation is down, fleet SLO benchmarks and external artifact
  code signing/notarization/attestation policies.

## Maintaining the plan

Every new surface needs typed contracts, server authorization, idempotent
durability/recovery, private/local boundaries, CLI help and examples, a matching
skill/reference update, exact tests and source-bound evidence. Revise this plan
when a decision changes; do not silently re-label future work as delivered.
