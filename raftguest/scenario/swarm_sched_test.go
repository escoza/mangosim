package scenario

import (
	"reflect"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
)

// wasmImporting is a module that only imports the named functions (all that
// host.SchedMode reads).
func wasmImporting(imports ...[2]string) []byte {
	sec := []byte{byte(len(imports))}
	for _, im := range imports {
		sec = append(sec, byte(len(im[0])))
		sec = append(sec, im[0]...)
		sec = append(sec, byte(len(im[1])))
		sec = append(sec, im[1]...)
		sec = append(sec, 0, 0) // func, type 0
	}
	m := []byte("\x00asm\x01\x00\x00\x00")
	m = append(m, 2, byte(len(sec)))
	return append(m, sec...)
}

// A swarm sched draw is applied only by a guest that has the sched set; on
// one without it the effective mode is fifo (no -schedmode anywhere), while
// the draw itself, and so every other knob of the seed, is unchanged.
func TestSwarmSchedNotAppliedWithoutSet(t *testing.T) {
	stock := wasmImporting([2]string{"wasi_snapshot_preview1", "fd_write"})
	sets := wasmImporting([2]string{"wasi_snapshot_preview1", "fd_write"}, [2]string{"mangosim", "sched_seed"})
	if host.SchedMode(stock) != "" || host.SchedMode(sets) == "" {
		t.Fatalf("test modules: stock %q, with set %q", host.SchedMode(stock), host.SchedMode(sets))
	}
	o := swarmOpts(host.SwarmModeSched)
	nonDefault := 0
	for seed := uint64(1); seed <= 60; seed++ {
		c := host.SwarmDraw(seed, o.SwarmSpace())
		want := c.Sched
		if want == host.SchedRandom {
			want = ""
		}
		withSet, c1, err := Resolve(seed, o, GuestOf(sets))
		if err != nil {
			t.Fatal(err)
		}
		noSet, c2, err := Resolve(seed, o, GuestOf(stock))
		if err != nil {
			t.Fatal(err)
		}
		if withSet.Sched != want || noSet.Sched != "" {
			t.Fatalf("seed %d: drawn %q, with set %q, without %q", seed, c.Sched, withSet.Sched, noSet.Sched)
		}
		if !reflect.DeepEqual(*c1, *c2) || !reflect.DeepEqual(*c1, c) {
			t.Fatalf("seed %d: the recorded draw changed with the guest", seed)
		}
		a, b := sim.Args(withSet), sim.Args(noSet)
		if want != "" {
			nonDefault++
			if !strings.Contains(strings.Join(a, " "), "-schedmode "+want) {
				t.Errorf("seed %d: guest with the set lost its mode: %v", seed, a)
			}
			// Replaying the recorded args reproduces the mode.
			if back := parseOpts(t, a); back.Sched != want {
				t.Errorf("seed %d: args %v replay as %q", seed, a, back.Sched)
			}
			if !strings.Contains(ReplayCommand(seed, withSet, GuestOf(sets)), "-schedmode "+want) {
				t.Errorf("seed %d: replay command lost the mode", seed)
			}
		}
		if strings.Contains(strings.Join(b, " "), "schedmode") || strings.Contains(ReplayCommand(seed, noSet, GuestOf(stock)), "schedmode") {
			t.Errorf("seed %d: args %v hold -schedmode on a guest without the set", seed, b)
		}
		// Apart from the mode the two runs are the same configuration.
		withSet.Sched = ""
		if !reflect.DeepEqual(withSet, noSet) {
			t.Errorf("seed %d: the guest changed more than the mode", seed)
		}
	}
	if nonDefault == 0 {
		t.Fatal("no seed drew a non-default mode")
	}
}
