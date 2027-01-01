package work

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
)

const updateCheckpointKey = "daemon-updates"
const updateCheckpointVersion = 1

type updateTargets uint8

const (
	updateWork updateTargets = 1 << iota
	updateMode
	updateOperations
	updateAuthentication
	updateSessions
)

const initialUpdateTargets = updateWork | updateMode | updateOperations | updateAuthentication | updateSessions

type updateGeneration struct {
	Requested uint64 `json:"requested"`
	Handled   uint64 `json:"handled"`
}

func (g updateGeneration) pending() bool { return g.Requested != g.Handled }

// Cursor and unhandled generations are one durable write. A controller may only
// acknowledge its captured generation, never an update received during its step.
type updateCheckpoint struct {
	Version        int              `json:"version"`
	AgentID        string           `json:"agent_id"`
	Cursor         string           `json:"cursor"`
	Work           updateGeneration `json:"work"`
	Mode           updateGeneration `json:"mode"`
	Operations     updateGeneration `json:"operations"`
	Authentication updateGeneration `json:"authentication"`
	WorkDueAt      int64            `json:"work_due_at,omitempty"`
}

func (p *updateCheckpoint) request(targets updateTargets) {
	if targets&updateWork != 0 {
		p.Work.Requested++
	}
	if targets&updateMode != 0 {
		p.Mode.Requested++
	}
	if targets&updateOperations != 0 {
		p.Operations.Requested++
	}
	if targets&updateAuthentication != 0 {
		p.Authentication.Requested++
	}
}

func (e *Engine) updateCheckpoint(ctx context.Context, change func(*updateCheckpoint)) (updateCheckpoint, error) {
	e.updateMu.Lock()
	defer e.updateMu.Unlock()
	p := updateCheckpoint{Version: updateCheckpointVersion, AgentID: e.Client.Credential.AgentID}
	found, err := e.State.Get(ctx, updateCheckpointKey, &p)
	if err != nil {
		return p, err
	}
	if p.Version != updateCheckpointVersion || p.AgentID != e.Client.Credential.AgentID ||
		p.Work.Handled > p.Work.Requested || p.Mode.Handled > p.Mode.Requested ||
		p.Operations.Handled > p.Operations.Requested || p.Authentication.Handled > p.Authentication.Requested {
		return p, domain.Fail(domain.Prerequisite, "unsupported or mismatched update checkpoint; preserve local work and cursor")
	}
	previous := p
	if change != nil {
		change(&p)
		if !found || p != previous {
			err = e.State.Put(ctx, updateCheckpointKey, p)
		}
	}
	return p, err
}

