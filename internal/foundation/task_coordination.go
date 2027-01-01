package foundation

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/thtpark/fdn/internal/domain"
)

// SQL18. Edges are an index of the task specification, never independent
// authorizations. Both directions must be cheap even on a long-lived board.
const taskCoordinationSchema = `
CREATE TABLE task_dependencies (
 task_id TEXT NOT NULL REFERENCES tasks(id),
 prerequisite_id TEXT NOT NULL REFERENCES tasks(id),
 PRIMARY KEY(task_id, prerequisite_id),
 CHECK(task_id <> prerequisite_id)
) WITHOUT ROWID;
CREATE INDEX task_dependents ON task_dependencies(prerequisite_id, task_id);
CREATE INDEX tasks_outcome_owner ON tasks(json_extract(data,'$.coordination.owner_id'), id)
 WHERE json_extract(data,'$.coordination.owner_id') IS NOT NULL;
`

// A task's acceptance criteria define its outcome. The owner follows the
// outcome through delegation but gains no assignment or approval privileges.
func configureTask(ctx context.Context, tx *sql.Tx, actor domain.Agent, project domain.Project, t *domain.Task, policy *domain.TaskCoordination) error {
	if policy == nil || t.Repetitive || t.ProjectID == domain.AdhocProjectID || t.ManagementKey != "" {
		return domain.Fail(domain.Invalid, "coordination requires an ordinary project task and a coordination object")
	}
	if t.Status.Terminal() || t.ActiveRun != nil {
		return domain.Fail(domain.Prerequisite, "cannot coordinate an active run or a closed task")
	}
	c := *policy
	clear := c.OwnerID == "" && len(c.DependsOn) == 0 && c.EscalateAfterMinutes == 0 && c.EscalateTo == ""
	if !authority(actor, project) {
		// Anyone who may propose a draft may also declare its prerequisites.
		// Only the project leadership may nominate other people or set alerts.
		if t.Revision != 0 || c.OwnerID != "" && c.OwnerID != actor.ID || c.EscalateTo != "" || c.EscalateAfterMinutes != 0 {
			return domain.Fail(domain.Denied, "changing coordination, assigning another owner or setting escalation requires project authority")
		}
	}
	if clear && t.Revision != 0 {
		if t.Coordination == nil {
			return domain.Fail(domain.Invalid, "task has no coordination policy to remove")
		}
	} else {
		clear = false
		if c.OwnerID == "" {
			c.OwnerID = actor.ID
			if t.Coordination != nil {
				c.OwnerID = t.Coordination.OwnerID
			}
		}
		if _, err := activeIdentitySubject(ctx, tx, c.OwnerID); err != nil {
			return err
		}
		if (c.EscalateAfterMinutes == 0) != (c.EscalateTo == "") || c.EscalateAfterMinutes < 0 || c.EscalateAfterMinutes > 365*24*60 {
			return domain.Fail(domain.Invalid, "escalation requires both escalate_to and escalate_after_minutes (1-525600)")
		}
		if c.EscalateTo != "" {
			lead, err := activeIdentitySubject(ctx, tx, c.EscalateTo)
			if err != nil {
				return err
			}
			if err := requireAuthority(lead, project); err != nil {
				return err
			}
		}
	}

	for _, link := range t.SupportRequests {
		if slices.Contains(c.DependsOn, link.TaskID) {
			return domain.Fail(domain.Invalid, "support dependencies are managed by the request")
		}
	}
	if len(c.DependsOn)+len(t.SupportRequests) > domain.MaxTaskDependencies {
		return domain.Fail(domain.Invalid, "too many direct task dependencies")
	}
	c.DependsOn = slices.Clone(c.DependsOn)
	slices.Sort(c.DependsOn)
	var old []string
	if t.Coordination != nil {
		old = t.Coordination.DependsOn
	}
	if previous := t.Coordination; previous != nil && slices.Equal(old, c.DependsOn) &&
		previous.OwnerID == c.OwnerID && previous.EscalateTo == c.EscalateTo && previous.EscalateAfterMinutes == c.EscalateAfterMinutes {
		return domain.Fail(domain.Invalid, "coordination is unchanged")
	}
	if !slices.Equal(old, c.DependsOn) {
		// Never reset an execution, recovery, question or retry fence to edit a graph.
		if t.LastRunID != "" || t.Waiting != nil || t.UnsafeRetry || t.Result != nil || t.Attempts != 0 || t.RecoveryRunID != "" {
			return domain.Fail(domain.Prerequisite, "change prerequisites before execution and after resolving holds")
		}
		if err := validateDependencies(ctx, tx, *t, c.DependsOn); err != nil {
			return err
		}
		if t.Revision != 0 {
			invalidate(t)
		}
	}
	if clear {
		t.Coordination = nil
	} else {
		t.Coordination = &c
	}
	return nil
}

func validateDependencies(ctx context.Context, tx *sql.Tx, t domain.Task, ids []string) error {
	for i, id := range ids {
		if !domain.ValidOperation(id) || id == t.ID || i > 0 && ids[i-1] == id {
			return domain.Fail(domain.Invalid, "prerequisites must be distinct task IDs other than this task")
		}
		prereq, err := get[domain.Task](ctx, tx, "tasks", id)
		if err != nil {
			return err
		}
		abandoned := (prereq.ArchivedAt != 0 || prereq.Status.Terminal()) && prereq.Status != domain.Done
		if prereq.ProjectID != t.ProjectID || prereq.Repetitive || abandoned {
			return domain.Fail(domain.Invalid, "each prerequisite must be a task in the same project, excluding templates and abandoned work")
		}
	}
	if len(ids) == 0 || t.Revision == 0 {
		return nil
	}
	// UNION visits each reachable task once, including in a diamond graph.
	encoded, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	var cycle bool
	err = tx.QueryRowContext(ctx, `WITH RECURSIVE upstream(id) AS (
 SELECT value FROM json_each(?) UNION
 SELECT d.prerequisite_id FROM task_dependencies d JOIN upstream u ON d.task_id=u.id
) SELECT EXISTS (SELECT 1 FROM upstream WHERE id=?)`, string(encoded), t.ID).Scan(&cycle)
	if err != nil {
		return err
	}
	if cycle {
		return domain.Fail(domain.Invalid, "task dependencies would form a cycle")
	}
	return nil
}

