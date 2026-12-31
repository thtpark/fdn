---
name: foundation-install
description: "Use when installing Foundation, agents, new internal tools or adopting existing tools under the existing user; preparing Linux/macOS services; verifying official/internal source-bound releases; provisioning narrow native trust/policies; or applying a Founder-authorized rollout without losing identity, data and work fences."
---

# Install or upgrade Foundation

For 0.3.96, check the [transition from 0.3.95](../../../DEPLOYMENT.md#upgrade-to-0396).
The currently running server controls admission. New server-only
rollouts on 0.3.96 are independent of agent state. Retain the original
status and recovery key and verify server and worker receipts separately.

For 0.3.94, follow the [server and receiver upgrade](../../../DEPLOYMENT.md#upgrade-to-0394)
before using automatic worker updates. Server SQL17 adds indexes. SQL16
binaries cannot open SQL17. Retain the encrypted pre-migration rollback and key.

For 0.3.86, read [Responsibilities upgrade](../../../DEPLOYMENT.md#responsibilities-upgrade)
before activation. SQL16 and the new native payload require coordinated
preparation of all paired services before the server switches.

For first-time setup of a new Foundation server over SSH and the initial Founder
agent on the current computer, follow
[foundation-onboard](../../../.agents/skills/foundation-onboard/SKILL.md).

For 0.3.45 internal products, read `guide show IMPROVEMENT.md`.
`software plan --input TARGETS --output PLAN`, `software apply --input PLAN`
and `software status --input PLAN` retain exact private native observations,
source/digests, computer/key generations and off-host recovery keys. Status
dispatches no new planning. Queued/staged is not installed. Internal manifests
need the separately pinned distribution public key plus current Founder
permission and independently provisioned native policy. Registry publication,
project/task approval and local tool permission do not provision OS privilege.
Existing-tool adoption requires verified baseline/manager ownership and an
explicit policy; preserve old files/configuration/consumers. Never replace an
unknown installation as if absent. Vendor/provider/OS tools keep their current
update and protected authentication boundaries.

Pause and join work before native effects, stage all bytes before stopping the
hosting Foundation, and inspect exact native receipts after uncertainty. Keep
Foundation-first dependencies, fixed expiry/nonce, all identity/journal/session
fences, pending reports and newer/manual Founder intent. A verified install
does not erase an independent automation-resumption blocker or imply safe SQL
rollback. Source archives/Git bundles are companion official release assets,
not an offline dependency cache or permission to build on an installation target.

From 0.3.46, exact paired-service `prepared` means already admitted, stopped
and cold-backed-up. Original completion may cross the 15-minute admission
deadline only after current CA/signature/policy and actual private backup-byte
verification. Never renew its permit, repeat backup/stop or adopt another or
uncertain job. Generic tool `prepared` is payload staging before admission and
still requires fresh unexpired authority. Older helpers need an explicitly
authorized verified published-helper bootstrap, not a bypass or state edit.

For compatible official receivers, follow the
[space checks](../../../DEPLOYMENT.md#disk-space-before-native-shutdown)
and [worker retention policy](../../../DEPLOYMENT.md#retain-one-official-worker-rollback).
Workers from 0.3.93 keep one verified official rollback by default. Set
`prune_official_worker_backups` to `false` in the protected policy before
a fresh plan to keep all. Preserve the current rollback and off-host key
until the replacement is verified. Inspect leftover evidence separately.
Compatible workers can reclaim older verified rollbacks and cold Go and
npm cache files when a capacity check fails before shutdown. Never assume
the sole rollback can be spent to create space for its replacement.

Compatible official Foundation servers automatically reclaim verified
obsolete installer ZIPs during a fresh approved upgrade. Keep the current
and previous downloads, extracted installers, receipts and backups. Set
`keep_server_installer_zips` to `true` in the protected server policy to
retain every download. If space is still short, allow for fresh staging
and backup, free space on the affected volume and request a new plan.
Status checks never delete files or retry a failed request.

The paired receiver's 0.3.55+ protected `prune_obsolete_backups` option
automatically retires proved obsolete archives before a fresh upgrade. Follow
[backup retention](../../../DEPLOYMENT.md#retire-obsolete-paired-upgrade-backups).
Retain the newest verified archive and take a new full cold backup; no manual
or remote delete command, prior permit replay, or expiry renewal is implied.

Fresh worker setup may be explicitly launched by Founder with `agent-cli agent
add --host IP --user EXISTING_USER --name NAME` and a stable global
`--operation-id`. It installs only under that existing non-root user's HOME,
using direct SSH by default. Optional `--via-foundation` routes end-to-end
worker SSH through the authenticated Foundation transport when Foundation can
reach the worker IP/port but Founder cannot. Operator keys/passwords remain on
Founder; no gateway forwarding, reverse bootstrap or route fallback is enabled.
Compatible 0.3.39 server/CLI/identity proxies are required for the new native
payload fingerprint. Preserve the selected route with the exact operation.
It requires an already available user manager/GUI login domain, and selects the
exact published running-server version/source. Existing state, unpublished
sources and missing native prerequisites fail closed. Use protected human SSH
host-key/password input; never collect those credentials through model/chat
or structured output. It activates the canonical `~/.foundation/lib/fdn/current`
archive links and provisions the independent user-scoped `~/.foundation-updater/<name>`
`request-worker` receiver alongside `agent-identity` and `agent-service`. `agent add-status OP` inspects retained installed,
enrolled and connected stages without remote effects. An uncertain native step
needs operator inspection, not an automatic retry, upgrade, recovery or a new
operation. The macOS app hosts this same Founder CLI flow; it does not provision
root/server services or providers.

Read the version-matched guide with `fdn-service guide show DEPLOYMENT.md`
(or `agent-cli guide show DEPLOYMENT.md`). In a source checkout the guide is at
the repository root. Use the installed binary's help, not remembered legacy
commands.

1. Establish requested role/machine, OS account, HOME, configuration, version,
   current services/state, actual OS permissions, backup and recovery route.
   Installation is not enrollment, provider authentication or automatic work.
2. Preview significant effects. New cloud resources/cost, root changes, SSH/
   firewall policy, data restore, another computer and reboot need their
   applicable authorization. Do not infer it from possession of a key.
3. Obtain the platform's source-bound Actions release and independently trusted
   checksum-manifest digest. Real packages exist only after a PR merges into
   `release`; never build on a target or fabricate a local release event.
   Never push directly or force-push to `release`; use a PR with passing
   required checks before merge.
   Durable `vVERSION` GitHub release ZIPs are published only after all native
   jobs and exact-source pre-merge acceptance succeed. Use GitHub's independent
   asset digest and every contained manifest checksum; no arbitrary URL or
   expired Actions-artifact fallback is an upgrade channel.
4. Verify source/version/platform/digests before native archive/Debian install.
   Preserve immutable releases and all existing state. Keep signing/attestation
   claims separate from checksum verification.
5. Reuse the existing installing user for worker identity, CLI, service and
   providers. No new account/group, hidden user or separate HOME is required.
   The local username need not match the enrolled agent name. That user owns
   keys and all worker state; separate processes organize lifecycle, not
   isolation from its tools. Keep state/configuration and IPC owner-only.
   New user defaults share HOME/.foundation (config, state, identity, run,
   workspaces, bin and guidance). Keep explicit existing paths; migrate them
   only while stopped, preserving keys/journals and native options. External
   tool configuration and platform service/discovery paths stay separate.
   Foundation still needs
   one dedicated SSH account/UID per enrolled computer, including each Founder device, separate from
   the unprivileged server. A new Agent1 uses `agent1` for Foundation SSH even
   when its local user is `alice`. Existing Foundation account names/UIDs stay
   retained; never rename the local account or move live state for this
   convention. Upgrade the account helper with the server before new named
   registrations. An authorized root-local account provisioner manages
   only that namespace. Pinned SSH forces `fdn-api`/`fdn-join` stdio into inner
   mTLS Unix ingress, with no arbitrary commands, PTY, forwarding or TCP/bearer
   bootstrap. Internal transport is protobuf protocol 2, not HTTP/gRPC.
   Prefer no attached cloud identity. Display attachment is not a
   desktop or consent.
6. For upgrades, inspect `work status` and native state; stop/join active work
   before replacement. Retain exact mode, identity, credentials, provider homes,
   knowledge, bindings, journals, outbox and session fences. No manual database
   edits or hidden force-clear command exists. Founder can explicitly use
   `upgrade check`, `upgrade plan --input TARGETS --output PLAN`, `upgrade apply
   --input PLAN` and `upgrade status --input PLAN` after an operator bootstraps
   upgrade-capable binaries and each protected native policy/CA/receiver.
   With a compatible 0.3.91 server, CLI and identity proxy, a manual Founder
   may add `--rollout-window 4h` to one Foundation-routed apply. Keep the plan
   and recovery key. Use read-only status after a disconnect. Never replay
   apply or extend an earlier permit.
   With 0.3.94 or newer on the server, approving device and supervised
   receivers, check `autonomous_workers_supported` before offering
   `--automatic-workers`. Plan only the Foundation server and use
   `--rollout-window 4h --automatic-workers` on apply. This authorizes
   eligible AI workers, including later enrollees, to request that exact
   verified release beyond the server start window while Founder authority
   stays current. Retain the plan and key. Check `upgrade status --input PLAN`
   for server verification and `upgrade fleet` for worker counts. The
   Founder's local installation remains a separate step.
   A compatible Founder can add `--follow-server` to a server-first plan
   with enrolled AI workers. After server verification, check the original
   plan for each worker's independent installation and verification.
   For delegated 0.3.92+ upgrades, check the overall result after the
   receivers verify services and encrypted backups. Supervise both native
   receiver types through activation. An older idle companion can require
   one supervised restart after confirming it is safe. Follow the
   [rollout guidance](../../../DEPLOYMENT.md#upgrade-to-0392).
   From 0.3.39, exact minimal role/target/platform entries use Foundation-routed
   inspect/challenge/status without per-target SSH or cloud login; an explicit
   `--via-foundation` overrides older operator target files. Native policies
   remain target-owned, never caller paths. These read-only controls retain
   private evidence, not service/work/mode changes or installation authority.
   New plan2 journals resume only the same operation/targets/output/key; use
   status to read pending controls without dispatch. Preserve original operator
   plans and `status --operator` for separately configured offline recovery.
   Founder authority alone is not OS privilege. The helper accepts only exact
   bounded protobuf operations, validates the signed 15-minute proposal and
   fresh 30-second nonce start proof. Upgrade apply queues exact-permit private
   requests rather than directly mutating targets. Independently supervised
   request-worker receivers decide and snapshot/stop their own services, then
   install/verify and post actual results; Foundation completes before dependent
   agents. Provision those receivers outside the units they stop. Queued or
   preflight-pending is not a fresh observation. Their supervisor must restart
   on failure/always; after activated source changes, the old receiver exits
   with its exact pending outbox retained for the new process, never reinstalling.
   Compatible native programs/receivers still need an operator bootstrap once.
   Queued or
   accepted messages are not installation success; plain body text is not authority.
   Keep PLAN and its off-host age key private; native backups can include CA/
   identity/provider keys. Retain all original work fences. From 0.3.19, only
   the unchanged recorded temporary pause may restore prior AI after every
   exact native source/backup result is verified. Newer Founder decisions,
   preexisting manual intent and independent fences remain intact; blocked
   restoration preserves installation history and privately notifies Founder.
   Legacy/operator cutovers need explicit Founder mode reconciliation.
   A lost/failed install needs exact `upgrade status`, including when Foundation
   is offline; never rerun apply, renew its permit or auto-roll back SQL.
   Non-Founder targets are unattended. Only Founder may explicitly request a
   global mode pause/resumption; delegates and target-local commands cannot.
   Deploy the server migration before new workers and preserve unexplained
   pauses for explicit Founder reconciliation, never silent resumption.
   Preserve private StateDir/sessions native ownership and cleanup records.
   The target automatically retries exact owned interactive cleanup after
   ordinary failures/restarts; reinstalling or clearing state is not recovery.
   Missing legacy ownership and uncertain invocations remain protected.
   Separately authorized `agent reset` verifies native cleanup of recognized
   terminal legacy tmux endpoints and preserves their proof/socket evidence;
   it is not installation, identity/data erasure or an upgrade-fence bypass.
   SQL10 adds a separate Foundation-owned UID-ACL content directory (default
   `/var/lib/fdn-files`, 0711). Provision it outside private state with traversable
   ancestors, sandbox write access and an exact native `backup_paths` entry
   before cutover. No private HOME/state permissions may be weakened.
   Current server SQL18 adds task dependencies and owner indexes. SQL17
   binaries cannot open SQL18. Upgrade the server first and update task
   clients together. SQL17 adds maintenance and execution indexes after SQL16
   responsibilities, SQL15 recurring tasks,
   SQL14 credit ledgers, SQL13 Messenger and SQL12 internal software.
   SQL11 adds private sharing selection while retaining SQL10
   file storage, SQL9 publications/file metadata and
   SQL8 indexes, SQL7's independently keyed Founder devices and concurrent
   owner records after SQL6 shared company/project/agent notes from the SQL5
   floor, preserving retained state. Note-aware workers require the new
   note-context query before inference; never substitute empty guidance when an
   old/offline server cannot provide it. SQL5 binaries cannot read SQL6, and
   SQL6 binaries cannot read SQL7; SQL7 binaries cannot read SQL8's additive
   observer/history indexes; SQL8 binaries cannot read SQL9 file/publication
   tables; SQL9 binaries cannot open SQL10; SQL10 binaries cannot open SQL11.
   Upgrade the account helper/server before new
   device enrollments; do not copy existing Founder keys to another computer.
   A restored snapshot quarantines every identity/owner/key epoch; root-private
   fresh Founder recovery retains its ID/history, then Founder reapproves regulars
   with fresh signed keys. Current manifest2/SQL5 restore never reactivates old
   tokens/certificates, changes mode automatically or resets runner state.
   The transport cutover requires all four compatible binaries/guide; there is
   no native HTTP compatibility window. Resolve exact machines/state paths
   before any separately authorized clean redeployment or destructive action.
7. As the actual account, run `guide install`. It must preserve unrelated HOME
   instructions/skills; a collision is an actionable conflict, not permission to
   overwrite them. Worker initialization/startup also installs its guide.
8. Native archives include `agent-cli`, `agent-service`, `agent-identity` and
   `fdn-service`; Debian worker payloads include the first three. Verify the
   new binary and complete guide against the trusted manifest, not just an old
   launcher. Use `agent-identity service plan --input OPTIONS` read-only, then
   explicit current-user `agent-identity service install --input OPTIONS
   --apply` and `agent-identity service status --input OPTIONS`. These take no
   `--config`; OPTIONS is the current-user IdentityServiceOptions in
   DEPLOYMENT.md, not single-role agent-cli service options. User/UID/GID/HOME
   default from the actual OS account. Prepare distinct 0700 state and 0600
   configurations in that existing HOME; IPC parent/socket is 0700/0600.
   Existing HOME mode, groups and shell stay unchanged. Both Linux units use
   `systemctl --user`; both macOS services are the user's GUI LaunchAgents.
   Missing user-manager/login prerequisites fail, never invoke root, sudo or
   runuser or create accounts. Only current single-user service options are
   accepted; never move keys or reset state automatically. Native manager/GUI and Windows runtime qualification
   remain separate; Windows adapters are not implemented.
9. Verify actual process owner, exact version/source, enabled/running manager,
   SQLite/TLS health, private listeners, SSH route and guide discovery. Do not
   equate accepted registration with final health.
10. Screen/VNC capability is conditional, not permission to create a desktop on
    every headless worker. Inspect actual physical/virtual display availability;
    cloud display attachment alone is not a running desktop. As an authorized OS
    operator prepare a runner-owned desktop plus authenticated loopback backend,
    per-screen app/capture profiles and trusted noVNC assets on the requester.
    Preserve identity-service isolation. Publish only current ready screens;
    label whole-desktop fallback explicitly. The browser viewer binds localhost
    and uses SSH forwarding plus the existing authenticated RFB relay, never a
    public VNC/web listener. Verify real backend/window placement and native OS
    screen-recording/accessibility permissions separately from source fixtures.
11. Report installed/enrolled/authenticated/mode/work states separately. Route
    enrollment to foundation-enroll and protected login to foundation-provider-auth.

Use `agent-cli guide show COMMANDS.md` for exact setup/service arguments and
`guide show DEVELOPMENT.md` for fixture versus native evidence limits. No root
tests, source builds, VM/container setup or paid inference is part of deployment.
