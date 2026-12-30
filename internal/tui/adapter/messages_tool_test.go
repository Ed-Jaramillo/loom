package adapter

import (
	"testing"

	loomv1 "github.com/teradata-labs/loom/gen/go/loom/v1"
)

func TestProtoToMessage_CarriesToolCallAndFailedResult(t *testing.T) {
	protoMessage := &loomv1.Message{
		Id:   "11",
		Role: "assistant",
		ToolCalls: []*loomv1.ToolCall{{
			Name:       "query",
			ArgsJson:   `{"sql":"select 1"}`,
			ResultJson: `{"error":"boom"}`,
			Success:    false,
			Error:      "boom",
			DurationMs: 9,
		}},
	}

	msg := ProtoToMessage(protoMessage, "sess-1")
	calls := msg.ToolCalls()
	results := msg.ToolResults()
	if len(calls) != 1 || calls[0].Name != "query" {
		t.Fatalf("tool calls = %+v, want one query call", calls)
	}
	if len(results) != 1 {
		t.Fatalf("tool results = %d, want 1", len(results))
	}
	if !results[0].IsError {
		t.Errorf("failed tool result IsError = false, want true")
	}
	if results[0].ToolCallID != calls[0].ID {
		t.Errorf("result ToolCallID = %q, want call id %q", results[0].ToolCallID, calls[0].ID)
	}
}
