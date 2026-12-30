package server

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	loomv1 "github.com/teradata-labs/loom/gen/go/loom/v1"
	"github.com/teradata-labs/loom/pkg/agent"
	"github.com/teradata-labs/loom/pkg/observability"
	"github.com/teradata-labs/loom/pkg/shuttle"
	"github.com/teradata-labs/loom/pkg/types"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type subscribeSessionStream struct {
	ctx    context.Context
	cancel context.CancelFunc
	want   int

	mu      sync.Mutex
	updates []*loomv1.SessionUpdate
}

func (s *subscribeSessionStream) Send(update *loomv1.SessionUpdate) error {
	s.mu.Lock()
	s.updates = append(s.updates, update)
	n := len(s.updates)
	s.mu.Unlock()
	if s.want > 0 && n >= s.want && s.cancel != nil {
		s.cancel()
	}
	return nil
}

func (s *subscribeSessionStream) Updates() []*loomv1.SessionUpdate {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*loomv1.SessionUpdate, len(s.updates))
	copy(out, s.updates)
	return out
}

func (s *subscribeSessionStream) Context() context.Context     { return s.ctx }
func (s *subscribeSessionStream) SendMsg(interface{}) error    { return nil }
func (s *subscribeSessionStream) RecvMsg(interface{}) error    { return nil }
func (s *subscribeSessionStream) SetHeader(metadata.MD) error  { return nil }
func (s *subscribeSessionStream) SendHeader(metadata.MD) error { return nil }
func (s *subscribeSessionStream) SetTrailer(metadata.MD)       {}

func newMessageIdentityServer(t *testing.T) (*MultiAgentServer, *agent.SessionStore) {
	t.Helper()
	srv, _, store := newMessageIdentityServerWithAgent(t)
	return srv, store
}

func persistedSequence(t *testing.T, id string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n <= 0 {
		t.Fatalf("persisted message id %q is not a sequence: %v", id, err)
	}
	return n
}

func TestStreamWeave_CompletionCarriesPersistedMessageIdentity(t *testing.T) {
	srv, store := newMessageIdentityServer(t)
	stream := &mockStreamWeaveStream{ctx: context.Background()}

	err := srv.StreamWeave(&loomv1.WeaveRequest{
		Query:     "hello",
		SessionId: "sess-stream-identity",
	}, stream)
	if err != nil {
		t.Fatalf("StreamWeave: %v", err)
	}
	if len(stream.progress) == 0 {
		t.Fatal("no progress events")
	}

	msgs, err := store.LoadMessages(context.Background(), "sess-stream-identity")
	if err != nil {
		t.Fatalf("LoadMessages: %v", err)
	}
	if len(msgs) < 2 {
		t.Fatalf("expected user and assistant messages, got %d", len(msgs))
	}
	final := msgs[len(msgs)-1]

	last := stream.progress[len(stream.progress)-1]
	if last.Stage != loomv1.ExecutionStage_EXECUTION_STAGE_COMPLETED {
		t.Fatalf("last stage = %v, want COMPLETED", last.Stage)
	}
	if last.MessageId != final.ID {
		t.Errorf("completion message_id = %q, want %q", last.MessageId, final.ID)
	}
	if last.Sequence != persistedSequence(t, final.ID) {
		t.Errorf("completion sequence = %d, want %d", last.Sequence, persistedSequence(t, final.ID))
	}
	for i, event := range stream.progress {
		if event.MessageId == "" || event.Sequence <= 0 {
			t.Errorf("progress[%d] stage=%v missing persisted identity: id=%q seq=%d",
				i, event.Stage, event.MessageId, event.Sequence)
		}
	}
}

func TestWeave_ResponseCarriesPersistedMessageIdentity(t *testing.T) {
	srv, store := newMessageIdentityServer(t)
	resp, err := srv.Weave(context.Background(), &loomv1.WeaveRequest{
		Query:     "hello",
		SessionId: "sess-weave-identity",
	})
	if err != nil {
		t.Fatalf("Weave: %v", err)
	}
	msgs, err := store.LoadMessages(context.Background(), "sess-weave-identity")
	if err != nil {
		t.Fatalf("LoadMessages: %v", err)
	}
	if len(msgs) < 2 {
		t.Fatalf("expected user and assistant messages, got %d", len(msgs))
	}
	final := msgs[len(msgs)-1]
	if resp.MessageId != final.ID || resp.Sequence != persistedSequence(t, final.ID) {
		t.Errorf("Weave identity = (%q, %d), want (%q, %d)",
			resp.MessageId, resp.Sequence, final.ID, persistedSequence(t, final.ID))
	}
}

