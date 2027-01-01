package foundation

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
)

const (
	supportEscalationEpisodeKey = "health.support-episode:"
	supportEscalationNoticeKey  = "health.support-notice:"
)

// One shared durable episode per supporting child task. Multiple active
// delegates may receive private notices, but at most one delegate follow-up
// task can be created for the episode; sibling notices expire atomically.
type supportEscalationEpisode struct {
	IncidentID   string   `json:"incident_id"`
	ProjectID    string   `json:"project_id"`
	ProjectEpoch int64    `json:"project_epoch"`
	ParentTaskID string   `json:"parent_task_id"`
	ChildTaskID  string   `json:"child_task_id"`
	Kind         string   `json:"kind"`
	Reason       string   `json:"reason"`
	Notices      []string `json:"notices,omitempty"`
	TaskID       string   `json:"task_id,omitempty"`
	OwnerAgentID string   `json:"owner_agent_id,omitempty"`
}

// Durable server-side authorization context for one delegate support notice.
type supportEscalationNotice struct {
	IncidentID          string `json:"incident_id"`
	ProjectID           string `json:"project_id"`
	ProjectEpoch        int64  `json:"project_epoch"`
	ParentTaskID        string `json:"parent_task_id"`
	ChildTaskID         string `json:"child_task_id"`
	Kind                string `json:"kind"`
	Reason              string `json:"reason"`
	RecipientID         string `json:"recipient_id"`
	RecipientGeneration int64  `json:"recipient_generation"`
}

func supportAssigneeUnavailable(ctx context.Context, q queryer, roster projectRoster, p domain.Project, child domain.Task, now int64) (bool, error) {
	link := child.SupportFor
	if link == nil || child.AssigneeID == "" {
		return false, nil
	}
	route, _ := p.RouteFor(link.Capability)
	w, err := roster.lookup(ctx, q, child.AssigneeID, now)
	if err != nil {
		return false, err
	}
	return !p.SupportsCapability(child.AssigneeID, link.Capability) || !w.routable || link.Automatic && !route.Automatic, nil
}

// Classify support escalations that cannot be advanced by ordinary delegated
// triage or HoldKey recovery waits. Never bypass HoldKey's private recovery
// window for UnsafeRetry or interrupt open clarification/Founder questions.
func (s *Store) supportEscalationState(ctx context.Context, q queryer, p domain.Project, parent, child domain.Task, now int64) (string, string, bool, error) {
	link := child.SupportFor
	if link == nil || link.Dismissed || child.ArchivedAt != 0 || link.TaskID != parent.ID {
		return "", "", false, nil
	}
	if parent.ArchivedAt != 0 || parent.Status.Terminal() || parent.CompletionMode != domain.CompletionFinishIt ||
		!slices.Contains(parent.PendingDependencies, child.ID) {
		return "", "", false, nil
	}
	if child.ActiveRun != nil || child.Status == domain.Done {
		return "", "", false, nil
	}
	if child.Status.Terminal() {
		return "ended", supportSummary(child).Escalation, true, nil
	}
	if (child.Status == domain.Todo || child.Status == domain.Draft) && child.AssigneeID != "" &&
		child.Waiting == nil && !child.UnsafeRetry && link.Escalation != "" {
		unavailable, err := supportAssigneeUnavailable(ctx, q, projectRoster{}, p, child, now)
		if err != nil || !unavailable {
			return "", "", false, err
		}
		return "unavailable", link.Escalation, true, nil
	}
	if child.Status == domain.Paused && !child.UnsafeRetry && child.Waiting != nil && child.Waiting.Kind == "retry" &&
		child.Failures >= child.RetryPolicy.MaxRetries+1 {
		open, err := hasOpenQuestions(ctx, q, child)
		if err != nil || open {
			return "", "", false, err
		}
		return "retry-exhausted", supportSummary(child).Escalation, true, nil
	}
	return "", "", false, nil
}

