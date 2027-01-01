package work

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
)

var errAuthorityFeedInterrupted = domain.Fail(domain.Unavailable, "current authority update reception was interrupted")

// Only one claimed coding invocation and its conversation guards share this
// marker. The provider must have started and recorded its PID locally.
type executionAuthority struct {
	run     domain.Run
	started atomic.Bool
}

// Match the claim itself as well as the active run advertised on the task.
// Each coding phase also checks its own authority and generation fields.
func (a *executionAuthority) owns(task, approved domain.Task, actor string) bool {
	run, active := a.run, task.ActiveRun
	return active != nil && !active.StopRequested && task.ArchivedAt == 0 &&
		task.ID == approved.ID && task.ProjectID == approved.ProjectID && task.AssigneeID == approved.AssigneeID &&
		task.CompletionMode == approved.CompletionMode &&
		task.SpecGeneration == approved.SpecGeneration && run.TaskID == task.ID && run.SpecGeneration == task.SpecGeneration &&
		run.ID != "" && run.ID == active.ID && run.Kind == active.Kind && run.AgentID == actor && active.AgentID == actor &&
		active.SpecGeneration == run.SpecGeneration && active.Attempt == run.Attempt
}

type authoritySubscription struct {
	taskID, projectID, messageID, roomID, fileID string
	modeOnly                                     bool
	wake                                         chan struct{}
	cancel                                       context.CancelCauseFunc
	execution                                    *executionAuthority
}

func (s *authoritySubscription) executing() bool {
	return s.execution != nil && s.execution.started.Load()
}

// The message client can time out a single read while its parent is live.
// Neither an expired parent nor a denied or malformed response is an outage.
func authorityUnavailable(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	fault := domain.AsFault(err)
	return fault.Code == domain.Unavailable && fault.Message != "invalid API response" &&
		fault.Message != "invalid or oversized API response" && fault.Message != "unexpected API status"
}

func (s *authoritySubscription) relevant(update domain.Update) bool {
	switch update.Topic {
	case "agent", "agent-mode":
		return true
	case "project":
		return !s.modeOnly && (update.ProjectID == s.projectID || update.SourceID == s.projectID)
	case "task", "run", "comment", "worklog":
		return s.fileID != "" || (!s.modeOnly && (update.TaskID == s.taskID || update.SourceID == s.taskID))
	case "message":
		return s.messageID != "" && update.SourceID == s.messageID
	case "room", "room-message":
		return s.roomID != "" && (update.SourceID == s.roomID || update.SourceID == s.messageID)
	case "session", "assistance":
		return s.fileID != ""
	case "file", "file-grant":
		return s.fileID != "" && update.SourceID == s.fileID
	case "request", "attention", "agent-operation", "note":
		return false
	default:
		return true
	}
}

func (e *Engine) setFeedOnline(online bool) {
	if !online {
		e.stopFeed(errAuthorityFeedInterrupted)
		return
	}
	e.authorityMu.Lock()
	defer e.authorityMu.Unlock()
	if !e.feedOnline {
		// A restart can leave the same cursor and no invalidations. Refresh
		// every surviving authority against the newly connected server.
		e.feedOnline = true
		for subscription := range e.authorities {
			signalUpdate(subscription.wake)
		}
	}
}

func (e *Engine) stopFeed(cause error) {
	e.authorityMu.Lock()
	defer e.authorityMu.Unlock()
	e.feedOnline = false
	for subscription := range e.authorities {
		if cause != errAuthorityFeedInterrupted || !subscription.executing() {
			subscription.cancel(cause)
		}
	}
}

func (e *Engine) invalidateAuthority(update domain.Update) {
	e.authorityMu.Lock()
	defer e.authorityMu.Unlock()
	for subscription := range e.authorities {
		if subscription.relevant(update) {
			signalUpdate(subscription.wake)
		}
	}
}

func waitAuthorityRetry(ctx context.Context, wake <-chan struct{}, backoff *time.Duration) bool {
	timer := time.NewTimer(*backoff)
	defer timer.Stop()
	*backoff = min(*backoff*2, 30*time.Second)
	select {
	case <-ctx.Done():
		return false
	case <-wake:
	case <-timer.C:
	}
	return ctx.Err() == nil
}

