package observe

import (
	"testing"

	"github.com/thtpark/fdn/internal/domain"
)

func TestResponsibilityObserversUseScopedPrivateUpdates(t *testing.T) {
	list := Query{Kind: "responsibilities", Owner: "agent_a", Project: "project_a", Limit: 10}
	show := Query{Kind: "responsibility", ID: "responsibility_a"}
	for _, q := range []Query{list, show} {
		if err := q.Validate(); err != nil {
			t.Fatal(err)
		}
		private, public, err := Filters([]Query{q}, "agent_a")
		u := domain.Update{Topic: "responsibility", SourceID: show.ID, ProjectID: list.Project}
		if err != nil || !public.Empty() || !private.Matches(u, "agent_a") || !q.Matches(u, "agent_a") {
			t.Fatal("expected private responsibility updates only", q, private, public, err)
		}
		u.Topic = "task"
		if q.Matches(u, "agent_a") {
			t.Fatal("task updates must not stand in for private responsibility changes")
		}
		u = domain.Update{Topic: "responsibility", SourceID: "responsibility_b", ProjectID: "project_b"}
		if q.Matches(u, "agent_a") {
			t.Fatal("unrelated responsibility invalidated this view", q)
		}
	}
	for _, q := range []Query{{Kind: "responsibility"}, {Kind: "responsibilities", Limit: 101}, {Kind: "responsibilities", Owner: "--owner"}} {
		if q.Validate() == nil {
			t.Fatal("invalid responsibility query accepted", q)
		}
	}
}
