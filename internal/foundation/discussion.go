package foundation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
)

var (
	mentionPattern           = regexp.MustCompile(`@\{([^{}\r\n]{1,128})\}`)
	mentionIDPattern         = regexp.MustCompile(`^agent_[0-9a-f]{32}$`)
	readinessFeedbackPattern = regexp.MustCompile(`^invocation_[0-9a-f]{32}\.readiness-feedback$`)
)

const readinessUpdate = "readiness-update"

func resolveMentions(ctx context.Context, tx *sql.Tx, body, author string) ([]string, error) {
	out := []string{}
	var names map[string][]string
	for _, match := range mentionPattern.FindAllStringSubmatch(body, -1) {
		id := match[1]
		if !mentionIDPattern.MatchString(id) {
			if names == nil {
				rows, err := tx.QueryContext(ctx, "SELECT data FROM agents WHERE active = 1")
				if err != nil {
					return nil, err
				}
				agents, err := scanJSON[domain.Agent](rows)
				if err != nil {
					return nil, err
				}
				names = make(map[string][]string, len(agents))
				for _, agent := range agents {
					key := strings.ToLower(agent.Name)
					names[key] = append(names[key], agent.ID)
				}
			}
			matches := names[strings.ToLower(id)]
			if len(matches) == 0 {
				return nil, domain.Fail(domain.NotFound, "mentioned agent name is not active or does not exist; use an active agent name or agent ID")
			}
			if len(matches) != 1 {
				return nil, domain.Fail(domain.Conflict, "mentioned agent name is ambiguous; use the agent ID")
			}
			id = matches[0]
		}
		if id != author && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (s *Store) saveEntry(ctx context.Context, tx *sql.Tx, entry *domain.Entry, actor, action string) error {
	mentions, err := resolveMentions(ctx, tx, entry.Body, entry.AuthorID)
	if err != nil {
		return err
	}
	entry.Mentions = mentions
	return s.persistEntry(ctx, tx, entry, actor, action)
}

func (s *Store) persistEntry(ctx context.Context, tx *sql.Tx, entry *domain.Entry, actor, action string) error {
	return s.persistEntryWithTask(ctx, tx, entry, nil, actor, action, "discussion")
}

func (s *Store) persistEntryWithTask(ctx context.Context, tx *sql.Tx, entry *domain.Entry, preparedTask *domain.Task, actor, action, taskAction string, reasons ...string) error {
	data, err := encode(entry)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO entries(id, data, task_id, author_id, kind) VALUES(?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET data=excluded.data`, entry.ID, data, entry.TaskID, entry.AuthorID, entry.Kind)
	if err != nil {
		return err
	}
	if entry.Kind == "comment" {
		if _, err := tx.ExecContext(ctx, "UPDATE attention SET state = 'stale' WHERE entry_id = ? AND generation <> ?", entry.ID, entry.Generation); err != nil {
			return err
		}
		for _, recipient := range entry.Mentions {
			var active int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM agents WHERE id = ? AND active = 1", recipient).Scan(&active); err != nil {
				return err
			}
			if active != 0 {
				if _, err := tx.ExecContext(ctx, "INSERT INTO attention(agent_id, entry_id, generation, task_id, state) VALUES(?, ?, ?, ?, 'pending') ON CONFLICT DO NOTHING", recipient, entry.ID, entry.Generation, entry.TaskID); err != nil {
					return err
				}
			}
		}
	}
	if err := s.history(ctx, tx, entry.ID, actor, action, entry, reasons...); err != nil {
		return err
	}
	var task domain.Task
	if preparedTask != nil {
		task = *preparedTask
	} else {
		task, err = get[domain.Task](ctx, tx, "tasks", entry.TaskID)
		if err != nil {
			return err
		}
	}
	if entry.Kind == "comment" {
		task.DiscussionGeneration++
		task.Clarity = nil
		if err := s.saveTask(ctx, tx, &task, actor, taskAction); err != nil {
			return err
		}
	}
	return s.event(ctx, tx, entry.Kind, entry.ID, task.ID, task.ProjectID)
}

func (s *Store) prepareCommentFeedback(ctx context.Context, tx *sql.Tx, a domain.Agent, opID string, task *domain.Task, entry *domain.Entry) (bool, error) {
	if entry.Kind != "comment" || task.ArchivedAt != 0 || task.Repetitive || task.AssigneeID == "" || a.ID == task.AssigneeID {
		return false, nil
	}
	project, err := get[domain.Project](ctx, tx, "projects", task.ProjectID)
	if err != nil {
		return false, err
	}
	if project.Archived {
		return false, nil
	}
	if task.Status == domain.Running && task.ActiveRun != nil && task.ActiveRun.Kind == domain.ExecutionRun {
		entry.Review = &domain.ReviewReference{RunID: task.ActiveRun.ID, SpecGeneration: task.SpecGeneration, Decision: "feedback"}
		return false, nil
	}
	if task.Result == nil || task.Result.SpecGeneration != task.SpecGeneration || task.ActiveRun != nil {
		return false, nil
	}
	if len(task.PendingDependencies) != 0 || (task.Status != domain.Completed && task.Status != domain.Todo) {
		return false, nil
	}
	if task.Waiting != nil {
		if task.Status != domain.Completed || task.Waiting.Kind != "verification" || !eligibleApprover(a, project, *task, true) {
			return false, nil
		}
	}
	if open, err := hasOpenQuestions(ctx, tx, *task); err != nil || open {
		return false, err
	}
	if _, err := activeIdentitySubject(ctx, tx, task.AssigneeID); err != nil {
		var fault *domain.Fault
		if errors.As(err, &fault) && (fault.Code == domain.Denied || fault.Code == domain.NotFound) {
			return false, nil
		}
		return false, err
	}
	refreshed := false
	if eligibleApprover(a, project, *task, false) &&
		strings.TrimSpace(task.Description) != "" && strings.TrimSpace(task.AcceptanceCriteria) != "" {
		if _, err := s.verifyLiveTaskReferences(ctx, tx, *task, a.ID, task.AssigneeID); err == nil {
			task.Readiness = &domain.Approval{ActorID: a.ID, SpecGeneration: task.SpecGeneration, ProjectEpoch: project.Epoch, At: s.timestamp(), OperationID: opID}
			task.Attempts, task.Failures, task.NextAttemptAt = 0, 0, 0
			refreshed = true
		}
	}
	if !refreshed {
		valid, err := s.validApproval(ctx, tx, project, *task, task.Readiness, false)
		if err != nil {
			return false, err
		}
		if !valid {
			return false, nil
		}
	}
	entry.Review = &domain.ReviewReference{SpecGeneration: task.Result.SpecGeneration, ResultGeneration: task.ResultGeneration, Decision: "feedback"}
	if task.Status != domain.Completed {
		return false, nil
	}
	task.Status = domain.Todo
	task.Verification, task.RetryApproval, task.Clarity, task.Waiting = nil, nil, nil, nil
	task.UnsafeRetry = false
	task.RecoveryRunID, task.RecoveryAttempts = "", 0
	return true, nil
}

// A delegate can stop one review for direction. The server selects the recipient
// and commits the question, task mention and wait in the same operation.
func (s *Store) askFounder(ctx context.Context, tx *sql.Tx, a domain.Agent, p domain.Project, t domain.Task, req domain.TaskChange) (domain.Task, error) {
	if a.Founder || !slices.Contains(p.Delegates, a.ID) || a.ID == t.AssigneeID || p.ID == domain.AdhocProjectID {
		return t, domain.Fail(domain.Denied, "a current independent project delegate is required")
	}
	if req.SpecGeneration != t.SpecGeneration {
		return t, domain.Fail(domain.Conflict, "specification changed")
	}
	if (t.Status != domain.Draft && t.Status != domain.Todo && t.Status != domain.Backlogged) ||
		(t.Repetitive && (t.Recurrence == nil || t.Recurrence.Paused || t.Recurrence.ReconcileRequired)) ||
		t.Waiting != nil || t.ActiveRun != nil || t.UnsafeRetry || t.RetryApproval != nil ||
		(t.Readiness != nil && t.Readiness.ProjectEpoch == p.Epoch && t.Readiness.SpecGeneration == t.SpecGeneration) ||
		(t.Result != nil && t.Result.SpecGeneration == t.SpecGeneration) {
		return t, domain.Fail(domain.Prerequisite, "direction is limited to pending triage or readiness")
	}
	if t.Status == domain.Todo && !eligibleApprover(a, p, t, false) {
		return t, domain.Fail(domain.Denied, "current readiness reviewer required")
	}
	// Keep the assignment but return pending readiness to triage. The reply
	// provides context for a fresh review, never an implicit TODO transition.
	t.Status = domain.Draft
	return s.publishDirection(ctx, tx, a, t, "", req.Reason)
}

func (s *Store) publishDirection(ctx context.Context, tx *sql.Tx, a domain.Agent, t domain.Task, runID, body string) (domain.Task, error) {
	if err := domain.CheckText(body, "Founder question", 8192, true); err != nil {
		return t, err
	}
	if mentionPattern.MatchString(body) {
		return t, domain.Fail(domain.Invalid, "the server addresses the Founder question")
	}
	if err := checkInlineAttachments(body, nil); err != nil {
		return t, err
	}
	founder, err := activeFounder(ctx, tx)
	if err != nil {
		return t, err
	}
	now := s.timestamp()
	question := domain.Entry{ID: domain.NewID("comment"), TaskID: t.ID, Kind: "comment", AuthorID: a.ID,
		Review: &domain.ReviewReference{RunID: runID, SpecGeneration: t.SpecGeneration, ResultGeneration: t.ResultGeneration, Decision: domain.FounderDirection},
		Body:   "@{" + founder.ID + "} " + body, Mentions: []string{founder.ID}, Generation: 1, Revision: 1, CreatedAt: now, UpdatedAt: now}
	t.Waiting = &domain.Waiting{Kind: "direction", Reason: body, RequestedIDs: []string{founder.ID}, QuestionIDs: []string{question.ID}, Since: now}
	if err := s.persistEntryWithTask(ctx, tx, &question, &t, a.ID, "create", "ask-founder"); err != nil {
		return t, err
	}
	return get[domain.Task](ctx, tx, "tasks", t.ID)
}

// The reviewer may no longer own the task. Notify them of an answer without
// copying the question or response into a private conversation.
func (s *Store) notifyVerifier(ctx context.Context, tx *sql.Tx, task domain.Task, question, answer domain.Entry) error {
	project, err := get[domain.Project](ctx, tx, "projects", task.ProjectID)
	if err != nil {
		return err
	}
	if !slices.Contains(project.Delegates, question.AuthorID) && !slices.Contains(project.Verifiers, question.AuthorID) {
		return nil
	}
	reviewer, err := get[domain.Agent](ctx, tx, "agents", question.AuthorID)
	if err != nil {
		return err
	}
	if reviewer.ID == task.AssigneeID || !eligibleApprover(reviewer, project, task, true) {
		return nil
	}
	notice := "Founder replied at @" + answer.ID + " on @" + task.ID + ". Check the current result against the agreed criteria. Inspect the prior review, discussion and external effects before accepting, requesting rework or using requeue-verification for a fresh review. Do not repeat an uncertain action."
	id := domain.NewOrderedID("message")
	_, err = insertMessage(ctx, tx, domain.Message{ID: id, ThreadID: id, SenderID: answer.AuthorID, RecipientID: reviewer.ID, Body: notice,
		Origin: "service", Kind: "direct", State: "pending", CreatedAt: s.timestamp(), Revision: 1})
	return err
}

// Only the independent reviewer's explicit status update can opt out of
// implicit attention. The operation name alone never classifies a comment.
// Uncertain intent stays visible as normal feedback. A stale status update
// must never reopen completed work or interrupt a run or clarification.
func readinessUpdateContext(ctx context.Context, tx *sql.Tx, a domain.Agent, task *domain.Task, req domain.EntryRequest, entry *domain.Entry) (string, error) {
	if !req.Informational || a.Founder || !readinessFeedbackPattern.MatchString(req.OperationID) ||
		entry.Kind != "comment" || entry.Generation != 1 || entry.ParentID != "" || entry.Review != nil ||
		len(entry.Mentions) != 0 || len(entry.Attachments) != 0 || strings.Contains(entry.Body, "@{") || strings.ContainsAny(entry.Body, "?？؟") {
		return "", nil
	}
	if err := expect(task.Revision, req.ExpectedRevision); err != nil {
		return "", err
	}
	project, err := get[domain.Project](ctx, tx, "projects", task.ProjectID)
	if err != nil {
		return "", err
	}
	if task.Status != domain.Todo || task.ActiveRun != nil || task.Waiting != nil || task.Result != nil ||
		(task.Readiness != nil && task.Readiness.ProjectEpoch == project.Epoch && task.Readiness.SpecGeneration == task.SpecGeneration) ||
		(task.Repetitive && (task.Recurrence == nil || task.Recurrence.Paused || task.Recurrence.ReconcileRequired)) ||
		task.ArchivedAt != 0 || task.AssigneeID == "" ||
		task.AssigneeID == a.ID || !eligibleApprover(a, project, *task, false) {
		return "", domain.Fail(domain.Conflict, "informational readiness review is no longer current")
	}
	return fmt.Sprintf("Specification %d, project epoch %d, assignee %s", task.SpecGeneration, project.Epoch, task.AssigneeID), nil
}

func (s *Store) saveCommentOrWorklog(ctx context.Context, tx *sql.Tx, a domain.Agent, req domain.EntryRequest, task *domain.Task, entry *domain.Entry, action string) error {
	var parent domain.Entry
	if entry.ParentID != "" {
		var err error
		parent, err = get[domain.Entry](ctx, tx, "entries", entry.ParentID)
		if err != nil {
			return err
		}
		if parent.TaskID != task.ID || parent.Kind != "comment" || entry.Kind != "comment" {
			return domain.Fail(domain.Invalid, "replies must reference a comment in this task")
		}
	}
	mentions, err := resolveMentions(ctx, tx, entry.Body, entry.AuthorID)
	if err != nil {
		return err
	}
	entry.Mentions = mentions
	taskAction := "discussion"
	contextKey, err := readinessUpdateContext(ctx, tx, a, task, req, entry)
	if err != nil {
		return err
	}
	if contextKey != "" {
		if err := s.persistEntryWithTask(ctx, tx, entry, task, a.ID, readinessUpdate, taskAction, contextKey); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO attention(agent_id,entry_id,generation,task_id,state) VALUES(?,?,?,?,'deferred')`,
			task.AssigneeID, entry.ID, entry.Generation, task.ID)
		return err
	}
	if entry.Kind == "comment" {
		// The original question identifies guidance even after the first answer.
		// An edit or follow-up must never become implicit approval or rework.
		if a.Founder && parent.IsDirectionQuestion() && slices.Contains(parent.Mentions, a.ID) {
			if strings.TrimSpace(entry.Body) == "" {
				return domain.Fail(domain.Invalid, "Founder direction requires a written answer")
			}
			if w := task.Waiting; action == "create" && w != nil && w.Kind == "direction" &&
				slices.Contains(w.RequestedIDs, a.ID) && slices.Contains(w.QuestionIDs, parent.ID) {
				task.Waiting = nil
				if task.Status == domain.Completed {
					if err := s.notifyVerifier(ctx, tx, *task, parent, *entry); err != nil {
						return err
					}
					task.Waiting = &domain.Waiting{Kind: domain.VerificationRun, QuestionIDs: []string{parent.ID},
						Reason: "Founder replied. Inspect the prior run and external effects before deciding.", Since: s.timestamp()}
				}
				if _, err := tx.ExecContext(ctx, "UPDATE attention SET state='handled' WHERE agent_id=? AND entry_id=? AND generation=? AND state='pending'", a.ID, parent.ID, parent.Generation); err != nil {
					return err
				}
			}
			return s.persistEntryWithTask(ctx, tx, entry, task, a.ID, action, "founder-reply")
		}
		// Asking or answering a question is not a rework request. In particular
		// do not reopen a completed task or grant readiness through a reply.
		if entry.IsDiscussionQuestion() || parent.IsDiscussionQuestion() {
			return s.persistEntryWithTask(ctx, tx, entry, task, a.ID, action, taskAction)
		}
		resumed, err := s.prepareCommentFeedback(ctx, tx, a, req.OperationID, task, entry)
		if err != nil {
			return err
		}
		if resumed {
			taskAction = "discussion-rework"
		}
	}
	return s.persistEntryWithTask(ctx, tx, entry, task, a.ID, action, taskAction)
}

func (s *Store) CreateEntry(ctx context.Context, actor, taskID string, req domain.EntryRequest) (domain.Entry, error) {
	return mutate(ctx, s, actor, "entry.create:"+taskID, req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.Entry, error) {
		var e domain.Entry
		if req.Kind != "comment" && req.Kind != "worklog" {
			return e, domain.Fail(domain.Invalid, "entry kind must be comment or worklog")
		}
		if req.Informational && req.Kind != "comment" {
			return e, domain.Fail(domain.Invalid, "only a readiness comment can be informational")
		}
		hasFiles := req.AttachmentIDs != nil && len(*req.AttachmentIDs) != 0
		if err := domain.CheckText(req.Body, "entry body", 65536, !hasFiles); err != nil {
			return e, err
		}
		task, err := get[domain.Task](ctx, tx, "tasks", taskID)
		if err != nil {
			return e, err
		}
		if req.Informational && req.ExpectedRevision != 0 && req.ExpectedRevision != task.Revision {
			return e, domain.Fail(domain.Conflict, "task changed before the readiness update")
		}
		e = domain.Entry{ID: domain.NewID(req.Kind), TaskID: taskID, Kind: req.Kind, Body: req.Body,
			ParentID: req.ParentID, AuthorID: a.ID, Generation: 1, Revision: 1,
			CreatedAt: s.timestamp(), UpdatedAt: s.timestamp()}
		if req.AttachmentIDs != nil {
			var err error
			e.Attachments, err = s.resolveAttachments(ctx, tx, a.ID, "", *req.AttachmentIDs)
			if err != nil {
				return e, err
			}
		}
		if err := checkInlineAttachments(e.Body, e.Attachments); err != nil {
			return e, err
		}
		if err := s.saveCommentOrWorklog(ctx, tx, a, req, &task, &e, "create"); err != nil {
			return e, err
		}
		return e, nil
	})
}

