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

package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	loomv1 "github.com/teradata-labs/loom/gen/go/loom/v1"
	"github.com/teradata-labs/loom/pkg/agent"
)

// `looms workflow` builds its agents with the server's llm.max_tokens, as
// `looms serve` does, so an agent with no max_tokens of its own reserves what
// its client sends. The other registry fields pass through unchanged.
func TestWorkflowRegistryConfig_CarriesTheServersMaxTokens(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		cfg  *Config
		want int
	}{
		{name: "server max_tokens set", cfg: &Config{LLM: LLMConfig{MaxTokens: 16000}}, want: 16000},
		{name: "server max_tokens unset", cfg: &Config{}, want: 0},
		{name: "no config", cfg: nil, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := workflowRegistryConfig(agent.RegistryConfig{ConfigDir: "/agents", DBPath: "/db"}, tt.cfg, zap.NewNop())
			assert.Equal(t, tt.want, got.MaxTokens, "the registry does not carry the server's llm.max_tokens")
			assert.Equal(t, "/agents", got.ConfigDir, "ConfigDir changed")
			assert.Equal(t, "/db", got.DBPath, "DBPath changed")
			assert.Equal(t, tt.cfg != nil, got.LLMProviderBuilder != nil,
				"per-agent providers must use the server's credentials, as in looms serve")
		})
	}
}

// The provider builder `looms workflow` gives its registry builds from the
// server config (here a looms.yaml Ollama endpoint), not from environment
// variables alone.
func TestWorkflowRegistryConfig_ProviderBuilderUsesServerConfig(t *testing.T) {
	cfg := &Config{LLM: LLMConfig{OllamaEndpoint: "http://127.0.0.1:1"}}
	rc := workflowRegistryConfig(agent.RegistryConfig{}, cfg, zap.NewNop())
	require.NotNil(t, rc.LLMProviderBuilder)
	p, err := rc.LLMProviderBuilder(&loomv1.LLMConfig{Provider: "ollama", Model: "llama3"})
	require.NoError(t, err)
	assert.Equal(t, "llama3", p.Model())
}
