---
name: foundation-develop
description: "Use when developing Foundation Go code, running isolated source wrappers, extending CLI/API/schema/providers or Founder software upgrades, updating documentation or skills, validating local tests, reviewing migration/recovery behavior, or preparing a source-bound main/release pull request."
---

# Develop using this repository only

Read `guide show DEVELOPMENT.md`, `guide show SCHEMA.md` and
`guide show COMMANDS.md`.
The checkout's root documents are canonical; no old source tree is required.

From 0.3.45, read `guide show IMPROVEMENT.md` for internal features and tools.
From 0.3.51, native mailbox/start-lease CLI commands authenticate through the
local identity proxy without opening runner state, preserving cold-backup
quiescence. Backup roots are deduplicated only after protected-path validation;
required coverage and strict archive failures remain unchanged.
Keep reserved Foundation project identity, ordinary scoped delegated authority,
task-first self-healing/self-improvement/internal-tool intake with priority
scheduling, and independent source/build acceptance separate; impose no
artificial maintenance-allowance limit.
Git is bundle-backed over the existing identity transport; source/release files
enter explicit immutable registry custody in the existing file store. Preserve
source/old-ref hashes, complete bundle bounds, exact replay and current project/
computer generations. Internal signing uses a separate distribution key, never
the enrollment CA or an arbitrary URL. New/existing tool and consumer/adoption
scenarios must verify actual bytes and interfaces, not metadata alone.

From 0.3.42, keep authenticated model catalogs bound to the current computer/key
generation, with server-clock freshness and unchanged replay. Test saved
Codex suggestions separately. Require a Founder opt-in for bound choices
and exclude suggestions from authenticated options and worker prompts. Default writes
allow Founder or self, never another ordinary actor or a task-pin override.
Antigravity uses the official standalone CLI/ACP, verified native assets and
fixed tool-isolated profiles. Qualify parser bounds, protected human login,
native cancellation and no-inference authentication/model probes locally.

1. Establish the current request/contract, source state and related tests.
   Preserve user changes, operational identities and retained evidence.
   `scripts/agent-cli.sh`, `scripts/agent-service.sh` and
   `scripts/agent-identity.sh` automatically refresh cached development builds,
   exec the selected program and set HOME to ignored `.local`. Foundation-owned
   configuration/state/keys/IPC/binaries live under HOME/.foundation. Leave
   existing XDG/provider/GitHub/Cloud SDK/credential settings available rather
   than overriding or clearing them; this is not isolated provider auth.
   Go still compiles without manual install/release packaging. Other layouts
   are not scanned or imported; preserve explicit current-format paths and
   never copy live owner keys.
2. Find existing helpers first. Keep server authority transactional, DTO/input
   validation narrow, errors explicit, and transport/provider/native boundaries
   testable. Do not enforce security only in a friendly CLI.
   Source ownership belongs in private Git metadata, never ignored root build
   inputs. Inspect exact retained build/run/step evidence after native failures;
   bounded output overflow, persistence or cleanup failures are not success.
   Never remove a running journal or replay a compiler to obtain diagnostics.
   For all routine tool-enabled jobs, install missing ordinary needed tools
   autonomously and non-interactively within existing OS permissions and task
   scope. Prefer trusted per-user or environment-local package managers.
   Verify usability and continue without requesting confirmation solely for
   missing software. Do not infer new financial/legal commitments, protected
   authentication, destructive changes, or changes to authority or OS privileges.
3. Investigate every affected surface: domain models, API/client, CLI help/input/
   exit shape, server policy, local journal/controller/manual path, providers/
   cancellation, native deployment, embedded docs/skills and packages.
