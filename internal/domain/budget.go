package domain

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

const (
	BudgetPeriodDaily   = "daily"
	BudgetPeriodWeekly  = "weekly"
	BudgetPeriodMonthly = "monthly"

	BudgetTimezoneUTC = "UTC"

	ReservationStatusActive    = "active"
	ReservationStatusUncertain = "uncertain"
	ReservationStatusSettled   = "settled"
	ReservationStatusReleased  = "released"

	ExceptionStatusActive   = "active"
	ExceptionStatusConsumed = "consumed"
	ExceptionStatusRevoked  = "revoked"

	BudgetAuditBudgetSet            = "budget-set"
	BudgetAuditBudgetSetDenied      = "budget-set-denied"
	BudgetAuditExceptionGranted     = "exception-granted"
	BudgetAuditExceptionDenied      = "exception-denied"
	BudgetAuditExceptionRevoked     = "exception-revoked"
	BudgetAuditExceptionRejected    = "exception-rejected"
	BudgetAuditExceptionConsumed    = "exception-consumed"
	BudgetAuditReservationCreated   = "reservation-created"
	BudgetAuditReservationBlocked   = "reservation-blocked"
	BudgetAuditReservationUncertain = "reservation-uncertain"
	BudgetAuditReservationReleased  = "reservation-released"
	BudgetAuditUsageSettled         = "usage-settled"
)

var BudgetPeriods = []string{BudgetPeriodDaily, BudgetPeriodWeekly, BudgetPeriodMonthly}

// AuthoritativeCreditSource reports whether a usage event's credit amount is
// authoritative for budget settlement (provider-reported billing or local
// zero-credit execution). Display estimates are not authoritative and must not
// release reserved bounds or prevent later exact settlement.
func AuthoritativeCreditSource(creditSource, provider string) bool {
	if creditSource == CreditSourceProvider {
		return true
	}
	return creditSource == CreditSourceLocal && provider == "local"
}

type AgentCreditBudget struct {
	AgentID             string `json:"agent_id"`
	Revision            int64  `json:"revision"`
	DailyMicroCredits   *int64 `json:"daily_micro_credits,omitempty"`
	WeeklyMicroCredits  *int64 `json:"weekly_micro_credits,omitempty"`
	MonthlyMicroCredits *int64 `json:"monthly_micro_credits,omitempty"`
	DailyCredits        string `json:"daily_credits,omitempty"`
	WeeklyCredits       string `json:"weekly_credits,omitempty"`
	MonthlyCredits      string `json:"monthly_credits,omitempty"`
	UpdatedAt           int64  `json:"updated_at,omitempty"`
	UpdatedBy           string `json:"updated_by,omitempty"`
	Reason              string `json:"reason,omitempty"`
}

func (b *AgentCreditBudget) Normalize() {
	if b.DailyMicroCredits != nil {
		b.DailyCredits = FormatMicroCredits(*b.DailyMicroCredits)
	} else {
		b.DailyCredits = ""
	}
	if b.WeeklyMicroCredits != nil {
		b.WeeklyCredits = FormatMicroCredits(*b.WeeklyMicroCredits)
	} else {
		b.WeeklyCredits = ""
	}
	if b.MonthlyMicroCredits != nil {
		b.MonthlyCredits = FormatMicroCredits(*b.MonthlyMicroCredits)
	} else {
		b.MonthlyCredits = ""
	}
}

func (b AgentCreditBudget) HasActiveCap() bool {
	return b.DailyMicroCredits != nil || b.WeeklyMicroCredits != nil || b.MonthlyMicroCredits != nil
}

func (b AgentCreditBudget) LimitForPeriod(period string) *int64 {
	switch period {
	case BudgetPeriodDaily:
		return CloneInt64Ptr(b.DailyMicroCredits)
	case BudgetPeriodWeekly:
		return CloneInt64Ptr(b.WeeklyMicroCredits)
	case BudgetPeriodMonthly:
		return CloneInt64Ptr(b.MonthlyMicroCredits)
	default:
		return nil
	}
}

