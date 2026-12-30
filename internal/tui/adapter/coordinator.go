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
package adapter

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	loomv1 "github.com/teradata-labs/loom/gen/go/loom/v1"
	"github.com/teradata-labs/loom/internal/agent"
	"github.com/teradata-labs/loom/internal/message"
	"github.com/teradata-labs/loom/internal/pubsub"
	"github.com/teradata-labs/loom/internal/session"
	agentcore "github.com/teradata-labs/loom/pkg/agent"
	"github.com/teradata-labs/loom/pkg/metaagent"
	"github.com/teradata-labs/loom/pkg/tui/client"
)

// sessionAccumulator tracks cumulative cost/token data across turns for a session.
type sessionAccumulator struct {
	totalCost         float64
	costEstimated     bool
	totalInputTokens  int64
	totalOutputTokens int64
}

// CoordinatorAdapter wraps the gRPC client for agent coordination.
// Implements agent.Coordinator interface.
type CoordinatorAdapter struct {
	client  *client.Client
	events  chan<- tea.Msg
	agentID string // Default agent ID

	mu                   sync.Mutex
	busyAgents           map[string]bool                // Track busy state per agent ID
	agentCancelFunc      map[string]context.CancelFunc  // Track cancel functions per agent
	sessionToAgent       map[string]string              // Map session ID to agent ID
	sessionSubscriptions map[string]context.CancelFunc  // Track active session subscriptions
	sessionAccum         map[string]*sessionAccumulator // Cumulative cost/token data per session
	sessionCursor        map[string]int64               // Last persisted message sequence observed per session
}

// NewCoordinatorAdapter creates a new coordinator adapter.
func NewCoordinatorAdapter(c *client.Client, events chan<- tea.Msg) *CoordinatorAdapter {
	return &CoordinatorAdapter{
		client:               c,
		events:               events,
		busyAgents:           make(map[string]bool),
		agentCancelFunc:      make(map[string]context.CancelFunc),
		sessionToAgent:       make(map[string]string),
		sessionSubscriptions: make(map[string]context.CancelFunc),
		sessionAccum:         make(map[string]*sessionAccumulator),
		sessionCursor:        make(map[string]int64),
	}
}

// SetAgentID sets the default agent ID for operations.
func (c *CoordinatorAdapter) SetAgentID(agentID string) {
	c.agentID = agentID
}

// GetAgentID returns the current agent ID.
func (c *CoordinatorAdapter) GetAgentID() string {
	return c.agentID
}

// sessionSequence returns the last persisted message sequence this adapter has
// observed for sessionID.
func (c *CoordinatorAdapter) sessionSequence(sessionID string) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionCursor[sessionID]
}

// advanceSessionSequence records a persisted message sequence for sessionID.
func (c *CoordinatorAdapter) advanceSessionSequence(sessionID string, sequence int64) {
	if sessionID == "" || sequence <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if sequence > c.sessionCursor[sessionID] {
		c.sessionCursor[sessionID] = sequence
	}
}

// AgentResult represents the result of an agent run.
type AgentResult struct {
	SessionID string
	Response  string
	Cost      *CostInfo
	Error     error
}

// CostInfo represents cost information.
type CostInfo struct {
	TotalCost    float64
	Estimated    bool // TotalCost includes an estimate
	InputTokens  int32
	OutputTokens int32
	Provider     string
	Model        string
}

