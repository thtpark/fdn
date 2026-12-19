package foundation

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/database"
	"github.com/thtpark/fdn/internal/domain"
)

func responsibilityInput(f *fixture, project string) domain.ResponsibilityRequest {
	return domain.ResponsibilityRequest{
		Command: op(), ProjectID: project, OwnerID: f.worker.ID,
		Title: "Keep releases moving", Instructions: "Identify releases waiting for a review. Report exceptions.",
		Trigger: "project", IntervalMinutes: 30,
	}
}

func responsibilityCheck(r domain.Responsibility, outcome string) domain.ResponsibilityReport {
	return domain.ResponsibilityReport{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: r.Revision},
		Summary: "Latest release status", Outcome: outcome, Fingerprint: "release-1",
	}
}

func TestResponsibilityOwnerScopeRevisionsAndReceipts(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	task := f.ready(t)
	req := responsibilityInput(f, task.ProjectID)
	_, err := f.s.SetResponsibility(ctx, f.worker.ID, req)
	assertCode(t, err, domain.Denied)
	before := map[string]string{}
	for _, a := range []domain.Agent{f.worker, f.other, f.founder} {
		before[a.ID] = updateWatermark(t, f.s, a.ID)
	}
	item, err := f.s.SetResponsibility(ctx, f.founder.ID, req)
	if err != nil || item.Revision != 1 || item.NextCheckAt != f.now.Unix() {
		t.Fatal(item, err)
	}
	for id, cursor := range before {
		got := updateContains(updateReplay(t, f.s, id, cursor), "responsibility", item.ID)
		if got != (id != f.other.ID) {
			t.Fatalf("unexpected update visibility for %s: %v", id, got)
		}
	}
	again, err := f.s.SetResponsibility(ctx, f.founder.ID, req)
	if err != nil || again.ID != item.ID || again.Revision != 1 {
		t.Fatal("bad replay", again, err)
	}
	req.Title += " (edited)"
	_, err = f.s.SetResponsibility(ctx, f.founder.ID, req)
	assertCode(t, err, domain.Conflict)
	_, err = f.s.Responsibility(ctx, f.other.ID, item.ID)
	assertCode(t, err, domain.Denied)
	_, err = f.s.Histories(ctx, f.other.ID, item.ID)
	assertCode(t, err, domain.Denied)
	rows, err := f.s.Responsibilities(ctx, f.other.ID, "", "", "", 50)
	if err != nil || len(rows.Items) != 0 {
		t.Fatal(rows, err)
	}
	_, err = f.s.Responsibilities(ctx, f.other.ID, "", f.worker.ID, "", 50)
	assertCode(t, err, domain.Denied)
	report := responsibilityCheck(item, "attention")
	report.TaskID = task.ID
	_, err = f.s.ReportResponsibility(ctx, f.founder.ID, item.ID, report)
	assertCode(t, err, domain.Denied)
	checked, err := f.s.ReportResponsibility(ctx, f.worker.ID, item.ID, report)
	if err != nil || checked.LastTaskID != task.ID || checked.NextCheckAt != f.now.Unix()+1800 || checked.LastCheckedAt != f.now.Unix() {
		t.Fatal(checked, err)
	}
	again, err = f.s.ReportResponsibility(ctx, f.worker.ID, item.ID, report)
	if err != nil || again.Revision != checked.Revision || len(again.History) != 1 {
		t.Fatal(again, err)
	}
	_, err = f.s.ReportResponsibility(ctx, f.worker.ID, item.ID, responsibilityCheck(checked, "clear"))
	assertCode(t, err, domain.Conflict)
	req.ID, req.Command = item.ID, op()
	req.ExpectedRevision = item.Revision
	_, err = f.s.SetResponsibility(ctx, f.founder.ID, req)
	assertCode(t, err, domain.Conflict)
	req.Command, req.OwnerID = op(), f.other.ID
	req.ExpectedRevision = checked.Revision
	updated, err := f.s.SetResponsibility(ctx, f.founder.ID, req)
	if err != nil || updated.OwnerID != f.other.ID || updated.Fingerprint != "" {
		t.Fatal(updated, err)
	}
	// A receipt references current records. It cannot leak a new owner's data.
	_, err = f.s.ReportResponsibility(ctx, f.worker.ID, item.ID, report)
	assertCode(t, err, domain.Denied)
	_, err = f.s.ReportResponsibility(ctx, f.worker.ID, item.ID, responsibilityCheck(updated, "clear"))
	assertCode(t, err, domain.Denied)
	detail, err := f.s.Responsibility(ctx, f.other.ID, item.ID)
	if err != nil || len(detail.RecentTasks) != 1 || detail.RecentTasks[0].ID != task.ID {
		t.Fatal(detail, err)
	}
	rows, err = f.s.Responsibilities(ctx, f.founder.ID, task.ProjectID, f.other.ID, "", 1)
	if err != nil || len(rows.Items) != 1 || len(rows.Items[0].RecentTasks) != 0 {
		t.Fatal(rows, err)
	}
}

