package domain

import "testing"

func TestDiscussionQuestionRecognizesTargetedQuestions(t *testing.T) {
	for _, body := range []string{"@{Founder} Can we release?", "Which country？ @{Founder}", "@{Founder} أي إصدار؟"} {
		e := Entry{Kind: "comment", Body: body, Mentions: []string{"owner"}}
		if !e.IsDiscussionQuestion() {
			t.Errorf("missed question %q", body)
		}
	}
	for _, body := range []string{
		"@{Founder} Status only", "What next?", "@{Founder} See https://example.org/a?q=1",
		"@{Founder} [source](docs?q=1)", "@{Founder} use `-?`", "@{Founder}\n> Reported issue?",
		"@{Founder} Example: \"Continue?\"", "Quoted mention `@{Founder}`?", "@{Founder}\n```\nresult?\n```",
	} {
		e := Entry{Kind: "comment", Body: body, Mentions: []string{"owner"}}
		if e.IsDiscussionQuestion() {
			t.Errorf("unexpected question %q", body)
		}
	}
	q := Entry{Kind: "comment", Mentions: []string{"owner"}, Body: "@{Founder} Please choose a region", Review: &ReviewReference{Decision: FounderDirection}}
	if !q.IsDiscussionQuestion() {
		t.Fatal("structured question ignored because it has no question mark")
	}
}

func TestOpenDiscussionMatchesNamedRepliesRegardlessOfPageOrder(t *testing.T) {
	q := Entry{TaskID: "t", ID: "q", AuthorID: "reviewer", Kind: "comment", Body: "@{Founder} Which region?", Mentions: []string{"owner"}, UpdatedAt: 6}
	r := Entry{TaskID: "t", ID: "r", ParentID: "q", AuthorID: "owner", Kind: "comment", Body: "US", UpdatedAt: 7}
	if HasOpenQuestions([]Entry{r, q}) {
		t.Fatal("missed a direct answer sorted before its question")
	}
	for _, change := range []func(*Entry){
		func(e *Entry) { e.Kind = "worklog" }, func(e *Entry) { e.TaskID = "other" },
		func(e *Entry) { e.AuthorID = "other" }, func(e *Entry) { e.ParentID = "" },
		func(e *Entry) { e.Body = "  " }, func(e *Entry) { e.UpdatedAt = 5 },
	} {
		unrelated := r
		change(&unrelated)
		if !HasOpenQuestions([]Entry{q, unrelated}) {
			t.Fatalf("unrelated response cleared the question: %+v", unrelated)
		}
	}
	r.Body, r.Mentions = "US. @{reviewer} Which city?", []string{"reviewer"}
	if !HasOpenQuestions([]Entry{q, r}) {
		t.Fatal("reply with a new question incorrectly cleared the discussion")
	}
}

func TestUnaddressedQuestionsAndFollowUps(t *testing.T) {
	for _, body := range []string{"What is the problem?", "Which date？  ", "أي تاريخ؟"} {
		q := Entry{Kind: "comment", TaskID: "t", ID: "q", Body: body, AuthorID: "founder"}
		if !HasOpenQuestions([]Entry{q}) {
			t.Errorf("missed an unaddressed question %q", body)
		}
		reply := Entry{Kind: "comment", TaskID: q.TaskID, ParentID: q.ID, Body: "Friday.", AuthorID: q.AuthorID}
		if !HasOpenQuestions([]Entry{q, reply}) {
			t.Error("question author answered their own request")
		}
		reply.AuthorID = "delegate"
		if HasOpenQuestions([]Entry{q, reply}) {
			t.Error("direct response by another participant was ignored")
		}
		reply.ID, reply.Body = "followup", "Did you mean this Friday?"
		if !HasOpenQuestions([]Entry{reply, q}) {
			t.Error("a follow-up question cleared the whole discussion")
		}
		answer := Entry{Kind: "comment", ID: "answer", AuthorID: q.AuthorID, TaskID: q.TaskID, ParentID: reply.ID, Body: "Yes."}
		if HasOpenQuestions([]Entry{answer, q, reply}) {
			t.Error("answered follow-up still blocked the thread")
		}
	}
	for _, body := range []string{
		"?", "???", "Which date? We settled on Friday.", "See https://example.org/logs?ref=1",
		"Use `isReady?`", "> What is the problem?", "A quoted 'When?'", "Example: “Where?”",
		"Text\n~~~\ntry?\n~~~", "The docs say \"Continue?\"",
	} {
		if (Entry{Kind: "comment", Body: body}).IsDiscussionQuestion() {
			t.Errorf("created an unexpected hold for %q", body)
		}
	}
}
