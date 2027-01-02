package work

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
	"github.com/thtpark/fdn/internal/releasepolicy"
)

// CodingLimits is a private snapshot of the exact watchdog policy applied
// to this invocation. Prior journals have no recorded limits.
type CodingLimits struct {
	FirstWindowSeconds int `json:"first_window_seconds"`
	StallSeconds       int `json:"stall_seconds"`
	CeilingSeconds     int `json:"ceiling_seconds"`
}

func codingLimits(initial, stall, ceiling time.Duration) *CodingLimits {
	return &CodingLimits{
		FirstWindowSeconds: int(min(initial, stall) / time.Second),
		StallSeconds:       int(stall / time.Second),
		CeilingSeconds:     int(ceiling / time.Second),
	}
}

// Only expose bounded durations and the provider's normalized stage. Raw
// failures can contain private output, executable paths or credentials.
func codingFailureSummary(stage provider.FailureStage, limits CodingLimits) string {
	switch stage {
	case provider.StageTimeoutStreaming:
		return fmt.Sprintf("The provider reached its %ds limit while still active (%s). Inspect saved changes and external effects. Split remaining work into smaller steps or review the workspace time limit before continuing.", limits.CeilingSeconds, stage)
	case provider.StageStalled:
		return fmt.Sprintf("The provider stopped responding (%s). The first response window was %ds and the inactivity limit was %ds. Check retained work and provider health before continuing.", stage, limits.FirstWindowSeconds, limits.StallSeconds)
	case "":
		return "provider failed; private evidence retained; review possible side effects before retry"
	default:
		return fmt.Sprintf("provider failed (%s); private evidence retained; review possible side effects before retry", stage)
	}
}

type ReportReceipt struct {
	TaskID   string `json:"task_id"`
	RunID    string `json:"run_id"`
	Accepted bool   `json:"accepted"`
	Stale    bool   `json:"stale"`
	State    string `json:"state"`
}

func (e *Engine) execute(ctx context.Context, c config.Worker, task domain.Task, launch Launch, manual bool) error {
	launch.Phase = domain.ExecutionRun
	return e.coding(ctx, c, task, launch, manual)
}