// Run starts agent processing for a prompt.
// Implements agent.Coordinator interface.
// Attachments[0] can be the agent ID if provided.
func (c *CoordinatorAdapter) Run(ctx context.Context, sessionID, prompt string, attachments ...any) (any, error) {
	// Get agent ID from attachments or use default
	agentID := c.agentID
	if len(attachments) > 0 {
		if id, ok := attachments[0].(string); ok && id != "" {
			agentID = id
		}
	}

	// Check if THIS specific agent is busy
	c.mu.Lock()
	if c.busyAgents[agentID] {
		c.mu.Unlock()
		return nil, ErrAgentBusy
	}

	// Mark THIS agent as busy and track session-to-agent mapping
	runCtx, cancel := context.WithCancel(ctx) // #nosec G118 -- cancel is stored in agentCancelFunc map and called on agent completion
	c.busyAgents[agentID] = true
	c.agentCancelFunc[agentID] = cancel
	c.sessionToAgent[sessionID] = agentID

	// Start a session subscription for every agent. Coordinator agents need it
	// for asynchronous sub-agent messages; every agent needs it as the cursor
	// replay path when a Weave stream drops or misses persisted rows.
	if _, exists := c.sessionSubscriptions[sessionID]; !exists {
		subscribeCtx, subscribeCancel := context.WithCancel(context.Background()) // #nosec -- intentional: background worker goroutine that must outlive request context
		c.sessionSubscriptions[sessionID] = subscribeCancel

		// Start subscription in background goroutine. The subscription
		// reconnects from the last persisted sequence it observed, so a
		// dropped stream replays exactly the messages the TUI missed.
		go func() {
			backoff := time.Second
			for subscribeCtx.Err() == nil {
				started := time.Now()
				err := c.client.SubscribeToSessionFrom(subscribeCtx, sessionID, agentID, c.sessionSequence(sessionID), func(update *loomv1.SessionUpdate) {
					newMsg := update.GetNewMessage()
					if newMsg == nil {
						return
					}
					// The subscription only feeds the TUI new bubbles. User and
					// tool rows already have live handling; assistant replies and
					// synthetic notes (which must render as non-user notes) are
					// added here. Prefer the persisted message identity so a
					// later history snapshot deduplicates by identity, not text.
					role := message.Role(newMsg.GetRole())
					if role != message.Assistant && !agentcore.IsSyntheticWireUserRole(string(role)) {
						// Not rendered as a subscription bubble. Advance for these
						// roles so a reconnect does not replay rows the snapshot
						// will render anyway.
						c.advanceSessionSequence(sessionID, newMsg.GetSequence())
						return
					}
					// While this session's local Weave stream is in flight the
					// live progress events own the visible bubbles; the
					// history snapshot reconciles at the end. Leave the cursor
					// behind until the snapshot succeeds, so a failed snapshot
					// still replays these rows on reconnect.
					if !isCoordinatorAgent(agentID) && c.sessionBusy(sessionID, agentID) {
						return
					}
					messageID := newMsg.GetMessageId()
					if messageID == "" {
						messageID = fmt.Sprintf("assistant-%d", time.Now().UnixNano())
					}
					msg := message.NewMessage(messageID, sessionID, role)
					msg.AgentID = agentID
					msg.CreatedAt = time.Now().Unix()
					msg.AddPart(message.ContentText{Text: newMsg.GetContent()})
					if c.events != nil {
						c.events <- pubsub.Event[message.Message]{
							Type:    pubsub.CreatedEvent,
							Payload: msg,
						}
					}
					c.advanceSessionSequence(sessionID, newMsg.GetSequence())
				})
				if subscribeCtx.Err() != nil {
					return
				}
				if err != nil {
					// Log error if it wasn't a cancellation
					if f, errLog := os.OpenFile("/tmp/loom-subscription-debug.log", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600); errLog == nil {
						_, _ = fmt.Fprintf(f, "[%s] Subscription error for session %s: %v\n", time.Now().Format("15:04:05"), sessionID, err)
						_ = f.Close()
					}
				}
				if err == nil || time.Since(started) > 30*time.Second {
					backoff = time.Second
				} else if backoff < 30*time.Second {
					backoff *= 2
					if backoff > 30*time.Second {
						backoff = 30 * time.Second
					}
				}
				select {
				case <-subscribeCtx.Done():
					return
				case <-time.After(backoff):
				}
			}
		}()
	}

	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		c.busyAgents[agentID] = false
		delete(c.agentCancelFunc, agentID)
		// Don't cancel subscription here - it should continue listening for async responses
		c.mu.Unlock()
	}()

	var result AgentResult
	result.SessionID = sessionID

	// Track if this is the first message for this session
	firstMessage := true

	// Generate a consistent message ID for all progress events in this turn
	// Also capture the start time for duration calculation
	now := time.Now()
	messageID := fmt.Sprintf("assistant-%d", now.UnixNano())
	startTimestamp := now.Unix()

	// Track stage history for building up progress display
	var stageHistory []StageInfo
	var lastStage loomv1.ExecutionStage
	var lastToolName string
	var lastMessage string
	var lastContent string

	// Stream the response
	err := c.client.StreamWeave(runCtx, prompt, sessionID, agentID, func(progress *loomv1.WeaveProgress) {
		if seq := progress.GetSequence(); seq > 0 {
			c.advanceSessionSequence(sessionID, seq)
		}
		// Convert progress to message event for TUI
		if c.events != nil {
			// Track stage transitions to build history
			if progress.Stage != lastStage && lastStage != loomv1.ExecutionStage_EXECUTION_STAGE_UNSPECIFIED {
				// Previous stage is complete, add to history
				// Determine if the previous stage failed (next stage is FAILED or SELF_CORRECTION)
				failed := progress.Stage == loomv1.ExecutionStage_EXECUTION_STAGE_FAILED ||
					progress.Stage == loomv1.ExecutionStage_EXECUTION_STAGE_SELF_CORRECTION

				stageHistory = append(stageHistory, StageInfo{
					Stage:    lastStage,
					Message:  lastMessage,
					ToolName: lastToolName,
					Content:  lastContent,
					Failed:   failed,
					Done:     true,
				})
			}
			lastStage = progress.Stage
			lastToolName = progress.ToolName
			lastMessage = progress.Message
			// Capture actual content for LLM generation stages
			if progress.PartialContent != "" {
				lastContent = progress.PartialContent
			}

			// Check for HITL (Human-In-The-Loop) request and emit clarification
			// question. Heartbeats and the pre-creation ping ride this same
			// stage and must not raise a dialog — see IsAnswerableHITLCard.
			if IsAnswerableHITLCard(progress) {
				// Convert HITLRequestInfo to metaagent.Question
				question := &metaagent.Question{
					ID:      progress.HitlRequest.RequestId,
					Prompt:  progress.HitlRequest.Question,
					Context: progress.HitlRequest.RequestType, // Use request_type as context
				}

				// Send QuestionAskedMsg so the TUI shows the clarification dialog
				c.events <- metaagent.QuestionAskedMsg{
					Question: question,
				}
			}

			msg := ProgressToMessageWithHistory(progress, sessionID, messageID, agentID, startTimestamp, stageHistory)
			eventType := pubsub.UpdatedEvent
			if firstMessage {
				eventType = pubsub.CreatedEvent
				firstMessage = false
			}
			c.events <- pubsub.Event[message.Message]{
				Type:    eventType,
				Payload: msg,
			}
		}

		// Track final result and cost
		if progress.Stage == loomv1.ExecutionStage_EXECUTION_STAGE_COMPLETED {
			result.Response = progress.PartialContent
			if progress.Cost != nil {
				result.Cost = &CostInfo{
					TotalCost:    progress.Cost.GetTotalCostUsd(),
					Estimated:    progress.Cost.LlmCost.GetCostEstimated(),
					InputTokens:  progress.Cost.LlmCost.GetInputTokens(),
					OutputTokens: progress.Cost.LlmCost.GetOutputTokens(),
					Provider:     progress.Cost.LlmCost.GetProvider(),
					Model:        progress.Cost.LlmCost.GetModel(),
				}

				// Accumulate per-turn cost/tokens into cumulative totals
				c.mu.Lock()
				accum, ok := c.sessionAccum[sessionID]
				if !ok {
					accum = &sessionAccumulator{}
					c.sessionAccum[sessionID] = accum
				}
				accum.totalCost += progress.Cost.GetTotalCostUsd()
				accum.costEstimated = accum.costEstimated || progress.Cost.LlmCost.GetCostEstimated()
				accum.totalInputTokens += int64(progress.Cost.LlmCost.GetInputTokens())
				accum.totalOutputTokens += int64(progress.Cost.LlmCost.GetOutputTokens())

				// Snapshot cumulative values under lock
				cumCost := accum.totalCost
				cumEstimated := accum.costEstimated
				cumInput := accum.totalInputTokens
				cumOutput := accum.totalOutputTokens
				c.mu.Unlock()

				// Build session update with cumulative values
				sessUpdate := session.Session{
					ID:               sessionID,
					Cost:             cumCost,
					CostEstimated:    cumEstimated,
					CompletionTokens: int(cumOutput),
					PromptTokens:     int(cumInput),
					Model:            progress.Cost.LlmCost.GetModel(),
					Provider:         progress.Cost.LlmCost.GetProvider(),
				}

				// Include context state from server if available
				if cs := progress.GetContextState(); cs != nil {
					sessUpdate.ContextTokensUsed = cs.GetContextTokensUsed()
					sessUpdate.ContextTokensMax = cs.GetContextTokensMax()
				}

				// Send session update with cumulative cost, token counts, and context state
				if c.events != nil {
					c.events <- pubsub.Event[session.Session]{
						Type:    pubsub.UpdatedEvent,
						Payload: sessUpdate,
					}
				}
			}
		}
	})

	if err != nil {
		result.Error = err

		// Reconcile against the persisted session first: a dropped stream can
		// miss messages that were stored before or during the disconnect.
		snapshotSent := c.emitPersistedHistory(context.Background(), sessionID)

		// Emit a finished error message so the TUI displays something useful
		// instead of silently showing nothing after many tool calls.
		if c.events != nil {
			errID := messageID
			eventType := pubsub.UpdatedEvent
			if firstMessage {
				eventType = pubsub.CreatedEvent
			}
			if snapshotSent {
				// The snapshot replaced the list, so the local live bubble is
				// gone; append the error as its own message.
				errID = messageID + "-error"
				eventType = pubsub.CreatedEvent
			}
			errMsg := message.NewMessage(errID, sessionID, message.Assistant)
			errMsg.AgentID = agentID
			errMsg.CreatedAt = startTimestamp
			errMsg.AddPart(message.ContentText{Text: fmt.Sprintf("Error: %v", err)})
			errMsg.AddPart(message.FinishPart{Reason: message.FinishReasonError})

			c.events <- pubsub.Event[message.Message]{
				Type:    eventType,
				Payload: errMsg,
			}
		}

		// Best-effort: if we accumulated cost before the error, still update the session metrics.
		// This covers cancellation mid-stream where COMPLETED was never sent.
		if result.Cost != nil && c.events != nil {
			c.mu.Lock()
			accum := c.sessionAccum[sessionID]
			var cumCost float64
			var cumEstimated bool
			var cumInput, cumOutput int64
			if accum != nil {
				cumCost = accum.totalCost
				cumEstimated = accum.costEstimated
				cumInput = accum.totalInputTokens
				cumOutput = accum.totalOutputTokens
			} else {
				// No accumulator yet (error before any COMPLETED), use per-turn values
				cumCost = result.Cost.TotalCost
				cumEstimated = result.Cost.Estimated
				cumInput = int64(result.Cost.InputTokens)
				cumOutput = int64(result.Cost.OutputTokens)
			}
			c.mu.Unlock()

			c.events <- pubsub.Event[session.Session]{
				Type: pubsub.UpdatedEvent,
				Payload: session.Session{
					ID:               sessionID,
					Cost:             cumCost,
					CostEstimated:    cumEstimated,
					CompletionTokens: int(cumOutput),
					PromptTokens:     int(cumInput),
					Model:            result.Cost.Model,
					Provider:         result.Cost.Provider,
				},
			}
		}
		return &result, err
	}

	// Success: replace the live view with the persisted history the same way a
	// TUI restart would, so messages persisted without a separate live event
	// (intermediate assistant/tool rows, synthetic notes) are shown live too.
	c.emitPersistedHistory(context.Background(), sessionID)

	return &result, nil
}

