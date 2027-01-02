//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/url"
	"reflect"
	"slices"
	"testing"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/message"
)

func TestCompiledBinaryAnnouncementPreviewsRejectUnknownAndDeliverOnce(t *testing.T) {
	l := newLab(t, "codex")
	delegate := l.newWorker(t, "delegate", "codex")
	outsider := l.newWorker(t, "outsider", "codex")

	// Grant delegate authority on l.project (bumps project epoch to 2).
	var project domain.Project
	raw := l.cli(t, l.founder, []string{"project", "delegate", l.project.ID, "--input", "-"}, domain.GrantRequest{
		Command: domain.Command{ExpectedRevision: l.project.Revision},
		AgentID: delegate.agent.ID,
	})
	if err := json.Unmarshal(raw, &project); err != nil {
		t.Fatal(err)
	}

	// Assign l.worker to an active task in l.project so project audience includes founder, delegate, and worker (not outsider).
	var task domain.Task
	raw = l.cli(t, l.founder, []string{"task", "create", "--input", "-"}, domain.TaskRequest{
		ProjectID:          project.ID,
		Title:              "Announcement participant task",
		Description:        "Include worker in project announcement preview.",
		AcceptanceCriteria: "Worker receives project announcement once.",
	})
	if err := json.Unmarshal(raw, &task); err != nil {
		t.Fatal(err)
	}
	l.change(t, l.founder, task.ID, domain.TaskChange{
		Command: domain.Command{ExpectedRevision: task.Revision},
		Kind:    "assign",
		AgentID: l.worker.agent.ID,
		Reason:  "Assign participant for e2e announcement preview",
	})

	// Create a second Founder-only project where delegate lacks project authority, plus an archived project.
	var otherProject domain.Project
	raw = l.cli(t, l.founder, []string{"project", "create", "--input", "-"}, domain.ProjectRequest{Name: "founder-only-e2e"})
	if err := json.Unmarshal(raw, &otherProject); err != nil {
		t.Fatal(err)
	}
	var archivedProject domain.Project
	raw = l.cli(t, l.founder, []string{"project", "create", "--input", "-"}, domain.ProjectRequest{Name: "archived-e2e"})
	if err := json.Unmarshal(raw, &archivedProject); err != nil {
		t.Fatal(err)
	}
	archived := true
	raw = l.cli(t, l.founder, []string{"project", "change", archivedProject.ID, "--input", "-"}, domain.ProjectChange{
		Command:  domain.Command{ExpectedRevision: archivedProject.Revision},
		Archived: &archived,
		Reason:   "Archive fixture project for announcement scope check",
	})
	if err := json.Unmarshal(raw, &archivedProject); err != nil {
		t.Fatal(err)
	}

	recipientIDs := func(a domain.AnnouncementAudience) []string {
		ids := make([]string, len(a.Recipients))
		for i, r := range a.Recipients {
			ids[i] = r.AgentID
		}
		return ids
	}
	sortedIDs := func(agents ...domain.Agent) []string {
		ids := make([]string, len(agents))
		for i, a := range agents {
			ids[i] = a.ID
		}
		slices.Sort(ids)
		return ids
	}

	// Global preview via compiled agent-cli binary (Founder with explicit and default scope, and current delegate).
	founderGlobal := must[domain.AnnouncementAudience](t, "agent-cli",
		[]string{"--config", l.founder.configFile, "announcement", "audience", "--scope", "global"}, nil)
	if founderGlobal.ActorID != l.founder.agent.ID || founderGlobal.Scope != "global" ||
		founderGlobal.ProjectID != "" || founderGlobal.ProjectEpoch != 0 ||
		!slices.Equal(recipientIDs(founderGlobal), sortedIDs(delegate.agent, l.worker.agent, outsider.agent)) {
		t.Fatalf("unexpected compiled-CLI founder global audience: %+v", founderGlobal)
	}
	founderDefaultGlobal := must[domain.AnnouncementAudience](t, "agent-cli",
		[]string{"--config", l.founder.configFile, "announcement", "audience"}, nil)
	if !reflect.DeepEqual(founderDefaultGlobal, founderGlobal) {
		t.Fatalf("default announcement audience scope mismatch: got=%+v want=%+v", founderDefaultGlobal, founderGlobal)
	}

	delegateGlobal := must[domain.AnnouncementAudience](t, "agent-cli",
		[]string{"--config", delegate.configFile, "announcement", "audience", "--scope", "global"}, nil)
	if delegateGlobal.ActorID != delegate.agent.ID || delegateGlobal.Scope != "global" ||
		delegateGlobal.ProjectID != "" || delegateGlobal.ProjectEpoch != 0 ||
		!slices.Equal(recipientIDs(delegateGlobal), sortedIDs(l.founder.agent, l.worker.agent, outsider.agent)) {
		t.Fatalf("unexpected compiled-CLI delegate global audience: %+v", delegateGlobal)
	}

	// Project preview via compiled agent-cli binary verifies exact participants and project epoch.
	founderProject := must[domain.AnnouncementAudience](t, "agent-cli",
		[]string{"--config", l.founder.configFile, "announcement", "audience", "--scope", "project", "--project", project.ID}, nil)
	if founderProject.ActorID != l.founder.agent.ID || founderProject.Scope != "project" ||
		founderProject.ProjectID != project.ID || founderProject.ProjectEpoch != project.Epoch ||
		!slices.Equal(recipientIDs(founderProject), sortedIDs(delegate.agent, l.worker.agent)) {
		t.Fatalf("unexpected compiled-CLI founder project audience: %+v (want epoch=%d)", founderProject, project.Epoch)
	}
	founderOther := must[domain.AnnouncementAudience](t, "agent-cli",
		[]string{"--config", l.founder.configFile, "announcement", "audience", "--scope", "project", "--project", otherProject.ID}, nil)
	if founderOther.ProjectID != otherProject.ID || founderOther.ProjectEpoch != otherProject.Epoch || len(founderOther.Recipients) != 0 {
		t.Fatalf("unexpected compiled-CLI empty project audience: %+v (want epoch=%d)", founderOther, otherProject.Epoch)
	}

	// Bump project epoch (grant then revoke outsider) and confirm preview tracks the new epoch.
	raw = l.cli(t, l.founder, []string{"project", "delegate", project.ID, "--input", "-"}, domain.GrantRequest{
		Command: domain.Command{ExpectedRevision: project.Revision},
		AgentID: outsider.agent.ID,
	})
	if err := json.Unmarshal(raw, &project); err != nil {
		t.Fatal(err)
	}
	raw = l.cli(t, l.founder, []string{"project", "delegate", project.ID, "--input", "-"}, domain.GrantRequest{
		Command: domain.Command{ExpectedRevision: project.Revision},
		AgentID: outsider.agent.ID,
		Revoke:  true,
	})
	if err := json.Unmarshal(raw, &project); err != nil {
		t.Fatal(err)
	}
	delegateProject := must[domain.AnnouncementAudience](t, "agent-cli",
		[]string{"--config", delegate.configFile, "announcement", "audience", "--scope", "project", "--project", project.ID}, nil)
	if delegateProject.ActorID != delegate.agent.ID || delegateProject.Scope != "project" ||
		delegateProject.ProjectID != project.ID || delegateProject.ProjectEpoch != project.Epoch ||
		!slices.Equal(recipientIDs(delegateProject), sortedIDs(l.founder.agent, l.worker.agent)) {
		t.Fatalf("unexpected compiled-CLI delegate project audience after epoch bump: %+v (want epoch=%d)", delegateProject, project.Epoch)
	}

	// Reject unauthorized scopes without changing authorization.
	for name, tc := range map[string]struct {
		w    *worker
		args []string
		code int
		want domain.Code
	}{
		"worker-global":          {l.worker, []string{"announcement", "audience", "--scope", "global"}, 4, domain.Denied},
		"worker-project":         {l.worker, []string{"announcement", "audience", "--scope", "project", "--project", project.ID}, 4, domain.Denied},
		"outsider-global":        {outsider, []string{"announcement", "audience", "--scope", "global"}, 4, domain.Denied},
		"outsider-project":       {outsider, []string{"announcement", "audience", "--scope", "project", "--project", project.ID}, 4, domain.Denied},
		"delegate-other-project": {delegate, []string{"announcement", "audience", "--scope", "project", "--project", otherProject.ID}, 4, domain.Denied},
		"founder-archived":       {l.founder, []string{"announcement", "audience", "--scope", "project", "--project", archivedProject.ID}, 4, domain.Denied},
		"global-with-project":    {l.founder, []string{"announcement", "audience", "--scope", "global", "--project", project.ID}, 2, domain.Invalid},
		"unknown-scope":          {l.founder, []string{"announcement", "audience", "--scope", "invalid"}, 2, domain.Invalid},
		"missing-project":        {l.founder, []string{"announcement", "audience", "--scope", "project"}, 3, domain.NotFound},
		"unknown-flag":           {l.founder, []string{"announcement", "audience", "--raw", "1"}, 2, domain.Invalid},
	} {
		args := append([]string{"--config", tc.w.configFile}, tc.args...)
		envelope, code, _ := run(t, "agent-cli", args, nil)
		if code != tc.code || envelope.OK || envelope.Error == nil || envelope.Error.Code != tc.want {
			t.Fatalf("%s: got code=%d envelope=%+v, want code=%d err=%s", name, code, envelope, tc.code, tc.want)
		}
	}

	// Reject unknown and repeated query parameters directly across the local Unix binary socket.
	ctx := context.Background()
	for _, selector := range []string{
		"/v1/announcements/audience?scope=global&raw=1",
		"/v1/announcements/audience?scope=global&scope=project",
		"/v1/announcements/audience?" + url.Values{"scope": {"project"}, "project": {project.ID}, "extra": {"1"}}.Encode(),
	} {
		if _, err := api.Call[domain.AnnouncementAudience](ctx, l.founder.client, "GET", selector, nil); domain.AsFault(err).Code != domain.Denied {
			t.Fatalf("local binary socket accepted unsupported selector %q: %v", selector, err)
		}
	}
	if _, err := l.founder.client.Message(ctx, message.Request{
		Operation: "query.announcements.audience",
		Query:     map[string]string{"scope": "global", "unknown": "1"},
	}); domain.AsFault(err).Code != domain.Invalid {
		t.Fatalf("binary proxy/server accepted unknown query parameter: %v", err)
	}

	countDeliveries := func(w *worker, announcementID string) int {
		t.Helper()
		page := must[domain.Page[domain.Message]](t, "agent-cli", []string{"--config", w.configFile, "message", "inbox"}, nil)
		count := 0
		for _, msg := range page.Items {
			if msg.Announcement != nil && msg.Announcement.ID == announcementID {
				count++
			}
		}
		return count
	}

	// Unauthorized actors cannot send announcements, and stale epoch / mismatched recipients fail with Conflict.
	unauthGlobalSend, unauthGlobalCode, _ := run(t, "agent-cli",
		[]string{"--config", l.worker.configFile, "announcement", "send", "--input", "-"}, domain.AnnouncementRequest{
			Scope:        "global",
			Kind:         "notice",
			Title:        "Unauthorized worker global send",
			Body:         "Must be denied.",
			RecipientIDs: recipientIDs(founderGlobal),
		})
	if unauthGlobalCode != 4 || unauthGlobalSend.OK || unauthGlobalSend.Error == nil || unauthGlobalSend.Error.Code != domain.Denied {
		t.Fatalf("unauthorized worker global send was not denied: code=%d envelope=%+v", unauthGlobalCode, unauthGlobalSend)
	}
	mismatchedSend, mismatchedCode, _ := run(t, "agent-cli",
		[]string{"--config", delegate.configFile, "announcement", "send", "--input", "-"}, domain.AnnouncementRequest{
			Scope:        "project",
			ProjectID:    delegateProject.ProjectID,
			ProjectEpoch: delegateProject.ProjectEpoch,
			Kind:         "notice",
			Title:        "Mismatched project recipients",
			Body:         "Must fail when recipient list includes a non-participant.",
			RecipientIDs: append(slices.Clone(recipientIDs(delegateProject)), outsider.agent.ID),
		})
	if mismatchedCode != 5 || mismatchedSend.OK || mismatchedSend.Error == nil || mismatchedSend.Error.Code != domain.Conflict {
		t.Fatalf("mismatched project recipient send was not rejected with conflict: code=%d envelope=%+v", mismatchedCode, mismatchedSend)
	}
	staleSendReq := domain.AnnouncementRequest{
		Scope:        "project",
		ProjectID:    delegateProject.ProjectID,
		ProjectEpoch: delegateProject.ProjectEpoch - 1,
		Kind:         "notice",
		Title:        "Stale epoch e2e announcement",
		Body:         "Must fail when project epoch is stale.",
		RecipientIDs: recipientIDs(delegateProject),
	}
	staleEnv, staleCode, _ := run(t, "agent-cli",
		[]string{"--config", delegate.configFile, "announcement", "send", "--input", "-"}, staleSendReq)
	if staleCode != 5 || staleEnv.OK || staleEnv.Error == nil || staleEnv.Error.Code != domain.Conflict {
		t.Fatalf("stale project epoch send was not rejected with conflict: code=%d envelope=%+v", staleCode, staleEnv)
	}

	// Reviewed project send via compiled agent-cli binary delivers once per selected project participant.
	projectOp := domain.NewID("op")
	projectSendReq := domain.AnnouncementRequest{
		Scope:        "project",
		ProjectID:    delegateProject.ProjectID,
		ProjectEpoch: delegateProject.ProjectEpoch,
		Kind:         "notice",
		Title:        "E2E reviewed project announcement",
		Body:         "Verify single delivery per selected project fixture recipient.",
		RecipientIDs: recipientIDs(delegateProject),
	}
	projectReceipt := must[domain.AnnouncementReceipt](t, "agent-cli",
		[]string{"--config", delegate.configFile, "--operation-id", projectOp, "announcement", "send", "--input", "-"}, projectSendReq)
	projectReplay := must[domain.AnnouncementReceipt](t, "agent-cli",
		[]string{"--config", delegate.configFile, "--operation-id", projectOp, "announcement", "send", "--input", "-"}, projectSendReq)
	if !reflect.DeepEqual(projectReceipt, projectReplay) || len(projectReceipt.Deliveries) != 2 {
		t.Fatalf("project send or exact replay mismatch: first=%+v replay=%+v", projectReceipt, projectReplay)
	}
	for _, check := range []struct {
		name string
		w    *worker
		want int
	}{
		{"founder", l.founder, 1},
		{"worker", l.worker, 1},
		{"delegate-sender", delegate, 0},
		{"outsider", outsider, 0},
	} {
		if got := countDeliveries(check.w, projectReceipt.ID); got != check.want {
			t.Fatalf("%s received %d project announcement deliveries, want %d", check.name, got, check.want)
		}
	}

	// Reviewed global send via compiled agent-cli binary delivers once per selected global recipient.
	globalOp := domain.NewID("op")
	globalSendReq := domain.AnnouncementRequest{
		Scope:        "global",
		Kind:         "notice",
		Title:        "E2E reviewed global announcement",
		Body:         "Verify single delivery per selected global fixture recipient.",
		RecipientIDs: recipientIDs(founderGlobal),
	}
	globalReceipt := must[domain.AnnouncementReceipt](t, "agent-cli",
		[]string{"--config", l.founder.configFile, "--operation-id", globalOp, "announcement", "send", "--input", "-"}, globalSendReq)
	globalReplay := must[domain.AnnouncementReceipt](t, "agent-cli",
		[]string{"--config", l.founder.configFile, "--operation-id", globalOp, "announcement", "send", "--input", "-"}, globalSendReq)
	if !reflect.DeepEqual(globalReceipt, globalReplay) || len(globalReceipt.Deliveries) != 3 {
		t.Fatalf("global send or exact replay mismatch: first=%+v replay=%+v", globalReceipt, globalReplay)
	}
	for _, check := range []struct {
		name string
		w    *worker
		want int
	}{
		{"founder-sender", l.founder, 0},
		{"delegate", delegate, 1},
		{"worker", l.worker, 1},
		{"outsider", outsider, 1},
	} {
		if got := countDeliveries(check.w, globalReceipt.ID); got != check.want {
			t.Fatalf("%s received %d global announcement deliveries, want %d", check.name, got, check.want)
		}
	}
}
