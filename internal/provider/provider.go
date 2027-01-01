package provider

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/process"
	"github.com/thtpark/fdn/internal/secure"
)

type Question struct {
	Body          string   `json:"body"`
	RespondentIDs []string `json:"respondent_ids"`
}

type ConversationAction struct {
	Title              string `json:"title,omitempty"`
	Description        string `json:"description,omitempty"`
	AcceptanceCriteria string `json:"acceptance_criteria,omitempty"`
	Instructions       string `json:"instructions"`
	WorkspaceRef       string `json:"workspace_ref,omitempty"`
	TaskID             string `json:"task_id,omitempty"`
	EstimatedMinutes   int    `json:"estimated_minutes,omitempty"`
}

type PublicReport struct {
	Summary  string   `json:"summary"`
	Evidence []string `json:"evidence"`
}

func (r PublicReport) Validate() error {
	if err := domain.CheckText(r.Summary, "public task report summary", 32768, true); err != nil {
		return err
	}
	if len(r.Evidence) > 64 {
		return domain.Fail(domain.Provider, "public task report exceeds its evidence budget")
	}
	for _, evidence := range r.Evidence {
		if err := domain.CheckText(evidence, "public task report evidence", 8192, true); err != nil {
			return err
		}
	}
	return nil
}

type PreferenceChoice struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Reason   string `json:"reason"`
}

const MaxReplyMessages = 6

// ResponsibilityFollowUp is a proposal. It cannot assign, run, or approve work.
type ResponsibilityFollowUp struct {
	TaskID string                      `json:"task_id,omitempty"`
	Draft  *domain.ResponsibilityDraft `json:"draft,omitempty"`
}

type Reply struct {
	SupportRequest     *domain.SupportRequest  `json:"support_request,omitempty"`
	ReadTools          []string                `json:"read_tools,omitempty"`
	FollowUp           *ResponsibilityFollowUp `json:"follow_up,omitempty"`
	Triage             *TaskTriageChoice       `json:"triage,omitempty"`
	Outcome            string                  `json:"outcome"`
	Decision           string                  `json:"decision,omitempty"`
	Summary            string                  `json:"summary"`
	Messages           []string                `json:"messages,omitempty"`
	Evidence           []string                `json:"evidence"`
	Questions          []Question              `json:"questions"`
	Description        *string                 `json:"description,omitempty"`
	AcceptanceCriteria *string                 `json:"acceptance_criteria,omitempty"`
	AnswerIDs          []string                `json:"answer_ids"`
	SafeToRetry        bool                    `json:"safe_to_retry"`
	Checkpoint         string                  `json:"checkpoint,omitempty"`
	MessageRead        bool                    `json:"message_read,omitempty"`
	RequestDecision    string                  `json:"request_decision,omitempty"`
	ResponseRequested  *bool                   `json:"response_requested,omitempty"`
	Action             *ConversationAction     `json:"action,omitempty"`
	Recovery           *RecoveryResult         `json:"recovery,omitempty"`
	PublicReport       *PublicReport           `json:"public_report,omitempty"`
	Preferences        *PreferenceChoice       `json:"preferred_model,omitempty"`
	ObservedUsage      *ObservedUsage          `json:"-"`
}

func (r Reply) RequestsResponse() bool {
	return r.ResponseRequested == nil || *r.ResponseRequested
}

const maxCheckpointBytes = 256

