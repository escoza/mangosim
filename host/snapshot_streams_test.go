package host

// Every random stream is deep-copied into a clone of its Sim (snapshot.go,
// clone): a *rand.Rand the copy leaves shared is one PCG two runs draw from,
// a data race under -j and a trace that depends on the interleaving. Sim's
// own streams are listed once, in simStreams (sim.go): initStreams creates
// them and clone copies them row by row. TestSnapshotCopiesEveryStream
// holds that list to the struct by reflection, so a new *rand.Rand field of
// Sim cannot be missed, and checks clone on two sources: a Sim built by
// initStreams and drawn from (not itself a clone, so a copy at the wrong
// state is seen), and a real TakeSnapshot (the snapshot is a clone; its
// streams must be registered, and a clone of it copies each again). The
// walk covers Sim's fields and those of the struct groups it holds by value
// (clk today); a stream reached through a pointer, a slice or a map is
// another object's, which cloner.node and cloner.disk copy
// (TestApplyBranchChildStream, TestClockChargeFork). ClockCharge is run off
// and on, so the one conditional stream, clk.clockRng, is checked as nil
// that stays nil and as a live pointer.

import (
	"bytes"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
	"time"
)

// randPtrType is *rand.Rand, the field type simRandPaths looks for.
var randPtrType = reflect.TypeOf((*rand.Rand)(nil))

// simRandPaths returns the dotted path of every *rand.Rand field of struct
// type t: its own fields, then recursively those of a field of struct type
// (prefix is the path so far, "" at Sim), in declaration order. A pointer,
// slice or map field is not walked: what it reaches is another object's
// state.
func simRandPaths(t reflect.Type, prefix string) []string {
	var paths []string
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		switch {
		case f.Type == randPtrType:
			paths = append(paths, prefix+f.Name)
		case f.Type.Kind() == reflect.Struct:
			paths = append(paths, simRandPaths(f.Type, prefix+f.Name+".")...)
		}
	}
	return paths
}

// simField returns sim's field at path, one of simRandPaths's.
func simField(sim *Sim, path string) reflect.Value {
	v := reflect.ValueOf(sim).Elem()
	for _, name := range strings.Split(path, ".") {
		v = v.FieldByName(name)
	}
	return v
}

// pcgStates returns each registered stream of s by pointer with its PCG's
// state, so two streams compare by what they would draw next.
func pcgStates(s *Sim) map[uintptr][]byte {
	out := make(map[uintptr][]byte, len(s.pcg))
	for r, p := range s.pcg {
		b, err := p.MarshalBinary()
		if err != nil {
			panic(err) // rand.PCG.MarshalBinary never fails
		}
		out[reflect.ValueOf(r).Pointer()] = b
	}
	return out
}

// drawnSim is a Sim built the way Run builds its streams (initStreams, then
// initClockCharge when charge is above 0), with no guest, whose every
// stream has drawn three values: a copy of it must start from that state,
// not from the stream's first value.
func drawnSim(charge time.Duration) *Sim {
	s := &Sim{cfg: Config{RunSpec: RunSpec{Seed: 9}}, pcg: map[*rand.Rand]*rand.PCG{}}
	s.cfg.ClockCharge = charge
	s.initStreams()
	s.initClockCharge()
	for r := range s.pcg {
		r.Uint64()
		r.Uint64()
		r.Uint64()
	}
	return s
}

// streamSnapshot snapshots guestWasm with the kv harness faults and
// Config.ClockCharge set to charge, at a branch point that re-seeds.
func streamSnapshot(t *testing.T, charge time.Duration) *Snapshot {
	t.Helper()
	c := cfg(9, false, true)
	c.Fast = true
	c.ClockCharge = charge
	c.Branch = &Branch{At: 5 * time.Millisecond, Seed: 77}
	sn, err := TakeSnapshot(guestWasm, c)
	if err != nil {
		t.Fatalf("ClockCharge %v: %v", charge, err)
	}
	return sn
}

