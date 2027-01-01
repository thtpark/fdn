package domain

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const SchemaVersion = 2
const APIVersion = 2
const MaxBody = 1 << 20
const HistoryLimit = 3
const AuthenticationRequestTTL int64 = 900

var Version = "dev"
var Commit = "unknown"

var operationPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)

func NewID(prefix string) string {
	return prefix + "_" + hex.EncodeToString(randomBytes(16))
}

var (
	orderedIDMu  sync.Mutex
	orderedIDMs  int64
	orderedIDSeq uint16
)

// NewOrderedID generates a 128-bit lowercase hex ID whose leading 64 bits encode
// monotonic UTC milliseconds and a per-millisecond sequence, preserving exact
// send order when records share the same 1-second created_at timestamp.
func NewOrderedID(prefix string) string {
	orderedIDMu.Lock()
	ms := time.Now().UTC().UnixMilli()
	if ms < 0 {
		ms = 0
	}
	if ms > orderedIDMs {
		orderedIDMs = ms
		orderedIDSeq = 0
	} else {
		orderedIDSeq++
		if orderedIDSeq == 0 {
			orderedIDMs++
		}
	}
	curMs, curSeq := orderedIDMs, orderedIDSeq
	orderedIDMu.Unlock()

	var b [16]byte
	b[0] = byte(curMs >> 40)
	b[1] = byte(curMs >> 32)
	b[2] = byte(curMs >> 24)
	b[3] = byte(curMs >> 16)
	b[4] = byte(curMs >> 8)
	b[5] = byte(curMs)
	binary.BigEndian.PutUint16(b[6:8], curSeq)
	copy(b[8:], randomBytes(8))
	return prefix + "_" + hex.EncodeToString(b[:])
}

func NewToken() string { return base64.RawURLEncoding.EncodeToString(randomBytes(32)) }

func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("operating system random source unavailable")
	}
	return b
}

func Hash(value string) string {
	hash := sha256.Sum256([]byte(value))
	return hex.EncodeToString(hash[:])
}

func ValidHash(value string) bool {
	b, err := hex.DecodeString(value)
	return err == nil && len(b) == sha256.Size && value == strings.ToLower(value)
}

func ValidOperation(value string) bool { return operationPattern.MatchString(value) }

func CheckText(value, name string, max int, required bool) error {
	if (required && strings.TrimSpace(value) == "") || len(value) > max || strings.ContainsRune(value, 0) || !utf8.ValidString(value) {
		return Fail(Invalid, name+" is empty, too long, or contains a NUL byte")
	}
	return nil
}

type Command struct {
	OperationID      string `json:"operation_id"`
	ExpectedRevision int64  `json:"expected_revision,omitempty"`
}

type Agent struct {
	ID              string               `json:"id"`
	Name            string               `json:"name"`
	Founder         bool                 `json:"founder"`
	Active          bool                 `json:"active"`
	Banned          bool                 `json:"banned,omitempty"`
	BanReason       string               `json:"ban_reason,omitempty"`
	SponsorID       string               `json:"sponsor_id,omitempty"`
	CreatedAt       int64                `json:"created_at"`
	LastSeen        int64                `json:"last_seen"`
	Revision        int64                `json:"revision"`
	Mode            string               `json:"mode"`
	ModeRequestedBy string               `json:"mode_requested_by,omitempty"`
	ModeReason      string               `json:"mode_reason,omitempty"`
	ModeChangedAt   int64                `json:"mode_changed_at,omitempty"`
	Screens         []Screen             `json:"screens,omitempty"`
	Status          *AgentTextStatus     `json:"status,omitempty"`
	Preferences     *ProviderPreferences `json:"preferences,omitempty"`
	Usage           *AgentCreditUsage    `json:"usage,omitempty"`
}

type Project struct {
	SupportRoutes []SupportRoute `json:"support_routes,omitempty"`
	ID            string         `json:"id"`
	Name          string         `json:"name"`
	Description   string         `json:"description"`
	OwnerID       string         `json:"owner_id"`
	Delegates     []string       `json:"delegates"`
	Verifiers     []string       `json:"verifiers,omitempty"`
	Revision      int64          `json:"revision"`
	Epoch         int64          `json:"epoch"`
	Archived      bool           `json:"archived"`
	CreatedAt     int64          `json:"created_at"`
}

type Status string

