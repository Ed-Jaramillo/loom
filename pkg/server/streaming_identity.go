package server

import (
	loomv1 "github.com/teradata-labs/loom/gen/go/loom/v1"
	"github.com/teradata-labs/loom/pkg/agent"
)

// applyPersistedIdentity copies an explicit persisted message identity onto a
// stream progress event.
func applyPersistedIdentity(dst *loomv1.WeaveProgress, messageID string, sequence int64) {
	if dst == nil {
		return
	}
	dst.MessageId = messageID
	dst.Sequence = sequence
}

// applyProgressIdentity copies the persisted identity carried by an agent
// progress event onto its proto form.
func applyProgressIdentity(dst *loomv1.WeaveProgress, event agent.ProgressEvent) {
	if dst == nil {
		return
	}
	applyPersistedIdentity(dst, event.MessageID, event.Sequence)
}

// applyResponseIdentity copies the final persisted message identity from an
// agent response onto a stream progress event.
func applyResponseIdentity(dst *loomv1.WeaveProgress, resp *agent.Response) {
	if dst == nil || resp == nil {
		return
	}
	applyPersistedIdentity(dst, resp.MessageID, resp.Sequence)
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

// applyWeaveResponseIdentityToProgress copies a completed Weave response's
// identity onto a stream progress event, as a de-duplicated joiner receives.
func applyWeaveResponseIdentityToProgress(dst *loomv1.WeaveProgress, resp *loomv1.WeaveResponse) {
	if dst == nil || resp == nil {
		return
	}
	applyPersistedIdentity(dst, resp.MessageId, resp.Sequence)
}
