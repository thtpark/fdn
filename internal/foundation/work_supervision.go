package foundation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/thtpark/fdn/internal/domain"
)

const workSupervisionNoticeKey = "health.work-supervision:"

// One durable observation per active worker. It carries no prompt, raw
// provider response, local journal ID or transferable task authority.
type workWatch struct {
	Generation   int64                 `json:"generation"`
	Scope        string                `json:"scope"`
	LastActionAt int64                 `json:"last_action_at"`
	Incident     domain.HealthIncident `json:"incident"`
	Recipients   []string              `json:"recipients,omitempty"`
	Notices      []string              `json:"notices,omitempty"`
	Escalated    bool                  `json:"escalated,omitempty"`
}

// Durable server-side authorization context for one delegate supervision
// notice. Never exposes private messages, prompts or responsibility findings.
type workSupervisionNotice struct {
	IncidentID          string `json:"incident_id"`
	WorkerID            string `json:"worker_id"`
	Generation          int64  `json:"generation"`
	Scope               string `json:"scope"`
	LastActionAt        int64  `json:"last_action_at"`
	ProjectID           string `json:"project_id"`
	ProjectEpoch        int64  `json:"project_epoch"`
	TaskID              string `json:"task_id,omitempty"`
	RecipientID         string `json:"recipient_id"`
	RecipientGeneration int64  `json:"recipient_generation"`
	Escalated           bool   `json:"escalated,omitempty"`
}

type waitingWork struct {
	project domain.Project
	task    domain.Task
	scope   string
}

// In-deadline calls, interactive work and explicit safety stops have
// separate rules. Reapplying the same proposal can renew a short phase
// deadline on every poll. That is not a new invocation or a completion.
func watchingWork(agent domain.Agent, a healthAssessment) bool {
	h := a.diagnostics.Health
	if !a.fresh || agent.Founder || agent.Mode != "ai" || h == nil || h.Mode != "ai" || a.authoritative || h.PendingReports != 0 || a.diagnostics.Reason == "authentication-required" {
		return false
	}
	if h.Phase == "invoking" || h.Phase == "session" || h.Phase == "paused" || h.Phase == "unknown" {
		return false
	}
	switch h.Blocker {
	case "", "work-prerequisite", "controller-error", "provider-reply-invalid":
		return true
	}
	return false
}

// Use indexed owner queues. Outstanding requests still need an explicit
// decision, even when the only valid decision is a deferral or refusal.
// Never expose a message ID or a responsibility's private findings.
func (s *Store) waitingWork(ctx context.Context, tx queryer, id string, now int64) (waitingWork, error) {
	var w waitingWork
	var key, projectID, taskID string
	err := tx.QueryRowContext(ctx, `SELECT m.id,coalesce(p.id,''),coalesce(json_extract(m.data,'$.request.action.task_id'),'') FROM messages m
LEFT JOIN projects p ON p.id=json_extract(m.data,'$.request.action.project_id')
 AND json_extract(p.data,'$.epoch')=json_extract(m.data,'$.request.project_epoch')
 AND coalesce(json_extract(p.data,'$.archived'),0)=0
WHERE m.recipient_id=? AND m.state='pending' AND json_extract(m.data,'$.kind')='request'
 AND json_extract(m.data,'$.request.action.kind')='work' AND json_extract(m.data,'$.request.state')='queued'
ORDER BY m.urgent DESC,m.id LIMIT 1`, id).Scan(&key, &projectID, &taskID)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRowContext(ctx, `SELECT r.id,p.id FROM responsibilities r JOIN projects p ON p.id=r.project_id
WHERE r.owner_id=? AND coalesce(json_extract(p.data,'$.archived'),0)=0
 AND coalesce(json_extract(r.data,'$.paused'),0)=0 AND json_extract(r.data,'$.next_check_at') BETWEEN 1 AND ?
ORDER BY json_extract(r.data,'$.next_check_at'),r.id LIMIT 1`, id, now).Scan(&key, &projectID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return s.waitingAssignment(ctx, tx, id, now)
	}
	if err != nil {
		return w, err
	}
	if projectID != "" && taskID != "" {
		t, err := get[domain.Task](ctx, tx, "tasks", taskID)
		if err != nil && domain.AsFault(err).Code != domain.NotFound {
			return w, err
		}
		if t.AssigneeID == id && t.ProjectID == projectID && t.ArchivedAt == 0 {
			w.task = t
		} else {
			projectID = ""
		}
	}
	if projectID != "" {
		w.project, err = get[domain.Project](ctx, tx, "projects", projectID)
		if err != nil {
			return w, err
		}
	}
	w.scope = domain.Hash(fmt.Sprintf("%s/%s/%d", key, projectID, w.project.Epoch))
	return w, nil
}