// checkClone fails unless fork, a clone of src, gives every *rand.Rand field
// of src at paths its own registered PCG at src's state (nil stays nil), and
// a draw on any fork stream leaves every src PCG where it was.
func checkClone(t *testing.T, src, fork *Sim, paths []string) {
	t.Helper()
	before, after := pcgStates(src), pcgStates(fork)
	for _, p := range paths {
		a, b := simField(src, p), simField(fork, p)
		switch {
		case a.IsNil():
			if !b.IsNil() {
				t.Errorf("%s is nil in the source but %#x in the copy", p, b.Pointer())
			}
		case b.IsNil():
			t.Errorf("the copy's %s is nil; the source's is not", p)
		case a.Pointer() == b.Pointer():
			t.Errorf("the copy's %s is the source's own stream %#x: clone left it shared", p, a.Pointer())
		default:
			x, okx := before[a.Pointer()]
			y, oky := after[b.Pointer()]
			if !okx || !oky || !bytes.Equal(x, y) {
				t.Errorf("the copy's %s is not a registered PCG at the source's state (source in pcg %v, copy in pcg %v, equal %v)", p, okx, oky, bytes.Equal(x, y))
			}
		}
	}
	// A fork whose rand.Rand wraps the source's PCG, not a copy of it, has
	// its own pointer and the same state: it passes the checks above.
	for r := range fork.pcg {
		r.Uint64()
	}
	if got := pcgStates(src); !reflect.DeepEqual(before, got) {
		t.Error("a draw on a copy's stream moved a source PCG: the copy wraps the source's PCG instead of copying it")
	}
}

// checkSimStreamTable fails unless every *rand.Rand field of sim at paths is
// live and exactly one simStreams row points at it: a field without a row
// is created and copied by nobody, a row without a field another object's
// stream. It takes a Sim whose every stream is live.
func checkSimStreamTable(t *testing.T, sim *Sim, paths []string) {
	t.Helper()
	live, seen := map[uintptr]string{}, map[string]bool{}
	for _, p := range paths {
		v := simField(sim, p)
		if v.IsNil() {
			t.Errorf("%s is nil in the snapshot: turn its knob on in this test, so its fork copy is checked", p)
			continue
		}
		if prev, dup := live[v.Pointer()]; dup {
			t.Errorf("%s and %s hold one stream", p, prev)
			continue
		}
		live[v.Pointer()], seen[p] = p, true
	}
	named := map[string]bool{}
	for i, st := range simStreams {
		r := *st.field(sim)
		if r == nil {
			t.Errorf("simStreams[%d] is nil in the snapshot; every Sim stream is live in this fixture", i)
			continue
		}
		p, ok := live[reflect.ValueOf(r).Pointer()]
		if !ok {
			t.Errorf("simStreams[%d] holds a stream that is no *rand.Rand field of Sim", i)
			continue
		}
		if named[p] {
			t.Errorf("simStreams: two rows name %s", p)
		}
		named[p] = true
	}
	for _, p := range paths {
		if seen[p] && !named[p] {
			t.Errorf("%s is a *rand.Rand field of Sim with no row in simStreams (sim.go): add one, so initStreams creates it and clone copies it", p)
		}
	}
}

// TestSnapshotCopiesEveryStream: every *rand.Rand field of Sim has a
// simStreams row, the snapshot's streams are registered in its pcg map, and
// clone copies each stream of a built Sim and of a snapshot into its own
// registered PCG at the same state. With ClockCharge off, the clock stream
// is nil and stays nil.
func TestSnapshotCopiesEveryStream(t *testing.T) {
	paths := simRandPaths(reflect.TypeOf(Sim{}), "")
	if len(paths) < len(simStreams) {
		t.Fatalf("the walk found %d *rand.Rand fields of Sim %q, fewer than simStreams' %d rows: it is not matching", len(paths), paths, len(simStreams))
	}
	for _, charge := range []time.Duration{0, time.Microsecond} {
		t.Run("clone of a built Sim, ClockCharge "+charge.String(), func(t *testing.T) {
			src := drawnSim(charge)
			checkClone(t, src, src.clone(), paths)
		})
		t.Run("snapshot fork, ClockCharge "+charge.String(), func(t *testing.T) {
			src := streamSnapshot(t, charge).sim
			if charge > 0 {
				checkSimStreamTable(t, src, paths)
			}
			// The snapshot is itself a clone: each of its streams is
			// registered, or the clone below has no PCG to copy.
			states := pcgStates(src)
			for _, p := range paths {
				if v := simField(src, p); !v.IsNil() {
					if _, ok := states[v.Pointer()]; !ok {
						t.Errorf("the snapshot's %s is not registered in its pcg map", p)
					}
				}
			}
			if t.Failed() {
				return // a broken snapshot: the clone checks would only repeat it
			}
			checkClone(t, src, src.clone(), paths)
		})
	}
}