func (e *Engine) coding(ctx context.Context, c config.Worker, task domain.Task, launch Launch, manual bool) (err error) {
	if err := dependencyHold(task); err != nil {
		return err
	}
	ctx, launch = actionContext(ctx, launch)
	if !domain.CodingRun(launch.Phase) {
		return domain.Fail(domain.Internal, "coding invocation requires its explicit execution, verification or recovery phase")
	}
	if err := e.phaseHealth(ctx, "preparing", &launch, "", 120, false); err != nil {
		return err
	}
	verification := launch.Phase == domain.VerificationRun
	recovery := launch.Phase == domain.RecoveryRun
	var binding local.Binding
	if verification {
		binding, err = e.projectWorkspace(ctx, c, task.ProjectID)
	} else {
		binding, err = e.State.Workspace(ctx, task.WorkspaceRef)
	}
	if err != nil {
		return e.permissionBlocked(ctx, c, launch, "workspace", err)
	}
	if err := e.resolvePermission(ctx, launch.ActionKey, "workspace"); err != nil {
		return err
	}
	health, model, err := e.selected(ctx, c, launch)
	if err != nil {
		return err
	}
	if err := e.refreshNotes(ctx, &launch); err != nil {
		return err
	}
	if err := e.refreshModelContext(ctx, &launch); err != nil {
		return err
	}
	initialTimeout, stallTimeout, maxTimeout := codingInvocationTimeouts(c, binding, launch)
	launch.CodingLimits = codingLimits(initialTimeout, stallTimeout, maxTimeout)
	// A retained launch may describe an earlier checkout. Only the selected
	// workspace for this invocation may supply product requirements.
	launch.ReleasePolicy, launch.ReleasePolicyUnavailable = nil, false
	j, err := e.newJournal(launch, health, model)
	if err != nil {
		return err
	}
	prompt, err := invocationPrompt(j.Context)
	if err != nil {
		return err
	}
	j.State, j.WorkspaceRef, j.Token = "claim-prepared", binding.Ref, domain.NewToken()
	j.Claim = &domain.ClaimRequest{Command: domain.Command{OperationID: j.ID + ".claim", ExpectedRevision: task.Revision}, SpecGeneration: task.SpecGeneration, TokenHash: domain.Hash(j.Token), Provider: health.Provider, Model: model}
	if verification {
		j.Claim.Kind, j.Claim.ResultGeneration, j.Claim.ProjectEpoch = domain.VerificationRun, task.ResultGeneration, launch.Project.Epoch
	} else if recovery {
		if launch.Recovery == nil || launch.Project == nil {
			return domain.Fail(domain.Internal, "recovery invocation omitted its exact prior run or project")
		}
		j.Claim.Kind, j.Claim.SourceRunID, j.Claim.ProjectEpoch = domain.RecoveryRun, launch.Recovery.SourceRun.ID, launch.Project.Epoch
	}
	if err := e.State.SaveJournal(ctx, j); err != nil {
		return err
	}
	run, err := api.Call[domain.Run](ctx, e.Client, "POST", api.Path("tasks", task.ID, "claim"), j.Claim)
	if err != nil {
		if domain.AsFault(err).Code != domain.Unavailable {
			j.State = "stale"
			j.Problem = "claim was not accepted"
			err = errors.Join(err, e.State.SaveJournal(context.WithoutCancel(ctx), j))
		}
		return err
	}
	j.RunID, j.State = run.ID, "claimed"
	if err := e.State.SaveJournal(ctx, j); err != nil {
		return err
	}
	if _, err := e.State.Workspace(ctx, binding.Ref); err != nil {
		return e.notStarted(ctx, &j, "workspace authorization changed before provider launch")
	}
	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	execution := &executionAuthority{run: run}
	if run.Kind != launch.Phase {
		err = domain.Fail(domain.Conflict, "claim does not match the requested coding phase")
	} else if verification {
		err = e.guardVerification(runCtx, cancel, launch, execution)
	} else {
		err = e.guardTask(runCtx, cancel, task, manual, execution)
	}
	if err != nil {
		return errors.Join(err, e.notStarted(ctx, &j, "current authority could not be validated before provider launch"))
	}
	if err := e.guardConversationAction(runCtx, cancel, launch, execution); err != nil {
		return errors.Join(err, e.notStarted(ctx, &j, "conversation source changed before provider launch"))
	}
	workspace := binding.Path
	source := task.Source
	if verification && task.ResultSource != nil {
		source = task.ResultSource
	}
	if source != nil {
		scope := task.ID + "-" + fmt.Sprint(task.SpecGeneration)
		if verification && task.ResultGeneration > 1 {
			scope = fmt.Sprintf("%s-result-%d", scope, task.ResultGeneration)
		}
		workspace, err = SourceWorkspace(runCtx, e.Client, *source, binding.Path, scope)
		if err != nil {
			return errors.Join(err, e.notStarted(ctx, &j, "source preparation could not be verified; existing files were preserved"))
		}
	}
	prompt = workspacePolicyPrompt(workspace, launch, &j, prompt, domain.MaxPromptBytesForModel(j.Provider, j.Model))
	if err := e.phaseHealth(ctx, "invoking", &launch, j.ID, max(1, launch.CodingLimits.FirstWindowSeconds), true); err != nil {
		return err
	}
	if err := context.Cause(runCtx); err != nil {
		return errors.Join(err, e.notStarted(ctx, &j, "authority changed during provider preparation"))
	}
	j.State = "invoking"
	if err := e.State.SaveJournal(ctx, j); err != nil {
		return err
	}
	go e.guardMode(runCtx, cancel, manual, binding.Ref)
	stopProgress := e.startCodingProgress(runCtx, task, run, launch, j.ID)
	startedInvoke := e.Now()
	var capturedUsage *provider.ObservedUsage
	reply, invokeErr := e.Executor.Invoke(runCtx, provider.Invocation{ID: j.ID, Provider: j.Provider, Path: health.Path, Model: model,
		Prompt: prompt, Workspace: workspace, Coding: true, TaskID: task.ID, RunID: run.ID,
		Timeout: initialTimeout, StallTimeout: stallTimeout, MaxTimeout: maxTimeout,
		OnProgress: func(deadline time.Time) { _ = e.extendInvocationDeadline(runCtx, j.ID, deadline) },
		OnUsage:    func(u provider.ObservedUsage) { copyVal := u; capturedUsage = &copyVal },
		Started: func(pid int) error {
			j.PID = pid
			if err := e.State.SaveJournal(runCtx, j); err != nil {
				return err
			}
			if pid > 0 {
				execution.started.Store(true)
			}
			return context.Cause(runCtx)
		}})
	stopProgress()
	invokeDuration := e.Now().Sub(startedInvoke)
	if invokeErr == nil {
		if validateErr := reply.Validate(); validateErr != nil {
			invokeErr = provider.WithFailureStage(provider.StageReplyInvalid, validateErr)
		} else if reply.ReadTools != nil {
			invokeErr = provider.WithFailureStage(provider.StageReplyInvalid, domain.Fail(domain.Provider, "coding runs cannot select responsibility readers"))
		}
	}
	saveCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer stop()
	e.recordInvocationUsage(saveCtx, j, len(prompt), reply, capturedUsage, invokeErr, runCtx.Err(), invokeDuration)
	if checkCleanup(invokeErr) {
		j.State, j.Problem = "uncertain", "provider process-tree cleanup is unproven; confirm it stopped before recovery"
		saveErr := e.State.SaveJournal(saveCtx, j)
		return errors.Join(invokeErr, saveErr, e.invocationBlocked(saveCtx, c, j, launch, invokeErr))
	}
	if invokeErr != nil {
		outcome := "failed"
		failureCode := domain.Provider
		stage := provider.ProviderFailureStage(invokeErr)
		summary := codingFailureSummary(stage, *launch.CodingLimits)
		if runCtx.Err() != nil {
			stage = ""
			outcome = "stopped"
			summary = "provider stopped by cancellation or a current mode/authority/workspace guard; partial private evidence retained"
			if errors.Is(context.Cause(runCtx), errAuthorityFeedInterrupted) {
				failureCode = domain.Unavailable
				summary = "Foundation authority update channel was interrupted; execution stopped and partial private evidence was retained; review possible side effects before retry"
			}
		}
		j.Report = &domain.ReportRequest{Command: domain.Command{OperationID: j.ID + ".report"}, RunID: j.RunID, Token: j.Token,
			SpecGeneration: j.SpecGeneration, ResultGeneration: verificationResult(j), Outcome: outcome, Summary: summary, Checkpoint: j.ID, SafeToRetry: !verification && !recovery && j.PID == 0}
		// A provider health or help request can consume the remaining save
		// deadline while offline. Retain the exact outcome before making it.
		if err := e.queueReport(saveCtx, &j); err != nil {
			return errors.Join(invokeErr, err)
		}
		helpErr := e.invocationBlocked(saveCtx, c, j, launch, invokeErr)
		if err := e.flushReports(saveCtx); err != nil {
			return errors.Join(err, helpErr)
		}
		if failureCode == domain.Unavailable {
			return errors.Join(domain.Fail(failureCode, summary+"; a fenced report was recorded, not completion"), helpErr)
		}
		return errors.Join(provider.WithFailureStage(stage, domain.Fail(failureCode, "provider failed or stopped; a fenced failure report was recorded, not completion")), helpErr)
	}
	j.Reply, err = json.Marshal(reply)
	if err != nil {
		return err
	}
	j.State = "reply-prepared"
	if err := e.State.SaveJournal(saveCtx, j); err != nil {
		return err
	}
	if err := e.resolvePermission(saveCtx, launch.ActionKey, "provider-permission"); err != nil {
		return err
	}
	return e.finishExecution(saveCtx, &j, launch, reply)
}

