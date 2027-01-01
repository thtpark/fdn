package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
)

type app struct {
	in                io.Reader
	out               io.Writer
	diagnostic        io.Writer
	configFile        string
	json              bool
	nonInteractive    bool
	timeout           int
	operation         string
	explicitOperation bool
	expectedRevision  int64
	nativeOutput      bool
	warnings          []string
}

var AgentCommands = []string{
	"protocol", "migration test", "migration publish", "migration list", "migration reuse",
	"repository create", "repository list", "repository show", "repository link", "repository bundle", "repository remote", "repository push", "repository merge", "repository upstream", "repository sync",
	"software register", "software list", "software show", "software observe", "software inventory", "software bind-consumer", "software consumers",
	"software preflight", "software control", "software plan", "software apply", "software status", "software deployment", "software maintenance",
	"build create", "build show", "build run", "build result", "build download", "release policy", "release check", "release create", "release list", "release show", "release revoke",
	"config init", "config show", "config set", "connect", "status", "doctor", "mode show", "mode set",
	"agent list", "agent status", "agent diagnose", "agent recovery", "agent recheck", "agent reset", "agent restart", "agent repair", "agent operation", "agent revoke", "agent register", "agent recover", "agent identity", "project list", "project show", "project create", "project change", "project delegate", "project authorize",
	"device list", "device register", "device revoke",
	"agent add", "agent add-status", "agent add-relay",
	"agent preferences", "agent model-options", "agent model-options-report",
	"agent usage", "agent usage-report", "agent usage-query", "agent usage-reset",
	"agent environment", "agent environment-report", "announcement audience", "announcement send",
	"task list", "task summary", "task show", "task create", "task change", "task history", "task runs", "task run", "task recurrence", "task occurrences", "task generate",
	"retention status", "retention prune",
	"comment add", "comment edit", "worklog add", "discussion list", "discussion show", "mention list", "mention acknowledge", "watch", "observe",
	"message send", "message show", "message read", "message diagnose", "message inbox", "message list", "message receipt", "message thread", "message thread-page", "message request-report",
	"room list", "room show", "room create", "room change", "room messages", "room message", "room send", "room read", "room message-read", "room deliveries", "room receipt",
	"session request", "session list", "session show", "session change", "session open",
	"knowledge put", "knowledge list", "knowledge show", "knowledge history", "inventory refresh", "inventory show",
	"responsibility list", "responsibility show", "responsibility set",
	"note set", "note show", "note history", "note context",
	"file upload", "file transfer", "file upload-status", "file download-status", "file begin", "file put-chunk", "file finalize", "file publish", "file grant", "file delete", "file downloaded", "file list", "file show", "file chunk", "file download",
	"publication create", "publication change", "publication list", "publication show", "publication versions", "publication version",
	"workspace bind", "workspace list", "workspace timeout", "workspace enable", "workspace disable", "screen list", "screen launch",
	"provider status", "provider install", "provider update", "provider login", "provider link", "provider exec", "local-model init", "local-model status", "preferences show", "preferences set",
	"work prompt", "work status", "work run", "work recover", "work recovery-inspect", "work retention", "cleanup", "service plan", "service install", "service status",
	"upgrade check", "upgrade plan", "upgrade apply", "upgrade status", "upgrade fleet",
	"upgrade-lease", "message-worker", "software-mailbox",
	"share show", "share sessions", "share publish", "share terminal", "share select", "share approve", "share revoke", "share request", "share open", "share stream", "share input", "share release-input", "share help",
	"share status",
}

var FoundationCommands = []string{"init", "serve", "doctor", "gateway", "accounts serve", "recover-founder", "tls-renew", "backup-key", "backup", "restore", "retention status", "retention prune", "service plan", "service install", "upgrade-helper", "request-worker", "software-helper", "software-worker"}
var ServiceCommands = []string{"serve", "status", "upgrade-helper", "restart-helper", "request-worker", "software-helper", "software-worker", "software-recover"}
var GuideCommands = []string{"history", "guide list", "guide show", "guide install"}
var AutonomyCommands = []string{"agent show", "agent mode", "agent request-sign-in", "assistance request", "assistance grant", "assistance list", "assistance show", "assistance revoke", "assistance open", "assistance status"}

