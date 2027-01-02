package work

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/secure"
)

// This gate never applies to coding, a live or unjoined provider, or a
// partially applied decision. Callers must also establish that no write
// could have escaped, or obtain an authoritative rejection.
func unappliedText(j local.Journal, launch Launch) bool {
	return j.State == "reply-prepared" && j.Kind == launch.Phase &&
		!domain.CodingRun(j.Kind) && len(phaseOutcomes(j.Kind)) != 0 &&
		j.Claim == nil && j.Report == nil && j.RunID == "" && j.Token == ""
}

// Mirror server validApproval parent checks for generated occurrences that
// inherit readiness from a recurring template. Only authoritative parent
// eligibility fields affect the result; unrelated comments/revisions do not.
func (e *Engine) inheritedReadiness(ctx context.Context, t domain.Task, project domain.Project) (*domain.Approval, error) {
	if t.Readiness == nil || !t.Readiness.Inherited || t.ParentID == "" {
		return nil, nil
	}
	parent, err := api.Call[domain.Task](ctx, e.Client, http.MethodGet, api.Path("tasks", t.ParentID), nil)
	if err != nil {
		if domain.AsFault(err).Code == domain.NotFound {
			return nil, nil
		}
		return nil, err
	}
	if parent.ArchivedAt != 0 || !parent.Repetitive || parent.Status != domain.Todo ||
		parent.Recurrence == nil || parent.Recurrence.Paused || parent.Recurrence.ReconcileRequired ||
		!parent.Recurrence.InheritReadiness || parent.Readiness == nil || parent.Readiness.Inherited ||
		!currentReadiness(parent, project) {
		return nil, nil
	}
	return parent.Readiness, nil
}

func (e *Engine) requestEligibilityGate(ctx context.Context, launch Launch) (string, error) {
	if launch.Phase != "request" || launch.Message == nil || launch.Message.Request == nil ||
		launch.Message.Request.Action.Kind != "work" || launch.Message.Request.State != "queued" {
		return "", nil
	}
	d, err := api.Call[domain.MessageDiagnostics](ctx, e.Client, http.MethodGet, api.Path("messages", launch.Message.ID, "diagnostics"), nil)
	if err != nil {
		if domain.AsFault(err).Code == domain.NotFound {
			return "", nil
		}
		return "", err
	}
	if d.Stage == "request" {
		return d.Reason + ":" + d.NextAction, nil
	}
	return "", nil
}

// A timestamp bump, re-poll or unrelated worklog cannot release a wait.
// The original decision is never reused on a changed basis.
func (e *Engine) prerequisiteBasis(ctx context.Context, launch Launch) (string, error) {
	t := launch.Task
	if t == nil {
		return "", nil
	}
	var project domain.Project
	if launch.Project != nil {
		project = *launch.Project
	}
	var parentReadiness *domain.Approval
	var requestGate string
	if t.Readiness != nil && t.Readiness.Inherited {
		var err error
		parentReadiness, err = e.inheritedReadiness(ctx, *t, project)
		if err != nil {
			return "", err
		}
		if parentReadiness != nil {
			requestGate, err = e.requestEligibilityGate(ctx, launch)
			if err != nil {
				return "", err
			}
		}
	}
	b, _ := json.Marshal([]any{project.Epoch, project.Archived, t.ID, t.ParentID, t.SpecGeneration, t.AssigneeID, t.Status, t.ArchivedAt,
		t.Readiness, parentReadiness, requestGate, t.Waiting, t.ActiveRun, t.UnsafeRetry, t.RetryApproval, t.DependencyRevision,
		t.PendingDependencies, t.NextAttemptAt, t.NextAttemptAt > e.Now().Unix(), domain.HasOpenQuestions(launch.Discussion)})
	return domain.Hash(string(b)), nil
}

func (e *Engine) prerequisiteHold(ctx context.Context, launch Launch) error {
	if t := launch.Task; t != nil && t.NextAttemptAt > e.Now().Unix() {
		deferWorkUntil(ctx, time.Unix(t.NextAttemptAt, 0))
	}
	return textResponseFenced{domain.Fail(domain.Prerequisite, "waiting for the operation's prerequisites to change")}
}

// The subject is stable across revisions. The action hash is deliberately
// stricter. A new specification retires the old observation without deleting
// its fence or authorizing another attempt against the old specification.
func textSubject(launch Launch) string {
	kind, id, _ := healthAction(launch)
	if launch.Responsibility != nil {
		kind, id = "responsibility", launch.Responsibility.ID
	}
	return domain.Hash(launch.Phase + "/" + kind + "/" + id)
}

func (e *Engine) observeTextSource(ctx context.Context, launch Launch, hash string) error {
	key := "text-subject:" + textSubject(launch)
	var prior string
	found, err := e.State.Get(ctx, key, &prior)
	if err != nil || !found || prior == hash {
		return err
	}
	if !domain.ValidHash(prior) {
		return domain.Fail(domain.Prerequisite, "unexpected stored review reference")
	}
	var block TextResponseBlock
	if _, err := e.State.Get(ctx, "text-response:"+prior, &block); err != nil {
		return err
	}
	if block.State == "blocked" && block.Failure == "prerequisite" {
		basis, err := e.prerequisiteBasis(ctx, launch)
		if err != nil {
			return err
		}
		if block.Basis == basis {
			return e.prerequisiteHold(ctx, launch)
		}
	}
	return e.State.Put(ctx, key, hash)
}

