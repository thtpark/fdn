package work

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/provider"
)

func TestPriorityOrderingPreservesExistingQueueAndTieBreaks(t *testing.T) {
	// Numeric snapshots from before named levels. A higher importance on
	// a lower-priority task must never put it ahead of a P1.
	var tasks []domain.Task
	if err := json.Unmarshal([]byte(`[
		{"id":"low","priority":1,"importance":3},
		{"id":"old","priority":4,"importance":1,"created_at":3},
		{"id":"normal","priority":2,"importance":2},
		{"id":"recent","priority":4,"importance":1,"created_at":4},
		{"id":"important","priority":4,"importance":2},
		{"id":"high","priority":3,"importance":3},
		{"id":"unknown","priority":7}
	]`), &tasks); err != nil {
		t.Fatal(err)
	}
	tasks[1], tasks[3] = tasks[3], tasks[1]
	verify := slices.Clone(tasks)
	slices.SortStableFunc(verify, compareTaskPriority)
	sortTasksByPriority(tasks)
	for i, id := range []string{"important", "old", "recent", "high", "normal", "low", "unknown"} {
		if tasks[i].ID != id || tasks[i].Priority != verify[i].Priority {
			t.Fatal("unexpected queue order", i, tasks[i].ID, verify[i].ID)
		}
	}
	if verify[1].ID != "recent" || verify[2].ID != "old" {
		t.Fatal("verification no longer stable on equal priorities")
	}
}

func TestPriorityTriageNamedChoiceAndLegacyReplay(t *testing.T) {
	for _, raw := range []string{`"P1"`, "4"} {
		f := newDelegateQueue(t)
		task := f.add(domain.Todo, domain.RankP4, "", false)
		f.decide = func(l Launch) provider.Reply {
			var triage provider.TaskTriageChoice
			if err := json.Unmarshal([]byte(`{"decision":"accept","priority":`+raw+`}`), &triage); err != nil {
				t.Fatal(err)
			}
			triage.AssigneeID = f.worker.ID
			return provider.Reply{Outcome: "reviewed", Summary: "Prioritize this task", Triage: &triage}
		}
		f.step(task.ID)
		updated := f.read(task)
		if updated.Priority != 4 || updated.Importance != task.Importance || updated.AssigneeID != f.worker.ID || updated.Readiness != nil {
			t.Fatal("unexpected priority edit or approval", updated.Priority, updated.AssigneeID)
		}
	}
	prompt, err := invocationPrompt([]byte(`{"phase":"task-triage","task":{"priority":4}}`))
	if err != nil || !strings.Contains(prompt, "P1 is the highest") || !strings.Contains(prompt, "4=P1") || !strings.Contains(prompt, "a string P1") {
		t.Fatal("triage priority guidance is missing", err)
	}
}
