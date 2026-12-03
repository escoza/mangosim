// Copyright 2023 The etcd Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// mangosim build overlay (compat, reach fix C): upstream's own answer for
// wasm (sockopt_wasm.go of v3.6.4 and v3.6.12, byte for byte below this
// comment), which v3.5.x lacks: its sockopt_unix.go names every OS but
// Windows and Solaris, so it builds for wasip1 and needs syscall.SOL_SOCKET
// and unix.SO_REUSEPORT, which wasip1 has no number for. The retag leaves
// sockopt_unix.go out of the wasip1 build. Not an upstream file of v3.5.x.

//go:build wasm || js

package transport

import (
	"errors"
	"syscall"
)

func setReusePort(network, address string, c syscall.RawConn) error {
	return errors.New("port reuse is not supported on WASM")
}

func setReuseAddress(network, addr string, conn syscall.RawConn) error {
	return errors.New("address reuse is not supported on WASM")
}
