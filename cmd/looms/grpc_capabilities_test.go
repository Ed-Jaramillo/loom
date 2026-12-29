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
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	loomv1 "github.com/teradata-labs/loom/gen/go/loom/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

func TestRegisterGRPCCapabilities(t *testing.T) {
	srv := grpc.NewServer()
	t.Cleanup(srv.Stop)
	loomv1.RegisterJudgeServiceServer(srv, loomv1.UnimplementedJudgeServiceServer{})
	health := registerGRPCCapabilities(srv)

	result, err := health.Check(context.Background(), &healthpb.HealthCheckRequest{Service: loomv1.JudgeService_ServiceDesc.ServiceName})
	require.NoError(t, err)
	require.Equal(t, healthpb.HealthCheckResponse_SERVING, result.GetStatus())

	_, err = health.Check(context.Background(), &healthpb.HealthCheckRequest{Service: loomv1.GraphMemoryService_ServiceDesc.ServiceName})
	require.Equal(t, codes.NotFound, status.Code(err))
}