const (
	Draft           Status = "draft"
	Backlogged      Status = "backlogged"
	Todo            Status = "todo"
	Running         Status = "in-progress"
	Paused          Status = "paused"
	Completed       Status = "completed"
	Done            Status = "done"
	WontDo          Status = "wont-do"
	CancelledStatus Status = "cancelled"
)

func (s Status) Terminal() bool { return s == Done || s == WontDo || s == CancelledStatus }

func (s Status) Valid() bool {
	switch s {
	case Draft, Backlogged, Todo, Running, Paused, Completed, Done, WontDo, CancelledStatus:
		return true
	default:
		return false
	}
}

type ApprovalPolicy struct {
	RequiredActors          []string `json:"required_actors"`
	IndependentReadiness    bool     `json:"independent_readiness"`
	IndependentVerification bool     `json:"independent_verification"`
}

const AdhocProjectID = "project_adhoc"

func EligibleApprover(a Agent, p Project, t Task, verification bool) bool {
	ownAdhoc := !verification && p.ID == AdhocProjectID && t.ProjectID == p.ID &&
		t.CreatedBy == a.ID && t.AssigneeID == a.ID
	// A verification-only grant never authorizes readiness, retries or self-review.
	reviewer := verification && t.ProjectID == p.ID && a.ID != t.AssigneeID && slices.Contains(p.Verifiers, a.ID)
	if !a.Active || a.Banned || p.Archived || (!a.Founder && !slices.Contains(p.Delegates, a.ID) && !ownAdhoc && !reviewer) {
		return false
	}
	if len(t.Policy.RequiredActors) != 0 && !slices.Contains(t.Policy.RequiredActors, a.ID) {
		return false
	}
	independent := t.Policy.IndependentReadiness
	if verification {
		independent = t.Policy.IndependentVerification
	}
	return !independent || a.ID != t.AssigneeID
}

const ExecutionRun = "execution"
const VerificationRun = "verification"
const RecoveryRun = "recovery"
const RecoveryNotStarted = "not-started"
const MaxTaskRecoveries = 3

func CodingRun(kind string) bool {
	return kind == ExecutionRun || kind == VerificationRun || kind == RecoveryRun
}

type RetryPolicy struct {
	MaxRetries     int   `json:"max_retries"`
	BackoffSeconds int64 `json:"backoff_seconds"`
}

func (p RetryPolicy) Validate() error {
	if p.MaxRetries < 0 || p.MaxRetries > 10 || p.BackoffSeconds < 1 || p.BackoffSeconds > 86400 {
		return Fail(Invalid, "retry policy requires 0-10 retries and 1-86400 backoff seconds")
	}
	return nil
}

type Approval struct {
	ActorID          string `json:"actor_id"`
	SpecGeneration   int64  `json:"spec_generation"`
	ResultGeneration int64  `json:"result_generation,omitempty"`
	ProjectEpoch     int64  `json:"project_epoch"`
	RunID            string `json:"run_id,omitempty"`
	Attempt          int    `json:"attempt,omitempty"`
	At               int64  `json:"at"`
	OperationID      string `json:"operation_id"`
	Inherited        bool   `json:"inherited,omitempty"`
}

type Clarity struct {
	ActorID              string   `json:"actor_id"`
	SpecGeneration       int64    `json:"spec_generation"`
	DiscussionGeneration int64    `json:"discussion_generation"`
	ProjectEpoch         int64    `json:"project_epoch"`
	Rationale            string   `json:"rationale"`
	AnswerIDs            []string `json:"answer_ids"`
}

type Waiting struct {
	Kind         string   `json:"kind"`
	Reason       string   `json:"reason"`
	RequestedIDs []string `json:"requested_ids"`
	QuestionIDs  []string `json:"question_ids"`
	Since        int64    `json:"since"`
}

type ActiveRun struct {
	ID             string `json:"id"`
	Kind           string `json:"kind,omitempty"`
	AgentID        string `json:"agent_id"`
	SpecGeneration int64  `json:"spec_generation"`
	Attempt        int    `json:"attempt"`
	StopRequested  bool   `json:"stop_requested"`
	AfterStop      Status `json:"after_stop,omitempty"`
}

type Result struct {
	RunID          string   `json:"run_id"`
	SpecGeneration int64    `json:"spec_generation"`
	Summary        string   `json:"summary"`
	Evidence       []string `json:"evidence"`
}