func TestResponsibilityDraftDedupConcurrentAndHistoryBound(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	task := f.ready(t)
	item, err := f.s.SetResponsibility(ctx, f.founder.ID, responsibilityInput(f, task.ProjectID))
	if err != nil {
		t.Fatal(err)
	}
	draft := &domain.ResponsibilityDraft{Title: "Review release", Description: "Review pending release candidate", AcceptanceCriteria: "Record review outcome"}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			report := responsibilityCheck(item, "attention")
			report.Draft = draft
			_, err := f.s.ReportResponsibility(ctx, f.worker.ID, item.ID, report)
			results <- err
		}()
	}
	wg.Wait()
	first, second := <-results, <-results
	if first != nil && second != nil {
		t.Fatal(first, second)
	}
	if first == nil {
		first = second
	}
	assertCode(t, first, domain.Conflict)
	item, err = f.s.Responsibility(ctx, f.founder.ID, item.ID)
	if err != nil || len(item.RecentTasks) != 2 || item.LastTaskID == "" || item.RecentTasks[0].ID != item.LastTaskID {
		t.Fatal(item, err)
	}
	pending, err := f.s.Task(ctx, f.founder.ID, item.LastTaskID)
	if err != nil || pending.ProjectID != task.ProjectID || pending.Status != domain.Draft || pending.AssigneeID != "" || pending.Readiness != nil || !pending.Policy.IndependentVerification || !pending.Policy.IndependentReadiness {
		t.Fatal("unsafe proposal", pending, err)
	}
	f.now = f.now.Add(30 * time.Minute)
	next := responsibilityCheck(item, "attention")
	next.Draft, next.Fingerprint = draft, "release-2"
	item, err = f.s.ReportResponsibility(ctx, f.worker.ID, item.ID, next)
	if err != nil || item.LastTaskID != pending.ID {
		t.Fatal("second draft for pending condition", item, err)
	}
	f.change(t, f.founder.ID, pending.ID, "status", func(r *domain.TaskChange) { r.Status = domain.CancelledStatus })
	f.now = f.now.Add(30 * time.Minute)
	next = responsibilityCheck(item, "attention")
	next.Draft = draft
	item, err = f.s.ReportResponsibility(ctx, f.worker.ID, item.ID, next)
	if err != nil || item.LastTaskID != pending.ID {
		t.Fatal("duplicate for a closed condition", item, err)
	}
	for range 10 {
		f.now = f.now.Add(30 * time.Minute)
		item, err = f.s.ReportResponsibility(ctx, f.worker.ID, item.ID, responsibilityCheck(item, "clear"))
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(item.History) != 8 || item.History[0].CheckedAt != f.now.Unix() || statusCount(t, f.s, "SELECT count(*) FROM tasks WHERE project_id=?", task.ProjectID) != 2 {
		t.Fatal("check history unbounded or routine check added work", item)
	}
	assertUpdateChangesDrained(t, f.s)
}

func TestResponsibilityTaskTriggerPauseAndArchive(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	task := f.ready(t)
	req := responsibilityInput(f, task.ProjectID)
	item, err := f.s.SetResponsibility(ctx, f.founder.ID, req)
	if err != nil {
		t.Fatal(err)
	}
	item, err = f.s.ReportResponsibility(ctx, f.worker.ID, item.ID, responsibilityCheck(item, "clear"))
	if err != nil {
		t.Fatal(err)
	}
	before := updateWatermark(t, f.s, f.worker.ID)
	for i := range 2 {
		_, err = f.s.CreateTask(ctx, f.founder.ID, domain.TaskRequest{Command: op(), ProjectID: task.ProjectID, Title: "Task update"})
		if err != nil {
			t.Fatal(err)
		}
		updated, err := f.s.Responsibility(ctx, f.worker.ID, item.ID)
		if err != nil || updated.NextCheckAt != item.LastCheckedAt+60 || updated.Revision != item.Revision {
			t.Fatal("debounce", i, updated, err)
		}
		f.now = f.now.Add(3 * time.Second)
	}
	if !updateContains(updateReplay(t, f.s, f.worker.ID, before), "responsibility", item.ID) {
		t.Fatal("no task activity hint")
	}
	req.ID, req.Paused = item.ID, true
	req.Command = op()
	req.ExpectedRevision = item.Revision
	item, err = f.s.SetResponsibility(ctx, f.founder.ID, req)
	if err != nil || item.NextCheckAt != 0 {
		t.Fatal(item, err)
	}
	f.now = f.now.Add(time.Hour)
	_, err = f.s.ReportResponsibility(ctx, f.worker.ID, item.ID, responsibilityCheck(item, "clear"))
	assertCode(t, err, domain.Conflict)
	req.Paused, req.Command = false, op()
	req.ExpectedRevision = item.Revision
	item, err = f.s.SetResponsibility(ctx, f.founder.ID, req)
	if err != nil || item.NextCheckAt != f.now.Unix() {
		t.Fatal(item, err)
	}
	mode := domain.ModeRequest{Command: op(), Mode: "manual", Reason: "Pause work"}
	mode.ExpectedRevision = f.worker.Revision
	worker, err := f.s.SetMode(ctx, f.founder.ID, f.worker.ID, mode)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.s.ReportResponsibility(ctx, f.worker.ID, item.ID, responsibilityCheck(item, "clear"))
	assertCode(t, err, domain.Denied)
	mode.Mode, mode.Command = "ai", op()
	mode.ExpectedRevision = worker.Revision
	if _, err = f.s.SetMode(ctx, f.founder.ID, f.worker.ID, mode); err != nil {
		t.Fatal(err)
	}
	_, err = f.s.ReportResponsibility(ctx, f.worker.ID, item.ID, responsibilityCheck(item, "clear"))
	assertCode(t, err, domain.Conflict)
	project, err := f.s.Project(ctx, f.founder.ID, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	archive := true
	_, err = f.s.ChangeProject(ctx, f.founder.ID, project.ID, domain.ProjectChange{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: project.Revision}, Archived: &archive, Reason: "Project closed"})
	if err != nil {
		t.Fatal(err)
	}
	item, err = f.s.Responsibility(ctx, f.worker.ID, item.ID)
	if err != nil || item.NextCheckAt != 0 || !item.Paused {
		t.Fatal(item, err)
	}
	_, err = f.s.ReportResponsibility(ctx, f.worker.ID, item.ID, responsibilityCheck(item, "blocked"))
	assertCode(t, err, domain.Conflict)
}

