// Copyright 2026 Teradata
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
package agent

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	llmtypes "github.com/teradata-labs/loom/pkg/llm/types"
	"github.com/teradata-labs/loom/pkg/observability"
)

// previewAgent returns an agent whose model answers one turn with content and
// thinking, traced by tracer.
func previewAgent(tracer observability.Tracer, content, thinking string) *Agent {
	cfg := DefaultConfig()
	cfg.PatternConfig = DefaultPatternConfig()
	cfg.PatternConfig.UseLLMClassifier = false
	llm := &scriptedLLM{steps: []func(context.Context) (*llmtypes.LLMResponse, error){
		func(context.Context) (*llmtypes.LLMResponse, error) {
			return &llmtypes.LLMResponse{Content: content, Thinking: thinking}, nil
		},
	}}
	return NewAgent(&mockBackend{}, llm, WithConfig(cfg), WithTracer(tracer))
}

// llmResponseEvents returns the attributes of every turn.llm_response event.
func llmResponseEvents(spans []*observability.Span) []map[string]interface{} {
	var events []map[string]interface{}
	for _, sp := range spans {
		for _, ev := range sp.Events {
			if ev.Name == "turn.llm_response" {
				events = append(events, ev.Attributes)
			}
		}
	}
	return events
}

// TestTurnLLMResponseEventRedactsBeforeTruncation covers the event the
// conversation loop records for each model response. It cut the response at
// 500 bytes and the thinking text at 2000 bytes and left redaction to the
// exporter, so a value that crossed either cut was exported as a fragment
// that matched no pattern. The test puts a value across each cut and checks
// the event both as recorded and as an exporter with privacy on would send it.
func TestTurnLLMResponseEventRedactsBeforeTruncation(t *testing.T) {
	for name, tc := range map[string]struct{ value, fragment string }{
		"card number":   {"4111 1111 1111 1111", "4111"},
		"email address": {"jane.doe@example.com", "jane.doe"},
		"API key":       {"sk-ant-api03-abcdefghijklmnop1234567890", "sk-ant-"},
	} {
		t.Run(name, func(t *testing.T) {
			tail := " " + tc.value + " " + strings.Repeat("tail ", 400)
			content := strings.Repeat("a", 490) + tail
			thinking := strings.Repeat("b", 1990) + tail

			tracer := observability.NewMockTracer()
			_, err := previewAgent(tracer, content, thinking).Chat(context.Background(), "preview-"+name, "question")
			require.NoError(t, err)

			spans := tracer.GetSpans()
			exported := make([]*observability.Span, len(spans))
			for i, sp := range spans {
				exported[i] = observability.RedactSpan(sp, observability.PrivacyConfig{RedactCredentials: true, RedactPII: true})
			}
			for stage, events := range map[string][]map[string]interface{}{
				"recorded": llmResponseEvents(spans),
				"exported": llmResponseEvents(exported),
			} {
				require.Len(t, events, 1, "%s: one turn.llm_response event", stage)
				ev := events[0]
				for field, limit := range map[string]int{"response_preview": 500, "thinking": 2000} {
					got, ok := ev[field].(string)
					require.True(t, ok, "%s: %s is a string", stage, field)
					assert.NotContains(t, got, tc.fragment, "%s: %s kept a fragment of the value", stage, field)
					// The field's own limit and marker are unchanged.
					assert.Len(t, got, limit+len("..."), "%s: %s length", stage, field)
					assert.True(t, strings.HasSuffix(got, "..."), "%s: %s marker", stage, field)
				}
				assert.Equal(t, len(thinking), ev["thinking_length"], "%s: thinking_length is the full length", stage)
				assert.Equal(t, true, ev["has_content"], stage)
			}
		})
	}

	// Short text with no credential is recorded as it is.
	tracer := observability.NewMockTracer()
	_, err := previewAgent(tracer, "final answer: 3 rows", "compare the two tables").Chat(context.Background(), "preview-plain", "question")
	require.NoError(t, err)
	events := llmResponseEvents(tracer.GetSpans())
	require.Len(t, events, 1)
	assert.Equal(t, "final answer: 3 rows", events[0]["response_preview"])
	assert.Equal(t, "compare the two tables", events[0]["thinking"])
}

// capturingNoOpTracer is a NoOpTracer that keeps the spans it hands out, so a
// test can look at what was put on spans that are never exported.
type capturingNoOpTracer struct {
	*observability.NoOpTracer
	mu    sync.Mutex
	spans []*observability.Span
}

func (c *capturingNoOpTracer) StartSpan(ctx context.Context, name string, opts ...observability.SpanOption) (context.Context, *observability.Span) {
	ctx, span := c.NoOpTracer.StartSpan(ctx, name, opts...)
	c.mu.Lock()
	c.spans = append(c.spans, span)
	c.mu.Unlock()
	return ctx, span
}

func (c *capturingNoOpTracer) captured() []*observability.Span {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*observability.Span(nil), c.spans...)
}

// countPreviews counts the redacted content previews on spans: the preview
// attributes of agent.chat and graph_memory.recall and the content fields of
// turn.llm_response.
func countPreviews(spans []*observability.Span) int {
	n := 0
	for _, sp := range spans {
		for _, key := range []string{"message.preview", "response.preview", "recall.query"} {
			if _, ok := sp.Attributes[key]; ok {
				n++
			}
		}
	}
	for _, ev := range llmResponseEvents(spans) {
		for _, key := range []string{"thinking", "response_preview"} {
			if _, ok := ev[key]; ok {
				n++
			}
		}
	}
	return n
}

