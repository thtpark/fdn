package provider

import (
	"bufio"
	"bytes"
	"encoding/json"
	"math"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
)

type ObservedUsage struct {
	Provider             string `json:"provider"`
	Model                string `json:"model,omitempty"`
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
	Partial              bool   `json:"partial,omitempty"`
}

func (u ObservedUsage) HasTelemetry() bool {
	return u.TokenSource == domain.TokenSourceProvider ||
		u.CreditSource == domain.CreditSourceProvider ||
		u.InputTokens > 0 || u.OutputTokens > 0 || u.TotalTokens > 0 ||
		u.MicroCredits > 0 || u.PremiumRequestsMicro > 0 || u.NanoAIU > 0
}

func estimateBytesTokens(byteLen int) int64 {
	if byteLen <= 0 {
		return 0
	}
	return int64((byteLen + 3) / 4)
}

func floatToMicro(value float64) int64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 {
		return 0
	}
	scaled := math.Round(value * float64(domain.MicroCreditsPerCredit))
	if scaled >= float64(domain.MaxUsageMicroCredits) {
		return domain.MaxUsageMicroCredits
	}
	return int64(scaled)
}

func clampNonNegative(v, limit int64) int64 {
	if v < 0 {
		return 0
	}
	if v > limit {
		return limit
	}
	return v
}

func SynthesizeInvocationUsage(providerName, model string, promptBytes, outputBytes int, durationMS int64) ObservedUsage {
	inTok := estimateBytesTokens(promptBytes)
	outTok := estimateBytesTokens(outputBytes)
	u := ObservedUsage{
		Provider:     providerName,
		Model:        model,
		Invocations:  1,
		InputTokens:  inTok,
		OutputTokens: outTok,
		TotalTokens:  inTok + outTok,
		DurationMS:   clampNonNegative(durationMS, domain.MaxUsageDurationMS),
	}
	if inTok > 0 || outTok > 0 {
		u.TokenSource = domain.TokenSourceEstimated
	} else {
		u.TokenSource = domain.TokenSourceNone
	}
	if providerName == "local" {
		u.CreditSource = domain.CreditSourceLocal
		u.MicroCredits = 0
		return u
	}
	u.CreditSource = domain.CreditSourceEstimated
	u.MicroCredits = domain.EstimateTokenMicroCredits(providerName, model, u.InputTokens, 0, 0, u.OutputTokens, 0)
	return u
}

func finalizeObservedUsage(u ObservedUsage, promptBytes, outputBytes int, durationMS int64) ObservedUsage {
	u.Invocations = max(1, clampNonNegative(u.Invocations, domain.MaxUsageInvocations))
	u.InputTokens = clampNonNegative(u.InputTokens, domain.MaxUsageTokens)
	u.CachedInputTokens = clampNonNegative(u.CachedInputTokens, domain.MaxUsageTokens)
	if u.CachedInputTokens > u.InputTokens {
		u.InputTokens = u.CachedInputTokens
	}
	u.CacheWriteTokens = clampNonNegative(u.CacheWriteTokens, domain.MaxUsageTokens)
	u.OutputTokens = clampNonNegative(u.OutputTokens, domain.MaxUsageTokens)
	u.ReasoningTokens = clampNonNegative(u.ReasoningTokens, domain.MaxUsageTokens)
	u.TotalTokens = clampNonNegative(u.TotalTokens, domain.MaxUsageTokens)
	if u.DurationMS <= 0 && durationMS > 0 {
		u.DurationMS = durationMS
	}
	u.DurationMS = clampNonNegative(u.DurationMS, domain.MaxUsageDurationMS)
	u.PremiumRequestsMicro = clampNonNegative(u.PremiumRequestsMicro, domain.MaxUsageMicroCredits)
	u.NanoAIU = clampNonNegative(u.NanoAIU, domain.MaxUsageNanoAIU)

	hasTokens := u.InputTokens > 0 || u.OutputTokens > 0 || u.CacheWriteTokens > 0 || u.ReasoningTokens > 0 || u.TotalTokens > 0
	if !hasTokens && (promptBytes > 0 || outputBytes > 0) {
		u.InputTokens = estimateBytesTokens(promptBytes)
		u.OutputTokens = estimateBytesTokens(outputBytes)
		u.TotalTokens = u.InputTokens + u.OutputTokens
		u.TokenSource = domain.TokenSourceEstimated
	} else if u.TokenSource == "" {
		if hasTokens {
			u.TokenSource = domain.TokenSourceProvider
		} else {
			u.TokenSource = domain.TokenSourceNone
		}
	}
	if u.TotalTokens == 0 && (u.InputTokens > 0 || u.CacheWriteTokens > 0 || u.OutputTokens > 0) {
		u.TotalTokens = clampNonNegative(u.InputTokens+u.CacheWriteTokens+u.OutputTokens, domain.MaxUsageTokens)
	}

	if u.Provider == "local" {
		u.CreditSource = domain.CreditSourceLocal
		u.MicroCredits = 0
		return u
	}
	if u.CreditSource == domain.CreditSourceProvider {
		u.MicroCredits = clampNonNegative(u.MicroCredits, domain.MaxUsageMicroCredits)
		return u
	}
	u.CreditSource = domain.CreditSourceEstimated
	u.MicroCredits = domain.EstimateTokenMicroCredits(
		u.Provider, u.Model,
		u.InputTokens, u.CachedInputTokens, u.CacheWriteTokens,
		u.OutputTokens, u.ReasoningTokens,
	)
	return u
}

