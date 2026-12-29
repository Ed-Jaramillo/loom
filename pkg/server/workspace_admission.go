// Copyright © 2026 Teradata Corporation - All Rights Reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.

package server

import (
	"context"

	"github.com/teradata-labs/loom/pkg/agent"
	"github.com/teradata-labs/loom/pkg/workspace"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type workspaceAdmissionStore interface {
	ListRecords(context.Context, workspace.RecordFilter) ([]*workspace.Record, error)
}

// SetSingleTenantWorkspaceAdmission enables work-item admission checks for
// owned Loom sessions in a single-tenant workspace.
func (s *MultiAgentServer) SetSingleTenantWorkspaceAdmission(store workspaceAdmissionStore) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.workspaceAdmission = store
}

func (s *MultiAgentServer) checkWorkspaceAdmission(ctx context.Context, sessionID string, resumed bool) error {
	if !resumed {
		return nil
	}
	if _, scoped := agent.ProjectExecution(ctx); scoped {
		return nil
	}
	s.mu.RLock()
	store := s.workspaceAdmission
	s.mu.RUnlock()
	if store == nil {
		return nil
	}

	work, err := store.ListRecords(ctx, workspace.RecordFilter{Kind: workspace.KindWorkItem, SessionID: sessionID})
	if err != nil {
		if ctx.Err() != nil {
			return status.FromContextError(ctx.Err()).Err()
		}
		return status.Error(codes.Unavailable, "workspace work-item state could not be checked")
	}
	for _, item := range work {
		if item.Status == "paused" {
			return status.Error(codes.Aborted, "work linked to this session is paused")
		}
	}
	return nil
}