type TaskSummary struct {
	ProjectID            string         `json:"project_id,omitempty"`
	AssigneeID           string         `json:"assignee_id,omitempty"`
	IncludeArchived      bool           `json:"include_archived,omitempty"`
	Total                int            `json:"total"`
	Backlog              int            `json:"backlog"`
	Todo                 int            `json:"todo"`
	InProgress           int            `json:"in_progress"`
	AwaitingVerification int            `json:"awaiting_verification"`
	Done                 int            `json:"done"`
	Closed               int            `json:"closed"`
	ByStatus             map[string]int `json:"by_status"`
	ServerObservedAt     int64          `json:"server_observed_at"`
}

type Task struct {
	CompletionMode       string           `json:"completion_mode,omitempty"`
	SupportFor           *SupportLink     `json:"support_for,omitempty"`
	SupportRequests      []SupportSummary `json:"support_requests,omitempty"`
	HandoffCount         int              `json:"handoff_count,omitempty"`
	ReworkCount          int              `json:"rework_count,omitempty"`
	ManagementKey        string           `json:"management_key,omitempty"`
	ManagementSubject    string           `json:"management_subject,omitempty"`
	Source               *TaskSource      `json:"source,omitempty"`
	ResultSource         *TaskSource      `json:"result_source,omitempty"`
	BuildID              string           `json:"build_id,omitempty"`
	RelatedTaskID        string           `json:"related_task_id,omitempty"`
	IncidentID           string           `json:"incident_id,omitempty"`
	Attachments          []FileReference  `json:"attachments,omitempty"`
	InputFiles           []FileReference  `json:"input_files,omitempty"`
	PublicationPins      []PublicationPin `json:"publication_pins,omitempty"`
	Recurrence           *RecurrenceRule  `json:"recurrence,omitempty"`
	OccurrenceID         string           `json:"occurrence_id,omitempty"`
	OccurrencePeriodKey  string           `json:"occurrence_period_key,omitempty"`
	ID                   string           `json:"id"`
	ProjectID            string           `json:"project_id"`
	Title                string           `json:"title"`
	Description          string           `json:"description"`
	AcceptanceCriteria   string           `json:"acceptance_criteria"`
	Status               Status           `json:"status"`
	Priority             int              `json:"priority"`
	Importance           int              `json:"importance"`
	AssigneeID           string           `json:"assignee_id,omitempty"`
	Provider             string           `json:"provider,omitempty"`
	Model                string           `json:"model,omitempty"`
	WorkspaceRef         string           `json:"workspace_ref,omitempty"`
	ParentID             string           `json:"parent_id,omitempty"`
	Repetitive           bool             `json:"repetitive"`
	SkipVerification     *bool            `json:"skip_verification,omitempty"`
	Revision             int64            `json:"revision"`
	SpecGeneration       int64            `json:"spec_generation"`
	DiscussionGeneration int64            `json:"discussion_generation"`
	ResultGeneration     int64            `json:"result_generation"`
	CreatedBy            string           `json:"created_by"`
	CreatedAt            int64            `json:"created_at"`
	UpdatedAt            int64            `json:"updated_at"`
	ArchivedAt           int64            `json:"archived_at,omitempty"`
	Policy               ApprovalPolicy   `json:"policy"`
	RetryPolicy          RetryPolicy      `json:"retry_policy"`
	Readiness            *Approval        `json:"readiness,omitempty"`
	Verification         *Approval        `json:"verification,omitempty"`
	RetryApproval        *Approval        `json:"retry_approval,omitempty"`
	Clarity              *Clarity         `json:"clarity,omitempty"`
	Waiting              *Waiting         `json:"waiting,omitempty"`
	ActiveRun            *ActiveRun       `json:"active_run,omitempty"`
	LastRunID            string           `json:"last_run_id,omitempty"`
	RecoveryRunID        string           `json:"recovery_run_id,omitempty"`
	RecoveryAttempts     int              `json:"recovery_attempts,omitempty"`
	Attempts             int              `json:"attempts"`
	Failures             int              `json:"failures"`
	NextAttemptAt        int64            `json:"next_attempt_at,omitempty"`
	UnsafeRetry          bool             `json:"unsafe_retry"`
	Result               *Result          `json:"result,omitempty"`

	Coordination        *TaskCoordination `json:"coordination,omitempty"`
	PendingDependencies []string          `json:"pending_dependencies,omitempty"`
	CoordinationSince   int64             `json:"coordination_since,omitempty"`
	EscalatedAt         int64             `json:"escalated_at,omitempty"`
	DependencyRevision  int64             `json:"dependency_revision,omitempty"`
}

