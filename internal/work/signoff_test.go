package work

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

type signoffTransport struct {
	*pushFixture
	agents []domain.Agent
}

func (r *signoffTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet && req.URL.Path == "/v1/agents" {
		return r.response(r.agents, nil)
	}
	return r.pushFixture.RoundTrip(req)
}

func newSignoffTransport(t *testing.T) *signoffTransport {
	const founder, lead, peer = "agent_founder", "agent_lead", "agent_peer"
	f := newPushFixture(t)
	f.project.ID = domain.FoundationProjectID
	f.project.Delegates = []string{lead, f.me.ID}
	f.task.ProjectID, f.task.ActiveRun, f.task.Readiness = f.project.ID, nil, nil
	f.task.Description, f.task.AcceptanceCriteria = "Improve routing", "Test delivery"
	f.task.Policy.IndependentReadiness = true
	r := &signoffTransport{pushFixture: f, agents: []domain.Agent{
		{ID: founder, Active: true, Founder: true, Mode: "manual"},
		{ID: lead, Active: true, Mode: "ai"},
		{ID: peer, Active: true, Mode: "ai"}, f.me,
	}}
	f.engine.Client.HTTP.Transport = r
	return r
}

func TestReadinessNotificationRouting(t *testing.T) {
	const founder, lead, peer = "agent_founder", "agent_lead", "agent_peer"
	for _, tc := range []struct {
		name   string
		change func(*signoffTransport)
		want   []string
	}{
		{"delegate", nil, []string{lead}},
		{"two-delegates", func(r *signoffTransport) {
			r.project.Delegates = append(r.project.Delegates, peer)
		}, []string{lead, peer}},
		{"named-founder", func(r *signoffTransport) {
			r.task.Policy.RequiredActors = []string{founder}
		}, []string{founder}},
		{"named-both", func(r *signoffTransport) {
			r.task.Policy.RequiredActors = []string{lead, founder}
		}, []string{founder, lead}},
		{"manual", func(r *signoffTransport) {
			r.agents[1].Mode = "manual"
		}, []string{founder, lead}},
		{"stale", func(r *signoffTransport) {
			r.agents[1].Status = &domain.AgentTextStatus{Stale: true}
		}, []string{founder, lead}},
		{"inactive", func(r *signoffTransport) {
			r.agents[1].Active = false
		}, []string{founder}},
		{"banned", func(r *signoffTransport) {
			r.agents[1].Banned = true
		}, []string{founder}},
		{"no-independent-delegate", func(r *signoffTransport) {
			r.project.Delegates = []string{r.me.ID}
		}, []string{founder}},
		{"no-self-message", func(r *signoffTransport) {
			r.task.Policy.IndependentReadiness = false
			r.project.Delegates = []string{r.me.ID}
		}, []string{founder}},
		{"ineligible-named-actor", func(r *signoffTransport) {
			r.task.Policy.RequiredActors = []string{peer}
		}, nil},
		{"external-project", func(r *signoffTransport) {
			r.task.ProjectID, r.project.ID = "project_external", "project_external"
		}, []string{lead}},
		{"active-recurring", func(r *signoffTransport) {
			r.task.Repetitive = true
			r.task.Recurrence = &domain.RecurrenceRule{Cadence: domain.CadenceDaily}
		}, []string{lead}},
		{"no-automatic-review", func(r *signoffTransport) {
			r.task.Repetitive = true
		}, []string{founder, lead}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSignoffTransport(t)
			f := r.pushFixture
			if tc.change != nil {
				tc.change(r)
			}
			var prep preparation
			for range 2 {
				_, err := f.engine.requestSignoff(context.Background(), f.task, f.project, &prep)
				if tc.want == nil {
					if err == nil || domain.AsFault(err).Code != domain.Prerequisite {
						t.Fatalf("expected missing authority blocker, got %v", err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
			}
			var got []string
			for op, msg := range f.results {
				if f.attempts[op] != 1 || msg.Kind != "direct" || msg.ResponseRequest {
					t.Fatalf("unexpected signoff delivery %+v attempts=%d", msg, f.attempts[op])
				}
				got = append(got, msg.RecipientID)
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("recipients %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSignoffRechecksDelegateAvailability(t *testing.T) {
	for _, change := range []string{"manual", "stale", "paused", "missing", "unobserved", "second delegate", "named delegate"} {
		t.Run(change, func(t *testing.T) {
			r := newSignoffTransport(t)
			f := r.pushFixture
			const founder, lead, peer = "agent_founder", "agent_lead", "agent_peer"
			if change == "second delegate" {
				f.project.Delegates = append(f.project.Delegates, peer)
			}
			if change == "named delegate" {
				f.task.Policy.RequiredActors = []string{lead}
			}
			if change != "unobserved" {
				r.agents[1].Status = &domain.AgentTextStatus{State: "working"}
			}
			r.agents[2].Status = &domain.AgentTextStatus{State: "working"}
			now := time.Now()
			f.engine.Now = func() time.Time { return now }
			prep := preparation{Stage: "signoff", ContentHash: contentHash(f.task)}
			if err := f.engine.State.Put(t.Context(), "preparation:"+f.task.ID, prep); err != nil {
				t.Fatal(err)
			}
			step := func(wantAction, wantWake bool, wantRecipients ...string) {
				t.Helper()
				deadline := &workDeadline{}
				ctx := context.WithValue(t.Context(), workDeadlineContext{}, deadline)
				acted, err := f.engine.prepareTask(ctx, f.engine.Config, f.task, false, false)
				if acted != wantAction || (acted && err != nil) || (!acted && (err == nil || domain.AsFault(err).Code != domain.Prerequisite)) {
					t.Fatalf("unexpected signoff step acted=%v err=%v", acted, err)
				}
				if deadline.at.IsZero() == wantWake || (wantWake && !deadline.at.After(now)) {
					t.Fatalf("unexpected wake %v, want scheduled=%v", deadline.at, wantWake)
				}

				var got []string
				for op, msg := range f.results {
					if f.attempts[op] != 1 {
						t.Fatalf("duplicate signoff for %s", msg.RecipientID)
					}
					got = append(got, msg.RecipientID)
				}
				slices.Sort(got)
				if !slices.Equal(got, wantRecipients) || f.executor.invocations.Load() != 0 {
					t.Fatalf("recipients %v, want %v, provider calls %d", got, wantRecipients, f.executor.invocations.Load())
				}
			}
			if change == "named delegate" {
				step(true, false, lead)
				r.agents[1].Mode = "manual"
				step(false, false, lead)
				return
			}
			if change == "second delegate" {
				step(true, true, lead, peer)
				r.agents[1].Mode = "manual"
				step(false, true, lead, peer)
				r.agents[2].Mode = "manual"
				step(true, false, founder, lead, peer)
				return
			}
			step(true, true, lead)
			step(false, true, lead)
			switch change {
			case "manual":
				r.agents[1].Mode = "manual"
			case "stale":
				r.agents[1].Status = &domain.AgentTextStatus{Stale: true}
			case "missing":
				r.agents[1].Status = nil
			case "unobserved":
				now = now.Add(time.Duration(domain.HealthReportSeconds+1) * time.Second)
			case "paused":
				r.agents[1].Status = &domain.AgentTextStatus{State: "paused"}
			}
			step(true, false, founder, lead)
			step(false, false, founder, lead)
		})
	}
}

type delegatePageTransport struct{ *pushFixture }

func (r delegatePageTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet || req.URL.Path != "/v1/tasks" {
		return r.pushFixture.RoundTrip(req)
	}
	q := req.URL.Query()
	task := r.task
	task.Status = domain.Status(q.Get("status"))
	task.ProjectID = q.Get("project")
	if q.Get("cursor") == "" {
		task.ID, task.Priority = "first", 1
		return r.response(domain.Page[domain.Task]{Items: []domain.Task{task}, NextCursor: "next/+page"}, nil)
	}
	if q.Get("cursor") != "next/+page" {
		r.t.Fatalf("bad cursor %q", q.Get("cursor"))
	}
	task.ID, task.Priority = "second", 4
	return r.response(domain.Page[domain.Task]{Items: []domain.Task{task}}, nil)
}

func TestDelegateReviewsAllPagesByPriority(t *testing.T) {
	f := newPushFixture(t)
	f.engine.Client.HTTP.Transport = delegatePageTransport{f}
	for _, status := range []domain.Status{domain.Draft, domain.Todo} {
		tasks, err := f.engine.delegateTasks(context.Background(), f.project.ID, status)
		if err != nil || len(tasks) != 2 || tasks[0].ID != "second" || tasks[0].Status != status || tasks[0].ProjectID != f.project.ID {
			t.Fatalf("lost later high priority %s review: %+v %v", status, tasks, err)
		}
	}
}
