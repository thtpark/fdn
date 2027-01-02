package foundation

import (
	"encoding/json"
	"fmt"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
)

// SetControllerLimits is called before serving, with validated configuration.
func (s *Store) SetControllerLimits(p *config.ControllerLimits) {
	if p == nil {
		s.controllerLimits = nil
		return
	}
	copy := *p
	s.controllerLimits = &copy
}

// Keep one constant-size observation under the existing identity fence.
// Only the hash of the private work and progress references is retained here.
type controllerObservation struct {
	Signature string                 `json:"signature"`
	Revision  int64                  `json:"revision"`
	Class     config.ControllerClass `json:"class"`
	Attempts  int                    `json:"attempts"`
	Started   int64                  `json:"started"`
	Finished  int64                  `json:"finished"`
	Since     int64                  `json:"since"`
}

func observeController(previous *controllerObservation, a domain.Agent, h domain.WorkerHealth, now int64) *controllerObservation {
	if a.Mode != "ai" || h.Mode != "ai" {
		return nil
	}
	if previous != nil && previous.Revision != a.Revision {
		previous = nil
	}
	// A scan may clear all action references before reloading the journal.
	// It is neither a failed attempt nor evidence that the operation finished.
	if h.StepFinishedAt == 0 && (h.Phase == "checking" || h.Phase == "reconciling" || h.Phase == "applying" || h.Phase == "reporting") {
		return previous
	}
	if h.Phase != "blocked" || h.StepStartedAt == 0 || h.StepFinishedAt < h.StepStartedAt || (h.JournalID == "" && h.ActionID == "" && h.TaskID == "") {
		return nil
	}
	var code domain.Code
	for _, p := range h.Problems {
		if p.Component == "controller" && p.ResolvedAt == 0 {
			code = p.Code
		}
	}
	switch h.Blocker {
	case "controller-error", "provider-reply-invalid":
		if code == "" {
			code = domain.Provider
		}
	case "work-prerequisite":
		if code == "" || h.JournalID == "" {
			return nil
		}
	case "report-pending", "transport-unavailable":
		if h.JournalID == "" || h.PendingReports == 0 {
			return nil
		}
		if code == "" {
			code = domain.Unavailable
		}
	default:
		// Process uncertainty, authentication and explicit holds retain their
		// more specific diagnostics. A blocked task alone is not a stuck worker.
		return nil
	}
	data, _ := json.Marshal([]any{h.JournalID, h.Activity, h.ActionKind, h.ActionID, h.TaskID, h.Blocker, code, h.PendingReports, h.LastActionKind, h.LastActionID, h.LastActionAt})
	obs := &controllerObservation{Signature: domain.Hash(string(data)), Revision: a.Revision, Class: config.ClassifyControllerFailure(code), Started: h.StepStartedAt, Finished: h.StepFinishedAt, Attempts: 1, Since: now}
	if previous != nil && previous.Signature == obs.Signature {
		// Sequence, observed_at and last_progress_at can all change on the
		// very same failed application. Count a distinct completed step only.
		if obs.Started < previous.Started || obs.Finished < previous.Finished || (obs.Started == previous.Started && obs.Finished == previous.Finished) {
			return previous
		}
		obs.Since, obs.Attempts = previous.Since, min(1_000_000, previous.Attempts+1)
	}
	return obs
}

// Healthy heartbeats can outlive the last automatic attempt. Two fast
// failures may also share the same second or arrive in one observation.
// A sustained, freshly observed hold is independently actionable. Keep
// the conservative observed count and never infer attempts from liveness.
func (s *Store) controllerStalled(r *controllerObservation, received int64) bool {
	return r.Attempts >= s.controllerLimits.Limit(r.Class) ||
		(r.Class == config.Deterministic && received-r.Since >= s.supervision.Effective().InvestigateAfterSeconds)
}

func (r *controllerObservation) action(limit int, pending bool) string {
	next := "Inspect the retained operation and reconcile its effects before retrying."
	switch {
	case pending:
		next = "Check delivery of the original report. Keep its claim until the exact receipt is confirmed."
	case r.Class == config.Waiting:
		next = "Restore the missing prerequisite before continuing the retained operation."
	case r.Class == config.Infrastructure:
		next = "Inspect local storage and worker service health. Preserve the retained operation."
	case r.Class == config.Transient:
		next = "Restore connectivity and check delivery before retrying any work."
	}
	if r.Attempts < limit {
		return fmt.Sprintf("The same failed operation remains blocked across the investigation window (%d observed, threshold %d). %s", r.Attempts, limit, next)
	}
	return fmt.Sprintf("%d failed attempts without progress (%s, threshold %d). %s", r.Attempts, r.Class, limit, next)
}
