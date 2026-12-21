//go:build e2e

package e2e_test

import (
	"testing"

	"github.com/thtpark/fdn/internal/domain"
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
