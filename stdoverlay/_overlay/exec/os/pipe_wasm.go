// Copyright 2023 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build wasm

package os

import (
	"syscall"
	"unsafe"
)

// Pipe returns a connected pair of Files; reads from r return bytes written to w.
// It returns the files and an error, if any.
//
// mangosim: the pipe is mangosim's host's (mangosim.pipe): both ends are
// non-blocking and wait through the poller, as a socket's do.
func Pipe() (r *File, w *File, err error) {
	var fds [2]int32
	if errno := mangosim_pipe(unsafe.Pointer(&fds)); errno != 0 {
		return nil, nil, NewSyscallError("pipe", syscall.Errno(errno))
	}
	return newFile(int(fds[0]), "|0", kindPipe, false), newFile(int(fds[1]), "|1", kindPipe, false), nil
}

//go:wasmimport mangosim pipe
//go:noescape
func mangosim_pipe(fds unsafe.Pointer) uint32
