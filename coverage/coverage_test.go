package coverage

import (
	"reflect"
	"strings"
	"testing"

	"go.escoza.com/mangosim/trace"
)

const traceText = `0.000000000 n0.0  | raft: [INFO]  raft: initial configuration: index=1 servers="[...]"
0.400000000 n0.0  | raft: [INFO]  raft: entering candidate state: node="Node at n0:7000 [Candidate]" term=2
0.461955178 n0.0  | LEADER 2
0.461955178 n0.0  | raft: [INFO]  raft: entering leader state: leader="Node at n0:7000 [Leader]"
0.500000000 n1.0  | raft: [INFO]  raft: entering follower state: follower="Node at n1:7000 [Follower]" leader-address=n0:7000
0.600000000 n3.0  | EV effect id=c1-pay-0
0.700000000 n3.0  | H 1 2 3
1.000000000 net   held seg n0->n2 by partition until 2.5s
2.000000000 n0.0  KILL
2.100000000 n1.0  PAUSE until 3.1s
2.200000000 n1.0  SLOW DISK x20 until 4s
2.300000000 n0.1  | APPEND 1 2
2.400000000 n1.0  KILL (power loss)
2.500000000 n2.0  dial n0:7000 conn=3 fd=4 syn@2.5s
2.600000000 net   conn=3 deliver 10B 1ab to n0.1
2.700000000 n2.0  | KILL is guest text, not a fault
`

func TestAnalyze(t *testing.T) {
	want := []string{
		"ev:effect",
		"ft:n0:kill:leader",
		"ft:n0:partition-held:leader",
		"ft:n1:pause:follower",
		"ft:n1:power-loss:follower",
		"ft:n1:slow-disk:follower",
		"mk:APPEND", "mk:H", "mk:KILL", "mk:LEADER",
		"mk:raft:entering candidate state", "mk:raft:entering follower state", "mk:raft:entering leader state", "mk:raft:initial configuration",
		"sq:kill>pause", "sq:partition-held>kill", "sq:pause>slow-disk", "sq:slow-disk>power-loss",
		"st:n0:candidate:2", "st:n0:down:2", "st:n0:init:2", "st:n0:leader:2",
		"st:n1:down:0", "st:n1:follower:0",
	}
	s := Analyze([]byte(traceText))
	if got := s.Keys(); !reflect.DeepEqual(got, want) {
		t.Fatalf("keys:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	c := s.Counts()
	if (c != Counts{Events: 1, Marks: 8, States: 6, Faults: 5, Seqs: 4, Total: 24}) {
		t.Fatalf("counts %+v", c)
	}
	if c.String() != "events=1 marks=8 states=6 faults=5 seqs=4 total=24" {
		t.Fatalf("String %q", c.String())
	}
}

// Same trace, same keys: no map order or other state leaks into the result.
func TestAnalyzeDeterministic(t *testing.T) {
	a := Analyze([]byte(traceText)).Keys()
	for i := 0; i < 20; i++ {
		if b := Analyze([]byte(traceText)).Keys(); !reflect.DeepEqual(a, b) {
			t.Fatalf("run %d: %v != %v", i, b, a)
		}
	}
}

func TestAdd(t *testing.T) {
	s := Set{}
	s.AddKeys([]string{"st:a", "mk:b"})
	added := s.Add(Set{"mk:b": {}, "ft:c": {}, "ev:d": {}})
	if !reflect.DeepEqual(added, []string{"ev:d", "ft:c"}) {
		t.Fatalf("added %v", added)
	}
	if s.Counts().Total != 4 || len(s.Add(Set{"st:a": {}})) != 0 {
		t.Fatalf("set %v", s.Keys())
	}
}

// A deferred kill (host/sim.go kill, dieKilled) is a kill fault at its
// trace.KillDeferred line and puts the node down only at its trace.KillAfter
// line. Every spelling pair reads as the fsync pair does, and the pair's lines
// change the keys (a reader that dropped both would pass the equality).
func TestDeferredKillSpellings(t *testing.T) {
	tr := func(deferredLine, afterLine string) []byte {
		s := "0.461955178 n0.0  | LEADER 2\n" +
			"0.500000000 n1.0  | raft: [INFO]  raft: entering follower state: follower=x\n"
		if deferredLine != "" {
			s += "1.000000000 n0.0  " + deferredLine + "\n"
		}
		s += "1.500000000 n0.0  SLOW DISK x20 until 1.6s\n" // its role: leader while the kill waits, down after a plain kill
		if afterLine != "" {
			s += "2.000000000 n0.0  " + afterLine + "\n"
		}
		return []byte(s + "2.500000000 n1.0  SLOW DISK x20 until 4s\n")
	}
	want := Analyze(tr(trace.FmtKillDeferredFsync, trace.FmtKillAfterFsync)).Keys()
	if none := Analyze(tr("", "")).Keys(); reflect.DeepEqual(none, want) {
		t.Fatalf("the deferred pair changes no key: %v", want)
	}
	if plain := Analyze(tr("KILL", "")).Keys(); reflect.DeepEqual(plain, want) {
		t.Fatalf("the deferred pair reads as a plain kill: %v", want)
	}
	for i := range trace.KillDeferred {
		if got := Analyze(tr(trace.KillDeferred[i], trace.KillAfter[i])).Keys(); !reflect.DeepEqual(got, want) {
			t.Errorf("%s / %s:\n%s\nwant:\n%s", trace.KillDeferred[i], trace.KillAfter[i], strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}
