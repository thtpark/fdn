package domain

// Responsibility is a standing assignment. Checks can propose ordinary tasks,
// never authorize a run, approve a change or override project policy.
type Responsibility struct {
	ID              string                `json:"id"`
	ProjectID       string                `json:"project_id"`
	OwnerID         string                `json:"owner_id"`
	Title           string                `json:"title"`
	Instructions    string                `json:"instructions"`
	Trigger         string                `json:"trigger"`
	Repository      string                `json:"repository,omitempty"`
	IntervalMinutes int                   `json:"interval_minutes"`
	Paused          bool                  `json:"paused"`
	Revision        int64                 `json:"revision"`
	LastCheckedAt   int64                 `json:"last_checked_at,omitempty"`
	NextCheckAt     int64                 `json:"next_check_at"`
	LastOutcome     string                `json:"last_outcome,omitempty"`
	LastSummary     string                `json:"last_summary,omitempty"`
	LastTaskID      string                `json:"last_task_id,omitempty"`
	Fingerprint     string                `json:"fingerprint,omitempty"`
	History         []ResponsibilityCheck `json:"history,omitempty"`
	RecentTasks     []ResponsibilityTask  `json:"recent_tasks,omitempty"`
}

type ResponsibilityCheck struct {
	CheckedAt int64  `json:"checked_at"`
	OwnerID   string `json:"owner_id"`
	Outcome   string `json:"outcome"`
	Summary   string `json:"summary"`
	TaskID    string `json:"task_id,omitempty"`
}

type ResponsibilityRequest struct {
	Command
	ID              string `json:"id,omitempty"`
	ProjectID       string `json:"project_id"`
	OwnerID         string `json:"owner_id"`
	Title           string `json:"title"`
	Instructions    string `json:"instructions"`
	Trigger         string `json:"trigger"`
	Repository      string `json:"repository,omitempty"`
	IntervalMinutes int    `json:"interval_minutes"`
	Paused          bool   `json:"paused"`
	Reason          string `json:"reason,omitempty"`
}

type ResponsibilityReport struct {
	Command
	Fingerprint string               `json:"fingerprint,omitempty"`
	Outcome     string               `json:"outcome"`
	Summary     string               `json:"summary"`
	TaskID      string               `json:"task_id,omitempty"`
	Draft       *ResponsibilityDraft `json:"draft,omitempty"`
}

type ResponsibilityDraft struct {
	Title              string `json:"title"`
	Description        string `json:"description"`
	AcceptanceCriteria string `json:"acceptance_criteria"`
}

// ResponsibilityTask is the bounded project context on the individual read.
// It is never persisted in a responsibility or copied to its history.
type ResponsibilityTask struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Status     Status `json:"status"`
	Revision   int64  `json:"revision"`
	UpdatedAt  int64  `json:"updated_at"`
	AssigneeID string `json:"assignee_id,omitempty"`
	Summary    string `json:"summary,omitempty"`
}
