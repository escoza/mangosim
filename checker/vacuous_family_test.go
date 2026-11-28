package checker

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// vacuousFamilies are the guest families that run a workload under the
// scenario's flags (mangosim sweep, raftsim, nightly, replay), each with a real
// -faults 0 trace in testdata/vacuous: the run cut after its 12th completed
// op, plus its host exit lines. raft and etcdraft record ops as the raft
// client's "H" lines; nutsdb (adapters/nutsdb) has no raft client and
// records them as kit kv.* and ack events (the trace of seed 15, -servers 1,
// with three of its server's effect events from 19.0s kept).
var vacuousFamilies = []struct {
	name    string // family
	file    string // fixture under testdata/vacuous
	servers int    // -servers of the run: node N is the client
	ops     int    // completed client ops in the fixture
	kv      int    // of which kit kv ops
	acks    int    // of which kit acks
}{
	{"raft", "raft.txt", 3, 12, 0, 0},
	{"etcdraft", "etcdraft.txt", 3, 12, 0, 0},
	{"nutsdb", "nutsdb.txt", 1, 19, 12, 7},
}

// opLine matches the trace lines that record a client op: raft client
// history lines and kit kv.* and ack events.
var opLine = regexp.MustCompile(` \| (H |EV kv\.|EV ack )`)

// familyTrace is the fixture of a family as lines, without those that keep
// returns false for.
func familyTrace(t *testing.T, file string, keep func(string) bool) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "vacuous", file))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		if keep == nil || keep(l) {
			out = append(out, l)
		}
	}
	return out
}

func checkLines(lines []string, servers int) *Report {
	return Check([]byte(strings.Join(lines, "\n")+"\n"), servers)
}

// A clean run of every family has a workload; the same run with its op lines
// removed (the boot, the elections, the server's effects all kept) is
// vacuous.
func TestVacuousFamilies(t *testing.T) {
	for _, f := range vacuousFamilies {
		t.Run(f.name, func(t *testing.T) {
			r := checkLines(familyTrace(t, f.file, nil), f.servers)
			if len(r.Vacuous) != 0 || !r.OK() || r.ClientOps != f.ops {
				t.Fatalf("clean run: vacuous %q, violations %q, ClientOps=%d (want none, none, %d); %s", r.Vacuous, Texts(r.Violations), r.ClientOps, f.ops, r.Summary())
			}
			noOps := familyTrace(t, f.file, func(l string) bool { return !opLine.MatchString(l) })
			if len(noOps) < 20 {
				t.Fatalf("ops=0 trace has %d lines: the fixture is no run without its ops", len(noOps))
			}
			r = checkLines(noOps, f.servers)
			vacuousIn(t, r, VacuousNoOps)
			if r.ClientOps != 0 {
				t.Fatalf("ops=0 run: ClientOps=%d", r.ClientOps)
			}
		})
	}
}

// Each kit kind counts on its own: nutsdb with only its kv events, or only
// its acks, still had a workload. A guest like sim/testdata/evguest emits
// kv.* events and no ack.
func TestVacuousKitKinds(t *testing.T) {
	f := vacuousFamilies[2]
	cases := []struct {
		name string
		drop *regexp.Regexp // lines removed from the nutsdb fixture
		ops  int            // want ClientOps
	}{
		{"kv events only", regexp.MustCompile(` \| EV ack `), f.kv},
		{"acks only", regexp.MustCompile(` \| EV kv\.`), f.acks},
	}
	for _, c := range cases {
		r := checkLines(familyTrace(t, f.file, func(l string) bool { return !c.drop.MatchString(l) }), f.servers)
		if len(r.Vacuous) != 0 || r.ClientOps != c.ops || r.Kit == nil || r.Kit.ClientOps != c.ops {
			t.Errorf("%s: vacuous %q, ClientOps=%d, want none and %d; %s", c.name, r.Vacuous, r.ClientOps, c.ops, r.Summary())
		}
		if !strings.Contains(r.Summary(), " kit_ops=") {
			t.Errorf("%s: summary %q has no kit_ops=", c.name, r.Summary())
		}
	}
}