4. Preserve exact replay, generation/epoch fences, completed-vs-done, creator/
   recipient ownership and the one-slot rule. Distinguish
   task reconciliation from replay: retain the exact interrupted run, native
   joined proof, scope/provider/budgets and source-bound continuation receipts.
   Recovery needs native inspection receipts, not metadata-only refusal; test
   exact corrective-review authority without resetting spent counts or fences.
   Identity tests distinguish separate-HOME business fixtures from actual
   Unix peer-UID/mTLS checks. Prove
   different live non-Founder owner keys plus fresh incumbent binary ping before
   whole-identity ban; crash/reconnect/CLI/unproved attempts do not ban.
   Founder permits independently enrolled device keys and concurrent live owners,
   not a second actor or work slot. Test device-bound proofs/certificates,
   renewal/closure isolation, per-device revocation and all-device recovery.
   Workers use the existing installing user's UID/HOME for identity and tools;
   no new worker account/group is required. Keys stay private and out of model/
   shared output, not isolated from same-user tools. Keep Foundation root
   maintenance outside agent ingress.
   Root provision/disable RPCs must carry positive identity key generation:
   retain inventory/tombstones, reject stale or same-generation changed keys
   before OS calls, preserve UID/name on fresh-key recovery, and check current
   registry/request/key/generation around returned/post-bind tuples. No new
   CLI flag or generic root method is implied.
   Software/RAM cloning and sequential use remain possible; optional future
   hardware signing/attestation is not implemented or qualified. New provider
   adapters must prove non-prompting coding approval and tool-disabled text calls.
5. Add ordered compatibility-tested migrations, never rewrite shipped schemas
   or reset state. Application/schema contract is 2, native message protocol 2,
   server SQL migration 18, local SQL 1. SQL18 indexes task dependencies and
   outcome owners. SQL17 indexes maintenance and queued verification by worker. SQL5 preserves private message bytes,
   insertion order, receipts and scoped updates while admitting the exact
   Foundation maintenance mailbox, never an enrolled synthetic agent.
   SQL5 is the existing server-state floor; older and future unsupported
   formats fail closed unchanged. Shipped SQL statements remain immutable
   initialization/history. Registration creates a new signed identity;
   current-format fresh-key recovery preserves an enrolled identity. Binary
   rollback is not automatically database rollback.
   SQL6 adds shared scoped Markdown notes and update triggers without rewriting
   current SQL5 data. Keep Founder/project/self and current-assignment delegate
   edits transactional; every new text/coding invocation gets an atomic applicable
   note snapshot. Preserve pinned journals, epochs, approvals and retry fences;
   never auto-fetch references or publish selected private knowledge.
   SQL7 preserves current identity JSON/receipts and all business records while
   adding Founder device bindings/owners and enrollment-bound account/challenge
   foreign keys. Keep global key/UID/name reservations, private device discovery,
   non-Founder single-owner enforcement and one work slot per agent. Root account
   RPCs use the exact agent/device binding ID with its positive key generation.
   SQL8 appends message-history and scoped-observer indexes only. Preserve SQL1-
   SQL7, payload bytes/order, receipts and identities. `observe` is a read-only
   versioned stdio session, not a controller or new identity owner. Keep its
   private/public feeds distinct, selectors/cursors bounded and generation-bound,
   snapshots watermarked before catch-up, and writes on exact proposal/replay.
   Never observe by repeatedly spawning CLI reads or changing daemon checkpoints.
   SQL9 appends file metadata/chunks/grants/receipts and immutable publication
   versions, preserving SQL1-SQL8. Keep uploads private, 1 GiB/256 KiB limits,
   staged recovery, exact hash/size verification, owner-only grants/publication,
   shared attachment audience checks and atomic designated-receipt cleanup.
   Version-page IDs must identify versions, not repeat the mutable source ID.
   Test lost responses, private/public feeds, native/mobile in-memory chunks,
   path/overwrite safety and unchanged task/identity/work fences. Logical content
   deletion is not physical erasure or automatic backup removal.
   SQL10 moves live bytes into one Foundation-owned UID-ACL filesystem store.
   Preserve SQL9 IDs/grants/receipts, durable migration/reconciliation and backup
   bytes. Withdraw ACLs before authority commits; install only committed readers.
   Receipts require verified/synced receiver-local bytes, never metadata alone.
   Synthetic UID fixtures are not real multi-user qualification.