type PeriodCreditBalance struct {
	Period                string                `json:"period"`
	PeriodKey             string                `json:"period_key"`
	WindowStartAt         int64                 `json:"window_start_at"`
	ResetAt               int64                 `json:"reset_at"`
	LimitMicroCredits     *int64                `json:"limit_micro_credits,omitempty"`
	LimitCredits          string                `json:"limit_credits,omitempty"`
	UsedMicroCredits      int64                 `json:"used_micro_credits"`
	UsedCredits           string                `json:"used_credits"`
	ReservedMicroCredits  int64                 `json:"reserved_micro_credits"`
	ReservedCredits       string                `json:"reserved_credits"`
	CommittedMicroCredits int64                 `json:"committed_micro_credits"`
	CommittedCredits      string                `json:"committed_credits"`
	RemainingMicroCredits *int64                `json:"remaining_micro_credits,omitempty"`
	RemainingCredits      string                `json:"remaining_credits,omitempty"`
	OverageMicroCredits   int64                 `json:"overage_micro_credits,omitempty"`
	OverageCredits        string                `json:"overage_credits,omitempty"`
	ByProvider            []ProviderCreditUsage `json:"by_provider"`
}

func (p *PeriodCreditBalance) Normalize() {
	p.UsedCredits = FormatMicroCredits(p.UsedMicroCredits)
	p.ReservedCredits = FormatMicroCredits(p.ReservedMicroCredits)
	committed, ok := SafeAddInt64(p.UsedMicroCredits, p.ReservedMicroCredits)
	if !ok {
		committed = math.MaxInt64
	}
	p.CommittedMicroCredits = committed
	p.CommittedCredits = FormatMicroCredits(p.CommittedMicroCredits)
	if p.LimitMicroCredits != nil {
		limit := *p.LimitMicroCredits
		p.LimitCredits = FormatMicroCredits(limit)
		if p.CommittedMicroCredits <= limit {
			rem := limit - p.CommittedMicroCredits
			p.RemainingMicroCredits = &rem
			p.RemainingCredits = FormatMicroCredits(rem)
			p.OverageMicroCredits = 0
			p.OverageCredits = ""
		} else {
			zero := int64(0)
			p.RemainingMicroCredits = &zero
			p.RemainingCredits = "0"
			p.OverageMicroCredits = p.CommittedMicroCredits - limit
			p.OverageCredits = FormatMicroCredits(p.OverageMicroCredits)
		}
	} else {
		p.LimitCredits = ""
		p.RemainingMicroCredits = nil
		p.RemainingCredits = ""
		p.OverageMicroCredits = 0
		p.OverageCredits = ""
	}
	if p.ByProvider == nil {
		p.ByProvider = []ProviderCreditUsage{}
	}
}

type CreditReservation struct {
	ID                         string   `json:"id"`
	AgentID                    string   `json:"agent_id"`
	InvocationID               string   `json:"invocation_id"`
	OperationScope             string   `json:"operation_scope"`
	TaskID                     string   `json:"task_id,omitempty"`
	RunID                      string   `json:"run_id,omitempty"`
	Phase                      string   `json:"phase"`
	Provider                   string   `json:"provider"`
	Model                      string   `json:"model,omitempty"`
	Status                     string   `json:"status"`
	Bounded                    bool     `json:"bounded"`
	ReservedMicroCredits       int64    `json:"reserved_micro_credits"`
	ReservedCredits            string   `json:"reserved_credits"`
	SettledMicroCredits        int64    `json:"settled_micro_credits,omitempty"`
	SettledCredits             string   `json:"settled_credits,omitempty"`
	UsageEventID               string   `json:"usage_event_id,omitempty"`
	ExceptionID                string   `json:"exception_id,omitempty"`
	ExceptionPeriods           []string `json:"exception_periods,omitempty"`
	ExceptionExtraMicroCredits int64    `json:"exception_extra_micro_credits,omitempty"`
	Reason                     string   `json:"reason,omitempty"`
	ReservedAt                 int64    `json:"reserved_at"`
	UpdatedAt                  int64    `json:"updated_at"`
}

