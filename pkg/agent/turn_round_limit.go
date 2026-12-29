// Copyright © 2026 Teradata Corporation - All Rights Reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.

package agent

import "context"

type turnRoundLimitKey struct{}

// WithTurnRoundLimit lowers the configured conversation-loop ceiling for
// this invocation. The final no-tools synthesis step remains separate.
func WithTurnRoundLimit(ctx context.Context, rounds int) context.Context {
	if rounds <= 0 {
		return ctx
	}
	return context.WithValue(ctx, turnRoundLimitKey{}, rounds)
}

func effectiveTurnRoundLimit(ctx context.Context, configured int) int {
	if limit, ok := ctx.Value(turnRoundLimitKey{}).(int); ok {
		return min(configured, limit)
	}
	return configured
}
