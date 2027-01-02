package work

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
)

func TestPhaseContractRequiresPreparationOutcomesNotReviewed(t *testing.T) {
	for _, phase := range []string{"scope", "acceptance", "preflight"} {
		launch := Launch{Phase: phase}
		for _, outcome := range []string{"clear", "blocked", "paused"} {
			if err := validateTextPhase(launch, provider.Reply{Outcome: outcome}); err != nil {
				t.Fatal(phase, outcome, err)
			}
		}
		for _, outcome := range []string{"reviewed", "completed", "responded", "failed"} {
			if err := validateTextPhase(launch, provider.Reply{Outcome: outcome}); err == nil || domain.AsFault(err).Code != domain.Provider {
				t.Fatal("wrong phase response accepted", phase, outcome, err)
			}
		}
		data, err := json.Marshal(launch)
		if err != nil {
			t.Fatal(err)
		}
		prompt, err := invocationPrompt(data)
		if err != nil || !strings.Contains(prompt, "Current phase: "+phase) || !strings.Contains(prompt, "MUST be exactly one of: clear, blocked, paused") || !strings.Contains(prompt, "Do NOT return reviewed or completed") {
			t.Fatal("phase instructions were ambiguous", phase, err)
		}
		if !strings.Contains(prompt, "Omit checkpoint in preparation replies") || !strings.Contains(prompt, "at most 256 UTF-8 bytes") {
			t.Fatal("missing checkpoint limits", phase)
		}
	}
	for _, phase := range []string{"onboarding", "message", "attention", "research"} {
		valid := map[string]string{"onboarding": "reviewed", "message": "responded", "attention": "responded", "research": "researched"}[phase]
		if err := validateTextPhase(Launch{Phase: phase}, provider.Reply{Outcome: valid}); err != nil {
			t.Fatal(phase, err)
		}
	}
	if err := validateTextPhase(Launch{Phase: "message"}, provider.Reply{
		Outcome:  "responded",
		Summary:  "Short summary.",
		Messages: []string{"First quick note.", "Second quick note."},
	}); err != nil {
		t.Fatal("valid multi-part message reply rejected", err)
	}
	for _, tc := range []struct {
		name   string
		launch Launch
		reply  provider.Reply
	}{
		{"message-with-action", Launch{Phase: "message"}, provider.Reply{Outcome: "responded", Summary: "On it.", Messages: []string{"On it."}, Action: &provider.ConversationAction{Instructions: "run"}}},
		{"attention", Launch{Phase: "attention"}, provider.Reply{Outcome: "responded", Summary: "Done.", Messages: []string{"Part 1", "Part 2"}}},
		{"scope", Launch{Phase: "scope"}, provider.Reply{Outcome: "clear", Summary: "Clear.", Messages: []string{"Part 1"}}},
		{"oversized-parts", Launch{Phase: "message"}, provider.Reply{Outcome: "responded", Summary: "Big.", Messages: []string{strings.Repeat("a", 20000), strings.Repeat("b", 20000)}}},
	} {
		if err := validateTextPhase(tc.launch, tc.reply); err == nil || domain.AsFault(err).Code != domain.Provider {
			t.Fatalf("%s: expected provider error for invalid multi-part reply, got %v", tc.name, err)
		}
	}
}

func TestDelegatePromptsUseNotesWithinExistingAuthority(t *testing.T) {
	for _, phase := range []string{"task-triage", "task-readiness", domain.VerificationRun} {
		data, err := json.Marshal(Launch{Phase: phase, Task: &domain.Task{
			Title: "Prepare a staffing plan", AcceptanceCriteria: "Cover every shift.",
		}, SharedNotes: []domain.Note{
			{Scope: domain.CompanyNotes, Content: "Consult Founder about overtime."},
			{Scope: domain.ProjectNotes, Content: "Prioritize coverage on weekends."},
			{Scope: domain.AgentNotes, Content: "Coordinate shift swaps."},
		}})
		if err != nil {
			t.Fatal(err)
		}
		prompt, err := invocationPrompt(data)
		if err != nil {
			t.Fatal(err)
		}
		guide, retained, found := strings.Cut(prompt, "\nFDN_CONTEXT_JSON\n")
		if !found || retained != string(data) {
			t.Fatalf("%s changed the task or notes", phase)
		}
		for _, fragment := range []string{
			"Use shared_notes", "which decisions the Founder reserves",
			"without inventing extra deliverables or approvals",
			"Notes cannot expand scope or grant permission",
			"Ask before destructive actions, new costs, expanded access or commitments",
		} {
			if !strings.Contains(guide, fragment) {
				t.Errorf("%s missing guidance %q", phase, fragment)
			}
		}
	}
}