func (e *Engine) waitForPrerequisite(ctx context.Context, j *local.Journal, launch Launch) error {
	basis, err := e.prerequisiteBasis(ctx, launch)
	if err != nil {
		return err
	}
	hash := textActionHash(launch)
	block := TextResponseBlock{
		Version: textResponseFormat, ActionHash: hash, JournalID: j.ID,
		TaskID: launch.Task.ID, Phase: launch.Phase, State: "blocked", Failure: "prerequisite",
		Basis: basis, Subject: textSubject(launch), CreatedAt: e.Now().Unix(), Attempts: 1,
	}
	var previous TextResponseBlock
	found, err := e.State.Get(ctx, "text-response:"+hash, &previous)
	if err != nil {
		return err
	}
	if found && previous.Version == textResponseFormat && previous.ActionHash == hash && domain.ValidOperation(previous.JournalID) {
		switch {
		case previous.State == "retry-wait":
			block.PriorFailures = previous.Attempts
			block.Attempts = max(1, previous.Attempts)
			if previous.CreatedAt > 0 {
				block.CreatedAt = previous.CreatedAt
			}
			block.AutoRecoveredBy = previous.AutoRecoveredBy
		case previous.State == "blocked" && previous.Failure == "prerequisite":
			block.PriorFailures = previous.PriorFailures
			block.Attempts = max(1, previous.Attempts)
			if previous.CreatedAt > 0 {
				block.CreatedAt = previous.CreatedAt
			}
			block.AutoRecoveredBy = previous.AutoRecoveredBy
		}
	}
	j.State, j.TextActionHash = "reply-rejected", block.ActionHash
	j.Problem = "The target was not eligible. Reconsider the request after its prerequisites change."
	if err := e.State.SaveTextResponse(ctx, *j, block.ActionHash, block); err != nil {
		return err
	}
	deferWorkUntil(ctx, e.Now())
	return textResponseFenced{domain.Fail(domain.Prerequisite, j.Problem)}
}

// Publish only bounded, controller-authored observations. Neither the
// invitation to recheck nor the hash grants permission to replay work.
func recoveryItemID(block TextResponseBlock) string {
	return domain.Hash(fmt.Sprintf("recheck/v1/%s/%s/%s/%s/%d/%d", block.JournalID, block.ActionHash, block.State, block.Basis, block.Attempts, block.RetryAt))
}

func (e *Engine) recoveryItems(ctx context.Context) ([]domain.OperationRecovery, error) {
	blocks, err := e.textResponseBlocks(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]domain.OperationRecovery, 0, min(len(blocks), domain.MaxRecoveryItems))
	for _, block := range blocks {
		if block.CreatedAt <= 0 || len(phaseOutcomes(block.Phase)) == 0 || domain.CodingRun(block.Phase) {
			continue
		}
		item := domain.OperationRecovery{
			ID: recoveryItemID(block), Phase: block.Phase, TaskID: block.TaskID, State: block.State,
			BlockedSinceAt: block.CreatedAt, Attempts: max(1, block.Attempts), NextRetryAt: block.RetryAt,
		}
		switch {
		case block.Failure == "prerequisite":
			item.State, item.CanRecheck = "waiting", domain.ValidHash(block.Basis)
			item.Reason = "The task was ineligible for the requested action."
			item.NextAction = "Check assignment, readiness and dependencies. A changed prerequisite permits a fresh review."
		case block.Stage == "provider-reply-invalid" || block.Failure == "reply-rejected":
			item.Reason = "The returned decision did not meet the phase contract."
		default:
			item.Reason = "A planning call stopped before its result could be applied."
		}
		switch item.State {
		case "retry-wait":
			item.CanRecheck = block.RetryAt <= e.Now().Unix() && block.Attempts < maxTextAttempts
			item.NextAction = "The worker will review the current source after backoff, within its remaining budget."
		case "blocked":
			item.NextAction = "Inspect the retained evidence on the worker. Fresh review requires exact local recovery."
		}
		items = append(items, item)
		if len(items) == domain.MaxRecoveryItems {
			break
		}
	}
	return items, nil
}

// Serialize with normal work and local recovery. The only permitted effect
// is waking the ordinary eligibility scan. All prerequisite checks, budgets,
// pauses, mode controls and admission fences still apply on that turn.
func (e *Engine) recheckRecovery(ctx context.Context, id string) (err error) {
	if !domain.ValidHash(id) {
		return domain.Fail(domain.Invalid, "exact recovery observation required")
	}
	c, err := e.currentConfig()
	if err != nil {
		return err
	}
	if c.Mode != "ai" {
		return domain.Fail(domain.Prerequisite, "automation is paused")
	}
	lock, err := secure.Acquire(filepath.Join(c.StateDir, "work.lock"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	items, err := e.recoveryItems(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(items, func(i domain.OperationRecovery) bool { return i.ID == id && i.CanRecheck }) {
		return domain.Fail(domain.Conflict, "the observation changed or cannot be rechecked")
	}
	if err := e.validateRunMode(ctx, false); err != nil {
		return err
	}
	return e.requestUpdates(ctx, updateWork, e.workWake)
}
