package domain

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	MicroCreditsPerCredit int64 = 1_000_000
	MaxUsageInvocations   int64 = 10_000
	MaxUsageTokens        int64 = 1_000_000_000_000
	MaxUsageMicroCredits  int64 = 1_000_000_000_000_000
	MaxUsageDurationMS    int64 = 30 * 86_400 * 1_000
	MaxUsageNanoAIU       int64 = 1_000_000_000_000_000_000
)

const (
	CreditSourceProvider  = "provider"
	CreditSourceEstimated = "estimated"
	CreditSourceLocal     = "local"

	TokenSourceProvider  = "provider"
	TokenSourceEstimated = "estimated"
	TokenSourceNone      = "none"
)

type CreditUsageTotals struct {
	MicroCredits         int64  `json:"micro_credits"`
	Credits              string `json:"credits"`
	Invocations          int64  `json:"invocations"`
	InputTokens          int64  `json:"input_tokens"`
	CachedInputTokens    int64  `json:"cached_input_tokens"`
	CacheWriteTokens     int64  `json:"cache_write_tokens"`
	OutputTokens         int64  `json:"output_tokens"`
	ReasoningTokens      int64  `json:"reasoning_tokens"`
	TotalTokens          int64  `json:"total_tokens"`
	PremiumRequestsMicro int64  `json:"premium_requests_micro,omitempty"`
	NanoAIU              int64  `json:"nano_aiu,omitempty"`
	DurationMS           int64  `json:"duration_ms,omitempty"`
}

func (t *CreditUsageTotals) Normalize() {
	if t.TotalTokens == 0 && (t.InputTokens > 0 || t.CacheWriteTokens > 0 || t.OutputTokens > 0) {
		t.TotalTokens = t.InputTokens + t.CacheWriteTokens + t.OutputTokens
	}
	t.Credits = FormatMicroCredits(t.MicroCredits)
}

func (t *CreditUsageTotals) Add(other CreditUsageTotals) {
	t.MicroCredits += other.MicroCredits
	t.Invocations += other.Invocations
	t.InputTokens += other.InputTokens
	t.CachedInputTokens += other.CachedInputTokens
	t.CacheWriteTokens += other.CacheWriteTokens
	t.OutputTokens += other.OutputTokens
	t.ReasoningTokens += other.ReasoningTokens
	t.TotalTokens += other.TotalTokens
	t.PremiumRequestsMicro += other.PremiumRequestsMicro
	t.NanoAIU += other.NanoAIU
	t.DurationMS += other.DurationMS
	t.Credits = FormatMicroCredits(t.MicroCredits)
}

type ProviderCreditUsage struct {
	Provider string            `json:"provider"`
	Totals   CreditUsageTotals `json:"totals"`
}

type AgentCreditUsage struct {
	AgentID     string                `json:"agent_id"`
	Revision    int64                 `json:"revision"`
	Totals      CreditUsageTotals     `json:"totals"`
	ByProvider  []ProviderCreditUsage `json:"by_provider"`
	LastUsedAt  int64                 `json:"last_used_at,omitempty"`
	ResetAt     int64                 `json:"reset_at,omitempty"`
	ResetBy     string                `json:"reset_by,omitempty"`
	ResetReason string                `json:"reset_reason,omitempty"`
	UpdatedAt   int64                 `json:"updated_at,omitempty"`
}