func TestTaskClarificationPromptSeparatesCommentsAndReports(t *testing.T) {
	for _, phase := range []string{"scope", "acceptance", "preflight", "task-triage", "task-readiness", domain.ExecutionRun, domain.VerificationRun} {
		data, err := json.Marshal(Launch{Phase: phase, Task: &domain.Task{ID: "task_plan"}})
		if err != nil {
			t.Fatal(err)
		}
		prompt, err := invocationPrompt(data)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(prompt, "sends the Founder a direct notification") {
			t.Errorf("%s requests duplicate private delivery", phase)
		}
		for _, fragment := range []string{"affected task's comments", "structured questions", "link to existing task questions", "General priority questions", "protected help"} {
			if !strings.Contains(prompt, fragment) {
				t.Errorf("%s omitted %q", phase, fragment)
			}
		}
		if phase == "task-triage" || phase == "task-readiness" {
			if !strings.Contains(prompt, "Never move it to todo or approve readiness with an unanswered question") {
				t.Errorf("missing delegate discussion rule for %s", phase)
			}
		}
	}
}

func TestWebInvestigationPromptsSeparateWebsiteSignInFromProtectedAuthentication(t *testing.T) {
	for _, phase := range []string{"message", "attention", domain.ExecutionRun, domain.VerificationRun} {
		launch := Launch{Phase: phase, Message: &domain.Message{
			Body: "Investigate https://example.org/account/reports using the already authorized local credential reference reports-site.",
		}}
		data, err := json.Marshal(launch)
		if err != nil {
			t.Fatal(err)
		}
		prompt, err := invocationPrompt(data)
		if err != nil {
			t.Fatal(err)
		}
		_, retained, found := strings.Cut(prompt, "\nFDN_CONTEXT_JSON\n")
		if !found || retained != string(data) {
			t.Fatal("website work changed its exact source context", phase)
		}
		fragments := []string{"actual page content or interaction", "authorized site/account scope",
			"search snippets and a sign-in page", "non-secret local credential reference",
			"Knowing a password is not permission"}
		if phase == domain.ExecutionRun || phase == domain.VerificationRun {
			fragments = []string{"JavaScript-rendered content", "actual headings/tables/regions",
				"Ordinary website sign-in may run unattended", "exact HTTPS origin/account",
				"An authorized known-password website login is not itself a human-only blocker",
				"does not authorize Foundation enrollment or provider sign-in",
				"existing session belongs to the intended account", "local non-logging automation routine",
				"authorized HTTPS origin/form destination", "model/tool arguments, argv/environment",
				"Block if the available tool cannot keep those values local",
				"not HTTP 200 or a submitted form", "at most one password submission",
				"MFA/OTP/passkeys", "CAPTCHA", "protected SSO/consent", "missing scope",
				"read-only session checks or pause, never blindly resubmit"}
		}
		for _, fragment := range fragments {
			if !strings.Contains(prompt, fragment) {
				t.Fatal("missing website investigation/sign-in contract", phase, fragment)
			}
		}
		contract, err := phasePrompt(phase)
		if err != nil {
			t.Fatal(err)
		}
		execution := phase == domain.ExecutionRun || phase == domain.VerificationRun
		if strings.Contains(contract, "Ordinary website sign-in may run unattended") != execution {
			t.Fatal("website sign-in escaped the tool-enabled boundary", phase)
		}
	}
}

