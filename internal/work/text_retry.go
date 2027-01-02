package work

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
)

const maxTextAttempts = domain.MaxPlanningAttempts

func textBackoff(failures int) time.Duration {
	return (5 * time.Second) << min(max(failures-1, 0), 5)
}

// Share the same budget across malformed replies and interrupted calls.
// Alternating failure kinds or restarting must not buy another attempt.
func (e *Engine) nextTextAttempt(ctx context.Context, block *TextResponseBlock) error {
	var previous TextResponseBlock
	found, err := e.State.Get(ctx, "text-response:"+block.ActionHash, &previous)
	if err != nil {
		return err
	}
	block.Attempts = 1
	if found {
		if previous.Version != textResponseFormat || previous.ActionHash != block.ActionHash || !domain.ValidOperation(previous.JournalID) {
			return domain.Fail(domain.Prerequisite, "retained text retry does not match the exact source")
		}
		if previous.State == "retry-wait" {
			block.Attempts += previous.Attempts
			block.CreatedAt = previous.CreatedAt
			block.AutoRecoveredBy = previous.AutoRecoveredBy
		} else if previous.State == "blocked" && previous.Failure == "prerequisite" && previous.PriorFailures > 0 {
			block.Attempts += previous.PriorFailures
			block.CreatedAt = previous.CreatedAt
			block.AutoRecoveredBy = previous.AutoRecoveredBy
		}
		if previous.State == "retry-authorized" {
			// A single Founder-authorized review cannot replenish the automatic budget.
			if previous.SingleReview {
				block.Attempts = maxTextAttempts
				block.CreatedAt = previous.CreatedAt
			}
			block.AutoRecoveredBy = previous.AutoRecoveredBy
		}
	}
	return nil
}

func (e *Engine) settleTextFailure(saveCtx, scheduling context.Context, c config.Worker, journal *local.Journal, launch Launch, path string, cause error) error {
	hash := textActionHash(launch)
	stage := provider.ProviderFailureStage(cause)
	block := TextResponseBlock{
		Version: textResponseFormat, ActionHash: hash, JournalID: journal.ID,
		Phase: launch.Phase, Provider: journal.Provider, Model: journal.Model,
		ProviderSignature: e.fullTextProviderSignature(saveCtx, c, launch, journal.Provider, path, journal.ProviderVersion, journal.Model),
		State:             "blocked", CreatedAt: e.Now().UTC().Unix(), Failure: "interrupted", Stage: string(stage), Subject: textSubject(launch),
	}
	if err := e.nextTextAttempt(saveCtx, &block); err != nil {
		return errors.Join(cause, err)
	}
	attempts := block.Attempts
	if launch.Task != nil {
		block.TaskID = launch.Task.ID
	}
	transient := !errors.Is(cause, errRuntimeReset) &&
		(errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) || domain.AsFault(cause).Code == domain.Unavailable)
	if stage == provider.StageReplyInvalid && !errors.Is(cause, errRuntimeReset) {
		block.Failure = "reply-rejected"
		transient = c.Mode == "ai"
	}
	if transient && attempts < maxTextAttempts {
		block.State = "retry-wait"
		block.RetryAt = e.Now().Add(textBackoff(attempts)).Unix()
	}
	journal.State, journal.TextActionHash = "text-failed", hash
	if stage != "" {
		journal.Problem = fmt.Sprintf("tool-disabled planning stopped (%s) before any reply was applied; attempt %d/%d; original private evidence retained", stage, attempts, maxTextAttempts)
	} else {
		journal.Problem = fmt.Sprintf("tool-disabled planning stopped before any reply was applied; attempt %d/%d; original private evidence retained", attempts, maxTextAttempts)
	}
	if err := e.State.SaveTextResponse(saveCtx, *journal, hash, block); err != nil {
		return errors.Join(cause, err)
	}
	e.Log.Warn("tool-disabled planning did not complete", "journal", journal.ID, "attempt", attempts, "retry_at", block.RetryAt, "code", domain.AsFault(cause).Code)
	var helpErr error
	var prerequisiteErr error
	blocker := "work-prerequisite"
	if provider.ValidFailureStage(string(stage)) {
		blocker = string(stage)
	}
	if block.State == "retry-wait" {
		blocker = "retry-wait"
		deferWorkUntil(scheduling, time.Unix(block.RetryAt, 0))
	} else {
		_, helpErr = e.requestPermissionWithDetails(saveCtx, c, launch.Task, "text-response:"+journal.ID, "provider-response", PermissionDetails{
			Phase: launch.Phase, Stage: string(stage), Provider: journal.Provider, Model: journal.Model, Failure: block.Failure,
		})
		e.postRoomTextFailureNotice(saveCtx, launch, *journal, string(stage), false)
	}
	healthErr := e.blockHealth(saveCtx, blocker)
	if !transient {
		prerequisiteErr = e.invocationBlocked(saveCtx, c, *journal, launch, cause)
	}
	return textResponseFenced{errors.Join(domain.Fail(domain.Prerequisite, "this tool-disabled source is retained for bounded retry or explicit recovery; unrelated work may continue"),
		cause, helpErr, healthErr, prerequisiteErr)}
}

func (e *Engine) resolveTextRetry(ctx context.Context, launch Launch) error {
	hash := textActionHash(launch)
	var block TextResponseBlock
	found, err := e.State.Get(ctx, "text-response:"+hash, &block)
	if err != nil || !found {
		return err
	}
	if block.Failure != "interrupted" && block.Failure != "reply-rejected" && block.Failure != "prerequisite" {
		return nil
	}
	if block.Version != textResponseFormat || block.ActionHash != hash || !domain.ValidOperation(block.JournalID) {
		return domain.Fail(domain.Prerequisite, "retained text retry does not match the completed source")
	}
	block.State, block.ResolvedAt, block.RetryAt = "resolved", e.Now().UTC().Unix(), 0
	return e.State.Put(ctx, "text-response:"+hash, block)
}
