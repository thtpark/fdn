package work

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
	"github.com/thtpark/fdn/internal/remote"
	"github.com/thtpark/fdn/internal/secure"
)

func recoverWorkFixture(t *testing.T) (*operationFixture, local.Journal, TextResponseBlock) {
	t.Helper()
	f := newOperationFixture(t, "work-recovery", false)
	f.me.Mode, f.engine.Config.Mode = "ai", "ai"
	ctx := t.Context()
	if err := f.engine.State.Put(ctx, "session-fence", remote.Fence{}); err != nil {
		t.Fatal(err)
	}
	l := Launch{AgentID: f.me.ID, Phase: "task-triage", Task: &domain.Task{ID: "task_review", SpecGeneration: 1}}
	j := savePreparedReview(t, f.engine, l, provider.Reply{Outcome: "wrong"})
	// Use an out-of-range PID for an absent group. Never send a signal.
	j.PID = 1 << 30
	j.State, j.TextActionHash = "reply-rejected", textActionHash(l)
	b := TextResponseBlock{Version: textResponseFormat, JournalID: j.ID, State: "blocked", ActionHash: j.TextActionHash, Phase: l.Phase, TaskID: j.TaskID, CreatedAt: j.CreatedAt, Failure: "reply-rejected", Attempts: maxTextAttempts, Stage: string(provider.StageReplyInvalid), Subject: textSubject(l)}
	if err := f.engine.State.SaveTextResponse(ctx, j, b.ActionHash, b); err != nil {
		t.Fatal(err)
	}
	f.operation.ExpectedFence = recoveryItemID(b)
	return f, j, b
}

func TestRecoverWorkOneFreshDecisionDurableAfterLostAck(t *testing.T) {
	f, j, b := recoverWorkFixture(t)
	ctx := t.Context()
	var launch Launch
	if err := json.Unmarshal(j.Context, &launch); err != nil {
		t.Fatal(err)
	}
	other := b
	other.Subject = domain.Hash("old task")
	other.TaskID, other.JournalID, other.ActionHash = "task_archived", "invocation_archived", domain.Hash("historical")
	if err := f.engine.State.Put(ctx, "text-response:"+other.ActionHash, other); err != nil {
		t.Fatal(err)
	}
	if items, err := f.engine.recoveryItems(ctx); err != nil || len(items) != 2 {
		t.Fatal("missing historical fixture", items, err)
	}
	f.lostAck = true
	woke, err := f.engine.handleAgentOperation(ctx, f.operation.ID)
	if !woke || err == nil {
		t.Fatal("expected lost receipt", woke, err, f.operation.State, f.operation.Result)
	}
	if again, err := f.engine.handleAgentOperation(ctx, f.operation.ID); again || err != nil {
		t.Fatal("replay", again, err)
	}
	if f.operation.Result.Code != "review-authorized" || f.operation.State != "recovered" || f.executor.invocations.Load() != 0 {
		t.Fatal(f.operation)
	}
	retained, err := f.engine.State.Journal(ctx, j.ID)
	if err != nil || retained.State != "abandoned" || string(retained.Reply) != string(j.Reply) {
		t.Fatal(retained, err)
	}
	var saved TextResponseBlock
	if ok, err := f.engine.State.Get(ctx, "text-response:"+b.ActionHash, &saved); !ok || err != nil || saved.State != "retry-authorized" || !saved.SingleReview {
		t.Fatal(saved, err)
	}
	next := TextResponseBlock{ActionHash: b.ActionHash}
	if _, err := f.engine.checkTextResponseFence(ctx, f.engine.Config, &launch); err != nil || launch.CorrectionAttempt != maxTextAttempts {
		t.Fatal("the authorized review must be a single correction without provider fallback", launch.CorrectionAttempt, err)
	}
	if err := f.engine.nextTextAttempt(ctx, &next); err != nil || next.Attempts < maxTextAttempts {
		t.Fatal("review reset the automatic budget", next, err)
	}
	if pending, err := f.engine.State.PendingAgentOperationResults(ctx, 2); err != nil || len(pending) != 0 {
		t.Fatal(pending, err)
	}
}

