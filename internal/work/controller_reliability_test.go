package work

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestControllerRetainedPauseSettlesAndUnblocksWorker(t *testing.T) {
	f := newPushFixture(t)
	ctx := t.Context()
	f.task.Status = domain.Running
	launch := Launch{Phase: domain.ExecutionRun, Task: &f.task, AgentID: f.me.ID, Project: &f.project}
	reply := provider.Reply{Outcome: "paused", SafeToRetry: true, Summary: "Review posted, waiting on follow-up.", Evidence: []string{"Review receipt"}}
	if !validExecutionOutcome(reply.Outcome) {
		t.Fatal("reply cannot enter")
	}
	j := savePreparedReview(t, f.engine, launch, reply)
	j.RunID = f.task.ActiveRun.ID
	j.SpecGeneration = f.task.SpecGeneration
	if err := f.engine.State.SaveJournal(ctx, j); err != nil {
		t.Fatal(err)
	}
	other := domain.Message{ID: "message_unrelated", Kind: "direct", RecipientID: f.me.ID, SenderID: "agent_founder", ResponseRequest: true, Urgent: true, State: "pending", Revision: 1, Body: "Other work"}
	f.messages[other.ID] = other

	count := 0
	f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/tasks/"+j.TaskID+"/report" {
			count++
			var report domain.ReportRequest
			if err := json.NewDecoder(r.Body).Decode(&report); err != nil || report.Outcome != "paused" || report.SafeToRetry || report.Checkpoint != j.ID || report.RunID != j.RunID {
				t.Fatalf("wrong report %+v %v", report, err)
			}
			f.task.Status = domain.Paused
			f.task.ActiveRun = nil
			f.task.UnsafeRetry = true
			return f.response(domain.ReportOutcome{Task: f.task, Run: domain.Run{ID: j.RunID, State: "paused"}, Accepted: true}, nil)
		}
		return f.RoundTrip(r)
	})
	if _, err := f.engine.Step(ctx, false); err != nil {
		t.Fatal(err)
	}
	if count != 1 || f.executor.invocations.Load() != 0 {
		t.Fatal("replayed an effect or lost report")
	}
	if _, err := f.engine.Step(ctx, false); err != nil {
		t.Fatal(err)
	}
	if f.messages[other.ID].State != "handled" || f.executor.invocations.Load() != 1 {
		t.Fatal("message stalled")
	}
	t.Log("Worker with synthetic checkpoint fallback settled a retained pause once and served unrelated urgent message on next step.")
}

func retainedControllerReply(t *testing.T, f *pushFixture, reply provider.Reply) local.Journal {
	t.Helper()
	f.task.Status = domain.Running
	launch := Launch{Phase: domain.ExecutionRun, Task: &f.task, AgentID: f.me.ID, Project: &f.project}
	j := savePreparedReview(t, f.engine, launch, reply)
	j.RunID, j.SpecGeneration, j.Token = f.task.ActiveRun.ID, f.task.SpecGeneration, domain.NewToken()
	if err := f.engine.State.SaveJournal(t.Context(), j); err != nil {
		t.Fatal(err)
	}
	return j
}

func TestControllerNoPartialPublicationOrOptionalWriteOnInvalidReply(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply provider.Reply
	}{
		{"bad-second-mention", provider.Reply{Outcome: "paused", Summary: "unsafe", Questions: []provider.Question{{Body: "First?"}, {Body: "Ask @{unknown}?"}}}},
		{"bad-second-question", provider.Reply{Outcome: "paused", Summary: "unsafe", Questions: []provider.Question{{Body: "First?"}, {Body: "Next?", RespondentIDs: []string{"agent_missing"}}}}},
		{"legacy-invalid-evidence", provider.Reply{Outcome: "completed", Summary: "unsafe", Evidence: []string{strings.Repeat("x", 8193)}}},
		{"invalid-decision", provider.Reply{Outcome: "completed", Summary: "unsafe", Decision: "accept"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPushFixture(t)
			tc.reply.Preferences = &provider.PreferenceChoice{Provider: "codex", Model: "fixture", Reason: "optional"}
			j := retainedControllerReply(t, f, tc.reply)
			reports := 0
			f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.Method == "GET" {
					return f.RoundTrip(req)
				}
				if req.URL.Path != "/v1/tasks/"+j.TaskID+"/report" {
					t.Fatalf("escaped write %s", req.URL.Path)
				}
				reports++
				var body domain.ReportRequest
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.RunID != j.RunID || body.Token != j.Token || body.Outcome != "failed" || body.SafeToRetry || strings.Contains(body.Summary, "unsafe") {
					t.Fatal("not an exact fenced failure", err)
				}
				return f.response(domain.ReportOutcome{Task: f.task, Run: domain.Run{ID: j.RunID, State: "failed"}, Accepted: true}, nil)
			})
			status, err := f.engine.Step(t.Context(), false)
			if err == nil || reports != 1 || status.ControllerRecovery != nil || f.executor.invocations.Load() != 0 {
				t.Fatal(err, reports, status.ControllerRecovery)
			}
			saved, err := f.engine.State.Journal(t.Context(), j.ID)
			if err != nil || saved.State != "done" || !bytes.Equal(saved.Reply, j.Reply) {
				t.Fatal("lost original evidence", err)
			}
		})
	}
}