func (s *Store) EditEntry(ctx context.Context, actor, id string, req domain.EntryRequest) (domain.Entry, error) {
	return mutate(ctx, s, actor, "entry.edit:"+id, req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.Entry, error) {
		e, err := get[domain.Entry](ctx, tx, "entries", id)
		if err != nil {
			return e, err
		}
		if e.AuthorID != a.ID {
			return e, domain.Fail(domain.Denied, "only the creator may edit a comment or worklog, including when requester is Founder")
		}
		if err := expect(e.Revision, req.ExpectedRevision); err != nil {
			return e, err
		}
		if req.Informational {
			return e, domain.Fail(domain.Invalid, "an edit cannot opt out of attention")
		}
		if (req.Kind != "" && req.Kind != e.Kind) || (req.ParentID != "" && req.ParentID != e.ParentID) {
			return e, domain.Fail(domain.Invalid, "kind and reply parent are immutable")
		}
		if req.AttachmentIDs != nil {
			e.Attachments, err = s.resolveAttachments(ctx, tx, a.ID, "", *req.AttachmentIDs)
			if err != nil {
				return e, err
			}
		}
		if err := domain.CheckText(req.Body, "entry body", 65536, len(e.Attachments) == 0); err != nil {
			return e, err
		}
		if err := checkInlineAttachments(req.Body, e.Attachments); err != nil {
			return e, err
		}
		task, err := get[domain.Task](ctx, tx, "tasks", e.TaskID)
		if err != nil {
			return e, err
		}
		if e.IsDirectionQuestion() {
			return e, domain.Fail(domain.Prerequisite, "the Founder question must match its original notification")
		}
		if e.Review != nil && e.Review.Decision == "feedback" {
			e.Review = nil
		}
		e.Body, e.UpdatedAt = req.Body, s.timestamp()
		e.Generation++
		e.Revision++
		if err := s.saveCommentOrWorklog(ctx, tx, a, req, &task, &e, "edit"); err != nil {
			return e, err
		}
		return e, nil
	})
}