// dropCompleteStream delivers every progress event except COMPLETED, simulating
// a client that lost the terminal event while the server persisted the turn.
type dropCompleteStream struct {
	*mockStreamWeaveStream
}

func (s *dropCompleteStream) Send(p *loomv1.WeaveProgress) error {
	if p.Stage == loomv1.ExecutionStage_EXECUTION_STAGE_COMPLETED {
		return status.Error(codes.Unavailable, "completion dropped")
	}
	return s.mockStreamWeaveStream.Send(p)
}

// Dropping COMPLETED must still leave the final persisted rows recoverable
// from the last sequence seen before the drop: reconnecting with that cursor
// returns exactly the rows after it, once, matching persisted history.
func TestStreamWeave_DroppedCompletionReplaysMissedRowsFromCursor(t *testing.T) {
	srv, _, store := newMessageIdentityServerWithAgent(t)
	stream := &dropCompleteStream{mockStreamWeaveStream: &mockStreamWeaveStream{ctx: context.Background()}}
	sessionID := "sess-drop-completion"

	if err := srv.StreamWeave(&loomv1.WeaveRequest{Query: "hello", SessionId: sessionID}, stream); err == nil {
		t.Fatal("StreamWeave succeeded, want the dropped COMPLETED error")
	}
	var cursor int64
	for _, event := range stream.progress {
		if event.Sequence > cursor {
			cursor = event.Sequence
		}
	}
	if cursor == 0 {
		t.Fatal("no progress event carried a cursor before the drop")
	}

	// An intermediate synthetic row persisted without a live event represents
	// the rows a client misses; it shares the same global id sequence.
	if err := store.SaveMessage(context.Background(), sessionID, &agent.Message{
		Role:      "empty_response_retry",
		Content:   "retry nudge",
		Timestamp: time.Now(),
	}, false); err != nil {
		t.Fatalf("SaveMessage synthetic: %v", err)
	}
	messages, err := store.LoadMessages(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("LoadMessages: %v", err)
	}
	var missed []agent.Message
	for i := range messages {
		if agent.MessageSequenceFromID(messages[i].ID) > cursor {
			missed = append(missed, messages[i])
		}
	}
	if len(missed) == 0 {
		t.Fatal("drop test left no persisted rows after the cursor")
	}
	last := missed[len(missed)-1]
	if last.Role != "empty_response_retry" {
		t.Fatalf("last missed row role = %q, want the synthetic row", last.Role)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	replay := &subscribeSessionStream{ctx: ctx, cancel: cancel, want: len(missed)}
	if err := srv.SubscribeToSession(&loomv1.SubscribeToSessionRequest{
		SessionId:     sessionID,
		AfterSequence: cursor,
	}, replay); err != nil && err != context.Canceled {
		t.Fatalf("SubscribeToSession: %v", err)
	}
	updates := replay.Updates()
	if len(updates) != len(missed) {
		t.Fatalf("replayed %d updates, want %d", len(updates), len(missed))
	}
	seen := make(map[string]bool)
	for i, update := range updates {
		newMsg := update.GetNewMessage()
		if newMsg == nil {
			t.Fatalf("update[%d] has no new_message", i)
		}
		wantSeq := agent.MessageSequenceFromID(missed[i].ID)
		if newMsg.MessageId != missed[i].ID || newMsg.Sequence != wantSeq {
			t.Errorf("update[%d] identity = (%q, %d), want (%q, %d)", i, newMsg.MessageId, newMsg.Sequence, missed[i].ID, wantSeq)
		}
		if newMsg.Content != missed[i].Content {
			t.Errorf("update[%d] content = %q, want %q", i, newMsg.Content, missed[i].Content)
		}
		if seen[newMsg.MessageId] {
			t.Errorf("message %q replayed twice", newMsg.MessageId)
		}
		seen[newMsg.MessageId] = true
	}
}

// A failing turn must still end with a server FAILED event that names the last
// persisted row, and its sequence must never move backwards or disappear after
// a persisted event. The agent's own StageFailed event is forwarded first; the
// server's terminal FAILED event is the one a client treats as the last stream
// event and cursor.
func TestStreamWeave_FailedTerminalCarriesPersistedIdentity(t *testing.T) {
	builders := []struct {
		name  string
		build func(*agent.Agent, *agent.SessionStore) loomv1.LoomServiceServer
	}{
		{
			name: "multi",
			build: func(ag *agent.Agent, store *agent.SessionStore) loomv1.LoomServiceServer {
				srv := NewMultiAgentServer(map[string]*agent.Agent{"default": ag}, store)
				srv.SetLogger(zap.NewNop())
				return srv
			},
		},
		{
			name: "single",
			build: func(ag *agent.Agent, store *agent.SessionStore) loomv1.LoomServiceServer {
				return NewServer(ag, store)
			},
		},
	}
	for _, tc := range builders {
		t.Run(tc.name, func(t *testing.T) {
			store, err := agent.NewSessionStore(":memory:", observability.NewNoOpTracer())
			if err != nil {
				t.Fatalf("new session store: %v", err)
			}
			t.Cleanup(func() { _ = store.Close() })
			ag := agent.NewAgent(
				&mockBackend{},
				failingLLM{},
				agent.WithMemory(agent.NewMemoryWithStore(store)),
			)
			srv := tc.build(ag, store)
			sessionID := "sess-failed-" + tc.name
			stream := &mockStreamWeaveStream{ctx: context.Background()}

			err = srv.StreamWeave(&loomv1.WeaveRequest{Query: "hello", SessionId: sessionID}, stream)
			if err == nil {
				t.Fatal("StreamWeave succeeded, want the failing LLM error")
			}
			if len(stream.progress) == 0 {
				t.Fatal("no progress events on failed turn")
			}
			msgs, loadErr := store.LoadMessages(context.Background(), sessionID)
			if loadErr != nil {
				t.Fatalf("LoadMessages: %v", loadErr)
			}
			if len(msgs) == 0 {
				t.Fatal("failed turn persisted no rows")
			}
			final := msgs[len(msgs)-1]
			last := stream.progress[len(stream.progress)-1]
			if last.Stage != loomv1.ExecutionStage_EXECUTION_STAGE_FAILED {
				t.Fatalf("terminal stage = %v, want FAILED", last.Stage)
			}
			if last.MessageId != final.ID || last.Sequence != persistedSequence(t, final.ID) {
				t.Errorf("terminal FAILED identity = (%q, %d), want (%q, %d)",
					last.MessageId, last.Sequence, final.ID, persistedSequence(t, final.ID))
			}
			var lastSeq int64
			seenPositive := false
			for i, event := range stream.progress {
				if event.Sequence > 0 {
					seenPositive = true
					if event.Sequence < lastSeq {
						t.Errorf("progress[%d] sequence = %d, went backwards from %d", i, event.Sequence, lastSeq)
					}
					lastSeq = event.Sequence
				} else if seenPositive {
					t.Errorf("progress[%d] lost its persisted sequence after %d", i, lastSeq)
				}
			}
			if lastSeq == 0 {
				t.Error("no progress event carried a persisted sequence")
			}
		})
	}
}

// History must retain tool calls and match each tool result row to the
// assistant tool call by ToolUseID, so a live history snapshot renders the same
// tool-call detail as the live stream.
func TestConvertMessages_AttachesToolCallsAndResults(t *testing.T) {
	messages := []agent.Message{
		{ID: "40", Role: "user", Content: "find it"},
		{
			ID:   "41",
			Role: "assistant",
			ToolCalls: []agent.ToolCall{{
				ID:    "call-1",
				Name:  "search",
				Input: map[string]interface{}{"q": "loom"},
			}},
		},
		{
			ID:        "42",
			Role:      "tool",
			ToolUseID: "call-1",
			ToolResult: &shuttle.Result{
				Success:         true,
				Data:            "found it",
				ExecutionTimeMs: 12,
			},
		},
		{ID: "43", Role: "assistant", Content: "answer"},
	}

	got := convertMessages(messages)
	if len(got) != len(messages) {
		t.Fatalf("ConvertMessages returned %d rows, want %d", len(got), len(messages))
	}
	if got[0].Sequence != 40 || got[3].Sequence != 43 {
		t.Errorf("history sequences = (%d, %d), want (40, 43)", got[0].Sequence, got[3].Sequence)
	}
	call := got[1].ToolCalls
	if len(call) != 1 {
		t.Fatalf("assistant tool calls = %d, want 1", len(call))
	}
	if call[0].Name != "search" || call[0].ArgsJson == "" {
		t.Errorf("tool call = (%q, %q), want name and args JSON", call[0].Name, call[0].ArgsJson)
	}
	if call[0].ResultJson == "" || !call[0].Success || call[0].DurationMs != 12 {
		t.Errorf("tool result = (json=%q success=%v duration=%d), want matched result", call[0].ResultJson, call[0].Success, call[0].DurationMs)
	}
}

func TestConvertMessages_FailedAndOversizedToolResults(t *testing.T) {
	messages := []agent.Message{
		{
			ID:   "50",
			Role: "assistant",
			ToolCalls: []agent.ToolCall{
				{ID: "call-fail", Name: "query", Input: map[string]interface{}{"sql": "select 1"}},
				{ID: "call-big", Name: "query", Input: map[string]interface{}{"sql": "select 2"}},
			},
		},
		{
			ID:        "51",
			Role:      "tool",
			ToolUseID: "call-fail",
			ToolResult: &shuttle.Result{
				Success: false,
				Error:   &shuttle.Error{Code: "E_QUERY", Message: "boom"},
			},
		},
		{
			// Oversized result: the store clears ToolResult but keeps bounded content.
			ID:        "52",
			Role:      "tool",
			ToolUseID: "call-big",
			Content:   "large bounded result",
		},
	}

	got := convertMessages(messages)
	calls := got[0].ToolCalls
	if len(calls) != 2 {
		t.Fatalf("assistant tool calls = %d, want 2", len(calls))
	}
	if calls[0].Success || calls[0].ResultJson == "" || calls[0].Error != "boom" {
		t.Errorf("failed result = (success=%v json=%q error=%q), want error state", calls[0].Success, calls[0].ResultJson, calls[0].Error)
	}
	if !calls[1].Success || calls[1].ResultJson != "large bounded result" {
		t.Errorf("oversized result = (success=%v json=%q), want bounded content attached", calls[1].Success, calls[1].ResultJson)
	}
}

func TestResponseIdentityFallsBackToLastPersisted(t *testing.T) {
	last := types.PersistedMessageRef{MessageID: "9", Sequence: 9}

	var completed loomv1.WeaveProgress
	applyResponseIdentityOrLast(&completed, &agent.Response{}, last)
	if completed.MessageId != "9" || completed.Sequence != 9 {
		t.Errorf("empty response identity fallback = (%q, %d), want (\"9\", 9)", completed.MessageId, completed.Sequence)
	}

	var withFinal loomv1.WeaveProgress
	applyResponseIdentityOrLast(&withFinal, &agent.Response{MessageID: "10", Sequence: 10}, last)
	if withFinal.MessageId != "10" || withFinal.Sequence != 10 {
		t.Errorf("final response identity = (%q, %d), want (\"10\", 10)", withFinal.MessageId, withFinal.Sequence)
	}

	var unary loomv1.WeaveResponse
	applyResponseIdentityToWeaveResponseOrLast(&unary, &agent.Response{}, last)
	if unary.MessageId != "9" || unary.Sequence != 9 {
		t.Errorf("unary fallback = (%q, %d), want (\"9\", 9)", unary.MessageId, unary.Sequence)
	}
}

func TestGetConversationHistory_CarriesToolCallsAndResults(t *testing.T) {
	srv, ag, store := newMessageIdentityServerWithAgent(t)
	ctx := context.Background()
	const sessionID = "sess-history-tools"
	if _, err := ag.Chat(ctx, sessionID, "hello"); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if err := store.SaveMessage(ctx, sessionID, &agent.Message{
		Role: "assistant",
		ToolCalls: []agent.ToolCall{{
			ID:    "call-history",
			Name:  "query",
			Input: map[string]interface{}{"sql": "select 1"},
		}},
		Timestamp: time.Now(),
	}, false); err != nil {
		t.Fatalf("SaveMessage assistant: %v", err)
	}
	if err := store.SaveMessage(ctx, sessionID, &agent.Message{
		Role:      "tool",
		ToolUseID: "call-history",
		ToolResult: &shuttle.Result{
			Success:         true,
			Data:            "rows",
			ExecutionTimeMs: 7,
		},
		Timestamp: time.Now(),
	}, false); err != nil {
		t.Fatalf("SaveMessage tool: %v", err)
	}

	history, err := srv.GetConversationHistory(ctx, &loomv1.GetConversationHistoryRequest{SessionId: sessionID})
	if err != nil {
		t.Fatalf("GetConversationHistory: %v", err)
	}
	var call *loomv1.ToolCall
	for _, m := range history.Messages {
		for _, tc := range m.ToolCalls {
			if tc.Name == "query" {
				call = tc
			}
		}
	}
	if call == nil {
		t.Fatal("history did not carry the assistant tool call")
	}
	if call.ArgsJson == "" || call.ResultJson == "" || !call.Success || call.DurationMs != 7 {
		t.Errorf("history tool call = (args=%q result=%q success=%v duration=%d), want attached result", call.ArgsJson, call.ResultJson, call.Success, call.DurationMs)
	}
}

func TestSubscribeToSession_ReplaysAfterCursorWithoutDuplicates(t *testing.T) {
	srv, ag, store := newMessageIdentityServerWithAgent(t)
	if _, err := ag.Chat(context.Background(), "sess-replay", "hello"); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	msgs, err := store.LoadMessages(context.Background(), "sess-replay")
	if err != nil {
		t.Fatalf("LoadMessages: %v", err)
	}
	if len(msgs) < 2 {
		t.Fatalf("expected user and assistant messages, got %d", len(msgs))
	}
	cursor := persistedSequence(t, msgs[0].ID)
	want := msgs[1]

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream := &subscribeSessionStream{ctx: ctx, cancel: cancel, want: 1}
	err = srv.SubscribeToSession(&loomv1.SubscribeToSessionRequest{
		SessionId:     "sess-replay",
		AfterSequence: cursor,
	}, stream)
	if err != nil && err != context.Canceled {
		t.Fatalf("SubscribeToSession: %v", err)
	}
	updates := stream.Updates()
	if len(updates) != 1 {
		t.Fatalf("replayed %d updates, want 1", len(updates))
	}
	update := updates[0].GetNewMessage()
	if update == nil {
		t.Fatal("update has no new_message")
	}
	if update.MessageId != want.ID || update.Sequence != persistedSequence(t, want.ID) {
		t.Errorf("replayed identity = (%q, %d), want (%q, %d)",
			update.MessageId, update.Sequence, want.ID, persistedSequence(t, want.ID))
	}

	// Reconnecting at the last seen sequence must not replay anything again.
	noReplayCtx, noReplayCancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer noReplayCancel()
	noReplay := &subscribeSessionStream{ctx: noReplayCtx, cancel: noReplayCancel}
	_ = srv.SubscribeToSession(&loomv1.SubscribeToSessionRequest{
		SessionId:     "sess-replay",
		AfterSequence: persistedSequence(t, want.ID),
	}, noReplay)
	if got := noReplay.Updates(); len(got) != 0 {
		t.Fatalf("reconnect at last sequence replayed %d updates, want 0", len(got))
	}
}

func TestSubscribeToSession_SendsNewPersistedMessageAfterCursor(t *testing.T) {
	srv, ag, store := newMessageIdentityServerWithAgent(t)
	if _, err := ag.Chat(context.Background(), "sess-live", "hello"); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	msgs, err := store.LoadMessages(context.Background(), "sess-live")
	if err != nil {
		t.Fatalf("LoadMessages: %v", err)
	}
	if len(msgs) == 0 {
		t.Fatal("no messages after Chat")
	}
	cursor := persistedSequence(t, msgs[len(msgs)-1].ID)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream := &subscribeSessionStream{ctx: ctx, cancel: cancel, want: 1}
	go func() {
		time.Sleep(100 * time.Millisecond)
		_ = store.SaveMessage(context.Background(), "sess-live", &agent.Message{
			Role:      "assistant",
			Content:   "late persisted message",
			Timestamp: time.Now(),
		}, false)
	}()
	err = srv.SubscribeToSession(&loomv1.SubscribeToSessionRequest{
		SessionId:     "sess-live",
		AfterSequence: cursor,
	}, stream)
	if err != nil && err != context.Canceled {
		t.Fatalf("SubscribeToSession: %v", err)
	}
	updates := stream.Updates()
	if len(updates) != 1 {
		t.Fatalf("live updates = %d, want 1", len(updates))
	}
	update := updates[0].GetNewMessage()
	if update == nil || update.Content != "late persisted message" {
		t.Fatalf("live update = %+v, want the persisted message", update)
	}
	if update.Sequence <= cursor || update.MessageId == "" {
		t.Errorf("live identity = (%q, %d), want sequence > %d", update.MessageId, update.Sequence, cursor)
	}
}

// A sequence gap from another session's rows (or folded rows) is not a missed
// message: the cursor is the persisted row id, and replay must still deliver
// every same-session row after the last seen sequence exactly once.
func TestSubscribeToSession_CursorSurvivesOtherSessionSequenceGaps(t *testing.T) {
	srv, ag, store := newMessageIdentityServerWithAgent(t)
	ctx := context.Background()
	if _, err := ag.Chat(ctx, "sess-gap", "hello"); err != nil {
		t.Fatalf("Chat sess-gap: %v", err)
	}
	// Another session consumes message ids between two rows of sess-gap.
	if _, err := ag.Chat(ctx, "sess-other", "hello"); err != nil {
		t.Fatalf("Chat sess-other: %v", err)
	}
	if err := store.SaveMessage(ctx, "sess-gap", &agent.Message{
		Role:      "assistant",
		Content:   "after other session",
		Timestamp: time.Now(),
	}, false); err != nil {
		t.Fatalf("SaveMessage: %v", err)
	}
	msgs, err := store.LoadMessages(ctx, "sess-gap")
	if err != nil {
		t.Fatalf("LoadMessages: %v", err)
	}
	if len(msgs) < 3 {
		t.Fatalf("sess-gap has %d rows, want at least 3", len(msgs))
	}
	previous := persistedSequence(t, msgs[len(msgs)-2].ID)
	want := msgs[len(msgs)-1]
	wantSeq := persistedSequence(t, want.ID)
	if wantSeq <= previous+1 {
		t.Fatalf("test setup produced no sequence gap: previous=%d next=%d", previous, wantSeq)
	}

	streamCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream := &subscribeSessionStream{ctx: streamCtx, cancel: cancel, want: 1}
	if err := srv.SubscribeToSession(&loomv1.SubscribeToSessionRequest{
		SessionId:     "sess-gap",
		AfterSequence: previous,
	}, stream); err != nil && err != context.Canceled {
		t.Fatalf("SubscribeToSession: %v", err)
	}
	updates := stream.Updates()
	if len(updates) != 1 {
		t.Fatalf("replayed %d updates, want 1", len(updates))
	}
	update := updates[0].GetNewMessage()
	if update == nil {
		t.Fatal("update has no new_message")
	}
	if update.MessageId != want.ID || update.Sequence != wantSeq {
		t.Errorf("replayed identity = (%q, %d), want (%q, %d)", update.MessageId, update.Sequence, want.ID, wantSeq)
	}
}

func newMessageIdentityServerWithAgent(t *testing.T) (*MultiAgentServer, *agent.Agent, *agent.SessionStore) {
	t.Helper()
	store, err := agent.NewSessionStore(":memory:", observability.NewNoOpTracer())
	if err != nil {
		t.Fatalf("new session store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ag := agent.NewAgent(
		&mockBackend{},
		&mockLLMProvider{responses: []string{"hello from loom"}},
		agent.WithMemory(agent.NewMemoryWithStore(store)),
	)
	srv := NewMultiAgentServer(map[string]*agent.Agent{"default": ag}, store)
	srv.SetLogger(zap.NewNop())
	return srv, ag, store
}