6. Update command/reference/skill behavior together. Skills need matching names,
   meaningful trigger descriptions and complete current procedures. Documentation
   must distinguish implemented capability, planned work and evidence limits.
   Keep cached diagnosis bodyless/read-only; Founder `diagnose --refresh` and
   exact closed-session `repair --input` share durable `agent operation` results.
   No queued/expired success claim, remote stopped-process assertion, journal/
   inference retry or native restart is implied. Recovery needs current exact
   fence/generations, terminal session and existing durable native cleanup proof
   under work.lock, with atomic mutation/receipt; old unproven fences require an
   operator. Routine session closure is target-owned and automatic first:
   durable native target/session/generation and kernel process-start ownership,
   bounded retryable cleanup, exact atomic proof/retirement receipts and automatic
   eligible-work wakeup. Do not interrupt a live session, adopt a PID/socket,
   erase missing legacy evidence or replay login/inference. Session cleanup has
   a 30-second server-timed alert grace before human escalation.
   Keep dynamic server_observed_at outside immutable fingerprints and
   retained conservative server-time captured_at separate from skewable target
   UTC observations; use fresh server response plus monotonic request-start/RTT
   timing for capture/expiry, not target wall time.
   Preserve raw private evidence and test narrow real Unix-proxy method/depth/
   query/header boundaries without forwarding caller identity.
   Founder-only runtime reset uses `agent reset AGENT --input FILE` and the same
   protected results, including Founder self-targeting. Keep the existing
   reason-only native envelope, bounded joined owned work/session cancellation,
   unchanged mode/identity/authentication/data and uncertain journal/outbox fences.
   Persist reset start/result evidence; replay must not cancel newer work.
   Explicit reset must clean recognized terminal legacy tmux endpoints using
   private inode checks, kernel peer/start/group and pane-parent evidence,
   verified stopped resources and preserved native proof before atomic fence
   retirement. Do not blanket-refuse merely missing old journals or expand
   ordinary autonomous cleanup/exact repair into unknown-resource adoption.
   This is not factory reset, native restart, force-clear or retry authority.
7. Native coordination uses bounded protobuf over SSH/mTLS and Unix IPC, not HTTP/gRPC or a downgrade path.
   Native service restart is distinct from runtime reset/repair. Wire its
   Founder-only reason-only request, independent Foundation root coordinator,
   administrator-pinned target routes, signed generation/expiry/nonce proof,
   exact native receipts/outbox and safe prior-mode restoration together.
   Keep root coordination out of ordinary worker/Founder ingress and retain
   unknown effects, pending work/report/session fences and newer/manual intent.
   App diagnostic caches stay private to the original connection/device/key
   generation and never grant offline control authority.
   Preserve kernel-derived principals and
   narrow typed capabilities; UID alone is not a key-generation proof.
   Optional `agent add --via-foundation` keeps worker SSH end-to-end through
   the Founder-only native relay, never gateway forwarding. Preserve direct
   defaults, immutable route journals and native-stage fences. Pin each raw
   proxy's ticket to its admitted owner transport through renewal and close it
   on local disconnect; test actual OpenSSH/host pins and peer-checked IPC.
   Run `go run ./tools/protocol --check` for the locked contract.
   Use the smallest related tests, then `bash scripts/test.sh all`. Independent
   selectors are static, unit, integration, e2e and stress. Tests use isolated
   state/HOME/ports and deterministic providers; no VM, container, root/host
   service registration, real credentials or paid inference.
