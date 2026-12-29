package work

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/process"
	"github.com/thtpark/fdn/internal/provider"
)

func claimedExecution(f *pushFixture) *executionAuthority {
	f.task.Status = domain.Running
	active := f.task.ActiveRun
	active.Kind, active.Attempt = domain.ExecutionRun, 1
	return &executionAuthority{run: domain.Run{ID: active.ID, Kind: active.Kind, Attempt: active.Attempt,
		TaskID: f.task.ID, AgentID: active.AgentID, SpecGeneration: active.SpecGeneration, ProjectEpoch: f.project.Epoch}}
}

func guardClaimedExecution(t *testing.T, f *pushFixture, ctx context.Context, cancel context.CancelCauseFunc) *executionAuthority {
	t.Helper()
	execution := claimedExecution(f)
	if err := f.engine.guardTask(ctx, cancel, f.task, false, execution); err != nil {
		t.Fatal(err)
	}
	return execution
}

func TestExecutionContinuityRevalidatesSameCursorAfterRepeatedOutages(t *testing.T) {
	f := sharedAuthorityFixture(t)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	wire := domain.Page[domain.Update]{NextCursor: "cursor_0"}
	wake := make(chan struct{}, 1)
	if err := f.engine.receiveUpdates(ctx, wire, true, wake, nil); err != nil {
		t.Fatal(err)
	}
	execution := guardClaimedExecution(t, f, ctx, cancel)
	execution.started.Store(true)
	for i := 2; i <= 4; i++ {
		f.engine.setFeedOnline(false)
		if ctx.Err() != nil {
			t.Fatal("running provider interrupted", context.Cause(ctx))
		}
		if err := f.engine.guardTask(t.Context(), func(error) {}, f.task, false, &executionAuthority{run: execution.run}); err == nil || domain.AsFault(err).Code != domain.Unavailable {
			t.Fatal("offline admission", err)
		}
		if err := f.engine.receiveUpdates(ctx, wire, true, wake, nil); err != nil {
			t.Fatal(err)
		}
		eventuallyPush(t, func() bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.counts["GET /v1/tasks/task_push"] == i && f.counts["GET /v1/projects/project_push"] == i && f.counts["GET /v1/me"] == i
		})
	}
	f.engine.setFeedOnline(false)
	cancel(context.Canceled)
	if !errors.Is(context.Cause(ctx), context.Canceled) {
		t.Fatal("local cancellation did not win", context.Cause(ctx))
	}
}

func TestExecutionContinuityRevocationAtReconnect(t *testing.T) {
	for _, item := range []struct {
		name   string
		mutate func(*pushFixture)
	}{
		{"stop", func(f *pushFixture) { f.task.ActiveRun.StopRequested = true }},
		{"paused", func(f *pushFixture) { f.task.Status = domain.Paused }},
		{"ownership", func(f *pushFixture) { f.task.ActiveRun.AgentID = "another_agent" }},
		{"attempt", func(f *pushFixture) { f.task.ActiveRun.Attempt++ }},
		{"spec", func(f *pushFixture) { f.task.SpecGeneration++ }},
		{"scope", func(f *pushFixture) { f.task.WorkspaceRef = "other" }},
		{"replacement-approval", func(f *pushFixture) { f.project.Epoch++; f.task.Readiness.ProjectEpoch++ }},
		{"archived", func(f *pushFixture) { f.project.Archived = true }},
		{"mode", func(f *pushFixture) { f.me.Mode = "manual" }},
		{"banned", func(f *pushFixture) { f.me.Banned = true }},
	} {
		t.Run(item.name, func(t *testing.T) {
			f := sharedAuthorityFixture(t)
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			execution := guardClaimedExecution(t, f, ctx, cancel)
			execution.started.Store(true)
			f.engine.setFeedOnline(false)
			f.mu.Lock()
			item.mutate(f)
			f.mu.Unlock()
			f.engine.setFeedOnline(true)
			awaitAuthorityCancellation(t, ctx)
			if code := domain.AsFault(context.Cause(ctx)).Code; code != domain.Conflict && code != domain.Denied {
				t.Fatal("unexpected cause", context.Cause(ctx))
			}
		})
	}
}

