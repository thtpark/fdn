package foundation

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

type healthEpisode struct {
	Incident           domain.HealthIncident `json:"incident"`
	Fingerprint        string                `json:"fingerprint"`
	Cause              string                `json:"cause"`
	ActionKey          string                `json:"action_key"`
	Generation         int64                 `json:"generation"`
	TaskID             string                `json:"task_id,omitempty"`
	Sequence           int64                 `json:"sequence"`
	ReportObservedAt   int64                 `json:"report_observed_at"`
	LastActionAt       int64                 `json:"last_action_at,omitempty"`
	ObservationAt      int64                 `json:"observation_at"`
	RecoveryObservedAt int64                 `json:"recovery_observed_at,omitempty"`
	RecoveryReason     string                `json:"recovery_reason,omitempty"`
	RecoveryNextAction string                `json:"recovery_next_action,omitempty"`
	DeliveryState      string                `json:"delivery_state"`
	ClearSince         int64                 `json:"clear_since,omitempty"`
}

// Keep the latest worker episode and at most one oldest overdue delivery.
// Worker activity can explain a delay without settling the original request.
// Embedding preserves the existing per-agent setting and its episode fields.
type healthEpisodes struct {
	healthEpisode
	Reply *healthEpisode `json:"reply_overdue,omitempty"`
	Work  *workWatch     `json:"work_watch,omitempty"`
}

func (episodes healthEpisodes) current(a healthAssessment) healthEpisode {
	worker, reply := episodes.healthEpisode, episodes.Reply
	if reply == nil || reply.Generation != a.generation {
		return worker
	}
	if worker.Generation != a.generation || worker.Incident.ID == "" {
		return *reply
	}
	if worker.Incident.State == "active" && a.diagnostics.Reason != "reply-overdue" {
		return worker
	}
	if reply.Incident.State == "active" || reply.Incident.ResolvedAt > worker.Incident.ResolvedAt {
		return *reply
	}
	return worker
}

const sessionCleanupAlertGrace int64 = 30

type sessionCleanupWait struct {
	Generation int64 `json:"generation"`
	Since      int64 `json:"since"`
}

func (s *Store) deferSessionCleanupAlert(ctx context.Context, tx *sql.Tx, id string, assessment *healthAssessment, episode healthEpisode, now int64) error {
	key := "health-session-cleanup:" + id
	if !assessment.alert || assessment.diagnostics.Reason != "session-fence" {
		if assessment.fresh && assessment.diagnostics.Reason != "session-fence" &&
			assessment.diagnostics.State != "unknown" && assessment.diagnostics.State != "offline" {
			_, err := tx.ExecContext(ctx, "DELETE FROM settings WHERE key=?", key)
			return err
		}
		return nil
	}
	if episode.Incident.State == "active" && episode.Incident.Kind == "session-fence" && episode.Generation == assessment.generation {
		return nil
	}
	wait, err := healthSetting[sessionCleanupWait](ctx, tx, key)
	if err != nil {
		return err
	}
	if wait.Generation != assessment.generation || wait.Since == 0 {
		wait = sessionCleanupWait{Generation: assessment.generation, Since: now}
		if err := saveHealthSetting(ctx, tx, key, wait); err != nil {
			return err
		}
	}
	assessment.alert = now-wait.Since >= sessionCleanupAlertGrace
	return nil
}

// SweepHealth observes deterministic server state without invoking workers or AI.
// Each bounded page and per-agent transaction can be cancelled independently.
func (s *Store) SweepHealth(ctx context.Context) error {
	if err := s.expireRolloutChecks(ctx); err != nil {
		return err
	}
	last := ""
	for {
		rows, err := s.db.QueryContext(ctx, "SELECT data FROM agents WHERE active=1 AND id>? ORDER BY id LIMIT 128", last)
		if err != nil {
			return err
		}
		agents, err := scanJSON[domain.Agent](rows)
		if err != nil {
			return err
		}
		for _, agent := range agents {
			if err := s.sweepAgentHealth(ctx, agent.ID); err != nil {
				return err
			}
			last = agent.ID
		}
		if len(agents) < 128 {
			return s.sweepProjectHealth(ctx)
		}
	}
}

