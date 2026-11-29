package foundation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
)

const foundationProjectDescription = "Foundation platform features, self-healing, self-improvement and internal delivery. Ordinary project authority, independent approval, priority ordering, one work slot and explicit native installation policies apply."

func defaultFoundationProject(founder domain.Agent) domain.Project {
	return domain.Project{
		ID: domain.FoundationProjectID, Name: "Foundation", OwnerID: founder.ID,
		Description: foundationProjectDescription, Delegates: []string{},
		Revision: 1, Epoch: 1, CreatedAt: founder.CreatedAt,
	}
}

func validateFoundationProject(ctx context.Context, q queryer, project domain.Project) error {
	if project.ID != domain.FoundationProjectID {
		return nil
	}
	founder, err := activeFounder(ctx, q)
	if err == nil && (project.Name != "Foundation" || project.OwnerID != founder.ID) {
		return domain.Fail(domain.Conflict, "reserved Foundation project conflicts with retained state; explicit reconciliation is required")
	}
	return nil
}

func readProject(ctx context.Context, q queryer, id string) (domain.Project, error) {
	project, err := get[domain.Project](ctx, q, "projects", id)
	if err == nil {
		if err := validateFoundationProject(ctx, q, project); err != nil {
			return project, err
		}
		return project, nil
	}
	if id == domain.FoundationProjectID && domain.AsFault(err).Code == domain.NotFound {
		if founder, founderErr := activeFounder(ctx, q); founderErr == nil {
			return defaultFoundationProject(founder), nil
		}
	}
	return project, err
}

func (s *Store) foundationProject(ctx context.Context, tx *sql.Tx, actorID string) (domain.Project, error) {
	project, err := get[domain.Project](ctx, tx, "projects", domain.FoundationProjectID)
	if err == nil {
		return project, validateFoundationProject(ctx, tx, project)
	}
	if domain.AsFault(err).Code != domain.NotFound {
		return project, err
	}
	founder, err := activeFounder(ctx, tx)
	if errors.Is(err, sql.ErrNoRows) {
		return project, domain.Fail(domain.Prerequisite, "an active Founder is required to initialize the Foundation project")
	}
	if err != nil {
		return project, err
	}
	if actorID == "" {
		actorID = founder.ID
	}
	project = defaultFoundationProject(founder)
	data, err := encode(project)
	if err != nil {
		return project, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO projects(id,data) VALUES(?,?)", project.ID, data); err != nil {
		return project, err
	}
	if err := s.history(ctx, tx, project.ID, actorID, "foundation-initialize", project); err != nil {
		return project, err
	}
	return project, s.event(ctx, tx, "project", project.ID, "", project.ID)
}

func (s *Store) writeProject(ctx context.Context, tx *sql.Tx, id, actorID string) (domain.Project, error) {
	if id == domain.FoundationProjectID {
		return s.foundationProject(ctx, tx, actorID)
	}
	return get[domain.Project](ctx, tx, "projects", id)
}

func internalSoftwareProject(ctx context.Context, q queryer, projectID string) (bool, error) {
	if projectID == domain.FoundationProjectID {
		return true, nil
	}
	var exists bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM software_products WHERE project_id=?)
OR EXISTS(SELECT 1 FROM repositories WHERE project_id=?)`, projectID, projectID).Scan(&exists)
	return exists, err
}

func deliveryPage[T any](ctx context.Context, s *Store, actor, table, project, state, cursor string, limit int) (domain.Page[T], error) {
	page := domain.Page[T]{Items: []T{}}
	if _, err := s.actor(ctx, s.db, actor); err != nil {
		return page, err
	}
	limit, err := limitSize(limit)
	if err != nil {
		return page, err
	}
	if state != "" {
		return page, domain.Fail(domain.Invalid, "unsupported delivery state filter")
	}
	key := table + ":" + project + ":" + state
	last, err := readCursor(cursor, actor, key)
	if err != nil {
		return page, err
	}
	query, args := "SELECT data FROM "+table+" WHERE id>?", []any{last}
	if project != "" {
		query += " AND project_id=?"
		args = append(args, project)
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY id LIMIT ?", append(args, limit+1)...)
	if err != nil {
		return page, err
	}
	page.Items, err = scanJSON[T](rows)
	if err != nil {
		return page, err
	}
	if len(page.Items) > limit {
		raw, err := encode(page.Items[limit-1])
		if err != nil {
			return page, err
		}
		var item struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &item); err != nil || strings.TrimSpace(item.ID) == "" {
			return page, domain.Fail(domain.Internal, "delivery page item omitted its stable ID")
		}
		page.NextCursor = makeCursor(actor, key, item.ID)
		page.Items = page.Items[:limit]
	}
	return page, nil
}
