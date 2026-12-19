// Copyright 2023 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build wasm

package os

import (
	"errors"
	"runtime"
)

// mangosimSelfExe is host.SelfExe (host/proc.go): the path mangosim exec
// answers os.Executable for, and the argv[0] it gives a test binary built
// with the exec set (exec_self.go). mangosimGuestArgv0 is host.DefaultArgv0
// (host/proc.go, Config.argv0): the argv[0] every other guest gets. The
// literals, because a standard-library file cannot import the host; both are
// compared with Args[0], this package's own argv.
const (
	mangosimSelfExe    = "/mangosim/self.wasm"
	mangosimGuestArgv0 = "guest"
)

func executable() (string, error) {
	// mangosim: both argv[0] values mangosim gives a guest are this binary —
	// the test binary itself (exec_self.go's marker file makes that path
	// stat-able) and the bare default (Config.argv0; a binary that never
	// spawns imports nothing of the exec set, so it has no marker file, but a
	// detector only reads the name, and the name it runs by is this binary).
	// Either way os.Executable answers SelfExe, as the process name readers
	// of a native suite (OpenTelemetry's process detector, traefik) expect.
	// Any other Args[0] keeps upstream's error, so a binary run by anything
	// else behaves as before.
	if len(Args) > 0 && (Args[0] == mangosimSelfExe || Args[0] == mangosimGuestArgv0) {
		return mangosimSelfExe, nil
	}
	return "", errors.New("Executable not implemented for " + runtime.GOOS)
}
