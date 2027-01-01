package work

import (
	"context"
	"strconv"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
)

// Older issuers can queue an impossible target. Only the recipient can
// settle it and the server must still see the exact queued revision. Never
// substitute a child, a newer assignment or a second task.
func (e *Engine) deferInvalidRequest(ctx context.Context, m domain.Message, task domain.Task) (bool, error) {
	req := m.Request
	if req == nil || req.State != "queued" || req.Action.Kind != "work" ||
		req.Action.TaskID == "" || req.Action.TaskID != task.ID || m.RecipientID != e.Client.Credential.AgentID {
		return false, nil
	}
	var reason string
	switch {
	case task.Repetitive:
		reason = "The target is a schedule. Send a request for a specific occurrence or a standalone task. The schedule was left intact."
	case task.ArchivedAt != 0 || task.Status.Terminal():
		reason = "The target is closed. Check the recorded result before requesting any remaining work."
	case task.AssigneeID != m.RecipientID || task.SpecGeneration != req.SpecGeneration || task.ProjectID != req.Action.ProjectID:
		reason = "The assignment or specification changed. Review the current task and owner before requesting work again."
	default:
		return false, nil
	}
	c, err := e.currentConfig()
	if err != nil {
		return true, err
	}
	if err := e.validateRunMode(ctx, c.Mode == "manual"); err != nil {
		return true, err
	}
	id := "request." + m.ID + "." + strconv.FormatInt(m.Revision, 10) + ".deferred"
	_, err = commit[domain.Message](ctx, e, "POST", api.Path("messages", m.ID, "request"),
		domain.MessageActionReport{Command: domain.Command{OperationID: id, ExpectedRevision: m.Revision}, State: "deferred", Reason: reason})
	return true, err
}

// A prepared acceptance is only a proposal. The request may have moved
// since its preparation. If it was accepted already, keep exact replay for
// its original acknowledgement. No other actor can resolve this decision.
func (e *Engine) preflightAcceptance(ctx context.Context, j *local.Journal, launch Launch, reply provider.Reply) (bool, error) {
	m, t := launch.Message, launch.Task
	if launch.Phase != "request" || reply.RequestDecision != "accept" || !unappliedText(*j, launch) {
		return false, nil
	}
	if m == nil || m.Request == nil || m.Request.Action.TaskID == "" || t == nil ||
		launch.Project == nil || m.Request.Action.TaskID != t.ID {
		return true, e.rejectTextResponse(ctx, j, launch, domain.Fail(domain.Provider, "execution requests require an existing linked task"))
	}
	ready := currentReadiness(*t, *launch.Project)
	if ready && t.Readiness.Inherited {
		parentReadiness, err := e.inheritedReadiness(ctx, *t, *launch.Project)
		if err != nil {
			return true, err
		}
		ready = parentReadiness != nil
	}
	if !t.Repetitive && t.AssigneeID == e.Client.Credential.AgentID && t.Status == domain.Todo &&
		ready && t.ActiveRun == nil && t.Waiting == nil && len(t.PendingDependencies) == 0 &&
		t.NextAttemptAt <= e.Now().Unix() && (!t.UnsafeRetry || t.RetryApproval != nil) && !domain.HasOpenQuestions(launch.Discussion) {
		return false, nil
	}
	current, err := api.Call[domain.Message](ctx, e.Client, "GET", api.Path("messages", m.ID), nil)
	if err != nil {
		return true, err
	}
	if current.Request == nil || current.Request.State != "queued" || current.Revision != m.Revision ||
		current.RecipientID != e.Client.Credential.AgentID || current.ID != m.ID || current.Request.Action.TaskID != t.ID {
		return false, nil
	}
	if effects, err := e.State.HasJournalWrites(ctx, j.ID, j.ID+".decision"); err != nil || effects {
		return false, err
	}
	// The server never admits execution of the template itself. This
	// remains true for pre-upgrade requests with a rejected .decision.
	if t.Repetitive {
		handled, err := e.deferInvalidRequest(ctx, current, *t)
		if err != nil || !handled {
			return handled, err
		}
		j.State, j.Problem = "stale", "schedule execution request deferred with its exact receipt; original reply retained"
		return true, e.State.SaveJournal(ctx, *j)
	}
	return true, e.waitForPrerequisite(ctx, j, launch)
}

func (e *Engine) reconcileMessageAction(ctx context.Context, message domain.Message) (bool, error) {
	request := message.Request
	if request == nil || request.Action.Kind != "work" || request.Action.TaskID == "" ||
		(request.State != "accepted" && request.State != "executing") {
		return false, nil
	}
	task, err := api.Call[domain.Task](ctx, e.Client, "GET", api.Path("tasks", request.Action.TaskID), nil)
	if err != nil {
		return false, err
	}
	state, reason := "", ""
	switch {
	case task.ArchivedAt != 0 || task.AssigneeID != e.Client.Credential.AgentID || task.SpecGeneration != request.SpecGeneration:
		state, reason = "failed", "The linked task assignment, specification or archive state changed; request execution is not being retried."
	case task.Status != domain.CancelledStatus && task.ResultGeneration > request.ResultGeneration && task.Result != nil &&
		task.Result.SpecGeneration == request.SpecGeneration && task.Result.RunID == task.LastRunID:
		state, reason = "completed", "The linked task produced a new execution result. Independent task verification/acceptance remains separate."
	case task.Status == domain.CancelledStatus || (task.ActiveRun == nil && (task.Status == domain.Paused || task.Waiting != nil)):
		state, reason = "failed", "The linked task stopped or is blocked without a new completed result. Retained checkpoints, retry approvals and independent task authority still apply; no execution is being retried."
	case request.State == "accepted" && task.ActiveRun != nil &&
		(task.ActiveRun.Kind == "" || task.ActiveRun.Kind == domain.ExecutionRun) && !task.ActiveRun.StopRequested:
		state, reason = "executing", "The existing approved task was admitted through its normal fenced execution path."
	default:
		return false, nil
	}
	_, err = commit[domain.Message](ctx, e, "POST", api.Path("messages", message.ID, "request"),
		domain.MessageActionReport{Command: domain.Command{OperationID: "request." + message.ID + "." + strconv.FormatInt(message.Revision, 10) + "." + state, ExpectedRevision: message.Revision}, State: state, Reason: reason})
	return true, err
}
