package chat

import (
	"testing"

	"github.com/teradata-labs/loom/internal/app"
	"github.com/teradata-labs/loom/internal/message"
	"github.com/teradata-labs/loom/internal/session"
	"github.com/teradata-labs/loom/internal/tui/components/chat/messages"
)

func testHistoryMessage(id string, role message.Role, text string) message.Message {
	msg := message.NewMessage(id, "sess-1", role)
	msg.AddPart(message.ContentText{Text: text})
	return msg
}

func newHistoryTestList(t *testing.T) *messageListCmp {
	t.Helper()
	list, ok := New(&app.App{}).(*messageListCmp)
	if !ok {
		t.Fatal("New did not return a *messageListCmp")
	}
	list.session = session.Session{ID: "sess-1"}
	return list
}

func TestReplaceHistory_RendersPersistedRowsAndSyntheticRoles(t *testing.T) {
	list := newHistoryTestList(t)
	rows := []message.Message{
		testHistoryMessage("10", message.User, "hello"),
		testHistoryMessage("11", message.Assistant, "persisted answer"),
		testHistoryMessage("12", message.EmptyResponseRetry, "retry nudge"),
	}
	_ = list.replaceHistory(rows)
	items := list.listCmp.Items()
	if len(items) != 3 {
		t.Fatalf("rendered %d items, want 3", len(items))
	}
	gotRoles := make(map[message.Role]bool)
	for _, item := range items {
		if cmp, ok := item.(messages.MessageCmp); ok {
			gotRoles[cmp.GetMessage().Role] = true
		}
	}
	for _, role := range []message.Role{message.User, message.Assistant, message.EmptyResponseRetry} {
		if !gotRoles[role] {
			t.Errorf("snapshot did not render role %q", role)
		}
	}
}

func TestReplaceHistory_RendersPersistedToolCallsAndResults(t *testing.T) {
	list := newHistoryTestList(t)
	assistant := message.NewMessage("11", "sess-1", message.Assistant)
	assistant.AddPart(message.ToolCall{
		ID:        "11-tc-0",
		Name:      "search",
		Arguments: `{"q":"loom"}`,
		Input:     `{"q":"loom"}`,
		Finished:  true,
	})
	assistant.AddPart(message.ToolResult{
		ToolCallID: "11-tc-0",
		Content:    `"found it"`,
	})
	_ = list.replaceHistory([]message.Message{assistant})
	var toolCalls int
	for _, item := range list.listCmp.Items() {
		tc, ok := item.(messages.ToolCallCmp)
		if !ok {
			continue
		}
		toolCalls++
		if tc.GetToolCall().Name != "search" {
			t.Errorf("tool call name = %q, want search", tc.GetToolCall().Name)
		}
		if tc.GetToolResult().Content != `"found it"` {
			t.Errorf("tool result = %q, want the persisted result", tc.GetToolResult().Content)
		}
	}
	if toolCalls != 1 {
		t.Fatalf("rendered %d tool calls, want 1", toolCalls)
	}
}

func TestReplaceHistory_EmptyAndOtherSessionAreNoOps(t *testing.T) {
	list := newHistoryTestList(t)
	rows := []message.Message{testHistoryMessage("10", message.User, "hello")}
	_ = list.replaceHistory(rows)
	before := len(list.listCmp.Items())

	if cmd := list.replaceHistory(nil); cmd != nil {
		t.Error("empty snapshot returned a command, want no-op")
	}
	other := []message.Message{testHistoryMessage("11", message.User, "elsewhere")}
	other[0].SessionID = "sess-2"
	if cmd := list.replaceHistory(other); cmd != nil {
		t.Error("other-session snapshot returned a command, want no-op")
	}
	if got := len(list.listCmp.Items()); got != before {
		t.Errorf("no-op snapshot changed item count from %d to %d", before, got)
	}
}

func TestHistorySnapshotMsgReplacesList(t *testing.T) {
	list := newHistoryTestList(t)
	rows := []message.Message{
		testHistoryMessage("10", message.User, "hello"),
		testHistoryMessage("11", message.Assistant, "persisted answer"),
	}
	updated, _ := list.Update(HistorySnapshotMsg{Messages: rows})
	got, ok := updated.(*messageListCmp)
	if !ok {
		t.Fatalf("Update returned %T, want *messageListCmp", updated)
	}
	if items := got.listCmp.Items(); len(items) != 2 {
		t.Fatalf("history snapshot rendered %d items, want 2", len(items))
	}
}