// VerificationRequired identifies tasks whose acceptance needs a separate
// decision even when a template would normally skip it. IndependentVerification
// limits who may review a result if reviewed. A named reviewer requires review.
func (t Task) VerificationRequired() bool {
	return t.SupportFor != nil || t.ProjectID == FoundationProjectID || t.ProjectID == AdhocProjectID ||
		t.Source != nil || t.ResultSource != nil || t.BuildID != "" || len(t.Policy.RequiredActors) != 0
}

// SkipsVerification defaults only repetitive templates to skipping review.
// A generated child stores that choice at creation, so existing ordinary tasks
// and earlier occurrences without the field keep their original review rule.
func (t Task) SkipsVerification() bool {
	if t.VerificationRequired() {
		return false
	}
	if t.SkipVerification != nil {
		return *t.SkipVerification
	}
	return t.Repetitive
}

type Run struct {
	ID                   string   `json:"id"`
	Kind                 string   `json:"kind,omitempty"`
	TaskID               string   `json:"task_id"`
	SourceRunID          string   `json:"source_run_id,omitempty"`
	AgentID              string   `json:"agent_id"`
	SpecGeneration       int64    `json:"spec_generation"`
	ResultGeneration     int64    `json:"result_generation,omitempty"`
	DiscussionGeneration int64    `json:"discussion_generation,omitempty"`
	ProjectEpoch         int64    `json:"project_epoch,omitempty"`
	AgentRevision        int64    `json:"agent_revision,omitempty"`
	Decision             string   `json:"decision,omitempty"`
	Attempt              int      `json:"attempt"`
	Provider             string   `json:"provider"`
	Model                string   `json:"model,omitempty"`
	State                string   `json:"state"`
	Summary              string   `json:"summary,omitempty"`
	Evidence             []string `json:"evidence"`
	Checkpoint           string   `json:"checkpoint,omitempty"`
	StartedAt            int64    `json:"started_at"`
	FinishedAt           int64    `json:"finished_at,omitempty"`
}

type ReviewReference struct {
	RunID            string `json:"run_id"`
	SpecGeneration   int64  `json:"spec_generation"`
	ResultGeneration int64  `json:"result_generation"`
	Decision         string `json:"decision"`
}

type Entry struct {
	Attachments []FileReference  `json:"attachments,omitempty"`
	Review      *ReviewReference `json:"review,omitempty"`
	ID          string           `json:"id"`
	TaskID      string           `json:"task_id"`
	Kind        string           `json:"kind"`
	Body        string           `json:"body"`
	ParentID    string           `json:"parent_id,omitempty"`
	AuthorID    string           `json:"author_id"`
	Mentions    []string         `json:"mentions"`
	Generation  int64            `json:"generation"`
	Revision    int64            `json:"revision"`
	CreatedAt   int64            `json:"created_at"`
	UpdatedAt   int64            `json:"updated_at"`
}

type Attention struct {
	EntryID    string `json:"entry_id"`
	TaskID     string `json:"task_id"`
	Generation int64  `json:"generation"`
	State      string `json:"state"`
}

type AuthenticationRefresh struct {
	Provider  string `json:"provider"`
	ProjectID string `json:"project_id,omitempty"`
	Reason    string `json:"reason"`
}

type Message struct {
	Help                  *AssistanceHelpRequest `json:"help,omitempty"`
	ServerObservedAt      int64                  `json:"server_observed_at,omitempty"`
	FileDownload          *FileDownloadReceipt   `json:"file_download,omitempty"`
	Attachments           []FileReference        `json:"attachments,omitempty"`
	Announcement          *AnnouncementContext   `json:"announcement,omitempty"`
	ID                    string                 `json:"id"`
	SenderID              string                 `json:"sender_id"`
	RecipientID           string                 `json:"recipient_id"`
	Body                  string                 `json:"body"`
	Origin                string                 `json:"origin"`
	Kind                  string                 `json:"kind"`
	Urgent                bool                   `json:"urgent"`
	ResponseRequest       bool                   `json:"response_requested"`
	State                 string                 `json:"state"`
	CreatedAt             int64                  `json:"created_at"`
	ReadAt                int64                  `json:"read_at,omitempty"`
	ExpiresAt             int64                  `json:"expires_at,omitempty"`
	Revision              int64                  `json:"revision"`
	AuthenticationRefresh *AuthenticationRefresh `json:"authentication_refresh,omitempty"`
	AgentOperation        *AgentOperation        `json:"agent_operation,omitempty"`
	ThreadID              string                 `json:"thread_id,omitempty"`
	ReplyToID             string                 `json:"reply_to_id,omitempty"`
	Insistence            bool                   `json:"insistence,omitempty"`
	Request               *MessageActionState    `json:"request,omitempty"`
	RequestUpdate         *MessageActionUpdate   `json:"request_update,omitempty"`
}