func (s *Store) Entry(ctx context.Context, actor, id string) (domain.Entry, error) {
	if _, err := s.actor(ctx, s.db, actor); err != nil {
		return domain.Entry{}, err
	}
	return get[domain.Entry](ctx, s.db, "entries", id)
}

func (s *Store) Entries(ctx context.Context, actor, taskID, after string, limit int) (domain.Page[domain.Entry], error) {
	return s.entries(ctx, actor, taskID, after, limit, false)
}

// ContextEntries bounds repeated automated readiness feedback in a worker's
// discussion snapshot. Entries and direct entry lookup keep the complete record.
func (s *Store) ContextEntries(ctx context.Context, actor, taskID, after string, limit int) (domain.Page[domain.Entry], error) {
	return s.entries(ctx, actor, taskID, after, limit, true)
}

func (s *Store) entries(ctx context.Context, actor, taskID, after string, limit int, compact bool) (domain.Page[domain.Entry], error) {
	page := domain.Page[domain.Entry]{Items: []domain.Entry{}}
	if _, err := s.actor(ctx, s.db, actor); err != nil {
		return page, err
	}
	if _, err := get[domain.Task](ctx, s.db, "tasks", taskID); err != nil {
		return page, err
	}
	limit, err := limitSize(limit)
	if err != nil {
		return page, err
	}
	key, query := "entries:"+taskID, "SELECT data FROM entries WHERE task_id = ? AND id > ? ORDER BY id LIMIT ?"
	if compact {
		key, query = "context-entries:"+taskID, contextEntriesQuery
	}
	last, err := readCursor(after, actor, key)
	if err != nil {
		return page, err
	}
	rows, err := s.db.QueryContext(ctx, query, taskID, last, limit+1)
	if err != nil {
		return page, err
	}
	page.Items, err = scanJSON[domain.Entry](rows)
	if err != nil {
		return page, err
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		page.NextCursor = makeCursor(actor, key, page.Items[limit-1].ID)
	}
	return page, nil
}

