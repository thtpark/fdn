package work

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
)

func savePreparedReview(t *testing.T, e *Engine, launch Launch, reply provider.Reply) local.Journal {
	t.Helper()
	input, err := json.Marshal(launch)
	if err != nil {
		t.Fatal(err)
	}
	result, err := json.Marshal(reply)
	if err != nil {
		t.Fatal(err)
	}
	j := local.Journal{ID: domain.NewID("invocation"), Kind: launch.Phase, State: "reply-prepared",
		TaskID: launch.Task.ID, Provider: "codex", CreatedAt: e.Now().Unix(), Context: input, Reply: result}
	if err := e.State.SaveJournal(t.Context(), j); err != nil {
		t.Fatal(err)
	}
	return j
}

func TestLegacyReadinessBadFieldsReleaseSlotBeforeAnotherInvocation(t *testing.T) {
	f := newPushFixture(t)
	ctx := t.Context()
	f.task.ActiveRun, f.task.Readiness, f.task.AssigneeID = nil, nil, "agent_executor"
	launch := Launch{Phase: "task-readiness", Task: &f.task, AgentID: f.me.ID, Project: &f.project}
	field := "private rejected proposal"
	j := savePreparedReview(t, f.engine, launch, provider.Reply{Outcome: "clear", Summary: field, Description: &field, AcceptanceCriteria: &field})
	other := domain.Message{ID: "message_unrelated", Kind: "direct", RecipientID: f.me.ID, SenderID: "agent_founder",
		ResponseRequest: true, Urgent: true, State: "pending", Revision: 1, Body: "Please check inventory."}
	f.messages[other.ID] = other
	if _, err := f.engine.Step(ctx, false); domain.AsFault(err).Code != domain.Provider {
		t.Fatal("invalid fields must be rejected", err)
	}
	old, err := f.engine.State.Journal(ctx, j.ID)
	if err != nil || old.State != "reply-rejected" || !bytes.Equal(j.Reply, old.Reply) || f.executor.invocations.Load() != 0 {
		t.Fatal("legacy reply was erased or rerun", old.State, err)
	}
	items, err := f.engine.recoveryItems(ctx)
	if err != nil || len(items) != 1 || items[0].State != "retry-wait" || items[0].CanRecheck || items[0].TaskID != f.task.ID {
		t.Fatal(items, err)
	}
	if data, _ := json.Marshal(items); bytes.Contains(data, []byte(field)) || bytes.Contains(data, []byte(j.ID)) {
		t.Fatal("local evidence leaked through recovery status")
	}
	if err := f.engine.recheckRecovery(ctx, items[0].ID); domain.AsFault(err).Code != domain.Conflict {
		t.Fatal("early control bypassed the retained backoff", err)
	}
	if _, err := f.engine.Step(ctx, false); err != nil || f.messages[other.ID].State != "handled" || f.executor.invocations.Load() != 1 {
		t.Fatal("unrelated urgent message was starved", err)
	}
}

func TestCorrectionBudgetSurvivesRestartAndAlternatingFailures(t *testing.T) {
	f := newPermissionFixture(t)
	f.c.Mode = "ai"
	f.engine.Config = f.c
	ctx := t.Context()
	launch := Launch{Phase: "task-readiness", AgentID: "agent_target", Task: &f.task, Project: &f.project}
	field := "unexpected edit"
	reply := provider.Reply{Outcome: "clear", Summary: "review", Description: &field}
	first := f.now
	for attempt := 1; attempt <= maxTextAttempts; attempt++ {
		j := savePreparedReview(t, f.engine, launch, reply)
		if attempt == 2 {
			if err := f.engine.settleTextFailure(ctx, ctx, f.c, &j, launch, "", domain.Fail(domain.Unavailable, "lost connection")); err == nil {
				t.Fatal("network failure lost")
			}
		} else if err := f.engine.applyText(ctx, &j, launch, reply); domain.AsFault(err).Code != domain.Provider {
			t.Fatal(err)
		}
		f.reopen(t)
		items, err := f.engine.recoveryItems(ctx)
		if err != nil || len(items) != 1 || items[0].Attempts != attempt || items[0].BlockedSinceAt != first {
			t.Fatal(items, err)
		}
		if err := f.engine.textResponseBlocked(ctx, f.c, launch); err == nil {
			t.Fatal("restart bypassed hold")
		}
		if attempt < maxTextAttempts {
			if items[0].NextRetryAt != f.now+int64(5*attempt) {
				t.Fatal("unexpected retry", items)
			}
			f.now = items[0].NextRetryAt
			if _, err := f.engine.checkTextResponseFence(ctx, f.c, &launch); err != nil {
				t.Fatal(err)
			}
			if attempt == 1 && launch.CorrectionAttempt != 1 {
				t.Fatal("missing correction instruction")
			}
		} else {
			f.now += 86400
			if items[0].CanRecheck || items[0].State != "blocked" || f.engine.textResponseBlocked(ctx, f.c, launch) == nil {
				t.Fatal("exhausted budget reset", items)
			}
		}
	}
}