func TestResponsibilityValidationAndCursor(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	task, other := f.ready(t), f.ready(t)
	for _, invalid := range []func(*domain.ResponsibilityRequest){
		func(r *domain.ResponsibilityRequest) { r.Title = "\n" },
		func(r *domain.ResponsibilityRequest) { r.Instructions = strings.Repeat("x", 8193) },
		func(r *domain.ResponsibilityRequest) { r.OwnerID = f.founder.ID },
		func(r *domain.ResponsibilityRequest) { r.IntervalMinutes = 4 },
		func(r *domain.ResponsibilityRequest) { r.Trigger = "github"; r.Repository = "evil/../repo" },
		func(r *domain.ResponsibilityRequest) { r.Trigger = "github"; r.Repository = "owner/.." },
		func(r *domain.ResponsibilityRequest) { r.Trigger = "schedule"; r.Repository = "owner/name" },
		func(r *domain.ResponsibilityRequest) { r.ProjectID = domain.AdhocProjectID },
	} {
		req := responsibilityInput(f, task.ProjectID)
		invalid(&req)
		_, err := f.s.SetResponsibility(ctx, f.founder.ID, req)
		assertCode(t, err, domain.Invalid)
	}
	req := responsibilityInput(f, task.ProjectID)
	req.Trigger, req.Repository = "github", "owner/name"
	item, err := f.s.SetResponsibility(ctx, f.founder.ID, req)
	if err != nil {
		t.Fatal(err)
	}
	check := responsibilityCheck(item, "attention")
	check.TaskID = other.ID
	_, err = f.s.ReportResponsibility(ctx, f.worker.ID, item.ID, check)
	assertCode(t, err, domain.Invalid)
	req.Command = op()
	req.Trigger, req.Repository = "schedule", ""
	if _, err = f.s.SetResponsibility(ctx, f.founder.ID, req); err != nil {
		t.Fatal(err)
	}
	page, err := f.s.Responsibilities(ctx, f.worker.ID, task.ProjectID, "", "", 1)
	if err != nil || len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatal(page, err)
	}
	_, err = f.s.Responsibilities(ctx, f.worker.ID, other.ProjectID, "", page.NextCursor, 1)
	assertCode(t, err, domain.Conflict)
	rest, err := f.s.Responsibilities(ctx, f.worker.ID, task.ProjectID, "", page.NextCursor, 1)
	if err != nil || len(rest.Items) != 1 || rest.Items[0].ID == page.Items[0].ID || rest.NextCursor != "" {
		t.Fatal(rest, err)
	}
}

func TestResponsibilitySQL16Migration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "private", "foundation.sqlite")
	previous := serverSchemas()[:15]
	old, err := database.Open(ctx, path, previous, 5)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = old.Exec("INSERT INTO settings(key,value) VALUES('sentinel','retained')"); err != nil {
		t.Fatal(err)
	}
	if err = old.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := database.Open(ctx, path, serverSchemas(), 5)
	if err != nil {
		t.Fatal(err)
	}
	var retained string
	var count int
	if err = db.QueryRow("SELECT value,(SELECT count(*) FROM responsibilities) FROM settings WHERE key='sentinel'").Scan(&retained, &count); err != nil || retained != "retained" || count != 0 {
		t.Fatal(retained, count, err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if downgraded, err := database.Open(ctx, path, previous, 5); err == nil {
		downgraded.Close()
		t.Fatal("a SQL15 binary opened SQL16 data")
	}
}