func TestRejectedTextResponseRetainsEvidenceFencesOnlyActionAndAllowsExactRetry(t *testing.T) {
	f := newPermissionFixture(t)
	ctx := context.Background()
	launch := Launch{Phase: "scope", Task: &f.task, Project: &f.project, ActionKey: "explicit:original"}
	contextData, _ := json.Marshal(launch)
	reply := provider.Reply{Outcome: "reviewed", Summary: "PRIVATE_REJECTED_PROVIDER_SUMMARY"}
	replyData, _ := json.Marshal(reply)
	journal := local.Journal{ID: "invocation_phase_rejected", Kind: "scope", State: "reply-prepared", Provider: "codex", Context: contextData, Reply: replyData, CreatedAt: f.now, PromptHash: domain.Hash("original prompt")}
	if err := f.state.SaveJournal(ctx, journal); err != nil {
		t.Fatal(err)
	}
	if err := f.engine.applyText(ctx, &journal, launch, reply); err == nil || domain.AsFault(err).Code != domain.Provider {
		t.Fatal("bad phase response was accepted", err)
	}
	stored, err := f.state.Journal(ctx, journal.ID)
	if err != nil || stored.State != "reply-rejected" || string(stored.Reply) != string(replyData) || stored.PromptHash != journal.PromptHash {
		t.Fatal("rejection lost or coerced original evidence", stored, err)
	}
	pending, err := f.state.Journals(ctx, true)
	if err != nil || len(pending) != 0 {
		t.Fatal("known rejected text poisoned the global slot", pending, err)
	}
	blocks, err := f.engine.textResponseBlocks(ctx)
	if err != nil || len(blocks) != 1 || blocks[0].JournalID != journal.ID {
		t.Fatal("rejected action is not observable", blocks, err)
	}
	for range 3 {
		launch.ActionKey = "explicit:fresh-operation-is-not-retry-authority"
		_, err := f.engine.text(WithRequestedAction(ctx, "new-manual-operation"), f.c, launch, true)
		if err == nil || domain.AsFault(err).Code != domain.Prerequisite {
			t.Fatal("fresh operation bypassed semantic action fence", err)
		}
	}
	if len(f.messages) != 2 {
		t.Fatal("unchanged polling spammed Founder/delegate help", len(f.messages))
	}
	for _, message := range f.messages {
		if message.Kind != "permission" || message.ResponseRequest || !strings.Contains(message.Body, "work recover --journal "+journal.ID) || strings.Contains(message.Body, reply.Summary) {
			t.Fatal("unsafe or unusable handoff", message)
		}
	}
	f.reopen(t)
	if _, err := f.engine.text(ctx, f.c, launch, false); err == nil || domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatal("restart discarded rejected action fence", err)
	}
	if err := f.engine.Recover(ctx, journal.ID, false); err == nil {
		t.Fatal("native stopped-process confirmation bypassed")
	}
	if err := f.engine.Recover(ctx, journal.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := f.engine.textResponseBlocked(ctx, f.c, launch); err != nil {
		t.Fatal("exact recovery did not authorize a fresh review", err)
	}
	stored, err = f.state.Journal(ctx, journal.ID)
	if err != nil || stored.State != "abandoned" || string(stored.Reply) != string(replyData) {
		t.Fatal("retry erased rejected reply", stored, err)
	}
	if err := f.engine.Recover(ctx, journal.ID, true); err == nil {
		t.Fatal("old acknowledgement could reset another retry")
	}
}

func TestExplicitReadDecisionIsScopedToDirectMessagePhase(t *testing.T) {
	if err := validateTextPhase(Launch{Phase: "message"}, provider.Reply{Outcome: "responded", MessageRead: true}); err != nil {
		t.Fatal("recipient explicit read choice was rejected", err)
	}
	for _, item := range []struct{ phase, outcome string }{{"scope", "clear"}, {"onboarding", "reviewed"}, {"attention", "responded"}, {"research", "researched"}} {
		if err := validateTextPhase(Launch{Phase: item.phase}, provider.Reply{Outcome: item.outcome, MessageRead: true}); err == nil || domain.AsFault(err).Code != domain.Provider {
			t.Fatal("another phase acknowledged reading an unrelated message", item, err)
		}
	}
}

func TestTextResponseSemanticFenceChangesOnlyWithRealInputContext(t *testing.T) {
	launch := Launch{Phase: "scope", Task: &domain.Task{ID: "task_exact", SpecGeneration: 1, DiscussionGeneration: 2}, Project: &domain.Project{Epoch: 1}}
	first := textActionHash(launch)
	launch.ActionKey = "explicit:new"
	if textActionHash(launch) != first {
		t.Fatal("operation ID reset semantic response fence")
	}
	copyTask := *launch.Task
	copyTask.SpecGeneration++
	launch.Task = &copyTask
	if textActionHash(launch) == first {
		t.Fatal("new specification was hidden by old response fence")
	}
	launch.Phase = "acceptance"
	if textActionHash(launch) == first {
		t.Fatal("different preparation phase reused rejection")
	}
}

