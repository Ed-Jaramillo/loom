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
	"go.uber.org/zap"
	"google.golang.org/grpc/metadata"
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
