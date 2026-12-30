package work

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
)

type verificationTransport struct {
	*pushFixture
	completed []domain.Task
}

func (r *verificationTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet {
		switch req.URL.Path {
		case "/v1/projects":
			return r.response([]domain.Project{r.project}, nil)
		case "/v1/tasks":
			if req.URL.Query().Get("status") == "completed" && req.URL.Query().Get("project") == r.project.ID {
				return r.response(domain.Page[domain.Task]{Items: r.completed}, nil)
			}
		case "/v1/software-products":
			return r.response(domain.Page[domain.SoftwareProduct]{}, nil)
		case "/v1/repositories":
			return r.response(domain.Page[domain.HostedRepository]{}, nil)
		}
	}
	return r.pushFixture.RoundTrip(req)
}

func TestHeldVerificationVisibleWithoutRetry(t *testing.T) {
	f := newPushFixture(t)
	held := f.task
	held.AssigneeID, held.Status, held.ActiveRun = "agent_worker", domain.Completed, nil
	held.Result = &domain.Result{SpecGeneration: held.SpecGeneration}
	held.Waiting = &domain.Waiting{Kind: domain.VerificationRun, Reason: "private diagnostic"}
	r := &verificationTransport{pushFixture: f, completed: []domain.Task{held}}
	f.engine.Client.HTTP.Transport = r

	ctx := context.Background()
	status, err := f.engine.Step(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if status.State != "blocked" || len(status.Blockers) != 1 || f.executor.invocations.Load() != 0 {
		t.Fatalf("expected one visible hold and no provider call, got %+v", status)
	}
	b := status.Blockers[0]
	if b.TaskID != held.ID || b.Code != domain.Prerequisite || !strings.Contains(b.Reason, "prior run") || strings.Contains(b.Reason, held.Waiting.Reason) {
		t.Fatalf("unexpected verification blocker %+v", b)
	}

	ready, self, stale, restricted, other, running := held, held, held, held, held, held
	ready.ID, ready.Waiting = "task_ready", nil
	self.AssigneeID = f.me.ID
	stale.SpecGeneration++
	restricted.Policy.RequiredActors = []string{"agent_elsewhere"}
	other.Waiting = &domain.Waiting{Kind: "question"}
	running.ActiveRun = f.task.ActiveRun
	r.completed = []domain.Task{held, self, stale, restricted, other, running, ready}
	reviews, holds, err := f.engine.verificationCandidates(ctx, f.me)
	if err != nil || len(reviews) != 1 || reviews[0].ID != ready.ID || len(holds) != 1 || holds[0].TaskID != held.ID {
		t.Fatalf("reviews=%v holds=%v error=%v", reviews, holds, err)
	}
	f.project.Verifiers, f.project.Delegates = []string{f.me.ID}, nil
	reviews, holds, err = f.engine.verificationCandidates(ctx, f.me)
	if err != nil || len(reviews) != 1 || reviews[0].ID != ready.ID || len(holds) != 1 || holds[0].TaskID != held.ID {
		t.Fatalf("verification-only reviews=%v holds=%v error=%v", reviews, holds, err)
	}
	f.project.Verifiers = nil
	reviews, holds, err = f.engine.verificationCandidates(ctx, f.me)
	if err != nil || len(reviews) != 0 || len(holds) != 0 {
		t.Fatalf("revoked reviews=%v holds=%v error=%v", reviews, holds, err)
	}
}

func TestVerificationPromptRequiresPRFollowThrough(t *testing.T) {
	prompt, err := invocationPrompt([]byte(`{"phase":"verification"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range []string{
		"Resolve routine review decisions yourself", "PR URL, head SHA, check results",
		"each approved acceptance criterion", "Only for tasks requiring a pull request or merge",
		"same branch and existing PR", "Merge only when expressly required and authorized",
		"who can resolve it and your recommendation", "Never automatically retry verification",
	} {
		if !strings.Contains(prompt, rule) {
			t.Errorf("missing reviewer guidance %q", rule)
		}
	}
}