func queuedExecution(f *pushFixture) (Launch, provider.Reply) {
	f.task.ActiveRun = nil
	m := domain.Message{ID: "message_queued", Kind: "request", State: "pending", Revision: 1, SenderID: "agent_founder", RecipientID: f.me.ID,
		ResponseRequest: true, Request: &domain.MessageActionState{State: "queued", SpecGeneration: f.task.SpecGeneration, ProjectEpoch: f.project.Epoch,
			Action: domain.MessageAction{Kind: "work", ProjectID: f.task.ProjectID, TaskID: f.task.ID}}}
	f.messages[m.ID] = m
	return Launch{Phase: "request", AgentID: f.me.ID, Message: &m, Task: &f.task, Project: &f.project}, provider.Reply{Outcome: "responded", RequestDecision: "accept", Summary: "Ready"}
}

func TestLegacyTemplateRequestDeferredWithoutExecutingOrReplaying(t *testing.T) {
	for _, saved := range []bool{true, false} {
		f := newPushFixture(t)
		ctx := t.Context()
		launch, reply := queuedExecution(f)
		f.task.Repetitive = true
		var j local.Journal
		if saved {
			j = savePreparedReview(t, f.engine, launch, reply)
			if err := f.engine.State.Put(ctx, "proposal:"+j.ID+".decision", proposal{}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.engine.Step(ctx, false); err != nil {
				t.Fatal(err)
			}
			old, err := f.engine.State.Journal(ctx, j.ID)
			if err != nil || old.State != "stale" || !bytes.Equal(old.Reply, j.Reply) {
				t.Fatal("missing original proposal", old.State, err)
			}
		} else if acted, err := f.engine.messages(ctx, f.engine.Config, false, false); err != nil || !acted {
			t.Fatal(acted, err)
		}
		if acted, err := f.engine.messages(ctx, f.engine.Config, false, false); err != nil || acted {
			t.Fatal(acted, err)
		}
		if f.executor.invocations.Load() != 0 || len(f.proposals) != 1 || !f.task.Repetitive {
			t.Fatal("unexpected inference, write or template change")
		}
		for _, payload := range f.proposals {
			var decision domain.MessageActionReport
			if err := json.Unmarshal(payload, &decision); err != nil || decision.State != "deferred" || !strings.Contains(decision.Reason, "occurrence") {
				t.Fatal(decision, err)
			}
		}
	}
}

func TestRejectedRequestWaitsForPrerequisiteAndRecheckPreservesBudget(t *testing.T) {
	f := newPushFixture(t)
	ctx := t.Context()
	launch, reply := queuedExecution(f)
	count := 0
	f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == api.Path("messages", launch.Message.ID, "request") {
			count++
			return f.response(nil, domain.Fail(domain.Prerequisite, "unmet policy"))
		}
		return f.RoundTrip(r)
	})
	j := savePreparedReview(t, f.engine, launch, reply)
	var fenced textResponseFenced
	if err := f.engine.applyText(ctx, &j, launch, reply); !errors.As(err, &fenced) {
		t.Fatal("missing scoped wait", err)
	}
	items, err := f.engine.recoveryItems(ctx)
	if err != nil || len(items) != 1 || items[0].State != "waiting" || !items[0].CanRecheck {
		t.Fatal(items, err)
	}
	if err := f.engine.recheckRecovery(ctx, items[0].ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-f.engine.workWake:
	default:
		t.Fatal("no wake")
	}
	f.task.Revision++
	f.task.DiscussionGeneration++
	f.task.UpdatedAt = time.Now().Unix()
	for range 3 {
		if _, err := f.engine.text(ctx, f.engine.Config, launch, false); !errors.As(err, &fenced) {
			t.Fatal(err)
		}
	}
	if count != 1 || f.executor.invocations.Load() != 0 {
		t.Fatal("unchanged prerequisites caused repeated calls")
	}
	f.task.Readiness.At++
	if err := f.engine.textResponseBlocked(ctx, f.engine.Config, launch); err != nil {
		t.Fatal("new readiness was ignored", err)
	}
	if live, err := f.engine.recoveryItems(ctx); err != nil || len(live) != 0 {
		t.Fatal("superseded source was still reported", live, err)
	}
	if err := f.engine.recheckRecovery(ctx, items[0].ID); domain.AsFault(err).Code != domain.Conflict {
		t.Fatal("the old recheck was accepted", err)
	}
}

