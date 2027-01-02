package domain

const (
	MaxPlanningAttempts = 3
	MaxRecoveryItems    = 32
)

// OperationRecovery is a bounded observation. Its ID names one exact
// disposition, never a credential or permission to run the underlying work.
type OperationRecovery struct {
	ID             string `json:"id"`
	Phase          string `json:"phase"`
	State          string `json:"state"`
	Reason         string `json:"reason"`
	NextAction     string `json:"next_action"`
	TaskID         string `json:"task_id,omitempty"`
	BlockedSinceAt int64  `json:"blocked_since_at"`
	NextRetryAt    int64  `json:"next_retry_at"`
	Attempts       int    `json:"attempts"`
	WaitingCount   int    `json:"waiting_count"`
	CanRecheck     bool   `json:"can_recheck"`
}

type OperationRecoverySnapshot struct {
	AgentID    string              `json:"agent_id"`
	ObservedAt int64               `json:"observed_at"`
	ReceivedAt int64               `json:"received_at"`
	Stale      bool                `json:"stale"`
	Items      []OperationRecovery `json:"items"`
}

type OperationRecheck struct {
	Command
	RecoveryID string `json:"recovery_id"`
	Reason     string `json:"reason"`
}

type OperationRecheckReceipt struct {
	AgentID    string `json:"agent_id"`
	RecoveryID string `json:"recovery_id"`
	State      string `json:"state"`
	RequestID  string `json:"request_id,omitempty"`
}

type OperationRecoveryReport struct {
	ObservedAt     int64               `json:"observed_at"`
	Items          []OperationRecovery `json:"items"`
	AcknowledgedID string              `json:"acknowledged_id,omitempty"`
	Mode           string              `json:"mode,omitempty"`
	AgentRevision  int64               `json:"agent_revision,omitempty"`
}
