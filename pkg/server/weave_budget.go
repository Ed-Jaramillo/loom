// Copyright © 2026 Teradata Corporation - All Rights Reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.

package server

import (
	"context"
	"time"

	loomv1 "github.com/teradata-labs/loom/gen/go/loom/v1"
	"github.com/teradata-labs/loom/pkg/agent"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func applyWeaveBudget(ctx context.Context, req *loomv1.WeaveRequest) (context.Context, context.CancelFunc, error) {
	if req.GetMaxRounds() < 0 || req.GetTimeoutSeconds() < 0 {
		return nil, nil, status.Error(codes.InvalidArgument, "max_rounds and timeout_seconds must be nonnegative")
	}
	ctx = agent.WithTurnRoundLimit(ctx, int(req.GetMaxRounds()))
	if timeout := req.GetTimeoutSeconds(); timeout > 0 {
		withDeadline, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
		return withDeadline, cancel, nil
	}
	return ctx, func() {}, nil
}