func TestControllerOptionalPreferenceCannotBlockMandatorySettlement(t *testing.T) {
	f := newPushFixture(t)
	j := retainedControllerReply(t, f, provider.Reply{Outcome: "completed", Summary: "finished", Preferences: &provider.PreferenceChoice{Provider: "codex", Model: "fixture", Reason: "optional"}})
	settled, attempted := false, false
	f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/v1/tasks/"+j.TaskID+"/report" {
			settled = true
			return f.response(domain.ReportOutcome{Task: f.task, Run: domain.Run{ID: j.RunID, State: "completed"}, Accepted: true}, nil)
		}
		if !settled {
			t.Fatal("preference preceded settlement")
		}
		attempted = true
		return nil, errors.New("unavailable catalog")
	})
	status, err := f.engine.Step(t.Context(), false)
	if err != nil || !settled || !attempted || status.PendingReports != 0 || status.ControllerRecovery != nil {
		t.Fatal(err, status, settled, attempted)
	}
}

func TestControllerReportMismatchSurvivesRestart(t *testing.T) {
	f := newPushFixture(t)
	ctx := t.Context()
	now := time.Now()
	f.engine.Now = func() time.Time { return now }
	j := retainedControllerReply(t, f, provider.Reply{Outcome: "paused", Summary: "private_result"})
	calls := 0
	var pinned []byte
	match := false
	f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/v1/tasks/"+j.TaskID+"/report" {
			t.Fatalf("unexpected action %s", req.URL.Path)
		}
		calls++
		body, err := io.ReadAll(req.Body)
		if err != nil {
			t.Fatal(err)
		}
		if calls == 1 {
			pinned = body
		} else if !bytes.Equal(pinned, body) {
			t.Fatal("changed report after missing receipt")
		}
		id := "run_other"
		if match {
			id = j.RunID
		}
		return f.response(domain.ReportOutcome{Task: f.task, Run: domain.Run{ID: id, State: "paused"}, Accepted: true}, nil)
	})
	for _, want := range []int{1, 2, 2, 3, 3, 3} {
		if want == 3 {
			now = now.Add(time.Hour)
		}
		old := f.engine
		f.engine = New(old.Config, "", old.Client, old.State, old.Executor)
		f.engine.Now = func() time.Time { return now }
		status, err := f.engine.Step(ctx, false)
		r := status.ControllerRecovery
		if status.Health == nil || status.Health.JournalID != j.ID || status.Health.Blocker != "report-pending" {
			t.Fatal("missing pending report observation", status.Health)
		}
		if err == nil || calls != want || status.PendingReports != 1 || r == nil || r.Attempts != want || r.Intervention != (want == 3) || r.Limit != 3 {
			t.Fatal("wrong retained report guard", calls, want, r, err)
		}
		data, _ := json.Marshal(r)
		if bytes.Contains(data, []byte(j.ID)) || bytes.Contains(data, []byte("private_result")) {
			t.Fatal("private journal data disclosed")
		}
	}
	match = true
	// Explicit work run can recheck the pinned receipt, never the provider.
	status, err := f.engine.Step(ctx, true)
	if err != nil || calls != 4 || f.executor.invocations.Load() != 0 || status.PendingReports != 0 || status.ControllerRecovery != nil {
		t.Fatal(err, calls, status)
	}
}