8. For guidance changes, verify frontmatter, links, CLI coverage, embedded
   catalog/source hashes, preservation of home instructions/unrelated skills,
   both discovery locations and explicit prompt context. Native/reproducible
   build lists, archive checks/activation and Debian worker payloads must include
   `agent-identity`; test with synthetic payloads, never local release packaging.
   Keep its offline help distinct from the three guide-capable binaries.
   `agent-identity service plan/install/status` takes current-user OPTIONS, not
   `--config`; test defaults from the actual OS user, independent agent names,
   one existing account, both user services, no sudo/runuser/account creation or
   HOME chmod, private IPC and strict current single-user option decoding.
   Windows adapters remain separate, unimplemented work. Fresh recovery
   uses a new empty sub-StateDir in the same user's HOME and retains old keys/
   all runner state; never invent `--rotate` or rotate during normal retries.
9. Before preparing or reviewing a release, inspect the actual checkout's
   `release-policy.json` and follow DEVELOPMENT.md, Release preparation and
   review. Read `agent-cli release policy --root .`, apply the checklist for
   your role and validate the candidate with `agent-cli release check --root .
   --product foundation`. Check the diff and upgrade path. The Foundation
   release requires a prepared version record and matching generated history.
   Check every changed capability against every client named in the product
   policy. Cite test or version evidence, justify exclusions and provide
   next steps for all gaps. Verify the version-specific assessment against
   the diff and include unresolved gaps in the review.
   For each change ID, record interruption after partial effects, replay
   safety, recovery, scope release and upgrade behavior in the matching
   reliability assessment. Cite automated fault tests and verify their
   assertions and passing results on the candidate with `bash scripts/test.sh
   unit`. A structural release check alone cannot establish test results.
   Review the published receipt independently of the candidate. Never execute
   policy text or infer approval from a checklist.
   PRs into main run separate Linux/macOS suites. Real packaging only follows
   an authorized PR merge into release on the exact source commit. Never push
   directly or force-push to `release`, including through a `HEAD:release`
   refspec. Every change must use a PR with passing required checks before
   merge; administrator access is not a bypass. Never fabricate a local Actions
   event or build/test on a deployment target.
   The all-platform publisher verifies exact artifacts and pre-merge acceptance,
   creates all versioned GitHub release assets as a draft, then publishes once.
   Never overwrite a release/tag or let updater discovery fall back to Actions
   artifacts. Permission signatures for native upgrade permits/start leases
   are not artifact code signing/attestation.
   Operational requests use private durable message decision/result threads.
   Preserve current authority, recipient autonomy/reasons, linked non-forcing
   insistence and immediate central safety controls. Test queued, not installed,
   upgrade submission plus separately supervised native target receivers.
   Exercise delegated approval through an offline Founder, server restart,
   fresh per-worker challenge, overlapping batch, changed mode decision and
   expired start. Test final source and archive verification, durable
   timeout, distinct mode revisions and pre-lease recovery with a fresh
   approval. Keep the shared receiver protocol compatible.
   Test Founder-only `upgrade check/plan/apply/status`, administrator-pinned
   native policies, Foundation-routed typed read-only preflight and optional
   explicit operator recovery. Keep Founder-device/target generations and
   expiry, pending plan2/control/key replay, root/worker boundaries, no caller
   helper paths, no SSH fallback, no native effects and exact outbox delivery
   covered. Receivers exit for independent supervisor restart after activated
   source changes, preserving pending reports. Test current nonce-bound start
   authority, encrypted
   cold backups, server-first order, preserved keys/journals/fences, unknown/
   expired/changed-source denial and uncertain replay without native reruns.
10. Verify reproducible builds, safe extraction, notices/guidance, trusted
    manifest and native installation behavior before a rollout. New immutable
    contents require a new VERSION. Signing/attestation and live-provider/
    desktop/full-host recovery remain separate qualification.

For future features use the roadmap, not invented CLI leaves. The 1,000-agent
target requires an agreed load/SLO benchmark and traffic reduction, not a claim
based on 1,000 stored tasks. Do not introduce speculative brokers/plugins/
distributed storage or incur cloud/model costs merely to appear scalable.

Finish with source/version, actual tests and outcomes, remaining risks, and
deployment status only if separately authorized and observed. Keep all summaries,
PR/task descriptions, comments, worklogs and messages concise, concrete and free
of AI slop.