func (r Reply) Validate() error {
	if r.SupportRequest != nil || r.Outcome == "support" {
		// Yielding a task for assistance is a single controller operation.
		// Do not apply any unrelated choice when recovering a retained reply.
		if r.Outcome != "support" || r.SupportRequest == nil || r.SupportRequest.Validate() != nil ||
			r.ReadTools != nil || r.FollowUp != nil || r.Triage != nil || r.Decision != "" ||
			len(r.Messages)+len(r.Questions)+len(r.AnswerIDs) != 0 || r.SafeToRetry ||
			r.Description != nil || r.AcceptanceCriteria != nil || r.MessageRead ||
			r.RequestDecision != "" || r.ResponseRequested != nil || r.Action != nil ||
			r.Recovery != nil || r.PublicReport != nil || r.Preferences != nil {
			return domain.Fail(domain.Provider, "support requires one scoped capability request and no additional actions")
		}
	}
	if r.ReadTools != nil {
		// A selection names observations only. The worker resolves the assignment's
		// grants separately and evaluates the resulting evidence in a new call.
		if err := domain.ValidateResponsibilityTools(r.ReadTools); err != nil {
			return domain.Fail(domain.Provider, "invalid responsibility tool selection")
		}
		if r.Outcome != "reviewed" || r.FollowUp != nil || r.Triage != nil || r.Decision != "" ||
			len(r.Messages)+len(r.Evidence)+len(r.Questions)+len(r.AnswerIDs) != 0 ||
			r.Description != nil || r.AcceptanceCriteria != nil || r.SafeToRetry || r.Checkpoint != "" ||
			r.MessageRead || r.RequestDecision != "" || r.ResponseRequested != nil || r.Action != nil ||
			r.Recovery != nil || r.PublicReport != nil || r.Preferences != nil {
			return domain.Fail(domain.Provider, "a responsibility tool selection requires reviewed with only a summary and read_tools")
		}
	}
	if r.FollowUp != nil {
		f := r.FollowUp
		if r.Outcome != "reviewed" || r.Decision != "" || r.Triage != nil || (f.TaskID == "") == (f.Draft == nil) {
			return domain.Fail(domain.Provider, "a reviewed responsibility may link one task or propose one draft")
		}
		if f.TaskID != "" && !domain.ValidOperation(f.TaskID) {
			return domain.Fail(domain.Provider, "responsibility follow-up requires a task ID")
		}
		if d := f.Draft; d != nil {
			if domain.CheckText(d.Title, "title", 512, true) != nil || domain.CheckText(d.Description, "description", 65536, true) != nil ||
				domain.CheckText(d.AcceptanceCriteria, "acceptance criteria", 32768, true) != nil {
				return domain.Fail(domain.Provider, "a responsibility draft requires a valid title, description and acceptance criteria")
			}
		}
	}
	if r.Triage != nil {
		if r.Outcome != "reviewed" || !slices.Contains([]string{"accept", "defer", "decline"}, r.Triage.Decision) {
			return domain.Fail(domain.Provider, "task triage requires reviewed and an exact accept/defer/decline choice")
		}
		if r.Triage.Decision == "accept" && strings.TrimSpace(r.Triage.AssigneeID) == "" {
			return domain.Fail(domain.Provider, "accepted task triage requires an assignee")
		}
		if (r.Triage.Decision == "defer" || r.Triage.Decision == "decline") && (r.Triage.AssigneeID != "" || r.Triage.Source != nil) {
			return domain.Fail(domain.Provider, "deferred or declined task triage cannot assign work or bind source")
		}
		if ids := r.Triage.DependsOn; len(ids) != 0 {
			if len(ids) > domain.MaxTaskDependencies || r.Triage.Decision != "defer" || r.Triage.Priority != 0 || r.Triage.Importance != 0 ||
				len(r.Questions) != 0 || r.Description != nil || r.AcceptanceCriteria != nil || r.Decision != "" || r.Preferences != nil {
				return domain.Fail(domain.Provider, "prerequisites require a bounded, standalone defer decision")
			}
			for i, id := range ids {
				if !domain.ValidOperation(id) || slices.Contains(ids[:i], id) {
					return domain.Fail(domain.Provider, "prerequisites must be distinct task IDs")
				}
			}
		}
		if r.Triage.Priority != 0 && !r.Triage.Priority.Valid() {
			return domain.Fail(domain.Provider, "triage priority must be P1 (highest) through P4 (lowest)")
		}
		if r.Triage.Importance != 0 && (r.Triage.Importance < 1 || r.Triage.Importance > 3) {
			return domain.Fail(domain.Provider, "triage importance must be 1-3")
		}
	}
	if r.Preferences != nil {
		if r.Preferences.Provider == "" {
			return domain.Fail(domain.Provider, "an agent-selected preference requires an explicit authenticated provider")
		}
		if err := domain.ValidateProviderModel(r.Preferences.Provider, r.Preferences.Model); err != nil {
			return err
		}
		if err := domain.CheckText(r.Preferences.Reason, "preferred model selection reason", 8192, true); err != nil {
			return err
		}
	}
	if r.PublicReport != nil {
		if err := r.PublicReport.Validate(); err != nil {
			return err
		}
	}
	if r.Recovery != nil {
		if err := r.Recovery.Validate(r.Outcome); err != nil {
			return err
		}
	}
	if r.Action != nil {
		if r.Outcome != "responded" {
			return domain.Fail(domain.Provider, "a conversation action requires a responded planning reply")
		}
		if err := domain.CheckText(r.Action.Instructions, "conversation action instructions", 32768, true); err != nil {
			return err
		}
		for _, field := range []struct {
			text string
			name string
			max  int
		}{
			{r.Action.Title, "public action title", 512},
			{r.Action.Description, "public action description", 65536},
			{r.Action.AcceptanceCriteria, "public action acceptance criteria", 32768},
		} {
			if err := domain.CheckText(field.text, field.name, field.max, r.Action.TaskID == ""); err != nil {
				return err
			}
		}
		if r.Action.WorkspaceRef != "" && !domain.ValidOperation(r.Action.WorkspaceRef) {
			return domain.Fail(domain.Provider, "conversation action workspace must be an existing opaque reference")
		}
		if r.Action.TaskID != "" && !domain.ValidOperation(r.Action.TaskID) {
			return domain.Fail(domain.Provider, "conversation continuation requires an existing task reference")
		}
		if r.Action.EstimatedMinutes < 0 || r.Action.EstimatedMinutes > 1440 {
			return domain.Fail(domain.Provider, "conversation action estimated_minutes must be between 0 and 1440")
		}
	}
	if r.RequestDecision != "" && (r.Outcome != "responded" || !slices.Contains([]string{"accept", "defer", "decline", "answer"}, r.RequestDecision)) {
		return domain.Fail(domain.Provider, "request_decision requires responded and accept/defer/decline/answer")
	}
	if !slices.Contains([]string{"reviewed", "clear", "blocked", "completed", "paused", "failed", "responded", "researched", "reconciled", "support"}, r.Outcome) {
		return domain.Fail(domain.Provider, "provider reply has an unsupported outcome")
	}
	if r.Decision != "" && (r.Outcome != "reviewed" || (r.Decision != "accept" && r.Decision != "rework")) {
		return domain.Fail(domain.Provider, "only a reviewed verification reply may propose accept or rework")
	}
	if err := domain.CheckText(r.Summary, "provider summary", 32768, true); err != nil {
		return err
	}
	if len(r.Messages) > MaxReplyMessages {
		return domain.Fail(domain.Provider, "provider reply exceeds its multi-message budget")
	}
	for _, msg := range r.Messages {
		if err := domain.CheckText(msg, "reply message", 32768, true); err != nil {
			return err
		}
	}
	if len(r.Questions) > 16 || len(r.Evidence) > 64 || len(r.AnswerIDs) > 64 {
		return domain.Fail(domain.Provider, "provider reply exceeds its reference/question budget")
	}
	for _, q := range r.Questions {
		if err := domain.CheckText(q.Body, "question", 8192, true); err != nil {
			return err
		}
		if len(q.RespondentIDs) > 32 {
			return domain.Fail(domain.Provider, "too many requested respondents")
		}
	}
	for _, e := range r.Evidence {
		if err := domain.CheckText(e, "evidence", 8192, true); err != nil {
			return err
		}
	}
	if r.Description != nil {
		if err := domain.CheckText(*r.Description, "refined description", 65536, true); err != nil {
			return err
		}
	}
	if r.AcceptanceCriteria != nil {
		if err := domain.CheckText(*r.AcceptanceCriteria, "refined criteria", 32768, true); err != nil {
			return err
		}
	}
	return domain.CheckText(r.Checkpoint, "opaque checkpoint", maxCheckpointBytes, false)
}