func TestRecoverWorkNeverAppliesUncertainOrChangedDecisions(t *testing.T) {
	for _, name := range []string{"work lock", "live process", "unknown process", "write", "different source", "manual", "pending", "maintenance", "session", "backoff", "unrelated approval"} {
		t.Run(name, func(t *testing.T) {
			f, j, b := recoverWorkFixture(t)
			ctx := t.Context()
			state := f.engine.State
			put := func(k string, v any) {
				t.Helper()
				if err := state.Put(ctx, k, v); err != nil {
					t.Fatal(err)
				}
			}
			switch name {
			case "work lock":
				lock, err := secure.Acquire(filepath.Join(state.Root, "work.lock"))
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
			case "live process", "unknown process":
				j.PID = 0
				if name == "live process" {
					j.PID = os.Getpid()
				}
				if err := state.SaveJournal(ctx, j); err != nil {
					t.Fatal(err)
				}
			case "write":
				put("proposal:"+j.ID+".result", "uncertain")
			case "different source":
				f.operation.ExpectedFence = domain.Hash("changed")
			case "manual":
				f.me.Mode = "manual"
			case "pending":
				if err := state.SaveJournal(ctx, local.Journal{ID: "other", State: "uncertain"}); err != nil {
					t.Fatal(err)
				}
			case "maintenance":
				put("maintenance", map[string]bool{"active": true})
			case "session":
				put("session-fence", remote.Fence{Active: true, ID: f.session.ID, Generation: "other"})
			case "backoff":
				b.State = "retry-wait"
				b.Attempts = 1
				b.RetryAt = f.engine.Now().Unix() + 20
				put("text-response:"+b.ActionHash, b)
				f.operation.ExpectedFence = recoveryItemID(b)
			case "unrelated approval":
				f.denyBeforeMutation = true
			}
			woke, err := f.engine.handleAgentOperation(ctx, f.operation.ID)
			if name != "unrelated approval" && err != nil {
				t.Fatal(err)
			}
			if woke || f.executor.invocations.Load() != 0 || f.operation.State == "recovered" {
				t.Fatal("unsafe transition", name, f.operation)
			}
			retained, err := state.Journal(ctx, j.ID)
			if err != nil || retained.State != "reply-rejected" {
				t.Fatal("journal altered", retained, err)
			}
		})
	}
}

func TestRecoverWorkRecheckOnlyWakesEligibility(t *testing.T) {
	f, j, b := recoverWorkFixture(t)
	b.Failure = "prerequisite"
	b.Basis = domain.Hash("unchanged")
	f.operation.ExpectedFence = recoveryItemID(b)
	if err := f.engine.State.SaveTextResponse(t.Context(), j, b.ActionHash, b); err != nil {
		t.Fatal(err)
	}
	woke, err := f.engine.handleAgentOperation(t.Context(), f.operation.ID)
	if err != nil || !woke || f.operation.Result.Code != "work-rechecked" {
		t.Fatal(woke, f.operation, err)
	}
	items, err := f.engine.recoveryItems(t.Context())
	if err != nil || len(items) != 1 || items[0].State != "waiting" || f.executor.invocations.Load() != 0 {
		t.Fatal(items, err)
	}
}

func TestGuidedResetDeclinesNewWork(t *testing.T) {
	f := newOperationFixture(t, "idle-reset", false)
	f.me.Mode, f.engine.Config.Mode = "ai", "ai"
	f.operation.ExpectedFence = domain.IdleResetFence(f.me)
	live, end, err := f.engine.beginRuntimeWork(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	if wake, err := f.engine.handleAgentOperation(t.Context(), f.operation.ID); err != nil || wake || live.Err() != nil || f.operation.Result.Code != "slot-occupied" {
		t.Fatal(wake, err, live.Err(), f.operation)
	}
}

func TestGuidedResetRequiresEmptyUnfencedSlot(t *testing.T) {
	for _, name := range []string{"occupied", "fenced", "idle", "stale", "missing fence"} {
		t.Run(name, func(t *testing.T) {
			f := newOperationFixture(t, "idle-reset", false)
			f.me.Mode, f.engine.Config.Mode = "ai", "ai"
			f.operation.ExpectedFence = domain.IdleResetFence(f.me)
			if name != "fenced" {
				if err := f.engine.State.Put(t.Context(), "session-fence", remote.Fence{}); err != nil {
					t.Fatal(err)
				}
			}
			want := "operator-required"
			switch name {
			case "occupied":
				lock, err := secure.Acquire(filepath.Join(f.engine.State.Root, "work.lock"))
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
			case "stale":
				f.me.Revision++
			case "idle":
				want = "reset"
			case "missing fence":
				f.operation.ExpectedFence = ""
			}
			wake, err := f.engine.handleAgentOperation(t.Context(), f.operation.ID)
			if name == "missing fence" {
				if err == nil || wake || f.operation.State != "queued" {
					t.Fatal("admitted malformed idle reset", wake, err)
				}
				return
			}
			if err != nil || wake != (want == "reset") || f.operation.State != want {
				t.Fatal(wake, err, f.operation)
			}
			if name == "fenced" {
				guard, err := remote.ReadSessionFence(t.Context(), f.engine.State)
				if err != nil || !guard.Fence.Active {
					t.Fatal("idle reset touched fence", err)
				}
			}
		})
	}
}