// What is not a completed client op does not make a run non-vacuous: an
// invocation without an outcome, a malformed or repeated kv.inv, an outcome
// with no invocation, a harness ack, server-side kit kinds and guest kinds
// outside the kit.
func TestVacuousKitNotOps(t *testing.T) {
	f := vacuousFamilies[2]
	boot := familyTrace(t, f.file, func(l string) bool { return !opLine.MatchString(l) })
	cases := map[string][]string{
		"kv.inv without an outcome":   {line(2, "n1.0", "EV kv.inv id=a op=put key=k val=a")},
		"kv.inv with a bad op":        {line(2, "n1.0", "EV kv.inv id=a op=del key=k"), line(2.1, "n1.0", "EV kv.ok id=a")},
		"kv.inv without an id":        {line(2, "n1.0", "EV kv.inv op=put key=k val=a"), line(2.1, "n1.0", "EV kv.ok")},
		"kv.ok without a kv.inv":      {line(2.1, "n1.0", "EV kv.ok id=a")},
		"harness ack":                 {line(19, "n1.0", "EV ack scope=harness id=dump-failed")},
		"lease and fence (server)":    {line(2, "n0.0", "EV lease.acquire lease=l holder=1 ttl=150ms token=1"), line(2.1, "n0.0", "EV fence.accept resource=r token=1"), line(2.2, "n0.0", "EV lease.release lease=l holder=1")},
		"state (replica)":             {line(2, "n0.0", "EV state v=1")},
		"guest kind outside the kit":  {line(2, "n1.0", "EV nats.pub id=1")},
		"guest line that looks an op": {line(2, "n1.0", "CLIENT DONE puts 1263 acked 1263 gets 679")},
	}
	for name, extra := range cases {
		r := checkLines(append(append([]string(nil), boot...), extra...), f.servers)
		if !strings.Contains(strings.Join(r.Vacuous, "|"), VacuousNoOps) || r.ClientOps != 0 {
			t.Errorf("%s: vacuous %q, ClientOps=%d; want %q and 0", name, r.Vacuous, r.ClientOps, VacuousNoOps)
		}
	}
	// A repeated kv.inv id counts its first op once, its second not at all.
	r := checkLines(append(append([]string(nil), boot...),
		line(2, "n1.0", "EV kv.inv id=a op=put key=k val=a"), line(2.1, "n1.0", "EV kv.ok id=a"),
		line(2.2, "n1.0", "EV kv.inv id=a op=put key=k val=b"), line(2.3, "n1.0", "EV kv.ok id=a")), f.servers)
	if r.ClientOps != 1 || len(r.Vacuous) != 0 {
		t.Errorf("one kv op: ClientOps=%d vacuous %q, want 1 and none", r.ClientOps, r.Vacuous)
	}
}

// A kit guest's first op dates a usage exit, as a raft client's does: the
// nutsdb client's first kv.inv is at 2s.
func TestVacuousKitFirstOp(t *testing.T) {
	f := vacuousFamilies[2]
	run := func(at float64) *Report {
		return checkLines(append(familyTrace(t, f.file, nil), hostLine(at, "n0.0", "exit 2")), f.servers)
	}
	vacuousIn(t, run(1.5), "n0.0 exited 2 at 1.5s, before the first client op")
	vacuousIn(t, run(2.0), "n0.0 exited 2 at 2s, before the first client op")
	if r := run(2.001); len(r.Vacuous) != 0 {
		t.Fatalf("exit 2 after the first kv.inv: vacuous %q, want none", r.Vacuous)
	}
}

// Ops are counted when they complete, not when they are issued: a raft run
// whose client invoked ops that never got an outcome (H ok, fail or info)
// is vacuous, in every raft-shaped family. A mutant that counts the issued
// ops (every H inv) calls these runs non-vacuous.
func TestVacuousRaftIssuedNotCompleted(t *testing.T) {
	outcome := regexp.MustCompile(` \| H (ok|fail|info) `)
	for _, f := range vacuousFamilies[:2] {
		t.Run(f.name, func(t *testing.T) {
			noOutcome := familyTrace(t, f.file, func(l string) bool { return !outcome.MatchString(l) })
			if n := strings.Count(strings.Join(noOutcome, "\n"), " | H inv "); n < f.ops {
				t.Fatalf("fixture keeps %d invocations, want at least %d", n, f.ops)
			}
			r := checkLines(noOutcome, f.servers)
			vacuousIn(t, r, VacuousNoOps)
			if r.ClientOps != 0 {
				t.Fatalf("invocations without outcomes: ClientOps=%d, want 0; %s", r.ClientOps, r.Summary())
			}
		})
	}
	// The unit trace too: base() with its two outcomes dropped.
	var ls []string
	for _, l := range base() {
		if !outcome.MatchString(l) {
			ls = append(ls, l)
		}
	}
	vacuousIn(t, check(t, ls...), VacuousNoOps)
}
