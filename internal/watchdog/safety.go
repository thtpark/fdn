package watchdog

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/secure"
)

// Check asks the local identity proxy for current authority. Only a live,
// active, non-Founder in AI mode is eligible. No offline or cached fallback.
type Check func(context.Context) (agent string, automatic bool)

type commit func(reserve func() error) error
type admission func(context.Context, bool, func() bool, commit) error

type History struct {
	Version  int     `json:"version"`
	Attempts []int64 `json:"restart_attempts"`
}

const historyName = "controller-watchdog.json"

func ReadHistory(root string) (History, error) {
	var h History
	err := config.Read(filepath.Join(root, historyName), &h)
	if os.IsNotExist(err) {
		return History{Version: 1, Attempts: []int64{}}, nil
	}
	if err != nil || h.Version != 1 || h.Attempts == nil || len(h.Attempts) > 2 {
		return History{}, errors.New("restart budget unreadable")
	}
	for i, at := range h.Attempts {
		if at <= 0 || i > 0 && h.Attempts[i-1] >= at {
			return History{}, errors.New("restart budget malformed")
		}
	}
	return h, nil
}

// Reserve before signalling. A failed or interrupted signal consumes the
// attempt. Service restarts cannot reset the rolling budget.
func reserve(root string, now int64) error {
	h, err := ReadHistory(root)
	if err != nil {
		return err
	}
	for len(h.Attempts) > 0 && h.Attempts[0] <= now-3600 {
		h.Attempts = h.Attempts[1:]
	}
	if len(h.Attempts) >= 2 || len(h.Attempts) > 0 && now-h.Attempts[len(h.Attempts)-1] < 600 {
		return errors.New("restart budget cooling down")
	}
	h.Attempts = append(h.Attempts, now)
	if err := config.Write(filepath.Join(root, historyName), h); err != nil {
		return errors.New("could not persist restart budget")
	}
	return nil
}

func safeSnapshot(snapshot local.WorkSnapshot, id string, readOnly bool) bool {
	if id == "" || len(snapshot.Journals) != 0 || snapshot.PendingReports != 0 {
		return false
	}
	var control struct {
		ID       string `json:"agent_id"`
		Mode     string `json:"mode"`
		Revision int64  `json:"revision"`
	}
	var state struct {
		Health domain.WorkerHealth `json:"health"`
	}
	if json.Unmarshal(snapshot.Values["automation-control"], &control) != nil || control.ID != id || control.Mode != "ai" || control.Revision < 1 ||
		json.Unmarshal(snapshot.Values["worker-health"], &state) != nil {
		return false
	}
	h := state.Health
	if domain.ValidateWorkerHealth(h) != nil || h.Mode != "ai" || h.PendingReports != 0 || h.StepStartedAt <= 0 {
		return false
	}
	if readOnly {
		if h.Phase != "checking" || h.StepFinishedAt != 0 || h.DeadlineAt <= h.StepStartedAt || h.DeadlineAt >= time.Now().Unix() ||
			h.ActionKind != "" || h.ActionID != "" || h.TaskID != "" || h.JournalID != "" {
			return false
		}
	} else if h.DeadlineAt != 0 || h.StepFinishedAt < h.StepStartedAt || time.Since(time.Unix(h.StepFinishedAt, 0)) < stallTimeout ||
		(h.Phase != "idle" && !(h.Phase == "blocked" && h.Blocker == "controller-error")) {
		// The work lock may just have been released by a legitimate long step
		// before its next pulse. A recent completed step wins that race.
		return false
	}
	for _, key := range []string{"maintenance", "session-fence"} {
		if raw, ok := snapshot.Values[key]; ok {
			var fence struct {
				Active *bool `json:"active"`
			}
			if json.Unmarshal(raw, &fence) != nil || fence.Active == nil || *fence.Active {
				return false
			}
		}
	}
	return true
}

func guard(original config.Worker, id string, check Check) admission {
	return func(ctx context.Context, readOnly bool, silent func() bool, stop commit) error {
		// Lock the same admission paths used by the worker, interactive
		// sessions, mode reconciliation, runtime reset and local maintenance.
		// All locks are nonblocking and held until our direct child is joined.
		root := original.StateDir
		work := filepath.Join(root, "work.lock")
		for _, path := range []string{work, filepath.Join(root, "mode-control.lock"),
			filepath.Join(root, "runtime-reset.lock"), filepath.Join(root, "upgrade.lock"), original.SourcePath() + ".lock"} {
			lock, err := secure.Acquire(path)
			if err != nil && domain.AsFault(err).Code == domain.Conflict {
				if path == work && readOnly {
					// The child entered the read after acquiring this slot. Our
					// final commit excludes acknowledgement of its completion.
					continue
				}
				return nil
			}
			if err != nil {
				return errors.New("work or control slot unavailable")
			}
			defer lock.Close()
			if path == work && readOnly {
				return errors.New("read check no longer owns the work slot")
			}
		}
		c, err := config.LoadWorker(original.SourcePath())
		if err != nil || c.Mode != "ai" || c.StateDir != root || c.CredentialFile != original.CredentialFile ||
			c.IdentitySocket != original.IdentitySocket || c.CAFile != original.CAFile || c.URL != original.URL || c.ServerName != original.ServerName {
			return errors.New("manual mode or changed configuration")
		}
		probe, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		if current, ok := check(probe); !ok || current != id || id == "" {
			return errors.New("live autonomous authority unavailable")
		}
		if !silent() {
			return nil
		}
		snapshot, err := local.InspectIdleWorker(probe, root, id, []string{"automation-control", "worker-health", "session-fence", "maintenance"})
		if err != nil || !safeSnapshot(snapshot, id, readOnly) {
			return errors.New("work, session, maintenance or uncertainty prevents restart")
		}
		if probe.Err() != nil || !silent() {
			return nil
		}
		return stop(func() error { return reserve(root, time.Now().Unix()) })
	}
}
