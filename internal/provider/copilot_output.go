package provider

import (
	"bufio"
	"bytes"
	"encoding/json"
)

func copilotFinalResponse(output []byte) ([]byte, error) {
	scanner := bufio.NewScanner(bytes.NewReader(output))
	scanner.Buffer(make([]byte, 4096), 16<<20)
	var response []byte
	var apiCallID, phase string
	var nextChunk, chunkCount int
	var complete, hasTools bool
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		if complete {
			return nil, FailProviderStage(StageProtocol, "Copilot emitted events after its final result")
		}
		var event struct {
			Type     string          `json:"type"`
			AgentID  string          `json:"agentId"`
			Data     json.RawMessage `json:"data"`
			ExitCode *int            `json:"exitCode"`
			IsError  bool            `json:"isError"`
		}
		if err := decodeExternalJSON(line, &event); err != nil || event.Type == "" {
			return nil, FailProviderStage(StageProtocol, "Copilot did not emit valid machine-output events")
		}
		if event.AgentID != "" {
			continue
		}
		switch event.Type {
		case "assistant.message":
			var message struct {
				APICallID        string          `json:"apiCallId"`
				Content          json.RawMessage `json:"content"`
				Phase            string          `json:"phase"`
				ParentToolCallID string          `json:"parentToolCallId"`
				ChunkIndex       *int            `json:"chunkIndex"`
				ChunkCount       *int            `json:"chunkCount"`
				ToolRequests     json.RawMessage `json:"toolRequests"`
			}
			trimmedData := bytes.TrimSpace(event.Data)
			if len(trimmedData) == 0 || bytes.Equal(trimmedData, []byte("null")) || decodeExternalJSON(trimmedData, &message) != nil {
				return nil, FailProviderStage(StageProtocol, "Copilot emitted an invalid assistant message")
			}
			if message.ParentToolCallID != "" {
				continue
			}
			var toolReqs []json.RawMessage
			trimmedTools := bytes.TrimSpace(message.ToolRequests)
			if len(trimmedTools) > 0 && !bytes.Equal(trimmedTools, []byte("null")) {
				if err := json.Unmarshal(trimmedTools, &toolReqs); err != nil {
					return nil, FailProviderStage(StageProtocol, "Copilot emitted invalid toolRequests metadata")
				}
			}
			messageHasTools := len(toolReqs) != 0
			var contentText string
			trimmedContent := bytes.TrimSpace(message.Content)
			if len(trimmedContent) > 0 && !bytes.Equal(trimmedContent, []byte("null")) {
				if err := json.Unmarshal(trimmedContent, &contentText); err != nil {
					if !messageHasTools {
						return nil, FailProviderStage(StageProtocol, "Copilot emitted an invalid assistant message")
					}
					contentText = extractCodexItemText("", trimmedContent)
				}
			}
			index, count := 0, 1
			if message.ChunkIndex != nil || message.ChunkCount != nil {
				if message.ChunkIndex == nil || message.ChunkCount == nil {
					return nil, FailProviderStage(StageProtocol, "Copilot omitted assistant-message chunk metadata")
				}
				index, count = *message.ChunkIndex, *message.ChunkCount
			}
			if index < 0 || count < 1 || index >= count || (count > 1 && message.APICallID == "") {
				return nil, FailProviderStage(StageProtocol, "Copilot emitted invalid assistant-message chunks")
			}
			if index == 0 {
				if nextChunk != chunkCount {
					return nil, FailProviderStage(StageProtocol, "Copilot replaced an incomplete assistant message")
				}
				apiCallID, nextChunk, chunkCount = message.APICallID, 0, count
			} else if index != nextChunk || count != chunkCount || message.APICallID != apiCallID {
				return nil, FailProviderStage(StageProtocol, "Copilot assistant-message chunks do not match")
			}
			response, phase, hasTools = []byte(contentText), message.Phase, messageHasTools
			nextChunk++
		case "result":
			if event.ExitCode == nil || *event.ExitCode != 0 || event.IsError {
				return nil, FailProviderStage(StageProcessFailed, "Copilot machine output did not confirm successful completion")
			}
			complete = true
		case "error", "session.error":
			return nil, FailProviderStage(StageProcessFailed, "Copilot machine output reported a failed invocation")
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, FailProviderStage(StageProtocol, "Copilot machine output exceeds its event size limit")
	}
	if !complete || nextChunk == 0 || nextChunk != chunkCount || hasTools || len(bytes.TrimSpace(response)) == 0 {
		return nil, FailProviderStage(StageReplyInvalid, "Copilot omitted a complete final assistant response")
	}
	if phase != "" && phase != "final_answer" {
		return nil, FailProviderStage(StageReplyInvalid, "Copilot did not finish in a final-answer phase")
	}
	if len(response) > 256<<10 {
		return nil, FailProviderStage(StageReplyInvalid, "Copilot final response exceeds its size limit")
	}
	return response, nil
}
