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

// One durable observation per active worker. It carries no prompt, raw
// provider response, local journal ID or transferable task authority.
type workWatch struct {
	Generation   int64                 `json:"generation"`
	Scope        string                `json:"scope"`
	LastActionAt int64                 `json:"last_action_at"`
	Incident     domain.HealthIncident `json:"incident"`
	Recipients   []string              `json:"recipients,omitempty"`
	Escalated    bool                  `json:"escalated,omitempty"`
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
func (s *Store) waitingWork(ctx context.Context, tx *sql.Tx, id string, now int64) (waitingWork, error) {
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

func (s *Store) waitingAssignment(ctx context.Context, tx *sql.Tx, id string, now int64) (waitingWork, error) {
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

func (s *Store) superviseWork(ctx context.Context, tx *sql.Tx, agent domain.Agent, a healthAssessment, episodes *healthEpisodes, now int64) error {
	if !watchingWork(agent, a) {
		episodes.Work = nil
		return nil
	}
	wait, err := s.waitingWork(ctx, tx, agent.ID, now)
	if err != nil {
		return err
	}
	if wait.scope == "" {
		episodes.Work = nil
		return nil
	}
	// First observation and completed-action changes are anchored to server
	// time. A heartbeat, new sequence, text output or fresh last_progress_at
	// cannot reset a stalled queue or manufacture a milestone.
	w := episodes.Work
	last := a.diagnostics.Health.LastActionAt
	if w == nil || w.Generation != a.generation || w.Scope != wait.scope || last > w.LastActionAt {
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
		available, err := s.availableSupervisor(ctx, tx, a, now)
		if err != nil {
			return err
		}
		if available {
			to = id
			break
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
	if _, err := insertMessage(ctx, tx, domain.Message{
		ID: domain.HealthMessageID(w.Incident.ID, "active", to), SenderID: to, RecipientID: to, Origin: "service",
		Kind: "health", Body: body, Urgent: true, State: "pending", CreatedAt: now, Revision: 1,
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

func (s *Store) availableSupervisor(ctx context.Context, tx *sql.Tx, a domain.Agent, now int64) (bool, error) {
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