func TestExecutionContinuityRetriesFailedSnapshotWithoutFurtherUpdates(t *testing.T) {
	f := sharedAuthorityFixture(t)
	var outage atomic.Bool
	f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/v1/projects/project_push" && outage.CompareAndSwap(true, false) {
			return nil, errors.New("connection reset")
		}
		return f.RoundTrip(req)
	})
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	execution := guardClaimedExecution(t, f, ctx, cancel)
	execution.started.Store(true)
	outage.Store(true)
	f.engine.invalidateAuthority(domain.Update{Topic: "project", ProjectID: f.project.ID})
	eventuallyPush(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.counts["GET /v1/me"] == 2 && f.counts["GET /v1/tasks/task_push"] == 3
	})
	if ctx.Err() != nil {
		t.Fatal(context.Cause(ctx))
	}
	f.engine.stopFeed(domain.Fail(domain.Denied, "revoked"))
	awaitAuthorityCancellation(t, ctx)
	if domain.AsFault(context.Cause(ctx)).Code != domain.Denied {
		t.Fatal(context.Cause(ctx))
	}
}

func TestExecutionContinuityScopedFeedResync(t *testing.T) {
	f := newPushFixture(t)
	var dropped atomic.Bool
	drop := make(chan struct{})
	f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/v1/updates" && req.URL.Query().Get("wait") == "true" && dropped.CompareAndSwap(false, true) {
			select {
			case <-req.Context().Done():
				return nil, req.Context().Err()
			case <-drop:
				return nil, errors.New("connection reset")
			}
		}
		return f.RoundTrip(req)
	})
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	execution := guardClaimedExecution(t, f, ctx, cancel)
	execution.started.Store(true)
	f.mu.Lock()
	f.me.Active = false
	f.mu.Unlock()
	close(drop)
	eventuallyPush(t, func() bool { return ctx.Err() != nil })
	if domain.AsFault(context.Cause(ctx)).Code != domain.Denied {
		t.Fatal("missed revocation at reconnect", context.Cause(ctx))
	}
}

func TestExecutionContinuityBoundConversationRevokedAtReconnect(t *testing.T) {
	f := sharedAuthorityFixture(t)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	execution := guardClaimedExecution(t, f, ctx, cancel)
	msg := domain.Message{ID: "message_test", Kind: "direct", State: "pending", RecipientID: f.me.ID, ResponseRequest: true, Revision: 1}
	f.messages[msg.ID] = msg
	action := conversationAction{ID: "action_test", Source: Launch{Message: &msg}}
	if err := f.engine.State.Put(ctx, "conversation-action:"+action.ID, action); err != nil {
		t.Fatal(err)
	}
	if err := f.engine.guardConversationAction(ctx, cancel, Launch{ConversationID: action.ID}, execution); err != nil {
		t.Fatal(err)
	}
	execution.started.Store(true)
	f.engine.setFeedOnline(false)
	if ctx.Err() != nil {
		t.Fatal("bound source guard canceled task", context.Cause(ctx))
	}
	f.mu.Lock()
	msg.Revision++
	f.messages[msg.ID] = msg
	f.mu.Unlock()
	f.engine.setFeedOnline(true)
	awaitAuthorityCancellation(t, ctx)
	if domain.AsFault(context.Cause(ctx)).Code != domain.Conflict {
		t.Fatal("source change lost", context.Cause(ctx))
	}
}

type disconnectedRunner struct{ e *Engine }

func (r disconnectedRunner) Run(ctx context.Context, spec process.Spec) error {
	if err := spec.Started(1234); err != nil {
		return err
	}
	r.e.setFeedOnline(false)
	<-ctx.Done()
	return ctx.Err()
}

func TestExecutionContinuityWatchdogRemainsBounded(t *testing.T) {
	f := sharedAuthorityFixture(t)
	bounded, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	ctx, cancel := context.WithCancelCause(bounded)
	defer cancel(nil)
	execution := guardClaimedExecution(t, f, ctx, cancel)
	manager := provider.New(f.engine.Config)
	manager.Runner = disconnectedRunner{f.engine}
	_, err := manager.Invoke(ctx, provider.Invocation{ID: "invocation_outage", Provider: "codex", Path: "/synthetic/provider", Prompt: "fixture", Workspace: t.TempDir(),
		Coding: true, TaskID: f.task.ID, RunID: execution.run.ID, Timeout: 100 * time.Millisecond, StallTimeout: 100 * time.Millisecond, MaxTimeout: 100 * time.Millisecond,
		Started: func(int) error { execution.started.Store(true); return nil }})
	if provider.ProviderFailureStage(err) != provider.StageStalled || ctx.Err() != nil {
		t.Fatal("offline watchdog", err, context.Cause(ctx))
	}
}

