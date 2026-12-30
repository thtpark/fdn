package foundation

import (
	"context"
	"database/sql"
	"slices"

	"github.com/thtpark/fdn/internal/domain"
)

func (s *Store) Agents(ctx context.Context, actor string) ([]domain.Agent, error) {
	if _, err := s.actor(ctx, s.db, actor); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT data FROM agents ORDER BY id")
	if err != nil {
		return nil, err
	}
	agents, err := scanJSON[domain.Agent](rows)
	if err != nil {
		return nil, err
	}
	now := s.timestamp()
	for i := range agents {
		agents[i], err = s.projectAgentStatus(ctx, s.db, agents[i], now)
		if err != nil {
			return nil, err
		}
	}
	return agents, nil
}

func (s *Store) Me(ctx context.Context, actor string) (domain.Agent, error) {
	a, err := s.actor(ctx, s.db, actor)
	if err != nil {
		return a, err
	}
	return s.projectAgentStatus(ctx, s.db, a, s.timestamp())
}

func (s *Store) Heartbeat(ctx context.Context, actor string) (domain.Agent, error) {
	return s.HeartbeatWithHealth(ctx, actor, nil)
}

func (s *Store) Revoke(ctx context.Context, actor, target string, req domain.AgentRequest) (domain.Agent, error) {
	return mutate(ctx, s, actor, "agent.revoke:"+target, req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.Agent, error) {
		if !a.Founder {
			return domain.Agent{}, domain.Fail(domain.Denied, "only Founder may revoke an agent")
		}
		agent, err := get[domain.Agent](ctx, tx, "agents", target)
		if err != nil {
			return agent, err
		}
		if agent.Founder {
			return agent, domain.Fail(domain.Denied, "Founder cannot be revoked")
		}
		agent.Active = false
		agent.Revision++
		data, err := encode(agent)
		if err != nil {
			return agent, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE agents SET data = ?, active = 0 WHERE id = ?", data, target); err != nil {
			return agent, err
		}
		if err := revokeIdentity(ctx, tx, target); err != nil {
			return agent, err
		}
		if err := s.stopIdentityWork(ctx, tx, target, a.ID, "agent-revoked"); err != nil {
			return agent, err
		}
		return agent, s.event(ctx, tx, "agent", target, "", "")
	})
}

func (s *Store) CreateProject(ctx context.Context, actor string, req domain.ProjectRequest) (domain.Project, error) {
	return mutate(ctx, s, actor, "project.create", req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.Project, error) {
		if err := domain.CheckText(req.Name, "project name", 256, true); err != nil {
			return domain.Project{}, err
		}
		if err := domain.CheckText(req.Description, "project description", 32768, false); err != nil {
			return domain.Project{}, err
		}
		if !a.Founder {
			result, err := tx.ExecContext(ctx, "DELETE FROM project_creators WHERE agent_id = ?", a.ID)
			if err != nil {
				return domain.Project{}, err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return domain.Project{}, err
			}
			if n == 0 {
				return domain.Project{}, domain.Fail(domain.Denied, "Founder must authorize project creation")
			}
		}
		p := domain.Project{ID: domain.NewID("project"), Name: req.Name, Description: req.Description, OwnerID: a.ID, Delegates: []string{a.ID}, Revision: 1, Epoch: 1, CreatedAt: s.timestamp()}
		data, err := encode(p)
		if err != nil {
			return p, err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO projects(id, data) VALUES(?, ?)", p.ID, data); err != nil {
			return p, err
		}
		if err := s.history(ctx, tx, p.ID, a.ID, "create", p); err != nil {
			return p, err
		}
		return p, s.event(ctx, tx, "project", p.ID, "", p.ID)
	})
}

func (s *Store) GrantCreation(ctx context.Context, actor string, req domain.GrantRequest) (map[string]bool, error) {
	return mutate(ctx, s, actor, "project.creation-grant", req.Command, req, func(tx *sql.Tx, a domain.Agent) (map[string]bool, error) {
		if !a.Founder {
			return nil, domain.Fail(domain.Denied, "only Founder grants project creation")
		}
		if req.VerificationOnly {
			return nil, domain.Fail(domain.Invalid, "verification_only applies only to project delegates")
		}
		if _, err := activeIdentitySubject(ctx, tx, req.AgentID); err != nil {
			return nil, err
		}
		var err error
		if req.Revoke {
			_, err = tx.ExecContext(ctx, "DELETE FROM project_creators WHERE agent_id = ?", req.AgentID)
		} else {
			_, err = tx.ExecContext(ctx, "INSERT INTO project_creators(agent_id) VALUES(?) ON CONFLICT DO NOTHING", req.AgentID)
		}
		return map[string]bool{"authorized": !req.Revoke}, err
	})
}

