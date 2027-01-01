package domain

type AgentRequest struct {
	Command
	Name string `json:"name,omitempty"`
}

type ModeRequest struct {
	Command
	Mode   string `json:"mode"`
	Reason string `json:"reason"`
}

type AssistanceGrantRequest struct {
	Command
	RequesterID     string `json:"requester_id"`
	TargetID        string `json:"target_id"`
	ProjectID       string `json:"project_id,omitempty"`
	Mode            string `json:"mode"`
	Purpose         string `json:"purpose"`
	Provider        string `json:"provider,omitempty"`
	Reason          string `json:"reason"`
	ScreenID        string `json:"screen_id,omitempty"`
	ApplicationID   string `json:"application_id,omitempty"`
	DesktopFallback bool   `json:"desktop_fallback,omitempty"`
	DurationSeconds int64  `json:"duration_seconds,omitempty"`
}

type AssistanceRevoke struct {
	Command
	Reason string `json:"reason"`
}

type ProjectRequest struct {
	Command
	Name        string `json:"name"`
	Description string `json:"description"`
}

type ProjectChange struct {
	SupportRoutes *[]SupportRoute `json:"support_routes,omitempty"`
	Command
	Name        *string `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
	Archived    *bool   `json:"archived,omitempty"`
	Reason      string  `json:"reason"`
}

type GrantRequest struct {
	Command
	AgentID          string `json:"agent_id"`
	Revoke           bool   `json:"revoke"`
	VerificationOnly bool   `json:"verification_only,omitempty"`
}

type TaskRequest struct {
	CompletionMode     string   `json:"completion_mode,omitempty"`
	ManagementEvidence []string `json:"management_evidence,omitempty"`
	ManagementKey      string   `json:"management_key,omitempty"`
	ManagementSubject  string   `json:"management_subject,omitempty"`
	Command
	Source                *TaskSource     `json:"source,omitempty"`
	AttachmentIDs         []string        `json:"attachment_ids,omitempty"`
	InputFileIDs          []string        `json:"input_file_ids,omitempty"`
	PublicationVersionIDs []string        `json:"publication_version_ids,omitempty"`
	Recurrence            *RecurrenceRule `json:"recurrence,omitempty"`
	ProjectID             string          `json:"project_id"`
	Title                 string          `json:"title"`
	Description           string          `json:"description"`
	AcceptanceCriteria    string          `json:"acceptance_criteria"`
	Provider              string          `json:"provider,omitempty"`
	Model                 string          `json:"model,omitempty"`
	ParentID              string          `json:"parent_id,omitempty"`
	RelatedTaskID         string          `json:"related_task_id,omitempty"`
	Repetitive            bool            `json:"repetitive"`
	SkipVerification      *bool           `json:"skip_verification,omitempty"`
	Priority              int             `json:"priority"`
	Importance            int             `json:"importance"`

	Coordination *TaskCoordination `json:"coordination,omitempty"`
}

type TaskChange struct {
	SupportRequest *SupportRequest `json:"support_request,omitempty"`
	SupportTaskID  string          `json:"support_task_id,omitempty"`
	CompletionMode string          `json:"completion_mode,omitempty"`
	Command
	Source                *TaskSource             `json:"source,omitempty"`
	AttachmentIDs         *[]string               `json:"attachment_ids,omitempty"`
	InputFileIDs          *[]string               `json:"input_file_ids,omitempty"`
	PublicationVersionIDs *[]string               `json:"publication_version_ids,omitempty"`
	Recurrence            *RecurrenceRule         `json:"recurrence,omitempty"`
	Reconcile             *RecurrenceReconcile    `json:"reconcile,omitempty"`
	Kind                  string                  `json:"kind"`
	Reason                string                  `json:"reason"`
	Title                 *string                 `json:"title,omitempty"`
	Description           *string                 `json:"description,omitempty"`
	AcceptanceCriteria    *string                 `json:"acceptance_criteria,omitempty"`
	Priority              *int                    `json:"priority,omitempty"`
	Importance            *int                    `json:"importance,omitempty"`
	Status                Status                  `json:"status,omitempty"`
	AgentID               string                  `json:"agent_id,omitempty"`
	Provider              string                  `json:"provider,omitempty"`
	Model                 string                  `json:"model,omitempty"`
	Catalog               *ProviderCatalogBinding `json:"catalog,omitempty"`
	WorkspaceRef          string                  `json:"workspace_ref,omitempty"`
	Policy                *ApprovalPolicy         `json:"policy,omitempty"`
	SkipVerification      *bool                   `json:"skip_verification,omitempty"`
	RetryPolicy           *RetryPolicy            `json:"retry_policy,omitempty"`
	SpecGeneration        int64                   `json:"spec_generation,omitempty"`
	ResultGeneration      int64                   `json:"result_generation,omitempty"`
	ProjectEpoch          int64                   `json:"project_epoch,omitempty"`
	EffectsInspected      bool                    `json:"external_effects_inspected,omitempty"`
	Decision              string                  `json:"decision,omitempty"`
	RunID                 string                  `json:"run_id,omitempty"`
	Attempt               int                     `json:"attempt,omitempty"`
	HistorySequence       int64                   `json:"history_sequence,omitempty"`
	AnswerIDs             []string                `json:"answer_ids,omitempty"`
	Waiting               *Waiting                `json:"waiting,omitempty"`
	StoppedAcknowledged   bool                    `json:"stopped_acknowledged,omitempty"`

	Coordination *TaskCoordination `json:"coordination,omitempty"`
}

type EntryRequest struct {
	Command
	AttachmentIDs *[]string `json:"attachment_ids,omitempty"`
	Kind          string    `json:"kind"`
	Body          string    `json:"body"`
	ParentID      string    `json:"parent_id,omitempty"`
	Informational bool      `json:"informational,omitempty"`
}

type AttentionRequest struct {
	Command
	Generation int64  `json:"generation"`
	State      string `json:"state"`
}

type AuthenticationRefreshRequest struct {
	Command
	Provider  string `json:"provider"`
	ProjectID string `json:"project_id,omitempty"`
	Reason    string `json:"reason"`
}

type MessageRequest struct {
	Command
	Help            *AssistanceHelpRequest `json:"help,omitempty"`
	AttachmentIDs   []string               `json:"attachment_ids,omitempty"`
	RecipientID     string                 `json:"recipient_id"`
	Body            string                 `json:"body"`
	Origin          string                 `json:"origin"`
	Kind            string                 `json:"kind"`
	Urgent          bool                   `json:"urgent"`
	ResponseRequest bool                   `json:"response_requested"`
	ExpiresAt       int64                  `json:"expires_at,omitempty"`
	ReplyToID       string                 `json:"reply_to_id,omitempty"`
	Insistence      bool                   `json:"insistence,omitempty"`
	Request         *MessageAction         `json:"request,omitempty"`
}

type MessageReceipt struct {
	Command
	State string `json:"state"`
}

type MessageReadRequest struct {
	Command
}

type SessionRequest struct {
	Command
	HelpMessageID     string `json:"help_message_id,omitempty"`
	TargetID          string `json:"target_id"`
	ProjectID         string `json:"project_id"`
	TaskID            string `json:"task_id,omitempty"`
	Mode              string `json:"mode"`
	Purpose           string `json:"purpose"`
	Provider          string `json:"provider,omitempty"`
	Reason            string `json:"reason"`
	ExpiresAt         int64  `json:"expires_at"`
	GrantID           string `json:"grant_id,omitempty"`
	ScreenID          string `json:"screen_id,omitempty"`
	ApplicationID     string `json:"application_id,omitempty"`
	DesktopFallback   bool   `json:"desktop_fallback,omitempty"`
	LifetimeSeconds   int64  `json:"lifetime_seconds,omitempty"`
	TerminalID        string `json:"terminal_id,omitempty"`
	SelectionRevision int64  `json:"selection_revision,omitempty"`
}

type SessionChange struct {
	Command
	Action string `json:"action"`
}

type ClaimRequest struct {
	CompletionMode string `json:"completion_mode,omitempty"`
	Command
	Kind             string `json:"kind,omitempty"`
	SourceRunID      string `json:"source_run_id,omitempty"`
	SpecGeneration   int64  `json:"spec_generation"`
	ResultGeneration int64  `json:"result_generation,omitempty"`
	ProjectEpoch     int64  `json:"project_epoch,omitempty"`
	TokenHash        string `json:"token_hash"`
	Provider         string `json:"provider"`
	Model            string `json:"model,omitempty"`
}

type ReportRequest struct {
	SupportRequest *SupportRequest `json:"support_request,omitempty"`
	Command
	RunID            string   `json:"run_id"`
	Token            string   `json:"token"`
	SpecGeneration   int64    `json:"spec_generation"`
	ResultGeneration int64    `json:"result_generation,omitempty"`
	Decision         string   `json:"decision,omitempty"`
	ApproveRework    bool     `json:"approve_rework,omitempty"`
	Outcome          string   `json:"outcome"`
	Summary          string   `json:"summary"`
	Evidence         []string `json:"evidence"`
	Checkpoint       string   `json:"checkpoint,omitempty"`
	SafeToRetry      bool     `json:"safe_to_retry"`
	Waiting          *Waiting `json:"waiting,omitempty"`
}

type ReportOutcome struct {
	Accepted bool `json:"accepted"`
	Stale    bool `json:"stale"`
	Task     Task `json:"task"`
	Run      Run  `json:"run"`
}
