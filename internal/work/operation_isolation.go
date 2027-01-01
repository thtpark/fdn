package work

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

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

// A timestamp bump, re-poll or unrelated worklog cannot release a wait.
// The original decision is never reused on a changed basis.
func (e *Engine) prerequisiteBasis(launch Launch) string {
	t := launch.Task
	if t == nil {
		return ""
	}
	var epoch int64
	if launch.Project != nil {
		epoch = launch.Project.Epoch
	}
	b, _ := json.Marshal([]any{epoch, t.ID, t.SpecGeneration, t.AssigneeID, t.Status, t.ArchivedAt,
		t.Readiness, t.Waiting, t.ActiveRun, t.UnsafeRetry, t.RetryApproval, t.DependencyRevision,
		t.PendingDependencies, t.NextAttemptAt, t.NextAttemptAt > e.Now().Unix(), domain.HasOpenQuestions(launch.Discussion)})
	return domain.Hash(string(b))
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
	if block.State == "blocked" && block.Failure == "prerequisite" && block.Basis == e.prerequisiteBasis(launch) {
		return e.prerequisiteHold(ctx, launch)
	}
	return e.State.Put(ctx, key, hash)
}

func (e *Engine) waitForPrerequisite(ctx context.Context, j *local.Journal, launch Launch) error {
	block := TextResponseBlock{
		Version: textResponseFormat, ActionHash: textActionHash(launch), JournalID: j.ID,
		TaskID: launch.Task.ID, Phase: launch.Phase, State: "blocked", Failure: "prerequisite",
		Basis: e.prerequisiteBasis(launch), Subject: textSubject(launch), CreatedAt: e.Now().Unix(), Attempts: 1,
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
		key := fmt.Sprintf("recheck/v1/%s/%s/%s/%s/%d/%d", block.JournalID, block.ActionHash,
			block.State, block.Basis, block.Attempts, block.RetryAt)
		item := domain.OperationRecovery{
			ID: domain.Hash(key), Phase: block.Phase, TaskID: block.TaskID, State: block.State,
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