func (inv Invocation) validateReply(r *Reply) error {
	if r.SupportRequest != nil {
		phase, conversation := promptPhaseMeta(inv.Prompt)
		if !inv.AllowSupport || !inv.Coding || inv.Preparation || phase != domain.ExecutionRun || conversation {
			return domain.Fail(domain.Provider, "support is only available during the owning task's execution")
		}
	}
	if r.ReadTools != nil {
		phase, conversation := promptPhaseMeta(inv.Prompt)
		if phase != "responsibility" || inv.Coding || inv.Preparation || conversation {
			return domain.Fail(domain.Provider, "read_tools requires a responsibility text check")
		}
	}
	// A clear preparation review has no execution to resume. Some models put
	// prose in this optional field. Leave the private provider output intact
	// and omit only that unused, oversized value from the worker's reply.
	if inv.Preparation && !inv.Coding && r.Outcome == "clear" && len(r.Checkpoint) > maxCheckpointBytes {
		if err := domain.CheckText(r.Checkpoint, "unused checkpoint", 256<<10, false); err != nil {
			return err
		}
		r.Checkpoint = ""
	}
	return r.Validate()
}

type Health struct {
	Provider          string   `json:"provider"`
	Version           string   `json:"version"`
	Path              string   `json:"path"`
	Authentication    string   `json:"authentication"`
	Models            []string `json:"models"`
	ModelCatalogError string   `json:"model_catalog_error,omitempty"`
}

