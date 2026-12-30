package adapter

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	loomv1 "github.com/teradata-labs/loom/gen/go/loom/v1"
	"github.com/teradata-labs/loom/internal/message"
	"github.com/teradata-labs/loom/internal/pubsub"
	"github.com/teradata-labs/loom/pkg/tui/client"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

// recoveryServer is a fake Loom gRPC server for the live-stream recovery
// paths: it streams scripted progress (and may drop the stream), serves a
// persisted history, and drops the subscription once so the adapter must
// reconnect from its last observed cursor.
type recoveryServer struct {
	loomv1.UnimplementedLoomServiceServer

	mu             sync.Mutex
	streamProgress []*loomv1.WeaveProgress
	streamErr      error
	history        []*loomv1.Message
	historyErr     error
	subFirst       []*loomv1.SessionUpdate
	subSecond      []*loomv1.SessionUpdate
	subRequests    []*loomv1.SubscribeToSessionRequest
}

func (s *recoveryServer) StreamWeave(_ *loomv1.WeaveRequest, stream loomv1.LoomService_StreamWeaveServer) error {
	for _, p := range s.streamProgress {
		if err := stream.Send(p); err != nil {
			return err
		}
	}
	return s.streamErr
}

func (s *recoveryServer) GetConversationHistory(_ context.Context, req *loomv1.GetConversationHistoryRequest) (*loomv1.ConversationHistory, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.historyErr != nil {
		return nil, s.historyErr
	}
	return &loomv1.ConversationHistory{
		SessionId:  req.GetSessionId(),
		Messages:   s.history,
		TotalCount: int32(len(s.history)),
	}, nil
}

func (s *recoveryServer) SubscribeToSession(req *loomv1.SubscribeToSessionRequest, stream loomv1.LoomService_SubscribeToSessionServer) error {
	s.mu.Lock()
	s.subRequests = append(s.subRequests, req)
	call := len(s.subRequests)
	first := s.subFirst
	second := s.subSecond
	s.mu.Unlock()
	if call == 1 {
		for _, update := range first {
			if err := stream.Send(update); err != nil {
				return err
			}
		}
		return status.Error(codes.Unavailable, "subscription dropped")
	}
	for _, update := range second {
		if err := stream.Send(update); err != nil {
			return err
		}
	}
	<-stream.Context().Done()
	return stream.Context().Err()
}

func (s *recoveryServer) subscriptionRequests() []*loomv1.SubscribeToSessionRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*loomv1.SubscribeToSessionRequest, len(s.subRequests))
	copy(out, s.subRequests)
	return out
}

