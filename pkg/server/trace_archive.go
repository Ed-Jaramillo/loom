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
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"

	loomv1 "github.com/teradata-labs/loom/gen/go/loom/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

// traceArchiveRecord is one line of a trace archive JSONL file: a single
// previously recorded span, encoded as a protojson loomv1.Span.
type traceArchiveRecord struct {
	TraceID   string          `json:"trace_id"`
	SessionID string          `json:"session_id,omitempty"`
	Span      json.RawMessage `json:"span"`
}

// traceArchive serves previously recorded traces from a read-only JSONL file.
// Only an index of trace ID -> line offsets is kept in memory; spans are read
// from disk on demand so large archives do not have to be held in RAM.
type traceArchive struct {
	path  string
	index map[string][]int64
	spans int
}

// openTraceArchive indexes the JSONL archive at path. Duplicate span IDs
// within a trace are ignored after the first occurrence.
func openTraceArchive(path string) (*traceArchive, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	a := &traceArchive{path: path, index: make(map[string][]int64)}
	seen := make(map[string]struct{})
	r := bufio.NewReaderSize(f, 1<<20)
	var offset int64
	for lineNo := 1; ; lineNo++ {
		line, readErr := r.ReadBytes('\n')
		if len(line) > 0 {
			var rec struct {
				TraceID string `json:"trace_id"`
				Span    struct {
					ID string `json:"id"`
				} `json:"span"`
			}
			if err := json.Unmarshal(line, &rec); err != nil || rec.TraceID == "" || rec.Span.ID == "" {
				return nil, fmt.Errorf("trace archive %s line %d: invalid record", path, lineNo)
			}
			key := rec.TraceID + "\x00" + rec.Span.ID
			if _, dup := seen[key]; !dup {
				seen[key] = struct{}{}
				a.index[rec.TraceID] = append(a.index[rec.TraceID], offset)
				a.spans++
			}
			offset += int64(len(line))
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
	}
	return a, nil
}

// get returns the archived trace, or nil when the trace ID is not archived.
func (a *traceArchive) get(traceID string) (*loomv1.Trace, error) {
	offsets, ok := a.index[traceID]
	if !ok {
		return nil, nil
	}
	f, err := os.Open(a.path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	trace := &loomv1.Trace{Id: traceID}
	for _, off := range offsets {
		if _, err := f.Seek(off, io.SeekStart); err != nil {
			return nil, err
		}
		line, err := bufio.NewReader(f).ReadBytes('\n')
		if err != nil && err != io.EOF {
			return nil, err
		}
		var rec traceArchiveRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			return nil, err
		}
		span := &loomv1.Span{}
		if err := protojson.Unmarshal(rec.Span, span); err != nil {
			return nil, err
		}
		if trace.SessionId == "" {
			trace.SessionId = rec.SessionID
		}
		trace.Spans = append(trace.Spans, span)
	}
	sort.SliceStable(trace.Spans, func(i, j int) bool { return trace.Spans[i].StartTimeUs < trace.Spans[j].StartTimeUs })
	for _, span := range trace.Spans {
		if span.ParentId == "" && trace.RootSpan == nil {
			trace.RootSpan = span
		}
		trace.TotalDurationMs += span.DurationUs / 1000
	}
	return trace, nil
}

// SetTraceArchive makes previously recorded traces in a JSONL archive
// available through GetTrace when they are not in the live trace store.
// It returns the number of indexed traces and spans.
func (s *MultiAgentServer) SetTraceArchive(path string) (int, int, error) {
	a, err := openTraceArchive(path)
	if err != nil {
		return 0, 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.traceArchive = a
	return len(a.index), a.spans, nil
}