func settleSupportMessage(ctx context.Context, tx *sql.Tx, id, state string, fromDeferred bool) error {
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

func (s *Store) expireSupportEscalation(ctx context.Context, tx *sql.Tx, childID string) error {
	if childID == "" {
		return nil
	}
	episode, err := healthSetting[supportEscalationEpisode](ctx, tx, supportEscalationEpisodeKey+childID)
	if err != nil || episode.IncidentID == "" {
		return err
	}
	for _, msgID := range episode.Notices {
		if _, err := tx.ExecContext(ctx, "DELETE FROM settings WHERE key=?", supportEscalationNoticeKey+msgID); err != nil {
			return err
		}
		if err := settleSupportMessage(ctx, tx, msgID, "stale", false); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM settings WHERE key=?", supportEscalationEpisodeKey+childID)
	return err
}

func (s *Store) claimSupportEpisode(ctx context.Context, tx *sql.Tx, messageID, agentID, taskID, nextState string) error {
	notice, err := healthSetting[supportEscalationNotice](ctx, tx, supportEscalationNoticeKey+messageID)
	if err != nil {
		return err
	}
	if notice.IncidentID != "" {
		episode, err := healthSetting[supportEscalationEpisode](ctx, tx, supportEscalationEpisodeKey+notice.ChildTaskID)
		if err != nil {
			return err
		}
		if episode.IncidentID == notice.IncidentID {
			if episode.TaskID == "" {
				episode.TaskID, episode.OwnerAgentID = taskID, agentID
				if err := saveHealthSetting(ctx, tx, supportEscalationEpisodeKey+notice.ChildTaskID, episode); err != nil {
					return err
				}
			}
			for _, otherID := range episode.Notices {
				if otherID == messageID {
					continue
				}
				if _, err := tx.ExecContext(ctx, "DELETE FROM settings WHERE key=?", supportEscalationNoticeKey+otherID); err != nil {
					return err
				}
				if err := settleSupportMessage(ctx, tx, otherID, "stale", false); err != nil {
					return err
				}
			}
		}
	}
	return settleSupportMessage(ctx, tx, messageID, nextState, false)
}

func (s *Store) notifySupportEscalation(ctx context.Context, tx *sql.Tx, p domain.Project, parent, child domain.Task, reason string) error {
	if err := s.expireSupportEscalation(ctx, tx, child.ID); err != nil {
		return err
	}
	now := s.timestamp()
	kind, liveReason, actionable, err := s.supportEscalationState(ctx, tx, p, parent, child, now)
	if err != nil {
		return err
	}
	if !actionable || p.Archived || p.ID == domain.FoundationProjectID || p.ID == domain.AdhocProjectID {
		return s.notifySupport(ctx, tx, p, child.ID, reason)
	}
	type recipient struct {
		id         string
		generation int64
	}
	var recipients []recipient
	seen := map[string]bool{}
	for _, candidate := range p.Delegates {
		if seen[candidate] || candidate == child.AssigneeID {
			continue
		}
		seen[candidate] = true
		a, err := get[domain.Agent](ctx, tx, "agents", candidate)
		if err != nil {
			return err
		}
		if a.Founder || a.Banned || a.Mode != "ai" || !eligibleApprover(a, p, child, false) {
			continue
		}
		gen, active, err := healthIdentity(ctx, tx, a)
		if err != nil {
			return err
		}
		if active {
			recipients = append(recipients, recipient{id: a.ID, generation: gen})
		}
	}
	if len(recipients) == 0 {
		return s.notifySupport(ctx, tx, p, child.ID, reason)
	}
	incidentID := domain.NewID("incident")
	episode := supportEscalationEpisode{
		IncidentID:   incidentID,
		ProjectID:    p.ID,
		ProjectEpoch: p.Epoch,
		ParentTaskID: parent.ID,
		ChildTaskID:  child.ID,
		Kind:         kind,
		Reason:       liveReason,
	}
	for _, rec := range recipients {
		msgID := domain.SupportMessageID(incidentID, rec.id)
		notice := supportEscalationNotice{
			IncidentID:          incidentID,
			ProjectID:           p.ID,
			ProjectEpoch:        p.Epoch,
			ParentTaskID:        parent.ID,
			ChildTaskID:         child.ID,
			Kind:                kind,
			Reason:              liveReason,
			RecipientID:         rec.id,
			RecipientGeneration: rec.generation,
		}
		if err := saveHealthSetting(ctx, tx, supportEscalationNoticeKey+msgID, notice); err != nil {
			return err
		}
		episode.Notices = append(episode.Notices, msgID)
		m := domain.Message{
			ID: msgID, SenderID: rec.id, RecipientID: rec.id, Origin: "service", Kind: "health",
			Urgent: true, ResponseRequest: false, State: "pending", Revision: 1, CreatedAt: now,
			Body: "Support request @" + child.ID + " in @" + p.ID + " needs coordination. " + liveReason + " Review its current priority, scope and available capabilities.",
		}
		if _, err := insertMessage(ctx, tx, m); err != nil {
			return err
		}
	}
	return saveHealthSetting(ctx, tx, supportEscalationEpisodeKey+child.ID, episode)
}

func (s *Store) currentSupportNotice(ctx context.Context, q queryer, a domain.Agent, p domain.Project, messageID, key, subject string) (domain.Task, error) {
	var t domain.Task
	stale := domain.Fail(domain.Conflict, "management condition changed or is outside this delegate's scope")
	if subject != "" || key != domain.SupportEscalationKey(p, messageID, a.ID) {
		return t, stale
	}
	notice, err := healthSetting[supportEscalationNotice](ctx, q, supportEscalationNoticeKey+messageID)
	if err != nil {
		return t, err
	}
	if notice.IncidentID == "" || notice.RecipientID != a.ID || notice.ProjectID != p.ID || notice.ProjectEpoch != p.Epoch ||
		notice.ChildTaskID == "" || notice.ParentTaskID == "" {
		return t, stale
	}
	episode, err := healthSetting[supportEscalationEpisode](ctx, q, supportEscalationEpisodeKey+notice.ChildTaskID)
	if err != nil {
		return t, err
	}
	expectedTaskID := "task_" + domain.Hash(p.ID+"/"+key)[:32]
	if episode.IncidentID != notice.IncidentID || episode.ProjectID != p.ID || episode.ProjectEpoch != p.Epoch ||
		!slices.Contains(episode.Notices, messageID) ||
		(episode.TaskID != "" && (episode.OwnerAgentID != a.ID || episode.TaskID != expectedTaskID)) {
		return t, stale
	}
	now := s.timestamp()
	recObs, err := s.assessHealth(ctx, q, a, now)
	if err != nil {
		return t, err
	}
	if !recObs.fresh || recObs.generation != notice.RecipientGeneration || recObs.diagnostics.Health == nil ||
		recObs.diagnostics.Health.Mode != "ai" || recObs.diagnostics.Health.PendingReports != 0 ||
		(recObs.diagnostics.State != "healthy" && recObs.diagnostics.State != "queued" && recObs.diagnostics.State != "working") ||
		slices.Contains([]string{"invoking", "applying", "reporting"}, recObs.diagnostics.Health.Phase) {
		return t, stale
	}
	if activeSession, err := s.healthSessionActive(ctx, q, a.ID, now); err != nil {
		return t, err
	} else if activeSession {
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
	if m.Origin != "service" || m.Kind != "health" || m.RecipientID != a.ID || m.SenderID != a.ID || m.ResponseRequest ||
		(m.State != "pending" && m.State != "deferred") {
		return t, stale
	}
	child, err := get[domain.Task](ctx, q, "tasks", notice.ChildTaskID)
	if err != nil {
		if domain.AsFault(err).Code == domain.NotFound {
			return t, stale
		}
		return t, err
	}
	if child.ProjectID != p.ID || child.AssigneeID == a.ID || !eligibleApprover(a, p, child, false) {
		return t, stale
	}
	parent, err := get[domain.Task](ctx, q, "tasks", notice.ParentTaskID)
	if err != nil {
		if domain.AsFault(err).Code == domain.NotFound {
			return t, stale
		}
		return t, err
	}
	if parent.ProjectID != p.ID {
		return t, stale
	}
	kind, reason, actionable, err := s.supportEscalationState(ctx, q, p, parent, child, now)
	if err != nil {
		return t, err
	}
	if !actionable || kind != notice.Kind || reason != notice.Reason {
		return t, stale
	}
	t.IncidentID = notice.IncidentID
	t.RelatedTaskID = child.ID
	t.Priority = max(domain.RankP2, child.Priority)
	t.Importance = max(2, child.Importance)
	t.Title = "Coordinate support escalation on " + child.ID
	t.Description = "Inspect support task " + child.ID + " for parent outcome " + parent.ID + " in project " + p.ID +
		" (capability: " + strings.TrimSpace(child.SupportFor.Capability) + "). Current condition: " + notice.Reason +
		" Review current project routes, available helpers, priority, scope and holds within your delegate authority. Coordinate an explicit authorized reassignment, replacement (request-support), or dismissal (dismiss-support) while leaving historical support records intact. Preserve parent owner " + parent.AssigneeID + ", inherited priority, fixed supporting scope, independent readiness and verification, retry accounting, uncertain-effect holds and session fences. Never execute the parent or supporting task yourself, accept or complete results, clear holds automatically, or release the parent from cancelled or unverified support."
	return t, nil
}