func (s *Store) waitingAssignment(ctx context.Context, tx queryer, id string, now int64) (waitingWork, error) {
	// Skip deliberate holds and scheduled templates. Use keyset pagination
	// so stale approvals cannot hide a later eligible item.
	after := ""
	for {
		var t domain.Task
		var data []byte
		err := tx.QueryRowContext(ctx, `SELECT t.data FROM tasks t JOIN projects p ON p.id=t.project_id
WHERE t.assignee_id=? AND t.status='todo' AND t.archived=0 AND t.id>?
 AND coalesce(json_extract(p.data,'$.archived'),0)=0 AND coalesce(json_extract(t.data,'$.repetitive'),0)=0
 AND json_extract(t.data,'$.waiting') IS NULL AND json_extract(t.data,'$.active_run') IS NULL
 AND json_extract(t.data,'$.readiness.spec_generation')=json_extract(t.data,'$.spec_generation')
 AND json_extract(t.data,'$.readiness.project_epoch')=json_extract(p.data,'$.epoch')
 AND coalesce(json_extract(t.data,'$.next_attempt_at'),0)<=?
 AND coalesce(json_array_length(t.data,'$.pending_dependencies'),0)=0
ORDER BY t.id LIMIT 1`, id, after, now).Scan(&data)
		if errors.Is(err, sql.ErrNoRows) {
			return waitingWork{}, nil
		}
		if err != nil {
			return waitingWork{}, err
		}
		if err := json.Unmarshal(data, &t); err != nil {
			return waitingWork{}, err
		}
		after = t.ID
		if err := s.checkRequestTask(ctx, tx, t); err != nil {
			if domain.AsFault(err).Code == domain.Prerequisite {
				continue
			}
			return waitingWork{}, err
		}
		p, err := get[domain.Project](ctx, tx, "projects", t.ProjectID)
		if err != nil {
			return waitingWork{}, err
		}
		return waitingWork{task: t, project: p, scope: domain.Hash(fmt.Sprintf("%s/%d/%d", t.ID, t.SpecGeneration, p.Epoch))}, nil
	}
}

func settleSupervisionMessage(ctx context.Context, tx *sql.Tx, id, state string, fromDeferred bool) error {
	m, err := get[domain.Message](ctx, tx, "messages", id)
	if err != nil {
		if domain.AsFault(err).Code == domain.NotFound {
			return nil
		}
		return err
	}
	if m.State == "handled" || m.State == "stale" || m.State == state {
		return nil
	}
	if fromDeferred && m.State != "pending" && m.State != "deferred" {
		return nil
	}
	m.State = state
	m.Revision++
	data, err := encode(m)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE messages SET data=?, state=? WHERE id=?", data, m.State, m.ID)
	return err
}

