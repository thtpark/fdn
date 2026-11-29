package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/process"
)

type goldenACPRunner struct {
	transcript []byte
}

func (r *goldenACPRunner) Run(ctx context.Context, spec process.Spec) error {
	if spec.Started != nil {
		if err := spec.Started(45678); err != nil {
			return err
		}
	}
	var frames []json.RawMessage
	scanner := bufio.NewScanner(bytes.NewReader(r.transcript))
	scanner.Buffer(make([]byte, 4096), maxACPFrameBytes)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) > 0 {
			frames = append(frames, append([]byte(nil), line...))
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}

	reqScanner := bufio.NewScanner(spec.Stdin)
	reqScanner.Buffer(make([]byte, 4096), domain.MaxBody)
	idx := 0
	for reqScanner.Scan() {
		var req struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.Unmarshal(reqScanner.Bytes(), &req); err != nil {
			return err
		}
		for idx < len(frames) {
			frame := frames[idx]
			idx++
			var meta struct {
				ID     *int   `json:"id"`
				Method string `json:"method"`
			}
			if err := json.Unmarshal(frame, &meta); err != nil {
				return err
			}
			if _, err := spec.Stdout.Write(append(frame, '\n')); err != nil {
				return err
			}
			if meta.Method == "" && meta.ID != nil {
				break
			}
		}
	}
	return errors.Join(reqScanner.Err(), ctx.Err())
}

func TestGoldenWireTranscriptsReplayCleanlyAcrossProviders(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	state := filepath.Join(home, ".foundation", "state")
	worker := config.DefaultWorker(state)

	t.Run("antigravity_coding_golden", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join("testdata", "antigravity_coding_session.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		manager := &Manager{Config: worker, Runner: &goldenACPRunner{transcript: raw}}
		reply, err := manager.Invoke(context.Background(), Invocation{
			ID:        "inv_golden_agy_coding",
			Provider:  "antigravity",
			Path:      "/fixture/agy",
			Model:     "gemini-4-carbon-high",
			Prompt:    "Check USB iPhone attachment",
			Workspace: t.TempDir(),
			Coding:    true,
			Timeout:   5 * time.Second,
		})
		if err != nil || reply.Outcome != "completed" || reply.PublicReport == nil {
			t.Fatalf("antigravity coding golden transcript failed: reply=%+v err=%v", reply, err)
		}
	})

	t.Run("antigravity_text_golden", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join("testdata", "antigravity_text_session.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		manager := &Manager{Config: worker, Runner: &goldenACPRunner{transcript: raw}}
		reply, err := manager.Invoke(context.Background(), Invocation{
			ID:       "inv_golden_agy_text",
			Provider: "antigravity",
			Path:     "/fixture/agy",
			Model:    "gemini-4-carbon-high",
			Prompt:   "Plan room reply",
			Coding:   false,
			Timeout:  5 * time.Second,
		})
		if err != nil || reply.Outcome != "responded" || reply.Action == nil || reply.Action.Title != "Check USB iPhone attachment" {
			t.Fatalf("antigravity text golden transcript failed: reply=%+v err=%v", reply, err)
		}
	})

	t.Run("copilot_coding_golden", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join("testdata", "copilot_coding_session.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		manager := &Manager{Config: worker, Runner: &copilotOutputRunner{output: raw}}
		reply, err := manager.Invoke(context.Background(), Invocation{
			ID:        "inv_golden_copilot_coding",
			Provider:  "copilot",
			Path:      "/fixture/copilot",
			Model:     "gpt-5.4",
			Prompt:    "Inspect workspace",
			Workspace: t.TempDir(),
			Coding:    true,
			Timeout:   5 * time.Second,
		})
		if err != nil || reply.Outcome != "completed" {
			t.Fatalf("copilot coding golden transcript failed: reply=%+v err=%v", reply, err)
		}
	})

	t.Run("codex_coding_golden_with_fallback_and_fence", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join("testdata", "codex_coding_session.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		runner := &copilotOutputRunner{output: raw}
		manager := &Manager{Config: worker, Runner: runner}
		reply, err := manager.Invoke(context.Background(), Invocation{
			ID:        "inv_golden_codex_coding",
			Provider:  "codex",
			Path:      "/fixture/codex",
			Model:     "gpt-5.3-codex",
			Prompt:    "Check git status",
			Workspace: t.TempDir(),
			Coding:    true,
			Timeout:   5 * time.Second,
		})
		if err != nil || reply.Outcome != "completed" {
			t.Fatalf("codex coding golden transcript failed: reply=%+v err=%v", reply, err)
		}
	})
}

type streamingThoughtRunner struct {
	chunks        int
	chunkDelay    time.Duration
	hangAfter     bool
	emitMalformed bool
}

