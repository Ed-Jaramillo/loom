package agent

import (
	"context"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	llmtypes "github.com/teradata-labs/loom/pkg/llm/types"
	"github.com/teradata-labs/loom/pkg/observability"
	"github.com/teradata-labs/loom/pkg/shuttle"
	"github.com/teradata-labs/loom/pkg/types"
)

type identityLLM struct{}

func (identityLLM) Chat(_ context.Context, _ []llmtypes.Message, _ []shuttle.Tool) (*llmtypes.LLMResponse, error) {
	return &llmtypes.LLMResponse{Content: "persisted answer", StopReason: "end_turn"}, nil
}

func (identityLLM) Name() string  { return "identity-test" }
func (identityLLM) Model() string { return "identity-test-model" }

func TestMessageSequenceFromID(t *testing.T) {
	cases := []struct {
		id   string
		want int64
	}{
		{"42", 42},
		{"", 0},
		{"not-a-row-id", 0},
		{"0", 0},
		{"-1", 0},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			assert.Equal(t, tc.want, MessageSequenceFromID(tc.id))
		})
	}
}

func TestLastPersistedMessageIdentity(t *testing.T) {
	session := &Session{ID: "sess-1", Messages: []types.Message{
		{ID: "10", Role: "user"},
		{ID: "not-a-row-id", Role: "assistant"},
		{ID: "12", Role: "assistant"},
		{ID: "", Role: "system"},
	}}
	id, seq := lastPersistedMessageIdentity(session)
	assert.Equal(t, "12", id)
	assert.Equal(t, int64(12), seq)

	assert.Equal(t, "", func() string { id, _ := lastPersistedMessageIdentity(nil); return id }())
	id, seq = lastPersistedMessageIdentity(&Session{ID: "sess-empty"})
	assert.Empty(t, id)
	assert.Zero(t, seq)
}

func TestChatProgressAndResponseCarryPersistedIdentity(t *testing.T) {
	store, err := NewSessionStore(filepath.Join(t.TempDir(), "s.db"), observability.NewNoOpTracer())
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	cfg := DefaultConfig()
	cfg.PatternConfig = DefaultPatternConfig()
	cfg.PatternConfig.UseLLMClassifier = false
	ag := NewAgent(
		&mockBackend{},
		identityLLM{},
		WithConfig(cfg),
		WithMemory(NewMemoryWithStore(store)),
	)

	var mu sync.Mutex
	var events []ProgressEvent
	resp, err := ag.ChatWithProgress(context.Background(), "sess-identity", "hello", func(e ProgressEvent) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, e)
	})
	require.NoError(t, err)
	require.NotNil(t, resp)

	msgs, err := store.LoadMessages(context.Background(), "sess-identity")
	require.NoError(t, err)
	require.NotEmpty(t, msgs)
	last := msgs[len(msgs)-1]
	assert.Equal(t, last.ID, resp.MessageID)
	assert.Equal(t, MessageSequenceFromID(last.ID), resp.Sequence)

	mu.Lock()
	defer mu.Unlock()
	require.NotEmpty(t, events)
	for i, e := range events {
		assert.NotEmpty(t, e.MessageID, "progress event %d has no persisted message identity", i)
		assert.Positive(t, e.Sequence, "progress event %d has no persisted sequence", i)
	}
}
