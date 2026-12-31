package domain

// TaskCoordination records who owns the outcome, which tasks it depends on
// and when to escalate. The work assignment and approvals remain separate.
type TaskCoordination struct {
	OwnerID              string   `json:"owner_id,omitempty"`
	DependsOn            []string `json:"depends_on,omitempty"`
	EscalateAfterMinutes int      `json:"escalate_after_minutes,omitempty"`
	EscalateTo           string   `json:"escalate_to,omitempty"`
}

// MaxTaskDependencies bounds the direct prerequisites of one task.
const MaxTaskDependencies = 32
