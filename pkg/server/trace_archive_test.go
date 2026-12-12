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

package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	loomv1 "github.com/teradata-labs/loom/gen/go/loom/v1"
	"github.com/teradata-labs/loom/pkg/observability"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestGetTrace_ArchiveFallback(t *testing.T) {
	archive := `{"trace_id":"t1","session_id":"s1","span":{"id":"child","parentId":"root","name":"llm","startTimeUs":"2000","durationUs":"3000","status":"ok","attributes":{"llm.model":"m"}}}
{"trace_id":"t1","span":{"id":"root","name":"agent","startTimeUs":"1000","durationUs":"5000","status":"ok"}}
{"trace_id":"t1","span":{"id":"root","name":"agent","startTimeUs":"1000","durationUs":"5000","status":"ok"}}
{"trace_id":"live","span":{"id":"old","name":"archived"}}
`
	path := filepath.Join(t.TempDir(), "traces.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(archive), 0o600))

	s := &MultiAgentServer{}
	traces, spans, err := s.SetTraceArchive(path)
	require.NoError(t, err)
	assert.Equal(t, 2, traces)
	assert.Equal(t, 3, spans, "duplicate span IDs within a trace are skipped")

	got, err := s.GetTrace(context.Background(), &loomv1.GetTraceRequest{TraceId: "t1"})
	require.NoError(t, err)
	assert.Equal(t, "s1", got.SessionId)
	require.Len(t, got.Spans, 2)
	assert.Equal(t, "root", got.RootSpan.Id)
	assert.Equal(t, "child", got.Spans[1].Id)
	assert.Equal(t, "m", got.Spans[1].Attributes["llm.model"])

	s.SetTracer(observability.NewNoOpTracer())
	s.RecordTraceSpan(&observability.Span{TraceID: "live", SpanID: "new", Name: "live", StartTime: time.Now()})
	got, err = s.GetTrace(context.Background(), &loomv1.GetTraceRequest{TraceId: "live"})
	require.NoError(t, err)
	assert.Equal(t, "new", got.Spans[0].Id, "live store takes precedence over the archive")

	_, err = s.GetTrace(context.Background(), &loomv1.GetTraceRequest{TraceId: "missing"})
	assert.Equal(t, codes.NotFound, status.Code(err))
}

func TestSetTraceArchive_InvalidRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.jsonl")
	require.NoError(t, os.WriteFile(path, []byte("{\"trace_id\":\"t1\"}\n"), 0o600))
	_, _, err := (&MultiAgentServer{}).SetTraceArchive(path)
	assert.Error(t, err)
}