func TestPreparedResponseWithUnknownPriorWriteStaysFenced(t *testing.T) {
	f := newPushFixture(t)
	ctx := t.Context()
	launch := Launch{Phase: "task-readiness", Task: &f.task, Project: &f.project}
	field := "unexpected edit"
	reply := provider.Reply{Outcome: "clear", Summary: "review", Description: &field}
	j := savePreparedReview(t, f.engine, launch, reply)
	if err := f.engine.State.Put(ctx, "proposal:"+j.ID+".readiness", proposal{}); err != nil {
		t.Fatal(err)
	}
	if err := f.engine.applyText(ctx, &j, launch, reply); err == nil {
		t.Fatal("expected conflict with prior proposal")
	}
	if pending, err := f.engine.State.Journals(ctx, true); err != nil || len(pending) != 1 || pending[0].ID != j.ID {
		t.Fatal("uncertain prior effects hidden", err)
	}
}

func TestRequestWaitOnlyReopensWhenBackoffExpires(t *testing.T) {
	f := newPushFixture(t)
	ctx := t.Context()
	launch, reply := queuedExecution(f)
	now := f.engine.Now().Unix()
	f.engine.Now = func() time.Time { return time.Unix(now, 0) }
	f.task.NextAttemptAt = now + 60
	j := savePreparedReview(t, f.engine, launch, reply)
	var fenced textResponseFenced
	if err := f.engine.applyText(ctx, &j, launch, reply); !errors.As(err, &fenced) {
		t.Fatal("accepted before retry deadline", err)
	}
	now += 59
	if err := f.engine.textResponseBlocked(ctx, f.engine.Config, launch); !errors.As(err, &fenced) {
		t.Fatal("ignored backoff", err)
	}
	now++
	if err := f.engine.textResponseBlocked(ctx, f.engine.Config, launch); err != nil {
		t.Fatal("expired backoff was treated as permanent hold", err)
	}
	if len(f.proposals) != 0 || f.executor.invocations.Load() != 0 {
		t.Fatal("checking the wait performed an action")
	}
}

func TestAmbiguousAcceptanceRetainsExactProposal(t *testing.T) {
	f := newPushFixture(t)
	ctx := t.Context()
	launch, reply := queuedExecution(f)
	f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == api.Path("messages", launch.Message.ID, "request") {
			return nil, errors.New("response lost")
		}
		return f.RoundTrip(r)
	})
	j := savePreparedReview(t, f.engine, launch, reply)
	if err := f.engine.applyText(ctx, &j, launch, reply); domain.AsFault(err).Code != domain.Unavailable {
		t.Fatal(err)
	}
	if pending, err := f.engine.State.Journals(ctx, true); err != nil || len(pending) != 1 || pending[0].State != "reply-prepared" {
		t.Fatal("uncertain acceptance was dropped", err)
	}
	if items, err := f.engine.recoveryItems(ctx); err != nil || len(items) != 0 {
		t.Fatal("offered a second attempt without confirmed rejection", items, err)
	}
}