func (e healthEpisode) controllerHold() bool {
	switch e.Cause {
	case "controller-error:prerequisite", "controller-error:conflict", "controller-error:permission-denied":
		return true
	}
	return false
}

func healthConditionPresent(episode healthEpisode, assessment healthAssessment) bool {
	if episode.Generation != assessment.generation {
		return false
	}
	d := assessment.diagnostics
	if slices.Contains([]string{"unknown", "offline", "paused"}, d.State) || d.Reason == "founder-paused" {
		return true
	}
	h := d.Health
	if h == nil {
		return false
	}
	if episode.Incident.Kind == "controller-stalled" {
		if assessment.cause == episode.Cause {
			return true
		}
		return h.StepFinishedAt == 0 && h.LastActionAt <= episode.LastActionAt &&
			(h.Phase == "checking" || h.Phase == "reconciling" || (episode.ActionKey == assessment.actionKey && (h.Phase == "applying" || h.Phase == "reporting")))
	}
	if d.Reason == "controller-stalled" {
		return false
	}
	// A worker starts a scan by clearing its action references, while retaining
	// its last blocker. That intermediate report is not a distinct action.
	scanning := h.Phase == "checking" && h.ActionKind == "" && h.JournalID == ""
	if episode.ActionKey != assessment.actionKey && !scanning {
		return false
	}
	// Retrying an unapplied operation can alternate the controller problem
	// with its blocker and a rejected out-of-order heartbeat. A current
	// report proves the connection is live. Keep that one episode without
	// suppressing a separate action, safety fence or transport failure.
	if episode.controllerHold() {
		if h.LastActionAt <= episode.LastActionAt && (d.Reason == "work-prerequisite" || assessment.cause == "controller-error" ||
			(assessment.cause == "heartbeat-error:conflict" && (h.Blocker == "work-prerequisite" || h.Phase == "applying"))) {
			return true
		}
		if assessment.alert && assessment.cause != episode.Cause {
			return false
		}
	}
	if h.Blocker == episode.Incident.Kind && !(h.Blocker == "session-fence" && d.Reason == "session-active") {
		return true
	}
	for _, problem := range h.Problems {
		if problem.ResolvedAt == 0 && episode.Cause == problem.Component+"-error:"+string(problem.Code) {
			return true
		}
	}
	return episode.Incident.Kind == "phase-deadline-exceeded" && healthWorking(h) && h.DeadlineAt != 0 && domain.HealthDeadlineRemaining(*h, d.ReceivedAt, d.ObservedAt) < -domain.HealthDeadlineGraceSeconds
}

func healthTransitionObserved(episode healthEpisode, assessment healthAssessment) bool {
	h := assessment.diagnostics.Health
	return !healthConditionPresent(episode, assessment) && assessment.fresh && h != nil && assessment.diagnostics.State != "unknown" && assessment.diagnostics.State != "paused" && assessment.diagnostics.Reason != "founder-paused" &&
		(assessment.generation != episode.Generation || h.Sequence > episode.Sequence || h.ObservedAt > episode.ReportObservedAt ||
			(assessment.authoritative && assessment.diagnostics.Reason == "session-active" && episode.Incident.Kind == "session-fence"))
}

const providerClearWindow = 5 * time.Minute

// Repeated scans can alternate between a failed operation and an unrelated
// prerequisite. Wait for fresh observations spanning the quiet window before
// posting the transition. Never delay an initial failure or a new action.
func (e *healthEpisode) waitForClearance(a healthAssessment, now int64) bool {
	if e.Generation != a.generation {
		return false
	}
	switch e.Cause {
	case "provider-reply-invalid", "provider-timeout-streaming", "provider-stalled", "provider-process-failed", "controller-error:provider-failed":
	default:
		if !e.controllerHold() || a.diagnostics.Health != nil && a.diagnostics.Health.LastActionAt > e.LastActionAt {
			return false
		}
	}
	if e.ClearSince == 0 {
		e.ClearSince = now
	}
	return a.diagnostics.ReceivedAt < e.ClearSince+int64(providerClearWindow/time.Second)
}

func resolveHealthEpisode(episode *healthEpisode, assessment healthAssessment, now int64) {
	episode.Incident.State, episode.Incident.ResolvedAt, episode.RecoveryObservedAt = "resolved", now, now
	episode.RecoveryReason, episode.RecoveryNextAction = assessment.diagnostics.Reason, assessment.diagnostics.NextAction
}

