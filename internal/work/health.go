package work

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
)

const workerHealthKey = "worker-health"

var healthComponents = []struct{ key, name string }{
	{"configuration-problem", "configuration"},
	{"mode-control-problem", "mode-control"},
	{"provider-update-problem", "provider-update"},
	{"last-problem", "controller"},
	{"watch-problem", "watch"},
	{"heartbeat-problem", "heartbeat"},
	{"connection-problem", "connection"},
	{"session-problem", "session"},
	{"agent-control-problem", "control"},
	{"environment-problem", "environment"},
}

var healthVersionPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.+_-]{0,127}$`)
var healthModelPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/+-]{0,255}$`)

type workerHealthState struct {
	Health      domain.WorkerHealth    `json:"health"`
	StepBlocker string                 `json:"step_blocker,omitempty"`
	LastStatus  domain.ActivitySummary `json:"last_status,omitempty"`
}

// The work slot serializes phase writers; watch diagnostics use separate keys.
var healthProblemMu sync.Mutex

func newWorkerHealth(c config.Worker) domain.WorkerHealth {
	return domain.WorkerHealth{Version: domain.WorkerHealthVersion, Mode: c.Mode, Provider: c.Provider, PreferredProvider: c.Provider,
		Authentication: "unknown", Phase: "unknown", Problems: []domain.HealthProblem{}}
}

func (e *Engine) defaultHealth() domain.WorkerHealth {
	e.configMu.RLock()
	defer e.configMu.RUnlock()
	return newWorkerHealth(e.Config)
}

// Dynamic fences may appear and recover between safety ticks without a stored
// phase transition. Record the last meaningful activity delivered to the
// server; transient polls (such as "checking") have empty summaries and leave
// the server's published status unchanged.
func (e *Engine) observeProjectedActivity(health *domain.WorkerHealth) bool {
	if health == nil {
		return false
	}
	activity := domain.SummarizeActivity(*health)
	if activity.Text == "" {
		return false
	}
	e.projectionMu.Lock()
	defer e.projectionMu.Unlock()
	changed := e.projection != activity
	e.projection = activity
	return changed
}

// projectedActivityTransition compares the current projected activity against
// the last meaningful activity accepted by the server without advancing the
// delivered marker before a heartbeat succeeds.
func (e *Engine) projectedActivityTransition(health *domain.WorkerHealth) (changed, urgent bool) {
	if health == nil {
		return false, false
	}
	activity := domain.SummarizeActivity(*health)
	if activity.Text == "" {
		return false, false
	}
	e.projectionMu.Lock()
	published := e.projection
	e.projectionMu.Unlock()
	if published == activity {
		return false, false
	}
	return true, domain.ImportantStatusChange(published, activity)
}

func (e *Engine) changeHealth(ctx context.Context, change func(*workerHealthState)) error {
	state := workerHealthState{Health: e.defaultHealth()}
	if found, err := e.State.Get(ctx, workerHealthKey, &state); err != nil {
		return err
	} else if found && state.Health.Version != domain.WorkerHealthVersion {
		return domain.Fail(domain.Prerequisite, "unsupported worker health format; use matching software without resetting retained state")
	}
	change(&state)
	state.Health.Version = domain.WorkerHealthVersion
	state.Health.Sequence++
	state.Health.ObservedAt = e.Now().UTC().Unix()
	meaningful := domain.SummarizeActivity(state.Health)
	urgent := domain.ImportantStatusChange(state.LastStatus, meaningful)
	changed := meaningful.Text != "" && state.LastStatus != meaningful
	if meaningful.Text != "" {
		e.projectionMu.Lock()
		published := e.projection
		e.projectionMu.Unlock()
		if published.Text != "" && published != meaningful {
			changed = true
			if domain.ImportantStatusChange(published, meaningful) {
				urgent = true
			}
		}
		state.LastStatus = meaningful
	}
	if err := e.State.Put(ctx, workerHealthKey, state); err != nil {
		return err
	}
	if urgent {
		signalUpdate(e.statusWake)
	} else if changed {
		signalUpdate(e.healthWake)
	}
	return nil
}

func (e *Engine) beginHealth(ctx context.Context, c config.Worker) error {
	return e.changeHealth(ctx, func(state *workerHealthState) {
		h := &state.Health
		now := e.Now().UTC().Unix()
		h.Mode, h.PreferredProvider, h.Phase, h.PhaseStartedAt = c.Mode, c.Provider, "checking", now
		h.StepStartedAt, h.StepFinishedAt, h.DeadlineAt = now, 0, now+120
		h.ActionKind, h.ActionID, h.TaskID, h.JournalID = "", "", "", ""
		state.StepBlocker = ""
	})
}

