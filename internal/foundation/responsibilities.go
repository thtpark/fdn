package foundation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/thtpark/fdn/internal/domain"
)

func readResponsibility(ctx context.Context, q queryer, actor, id string) (domain.Responsibility, error) {
	a, err := activeIdentitySubject(ctx, q, actor)
	if err != nil {
		return domain.Responsibility{}, err
	}
	item, err := get[domain.Responsibility](ctx, q, "responsibilities", id)
	if err == nil && !a.Founder && a.ID != item.OwnerID {
		return domain.Responsibility{}, domain.Fail(domain.Denied, "only the Founder and current owner can read this responsibility")
	}
	return item, err
}

func (s *Store) Responsibilities(ctx context.Context, actor, project, owner, cursor string, limit int) (domain.Page[domain.Responsibility], error) {
	page := domain.Page[domain.Responsibility]{Items: []domain.Responsibility{}}
	a, err := s.actor(ctx, s.db, actor)
	if err != nil {
		return page, err
	}
	if !a.Founder {
		if owner != "" && owner != a.ID {
			return page, domain.Fail(domain.Denied, "only the Founder can list another owner's responsibilities")
		}
		owner = a.ID
	}
	limit, err = limitSize(limit)
	if err != nil {
		return page, err
	}
	// Leave room for complete, escaped check summaries in the response.
	if limit > 100 {
		return page, domain.Fail(domain.Invalid, "responsibility limit must be 1-100")
	}
	key := "responsibilities:" + domain.Hash(project) + ":" + owner
	last, err := readCursor(cursor, actor, key)
	if err != nil {
		return page, err
	}
	query, args := "SELECT data FROM responsibilities WHERE id>?", []any{last}
	if project != "" {
		query += " AND project_id=?"
		args = append(args, project)
	}
	if owner != "" {
		query += " AND owner_id=?"
		args = append(args, owner)
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY id LIMIT ?", append(args, limit+1)...)
	if err != nil {
		return page, err
	}
	page.Items, err = scanJSON[domain.Responsibility](rows)
	if err == nil && len(page.Items) > limit {
		page.Items = page.Items[:limit]
		page.NextCursor = makeCursor(actor, key, page.Items[limit-1].ID)
	}
	return page, err
}

func (s *Store) Responsibility(ctx context.Context, actor, id string) (domain.Responsibility, error) {
	view, err := s.readSnapshot(ctx)
	if err != nil {
		return domain.Responsibility{}, err
	}
	defer view.Close()
	if _, err := s.actor(ctx, view, actor); err != nil {
		return domain.Responsibility{}, err
	}
	item, err := readResponsibility(ctx, view, actor, id)
	if err != nil {
		return domain.Responsibility{}, err
	}
	// Keep the last linked task and handoff work in the bounded live view,
	// even when newer unrelated activity would otherwise displace them.
	// Never copy task bodies, workspace bindings or private run context.
	handoff, err := json.Marshal(item.Handoff)
	if err != nil {
		return item, err
	}
	rows, err := view.QueryContext(ctx, `SELECT id, json_extract(data,'$.title'), status,
      json_extract(data,'$.revision'), json_extract(data,'$.updated_at'), assignee_id,
      substr(coalesce(json_extract(data,'$.result.summary'),''),1,256)
      FROM tasks WHERE project_id=? AND (archived=0 OR id=?) AND json_extract(data,'$.management_key') IS NULL
      ORDER BY id=? DESC,
        id IN (SELECT json_extract(value, '$.task_id') FROM json_each(?, '$.tasks')) DESC,
        json_extract(data,'$.updated_at') DESC, id DESC LIMIT 40`,
		item.ProjectID, item.LastTaskID, item.LastTaskID, string(handoff))
	if err != nil {
		return domain.Responsibility{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var task domain.ResponsibilityTask
		if err := rows.Scan(&task.ID, &task.Title, &task.Status, &task.Revision, &task.UpdatedAt, &task.AssigneeID, &task.Summary); err != nil {
			return domain.Responsibility{}, err
		}
		if len(task.Summary) > 256 {
			task.Summary = task.Summary[:256]
			for !utf8.ValidString(task.Summary) {
				task.Summary = task.Summary[:len(task.Summary)-1]
			}
		}
		item.RecentTasks = append(item.RecentTasks, task)
	}
	return item, rows.Err()
}

var githubRepository = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9_.-]{1,100}$`)

func validateResponsibility(req domain.ResponsibilityRequest) error {
	if req.ProjectID == domain.AdhocProjectID {
		return domain.Fail(domain.Invalid, "Adhoc is reserved for individual actions")
	}
	if req.IntervalMinutes < 5 || req.IntervalMinutes > 10080 {
		return domain.Fail(domain.Invalid, "interval_minutes must be between 5 and 10080")
	}
	if req.Trigger != "tools" && len(req.Tools) != 0 {
		return domain.Fail(domain.Invalid, "only a tools responsibility accepts tool names")
	}
	if req.Trigger != "github" && req.Repository != "" {
		return domain.Fail(domain.Invalid, "only GitHub accepts a repository")
	}
	switch req.Trigger {
	case "github":
		if !githubRepository.MatchString(req.Repository) || strings.HasSuffix(req.Repository, "/.") || strings.HasSuffix(req.Repository, "/..") {
			return domain.Fail(domain.Invalid, "GitHub requires a bounded owner/repository name")
		}
	case "tools":
		if err := domain.ValidateResponsibilityTools(req.Tools); err != nil {
			return err
		}
	case "project", "schedule":
	default:
		return domain.Fail(domain.Invalid, "trigger must be project, github, schedule or tools")
	}
	if strings.ContainsAny(req.Title, "\r\n") {
		return domain.Fail(domain.Invalid, "title must fit on a single line")
	}
	if err := domain.CheckText(req.Title, "title", 160, true); err != nil {
		return err
	}
	if err := domain.CheckText(req.Instructions, "instructions", 8192, true); err != nil {
		return err
	}
	return domain.CheckText(req.Reason, "reason", 8192, false)
}

func (s *Store) saveResponsibility(ctx context.Context, tx *sql.Tx, item domain.Responsibility, actor, action, reason string) (domain.Responsibility, error) {
	item.Revision++
	data, err := encode(item)
	if err != nil {
		return domain.Responsibility{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO responsibilities(id,project_id,owner_id,data) VALUES(?,?,?,?)
       ON CONFLICT(id) DO UPDATE SET owner_id=excluded.owner_id,data=excluded.data`, item.ID, item.ProjectID, item.OwnerID, data); err != nil {
		return domain.Responsibility{}, err
	}
	return item, s.history(ctx, tx, item.ID, actor, action, item, reason)
}

