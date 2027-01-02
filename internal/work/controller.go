package work

import (
	"context"
	"encoding/json"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
)

const controllerKey = "controller-recovery-v1"

// ControllerRecovery is local work status. Never expose raw provider replies,
// operation identifiers, transport errors or input hashes in this projection.
type ControllerRecovery struct {
	Phase        string                 `json:"phase"`
	Class        config.ControllerClass `json:"class"`
	Code         domain.Code            `json:"code"`
	Attempts     int                    `json:"attempts"`
	Limit        int                    `json:"limit"`
	Since        int64                  `json:"since"`
	NextCheck    int64                  `json:"next_check,omitempty"`
	Intervention bool                   `json:"intervention,omitempty"`
}

type controllerRecord struct {
	ControllerRecovery
	Scope   string `json:"scope"`
	Version string `json:"version"`
}

func (r controllerRecord) summary() *ControllerRecovery {
	if r.Scope == "" {
		return nil
	}
	return &r.ControllerRecovery
}

func (e *Engine) controllerRecord(ctx context.Context) (controllerRecord, error) {
	var r controllerRecord
	_, err := e.State.Get(ctx, controllerKey, &r)
	return r, err
}

// Only a retained operation can hold the serial slot. Ordinary task waits,
// exhausted text responses and already settled failures cannot block a peer.
// The digest changes on a new reply, claim, report or proposal receipt, never
// because of a heartbeat, error timestamp or worker restart.
func (e *Engine) controllerScope(ctx context.Context) (phase, scope string, err error) {
	items, err := e.State.Outbox(ctx)
	if err != nil {
		return "", "", err
	}
	if len(items) != 0 {
		item := items[0]
		return "reporting", domain.Hash(item.OperationID + "\x00" + item.Method + "\x00" + item.Path + "\x00" + string(item.Body)), nil
	}
	journals, err := e.State.Journals(ctx, true)
	if err != nil || len(journals) == 0 {
		return "", "", err
	}
	j := journals[0]
	proposed, received, err := e.State.JournalProgress(ctx, j.ID)
	if err != nil {
		return "", "", err
	}
	j.Problem = ""
	data, err := json.Marshal([]any{j, proposed, received})
	if err != nil {
		return "", "", err
	}
	return j.State, domain.Hash(string(data)), nil
}

func (e *Engine) controllerGate(ctx context.Context, c config.Worker, manual bool) (*ControllerRecovery, error) {
	r, err := e.controllerRecord(ctx)
	if err != nil || r.Scope == "" || manual {
		return nil, err
	}
	if !r.Intervention && r.NextCheck <= e.Now().Unix() {
		return nil, nil
	}
	_, scope, err := e.controllerScope(ctx)
	if err != nil || r.Scope != scope || r.Version != domain.Version || c.ControllerLimits.Limit(r.Class) != r.Limit {
		return nil, err
	}
	if r.Intervention {
		return r.summary(), domain.Fail(r.Code, "retained work requires reconciliation before another automatic attempt")
	}
	deferWorkUntil(ctx, time.Unix(r.NextCheck, 0))
	return r.summary(), domain.Fail(r.Code, "retained work is waiting for its next bounded check")
}

func (e *Engine) trackController(ctx context.Context, c config.Worker, cause error) (*ControllerRecovery, error) {
	prev, err := e.controllerRecord(ctx)
	if err != nil {
		return nil, err
	}
	var r controllerRecord
	if cause != nil {
		r.Phase, r.Scope, err = e.controllerScope(ctx)
		if err != nil {
			return nil, err
		}
	}
	if r.Scope == "" {
		if prev.Scope != "" {
			err = e.State.Put(ctx, controllerKey, r)
		}
		return nil, err
	}
	now := e.Now().UTC().Unix()
	r.Version = domain.Version
	r.Code = domain.AsFault(cause).Code
	r.Class = config.ClassifyControllerFailure(r.Code)
	if r.Phase == "invoking" || r.Phase == "uncertain" {
		r.Class = config.Uncertain
	}
	r.Since, r.Attempts, r.Limit = now, 1, c.ControllerLimits.Limit(r.Class)
	// Switching failure codes cannot buy an unlimited number of fast retries
	// for the very same work. Only changes to the operation reset its budget.
	if prev.Scope == r.Scope && prev.Version == r.Version {
		r.Since, r.Attempts = prev.Since, min(prev.Attempts+1, 1_000_000)
	}
	switch {
	case r.Attempts >= r.Limit && (r.Class == config.Deterministic || r.Class == config.Uncertain):
		r.Intervention = true
	case r.Attempts >= r.Limit:
		// Outages and prerequisites can clear externally. Permit one bounded
		// check per cooldown, including offline delivery of the pinned report.
		r.NextCheck = now + 300
	case r.Attempts > 1:
		r.NextCheck = now + int64(5<<min(r.Attempts-2, 5))
	}
	if r.NextCheck > now {
		deferWorkUntil(ctx, time.Unix(r.NextCheck, 0))
	}
	return r.summary(), e.State.Put(ctx, controllerKey, r)
}