// sessionBusy reports whether a local Run currently owns sessionID's stream.
func (c *CoordinatorAdapter) sessionBusy(sessionID, agentID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionBusyLocked(sessionID, agentID)
}

// sessionBusyLocked is sessionBusy with c.mu held.
func (c *CoordinatorAdapter) sessionBusyLocked(sessionID, agentID string) bool {
	if agentID != "" && c.busyAgents[agentID] {
		return true
	}
	mapped, exists := c.sessionToAgent[sessionID]
	if !exists {
		mapped = c.agentID
	}
	return c.busyAgents[mapped]
}

// isCoordinatorAgent reports whether agentID is a workflow coordinator. Such
// sessions keep delivering async sub-agent messages live during a local run;
// regular agents suppress subscription bubbles while their own stream owns the
// visible turn and reconcile from the snapshot at the end.
func isCoordinatorAgent(agentID string) bool {
	return strings.HasSuffix(strings.ToLower(agentID), "-coordinator")
}

// emitPersistedHistory loads the session's persisted messages and sends a
// history snapshot to the TUI. It returns true when a snapshot was delivered.
func (c *CoordinatorAdapter) emitPersistedHistory(ctx context.Context, sessionID string) bool {
	if c.client == nil || c.events == nil || sessionID == "" {
		return false
	}
	loadCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	history, err := c.client.GetConversationHistory(loadCtx, sessionID)
	if err != nil {
		return false // keep the live view; recovery remains best-effort
	}
	msgs := make([]message.Message, 0, len(history))
	var maxSequence int64
	for _, m := range history {
		if seq := m.GetSequence(); seq > maxSequence {
			maxSequence = seq
		}
		msgs = append(msgs, ProtoToMessage(m, sessionID))
	}
	event := pubsub.Event[[]message.Message]{
		Type:    pubsub.UpdatedEvent,
		Payload: msgs,
	}
	select {
	case c.events <- event:
		// The snapshot has replaced the visible list; only now is it safe to
		// move the cursor past rows the subscription suppressed while busy.
		c.advanceSessionSequence(sessionID, maxSequence)
		return true
	case <-time.After(5 * time.Second):
		return false
	}
}

