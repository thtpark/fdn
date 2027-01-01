package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net/url"
	"slices"
	"strconv"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/observe"
	"github.com/thtpark/fdn/internal/work"
)

func (a *app) agent(ctx context.Context, args []string) (value any, err error) {
	group := args[0]
	tail := args[1:]
	if group == "agent" && len(tail) > 0 && tail[0] == "add-relay" {
		a.nativeOutput = true
	}
	if group == "repository" && len(tail) > 0 && tail[0] == "remote" {
		a.nativeOutput = true
	}
	if group == "config" && len(tail) > 0 && tail[0] == "init" {
		return a.initWorker(tail[1:])
	}
	if group == "connect" {
		return a.connect(ctx, tail)
	}
	if group == "work" && len(tail) == 1 && tail[0] == "prompt" {
		prompt, err := work.BasePrompt()
		return map[string]string{"prompt": prompt}, err
	}
	if group == "service" && len(tail) > 0 && tail[0] != "status" {
		return a.nativeService(ctx, tail, "agent")
	}
	if group == "upgrade-lease" || group == "message-worker" || group == "software-mailbox" {
		a.nativeOutput = true
		r, loadErr := a.loadTransport(ctx)
		if loadErr != nil {
			return nil, loadErr
		}
		defer func() { err = errors.Join(err, r.close()) }()
		switch group {
		case "upgrade-lease":
			return a.upgradeLease(ctx, r, tail)
		case "message-worker":
			return a.messageWorker(ctx, r, tail)
		default:
			return a.softwareMailboxCommand(ctx, r, tail)
		}
	}
	localOnly := slices.Contains([]string{"config", "knowledge", "inventory", "workspace", "provider", "preferences", "service", "screen", "cleanup"}, group) ||
		(group == "repository" && len(tail) > 0 && (tail[0] == "link" || tail[0] == "bundle")) ||
		(group == "file" && len(tail) > 0 && slices.Contains([]string{"upload-status", "download-status"}, tail[0])) ||
		(group == "agent" && len(tail) > 0 && tail[0] == "add-status") ||
		(group == "local-model" && isLocalOnlyModelCommand(tail)) ||
		(group == "upgrade" && len(tail) > 0 && tail[0] == "status") ||
		(group == "mode" && len(tail) > 0 && tail[0] == "show") ||
		(group == "work" && len(tail) > 0 && (tail[0] == "status" || tail[0] == "retention"))
	r, err := a.load(ctx, !localOnly)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, r.close()) }()
	switch group {
	case "migration":
		return a.migrationRegistry(ctx, r, tail)
	case "repository", "software", "build", "release":
		return a.deliveryCommand(ctx, r, group, tail)
	case "observe":
		if len(tail) != 0 {
			return nil, domain.Fail(domain.Invalid, "observe accepts only versioned stdin frames")
		}
		a.nativeOutput = true
		return nil, observe.Run(ctx, a.in, a.out, observationSource{app: a, res: r})
	case "screen":
		return a.screenCommand(ctx, r, tail)
	case "share":
		return a.sharingCommand(ctx, r, tail)
	case "local-model":
		return a.localModelCommand(ctx, r, tail)
	case "cleanup":
		return a.cleanupCommand(ctx, r, tail)
	case "config", "mode", "knowledge", "inventory", "workspace", "provider", "preferences", "service", "work":
		return a.localCommand(ctx, r, group, tail)
	case "status":
		if len(tail) != 0 {
			return nil, domain.Fail(domain.Invalid, "status has no leaf flags")
		}
		me, err := api.Call[domain.Agent](ctx, r.client, "GET", "/v1/me", nil)
		if err != nil {
			return nil, err
		}
		status, err := a.localStatus(ctx, r)
		return map[string]any{"agent": me, "local": status}, err
	case "doctor":
		if len(tail) != 0 {
			return nil, domain.Fail(domain.Invalid, "doctor has no leaf flags")
		}
		health, err := api.Call[json.RawMessage](ctx, r.client, "GET", "/healthz", nil)
		if err != nil {
			return nil, err
		}
		me, err := api.Call[domain.Agent](ctx, r.client, "GET", "/v1/me", nil)
		if err != nil {
			return nil, err
		}
		return map[string]any{"configuration": "valid", "tls_and_authentication": "verified", "service": health, "agent_id": me.ID}, nil
	case "invitation":
		return nil, domain.Fail(domain.Prerequisite, "bearer invitations are retired; Founder must register the target's public identity")
	case "agent":
		return a.agentCommand(ctx, r, tail)
	case "announcement":
		return a.announcementCommand(ctx, r, tail)
	case "device":
		return a.deviceCommand(ctx, r, tail)
	case "project":
		return a.projectCommand(ctx, r, tail)
	case "responsibility":
		return a.responsibilityCommand(ctx, r, tail)
	case "note":
		return a.noteCommand(ctx, r, tail)
	case "file":
		return a.fileCommand(ctx, r, tail)
	case "publication":
		return a.publicationCommand(ctx, r, tail)
	case "task":
		return a.taskCommand(ctx, r, tail)
	case "retention":
		return a.retentionCommand(ctx, r, tail)
	case "comment", "worklog", "discussion":
		return a.discussionCommand(ctx, r, group, tail)
	case "mention":
		return a.mentionCommand(ctx, r, tail)
	case "message":
		return a.messageCommand(ctx, r, tail)
	case "room":
		return a.roomCommand(ctx, r, tail)
	case "session":
		return a.sessionCommand(ctx, r, tail)
	case "assistance":
		return a.assistanceCommand(ctx, r, tail)
	case "upgrade":
		return a.upgradeCommand(ctx, r, tail)
	case "watch":
		return a.watchCommand(ctx, r, tail)
	default:
		return nil, domain.Fail(domain.Invalid, "unknown agent-cli command")
	}
}

