//go:build wasip1

package main

// clockTimeGet is wasi preview1 clock_time_get, read directly so the
// clockphase mode can print an ABSOLUTE monotonic value (clock id 1):
// time.Since only yields differences, in which any constant clock offset
// cancels, so a phase leaking into the monotonic clock would be invisible.
//
//go:wasmimport wasi_snapshot_preview1 clock_time_get
func clockTimeGet(id uint32, precision uint64, out *uint64) uint32