type UsageEvent struct {
	ID                   string `json:"id"`
	AgentID              string `json:"agent_id"`
	BindingID            string `json:"binding_id,omitempty"`
	KeyGeneration        int64  `json:"key_generation,omitempty"`
	InvocationID         string `json:"invocation_id"`
	TaskID               string `json:"task_id,omitempty"`
	RunID                string `json:"run_id,omitempty"`
	Phase                string `json:"phase"`
	Provider             string `json:"provider"`
	Model                string `json:"model,omitempty"`
	Outcome              string `json:"outcome,omitempty"`
	CreditSource         string `json:"credit_source"`
	TokenSource          string `json:"token_source"`
	Invocations          int64  `json:"invocations"`
	InputTokens          int64  `json:"input_tokens"`
	CachedInputTokens    int64  `json:"cached_input_tokens"`
	CacheWriteTokens     int64  `json:"cache_write_tokens"`
	OutputTokens         int64  `json:"output_tokens"`
	ReasoningTokens      int64  `json:"reasoning_tokens"`
	TotalTokens          int64  `json:"total_tokens"`
	PremiumRequestsMicro int64  `json:"premium_requests_micro,omitempty"`
	NanoAIU              int64  `json:"nano_aiu,omitempty"`
	DurationMS           int64  `json:"duration_ms,omitempty"`
	MicroCredits         int64  `json:"micro_credits"`
	Credits              string `json:"credits"`
	ObservedAt           int64  `json:"observed_at,omitempty"`
	RecordedAt           int64  `json:"recorded_at"`
}

func (e UsageEvent) Totals() CreditUsageTotals {
	t := CreditUsageTotals{
		MicroCredits:         e.MicroCredits,
		Invocations:          e.Invocations,
		InputTokens:          e.InputTokens,
		CachedInputTokens:    e.CachedInputTokens,
		CacheWriteTokens:     e.CacheWriteTokens,
		OutputTokens:         e.OutputTokens,
		ReasoningTokens:      e.ReasoningTokens,
		TotalTokens:          e.TotalTokens,
		PremiumRequestsMicro: e.PremiumRequestsMicro,
		NanoAIU:              e.NanoAIU,
		DurationMS:           e.DurationMS,
	}
	t.Normalize()
	return t
}

type UsageReportRequest struct {
	Command
	InvocationID         string `json:"invocation_id"`
	TaskID               string `json:"task_id,omitempty"`
	RunID                string `json:"run_id,omitempty"`
	Phase                string `json:"phase"`
	Provider             string `json:"provider"`
	Model                string `json:"model,omitempty"`
	Outcome              string `json:"outcome,omitempty"`
	CreditSource         string `json:"credit_source"`
	TokenSource          string `json:"token_source"`
	Invocations          int64  `json:"invocations"`
	InputTokens          int64  `json:"input_tokens"`
	CachedInputTokens    int64  `json:"cached_input_tokens"`
	CacheWriteTokens     int64  `json:"cache_write_tokens"`
	OutputTokens         int64  `json:"output_tokens"`
	ReasoningTokens      int64  `json:"reasoning_tokens"`
	TotalTokens          int64  `json:"total_tokens"`
	PremiumRequestsMicro int64  `json:"premium_requests_micro,omitempty"`
	NanoAIU              int64  `json:"nano_aiu,omitempty"`
	DurationMS           int64  `json:"duration_ms,omitempty"`
	MicroCredits         int64  `json:"micro_credits"`
	ObservedAt           int64  `json:"observed_at,omitempty"`
}

type UsageReportOutcome struct {
	Event UsageEvent       `json:"event"`
	Usage AgentCreditUsage `json:"usage"`
}

type UsageResetRequest struct {
	Command
	Reason string `json:"reason"`
}

type AgentPeriodUsage struct {
	AgentID    string                `json:"agent_id"`
	AgentName  string                `json:"agent_name"`
	Totals     CreditUsageTotals     `json:"totals"`
	ByProvider []ProviderCreditUsage `json:"by_provider"`
	LastUsedAt int64                 `json:"last_used_at,omitempty"`
}

type UsageQueryResult struct {
	StartAt          int64                 `json:"start_at"`
	EndAt            int64                 `json:"end_at"`
	AgentID          string                `json:"agent_id,omitempty"`
	ServerObservedAt int64                 `json:"server_observed_at"`
	Totals           CreditUsageTotals     `json:"totals"`
	ByAgent          []AgentPeriodUsage    `json:"by_agent"`
	ByProvider       []ProviderCreditUsage `json:"by_provider"`
	Events           []UsageEvent          `json:"events"`
	NextCursor       string                `json:"next_cursor,omitempty"`
}