func extractCodexUsage(stdout []byte, model string, promptBytes, outputBytes int, durationMS int64) (ObservedUsage, bool) {
	u := ObservedUsage{Provider: "codex", Model: model, Invocations: 1}
	sawProviderEvent := false
	sawProviderTokens := false
	var providerCredits float64
	hasProviderCredits := false

	if len(bytes.TrimSpace(stdout)) > 0 {
		scanner := bufio.NewScanner(bytes.NewReader(stdout))
		scanner.Buffer(make([]byte, 4096), 16<<20)
		for scanner.Scan() {
			line := bytes.TrimSpace(scanner.Bytes())
			if len(line) == 0 || line[0] != '{' {
				continue
			}
			var event struct {
				Type  string `json:"type"`
				Usage *struct {
					InputTokens           *int64   `json:"input_tokens"`
					CachedInputTokens     *int64   `json:"cached_input_tokens"`
					CacheWriteInputTokens *int64   `json:"cache_write_input_tokens"`
					OutputTokens          *int64   `json:"output_tokens"`
					ReasoningOutputTokens *int64   `json:"reasoning_output_tokens"`
					TotalTokens           *int64   `json:"total_tokens"`
					Credits               *float64 `json:"credits"`
				} `json:"usage"`
			}
			if json.Unmarshal(line, &event) != nil {
				continue
			}
			if event.Type != "" {
				sawProviderEvent = true
			}
			if event.Type == "turn.completed" && event.Usage != nil {
				if event.Usage.InputTokens != nil {
					u.InputTokens += max(0, *event.Usage.InputTokens)
					sawProviderTokens = true
				}
				if event.Usage.CachedInputTokens != nil {
					u.CachedInputTokens += max(0, *event.Usage.CachedInputTokens)
					sawProviderTokens = true
				}
				if event.Usage.CacheWriteInputTokens != nil {
					u.CacheWriteTokens += max(0, *event.Usage.CacheWriteInputTokens)
					sawProviderTokens = true
				}
				if event.Usage.OutputTokens != nil {
					u.OutputTokens += max(0, *event.Usage.OutputTokens)
					sawProviderTokens = true
				}
				if event.Usage.ReasoningOutputTokens != nil {
					u.ReasoningTokens += max(0, *event.Usage.ReasoningOutputTokens)
					sawProviderTokens = true
				}
				if event.Usage.TotalTokens != nil {
					u.TotalTokens += max(0, *event.Usage.TotalTokens)
					sawProviderTokens = true
				}
				if event.Usage.Credits != nil && *event.Usage.Credits >= 0 {
					providerCredits += *event.Usage.Credits
					hasProviderCredits = true
				}
			}
		}
	}
	if sawProviderTokens {
		u.TokenSource = domain.TokenSourceProvider
	}
	if hasProviderCredits && providerCredits > 0 {
		u.CreditSource = domain.CreditSourceProvider
		u.MicroCredits = floatToMicro(providerCredits)
	}
	observed := sawProviderEvent || sawProviderTokens || outputBytes > 0
	return finalizeObservedUsage(u, promptBytes, outputBytes, durationMS), observed
}

