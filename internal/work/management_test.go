package work

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func TestManageProjectPinsObservedPullRequestsWithoutDuplicatingWork(t *testing.T) {
	f := newDelegateQueue(t)
	ctx := t.Context()
	repo := "org/code"
	r, err := f.store.SetResponsibility(ctx, f.founder.ID, domain.ResponsibilityRequest{Command: domain.Command{OperationID: "review_watch"}, ProjectID: f.project.ID, OwnerID: f.lead.ID, Title: "Unblock reviews", Instructions: "Inspect open changes", Trigger: "github", Repository: repo, IntervalMinutes: 30})
	if err != nil {
		t.Fatal(err)
	}
	text := repo + "#15 base=\"main\" head=" + strings.Repeat("a", 40) + " review=UNREPORTED latestReview=NONE checks=FAILURE mergeable=CONFLICTING status=DIRTY\n" + repo + "#30 base=\"main\" head=" + strings.Repeat("b", 40) + " review=UNREPORTED latestReview=NONE checks=SUCCESS mergeable=MERGEABLE status=CLEAN"
	// Simulate a pre-upgrade cache with its own service-specific order.
	first, second, _ := strings.Cut(text, "\n")
	heads := observedItems{Subjects: []string{"30." + strings.Repeat("b", 40) + "." + domain.Hash(second), "15." + strings.Repeat("a", 40) + "." + domain.Hash(first)}, Context: domain.Hash("current")}
	heads.Signal = domain.ManagementSignal(heads.proof())
	if err := f.engine.State.Put(ctx, "observed-heads:"+r.ID, heads); err != nil {
		t.Fatal(err)
	}
	r, err = f.store.ReportResponsibility(ctx, f.lead.ID, r.ID, domain.ResponsibilityReport{Command: domain.Command{OperationID: "observed", ExpectedRevision: r.Revision}, Outcome: "attention", Summary: "Review current heads", Fingerprint: heads.Signal})
	if err != nil {
		t.Fatal(err)
	}
	take := func() string {
		f.engine.nextManagementAt.Store(0)
		id, err := f.engine.manageProject(ctx, f.lead, nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	for i, subject := range []string{heads.Subjects[1], heads.Subjects[0]} {
		id := take()
		item, err := f.store.Task(ctx, f.lead.ID, id)
		if err != nil || item.ManagementSubject != subject || item.AssigneeID != f.lead.ID || !currentReadiness(item, f.project) {
			t.Fatal(i, item, err)
		}
		f.engine.nextManagementAt.Store(0)
		if extra, err := f.engine.manageProject(ctx, f.lead, []domain.Task{item}); err != nil || extra != "" {
			t.Fatal("burst follow-up", extra, err)
		}
		if i == 1 {
			heads.Subjects = heads.Subjects[1:]
			if err := f.engine.State.Put(ctx, "observed-heads:"+r.ID, heads); err != nil {
				t.Fatal(err)
			}
			if changed, err := f.engine.staleInspection(ctx, item, f.project); changed || domain.AsFault(err).Code != domain.Prerequisite {
				t.Fatal("incomplete proof retired a review", changed, err)
			}
			heads.Signal = domain.ManagementSignal(heads.proof())
			if err := f.engine.State.Put(ctx, observationKey(r.ID), heads); err != nil {
				t.Fatal(err)
			}
			f.store.SetClock(func() time.Time { return time.Unix(r.NextCheckAt, 0) })
			if _, err := f.store.ReportResponsibility(ctx, f.lead.ID, r.ID, domain.ResponsibilityReport{Command: domain.Command{OperationID: "refreshed", ExpectedRevision: r.Revision}, Outcome: "attention", Summary: "One finding remains", Fingerprint: heads.Signal}); err != nil {
				t.Fatal(err)
			}
			if changed, err := f.engine.staleInspection(ctx, item, f.project); err != nil || !changed {
				t.Fatal("superseded review", changed, err)
			}
		}
	}
	if id := take(); id != "" {
		t.Fatal("duplicate inspection", id)
	}
}

func TestManageProjectTurnAfterVerification(t *testing.T) {
	f := newDelegateQueue(t)
	ctx := t.Context()
	review := f.add(domain.Todo, 3, f.worker.ID, true)
	// A pending ordinary verification queue cannot prevent renewing a schedule.
	next := f.engine.Now().Add(3 * time.Minute)
	f.engine.Now = func() time.Time { return next }
	if err := f.engine.State.Put(ctx, "work-status", Status{State: "verification"}); err != nil {
		t.Fatal(err)
	}
	if status, err := f.engine.Step(ctx, false); err != nil || status.TaskID != review.ID || status.State != "task" {
		t.Fatal(status, err)
	}
}

func TestResponsibilityVersionMismatchPreservesInspection(t *testing.T) {
	f := newPushFixture(t)
	item := domain.Task{ID: "task_review", Status: domain.Todo, ManagementKey: "responsibility_example." + domain.Hash("finding"), Readiness: &domain.Approval{ProjectEpoch: f.project.Epoch}}
	f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet {
			t.Fatal("a failed observation caused a task change")
		}
		return f.response(nil, domain.Fail(domain.Denied, "unavailable operation"))
	})
	if retired, err := f.engine.staleInspection(t.Context(), item, f.project); retired || err == nil || domain.AsFault(err).Code != domain.Denied {
		t.Fatal("inspection changed without proof of lost ownership", retired, err)
	}
}