// SourceWorkspace resolves after the claim and may differ from the project
// binding. Update the private pre-invocation evidence with the exact context
// sent to the provider, without changing the claim or consulting other roots.
func workspacePolicyPrompt(workspace string, launch Launch, j *local.Journal, original string, budget int) string {
	policy, err := releasepolicy.Load(workspace)
	if err == nil && policy == nil {
		return original
	}
	if err != nil {
		policy = nil // Omit parser diagnostics, paths and unvalidated contents.
	}
	for {
		launch.ReleasePolicy, launch.ReleasePolicyUnavailable = policy, policy == nil
		data, err := json.Marshal(launch)
		if err == nil {
			prompt, err := invocationPrompt(data)
			if err == nil && len(prompt) <= budget {
				j.Context, j.PromptHash = data, domain.Hash(prompt)
				return prompt
			}
		}
		if policy == nil {
			// Even a warning would exceed the budget. The original phase
			// contract still requires checking the actual release target.
			return original
		}
		policy = nil
	}
}

func (e *Engine) rejectCodingReply(saveCtx context.Context, j *local.Journal, inspectionErr error) error {
	summary := "provider returned an invalid coding contract (provider-reply-invalid); private evidence retained"
	if j.Kind == domain.RecoveryRun {
		summary = "Recovery did not establish a native inspection and valid observed outcome; rejected reply retained privately. No execution was retried."
	}
	j.Problem = summary
	j.Report = &domain.ReportRequest{Command: domain.Command{OperationID: j.ID + ".report"}, RunID: j.RunID, Token: j.Token,
		SpecGeneration: j.SpecGeneration, ResultGeneration: verificationResult(*j), Outcome: "failed", Summary: summary, Checkpoint: j.ID}
	if err := e.queueReport(saveCtx, j); err != nil {
		return err
	}
	// Classify a missing receipt by the delivery error, never by the
	// invalid reply that produced this exact failure report.
	if err := e.flushReports(saveCtx); err != nil {
		return err
	}
	return errors.Join(provider.WithFailureStage(provider.StageReplyInvalid, domain.Fail(domain.Provider, "invalid coding result was recorded as failure, not acceptance")), inspectionErr)
}

