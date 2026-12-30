//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
)

// Hold the worker's long poll until the provider has started. The outage
// then covers every worker request, including resync and result delivery.
// The Founder's separate client remains connected throughout.
type interruptedAuthorityTransport struct {
	base        http.RoundTripper
	interrupted chan struct{}
	resync      chan struct{}
	report      chan struct{}
}

func (t *interruptedAuthorityTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	updates := r.Method == http.MethodGet && r.URL.Path == "/v1/updates"
	if updates && r.URL.Query().Get("wait") == "true" {
		select {
		case <-t.interrupted:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	} else {
		select {
		case <-t.interrupted:
		default:
			return t.base.RoundTrip(r)
		}
		if updates {
			select {
			case t.resync <- struct{}{}:
			default:
			}
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/report") {
			select {
			case t.report <- struct{}{}:
			default:
			}
		}
	}
	return nil, errors.New("synthetic authority stream interruption")
}

func TestInterruptedExecutionReconcilesAfterReconnect(t *testing.T) {
	for _, scenario := range []string{"completed-offline", "stopped-by-founder"} {
		t.Run(scenario, func(t *testing.T) {
			h := newHarness(t)
			x := &executor{}
			engine := newEngine(t, h, x)
			task := readyForEngine(t, h, engine)
			skipHealthOnboarding(t, engine)
			if _, err := engine.Step(t.Context(), false); err != nil {
				t.Fatal(err)
			}
			transport := &interruptedAuthorityTransport{
				base: fixtureTransport(t, h.worker), interrupted: make(chan struct{}),
				resync: make(chan struct{}, 1), report: make(chan struct{}, 1),
			}
			setFixtureTransport(t, h.worker, transport)
			x.entered, x.block = make(chan struct{}), make(chan struct{})
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- engine.Serve(ctx, nil) }()
			t.Cleanup(func() {
				cancel()
				select {
				case err := <-done:
					if err != nil {
						t.Error(err)
					}
				case <-time.After(10 * time.Second):
					t.Error("controller did not join after authority interruption")
				}
			})
			await := func(c <-chan struct{}, what string) {
				t.Helper()
				select {
				case <-c:
				case <-time.After(15 * time.Second):
					t.Fatal("timed out waiting for", what)
				}
			}
			fetch := func() domain.Task {
				t.Helper()
				current, err := api.Call[domain.Task](ctx, h.founder, "GET", api.Path("tasks", task.ID), nil)
				if err != nil {
					t.Fatal(err)
				}
				return current
			}
			await(x.entered, "coding provider start")
			close(transport.interrupted)
			// Wait for a failed reconnect, not an arbitrary sleep, before
			// completing the local invocation or changing its authority.
			await(transport.resync, "worker resync during outage")
			current := fetch()
			if current.Status != domain.Running || current.ActiveRun == nil || x.count("execution") != 1 {
				t.Fatal("connection loss changed task ownership")
			}
			runID := current.ActiveRun.ID
			if scenario == "completed-offline" {
				close(x.block)
				await(transport.report, "offline report attempt")
				items, err := engine.State.Outbox(ctx)
				if err != nil || len(items) != 1 {
					t.Fatal("missing durable offline result", err)
				}
				var report domain.ReportRequest
				if err := json.Unmarshal(items[0].Body, &report); err != nil || report.RunID != runID || report.Outcome != "completed" {
					t.Fatal("transport loss stopped the provider or replaced its result", err)
				}
			} else {
				if items, err := engine.State.Outbox(ctx); err != nil || len(items) != 0 {
					t.Fatal("provider stopped before the explicit stop request", err)
				}
				h.change(t, h.founder, task.ID, "stop", nil)
				// Keep the provider blocked. Only a real cancellation
				// during revalidation can end the provider in this case.
			}
			setFixtureTransport(t, h.worker, transport.base)
			deadline := time.Now().Add(15 * time.Second)
			for {
				current = fetch()
				items, err := engine.State.Outbox(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if current.ActiveRun == nil && len(items) == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("reconnect did not settle the original run and acknowledge its report")
				}
				time.Sleep(20 * time.Millisecond)
			}
			runs, err := api.Call[[]domain.Run](ctx, h.founder, "GET", api.Path("tasks", task.ID, "runs"), nil)
			if err != nil || len(runs) != 1 || runs[0].ID != runID || x.count("execution") != 1 ||
				strings.Contains(runs[0].Summary, "synthetic authority stream") {
				t.Fatal("reconnect repeated execution, lost the run or exposed a transport error", err)
			}
			if scenario == "completed-offline" {
				if current.Status != domain.Completed || current.ResultGeneration != 1 || current.Result == nil ||
					current.Result.RunID != runID || runs[0].State != "completed" || runs[0].Summary != "exact context reviewed" {
					t.Fatal("offline completion was not accepted exactly once")
				}
			} else if current.Status != domain.Paused || !current.UnsafeRetry || current.Result != nil || runs[0].State != "stale" {
				t.Fatal("a real stop must fence the disconnected execution", current.Status, runs[0].State)
			}
		})
	}
}