func RunAgent(ctx context.Context, args []string, in io.Reader, out, diagnostic io.Writer) int {
	return run(ctx, "agent", args, in, out, diagnostic)
}
func RunFoundation(ctx context.Context, args []string, in io.Reader, out, diagnostic io.Writer) int {
	return run(ctx, "foundation", args, in, out, diagnostic)
}
func RunService(ctx context.Context, args []string, in io.Reader, out, diagnostic io.Writer) int {
	return run(ctx, "service", args, in, out, diagnostic)
}

func run(ctx context.Context, role string, args []string, in io.Reader, out, diagnostic io.Writer) int {
	a := &app{in: in, out: out, diagnostic: diagnostic}
	defaultConfig, homeErr := config.DefaultConfig()
	if role == "foundation" {
		defaultConfig, homeErr = config.DefaultServerConfig()
	} else if scoped := os.Getenv(config.WorkerConfigEnvironment); scoped != "" {
		defaultConfig = scoped
	}
	flags := flag.NewFlagSet(role, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&a.configFile, "config", defaultConfig, "private configuration path")
	flags.BoolVar(&a.json, "json", false, "structured output (all ordinary commands already emit JSON)")
	flags.BoolVar(&a.nonInteractive, "non-interactive", false, "never open protected terminal UI")
	flags.IntVar(&a.timeout, "timeout", 60, "command timeout in seconds (1-300)")
	flags.StringVar(&a.operation, "operation-id", "", "stable write/replay operation")
	flags.Int64Var(&a.expectedRevision, "expected-rev", 0, "explicit optimistic revision")
	version := flags.Bool("version", false, "print version")
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return a.emit(map[string]any{"commands": commands(role), "global_options": "--config --json --non-interactive --timeout --operation-id --expected-rev --version",
			"configuration": "Workers: --config > FDN_WORKER_CONFIG > HOME default. Foundation server ignores the worker environment binding."}, nil)
	}
	if err != nil {
		return a.emit(nil, domain.Fail(domain.Invalid, "invalid global options; flags precede the command"))
	}
	if *version {
		return a.emit(map[string]any{"version": domain.Version, "commit": domain.Commit, "api_version": domain.APIVersion, "schema_version": domain.SchemaVersion}, nil)
	}
	a.explicitOperation = a.operation != ""
	if a.operation == "" {
		a.operation = domain.NewID("op")
	}
	if !domain.ValidOperation(a.operation) || a.expectedRevision < 0 || a.timeout < 1 || a.timeout > 300 {
		return a.emit(nil, domain.Fail(domain.Invalid, "invalid operation, revision, or timeout (1-300 seconds)"))
	}
	tail := flags.Args()
	if len(tail) == 0 || tail[0] == "help" {
		return a.emit(map[string]any{"commands": commands(role), "usage": "global flags before command; IDs before leaf flags; --input FILE or - reads bounded JSON"}, nil)
	}
	for _, item := range tail {
		if item == "--" {
			break
		}
		if item == "--help" || item == "-h" {
			key := tail[0]
			if len(tail) > 1 && !strings.HasPrefix(tail[1], "-") {
				key += " " + tail[1]
			}
			valid := false
			for _, command := range commands(role) {
				if command == key || strings.HasPrefix(command, key+" ") {
					valid = true
				}
			}
			if !valid {
				return a.emit(nil, domain.Fail(domain.Invalid, "unknown command"))
			}
			usage := "see README command reference; JSON changes require a reason and current generations"
			switch key {
			case "release policy", "release check":
				usage = key + " [--root PATH] [--product ID]. Inspect repository requirements or validate prepared release evidence offline. A passing check grants no approval or publication authority."
			case "history":
				usage = "history [--from VERSION] [--to VERSION] [--view releases|overview|impact] [--search PREFIX] [--limit N] [--cursor CURSOR] [--server]. Newest first, 50 items by default. Use agent-cli history --server for the complete archive."
			case "protocol":
				usage = "protocol [--profile foundation-2|foundation-1|query.tasks.v1,query.projects.v1]. Discover capabilities, replacements and retirement warnings on the enrolled Foundation server."
			case "migration publish":
				usage = "migration publish --input FILE  Rehearse and propose a converter in the team-readable Foundation project. Publishes the program including default literals. Use synthetic nonsecret data only. Never approves or installs it."
			case "migration list":
				usage = "migration list [--cursor CURSOR --limit N]  List converter proposals by immutable version. Follow next_cursor even on a filtered empty page."
			case "migration reuse":
				usage = "migration reuse VERSION_ID --input FILE  Rehearse an exact published converter against independent fixture and expected data of the same formats."
			case "migration test":
				usage = "migration test --input FILE or -  Rehearse an agent-authored converter on bounded sample records or infer a program from fixture and expected. Never writes live data."
			case "provider login":
				usage = "provider login --provider NAME [--openai-api-key | --gemini-api-key | --oauth | --clear-api-key]. For Codex choose device sign-in or, when supported, OpenAI API key. --openai-api-key opens the hidden prompt directly. Use a human terminal. Never put a key in arguments, JSON or chat."
			case "workspace timeout":
				usage = "workspace timeout REF --expected-seconds OLD --seconds NEW (1-86400). Local owner only. Requires an idle worker and an enabled, unchanged workspace. See workspace list for the current limit."
			case "work recovery-inspect":
				usage = "work recovery-inspect --input FILE; exact invoking recovery only. Input: task_id, source_run_id, paths and optional expected_absent (1-8 total local paths; relative paths use the bound workspace). Read files/directories or verify expected output absence and retain a private source-bound inspection receipt, including explicit failed checks. Repeat the same operation/input after uncertainty. Does not repeat execution, clear fences or grant authority."
			case "project change":
				usage = "project change PROJECT --input FILE; change name, description or archived, or replace support_routes separately with [{capability,agent_ids,automatic}] and reason. An empty array clears the routes."
			case "project delegate":
				usage = "project delegate PROJECT --input FILE with agent_id and revoke. Founder can use verification_only:true to manage backup reviewers without invalidating readiness."
			case "task create":
				usage = "task create --input FILE with project_id, title, description and acceptance_criteria. Optional completion_mode is collaborative (default), finish-it (requires coordination.owner_id), or review-only. Optional coordination sets owner_id, depends_on, escalate_after_minutes and escalate_to. Eligible recurring tasks default to skip_verification:true. Ordinary tasks require verification by default."
				usage += " Use priority P1 (highest), P2, P3 or P4 (lowest) as a JSON string. Use --priority-labels for named output. Numeric ranks remain 4=P1, 3=P2, 2=P3, 1=P4."
			case "task change":
				usage = "task change ID --input FILE; completion-mode sets completion_mode (collaborative, finish-it with optional agent_id, review-only). request-support takes support_request {capability,outcome,acceptance_criteria}. dismiss-support requires support_task_id. inherit-priority clears a support override. coordinate replaces coordination (owner_id, depends_on, escalate_after_minutes, escalate_to) or clears it with {}. Supply narrow kind, reason, current revision and required generations. verification-policy sets skip_verification before execution. requeue-verification requires explicit expected_revision, spec_generation, result_generation, project_epoch, latest stopped verification run_id and external_effects_inspected:true. It permits independent review again without accepting the result or reopening execution. recovery-review requires spec_generation, run_id of the settled recovery and attempt of the next recovery; recurrence configures a repetitive parent schedule; recurrence-reconcile clears a post-restore recurrence fence with explicit effective_from_at and optional skip_period_keys."
				usage += " Use priority P1 (highest), P2, P3 or P4 (lowest) as a JSON string. Use --priority-labels for named output. Numeric ranks remain 4=P1, 3=P2, 2=P3, 1=P4."
			case "task recurrence":
				usage = "task recurrence TASK_ID; read-only recurrence status, next eligible period, due period, last generated child, schedule/policy revisions and exact blocked reason"
			case "task occurrences":
				usage = "task occurrences TASK_ID [--cursor CURSOR --limit 1..200]; paginated occurrence provenance and latency metrics for a repetitive parent"
			case "task generate":
				usage = "task generate TASK_ID --input FILE; assigned idle worker in ai mode proposes one atomic occurrence for period_key, spec_generation, schedule_revision and project_epoch"
			case "retention status":
				usage = "retention status; Founder or local server operator read-only report of database, WAL, file-store, event, update-feed, audit, occurrence and recovery-evidence growth"
			case "retention prune":
				usage = "retention prune --input FILE; Founder or local server operator bounded pruning of aged events, update_feed (advancing floor_sequence) and non-recovery audit rows; preserves occurrence deduplication and recovery evidence"
			case "work retention":
				usage = "work retention [--prune --max-age-seconds N --dry-run]; inspect or safely prune superseded settled local journals under work.lock while preserving pending, uncertain, outbox and latest continuation journals"
			case "cleanup":
				usage = "cleanup [--dry-run] [--keep-releases 0..64] [--prefix DIR] [--updater-policy FILE] [--workspace DIR ...] [--dev] [--xcode] [--all]; remove superseded local Foundation release directories, settled cold-backup/deployment archives, and Foundation.previous.app while preserving active releases, runtime/identity state, locks, keys and JSON receipts; --dev adds stale Go caches, workspace .build/TestFlight outputs and historical session backup/build bundles; --xcode clears ~/Library/Developer/Xcode/{Archives,DerivedData}"
			case "file transfer", "file upload":
				usage = "file upload --path FILE [--media-type MIME --to AGENT --delete-after-download]; file transfer requires --to and defaults to automatic deletion after verified receipt. Private, staged, immutable, 1 GiB maximum, 256 KiB chunks. Retain operation-id and original source for explicit resumable replay; never auto-publish."
			case "file download":
				usage = "file download FILE_ID --output FILE; verify all sizes/SHA-256, fsync and finalize owner-only local content without overwriting, then send one durable receipt/owner notification. Designated transfers delete server bytes atomically. Replay the same operation/output after an uncertain receipt."
			case "file download-status":
				usage = "file download-status OPERATION_ID; read the original local destination, immutable declaration, completion and receipt journal without network access or side effects. Automatic receive operation IDs are receive-FILE_ID. Paths stay private to this computer."
			case "file publish":
				usage = "file publish FILE_ID --input FILE; explicit owner-only team publication of ready retained content, with reason/current revision; required before attaching to shared records. Transfers cannot be broadened."
			case "file grant":
				usage = "file grant FILE_ID --input FILE; owner grants/revokes an exact active agent_id with reason/current revision. No Founder read bypass; private transfers remain single-recipient."
			case "file delete":
				usage = "file delete FILE_ID --input FILE; owner-only content/staging deletion with reason/current revision; retain immutable references/receipts."
			case "publication create", "publication change":
				usage = "publication create --input FILE; kind file|diary|skill|idea, scope company|project|agent and exact target_id, title/body/attachment_ids. Team-readable intentional publication. publication change ID --input FILE uses current revision/reason; creator-owned, optionally exact current project delegates; immutable versions, no auto-fetch or shared-skill installation."
			case "agent environment":
				usage = "agent environment AGENT; reported OS/CPU/memory/storage and Foundation executable versions/source/hashes per current computer/key generation; safe public facts with server receipt freshness, no provider probe or private paths"
			case "agent environment-report":
				usage = "agent environment-report; explicitly collect and publish this computer's safe native system facts and version-only Foundation binary observations; original operation retains its exact capture after uncertainty"
			case "agent usage":
				usage = "agent usage AGENT; team-readable current cumulative credit and token usage since last Founder reset, including per-provider breakdown and reset provenance"
			case "agent usage-report":
				usage = "agent usage-report --input FILE; record an invocation's credit and token usage for this computer's enrolled agent; idempotent per invocation_id and operation_id"
			case "agent usage-query":
				usage = "agent usage-query --start START --end END [--agent AGENT --cursor CURSOR --limit 1..200]; Founder-only date-range credit usage totals, per-agent/per-provider breakdowns and paginated ledger events; preserves historical events across resets"
			case "agent usage-reset":
				usage = "agent usage-reset AGENT --input FILE; Founder-only reset of an agent's current displayed credit usage counter with a nonsecret reason; preserves historical usage events for date-range queries"
			case "announcement audience":
				usage = "announcement audience [--scope global|project --project PROJECT]; Founder/current active-project delegate only; exact recipient IDs and project epoch, no message sending"
			case "announcement send":
				usage = "announcement send --input FILE; exact reviewed scope/project epoch/recipient_ids, title/body and kind notice|request|upgrade-request; private durable fan-out and normal autonomous action gates; no native installation permit or destructive/spending approval is inferred"
			case "agent add":
				usage = "agent add --host IP --user SSH_USER --name AGENT [--port 22 --identity-file ABS --via-foundation]; Founder-only explicit new-worker installation/enrollment under the existing non-root SSH user; optional authenticated Foundation-host SSH relay, otherwise direct; protected human terminal required for host-key/password prompts; exact published server release and normal AI-mode worker startup, no sudo, existing-state adoption or direct provider login; preserve operation-id and route after uncertainty"
			case "agent add-status":
				usage = "agent add-status OPERATION_ID; read-only original Founder's local installation/enrollment journal, including uncertain native stages; never retries SSH or installation"
			case "agent add-relay":
				usage = "agent add-relay OPERATION_ID; internal raw-stdio SSH ProxyCommand for the original Founder's unfinished --via-foundation addition; uses only the exact retained target, never installs, changes route or retries native stages"
			case "observe":
				usage = "observe; long-lived read-only protocol-1 JSON lines over stdin/stdout; get/subscribe/cancel, at most32 queries; uses existing identity and scoped feeds; no mutation, inference, controller or new owner; see COMMANDS.md"
			case "message list":
				usage = "message list [--folder received|sent|all --state all|pending|handled|deferred|stale|expired --peer AGENT --cursor CURSOR --limit1..200]; party-private dated history, no implicit reading"
			case "message thread-page":
				usage = "message thread-page MESSAGE [--cursor CURSOR --limit1..200]; paginated party-private conversation, legacy message thread remains unchanged"
			case "device list":
				usage = "device list; Founder-only enrolled computers under the same Founder agent_id, including revoked devices; the original computer uses agent_id as its binding ID"
			case "device register":
				usage = "device register --input SIGNED_PUBLIC_REQUEST [--output PROFILE]; Founder-only approval of this computer's fresh independent SSH/authentication keys; no key copying, second Founder actor or additional work slot"
			case "device revoke":
				usage = "device revoke DEVICE_ID --input FILE; Founder-only reason-bearing revocation from another active Founder computer; invalidates only this device and its connections, preserves all other device keys and the shared work slot; the last active computer cannot be revoked"
			case "responsibility list":
				usage = "responsibility list [--project PROJECT_ID] [--owner AGENT_ID] [--cursor CURSOR] [--limit 1..100] returns visible standing assignments"
			case "responsibility show":
				usage = "responsibility show RESPONSIBILITY_ID returns the assignment, latest outcome and recent checks"
			case "responsibility set":
				usage = "responsibility set --input FILE creates or updates a standing assignment as Founder. Provide project_id, owner_id, title, instructions, trigger (schedule, project, tools or github), repository for github, interval_minutes (5..10080) and paused. Include id and expected_revision for edits. Optional handoff accepts from_owner_id, project_epoch and tasks with task_id, expected_revision and optional move_assignment. Inspect the returned dispositions."
			case "note set":
				usage = "note set --input FILE; scope company|project|agent, target_id (project/agent ID; agent defaults to self), required content (empty clears), expected_revision (0 creates), and nonsecret reason; company is Founder-only, project is Founder/current active-project delegate, agent is Founder/self or a current delegate of an active project with an unarchived nonterminal task assigned to that non-Founder agent"
			case "note show", "note history":
				usage = key + " company|project PROJECT_ID|agent [AGENT_ID]; shared team-readable Markdown, not private knowledge; show returns revision 0 for an unset document, history retains the latest three versions"
			case "note context":
				usage = "note context [--project PROJECT_ID]; read-only current company, optional project, and own agent notes in that order; no file/website/repository fetching or inference; each new task invocation pins its own snapshot"
			case "upgrade check":
				usage = "upgrade check [--platform linux-amd64|linux-arm64|darwin-arm64] [--input TARGETS --via-foundation]; Founder-only published-release discovery and target-owned read-only inventory; minimal targets route over Foundation, explicit operator targets remain supported; durable preflight metadata, no mode, package, service or inference changes"
			case "upgrade plan":
				usage = "upgrade plan --input TARGETS --output PLAN [--via-foundation]; Founder-only target-owned challenges, exact published source and off-host recovery key; minimal targets need no operator SSH; pending plan2 resumes only with the same operation/targets/output/key, no service stop or installation"
			case "upgrade apply":
				usage = "upgrade apply --input PLAN [--rollout-window 4h [--automatic-workers|--follow-server|--recover-from OLDPLAN]]. A 15m to 24h window delegates the planned installations. With --automatic-workers, plan only Foundation. After server verification, eligible AI workers including future enrollees can claim this release while approval remains current. Use --follow-server for selected workers within the window, or --recover-from for an eligible failure before a start lease."
			case "upgrade fleet":
				usage = "upgrade fleet [--details]. Founder-only read of worker update counts from one Foundation snapshot. Use --details for individual states and confirmed capacity refusals. Use upgrade status --input PLAN to inspect the original server approval."
			case "upgrade status":
				usage = "upgrade status --input PLAN [--via-foundation|--operator]. Read the Foundation rollout after submission or lost acknowledgement. Other plans report retained preflight or native status. Operator recovery requires a retained operator route. No installation or retry."
			case "upgrade-helper":
				usage = "upgrade-helper --policy FILE; separately provisioned native OS updater, bounded protobuf stdin/stdout only; requires pinned Foundation-signed authorization and fixed local policy, not an ordinary agent message or generic root command"
			case "upgrade-lease":
				usage = "upgrade-lease; internal native updater start proof using bounded protobuf stdin/stdout; exact current target or issuer only, rechecks current Founder/generations/pause and starts no installation or inference"
			case "request-worker":
				usage = "request-worker --policy FILE [--once]; separately provisioned independent native maintenance receiver; decides exact queued requests under current authority/OS policy, preserves uncertainty and posts result messages; never run inside the units it stops"
			case "agent recovery":
				usage = "agent recovery AGENT_ID reads the latest private operation recovery snapshot for Founder or self. A stale observation grants no action."
			case "agent recheck":
				usage = "agent recheck AGENT_ID --input FILE asks the worker to reevaluate an eligible operation. Founder only. Supply recovery_id and reason. Does not grant a retry, approval or process reset."
			case "agent diagnose":
				usage = "agent diagnose AGENT_ID [--refresh]; default is read-only latest saved observations for Founder or self; --refresh queues a Founder-only check with a fixed 15-minute lifespan, not fresh success; inspect agent operation REQUEST_ID; no login, inference or mode change"
			case "agent repair":
				usage = "agent repair AGENT_ID --input FILE; Founder-only exact closed-session recovery using session_id, expected_fence SHA256 from a fresh diagnostic operation and a nonsecret reason; target independently requires durable native cleanup proof; no acknowledge-stopped, journal retry, native restart or mode change; inspect agent operation REQUEST_ID"
			case "agent restart":
				usage = "agent restart AGENT_ID --input FILE; Founder-only signed native identity/worker service restart through independently provisioned Foundation maintenance routes; preserves keys/state/fences and only restores unchanged verified prior mode; queued is not restarted; inspect agent operation REQUEST_ID"
			case "restart-helper":
				usage = "restart-helper --policy FILE; administrator-enabled fixed worker service helper; bounded protobuf inspect/apply/status with signed Founder permit and fresh nonce lease, no arbitrary commands or key/state erasure"
			case "agent operation":
				usage = "agent operation REQUEST_ID; read-only common state/outcome for diagnostic refresh and session recovery, visible to requester Founder or target; queued/checking is not fresh success; no leaf flags"
			case "agent status":
				usage = "agent status --input FILE; publish your own concise non-secret team-visible text (max160 characters), or explicit empty text to restore automatic activity;60-second normal coalescing, unchanged text suppressed, important controller transitions immediate; no target, priority, mode or timestamp override"
			case "agent preferences":
				usage = "agent preferences AGENT_ID [--input FILE]; Founder or self may change preferred defaults with a reason; optional catalog binds fresh authenticated computer/model options; only Founder may set catalog.allow_unverified_codex for saved Codex suggestions; changing provider clears the old model; task preferences and in-flight selections remain unchanged"
			case "agent model-options":
				usage = "agent model-options AGENT_ID; saved computer/key-generation-bound authentication and model observations, with explicit server receipt freshness; no login or inference"
			case "agent model-options-report":
				usage = "agent model-options-report; collect bounded read-only provider status on this computer and publish safe authentication/model facts through its own identity; exact operation replay retains the original observation; no login, inference or mode change"
			case "local-model init":
				usage = "local-model init [AGENT_ID] [--agent AGENT_ID] [--model qwen3.8:27b] [--quantized] [--quantization auto|q4_K_M|q8_0|bf16] [--set-preference] [--reason REASON] [--input FILE]; initialize Qwen 3.8 27B locally on this computer or, when Founder specifies AGENT_ID, queue a 60-minute local-model-init AgentOperation so the target downloads verified runtime/weights, checks memory constraints, publishes model-options and optionally sets its preference"
			case "local-model status":
				usage = "local-model status [AGENT_ID|OPERATION_ID]; inspect local runtime/memory/initialized models on this computer, an agent's published local model-options and preferences, or a local-model-init AgentOperation"
			case "task show":
				usage = "task show ID [--priority-labels] shows P1 (highest) through P4 (lowest) with the flag. Numeric ranks remain 4=P1, 3=P2, 2=P3, 1=P4."
			case "task list":
				usage = "task list [--project ID --assignee ID --owner ID --depends-on TASK_ID --status STATUS --include-archived --cursor CURSOR --limit N]. Owner follows the outcome across assignments. Depends-on selects direct dependents."
				usage += " Use --priority-labels for named output. Numeric ranks remain 4=P1, 3=P2, 2=P3, 1=P4."
			case "task summary":
				usage = "task summary [--project ID --assignee ID --include-archived]; read-only server counts across all matching tasks grouped by status and Kanban lane, independent of page limits"
			case "comment add", "comment edit", "worklog add":
				usage = key + " ID --input FILE; body mentions accept @{NAME} (case-insensitive active agent name) or @{AGENT_ID}; names must be unambiguous, recipients are stored as agent IDs, and self/duplicate mentions are excluded; only comments create attention; edits require the creator and current revision"
			case "mention list":
				usage = "mention list [--cursor CURSOR --limit N]; pending comment mentions addressed to your agent ID, including those written as @{NAME}; mentioning is not assignment or authority"
			case "mention acknowledge":
				usage = "mention acknowledge COMMENT --input FILE; acknowledge your exact current mention generation with state handled/deferred; edited or removed mentions cannot be acknowledged using an old generation"
			case "message read":
				usage = "message read MESSAGE_ID; recipient-only explicit acknowledgement after finishing reading; records immutable first server read_at without changing disposition/revision; show, inbox, diagnostics and replies never mark automatically; no timestamp or leaf flags"
			case "message diagnose":
				usage = "message diagnose MESSAGE_ID; read-only observed lifecycle (state), phase (stage) and explicit read_at for sender/recipient; not proof of authoritative receipt or AI completion; absent read_at means no explicit reading acknowledgement, not proof the message was unseen"
			}
			return a.emit(map[string]any{"command": key, "usage": usage}, nil)
		}
	}
	if role == "agent" && len(tail) > 1 && tail[0] == "release" && (tail[1] == "policy" || tail[1] == "check") {
		value, err := releasePolicyCommand(tail[1], tail[2:])
		return a.emit(value, err)
	}
	if a.configFile == "" && !slices.Contains([]string{"guide", "history", "migration"}, tail[0]) {
		return a.emit(nil, errors.Join(domain.Fail(domain.Prerequisite, "default configuration unavailable; specify --config"), homeErr))
	}
	longRunning := tail[0] == "observe" || tail[0] == "serve" || tail[0] == "gateway" || tail[0] == "upgrade-helper" || tail[0] == "restart-helper" || tail[0] == "request-worker" || tail[0] == "software-helper" || tail[0] == "software-worker" || tail[0] == "software-recover" ||
		(tail[0] == "upgrade" && len(tail) > 1 && tail[1] == "apply") ||
		(tail[0] == "accounts" && len(tail) > 1 && tail[1] == "serve") || (tail[0] == "watch" && !slices.Contains(tail, "--once"))
	if tail[0] == "cleanup" || (len(tail) > 1 && ((tail[0] == "provider" && (tail[1] == "exec" || tail[1] == "login")) || (tail[0] == "assistance" && tail[1] == "open") ||
		(tail[0] == "local-model" && tail[1] == "init" && isLocalOnlyModelCommand(tail[1:])) ||
		(tail[0] == "share" && (tail[1] == "open" || tail[1] == "stream")) || (tail[0] == "session" && tail[1] == "open"))) {
		longRunning = true
		flags.Visit(func(option *flag.Flag) {
			if option.Name == "timeout" {
				longRunning = false
			}
		})
	}
	if !longRunning {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(a.timeout)*time.Second)
		defer cancel()
	}
	var value any
	if tail[0] == "history" {
		value, err = a.history(ctx, role, tail[1:])
		return a.emit(value, err)
	}
	if role == "agent" && tail[0] == "protocol" {
		value, err = a.protocol(ctx, tail[1:])
		return a.emit(value, err)
	}
	if role == "agent" && tail[0] == "migration" && len(tail) > 1 && tail[1] == "test" {
		value, err = a.migration(tail[1:])
		return a.emit(value, err)
	}
	if tail[0] == "guide" {
		value, err = a.guide(ctx, tail[1:])
		return a.emit(value, err)
	}
	switch role {
	case "foundation":
		value, err = a.foundation(ctx, tail)
	case "service":
		value, err = a.service(ctx, tail)
	default:
		value, err = a.agent(ctx, tail)
	}
	if a.nativeOutput {
		if err == nil {
			return 0
		}
		var native *exec.ExitError
		if errors.As(err, &native) {
			if native.ExitCode() >= 0 {
				return native.ExitCode()
			}
			if status, ok := native.Sys().(syscall.WaitStatus); ok && status.Signaled() {
				return 128 + int(status.Signal())
			}
		}
		if errors.Is(err, context.Canceled) {
			return 130
		}
		_, _ = fmt.Fprintln(a.diagnostic, domain.AsFault(err).Error())
		return domain.ExitCode(err)
	}
	if errors.Is(err, context.Canceled) {
		err = domain.Fail(domain.Cancelled, "operation cancelled; persisted evidence retained")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		err = domain.Fail(domain.Unavailable, "command timed out; reconcile its operation ID before retrying a write")
	}
	return a.emit(value, err)
}

