package check

// Rule 1's last form (inFlightLost): the power loss that lands while the OK
// of a PUB is on the wire. The edge table runs the form alone; the fixture
// test runs Check over seed 102455's recorded trace and its edits.

import (
	"strconv"
	"strings"
	"testing"
)

// inFlight100617 is the number of read-eio-100617's losses rule 1's in-flight
// form takes when an edit knocks rule 5 out: c2-83, c0-93 and c1-86, each
// invoked at 5.70-5.72 s, acked at 5.795879781 s, after n0's power loss at
// 5.773791951 s, the first server kill after their pub.inv, with no start
// between (n0.1 starts at 6.956 s). The recorded trace's rule 5 excuses them.
const inFlight100617 = 3

// The window starts strictly after the first pub.inv (50) and the first
// server kill in it decides; it must be a live power loss strictly before
// the pub.ok (100), with no server start in [power loss, pub.ok]. Each row
// names the mutant it separates from the code.
func TestCaveatsInFlightEdges(t *testing.T) {
	const inv, ok = 50, 100
	k := func(at int64, power bool) kill {
		return kill{at: at, when: strconv.FormatInt(at, 10), node: 0, power: power}
	}
	dead := kill{at: 80, when: "80", node: 0, power: true, dead: true}
	for _, c := range []struct {
		name    string
		id      string
		kills   []kill
		spawns  []int64
		servers int
		decide  int64
		want    string // the power loss's time the excuse names, "" for none
	}{
		{"seed 102455's shape: power loss between the pub.inv and the pub.ok", "a", []kill{k(80, true)}, []int64{0, 150}, 1, 1000, "80"},
		{"a plain kill instead (accept a plain kill)", "a", []kill{k(80, false)}, []int64{0, 150}, 1, 1000, ""},
		{"a power loss of a process already down", "a", []kill{dead}, []int64{0, 150}, 1, 1000, ""},
		{"a restart between the power loss and the pub.ok (drop the no-restart check)", "a", []kill{k(80, true)}, []int64{0, 90}, 1, 1000, ""},
		{"a restart at the pub.ok", "a", []kill{k(80, true)}, []int64{0, ok}, 1, 1000, ""},
		{"a restart at the power loss's instant", "a", []kill{k(80, true)}, []int64{0, 80}, 1, 1000, ""},
		{"the restart after the pub.ok", "a", []kill{k(80, true)}, []int64{0, 101}, 1, 1000, "80"},
		{"a power loss before the pub.inv", "a", []kill{k(40, true)}, []int64{0, 45}, 1, 1000, ""},
		{"a power loss at the pub.inv", "a", []kill{k(inv, true)}, nil, 1, 1000, ""},
		{"a power loss at the pub.ok", "a", []kill{k(ok, true)}, nil, 1, 1000, ""},
		{"a power loss after the pub.ok (form 1's, not this form's)", "a", []kill{k(150, true)}, nil, 1, 1000, ""},
		{"a plain kill, then a power loss, both before the pub.ok (R2: the first kill decides)", "a", []kill{k(60, false), k(80, true)}, nil, 1, 1000, ""},
		{"a kill before the pub.inv is not in the window (kill walk, first-only)", "a", []kill{k(10, false), k(80, true)}, []int64{0, 20}, 1, 1000, "80"},
		{"a plain kill after the pub.ok follows the power loss (kill walk, last-only)", "a", []kill{k(80, true), k(150, false)}, []int64{0, 120}, 1, 1000, "80"},
		{"a restart between the pub.inv and the power loss is not a start in [power loss, pub.ok] (X1: the spawn guard's left edge is the first kill, not the pub.inv)", "a", []kill{k(10, false), k(80, true)}, []int64{60}, 1, 1000, "80"},
		{"a start at exactly the power-loss time (pins the spawn guard's >=)", "a", []kill{k(10, false), k(80, true)}, []int64{60, 80}, 1, 1000, ""},
		{"two servers (fail closed)", "a", []kill{k(80, true)}, []int64{0, 150}, 2, 1000, ""},
		{"the pub.ok at the decision", "a", []kill{k(80, true)}, nil, 1, ok, ""},
		{"no pub.inv for the id", "noinv", []kill{k(80, true)}, nil, 1, 1000, ""},
		{"an id never acked", "zz", []kill{k(80, true)}, nil, 1, 1000, ""},
		{"no kill", "a", nil, nil, 1, 1000, ""},
	} {
		var sp []spawn
		for _, at := range c.spawns {
			sp = append(sp, spawn{at: at, node: 0})
		}
		p := &caveats{okAt: map[string]int64{"a": ok, "noinv": ok}, inv: map[string]int64{"a": inv, "zz": inv}, kills: c.kills, spawns: sp, servers: c.servers, decide: c.decide, hasDecide: true}
		got := p.inFlightLost(c.id)
		if c.want == "" {
			if got != "" {
				t.Errorf("%s: inFlightLost = %q, want none", c.name, got)
			}
			continue
		}
		if !strings.HasPrefix(got, "power loss of n0 at "+c.want+"s, the first server kill since the pub.inv") {
			t.Errorf("%s: inFlightLost = %q, want the power loss at %s", c.name, got, c.want)
		}
	}
	p := &caveats{okAt: map[string]int64{"a": ok}, inv: map[string]int64{"a": inv}, kills: []kill{k(80, true)}, servers: 1, decide: 1000}
	if got := p.inFlightLost("a"); got != "" {
		t.Errorf("no decision line: inFlightLost = %q, want none", got)
	}
}

