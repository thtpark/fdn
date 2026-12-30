package work

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
)

func TestRecoveryScanChecksExactResultBeforeLoadingDiscussion(t *testing.T) {
	for _, tc := range []struct {
		name, retained, source string
		held                   bool
	}{
		{"matched", "run_review", "run_interrupted", true},
		{"older execution", "run_review", "run_older", false},
		{"different review", "run_other", "run_interrupted", false},
		{"corrective review authorized", "", "run_interrupted", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := sharedAuthorityFixture(t)
			task := f.task
			task.Status, task.ActiveRun, task.UnsafeRetry = domain.Paused, nil, true
			task.Waiting = &domain.Waiting{Kind: "retry"}
			task.LastRunID, task.RecoveryRunID, task.RecoveryAttempts = "run_interrupted", tc.retained, 1
			review := domain.Run{ID: "run_review", TaskID: task.ID, SourceRunID: tc.source,
				Kind: domain.RecoveryRun, State: "paused", Summary: "private diagnostic"}
			runReads := 0
			f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/v1/tasks":
					if r.URL.Query().Get("status") == "paused" {
						return f.response(domain.Page[domain.Task]{Items: []domain.Task{task}}, nil)
					}
				case api.Path("tasks", task.ID, "runs"):
					runReads++
					return f.response([]domain.Run{review}, nil)
				}
				return f.RoundTrip(r)
			})
			st, err := f.engine.Step(context.Background(), false)
			if err != nil || len(st.Blockers) != 1 || st.Blockers[0].TaskID != task.ID ||
				st.Blockers[0].Code != domain.Prerequisite || f.executor.checks.Load() != 0 || f.executor.invocations.Load() != 0 {
				t.Fatalf("unexpected recovery scan: %+v %v", st, err)
			}
			reason := st.Blockers[0].Reason
			if tc.held {
				if runReads != 1 || f.counts["GET "+api.Path("projects", task.ProjectID)] != 0 ||
					f.counts["GET "+api.Path("tasks", task.ID, "entries")] != 0 ||
					!strings.Contains(reason, "already has a recovery result") || strings.Contains(reason, review.Summary) {
					t.Fatalf("held result loaded extra context or disclosed its contents: %q, reads %d, %v", reason, runReads, f.counts)
				}
				return
			}
			// Only the review is in history. Ordinary admission must still verify the
			// interrupted execution and stop when that evidence is missing.
			if !strings.Contains(reason, "exact current interrupted execution") || (tc.retained == "" && runReads != 1) {
				t.Fatalf("unrelated review displaced the source check: %q, reads %d", reason, runReads)
			}
		})
	}
}

func TestRecoveryScanRechecksPriorResultAtAdmission(t *testing.T) {
	f := sharedAuthorityFixture(t)
	task := f.task
	task.Status, task.ActiveRun, task.UnsafeRetry = domain.Paused, nil, true
	task.Waiting = &domain.Waiting{Kind: "retry"}
	task.LastRunID, task.RecoveryRunID = "run_current", "run_review"
	readCount := 0
	f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == api.Path("tasks", task.ID, "runs") {
			readCount++
			if readCount == 1 {
				return f.response([]domain.Run{}, nil)
			}
			return f.response([]domain.Run{{ID: task.RecoveryRunID, TaskID: task.ID, SourceRunID: task.LastRunID,
				Kind: domain.RecoveryRun, State: "failed"}}, nil)
		}
		return f.RoundTrip(r)
	})
	ctx := context.Background()
	task.RecoveryAttempts = domain.MaxTaskRecoveries
	if err := f.engine.scheduledRecoveryEligibility(ctx, task); err == nil || readCount != 0 {
		t.Fatal("local budget must take precedence over a retained result", err, readCount)
	}
	task.RecoveryAttempts = 1
	if err := f.engine.scheduledRecoveryEligibility(ctx, task); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.taskRecoveryContext(ctx, task); err == nil || !strings.Contains(err.Error(), "already has a recovery result") || readCount != 2 {
		t.Fatal("a newly visible review must stop admission", err, readCount)
	}
}
