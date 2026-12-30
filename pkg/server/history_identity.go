package server

import (
	"encoding/json"
	"fmt"

	loomv1 "github.com/teradata-labs/loom/gen/go/loom/v1"
	"github.com/teradata-labs/loom/pkg/agent"
	"github.com/teradata-labs/loom/pkg/shuttle"
)

// ConvertMessages converts persisted session rows to their proto history form
// and attaches each role="tool" result to the assistant tool call it answers
// (matched by ToolUseID). The history snapshot a TUI renders after a turn uses
// the same records as the live stream, so tool calls and results must survive
// this conversion, not just the assistant's text.
func ConvertMessages(messages []agent.Message) []*loomv1.Message {
	protoMessages := make([]*loomv1.Message, 0, len(messages))
	callsByID := make(map[string]*loomv1.ToolCall)
	for i := range messages {
		m := &messages[i]
		pm := ConvertMessage(m)

		if m.Role == "tool" && m.ToolUseID != "" && m.ToolResult != nil {
			if call := callsByID[m.ToolUseID]; call != nil {
				call.ResultJson = toolResultJSON(m.ToolResult)
				call.Success = m.ToolResult.Success
				call.DurationMs = m.ToolResult.ExecutionTimeMs
				if m.ToolResult.Error != nil {
					call.Error = m.ToolResult.Error.Message
				}
			}
		}
		// Register this row's calls after matching tool rows so a result cannot
		// attach to a later call that happens to reuse an id.
		for j, call := range m.ToolCalls {
			if j < len(pm.ToolCalls) && call.ID != "" {
				callsByID[call.ID] = pm.ToolCalls[j]
			}
		}
		protoMessages = append(protoMessages, pm)
	}
	return protoMessages
}

// toolArgsJSON encodes a tool call's input map for the proto's args_json.
func toolArgsJSON(input map[string]interface{}) string {
	if len(input) == 0 {
		return ""
	}
	data, err := json.Marshal(input)
	if err != nil {
		return ""
	}
	return string(data)
}

// toolResultJSON renders a tool result as the JSON text the proto carries.
func toolResultJSON(result *shuttle.Result) string {
	if result == nil {
		return ""
	}
	if result.Success {
		if result.Data == nil {
			return "null"
		}
		if data, err := json.Marshal(result.Data); err == nil {
			return string(data)
		}
		return fmt.Sprint(result.Data)
	}
	if result.Error != nil {
		if data, err := json.Marshal(result.Error); err == nil {
			return string(data)
		}
		return result.Error.Message
	}
	return "null"
}
