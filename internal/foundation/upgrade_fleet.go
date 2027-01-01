package foundation

import (
	"context"
	"encoding/json"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/upgrade"
)

// Read one snapshot. Neither installation, discovery nor server approval
// requires this optional Founder view or a live response from any worker.
func (s *Store) UpgradeFleet(ctx context.Context, actor string) ([]domain.ActivitySummary, error) {
	tx, err := s.readSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Close()
	a, err := s.actor(ctx, tx, actor)
	if err != nil {
		return nil, err
	}
	if !a.Founder {
		return nil, domain.Fail(domain.Denied, "only Founder may inspect the worker fleet")
	}
	o, err := loadAutomatic(ctx, tx)
	if err != nil {
		return nil, err
	}
	prefix := "upgrade-automatic-none:"
	if o != nil {
		prefix = o.claimKey("")
	}
	rows, err := tx.QueryContext(ctx, `SELECT a.id,json_extract(a.data,'$.mode'),json_extract(i.data,'$.generation'),
 coalesce(e.value,''),coalesce(json_extract(m.value,'$.state'),''),
 coalesce(json_extract(m.value,'$.proposals[0].challenge.generation'),0),
 coalesce(json_extract(m.value,'$.proposals[0].challenge.expires_at'),0),
 coalesce(json_extract(msg.data,'$.request.state'),''),
 CASE WHEN msg.recipient_id=a.id AND json_extract(msg.data,'$.request.state')='failed'
 THEN coalesce(json_extract(msg.data,'$.request.reason'),'') ELSE '' END
 FROM agents a JOIN agent_identities i ON i.id=a.id
 LEFT JOIN settings c ON c.key=?||a.id
 LEFT JOIN settings m ON m.key='upgrade-maintenance:'||c.value
 LEFT JOIN messages msg ON msg.id=json_extract(m.value,'$.message_ids[0]')
 LEFT JOIN settings e ON e.key=?||a.id
 WHERE a.active=1 AND a.id<>? AND coalesce(json_extract(a.data,'$.banned'),0)=0
 AND json_extract(i.data,'$.state')='active' ORDER BY a.id`, prefix, environmentReportKey, a.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []domain.ActivitySummary{}
	now := s.timestamp()
	for rows.Next() {
		var id, mode, report, state, step, failure string
		var generation, claimed, expiry int64
		if err = rows.Scan(&id, &mode, &generation, &report, &state, &claimed, &expiry, &step, &failure); err != nil {
			return nil, err
		}
		status := domain.ActivitySummary{ContextKey: id, State: "waiting", Text: "Awaiting current release evidence"}
		switch {
		case state != "" && generation != claimed, state == "blocked", state == "paused" && (step == "queued" || step == "accepted") && now+30 > expiry:
			status.State, status.Text = "blocked", "Maintenance needs attention"
			if state == "blocked" && generation == claimed && upgrade.IsCapacityRefusal(failure) {
				status.Text = failure
			}
		case state == "paused":
			status.State, status.Text = "updating", "Worker update in progress"
		case mode != "ai":
			status.State, status.Text = "manual", "Manual mode"
		case state == "completed":
			status.State, status.Text = "verified", "Installation and rollback verified"
		case report != "":
			var env domain.ComputerEnvironment
			if err = json.Unmarshal([]byte(report), &env); err != nil {
				return nil, err
			}
			if env.BindingID == id && env.Generation == generation && env.ReceivedAt <= now && now-env.ReceivedAt <= domain.EnvironmentFreshSeconds {
				for _, bin := range env.Observation.Executables {
					if bin.Name == "agent-service" && bin.Running && bin.RunningVersion == domain.Version && bin.RunningCommit == domain.Commit {
						status.State, status.Text = "current", "Running the Foundation build"
					}
				}
			}
		}
		result = append(result, status)
	}
	return result, rows.Err()
}
