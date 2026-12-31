//go:build e2e

package e2e_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/tests/scenario"
)

func TestNativeFounderManagesResponsibilities(t *testing.T) {
	l := newLab(t, "codex")
	set := func(w *worker) []string {
		return []string{"--config", w.configFile, "responsibility", "set", "--input", "-"}
	}
	req := domain.ResponsibilityRequest{
		ProjectID: l.project.ID, OwnerID: l.worker.agent.ID, Title: "Review project changes",
		Instructions: "Flag changes that require a decision from the Founder.",
		Trigger:      "project", IntervalMinutes: 30,
	}
	created := must[domain.Responsibility](t, "agent-cli", set(l.founder), req)
	if created.ID == "" || created.Revision != 1 || created.Paused || created.NextCheckAt <= 0 ||
		created.ProjectID != req.ProjectID || created.OwnerID != req.OwnerID {
		t.Fatal("unexpected initial responsibility", created)
	}
	page := must[domain.Page[domain.Responsibility]](t, "agent-cli", []string{
		"--config", l.founder.configFile, "responsibility", "list", "--project", req.ProjectID,
		"--owner", req.OwnerID, "--limit", "1",
	}, nil)
	if len(page.Items) != 1 || page.Items[0].ID != created.ID || page.NextCursor != "" {
		t.Fatal("Founder could not list the new assignment", page)
	}

	req.ID, req.ExpectedRevision = created.ID, created.Revision
	req.Paused = true
	req.Instructions = "Bring decisions about new costs to the Founder."
	req.Reason = "Pause while we clarify the budget."
	denied, code, _ := run(t, "agent-cli", set(l.worker), req)
	if code != 4 || denied.OK || denied.Error == nil || denied.Error.Code != domain.Denied {
		t.Fatal("the assigned worker could change its own responsibility", code, denied)
	}
	paused := must[domain.Responsibility](t, "agent-cli", set(l.founder), req)
	if paused.ID != created.ID || !paused.Paused || paused.NextCheckAt != 0 ||
		paused.Revision != created.Revision+1 || paused.Instructions != req.Instructions {
		t.Fatal("Founder edits did not pause the assignment", paused)
	}

	// An old editor must not silently reverse the Founder's pause.
	req.Paused = false
	stale, code, _ := run(t, "agent-cli", set(l.founder), req)
	if code != 5 || stale.OK || stale.Error == nil || stale.Error.Code != domain.Conflict {
		t.Fatal("stale edit did not conflict", code, stale)
	}
	for _, actor := range []*worker{l.founder, l.worker} {
		detail := must[domain.Responsibility](t, "agent-cli", []string{
			"--config", actor.configFile, "responsibility", "show", created.ID,
		}, nil)
		if detail.ID != paused.ID || detail.Revision != paused.Revision || !detail.Paused ||
			detail.Instructions != paused.Instructions || detail.LastTaskID != "" || len(detail.RecentTasks) != 0 {
			t.Fatal("expected a paused assignment without any task", detail)
		}
	}
}

func TestNativeResponsibilityReadsScopedOrderQueue(t *testing.T) {
	l := newLab(t, "codex")
	reader := config.ResponsibilityTool{
		ProjectID: l.project.ID, OwnerID: l.worker.agent.ID, Name: "order_queue",
		Executable: filepath.Join(l.root, "queue-reader"), Arguments: []string{"east"},
	}
	if err := os.WriteFile(reader.Executable, []byte("#!/bin/sh\n[ \"$1\" = east ] || exit 1\nprintf 'pending=2'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	l.cli(t, l.worker, []string{"config", "set", "--input", "-"}, map[string]any{"responsibility_tools": []config.ResponsibilityTool{reader}})
	l.cli(t, l.worker, []string{"work", "run"}, nil) // Finish onboarding.
	const summary = "The order queue is below the alert threshold."
	// The fixture must see the exact observation before it can report success.
	plan := scenario.Plan{ActorID: reader.OwnerID, Provider: "codex", Model: "fixture-model", Rules: []scenario.Rule{{
		Name: "queue", Phases: []string{"responsibility"}, MaxCalls: 1,
		Reply: `{{with index .Responsibility.ToolResults 0}}{{if and (eq .Name "order_queue") (eq .Output "pending=2")}}` + scriptReply("clear", summary) + `{{end}}{{end}}`,
	}}}
	if err := scenario.WritePlan(workerHome(l.worker), plan); err != nil {
		t.Fatal(err)
	}
	req := domain.ResponsibilityRequest{
		ProjectID: reader.ProjectID, OwnerID: reader.OwnerID, Title: "Monitor pending orders",
		Instructions: "Flag more than five pending orders.", Trigger: "tools", Tools: []string{reader.Name}, IntervalMinutes: 5,
	}
	created := must[domain.Responsibility](t, "agent-cli", []string{"--config", l.founder.configFile, "responsibility", "set", "--input", "-"}, req)
	l.cli(t, l.worker, []string{"work", "run"}, nil)
	for _, actor := range []*worker{l.worker, l.founder} {
		check := must[domain.Responsibility](t, "agent-cli", []string{"--config", actor.configFile, "responsibility", "show", created.ID}, nil)
		if check.Trigger != "tools" || !slices.Equal(check.Tools, req.Tools) || check.Revision != created.Revision+1 ||
			check.LastOutcome != "clear" || check.LastSummary != summary || !domain.ValidHash(check.Fingerprint) ||
			len(check.History) != 1 || check.History[0].OwnerID != reader.OwnerID || len(check.RecentTasks) != 0 {
			t.Fatal("native reader result or recorded owner was lost", check)
		}
	}
}