// IsBusy returns true if the specified agent is processing.
// If agentID is empty, checks if the default agent is busy.
func (c *CoordinatorAdapter) IsBusy(agentID string) bool {
	if agentID == "" {
		agentID = c.agentID
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.busyAgents[agentID]
}

// IsSessionBusy returns true if the agent associated with the given session is busy.
func (c *CoordinatorAdapter) IsSessionBusy(sessionID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionBusyLocked(sessionID, "")
}

// QueuedPrompts returns the number of queued prompts.
func (c *CoordinatorAdapter) QueuedPrompts() int {
	return 0
}

// QueuedPromptsList returns the list of queued prompts for a session.
func (c *CoordinatorAdapter) QueuedPromptsList(sessionID string) []string {
	return nil
}

// Cancel cancels the current agent's processing.
func (c *CoordinatorAdapter) Cancel() {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Cancel the current default agent
	if cancelFunc, exists := c.agentCancelFunc[c.agentID]; exists {
		cancelFunc()
	}
}

// CancelAll cancels all active agent processing.
func (c *CoordinatorAdapter) CancelAll() {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Cancel all agents
	for _, cancelFunc := range c.agentCancelFunc {
		if cancelFunc != nil {
			cancelFunc()
		}
	}
}

// StopSubscriptions cancels and forgets every session subscription. Call on
// shutdown or when the owning session is closed.
func (c *CoordinatorAdapter) StopSubscriptions() {
	c.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(c.sessionSubscriptions))
	for sessionID, cancel := range c.sessionSubscriptions {
		delete(c.sessionSubscriptions, sessionID)
		cancels = append(cancels, cancel)
	}
	c.mu.Unlock()
	for _, cancel := range cancels {
		if cancel != nil {
			cancel()
		}
	}
}

