---
name: foundation-provider-auth
description: "Use when installing/updating Codex, Copilot or the standalone Antigravity CLI, checking provider readiness, authenticated computer-scoped model choices, self-managed preferences, catalog fallback or post-login stalls, arranging protected human sign-in, displaying authorized public verification links, renewing expired sign-in requests through Founder, or diagnosing consent without exposing credentials or starting inference."
---

# Provider readiness and protected authentication

Desktop/iOS protected help messages offer an unexpired scoped session action;
review new grants explicitly or reuse an exact active grant. Phone terminal
bytes stay in the binary-only human bridge, never structured output.
The macOS app can issue Founder `agent request-sign-in` requests and host an
explicitly opened retained authentication grant in its built-in PTY/tmux or
loopback-only VNC browser. These are protected **human-only** views, never
captured JSON, model-visible UI/transcripts, saved drafts or credential handoffs.
VNC still requires an advertised real screen/application and explicit
whole-desktop fallback when applicable. Persistent grants and five-minute app
connections are distinct from 15-minute sign-in requests. `assistance status
OPEN_OPERATION_ID` reads the original session after uncertainty without opening
login, renewing authority or creating a replacement. Closing a viewer is not
proof of authentication; retain unknown outcomes and inspect current readiness.

Read `agent-cli guide show COMMANDS.md` and `guide show DEPLOYMENT.md`.
Distinguish installation, credentials present, validated authentication, selected
model and authorized inference.
Native coordination is protobuf over SSH/mTLS/Unix IPC. A pushed authentication
notice/control is durable context, not successful sign-in or permission to start
login, inference, a session, or another worker.

Foundation 0.3.42 publishes safe computer-generation-bound provider/model
observations. Signed-out and stale catalogs cannot supply choices. A saved
Codex login may report separate `suggested_models` to Founder. These IDs
prove neither access nor spending authorization. Only Founder may explicitly
choose one of those models or the provider default from a fresh nonempty
list with `catalog.allow_unverified_codex`. Never use these suggestions for
automatic selection. Founder or self may change the agent's shared preferred defaults;
task choices, mode and running calls remain unchanged. A model-choice message
requests a decision, not authentication or execution approval.

Antigravity uses the official standalone `agy` CLI, not the IDE launcher. Native
install/update verifies the exact versioned GitHub asset/digest; it is not npm
signature verification or attestation. Readiness uses ACP admission/model/close
without a prompt (and non-interactive `gemini-api-key` ACP selection when a
private `GEMINI_API_KEY` is configured). Protected human login prompts for a
masked `GEMINI_API_KEY` (unlocking Gemini 4 Carbon/Neon/Argon/Hydrogen) or uses
advertised `agy acp --login`.
Fixed isolated agent profiles disable text tools, client file/terminal access,
MCP, hooks/plugins and delegation, while coding permits only the documented
file/search/command tools. Do not weaken capability checks or copy credentials.

Copilot controller calls require capability-checked `--output-format json`.
Human `--silent` text can wrap valid JSON strings even with Markdown disabled.
The adapter accepts only complete assistant-message content and an explicit
successful terminal result, then applies the normal strict reply/phase contract.
Do not repair rendered text, coerce a retained reply or retry a fenced source
after an upgrade without its exact supported stopped-process recovery.

