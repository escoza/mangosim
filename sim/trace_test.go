package sim

import (
	"bytes"
	"os"
	"reflect"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// TestResultTraceStable pins one of the two fields that docs/compatibility.md
// promises through Result's embedded *host.Result: Trace, the run's trace
// text as []byte. Result.Lines does not replace it: Lines returns only what
// guest nodes printed ("<time> n<k>.<inc> | <text>"), and the host's own
// lines (a "disk crash:", a fault, a plan line) have no bar, so a check that
// reads one reads r.Trace. A seed's crash count needs no line reading:
// r.DiskCrashes is that count (docs/writing-tests.md; host's
// TestResultDiskCrashes pins it to the "disk crash:" lines counted here,
// and TestResultDiskCrashesStable below pins its name and type).
// The trace is a recorded raft trace (cmd/mangosim/testdata/preflip, never
// re-recorded).
func TestResultTraceStable(t *testing.T) {
	f, ok := reflect.TypeFor[Result]().FieldByName("Trace")
	if !ok || f.Type != reflect.TypeFor[[]byte]() || len(f.Index) != 2 || f.Index[0] != 1 {
		t.Fatalf("Result.Trace = %+v, found %v: want the []byte field Trace of the embedded *host.Result", f, ok)
	}
	b, err := os.ReadFile("../cmd/mangosim/testdata/preflip/raft.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, body, ok := bytes.Cut(b, []byte("\n")) // the header line is not part of Result.Trace
	if !ok || !host.HasTraceHeader(b) {
		t.Fatal("preflip/raft.txt has no trace header line")
	}
	r := &Result{Seed: 14, Result: &host.Result{Trace: body}}
	if n := bytes.Count(r.Trace, []byte("disk crash:")); n != 12 {
		t.Errorf("bytes.Count(r.Trace, \"disk crash:\") = %d, want the 12 the recorded trace holds", n)
	}
	if ls := r.Lines("disk crash:"); len(ls) != 0 {
		t.Errorf("Lines(\"disk crash:\") = %d lines, want 0: a host line is not a guest line", len(ls))
	}
	guest := 0
	for _, l := range strings.Split(string(body), "\n") {
		if lineRE.MatchString(l) {
			guest++
		}
	}
	if ls := r.Lines(""); guest == 0 || len(ls) != guest {
		t.Errorf("Lines(\"\") = %d lines, want every guest line of the trace (%d)", len(ls), guest)
	}
}

// TestResultDiskCrashesStable pins the other field docs/compatibility.md
// promises through Result's embedded *host.Result: DiskCrashes, the run's
// disk crash count as an int, one per "disk crash:" line of Trace. The API
// pin does not reach it: TestAPISurface records the embed alone (the line
// "Result.Result -> host.Result" of the golden
// internal/codecheck/testdata/apisurface/sim.txt) and no field of
// host.Result, so a rename of host.Result.DiskCrashes, or a change of its
// type, moves no golden; only host's own test build refuses it. host's
// TestResultDiskCrashes pins the count to the lines; this test pins the
// name, the type and the path (through the embed: Index [1 k]).
func TestResultDiskCrashesStable(t *testing.T) {
	f, ok := reflect.TypeFor[Result]().FieldByName("DiskCrashes")
	if !ok || f.Type != reflect.TypeFor[int]() || len(f.Index) != 2 || f.Index[0] != 1 {
		t.Fatalf("Result.DiskCrashes = %+v, found %v: want the int field DiskCrashes of the embedded *host.Result, which docs/compatibility.md promises is stable", f, ok)
	}
}
