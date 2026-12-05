package llm

import (
	"testing"

	"github.com/teradata-labs/loom/pkg/observability"
)

// TestCostMetadataKeysMatchObservability keeps the cost-provenance keys that
// clients set (MetadataCostUnpriced, MetadataCostEstimated) equal to the keys
// the OTLP exporter reads (observability.AttrLLMCostUnpriced,
// observability.AttrLLMCostEstimated). pkg/observability cannot import this
// package, so the values are defined in both; if they drift, an unpriced call
// is exported as free usage again.
func TestCostMetadataKeysMatchObservability(t *testing.T) {
	if MetadataCostUnpriced != observability.AttrLLMCostUnpriced {
		t.Errorf("MetadataCostUnpriced = %q, observability.AttrLLMCostUnpriced = %q", MetadataCostUnpriced, observability.AttrLLMCostUnpriced)
	}
	if MetadataCostEstimated != observability.AttrLLMCostEstimated {
		t.Errorf("MetadataCostEstimated = %q, observability.AttrLLMCostEstimated = %q", MetadataCostEstimated, observability.AttrLLMCostEstimated)
	}
}