1. Resolve the worker's actual account/HOME/configuration/identity and mode.
   Inspect `provider status --provider NAME`, `preferences show`, `agent
   preferences AGENT`, `agent model-options AGENT`, `work status`
   and session state. These probes do not authorize paid inference. To read saved
   observations without another probe, use `agent diagnose AGENT_ID` as Founder/
   self, or `message diagnose MESSAGE_ID` as that message's sender/recipient only.
   Inspect `health` observation age and effective provider/model versus configured
   preferred reply provider; unknown/stale data is not ready. A handled receipt
   alone does not prove an AI reply or successful authentication.
   A controller observing explicit login-required/rejected status automatically
   sends a durable protected request to the active Founder and current relevant
   project delegates, before onboarding if needed and without AI inference.
   Read `work status` authentication_requests and the recipient's `message
   inbox`/`message show MESSAGE`; pending delivery is not sent/approved.
   Requests expire 15 minutes after creation, including undelivered requests;
   unchanged polling/restart never renews them. Newly requested work, messages,
   mentions, explicit work-run operations and continuation after an observed
   sign-out have their own durable help context and can ask again. Inspect
   requested work before onboarding so an expired idle notice cannot hide it.
   A provider failure gets a fresh read-only authentication check and help
   escalation when explicitly signed out; uncertain process/run fences remain.
   Expired notices leave the pending inbox,
   but `message show MESSAGE` retains their deadline/evidence. Founder can issue
   `agent request-sign-in AGENT --input FILE` with provider, non-secret reason
   and optional matching project_id. Use one new stable operation for this
   intentional refresh and reuse it after uncertainty. The protected urgent
   control also expires after 15 minutes; its handled receipt means the target
   checked, not that authentication succeeded. The target can check while
   paused without resuming inference, sends a fresh superseding sign-in handoff
   notice when the provider reports login-required, credentials-rejected,
   authenticated or credentials-present-unverified (supporting account or API-key
   replacement), and never opens login itself.
   Reuse existing episode/message operations for delivery uncertainty instead
   of repeating notices. Provider device-code and session/grant expiry are
   separate. A reply/receipt never proves sign-in; unknown provider status
   does not justify fabricating a login request.
2. Missing Codex/Copilot provider: obtain approval for the native Node/npm prerequisite and
   exact provider version, then `provider install --provider NAME --version
   EXACT`; explicit `provider update --provider NAME` chooses latest. Keep
   integrity/signature/non-prompting checks; never force an unsupported adapter
   or silently select another provider. Model preferences are best effort:
   missing models or unavailable/invalid catalogs cause a logged pre-invocation
   provider-selected model, not an alternate-provider or inference retry.
   Inspect `model_catalog_error`; it is not successful catalog discovery.
   Managed executables are private, with stable shell launchers in `.foundation/bin`.
   Verify actual login-shell `command -v codex/copilot/agy` and bare `--version`;
   absolute-path success alone does not prove shell usability. Repair an older
   install with `provider link`, then reconnect or add `.foundation/bin` to the
   current PATH. Do not globally reinstall packages to mask this omission.
3. All non-Founder targets are autonomous and unattended. Founder is the only
   human-help coordination point; delegates may be AI agents. They can coordinate
   authorized automated steps but must escalate human-only actions to Founder.
   Login may unlock automatic inference: only Founder may explicitly request a
   pause/resume through `agent mode AGENT --input FILE`, with mode/reason.
   Targets/delegates cannot self-set manual or resume a Founder pause.
4. Provider credentials and Foundation identity state belong to the same
   existing installing user. Keep SSH/authentication keys and certificates in
   private identity state, separate from provider files and model/shared output.
   Normal Foundation requests use the local owner-only Unix proxy; process
   separation does not isolate keys from that user's tools. Do not create an
   account or rename the local user to match the enrolled agent name.
   Provider sign-in is not signed Foundation registration, identity recovery or
   authority to share an SSH account. Never read/copy another account's provider
   auth or identity state, ask for a token/password in chat, or publish a
   credential-bearing URL/transcript. Standard sign-in screens and public
   verification links may be shown to the authorized human through the approved
   terminal/session; that is an expected login step, not itself a privacy
   violation. Do not suppress public generic sign-in links as credentials.
   One-time codes stay in the human login flow; passwords, tokens, cookies,
   credential files/private keys and secret-bearing URLs remain protected.
5. Never wait for a human at the target to run login or record consent. Founder
   can issue `assistance grant --input FILE` once, scoped to the requester/target,
   mode, purpose authentication and optional provider/project. The requester can
   be a delegate agent without inheriting human/credential/task/mode authority.
6. Reuse that persistent revocable grant with `assistance open GRANT --provider
   NAME`. The target prepares the explicitly opened bounded session unattended.
   Founder-only human-help grants may persist until revoked; delegate approvals
   have a fixed expiry of at most 24 hours and require duration_seconds. Reconnect
   never renews expiry or authorizes another scope. Current identity/project
   authority and revocation are always rechecked.
7. The human may view the provider's sign-in screen and verification link in
   Founder's authorized human-help channel. Showing them there is permitted;
   public generic URLs and non-secret login instructions may also be relayed in
   messages/model context. Actual credential inputs, one-time codes and private
   sign-in state must not enter a model, including a delegate AI. Native terminal
   attachment still refuses JSON/captured credential UI. Send non-secret references/actions and
   live-session UTC expiry through messaging; protected authentication/permission/
   session kinds have response_requested=false. A message is not a grant or open action.
8. Codex offers account sign-in (Return) or an OpenAI API key (2) when
   supported. `provider login --provider codex --openai-api-key` opens the
   hidden prompt directly. Only the human enters a key there. Never request
   it in messages or arguments. Switching replaces this profile's saved login.
   API usage is billed separately. Local and protected tmux logins probe
   `login --help` for supported flags. Older CLIs retain native login.
   Copilot retains `--no-auto-update`. A failed probe starts no login.
   Device login can require enabling the provider/workspace's device-code
   permission; the human/admin handles that decision, not an automated consent.
   For graphical help, first `screen list`: only actual physical/virtual screens
   with a verified authenticated loopback backend may use VNC; headless targets
   cannot. Use `screen launch SCREEN --application APP` for a configured app on
   that screen, never arbitrary shell/credential injection. Prefer per-screen
   app/capture; if only whole-desktop capture is possible, label it desktop scope
   and require explicit desktop_fallback in the Founder grant/session.
   Ask Founder/current delegates with `assistance request --input FILE`, mode
   vnc, screen_id/application_id, purpose authentication or terminal for general
   human help. This sends a protected notice, not a grant/open/login action.
   Founder grants the exact scope; the human uses `assistance open GRANT --viewer
   browser --listen 127.0.0.1:PORT --assets-dir TRUSTED_NOVNC_DIR` and SSH-forwards
   the same port to localhost. Browser access stays loopback and RFB uses the
   existing SSH/mTLS relay; no public listener/clipboard/UI capture. The helper's
   token-bearing bootstrap URL is private session access, not a public provider
   verification link. VNC never installs/unlocks a desktop or transfers the
   requester's application identity; OS desktop/screen-recording prerequisites
   require their own native approval.
   Never automate keystrokes through arbitrary consent/login prompts.
9. Expired/closed live sessions can reconnect under the same active grant without
   reapproval. Revoked grants cannot reopen; Founder must explicitly issue a new
   authorization if appropriate. Do not extend a stale session or replay old open
   actions. Confirm cleanup and preserve unproven fences for exact recovery.
10. After the human completes login, recheck provider status without inference.
    A finished login command and Codex credentials-present-unverified do not
    prove live vendor usability. Respect task provider/model preferences over
    independently versioned agent defaults over local defaults. Unknown cost/catalog quality
    is not permission for paid probes or guessed ranking; unavailable models
    delegate selection to the same provider before invocation.
    Keep Founder pause, shared-slot/open/uncertain session, uncertain invocation,
    different selected/required provider and permission/pending-report blockers
    visible after login. Idle polls/heartbeats are not task progress. Server-created
    protected health incident/recovery messages request no automatic reply and are
    independent of 15-minute sign-in notices: they do not renew notices or start
    login/session/inference/retry/resume/recovery. Resolve each blocker only through
    its existing authorized workflow.

Provider references: [Codex headless authentication](https://developers.openai.com/codex/auth/#login-on-headless-devices)
and [Copilot login options](https://docs.github.com/en/copilot/reference/copilot-cli-reference/cli-command-reference#copilot-login-options).
Installed `login --help` remains authoritative for version-specific flags.
For managed on-device models (`provider:"local"`, currently `qwen3.8:27b`), use
`agent-cli local-model init` locally or `agent-cli local-model init AGENT_ID`
as Founder (`--quantized` or `--quantization auto|q4_K_M|q8_0|bf16`, optional
`--set-preference`); no vendor login is used, memory bounds are checked before
downloading runtime/weights, and verified weights publish `authenticated`
`model-options` for preference selection.

Report redacted installed/authentication/model/session states, pending human
action/expiry, and authorized next step. Never claim sign-in, spending consent
or task readiness merely because a provider executable is installed.
