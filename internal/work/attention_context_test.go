package work

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/provider"
)

func TestAttentionOutsidePageGetsExactSourceAndReply(t *testing.T) {
	for _, drift := range []string{"unchanged", "assignment", "generation", "other-task"} {
		t.Run(drift, func(t *testing.T) {
			ctx := context.Background()
			f := newPushFixture(t)
			f.task.ActiveRun = nil
			f.task.Status = domain.Paused
			source := domain.Entry{ID: "comment_current", TaskID: f.task.ID, AuthorID: "agent_founder", Kind: "comment", Body: "What is the problem?", ParentID: "comment_parent", Generation: 1}
			parent := domain.Entry{ID: source.ParentID, TaskID: f.task.ID, AuthorID: f.me.ID, Kind: "comment", Body: "Which priority?", Generation: 1}
			large := domain.Entry{ID: "comment_old", TaskID: f.task.ID, Kind: "comment", Body: strings.Repeat("x", 65536)}
			other := large
			other.ID = "comment_other"
			var replies, receipts, lists int
			f.engine.Client.HTTP.Transport = bootstrapTransport(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/v1/attention":
					return f.response(domain.Page[domain.Attention]{Items: []domain.Attention{{EntryID: source.ID, TaskID: source.TaskID, Generation: 1}}}, nil)
				case api.Path("tasks", f.task.ID):
					task := f.task
					if drift == "assignment" && f.executor.invocations.Load() > 0 {
						task.AssigneeID = "agent_someone_else"
					}
					return f.response(task, nil)
				case api.Path("tasks", f.task.ID, "entries"):
					if req.Method == "GET" {
						lists++
						if req.URL.Query().Get("compact") != "true" {
							t.Fatal("unbounded discussion requested")
						}
						return f.response(domain.Page[domain.Entry]{Items: []domain.Entry{large, other, source}}, nil)
					}
					var reply domain.EntryRequest
					if err := json.NewDecoder(req.Body).Decode(&reply); err != nil || reply.ParentID != source.ID {
						t.Fatal(reply, err)
					}
					replies++
					return f.response(domain.Entry{ID: "comment_reply", TaskID: source.TaskID}, nil)
				case api.Path("entries", source.ID):
					current := source
					if f.executor.invocations.Load() > 0 {
						if drift == "generation" {
							current.Generation++
						}
						if drift == "other-task" {
							current.TaskID = "task_unrelated"
						}
					}
					return f.response(current, nil)
				case api.Path("entries", parent.ID):
					return f.response(parent, nil)
				case api.Path("attention", source.ID):
					var receipt domain.AttentionRequest
					if err := json.NewDecoder(req.Body).Decode(&receipt); err != nil || receipt.Generation != 1 || receipt.State != "handled" {
						t.Fatal(receipt, err)
					}
					receipts++
					return f.response(domain.Attention{State: "handled", Generation: 1}, nil)
				}
				return f.RoundTrip(req)
			})
			launch, err := f.engine.launch(ctx, "attention", &f.task)
			if err != nil {
				t.Fatal(err)
			}
			launch.Attention = &domain.Attention{EntryID: source.ID, TaskID: f.task.ID, Generation: 1}
			if err := f.engine.conversationContext(ctx, &launch); err != nil {
				t.Fatal(err)
			}
			if !launch.ContextIncomplete || len(launch.Discussion) != 3 || launch.Discussion[0].ID != source.ID || launch.Discussion[1].ID != parent.ID {
				t.Fatal("source or ancestor lost, duplicated, or over budget")
			}
			wire, err := json.Marshal(launch)
			if err != nil {
				t.Fatal(err)
			}
			for _, field := range []string{`"attention":`, `"context_incomplete":`, `"shared_notes":`} {
				if pos := strings.Index(string(wire), field); pos < 0 || pos > strings.Index(string(wire), `"discussion":`) {
					t.Fatalf("%s missing before long discussion", field)
				}
			}
			_, err = f.engine.attention(ctx, f.engine.Config, false)
			if lists != 2 || f.executor.invocations.Load() != 1 {
				t.Fatal("listing or inference repeated", lists, err)
			}
			if drift == "unchanged" {
				if err != nil || replies != 1 || receipts != 1 {
					t.Fatal("lost reply", replies, receipts, err)
				}
			} else if err == nil || domain.AsFault(err).Code != domain.Conflict || replies != 0 || receipts != 0 {
				t.Fatal("source drift accepted", err, replies, receipts)
			}
		})
	}
}

func TestReadinessStatusIsAnExplicitOptOut(t *testing.T) {
	no, yes := false, true
	for _, tc := range []struct {
		phase, outcome string
		request        *bool
		valid          bool
	}{
		{"task-readiness", "blocked", nil, true}, {"task-readiness", "paused", &no, true},
		{"task-readiness", "clear", &no, false}, {"scope", "blocked", &no, false},
		{"attention", "responded", &yes, true}, {"task-readiness", "blocked", &yes, true},
	} {
		err := validateTextPhase(Launch{Phase: tc.phase}, provider.Reply{Outcome: tc.outcome, ResponseRequested: tc.request, Summary: "Feedback"})
		if (err == nil) != tc.valid {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}

func TestOversizedReviewSharesOnlyIdenticalEvidence(t *testing.T) {
	f := newPushFixture(t)
	ctx := context.Background()
	var entries []domain.Entry
	for i := 0; i < 100; i++ {
		entries = append(entries, domain.Entry{ID: domain.NewID("comment"), ParentID: "comment_original", TaskID: f.task.ID, AuthorID: f.me.ID, Kind: "comment", Body: "Original answer " + strings.Repeat("a", i) + "\n\nChecks:\n- " + strings.Repeat("A", 2900) + "\n- Distinct " + strings.Repeat("b", i)})
	}
	f.engine.Client.HTTP.Transport = bootstrapTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == api.Path("tasks", f.task.ID, "entries") {
			return f.response(domain.Page[domain.Entry]{Items: entries}, nil)
		}
		return f.RoundTrip(req)
	})
	launch, err := f.engine.launch(ctx, "preflight", &f.task)
	if err != nil || len(launch.Discussion) != len(entries) || launch.ContextIncomplete {
		t.Fatal("large review lost discussion", err)
	}
	if launch.Discussion[0].Body != entries[0].Body {
		t.Fatal("missing first complete evidence")
	}
	for i, e := range launch.Discussion[1:] {
		if !strings.Contains(e.Body, entries[0].ID) || strings.Replace(e.Body, "- Same check as "+entries[0].ID+", evidence line 1.", "- "+strings.Repeat("A", 2900), 1) != entries[i+1].Body {
			t.Fatal("lost unique information in reply", i+1)
		}
	}
	for i := range entries {
		entries[i].Mentions = []string{"agent_founder"}
	}
	if _, err = f.engine.launch(ctx, "preflight", &f.task); err == nil || domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatal("oversize fence bypassed for distinct requests", err)
	}
}
