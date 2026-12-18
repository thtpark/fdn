package work

import (
	"context"
	"net/http"
	"slices"
	"testing"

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
		}, []string{founder, lead}},
		{"no-automatic-review", func(r *signoffTransport) {
			r.task.Repetitive = true
		}, []string{founder, lead}},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			if tc.change != nil {
				tc.change(r)
			}
			for range 2 {
				err := f.engine.requestSignoff(context.Background(), f.task, f.project)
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