func (r *CreditReservation) Normalize() {
	r.ReservedCredits = FormatMicroCredits(r.ReservedMicroCredits)
	if r.Status == ReservationStatusSettled {
		r.SettledCredits = FormatMicroCredits(r.SettledMicroCredits)
	} else {
		r.SettledCredits = ""
	}
}

type CreditBudgetException struct {
	ID                string   `json:"id"`
	AgentID           string   `json:"agent_id"`
	OperationScope    string   `json:"operation_scope"`
	AffectedPeriods   []string `json:"affected_periods"`
	ExtraMicroCredits int64    `json:"extra_micro_credits"`
	ExtraCredits      string   `json:"extra_credits"`
	Reason            string   `json:"reason"`
	Status            string   `json:"status"`
	GrantedBy         string   `json:"granted_by"`
	GrantedAt         int64    `json:"granted_at"`
	ExpiresAt         int64    `json:"expires_at"`
	ConsumedAt        int64    `json:"consumed_at,omitempty"`
	ReservationID     string   `json:"reservation_id,omitempty"`
	InvocationID      string   `json:"invocation_id,omitempty"`
	RevokedBy         string   `json:"revoked_by,omitempty"`
	RevokedAt         int64    `json:"revoked_at,omitempty"`
	RevokeReason      string   `json:"revoke_reason,omitempty"`
}

func (e *CreditBudgetException) Normalize() {
	e.ExtraCredits = FormatMicroCredits(e.ExtraMicroCredits)
	if e.AffectedPeriods == nil {
		e.AffectedPeriods = []string{}
	}
}

type AgentCreditBudgetStatus struct {
	AgentID            string                  `json:"agent_id"`
	ObservedAt         int64                   `json:"observed_at"`
	Timezone           string                  `json:"timezone"`
	Budget             AgentCreditBudget       `json:"budget"`
	HasActiveCap       bool                    `json:"has_active_cap"`
	Periods            []PeriodCreditBalance   `json:"periods"`
	ActiveReservations []CreditReservation     `json:"active_reservations"`
	ActiveExceptions   []CreditBudgetException `json:"active_exceptions"`
}

type CreditBudgetSetRequest struct {
	Command
	DailyMicroCredits   *int64 `json:"daily_micro_credits,omitempty"`
	WeeklyMicroCredits  *int64 `json:"weekly_micro_credits,omitempty"`
	MonthlyMicroCredits *int64 `json:"monthly_micro_credits,omitempty"`
	Reason              string `json:"reason"`
}

type CreditReservationRequest struct {
	Command
	InvocationID    string `json:"invocation_id"`
	OperationScope  string `json:"operation_scope"`
	TaskID          string `json:"task_id,omitempty"`
	RunID           string `json:"run_id,omitempty"`
	Phase           string `json:"phase"`
	Provider        string `json:"provider"`
	Model           string `json:"model,omitempty"`
	Bounded         bool   `json:"bounded"`
	MaxMicroCredits *int64 `json:"max_micro_credits,omitempty"`
	ExceptionID     string `json:"exception_id,omitempty"`
	Reason          string `json:"reason,omitempty"`
}

type CreditReservationOutcome struct {
	Reservation CreditReservation       `json:"reservation"`
	Budget      AgentCreditBudgetStatus `json:"budget"`
}

type CreditReservationUpdateRequest struct {
	Command
	ReservationID string `json:"reservation_id"`
	InvocationID  string `json:"invocation_id,omitempty"`
	Status        string `json:"status"`
	Reason        string `json:"reason"`
}

type CreditBudgetExceptionRequest struct {
	Command
	OperationScope    string   `json:"operation_scope"`
	AffectedPeriods   []string `json:"affected_periods"`
	ExtraMicroCredits int64    `json:"extra_micro_credits"`
	Reason            string   `json:"reason"`
	ExpiresAt         int64    `json:"expires_at"`
}

type CreditBudgetExceptionRevokeRequest struct {
	Command
	ExceptionID string `json:"exception_id"`
	Reason      string `json:"reason"`
}