func TestControllerPartialEffectsAndBudgetReset(t *testing.T) {
	f := newPushFixture(t)
	ctx := t.Context()
	f.engine.Config.ControllerLimits = &config.ControllerLimits{Deterministic: 1}
	j := retainedControllerReply(t, f, provider.Reply{Outcome: "completed", Decision: "accept", Summary: "invalid"})
	key := "proposal:" + j.ID + ".question0"
	if err := f.engine.State.Put(ctx, key, proposal{Body: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		t.Fatalf("replaced a partial operation with %s", req.URL.Path)
		return nil, nil
	})
	status, err := f.engine.Step(ctx, false)
	if err == nil || status.ControllerRecovery == nil || !status.ControllerRecovery.Intervention {
		t.Fatal(err, status)
	}
	saved, err := f.engine.State.Journal(ctx, j.ID)
	if err != nil || saved.State != "reply-prepared" || saved.Report != nil {
		t.Fatal("partial evidence overwritten")
	}
	if err := f.engine.State.Put(ctx, key, proposal{Body: json.RawMessage(`{}`), Result: json.RawMessage(`{"id":"receipt"}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.controllerGate(ctx, f.engine.Config, false); err != nil {
		t.Fatal("new receipt ignored", err)
	}
}

func TestControllerTransientCooldownRetainsExactReport(t *testing.T) {
	f := newPushFixture(t)
	ctx := t.Context()
	now := time.Now()
	f.engine.Now = func() time.Time { return now }
	f.engine.Config.ControllerLimits = &config.ControllerLimits{Transient: 2}
	j := retainedControllerReply(t, f, provider.Reply{Outcome: "completed", Summary: "done"})
	calls := 0
	f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls <= 2 {
			return nil, errors.New("disconnect")
		}
		return f.response(domain.ReportOutcome{Task: f.task, Run: domain.Run{ID: j.RunID, State: "completed"}, Accepted: true}, nil)
	})
	for range 4 {
		status, err := f.engine.Step(ctx, false)
		if err == nil || status.ControllerRecovery == nil || status.ControllerRecovery.Class != config.Transient {
			t.Fatal(err, status)
		}
	}
	if calls != 2 {
		t.Fatal("hot loop", calls)
	}
	now = now.Add(301 * time.Second)
	if s, err := f.engine.Step(ctx, false); err != nil || calls != 3 || s.PendingReports != 0 || f.executor.invocations.Load() != 0 {
		t.Fatal(err, calls)
	}
}

func TestControllerOfflineRejectionWaitsForReportReceipt(t *testing.T) {
	f := newPushFixture(t)
	f.engine.Config.ControllerLimits = &config.ControllerLimits{Deterministic: 1}
	j := retainedControllerReply(t, f, provider.Reply{Outcome: "completed", Decision: "accept", Summary: "invalid"})
	calls := 0
	f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		var report domain.ReportRequest
		if err := json.NewDecoder(req.Body).Decode(&report); err != nil || report.RunID != j.RunID || report.Outcome != "failed" || report.SafeToRetry {
			t.Fatal(err, report.Outcome)
		}
		calls++
		if calls == 1 {
			return nil, errors.New("lost acknowledgement")
		}
		return f.response(domain.ReportOutcome{Task: f.task, Run: domain.Run{ID: j.RunID, State: "failed"}, Accepted: true}, nil)
	})
	status, err := f.engine.Step(t.Context(), false)
	if err == nil || status.ControllerRecovery == nil || status.ControllerRecovery.Class != config.Transient || status.ControllerRecovery.Intervention {
		t.Fatal(err, status)
	}
	status, err = f.engine.Step(t.Context(), false)
	if calls != 2 || status.PendingReports != 0 || err != nil || status.ControllerRecovery != nil || f.executor.invocations.Load() != 0 {
		t.Fatal(err, status)
	}
}

func TestControllerBlankCheckpointAndMalformedOptionalModel(t *testing.T) {
	f := newPushFixture(t)
	j := retainedControllerReply(t, f, provider.Reply{Outcome: "paused", Summary: "interrupted", SafeToRetry: true, Checkpoint: " \t ", Preferences: &provider.PreferenceChoice{}})
	f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		var report domain.ReportRequest
		if err := json.NewDecoder(req.Body).Decode(&report); err != nil || report.Outcome != "paused" || report.Checkpoint != j.ID || report.SafeToRetry {
			t.Fatal("unsafe pause", err)
		}
		return f.response(domain.ReportOutcome{Task: f.task, Run: domain.Run{ID: j.RunID, State: "paused"}, Accepted: true}, nil)
	})
	if s, err := f.engine.Step(t.Context(), false); err != nil || s.LastReport == nil || !s.LastReport.Accepted {
		t.Fatal(err, s)
	}
	if f.executor.checks.Load() != 0 {
		t.Fatal("invalid choice was applied")
	}
}

func TestControllerLateTextValidationIsolatesOnlyUnappliedWork(t *testing.T) {
	for _, partial := range []bool{false, true} {
		f := newPushFixture(t)
		ctx := t.Context()
		j := savePreparedReview(t, f.engine, Launch{Phase: "research", Task: &f.task, AgentID: f.me.ID, Project: &f.project}, provider.Reply{Outcome: "researched", Summary: "inspect", Questions: []provider.Question{{Body: "First?"}, {Body: "Ask @{missing-name}?"}}})
		if partial {
			if err := f.engine.State.Put(ctx, "proposal:"+j.ID+".question0", proposal{Body: json.RawMessage(`{}`)}); err != nil {
				t.Fatal(err)
			}
		}
		status, err := f.engine.Step(ctx, false)
		if err == nil || f.executor.invocations.Load() != 0 || f.counts["POST /v1/tasks/"+j.TaskID+"/entries"] != 0 {
			t.Fatal("unexpected effect", err)
		}
		saved, err := f.engine.State.Journal(ctx, j.ID)
		if err != nil {
			t.Fatal(err)
		}
		if partial {
			if saved.State != "reply-prepared" || status.ControllerRecovery == nil || len(status.TextResponseBlocks) > 0 {
				t.Fatal("ambiguous work released")
			}
		} else if saved.State != "reply-rejected" || status.ControllerRecovery != nil || len(status.TextResponseBlocks) != 1 || status.TextResponseBlocks[0].State != "retry-wait" {
			t.Fatal("unapplied work was not isolated", saved.State, status)
		}
	}
}
