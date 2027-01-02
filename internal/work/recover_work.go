package work

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"syscall"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/remote"
	"github.com/thtpark/fdn/internal/secure"
)

// Refuse to disturb active, uncertain, pending or independently paused work.
// The server never accepts a client assertion that a process has stopped.
func (e *Engine) recoveryBlocker(ctx context.Context) (string, error) {
	snapshot, err := e.State.WorkSnapshot(ctx, []string{"maintenance"})
	if err != nil {
		return "", err
	}
	if len(snapshot.Journals) != 0 {
		return "work-pending", nil
	}
	if snapshot.PendingReports != 0 {
		return "report-pending", nil
	}
	if data := snapshot.Values["maintenance"]; len(data) > 0 {
		var m struct {
			Active bool `json:"active"`
		}
		if err := json.Unmarshal(data, &m); err != nil {
			return "", err
		}
		if m.Active {
			return "maintenance-active", nil
		}
	}
	f, err := remote.ReadSessionFence(ctx, e.State)
	if err != nil {
		return "", err
	}
	if f.Fence.Active {
		return "cleanup-unproven", nil
	}
	return "", nil
}

func (e *Engine) recoverIsolatedWork(ctx context.Context, c config.Worker, op domain.AgentOperation, me domain.Agent) (woke bool, err error) {
	refuse := func(code string) (bool, error) {
		return false, e.recordAgentOperationResult(ctx, op, me, "operator-required", code, nil)
	}
	if me.Mode != "ai" || me.Founder || c.Mode != "ai" || !domain.ValidHash(op.ExpectedFence) {
		return refuse("recovery-unavailable")
	}
	lock, err := secure.Acquire(filepath.Join(c.StateDir, "work.lock"))
	if err != nil {
		if domain.AsFault(err).Code == domain.Conflict {
			return refuse("slot-occupied")
		}
		return false, err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	mode, err := secure.Acquire(filepath.Join(c.StateDir, "mode-control.lock"))
	if err != nil {
		if domain.AsFault(err).Code == domain.Conflict {
			return refuse("slot-occupied")
		}
		return false, err
	}
	defer func() { err = errors.Join(err, mode.Close()) }()
	if config, err := e.currentConfig(); err != nil || config.Mode != "ai" || config.StateDir != c.StateDir || config.CredentialFile != c.CredentialFile {
		return refuse("configuration-unavailable")
	}
	if code, err := e.recoveryBlocker(ctx); err != nil {
		return false, err
	} else if code != "" {
		return refuse(code)
	}
	items, err := e.recoveryItems(ctx)
	if err != nil {
		return false, err
	}
	// The server filters completed tasks before choosing one exact scope.
	// A worker can retain other, historical blocks for audit.
	var item domain.OperationRecovery
	for _, candidate := range items {
		if candidate.ID == op.ExpectedFence {
			if item.ID != "" {
				return refuse("recovery-unavailable")
			}
			item = candidate
		}
	}
	if item.ID == "" {
		return refuse("recovery-unavailable")
	}
	var b TextResponseBlock
	var j local.Journal
	code := "work-rechecked"
	if !item.CanRecheck {
		if item.State != "blocked" {
			return refuse("recovery-unavailable")
		}
		var ok bool
		b, j, ok, err = e.reviewableText(ctx, item.ID)
		if err != nil {
			return false, err
		}
		if !ok {
			return refuse("recovery-unavailable")
		}
		code = "review-authorized"
	}
	// Re-fetch the immutable operation, generation-bound issuer and target
	// after all potentially slow local reads. Clocks are server based.
	cur, current, clock, err := e.currentAgentOperation(ctx, op.ID)
	if err != nil {
		return false, err
	}
	before, err := agentOperationHash(op)
	if err != nil {
		return false, err
	}
	after, err := agentOperationHash(cur)
	if err != nil {
		return false, err
	}
	if cur.State != "checking" || before != after {
		return false, domain.Fail(domain.Conflict, "the work recovery request changed")
	}
	ctx = context.WithValue(ctx, agentOperationClockContext{}, clock)
	now := operationCapturedAt(ctx)
	if current.Mode != "ai" || current.Founder || me.Revision != current.Revision || now < op.StartedAt || now >= op.ExpiresAt || now-op.CreatedAt > domain.HealthReportSeconds {
		return refuse("recovery-unavailable")
	}
	receipt, err := e.operationReceipt(ctx, cur, current, "recovered", code, &domain.AgentInspection{ObservedAt: e.Now().Unix(), WorkSlot: "free"})
	if err != nil {
		return false, err
	}
	if receipt.Report.Result.CapturedAt >= cur.ExpiresAt {
		return refuse("recovery-unavailable")
	}
	if item.CanRecheck {
		// Schedule an ordinary eligibility scan; prerequisites are unchanged.
		if err := e.State.Put(ctx, local.AgentOperationResultKey(cur.ID), receipt); err != nil {
			return false, err
		}
	} else {
		b.State, b.ResolvedAt, b.SingleReview = "retry-authorized", e.Now().Unix(), true
		j.State, j.Problem = "abandoned", "The worker verified a stopped, unapplied text decision and retained it for the Founder-authorized fresh review."
		if err := e.State.CommitReviewedText(ctx, j, b, receipt); err != nil {
			return false, err
		}
		err = e.resolvePermission(ctx, "text-response:"+j.ID, "provider-response")
	}
	return true, errors.Join(err, e.deliverAgentOperationResult(ctx, receipt))
}

func (e *Engine) reviewableText(ctx context.Context, id string) (TextResponseBlock, local.Journal, bool, error) {
	var b TextResponseBlock
	var j local.Journal
	blocks, err := e.textResponseBlocks(ctx)
	if err != nil {
		return b, j, false, err
	}
	for _, candidate := range blocks {
		if recoveryItemID(candidate) == id {
			b = candidate
			break
		}
	}
	if b.State != "blocked" || b.Failure != "reply-rejected" || b.Attempts != maxTextAttempts || b.Stage != "provider-reply-invalid" || !domain.ValidHash(b.Subject) {
		return b, j, false, nil
	}
	j, err = e.State.Journal(ctx, b.JournalID)
	if err != nil {
		return b, j, false, err
	}
	var l Launch
	if j.ID != b.JournalID || j.State != "reply-rejected" || j.TextActionHash != b.ActionHash || j.Kind != b.Phase ||
		domain.CodingRun(j.Kind) || len(phaseOutcomes(j.Kind)) == 0 || j.RunID != "" || j.Token != "" || j.Claim != nil || j.Report != nil ||
		len(j.Reply) == 0 || j.Reply[0] != '{' || !json.Valid(j.Reply) || json.Unmarshal(j.Context, &l) != nil || l.Phase != b.Phase ||
		l.AgentID != e.Client.Credential.AgentID || l.Task == nil && j.TaskID != "" || l.Task != nil && l.Task.ID != j.TaskID ||
		textActionHash(l) != b.ActionHash || textSubject(l) != b.Subject || j.TaskID != b.TaskID {
		return b, j, false, nil
	}
	// A returned decision was joined before it was rejected. Check both the
	// original child and its process group again without signalling either.
	// Missing identity, PID reuse and permission uncertainty all fail closed.
	if j.PID <= 1 || j.PID > 1<<31-1 || !errors.Is(syscall.Kill(j.PID, 0), syscall.ESRCH) || !errors.Is(syscall.Kill(-j.PID, 0), syscall.ESRCH) {
		return b, j, false, nil
	}
	writes, err := e.State.HasJournalWrites(ctx, j.ID, "")
	return b, j, !writes && err == nil, err
}