func extractCopilotUsage(stdout []byte, model string, promptBytes, outputBytes int, durationMS int64) (ObservedUsage, bool) {
	u := ObservedUsage{Provider: "copilot", Model: model, Invocations: 1}
	sawProviderEvent := false
	sawCheckpointTokens := false
	sawAssistantUsageTokens := false

	var checkpointInput, checkpointCacheRead, checkpointCacheWrite, checkpointOutput, checkpointReasoning int64
	var assistantInput, assistantCacheRead, assistantCacheWrite, assistantOutput, assistantReasoning int64
	var checkpointPremium *float64
	var resultPremium *float64
	var assistantCostSum float64
	sawAssistantCost := false
	var checkpointNanoAIU, assistantNanoAIU int64
	var apiDurationMS int64
	var detectedModel string

	if len(bytes.TrimSpace(stdout)) > 0 {
		scanner := bufio.NewScanner(bytes.NewReader(stdout))
		scanner.Buffer(make([]byte, 4096), 16<<20)
		for scanner.Scan() {
			line := bytes.TrimSpace(scanner.Bytes())
			if len(line) == 0 || line[0] != '{' {
				continue
			}
			var envelope struct {
				Type  string          `json:"type"`
				Data  json.RawMessage `json:"data"`
				Usage json.RawMessage `json:"usage"`
			}
			if json.Unmarshal(line, &envelope) != nil || envelope.Type == "" {
				continue
			}
			sawProviderEvent = true
			switch envelope.Type {
			case "assistant.message":
				var msg struct {
					Model string `json:"model"`
				}
				if len(envelope.Data) > 0 && json.Unmarshal(envelope.Data, &msg) == nil && domain.ValidModelID(msg.Model) {
					detectedModel = msg.Model
				}
			case "session.usage_checkpoint":
				var cp struct {
					TotalNanoAIU         *int64   `json:"totalNanoAiu"`
					TotalPremiumRequests *float64 `json:"totalPremiumRequests"`
					AccountingSnapshot   *struct {
						TotalPremiumRequestCost *float64 `json:"totalPremiumRequestCost"`
						TotalNanoAIU            *int64   `json:"totalNanoAiu"`
						TotalAPIDurationMS      *int64   `json:"totalApiDurationMs"`
						CurrentModel            string   `json:"currentModel"`
						TokenDetails            *struct {
							Input *struct {
								TokenCount int64 `json:"tokenCount"`
							} `json:"input"`
							CacheRead *struct {
								TokenCount int64 `json:"tokenCount"`
							} `json:"cache_read"`
							CacheWrite *struct {
								TokenCount int64 `json:"tokenCount"`
							} `json:"cache_write"`
							Output *struct {
								TokenCount int64 `json:"tokenCount"`
							} `json:"output"`
							Reasoning *struct {
								TokenCount int64 `json:"tokenCount"`
							} `json:"reasoning"`
						} `json:"tokenDetails"`
					} `json:"accountingSnapshot"`
				}
				if len(envelope.Data) > 0 && json.Unmarshal(envelope.Data, &cp) == nil {
					if cp.TotalNanoAIU != nil && *cp.TotalNanoAIU > 0 {
						checkpointNanoAIU = *cp.TotalNanoAIU
					}
					if cp.TotalPremiumRequests != nil && *cp.TotalPremiumRequests >= 0 {
						val := *cp.TotalPremiumRequests
						checkpointPremium = &val
					}
					if snap := cp.AccountingSnapshot; snap != nil {
						if snap.TotalPremiumRequestCost != nil && *snap.TotalPremiumRequestCost >= 0 {
							val := *snap.TotalPremiumRequestCost
							checkpointPremium = &val
						}
						if snap.TotalNanoAIU != nil && *snap.TotalNanoAIU > checkpointNanoAIU {
							checkpointNanoAIU = *snap.TotalNanoAIU
						}
						if snap.TotalAPIDurationMS != nil && *snap.TotalAPIDurationMS > 0 {
							apiDurationMS = *snap.TotalAPIDurationMS
						}
						if domain.ValidModelID(snap.CurrentModel) {
							detectedModel = snap.CurrentModel
						}
						if td := snap.TokenDetails; td != nil {
							var uncached, cRead, cWrite, outTok, reasonTok int64
							if td.Input != nil {
								uncached = max(0, td.Input.TokenCount)
							}
							if td.CacheRead != nil {
								cRead = max(0, td.CacheRead.TokenCount)
							}
							if td.CacheWrite != nil {
								cWrite = max(0, td.CacheWrite.TokenCount)
							}
							if td.Output != nil {
								outTok = max(0, td.Output.TokenCount)
							}
							if td.Reasoning != nil {
								reasonTok = max(0, td.Reasoning.TokenCount)
							}
							checkpointInput = uncached + cRead
							checkpointCacheRead = cRead
							checkpointCacheWrite = cWrite
							checkpointOutput = outTok
							checkpointReasoning = reasonTok
							sawCheckpointTokens = true
						}
					}
				}
			case "assistant.usage":
				var au struct {
					Model            string   `json:"model"`
					InputTokens      *int64   `json:"inputTokens"`
					OutputTokens     *int64   `json:"outputTokens"`
					CacheReadTokens  *int64   `json:"cacheReadTokens"`
					CacheWriteTokens *int64   `json:"cacheWriteTokens"`
					ReasoningTokens  *int64   `json:"reasoningTokens"`
					Cost             *float64 `json:"cost"`
					RequestMult      *float64 `json:"requestMultiplier"`
					TotalNanoAIU     *int64   `json:"totalNanoAiu"`
					DurationMS       *int64   `json:"duration"`
				}
				if len(envelope.Data) > 0 && json.Unmarshal(envelope.Data, &au) == nil {
					if domain.ValidModelID(au.Model) {
						detectedModel = au.Model
					}
					var inTok, cRead int64
					if au.InputTokens != nil {
						inTok = max(0, *au.InputTokens)
						sawAssistantUsageTokens = true
					}
					if au.CacheReadTokens != nil {
						cRead = max(0, *au.CacheReadTokens)
						sawAssistantUsageTokens = true
					}
					if inTok < cRead {
						inTok += cRead
					}
					assistantInput += inTok
					assistantCacheRead += cRead
					if au.CacheWriteTokens != nil {
						assistantCacheWrite += max(0, *au.CacheWriteTokens)
						sawAssistantUsageTokens = true
					}
					if au.OutputTokens != nil {
						assistantOutput += max(0, *au.OutputTokens)
						sawAssistantUsageTokens = true
					}
					if au.ReasoningTokens != nil {
						assistantReasoning += max(0, *au.ReasoningTokens)
						sawAssistantUsageTokens = true
					}
					if au.Cost != nil && *au.Cost >= 0 {
						assistantCostSum += *au.Cost
						sawAssistantCost = true
					} else if au.RequestMult != nil && *au.RequestMult >= 0 {
						assistantCostSum += *au.RequestMult
						sawAssistantCost = true
					}
					if au.TotalNanoAIU != nil && *au.TotalNanoAIU > 0 {
						assistantNanoAIU += *au.TotalNanoAIU
					}
					if au.DurationMS != nil && *au.DurationMS > 0 {
						apiDurationMS += *au.DurationMS
					}
				}
			case "result":
				var resUsage struct {
					PremiumRequests    *float64 `json:"premiumRequests"`
					TotalAPIDurationMS *int64   `json:"totalApiDurationMs"`
					SessionDurationMS  *int64   `json:"sessionDurationMs"`
				}
				if len(envelope.Usage) > 0 && json.Unmarshal(envelope.Usage, &resUsage) == nil {
					if resUsage.PremiumRequests != nil && *resUsage.PremiumRequests >= 0 {
						val := *resUsage.PremiumRequests
						resultPremium = &val
					}
					if resUsage.TotalAPIDurationMS != nil && *resUsage.TotalAPIDurationMS > 0 && apiDurationMS == 0 {
						apiDurationMS = *resUsage.TotalAPIDurationMS
					} else if resUsage.SessionDurationMS != nil && *resUsage.SessionDurationMS > 0 && apiDurationMS == 0 {
						apiDurationMS = *resUsage.SessionDurationMS
					}
				}
			}
		}
	}

	if u.Model == "" && detectedModel != "" {
		u.Model = detectedModel
	}
	if sawCheckpointTokens {
		u.InputTokens = checkpointInput
		u.CachedInputTokens = checkpointCacheRead
		u.CacheWriteTokens = checkpointCacheWrite
		u.OutputTokens = checkpointOutput
		u.ReasoningTokens = checkpointReasoning
		u.TokenSource = domain.TokenSourceProvider
	} else if sawAssistantUsageTokens {
		u.InputTokens = assistantInput
		u.CachedInputTokens = assistantCacheRead
		u.CacheWriteTokens = assistantCacheWrite
		u.OutputTokens = assistantOutput
		u.ReasoningTokens = assistantReasoning
		u.TokenSource = domain.TokenSourceProvider
	}
	if checkpointNanoAIU > 0 {
		u.NanoAIU = checkpointNanoAIU
	} else if assistantNanoAIU > 0 {
		u.NanoAIU = assistantNanoAIU
	}
	if apiDurationMS > 0 {
		u.DurationMS = apiDurationMS
	}

	var chosenPremium *float64
	if checkpointPremium != nil {
		chosenPremium = checkpointPremium
	} else if resultPremium != nil {
		chosenPremium = resultPremium
	} else if sawAssistantCost {
		chosenPremium = &assistantCostSum
	}

	if chosenPremium != nil {
		u.PremiumRequestsMicro = floatToMicro(*chosenPremium)
		if u.PremiumRequestsMicro > 0 {
			u.CreditSource = domain.CreditSourceProvider
			u.MicroCredits = u.PremiumRequestsMicro
		} else if u.NanoAIU > 0 {
			u.CreditSource = domain.CreditSourceProvider
			u.MicroCredits = (u.NanoAIU + 500) / 1_000
		} else {
			// Explicit 0x premium request cost reported by Copilot.
			u.CreditSource = domain.CreditSourceProvider
			u.MicroCredits = 0
		}
	} else if u.NanoAIU > 0 {
		u.CreditSource = domain.CreditSourceProvider
		u.MicroCredits = (u.NanoAIU + 500) / 1_000
	}

	observed := sawProviderEvent || outputBytes > 0
	return finalizeObservedUsage(u, promptBytes, outputBytes, durationMS), observed
}

