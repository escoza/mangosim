package shrink

import (
	"sort"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

// shrinkPoint are the fault-kind rows shrink never merges: point faults
// (a kill or power loss with its restart, a clock step). Every other row
// is a window (host.IsWindow) or a disk state (host.IsDiskState) and
// merges; a row a PR appends that is neither fails TestMergeEveryTimedKind
// until it is classified here or flagged in host's table.
var shrinkPoint = map[string]bool{host.FKill: true, host.FPowerLoss: true, host.FPowerLossAll: true, host.FClockStep: true, host.FCrossFile: true}

// Every fault-kind row (host.TimedKinds): two overlapping events of the
// kind on the same node merge into one covering both, unless the kind is a
// point fault; on different nodes, windows never merge (isolate-leader
// names no node, so it has no such pair).
func TestMergeEveryTimedKind(t *testing.T) {
	kinds := host.TimedKinds()
	if len(kinds) < 14 {
		t.Fatalf("host.TimedKinds() = %v, want at least the 14 rows", kinds)
	}
	ev := func(k string, at, dur time.Duration, nodes ...int) host.FaultEvent {
		return host.FaultEvent{Kind: k, At: host.Dur(at), Dur: host.Dur(dur), Nodes: nodes, Factor: 10}
	}
	for _, k := range kinds {
		var nodes []int
		if k != host.FIsolate {
			nodes = []int{1}
		}
		m, ok := merge(ev(k, time.Second, time.Second, nodes...), ev(k, 1500*time.Millisecond, 2*time.Second, nodes...))
		if want := !shrinkPoint[k]; ok != want {
			t.Errorf("%s: overlapping pair merged=%v, want %v (point kinds: %v)", k, ok, want, shrinkPoint)
			continue
		}
		if ok && (m.At != host.Dur(time.Second) || m.Dur != host.Dur(2500*time.Millisecond)) {
			t.Errorf("%s: merged to %v for %v, want 1s for 2.5s", k, m.At, m.Dur)
		}
		if k != host.FIsolate {
			if _, ok := merge(ev(k, time.Second, time.Second, 1), ev(k, 1500*time.Millisecond, 2*time.Second, 2)); ok {
				t.Errorf("%s: merged events on different nodes", k)
			}
		}
	}
	for _, k := range []string{host.FDiskEIO, host.FNetDrop, host.FDiskPick, "no-such-kind"} {
		if _, ok := merge(ev(k, time.Second, time.Second, 1), ev(k, time.Second, time.Second, 1)); ok {
			t.Errorf("%s: merged a kind that is not a window", k)
		}
	}
}

// Two slow-io windows on one node merge into one window from the earlier
// start to the later end, with the larger factor: overlapping, touching
// (end == start) and apart (the merged window spans the gap, as every
// window kind's merge does). Different nodes or kinds never merge.
func TestMergeSlowIO(t *testing.T) {
	s := func(v string) host.Dur { d, _ := time.ParseDuration(v); return host.Dur(d) }
	io := func(id int, at, dur string, f, node int) host.FaultEvent {
		return host.FaultEvent{ID: id, Kind: host.FSlowIO, At: s(at), Dur: s(dur), Factor: f, Nodes: []int{node}}
	}
	for _, c := range []struct {
		name    string
		a, b    host.FaultEvent
		ok      bool
		at, dur host.Dur
	}{
		{"overlap", io(3, "1s", "2s", 10, 1), io(2, "2s", "2s", 20, 1), true, s("1s"), s("3s")},
		{"overlap reversed", io(2, "2s", "2s", 20, 1), io(3, "1s", "2s", 10, 1), true, s("1s"), s("3s")},
		{"touching", io(3, "1s", "1s", 10, 1), io(2, "2s", "2s", 20, 1), true, s("1s"), s("3s")},
		{"apart", io(3, "1s", "1s", 10, 1), io(2, "3s", "1s", 20, 1), true, s("1s"), s("3s")},
		{"contained", io(3, "1s", "3s", 10, 1), io(2, "2s", "1s", 20, 1), true, s("1s"), s("3s")},
		{"other node", io(3, "1s", "2s", 10, 1), io(2, "2s", "2s", 20, 2), false, 0, 0},
		{"other kind", io(3, "1s", "2s", 10, 1), host.FaultEvent{Kind: host.FSlowDisk, At: s("2s"), Dur: s("2s"), Factor: 20, Nodes: []int{1}}, false, 0, 0},
	} {
		m, ok := merge(c.a, c.b)
		if ok != c.ok {
			t.Errorf("%s: merged=%v, want %v", c.name, ok, c.ok)
			continue
		}
		if ok && (m.At != c.at || m.Dur != c.dur || m.Factor != 20 || m.ID != 2 || m.Kind != host.FSlowIO || len(m.Nodes) != 1 || m.Nodes[0] != 1) {
			t.Errorf("%s: merged %+v, want slow-io id 2 n1 at %v for %v x20", c.name, m, c.at, c.dur)
		}
	}
}

// Isolate-leader is a window kind whose Nodes are always empty, and JSON
// writes neither nil nor []int{} as "nodes" (omitempty), so one event's
// Nodes may be nil where the other's is []int{}: both are the empty node
// set and the two merge (#997 r2). A point kind never merges, equal node
// sets included.
func TestMergeIsolateNilEmptyNodes(t *testing.T) {
	ev := func(kind string, nodes []int) host.FaultEvent {
		return host.FaultEvent{ID: 3, At: host.Dur(time.Second), Kind: kind, Nodes: nodes, Dur: host.Dur(time.Second)}
	}
	for _, c := range []struct {
		name string
		a, b host.FaultEvent
		ok   bool
	}{
		{"isolate nil and empty", ev(host.FIsolate, nil), ev(host.FIsolate, []int{}), true},
		{"isolate empty and nil", ev(host.FIsolate, []int{}), ev(host.FIsolate, nil), true},
		{"isolate nil and nil", ev(host.FIsolate, nil), ev(host.FIsolate, nil), true},
		{"isolate empty and empty", ev(host.FIsolate, []int{}), ev(host.FIsolate, []int{}), true},
		{"kill nil and empty", ev(host.FKill, nil), ev(host.FKill, []int{}), false},
	} {
		m, ok := merge(c.a, c.b)
		if ok != c.ok {
			t.Errorf("%s: merged=%v, want %v", c.name, ok, c.ok)
			continue
		}
		if ok && (m.Kind != host.FIsolate || m.ID != 3 || m.At != host.Dur(time.Second) || m.Dur != host.Dur(time.Second)) {
			t.Errorf("%s: merged %+v, want the isolate-leader at 1s for 1s", c.name, m)
		}
	}
}

// Through Shrink: the bug needs node 1's slow-io windows to cover [1s, 4s).
// Neither of the two overlapping windows can go alone, so the 1-minimal
// plan has both; the merge into one [1s, 4s) window keeps the class.
func TestShrinkMergesSlowIO(t *testing.T) {
	s := func(v string) host.Dur { d, _ := time.ParseDuration(v); return host.Dur(d) }
	p := &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: 1, Faults: []host.FaultEvent{
		{ID: 0, At: s("1s"), Kind: host.FSlowIO, Nodes: []int{1}, Dur: s("2s"), Factor: 10},
		{ID: 1, At: s("2s"), Kind: host.FSlowIO, Nodes: []int{1}, Dur: s("2s"), Factor: 20},
	}}
	test := func(c Candidate) ([]string, string, error) {
		var w [][2]host.Dur
		for _, e := range c.Plan.Faults {
			if e.Kind == host.FSlowIO && len(e.Nodes) == 1 && e.Nodes[0] == 1 {
				w = append(w, [2]host.Dur{e.At, e.At + e.Dur})
			}
		}
		sort.Slice(w, func(i, j int) bool { return w[i][0] < w[j][0] })
		reach := s("1s")
		for _, x := range w {
			if x[0] <= reach {
				reach = max(reach, x[1])
			}
		}
		if reach < s("4s") {
			return []string{"other"}, "other", nil
		}
		if len(w) == 1 {
			return []string{"slow"}, "merged", nil
		}
		return []string{"slow"}, "orig", nil
	}
	r, err := Shrink(Candidate{Plan: p}, test, Options{Budget: 50})
	if err != nil {
		t.Fatal(err)
	}
	f := r.Best.Plan.Faults
	if r.ID != "merged" || len(f) != 1 || f[0].Kind != host.FSlowIO || f[0].At != s("1s") || f[0].Dur != s("3s") || f[0].Factor != 20 {
		t.Fatalf("best %+v id=%s derived %q", f, r.ID, r.Derived)
	}
}