// Seed 102455 (nsq sweep, -faults 4 -mix kill=3,power=3,slowdisk=1 -eio
// 0.0002 -torn -stop 47s; the fixture's body hashes to the run's
// trace_sha256 b066b29f): c0-46 is invoked at 9.984 s, n0 loses power at
// 10.152 s, the OK nsqd sent before it reaches the client at 10.163 s, and n0
// restarts at 10.666 s. No kill follows the pub.ok, so only the form that
// starts at the pub.inv excuses the loss. Each edit breaks one link and keeps
// the loss a violation.
func TestInFlightPowerLossExcuse(t *testing.T) {
	const (
		power = "10.152231970 n0.0  KILL (power loss)"
		crash = "10.152231970 n0.0  disk crash:"
		inv   = "9.984429798 n1.0  | EV pub.inv id=c0-46"
	)
	ls := load(t, "power-inflight-102455")
	r := Check(join(ls), Config{Servers: 1})
	if !r.OK() || len(r.Excused) != 1 || excusedWith(r, "power loss of n0 at 10.152231970s, the first server kill since the pub.inv") != 1 || !strings.HasPrefix(r.Excused[0], `ack-without-effect: "c0-46"`) {
		t.Fatalf("seed 102455: want c0-46 excused by the in-flight power loss; got %s / %v / %v", r.Summary(), r.Violations, r.Excused)
	}
	beforeInv := edit(dropLines(dropLines(ls, power), crash), func(l string) []string {
		if l == inv {
			return []string{"9.900000000 n0.0  KILL (power loss)", l}
		}
		return keep(l)
	})
	if len(beforeInv) != len(ls)-1 {
		t.Fatalf("the before-pub.inv edit did not apply (%d lines, base %d)", len(beforeInv), len(ls))
	}
	for _, c := range []struct {
		name    string
		ls      []string
		servers int
	}{
		{"a plain kill instead of the power loss", replace(dropLines(ls, crash), power, "10.152231970 n0.0  KILL"), 1},
		{"a restart between the power loss and the pub.ok", after(ls, crash, "10.160000000 n0.1  spawn"), 1},
		{"the power loss before the pub.inv", beforeInv, 1},
		{"a plain kill between the pub.inv and the power loss", after(ls, inv, "10.000000000 n0.0  KILL"), 1},
		{"the power loss found the process down", replace(ls, power, "10.152231970 n0.0  KILL (power loss, process down)"), 1},
		{"two servers", ls, 2},
	} {
		r := Check(join(c.ls), Config{Servers: c.servers})
		if excusedWith(r, "since the pub.inv") != 0 || violations(r, `ack-without-effect: "c0-46"`) != 1 {
			t.Errorf("%s: want c0-46 kept; got %s / %v / %v", c.name, r.Summary(), r.Violations, r.Excused)
		}
	}
}
