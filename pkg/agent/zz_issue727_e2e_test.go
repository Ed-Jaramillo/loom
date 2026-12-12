package agent_test

// Scratch reproduction for issue 727 (not committed): drive Agent.Chat with a
// mock LLM whose response puts a multibyte rune across the 500-byte preview
// cut, export through the real OTelTracer to a local OTLP/HTTP receiver, and
// check that the batch arrives and the event attribute is valid UTF-8.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/teradata-labs/loom/pkg/agent"
	"github.com/teradata-labs/loom/pkg/observability"
)

func TestIssue727_E2E_OTLPExport(t *testing.T) {
	var mu sync.Mutex
	var reqs int
	var preview string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req coltrace.ExportTraceServiceRequest
		if err := proto.Unmarshal(body, &req); err == nil {
			mu.Lock()
			reqs++
			for _, rs := range req.ResourceSpans {
				for _, ss := range rs.ScopeSpans {
					for _, sp := range ss.Spans {
						for _, ev := range sp.Events {
							if ev.Name != "turn.llm_response" {
								continue
							}
							for _, kv := range ev.Attributes {
								if kv.Key == "response_preview" {
									preview = kv.Value.GetStringValue()
								}
							}
						}
					}
				}
			}
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	tr, err := observability.NewOTelTracer(observability.OTelConfig{Endpoint: srv.URL + "/v1/traces", Timeout: 5 * time.Second})
	require.NoError(t, err)

	// 499 ASCII bytes, then a 3-byte rune at bytes 499..501: a 500-byte cut lands inside it.
	content := strings.Repeat("a", 499) + "世界"
	llm := &mockLLMProvider{name: "mock", model: "m", responses: []agent.LLMResponse{{Content: content, StopReason: "end_turn"}}}

	cfg := agent.DefaultConfig()
	cfg.PatternConfig = agent.DefaultPatternConfig()
	cfg.PatternConfig.UseLLMClassifier = false
	ag := agent.NewAgent(&mockBackend{}, llm, agent.WithTracer(tr), agent.WithConfig(cfg))

	_, err = ag.Chat(context.Background(), "s727", "hello")
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	flushErr := tr.Flush(ctx)
	_ = tr.Shutdown(ctx)

	mu.Lock()
	defer mu.Unlock()
	t.Logf("flush err: %v; export requests received: %d; preview len=%d valid=%v", flushErr, reqs, len(preview), utf8.ValidString(preview))
	require.NoError(t, flushErr)
	require.Greater(t, reqs, 0, "no OTLP batch reached the receiver")
	require.NotEmpty(t, preview, "turn.llm_response response_preview not exported")
	require.True(t, utf8.ValidString(preview))
	require.Equal(t, strings.Repeat("a", 499)+"...", preview)
}
