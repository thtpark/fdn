package provider

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/process"
	"github.com/thtpark/fdn/internal/secure"
)

type codexUsageFixtureRunner struct {
	stdout  []byte
	reply   []byte
	failure error
}

func (r codexUsageFixtureRunner) Run(_ context.Context, spec process.Spec) error {
	idx := slices.Index(spec.Args, "--output-last-message")
	if idx >= 0 && idx+1 < len(spec.Args) && len(r.reply) > 0 {
		if err := secure.Write(spec.Args[idx+1], r.reply); err != nil {
			return err
		}
	}
	_, err := spec.Stdout.Write(r.stdout)
	return errors.Join(err, r.failure)
}

func TestProviderUsageExtractsCodexCopilotAntigravityAndOllamaMetrics(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GEMINI_API_KEY", "")
	state := filepath.Join(home, ".foundation", "state")
	worker := config.DefaultWorker(state)

	t.Run("codex_multi_turn_tokens_and_estimated_credits", func(t *testing.T) {
		replyBytes, _ := json.Marshal(Reply{Outcome: "completed", Summary: "Codex multi-turn run"})
		stream := []byte(
			`{"type":"thread.started","thread_id":"t1"}` + "\n" +
				`{"type":"turn.completed","usage":{"input_tokens":2000,"cached_input_tokens":1000,"cache_write_input_tokens":200,"output_tokens":300,"reasoning_output_tokens":100}}` + "\n" +
				`{"type":"turn.completed","usage":{"input_tokens":1000,"cached_input_tokens":500,"output_tokens":100}}` + "\n",
		)
		var callbackUsage *ObservedUsage
		mgr := &Manager{Config: worker, Runner: codexUsageFixtureRunner{stdout: stream, reply: replyBytes}}
		reply, err := mgr.Invoke(context.Background(), Invocation{
			ID:        "inv_codex_usage_1",
			Provider:  "codex",
			Path:      "/fixture/codex",
			Model:     "gpt-5.3-codex",
			Prompt:    "Analyze repository",
			Workspace: t.TempDir(),
			Coding:    true,
			Timeout:   2 * time.Second,
			OnUsage:   func(u ObservedUsage) { copyVal := u; callbackUsage = &copyVal },
		})
		if err != nil || callbackUsage == nil || reply.ObservedUsage == nil {
			t.Fatalf("expected codex usage capture, got reply=%+v cb=%+v err=%v", reply, callbackUsage, err)
		}
		if callbackUsage.InputTokens != 3000 || callbackUsage.CachedInputTokens != 1500 ||
			callbackUsage.CacheWriteTokens != 200 || callbackUsage.OutputTokens != 400 ||
			callbackUsage.ReasoningTokens != 100 || callbackUsage.TokenSource != domain.TokenSourceProvider ||
			callbackUsage.CreditSource != domain.CreditSourceEstimated || callbackUsage.Partial {
			t.Fatalf("unexpected codex token metrics: %+v", *callbackUsage)
		}
		// uncached=1500*50=75000, cached=1500*5=7500, write=200*62=12400, output=400*250=100000 => 194900 micro-credits
		if callbackUsage.MicroCredits != 194_900 {
			t.Fatalf("expected 194900 micro-credits, got %d", callbackUsage.MicroCredits)
		}
	})

	t.Run("codex_failed_invocation_retains_emitted_turn_usage", func(t *testing.T) {
		stream := []byte(`{"type":"turn.completed","usage":{"input_tokens":1000,"output_tokens":200}}` + "\n")
		var callbackUsage *ObservedUsage
		mgr := &Manager{Config: worker, Runner: codexUsageFixtureRunner{stdout: stream, failure: errors.New("exit status 1")}}
		_, err := mgr.Invoke(context.Background(), Invocation{
			ID:       "inv_codex_failed_usage",
			Provider: "codex",
			Path:     "/fixture/codex",
			Model:    "gpt-5.3-codex",
			Prompt:   "Check status",
			Timeout:  2 * time.Second,
			OnUsage:  func(u ObservedUsage) { copyVal := u; callbackUsage = &copyVal },
		})
		if err == nil || callbackUsage == nil || callbackUsage.InputTokens != 1000 || callbackUsage.OutputTokens != 200 || callbackUsage.MicroCredits != 100_000 || !callbackUsage.Partial {
			t.Fatalf("expected failed invocation to emit partial already-spent turn usage, got cb=%+v err=%v", callbackUsage, err)
		}
	})

	t.Run("copilot_checkpoint_and_premium_requests", func(t *testing.T) {
		replyJSON, _ := json.Marshal(Reply{Outcome: "responded", Summary: "Copilot usage verified"})
		output := copilotEvents(t,
			map[string]any{
				"type": "session.usage_checkpoint",
				"data": map[string]any{
					"totalNanoAiu":         int64(2_500_000_000),
					"totalPremiumRequests": 2.5,
					"accountingSnapshot": map[string]any{
						"totalPremiumRequestCost": 2.5,
						"totalNanoAiu":            int64(2_500_000_000),
						"totalApiDurationMs":      int64(1850),
						"currentModel":            "gpt-6.1-sol",
						"tokenDetails": map[string]any{
							"input":       map[string]int64{"tokenCount": 1200},
							"cache_read":  map[string]int64{"tokenCount": 8000},
							"cache_write": map[string]int64{"tokenCount": 400},
							"output":      map[string]int64{"tokenCount": 350},
						},
					},
				},
			},
			copilotMessage(string(replyJSON)),
			map[string]any{
				"type":      "result",
				"sessionId": "sess_1",
				"exitCode":  0,
				"usage":     map[string]any{"premiumRequests": 2.5, "totalApiDurationMs": 1850},
			},
		)
		var got *ObservedUsage
		mgr := &Manager{Config: worker, Runner: &copilotOutputRunner{output: output}}
		reply, err := mgr.Invoke(context.Background(), Invocation{
			ID:       "inv_copilot_usage_1",
			Provider: "copilot",
			Path:     "/fixture/copilot",
			Prompt:   "Check copilot credits",
			Timeout:  2 * time.Second,
			OnUsage:  func(u ObservedUsage) { copyVal := u; got = &copyVal },
		})
		if err != nil || got == nil || reply.ObservedUsage == nil {
			t.Fatalf("copilot usage failed: reply=%+v got=%+v err=%v", reply, got, err)
		}
		if got.CreditSource != domain.CreditSourceProvider || got.MicroCredits != 2_500_000 ||
			got.PremiumRequestsMicro != 2_500_000 || got.NanoAIU != 2_500_000_000 ||
			got.InputTokens != 9200 || got.CachedInputTokens != 8000 || got.CacheWriteTokens != 400 ||
			got.OutputTokens != 350 || got.Model != "gpt-6.1-sol" || got.Partial || reply.ObservedUsage.Partial {
			t.Fatalf("unexpected copilot usage: %+v", *got)
		}
	})

	t.Run("copilot_partial_provider_usage_on_error_is_marked_partial", func(t *testing.T) {
		output := copilotEvents(t,
			map[string]any{
				"type": "session.usage_checkpoint",
				"data": map[string]any{
					"totalPremiumRequests": 0.1,
					"accountingSnapshot": map[string]any{
						"totalPremiumRequestCost": 0.1,
						"currentModel":            "gpt-6.1-sol",
					},
				},
			},
		)
		var got *ObservedUsage
		mgr := &Manager{Config: worker, Runner: codexUsageFixtureRunner{
			stdout: output,
			failure: &process.CleanupError{
				Err: errors.Join(errors.New("killed after timeout"), errors.New("child process still running")),
			},
		}}
		_, err := mgr.Invoke(context.Background(), Invocation{
			ID:       "inv_copilot_partial_cleanup",
			Provider: "copilot",
			Path:     "/fixture/copilot",
			Prompt:   "Check partial copilot cleanup error",
			Timeout:  2 * time.Second,
			OnUsage:  func(u ObservedUsage) { copyVal := u; got = &copyVal },
		})
		if err == nil || got == nil {
			t.Fatalf("expected error and partial usage capture, got=%+v err=%v", got, err)
		}
		if got.CreditSource != domain.CreditSourceProvider || got.MicroCredits != 100_000 || !got.Partial {
			t.Fatalf("expected Partial=true on copilot cleanup error with partial provider telemetry, got %+v", *got)
		}
	})

	t.Run("antigravity_acp_usage_update_and_fallback", func(t *testing.T) {
		replyText := `{"outcome":"responded","summary":"Antigravity ACP usage ok","evidence":[],"questions":[],"answer_ids":[],"safe_to_retry":false}`
		transcript := []byte(
			`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}` + "\n" +
				`{"jsonrpc":"2.0","id":2,"result":{"sessionId":"session_agy_usage_01","models":{"availableModels":[{"modelId":"gemini-4-carbon-high"}]}}}` + "\n" +
				`{"jsonrpc":"2.0","id":3,"result":{}}` + "\n" +
				`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session_agy_usage_01","update":{"sessionUpdate":"usage_update","cost":{"amount":0.12,"currency":"USD"}}}}` + "\n" +
				`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session_agy_usage_01","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":` + mustJSONString(t, replyText) + `}}}}` + "\n" +
				`{"jsonrpc":"2.0","id":4,"result":{"stopReason":"end_turn","usage":{"inputTokens":4000,"cachedReadTokens":1000,"outputTokens":250,"thoughtTokens":150,"totalTokens":4400}}}` + "\n" +
				`{"jsonrpc":"2.0","id":5,"result":{}}` + "\n",
		)
		var got *ObservedUsage
		mgr := &Manager{Config: worker, Runner: &goldenACPRunner{transcript: transcript}}
		reply, err := mgr.Invoke(context.Background(), Invocation{
			ID:       "inv_agy_usage_1",
			Provider: "antigravity",
			Path:     "/fixture/agy",
			Model:    "gemini-4-carbon",
			Prompt:   "Check ACP cost and tokens",
			Timeout:  2 * time.Second,
			OnUsage:  func(u ObservedUsage) { copyVal := u; got = &copyVal },
		})
		if err != nil || got == nil || reply.ObservedUsage == nil {
			t.Fatalf("antigravity usage failed: reply=%+v got=%+v err=%v", reply, got, err)
		}
		// $0.12 / $0.04 = 3.0 credits = 3,000,000 micro-credits
		if got.CreditSource != domain.CreditSourceProvider || got.MicroCredits != 3_000_000 ||
			got.TokenSource != domain.TokenSourceProvider || got.InputTokens != 4000 ||
			got.CachedInputTokens != 1000 || got.OutputTokens != 400 || got.ReasoningTokens != 150 ||
			got.Partial || reply.ObservedUsage.Partial {
			t.Fatalf("unexpected antigravity ACP usage: %+v", *got)
		}
	})

	t.Run("antigravity_partial_usage_on_error_is_marked_partial", func(t *testing.T) {
		transcript := []byte(
			`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}` + "\n" +
				`{"jsonrpc":"2.0","id":2,"result":{"sessionId":"session_agy_partial_01","models":{"availableModels":[{"modelId":"gemini-4-carbon-high"}]}}}` + "\n" +
				`{"jsonrpc":"2.0","id":3,"result":{}}` + "\n" +
				`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session_agy_partial_01","update":{"sessionUpdate":"usage_update","cost":{"amount":0.004,"currency":"USD"}}}}` + "\n" +
				`{"jsonrpc":"2.0","id":4,"result":{"stopReason":"cancelled"}}` + "\n",
		)
		var got *ObservedUsage
		mgr := &Manager{Config: worker, Runner: &goldenACPRunner{transcript: transcript}}
		_, err := mgr.Invoke(context.Background(), Invocation{
			ID:       "inv_agy_partial_1",
			Provider: "antigravity",
			Path:     "/fixture/agy",
			Model:    "gemini-4-carbon",
			Prompt:   "Check partial ACP usage on interrupted turn",
			Timeout:  2 * time.Second,
			OnUsage:  func(u ObservedUsage) { copyVal := u; got = &copyVal },
		})
		if err == nil || got == nil {
			t.Fatalf("expected error and partial antigravity usage capture, got=%+v err=%v", got, err)
		}
		// $0.004 / $0.04 = 0.1 credits = 100,000 micro-credits
		if got.CreditSource != domain.CreditSourceProvider || got.MicroCredits != 100_000 || !got.Partial {
			t.Fatalf("expected Partial=true on interrupted antigravity turn, got %+v", *got)
		}
	})

	t.Run("ollama_local_tokens_zero_credits", func(t *testing.T) {
		raw := []byte(
			`{"prompt_eval_count":900,"eval_count":120,"total_duration":500000000}` + "\n" +
				`{"prompt_eval_count":1100,"eval_count":80,"total_duration":300000000}` + "\n",
		)
		u := extractOllamaUsage(raw, "qwen3.8:27b-q8_0", 500, 100, 900)
		if u.CreditSource != domain.CreditSourceLocal || u.MicroCredits != 0 ||
			u.TokenSource != domain.TokenSourceProvider || u.InputTokens != 2000 ||
			u.OutputTokens != 200 || u.TotalTokens != 2200 || u.DurationMS != 800 {
			t.Fatalf("unexpected ollama usage: %+v", u)
		}
	})
}

func mustJSONString(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
