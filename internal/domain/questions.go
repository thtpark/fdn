package domain

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Ignore punctuation in quoted examples, code, and query strings.
var questionExamples = regexp.MustCompile(
	"(?m)^[ \\t]*>.*|(?s:`{3}.*?`{3}|~~~.*?~~~)|`[^`\\n]*`|" +
		`"[^"\n]*"|“[^”\n]*”|‘[^’\n]*’|(?:^|\s)'[^'\n]*'|(?:https?://|www\.)\S+|\]\([^\n)]*\)`)

func (e Entry) IsDiscussionQuestion() bool {
	if e.Kind != "comment" {
		return false
	}
	if e.IsDirectionQuestion() {
		return true
	}
	// Verification decisions include a generated assignee mention.
	if e.Review != nil && e.Review.Decision != "feedback" {
		return false
	}
	if !strings.ContainsAny(e.Body, "?？؟") {
		return false
	}
	text := strings.TrimSpace(questionExamples.ReplaceAllString(e.Body, " "))
	if len(e.Mentions) != 0 {
		return strings.Contains(text, "@{") && strings.ContainsAny(text, "?？؟")
	}
	// A question can predate an assignment. A reply can also introduce a
	// follow-up ("Which build?") without repeating the original mention.
	return !strings.Contains(text, "@{") &&
		(strings.HasSuffix(text, "?") || strings.HasSuffix(text, "？") || strings.HasSuffix(text, "؟")) &&
		strings.ContainsFunc(text, unicode.IsLetter)
}

// AnswersQuestion checks the reply link and the recipients of this particular
// question. Reviewing whether an answer is sufficient remains a separate step.
func AnswersQuestion(q, reply Entry) bool {
	return q.ID != "" && q.Kind == "comment" && reply.Kind == "comment" && reply.AuthorID != "" &&
		reply.TaskID == q.TaskID && reply.ParentID == q.ID && reply.AuthorID != q.AuthorID &&
		(slices.Contains(q.Mentions, reply.AuthorID) || (len(q.Mentions) == 0 && q.IsDiscussionQuestion())) &&
		strings.TrimSpace(reply.Body) != "" &&
		reply.UpdatedAt >= q.UpdatedAt
}

// HasOpenQuestions takes a complete task discussion. Entry IDs are random, so
// an answer can precede the question in a page or appear on a different page.
func HasOpenQuestions(entries []Entry) bool {
	var open map[string]Entry
	for _, entry := range entries {
		if entry.IsDiscussionQuestion() {
			if open == nil {
				open = make(map[string]Entry)
			}
			open[entry.ID] = entry
		}
	}
	if len(open) == 0 {
		return false
	}
	for _, reply := range entries {
		if q, ok := open[reply.ParentID]; ok && AnswersQuestion(q, reply) {
			delete(open, q.ID)
		}
	}
	return len(open) != 0
}