type CreditBudgetAuditEvent struct {
	ID                    string   `json:"id"`
	Sequence              int64    `json:"sequence"`
	AgentID               string   `json:"agent_id"`
	ActorID               string   `json:"actor_id"`
	EventType             string   `json:"event_type"`
	OperationScope        string   `json:"operation_scope,omitempty"`
	InvocationID          string   `json:"invocation_id,omitempty"`
	ReservationID         string   `json:"reservation_id,omitempty"`
	ExceptionID           string   `json:"exception_id,omitempty"`
	Provider              string   `json:"provider,omitempty"`
	Periods               []string `json:"periods,omitempty"`
	BlockingPeriod        string   `json:"blocking_period,omitempty"`
	BlockingPeriods       []string `json:"blocking_periods,omitempty"`
	RequestedMicroCredits *int64   `json:"requested_micro_credits,omitempty"`
	RequestedCredits      string   `json:"requested_credits,omitempty"`
	ReservedMicroCredits  *int64   `json:"reserved_micro_credits,omitempty"`
	ReservedCredits       string   `json:"reserved_credits,omitempty"`
	ActualMicroCredits    *int64   `json:"actual_micro_credits,omitempty"`
	ActualCredits         string   `json:"actual_credits,omitempty"`
	RemainingMicroCredits *int64   `json:"remaining_micro_credits,omitempty"`
	RemainingCredits      string   `json:"remaining_credits,omitempty"`
	ExtraMicroCredits     *int64   `json:"extra_micro_credits,omitempty"`
	ExtraCredits          string   `json:"extra_credits,omitempty"`
	DailyMicroCredits     *int64   `json:"daily_micro_credits,omitempty"`
	WeeklyMicroCredits    *int64   `json:"weekly_micro_credits,omitempty"`
	MonthlyMicroCredits   *int64   `json:"monthly_micro_credits,omitempty"`
	ExpiresAt             int64    `json:"expires_at,omitempty"`
	Reason                string   `json:"reason,omitempty"`
	CreatedAt             int64    `json:"created_at"`
}

func (e *CreditBudgetAuditEvent) Normalize() {
	if e.RequestedMicroCredits != nil {
		e.RequestedCredits = FormatMicroCredits(*e.RequestedMicroCredits)
	}
	if e.ReservedMicroCredits != nil {
		e.ReservedCredits = FormatMicroCredits(*e.ReservedMicroCredits)
	}
	if e.ActualMicroCredits != nil {
		e.ActualCredits = FormatMicroCredits(*e.ActualMicroCredits)
	}
	if e.RemainingMicroCredits != nil {
		e.RemainingCredits = FormatMicroCredits(*e.RemainingMicroCredits)
	}
	if e.ExtraMicroCredits != nil {
		e.ExtraCredits = FormatMicroCredits(*e.ExtraMicroCredits)
	}
}

func CloneInt64Ptr(v *int64) *int64 {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}

func Int64Ptr(v int64) *int64 {
	return &v
}

func SafeAddInt64(a, b int64) (int64, bool) {
	if (b > 0 && a > math.MaxInt64-b) || (b < 0 && a < math.MinInt64-b) {
		return 0, false
	}
	return a + b, true
}

func ValidBudgetPeriod(period string) bool {
	return slices.Contains(BudgetPeriods, period)
}

