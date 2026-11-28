// Copyright 2016 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// aix, darwin, js/wasm, openbsd, solaris and wasip1/wasm don't implement
// waitid/wait6.

//go:build aix || darwin || (js && wasm) || openbsd || solaris || wasip1

package os

import (
	"io"
	"runtime"
	"unsafe"
)

// blockUntilWaitable attempts to block until a call to p.Wait will
// succeed immediately, and reports whether it has done so.
// It does not actually call p.Wait.
// This version is used on systems that do not implement waitid,
// or where we have not implemented it yet. Note that this is racy:
// a call to Process.Signal can in an extremely unlikely case send a
// signal to the wrong process, see issue #13987.
//
// mangosim: on wasip1 under mangosim it blocks through the poller on an fd the
// host makes readable (EOF) when child p exits (mangosim.proc_waitfd), so the
// parent's other goroutines (the ones copying the child's pipes) keep
// running; syscall.Wait4 then returns at once. A wasm instance is one
// thread: a Wait4 that parked in the host would stop them all.
func (p *Process) blockUntilWaitable() (bool, error) {
	if runtime.GOOS != "wasip1" {
		return false, nil
	}
	var fd int32
	if mangosim_proc_waitfd(int32(p.Pid), unsafe.Pointer(&fd)) != 0 {
		return false, nil // Wait4 reports it
	}
	f := newFile(int(fd), "|wait", kindPipe, false)
	var b [1]byte
	_, err := f.Read(b[:])
	f.Close()
	if err != nil && err != io.EOF {
		return false, nil
	}
	return true, nil
}

//go:wasmimport mangosim proc_waitfd
//go:noescape
func mangosim_proc_waitfd(pid int32, fd unsafe.Pointer) uint32