func validExecutionOutcome(outcome string) bool {
	return outcome == "completed" || outcome == "paused" || outcome == "failed"
}

func (e *Engine) guardTask(ctx context.Context, cancel context.CancelCauseFunc, approved domain.Task, manual bool, execution *executionAuthority) error {
	var readiness domain.Approval
	if approved.Readiness != nil {
		readiness = *approved.Readiness
	}
	run := execution.run
	return e.guardAuthority(ctx, cancel, &authoritySubscription{taskID: approved.ID, projectID: approved.ProjectID, execution: execution}, func(ctx context.Context) error {
		task, err := api.Call[domain.Task](ctx, e.Client, "GET", api.Path("tasks", approved.ID), nil)
		if err != nil {
			return err
		}
		if !execution.owns(task, approved, e.Client.Credential.AgentID) || task.AssigneeID != run.AgentID ||
			task.WorkspaceRef != approved.WorkspaceRef || task.Readiness == nil || *task.Readiness != readiness ||
			readiness.SpecGeneration != run.SpecGeneration || readiness.ProjectEpoch != run.ProjectEpoch {
			return domain.Fail(domain.Conflict, "current task ownership or approval changed")
		}
		var revision int64
		if run.Kind == domain.RecoveryRun {
			if task.Status != domain.Paused || !task.UnsafeRetry || task.Waiting == nil || task.Waiting.Kind != "retry" ||
				task.RecoveryRunID != run.ID || task.LastRunID != run.SourceRunID || run.SourceRunID != approved.LastRunID ||
				task.DiscussionGeneration != run.DiscussionGeneration || task.DiscussionGeneration != approved.DiscussionGeneration ||
				run.AgentRevision == 0 {
				return domain.Fail(domain.Conflict, "recovery authority, source or discussion changed")
			}
			revision = run.AgentRevision
		} else if run.Kind != domain.ExecutionRun || task.Status != domain.Running {
			return domain.Fail(domain.Conflict, "the claimed task is no longer running")
		}
		project, err := api.Call[domain.Project](ctx, e.Client, "GET", api.Path("projects", task.ProjectID), nil)
		if err != nil {
			return err
		}
		if project.ID != approved.ProjectID || project.Archived || project.Epoch != run.ProjectEpoch {
			return domain.Fail(domain.Conflict, "current project authority changed")
		}
		return e.validateClaimMode(ctx, manual, revision)
	})
}

// Use the same contract at first application and after a restart or upgrade.
// The original reply remains private, even when the controller fills a default.
func validCodingReply(kind string, launch Launch, reply provider.Reply) bool {
	if reply.Description != nil || reply.AcceptanceCriteria != nil || reply.Triage != nil ||
		reply.FollowUp != nil || reply.ReadTools != nil || reply.Validate() != nil {
		return false
	}
	allowMessages := launch.ConversationID != "" && (launch.RoomMessage != nil || launch.Message != nil)
	validReply := reply.Decision == "" && reply.RequestDecision == "" && !reply.MessageRead && reply.Action == nil && reply.Recovery == nil &&
		(launch.ConversationID != "" || reply.ResponseRequested == nil) && (allowMessages || len(reply.Messages) == 0) && validExecutionOutcome(reply.Outcome)
	if launch.ConversationID != "" {
		validReply = validReply && reply.PublicReport != nil
	} else {
		validReply = validReply && reply.PublicReport == nil
	}
	if kind == domain.VerificationRun {
		decision := reply.Outcome == "reviewed" && (reply.Decision == "accept" || reply.Decision == "rework") && len(reply.Evidence) > 0
		stopped := (reply.Outcome == "paused" || reply.Outcome == "failed") && reply.Decision == ""
		validReply = (decision || stopped) && validateDelegateQuestion(launch, reply) == nil && len(reply.AnswerIDs) == 0 && len(reply.Messages) == 0 && !reply.SafeToRetry &&
			!reply.MessageRead && reply.RequestDecision == "" && reply.Action == nil && reply.Recovery == nil && reply.ResponseRequested == nil && reply.PublicReport == nil
	} else if kind == domain.RecoveryRun {
		validReply = reply.Decision == "" && reply.RequestDecision == "" && !reply.MessageRead && reply.Action == nil &&
			reply.ResponseRequested == nil && len(reply.Questions) == 0 && len(reply.AnswerIDs) == 0 && len(reply.Messages) == 0 &&
			((reply.Outcome == "reconciled" && reply.SafeToRetry && len(reply.Evidence) != 0) ||
				((reply.Outcome == "paused" || reply.Outcome == "failed") && !reply.SafeToRetry))
	}
	return validReply
}

