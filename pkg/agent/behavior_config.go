// Copyright © 2026 Teradata Corporation - All Rights Reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.

package agent

import (
	"fmt"

	loomv1 "github.com/teradata-labs/loom/gen/go/loom/v1"
)

// maxOutputVerificationRetries caps behavior.output_policy retry attempts
// regardless of the configured retry_policy.max_retries.
const maxOutputVerificationRetries = 10

// OutputVerificationConfig is the runtime form of BehaviorConfig.output_policy:
// final-output verification for the agent conversation loop. Nil disables
// verification. Only output_schema and acceptance_criteria are supported in
// this context; see ValidateBehaviorOutputPolicy for the rejection rules.
type OutputVerificationConfig struct {
	// Schema is a JSON Schema applied to the final output (deterministic,
	// no LLM call). Empty skips structural validation.
	Schema string

	// AcceptanceCriteria is evaluated by one no-tools LLM call with a strict
	// PASS / FAIL: <reason> verdict. Supports the {{output}} placeholder.
	// Empty skips semantic validation.
	AcceptanceCriteria string

	// MaxRetries is the number of feedback-and-continue retries after a
	// failed verification (capped at maxOutputVerificationRetries).
	MaxRetries int

	// IncludeValidValues includes the schema / criteria text in the retry
	// feedback (mirrors OutputRetryPolicy.include_valid_values).
	IncludeValidValues bool

	// FeedbackTemplate optionally overrides the default retry feedback.
	// Variables: {{error}}, {{previous_output}}, {{attempt}}, {{max_retries}}.
	FeedbackTemplate string

	// CooldownMs waits between retries (context-aware, never a bare sleep).
	CooldownMs int
}

// ValidateBehaviorOutputPolicy reports whether b's output_policy can run in
// the agent loop. A nil BehaviorConfig or output_policy is valid. Errors name
// the unsupported field and point to the workflow-stage OutputPolicy where it
// is supported. ValidateAgentConfig and Registry.buildAgent call it, so an
// unsupported policy fails the config instead of being dropped quietly.
func ValidateBehaviorOutputPolicy(b *loomv1.BehaviorConfig) error {
	if p := b.GetOutputPolicy(); p != nil {
		_, err := outputVerificationFromPolicy(p)
		return err
	}
	return nil
}

// outputVerificationFromBehavior is the runtime form of b's output_policy for
// RegistryAgentConfig: nil when there is none, or when it is not supported in
// the agent loop (ValidateBehaviorOutputPolicy rejects such a config before an
// agent is built from it).
func outputVerificationFromBehavior(b *loomv1.BehaviorConfig) *OutputVerificationConfig {
	p := b.GetOutputPolicy()
	if p == nil {
		return nil
	}
	ov, err := outputVerificationFromPolicy(p)
	if err != nil {
		return nil
	}
	return ov
}

// outputVerificationFromPolicy converts an OutputPolicy into the agent-loop
// runtime config, rejecting fields that require registry/orchestration access
// unavailable inside the conversation loop.
func outputVerificationFromPolicy(p *loomv1.OutputPolicy) (*OutputVerificationConfig, error) {
	if p.ValidatorAgentId != "" {
		return nil, fmt.Errorf("behavior.output_policy.validator_agent_id is not supported in the agent loop; use a workflow-stage output_policy instead")
	}
	if p.JudgeConfigId != "" {
		return nil, fmt.Errorf("behavior.output_policy.judge_config_id is not supported in the agent loop; use a workflow-stage output_policy instead")
	}
	if p.OutputSchema == "" && p.AcceptanceCriteria == "" {
		return nil, fmt.Errorf("behavior.output_policy requires output_schema and/or acceptance_criteria")
	}

	ov := &OutputVerificationConfig{
		Schema:             p.OutputSchema,
		AcceptanceCriteria: p.AcceptanceCriteria,
	}

	if rp := p.RetryPolicy; rp != nil {
		switch rp.SessionMode {
		case loomv1.RetrySessionMode_RETRY_SESSION_MODE_UNSPECIFIED,
			loomv1.RetrySessionMode_RETRY_SESSION_MODE_CONTINUE:
			// UNSPECIFIED maps to CONTINUE: the live conversation is the session.
		default:
			return nil, fmt.Errorf("behavior.output_policy.retry_policy.session_mode %s is not supported in the agent loop (the live conversation is the session); use CONTINUE or leave unset, or move the policy to a workflow stage", rp.SessionMode)
		}

		ov.MaxRetries = int(rp.MaxRetries)
		if ov.MaxRetries > maxOutputVerificationRetries {
			ov.MaxRetries = maxOutputVerificationRetries
		}
		if ov.MaxRetries < 0 {
			ov.MaxRetries = 0
		}
		ov.IncludeValidValues = rp.IncludeValidValues
		ov.FeedbackTemplate = rp.FeedbackTemplate
		ov.CooldownMs = int(rp.CooldownMs)
	}

	return ov, nil
}