func signalUpdate(wake chan<- struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (e *Engine) requestUpdates(ctx context.Context, targets updateTargets, wake chan<- struct{}) error {
	if _, err := e.updateCheckpoint(ctx, func(p *updateCheckpoint) { p.request(targets) }); err != nil {
		return err
	}
	if targets&updateWork != 0 {
		signalUpdate(wake)
	}
	if targets&(updateMode|updateOperations|updateAuthentication) != 0 {
		signalUpdate(e.controlWake)
	}
	return nil
}

func updateRoutes(update domain.Update, actor string) updateTargets {
	switch update.Topic {
	case "agent-operation":
		return updateOperations
	case "agent-mode":
		if update.SourceID == actor {
			return updateWork | updateMode | updateSessions
		}
		return updateWork | updateSessions
	case "message":
		// A service health notice (or its read receipt) still invalidates the
		// UI. Waking both parties' controllers would turn a diagnostic about
		// an idle scan into another scan and another authentication check.
		if domain.IsHealthMessageID(update.SourceID) {
			return 0
		}
		if domain.IsSupervisionMessageID(update.SourceID) || domain.IsSupportMessageID(update.SourceID) {
			return updateWork
		}
		return updateWork | updateAuthentication
	case "session", "assistance":
		return updateWork | updateSessions
	case "project", "agent":
		targets := updateWork | updateSessions
		if update.Topic == "agent" && update.SourceID == actor {
			targets |= updateMode
		}
		return targets
	case "task", "run":
		return updateWork | updateSessions
	case "responsibility", "comment", "worklog", "attention", "note", "repository", "software", "build", "release":
		return updateWork
	default:
		// Unknown future invalidations must not silently strand approved work.
		return initialUpdateTargets
	}
}

func updatePath(cursor string, wait bool) string {
	query := url.Values{"limit": {"100"}}
	if cursor != "" {
		query.Set("since", cursor)
	}
	if wait {
		query.Set("wait", "true")
	}
	return "/v1/updates?" + query.Encode()
}

func staleUpdateCursor(cursor string, err error) bool {
	if cursor == "" || err == nil {
		return false
	}
	fault := domain.AsFault(err)
	return fault.Code == domain.Conflict && fault.Message == "stale update cursor; retained replay begins after this watermark; resnapshot"
}

func (e *Engine) receiveUpdates(ctx context.Context, page domain.Page[domain.Update], initial bool, wake chan<- struct{}, sessions SessionRunner) error {
	if page.NextCursor == "" {
		return domain.Fail(domain.Unavailable, "update reception omitted its durable cursor")
	}
	targets := updateTargets(0)
	if initial {
		targets = initialUpdateTargets
	}
	for _, update := range page.Items {
		targets |= updateRoutes(update, e.Client.Credential.AgentID)
	}
	if _, err := e.updateCheckpoint(ctx, func(p *updateCheckpoint) {
		if p.Cursor != page.NextCursor {
			p.Cursor = page.NextCursor
			p.request(targets)
		} else if initial {
			p.request(initialUpdateTargets)
		}
	}); err != nil {
		return err
	}
	e.setFeedOnline(true)
	for _, update := range page.Items {
		e.invalidateAuthority(update)
		if update.Topic == "message" && (domain.IsSupervisionMessageID(update.SourceID) || domain.IsSupportMessageID(update.SourceID)) {
			e.nextManagementAt.Store(0)
		}
	}
	if targets&updateWork != 0 {
		signalUpdate(wake)
	}
	if targets&(updateMode|updateOperations|updateAuthentication) != 0 {
		signalUpdate(e.controlWake)
	}
	if targets&updateSessions != 0 {
		if manager, ok := sessions.(interface{ Wake() }); ok {
			manager.Wake()
		}
	}
	return nil
}

func (e *Engine) watch(ctx context.Context, wake chan<- struct{}, ready chan<- struct{}, sessions SessionRunner) {
	initial := true
	resync := true
	backoff := time.Second
	var unavailableSince time.Time
	for ctx.Err() == nil {
		checkpoint, err := e.updateCheckpoint(ctx, nil)
		interrupted := false
		if err == nil {
			var page domain.Page[domain.Update]
			page, err = api.Call[domain.Page[domain.Update]](ctx, e.Client, http.MethodGet, updatePath(checkpoint.Cursor, !resync), nil)
			if staleUpdateCursor(checkpoint.Cursor, err) {
				e.setFeedOnline(false)
				if _, err = e.updateCheckpoint(ctx, func(p *updateCheckpoint) { p.Cursor = "" }); err == nil {
					resync = true
					continue
				}
			} else if err != nil {
				interrupted = authorityUnavailable(ctx, err)
			} else {
				err = e.receiveUpdates(ctx, page, resync, wake, sessions)
			}
			resync = false
		}
		if err == nil {
			unavailableSince = time.Time{}
			e.clearProblem(ctx, "watch-problem")
			if initial {
				close(ready)
				initial = false
			}
			backoff = time.Second
			continue
		}
		if interrupted {
			e.setFeedOnline(false)
		} else {
			// Failed checkpoint writes, malformed pages and remote denials
			// remain fatal to every guard, including an executing task.
			e.stopFeed(err)
		}
		resync = true
		if ctx.Err() != nil {
			return
		}
		if domain.AsFault(err).Code == domain.Unavailable {
			now := e.Now()
			if unavailableSince.IsZero() {
				unavailableSince = now
			}
			if !now.Before(unavailableSince.Add(30 * time.Second)) {
				e.recordProblem(ctx, "watch-problem", err)
			}
		} else {
			e.recordProblem(ctx, "watch-problem", err)
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

type workDeadline struct{ at time.Time }
type workDeadlineContext struct{}

func deferWorkUntil(ctx context.Context, at time.Time) {
	if schedule, ok := ctx.Value(workDeadlineContext{}).(*workDeadline); ok && (schedule.at.IsZero() || at.Before(schedule.at)) {
		schedule.at = at
	}
}