func newHealthEpisode(assessment healthAssessment, now int64) healthEpisode {
	var observed, lastAction int64
	if assessment.diagnostics.Health != nil {
		observed = assessment.diagnostics.Health.ObservedAt
		lastAction = assessment.diagnostics.Health.LastActionAt
	}
	return healthEpisode{Generation: assessment.generation, Fingerprint: assessment.fingerprint(), Cause: assessment.cause, ActionKey: assessment.actionKey, TaskID: assessment.taskID,
		Sequence: assessment.sequence, ReportObservedAt: observed, LastActionAt: lastAction, ObservationAt: now, DeliveryState: "pending",
		Incident: domain.HealthIncident{ID: domain.NewID("incident"), Kind: assessment.diagnostics.Reason, State: "active", Since: assessment.since,
			Reason: assessment.diagnostics.Reason, NextAction: assessment.diagnostics.NextAction}}
}

func (a healthAssessment) fingerprint() string {
	return domain.Hash(fmt.Sprintf("%d:%s:%s", a.generation, a.cause, a.actionKey))
}

// A read receipt, a new worker phase or another incident cannot close this
// episode. Check the server-owned disposition for the exact recipient and
// delivery. Neither another pending request nor a missing row proves settlement.
func (s *Store) reconcileOverdueReply(ctx context.Context, tx *sql.Tx, agent domain.Agent, episodes *healthEpisodes, assessment healthAssessment, now int64) error {
	if episodes.Incident.Kind == "reply-overdue" {
		// Adopt an episode written before reply monitoring was independent.
		legacy := episodes.healthEpisode
		episodes.healthEpisode, episodes.Reply = healthEpisode{}, &legacy
	}
	if episodes.Reply != nil && episodes.Reply.Generation != assessment.generation {
		episodes.Reply = nil
	}
	// A controller retry may prevent the worker from reaching idle even
	// once. Keep the reply decision independent of the controller episode.
	d := assessment.diagnostics
	if (d.Reason == "work-prerequisite" || d.Reason == "controller-error" || d.Reason == "controller-stalled") &&
		d.PendingReplies > 0 && now-d.OldestReplyAt > domain.HealthReplyWaitSeconds && watchingWork(agent, assessment) {
		var err error
		assessment, err = assessment.overdueReply(ctx, tx)
		if err != nil {
			return err
		}
	}
	overdue := assessment.diagnostics.Reason == "reply-overdue"
	if r := episodes.Reply; r != nil && r.Incident.State == "active" && (!overdue || r.ActionKey != assessment.actionKey) {
		id := strings.TrimPrefix(r.ActionKey, "message:")
		var settled bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (
SELECT 1 FROM messages WHERE id=? AND recipient_id=? AND NOT (`+pendingReplySQL+`)
UNION ALL
SELECT 1 FROM room_deliveries WHERE message_id=? AND agent_id=? AND state<>'pending' AND response_requested=1
)`, id, agent.ID, id, agent.ID).Scan(&settled)
		if err != nil {
			return err
		}
		if settled {
			r.Incident.State, r.Incident.ResolvedAt, r.RecoveryObservedAt = "resolved", now, now
			r.RecoveryReason = "reply-request-settled"
			r.RecoveryNextAction = "The delivery is no longer pending. Only a message party can verify an actual reply."
			r.DeliveryState = "pending"
		}
	}
	if r := episodes.Reply; r != nil {
		if r.DeliveryState != "delivered" {
			if err := s.deliverHealthEpisode(ctx, tx, agent, r); err != nil {
				return err
			}
		}
		if r.Incident.State == "active" || r.DeliveryState != "delivered" {
			return nil
		}
	}
	if overdue {
		reply := newHealthEpisode(assessment, now)
		episodes.Reply = &reply
		return s.deliverHealthEpisode(ctx, tx, agent, &reply)
	}
	return nil
}

func (s *Store) sweepAgentHealth(ctx context.Context, id string) error {
	tx, finish, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer finish()
	agent, err := get[domain.Agent](ctx, tx, "agents", id)
	if err != nil {
		return err
	}
	_, active, err := healthIdentity(ctx, tx, agent)
	if err != nil || !active {
		return err
	}
	now := s.timestamp()
	report, err := healthSetting[healthReport](ctx, tx, healthReportKey+id)
	if err != nil {
		return err
	}
	if err := s.observeAgentHealthStatus(ctx, tx, agent, report, now); err != nil {
		return err
	}
	assessment, err := s.assessHealth(ctx, tx, agent, now)
	if err != nil {
		return err
	}
	if agent.Founder && !assessment.reported {
		return s.commit(ctx, tx)
	}
	episodes, err := healthSetting[healthEpisodes](ctx, tx, healthIncidentKey+id)
	if err != nil {
		return err
	}
	hadWatch := episodes.Work != nil
	if err := s.superviseWork(ctx, tx, agent, assessment, &episodes, now); err != nil {
		return err
	}
	if err := s.reconcileOverdueReply(ctx, tx, agent, &episodes, assessment, now); err != nil {
		return err
	}
	episode := episodes.healthEpisode
	if assessment.diagnostics.Reason == "reply-overdue" {
		assessment.alert = false
	}
	if err := s.deferSessionCleanupAlert(ctx, tx, id, &assessment, episode, now); err != nil {
		return err
	}
	fingerprint := assessment.fingerprint()
	replace := assessment.alert && (episode.Incident.ID == "" || episode.Fingerprint != fingerprint || episode.Incident.State != "active")
	if episode.Incident.State == "active" && healthConditionPresent(episode, assessment) {
		replace = false
	}
	if replace {
		if episode.Incident.ID != "" && episode.Incident.State == "active" {
			if healthTransitionObserved(episode, assessment) {
				resolveHealthEpisode(&episode, assessment, now)
			}
			if err := s.deliverHealthEpisode(ctx, tx, agent, &episode); err != nil {
				return err
			}
		}
		episode = newHealthEpisode(assessment, now)
	} else if episode.Incident.State == "active" {
		if assessment.alert || !healthTransitionObserved(episode, assessment) {
			episode.ClearSince = 0
		} else if !episode.waitForClearance(assessment, now) {
			resolveHealthEpisode(&episode, assessment, now)
		}
	}
	if episode.Incident.ID != "" {
		if episode.Incident.State == "active" && episode.Fingerprint == fingerprint {
			episode.TaskID = assessment.taskID
		}
		if err := s.deliverHealthEpisode(ctx, tx, agent, &episode); err != nil {
			return err
		}
		if err := s.proposeIncidentTask(ctx, tx, agent, episode); err != nil {
			return err
		}
	}
	episodes.healthEpisode = episode
	if episode.Incident.ID != "" || episodes.Reply != nil || episodes.Work != nil || hadWatch {
		if err := saveHealthSetting(ctx, tx, healthIncidentKey+id, episodes); err != nil {
			return err
		}
	}
	return s.commit(ctx, tx)
}

func (s *Store) healthRecipients(ctx context.Context, q queryer, agent domain.Agent, taskID string) ([]string, string, error) {
	var founder string
	err := q.QueryRowContext(ctx, `SELECT id FROM agents WHERE active=1 AND json_extract(data,'$.founder')=1 AND coalesce(json_extract(data,'$.banned'),0)=0 ORDER BY id LIMIT 1`).Scan(&founder)
	if err != nil && err != sql.ErrNoRows {
		return nil, "", err
	}
	recipients := []string{}
	if founder != "" {
		a, err := get[domain.Agent](ctx, q, "agents", founder)
		if err != nil {
			return nil, "", err
		}
		_, active, err := healthIdentity(ctx, q, a)
		if err != nil {
			return nil, "", err
		}
		if active {
			recipients = append(recipients, founder)
		} else {
			founder = ""
		}
	}
	if taskID != "" {
		task, relevant, err := healthTaskRelevant(ctx, q, agent, taskID, true)
		if err != nil {
			return nil, "", err
		}
		if !relevant {
			var mentions int
			if err := q.QueryRowContext(ctx, "SELECT count(*) FROM attention WHERE agent_id=? AND task_id=? AND state='pending'", agent.ID, taskID).Scan(&mentions); err != nil {
				return nil, "", err
			}
			relevant = mentions != 0 && task.ArchivedAt == 0
		}
		if relevant {
			project, err := get[domain.Project](ctx, q, "projects", task.ProjectID)
			if err != nil {
				return nil, "", err
			}
			if !project.Archived {
				for _, id := range project.Delegates {
					if slices.Contains(recipients, id) {
						continue
					}
					delegate, err := activeIdentitySubject(ctx, q, id)
					if err != nil {
						if domain.AsFault(err).Code == domain.Denied || domain.AsFault(err).Code == domain.NotFound {
							continue
						}
						return nil, "", err
					}
					_, active, err := healthIdentity(ctx, q, delegate)
					if err != nil {
						return nil, "", err
					}
					if active {
						recipients = append(recipients, id)
					}
				}
			}
		}
	}
	slices.Sort(recipients)
	return recipients, founder, nil
}

func (s *Store) deliverHealthEpisode(ctx context.Context, tx *sql.Tx, agent domain.Agent, episode *healthEpisode) error {
	recipients, founderID, err := s.healthRecipients(ctx, tx, agent, episode.TaskID)
	if err != nil {
		return err
	}
	episodeKey, taskOrAction := healthEpisodeSemanticScope(agent.ID, episode)
	cause := strings.TrimSpace(episode.Cause)
	if cause == "" {
		cause = strings.TrimSpace(episode.Incident.Reason)
	}
	for _, recipient := range recipients {
		accessScope := "project-delegate"
		if recipient == founderID {
			accessScope = "founder-only"
		}
		for _, state := range []string{"active", "resolved"} {
			if state == "resolved" && episode.Incident.State != "resolved" {
				continue
			}
			id := domain.HealthMessageID(episode.Incident.ID, state, recipient)
			var existing string
			err := tx.QueryRowContext(ctx, "SELECT id FROM messages WHERE id=?", id).Scan(&existing)
			if err == nil {
				continue
			}
			if err != sql.ErrNoRows {
				return err
			}
			observed := episode.ObservationAt
			label := "active incident"
			reason, next := episode.Incident.Reason, episode.Incident.NextAction
			if state == "resolved" {
				observed, label = episode.RecoveryObservedAt, "observed recovery or transition"
				reason, next = episode.RecoveryReason, episode.RecoveryNextAction
			}
			body := fmt.Sprintf("Foundation server health observation for %s: %s (%s). Reason: %s. Next authorized action: %s. Since %s; observed %s. This is a server-origin observation, not a verified AI reply or permission to change work, mode, sign-in or recovery.",
				agent.ID, label, episode.Incident.ID, reason, next,
				time.Unix(episode.Incident.Since, 0).UTC().Format(time.RFC3339), time.Unix(observed, 0).UTC().Format(time.RFC3339))
			if episode.TaskID != "" {
				body += " Current task scope: " + episode.TaskID + "."
			}
			if state == "resolved" {
				body += " The earlier cause is no longer the current observed condition; retained fences and results still require their normal authority."
			}
			summary := fmt.Sprintf("%s (%s): %s", label, episode.Incident.ID, reason)
			eventID := fmt.Sprintf("%s:%s:%d", episode.Incident.ID, state, observed)
			if _, _, err := s.emitAlertTx(ctx, tx, AlertOccurrenceInput{
				MessageID:       id,
				SenderID:        agent.ID,
				RecipientID:     recipient,
				AccessScope:     accessScope,
				AffectedAgentID: agent.ID,
				Cause:           cause,
				EpisodeKey:      episodeKey,
				TaskOrAction:    taskOrAction,
				Severity:        healthAlertSeverity(cause, state),
				ActionableState: healthAlertActionableState(cause, state),
				Kind:            "health",
				Origin:          "service",
				Urgent:          state == "active",
				EventID:         eventID,
				IncidentID:      episode.Incident.ID,
				ObservedAt:      observed,
				Summary:         summary,
				Body:            body,
				TaskID:          episode.TaskID,
			}); err != nil {
				return err
			}
		}
	}
	episode.DeliveryState = "pending"
	if len(recipients) != 0 {
		episode.DeliveryState = "pending-founder"
		if founderID != "" {
			episode.DeliveryState = "delivered"
		}
	}
	return nil
}