// BudgetPeriodWindow returns the half-open UTC calendar interval [windowStart, resetAt)
// containing nowUnix for daily, ISO-8601 Monday-start weekly, and calendar monthly periods.
func BudgetPeriodWindow(period string, nowUnix int64) (periodKey string, windowStart, resetAt int64, err error) {
	if nowUnix <= 0 || nowUnix > maxHealthTimestamp {
		return "", 0, 0, Fail(Invalid, "budget timestamp is out of bounds")
	}
	t := time.Unix(nowUnix, 0).UTC()
	switch period {
	case BudgetPeriodDaily:
		start := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
		end := start.AddDate(0, 0, 1)
		return start.Format("2006-01-02"), start.Unix(), end.Unix(), nil
	case BudgetPeriodWeekly:
		dayStart := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
		offset := (int(dayStart.Weekday()) + 6) % 7 // Monday = 0, ..., Sunday = 6
		start := dayStart.AddDate(0, 0, -offset)
		end := start.AddDate(0, 0, 7)
		isoYear, isoWeek := start.ISOWeek()
		return fmt.Sprintf("%04d-W%02d", isoYear, isoWeek), start.Unix(), end.Unix(), nil
	case BudgetPeriodMonthly:
		start := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
		end := start.AddDate(0, 1, 0)
		return start.Format("2006-01"), start.Unix(), end.Unix(), nil
	default:
		return "", 0, 0, Fail(Invalid, "unsupported credit budget period")
	}
}

func ValidBudgetScope(scope string) bool {
	if len(scope) < 1 || len(scope) > 256 {
		return false
	}
	for _, r := range scope {
		if r <= 0x20 || r >= 0x7f {
			return false
		}
	}
	return true
}

func NormalizeBudgetPeriods(periods []string) ([]string, error) {
	if len(periods) == 0 || len(periods) > len(BudgetPeriods) {
		return nil, Fail(Invalid, "affected_periods must contain one to three distinct budget periods")
	}
	seen := make(map[string]bool, len(periods))
	for _, p := range periods {
		if !ValidBudgetPeriod(p) {
			return nil, Fail(Invalid, "affected_periods must contain only daily, weekly, or monthly")
		}
		if seen[p] {
			return nil, Fail(Invalid, "affected_periods cannot contain duplicate periods")
		}
		seen[p] = true
	}
	ordered := make([]string, 0, len(periods))
	for _, p := range BudgetPeriods {
		if seen[p] {
			ordered = append(ordered, p)
		}
	}
	return ordered, nil
}

func ValidBudgetAuditEventType(eventType string) bool {
	return slices.Contains([]string{
		BudgetAuditBudgetSet, BudgetAuditBudgetSetDenied,
		BudgetAuditExceptionGranted, BudgetAuditExceptionDenied,
		BudgetAuditExceptionRevoked, BudgetAuditExceptionRejected, BudgetAuditExceptionConsumed,
		BudgetAuditReservationCreated, BudgetAuditReservationBlocked,
		BudgetAuditReservationUncertain, BudgetAuditReservationReleased,
		BudgetAuditUsageSettled,
	}, eventType)
}

func validateBudgetLimit(name string, limit *int64) error {
	if limit == nil {
		return nil
	}
	if *limit < 0 || *limit > MaxUsageMicroCredits {
		return Fail(Invalid, fmt.Sprintf("%s must be between 0 and %d micro-credits", name, MaxUsageMicroCredits))
	}
	return nil
}

func ValidateCreditBudgetSet(req CreditBudgetSetRequest) error {
	if !ValidOperation(req.OperationID) || req.ExpectedRevision < 0 {
		return Fail(Invalid, "credit budget update requires a valid operation_id and non-negative expected_revision")
	}
	if err := validateBudgetLimit("daily_micro_credits", req.DailyMicroCredits); err != nil {
		return err
	}
	if err := validateBudgetLimit("weekly_micro_credits", req.WeeklyMicroCredits); err != nil {
		return err
	}
	if err := validateBudgetLimit("monthly_micro_credits", req.MonthlyMicroCredits); err != nil {
		return err
	}
	return CheckText(req.Reason, "credit budget reason", 8192, true)
}

