package foundation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/thtpark/fdn/internal/domain"
)

const (
	projectHealthCursor       = "health.project-cursor"
	projectHealthKey          = "health.project:"
	projectHealthBatch        = 16
	projectHealthTasks        = 64
	noReviewerGrace     int64 = 30 * 60
	unattendedGrace     int64 = 60 * 60
)

// One private notice per unresolved project queue. A smaller queue, an
// unrelated heartbeat or reading the notice must not create a new episode.
// Preserve the page and partial observation across restarts of large projects.
type projectHealthEpisode struct {
	Cursor     string `json:"cursor,omitempty"`
	Pending    bool   `json:"pending,omitempty"`
	NotifiedAt int64  `json:"notified_at,omitempty"`
}

type projectWorker struct {
	agent              domain.Agent
	paused, live, busy bool
	routable           bool
	lastSeen           int64
}

// Cache each distinct agent once in the bounded project transaction. A fresh
// transport heartbeat alone does not prove that automation is running.
type projectRoster map[string]projectWorker

func (r projectRoster) lookup(ctx context.Context, tx queryer, id string, now int64) (projectWorker, error) {
	if w, ok := r[id]; ok || id == "" {
		return w, nil
	}
	a, err := get[domain.Agent](ctx, tx, "agents", id)
	if err != nil {
		if domain.AsFault(err).Code == domain.NotFound {
			r[id] = projectWorker{}
			return r[id], nil
		}
		return projectWorker{}, err
	}
	generation, active, err := healthIdentity(ctx, tx, a)
	if err != nil {
		return projectWorker{}, err
	}
	w := projectWorker{agent: a, paused: active && !a.Founder && a.Mode == "manual"}
	if active && !a.Founder && a.Mode == "ai" {
		report, err := healthSetting[healthReport](ctx, tx, healthReportKey+id)
		if err != nil {
			return w, err
		}
		if report.Generation == generation && report.Health != nil {
			w.lastSeen = report.ReceivedAt
			w.live = report.UnobservedAt == 0 && now-report.ReceivedAt <= domain.HealthReportSeconds &&
				now-report.HeartbeatAt <= domain.HealthHeartbeatSeconds
			h := report.Health
			// Scheduling a new assignment requires more than a live heartbeat.
			// A transient occupied slot can queue work, a broken controller cannot.
			_, blocked := healthBlockerAction(h.Blocker)
			w.routable = w.live && h.Mode == "ai" && (h.Blocker == "" || !blocked) && (h.Authentication == "authenticated" || h.Authentication == "signed-in")
			w.busy = w.live && (healthWorking(h) || h.Phase == "session" || h.PendingReports != 0 ||
				h.Blocker == "session-active" || h.Blocker == "slot-occupied" || h.Blocker == "maintenance")
		}
		if !w.busy {
			// A server claim can precede even the first health snapshot.
			err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks
WHERE json_extract(data, '$.active_run.agent_id')=?)`, id).Scan(&w.busy)
			if err != nil {
				return w, err
			}
		}
	}
	r[id] = w
	return w, nil
}

// Return only actionable queues. Paused automation, deliberate task pauses,
// unresolved questions and ordinary backoff are not management failures.
func projectDuty(t domain.Task, p domain.Project, now int64) string {
	if t.ActiveRun != nil || t.ArchivedAt != 0 || t.Status.Terminal() || t.NextAttemptAt > now || len(t.PendingDependencies) > 0 {
		return ""
	}
	if t.Waiting != nil && (len(t.Waiting.QuestionIDs) > 0 || len(t.Waiting.RequestedIDs) > 0 ||
		t.Waiting.Kind != "verification" && t.Waiting.Kind != "retry") {
		return ""
	}
	if t.Repetitive && (t.Status != domain.Todo || t.Recurrence == nil || t.Recurrence.Paused || t.Recurrence.ReconcileRequired) {
		return ""
	}
	switch t.Status {
	case domain.Completed:
		if t.Result != nil && t.Result.SpecGeneration == t.SpecGeneration && (t.Waiting == nil || t.Waiting.Kind == "verification") {
			return "verification"
		}
	case domain.Paused:
		if t.Waiting != nil && t.Waiting.Kind == "retry" {
			return "retry inspection"
		}
	case domain.Backlogged:
		if t.AssigneeID != "" && t.Waiting == nil {
			return "assigned backlog"
		}
	case domain.Todo:
		if t.Waiting != nil {
			return ""
		}
		if t.AssigneeID == "" {
			return "assignment"
		}
		if t.ProjectID == domain.AdhocProjectID && t.CreatedBy == t.AssigneeID {
			// The creator handles Adhoc readiness. Verification remains separate.
			return "execution"
		}
		if t.Readiness == nil || t.Readiness.SpecGeneration != t.SpecGeneration || t.Readiness.ProjectEpoch != p.Epoch {
			return "readiness"
		}
		if !t.Repetitive {
			return "execution"
		}
	}
	return ""
}

func (r projectRoster) attention(ctx context.Context, tx *sql.Tx, p domain.Project, t domain.Task, duty string, now int64) (string, error) {
	worker, err := r.lookup(ctx, tx, t.AssigneeID, now)
	if err != nil || worker.paused {
		return "", err
	}
	// Ready execution belongs to the assignee. An independent delegate
	// handles verification, triage and unsafe retry inspection first.
	workerAction := duty == "execution" || duty == "assigned backlog" ||
		duty == "retry inspection" && (!t.UnsafeRetry || t.RetryApproval != nil)
	if workerAction && worker.busy {
		return "", nil
	}
	var paused, available bool
	var lastSeen int64
	reviewers := p.Delegates
	if duty == "verification" && len(p.Verifiers) != 0 {
		reviewers = slices.Concat(reviewers, p.Verifiers)
	}
	for _, id := range reviewers {
		if id == t.AssigneeID {
			continue
		}
		delegate, err := r.lookup(ctx, tx, id, now)
		if err != nil {
			return "", err
		}
		if !domain.EligibleApprover(delegate.agent, p, t, duty == "verification") || delegate.agent.Founder {
			continue
		}
		if delegate.busy {
			return "", nil
		}
		paused = paused || delegate.paused
		available = available || delegate.live
		lastSeen = max(lastSeen, delegate.lastSeen)
	}
	if paused && !available {
		return "", nil
	}
	since := max(t.UpdatedAt, t.NextAttemptAt)
	if t.Waiting != nil {
		since = max(since, t.Waiting.Since)
	}
	if !available && !workerAction {
		if now-max(since, lastSeen) < noReviewerGrace {
			return "", nil
		}
		if duty == "verification" {
			return "No eligible independent reviewer is currently reporting. Check the assigned reviewers and task approval policy.", nil
		}
		return "No eligible independent delegate is currently reporting. Review the assignment and delegate coverage.", nil
	}
	if now-since < unattendedGrace {
		return "", nil
	}
	return "This task has not advanced for at least an hour. Check the assigned worker and delegate before intervening.", nil
}

// Page by project first and then by the tasks_project index. No scan is
// multiplied by the number of agents, and a busy project cannot starve peers.
func (s *Store) sweepProjectHealth(ctx context.Context) error {
	tx, finish, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer finish()
	now := s.timestamp()
	founder, err := activeFounder(ctx, tx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, active, err := healthIdentity(ctx, tx, founder); err != nil || !active {
		return err
	}
	last, err := healthSetting[string](ctx, tx, projectHealthCursor)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, "SELECT data FROM projects WHERE id>? ORDER BY id LIMIT ?", last, projectHealthBatch+1)
	if err != nil {
		return err
	}
	projects, err := scanJSON[domain.Project](rows)
	if err != nil {
		return err
	}
	next := ""
	if len(projects) > projectHealthBatch {
		projects = projects[:projectHealthBatch]
		next = projects[len(projects)-1].ID
	}
	roster := make(projectRoster)
	for _, p := range projects {
		if err := s.observeProjectQueue(ctx, tx, roster, founder.ID, p, now); err != nil {
			return err
		}
	}
	if next != last {
		if err := saveHealthSetting(ctx, tx, projectHealthCursor, next); err != nil {
			return err
		}
	}
	return s.commit(ctx, tx)
}

func (s *Store) observeProjectQueue(ctx context.Context, tx *sql.Tx, roster projectRoster, founder string, p domain.Project, now int64) error {
	key := projectHealthKey + p.ID
	state, err := healthSetting[projectHealthEpisode](ctx, tx, key)
	if err != nil {
		return err
	}
	previous := state
	var batch []domain.Task
	if !p.Archived {
		rows, err := tx.QueryContext(ctx, `SELECT data FROM tasks WHERE project_id=? AND archived=0 AND id>?
AND (status IN ('completed','paused','todo','backlogged')
 OR (status='draft' AND (json_extract(data,'$.coordination.escalate_after_minutes')>0 OR json_extract(data,'$.support_for') IS NOT NULL)))
ORDER BY id LIMIT ?`, p.ID, state.Cursor, projectHealthTasks+1)
		if err != nil {
			return err
		}
		batch, err = scanJSON[domain.Task](rows)
		if err != nil {
			return err
		}
	}
	state.Cursor = ""
	if len(batch) > projectHealthTasks {
		batch = batch[:projectHealthTasks]
		state.Cursor = batch[len(batch)-1].ID
	}
	recovery := make(recoveryNotices)
	for _, t := range batch {
		if t.SupportFor != nil {
			if err := s.scheduleSupport(ctx, tx, roster, p, &t, false); err != nil {
				return err
			}
		}
		// A helper earlier in this same page can have updated the parent.
		if len(t.SupportRequests) > 0 {
			t, err = get[domain.Task](ctx, tx, "tasks", t.ID)
			if err != nil {
				return err
			}
		}
		// A project-wide alert can coalesce ordinary notices, but must not
		// prevent evaluation of individual timers later in the same page.
		configured, err := s.observeTaskEscalation(ctx, tx, founder, p, t, now)
		if err != nil {
			return err
		}
		if configured {
			continue
		}
		// Never let an unrelated project reminder hide an exhausted task.
		handled, err := recovery.observe(ctx, tx, roster, founder, p, t, now)
		if err != nil {
			return err
		}
		if handled || state.Pending {
			continue
		}
		duty := projectDuty(t, p, now)
		if duty == "" || now-t.UpdatedAt < noReviewerGrace {
			continue
		}
		if state.NotifiedAt != 0 {
			if t.UpdatedAt <= state.NotifiedAt {
				state.Pending = true
			}
			continue
		}
		reason, err := roster.attention(ctx, tx, p, t, duty, now)
		if err != nil {
			return err
		}
		if reason == "" {
			continue
		}
		if open, err := hasOpenQuestions(ctx, tx, t); err != nil {
			return err
		} else if open {
			continue
		}
		// Enrolled senders can also read a private message. Both parties must
		// be the Founder so this service observation stays Founder-only.
		id := domain.HealthMessageID(domain.NewID("incident"), "active", founder)
		body := fmt.Sprintf("Foundation project @%s needs attention. Check %s on @%s and the remaining project queue. %s", p.ID, duty, t.ID, reason)
		_, err = insertMessage(ctx, tx, domain.Message{ID: id, SenderID: founder, RecipientID: founder, Origin: "service",
			Kind: "health", Body: body, Urgent: true, ResponseRequest: false, State: "pending", CreatedAt: now, Revision: 1})
		if err != nil {
			return err
		}
		state.NotifiedAt, state.Pending = now, true
	}
	if err := recovery.send(ctx, tx, p.ID, now); err != nil {
		return err
	}
	if state.Cursor == "" {
		if !state.Pending {
			state.NotifiedAt = 0
		}
		state.Pending = false
	}
	if previous == state {
		return nil
	}
	if state == (projectHealthEpisode{}) {
		_, err := tx.ExecContext(ctx, "DELETE FROM settings WHERE key=?", key)
		return err
	}
	return saveHealthSetting(ctx, tx, key, state)
}