type acpUsageAccumulator struct {
	inputTokens       int64
	cachedReadTokens  int64
	cacheWriteTokens  int64
	outputTokens      int64
	thoughtTokens     int64
	totalTokens       int64
	sawProviderTokens bool

	costAmount      float64
	costCurrency    string
	sawProviderCost bool

	streamedTextBytes int
	thoughtTextBytes  int
}

func (a *acpUsageAccumulator) observeRawUsage(raw json.RawMessage) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return
	}
	var payload struct {
		InputTokens       *int64   `json:"inputTokens"`
		InputTokensSnake  *int64   `json:"input_tokens"`
		PromptTokenCount  *int64   `json:"promptTokenCount"`
		CachedReadTokens  *int64   `json:"cachedReadTokens"`
		CachedTokensSnake *int64   `json:"cached_tokens"`
		CachedContentCnt  *int64   `json:"cachedContentTokenCount"`
		CachedWriteTokens *int64   `json:"cachedWriteTokens"`
		OutputTokens      *int64   `json:"outputTokens"`
		OutputTokensSnake *int64   `json:"output_tokens"`
		CandidatesTokCnt  *int64   `json:"candidatesTokenCount"`
		ThoughtTokens     *int64   `json:"thoughtTokens"`
		ThoughtsTokCnt    *int64   `json:"thoughtsTokenCount"`
		TotalTokens       *int64   `json:"totalTokens"`
		TotalTokenCount   *int64   `json:"totalTokenCount"`
		Credits           *float64 `json:"credits"`
		Cost              *struct {
			Amount   float64 `json:"amount"`
			Currency string  `json:"currency"`
		} `json:"cost"`
	}
	if json.Unmarshal(trimmed, &payload) != nil {
		return
	}
	firstNonNil := func(vals ...*int64) (int64, bool) {
		for _, v := range vals {
			if v != nil && *v >= 0 {
				return *v, true
			}
		}
		return 0, false
	}
	if v, ok := firstNonNil(payload.InputTokens, payload.InputTokensSnake, payload.PromptTokenCount); ok {
		a.inputTokens = max(a.inputTokens, v)
		a.sawProviderTokens = true
	}
	if v, ok := firstNonNil(payload.CachedReadTokens, payload.CachedTokensSnake, payload.CachedContentCnt); ok {
		a.cachedReadTokens = max(a.cachedReadTokens, v)
		a.sawProviderTokens = true
	}
	if v, ok := firstNonNil(payload.CachedWriteTokens); ok {
		a.cacheWriteTokens = max(a.cacheWriteTokens, v)
		a.sawProviderTokens = true
	}
	if v, ok := firstNonNil(payload.OutputTokens, payload.OutputTokensSnake, payload.CandidatesTokCnt); ok {
		a.outputTokens = max(a.outputTokens, v)
		a.sawProviderTokens = true
	}
	if v, ok := firstNonNil(payload.ThoughtTokens, payload.ThoughtsTokCnt); ok {
		a.thoughtTokens = max(a.thoughtTokens, v)
		a.sawProviderTokens = true
	}
	if v, ok := firstNonNil(payload.TotalTokens, payload.TotalTokenCount); ok {
		a.totalTokens = max(a.totalTokens, v)
		a.sawProviderTokens = true
	}
	if payload.Cost != nil && payload.Cost.Amount >= 0 {
		a.costAmount = max(a.costAmount, payload.Cost.Amount)
		a.costCurrency = strings.TrimSpace(payload.Cost.Currency)
		a.sawProviderCost = true
	} else if payload.Credits != nil && *payload.Credits >= 0 {
		a.costAmount = max(a.costAmount, *payload.Credits)
		a.costCurrency = "credits"
		a.sawProviderCost = true
	}
}