func (s *Store) SetResponsibility(ctx context.Context, actor string, req domain.ResponsibilityRequest) (domain.Responsibility, error) {
	return mutate(ctx, s, actor, "responsibility.set", req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.Responsibility, error) {
		var item domain.Responsibility
		if !a.Founder {
			return item, domain.Fail(domain.Denied, "only the Founder may change standing assignments")
		}
		if err := validateResponsibility(req); err != nil {
			return item, err
		}
		p, err := s.writeProject(ctx, tx, req.ProjectID, actor)
		if err != nil {
			return item, err
		}
		if p.Archived {
			return item, domain.Fail(domain.Prerequisite, "project is archived")
		}
		owner, err := activeIdentitySubject(ctx, tx, req.OwnerID)
		if err != nil {
			return item, err
		}
		if owner.Founder {
			return item, domain.Fail(domain.Invalid, "assign the responsibility to a non-Founder agent")
		}
		if req.ID == "" {
			if req.ExpectedRevision != 0 {
				return item, domain.Fail(domain.Invalid, "creating a responsibility requires revision zero")
			}
			item.ID, item.ProjectID = domain.NewID("responsibility"), p.ID
		} else {
			item, err = get[domain.Responsibility](ctx, tx, "responsibilities", req.ID)
			if err != nil {
				return item, err
			}
			if item.ProjectID != p.ID {
				return item, domain.Fail(domain.Invalid, "the responsibility belongs to another project")
			}
			if err := expect(item.Revision, req.ExpectedRevision); err != nil {
				return item, err
			}
			// A different observation scope must not inherit private findings or
			// reuse an unrelated pending draft. Keep actual tasks and audit records.
			if (item.Trigger == "tools" || req.Trigger == "tools") &&
				(item.OwnerID != owner.ID || item.Trigger != req.Trigger || item.Instructions != req.Instructions || !slices.Equal(item.Tools, req.Tools)) {
				if _, err := tx.ExecContext(ctx, "DELETE FROM responsibility_followups WHERE responsibility_id=?", item.ID); err != nil {
					return item, err
				}
				item.LastCheckedAt, item.LastOutcome, item.LastSummary, item.LastTaskID, item.History = 0, "", "", "", nil
				item.Handoff = nil
			}
		}
		if req.Handoff != nil || (item.OwnerID != "" && item.OwnerID != owner.ID) {
			item.Handoff, err = s.reconcileResponsibility(ctx, tx, a, p, item, req)
			if err != nil {
				return item, err
			}
		}
		item.OwnerID, item.Title, item.Instructions = owner.ID, req.Title, req.Instructions
		item.Trigger, item.Repository, item.IntervalMinutes = req.Trigger, req.Repository, req.IntervalMinutes
		item.Tools = append([]string(nil), req.Tools...)
		item.Paused, item.Fingerprint = req.Paused, ""
		item.NextCheckAt = s.timestamp()
		if req.Paused {
			item.NextCheckAt = 0
		}
		return s.saveResponsibility(ctx, tx, item, actor, "set", req.Reason)
	})
}

