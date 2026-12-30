package client

import (
	"context"
	"net"
	"sync"
	"testing"

	loomv1 "github.com/teradata-labs/loom/gen/go/loom/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

// cursorMockServer records the replay cursor a subscriber sends and returns
// one persisted message update before closing the stream.
type cursorMockServer struct {
	loomv1.UnimplementedLoomServiceServer

	mu       sync.Mutex
	requests []*loomv1.SubscribeToSessionRequest
}

func (s *cursorMockServer) SubscribeToSession(req *loomv1.SubscribeToSessionRequest, stream loomv1.LoomService_SubscribeToSessionServer) error {
	s.mu.Lock()
	s.requests = append(s.requests, req)
	s.mu.Unlock()
	return stream.Send(&loomv1.SessionUpdate{
		SessionId: req.GetSessionId(),
		UpdateType: &loomv1.SessionUpdate_NewMessage{
			NewMessage: &loomv1.NewMessageUpdate{
				Role:             "assistant",
				Content:          "persisted reply",
				MessageTimestamp: 1,
				MessageId:        "7",
				Sequence:         7,
			},
		},
	})
}

func setupCursorClient(t *testing.T) (*Client, *cursorMockServer) {
	t.Helper()
	lis := bufconn.Listen(1024 * 1024)
	stub := &cursorMockServer{}
	server := grpc.NewServer()
	loomv1.RegisterLoomServiceServer(server, stub)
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
	return Wrap(conn), stub
}

func TestSubscribeToSessionFromSendsReplayCursor(t *testing.T) {
	c, stub := setupCursorClient(t)
	var got []*loomv1.SessionUpdate
	err := c.SubscribeToSessionFrom(context.Background(), "sess-1", "agent-1", 42, func(u *loomv1.SessionUpdate) {
		got = append(got, u)
	})
	if err != nil {
		t.Fatalf("SubscribeToSessionFrom: %v", err)
	}
	if len(stub.requests) != 1 {
		t.Fatalf("server saw %d subscriptions, want 1", len(stub.requests))
	}
	if gotCursor := stub.requests[0].GetAfterSequence(); gotCursor != 42 {
		t.Errorf("after_sequence = %d, want 42", gotCursor)
	}
	if len(got) != 1 {
		t.Fatalf("received %d updates, want 1", len(got))
	}
	newMsg := got[0].GetNewMessage()
	if newMsg == nil {
		t.Fatal("update carried no new message")
	}
	if newMsg.GetMessageId() != "7" || newMsg.GetSequence() != 7 {
		t.Errorf("message identity = (%q, %d), want (\"7\", 7)", newMsg.GetMessageId(), newMsg.GetSequence())
	}
}

func TestSubscribeToSessionDefaultsToZeroCursor(t *testing.T) {
	c, stub := setupCursorClient(t)
	if err := c.SubscribeToSession(context.Background(), "sess-1", "agent-1", nil); err != nil {
		t.Fatalf("SubscribeToSession: %v", err)
	}
	if len(stub.requests) != 1 {
		t.Fatalf("server saw %d subscriptions, want 1", len(stub.requests))
	}
	if got := stub.requests[0].GetAfterSequence(); got != 0 {
		t.Errorf("default after_sequence = %d, want 0", got)
	}
}