type disconnectedExecutor struct {
	*pushExecutor
	e                         *Engine
	fail, retainedBeforeCheck bool
}

func (x *disconnectedExecutor) Check(ctx context.Context, name string) (provider.Health, error) {
	if x.fail && x.invocations.Load() > 0 {
		pending, err := x.e.State.Outbox(ctx)
		x.retainedBeforeCheck = err == nil && len(pending) == 1
	}
	return x.pushExecutor.Check(ctx, name)
}

func (x *disconnectedExecutor) Invoke(ctx context.Context, inv provider.Invocation) (provider.Reply, error) {
	x.invocations.Add(1)
	if err := inv.Started(1234); err != nil {
		return provider.Reply{}, err
	}
	x.e.setFeedOnline(false)
	if x.fail {
		return provider.Reply{}, errors.New("provider failed offline")
	}
	return provider.Reply{Outcome: "completed", Summary: "Done", Evidence: []string{"Tested"}}, ctx.Err()
}

func TestExecutionContinuityRealClaimAndProviderStart(t *testing.T) {
	for _, outcome := range []string{"completed", "failed"} {
		t.Run(outcome, func(t *testing.T) {
			f := sharedAuthorityFixture(t)
			ctx := t.Context()
			e := f.engine
			e.Config.Mode, e.Config.Provider = "ai", "codex"
			binding, err := e.State.BindWorkspace(ctx, t.TempDir(), true, 600, nil)
			if err != nil {
				t.Fatal(err)
			}
			f.task.WorkspaceRef = binding.Ref
			task := f.task
			task.ActiveRun = nil
			execution := claimedExecution(f)
			executor := &disconnectedExecutor{pushExecutor: f.executor, e: e, fail: outcome == "failed"}
			e.Executor = executor
			var report domain.ReportRequest
			e.Client.HTTP.Transport = pushRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case api.Path("tasks", task.ID, "claim"):
					return f.response(execution.run, nil)
				case api.Path("tasks", task.ID, "report"):
					if err := json.NewDecoder(req.Body).Decode(&report); err != nil {
						return nil, err
					}
					return f.response(domain.ReportOutcome{Task: domain.Task{ID: task.ID, Status: domain.Completed}, Run: domain.Run{ID: execution.run.ID, State: outcome}, Accepted: true}, nil)
				}
				return f.RoundTrip(req)
			})
			err = e.execute(ctx, e.Config, task, Launch{AgentID: f.me.ID, Task: &task, Project: &f.project}, false)
			if (err != nil) != executor.fail || f.executor.invocations.Load() != 1 || report.Outcome != outcome || report.RunID != execution.run.ID {
				t.Fatal("provider continuity", err, report.Outcome, f.executor.invocations.Load())
			}
			if executor.fail && !executor.retainedBeforeCheck {
				t.Fatal("provider health check ran before failure was durable")
			}
		})
	}
}

func claimedVerification(f *pushFixture) *executionAuthority {
	a := claimedExecution(f)
	f.task.Status, f.task.AssigneeID = domain.Completed, "agent_author"
	f.task.Result = &domain.Result{RunID: "run_author", SpecGeneration: f.task.SpecGeneration}
	f.task.ActiveRun.Kind, a.run.Kind = domain.VerificationRun, domain.VerificationRun
	a.run.ResultGeneration, a.run.DiscussionGeneration, a.run.AgentRevision = f.task.ResultGeneration, f.task.DiscussionGeneration, f.me.Revision
	return a
}

func claimedRecovery(f *pushFixture) *executionAuthority {
	a := claimedExecution(f)
	f.task.Status, f.task.UnsafeRetry, f.task.Waiting = domain.Paused, true, &domain.Waiting{Kind: "retry"}
	f.task.ActiveRun.Kind, a.run.Kind = domain.RecoveryRun, domain.RecoveryRun
	f.task.LastRunID, f.task.RecoveryRunID = "run_prior", a.run.ID
	a.run.SourceRunID, a.run.DiscussionGeneration, a.run.AgentRevision = f.task.LastRunID, f.task.DiscussionGeneration, f.me.Revision
	return a
}

