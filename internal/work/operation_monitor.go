package work

import (
	"context"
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
		monitor.discoverAt = now.Add(5 * time.Minute)
	}
	if !monitor.supported {
		return nil
	}
	items, err := e.recoveryItems(ctx)
	if err != nil {
		return err
	}
	// Idle workers send transitions plus a low-frequency empty snapshot.
	// Active cases are observed every tick until the worker clears them.
	if len(items) == 0 && monitor.acknowledged == "" && now.Before(monitor.emptyAt) {
		return nil
	}
	for i := range items {
		items[i].WaitingCount = len(items)
	}
	agent := e.Client.Credential.AgentID
	report := domain.OperationRecoveryReport{ObservedAt: now.Unix(), Items: items, AcknowledgedID: monitor.acknowledged}
	endpoint := "recovery"
	if monitor.recoverWork {
		endpoint = "recovery-status"
	}
	receipt, err := api.Call[domain.OperationRecheckReceipt](ctx, e.Client, "POST", api.Path("agents", agent, endpoint), report)
	if err != nil {
		return err
	}
	if receipt.AgentID != agent {
		return domain.Fail(domain.Invalid, "unexpected recovery target")
	}
	monitor.emptyAt = time.Time{}
	if len(items) == 0 {
		monitor.emptyAt = now.Add(time.Minute)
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
