package server

import (
	"time"

	loomv1 "github.com/teradata-labs/loom/gen/go/loom/v1"
	"github.com/teradata-labs/loom/pkg/agent"
	"github.com/teradata-labs/loom/pkg/types"
)

// applyPersistedIdentity copies a persisted message reference onto a stream
// progress event.
func applyPersistedIdentity(dst *loomv1.WeaveProgress, ref types.PersistedMessageRef) {
	if dst == nil {
		return
	}
	dst.MessageId = ref.MessageID
	dst.Sequence = ref.Sequence
}

// responseRef picks the response's final persisted identity when it has one,
// otherwise the last persisted reference observed on the stream.
func responseRef(resp *agent.Response, last types.PersistedMessageRef) types.PersistedMessageRef {
	if resp != nil && resp.Sequence > 0 {
		return types.PersistedMessageRef{MessageID: resp.MessageID, Sequence: resp.Sequence}
	}
	return last
}

// applyProgressIdentity copies the persisted identity carried by an agent
// progress event onto its proto form.
func applyProgressIdentity(dst *loomv1.WeaveProgress, event agent.ProgressEvent) {
	if dst == nil {
		return
	}
	applyPersistedIdentity(dst, types.PersistedMessageRef{MessageID: event.MessageID, Sequence: event.Sequence})
}

// applyResponseIdentity copies the final persisted message identity from an
// agent response onto a stream progress event. It leaves dst untouched when
// resp carries no identity.
func applyResponseIdentity(dst *loomv1.WeaveProgress, resp *agent.Response) {
	if dst == nil || resp == nil {
		return
	}
	applyPersistedIdentity(dst, types.PersistedMessageRef{MessageID: resp.MessageID, Sequence: resp.Sequence})
}

// applyResponseIdentityOrLast copies the response identity, falling back to the
// last persisted identity seen on the stream when the final row was not stored.
func applyResponseIdentityOrLast(dst *loomv1.WeaveProgress, resp *agent.Response, last types.PersistedMessageRef) {
	applyResponseIdentity(dst, resp)
	if dst != nil && dst.Sequence == 0 {
		applyPersistedIdentity(dst, last)
	}
}

// applyResponseIdentityToWeaveResponse copies the final persisted message
// identity from an agent response onto a unary Weave response.
func applyResponseIdentityToWeaveResponse(dst *loomv1.WeaveResponse, resp *agent.Response) {
	if dst == nil || resp == nil {
		return
	}
	dst.MessageId = resp.MessageID
	dst.Sequence = resp.Sequence
}

// applyResponseIdentityToWeaveResponseOrLast copies the response identity to a
// unary Weave response, falling back to the last persisted identity.
func applyResponseIdentityToWeaveResponseOrLast(dst *loomv1.WeaveResponse, resp *agent.Response, last types.PersistedMessageRef) {
	if dst == nil {
		return
	}
	ref := responseRef(resp, last)
	dst.MessageId = ref.MessageID
	dst.Sequence = ref.Sequence
}

// applyWeaveResponseIdentityToProgress copies a completed Weave response's
// identity onto a stream progress event, as a de-duplicated joiner receives.
func applyWeaveResponseIdentityToProgress(dst *loomv1.WeaveProgress, resp *loomv1.WeaveResponse) {
	if dst == nil || resp == nil {
		return
	}
	applyPersistedIdentity(dst, types.PersistedMessageRef{MessageID: resp.MessageId, Sequence: resp.Sequence})
}

// newTerminalFailedProgress builds the server's terminal FAILED event with the
// last persisted identity so a client's cursor never regresses to zero.
func newTerminalFailedProgress(message, partialContent, traceID string, ref types.PersistedMessageRef) *loomv1.WeaveProgress {
	progress := &loomv1.WeaveProgress{
		Stage:          loomv1.ExecutionStage_EXECUTION_STAGE_FAILED,
		Progress:       100,
		Message:        message,
		Timestamp:      time.Now().Unix(),
		PartialContent: partialContent,
		TraceId:        traceID,
	}
	applyPersistedIdentity(progress, ref)
	return progress
}