// TestAgentBuildsNoPreviewsWhenNotRecording counts the content previews the
// agent puts on its spans. Each one is redacted before it is bounded, so none
// may be built when the tracer drops its spans (NoOpTracer, the default when
// tracing is off). The count is taken from the spans rather than from a hook
// in the agent: the agent runs background goroutines, and a package-level
// hook replaced by a test would race with them under -race.
func TestAgentBuildsNoPreviewsWhenNotRecording(t *testing.T) {
	const content, thinking = "the answer is password=hunter2xyz", "weigh both options"

	dropped := &capturingNoOpTracer{NoOpTracer: observability.NewNoOpTracer()}
	resp, err := previewAgent(dropped, content, thinking).Chat(context.Background(), "no-preview", "question")
	require.NoError(t, err)
	require.Equal(t, content, resp.Content, "the turn itself is unaffected")

	spans := dropped.captured()
	require.NotEmpty(t, spans, "the agent still creates its spans")
	for _, sp := range spans {
		require.False(t, sp.IsRecording(), "span %s", sp.Name)
	}
	assert.Zero(t, countPreviews(spans), "content previews built for spans that are not exported")
	// The attributes that cost nothing are still set.
	events := llmResponseEvents(spans)
	require.Len(t, events, 1)
	assert.Equal(t, len(thinking), events[0]["thinking_length"])
	assert.Equal(t, true, events[0]["has_content"])

	// Control: a recording tracer gets the previews, redacted.
	recorded := observability.NewMockTracer()
	_, err = previewAgent(recorded, content, thinking).Chat(context.Background(), "with-preview", "question")
	require.NoError(t, err)
	assert.GreaterOrEqual(t, countPreviews(recorded.GetSpans()), 4, "message, response, thinking and response_preview")
	events = llmResponseEvents(recorded.GetSpans())
	require.Len(t, events, 1)
	assert.Equal(t, "the answer is password=[REDACTED]", events[0]["response_preview"])
}

// endedSpanTracer passes every call to a real tracer and keeps each span as
// the real tracer receives it in EndSpan, which is what that tracer exports.
type endedSpanTracer struct {
	observability.Tracer
	mu    sync.Mutex
	ended []*observability.Span
}

func (c *endedSpanTracer) EndSpan(span *observability.Span) {
	c.mu.Lock()
	c.ended = append(c.ended, span)
	c.mu.Unlock()
	c.Tracer.EndSpan(span)
}

func (c *endedSpanTracer) spans() []*observability.Span {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*observability.Span(nil), c.ended...)
}

// TestAgentPreviewsFollowTracerPrivacy checks the agent's content previews
// against the privacy settings of the OTelTracer that made the spans (issue
// 721): RedactPII=false keeps a 10-digit number that the phone pattern would
// replace, and AllowedAttributes keeps the named keys as they are. The OTLP
// endpoint is never reached: the spans are read as the tracer gets them.
func TestAgentPreviewsFollowTracerPrivacy(t *testing.T) {
	const (
		question = "rows after 1733500000?"
		content  = "42 rows after 1733500000, password=hunter2xyz"
		thinking = "filter on 1733500000"
	)
	redactedContent := "42 rows after [PHONE_REDACTED], password=[REDACTED]"

	cases := []struct {
		name    string
		privacy observability.PrivacyConfig
		want    map[string]string // attribute or event field -> value
	}{
		{
			name:    "RedactPII false",
			privacy: observability.PrivacyConfig{RedactCredentials: true},
			want: map[string]string{
				"message.preview":  question,
				"response.preview": "42 rows after 1733500000, password=[REDACTED]",
				"response_preview": "42 rows after 1733500000, password=[REDACTED]",
				"thinking":         thinking,
			},
		},
		{
			name:    "both rules on",
			privacy: observability.PrivacyConfig{RedactCredentials: true, RedactPII: true},
			want: map[string]string{
				"message.preview":  "rows after [PHONE_REDACTED]?",
				"response.preview": redactedContent,
				"response_preview": redactedContent,
				"thinking":         "filter on [PHONE_REDACTED]",
			},
		},
		{
			name: "AllowedAttributes",
			privacy: observability.PrivacyConfig{
				RedactCredentials: true, RedactPII: true,
				AllowedAttributes: []string{"message.preview", "response_preview"},
			},
			want: map[string]string{
				"message.preview":  question,
				"response.preview": redactedContent,
				"response_preview": content,
				"thinking":         "filter on [PHONE_REDACTED]",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			otel, err := observability.NewOTelTracer(observability.OTelConfig{
				Endpoint: "http://127.0.0.1:1/v1/traces",
				Insecure: true,
				Privacy:  tc.privacy,
			})
			require.NoError(t, err)
			t.Cleanup(func() { _ = otel.Shutdown(context.Background()) })
			tracer := &endedSpanTracer{Tracer: otel}

			_, err = previewAgent(tracer, content, thinking).Chat(context.Background(), "privacy-"+tc.name, question)
			require.NoError(t, err)

			spans := tracer.spans()
			got := map[string]string{}
			for _, sp := range spans {
				if sp.Name != "agent.chat" {
					continue
				}
				for _, key := range []string{"message.preview", "response.preview"} {
					if v, ok := sp.Attributes[key].(string); ok {
						got[key] = v
					}
				}
			}
			events := llmResponseEvents(spans)
			require.Len(t, events, 1)
			for _, key := range []string{"response_preview", "thinking"} {
				if v, ok := events[0][key].(string); ok {
					got[key] = v
				}
			}
			assert.Equal(t, tc.want, got)
		})
	}
}