// A partially applied reply cannot be replaced with a different decision.
// Preserve its exact proposals for reconciliation, including on older workers.
func (e *Engine) rejectUnappliedCoding(ctx context.Context, j *local.Journal, cause error) error {
	if j.State != "reply-prepared" || j.Report != nil || j.RunID == "" {
		return cause
	}
	if wrote, err := e.State.HasJournalWrites(ctx, j.ID, ""); err != nil || wrote {
		return errors.Join(cause, err)
	}
	return e.rejectCodingReply(ctx, j, nil)
}

func (e *Engine) finishExecution(ctx context.Context, j *local.Journal, launch Launch, reply provider.Reply) error {
	if err := e.phaseHealth(ctx, "applying", &launch, j.ID, 30, true); err != nil {
		return err
	}
	if launch.Task == nil {
		return domain.Fail(domain.Internal, "coding invocation omitted its task context")
	}
	if launch.Task.ID != j.TaskID || !domain.CodingRun(j.Kind) || (launch.Phase != "" && launch.Phase != j.Kind) {
		return domain.Fail(domain.Conflict, "retained execution context does not match its claim")
	}
	reply.OmitInvalidPreference()
	if !validCodingReply(j.Kind, launch, reply) {
		return e.rejectUnappliedCoding(ctx, j, domain.Fail(domain.Provider, "invalid retained execution result"))
	}
	// Recovery requires a current online ownership check and a matching
	// local inspection. Leave the durable reply pending through an outage.
	if j.Kind == domain.RecoveryRun {
		if err := e.validateRecoveryResult(ctx, *j, launch, reply); err != nil {
			if ctx.Err() != nil || authorityUnavailable(ctx, err) {
				return err
			}
			return e.rejectCodingReply(ctx, j, err)
		}
	}
	if j.Kind == domain.RecoveryRun {
		j.Report = &domain.ReportRequest{Command: domain.Command{OperationID: j.ID + ".report"}, RunID: j.RunID, Token: j.Token,
			SpecGeneration: j.SpecGeneration, Outcome: reply.Outcome, Summary: reply.Summary, Evidence: reply.Evidence,
			Checkpoint: j.ID, SafeToRetry: reply.SafeToRetry}
		return e.settleExecution(ctx, j, reply.Preferences)
	}
	if j.Kind == domain.VerificationRun {
		outcome := reply.Outcome
		if outcome == "reviewed" {
			outcome = "completed"
		}
		approveRework := reply.Decision == "rework" && launch.ExecutorAgent != nil && launch.Project != nil &&
			domain.EligibleApprover(*launch.ExecutorAgent, *launch.Project, *launch.Task, false)
		j.Report = &domain.ReportRequest{Command: domain.Command{OperationID: j.ID + ".report"}, RunID: j.RunID, Token: j.Token,
			SpecGeneration: j.SpecGeneration, ResultGeneration: verificationResult(*j), Outcome: outcome, Decision: reply.Decision,
			ApproveRework: approveRework, Summary: reply.Summary, Evidence: reply.Evidence, Checkpoint: j.ID}
		if len(reply.Questions) != 0 {
			if err := validateDelegateQuestion(launch, reply); err != nil {
				return err
			}
			j.Report.Waiting = &domain.Waiting{Kind: "direction", Reason: reply.Questions[0].Body}
		}
		// Once queued, this exact report must be replayed even across restarts.
		// Keep the original reply private and pause only this check if the
		// server would require integration that we cannot establish.
		if source := launch.Task.ResultSource; outcome == "completed" && reply.Decision == "accept" &&
			source != nil && source.Ref != "" {
			integrated, err := e.integrationConfirmed(ctx, *source)
			if err != nil && (ctx.Err() != nil || authorityUnavailable(ctx, err)) {
				return err // Recheck from reply-prepared, without rerunning the reviewer.
			}
			if !integrated {
				j.Report.Outcome, j.Report.Decision, j.Report.Evidence = "paused", "", nil
				j.Report.Summary = "Verification paused. The reviewer must confirm the reported commit is integrated into the hosted default branch before acceptance."
			}
		}
		return e.settleExecution(ctx, j, reply.Preferences)
	}
	waiting := (*domain.Waiting)(nil)
	outcome := reply.Outcome
	if len(reply.Questions) != 0 && launch.ConversationID != "" && launch.Message != nil {
		outcome = "paused"
	} else if len(reply.Questions) != 0 {
		var err error
		waiting, err = e.publishQuestions(ctx, j, *launch.Task, reply.Questions)
		if err != nil {
			if domain.AsFault(err).Code == domain.Provider {
				return e.rejectUnappliedCoding(ctx, j, err)
			}
			return err
		}
		outcome = "paused"
	}
	if outcome == "paused" && strings.TrimSpace(reply.Checkpoint) == "" {
		// The durable journal is already the report checkpoint. Missing
		// private resume notes cannot establish that a retry is safe.
		reply.Checkpoint = j.ID
		if waiting == nil {
			reply.SafeToRetry = false
		}
	}
	if err := e.State.Put(ctx, "checkpoint:"+j.TaskID, reply); err != nil {
		return err
	}
	j.Report = &domain.ReportRequest{Command: domain.Command{OperationID: j.ID + ".report"}, RunID: j.RunID, Token: j.Token,
		SpecGeneration: j.SpecGeneration, Outcome: outcome, Summary: reply.Summary, Evidence: reply.Evidence, Checkpoint: j.ID, Waiting: waiting, SafeToRetry: reply.SafeToRetry}
	return e.settleExecution(ctx, j, reply.Preferences)
}