func healthAction(launch Launch) (kind, id, taskID string) {
	if launch.Task != nil {
		taskID = launch.Task.ID
	}
	switch {
	case launch.RoomMessage != nil:
		return "message", launch.RoomMessage.ID, taskID
	case launch.Message != nil:
		return "message", launch.Message.ID, taskID
	case launch.Attention != nil:
		return "attention", launch.Attention.EntryID, taskID
	case launch.Task != nil:
		return "task", taskID, taskID
	case launch.Phase == "onboarding":
		return "onboarding", "", ""
	case launch.Phase == "research":
		return "research", "", ""
	default:
		return "", "", ""
	}
}

func concreteStepBlocker(blocker string) bool {
	if provider.ValidFailureStage(blocker) {
		return true
	}
	return slices.Contains([]string{
		"provider-unavailable",
		"provider-permission",
		"provider-model-unavailable",
		"authentication-required",
		"authentication-unknown",
		"workspace-permission",
		"session-fence",
		"invocation-uncertain",
		"unreconciled-claim",
		"retry-wait",
		"maintenance",
		"identity-unavailable",
		"transport-unavailable",
	}, blocker)
}

func (e *Engine) phaseHealth(ctx context.Context, phase string, launch *Launch, journalID string, timeout int, progress bool) error {
	err := e.changeHealth(ctx, func(state *workerHealthState) {
		h := &state.Health
		now := e.Now().UTC().Unix()
		h.Phase, h.PhaseStartedAt, h.DeadlineAt = phase, now, 0
		if timeout > 0 {
			h.DeadlineAt = now + int64(timeout)
		}
		if launch != nil && (progress || !concreteStepBlocker(state.StepBlocker)) {
			h.ActionKind, h.ActionID, h.TaskID = healthAction(*launch)
			if progress || h.Blocker == "" || h.Activity == "" {
				h.Activity = launch.Phase
			}
		}
		if journalID != "" && (progress || !concreteStepBlocker(state.StepBlocker)) {
			h.JournalID = journalID
		}
		if progress {
			h.LastProgressAt = now
			h.Blocker, h.BlockedSinceAt, state.StepBlocker = "", 0, ""
		}
	})
	if err == nil && progress {
		e.clearProblem(ctx, "last-problem")
	}
	return err
}