type Invocation struct {
	TaskID       string
	RunID        string
	ID           string
	Provider     string
	Model        string
	Path         string
	Prompt       string
	Workspace    string
	Coding       bool
	AllowSupport bool
	Preparation  bool
	Timeout      time.Duration
	StallTimeout time.Duration
	MaxTimeout   time.Duration
	OnProgress   func(time.Time)
	OnUsage      func(ObservedUsage)
	Started      func(int) error
}

type Executor interface {
	Check(context.Context, string) (Health, error)
	Invoke(context.Context, Invocation) (Reply, error)
}

type Manager struct {
	Config              config.Worker
	Runner              process.Runner
	MemoryProbe         func(context.Context) (LocalMemory, error)
	LocalReleaseBaseURL string
}

func New(c config.Worker) *Manager { return &Manager{Config: c, Runner: process.Native{}} }

var versionPattern = regexp.MustCompile(`\b([0-9]+\.[0-9]+\.[0-9]+(?:-[a-zA-Z0-9.-]+)?(?:\+[a-zA-Z0-9.-]+)?)\b`)

func (m *Manager) Resolve(name string) (string, error) {
	if !domain.ValidProvider(name) {
		return "", domain.Fail(domain.Invalid, "unsupported provider")
	}
	if override := m.Config.ProviderPaths[name]; override != "" {
		if !filepath.IsAbs(override) {
			return "", domain.Fail(domain.Invalid, "configured provider executable must be absolute")
		}
		return override, nil
	}
	return m.ResolveManaged(name)
}

func (m *Manager) ResolveManaged(name string) (string, error) {
	if !domain.ValidProvider(name) {
		return "", domain.Fail(domain.Invalid, "unsupported provider")
	}
	var installed Installed
	err := config.Read(filepath.Join(m.Config.StateDir, "providers", name, "active.json"), &installed)
	if os.IsNotExist(err) {
		return "", errors.Join(domain.Fail(domain.Prerequisite, "provider is not installed; run provider install or configure an explicit executable"), err)
	}
	if err != nil {
		return "", err
	}
	verified := installed.SignaturesVerified
	if (name == "antigravity" || name == "local") && domain.ValidHash(installed.ArtifactSHA256) && domain.ValidHash(installed.ExecutableSHA256) {
		hash, err := hashProviderExecutable(installed.Path)
		if err != nil {
			return "", err
		}
		verified = hash == installed.ExecutableSHA256
	}
	if installed.Provider != name || !filepath.IsAbs(installed.Path) || !verified {
		return "", domain.Fail(domain.Prerequisite, "managed provider metadata failed validation")
	}
	return installed.Path, nil
}

