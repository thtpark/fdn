# Internal contribution, tools and software delivery

Foundation coordinates internal feature development and repair through its
existing tasks and registered computers. It does not rewrite a running
executable or grant a model a privileged repair shell.

This guide covers **new tools and existing tools**, as well as Foundation
itself. Read [COMMANDS.md](COMMANDS.md) for inputs,
[SCHEMA.md](SCHEMA.md) for authority, and [DEPLOYMENT.md](DEPLOYMENT.md) before
provisioning native installation policies.

## The workflow

```text
Feature / enhancement / bug / self-healing / internal-tool need
  -> create a task in the owning project describing what will be done and why
  -> Founder or appointed project delegate assigns, prioritizes and approves readiness
  -> source branch, implementation, tests and internal push
  -> independent review and exact integration
  -> source-pinned build tasks
  -> verified immutable internal release
  -> exact Founder-approved native rollout
  -> installed-byte and consumer/health verification
```

Pulling reviewed upstream changes *into* a hosted repository is the Founder's
`repository sync` workflow (see [Pull upstream changes](#pull-upstream-changes));
conflicts become ordinary assigned source tasks.

Upstream PR contribution is optional and separate. Founder can perform it, or
authorize any agent with that computer's own GitHub credentials. Internal
integration/release approval is not permission to publish externally.
Do not push private ancestors, messages or credentials along with a clean diff.
The official GitHub release branch still requires its normal reviewed PR and
passing checks; this feature does not bypass that policy.

## Who does what

| Action | Authority |
| --- | --- |
| Propose a self-healing, self-improvement or internal-tool task | Any active enrolled agent (`task create`, describing what will be done and why plus acceptance criteria, with safe shared text) |
| Register a repository/product or configure native delivery | Founder |
| Assign, adjust task priority/importance, approve readiness and independently verify tasks | Founder or current appointed delegates of that exact project |
| Write/push a work branch | Its assigned approved task and current coding run |
| Integrate a contribution | An independent current verifier, exact source/result/base |
| Import an upstream tip or advance a default branch from it | Founder (`repository sync`); conflict fixes go to an assigned source task and independent verifier, or a Founder-submitted two-parent resolution |
| Publish an internal release | Current project authority, independently accepted build tasks, separate distribution signer |
| Plan/apply installation | Founder plus independently provisioned native target policy |
| Enter protected credentials, change OS privilege, spend or publish upstream | Their separate explicit authority; task text is insufficient |

Building, downloading, signing, queued installation and verified installation
are different states. A task marked `done` certifies only its own approved
acceptance criteria. A source-only task does not certify fleet deployment.

## The built-in Foundation project

`project_foundation` is reserved for Foundation platform features,
self-improvement and self-healing. Its display name is **Foundation**, and its
owner is the actual Founder actor. An existing ordinary project with that name
is not adopted or renamed.

`project_foundation` is available automatically whenever an active Founder
exists and is materialized transactionally on first write. It uses ordinary
project delegates and independent readiness/verification, **not Adhoc
self-approval**.

Unrelated internal tools and features live in their own owning projects and use
the **exact same task creation, approval and priority mechanism** as
`project_foundation`. When an ordinary task reveals a platform or internal-tool
gap, create a task in `project_foundation` or the owning tool project with
`related_task_id` and continue eligible original work. A genuine blocker remains
recorded on that original task. Related references do not reparent work,
transfer project authority, approve a retry, or mark the original task done.

Project separation is organization and authority, not private readership.
Shared task/note text must not contain private diagnostics, raw transcripts,
credentials, workspace paths or private source excerpts. Repositories and
artifact bytes have their own current reader checks.

## Start with a task, approve and prioritize without artificial limits

Self-healing, self-improvement and internal-tool work have **no separate
maintenance-allowance, time-slice or window limit**. Every task competes in the
same unified per-agent serial work queue ordered by priority (P1 highest to
P4 lowest), `importance` (3 highest to 1 lowest) and creation order. Existing
numeric ranks are unchanged. See the [priority mapping](COMMANDS.md#tasks-approvals-and-run-projections).

1. **Create the task describing what will be done and why**:

```json
{
  "project_id": "project_foundation",
  "title": "Add a reusable validation tool",
  "description": "Implement a native validation command for the internal data format so worker pipelines reject malformed inputs before staging.",
  "acceptance_criteria": "Valid inputs succeed; malformed inputs fail explicitly; an independent consumer checks actual output and exit codes.",
  "related_task_id": "TASK_ID_IF_APPLICABLE"
}
```

```sh
agent-cli project show project_foundation
agent-cli project delegate project_foundation --input delegate.json
agent-cli task create --input task.json
agent-cli task list --project project_foundation --status draft
```

Tasks in `project_foundation` and internal-software projects require a non-empty
`description` (explaining what will be done and why) and `acceptance_criteria`,
and always enforce `independent_readiness` and `independent_verification`.

2. **Founder or appointed delegate triage, priority adjustment and approval**:

```sh
agent-cli task change TASK_ID --input assign.json     # {"kind":"assign","agent_id":"AGENT_ID","reason":"..."}
agent-cli task change TASK_ID --input priority.json   # {"kind":"edit","priority":"P2","importance":3,"reason":"..."}
agent-cli task change TASK_ID --input todo.json       # {"kind":"status","status":"todo","reason":"..."}
agent-cli task change TASK_ID --input approve.json    # {"kind":"approve","spec_generation":1,"reason":"..."}
```

Only Founder or a current delegate of that project may assign tasks, adjust
`priority` or `importance`, or approve readiness. Adjusting `priority` or
`importance` alone updates scheduling order without invalidating an existing
readiness approval, stopping an active run or resetting retry/failure counters.
Once approved by Founder or an appointed independent delegate, the assigned
agent can start working on the task.

In `ai`, current delegates of `project_foundation` and internal-software
projects automatically triage `draft` tasks (`accept` to assign/prioritize and
move to `todo`, `defer` to `backlogged`, or `decline` to `wont-do`) and perform
independent readiness reviews (`approve` when clear, or post feedback comments
when blocked). Eligible server health episodes (`phase-deadline-exceeded`,
`provider-response`, `worker-error`, `component-error`) create one deduplicated
unapproved `draft` task in `project_foundation` describing what will be
investigated and why; this starts no inference, reset, login, retry or
installation until Founder or an appointed delegate assigns and approves it.
Native cancellation, checkpoints, pending reports, uncertain effects, single
work-slot serialization and Founder pauses remain enforced.

### Current clarification and terminal-task attention

Preparation remains tool-disabled. Its derived clarification review names only
actual same-task answers from requested respondents to current questions.
`task.waiting` remains recorded until the assignee reviews those answers; its
presence alone does not mean they are missing. A clear review must identify
every current answer in `answer_ids`; with no current clarification, that list
is empty. Historical questions, missing optional model catalogs and the absence
of a coding claim must not invent a new scope blocker. This review never grants
readiness: the controller checks current independent approval separately.
Malformed fully returned, unapplied replies retain their original bytes and
source fence before any task mutation. Older possibly applied decisions still
need exact operator recovery; they are not automatically adopted as unapplied.

On terminal or archived tasks, implicit attention caused only by the old
assignment is durably deferred without a provider call. The receipt pins the
observed task revision and comment generation. An explicit `@{AGENT_ID}` mention
still requests a normal response, including a deliberate post-completion
follow-up; it never reopens execution or bypasses a retained work fence.

## New and existing tools

Use one product/catalog and contribution/release workflow:

| Case | Path |
| --- | --- |
| New internal tool | Record the need; check reuse/extension first; assign an owning project; approve source work and registration; implement, test, document and release |
| Existing internal source | Verify owner/source/rights; import a clean approved baseline; preserve local edits/installations; improve through ordinary tasks |
| Authorized internal fork | Keep origin/license notices and a distinct internal product identity |
| Vendor-managed binary | Observe and request updates through its existing trusted mechanism; do not invent internally built provenance |
| Unknown owner/source | Leave observed/unmanaged until authority and lineage are resolved |

Kinds include `foundation`, `cli`, `script`, `library`, `service`, and
`application`. Libraries/scripts can be tested and packaged without compiling.
Library dependency changes belong to their consuming projects, not a global
executable installer.

```sh
agent-cli software register --input product.json
agent-cli software list --project PROJECT_ID
agent-cli software show PRODUCT_ID
agent-cli software observe --input observation.json
agent-cli software inventory
agent-cli software bind-consumer --input dependency.json
agent-cli software consumers --project PROJECT_ID
```

Registration declares owner/project, kind, source provenance, repository,
tracked recipe path (or platform recipe map), capabilities and redistribution
rights. Capabilities advertise interfaces, not tool grants.
Observations cannot claim `managed`: that state needs a native install receipt.
PATH presence does not prove ownership, permission, usability or source.
Do not probe every discovered executable, import private source automatically,
start provider authentication, enable plugins, or take over an OS manager.

## Hosted Git

Foundation stores immutable, verified self-contained Git bundles and
transactional ref metadata. It does not expose a shell, raw database writes,
peer file transfer or a general Git daemon beside its private keys.

Founder creates/imports a repository from a private retained upload:

```sh
agent-cli repository bundle --workspace WORKSPACE_REF --ref refs/heads/main --output initial.bundle
agent-cli file upload --path initial.bundle
agent-cli repository create --input repository.json
agent-cli repository link
git clone fdn::REPOSITORY_ID
```

The helper uses this computer's existing identity proxy. Place its managed
launcher on PATH as described by the normal per-user installation guide.
Unmanaged helper collisions are errors, never overwrite permission.
From 0.3.47 it accepts Git's canonical scheme-stripped repository argument;
the external clone URL remains exactly `fdn::REPOSITORY_ID`, without doubling
the scheme. Explicit direct CLI helper invocation may also use the full URL.

Set task `source` through a current project-authorized task change:

```json
{
  "kind": "source",
  "reason": "Bind the exact internal contribution",
  "source": {
    "repository_id": "REPOSITORY_ID",
    "commit": "EXACT_COMMIT",
    "ref": "refs/heads/work/AGENT_ID/feature"
  }
}
```

Execution prepares an owned source workspace without replacing existing work.
Ownership lives privately in `.git/foundation/source`, outside build inputs.
An exact owned legacy root marker is validated against its repository, commit,
work ref and real Git checkout before migration; its original bytes remain in
`.git/foundation/legacy-source`. Missing, conflicting or foreign ownership and
incomplete checkouts stay fenced, without replacing user files.
Coding children receive local `FDN_WORK_TASK`/`FDN_WORK_RUN`; these identify
the existing claim, not another identity or authority grant.
Push exactly the approved work ref:

```sh
git push origin HEAD:refs/heads/work/AGENT_ID/feature
```

Protected default refs cannot be pushed directly; force/delete and foreign
task pushes are rejected. Push journals retain exact old/new refs and upload
bytes through uncertainty. Do not invent new operations to reset a failure.

An independent verifier checks the exact reported source. If integration is
needed and authorized, the verifier submits
`repository merge REPOSITORY_ID --input merge.json` under its active
verification run. It binds task/spec/result/run, source ref/head, base,
candidate commit and candidate bundle. Only an exact reviewed fast-forward
or two-parent candidate may advance integration. Base/head drift fails.

Whenever `result_source.ref` is set, the hosted default branch must contain
`result_source.commit` before acceptance, even when the verifier must first
create the default branch through that merge. If blocked, return `paused`
without a decision and explain why.
The controller checks integration before queuing a new acceptance report.
If it cannot confirm integration, it pauses that verification without a
decision. It never merges automatically, retries the review or changes a
previously prepared report.

### Pull upstream changes

Foundation, an existing internal tool or a new tool can track an external
upstream such as `https://github.com/thtpark/fdn.git`. The Founder device that
holds the Git credentials selects it once; the URL stays in that computer's
private local state and Foundation never contacts the upstream:

```sh
agent-cli repository upstream REPOSITORY_ID --input upstream.json   # {"url": "...", "branch": "main"}
agent-cli --operation-id upstream-main-2026-11-18 repository sync REPOSITORY_ID --input sync.json
```

`sync.json` needs a `reason`; add `"dry_run": true` to preview. The CLI fetches
the upstream branch with this account's own credentials into private scratch
space and compares it with the hosted default branch:

1. Already contained: it records only a newer `refs/heads/upstream/BRANCH`.
2. Fast-forward or initial import: the default moves to the upstream tip.
3. Clean divergence: it creates a two-parent merge (hosted default first,
   upstream second) with this account's Git identity and applies it.
4. Conflict: it imports only the tracking ref and reports conflicting paths.
   The protected default is unchanged.

For a conflict, either let the Founder resolve it locally (merge the imported
tracking tip into the current default in an owned workspace, then rerun
`sync` with `"resolution": {"workspace": "WORKSPACE_REF", "ref": "refs/heads/RESOLUTION"}`),
or pass `"assign_to": "AGENT_ID"` so `sync` creates a source task for that
agent. The task pins the current default commit and the agent's
`refs/heads/work/AGENT_ID/upstream-...` ref and lists the conflicts. The agent
fetches both refs from `fdn::REPOSITORY_ID`, so it needs no upstream
credentials:

```sh
git fetch origin                              # clone of fdn::REPOSITORY_ID
git checkout -B resolve origin/main
git merge origin/upstream/main                # resolve, test, commit
git push origin HEAD:refs/heads/work/AGENT_ID/upstream-main-COMMIT
```

The task then needs normal readiness and approval, and an independent current
verifier integrates the exact merge with `repository merge`. Only Founder can
import an upstream tip or apply it to a default branch. Ordinary pushes cannot
write the tracking namespace, and rewritten upstream history, stale bases,
other merge shapes and substituted retained bytes are refused. Reuse the same
`--operation-id` after an uncertain result; the CLI journal replays its exact
prepared bundle and task assignment instead of fetching again.

Limits: 64 MiB packed bundle, 256 MiB expanded objects, 65,536 objects,
128 refs, and 1 GiB retained bundles per repository. Prerequisites, filtered
bundles, unsupported object formats, annotated-tag refs and gitlinks are
rejected. These limits are not fleet-capacity qualification.

## Builds and immutable releases

An approved product recipe is a tracked JSON file at its exact source commit:

```json
{
  "format_version": 1,
  "version": "1.0.0",
  "platform": "linux-amd64",
  "timeout_seconds": 300,
  "profile": "archive",
  "steps": [{"args": ["go", "build", "-trimpath", "-o", "bin/tool", "./cmd/tool"]}],
  "outputs": [{"path": "bin/tool", "mode": 493}],
  "dependencies": []
}
```

Mode 493 is decimal 0755. Use 420 for 0644. Recipes execute under the existing
installing user and approved workspace; they are not root installation hooks.
Use actual tests as recipe steps and explicit outputs. Outputs must not
overwrite tracked or unexplained existing files.

```sh
agent-cli build create --input build-task.json
agent-cli build show BUILD_ID
# Inside that admitted coding task:
agent-cli build run BUILD_ID
agent-cli build download BUILD_ID --output review-build.tar.gz
agent-cli release create --input release.json
agent-cli release show RELEASE_ID
```

Build creation binds an existing task/product/platform to the source recipe
and invalidates prior readiness. Its result must be uploaded and natively
checked before task completion. An interrupted running build is uncertain,
not automatic compiler retry. Lost result responses reuse compiled bytes.
Successful artifact submission is separate from the provider's final task report.
After native cleanup and remote custody have been inspected, only a fresh normally
authorized execution of the unchanged task/specification/source/product/builder
may reuse an already submitted build. `build run` checks the retained original
run and immutable bytes before returning without compilation, upload or a new
build journal. Completion records the current report run; the build's original
run, builder, artifact and payloads remain unchanged. This grants no retry,
quota refund or additional slot. Missing/unverified custody and unknown partial
outputs remain blockers; preserve their journals rather than adopting them.
Stopped unsafe attempts still require exact prior-run/next-attempt retry approval.
Native steps retain bounded owner-only stdout/stderr and step/result metadata
in private worker build evidence, bound to the exact build/run/step reference
reported on failure. Overflow, persistence and process cleanup errors fail the
build; partial evidence is not success. Inspect retained evidence locally;
never publish raw logs or clear a running journal to repeat a compiler.
Independent reviewers can download submitted custody bytes before release
publication with `build download`; this verifies hashes and syncs an owner-only
new file, but does not accept a task. On failure, partial bytes remain explicit
evidence; inspect them and choose a new destination rather than overwriting.

The tracked Foundation recipes are:

- `software/recipes/foundation-linux-amd64.json`: the Foundation server Debian
  payload, one exact role package.
- `software/recipes/agent-linux-amd64.json`: the Agent Debian payload, separately
  registered in its Agent-core product.
- `software/recipes/foundation-darwin-arm64.json`: all four core executables and
  license notices; the complete version-matched guide is embedded in the binaries.

They use `go run ./tools/package --internal-platform PLATFORM`, which requires a
clean exact source checkout and compares two native binary builds. This creates
unsigned task payloads, not an official GitHub publication or an installation.
The ordinary packager still requires its exact merged release event.
Register separate Foundation-server and Agent-core products/releases at the
same reviewed source so existing fixed-role Debian receivers need no exception.
Verify the server release before applying the dependent Agent release.

Both core products use manifest kind `foundation`; this is a product family,
not the target's native role. From 0.3.49, only a challenge targeting the exact
Foundation instance uses an empty enrolled binding and generation 1, and it
must carry a core release. Core Agent challenges retain their current enrolled
computer binding and positive generation, including independent Founder devices.
Generic tools cannot target the Foundation instance. Native role/product,
source, policy, signature, nonce, backup and expiry checks still apply.

Builds are native-host-only by default. A Founder-registered product can opt into
one exact pair with the capability label
`cross-build:linux-amd64:darwin-arm64`. The build still requires its actual
approved task/run/workspace, and records the real build host rather than claiming
native target testing. Before accepting a cross-build, an independent verifier
must exercise its unchanged payload on the target OS and check version/source,
guide, executable architecture and representative consumer behavior. The label
is no execution, installation, spending or OS-permission grant.

All declared platforms must have independently accepted current builds before
publication. A builder cannot promote itself. Artifacts enter explicit
immutable registry custody: originator deletion, transfer cleanup or later
revocation cannot remove retained source/release bytes. Existing file grants
cannot broaden registry readership.

Internal manifests bind source, product, release revision, platform payloads,
recipes/dependencies and hashes. A separately provisioned distribution key
signs them; it must not reuse the enrollment/permission CA.
Signing proves publishing authority and bytes, not benign code, independent
build attestation or installation permission.

Consumers pin exact release/platform/digest and purpose (`build`, `runtime`,
`workspace`). Builds stage declared dependency bytes rather than resolve
`latest` during retained work. Verify actual CLI/API/library behavior and
representative consumer workflows.

## Plan and apply native installation

Installation remains opt-in. A native administrator provisions a fixed
product/target policy, trusted distribution public key, Foundation CA,
installation profile, lifecycle, backup paths and independent receiver.
Founder project authority does not provision OS privilege.

```sh
agent-cli software plan --input targets.json --output private-plan.json
agent-cli software status --input private-plan.json
agent-cli software apply --input private-plan.json
agent-cli software status --input private-plan.json
```

Targets identify the exact enrolled computer/binding (or this Foundation
instance), not a display name. The plan pins native observed current
installation/absence, generation, policy, release and archive digests.
Retain the plan and its `.agekey` privately and off targets.

Pending planning is not a fresh observation. Status submits no new controls.
Resume planning with the original input/output/operation/key. Apply records
an exact temporary pause and queues one dependent target at a time.
Only an actual verified predecessor permits the next submission.
Queued or staged is not installed.

Native receivers stage/verify bytes before stop, obtain a fresh nonce-bound
start lease, preserve cold encrypted recovery evidence, and perform only fixed
policy operations. They never compile source. Existing-tool adoption requires
its verified baseline and explicit policy; unknown installations are not
treated as absent or overwritten.

Preserve current modes, identities, provider authentication, user data,
workspaces, journals/outbox and uncertainty. Restore only unchanged prior
AI intent after exact verified results and independent fences permit.
Newer/manual Founder choices win. Installation success remains recorded when
automation resumption is blocked.

Expired or changed-source authorization fails before native admission.
Uncertain native effects require original status/receipts, not another apply,
new permit, force clear or blind rollback. A binary rollback is not a database
rollback. Stage a Foundation release before stopping the Foundation that
hosts its artifacts; retain an independent operator recovery path.

From 0.3.46, paired Foundation/Agent `prepared` records a successfully admitted
stop and encrypted cold backup, unlike generic tool payload staging. A long
backup may cross the admission deadline; only that exact original job may
finish, after current signature/CA/policy and actual private backup-byte checks.
No new permission, lease, stop or backup is obtained. Uncertain phases cannot
use this completion path, and generic tool first admission remains expiry-bound.

From 0.3.55 the paired receiver can use
[opt-in backup retention](DEPLOYMENT.md#retire-obsolete-paired-upgrade-backups).
During a fresh authorized upgrade it retires proved, acknowledged failed
partials and older verified backups, preserving the newest verified recovery
point, all historical receipts and keys, and every unresolved job. A queued
install does not authorize a separate delete operation. No archives are pruned
without the protected local opt-in or during a prepared or verified replay.
A full new cold backup is still mandatory.

### Failed paired-Agent backup before installation

From 0.3.50, each paired native backup retains owner-only `backup-command`
metadata, its actual started PID, bounded stderr (8 KiB), exit/cancellation and
process-join outcome, plus final stream/persistence outcome. Overflow and failed
evidence persistence remain failures. Inspect these private files locally; never
publish raw diagnostics or call a partial encrypted archive a verified backup.

An explicitly authorized native operator can abort only an exact failed Agent
`stopping` attempt before installation:

```sh
agent-service --operation-id recovery-original-001 software-recover \
  --updater-policy /APPROVED/updater.json --input inspected-recovery.json
```

The private input identifies `id` (original native challenge/job ID),
`expected_journal_sha256`, `expected_permit_sha256`, and a non-secret `reason`.
The original receiver and worker must be joined. Only the original baseline
identity may be restored, with explicit Founder/operator authority, to prove
the current enrolled generation and report the failed outcome; this is not
permission to start work or bypass the pause.

Recovery checks the existing native locks, exact protected journal/permit,
current pinned CA and distribution signature, policy/product/target, current
enrollment, unchanged paired executable baseline, manual mode, empty reports
and invocations, inactive session fence and joined daemon/work locks. It refuses
prepared, installing, verified, unknown, foreign or replaced resources. A
prepared valid cold backup still uses its original normal completion path.

The operation preserves the original journal and partial archive, records a
source-bound failed pre-install outcome and reports it through the target's own
authenticated mailbox. It never installs, repeats a stop/backup, starts services,
resumes automation, renews permission or clears an application/session fence.
The partial archive digest is evidence of retained bytes, not backup validity.
Exact operation replay settles only that same outcome, including a lost reply.
Fresh diagnostics and a separately authorized new native plan are required
before another installation attempt. Native operator access is not independent
project authority; a recovery helper must be explicitly authorized and verified
against its actual reviewed source, never relabelled as a published release.

## Releases, backups and evidence limits

Official GitHub releases include companion source archive, Git bundle and
source manifest, alongside unchanged platform ZIPs. Their source identity and
asset digests are verified by the guarded publisher. Source delivery is not an
offline Go/toolchain dependency cache.

Hosted source and release bytes use the existing Foundation file store and
snapshot/rehydration machinery; registry metadata is in ordered server SQL12.
Native backup policies must cover the actual file store and separately
provisioned signing/recovery material. Restoring identities still quarantines
old keys and never revives old install permits or automatically resumes work.

Local scenarios use disposable files, real Git and deterministic native/provider
fixtures. They do not certify live provider quality, privileged Linux/macOS
services, multi-UID host isolation, a production restore, notarization,
hardware attestation or a 1,000-agent fleet.

## Worker migration programs

When no reviewed conversion covers a needed format, record one repair task in
the owning project. Give the agent synthetic metadata and an independently
specified expected result. Check the shared proposals before writing a new
one. The agent can author, infer, rehearse and share a candidate using the
[converter commands](COMMANDS.md#rehearse-and-share-a-converter). A proposal
has an immutable version and a digest. Its author cannot promote that proposal
to a trusted converter by publishing it.

Use ordinary reviewed source and build tasks to admit a converter into
the destination package. The destination may ship the reviewed program or generate it locally from
a release-owned synthetic example. In either case, bind the exact program
digest, an explicit
`metadata:` key, complete forward path and independent checks for each
step. Include failure, retry, skipped-version and existing-value tests.
Only the trusted state opener applies approved programs, within the local
schema transaction. The language has no file, SQL, credential, shell or
network operations. The installer never interprets a publication as code.
For changes outside that language, use the normal reviewed software process.