// Admission subscribes before validating. Notifications racing validation remain
// buffered. Admission always requires a live feed and successful validation.
func (e *Engine) guardAuthority(ctx context.Context, cancel context.CancelCauseFunc, subscription *authoritySubscription, validate func(context.Context) error) error {
	subscription.wake = make(chan struct{}, 1)
	subscription.cancel = cancel
	e.authorityMu.Lock()
	shared := e.feedRunning
	if shared && !e.feedOnline {
		e.authorityMu.Unlock()
		return domain.Fail(domain.Unavailable, "current authority update reception is unavailable")
	}
	if shared {
		e.authorities[subscription] = struct{}{}
	}
	e.authorityMu.Unlock()
	unsubscribe := func() {
		e.authorityMu.Lock()
		delete(e.authorities, subscription)
		e.authorityMu.Unlock()
	}
	var cursor string
	if !shared {
		// Manual work has no daemon receiver, but must have the same race-free
		// cancellation boundary, not an unguarded or periodically polled run.
		page, err := api.Call[domain.Page[domain.Update]](ctx, e.Client, http.MethodGet, updatePath("", false), nil)
		if err != nil {
			return err
		}
		if page.NextCursor == "" {
			return domain.Fail(domain.Unavailable, "authority subscription omitted its initial cursor")
		}
		cursor = page.NextCursor
	}
	if err := validate(ctx); err != nil {
		unsubscribe()
		return err
	}
	if err := context.Cause(ctx); err != nil {
		unsubscribe()
		return err
	}
	if !shared {
		go func() {
			resync := false
			backoff := time.Second
			for ctx.Err() == nil {
				page, err := api.Call[domain.Page[domain.Update]](ctx, e.Client, http.MethodGet, updatePath(cursor, !resync), nil)
				if err != nil {
					if subscription.executing() && staleUpdateCursor(cursor, err) {
						cursor, resync = "", true
						continue
					}
					if subscription.executing() && authorityUnavailable(ctx, err) {
						if !waitAuthorityRetry(ctx, nil, &backoff) {
							return
						}
						resync = true
						continue
					}
					if ctx.Err() == nil {
						cancel(err)
					}
					return
				}
				if page.NextCursor == "" {
					cancel(domain.Fail(domain.Unavailable, "authority update reception omitted its cursor"))
					return
				}
				cursor = page.NextCursor
				if resync {
					signalUpdate(subscription.wake)
					resync, backoff = false, time.Second
				}
				for _, update := range page.Items {
					if subscription.relevant(update) {
						signalUpdate(subscription.wake)
					}
				}
			}
		}()
	}
	go func() {
		defer unsubscribe()
		for {
			select {
			case <-ctx.Done():
				return
			case <-subscription.wake:
			}
			// A validation read can fail independently of the long-lived feed.
			// Retry the whole snapshot, waking early for an invalidation.
			backoff := time.Second
			for ctx.Err() == nil {
				err := validate(ctx)
				if err == nil {
					break
				}
				if !subscription.executing() || !authorityUnavailable(ctx, err) {
					cancel(err)
					return
				}
				if !waitAuthorityRetry(ctx, subscription.wake, &backoff) {
					return
				}
			}
		}
	}()
	return nil
}

func (e *Engine) validateRunMode(ctx context.Context, manual bool) error {
	return e.validateClaimMode(ctx, manual, 0)
}

func (e *Engine) validateClaimMode(ctx context.Context, manual bool, revision int64) error {
	me, err := api.Call[domain.Agent](ctx, e.Client, http.MethodGet, "/v1/me", nil)
	if err != nil {
		return err
	}
	if me.ID != e.Client.Credential.AgentID || !me.Active || me.Banned || (revision != 0 && revision != me.Revision) || (!manual && me.Mode != "ai") || (manual && !me.Founder && me.Mode != "ai") {
		return domain.Fail(domain.Denied, "current identity or Founder mode authorization changed")
	}
	return nil
}