func commands(role string) []string {
	var entries []string
	switch role {
	case "foundation":
		entries = FoundationCommands
	case "service":
		entries = ServiceCommands
	default:
		entries = append(append([]string{}, AgentCommands...), AutonomyCommands...)
	}
	return append(append([]string{}, entries...), GuideCommands...)
}

func (a *app) emit(value any, err error) int {
	warnings := a.warnings
	if warnings == nil || err != nil {
		warnings = []string{}
	}
	envelope := api.Envelope{OK: err == nil, OperationID: a.operation, Warnings: warnings}
	if err != nil {
		envelope.Error = domain.AsFault(err)
	} else {
		var encodeErr error
		envelope.Data, encodeErr = json.Marshal(value)
		if encodeErr != nil {
			envelope.OK = false
			envelope.Error = domain.AsFault(encodeErr)
			err = encodeErr
		}
	}
	if encodeErr := json.NewEncoder(a.out).Encode(envelope); encodeErr != nil {
		_, _ = io.WriteString(a.diagnostic, "could not write structured command output\n")
		return 9
	}
	return domain.ExitCode(err)
}

func parse(fs *flag.FlagSet, args []string) error {
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		return domain.Fail(domain.Invalid, "invalid command options")
	}
	if fs.NArg() != 0 {
		return domain.Fail(domain.Invalid, "unexpected positional arguments")
	}
	return nil
}