func (e *Engine) settleExecution(ctx context.Context, j *local.Journal, choice *provider.PreferenceChoice) error {
	if err := e.queueReport(ctx, j); err != nil {
		return err
	}
	if err := e.flushReports(ctx); err != nil {
		return err
	}
	e.tryPreferredModel(ctx, j, choice)
	return nil
}

func verificationResult(j local.Journal) int64 {
	if j.Kind == domain.VerificationRun && j.Claim != nil {
		return j.Claim.ResultGeneration
	}
	return 0
}

func (e *Engine) notStarted(ctx context.Context, j *local.Journal, reason string) error {
	j.Report = &domain.ReportRequest{Command: domain.Command{OperationID: j.ID + ".report"}, RunID: j.RunID, Token: j.Token,
		SpecGeneration: j.SpecGeneration, ResultGeneration: verificationResult(*j), Outcome: "failed", Summary: reason + "; provider process was never started", SafeToRetry: j.Kind == domain.ExecutionRun}
	if j.Kind == domain.RecoveryRun {
		if j.PID != 0 || j.State == "invoking" || len(j.Reply) != 0 {
			return domain.Fail(domain.Prerequisite, "an invoked recovery cannot be reported as never started")
		}
		j.Report.Outcome, j.Report.Checkpoint = domain.RecoveryNotStarted, j.ID
		c, err := e.currentConfig()
		if err != nil {
			return err
		}
		deferWorkUntil(ctx, e.Now().Add(time.Duration(c.PollSeconds)*time.Second))
	}
	if err := e.queueReport(ctx, j); err != nil {
		return err
	}
	return e.flushReports(ctx)
}

func (e *Engine) queueReport(ctx context.Context, j *local.Journal) error {
	if j.Report == nil {
		return domain.Fail(domain.Internal, "report proposal is missing")
	}
	if err := e.retainConversationReport(ctx, j); err != nil {
		return err
	}
	if err := e.journalHealth(ctx, *j, "reporting"); err != nil {
		return err
	}
	j.State = "report-prepared"
	if err := e.State.SaveJournal(ctx, *j); err != nil {
		return err
	}
	data, err := json.Marshal(j.Report)
	if err != nil {
		return err
	}
	return e.State.Enqueue(ctx, local.Outbox{OperationID: j.Report.OperationID, Method: http.MethodPost, Path: api.Path("tasks", j.TaskID, "report"), Body: data})
}