func (s *Store) Attention(ctx context.Context, actor, after string, limit int) (domain.Page[domain.Attention], error) {
	page := domain.Page[domain.Attention]{Items: []domain.Attention{}}
	if _, err := s.actor(ctx, s.db, actor); err != nil {
		return page, err
	}
	limit, err := limitSize(limit)
	if err != nil {
		return page, err
	}
	last, err := readCursor(after, actor, "attention")
	if err != nil {
		return page, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT e.id,e.task_id,json_extract(e.data,'$.generation'),coalesce(a.state,'pending')
FROM entries e JOIN tasks t ON t.id=e.task_id
LEFT JOIN attention a ON a.agent_id=? AND a.entry_id=e.id AND a.generation=json_extract(e.data,'$.generation')
WHERE e.kind='comment' AND e.author_id<>? AND e.id>? AND coalesce(a.state,'pending')='pending'
AND ((t.assignee_id=? AND json_extract(e.data,'$.review.decision') IS NOT ?)
     OR EXISTS(SELECT 1 FROM json_each(e.data,'$.mentions') WHERE value=?))
ORDER BY e.id LIMIT ?`, actor, actor, last, actor, domain.FounderDirection, actor, limit+1)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var a domain.Attention
		if err := rows.Scan(&a.EntryID, &a.TaskID, &a.Generation, &a.State); err != nil {
			return page, err
		}
		page.Items = append(page.Items, a)
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		page.NextCursor = makeCursor(actor, "attention", page.Items[limit-1].EntryID)
	}
	return page, rows.Err()
}

func (s *Store) AttentionReceipt(ctx context.Context, actor, entryID string, req domain.AttentionRequest) (domain.Attention, error) {
	return mutate(ctx, s, actor, "attention.receipt:"+entryID, req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.Attention, error) {
		e, err := get[domain.Entry](ctx, tx, "entries", entryID)
		if err != nil {
			return domain.Attention{}, err
		}
		task, err := get[domain.Task](ctx, tx, "tasks", e.TaskID)
		if err != nil {
			return domain.Attention{}, err
		}
		if req.ExpectedRevision != 0 && req.ExpectedRevision != task.Revision {
			return domain.Attention{}, domain.Fail(domain.Conflict, "task changed before the source-bound attention receipt")
		}
		if !domain.RelevantComment(e, task, a.ID) || e.Generation != req.Generation {
			return domain.Attention{}, domain.Fail(domain.Conflict, "comment assignment, mention or body generation changed")
		}
		if req.State != "handled" && req.State != "deferred" {
			return domain.Attention{}, domain.Fail(domain.Invalid, "receipt state must be handled or deferred")
		}
		var current string
		err = tx.QueryRowContext(ctx, "SELECT state FROM attention WHERE agent_id = ? AND entry_id = ? AND generation = ?", a.ID, entryID, req.Generation).Scan(&current)
		if err == sql.ErrNoRows {
			current = "pending"
		} else if err != nil {
			return domain.Attention{}, err
		}
		if current != "pending" && current != req.State {
			return domain.Attention{}, domain.Fail(domain.Conflict, "attention is already disposed")
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO attention(agent_id,entry_id,generation,task_id,state) VALUES(?,?,?,?,?)
ON CONFLICT(agent_id,entry_id,generation) DO UPDATE SET state=excluded.state`, a.ID, entryID, req.Generation, e.TaskID, req.State)
		return domain.Attention{EntryID: e.ID, TaskID: e.TaskID, Generation: e.Generation, State: req.State}, err
	})
}

