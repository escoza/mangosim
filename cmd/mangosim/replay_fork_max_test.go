package main

import (
	"strings"
	"testing"
	"time"
)

// `mangosim replay -branch A:MaxUint64` used to loop for ever (`s <= b; s++`
// never ends at b = MaxUint64; review 472 N6). It must stop after the last
// seed and count exactly the seeds asked for. A regression shows as a hang,
// which the test binary's -timeout turns into a failure.
func TestBranchSeedsEndAtMaxUint64(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	trace, _ := seedTrace(t, wasm, 2, 3, 6*time.Second)
	_, so := branchTraces(t, wasmPath, trace, "2s", "18446744073709551614:18446744073709551615")
	if !strings.Contains(so, "2 forks of seed 2 at 2s: ") {
		t.Fatalf("summary:\n%s", so)
	}
}
