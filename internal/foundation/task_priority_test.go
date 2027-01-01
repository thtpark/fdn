package foundation

import (
	"reflect"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func TestPriorityOnApprovedScheduleAndGeneratedWork(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	project, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{Command: op(), Name: "Operations", Description: "Periodic status checks"})
	if err != nil {
		t.Fatal(err)
	}
	f.now = time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)
	rule := domain.RecurrenceRule{Cadence: domain.CadenceWeekly, Interval: 1, Timezone: "UTC", Hour: 9, Weekdays: []int{1},
		FirstEligibleAt: f.now.Unix(), MissedPolicy: domain.MissedPolicySkip, InheritReadiness: true}
	parent := prepareRecurringParent(t, f, project, rule, f.founder.ID, nil, nil, nil)
	if parent.Priority != 2 || domain.PriorityRank(parent.Priority).Label() != "P3" {
		t.Fatal("legacy default changed")
	}
	top := domain.RankP1
	edit := domain.TaskChange{Command: op(), Kind: "edit", Priority: &top, Reason: "Prioritize the next check"}
	edit.ExpectedRevision = parent.Revision
	current, err := f.s.ChangeTask(ctx, f.founder.ID, parent.ID, edit)
	if err != nil {
		t.Fatal(err)
	}
	if current.Priority != 4 || current.Importance != parent.Importance || current.SpecGeneration != parent.SpecGeneration ||
		!reflect.DeepEqual(current.Readiness, parent.Readiness) || !reflect.DeepEqual(current.Recurrence, parent.Recurrence) ||
		!reflect.DeepEqual(current.Clarity, parent.Clarity) {
		t.Fatal("priority edit changed approved schedule")
	}
	f.now = f.now.Add(65 * time.Minute)
	status, err := f.s.RecurrenceStatus(ctx, f.worker.ID, parent.ID)
	if err != nil || !status.Eligible || status.DuePeriod == nil {
		t.Fatal(status, err)
	}
	cmd := domain.TaskOccurrenceRequest{Command: op(), PeriodKey: status.DuePeriod.PeriodKey, SpecGeneration: current.SpecGeneration,
		ScheduleRevision: current.Recurrence.Revision, ProjectEpoch: project.Epoch}
	occur, err := f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, cmd)
	if err != nil {
		t.Fatal(err)
	}
	child, err := f.s.Task(ctx, f.worker.ID, occur.ChildTaskID)
	if err != nil || child.Priority != 4 || child.Readiness == nil || child.Importance != parent.Importance {
		t.Fatal("wrong inherited priority or approval", err)
	}
	bottom := domain.RankP4
	f.change(t, f.founder.ID, parent.ID, "edit", func(r *domain.TaskChange) { r.Priority = &bottom })
	replayed, err := f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, cmd)
	if err != nil || replayed.ChildTaskID != child.ID {
		t.Fatal("lost replay", err)
	}
	unchanged, err := f.s.Task(ctx, f.worker.ID, child.ID)
	if err != nil || unchanged.Priority != child.Priority || unchanged.Revision != child.Revision {
		t.Fatal("existing occurrence changed", err)
	}
}
