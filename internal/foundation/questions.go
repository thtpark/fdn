package foundation

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/thtpark/fdn/internal/domain"
)

// Unstructured comments can precede a worker's formal waiting report, or
// belong to a discussion with no assigned worker. Check the entire thread
// under the same transaction as admission. The latest history sequence orders
// current generations even when a question edit and an answer share a second.
func hasOpenQuestions(ctx context.Context, q queryer, task domain.Task) (bool, error) {
	if task.DiscussionGeneration == 0 {
		return false, nil
	}
	open, err := unansweredQuestions(ctx, q, task.ID, nil)
	return len(open) != 0, err
}

// When checking a recorded clarification, use its exact question IDs and
// respondents, including explicit requests written without punctuation.
func unansweredQuestions(ctx context.Context, q queryer, taskID string, wait *domain.Waiting) (map[string]domain.Entry, error) {
	rows, err := q.QueryContext(ctx, `SELECT e.data FROM entries e
WHERE e.task_id=? AND e.kind='comment' AND
 (json_extract(e.data,'$.parent_id') IS NOT NULL OR json_array_length(e.data,'$.mentions')>0
  OR json_extract(e.data,'$.body') GLOB '*[?？؟]*')
ORDER BY (SELECT max(sequence) FROM histories WHERE source_id=e.id)`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	open := make(map[string]domain.Entry)
	if wait != nil {
		for _, id := range wait.QuestionIDs {
			open[id] = domain.Entry{}
		}
	}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var entry domain.Entry
		if err := json.Unmarshal(raw, &entry); err != nil {
			return nil, err
		}
		if question, ok := open[entry.ParentID]; ok && domain.AnswersQuestion(question, entry) &&
			(wait == nil || len(question.Mentions) != 0 && slices.Contains(wait.RequestedIDs, entry.AuthorID)) {
			delete(open, question.ID)
		}
		if (wait == nil && entry.IsDiscussionQuestion()) || (wait != nil && slices.Contains(wait.QuestionIDs, entry.ID)) {
			open[entry.ID] = entry
		}
	}
	return open, rows.Err()
}

func preserveClarification(ctx context.Context, tx *sql.Tx, task domain.Task, next *domain.Waiting) error {
	old := task.Waiting
	if old == nil || old.Kind != "clarification" {
		return nil
	}
	open, err := unansweredQuestions(ctx, tx, task.ID, old)
	if err != nil {
		return err
	}
	for id, question := range open {
		if !slices.Contains(next.QuestionIDs, id) {
			return domain.Fail(domain.Prerequisite, "a follow-up cannot drop an unanswered question")
		}
		for _, recipient := range question.Mentions {
			if slices.Contains(old.RequestedIDs, recipient) != slices.Contains(next.RequestedIDs, recipient) {
				return domain.Fail(domain.Prerequisite, "a follow-up cannot change the respondents of an unanswered question")
			}
		}
	}
	return nil
}

// Cover implicit returns to TODO (specification edits, reassignment, builds
// and rework) as well as the dedicated status path. Keep unrelated comments,
// worklogs, pauses and recovery available while a decision is outstanding.
func checkDiscussion(ctx context.Context, tx *sql.Tx, task domain.Task, action string) error {
	if task.DiscussionGeneration == 0 {
		return nil
	}
	check := action == "approve" || action == "clarity" || action == "verify" ||
		(action == "claim" && task.ActiveRun != nil && task.ActiveRun.Kind != domain.RecoveryRun)
	if !check && task.Status == domain.Todo {
		if err := tx.QueryRowContext(ctx, "SELECT status<>? FROM tasks WHERE id=?", domain.Todo, task.ID).Scan(&check); err != nil {
			return err
		}
	}
	if !check {
		return nil
	}
	open, err := hasOpenQuestions(ctx, tx, task)
	if err != nil {
		return err
	}
	if open || task.Status == domain.Todo && task.Waiting != nil {
		return domain.Fail(domain.Prerequisite, "resolve the open questions in this task's discussion before proceeding")
	}
	return nil
}