func TestExecutionContinuityOtherCodingAuthority(t *testing.T) {
	for _, tc := range []struct {
		name   string
		claim  func(*pushFixture) *executionAuthority
		revoke func(*pushFixture)
	}{
		{"verification-result", claimedVerification, func(f *pushFixture) { f.task.ResultGeneration++ }},
		{"verification-role", claimedVerification, func(f *pushFixture) { f.project.Delegates = nil }},
		{"recovery-source", claimedRecovery, func(f *pushFixture) { f.task.LastRunID = "replacement" }},
		{"recovery-discussion", claimedRecovery, func(f *pushFixture) { f.task.DiscussionGeneration++ }},
		{"recovery-identity", claimedRecovery, func(f *pushFixture) { f.me.Revision++ }},
		{"recovery-stop", claimedRecovery, func(f *pushFixture) { f.task.ActiveRun.StopRequested = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := sharedAuthorityFixture(t)
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			execution := tc.claim(f)
			task, project := f.task, f.project
			var err error
			if execution.run.Kind == domain.VerificationRun {
				err = f.engine.guardVerification(ctx, cancel, Launch{Task: &task, Project: &project}, execution)
			} else {
				err = f.engine.guardTask(ctx, cancel, task, false, execution)
			}
			if err != nil {
				t.Fatal(err)
			}
			execution.started.Store(true)
			f.engine.setFeedOnline(false)
			if ctx.Err() != nil {
				t.Fatal(context.Cause(ctx))
			}
			f.mu.Lock()
			tc.revoke(f)
			f.mu.Unlock()
			f.engine.setFeedOnline(true)
			awaitAuthorityCancellation(t, ctx)
			if code := domain.AsFault(context.Cause(ctx)).Code; code != domain.Conflict && code != domain.Denied {
				t.Fatal(context.Cause(ctx))
			}
		})
	}
}

