package provider

import "github.com/thtpark/fdn/internal/domain"

type TaskTriageChoice struct {
	Decision   string              `json:"decision"`
	DependsOn  []string            `json:"depends_on,omitempty"`
	AssigneeID string              `json:"assignee_id,omitempty"`
	Priority   domain.PriorityRank `json:"priority,omitempty"`
	Importance int                 `json:"importance,omitempty"`
	Source     *domain.TaskSource  `json:"source,omitempty"`
}
