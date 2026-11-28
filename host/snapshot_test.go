package host

import (
	"bytes"
	"testing"
	"time"
)

func traceDiff(t *testing.T, what string, a, b []byte) {
	t.Helper()
	if bytes.Equal(a, b) {
		return
	}
	al, bl := bytes.Split(a, []byte("\n")), bytes.Split(b, []byte("\n"))
	for i := 0; i < len(al) && i < len(bl); i++ {
		if !bytes.Equal(al[i], bl[i]) {
			t.Fatalf("%s: traces differ at line %d:\n  %s\n  %s", what, i+1, al[i], bl[i])
		}
	}
	t.Fatalf("%s: traces differ in length: %d vs %d lines", what, len(al), len(bl))
}

// TestFastSameTrace: the fast instantiation path (stripped data segments,
// pooled runtime) gives byte-identical traces, with faults and kills.
func TestFastSameTrace(t *testing.T) {
	for _, seed := range []uint64{2, 7} {
		c := cfg(seed, false, true)
		slow := run(t, c)
		c.Fast = true
		fast := run(t, c)
		traceDiff(t, "fast vs slow", slow.Trace, fast.Trace)
	}
}

// TestForkKeepEqualsFresh: snapshot mid-run (with Keep, so nothing is
// re-seeded), restore into fresh instances, continue: the full trace equals
// the uninterrupted run. Snapshot points at boot, before the kill, and
// while the killed node is down.
func TestForkKeepEqualsFresh(t *testing.T) {
	for _, seed := range []uint64{2, 3} {
		c := cfg(seed, false, true)
		c.Fast = true
		want := run(t, c)
		for _, at := range []time.Duration{0, 300 * time.Millisecond, 1200 * time.Millisecond, 3 * time.Second} {
			c.Branch = &Branch{At: at, Keep: true}
			fresh := run(t, c)
			traceDiff(t, "fresh with Keep branch vs plain", want.Trace, fresh.Trace)
			sn, err := TakeSnapshot(guestWasm, c)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ { // a snapshot can be forked repeatedly
				got, err := sn.Fork(0, nil)
				if err != nil {
					t.Fatal(err)
				}
				traceDiff(t, "fork(keep) vs fresh", want.Trace, got.Trace)
			}
			t.Logf("seed %d at %v: snapshot at %v, %d MiB of guest memory, taken in %v", seed, at, sn.At, sn.Bytes>>20, sn.Take.Round(time.Millisecond))
		}
	}
}

// TestForkReseedEqualsFresh: a fork that re-seeds at the branch point equals
// a fresh run that re-seeds at the same point, and different branch seeds
// give different traces.
func TestForkReseedEqualsFresh(t *testing.T) {
	c := cfg(0, false, true)
	c.Fast = true
	for _, at := range []time.Duration{0, 800 * time.Millisecond} {
		c.Branch = &Branch{At: at}
		sn, err := TakeSnapshot(guestWasm, c)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, seed := range []uint64{1, 2, 3, 4} {
			cc := c
			cc.Branch = &Branch{At: at, Seed: seed}
			want := run(t, cc)
			got, err := sn.Fork(seed, nil)
			if err != nil {
				t.Fatal(err)
			}
			traceDiff(t, "fork(seed) vs fresh(seed)", want.Trace, got.Trace)
			seen[got.TraceHash] = true
		}
		if len(seen) != 4 {
			t.Fatalf("at %v: 4 branch seeds gave %d distinct traces", at, len(seen))
		}
	}
}