func FormatMicroCredits(micro int64) string {
	if micro == 0 {
		return "0"
	}
	neg := micro < 0
	if neg {
		micro = -micro
	}
	whole := micro / MicroCreditsPerCredit
	frac := micro % MicroCreditsPerCredit
	prefix := ""
	if neg {
		prefix = "-"
	}
	if frac == 0 {
		return fmt.Sprintf("%s%d", prefix, whole)
	}
	fracText := strings.TrimRight(fmt.Sprintf("%06d", frac), "0")
	return fmt.Sprintf("%s%d.%s", prefix, whole, fracText)
}

func ValidUsageProvider(name string) bool {
	return ValidProvider(name) || slices.Contains([]string{"openai", "anthropic", "gemini", "openai-compatible"}, name)
}

func ValidUsagePhase(phase string) bool {
	return slices.Contains([]string{
		"onboarding", "scope", "acceptance", "preflight", "task-readiness", "task-triage", "responsibility",
		"message", "attention", "request", "research", "execution", "verification", "recovery", "chat",
	}, phase)
}

func ValidUsageOutcome(outcome string) bool {
	if outcome == "" {
		return true
	}
	return slices.Contains([]string{
		"reviewed", "clear", "blocked", "completed", "paused", "failed", "stopped",
		"responded", "researched", "reconciled",
	}, outcome)
}

func ValidateUsageReport(req UsageReportRequest) error {
	if !ValidOperation(req.OperationID) || !ValidOperation(req.InvocationID) {
		return Fail(Invalid, "usage report requires valid operation and invocation IDs")
	}
	if req.TaskID != "" && !ValidOperation(req.TaskID) {
		return Fail(Invalid, "usage report task_id is invalid")
	}
	if req.RunID != "" && !ValidOperation(req.RunID) {
		return Fail(Invalid, "usage report run_id is invalid")
	}
	if !ValidUsagePhase(req.Phase) {
		return Fail(Invalid, "usage report requires a supported invocation phase")
	}
	if !ValidUsageProvider(req.Provider) {
		return Fail(Invalid, "usage report requires a supported provider")
	}
	if req.Model != "" && !ValidModelID(req.Model) {
		return Fail(Invalid, "usage report model must be a safe model identifier")
	}
	if !ValidUsageOutcome(req.Outcome) {
		return Fail(Invalid, "usage report outcome is unsupported")
	}
	if !slices.Contains([]string{CreditSourceProvider, CreditSourceEstimated, CreditSourceLocal}, req.CreditSource) {
		return Fail(Invalid, "usage report requires credit_source provider, estimated, or local")
	}
	if !slices.Contains([]string{TokenSourceProvider, TokenSourceEstimated, TokenSourceNone}, req.TokenSource) {
		return Fail(Invalid, "usage report requires token_source provider, estimated, or none")
	}
	if req.Provider == "local" && (req.CreditSource != CreditSourceLocal || req.MicroCredits != 0) {
		return Fail(Invalid, "local model usage must report credit_source local with 0 credits")
	}
	if req.Invocations < 1 || req.Invocations > MaxUsageInvocations {
		return Fail(Invalid, "usage report invocations must be between 1 and 10000")
	}
	for _, v := range []int64{
		req.InputTokens, req.CachedInputTokens, req.CacheWriteTokens,
		req.OutputTokens, req.ReasoningTokens, req.TotalTokens,
	} {
		if v < 0 || v > MaxUsageTokens {
			return Fail(Invalid, "usage report token counts must be non-negative and bounded")
		}
	}
	if req.CachedInputTokens > req.InputTokens && req.InputTokens > 0 {
		return Fail(Invalid, "cached_input_tokens cannot exceed input_tokens")
	}
	if req.PremiumRequestsMicro < 0 || req.PremiumRequestsMicro > MaxUsageMicroCredits ||
		req.NanoAIU < 0 || req.NanoAIU > MaxUsageNanoAIU ||
		req.DurationMS < 0 || req.DurationMS > MaxUsageDurationMS ||
		req.MicroCredits < 0 || req.MicroCredits > MaxUsageMicroCredits ||
		req.ObservedAt < 0 || req.ObservedAt > maxHealthTimestamp {
		return Fail(Invalid, "usage report metrics or timestamp are out of bounds")
	}
	return nil
}