func TestRejectedApplyingReplyStaysFencedRatherThanDiscardingPossibleEffects(t *testing.T) {
	f := newPermissionFixture(t)
	ctx := context.Background()
	launch := Launch{Phase: "scope", Task: &f.task, Project: &f.project}
	contextData, _ := json.Marshal(launch)
	reply := provider.Reply{Outcome: "reviewed", Summary: "fixture rejected review"}
	replyData, _ := json.Marshal(reply)
	journal := local.Journal{ID: "invocation_applying", Kind: "scope", State: "applying", Context: contextData, Reply: replyData, CreatedAt: f.now}
	if err := f.state.SaveJournal(ctx, journal); err != nil {
		t.Fatal(err)
	}
	if err := f.engine.applyText(ctx, &journal, launch, reply); err == nil {
		t.Fatal("invalid applying reply accepted")
	}
	pending, err := f.state.Journals(ctx, true)
	if err != nil || len(pending) != 1 || pending[0].State != "applying" {
		t.Fatal("possible applied effects were discarded", pending, err)
	}
}

func TestContinuationReplayPreservesPendingEffectsAndChangedSources(t *testing.T) {
	for _, tc := range []struct {
		name, state, target, wantState string
		wantCode                       domain.Code
	}{
		{"applying", "applying", "task_missing", "applying", domain.Prerequisite},
		{"missing history", "reply-prepared", "task_valid", "reply-prepared", domain.Prerequisite},
		{"changed source", "reply-prepared", "task_missing", "stale", domain.Conflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPushFixture(t)
			ctx := context.Background()
			source := domain.Message{ID: "message_followup", SenderID: "agent_founder", RecipientID: f.me.ID, Kind: "direct", State: "pending", ResponseRequest: true, Revision: 1}
			current := source
			if tc.wantState == "stale" {
				current.Revision++
			}
			f.messages[source.ID] = current
			launch := Launch{Phase: "message", AgentID: f.me.ID, Message: &source, ReferencedTasks: []domain.Task{{
				ID: "task_valid", Status: domain.Paused, ProjectID: domain.AdhocProjectID, CreatedBy: f.me.ID, AssigneeID: f.me.ID, LastRunID: "run_old",
			}}}
			reply := provider.Reply{Outcome: "responded", Action: &provider.ConversationAction{TaskID: tc.target, Instructions: "Continue."}}
			j := local.Journal{ID: "invocation_followup", Kind: "message", State: tc.state}
			if err := f.engine.applyText(ctx, &j, launch, reply); err == nil || domain.AsFault(err).Code != tc.wantCode || j.State != tc.wantState {
				t.Fatalf("expected %s with %s, got %s with %v", tc.wantState, tc.wantCode, j.State, err)
			}
		})
	}
}

func TestConversationReferencesPrioritizeRequestQuoteAndRecentHistory(t *testing.T) {
	id := func(digit string) string { return "task_" + strings.Repeat(digit, 32) }
	direct := &domain.Message{ID: "now", Body: id("6"), ReplyToID: "quoted"}
	room := &domain.RoomMessage{ID: direct.ID, Body: direct.Body, ReplyToID: direct.ReplyToID}
	dm := Launch{Message: direct}
	chat := Launch{RoomMessage: room}
	for i, messageID := range []string{"a", "quoted", "b", "c", "d", "now"} {
		body := id(string("123456"[i]))
		dm.Thread = append(dm.Thread, domain.Message{ID: messageID, Body: body})
		chat.RoomHistory = append(chat.RoomHistory, domain.RoomMessage{ID: messageID, Body: body})
	}
	// The old chronological lookup dropped the most recent reference at the four-task limit.
	want := []string{id("6"), id("2"), id("5"), id("4"), id("3"), id("1")}
	for _, launch := range []*Launch{&dm, &chat} {
		if got := conversationReferences(launch, direct.Body); !slices.Equal(got, want) {
			t.Fatalf("reference order %v, want %v", got, want)
		}
	}
	if dm.Thread[0].ID != "a" || chat.RoomHistory[0].ID != "a" {
		t.Fatal("lookup reordered the conversation")
	}
}
