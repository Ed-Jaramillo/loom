// Copyright 2026 Teradata
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package agent

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	llmtypes "github.com/teradata-labs/loom/pkg/llm/types"
	"github.com/teradata-labs/loom/pkg/observability"
	"github.com/teradata-labs/loom/pkg/shuttle"
)

func requireRecordedSpan(t *testing.T, tracer *observability.MockTracer, name string) *observability.Span {
	t.Helper()
	spans := tracer.GetSpansByName(name)
	require.Len(t, spans, 1, "expected exactly one %s span", name)
	return spans[0]
}

// The recorded hierarchy, rather than timestamp proximity, must be sufficient
// for IDE viewers and external OTLP consumers to reconstruct each tool call.
func TestTraceParentage_ConversationLoopAndToolExecution(t *testing.T) {
	tracer := observability.NewMockTracer()
	llm := &mockToolCallingLLM{
		responses: []mockLLMResponse{
			{toolCalls: []llmtypes.ToolCall{{
				ID: "call-parentage", Name: "parentage_probe", Input: map[string]interface{}{"q": "x"},
			}}},
			{content: "done"},
		},
	}
	cfg := DefaultConfig()
	cfg.PatternConfig = DefaultPatternConfig()
	cfg.PatternConfig.UseLLMClassifier = false
	ag := NewAgent(&mockBackend{}, llm, WithConfig(cfg), WithTracer(tracer))
	ag.RegisterTool(&shuttle.MockTool{
		MockName: "parentage_probe", MockDescription: "Test recorded span nesting", MockBackend: "test",
		MockExecute: func(ctx context.Context, _ map[string]interface{}) (*shuttle.Result, error) {
			_, inner := tracer.StartSpan(ctx, "test.tool.inner")
			tracer.EndSpan(inner)
			return &shuttle.Result{Success: true, Data: "ok"}, nil
		},
	})
	_, err := ag.Chat(context.Background(), "trace-parentage", "use the tool")
	require.NoError(t, err)

	chat := requireRecordedSpan(t, tracer, "agent.chat")
	loop := requireRecordedSpan(t, tracer, "agent.conversation_loop")
	tool := requireRecordedSpan(t, tracer, "agent.tool_execution")
	inner := requireRecordedSpan(t, tracer, "test.tool.inner")
	require.Equal(t, chat.SpanID, loop.ParentID, "conversation must belong to chat")
	require.Equal(t, loop.SpanID, tool.ParentID, "tool must belong to conversation")
	require.Equal(t, tool.SpanID, inner.ParentID, "tool's nested operation must belong to the tool")
	require.Equal(t, chat.TraceID, inner.TraceID, "all four spans belong to the same trace")
	for _, llm := range tracer.GetSpansByName(observability.SpanLLMCompletion) {
		require.Equal(t, loop.SpanID, llm.ParentID, "provider call belongs under the conversation loop")
	}
}

// Child contexts must preserve the application-level session and trajectory
// attribution, and each child must be independently scoped for parallel work.
func TestWithSpanContext_PreservesTurnValuesAndIndependentChildren(t *testing.T) {
	tracer := observability.NewMockTracer()
	type userKey struct{}
	parent := &agentContext{
		Context: context.WithValue(context.Background(), userKey{}, "alice"),
		session: &Session{ID: "session-one"},
		tracer:  tracer, turnIndex: 12, userMessage: "hello",
	}
	parentCtx, root := tracer.StartSpan(parent, "test.root")
	first := withSpanContext(parent, parentCtx)
	require.Equal(t, "alice", first.Value(userKey{}))
	require.Equal(t, parent.Session(), first.Session())
	require.Equal(t, int64(12), first.(interface{ TurnIndex() int64 }).TurnIndex())
	require.Equal(t, "hello", first.(interface{ UserMessage() string }).UserMessage())

	secondCtx, second := tracer.StartSpan(parent, "test.other")
	other := withSpanContext(parent, secondCtx)
	_, child1 := tracer.StartSpan(first, "test.child.one")
	_, child2 := tracer.StartSpan(other, "test.child.two")
	require.Equal(t, root.SpanID, child1.ParentID)
	require.Equal(t, second.SpanID, child2.ParentID)
	require.NotEqual(t, child1.ParentID, child2.ParentID, "a sibling must not inherit another sibling's span")

	// The real agent may wrap a Context with values used for trajectories or
	// a tool's advertised projection; the fallback must not discard those.
	wrapped := &contextWithValue{Context: parent, key: "trajectory-marker", val: "kept"}
	traceCtx, wrapperSpan := tracer.StartSpan(wrapped, "test.wrapper")
	childContext := withSpanContext(wrapped, traceCtx)
	require.Equal(t, "kept", childContext.Value("trajectory-marker"))
	require.Equal(t, "alice", childContext.Value(userKey{}))
	_, nested := tracer.StartSpan(childContext, "test.wrapper.child")
	require.Equal(t, wrapperSpan.SpanID, nested.ParentID)
}
