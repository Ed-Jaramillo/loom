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

package llm

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	llmtypes "github.com/teradata-labs/loom/pkg/llm/types"
	"github.com/teradata-labs/loom/pkg/observability"
)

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

// TestInstrumentedProvider_PreviewsFollowTracerPrivacy checks the LLM span
// previews against the privacy settings of the OTelTracer that made the span
// (issue 721). The OTLP endpoint is never reached: the spans are read as the
// tracer gets them, before export.
func TestInstrumentedProvider_PreviewsFollowTracerPrivacy(t *testing.T) {
	const (
		timestamp = "1733500000"           // 10 digits: the phone pattern matches it
		email     = "jane.doe@example.com" // PII
		secret    = "password=hunter2xyz"  // credential
	)
	userMessage := "at " + timestamp + " mail " + email + " with " + secret
	response := "done at " + timestamp
	thinking := "reply to " + email

	cases := []struct {
		name     string
		privacy  observability.PrivacyConfig
		message  string
		response string
		thinking string
	}{
		{
			name:     "both rules on",
			privacy:  observability.PrivacyConfig{RedactCredentials: true, RedactPII: true},
			message:  "at [PHONE_REDACTED] mail [EMAIL_REDACTED] with password=[REDACTED]",
			response: "done at [PHONE_REDACTED]",
			thinking: "reply to [EMAIL_REDACTED]",
		},
		{
			name:     "RedactPII false keeps PII and removes credentials",
			privacy:  observability.PrivacyConfig{RedactCredentials: true},
			message:  "at " + timestamp + " mail " + email + " with password=[REDACTED]",
			response: response,
			thinking: thinking,
		},
		{
			name:     "RedactCredentials false keeps credentials and removes PII",
			privacy:  observability.PrivacyConfig{RedactPII: true},
			message:  "at [PHONE_REDACTED] mail [EMAIL_REDACTED] with " + secret,
			response: "done at [PHONE_REDACTED]",
			thinking: "reply to [EMAIL_REDACTED]",
		},
		{
			name:     "both rules off",
			privacy:  observability.PrivacyConfig{},
			message:  userMessage,
			response: response,
			thinking: thinking,
		},
		{
			name: "AllowedAttributes bypasses redaction for the named keys only",
			privacy: observability.PrivacyConfig{
				RedactCredentials: true, RedactPII: true,
				AllowedAttributes: []string{"response.preview", "content"},
			},
			message:  "at [PHONE_REDACTED] mail [EMAIL_REDACTED] with password=[REDACTED]",
			response: response,
			thinking: thinking,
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

			base := &mockLLMProvider{
				name:  "test-provider",
				model: "test-model",
				response: &llmtypes.LLMResponse{
					Content:  response,
					Thinking: thinking,
					Usage:    llmtypes.Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15},
				},
			}
			msgs := []llmtypes.Message{{Role: "user", Content: userMessage}}
			_, err = NewInstrumentedProvider(base, tracer).Chat(context.Background(), msgs, nil)
			require.NoError(t, err)

			require.Len(t, tracer.ended, 1)
			span := tracer.ended[0]
			assert.Equal(t, tc.message, span.Attributes["message.preview"])
			assert.Equal(t, tc.response, span.Attributes["response.preview"])
			var got interface{}
			for _, ev := range span.Events {
				if ev.Name == "llm.thinking" {
					got = ev.Attributes["content"]
				}
			}
			assert.Equal(t, tc.thinking, got)
		})
	}
}