func (s *Store) validateWaiting(ctx context.Context, tx *sql.Tx, task domain.Task, actor string, waiting *domain.Waiting) error {
	if waiting == nil || waiting.Kind != "clarification" || len(waiting.RequestedIDs) == 0 || len(waiting.RequestedIDs) > 32 || len(waiting.QuestionIDs) == 0 || len(waiting.QuestionIDs) > 32 {
		return domain.Fail(domain.Invalid, "clarification requires bounded responsible actors and published question references")
	}
	if err := domain.CheckText(waiting.Reason, "waiting reason", 8192, true); err != nil {
		return err
	}
	mentioned := []string{}
	for _, id := range waiting.QuestionIDs {
		e, err := get[domain.Entry](ctx, tx, "entries", id)
		if err != nil {
			return err
		}
		if e.TaskID != task.ID || e.Kind != "comment" || e.AuthorID != actor {
			return domain.Fail(domain.Invalid, "blocking questions must be this worker's comments on this task")
		}
		if !slices.ContainsFunc(e.Mentions, func(id string) bool { return slices.Contains(waiting.RequestedIDs, id) }) {
			return domain.Fail(domain.Invalid, "each blocking question must mention a requested respondent")
		}
		mentioned = append(mentioned, e.Mentions...)
	}
	for _, id := range waiting.RequestedIDs {
		if _, err := activeIdentitySubject(ctx, tx, id); err != nil {
			return err
		}
		if !slices.Contains(mentioned, id) {
			return domain.Fail(domain.Invalid, "every requested respondent must be literally mentioned in a blocking question")
		}
	}
	return preserveClarification(ctx, tx, task, waiting)
}