func (a *acpUsageAccumulator) build(model string, promptBytes int, durationMS int64) ObservedUsage {
	u := ObservedUsage{Provider: "antigravity", Model: model, Invocations: 1}
	if a.sawProviderTokens {
		u.InputTokens = a.inputTokens
		if u.InputTokens < a.cachedReadTokens {
			u.InputTokens += a.cachedReadTokens
		}
		u.CachedInputTokens = a.cachedReadTokens
		u.CacheWriteTokens = a.cacheWriteTokens
		u.OutputTokens = a.outputTokens
		u.ReasoningTokens = a.thoughtTokens
		if a.totalTokens > 0 && a.thoughtTokens > 0 && a.totalTokens >= u.InputTokens+a.outputTokens+a.thoughtTokens {
			u.OutputTokens += a.thoughtTokens
		}
		u.TotalTokens = a.totalTokens
		u.TokenSource = domain.TokenSourceProvider
	} else if a.thoughtTextBytes > 0 {
		u.ReasoningTokens = estimateBytesTokens(a.thoughtTextBytes)
	}
	if a.sawProviderCost && a.costAmount > 0 {
		u.CreditSource = domain.CreditSourceProvider
		curr := strings.ToUpper(a.costCurrency)
		if curr == "USD" || curr == "$" {
			// $0.04 USD = 1.0 credit (25 credits per $1.00 USD).
			u.MicroCredits = floatToMicro(a.costAmount * 25.0)
		} else {
			u.MicroCredits = floatToMicro(a.costAmount)
		}
	}
	return finalizeObservedUsage(u, promptBytes, a.streamedTextBytes+a.thoughtTextBytes, durationMS)
}