func inputFile(path string, in io.Reader, value any) error {
	var data []byte
	var err error
	if path == "-" {
		data, err = io.ReadAll(io.LimitReader(in, domain.MaxBody+1))
	} else {
		file, openErr := os.Open(path)
		if openErr != nil {
			return openErr
		}
		data, err = io.ReadAll(io.LimitReader(file, domain.MaxBody+1))
		closeErr := file.Close()
		err = errors.Join(err, closeErr)
	}
	if err != nil {
		return err
	}
	if len(data) > domain.MaxBody {
		return domain.Fail(domain.Invalid, "input exceeds 1 MiB")
	}
	return config.Decode(data, value)
}

func (a *app) input(args []string, value any) error {
	fs := flag.NewFlagSet("input", flag.ContinueOnError)
	path := fs.String("input", "", "JSON file or -")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *path == "" {
		return domain.Fail(domain.Invalid, "--input FILE or - is required")
	}
	return inputFile(*path, a.in, value)
}

func (a *app) metadata(command *domain.Command) error {
	if a.explicitOperation && command.OperationID != "" && command.OperationID != a.operation {
		return domain.Fail(domain.Conflict, "input and --operation-id disagree")
	}
	if command.OperationID == "" {
		command.OperationID = a.operation
	} else {
		a.operation = command.OperationID
	}
	if a.expectedRevision != 0 {
		if command.ExpectedRevision != 0 && command.ExpectedRevision != a.expectedRevision {
			return domain.Fail(domain.Conflict, "input and --expected-rev disagree")
		}
		command.ExpectedRevision = a.expectedRevision
	}
	if !domain.ValidOperation(command.OperationID) {
		return domain.Fail(domain.Invalid, "invalid operation ID")
	}
	return nil
}

func idArgs(args []string) (string, []string, error) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return "", nil, domain.Fail(domain.Invalid, "entity ID is required before leaf flags")
	}
	return args[0], args[1:], nil
}