func authority(a domain.Agent, p domain.Project) bool {
	return a.Active && (a.Founder || slices.Contains(p.Delegates, a.ID))
}

func (s *Store) Delegate(ctx context.Context, actor, projectID string, req domain.GrantRequest) (domain.Project, error) {
	return mutate(ctx, s, actor, "project.delegate:"+projectID, req.Command, req, func(tx *sql.Tx, a domain.Agent) (domain.Project, error) {
		p, err := s.writeProject(ctx, tx, projectID, a.ID)
		if err != nil {
			return p, err
		}
		if req.VerificationOnly && !a.Founder {
			return p, domain.Fail(domain.Denied, "only Founder may add or remove a verification-only reviewer")
		}
		if (!req.Revoke && !a.Founder) || (req.Revoke && !authority(a, p)) {
			return p, domain.Fail(domain.Denied, "grant requires Founder; revoke requires Founder or this project's delegate")
		}
		if err := expect(p.Revision, req.ExpectedRevision); err != nil {
			return p, err
		}
		if req.VerificationOnly && req.Revoke {
			if _, err := get[domain.Agent](ctx, tx, "agents", req.AgentID); err != nil {
				return p, err
			}
		} else if _, err := activeIdentitySubject(ctx, tx, req.AgentID); err != nil {
			return p, err
		}
		members := &p.Delegates
		if req.VerificationOnly {
			members = &p.Verifiers
			if req.Revoke && slices.Contains(p.Verifiers, req.AgentID) && !slices.Contains(p.Delegates, req.AgentID) && req.AgentID != a.ID {
				if err := s.stopProjectReview(ctx, tx, p.ID, req.AgentID, a.ID); err != nil {
					return p, err
				}
			}
		} else {
			p.Epoch++
		}
		if req.Revoke {
			*members = slices.DeleteFunc(*members, func(id string) bool { return id == req.AgentID })
			if req.VerificationOnly && len(p.Verifiers) == 0 {
				p.Verifiers = nil
			}
		} else if !slices.Contains(*members, req.AgentID) {
			*members = append(*members, req.AgentID)
			slices.Sort(*members)
		}
		p.Revision++
		data, err := encode(p)
		if err != nil {
			return p, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE projects SET data = ? WHERE id = ?", data, p.ID); err != nil {
			return p, err
		}
		if !req.VerificationOnly {
			if err := s.syncProjectRoomFileGrants(ctx, tx, p.ID); err != nil {
				return p, err
			}
		}
		if err := s.history(ctx, tx, p.ID, a.ID, "delegate", p); err != nil {
			return p, err
		}
		return p, s.event(ctx, tx, "project", p.ID, "", p.ID)
	})
}

// Fence the revoked actor's live review even if the Founder grants the role
// again before its report arrives. Other runs and readiness keep their epoch.
func (s *Store) stopProjectReview(ctx context.Context, tx *sql.Tx, projectID, reviewer, actor string) error {
	rows, err := tx.QueryContext(ctx, `SELECT data FROM tasks WHERE json_extract(data, '$.active_run.agent_id')=?
AND project_id=? AND json_extract(data, '$.active_run.kind')=?`, reviewer, projectID, domain.VerificationRun)
	if err != nil {
		return err
	}
	tasks, err := scanJSON[domain.Task](rows)
	if err != nil {
		return err
	}
	for _, task := range tasks {
		task.ActiveRun.StopRequested = true
		if err := s.saveTask(ctx, tx, &task, actor, "verifier-revoked"); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Projects(ctx context.Context, actor string) ([]domain.Project, error) {
	if _, err := s.actor(ctx, s.db, actor); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT data FROM projects ORDER BY id")
	if err != nil {
		return nil, err
	}
	projects, err := scanJSON[domain.Project](rows)
	if err != nil {
		return nil, err
	}
	hasFoundation := false
	for _, p := range projects {
		if p.ID == domain.FoundationProjectID {
			if err := validateFoundationProject(ctx, s.db, p); err != nil {
				return nil, err
			}
			hasFoundation = true
		}
	}
	if !hasFoundation {
		if founder, err := activeFounder(ctx, s.db); err == nil {
			projects = append(projects, defaultFoundationProject(founder))
			slices.SortFunc(projects, func(a, b domain.Project) int {
				if a.ID < b.ID {
					return -1
				}
				if a.ID > b.ID {
					return 1
				}
				return 0
			})
		}
	}
	return projects, nil
}

func (s *Store) Project(ctx context.Context, actor, id string) (domain.Project, error) {
	if _, err := s.actor(ctx, s.db, actor); err != nil {
		return domain.Project{}, err
	}
	return readProject(ctx, s.db, id)
}