func (m *Manager) InstalledProviders() []string {
	var installed []string
	for _, name := range domain.ProviderNames() {
		path, err := m.Resolve(name)
		if err != nil || path == "" {
			path, err = m.ResolveManaged(name)
		}
		if err != nil || path == "" {
			continue
		}
		if info, statErr := os.Stat(path); statErr == nil && !info.IsDir() {
			installed = append(installed, name)
		}
	}
	slices.Sort(installed)
	return installed
}

func (m *Manager) Paths() (map[string]string, error) {
	paths := map[string]string{}
	for _, name := range domain.ProviderNames() {
		path, err := m.Resolve(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		paths[name] = path
	}
	return paths, nil
}

func (m *Manager) capture(ctx context.Context, path, dir string, args ...string) ([]byte, error) {
	output, diagnostic := process.NewBuffer(256<<10), process.NewBuffer(32<<10)
	err := m.Runner.Run(ctx, process.Spec{Path: path, Args: args, Dir: dir, Env: process.Environment(), Stdout: output, Stderr: diagnostic})
	data, outputErr := output.Bytes()
	_, diagnosticErr := diagnostic.Bytes()
	return data, errors.Join(err, outputErr, diagnosticErr)
}

// Codex login status can print an API key preview on either stream. Only the
// exit status matters. Drain each stream with the normal probe limits without
// retaining the preview, even in a diagnostic buffer.
type statusOutputBudget int

func (b *statusOutputBudget) Write(p []byte) (int, error) {
	if len(p) > int(*b) {
		*b = -1
	} else {
		*b -= statusOutputBudget(len(p))
	}
	return len(p), nil
}

func (m *Manager) codexLoginStatus(ctx context.Context, path string) error {
	stdout, stderr := statusOutputBudget(256<<10), statusOutputBudget(32<<10)
	err := m.Runner.Run(ctx, process.Spec{Path: path, Args: []string{"login", "status"},
		Env: process.Environment(), Stdout: &stdout, Stderr: &stderr})
	if stdout < 0 || stderr < 0 {
		return errors.Join(err, domain.Fail(domain.Provider, "provider login status exceeded its output limit"))
	}
	return err
}

func (m *Manager) compatibility(ctx context.Context, name, path string) error {
	if name == "antigravity" {
		return m.antigravityCompatibility(ctx, path)
	}
	if name == "local" {
		return m.localCompatibility(ctx, path)
	}
	help, err := m.capture(ctx, path, "", "--help")
	if err != nil {
		return domain.Fail(domain.Prerequisite, "provider help/capability probe failed")
	}
	required := []string{"--available-tools", "--allow-all", "--disable-builtin-mcps", "--no-custom-instructions", "--no-ask-user", "--no-auto-update", "--output-format"}
	if name == "codex" {
		required = []string{"--dangerously-bypass-approvals-and-sandbox", "--ask-for-approval"}
		execHelp, err := m.capture(ctx, path, "", "exec", "--help")
		if err != nil {
			return domain.Fail(domain.Prerequisite, "Codex exec capability probe failed")
		}
		for _, flag := range []string{"--json", "--output-last-message", "--ephemeral", "--sandbox", "--skip-git-repo-check"} {
			if !bytes.Contains(execHelp, []byte(flag)) {
				return domain.Fail(domain.Prerequisite, "Codex is missing a required unattended-output/sandbox capability")
			}
		}
	}
	for _, flag := range required {
		if !bytes.Contains(help, []byte(flag)) {
			return domain.Fail(domain.Prerequisite, "provider is missing a required non-prompting/tool-isolation capability")
		}
	}
	return nil
}

func (m *Manager) Check(ctx context.Context, name string) (Health, error) {
	health := Health{Provider: name, Authentication: "unknown", Models: []string{}}
	path, err := m.Resolve(name)
	if err != nil {
		return health, err
	}
	return m.checkPath(ctx, name, path)
}

func (m *Manager) CheckManaged(ctx context.Context, name string) (Health, error) {
	health := Health{Provider: name, Authentication: "unknown", Models: []string{}}
	path, err := m.ResolveManaged(name)
	if err != nil {
		return health, err
	}
	return m.checkPath(ctx, name, path)
}

func (m *Manager) checkPath(ctx context.Context, name, path string) (Health, error) {
	health := Health{Provider: name, Path: path, Authentication: "unknown", Models: []string{}}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	output, err := m.capture(ctx, path, "", "--version")
	if err != nil {
		return health, domain.Fail(domain.Prerequisite, "provider version probe failed")
	}
	match := versionPattern.FindSubmatch(output)
	if len(match) != 2 {
		return health, domain.Fail(domain.Prerequisite, "provider did not report a supported version")
	}
	health.Version = string(match[1])
	if err := m.compatibility(ctx, name, path); err != nil {
		return health, err
	}
	if name == "local" {
		ready, models, err := m.localReadiness(ctx)
		if err != nil {
			return health, err
		}
		if ready {
			health.Authentication = "authenticated"
			health.Models = models
		}
		return health, nil
	}
	if name == "antigravity" {
		authenticated, models, err := m.antigravityReadiness(ctx, path)
		var cleanup *process.CleanupError
		if err != nil && (!authenticated || ctx.Err() != nil || errors.As(err, &cleanup)) {
			return health, err
		}
		if authenticated {
			health.Authentication = "authenticated"
			if err != nil {
				health.ModelCatalogError = "read-only model catalog unavailable; session model selection will be delegated to the provider"
			} else {
				health.Models = models
			}
		} else {
			health.Authentication = "login-required"
		}
		return health, nil
	}
	if name == "copilot" {
		authenticated, models, err := m.copilotAuthentication(ctx, path)
		var cleanup *process.CleanupError
		if err != nil && (!authenticated || ctx.Err() != nil || errors.As(err, &cleanup)) {
			return health, err
		}
		if authenticated {
			health.Authentication = "authenticated"
			if err != nil {
				health.ModelCatalogError = "read-only model catalog unavailable; session model selection will be delegated to the provider"
			} else {
				health.Models = models
			}
		} else {
			health.Authentication = "login-required"
		}
		return health, nil
	}
	err = m.codexLoginStatus(ctx, path)
	if err == nil {
		health.Authentication = "credentials-present-unverified"
		health.Models, err = m.codexModels(ctx, path)
		var cleanup *process.CleanupError
		if err != nil {
			if ctx.Err() != nil || errors.As(err, &cleanup) {
				return health, err
			}
			health.Models = []string{}
			health.ModelCatalogError = "read-only model catalog unavailable; session model selection will be delegated to the provider"
		}
		return health, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		health.Authentication = "login-required"
		return health, nil
	}
	return health, domain.Fail(domain.Unavailable, "provider authentication status could not be determined")
}

func NativeArguments(name string, arguments []string) ([]string, error) {
	if !domain.ValidProvider(name) {
		return nil, domain.Fail(domain.Invalid, "unsupported provider adapter")
	}
	if name == "antigravity" && len(arguments) != 0 && (arguments[0] == "update" || arguments[0] == "install") {
		return nil, domain.Fail(domain.Prerequisite, "use Foundation provider install/update to preserve exact verified Antigravity CLI activation")
	}
	if name == "local" && len(arguments) != 0 && (arguments[0] == "pull" || arguments[0] == "rm" || arguments[0] == "serve") {
		return nil, domain.Fail(domain.Prerequisite, "use agent-cli local-model init to manage verified local model weights and loopback runtime")
	}
	if name != "copilot" {
		return slices.Clone(arguments), nil
	}
	if len(arguments) != 0 && arguments[0] == "update" {
		return nil, domain.Fail(domain.Prerequisite, "use agent-cli provider update --provider copilot so integrity/signature checks and active-version selection are preserved")
	}
	if slices.Contains(arguments, "--no-auto-update") {
		return slices.Clone(arguments), nil
	}
	return append([]string{"--no-auto-update"}, arguments...), nil
}

func Arguments(name, workspace, output, model string, coding bool) ([]string, error) {
	if !domain.ValidProvider(name) {
		return nil, domain.Fail(domain.Invalid, "unsupported provider adapter")
	}
	if name == "antigravity" {
		return append(antigravityACPArguments(coding), "--agent", antigravityAgent), nil
	}
	if name == "local" {
		return []string{"serve"}, nil
	}
	var args []string
	if name == "codex" {
		if coding {
			args = append(args, "--dangerously-bypass-approvals-and-sandbox")
		} else {
			args = append(args, "--ask-for-approval", "never")
		}
		args = append(args, "exec", "--json", "--ephemeral", "--skip-git-repo-check", "--color", "never")
		if !coding {
			args = append(args, "--sandbox", "read-only")
			for _, feature := range []string{"shell_tool", "unified_exec", "multi_agent", "multi_agent_v2", "apply_patch_freeform", "js_repl", "js_repl_tools_only", "apps", "browser_use", "computer_use", "view_image", "search_tool", "tool_search", "hooks", "plugin_hooks", "plugins"} {
				args = append(args, "-c", "features."+feature+"=false")
			}
			args = append(args, "-c", "project_doc_max_bytes=0", "-c", `web_search="disabled"`)
		} else {
			args = append(args, "-c", "features.multi_agent=false", "-c", "features.hooks=false", "-c", "features.plugin_hooks=false")
		}
		args = append(args, "-c", "mcp_servers={}", "-c", "check_for_update_on_startup=false")
		if model != "" {
			args = append(args, "--model", model)
		}
		return append(args, "--output-last-message", output, "-"), nil
	}
	if coding {
		args = append(args, "--allow-all")
	}
	args = append(args, "--available-tools")
	if coding {
		args = append(args, "bash,list_bash,read_bash,write_bash,stop_bash,view,create,edit,apply_patch,glob,grep,web_fetch")
	}
	args = append(args, "--disable-builtin-mcps", "--no-custom-instructions", "--no-ask-user", "--no-auto-update", "--output-format", "json", "--stream", "off", "--log-level", "none")
	if model != "" {
		args = append(args, "--model", model)
	}
	return args, nil
}

func (m *Manager) copilotSupportsContextFlag(ctx context.Context, path string) bool {
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	help, err := m.capture(probeCtx, path, "", "--help")
	return err == nil && bytes.Contains(help, []byte("--context"))
}

func (m *Manager) Invoke(ctx context.Context, inv Invocation) (reply Reply, err error) {
	if !domain.ValidOperation(inv.ID) || inv.Timeout <= 0 {
		return reply, domain.Fail(domain.Invalid, "invocation needs an ID and timeout")
	}
	if inv.Path == "" {
		return reply, domain.Fail(domain.Prerequisite, "provider executable was not pinned")
	}
	dir := filepath.Join(m.Config.StateDir, "invocations", inv.ID)
	if err := secure.Dir(dir); err != nil {
		return reply, err
	}
	if err := secure.Create(filepath.Join(dir, "prompt.txt"), []byte(inv.Prompt)); err != nil {
		return reply, err
	}
	if inv.Provider == "antigravity" {
		return m.invokeAntigravity(ctx, inv, dir)
	}
	if inv.Provider == "local" {
		return m.invokeLocal(ctx, inv, dir)
	}
	outputFile := filepath.Join(dir, "reply.json")
	if inv.Provider == "codex" {
		if err := secure.Create(outputFile, nil); err != nil {
			return reply, err
		}
	}
	args, err := Arguments(inv.Provider, inv.Workspace, outputFile, inv.Model, inv.Coding)
	if err != nil {
		return reply, err
	}
	if inv.Provider == "copilot" && domain.SupportsCopilotLongContextTier(inv.Model) && m.copilotSupportsContextFlag(ctx, inv.Path) {
		args = append(args, "--context", "long_context")
	}
	cwd := dir
	if inv.Coding {
		if inv.Workspace == "" {
			return reply, domain.Fail(domain.Prerequisite, "coding requires an authorized workspace")
		}
		cwd = inv.Workspace
	}
	// Copilot disables streaming (--stream off) and emits buffered machine events on completion.
	effective := inv
	if inv.Provider == "copilot" {
		effective.StallTimeout = 0
	}
	watchdog := newInvocationWatchdog(ctx, effective, nil)
	defer watchdog.Stop()
	stdout, err := newInvocationOutput(filepath.Join(dir, "stdout.log"), 16<<20)
	if err != nil {
		return reply, err
	}
	stderr, err := newInvocationOutput(filepath.Join(dir, "stderr.log"), 256<<10)
	if err != nil {
		_, closeErr := stdout.finish()
		return reply, errors.Join(err, closeErr)
	}
	environment := invocationEnvironment(m.Config, inv)
	startedAt := time.Now()
	runErr := m.Runner.Run(watchdog.Context(), process.Spec{Path: inv.Path, Args: args, Dir: cwd, Env: environment,
		Stdin: strings.NewReader(inv.Prompt), Stdout: activityWriter{dst: stdout, onObserve: watchdog.ObserveActivity}, Stderr: stderr, Started: inv.Started})
	durationMS := max(0, time.Since(startedAt).Milliseconds())
	runErr = watchdog.WrapError(runErr)
	out, outErr := stdout.finish()
	_, diagErr := stderr.finish()
	emitCLIUsage := func(outputBytes int, requireTelemetry bool) {
		var u ObservedUsage
		var ok bool
		switch inv.Provider {
		case "codex":
			u, ok = extractCodexUsage(out, inv.Model, len(inv.Prompt), outputBytes, durationMS)
		case "copilot":
			u, ok = extractCopilotUsage(out, inv.Model, len(inv.Prompt), outputBytes, durationMS)
		default:
			u = SynthesizeInvocationUsage(inv.Provider, inv.Model, len(inv.Prompt), outputBytes, durationMS)
			ok = outputBytes > 0
		}
		if !ok || (requireTelemetry && !u.HasTelemetry()) {
			return
		}
		reply.ObservedUsage = &u
		if inv.OnUsage != nil {
			inv.OnUsage(u)
		}
	}
	if err := errors.Join(runErr, outErr, diagErr); err != nil {
		if len(bytes.TrimSpace(out)) > 0 {
			emitCLIUsage(0, true)
		}
		if watchdog.Stage() != "" {
			return reply, err
		}
		if ctx.Err() != nil {
			return reply, errors.Join(fmt.Errorf("provider stopped: %w", ctx.Err()), err)
		}
		return reply, WithFailureStage(StageProcessFailed, errors.Join(domain.Fail(domain.Provider, "provider failed; private local evidence retained and side effects require reconciliation"), err))
	}
	response := bytes.TrimSpace(out)
	var persistCanonicalCodex bool
	if inv.Provider == "codex" {
		lastMessage, err := secure.Read(outputFile, 256<<10)
		if err != nil {
			emitCLIUsage(0, true)
			return reply, err
		}
		response, persistCanonicalCodex, err = codexFinalResponse(out, lastMessage, inv.Coding)
		if err != nil {
			emitCLIUsage(len(bytes.TrimSpace(lastMessage)), false)
			return reply, err
		}
	} else if inv.Provider == "copilot" {
		response, err = copilotFinalResponse(out)
		if err != nil {
			emitCLIUsage(0, true)
			return reply, err
		}
	}
	emitCLIUsage(len(response), false)
	if len(response) > 256<<10 {
		return reply, FailProviderStage(StageReplyInvalid, "provider final response exceeds its size limit")
	}
	if err := config.Decode(response, &reply); err != nil {
		return reply, FailProviderStage(StageReplyInvalid, "provider did not return the required structured reply")
	}
	if err := inv.validateReply(&reply); err != nil {
		return reply, WithFailureStage(StageReplyInvalid, err)
	}
	if inv.Provider != "codex" {
		if err := secure.Create(outputFile, response); err != nil {
			return reply, err
		}
	} else if persistCanonicalCodex {
		if err := secure.Write(outputFile, response); err != nil {
			return reply, err
		}
	}
	return reply, nil
}
