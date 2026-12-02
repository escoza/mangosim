package host

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/goenv"
)

// Tests of the memory.grow watch (memgrow.go): a refused grow is recorded at
// the default cap too, where wazero's own limit refuses it before the
// allocator sees it.

// memCapRow is one guest run of the default-cap tests: memhog's args, and
// whether MemCapHit must name n0.0.
type memCapRow struct {
	name  string
	wasm  []byte
	fast  bool
	args  []string
	hit   bool
	trace string // a line the trace must hold
}

// runMemCapRows runs each row at Config.MemPages 0: every guest exits 2,
// and MemCapHit is [n0.0] exactly when the row's hit is set.
func runMemCapRows(t *testing.T, rows []memCapRow) {
	t.Helper()
	for _, c := range rows {
		t.Run(c.name, func(t *testing.T) {
			cfg := memhogCfg(1, 1, c.args...)
			cfg.Fast = c.fast
			r, err := Run(c.wasm, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(r.Trace, []byte("n0.0  exit 2\n")) || !bytes.Contains(r.Trace, []byte(c.trace)) {
				t.Fatalf("want exit 2 and %q:\n%s", c.trace, tail(r.Trace, 12))
			}
			if got := fmt.Sprint(r.MemCapHit); (got == "[n0.0]") != c.hit || (!c.hit && r.MemCapHit != nil) {
				t.Fatalf("MemCapHit %q, want hit=%v\n%s", r.MemCapHit, c.hit, tail(r.Trace, 12))
			}
		})
	}
}

// TestMemCapDefaultJump: at Config.MemPages 0 a real guest whose one grow
// jumps past 4 GiB (64 MiB in use, then a 4032 MiB slab: the bbolt RE-4
// shape) is named in Result.MemCapHit: wazero's own 65536-page limit refuses
// the memory.grow before the allocator sees it, the rewritten
// runtime.growMemory records the -1, and node.exited reads it. A guest that
// dies of a make the runtime rejects without growing memory is not, nor is
// one that stays under the bound. A stripped module (no name section, as
// go test -exec runs) is watched too: the body is matched, not the name.
// The refused grow is never allocated, so this is cheap (max RSS measured
// in the PR body); TestMemCapDefaultBound is the creep to the bound.
func TestMemCapDefaultJump(t *testing.T) {
	stripped := memhogStripped(t)
	jump := []string{"-slabs", "64,4032", "-code", "-1"}
	runMemCapRows(t, []memCapRow{
		{"jump/fast", memhogWasm(t), true, jump, true, "fatal error: out of memory"},
		{"jump/slow", memhogWasm(t), false, jump, true, "fatal error: out of memory"},
		{"jump/stripped", stripped, false, jump, true, "fatal error: out of memory"},
		{"makeslice/slow", stripped, false, []string{"-huge", "-code", "-1"}, false, "makeslice: len out of range"},
		{"under/fast", memhogWasm(t), true, []string{"-slabs", "8,64", "-after", "100ms", "-code", "2"}, false, "| SLABS 2"},
	})
}

// memCapBigEnv opts in to the tests whose guests really grow to the 4 GiB
// bound. The host's linear memory grows by copying, so such a run holds the
// whole heap resident and more: run them alone (go test -p=1, never beside
// another package's tests).
const memCapBigEnv = "MANGOSIM_MEMCAP_BIG"

// TestMemCapDefaultBound: at Config.MemPages 0 a real guest whose heap
// creeps up to 4 GiB in 256 MiB slabs is named in Result.MemCapHit, at the
// grow that crosses the bound, and one that grows to 1 GiB is not. It costs
// gigabytes of RSS (measured in the PR body), so it runs only with
// MANGOSIM_MEMCAP_BIG=1; TestMemCapDefaultJump drives the same record path
// cheaply.
func TestMemCapDefaultBound(t *testing.T) {
	if os.Getenv(memCapBigEnv) != "1" {
		t.Skip("set " + memCapBigEnv + "=1 to run (a 4 GiB guest heap; run alone)")
	}
	stripped := memhogStripped(t)
	creep := strings.TrimSuffix(strings.Repeat("256,", 17), ",")
	runMemCapRows(t, []memCapRow{
		{"creep/slow", stripped, false, []string{"-slabs", creep, "-code", "-1"}, true, "fatal error: out of memory"},
		{"under/fast", memhogWasm(t), true, []string{"-slabs", "64,1024", "-after", "100ms", "-code", "2"}, false, "| SLABS 2"},
	})
}

// memhogStripped is testdata/memhog built with -ldflags=-s: no name
// section, like a go test binary. Fast finds its functions in the Go
// function table (CanFast true); the rows that take it run it with Fast off,
// the reference path.
func memhogStripped(t *testing.T) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "s.wasm")
	gocmd, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(gocmd, "build", "-ldflags=-s", "-o", out, "./testdata/memhog")
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(moduleTable(t, b).info.funcIdx); n != 0 || !DefaultCompiler().CanFast(b) {
		t.Fatalf("the stripped memhog names %d functions; CanFast %v", n, DefaultCompiler().CanFast(b))
	}
	return b
}
