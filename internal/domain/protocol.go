package domain

// These envelopes are the frozen v1 discovery, acknowledgement and recovery
// contracts. New envelope shapes get new operations, not a new S2 handshake.
type ProtocolManifest struct {
	Bootstrap   int               `json:"bootstrap"`
	Release     string            `json:"release"`
	Profile     string            `json:"profile"`
	Selected    map[string]string `json:"selected"`
	Unsupported []string          `json:"unsupported,omitempty"`
	Notices     []ProtocolNotice  `json:"notices,omitempty"`
	Digest      string            `json:"digest"`
}

type ProtocolNotice struct {
	Operation    string `json:"operation"`
	Status       string `json:"status"`
	DeprecatedIn string `json:"deprecated_in"`
	RemovedIn    string `json:"removed_in"`
	Replacement  string `json:"replacement"`
	Migration    string `json:"migration"`
}

type ProtocolAck struct {
	Command
	Digest  string `json:"digest"`
	Profile string `json:"profile"`
}

// Settlement never includes mutable task, project or provider state.
type Settlement struct {
	OperationID string `json:"operation_id"`
	TaskID      string `json:"task_id"`
	RunID       string `json:"run_id"`
	Accepted    bool   `json:"accepted"`
	Stale       bool   `json:"stale"`
	State       string `json:"state"`
}