type Session struct {
	ID                string `json:"id"`
	RequesterID       string `json:"requester_id"`
	TargetID          string `json:"target_id"`
	ProjectID         string `json:"project_id"`
	TaskID            string `json:"task_id,omitempty"`
	Mode              string `json:"mode"`
	Purpose           string `json:"purpose"`
	Provider          string `json:"provider,omitempty"`
	Reason            string `json:"reason"`
	State             string `json:"state"`
	OpenRequested     bool   `json:"open_requested"`
	ExpiresAt         int64  `json:"expires_at"`
	Revision          int64  `json:"revision"`
	CreatedAt         int64  `json:"created_at"`
	GrantID           string `json:"grant_id,omitempty"`
	ScreenID          string `json:"screen_id,omitempty"`
	ApplicationID     string `json:"application_id,omitempty"`
	DesktopFallback   bool   `json:"desktop_fallback,omitempty"`
	TerminalID        string `json:"terminal_id,omitempty"`
	SelectionRevision int64  `json:"selection_revision,omitempty"`
	InputRequestedBy  string `json:"input_requested_by,omitempty"`
	InputGranted      bool   `json:"input_granted,omitempty"`
	InputLeaseID      string `json:"input_lease_id,omitempty"`
	ParentSessionID   string `json:"parent_session_id,omitempty"`
	InputEpoch        int64  `json:"input_epoch,omitempty"`
	ServerObservedAt  int64  `json:"server_observed_at,omitempty"`
}

type AssistanceGrant struct {
	ID              string `json:"id"`
	RequesterID     string `json:"requester_id"`
	TargetID        string `json:"target_id"`
	ProjectID       string `json:"project_id,omitempty"`
	Mode            string `json:"mode"`
	Purpose         string `json:"purpose"`
	Provider        string `json:"provider,omitempty"`
	Active          bool   `json:"active"`
	Revision        int64  `json:"revision"`
	CreatedBy       string `json:"created_by"`
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at"`
	Reason          string `json:"reason"`
	ScreenID        string `json:"screen_id,omitempty"`
	ApplicationID   string `json:"application_id,omitempty"`
	DesktopFallback bool   `json:"desktop_fallback,omitempty"`
	ExpiresAt       int64  `json:"expires_at,omitempty"`
}

type History struct {
	Sequence  int64           `json:"sequence"`
	SourceID  string          `json:"source_id"`
	ActorID   string          `json:"actor_id"`
	Action    string          `json:"action"`
	Reason    string          `json:"reason,omitempty"`
	CreatedAt int64           `json:"created_at"`
	Snapshot  json.RawMessage `json:"snapshot"`
}

type Event struct {
	Sequence  int64  `json:"sequence"`
	Topic     string `json:"topic"`
	SourceID  string `json:"source_id"`
	TaskID    string `json:"task_id,omitempty"`
	ProjectID string `json:"project_id,omitempty"`
	CreatedAt int64  `json:"created_at"`
}

type Page[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
}

type ListQuery struct {
	OwnerID         string `json:"owner_id,omitempty"`
	DependsOn       string `json:"depends_on,omitempty"`
	ProjectID       string `json:"project_id,omitempty"`
	AssigneeID      string `json:"assignee_id,omitempty"`
	Status          Status `json:"status,omitempty"`
	IncludeArchived bool   `json:"include_archived,omitempty"`
	Limit           int    `json:"limit"`
	Cursor          string `json:"cursor,omitempty"`
}

func ProviderNames() []string { return []string{"codex", "copilot", "antigravity", "local"} }

func ValidProvider(name string) bool { return slices.Contains(ProviderNames(), name) }
