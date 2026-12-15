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
	"errors"
	"runtime"
	"syscall"
)

// grpcListenHint classifies the underlying socket error, not its localized text.
func grpcListenHint(err error) string {
	return grpcListenHintForOS(err, runtime.GOOS)
}

func grpcListenHintForOS(err error, goos string) string {
	// Winsock error numbers are stable but their named constants are not
	// available on every Go target. Only interpret them as Winsock on Windows.
	const (
		wsaeacces     = syscall.Errno(10013)
		wsaeaddrinuse = syscall.Errno(10048)
	)
	switch {
	case goos == "windows" && errors.Is(err, wsaeacces):
		return "Windows denied the bind (WSAEACCES 10013). Check excluded TCP ports with 'netsh interface ipv4 show excludedportrange protocol=tcp' (use ipv6 for IPv6) and active listeners with 'netstat -ano'. If the port is unavailable, choose a free gRPC port with --port or server.port."
	case (goos == "windows" && errors.Is(err, wsaeaddrinuse)) || errors.Is(err, syscall.EADDRINUSE):
		return "The address is already in use. Check for an existing Loom server or another listener; choose a free gRPC port with --port or server.port if needed."
	default:
		return "Check the configured server.host and server.port and the underlying socket error."
	}
}
