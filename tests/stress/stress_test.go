//go:build stress

package stress_test

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/foundation"
	"github.com/thtpark/fdn/internal/testidentity"
)

func op() domain.Command { return domain.Command{OperationID: domain.NewID("stress")} }

func TestThousandTasksContentionPaginationAndThreeHistoryBound(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	start := time.Now()
	store, err := foundation.Open(ctx, filepath.Join(t.TempDir(), "state", "foundation.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	actor, err := testidentity.Register(ctx, store, "", "stress-Founder", 4100)
	if err != nil {
		t.Fatal(err)
	}
	project, err := store.CreateProject(ctx, actor.ID, domain.ProjectRequest{Command: op(), Name: "measured local workload"})
	if err != nil {
		t.Fatal(err)
	}
	var target domain.Task
	const records = 1000
	for i := range records {
		task, err := store.CreateTask(ctx, actor.ID, domain.TaskRequest{Command: op(), ProjectID: project.ID, Title: fmt.Sprintf("task %04d", i), Description: "bounded test specification", AcceptanceCriteria: "measured local checks"})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			target = task
		}
	}
	count := 0
	cursor := ""
	seen := map[string]bool{}
	for {
		page, err := store.Tasks(ctx, actor.ID, domain.ListQuery{ProjectID: project.ID, Limit: 137, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, task := range page.Items {
			if seen[task.ID] {
				t.Fatal("duplicate paginated task")
			}
			seen[task.ID] = true
			count++
		}
		cursor = page.NextCursor
		if cursor == "" {
			break
		}
	}
	if count != records {
		t.Fatal("missing tasks", count)
	}
	const writers, updates = 24, 8
	var wg sync.WaitGroup
	var accepted, conflicts atomic.Int64
	for writer := range writers {
		wg.Go(func() {
			for iteration := range updates {
				for {
					current, err := store.Task(ctx, actor.ID, target.ID)
					if err != nil {
						t.Error(err)
						return
					}
					title := fmt.Sprintf("writer %d update %d", writer, iteration)
					req := domain.TaskChange{Command: op(), Kind: "edit", Reason: "optimistic concurrent edit", Title: &title}
					req.ExpectedRevision = current.Revision
					if _, err := store.ChangeTask(ctx, actor.ID, target.ID, req); err != nil {
						if domain.AsFault(err).Code == domain.Conflict {
							conflicts.Add(1)
							continue
						}
						t.Error(err)
						return
					}
					accepted.Add(1)
					break
				}
			}
		})
	}
	wg.Wait()
	if accepted.Load() != writers*updates {
		t.Fatal("lost accepted writes", accepted.Load())
	}
	final, err := store.Task(ctx, actor.ID, target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.Revision != 1+writers*updates {
		t.Fatal("revision count does not match durable writes", final.Revision)
	}
	history, err := store.Histories(ctx, actor.ID, target.ID)
	if err != nil || len(history) != domain.HistoryLimit {
		t.Fatal("history bound", len(history), err)
	}
	if err := store.Check(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("tasks=%d concurrent_writers=%d accepted_edits=%d conflicts=%d retained_histories=%d elapsed=%s", records, writers, accepted.Load(), conflicts.Load(), len(history), time.Since(start).Round(time.Millisecond))
}

func TestSynchronizedDueBurstCompetingProposalsAndRetentionPruning(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	start := time.Now()
	store, err := foundation.OpenWithFiles(ctx, filepath.Join(t.TempDir(), "state", "foundation.sqlite"), foundation.FileStoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	var clockMu sync.Mutex
	fakeNow := time.Date(2026, 12, 1, 8, 55, 0, 0, time.UTC)
	store.SetClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return fakeNow
	})
	setNow := func(next time.Time) {
		clockMu.Lock()
		fakeNow = next
		clockMu.Unlock()
	}

	founder, err := testidentity.Register(ctx, store, "", "stress-rec-Founder", 5100)
	if err != nil {
		t.Fatal(err)
	}
	project, err := store.CreateProject(ctx, founder.ID, domain.ProjectRequest{Command: op(), Name: "synchronized recurrence workload"})
	if err != nil {
		t.Fatal(err)
	}

	const workersCount = 12
	const templatesPerWorker = 3
	const totalTemplates = workersCount * templatesPerWorker
	workers := make([]domain.Agent, workersCount)
	for w := range workersCount {
		agent, regErr := testidentity.Register(ctx, store, founder.ID, fmt.Sprintf("stress-worker-%02d", w), int64(5200+w))
		if regErr != nil {
			t.Fatal(regErr)
		}
		workers[w] = agent
	}

	type templateSpec struct {
		parent domain.Task
		worker domain.Agent
	}
	templates := make([]templateSpec, 0, totalTemplates)
	rule := domain.RecurrenceRule{
		Cadence:          domain.CadenceDaily,
		Interval:         1,
		Timezone:         "UTC",
		Hour:             9,
		Minute:           0,
		FirstEligibleAt:  fakeNow.Unix(),
		MissedPolicy:     domain.MissedPolicySkip,
		InheritReadiness: true,
	}
	for i := range totalTemplates {
		w := workers[i%workersCount]
		parent, createErr := store.CreateTask(ctx, founder.ID, domain.TaskRequest{
			Command:            op(),
			ProjectID:          project.ID,
			Title:              fmt.Sprintf("recurring %03d", i),
			Description:        "synchronized boundary specification",
			AcceptanceCriteria: "single child per due period",
			Repetitive:         true,
			Recurrence:         &rule,
		})
		if createErr != nil {
			t.Fatal(createErr)
		}
		parent, err = store.ChangeTask(ctx, founder.ID, parent.ID, domain.TaskChange{
			Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: parent.Revision},
			Kind:    "assign", AgentID: w.ID, Provider: "codex", Reason: "assign",
		})
		if err != nil {
			t.Fatal(err)
		}
		parent, err = store.ChangeTask(ctx, founder.ID, parent.ID, domain.TaskChange{
			Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: parent.Revision},
			Kind:    "status", Status: domain.Todo, Reason: "enable",
		})
		if err != nil {
			t.Fatal(err)
		}
		parent, err = store.ChangeTask(ctx, founder.ID, parent.ID, domain.TaskChange{
			Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: parent.Revision},
			Kind:    "approve", SpecGeneration: parent.SpecGeneration, Reason: "approve",
		})
		if err != nil {
			t.Fatal(err)
		}
		parent, err = store.ChangeTask(ctx, w.ID, parent.ID, domain.TaskChange{
			Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: parent.Revision},
			Kind:    "clarity", SpecGeneration: parent.SpecGeneration, AnswerIDs: []string{}, Reason: "clear",
		})
		if err != nil {
			t.Fatal(err)
		}
		templates = append(templates, templateSpec{parent: parent, worker: w})
	}

	// Synchronized 09:00 UTC boundary across all 36 templates with 2 competing proposals per template (72 concurrent requests).
	setNow(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	var wg sync.WaitGroup
	var generated, conflicts atomic.Int64
	for _, spec := range templates {
		for range 2 {
			wg.Go(func() {
				_, genErr := store.GenerateTaskOccurrence(ctx, spec.worker.ID, spec.parent.ID, domain.TaskOccurrenceRequest{
					Command:          op(),
					PeriodKey:        "daily:2026-12-01",
					SpecGeneration:   spec.parent.SpecGeneration,
					ScheduleRevision: spec.parent.Recurrence.Revision,
					ProjectEpoch:     project.Epoch,
				})
				if genErr == nil {
					generated.Add(1)
					return
				}
				if domain.AsFault(genErr).Code == domain.Conflict {
					conflicts.Add(1)
					return
				}
				t.Error(genErr)
			})
		}
	}
	wg.Wait()
	if generated.Load() != totalTemplates || conflicts.Load() != totalTemplates {
		t.Fatalf("expected %d generated and %d conflicts under synchronized burst, got gen=%d conflict=%d",
			totalTemplates, totalTemplates, generated.Load(), conflicts.Load())
	}

	// Advance 30 days and prune aged events/update_feed/audit while keeping all occurrence deduplication identities.
	setNow(time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC))
	if _, err := store.CreateProject(ctx, founder.ID, domain.ProjectRequest{Command: op(), Name: "recent sentinel"}); err != nil {
		t.Fatal(err)
	}
	pruneOut, err := store.PruneRetention(ctx, founder.ID, domain.RetentionPruneRequest{
		Command:                 op(),
		EventsMaxAgeSeconds:     7 * 86400,
		EventsMinKeep:           1,
		UpdateFeedMaxAgeSeconds: 7 * 86400,
		UpdateFeedMinKeep:       1,
		AuditMaxAgeSeconds:      7 * 86400,
		AuditMinKeep:            1,
		Reason:                  "Stress retention prune",
	})
	if err != nil || pruneOut.OccurrencesKept != totalTemplates || pruneOut.EventsPruned == 0 || pruneOut.UpdateFeedPruned == 0 {
		t.Fatalf("unexpected stress retention outcome: %+v err=%v", pruneOut, err)
	}
	if err := store.Check(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("templates=%d burst_generated=%d burst_conflicts=%d events_pruned=%d feed_pruned=%d occurrences_kept=%d elapsed=%s",
		totalTemplates, generated.Load(), conflicts.Load(), pruneOut.EventsPruned, pruneOut.UpdateFeedPruned, pruneOut.OccurrencesKept, time.Since(start).Round(time.Millisecond))
}