func ValidateCreditReservationRequest(req CreditReservationRequest) error {
	if !ValidOperation(req.OperationID) || !ValidOperation(req.InvocationID) {
		return Fail(Invalid, "credit reservation requires valid operation_id and invocation_id")
	}
	if !ValidBudgetScope(req.OperationScope) {
		return Fail(Invalid, "credit reservation requires a valid bounded operation_scope")
	}
	if req.TaskID != "" && !ValidOperation(req.TaskID) {
		return Fail(Invalid, "credit reservation task_id is invalid")
	}
	if req.RunID != "" && !ValidOperation(req.RunID) {
		return Fail(Invalid, "credit reservation run_id is invalid")
	}
	if !ValidUsagePhase(req.Phase) {
		return Fail(Invalid, "credit reservation requires a supported invocation phase")
	}
	if !ValidUsageProvider(req.Provider) {
		return Fail(Invalid, "credit reservation requires a supported provider")
	}
	if req.Model != "" && !ValidModelID(req.Model) {
		return Fail(Invalid, "credit reservation model must be a safe model identifier")
	}
	if req.ExceptionID != "" && !ValidOperation(req.ExceptionID) {
		return Fail(Invalid, "credit reservation exception_id is invalid")
	}
	if err := CheckText(req.Reason, "credit reservation reason", 1024, false); err != nil {
		return err
	}
	if req.MaxMicroCredits != nil {
		if *req.MaxMicroCredits < 0 || *req.MaxMicroCredits > MaxUsageMicroCredits {
			return Fail(Invalid, "credit reservation max_micro_credits is out of bounds")
		}
	}
	if req.Provider == "local" {
		if req.MaxMicroCredits != nil && *req.MaxMicroCredits != 0 {
			return Fail(Invalid, "local provider reservation must have 0 max_micro_credits")
		}
		return nil
	}
	if req.Bounded {
		if req.MaxMicroCredits == nil || *req.MaxMicroCredits <= 0 {
			return Fail(Invalid, "bounded billable credit reservation requires positive max_micro_credits")
		}
	} else if req.MaxMicroCredits != nil && *req.MaxMicroCredits != 0 {
		return Fail(Invalid, "unbounded credit reservation cannot specify a nonzero max_micro_credits")
	}
	return nil
}

func ValidateCreditReservationUpdate(req CreditReservationUpdateRequest) error {
	if !ValidOperation(req.OperationID) || !ValidOperation(req.ReservationID) {
		return Fail(Invalid, "credit reservation update requires valid operation_id and reservation_id")
	}
	if req.InvocationID != "" && !ValidOperation(req.InvocationID) {
		return Fail(Invalid, "credit reservation update invocation_id is invalid")
	}
	if req.Status != ReservationStatusUncertain && req.Status != ReservationStatusReleased {
		return Fail(Invalid, "credit reservation status update must be uncertain or released")
	}
	return CheckText(req.Reason, "credit reservation update reason", 1024, true)
}

func ValidateCreditBudgetExceptionRequest(req CreditBudgetExceptionRequest, nowUnix int64) error {
	if !ValidOperation(req.OperationID) {
		return Fail(Invalid, "credit budget exception requires a valid operation_id")
	}
	if !ValidBudgetScope(req.OperationScope) {
		return Fail(Invalid, "credit budget exception requires a valid operation_scope")
	}
	if _, err := NormalizeBudgetPeriods(req.AffectedPeriods); err != nil {
		return err
	}
	if req.ExtraMicroCredits <= 0 || req.ExtraMicroCredits > MaxUsageMicroCredits {
		return Fail(Invalid, "credit budget exception requires positive bounded extra_micro_credits")
	}
	if err := CheckText(req.Reason, "credit budget exception reason", 8192, true); err != nil {
		return err
	}
	if req.ExpiresAt <= 0 || req.ExpiresAt > maxHealthTimestamp {
		return Fail(Invalid, "credit budget exception expires_at is out of bounds")
	}
	if nowUnix > 0 && req.ExpiresAt <= nowUnix {
		return Fail(Invalid, "credit budget exception expires_at must be in the future")
	}
	return nil
}

func ValidateCreditBudgetExceptionRevoke(req CreditBudgetExceptionRevokeRequest) error {
	if !ValidOperation(req.OperationID) || !ValidOperation(req.ExceptionID) {
		return Fail(Invalid, "credit budget exception revoke requires valid operation_id and exception_id")
	}
	return CheckText(req.Reason, "credit budget exception revoke reason", 8192, true)
}

func FormatBudgetPeriodList(periods []string) string {
	return strings.Join(periods, ",")
}