func (r *streamingThoughtRunner) Run(ctx context.Context, spec process.Spec) error {
	if spec.Started != nil {
		if err := spec.Started(56789); err != nil {
			return err
		}
	}
	scanner := bufio.NewScanner(spec.Stdin)
	scanner.Buffer(make([]byte, 4096), domain.MaxBody)
	writer := json.NewEncoder(spec.Stdout)
	for scanner.Scan() {
		var req struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			return err
		}
		switch req.Method {
		case "initialize":
			_ = writer.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": 1}})
		case "session/new":
			_ = writer.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"sessionId": "session_stream_test"}})
		case "session/set_model":
			_ = writer.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{}})
		case "session/prompt":
			if r.emitMalformed {
				_, _ = spec.Stdout.Write([]byte("{malformed-acp-frame\n"))
				return nil
			}
			for i := 0; i < r.chunks; i++ {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(r.chunkDelay):
				}
				if err := writer.Encode(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": "session_stream_test",
						"update": map[string]any{
							"sessionUpdate": "agent_thought_chunk",
							"content":       map[string]string{"type": "text", "text": "thinking...\n"},
						},
					},
				}); err != nil {
					return err
				}
			}
			if r.hangAfter {
				<-ctx.Done()
				return ctx.Err()
			}
			_ = writer.Encode(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": "session_stream_test",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]string{"type": "text", "text": `{"outcome":"responded","summary":"Completed after extended thought stream","evidence":[],"questions":[],"answer_ids":[],"safe_to_retry":false}`},
					},
				},
			})
			_ = writer.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]string{"stopReason": "end_turn"}})
		case "session/close":
			_ = writer.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{}})
		}
	}
	return ctx.Err()
}

func TestSlidingWatchdogExtendsActiveThoughtStreamsAndClassifiesFailures(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	state := filepath.Join(home, ".foundation", "state")
	worker := config.DefaultWorker(state)

	t.Run("active_thought_stream_crosses_initial_timeout_within_ceiling", func(t *testing.T) {
		var progressCalls atomic.Int32
		manager := &Manager{
			Config: worker,
			Runner: &streamingThoughtRunner{chunks: 6, chunkDelay: 35 * time.Millisecond},
		}
		reply, err := manager.Invoke(context.Background(), Invocation{
			ID:           "inv_stream_extends",
			Provider:     "antigravity",
			Path:         "/fixture/agy",
			Prompt:       "Extended thinking test",
			Timeout:      90 * time.Millisecond,
			StallTimeout: 90 * time.Millisecond,
			MaxTimeout:   600 * time.Millisecond,
			OnProgress:   func(time.Time) { progressCalls.Add(1) },
		})
		if err != nil || reply.Outcome != "responded" {
			t.Fatalf("expected active thought stream to slide past initial 90ms window, got reply=%+v err=%v", reply, err)
		}
	})

	t.Run("silent_stall_classifies_as_provider_stalled", func(t *testing.T) {
		manager := &Manager{
			Config: worker,
			Runner: &streamingThoughtRunner{chunks: 0, hangAfter: true},
		}
		_, err := manager.Invoke(context.Background(), Invocation{
			ID:           "inv_stream_stalled",
			Provider:     "antigravity",
			Path:         "/fixture/agy",
			Prompt:       "Stall test",
			Timeout:      250 * time.Millisecond,
			StallTimeout: 70 * time.Millisecond,
			MaxTimeout:   500 * time.Millisecond,
		})
		if err == nil || !errors.Is(err, context.DeadlineExceeded) || ProviderFailureStage(err) != StageStalled {
			t.Fatalf("expected StageStalled + DeadlineExceeded, got stage=%q err=%v", ProviderFailureStage(err), err)
		}
	})

	t.Run("ceiling_while_streaming_classifies_as_provider_timeout_streaming", func(t *testing.T) {
		manager := &Manager{
			Config: worker,
			Runner: &streamingThoughtRunner{chunks: 20, chunkDelay: 25 * time.Millisecond, hangAfter: true},
		}
		_, err := manager.Invoke(context.Background(), Invocation{
			ID:           "inv_stream_ceiling",
			Provider:     "antigravity",
			Path:         "/fixture/agy",
			Prompt:       "Ceiling test",
			Timeout:      80 * time.Millisecond,
			StallTimeout: 80 * time.Millisecond,
			MaxTimeout:   160 * time.Millisecond,
		})
		if err == nil || !errors.Is(err, context.DeadlineExceeded) || ProviderFailureStage(err) != StageTimeoutStreaming {
			t.Fatalf("expected StageTimeoutStreaming + DeadlineExceeded, got stage=%q err=%v", ProviderFailureStage(err), err)
		}
	})

	t.Run("malformed_acp_frame_classifies_as_provider_protocol_error", func(t *testing.T) {
		manager := &Manager{
			Config: worker,
			Runner: &streamingThoughtRunner{emitMalformed: true},
		}
		_, err := manager.Invoke(context.Background(), Invocation{
			ID:       "inv_stream_protocol_err",
			Provider: "antigravity",
			Path:     "/fixture/agy",
			Prompt:   "Protocol error test",
			Timeout:  time.Second,
		})
		if err == nil || domain.AsFault(err).Code != domain.Provider || ProviderFailureStage(err) != StageProtocol {
			t.Fatalf("expected StageProtocol + provider-failed, got stage=%q err=%v", ProviderFailureStage(err), err)
		}
	})

	t.Run("codex_disabled_tool_in_text_mode_classifies_as_reply_invalid", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join("testdata", "codex_coding_session.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		manager := &Manager{Config: worker, Runner: &copilotOutputRunner{output: raw}}
		_, err = manager.Invoke(context.Background(), Invocation{
			ID:       "inv_codex_text_tool_rejected",
			Provider: "codex",
			Path:     "/fixture/codex",
			Prompt:   "Text-only call",
			Coding:   false,
			Timeout:  time.Second,
		})
		if err == nil || domain.AsFault(err).Code != domain.Provider || ProviderFailureStage(err) != StageReplyInvalid {
			t.Fatalf("expected StageReplyInvalid on disabled Codex tool in text mode, got stage=%q err=%v", ProviderFailureStage(err), err)
		}
	})
}