func (s *Store) validateAnswers(ctx context.Context, tx *sql.Tx, task domain.Task, ids []string) error {
	if len(ids) == 0 || len(ids) > 64 {
		return domain.Fail(domain.Prerequisite, "review must identify current answers to every blocking question")
	}
	answered := map[string]bool{}
	for _, id := range ids {
		e, err := get[domain.Entry](ctx, tx, "entries", id)
		if err != nil {
			return err
		}
		if e.TaskID != task.ID || e.Kind != "comment" || !slices.Contains(task.Waiting.RequestedIDs, e.AuthorID) || !slices.Contains(task.Waiting.QuestionIDs, e.ParentID) {
			return domain.Fail(domain.Prerequisite, "answer must be a current reply from a requested respondent to a blocking question")
		}
		question, err := get[domain.Entry](ctx, tx, "entries", e.ParentID)
		if err != nil {
			return err
		}
		if len(question.Mentions) == 0 || !domain.AnswersQuestion(question, e) {
			return domain.Fail(domain.Prerequisite, "each answer must come from a respondent named on that question")
		}
		if question.Generation > 1 && question.UpdatedAt == e.UpdatedAt {
			var current bool
			if err := tx.QueryRowContext(ctx, "SELECT (SELECT max(sequence) FROM histories WHERE source_id=?) > (SELECT max(sequence) FROM histories WHERE source_id=?)", e.ID, question.ID).Scan(&current); err != nil {
				return err
			}
			if !current {
				return domain.Fail(domain.Prerequisite, "this answer predates the edited question")
			}
		}
		if _, err := activeIdentitySubject(ctx, tx, e.AuthorID); err != nil {
			return err
		}
		answered[e.ParentID] = true
	}
	for _, id := range task.Waiting.QuestionIDs {
		if !answered[id] {
			return domain.Fail(domain.Prerequisite, "a blocking question still lacks a reviewed answer")
		}
	}
	return nil
}
