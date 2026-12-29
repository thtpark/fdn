package work

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
)

// Model a successful local invocation whose control connection disappears
// before the provider exits. No usage upload may precede durable evidence.
func TestOfflineCompletionPrecedesAccountingAndReplaysWithoutInference(t *testing.T) {
	f := newPushFixture(t)
	ctx := context.Background()
	e := f.engine
	task := f.task
	launch := Launch{Task: &task, Phase: domain.ExecutionRun}
	encoded, err := json.Marshal(launch)
	if err != nil {
		t.Fatal(err)
	}
	j := local.Journal{ID: "invocation_offline", Provider: "codex", Model: "model", Kind: domain.ExecutionRun,
		TaskID: task.ID, RunID: task.ActiveRun.ID, Token: domain.NewToken(), SpecGeneration: task.SpecGeneration, State: "invoking", Context: encoded, CreatedAt: time.Now().Unix()}
	if err := e.State.SaveJournal(ctx, j); err != nil {
		t.Fatal(err)
	}
	reply := provider.Reply{Outcome: "completed", Summary: "Local edits finished while disconnected", Evidence: []string{"Local tests passed"}}
	var calls []string
	var first []byte
	online := false
	e.Client.HTTP.Transport = pushRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case api.Path("tasks", task.ID, "report"):
			calls = append(calls, "report")
			body, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			if !online {
				first = bytes.Clone(body)
				return nil, errors.New("temporary network loss")
			}
			if !bytes.Equal(body, first) {
				t.Fatal("reconnect changed the exact report")
			}
			return f.response(domain.ReportOutcome{Task: domain.Task{ID: task.ID, Status: domain.Completed}, Run: domain.Run{ID: j.RunID, State: "completed"}, Accepted: true}, nil)
		case api.Path("agents", f.me.ID, "usage"):
			calls = append(calls, "usage")
			if !online {
				t.Fatal("network accounting preceded a durable result")
			}
		}
		return f.RoundTrip(req)
	})
	e.recordInvocationUsage(ctx, j, 200, reply, nil, nil, nil, time.Second)
	if len(calls) != 0 {
		t.Fatal(calls)
	}
	var usage []domain.UsageReportRequest
	if ok, err := e.State.Get(ctx, pendingUsageReportsKey, &usage); err != nil || !ok || len(usage) != 1 {
		t.Fatal("no retained usage", ok, err, len(usage))
	}
	j.Reply, err = json.Marshal(reply)
	if err != nil {
		t.Fatal(err)
	}
	j.State = "reply-prepared"
	if err := e.State.SaveJournal(ctx, j); err != nil {
		t.Fatal(err)
	}
	if err := e.finishExecution(ctx, &j, launch, reply); err == nil {
		t.Fatal("offline report unexpectedly accepted")
	}
	pending, err := e.State.Outbox(ctx)
	if err != nil || len(pending) != 1 || !bytes.Equal(pending[0].Body, first) {
		t.Fatal("offline result not preserved", err)
	}
	var proposal domain.ReportRequest
	if err := json.Unmarshal(first, &proposal); err != nil || proposal.Summary != reply.Summary || proposal.RunID != j.RunID || proposal.Outcome != "completed" {
		t.Fatal("wrong retained outcome", err)
	}
	online = true
	if handled, err := e.reconcile(ctx, false); !handled || err != nil {
		t.Fatal("reconcile", handled, err)
	}
	if !slices.Equal(calls, []string{"report", "report", "usage"}) || f.executor.invocations.Load() != 0 {
		t.Fatal(calls)
	}
	if pending, err = e.State.Outbox(ctx); err != nil || len(pending) != 0 {
		t.Fatal("report not acknowledged", err)
	}
	if _, err = e.State.Get(ctx, pendingUsageReportsKey, &usage); err != nil || len(usage) != 0 {
		t.Fatal("usage not acknowledged", err)
	}
	final, err := e.State.Journal(ctx, j.ID)
	if err != nil || final.State != "done" || !bytes.Equal(final.Reply, j.Reply) {
		t.Fatal("wrong journal after reconnection", err)
	}
}