func TestOfflineVerificationAndRecoveryDeferLiveChecks(t *testing.T) {
	for _, kind := range []string{domain.VerificationRun, domain.RecoveryRun} {
		t.Run(kind, func(t *testing.T) {
			f := sharedAuthorityFixture(t)
			e, ctx := f.engine, t.Context()
			binding, err := e.State.BindWorkspace(ctx, t.TempDir(), true, 600, nil)
			if err != nil {
				t.Fatal(err)
			}
			f.task.WorkspaceRef = binding.Ref
			launch := Launch{AgentID: f.me.ID, Task: &f.task, Project: &f.project, Phase: kind}
			reply := provider.Reply{Summary: "Validated locally", Evidence: []string{"Local check"}}
			j := local.Journal{ID: "invocation_check", RunID: f.task.ActiveRun.ID, Kind: kind, TaskID: f.task.ID, Token: domain.NewToken(), State: "reply-prepared",
				CreatedAt: time.Now().Unix(), WorkspaceRef: binding.Ref, SpecGeneration: f.task.SpecGeneration, DiscussionGeneration: f.task.DiscussionGeneration}
			want := "completed"
			source := domain.TaskSource{RepositoryID: "repo_check", Ref: "refs/heads/work", Commit: strings.Repeat("a", 40)}
			if kind == domain.VerificationRun {
				claimedVerification(f)
				f.task.ResultSource = &source
				reply.Outcome, reply.Decision = "reviewed", "accept"
				j.Claim = &domain.ClaimRequest{Kind: kind, ResultGeneration: f.task.ResultGeneration}
			} else {
				claimedRecovery(f)
				want = "reconciled"
				launch.Recovery = &TaskRecoveryContext{InspectionAuthorized: true, JoinedProcessVerified: true, FailuresRemaining: 1, SourceRun: domain.Run{ID: f.task.LastRunID}}
				reply.Outcome, reply.SafeToRetry = want, true
				reply.Recovery = &provider.RecoveryResult{InspectionID: "inspection_check"}
				receipt := RecoveryInspection{InspectionID: reply.Recovery.InspectionID, JournalID: j.ID, RunID: j.RunID, TaskID: j.TaskID, SourceRunID: f.task.LastRunID,
					SpecGeneration: j.SpecGeneration, WorkspaceRef: binding.Ref, Checks: []RecoveryInspectionCheck{{Kind: "absent", Path: filepath.Join(binding.Path, "expected_absent")}}}
				if err := e.State.Put(ctx, "recovery-inspection:"+receipt.InspectionID, receipt); err != nil {
					t.Fatal(err)
				}
			}
			j.Context, err = json.Marshal(launch)
			if err != nil {
				t.Fatal(err)
			}
			j.Reply, err = json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			if err := e.State.SaveJournal(ctx, j); err != nil {
				t.Fatal(err)
			}
			online := false
			var checks, reports, usage int
			if err := e.State.Put(ctx, pendingUsageReportsKey, []domain.UsageReportRequest{{}}); err != nil {
				t.Fatal(err)
			}
			var report domain.ReportRequest
			e.Client.HTTP.Transport = pushRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case api.Path("agents", f.me.ID, "usage"):
					if reports != 1 {
						t.Fatal("usage sent ahead of the pending result")
					}
					usage++
					return f.response(domain.UsageReportOutcome{}, nil)
				case api.Path("repositories", source.RepositoryID), "/v1/me":
					checks++
					if !online {
						return nil, errors.New("connection lost")
					}
					if req.URL.Path != "/v1/me" {
						return f.response(domain.HostedRepository{ID: source.RepositoryID, DefaultBranch: "main", Refs: []domain.GitRef{{Name: "refs/heads/main", Commit: source.Commit}}}, nil)
					}
				case api.Path("tasks", j.TaskID, "report"):
					reports++
					if err := json.NewDecoder(req.Body).Decode(&report); err != nil {
						return nil, err
					}
					return f.response(domain.ReportOutcome{Accepted: true, Task: f.task, Run: domain.Run{ID: j.RunID, State: report.Outcome}}, nil)
				}
				return f.RoundTrip(req)
			})
			if err := e.finishExecution(ctx, &j, launch, reply); err == nil || !authorityUnavailable(ctx, err) {
				t.Fatal("missing outage", err)
			}
			saved, err := e.State.Journal(ctx, j.ID)
			if err != nil || reports != 0 || saved.State != "reply-prepared" || !bytes.Equal(saved.Reply, j.Reply) || saved.Report != nil {
				t.Fatal("lost or downgraded pending reply", reports, saved.State, err)
			}
			online = true
			if handled, err := e.reconcile(ctx, false); !handled || err != nil {
				t.Fatal("reconcile", handled, err)
			}
			if reports != 1 || usage != 1 || checks != 2 || report.Outcome != want || report.Decision != reply.Decision || report.RunID != j.RunID || f.executor.invocations.Load() != 0 {
				t.Fatal("unexpected replay", reports, checks, report.Outcome, report.Decision)
			}
		})
	}
}

func TestExecutionContinuityDaemonWatchRevalidatesAfterTransportLoss(t *testing.T) {
	f := sharedAuthorityFixture(t)
	e := f.engine
	ctx, stop := context.WithCancel(t.Context())
	ready, done := make(chan struct{}), make(chan struct{})
	go func() { defer close(done); e.watch(ctx, make(chan struct{}, 1), ready, nil) }()
	defer func() { stop(); <-done }()
	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		t.Fatal("watch did not start")
	}
	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	execution := guardClaimedExecution(t, f, runCtx, cancel)
	execution.started.Store(true)
	other, closeOther := context.WithCancelCause(ctx)
	defer closeOther(nil)
	if err := e.guardAuthority(other, closeOther, &authoritySubscription{modeOnly: true}, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.disconnect = true
	close(f.changed)
	f.changed = make(chan struct{})
	f.mu.Unlock()
	awaitAuthorityCancellation(t, other)
	if !errors.Is(context.Cause(other), errAuthorityFeedInterrupted) || runCtx.Err() != nil {
		t.Fatal("incorrect outage scope", context.Cause(other), context.Cause(runCtx))
	}
	f.mu.Lock()
	f.disconnect = false
	f.me.Mode = "manual"
	f.mu.Unlock()
	eventuallyPush(t, func() bool { return runCtx.Err() != nil })
	if domain.AsFault(context.Cause(runCtx)).Code != domain.Denied {
		t.Fatal("unchanged cursor hid mode change", context.Cause(runCtx))
	}
}
