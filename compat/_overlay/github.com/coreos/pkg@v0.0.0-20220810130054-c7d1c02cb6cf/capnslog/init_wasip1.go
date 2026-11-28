// Copyright 2015 CoreOS, Inc.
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

// mangosim build overlay (compat): upstream's init_windows.go for
// wasip1. init.go (retagged !wasip1) picks a journald formatter when the
// parent pid is 1, and go-systemd's journal does not build for wasip1
// (syscall.UnixRights); wasip1 has no journald, so it always takes the
// pretty formatter, as Windows does.

//go:build wasip1

package capnslog

import "os"

func init() {
	initHijack()

	// Go `log` package uses os.Stderr.
	SetFormatter(NewPrettyFormatter(os.Stderr, false))
	SetGlobalLogLevel(INFO)
}