func (e *Engine) extendInvocationDeadline(ctx context.Context, journalID string, deadline time.Time) error {
	if journalID == "" || deadline.IsZero() {
		return nil
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return e.changeHealth(saveCtx, func(state *workerHealthState) {
		h := &state.Health
		if h.Phase != "invoking" || h.JournalID != journalID {
			return
		}
		now := e.Now().UTC().Unix()
		h.LastProgressAt = now
		if dl := deadline.UTC().Unix(); dl > h.DeadlineAt {
			h.DeadlineAt = dl
		}
	})
}

func (e *Engine) blockHealth(ctx context.Context, blocker string) error {
	return e.changeHealth(ctx, func(state *workerHealthState) {
		if (blocker == "work-prerequisite" || blocker == "approval-required") && concreteStepBlocker(state.StepBlocker) {
			return
		}
		h := &state.Health
		if h.Blocker != blocker || h.BlockedSinceAt == 0 {
			h.BlockedSinceAt = e.Now().UTC().Unix()
		}
		h.Blocker, state.StepBlocker = blocker, blocker
	})
}

func (e *Engine) waitingActivity(ctx context.Context, activity string) error {
	return e.changeHealth(ctx, func(state *workerHealthState) {
		if concreteStepBlocker(state.StepBlocker) {
			return
		}
		h := &state.Health
		h.Activity = activity
		if h.Blocker != "work-prerequisite" || h.BlockedSinceAt == 0 {
			h.BlockedSinceAt = e.Now().UTC().Unix()
		}
		h.Blocker, state.StepBlocker = "work-prerequisite", "work-prerequisite"
	})
}

func (e *Engine) providerHealth(ctx context.Context, name, model string, observation provider.Health, checkErr error) error {
	return e.changeHealth(ctx, func(state *workerHealthState) {
		h := &state.Health
		h.Provider, h.ProviderVersion, h.Model = name, "", ""
		if healthModelPattern.MatchString(model) {
			h.Model = model
		}
		if healthVersionPattern.MatchString(observation.Version) {
			h.ProviderVersion = observation.Version
		}
		h.Authentication, h.AuthenticationObservedAt = "unknown", e.Now().UTC().Unix()
		if checkErr == nil && slices.Contains([]string{"authenticated", "credentials-present-unverified", "login-required", "credentials-rejected", "unknown"}, observation.Authentication) {
			h.Authentication = observation.Authentication
		}
		if checkErr == nil && (h.Authentication == "authenticated" || h.Authentication == "credentials-present-unverified") &&
			(h.Blocker == "authentication-required" || h.Blocker == "authentication-unknown") {
			h.Blocker, h.BlockedSinceAt, state.StepBlocker = "", 0, ""
		}
	})
}

func (e *Engine) finishHealth(ctx context.Context, status Status, stepErr error) error {
	return e.changeHealth(ctx, func(state *workerHealthState) {
		h := &state.Health
		now := e.Now().UTC().Unix()
		h.Mode, h.StepFinishedAt, h.DeadlineAt = status.Mode, now, 0
		blocker := state.StepBlocker
		switch {
		case stepErr != nil:
			if blocker == "" {
				if stage := provider.ProviderFailureStage(stepErr); stage != "" {
					blocker = string(stage)
				} else {
					blocker = "controller-error"
					if domain.AsFault(stepErr).Code == domain.Unavailable {
						blocker = "transport-unavailable"
					} else if domain.AsFault(stepErr).Code == domain.Prerequisite || domain.AsFault(stepErr).Code == domain.Denied || domain.AsFault(stepErr).Code == domain.Conflict {
						blocker = "work-prerequisite"
					}
				}
			}
			h.Phase = "blocked"
		case status.State == "manual" || status.Mode == "manual":
			h.Phase, h.Activity, blocker = "paused", "paused", "founder-paused"
		case status.State == "session-pending":
			h.Phase, h.Activity, blocker = "session", "session", "session-active"
		// The local status lists each task that could not run. A clean scan
		// with only task holds leaves the worker available. Drop the last
		// inspected task's references instead of attributing all waits to it.
		case status.State == "blocked" && blocker == "" && len(status.Blockers) > 0 &&
			!slices.ContainsFunc(status.Blockers, func(b Blocker) bool { return b.TaskID == "" }):
			h.Phase, h.Activity, blocker = "idle", "task-readiness", ""
		case status.State == "blocked" || (status.State == "idle" && concreteStepBlocker(blocker)):
			h.Phase = "blocked"
			if blocker == "" {
				blocker = "work-prerequisite"
			}
		default:
			h.Phase, h.Activity, blocker = "idle", "idle", ""
		}
		if h.Phase != "blocked" && h.Phase != "session" {
			h.ActionKind, h.ActionID, h.TaskID, h.JournalID = "", "", "", ""
		}
		if h.Blocker != blocker || h.BlockedSinceAt == 0 {
			h.BlockedSinceAt = now
		}
		h.Blocker, state.StepBlocker = blocker, blocker
		if blocker == "" {
			h.BlockedSinceAt = 0
		}
		h.PhaseStartedAt = now
	})
}

func (e *Engine) completedHealth(ctx context.Context) error {
	return e.changeHealth(ctx, func(state *workerHealthState) {
		h := &state.Health
		h.LastProgressAt, h.LastActionAt = e.Now().UTC().Unix(), e.Now().UTC().Unix()
		h.LastActionKind, h.LastActionID = h.ActionKind, h.ActionID
		h.Blocker, h.BlockedSinceAt, state.StepBlocker = "", 0, ""
	})
}

func healthComponent(key string) string {
	for _, component := range healthComponents {
		if component.key == key {
			return component.name
		}
	}
	return ""
}

func (e *Engine) observeProblem(ctx context.Context, key string, cause error) error {
	component := healthComponent(key)
	if component == "" {
		return nil
	}
	healthProblemMu.Lock()
	defer healthProblemMu.Unlock()
	var problem domain.HealthProblem
	if _, err := e.State.Get(ctx, "health-problem:"+component, &problem); err != nil {
		return err
	}
	now := e.Now().UTC().Unix()
	if cause == nil {
		if problem.Component == "" || problem.ResolvedAt != 0 {
			return nil
		}
		problem.ResolvedAt = now
	} else {
		code := domain.AsFault(cause).Code
		if problem.Component == "" || problem.ResolvedAt != 0 || problem.Code != code {
			problem.FirstSeenAt = now
		}
		problem.Component, problem.Code, problem.LastSeenAt, problem.ResolvedAt = component, code, now, 0
	}
	return e.State.Put(ctx, "health-problem:"+component, problem)
}

func (e *Engine) clearProblem(ctx context.Context, key string) {
	if err := e.observeProblem(ctx, key, nil); err != nil {
		e.Log.Error("cannot resolve worker diagnostic", "component", healthComponent(key), "code", domain.AsFault(err).Code)
	}
}

func (e *Engine) health(ctx context.Context) (*domain.WorkerHealth, error) {
	keys := []string{workerHealthKey, "session-fence"}
	for _, component := range healthComponents {
		keys = append(keys, "health-problem:"+component.name)
	}
	snapshot, err := e.State.WorkSnapshot(ctx, keys)
	if err != nil {
		return nil, err
	}
	state := workerHealthState{Health: e.defaultHealth()}
	data, found := snapshot.Values[workerHealthKey]
	if found {
		if err := json.Unmarshal(data, &state); err != nil {
			return nil, err
		}
		if state.Health.Version != domain.WorkerHealthVersion {
			return nil, domain.Fail(domain.Prerequisite, "unsupported worker health format; use matching software without resetting retained state")
		}
	}
	h := state.Health
	h.Problems = []domain.HealthProblem{}
	for _, component := range healthComponents {
		if data, ok := snapshot.Values["health-problem:"+component.name]; ok {
			var problem domain.HealthProblem
			if err := json.Unmarshal(data, &problem); err != nil {
				return nil, err
			}
			h.Problems = append(h.Problems, problem)
		}
	}
	h.PendingReports = snapshot.PendingReports
	for _, j := range snapshot.Journals {
		if j.State == "uncertain" || (j.State == "invoking" && (!found || h.JournalID != j.ID || h.Phase != "invoking")) {
			if h.Blocker != "invocation-uncertain" || h.BlockedSinceAt == 0 {
				h.BlockedSinceAt = j.CreatedAt
			}
			h.Phase, h.Blocker, h.JournalID, h.TaskID, h.DeadlineAt = "blocked", "invocation-uncertain", j.ID, j.TaskID, 0
			var launch Launch
			if len(j.Context) > 0 {
				if err := json.Unmarshal(j.Context, &launch); err != nil {
					return nil, err
				}
				h.ActionKind, h.ActionID, h.TaskID = healthAction(launch)
			}
			break
		}
	}
	if data, ok := snapshot.Values["session-fence"]; ok {
		var fence struct {
			Active bool `json:"active"`
		}
		if err := json.Unmarshal(data, &fence); err != nil {
			return nil, err
		}
		if fence.Active {
			h.Phase, h.Blocker, h.DeadlineAt = "blocked", "session-fence", 0
		}
	}
	if !found && len(h.Problems) == 0 && h.Blocker == "" && snapshot.PendingReports == 0 {
		return nil, nil
	}
	h.ObservedAt = e.Now().UTC().Unix()
	return &h, nil
}

// Match the local blocker list to the completed scan. A newer health
// observation can arrive before its work status is saved. Never send the
// count or task references through the public activity or heartbeat.
func (s *Status) heldTaskText(health *domain.WorkerHealth, fallback string) string {
	if s.Mode != "ai" || s.State != "blocked" || s.PendingReports != 0 || s.Health == nil ||
		s.Health.Sequence != health.Sequence || health.StepFinishedAt == 0 || health.StepFinishedAt < health.StepStartedAt {
		return fallback
	}
	const limit = 10000
	held := make(map[string]struct{}, min(len(s.Blockers), limit))
	for _, b := range s.Blockers {
		if b.TaskID == "" {
			return fallback
		}
		if len(held) < limit {
			held[b.TaskID] = struct{}{}
		}
	}
	switch len(held) {
	case 0:
		return fallback
	case 1:
		return "Idle with 1 task on hold"
	case limit:
		return fmt.Sprintf("Idle with %d+ tasks on hold", limit)
	default:
		return fmt.Sprintf("Idle with %d tasks on hold", len(held))
	}
}

func (e *Engine) activityText(ctx context.Context, health *domain.WorkerHealth, status *Status) (string, error) {
	if health != nil {
		if summary := domain.SummarizeActivity(*health); summary.Text != "" {
			if summary.State == "idle" && health.Activity == "task-readiness" {
				return status.heldTaskText(health, summary.Text), nil
			}
			return summary.Text, nil
		}
	}
	var state workerHealthState
	if _, err := e.State.Get(ctx, workerHealthKey, &state); err != nil {
		return "", err
	}
	if state.LastStatus.Text != "" {
		return state.LastStatus.Text, nil
	}
	return "No activity observed yet", nil
}

func (e *Engine) journalHealth(ctx context.Context, j local.Journal, phase string) error {
	launch := Launch{Phase: j.Kind}
	if len(j.Context) > 0 {
		if err := json.Unmarshal(j.Context, &launch); err != nil {
			return err
		}
	}
	if launch.Task == nil && j.TaskID != "" {
		launch.Task = &domain.Task{ID: j.TaskID}
	}
	return e.phaseHealth(ctx, phase, &launch, j.ID, 120, false)
}