func (s *Store) ReportResponsibility(ctx context.Context, actor, id string, req domain.ResponsibilityReport) (domain.Responsibility, error) {
	return mutate(ctx, s, actor, "responsibility.report:"+id, req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.Responsibility, error) {
		item, err := get[domain.Responsibility](ctx, tx, "responsibilities", id)
		if err != nil {
			return item, err
		}
		if a.ID != item.OwnerID || a.Founder || a.Mode != "ai" {
			return item, domain.Fail(domain.Denied, "only the assigned agent in AI mode may report checks")
		}
		if err := expect(item.Revision, req.ExpectedRevision); err != nil {
			return item, err
		}
		project, err := readProject(ctx, tx, item.ProjectID)
		if err != nil {
			return item, err
		}
		now := s.timestamp()
		if project.Archived || item.Paused || item.NextCheckAt <= 0 || item.NextCheckAt > now {
			return item, domain.Fail(domain.Conflict, "this responsibility is paused, archived or not yet due")
		}
		if err := domain.CheckText(req.Summary, "check summary", 4096, true); err != nil {
			return item, err
		}
		if err := domain.CheckText(req.Fingerprint, "fingerprint", 256, false); err != nil {
			return item, err
		}
		if req.Outcome != "clear" && req.Outcome != "attention" && req.Outcome != "blocked" {
			return item, domain.Fail(domain.Invalid, "outcome must be clear, attention or blocked")
		}
		if item.Trigger == "tools" && !(req.Outcome == "blocked" && req.Fingerprint == "") && !domain.ValidHash(req.Fingerprint) {
			return item, domain.Fail(domain.Invalid, "a tool observation requires a valid fingerprint")
		}
		if (req.TaskID != "" && req.Draft != nil) || (req.Outcome != "attention" && (req.TaskID != "" || req.Draft != nil)) {
			return item, domain.Fail(domain.Invalid, "only attention can link one task or propose a draft")
		}
		taskID := req.TaskID
		if taskID != "" {
			task, err := get[domain.Task](ctx, tx, "tasks", taskID)
			if err != nil {
				return item, err
			}
			if task.ProjectID != item.ProjectID {
				return item, domain.Fail(domain.Invalid, "linked task must belong to this project")
			}
			if item.Trigger == "tools" && task.Status.Terminal() {
				return item, domain.Fail(domain.Conflict, "the proposed follow-up is already closed")
			}
		} else if req.Draft != nil {
			taskID, err = s.responsibilityDraft(ctx, tx, item, req.Fingerprint, *req.Draft)
			if err != nil {
				return item, err
			}
		}
		item.LastCheckedAt, item.NextCheckAt = now, now+int64(item.IntervalMinutes)*60
		item.LastOutcome, item.LastSummary, item.LastTaskID = req.Outcome, req.Summary, taskID
		item.Fingerprint = req.Fingerprint
		check := domain.ResponsibilityCheck{OwnerID: actor, CheckedAt: now, Outcome: req.Outcome, Summary: req.Summary, TaskID: taskID}
		item.History = append([]domain.ResponsibilityCheck{check}, item.History[:min(len(item.History), 7)]...)
		return s.saveResponsibility(ctx, tx, item, actor, "check", req.Outcome)
	})
}

