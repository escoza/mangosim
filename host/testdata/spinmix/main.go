// Command spinmix is the mixed-loop SpinYield test guest (host/spinyield_test.go
// TestSpinYieldMixedLoop): -n iterations of one counted host call (an fd_write
// to stderr), one fastpath call (a crc32 over a small buffer; a mangosim.* import
// when built with the overlay) and one zero-timeout poll_oneoff (a clock
// subscription already due, so it does not block), then one RESULT line.
// Neither the fastpath call nor the non-blocking poll may reset the spin
// count, so the node still takes a spin wait every spinYieldAfter iterations.
package main

import (
	"flag"
	"fmt"
	"hash/crc32"
	"os"
	"unsafe"
)

//go:wasmimport wasi_snapshot_preview1 poll_oneoff
func pollOneoff(in, out unsafe.Pointer, nsubs uint32, nevents unsafe.Pointer) uint32

var n = flag.Int("n", 5000, "iterations")

// poll is a poll_oneoff on one relative clock subscription of timeout 0. It
// reports whether the call returned errno 0 with exactly one event.
func poll() bool {
	var sub [48]byte // userdata 0, tag 0 (clock), id 0, timeout 0, flags 0
	var ev [32]byte
	var nev uint32
	errno := pollOneoff(unsafe.Pointer(&sub[0]), unsafe.Pointer(&ev[0]), 1, unsafe.Pointer(&nev))
	return errno == 0 && nev == 1
}

func main() {
	flag.Parse()
	buf := make([]byte, 64)
	var c uint32
	bad := 0
	for i := 0; i < *n; i++ {
		fmt.Fprintf(os.Stderr, "e%d\n", i)
		buf[0] = byte(i)
		c ^= crc32.ChecksumIEEE(buf)
		if !poll() {
			bad++
		}
	}
	fmt.Printf("RESULT mix n=%d bad=%d crc=%08x\n", *n, bad, c)
}
