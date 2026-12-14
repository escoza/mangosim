package host

import "testing"

// TestCapMonoReadsRunEnding: maxCapMonoReads reports the run-ending
// incarnation's streak, the last cap refusal in exit order, and only when it
// is a root node. An un-waited dead child's streak is not the test's (review
// pr77-gemini-r3 claim 3).
func TestCapMonoReadsRunEnding(t *testing.T) {
	root := func(name string, streak int) *node { return &node{name: name, capMonoReads: streak} }
	child := func(name string, streak int) *node {
		return &node{name: name, capMonoReads: streak, proc: &proc{}}
	}
	check := func(label string, nodes, procs []*node, hit []string, want int64) {
		byName := map[string]*node{}
		for _, n := range append(append([]*node{}, nodes...), procs...) {
			if n != nil {
				byName[n.name] = n
			}
		}
		s := &Sim{nodes: nodes, procs: simProcs{procs: procs}, mem: simMem{memCapHit: hit}, byName: byName}
		if got := s.maxCapMonoReads(); got != want {
			t.Fatalf("%s: maxCapMonoReads = %d, want %d", label, got, want)
		}
	}
	check("last_root", []*node{root("n0.0", 100), root("n1.0", 5000)}, nil, []string{"n0.0", "n1.0"}, 5000)
	check("child_first_root_ends", []*node{root("n0.0", 0)}, []*node{child("n0.0/p1", 5000)},
		[]string{"n0.0/p1", "n0.0"}, 0)
	check("last_is_child", []*node{root("n0.0", 4000)}, []*node{child("n0.0/p1", 5000)},
		[]string{"n0.0", "n0.0/p1"}, 0)
	check("none", []*node{root("n0.0", 0)}, nil, nil, 0)
	check("unknown_name", []*node{root("n0.0", 0)}, nil, []string{"n9.9"}, 0)
}
