package host

import (
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
)

// The fork field round-trips through a trace file, is absent (omitempty) from
// a header without it, so old files parse and the bytes of existing headers
// are unchanged, and Diff reports a fork marker that differs.
func TestForkHeaderRoundTrip(t *testing.T) {
	body := []byte("0.000000000 sim x\n")
	plain := NewHeader([]byte("wasm"), 7, []string{"-seed", "7"}, disk.Strict)
	pb := plain.Marshal(body)
	if strings.Contains(string(pb), `"fork"`) {
		t.Fatalf("a plain header mentions fork: %s", pb)
	}
	got, gotBody, err := ReadTraceFile(pb, TraceForRerun)
	if err != nil || got.Fork != nil || string(gotBody) != string(body) {
		t.Fatalf("plain: %v %+v %q", err, got, gotBody)
	}

	fh := NewForkHeader([]byte("wasm"), 2, 1500*time.Millisecond, 9, []string{"-seed", "9"}, disk.Strict)
	fb := fh.Marshal(body)
	if !strings.Contains(string(fb), `"fork":{"base":2,"at":"1.5s","seed":9}`) {
		t.Fatalf("fork header: %s", fb)
	}
	got, _, err = ReadTraceFile(fb, TraceForRerun)
	if err != nil || got.Fork == nil || *got.Fork != (ForkInfo{Base: 2, At: "1.5s", Seed: 9}) || got.Seed != 9 {
		t.Fatalf("fork: %v %+v", err, got)
	}
	d, err := time.ParseDuration(got.Fork.At)
	if err != nil || d != 1500*time.Millisecond {
		t.Fatalf("At does not round-trip: %v %v", d, err)
	}

	// Diff: same build and same fork -> empty; a fork against a seed, or a
	// different fork -> a "fork:" line.
	if d := got.Diff(fh); len(d) != 0 {
		t.Fatalf("same fork: %v", d)
	}
	if d := got.Diff(plain); len(d) != 1 || !strings.HasPrefix(d[0], "fork: trace has base 2 at 1.5s seed 9, this run has none") {
		t.Fatalf("fork vs seed: %v", d)
	}
	other := fh
	other.Fork = &ForkInfo{Base: 2, At: "2s", Seed: 9}
	if d := got.Diff(other); len(d) != 1 || !strings.HasPrefix(d[0], "fork:") {
		t.Fatalf("different fork: %v", d)
	}
	if d := plain.Diff(plain); len(d) != 0 {
		t.Fatalf("plain vs plain: %v", d)
	}
}