func extractOllamaUsage(stdout []byte, model string, promptBytes, outputBytes int, durationMS int64) ObservedUsage {
	u := ObservedUsage{
		Provider:     "local",
		Model:        model,
		CreditSource: domain.CreditSourceLocal,
		Invocations:  1,
		MicroCredits: 0,
	}
	sawTokens := false
	var totalDurationNS int64
	if len(bytes.TrimSpace(stdout)) > 0 {
		scanner := bufio.NewScanner(bytes.NewReader(stdout))
		scanner.Buffer(make([]byte, 4096), 16<<20)
		for scanner.Scan() {
			line := bytes.TrimSpace(scanner.Bytes())
			if len(line) == 0 || line[0] != '{' {
				continue
			}
			var chunk struct {
				PromptEvalCount *int64 `json:"prompt_eval_count"`
				EvalCount       *int64 `json:"eval_count"`
				TotalDuration   *int64 `json:"total_duration"`
			}
			if json.Unmarshal(line, &chunk) != nil {
				continue
			}
			if chunk.PromptEvalCount != nil && *chunk.PromptEvalCount >= 0 {
				u.InputTokens += *chunk.PromptEvalCount
				sawTokens = true
			}
			if chunk.EvalCount != nil && *chunk.EvalCount >= 0 {
				u.OutputTokens += *chunk.EvalCount
				sawTokens = true
			}
			if chunk.TotalDuration != nil && *chunk.TotalDuration > 0 {
				totalDurationNS += *chunk.TotalDuration
			}
		}
	}
	if sawTokens {
		u.TokenSource = domain.TokenSourceProvider
		u.TotalTokens = u.InputTokens + u.OutputTokens
	}
	if totalDurationNS > 0 {
		u.DurationMS = totalDurationNS / 1_000_000
	}
	return finalizeObservedUsage(u, promptBytes, outputBytes, durationMS)
}
