package main

// TestExecGrowToLimitIsMemoryCap: a Go guest that runs out of its 4 GiB
// linear memory one wasm page at a time is a memory cap hit (inconclusive),
// never a crash. Before the cap was held one page under the engine's limit
// (host/memcap.go), the compiler engine read a 65536-page memory as empty,
// the guest trapped "out of bounds memory access" inside its own
// runtime.growMemory, and the seed came out "the test binary crashed".
// badger's TestCloseDBWhileReading ended that way on every seed. The cap
// itself is covered without a guest by host's TestMemCapEngineLimit.

import (
	"fmt"
	"os"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

const closewhilereadDir = "testdata/exec/closewhileread"

// memCapBigEnv opts in to the test whose guest really grows to the 4 GiB
// bound: the host's linear memory grows by copying, so the run holds
// gigabytes resident. The same switch as host's TestMemCapDefaultBound.
const memCapBigEnv = "MANGOSIM_MEMCAP_BIG"

func TestExecGrowToLimitIsMemoryCap(t *testing.T) {
	if os.Getenv(memCapBigEnv) != "1" {
		t.Skip("set " + memCapBigEnv + "=1 to run (a 4 GiB guest heap)")
	}
	wasm := buildTestWasm(t, closewhilereadDir)
	rc, out, rep := runExec(t, closewhilereadDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_TIMEOUT": "10m0s"})
	const want = "memory cap: n0.0 (guest linear memory limit 4 GiB: a bound of the simulator's wasm32 guest, not the test's failure)"
	var got, class, roll string
	if len(rep.Tests) == 1 {
		roll = rep.Tests[0].Rollup
		if len(rep.Tests[0].Seeds) == 1 {
			class = rep.Tests[0].Seeds[0].Class
			got = rep.Tests[0].Seeds[0].Reason
		}
	}
	if rc != 3 || roll != rollInconclusive || class != clsInconclusive || got != want {
		t.Errorf("exit %d, roll-up %q, class %q, reason %q; want exit 3, %q, %q and the reason %q\n%s", rc, roll, class, got, rollInconclusive, clsInconclusive, want, out)
	}

	// The exec verdict alone cannot see a cap one page lower. A Go guest's
	// runtime asks memory.grow in 4- and 256-page steps and its reachable
	// memory sizes are 65528, 65536, ...: a cap of 65534 and the head's
	// 65535 refuse the same grow, and the guest's own out-of-memory line is
	// byte-identical under both (job f1r1-execmeasure2, the fixture's
	// `cannot allocate 524288-byte block (4270129152 in use)`). The same
	// fixture through the host peaks at 65528 pages on the head too (job
	// f1r1-exec-head). A module that grows one page at a time does see the
	// last legal page: 65535 pages are granted at the head and refused one
	// page lower, which is the cap the exec run uses.
	hr, err := host.Run(growOnePageWasm(), host.Config{
		RunSpec: host.RunSpec{Seed: 1, Nodes: 1, Servers: 1, StopAt: 10 * time.Minute, Net: host.DefaultNet()},
		Harness: host.Harness{WallLimit: 2 * time.Minute, WallLimitCalls: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if hr.PeakMemPages != 65535 || fmt.Sprint(hr.MemCapHit) != "[n0.0]" {
		t.Errorf("a guest that grows one page at a time: peak %d pages, MemCapHit %q; want 65535 pages and [n0.0]\n%s", hr.PeakMemPages, hr.MemCapHit, hr.Trace)
	}
}

// growOnePageWasm is a wasm module whose _start calls memory.grow(1) until
// it returns -1, so the last granted page is the cap's own. It is not a Go
// module (no Go runtime), so it grows in the step the cap is stated in.
func growOnePageWasm() []byte {
	body := []byte{
		0x00,       // no locals
		0x02, 0x40, // block
		0x03, 0x40, // loop
		0x41, 0x01, // i32.const 1
		0x40, 0x00, // memory.grow 0
		0x41, 0x7f, // i32.const -1
		0x47,       // i32.ne
		0x0d, 0x00, // br_if 0
		0x0b, // end loop
		0x0b, // end block
		0x0b, // end function
	}
	exp := append(uleb(1), wname("_start")...)
	exp = append(exp, 0x00, 0x00) // function 0
	return wcat(
		[]byte("\x00asm\x01\x00\x00\x00"),
		wsec(1, []byte{1, 0x60, 0, 0}), // one type: func()
		wsec(3, []byte{1, 0}),          // one function, type 0
		wsec(5, []byte{1, 0, 1}),       // one memory, min 1 page, no max
		wsec(7, exp),                   // export _start
		wsec(10, append(uleb(1), append(uleb(uint32(len(body))), body...)...)), // one body
	)
}