func ValidateUsageReset(req UsageResetRequest) error {
	if !ValidOperation(req.OperationID) || req.ExpectedRevision < 0 {
		return Fail(Invalid, "usage reset requires a valid operation_id and non-negative expected_revision")
	}
	return CheckText(req.Reason, "usage reset reason", 8192, true)
}

// EstimateTokenMicroCredits converts token counts to micro-credits (1 credit = 1,000,000 micro-credits = $0.04 baseline)
// for cloud providers that report token counts without direct credit/cost billing fields.
// inputTokens includes cachedInputTokens when inputTokens >= cachedInputTokens.
func EstimateTokenMicroCredits(provider, model string, inputTokens, cachedInputTokens, cacheWriteTokens, outputTokens, reasoningTokens int64) int64 {
	if provider == "local" {
		return 0
	}
	uncachedInput := inputTokens
	if cachedInputTokens > 0 && uncachedInput >= cachedInputTokens {
		uncachedInput -= cachedInputTokens
	}
	effectiveOutput := outputTokens
	if reasoningTokens > effectiveOutput {
		effectiveOutput = reasoningTokens
	}
	// Baseline rates in micro-credits per token (1 credit = $0.04):
	// Standard tier ($2.00/M in, $0.20/M cached, $2.48/M cache-write, $10.00/M out) => 50, 5, 62, 250 micro-credits/token.
	inRate, cachedRate, writeRate, outRate := int64(50), int64(5), int64(62), int64(250)
	lower := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.Contains(lower, "opus"):
		inRate, cachedRate, writeRate, outRate = 150, 15, 186, 750
	case strings.Contains(lower, "mini") || strings.Contains(lower, "nano") ||
		strings.Contains(lower, "flash") || strings.Contains(lower, "haiku") ||
		strings.Contains(lower, "lite"):
		inRate, cachedRate, writeRate, outRate = 12, 1, 15, 62
	}
	total := uncachedInput*inRate + cachedInputTokens*cachedRate + cacheWriteTokens*writeRate + effectiveOutput*outRate
	if total < 0 || total > MaxUsageMicroCredits {
		return MaxUsageMicroCredits
	}
	return total
}

func ParseUsageDateBound(raw string, endOfDay bool) (int64, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 64 {
		return 0, Fail(Invalid, "provide a non-empty start and end date or timestamp")
	}
	if unixSec, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
		if unixSec <= 0 || unixSec > maxHealthTimestamp {
			return 0, Fail(Invalid, "usage query timestamp is out of bounds")
		}
		return unixSec, nil
	}
	if day, err := time.Parse("2006-01-02", trimmed); err == nil {
		utc := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
		if endOfDay {
			utc = utc.Add(24*time.Hour - time.Second)
		}
		if utc.Unix() <= 0 || utc.Unix() > maxHealthTimestamp {
			return 0, Fail(Invalid, "usage query date is out of bounds")
		}
		return utc.Unix(), nil
	}
	for _, layout := range []string{time.RFC3339, time.RFC3339Nano} {
		if parsed, err := time.Parse(layout, trimmed); err == nil {
			sec := parsed.UTC().Unix()
			if sec <= 0 || sec > maxHealthTimestamp {
				return 0, Fail(Invalid, "usage query timestamp is out of bounds")
			}
			return sec, nil
		}
	}
	return 0, Fail(Invalid, "date must be YYYY-MM-DD, RFC3339, or positive Unix epoch seconds")
}
