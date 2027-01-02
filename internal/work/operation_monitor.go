package work

import (
	"context"
	"net/http"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
)

// Keep diagnostics independent of both the work slot and heartbeat. A missing
// feature, private observation failure or slow server must never stop work.
type recoveryMonitor struct {
	discoverAt   time.Time
	supported    bool
	recoverWork  bool
	emptyAt      time.Time
	acknowledged string
	lastRevision int64
	lastMode     string
}

func (e *Engine) monitorRecovery(ctx context.Context) {
	// Only the enrolled message transport supports remote worker controls.
	if !e.Client.IsMessageClient() {
		return
	}
	var monitor recoveryMonitor
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		poll, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := e.syncRecovery(poll, &monitor)
		cancel()
		if err != nil && ctx.Err() == nil {
			e.Log.Debug("operation recovery observation unavailable", "code", domain.AsFault(err).Code)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (e *Engine) recoveryModeAuthority(ctx context.Context, agent string, refresh bool) (ModeControl, error) {
	c, err := e.currentConfig()
	if err != nil {
		return ModeControl{}, err
	}
	if !refresh {
		var control ModeControl
		found, err := e.State.Get(ctx, "automation-control", &control)
		if err != nil {
			return ModeControl{}, err
		}
		if found && control.AgentID == agent && control.Revision >= 1 &&
			(control.Mode == "ai" || control.Mode == "manual") && control.Mode == c.Mode {
			return control, nil
		}
	}
	me, err := api.Call[domain.Agent](ctx, e.Client, http.MethodGet, "/v1/me", nil)
	if err != nil {
		return ModeControl{}, err
	}
	if me.ID != agent {
		return ModeControl{}, domain.Fail(domain.Conflict, "mode authority belongs to another identity")
	}
	if _, err := e.applyMode(ctx, c, me); err != nil {
		return ModeControl{}, err
	}
	return ModeControl{AgentID: me.ID, Mode: me.Mode, Revision: me.Revision, RequestedBy: me.ModeRequestedBy, Reason: me.ModeReason}, nil
}

func (e *Engine) syncRecovery(ctx context.Context, monitor *recoveryMonitor) error {
	now := e.Now()
	if !now.Before(monitor.discoverAt) {
		supported, err := e.Client.RecoverySupported(ctx)
		if err != nil {
			return err
		}
		monitor.supported = supported
		monitor.recoverWork = false
		if supported {
			// A new extension must not disable the existing report on older peers.
			monitor.recoverWork, _ = e.Client.RecoverWorkSupported(ctx)
		}
		if !monitor.recoverWork {
			monitor.lastRevision = 0
			monitor.lastMode = ""
		}
		monitor.discoverAt = now.Add(5 * time.Minute)
	}
	if !monitor.supported {
		return nil
	}
	agent := e.Client.Credential.AgentID
	var control ModeControl
	var err error
	if monitor.recoverWork {
		// Read and reconcile observation-time mode authority before capturing
		// local recovery items so a snapshot is never stamped with later authority.
		control, err = e.recoveryModeAuthority(ctx, agent, false)
		if err != nil {
			return err
		}
	}
	capture := func() ([]domain.OperationRecovery, time.Time, error) {
		items, err := e.recoveryItems(ctx)
		if err != nil {
			return nil, time.Time{}, err
		}
		for i := range items {
			items[i].WaitingCount = len(items)
		}
		return items, e.Now(), nil
	}
	items, observedAt, err := capture()
	if err != nil {
		return err
	}
	authorityChanged := monitor.recoverWork && (control.Revision != monitor.lastRevision || control.Mode != monitor.lastMode)
	// Idle workers send transitions plus a low-frequency empty snapshot.
	// Active cases and mode authority transitions are observed immediately.
	if len(items) == 0 && monitor.acknowledged == "" && !authorityChanged && observedAt.Before(monitor.emptyAt) {
		return nil
	}
	endpoint := "recovery"
	if monitor.recoverWork {
		endpoint = "recovery-status"
	}
	buildReport := func(at time.Time, current ModeControl, currentItems []domain.OperationRecovery) domain.OperationRecoveryReport {
		report := domain.OperationRecoveryReport{ObservedAt: at.Unix(), Items: currentItems, AcknowledgedID: monitor.acknowledged}
		if monitor.recoverWork {
			report.Mode = current.Mode
			report.AgentRevision = current.Revision
		}
		return report
	}
	path := api.Path("agents", agent, endpoint)
	report := buildReport(observedAt, control, items)
	receipt, err := api.Call[domain.OperationRecheckReceipt](ctx, e.Client, http.MethodPost, path, report)
	if err != nil && monitor.recoverWork && domain.AsFault(err).Code == domain.Conflict {
		// The server's mode authority may have advanced since our local cache
		// was reconciled. Refresh mode authority first, then capture fresh local
		// items under that new authority; never relabel pre-capture items.
		refreshed, refreshErr := e.recoveryModeAuthority(ctx, agent, true)
		if refreshErr != nil {
			return refreshErr
		}
		if refreshed.Revision == control.Revision && refreshed.Mode == control.Mode {
			return err
		}
		control = refreshed
		items, observedAt, err = capture()
		if err != nil {
			return err
		}
		report = buildReport(observedAt, control, items)
		receipt, err = api.Call[domain.OperationRecheckReceipt](ctx, e.Client, http.MethodPost, path, report)
	}
	if err != nil {
		return err
	}
	if receipt.AgentID != agent {
		return domain.Fail(domain.Invalid, "unexpected recovery target")
	}
	if monitor.recoverWork {
		monitor.lastRevision = control.Revision
		monitor.lastMode = control.Mode
	}
	monitor.emptyAt = time.Time{}
	if len(items) == 0 {
		monitor.emptyAt = observedAt.Add(time.Minute)
	}
	switch receipt.State {
	case "observed":
		monitor.acknowledged = ""
		return nil
	case "queued":
		if !domain.ValidOperation(receipt.RequestID) || !domain.ValidHash(receipt.RecoveryID) {
			return domain.Fail(domain.Invalid, "malformed recheck request")
		}
		if receipt.RequestID == monitor.acknowledged {
			return nil
		}
		// A missed acknowledgement may wake another eligibility scan.
		// No call here consumes an execution or resets a retry budget.
		if err := e.recheckRecovery(ctx, receipt.RecoveryID); err != nil {
			return err
		}
		monitor.acknowledged = receipt.RequestID
		return nil
	default:
		return domain.Fail(domain.Invalid, "unknown recovery disposition")
	}
}