func taskPrerequisites(t domain.Task) []string {
	var ids []string
	if t.Coordination != nil {
		ids = slices.Clone(t.Coordination.DependsOn)
	}
	for _, support := range t.SupportRequests {
		ids = append(ids, support.TaskID)
	}
	return ids
}

func indexDependencies(ctx context.Context, tx *sql.Tx, t domain.Task) error {
	if t.Revision > 1 {
		if _, err := tx.ExecContext(ctx, "DELETE FROM task_dependencies WHERE task_id=?", t.ID); err != nil {
			return err
		}
	}
	for _, id := range taskPrerequisites(t) {
		if _, err := tx.ExecContext(ctx, "INSERT INTO task_dependencies(task_id,prerequisite_id) VALUES(?,?)", t.ID, id); err != nil {
			return err
		}
	}
	return nil
}

// Only accepted work satisfies a prerequisite. In particular, a result
// awaiting independent verification or a cancelled task is not sufficient.
func pendingDependencies(ctx context.Context, tx queryer, t domain.Task) ([]string, error) {
	if t.Coordination == nil || len(t.Coordination.DependsOn) == 0 {
		// Assistance may be the only dependency, even after execution began.
		if len(t.SupportRequests) == 0 {
			return nil, nil
		}
	}
	ids, err := json.Marshal(taskPrerequisites(t))
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT d.value FROM json_each(?) d
 LEFT JOIN tasks t ON t.id=d.value AND t.project_id=?
 WHERE t.status IS NULL OR t.status<>? ORDER BY d.key`, string(ids), t.ProjectID, domain.Done)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		pending = append(pending, id)
	}
	return pending, rows.Err()
}

func requireDependencies(ctx context.Context, tx queryer, t domain.Task) error {
	pending, err := pendingDependencies(ctx, tx, t)
	if err != nil {
		return err
	}
	if len(pending) != 0 {
		return domain.Fail(domain.Prerequisite, "waiting for task prerequisites to reach done")
	}
	return nil
}

// An admitted run keeps its snapshot. Recheck on return to the executable
// queue, including rework. Never interrupt a running effect or change history.
func (s *Store) refreshCoordination(ctx context.Context, tx *sql.Tx, t *domain.Task, old domain.Status, changed bool) error {
	if t.Coordination == nil && len(t.SupportRequests) == 0 {
		t.PendingDependencies = nil
		t.DependencyRevision = 0
		t.CoordinationSince, t.EscalatedAt = 0, 0
		return nil
	}
	var pending []string
	if !t.Status.Terminal() && t.ActiveRun == nil && t.Status != domain.Completed {
		var err error
		pending, err = pendingDependencies(ctx, tx, *t)
		if err != nil {
			return err
		}
	}
	if !slices.Equal(t.PendingDependencies, pending) {
		t.PendingDependencies = pending
		t.DependencyRevision = t.Revision + 1
		changed = true
	}
	if len(pending) != 0 {
		t.Clarity = nil
		// Interrupted work needs the original approval to reconcile its
		// effects. Recovery and execution claims still check the live graph.
		// A temporary support request suspends execution without changing
		// the approved outcome. Normal dependency edits still require approval.
		ordinary := slices.ContainsFunc(pending, func(id string) bool { return t.Coordination != nil && slices.Contains(t.Coordination.DependsOn, id) })
		if ordinary && (!t.UnsafeRetry || t.Waiting == nil || t.Waiting.Kind != "retry") {
			t.Readiness = nil
		}
	}
	if changed || t.Status != old || t.CoordinationSince == 0 {
		t.CoordinationSince, t.EscalatedAt = s.timestamp(), 0
	}
	return nil
}

// Notify direct waiters inside the prerequisite's transaction. A revision
// change invalidates prior deferrals and stale proposals. The ordinary task
// update feed wakes relevant workers without a separate polling loop.
func (s *Store) refreshDependents(ctx context.Context, tx *sql.Tx, source domain.Task, actor string) error {
	const batch = 64
	after := ""
	for {
		rows, err := tx.QueryContext(ctx, `SELECT t.data FROM task_dependencies d JOIN tasks t ON t.id=d.task_id
 WHERE d.prerequisite_id=? AND d.task_id>? AND t.archived=0 AND t.status IN (?,?,?,?) ORDER BY d.task_id LIMIT ?`,
			source.ID, after, domain.Draft, domain.Backlogged, domain.Todo, domain.Paused, batch)
		if err != nil {
			return err
		}
		waiters, err := scanJSON[domain.Task](rows)
		if err != nil {
			return err
		}
		for _, t := range waiters {
			after = t.ID
			// The support projection already refreshed its parent.
			if source.SupportFor != nil && source.SupportFor.TaskID == t.ID {
				continue
			}
			if t.ActiveRun != nil {
				continue
			}
			if err := s.refreshCoordination(ctx, tx, &t, t.Status, false); err != nil {
				return err
			}
			if err := s.persistTask(ctx, tx, &t, actor, "dependency", "Prerequisite "+source.ID+" changed acceptance"); err != nil {
				return err
			}
		}
		if len(waiters) < batch {
			return nil
		}
	}
}