func setupRecoveryAdapter(t *testing.T, srv *recoveryServer) (*CoordinatorAdapter, chan tea.Msg) {
	t.Helper()
	lis := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	loomv1.RegisterLoomServiceServer(server, srv)
	go func() {
		if err := server.Serve(lis); err != nil {
			t.Logf("server error: %v", err)
		}
	}()
	t.Cleanup(server.Stop)

	conn, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.Dial()
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("create conn: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	events := make(chan tea.Msg, 100)
	ca := NewCoordinatorAdapter(client.Wrap(conn), events)
	t.Cleanup(ca.StopSubscriptions)
	return ca, events
}

// A dropped stream must still leave the TUI with the persisted rows it never
// rendered live, and the error notice must remain appended, not replace them.
func TestRunOnDroppedStreamEmitsPersistedHistory(t *testing.T) {
	srv := &recoveryServer{
		streamProgress: []*loomv1.WeaveProgress{{
			Stage:          loomv1.ExecutionStage_EXECUTION_STAGE_LLM_GENERATION,
			PartialContent: "partial answer",
			MessageId:      "11",
			Sequence:       11,
		}},
		streamErr: status.Error(codes.Unavailable, "stream dropped"),
		history: []*loomv1.Message{
			{Id: "10", Role: "user", Content: "hello", Sequence: 10},
			{Id: "11", Role: "assistant", Content: "partial answer", Sequence: 11},
			{Id: "12", Role: "empty_response_retry", Content: "retry nudge", Sequence: 12},
		},
	}
	ca, events := setupRecoveryAdapter(t, srv)
	ca.SetAgentID("regular-agent")

	if _, err := ca.Run(context.Background(), "sess-1", "hello"); err == nil {
		t.Fatal("Run succeeded, want the dropped-stream error")
	}

	var snapshot []message.Message
	var errEvent *pubsub.Event[message.Message]
	deadline := time.After(5 * time.Second)
	for snapshot == nil || errEvent == nil {
		select {
		case raw := <-events:
			switch ev := raw.(type) {
			case pubsub.Event[[]message.Message]:
				snapshot = ev.Payload
			case pubsub.Event[message.Message]:
				if fp := ev.Payload.FinishPart(); fp != nil && fp.Reason == message.FinishReasonError {
					e := ev
					errEvent = &e
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for recovery events: snapshot=%v error=%v", snapshot != nil, errEvent != nil)
		}
	}

	if len(snapshot) != 3 {
		t.Fatalf("snapshot has %d messages, want 3", len(snapshot))
	}
	wantIDs := []string{"10", "11", "12"}
	wantRoles := []message.Role{message.User, message.Assistant, message.EmptyResponseRetry}
	for i, m := range snapshot {
		if m.ID != wantIDs[i] || m.Role != wantRoles[i] {
			t.Errorf("snapshot[%d] = (%q, %q), want (%q, %q)", i, m.ID, m.Role, wantIDs[i], wantRoles[i])
		}
	}
	if got := snapshot[2].Content().Text; got != "retry nudge" {
		t.Errorf("synthetic snapshot content = %q, want %q", got, "retry nudge")
	}
	if errEvent.Type != pubsub.CreatedEvent {
		t.Errorf("error event type = %v, want CreatedEvent after a snapshot replaced the live list", errEvent.Type)
	}
	if !strings.HasSuffix(errEvent.Payload.ID, "-error") || !strings.Contains(errEvent.Payload.Content().Text, "stream dropped") {
		t.Errorf("error event = id %q content %q, want a distinct -error message carrying the stream error", errEvent.Payload.ID, errEvent.Payload.Content().Text)
	}
	if got := ca.sessionSequence("sess-1"); got != 12 {
		t.Errorf("cursor after snapshot = %d, want 12", got)
	}
}

// A coordinator's asynchronous subscription must reuse persisted message
// identities, render synthetic roles, and reconnect from its last cursor so
// no delivered message is replayed.
func TestCoordinatorSubscriptionReusesPersistedIDsAndReconnectsFromCursor(t *testing.T) {
	srv := &recoveryServer{
		subFirst: []*loomv1.SessionUpdate{
			{
				SessionId: "sess-1",
				UpdateType: &loomv1.SessionUpdate_NewMessage{
					NewMessage: &loomv1.NewMessageUpdate{
						Role: "assistant", Content: "async answer", MessageId: "21", Sequence: 21,
					},
				},
			},
			{
				SessionId: "sess-1",
				UpdateType: &loomv1.SessionUpdate_NewMessage{
					NewMessage: &loomv1.NewMessageUpdate{
						Role: "empty_response_retry", Content: "retry nudge", MessageId: "22", Sequence: 22,
					},
				},
			},
		},
	}
	ca, events := setupRecoveryAdapter(t, srv)
	ca.SetAgentID("worker-coordinator")

	if _, err := ca.Run(context.Background(), "sess-1", "hello"); err != nil {
		t.Fatalf("Run: %v", err)
	}

	var got []message.Message
	deadline := time.After(5 * time.Second)
	for len(got) < 2 {
		select {
		case raw := <-events:
			if ev, ok := raw.(pubsub.Event[message.Message]); ok {
				got = append(got, ev.Payload)
			}
		case <-deadline:
			t.Fatalf("timed out waiting for subscription messages, got %d", len(got))
		}
	}
	if got[0].ID != "21" || got[0].Role != message.Assistant {
		t.Errorf("assistant update = (%q, %q), want persisted id \"21\" and assistant", got[0].ID, got[0].Role)
	}
	if got[1].ID != "22" || got[1].Role != message.EmptyResponseRetry {
		t.Errorf("synthetic update = (%q, %q), want persisted id \"22\" and empty_response_retry", got[1].ID, got[1].Role)
	}

	deadline = time.After(5 * time.Second)
	for {
		reqs := srv.subscriptionRequests()
		if len(reqs) >= 2 {
			if gotCursor := reqs[1].GetAfterSequence(); gotCursor != 22 {
				t.Fatalf("reconnect after_sequence = %d, want 22 (the last delivered message)", gotCursor)
			}
			break
		}
		select {
		case <-deadline:
			t.Fatalf("subscription did not reconnect; %d requests seen", len(reqs))
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// A regular (non-coordinator) agent's dropped Weave stream must also have a
// session subscription that reconnects from the last sequence carried by
// WeaveProgress. This is the client-side cursor replay path for that stream.
func TestRunStartsCursorSubscriptionForNonCoordinatorAgent(t *testing.T) {
	srv := &recoveryServer{
		streamProgress: []*loomv1.WeaveProgress{{
			Stage:          loomv1.ExecutionStage_EXECUTION_STAGE_LLM_GENERATION,
			PartialContent: "partial",
			MessageId:      "11",
			Sequence:       11,
		}},
		streamErr: status.Error(codes.Unavailable, "stream dropped"),
		// The snapshot stops at sequence 10; cursor 11 can only come from
		// WeaveProgress, so this test genuinely exercises that path.
		history: []*loomv1.Message{{Id: "10", Role: "user", Content: "hello", Sequence: 10}},
	}
	ca, _ := setupRecoveryAdapter(t, srv)
	ca.SetAgentID("regular-agent")

	if _, err := ca.Run(context.Background(), "sess-1", "hello"); err == nil {
		t.Fatal("Run succeeded, want the dropped-stream error")
	}

	deadline := time.After(6 * time.Second)
	for {
		reqs := srv.subscriptionRequests()
		if len(reqs) > 0 && reqs[len(reqs)-1].GetAfterSequence() == 11 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("regular-agent session subscription did not send a cursor of 11; requests=%d", len(reqs))
		case <-time.After(50 * time.Millisecond):
		}
	}
	if got := ca.sessionSequence("sess-1"); got != 11 {
		t.Errorf("cursor = %d, want 11 after WeaveProgress sequence", got)
	}
}

// If the history snapshot fails after a dropped stream, rows the subscription
// suppressed while the stream was busy must be replayed from the cursor rather
// than skipped. The cursor must not advance for undelivered rows.
func TestDroppedStreamReplaysRowsWhenSnapshotFails(t *testing.T) {
	srv := &recoveryServer{
		streamProgress: []*loomv1.WeaveProgress{{
			Stage:          loomv1.ExecutionStage_EXECUTION_STAGE_LLM_GENERATION,
			PartialContent: "partial",
			MessageId:      "11",
			Sequence:       11,
		}},
		streamErr:  status.Error(codes.Unavailable, "stream dropped"),
		historyErr: errors.New("history unavailable"),
		subSecond: []*loomv1.SessionUpdate{{
			SessionId: "sess-1",
			UpdateType: &loomv1.SessionUpdate_NewMessage{
				NewMessage: &loomv1.NewMessageUpdate{
					Role: "assistant", Content: "missed answer", MessageId: "12", Sequence: 12,
				},
			},
		}},
	}
	ca, events := setupRecoveryAdapter(t, srv)
	ca.SetAgentID("regular-agent")

	if _, err := ca.Run(context.Background(), "sess-1", "hello"); err == nil {
		t.Fatal("Run succeeded, want the dropped-stream error")
	}

	var seenReplay int
	deadline := time.After(8 * time.Second)
	for {
		reqs := srv.subscriptionRequests()
		cursorSent := len(reqs) > 0 && reqs[len(reqs)-1].GetAfterSequence() == 11
		if cursorSent && seenReplay > 0 {
			break
		}
		select {
		case raw := <-events:
			ev, ok := raw.(pubsub.Event[message.Message])
			if !ok {
				continue
			}
			if ev.Payload.ID == "12" {
				seenReplay++
				if ev.Payload.Content().Text != "missed answer" {
					t.Errorf("replayed content = %q, want missed answer", ev.Payload.Content().Text)
				}
			}
		case <-deadline:
			t.Fatalf("did not replay the missed row after snapshot failure; requests=%d replayed=%d", len(reqs), seenReplay)
		}
	}
	if seenReplay != 1 {
		t.Errorf("replayed the missed row %d times, want once", seenReplay)
	}
	if got := ca.sessionSequence("sess-1"); got != 12 {
		t.Errorf("cursor = %d, want 12 after replay", got)
	}
}

func TestStopSubscriptionsCancelsAndForgetsEverySession(t *testing.T) {
	ca := NewCoordinatorAdapter(nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	ca.sessionSubscriptions["sess-1"] = cancel

	ca.StopSubscriptions()

	if len(ca.sessionSubscriptions) != 0 {
		t.Fatalf("StopSubscriptions left %d subscriptions", len(ca.sessionSubscriptions))
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("StopSubscriptions did not cancel the session subscription")
	}
}
