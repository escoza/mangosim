// Command callspin is the Config.WallLimitCalls test guest
// (host/walllimit_calls_test.go): a loop of non-blocking host calls. The
// loop never blocks, so the guest never yields to the scheduler, virtual
// time stays frozen and Config.WallLimit alone cannot see it: only a bound
// read inside the host call stops it. -call picks the import looped on, one
// per site the host wraps (wrapProf) that a direct import can reach; -n
// bounds the loop (0 = forever). None of the calls writes a trace line.
//
//	-call clock       wasi clock_time_get (time.Now): the wasi site
//	-call sock_listen mangosim.sock_listen on fd -1 (EBADF): the socket site
//	-call crc32       mangosim.crc32_update of zero bytes: the fastpath site
//	-call statfs      mangosim.statfs, ENOSYS: the mmap site
//	-call proc_kill   mangosim.proc_kill of a pid that does not exist (ESRCH): the proc site
//
// The imports looped on are never a stdoverlay set's identifying import
// (stdoverlay TestIdentifyUnique: such an import is declared by that set's
// overlay files alone), so each is a second export of its site: sock_listen,
// crc32_update and statfs beside sock_name, sha256_block and syscall_set;
// proc_kill once Set.Exec.Detect names the other four. The sched and yield
// sites export their set's identifying import and nothing else, so no
// direct import reaches them.
//
// A bounded run ends with one line, "FINAL ok <call> <n>".
package main

import (
	"flag"
	"fmt"
	"time"
	"unsafe"
)

//go:wasmimport mangosim sock_listen
func sockListen(fd, backlog int32) int32

//go:wasmimport mangosim crc32_update
func crc32Update(poly, crc uint32, p unsafe.Pointer, n uint32) uint32

//go:wasmimport mangosim statfs
func statfs() uint32

//go:wasmimport mangosim proc_kill
func procKill(pid, sig int32) int32

var (
	call = flag.String("call", "clock", "the host call to loop on")
	n    = flag.Int("n", 0, "iterations, 0 = forever")
)

var scratch [16]byte

func main() {
	flag.Parse()
	var f func()
	switch *call {
	case "clock":
		f = func() { _ = time.Now() }
	case "sock_listen":
		f = func() { _ = sockListen(-1, 0) }
	case "crc32":
		f = func() { _ = crc32Update(0xedb88320, 0, unsafe.Pointer(&scratch[0]), 0) } // the IEEE polynomial
	case "statfs":
		f = func() { _ = statfs() }
	case "proc_kill":
		f = func() { _ = procKill(1<<20, 0) }
	default:
		fmt.Println("FINAL unknown call", *call)
		return
	}
	for i := 0; *n == 0 || i < *n; i++ {
		f()
	}
	fmt.Printf("FINAL ok %s %d\n", *call, *n)
}
