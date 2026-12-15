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
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
)

func TestGRPCListenHintForOS(t *testing.T) {
	wrapped := func(errno syscall.Errno) error {
		return &net.OpError{
			Op:  "listen",
			Net: "tcp",
			Err: &os.SyscallError{Syscall: "bind", Err: errno},
		}
	}
	tests := []struct {
		name    string
		goos    string
		err     error
		want    []string
		notWant string
	}{
		{
			name: "Windows access denied",
			goos: "windows",
			err:  wrapped(syscall.Errno(10013)),
			want: []string{"WSAEACCES 10013", "excludedportrange protocol=tcp", "netstat -ano", "--port", "server.port"},
		},
		{
			name:    "Windows address in use",
			goos:    "windows",
			err:     wrapped(syscall.Errno(10048)),
			want:    []string{"already in use", "--port", "server.port"},
			notWant: "excludedportrange",
		},
		{
			name:    "POSIX address in use",
			goos:    "linux",
			err:     wrapped(syscall.EADDRINUSE),
			want:    []string{"already in use", "--port"},
			notWant: "excludedportrange",
		},
		{
			name:    "Non-Windows error with same numeric value",
			goos:    "linux",
			err:     wrapped(syscall.Errno(10013)),
			want:    []string{"underlying socket error"},
			notWant: "excludedportrange",
		},
		{
			name:    "Unknown error",
			goos:    "windows",
			err:     errors.New("unclassified failure"),
			want:    []string{"underlying socket error"},
			notWant: "excludedportrange",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hint := grpcListenHintForOS(tt.err, tt.goos)
			for _, want := range tt.want {
				if !strings.Contains(hint, want) {
					t.Errorf("hint %q does not contain %q", hint, want)
				}
			}
			if tt.notWant != "" && strings.Contains(hint, tt.notWant) {
				t.Errorf("hint %q unexpectedly contains %q", hint, tt.notWant)
			}
		})
	}
}
