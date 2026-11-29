package provider

import (
	"bufio"
	"bytes"
	"encoding/json"
	"slices"
	"strings"
)

// codexFinalResponse validates Codex JSONL machine-output events in two stages
// (leaving variant item/content/error payloads as json.RawMessage) and resolves
// the structured reply from --output-last-message or the final agent_message item.
func codexFinalResponse(stdout, lastMessage []byte, coding bool) (response []byte, usedFallback bool, err error) {
	var fallbackMessage string
	if len(bytes.TrimSpace(stdout)) > 0 {
		scanner := bufio.NewScanner(bytes.NewReader(stdout))
		scanner.Buffer(make([]byte, 4096), 16<<20)
		for scanner.Scan() {
			line := bytes.TrimSpace(scanner.Bytes())
			if len(line) == 0 {
				continue
			}
			var envelope struct {
				Type  string          `json:"type"`
				Item  json.RawMessage `json:"item"`
				Error json.RawMessage `json:"error"`
			}
			if err := decodeExternalJSON(line, &envelope); err != nil {
				if len(bytes.TrimSpace(lastMessage)) == 0 {
					return nil, false, FailProviderStage(StageProtocol, "Codex did not emit valid machine-output events")
				}
				continue
			}
			if envelope.Type == "" {
				continue
			}
			switch envelope.Type {
			case "error", "turn.failed":
				return nil, false, FailProviderStage(StageProtocol, "Codex machine output reported a failed invocation")
			case "item.started", "item.updated", "item.completed":
				if len(envelope.Item) == 0 || bytes.Equal(bytes.TrimSpace(envelope.Item), []byte("null")) {
					continue
				}
				var item struct {
					Type    string          `json:"type"`
					Status  string          `json:"status"`
					Text    string          `json:"text"`
					Content json.RawMessage `json:"content"`
				}
				if err := decodeExternalJSON(envelope.Item, &item); err != nil {
					return nil, false, FailProviderStage(StageProtocol, "Codex emitted a malformed machine-output item")
				}
				itemType := strings.ToLower(strings.TrimSpace(item.Type))
				itemStatus := strings.ToLower(strings.TrimSpace(item.Status))
				if !coding && (envelope.Type == "item.completed" || itemStatus == "completed") &&
					slices.Contains([]string{"command_execution", "file_change", "mcp_tool_call", "web_search"}, itemType) {
					return nil, false, FailProviderStage(StageReplyInvalid, "Codex text-only call attempted a disabled tool")
				}
				if envelope.Type == "item.completed" && (itemType == "agent_message" || itemType == "message") {
					if text := extractCodexItemText(item.Text, item.Content); text != "" && len(text) <= 256<<10 {
						fallbackMessage = text
					}
				}
			}
		}
		if err := scanner.Err(); err != nil {
			return nil, false, FailProviderStage(StageProtocol, "Codex machine output exceeds its event size limit")
		}
	}

	candidate := bytes.TrimSpace(lastMessage)
	if len(candidate) == 0 && fallbackMessage != "" {
		candidate = []byte(strings.TrimSpace(fallbackMessage))
		usedFallback = true
	}
	if len(candidate) == 0 {
		return nil, false, FailProviderStage(StageReplyInvalid, "Codex did not return the required structured reply")
	}
	if unfenced, ok := unwrapAntigravityCodeFence(string(candidate)); ok {
		candidate = []byte(unfenced)
		usedFallback = true
	}
	return candidate, usedFallback, nil
}

func extractCodexItemText(direct string, rawContent json.RawMessage) string {
	if trimmed := strings.TrimSpace(direct); trimmed != "" {
		return trimmed
	}
	trimmedRaw := bytes.TrimSpace(rawContent)
	if len(trimmedRaw) == 0 || bytes.Equal(trimmedRaw, []byte("null")) {
		return ""
	}
	var asString string
	if json.Unmarshal(trimmedRaw, &asString) == nil {
		return strings.TrimSpace(asString)
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(trimmedRaw, &blocks) == nil {
		var joined strings.Builder
		for _, block := range blocks {
			if block.Text != "" {
				joined.WriteString(block.Text)
			}
		}
		return strings.TrimSpace(joined.String())
	}
	return ""
}
