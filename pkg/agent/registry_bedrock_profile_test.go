// Copyright © 2026 Teradata Corporation - All Rights Reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.

package agent

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	loomv1 "github.com/teradata-labs/loom/gen/go/loom/v1"
)

// Without an LLMProviderBuilder, a Bedrock config with no AWS_PROFILE must not
// be forced onto profile "default", which fails on hosts without
// ~/.aws/config ("failed to get shared config profile, default") even when
// other credentials are available.
func TestRegistry_BedrockFallbackDoesNotForceDefaultProfile(t *testing.T) {
	empty := t.TempDir()
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(empty, "config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(empty, "credentials"))
	t.Setenv("AWS_REGION", "us-west-2")

	reg, err := NewRegistry(RegistryConfig{ConfigDir: t.TempDir(), DBPath: ":memory:", Logger: zap.NewNop()})
	require.NoError(t, err)
	t.Cleanup(func() { _ = reg.Close() })

	provider, err := reg.createLLMProvider(&loomv1.LLMConfig{
		Provider: "bedrock",
		Model:    "us.anthropic.claude-haiku-4-5-20251001-v1:0",
	})
	require.NoError(t, err)
	require.NotNil(t, provider)
}
