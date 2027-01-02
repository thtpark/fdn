package work

import (
	"cmp"
	"slices"

	"github.com/thtpark/fdn/internal/domain"
)

// Check again at admission for managed conversations and explicit retries
// that may have reached preparation without an ordinary queue scan.
func dependencyHold(t domain.Task) error {
	if len(t.PendingDependencies) > 0 {
		return domain.Fail(domain.Prerequisite, "waiting for prerequisite tasks to reach done")
	}
	return nil
}

// The workload is an observation across the delegate's managed projects, not
// a reservation. An idle agent can have waiting work and still take a task.
type candidateWorkload struct {
	CanPull              bool `json:"can_pull"`
	ReadyToDo            int  `json:"ready_todo"`
	OtherToDo            int  `json:"other_todo"`
	DependencyWaitsToDo  int  `json:"dependency_waits_todo"`
	Running              bool `json:"running"`
	Paused               int  `json:"paused"`
	AwaitingVerification int  `json:"awaiting_verification"`
}

// Reuse the delegate's task scans. Retain only a small title-only sample
// per project for the model, never another project's task or discussion.
const maxDependencyCandidates = 24

type dependencyCandidate struct {
	ID        string        `json:"id"`
	Title     string        `json:"title"`
	Status    domain.Status `json:"status"`
	UpdatedAt int64         `json:"updated_at"`
	// Local filter for direct cycles. Never include another task's policy in a prompt.
	pending []string
}

type delegateBoard struct {
	load   map[string]delegateLoad
	recent map[string][]dependencyCandidate
}

func (b delegateBoard) observe(p domain.Project, batch []domain.Task, status domain.Status) {
	recent := b.recent[p.ID]
	for _, t := range batch {
		if t.ProjectID != p.ID || t.Status != status || t.ArchivedAt != 0 || t.Repetitive {
			continue
		}
		if t.ManagementKey == "" {
			recent = append(recent, dependencyCandidate{ID: t.ID, Title: t.Title, Status: t.Status, UpdatedAt: t.UpdatedAt, pending: t.PendingDependencies})
		}
		// A verifier or recovery reviewer can hold a live claim while the
		// task stays Completed or Paused. Count the person doing the work.
		if t.ActiveRun != nil && t.ActiveRun.AgentID != "" {
			active := b.load[t.ActiveRun.AgentID]
			active.running = true
			b.load[t.ActiveRun.AgentID] = active
		}
		if t.AssigneeID == "" {
			continue
		}
		l := b.load[t.AssigneeID]
		switch t.Status {
		case domain.Todo:
			switch {
			case len(t.PendingDependencies) > 0:
				l.dependencyWaits++
			case delegateReviewable(t) && currentReadiness(t, p):
				l.queued++
				l.latest = max(l.latest, t.UpdatedAt)
			default:
				l.other++
			}
		case domain.Running:
			l.running = true
		case domain.Paused:
			l.paused++
		case domain.Completed:
			l.awaitingVerification++
		}
		b.load[t.AssigneeID] = l
	}
	slices.SortFunc(recent, func(a, b dependencyCandidate) int {
		if a.UpdatedAt != b.UpdatedAt {
			return cmp.Compare(b.UpdatedAt, a.UpdatedAt)
		}
		return cmp.Compare(a.ID, b.ID)
	})
	// Keep a spare row for the task currently under review.
	b.recent[p.ID] = slices.Clone(recent[:min(len(recent), maxDependencyCandidates+1)])
}

func canAddDependencies(t *domain.Task) bool {
	return t != nil && (t.Status == domain.Draft || t.Status == domain.Backlogged || t.Status == domain.Todo) &&
		t.ProjectID != domain.AdhocProjectID && !t.Repetitive && t.OccurrenceID == "" &&
		t.LastRunID == "" && t.Result == nil && t.Attempts == 0 && t.RecoveryRunID == "" &&
		(t.Coordination == nil || len(t.Coordination.DependsOn) < domain.MaxTaskDependencies) && delegateReviewable(*t)
}

func (b delegateBoard) populate(l *Launch) {
	if len(l.CandidateAgents) == 0 {
		return
	}
	l.CandidateWorkload = make(map[string]candidateWorkload, len(l.CandidateAgents))
	for _, a := range l.CandidateAgents {
		load := b.load[a.ID]
		l.CandidateWorkload[a.ID] = candidateWorkload{
			CanPull: load.canPull(a.Status), ReadyToDo: load.queued, OtherToDo: load.other,
			DependencyWaitsToDo: load.dependencyWaits, Running: load.running,
			Paused: load.paused, AwaitingVerification: load.awaitingVerification,
		}
	}
	t := l.Task
	if !canAddDependencies(t) {
		return
	}
	for _, candidate := range b.recent[t.ProjectID] {
		if candidate.ID == t.ID || slices.Contains(candidate.pending, t.ID) ||
			(t.Coordination != nil && slices.Contains(t.Coordination.DependsOn, candidate.ID)) ||
			slices.ContainsFunc(l.DependencyCandidates, func(c dependencyCandidate) bool { return c.ID == candidate.ID }) {
			continue
		}
		l.DependencyCandidates = append(l.DependencyCandidates, candidate)
		if len(l.DependencyCandidates) == maxDependencyCandidates {
			break
		}
	}
}

// Provider output may add only IDs offered on this exact launch. The server
// rechecks authority, scope, graph cycles and the current prerequisite states.
func (l Launch) deferOn(ids []string) (*domain.TaskCoordination, error) {
	if l.Phase != "task-triage" || l.DelegateReviewVersion == 0 || !canAddDependencies(l.Task) || l.Project == nil || l.Task.ProjectID != l.Project.ID {
		return nil, domain.Fail(domain.Provider, "prerequisite decisions require a current delegated task")
	}
	var policy domain.TaskCoordination
	if l.Task.Coordination != nil {
		policy = *l.Task.Coordination
		policy.DependsOn = slices.Clone(policy.DependsOn)
	}
	if len(ids) == 0 || len(ids)+len(policy.DependsOn) > domain.MaxTaskDependencies {
		return nil, domain.Fail(domain.Provider, "task prerequisite limit exceeded")
	}
	for _, id := range ids {
		if id == l.Task.ID || slices.Contains(policy.DependsOn, id) ||
			!slices.ContainsFunc(l.DependencyCandidates, func(c dependencyCandidate) bool { return c.ID == id }) {
			return nil, domain.Fail(domain.Provider, "use distinct prerequisites from the supplied project candidates")
		}
		policy.DependsOn = append(policy.DependsOn, id)
	}
	return &policy, nil
}
