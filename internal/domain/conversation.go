package domain

import "slices"

// A direction question belongs only to the Founder the server addressed.
// Its audience must survive a reply, a new assignment or a changed task wait.
const FounderDirection = "direction"

func (entry Entry) IsDirectionQuestion() bool {
	return entry.Review != nil && entry.Review.Decision == FounderDirection
}

func RelevantComment(entry Entry, task Task, actor string) bool {
	return entry.Kind == "comment" && entry.AuthorID != actor &&
		((task.AssigneeID == actor && !entry.IsDirectionQuestion()) || slices.Contains(entry.Mentions, actor))
}