func (s *Store) expireWorkSupervision(ctx context.Context, tx *sql.Tx, w *workWatch) error {
	if w == nil {
		return nil
	}
	for _, id := range w.Notices {
		if _, err := tx.ExecContext(ctx, "DELETE FROM settings WHERE key=?", workSupervisionNoticeKey+id); err != nil {
			return err
		}
		if err := settleSupervisionMessage(ctx, tx, id, "stale", false); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) superviseWork(ctx context.Context, tx *sql.Tx, agent domain.Agent, a healthAssessment, episodes *healthEpisodes, now int64) error {
	if !watchingWork(agent, a) {
		if err := s.expireWorkSupervision(ctx, tx, episodes.Work); err != nil {
			return err
		}
		episodes.Work = nil
		return nil
	}
	wait, err := s.waitingWork(ctx, tx, agent.ID, now)
	if err != nil {
		return err
	}
	if wait.scope == "" {
		if err := s.expireWorkSupervision(ctx, tx, episodes.Work); err != nil {
			return err
		}
		episodes.Work = nil
		return nil
	}
	// First observation and completed-action changes are anchored to server
	// time. A heartbeat, new sequence, text output or fresh last_progress_at
	// cannot reset a stalled queue or manufacture a milestone.
	w := episodes.Work
	last := a.diagnostics.Health.LastActionAt
	if w == nil || w.Generation != a.generation || w.Scope != wait.scope || last > w.LastActionAt {
		if err := s.expireWorkSupervision(ctx, tx, w); err != nil {
			return err
		}
		episodes.Work = &workWatch{Generation: a.generation, Scope: wait.scope, LastActionAt: last,
			Incident: domain.HealthIncident{Since: now}}
		return nil
	}
	policy := s.supervision.Effective()
	age := now - w.Incident.Since
	if age < policy.InvestigateAfterSeconds {
		return nil
	}
	if w.Incident.ID == "" {
		w.Incident = domain.HealthIncident{ID: domain.NewID("incident"), Since: w.Incident.Since, Kind: "work-stalled", State: "active",
			Reason: "No completed action while eligible work is waiting.", NextAction: "Check the worker's pending operation and prerequisites. Preserve any uncertain effects."}
	}
	if age < policy.NotifyAfterSeconds || w.Escalated {
		return nil
	}
	escalating := age >= policy.EscalateAfterSeconds
	if len(w.Recipients) != 0 && !escalating {
		return nil
	}
	// Re-evaluate current authority and health at each stage. A live
	// heartbeat alone does not make another stalled worker suitable.
	to := ""
	var recipientGeneration int64
	delegateNotice := false
	if wait.project.ID != "" && wait.project.ID != domain.FoundationProjectID && wait.project.ID != domain.AdhocProjectID {
		for _, id := range wait.project.Delegates {
			if id == agent.ID || id == wait.task.AssigneeID || slices.Contains(w.Recipients, id) {
				continue
			}
			a, err := get[domain.Agent](ctx, tx, "agents", id)
			if err != nil {
				return err
			}
			if a.Founder || a.Mode != "ai" || !domain.EligibleApprover(a, wait.project, wait.task, false) {
				continue
			}
			gen, active, err := healthIdentity(ctx, tx, a)
			if err != nil {
				return err
			}
			if !active {
				continue
			}
			available, err := s.availableSupervisor(ctx, tx, a, now)
			if err != nil {
				return err
			}
			if available {
				to, recipientGeneration, delegateNotice = id, gen, true
				break
			}
		}
	}
	if to == "" && !escalating {
		w.Incident.NextAction = "No independent delegate is currently available. Check coverage before escalation."
		return nil
	}
	if to == "" {
		founder, err := activeFounder(ctx, tx)
		if errors.Is(err, sql.ErrNoRows) || domain.AsFault(err).Code == domain.Denied {
			return nil
		}
		if err != nil {
			return err
		}
		if slices.Contains(w.Recipients, founder.ID) {
			return nil
		}
		to = founder.ID
	}
	body := fmt.Sprintf("Worker @%s has waiting work with no completed action for %d seconds. Check progress and arrange independent coverage within existing authority. Do not repeat uncertain work or clear holds.", agent.ID, age)
	if wait.project.ID != "" {
		body += " Check project @" + wait.project.ID + "."
	}
	msgID := domain.HealthMessageID(w.Incident.ID, "active", to)
	if delegateNotice {
		msgID = domain.SupervisionMessageID(w.Incident.ID, to)
		notice := workSupervisionNotice{
			IncidentID:          w.Incident.ID,
			WorkerID:            agent.ID,
			Generation:          w.Generation,
			Scope:               w.Scope,
			LastActionAt:        w.LastActionAt,
			ProjectID:           wait.project.ID,
			ProjectEpoch:        wait.project.Epoch,
			TaskID:              wait.task.ID,
			RecipientID:         to,
			RecipientGeneration: recipientGeneration,
			Escalated:           escalating,
		}
		if err := saveHealthSetting(ctx, tx, workSupervisionNoticeKey+msgID, notice); err != nil {
			return err
		}
		w.Notices = append(w.Notices, msgID)
	}
	accessScope := "founder-only"
	cause := "work-stalled"
	severity := "warning"
	if delegateNotice {
		accessScope = "project-delegate"
	}
	if escalating {
		cause = "work-stalled-escalated"
		severity = "critical"
	}
	taskOrAction := "agent:" + agent.ID
	if wait.task.ID != "" {
		taskOrAction = "task:" + wait.task.ID
	} else if wait.project.ID != "" {
		taskOrAction = "project:" + wait.project.ID
	}
	if _, _, err := s.emitAlertTx(ctx, tx, AlertOccurrenceInput{
		MessageID:        msgID,
		SenderID:         to,
		RecipientID:      to,
		AccessScope:      accessScope,
		AffectedAgentID:  agent.ID,
		Cause:            cause,
		EpisodeKey:       fmt.Sprintf("supervision:gen:%d:%s", w.Generation, w.Incident.ID),
		TaskOrAction:     taskOrAction,
		Severity:         severity,
		ActionableState:  "action-required",
		Kind:             "health",
		Origin:           "service",
		Urgent:           true,
		EventID:          fmt.Sprintf("supervision:%s:%s:%t", w.Incident.ID, to, escalating),
		IncidentID:       w.Incident.ID,
		ObservedAt:       now,
		Summary:          fmt.Sprintf("worker %s stalled (%ds)", agent.ID, age),
		Body:             body,
		TaskID:           wait.task.ID,
		ProjectID:        wait.project.ID,
		PreserveDistinct: delegateNotice,
	}); err != nil {
		return err
	}
	w.Recipients = append(w.Recipients, to)
	w.Escalated = escalating
	w.Incident.NextAction = "Independent coverage requested. Check for an actual decision or completed operation."
	if escalating {
		w.Incident.NextAction = "Escalated for independent review. Confirm progress before resuming the affected operation."
	}
	return nil
}

func (s *Store) availableSupervisor(ctx context.Context, tx queryer, a domain.Agent, now int64) (bool, error) {
	observation, err := s.assessHealth(ctx, tx, a, now)
	if err != nil || !observation.fresh || (observation.diagnostics.State != "healthy" && observation.diagnostics.State != "queued") {
		return false, err
	}
	if observation.diagnostics.Health.PendingReports != 0 {
		return false, nil
	}
	episodes, err := healthSetting[healthEpisodes](ctx, tx, healthIncidentKey+a.ID)
	if err != nil || episodes.Work != nil && episodes.Work.Generation == observation.generation && episodes.Work.Incident.ID != "" {
		return false, err
	}
	var busy bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE json_extract(data,'$.active_run.agent_id')=?)`, a.ID).Scan(&busy)
	return !busy, err
}

func (s *Store) currentSupervisionNotice(ctx context.Context, q queryer, a domain.Agent, p domain.Project, messageID, key, subject string) (domain.Task, error) {
	var t domain.Task
	stale := domain.Fail(domain.Conflict, "management condition changed or is outside this delegate's scope")
	if subject != "" || key != domain.SupervisionKey(p, messageID, a.ID) {
		return t, stale
	}
	notice, err := healthSetting[workSupervisionNotice](ctx, q, workSupervisionNoticeKey+messageID)
	if err != nil {
		return t, err
	}
	if notice.IncidentID == "" || notice.RecipientID != a.ID || notice.ProjectID != p.ID || notice.ProjectEpoch != p.Epoch ||
		notice.WorkerID == "" || notice.WorkerID == a.ID {
		return t, stale
	}
	now := s.timestamp()
	recObs, err := s.assessHealth(ctx, q, a, now)
	if err != nil {
		return t, err
	}
	if !recObs.fresh || recObs.generation != notice.RecipientGeneration || recObs.diagnostics.Health == nil ||
		recObs.diagnostics.Health.PendingReports != 0 ||
		(recObs.diagnostics.State != "healthy" && recObs.diagnostics.State != "queued" && recObs.diagnostics.State != "working") ||
		slices.Contains([]string{"invoking", "applying", "reporting"}, recObs.diagnostics.Health.Phase) {
		return t, stale
	}
	recEpisodes, err := healthSetting[healthEpisodes](ctx, q, healthIncidentKey+a.ID)
	if err != nil {
		return t, err
	}
	if recEpisodes.Work != nil && recEpisodes.Work.Generation == recObs.generation && recEpisodes.Work.Incident.ID != "" {
		return t, stale
	}
	var busy bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE json_extract(data,'$.active_run.agent_id')=?)`, a.ID).Scan(&busy); err != nil {
		return t, err
	}
	if busy {
		return t, stale
	}
	m, err := get[domain.Message](ctx, q, "messages", messageID)
	if err != nil {
		if domain.AsFault(err).Code == domain.NotFound {
			return t, stale
		}
		return t, err
	}
	if m.Origin != "service" || m.Kind != "health" || m.RecipientID != a.ID || m.SenderID != a.ID ||
		(m.State != "pending" && m.State != "deferred") {
		return t, stale
	}
	worker, err := get[domain.Agent](ctx, q, "agents", notice.WorkerID)
	if err != nil {
		if domain.AsFault(err).Code == domain.NotFound {
			return t, stale
		}
		return t, err
	}
	workerObs, err := s.assessHealth(ctx, q, worker, now)
	if err != nil {
		return t, err
	}
	if !watchingWork(worker, workerObs) || workerObs.generation != notice.Generation || workerObs.diagnostics.Health.LastActionAt > notice.LastActionAt {
		return t, stale
	}
	episodes, err := healthSetting[healthEpisodes](ctx, q, healthIncidentKey+worker.ID)
	if err != nil {
		return t, err
	}
	if episodes.Work == nil || episodes.Work.Generation != notice.Generation || episodes.Work.Scope != notice.Scope ||
		episodes.Work.Incident.ID != notice.IncidentID || !slices.Contains(episodes.Work.Recipients, a.ID) {
		return t, stale
	}
	wait, err := s.waitingWork(ctx, q, worker.ID, now)
	if err != nil {
		return t, err
	}
	if wait.scope != notice.Scope || wait.project.ID != p.ID || wait.project.Epoch != p.Epoch || wait.task.ID != notice.TaskID {
		return t, stale
	}
	if !eligibleApprover(a, p, wait.task, false) {
		return t, stale
	}
	t.IncidentID = notice.IncidentID
	t.RelatedTaskID = notice.TaskID
	t.Title = "Check stalled worker " + notice.WorkerID
	t.Description = "Inspect stalled worker " + notice.WorkerID + " in project " + p.ID + " for incident " + notice.IncidentID + ". Review current task, dependency, readiness, and health status within existing authority. Coordinate unblocking or independent coverage without executing the worker's task, accepting or completing results, clearing safety or retry holds, or repeating uncertain work."
	if notice.TaskID != "" {
		t.Description += " Check related task " + notice.TaskID + " without taking over execution."
	}
	return t, nil
}