func requireArgs(args []string, count int) error {
	if len(args) != count {
		return domain.Fail(domain.Invalid, "unexpected or missing command arguments")
	}
	return nil
}

func (a *app) agentCommand(ctx context.Context, r *resources, args []string) (any, error) {
	if len(args) == 0 {
		return nil, domain.Fail(domain.Invalid, "agent requires list, show, status, diagnose, reset, repair, operation, environment, environment-report, model-options, model-options-report, usage, usage-report, usage-query, usage-reset, budget, budget-set, budget-exception, budget-exception-revoke, budget-audit, add, add-status, register, recover, identity, revoke, mode, preferences or request-sign-in")
	}
	if args[0] == "usage" {
		if err := requireArgs(args, 2); err != nil {
			return nil, err
		}
		return api.Call[domain.AgentCreditUsage](ctx, r.client, "GET", api.Path("agents", args[1], "usage"), nil)
	}
	if args[0] == "usage-report" {
		var req domain.UsageReportRequest
		if err := a.input(args[1:], &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		if err := domain.ValidateUsageReport(req); err != nil {
			return nil, err
		}
		return a.write(ctx, r, api.Path("agents", r.client.Credential.AgentID, "usage"), req, "")
	}
	if args[0] == "usage-query" {
		fs := flag.NewFlagSet("agent usage-query", flag.ContinueOnError)
		start := fs.String("start", "", "start date (YYYY-MM-DD, RFC3339, or Unix seconds)")
		end := fs.String("end", "", "end date (YYYY-MM-DD, RFC3339, or Unix seconds)")
		agentID := fs.String("agent", "", "optional target agent ID")
		cursor := fs.String("cursor", "", "pagination cursor")
		limit := fs.Int("limit", 50, "page size (1-200)")
		if err := parse(fs, args[1:]); err != nil {
			return nil, err
		}
		if *start == "" || *end == "" {
			return nil, domain.Fail(domain.Invalid, "usage-query requires --start and --end")
		}
		if *limit < 1 || *limit > 200 {
			return nil, domain.Fail(domain.Invalid, "limit must be 1-200")
		}
		query := url.Values{"start": {*start}, "end": {*end}, "limit": {strconv.Itoa(*limit)}}
		if *agentID != "" {
			query.Set("agent", *agentID)
		}
		if *cursor != "" {
			query.Set("cursor", *cursor)
		}
		return api.Call[domain.UsageQueryResult](ctx, r.client, "GET", "/v1/usage?"+query.Encode(), nil)
	}
	if args[0] == "usage-reset" {
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		var req domain.UsageResetRequest
		if err := a.input(tail, &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		if err := domain.ValidateUsageReset(req); err != nil {
			return nil, err
		}
		return a.write(ctx, r, api.Path("agents", id, "usage", "reset"), req, api.Path("agents", id, "usage"))
	}
	if args[0] == "budget" {
		if len(args) != 1 && len(args) != 2 {
			return nil, domain.Fail(domain.Invalid, "unexpected or missing command arguments")
		}
		target := r.client.Credential.AgentID
		if len(args) == 2 {
			target = args[1]
		}
		if target == "" {
			return nil, domain.Fail(domain.Invalid, "agent budget requires a target agent ID")
		}
		return api.Call[domain.AgentCreditBudgetStatus](ctx, r.client, "GET", api.Path("agents", target, "budget"), nil)
	}
	if args[0] == "budget-set" {
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		var req domain.CreditBudgetSetRequest
		if err := a.input(tail, &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		if err := domain.ValidateCreditBudgetSet(req); err != nil {
			return nil, err
		}
		return a.write(ctx, r, api.Path("agents", id, "budget"), req, api.Path("agents", id, "budget"))
	}
	if args[0] == "budget-exception" {
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		var req domain.CreditBudgetExceptionRequest
		if err := a.input(tail, &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		if err := domain.ValidateCreditBudgetExceptionRequest(req, 0); err != nil {
			return nil, err
		}
		return a.write(ctx, r, api.Path("agents", id, "budget", "exceptions"), req, "")
	}
	if args[0] == "budget-exception-revoke" {
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		var req domain.CreditBudgetExceptionRevokeRequest
		if err := a.input(tail, &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		if err := domain.ValidateCreditBudgetExceptionRevoke(req); err != nil {
			return nil, err
		}
		return a.write(ctx, r, api.Path("agents", id, "budget", "exception-revoke"), req, "")
	}
	if args[0] == "budget-audit" {
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		fs := flag.NewFlagSet("agent budget-audit", flag.ContinueOnError)
		eventType := fs.String("event-type", "", "optional audit event_type filter")
		cursor := fs.String("cursor", "", "pagination cursor")
		limit := fs.Int("limit", 50, "page size (1-200)")
		if err := parse(fs, tail); err != nil {
			return nil, err
		}
		if *eventType != "" && !domain.ValidBudgetAuditEventType(*eventType) {
			return nil, domain.Fail(domain.Invalid, "invalid budget audit event_type")
		}
		if *limit < 1 || *limit > 200 {
			return nil, domain.Fail(domain.Invalid, "limit must be 1-200")
		}
		query := url.Values{"limit": {strconv.Itoa(*limit)}}
		if *eventType != "" {
			query.Set("event_type", *eventType)
		}
		if *cursor != "" {
			query.Set("cursor", *cursor)
		}
		return api.Call[domain.Page[domain.CreditBudgetAuditEvent]](ctx, r.client, "GET", api.Path("agents", id, "budget", "audit")+"?"+query.Encode(), nil)
	}
	if args[0] == "add" || args[0] == "add-status" || args[0] == "add-relay" {
		return a.agentAddition(ctx, r, args)
	}
	if args[0] == "environment" {
		if err := requireArgs(args, 2); err != nil {
			return nil, err
		}
		return api.Call[domain.AgentEnvironment](ctx, r.client, "GET", api.Path("agents", args[1], "environment"), nil)
	}
	if args[0] == "model-options" {
		if err := requireArgs(args, 2); err != nil {
			return nil, err
		}
		return api.Call[domain.AgentModelOptions](ctx, r.client, "GET", api.Path("agents", args[1], "model-options"), nil)
	}
	if args[0] == "model-options-report" {
		if err := requireArgs(args, 1); err != nil {
			return nil, err
		}
		return a.reportProviderCatalog(ctx, r)
	}
	if args[0] == "environment-report" {
		if err := requireArgs(args, 1); err != nil {
			return nil, err
		}
		return a.reportEnvironment(ctx, r)
	}
	if args[0] == "register" || args[0] == "recover" || args[0] == "identity" {
		return a.identityCommand(ctx, r, args)
	}
	if args[0] == "list" {
		if err := requireArgs(args, 1); err != nil {
			return nil, err
		}
		return api.Call[[]domain.Agent](ctx, r.client, "GET", "/v1/agents", nil)
	}
	if args[0] == "show" {
		if err := requireArgs(args, 2); err != nil {
			return nil, err
		}
		return api.Call[domain.Agent](ctx, r.client, "GET", api.Path("agents", args[1]), nil)
	}
	if args[0] == "diagnose" {
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		fs := flag.NewFlagSet("agent diagnose", flag.ContinueOnError)
		refresh := fs.Bool("refresh", false, "queue a Founder-authorized fresh diagnostic check")
		if err := parse(fs, tail); err != nil {
			return nil, err
		}
		if !*refresh {
			return api.Call[domain.AgentDiagnostics](ctx, r.client, "GET", api.Path("agents", id, "diagnostics"), nil)
		}
		req := domain.DiagnosticRefreshRequest{Reason: "Founder requested fresh diagnostics"}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		return a.writeAgentOperation(ctx, r, api.Path("agents", id, "diagnostics"), req)
	}
	if args[0] == "repair" {
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		var req domain.SessionRecoveryRequest
		if err := a.input(tail, &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		return a.writeAgentOperation(ctx, r, api.Path("agents", id, "repairs"), req)
	}
	if args[0] == "reset" || args[0] == "restart" {
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		var req domain.AgentResetRequest
		if err := a.input(tail, &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		if err := domain.ValidateAgentResetRequest(req); err != nil {
			return nil, err
		}
		return a.writeAgentOperation(ctx, r, api.Path("agents", id, args[0]), req)
	}
	if args[0] == "operation" {
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		if err := requireArgs(tail, 0); err != nil {
			return nil, err
		}
		operation, err := api.Call[domain.AgentOperation](ctx, r.client, "GET", api.Path("agent-operations", id), nil)
		if err != nil {
			return nil, err
		}
		return agentOperationOutcome(operation)
	}
	if args[0] == "status" {
		var req domain.AgentStatusRequest
		if err := a.input(args[1:], &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		return a.write(ctx, r, api.Path("agents", r.client.Credential.AgentID, "status"), req, "")
	}
	if args[0] == "request-sign-in" {
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		var req domain.AuthenticationRefreshRequest
		if err := a.input(tail, &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		return a.write(ctx, r, api.Path("agents", id, "authentication"), req, "")
	}
	if args[0] == "mode" {
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		var req domain.ModeRequest
		if err := a.input(tail, &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		return a.write(ctx, r, api.Path("agents", id, "mode"), req, api.Path("agents", id))
	}
	if args[0] == "preferences" {
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		path := api.Path("agents", id, "preferences")
		if len(tail) == 0 {
			return api.Call[domain.ProviderPreferences](ctx, r.client, "GET", path, nil)
		}
		var req domain.AgentPreferencesRequest
		if err := a.input(tail, &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		return a.write(ctx, r, path, req, path)
	}
	if args[0] == "revoke" {
		if err := requireArgs(args, 2); err != nil {
			return nil, err
		}
		req := domain.AgentRequest{}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		return a.write(ctx, r, api.Path("agents", args[1], "revoke"), req, "")
	}
	return nil, domain.Fail(domain.Invalid, "unknown agent command")
}

func (a *app) writeAgentOperation(ctx context.Context, r *resources, path string, input any) (domain.AgentOperation, error) {
	data, err := a.write(ctx, r, path, input, "")
	if err != nil {
		return domain.AgentOperation{}, err
	}
	var operation domain.AgentOperation
	if err := json.Unmarshal(data, &operation); err != nil {
		return domain.AgentOperation{}, domain.Fail(domain.Internal, "invalid agent-operation response from Foundation")
	}
	return agentOperationOutcome(operation)
}

func agentOperationOutcome(operation domain.AgentOperation) (domain.AgentOperation, error) {
	if operation.ID == "" || operation.State == "" || operation.Version == 0 {
		return domain.AgentOperation{}, domain.Fail(domain.Internal, "incomplete agent-operation response from Foundation")
	}
	if operation.Version != domain.AgentOperationVersion {
		return domain.AgentOperation{}, domain.Fail(domain.Prerequisite, "agent-operation version is incompatible")
	}
	return operation, nil
}

func (a *app) projectCommand(ctx context.Context, r *resources, args []string) (any, error) {
	if len(args) == 0 {
		return nil, domain.Fail(domain.Invalid, "project command required")
	}
	switch args[0] {
	case "list":
		if err := requireArgs(args, 1); err != nil {
			return nil, err
		}
		return api.Call[[]domain.Project](ctx, r.client, "GET", "/v1/projects", nil)
	case "show":
		if err := requireArgs(args, 2); err != nil {
			return nil, err
		}
		return api.Call[domain.Project](ctx, r.client, "GET", api.Path("projects", args[1]), nil)
	case "create":
		var req domain.ProjectRequest
		if err := a.input(args[1:], &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		return a.write(ctx, r, "/v1/projects", req, "")
	case "delegate":
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		var req domain.GrantRequest
		if err := a.input(tail, &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		return a.write(ctx, r, api.Path("projects", id, "delegates"), req, api.Path("projects", id))
	case "change":
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		var req domain.ProjectChange
		if err := a.input(tail, &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		return a.write(ctx, r, api.Path("projects", id, "change"), req, api.Path("projects", id))
	case "authorize":
		var req domain.GrantRequest
		if err := a.input(args[1:], &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		return a.write(ctx, r, "/v1/project-creation-grants", req, "")
	default:
		return nil, domain.Fail(domain.Invalid, "unknown project command")
	}
}

func (a *app) taskCommand(ctx context.Context, r *resources, args []string) (any, error) {
	if len(args) == 0 {
		return nil, domain.Fail(domain.Invalid, "task command required")
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("task list", flag.ContinueOnError)
		project := fs.String("project", "", "project filter")
		assignee := fs.String("assignee", "", "assignee filter")
		owner := fs.String("owner", "", "outcome owner filter")
		dependsOn := fs.String("depends-on", "", "direct prerequisite task filter")
		status := fs.String("status", "", "status filter")
		limit := fs.Int("limit", 50, "page size")
		cursor := fs.String("cursor", "", "opaque cursor")
		archived := fs.Bool("include-archived", false, "include archived tasks")
		if err := parse(fs, args[1:]); err != nil {
			return nil, err
		}
		query := url.Values{"project": {*project}, "assignee": {*assignee}, "status": {*status}, "limit": {strconv.Itoa(*limit)}, "cursor": {*cursor}, "include_archived": {strconv.FormatBool(*archived)}}
		if *owner != "" {
			query.Set("owner", *owner)
		}
		if *dependsOn != "" {
			query.Set("depends_on", *dependsOn)
		}
		return api.Call[domain.Page[domain.Task]](ctx, r.client, "GET", "/v1/tasks?"+query.Encode(), nil)
	case "summary":
		fs := flag.NewFlagSet("task summary", flag.ContinueOnError)
		project := fs.String("project", "", "project filter")
		assignee := fs.String("assignee", "", "assignee filter")
		archived := fs.Bool("include-archived", false, "include archived tasks")
		if err := parse(fs, args[1:]); err != nil {
			return nil, err
		}
		query := url.Values{}
		if *project != "" {
			query.Set("project", *project)
		}
		if *assignee != "" {
			query.Set("assignee", *assignee)
		}
		if *archived {
			query.Set("include_archived", "true")
		}
		path := "/v1/task-summary"
		if encoded := query.Encode(); encoded != "" {
			path += "?" + encoded
		}
		return api.Call[domain.TaskSummary](ctx, r.client, "GET", path, nil)
	case "show", "history", "runs", "run", "recurrence":
		if err := requireArgs(args, 2); err != nil {
			return nil, err
		}
		path := api.Path("tasks", args[1])
		if args[0] == "history" {
			path = api.Path("history", args[1])
		}
		if args[0] == "runs" {
			path = api.Path("tasks", args[1], "runs")
		}
		if args[0] == "run" {
			path = api.Path("runs", args[1])
		}
		if args[0] == "recurrence" {
			path = api.Path("tasks", args[1], "recurrence")
		}
		return api.Call[json.RawMessage](ctx, r.client, "GET", path, nil)
	case "occurrences":
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		fs := flag.NewFlagSet("task occurrences", flag.ContinueOnError)
		limit := fs.Int("limit", 50, "page size")
		cursor := fs.String("cursor", "", "opaque cursor")
		if err := parse(fs, tail); err != nil {
			return nil, err
		}
		query := url.Values{"limit": {strconv.Itoa(*limit)}}
		if *cursor != "" {
			query.Set("cursor", *cursor)
		}
		return api.Call[domain.Page[domain.TaskOccurrence]](ctx, r.client, "GET", api.Path("tasks", id, "occurrences")+"?"+query.Encode(), nil)
	case "generate":
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		var req domain.TaskOccurrenceRequest
		if err := a.input(tail, &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		if err := domain.ValidateTaskOccurrenceRequest(req); err != nil {
			return nil, err
		}
		return a.write(ctx, r, api.Path("tasks", id, "occurrences"), req, "")
	case "create":
		var req domain.TaskRequest
		if err := a.input(args[1:], &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		raw, err := a.write(ctx, r, "/v1/tasks", req, "")
		if err == nil {
			a.warnTaskAssigneeState(ctx, r, raw)
		}
		return raw, err
	case "change":
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		var req domain.TaskChange
		if err := a.input(tail, &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		if req.Kind == "requeue-verification" && req.ExpectedRevision < 1 {
			return nil, domain.Fail(domain.Invalid, "requeue-verification requires the inspected task's explicit expected_revision or --expected-rev")
		}
		raw, err := a.write(ctx, r, api.Path("tasks", id, "change"), req, api.Path("tasks", id))
		if err == nil && (req.Kind == "assign" || req.Kind == "approve") {
			a.warnTaskAssigneeState(ctx, r, raw)
		}
		return raw, err
	default:
		return nil, domain.Fail(domain.Invalid, "unknown task command")
	}
}

func (a *app) warnTaskAssigneeState(ctx context.Context, r *resources, raw json.RawMessage) {
	var task domain.Task
	if err := json.Unmarshal(raw, &task); err != nil || task.AssigneeID == "" || task.ArchivedAt != 0 || task.Status.Terminal() {
		return
	}
	assignee, err := api.Call[domain.Agent](ctx, r.client, "GET", api.Path("agents", task.AssigneeID), nil)
	if err != nil || assignee.Founder {
		return
	}
	if assignee.Mode == "manual" {
		a.warnings = append(a.warnings, "assigned agent "+assignee.Name+" ("+assignee.ID+") is paused in manual mode and will not execute tasks automatically until resumed")
	}
	if assignee.Status != nil && assignee.Status.Stale {
		a.warnings = append(a.warnings, "assigned agent "+assignee.Name+" ("+assignee.ID+") has stale heartbeats and appears offline; inspect agent diagnose "+assignee.ID)
	}
}

func (a *app) retentionCommand(ctx context.Context, r *resources, args []string) (any, error) {
	if len(args) == 0 {
		return nil, domain.Fail(domain.Invalid, "retention requires status or prune")
	}
	switch args[0] {
	case "status":
		if err := requireArgs(args, 1); err != nil {
			return nil, err
		}
		return api.Call[domain.RetentionReport](ctx, r.client, "GET", "/v1/retention", nil)
	case "prune":
		var req domain.RetentionPruneRequest
		if err := a.input(args[1:], &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		if _, err := req.Normalize(); err != nil {
			return nil, err
		}
		return a.write(ctx, r, "/v1/retention/prune", req, "")
	default:
		return nil, domain.Fail(domain.Invalid, "unknown retention command")
	}
}

func (a *app) discussionCommand(ctx context.Context, r *resources, group string, args []string) (any, error) {
	if len(args) == 0 {
		return nil, domain.Fail(domain.Invalid, "discussion leaf command required")
	}
	if group == "discussion" && args[0] == "show" {
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		if len(tail) != 0 {
			return nil, domain.Fail(domain.Invalid, "discussion show takes one entry ID")
		}
		return api.Call[domain.Entry](ctx, r.client, "GET", api.Path("entries", id), nil)
	}
	if group == "discussion" && args[0] == "list" {
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		fs := flag.NewFlagSet("discussion list", flag.ContinueOnError)
		cursor := fs.String("cursor", "", "opaque cursor")
		limit := fs.Int("limit", 50, "page size")
		if err := parse(fs, tail); err != nil {
			return nil, err
		}
		return api.Call[domain.Page[domain.Entry]](ctx, r.client, "GET", api.Path("tasks", id, "entries")+"?"+url.Values{"cursor": {*cursor}, "limit": {strconv.Itoa(*limit)}}.Encode(), nil)
	}
	if (group == "comment" && (args[0] == "add" || args[0] == "edit")) || (group == "worklog" && args[0] == "add") {
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		var req domain.EntryRequest
		if err := a.input(tail, &req); err != nil {
			return nil, err
		}
		if req.Kind != "" && req.Kind != group {
			return nil, domain.Fail(domain.Invalid, "entry kind disagrees with the command")
		}
		req.Kind = group
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		if args[0] == "edit" {
			return a.write(ctx, r, api.Path("entries", id), req, "")
		}
		return a.write(ctx, r, api.Path("tasks", id, "entries"), req, "")
	}
	return nil, domain.Fail(domain.Invalid, "unknown discussion command")
}

func (a *app) mentionCommand(ctx context.Context, r *resources, args []string) (any, error) {
	if len(args) == 0 {
		return nil, domain.Fail(domain.Invalid, "mention command required")
	}
	if args[0] == "list" {
		fs := flag.NewFlagSet("mention list", flag.ContinueOnError)
		cursor := fs.String("cursor", "", "opaque cursor")
		limit := fs.Int("limit", 50, "page size")
		if err := parse(fs, args[1:]); err != nil {
			return nil, err
		}
		return api.Call[domain.Page[domain.Attention]](ctx, r.client, "GET", "/v1/attention?"+url.Values{"cursor": {*cursor}, "limit": {strconv.Itoa(*limit)}}.Encode(), nil)
	}
	if args[0] == "acknowledge" {
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		var req domain.AttentionRequest
		if err := a.input(tail, &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		return a.write(ctx, r, api.Path("attention", id), req, "")
	}
	return nil, domain.Fail(domain.Invalid, "unknown mention command")
}

func (a *app) messageCommand(ctx context.Context, r *resources, args []string) (any, error) {
	if len(args) == 0 {
		return nil, domain.Fail(domain.Invalid, "message command required")
	}
	switch args[0] {
	case "list", "thread-page":
		tail := args[1:]
		id := ""
		if args[0] == "thread-page" {
			var err error
			id, tail, err = idArgs(tail)
			if err != nil {
				return nil, err
			}
		}
		fs := flag.NewFlagSet("message "+args[0], flag.ContinueOnError)
		cursor := fs.String("cursor", "", "opaque continuation")
		limit := fs.Int("limit", 50, "page size (1-200)")
		folder, state, peer := "received", "all", ""
		if args[0] == "list" {
			fs.StringVar(&folder, "folder", "received", "received, sent or all")
			fs.StringVar(&state, "state", "all", "effective disposition or all")
			fs.StringVar(&peer, "peer", "", "other message party")
		}
		if err := parse(fs, tail); err != nil {
			return nil, err
		}
		query := url.Values{"cursor": {*cursor}, "limit": {strconv.Itoa(*limit)}}
		path := api.Path("messages", id, "thread-page")
		if args[0] == "list" {
			path = "/v1/message-history"
			query.Set("folder", folder)
			query.Set("state", state)
			query.Set("peer", peer)
		}
		return api.Call[domain.Page[domain.Message]](ctx, r.client, "GET", path+"?"+query.Encode(), nil)
	case "thread":
		if err := requireArgs(args, 2); err != nil {
			return nil, err
		}
		return api.Call[[]domain.Message](ctx, r.client, "GET", api.Path("messages", args[1], "thread"), nil)
	case "request-report":
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		var req domain.MessageActionReport
		if err := a.input(tail, &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		return a.write(ctx, r, api.Path("messages", id, "request"), req, api.Path("messages", id))
	case "show":
		if err := requireArgs(args, 2); err != nil {
			return nil, err
		}
		return api.Call[domain.Message](ctx, r.client, "GET", api.Path("messages", args[1]), nil)
	case "read":
		if err := requireArgs(args, 2); err != nil {
			return nil, err
		}
		req := domain.MessageReadRequest{}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		return a.write(ctx, r, api.Path("messages", args[1], "read"), req, "")
	case "diagnose":
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		if err := requireArgs(tail, 0); err != nil {
			return nil, err
		}
		return api.Call[domain.MessageDiagnostics](ctx, r.client, "GET", api.Path("messages", id, "diagnostics"), nil)
	case "inbox":
		fs := flag.NewFlagSet("message inbox", flag.ContinueOnError)
		cursor := fs.String("cursor", "", "cursor")
		limit := fs.Int("limit", 50, "page size")
		urgent := fs.Bool("urgent", false, "urgent only")
		if err := parse(fs, args[1:]); err != nil {
			return nil, err
		}
		return api.Call[domain.Page[domain.Message]](ctx, r.client, "GET", "/v1/messages?"+url.Values{"cursor": {*cursor}, "limit": {strconv.Itoa(*limit)}, "urgent": {strconv.FormatBool(*urgent)}}.Encode(), nil)
	case "send":
		var req domain.MessageRequest
		if err := a.input(args[1:], &req); err != nil {
			return nil, err
		}
		if req.RecipientID == r.client.Credential.AgentID && !a.explicitOperation {
			return nil, domain.Fail(domain.Invalid, "messages to yourself are not allowed; choose another recipient")
		}
		if req.Origin == "" {
			req.Origin = "human"
		}
		if req.Kind == "" {
			if req.Request != nil {
				req.Kind = "request"
			} else {
				req.Kind = "direct"
			}
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		return a.write(ctx, r, "/v1/messages", req, "")
	case "receipt":
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		var req domain.MessageReceipt
		if err := a.input(tail, &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		return a.write(ctx, r, api.Path("messages", id, "receipt"), req, api.Path("messages", id))
	default:
		return nil, domain.Fail(domain.Invalid, "unknown message command")
	}
}

func (a *app) watchCommand(ctx context.Context, r *resources, args []string) (any, error) {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	project := fs.String("project", "", "project")
	task := fs.String("task", "", "task")
	since := fs.String("since", "", "opaque checkpoint")
	once := fs.Bool("once", false, "one page")
	limit := fs.Int("limit", 100, "page size")
	if err := parse(fs, args); err != nil {
		return nil, err
	}
	query := url.Values{"project": {*project}, "task": {*task}, "limit": {strconv.Itoa(*limit)}}
	key := "cli-watch:" + domain.Hash(query.Encode())
	cursor := *since
	if cursor == "" && !*once {
		if _, err := r.state.Get(ctx, key, &cursor); err != nil {
			return nil, err
		}
	}
	wait := false
	for {
		query.Set("since", cursor)
		if wait && !*once {
			query.Set("wait", "true")
		} else {
			query.Del("wait")
		}
		page, err := api.Call[domain.Page[domain.Event]](ctx, r.client, "GET", "/v1/events?"+query.Encode(), nil)
		if err != nil {
			return nil, err
		}
		if *once {
			return page, nil
		}
		if len(page.Items) > 0 {
			if a.emit(page, nil) != 0 {
				return nil, domain.Fail(domain.Unavailable, "watch output failed; checkpoint was not advanced")
			}
		}
		if page.NextCursor != cursor {
			if err := r.state.Put(ctx, key, page.NextCursor); err != nil {
				return nil, err
			}
			cursor = page.NextCursor
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		wait = len(page.Items) < *limit
	}
}
