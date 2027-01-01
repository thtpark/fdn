package foundation

import (
	"context"
	"database/sql"
	"fmt"
	"slices"

	"github.com/thtpark/fdn/internal/domain"
)

func (s *Store) proposeIncidentTask(ctx context.Context, tx *sql.Tx, agent domain.Agent, episode healthEpisode) error {
	if episode.Incident.State != "active" || !slices.Contains([]string{"phase-deadline-exceeded", "provider-response", "worker-error", "component-error"}, episode.Incident.Kind) {
		return nil
	}
	key := "incident-task:" + episode.Incident.ID
	var existing bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM settings WHERE key=?) OR EXISTS(SELECT 1 FROM improvements WHERE incident_key=?)",
		key, episode.Incident.ID).Scan(&existing); err != nil {
		return err
	}
	if existing {
		return nil
	}
	project, err := s.foundationProject(ctx, tx, "")
	if err != nil {
		if domain.AsFault(err).Code == domain.Prerequisite {
			return nil
		}
		return err
	}
	if project.Archived {
		return nil
	}
	related := ""
	if episode.TaskID != "" {
		if _, err := get[domain.Task](ctx, tx, "tasks", episode.TaskID); err == nil {
			related = episode.TaskID
		}
	}
	description := fmt.Sprintf("Investigate and address the retained Foundation health episode (%s, incident %s) observed on @%s so autonomous execution recovers cleanly without bypassing safety fences. Classify software defects versus configuration, provider or host-resource causes before changing code, and preserve existing work, retry and recovery fences. Server source: %s (%s).",
		episode.Incident.Kind, episode.Incident.ID, agent.ID, domain.Version, domain.Commit)
	if related != "" {
		description += fmt.Sprintf(" Related task: @%s.", related)
	}
	task := domain.Task{
		ID:                 domain.NewID("task"),
		ProjectID:          domain.FoundationProjectID,
		Title:              "Investigate " + episode.Incident.Kind + " health incident",
		Description:        description,
		AcceptanceCriteria: "Reproduce or explain the observed condition, implement and independently verify any approved fix and regression tests, and confirm relevant health after any separately approved deployment.",
		RelatedTaskID:      related,
		IncidentID:         episode.Incident.ID,
		Status:             domain.Draft,
		Priority:           domain.DefaultTaskRank,
		Importance:         2,
		SpecGeneration:     1,
		CreatedAt:          s.timestamp(),
		Policy:             domain.ApprovalPolicy{RequiredActors: []string{}, IndependentReadiness: true, IndependentVerification: true},
		RetryPolicy:        domain.RetryPolicy{MaxRetries: 3, BackoffSeconds: 30},
	}
	if err := validateContent(task, true); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES(?,?)", key, task.ID); err != nil {
		return err
	}
	return s.saveTask(ctx, tx, &task, project.OwnerID, "incident-proposed", episode.Incident.ID)
}
