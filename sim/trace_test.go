package sim

import (
	"bytes"
	"os"
	"reflect"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// TestResultTraceStable pins the one field a check reaches through Result's
// embedded *host.Result that docs/compatibility.md promises: Trace, the run's
// trace text as []byte. Result.Lines does not replace it: Lines returns only
// what guest nodes printed ("<time> n<k>.<inc> | <text>"), and the host's own
// lines (a "disk crash:", a fault, a plan line) have no bar, so the example in
// docs/writing-tests.md that counts "disk crash:" needs r.Trace. The trace is
// a recorded raft trace (cmd/mangosim/testdata/preflip, never re-recorded).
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