// The writer transaction serializes matching, creation, linkage and reporting.
// A reader can surface multiple independent subjects. Reuse an open proposal
// for the same subject, without letting one draft swallow all later findings.
// Older watches retain their original single pending follow-up behavior.
func (s *Store) responsibilityDraft(ctx context.Context, tx *sql.Tx, item domain.Responsibility, fingerprint string, draft domain.ResponsibilityDraft) (string, error) {
	task := domain.Task{
		ID: domain.NewID("task"), ProjectID: item.ProjectID,
		Title: draft.Title, Description: draft.Description, AcceptanceCriteria: draft.AcceptanceCriteria,
		Status: domain.Draft, Priority: domain.DefaultTaskRank, Importance: 2,
		SpecGeneration: 1, CreatedBy: item.OwnerID, CreatedAt: s.timestamp(),
		Policy:      domain.ApprovalPolicy{RequiredActors: []string{}, IndependentReadiness: true, IndependentVerification: true},
		RetryPolicy: domain.RetryPolicy{MaxRetries: 3, BackoffSeconds: 30},
	}
	if err := validateContent(task, true); err != nil {
		return "", err
	}
	if err := checkInlineAttachments(task.Description+"\n"+task.AcceptanceCriteria, nil); err != nil {
		return "", err
	}
	if fingerprint == "" {
		fingerprint = domain.Hash(draft.Title + "\x00" + draft.Description + "\x00" + draft.AcceptanceCriteria)
	}
	var linked, previous string
	var status domain.Status
	err := tx.QueryRowContext(ctx, `SELECT t.id, t.status, f.fingerprint FROM responsibility_followups f JOIN tasks t ON f.task_id=t.id
      WHERE f.responsibility_id=? AND (f.fingerprint=? OR (t.archived=0 AND t.status NOT IN (?,?,?)
       AND (? <> 'tools' OR json_extract(t.data,'$.title')=?)))
      ORDER BY f.fingerprint=? DESC, t.id LIMIT 1`,
		item.ID, fingerprint, domain.Done, domain.WontDo, domain.CancelledStatus, item.Trigger, task.Title, fingerprint).Scan(&linked, &status, &previous)
	if err == nil && item.Trigger == "tools" && status.Terminal() {
		// Preserve the attention finding without pointing at a closed task.
		return "", nil
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if err := s.saveTask(ctx, tx, &task, item.OwnerID, "responsibility-proposed", item.ID); err != nil {
			return "", err
		}
		linked = task.ID
	case err != nil || item.Trigger != "tools" || previous == fingerprint:
		return linked, err
	}
	// Remember changed evidence that matched by subject, too. Replaying that
	// exact condition after closure must not generate a replacement draft.
	_, err = tx.ExecContext(ctx, "INSERT INTO responsibility_followups(responsibility_id,fingerprint,task_id) VALUES(?,?,?)", item.ID, fingerprint, linked)
	return linked, err
}