// ClearQueue clears the prompt queue for a session.
func (c *CoordinatorAdapter) ClearQueue(sessionID string) {}

// UpdateModels is a stub - Loom handles model updates differently.
func (c *CoordinatorAdapter) UpdateModels(ctx context.Context) error {
	return nil
}

// Summarize is a stub for context summarization.
func (c *CoordinatorAdapter) Summarize(ctx context.Context, sessionID string) error {
	return nil
}

// ListAgents returns the list of available agents from the server.
func (c *CoordinatorAdapter) ListAgents(ctx context.Context) ([]agent.AgentInfo, error) {
	agentInfos, err := c.client.ListAgents(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list agents: %w", err)
	}

	result := make([]agent.AgentInfo, len(agentInfos))
	for i, info := range agentInfos {
		ai := agent.AgentInfo{
			ID:     info.Id,
			Name:   info.Name,
			Status: info.Status,
		}
		// Extract model info from agent config if available
		if cfg := info.GetConfig(); cfg != nil {
			if llm := cfg.GetLlm(); llm != nil && llm.GetProvider() != "" {
				ai.ModelInfo = llm.GetProvider() + "/" + llm.GetModel()
			}
			// Count role-specific LLM overrides
			for _, roleLLM := range []*loomv1.LLMConfig{
				cfg.GetJudgeLlm(), cfg.GetOrchestratorLlm(),
				cfg.GetClassifierLlm(), cfg.GetCompressorLlm(),
			} {
				if roleLLM != nil && roleLLM.GetProvider() != "" {
					ai.RoleLLMCount++
				}
			}
		}
		result[i] = ai
	}

	return result, nil
}

// ProgressEvent wraps a WeaveProgress for TUI consumption.
type ProgressEvent struct {
	Progress *loomv1.WeaveProgress
}

// ErrAgentBusy is returned when trying to run while already busy.
var ErrAgentBusy = &AgentBusyError{}

// AgentBusyError indicates the agent is already processing.
type AgentBusyError struct{}

func (e *AgentBusyError) Error() string {
	return "agent is busy, please wait..."
}
