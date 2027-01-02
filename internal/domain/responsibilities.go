package domain

import (
	"regexp"
	"slices"
)

const MaxResponsibilityTools = 4
const ResponsibilityToolNamePattern = `^[a-z][a-z0-9_-]{0,63}$`

var responsibilityToolName = regexp.MustCompile(ResponsibilityToolNamePattern)

// ValidateResponsibilityTools accepts only names. Executables, arguments and
// resource permissions belong to the observing worker's private configuration.
func ValidateResponsibilityTools(tools []string) error {
	if len(tools) < 1 || len(tools) > MaxResponsibilityTools {
		return Fail(Invalid, "a tools responsibility requires one to four tool names")
	}
	for i, name := range tools {
		if !responsibilityToolName.MatchString(name) || slices.Contains(tools[:i], name) {
			return Fail(Invalid, "tool names must be distinct and match [a-z][a-z0-9_-]{0,63}")
		}
	}
	return nil
}

// Responsibility is a standing assignment. Checks can propose ordinary tasks,
// never authorize a run, approve a change or override project policy.
type Responsibility struct {
	Handoff         *ResponsibilityHandoff `json:"handoff,omitempty"`
	ID              string                 `json:"id"`
	ProjectID       string                 `json:"project_id"`
	OwnerID         string                 `json:"owner_id"`
	Title           string                 `json:"title"`
	Instructions    string                 `json:"instructions"`
	Trigger         string                 `json:"trigger"`
	Repository      string                 `json:"repository,omitempty"`
	Tools           []string               `json:"tools,omitempty"`
	IntervalMinutes int                    `json:"interval_minutes"`
	Paused          bool                   `json:"paused"`
	Revision        int64                  `json:"revision"`
	LastCheckedAt   int64                  `json:"last_checked_at,omitempty"`
	NextCheckAt     int64                  `json:"next_check_at"`
	LastOutcome     string                 `json:"last_outcome,omitempty"`
	LastSummary     string                 `json:"last_summary,omitempty"`
	LastTaskID      string                 `json:"last_task_id,omitempty"`
	Fingerprint     string                 `json:"fingerprint,omitempty"`
	History         []ResponsibilityCheck  `json:"history,omitempty"`
	RecentTasks     []ResponsibilityTask   `json:"recent_tasks,omitempty"`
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
	Handoff         *ResponsibilityHandoffRequest `json:"handoff,omitempty"`
	ID              string                        `json:"id,omitempty"`
	ProjectID       string                        `json:"project_id"`
	OwnerID         string                        `json:"owner_id"`
	Title           string                        `json:"title"`
	Instructions    string                        `json:"instructions"`
	Trigger         string                        `json:"trigger"`
	Repository      string                        `json:"repository,omitempty"`
	Tools           []string                      `json:"tools,omitempty"`
	IntervalMinutes int                           `json:"interval_minutes"`
	Paused          bool                          `json:"paused"`
	Reason          string                        `json:"reason,omitempty"`
}

// A check can point at a task but cannot authorize changes to it. Only
// the Founder can select exact versions in a responsibility write.
const MaxHandoffTasks = 32

type ResponsibilityHandoffRequest struct {
	FromOwnerID  string                      `json:"from_owner_id"`
	ProjectEpoch int64                       `json:"project_epoch"`
	Tasks        []ResponsibilityHandoffTask `json:"tasks"`
}

type ResponsibilityHandoffTask struct {
	TaskID           string `json:"task_id"`
	ExpectedRevision int64  `json:"expected_revision"`
	MoveAssignment   bool   `json:"move_assignment,omitempty"`
}

// This is a receipt, not a live approval or an instruction to replay work.
type ResponsibilityHandoff struct {
	FromOwnerID  string                      `json:"from_owner_id"`
	ProjectEpoch int64                       `json:"project_epoch"`
	Revision     int64                       `json:"revision"`
	Tasks        []ResponsibilityHandoffItem `json:"tasks"`
	More         bool                        `json:"more,omitempty"`
}

type ResponsibilityHandoffItem struct {
	TaskID      string `json:"task_id"`
	Revision    int64  `json:"revision"`
	Disposition string `json:"disposition"`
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
