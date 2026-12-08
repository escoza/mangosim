package check

// Direct tests of the excuse rules' edges (review 922, checklist item 16):
// putDrops, caveats, the undecided gate and the loops a verdict rests on. The
// traces are a few synthetic lines in the format of the real ones (the real
// fixtures are exercised in excuse_test.go); each case names the mutant it
// separates from the code.

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
)

func lines(ls ...string) []byte { return []byte(strings.Join(ls, "\n") + "\n") }

const (
	startL   = "10.000000000 n1.0  | CLIENT dump start acked 3"
	drainL   = "20.000000000 n1.0  | CLIENT dump drained after 3"
	timeoutL = "20.000000000 n1.0  | CLIENT dump timeout connected=true restarts=0"
)

func recvL(nid string) string { return "15.000000000 n1.0  | EV recv nid=" + nid + " id=op1" }

func TestPutDropsRules(t *testing.T) {
	for _, c := range []struct {
		name string
		tr   []byte
		want int // the input/output error drops that count (the ENOSPC loop follows)
	}{
		{"one drop in the window", lines(startL, putDrop("12.000000000", "n0.0", "a"), drainL), 1},
		{"a repeated id counts once, whatever the time", lines(startL, putDrop("12.000000000", "n0.0", "a"), putDrop("13.000000000", "n0.0", "a"), drainL), 1},
		{"two ids count twice", lines(startL, putDrop("12.000000000", "n0.0", "a"), putDrop("13.000000000", "n0.0", "b"), drainL), 2},
		{"a timeout line closes the window", lines(startL, putDrop("12.000000000", "n0.0", "a"), timeoutL), 1},
		{"after a timeout line closes it", lines(startL, timeoutL, putDrop("21.000000000", "n0.0", "a")), 0},
		{"the client node is not a server", lines(startL, putDrop("12.000000000", "n1.0", "a"), drainL), 0},
		{"a delivered id (first recv)", lines(startL, recvL("a"), recvL("x"), recvL("y"), putDrop("12.000000000", "n0.0", "a"), drainL), 0},
		{"a delivered id (middle recv)", lines(startL, recvL("x"), recvL("a"), recvL("y"), putDrop("12.000000000", "n0.0", "a"), drainL), 0},
		{"a delivered id (last recv)", lines(startL, recvL("x"), recvL("y"), recvL("a"), putDrop("12.000000000", "n0.0", "a"), drainL), 0},
		{"every id delivered", lines(startL, recvL("a"), recvL("b"), recvL("c"), putDrop("12.000000000", "n0.0", "a"), putDrop("12.000000000", "n0.0", "b"), putDrop("12.000000000", "n0.0", "c"), drainL), 0},
		{"before the window", lines(startL, putDrop("9.000000000", "n0.0", "a"), drainL), 0},
		{"no window lines", lines(putDrop("12.000000000", "n0.0", "a")), 0},
		{"no decision line", lines(startL, putDrop("12.000000000", "n0.0", "a")), 0},
	} {
		if e, n := putDrops(c.tr, 1); e != c.want || n != 0 {
			t.Errorf("%s: putDrops = %d eio, %d enospc; want %d, 0", c.name, e, n, c.want)
		}
	}
	// The ENOSPC arm is bound to the host's own trace of the injected error:
	// the mark must sit on the drop's node and incarnation, before the drop in
	// the trace order, and only a mark of that error binds (an EIO line never
	// does); the window and id rules above apply to it unchanged.
	for _, c := range []struct {
		name string
		tr   []byte
		eio  int
		en   int
	}{
		{"an ENOSPC drop with the host's ENOSPC before it", lines(startL, hostENOSPC("11.000000000", "n0.0"), putDropENOSPC("12.000000000", "n0.0", "a"), drainL), 0, 1},
		{"an ENOSPC drop with no host line", lines(startL, putDropENOSPC("12.000000000", "n0.0", "a"), drainL), 0, 0},
		{"the host's ENOSPC on another node", lines(startL, hostENOSPC("11.000000000", "n1.0"), putDropENOSPC("12.000000000", "n0.0", "a"), drainL), 0, 0},
		{"the host's ENOSPC on another incarnation", lines(startL, hostENOSPC("11.000000000", "n0.1"), putDropENOSPC("12.000000000", "n0.0", "a"), drainL), 0, 0},
		{"the host's ENOSPC after the drop", lines(startL, putDropENOSPC("12.000000000", "n0.0", "a"), hostENOSPC("13.000000000", "n0.0"), drainL), 0, 0},
		{"an EIO host line does not bind an ENOSPC drop", lines(startL, "11.000000000 n0.0  disk: EIO write ino=421 off=0 len=74 landed=0", putDropENOSPC("12.000000000", "n0.0", "a"), drainL), 0, 0},
		{"a bound ENOSPC drop and an EIO drop count one each", lines(startL, hostENOSPC("11.000000000", "n0.0"), putDropENOSPC("12.000000000", "n0.0", "a"), putDrop("13.000000000", "n0.0", "b"), drainL), 1, 1},
		{"an ENOSPC drop outside the window is not bound by an earlier mark", lines(startL, hostENOSPC("11.000000000", "n0.0"), timeoutL, putDropENOSPC("21.000000000", "n0.0", "a")), 0, 0},
	} {
		if e, n := putDrops(c.tr, 1); e != c.eio || n != c.en {
			t.Errorf("%s: putDrops = %d eio, %d enospc; want %d, %d", c.name, e, n, c.eio, c.en)
		}
	}
}

// ids that the loops of newCaveats and lost see: kills and metadata errors in
// trace order, a client-node line ignored.
func TestNewCaveatsKeepsEveryServerLine(t *testing.T) {
	p := newCaveats(lines(
		"1.000000000 n0.0  | EV pub.ok id=a",
		"2.000000000 n0.0  | EV pub.ok id=b",
		"3.000000000 n0.0  | EV pub.ok id=c",
		"4.000000000 n0.1  KILL (power loss)",
		"5.000000000 n1.1  KILL",
		"6.000000000 n2.1  KILL (power loss)",
		"7.000000000 n5.1  KILL",
		"8.000000000 n0.2  | nsqd ERROR: DISKQUEUE(t) failed to retrieveMetaData - open x: input/output error",
		"9.000000000 n1.2  | nsqd ERROR: DISKQUEUE(t) failed to retrieveMetaData - open x: input/output error",
		"9.500000000 n2.2  | nsqd ERROR: DISKQUEUE(t) failed to retrieveMetaData - open x: input/output error",
		"9.900000000 n5.2  | nsqd ERROR: DISKQUEUE(t) failed to retrieveMetaData - open x: input/output error",
	), 3)
	if len(p.okAt) != 3 || len(p.kills) != 3 || len(p.meta) != 3 {
		t.Fatalf("okAt %d kills %d meta %d, want 3 each", len(p.okAt), len(p.kills), len(p.meta))
	}
	if k := p.kills; k[0].node != 0 || !k[0].power || k[1].node != 1 || k[1].power || k[2].node != 2 || !k[2].power {
		t.Errorf("kills %+v: want n0 power, n1 plain, n2 power in trace order", k)
	}
	if m := p.meta; m[0].node != 0 || m[1].node != 1 || m[2].node != 2 {
		t.Errorf("meta %+v: want n0, n1, n2 in trace order", m)
	}
}

func TestCaveatsLostEdges(t *testing.T) {
	const ok = 100
	k := func(at int64, power bool) kill { return kill{at: at, when: "w", node: 0, power: power} }
	for _, c := range []struct {
		name  string
		id    string
		kills []kill
		want  bool
	}{
		{"power loss after the ack", "a", []kill{k(200, true)}, true},
		{"a kill at the very time of the ack is before it", "a", []kill{k(ok, true), k(200, false)}, false},
		{"a kill before the ack is skipped, the power loss after counts", "a", []kill{k(50, false), k(200, true)}, true},
		{"plain kill first, later power loss does not excuse", "a", []kill{k(150, false), k(200, true)}, false},
		{"power loss first, later plain kill", "a", []kill{k(150, true), k(200, false)}, true},
		{"an id never acked is not excused", "zz", []kill{k(200, true)}, false},
		{"no kill", "a", nil, false},
		{"power loss at the very time of the decision", "a", []kill{k(1000, true)}, false},
		{"power loss after the decision", "a", []kill{k(1500, true)}, false},
		{"first power loss inside, plain kill after the decision", "a", []kill{k(150, true), k(1500, false)}, true},
		{"a power loss after the decision follows a plain kill inside", "a", []kill{k(150, false), k(1500, true)}, false},
	} {
		p := &caveats{okAt: map[string]int64{"a": ok}, kills: c.kills, decide: 1000, hasDecide: true}
		if got := p.lost(c.id) != ""; got != c.want {
			t.Errorf("%s: lost = %v, want %v", c.name, got, c.want)
		}
	}
}

// Form 2's chain (salvagedTail): from the first kill, a plain kill, rule 2
// walks past plain kills of that node to the first other kill, which must be
// a power loss of the node while the topic held the message, with the node's
// topic skip line strictly between the first kill and the node's next kill
// (the first restart's salvage). Any other kill ends
// the walk: an intervening power loss (decision point 2, also when its own
// chain fails and a later power loss would complete one) or another node's
// kill. want is the time of the power loss the excuse names, "" for none;
// the "rule 3" rows check that form 3 (a dead-process power loss right after
// the plain kill) still needs the node and the topic to hold the message, now
// that it runs after salvagedTail instead of sharing form 2's guard.
func TestCaveatsChainEdges(t *testing.T) {
	const ok = 50
	k := func(at int64, node int, power bool) kill {
		return kill{at: at, when: strconv.FormatInt(at, 10), node: node, power: power}
	}
	dead := func(at int64) kill {
		return kill{at: at, when: strconv.FormatInt(at, 10), node: 0, power: true, dead: true}
	}
	sk := func(at int64, node int, q string) skip { return skip{at: at, when: "w", node: node, queue: q} }
	top := func(at int64) []skip { return []skip{sk(at, 0, topicQueue)} }
	top2 := func(a, b int64) []skip { return []skip{sk(a, 0, topicQueue), sk(b, 0, topicQueue)} }
	for _, c := range []struct {
		name    string
		kills   []kill
		skips   []skip
		created int64
		want    string
	}{
		{"plain, skip, power (the bounded chain)", []kill{k(100, 0, false), k(300, 0, true)}, top(150), 400, "300"},
		{"plain, skip, plain, power, one node", []kill{k(100, 0, false), k(200, 0, false), k(300, 0, true)}, top(150), 400, "300"},
		{"plain, plain, skip, power: only a later restart skipped", []kill{k(100, 0, false), k(200, 0, false), k(300, 0, true)}, top(250), 400, ""},
		{"plain, plain, skip, plain, power: the skip after the next kill, before the last plain kill", []kill{k(100, 0, false), k(200, 0, false), k(250, 0, false), k(300, 0, true)}, top(220), 400, ""},
		{"an intermediate restart: the first restart's skip and a later restart's skip", []kill{k(100, 0, false), k(200, 0, false), k(300, 0, true)}, top2(150, 250), 400, "300"},
		{"an intermediate restart: a later restart's skip first in the walk, then the first restart's", []kill{k(100, 0, false), k(200, 0, false), k(300, 0, true)}, []skip{sk(250, 0, topicQueue), sk(150, 0, topicQueue)}, 400, "300"},
		{"the skip at the node's next kill", []kill{k(100, 0, false), k(200, 0, false), k(300, 0, true)}, top(200), 400, ""},
		{"plain, skip, plain, plain, plain, power (plain walk, first-only)", []kill{k(100, 0, false), k(200, 0, false), k(210, 0, false), k(220, 0, false), k(300, 0, true)}, top(150), 400, "300"},
		{"plain, skip, plain, dead-process power (seed 17393's shape)", []kill{k(100, 0, false), k(200, 0, false), dead(300)}, top(150), 400, "300"},
		{"the node's power loss, then a plain kill (kill walk, last-only)", []kill{k(100, 0, false), k(300, 0, true), k(350, 0, false)}, top(150), 400, "300"},
		{"two power losses, the skip before the first: the first names it", []kill{k(100, 0, false), k(200, 0, true), k(300, 0, true)}, top(150), 400, "200"},
		{"an intervening power loss before the skip (seed 1023's shape)", []kill{k(100, 0, false), k(200, 0, true), k(300, 0, true)}, top(250), 400, ""},
		{"an intervening power loss, a plain kill, the skip, a power loss", []kill{k(100, 0, false), k(200, 0, true), k(220, 0, false), k(300, 0, true)}, top(250), 400, ""},
		{"an intervening dead-process power loss before the skip", []kill{k(100, 0, false), k(200, 0, false), dead(210), k(300, 0, true)}, top(250), 400, ""},
		{"3a: the later power loss is another node's", []kill{k(100, 0, false), k(200, 0, false), k(300, 1, true)}, top(150), 400, ""},
		{"another node's power loss, then the node's", []kill{k(100, 0, false), k(200, 1, true), k(300, 0, true)}, top(150), 400, ""},
		{"another node's plain kill, then the node's power loss", []kill{k(100, 0, false), k(200, 1, false), k(300, 0, true)}, top(150), 400, ""},
		{"3b: no skip line", []kill{k(100, 0, false), k(200, 0, false), k(300, 0, true)}, nil, 400, ""},
		{"the skip at the first kill", []kill{k(100, 0, false), k(200, 0, false), k(300, 0, true)}, top(100), 400, ""},
		{"the skip at the power loss", []kill{k(100, 0, false), k(200, 0, false), k(300, 0, true)}, top(300), 400, ""},
		{"the skip after the power loss", []kill{k(100, 0, false), k(200, 0, false), k(300, 0, true)}, top(350), 400, ""},
		{"the skip before the first kill", []kill{k(100, 0, false), k(200, 0, false), k(300, 0, true)}, top(60), 400, ""},
		{"the skip of the channel queue", []kill{k(100, 0, false), k(200, 0, false), k(300, 0, true)}, []skip{sk(150, 0, chanQueue)}, 400, ""},
		{"the skip of another node", []kill{k(100, 0, false), k(200, 0, false), k(300, 0, true)}, []skip{sk(150, 1, topicQueue)}, 400, ""},
		{"the right skip last (skip walk, first-only)", []kill{k(100, 0, false), k(200, 0, false), k(300, 0, true)}, []skip{sk(150, 1, topicQueue), sk(160, 0, chanQueue), sk(170, 0, topicQueue)}, 400, "300"},
		{"the right skip first (skip walk, last-only)", []kill{k(100, 0, false), k(200, 0, false), k(300, 0, true)}, []skip{sk(150, 0, topicQueue), sk(160, 0, chanQueue), sk(350, 0, topicQueue)}, 400, "300"},
		{"3c: the channel created before the power loss", []kill{k(100, 0, false), k(200, 0, false), k(300, 0, true)}, top(150), 250, ""},
		{"the power loss at the channel's creation", []kill{k(100, 0, false), k(200, 0, false), k(300, 0, true)}, top(150), 300, "300"},
		{"only plain kills", []kill{k(100, 0, false), k(200, 0, false), k(300, 0, false)}, top(150), 400, ""},
		{"rule 3: plain, dead-process power, no skip line", []kill{k(100, 0, false), dead(300)}, nil, 400, "rule 3"},
		{"rule 3: the channel created before the dead-process power loss", []kill{k(100, 0, false), dead(300)}, nil, 250, ""},
		{"rule 3: another node's dead-process power loss", []kill{k(100, 0, false), {at: 300, when: "300", node: 1, power: true, dead: true}}, nil, 400, ""},
	} {
		p := &caveats{okAt: map[string]int64{"a": ok}, kills: c.kills, skips: c.skips, created: c.created, hasCreated: true, decide: 1000, hasDecide: true}
		got := p.lost("a")
		if c.want == "" {
			if got != "" {
				t.Errorf("%s: lost = %q, want none", c.name, got)
			}
			continue
		}
		if c.want == "rule 3" {
			if !strings.HasSuffix(got, "the power loss at 300s, while its process was still down, dropped the page cache the kill had kept") {
				t.Errorf("%s: lost = %q, want form 3", c.name, got)
			}
			continue
		}
		if !strings.Contains(got, "its restart salvaged the old file") || !strings.HasSuffix(got, "the power loss at "+c.want+"s dropped the file's unsynced tail") {
			t.Errorf("%s: lost = %q, want the chain to the power loss at %s", c.name, got, c.want)
		}
	}
}

func TestCaveatsMetaLostEdges(t *testing.T) {
	const ok = 100
	e := func(at int64) metaErr { return metaErr{at: at, when: "w", node: 0, queue: topicQueue} }
	for _, c := range []struct {
		name string
		id   string
		meta []metaErr
		want bool
	}{
		{"error after the ack", "a", []metaErr{e(200)}, true},
		{"error at the very time of the ack is not after it", "a", []metaErr{e(ok)}, false},
		{"error before the ack", "a", []metaErr{e(50)}, false},
		{"only the second error is after", "a", []metaErr{e(50), e(200)}, true},
		{"only the first error is after", "a", []metaErr{e(200), e(50)}, true},
		{"an id never acked is not excused", "zz", []metaErr{e(200)}, false},
		{"no error", "a", nil, false},
		{"error at the very time of the decision", "a", []metaErr{e(1000)}, false},
		{"error after the decision", "a", []metaErr{e(1500)}, false},
		{"the first error is after the decision, the second inside", "a", []metaErr{e(1500), e(200)}, true},
		{"the first error is inside, the second after the decision", "a", []metaErr{e(200), e(1500)}, true},
	} {
		p := &caveats{okAt: map[string]int64{"a": ok}, meta: c.meta, decide: 1000, hasDecide: true}
		if got := p.metaLost(c.id) != ""; got != c.want {
			t.Errorf("%s: metaLost = %v, want %v", c.name, got, c.want)
		}
	}
}

// excuse walks every violation: all of several losses under one power loss move.
func TestExciseMovesEveryLoss(t *testing.T) {
	tr := lines(
		"1.000000000 n1.0  | EV pub.ok id=a",
		"2.000000000 n1.0  | EV pub.ok id=b",
		"3.000000000 n1.0  | EV pub.ok id=c",
		"4.000000000 n0.1  KILL (power loss)",
		"5.000000000 n1.0  | CLIENT dump drained after 3",
	)
	loss := func(id string) string {
		return `ack-without-effect: "` + id + `" (scope "nsq") acked and never observed`
	}
	r := &Report{Violations: newViolations(loss("a"), loss("b"), loss("c"))}
	r.excuse(tr, 1)
	if len(r.Violations) != 0 || len(r.Excused) != 3 {
		t.Errorf("violations %v excused %d, want none and 3", r.Violations, len(r.Excused))
	}
	// The same losses with the harness incomplete excuse nothing.
	r = &Report{Violations: newViolations("harness-incomplete: x", loss("a"), loss("b"))}
	r.excuse(tr, 1)
	if len(r.Violations) != 3 || len(r.Excused) != 0 {
		t.Errorf("harness-incomplete: violations %v excused %d, want 3 and 0", r.Violations, len(r.Excused))
	}
	// A harness-incomplete line anywhere (last) also blocks it.
	r = &Report{Violations: newViolations(loss("a"), "harness-incomplete: x")}
	r.excuse(tr, 1)
	if len(r.Violations) != 2 || len(r.Excused) != 0 {
		t.Errorf("harness-incomplete last: violations %v excused %d, want 2 and 0", r.Violations, len(r.Excused))
	}
}

// undecided moves exactly the consume phase's own classes.
func TestUndecidedMovesOnlyConsumeClasses(t *testing.T) {
	moved := []string{
		notDrained + " (failed=true)",
		`ack-without-effect: "dump-undecided" (scope "harness") x`,
		`ack-without-effect: "dump-failed" (scope "harness") x`,
		"store unreadable: n0.2 could not open its store at 7.001000000 (restart): open /data: x (no disk error injected on n0 before it)",
	}
	kept := []string{
		`ack-without-effect: "op3" (scope "nsq") acked and never observed`,
		"harness-incomplete: the client reports 5 acked publishes but the trace records 4",
		"phantom-delivery: 1",
	}
	r := &Report{Violations: newViolations(append(append([]string{}, kept...), moved...)...)}
	r.undecided(consumeUndecided)
	if len(r.Violations) != len(kept) || len(r.Warnings) != len(moved) {
		t.Fatalf("violations %v warnings %v", r.Violations, r.Warnings)
	}
	for i, v := range checker.Texts(r.Violations) {
		if v != kept[i] {
			t.Errorf("kept[%d] = %q", i, v)
		}
	}
	for _, w := range r.Warnings {
		if !strings.HasPrefix(w, consumeUndecided) {
			t.Errorf("warning %q lacks the prefix", w)
		}
	}
}

// The gate: a cut run (no CLIENT DONE, no FAILED) with acks seen is inconclusive
// at the consume phase; a drained one is never moved.
func TestUndecidedGate(t *testing.T) {
	var cut []string
	for _, l := range load(t, "consume-undecided") {
		if strings.Contains(l, "CLIENT dump timeout") {
			break
		}
		cut = append(cut, l)
	}
	r := Check(join(cut), Config{Servers: 1})
	moved := false
	for _, w := range r.Warnings {
		moved = moved || strings.HasPrefix(w, consumeUndecided+notDrained)
	}
	if !moved {
		t.Errorf("cut before the dump decision: want the did-not-drain line in Warnings; violations %v warnings %v", r.Violations, r.Warnings)
	}
	// Drained but cut before DONE, with an open dump-failed ack: stays.
	var drained []string
	for _, l := range load(t, "kill-window-loss") {
		if strings.Contains(l, "CLIENT DONE") {
			break
		}
		drained = append(drained, l)
	}
	drained = append(drained, "19.000000000 n1.0  | EV ack scope=harness id=dump-failed")
	r = Check(join(drained), Config{Servers: 1})
	for _, w := range r.Warnings {
		if strings.HasPrefix(w, consumeUndecided) {
			t.Errorf("a drained run moved a violation to Warnings: %s", w)
		}
	}
}

// Every exit line is looked at, the first and the last.
func TestEveryExitIsChecked(t *testing.T) {
	ls := load(t, "faultfree")
	ls = append(ls, "30.000000000 n0.7  exit 2", "30.100000000 n0.8  exit 3")
	r := Check(join(ls), Config{Servers: 1})
	if n := violations(r, "restart failure"); n != 2 {
		t.Errorf("two bad exits: %d restart failures, want 2: %v", n, r.Violations)
	}
}

// syncLost's edges (plan nsq-excuse-gaps-1115 item 3): the base trace is
// the B2 shape of seeds 15629/16303/16788/17085 in a few lines — a failed
// fsync of the topic's data file, a plain kill and restart, the power loss,
// and the restarted nsqd's zero-size read of that file and its jump. Each
// row moves one companion across one boundary; want is whether the loss of
// "a" is excused, and every "true" row is the control that the same trace
// without the edit's effect still excuses.
func TestCaveatsSyncLostEdges(t *testing.T) {
	const (
		open = "1.000000000 n0.0  | nsqd INFO: DISKQUEUE(t): writeOne() opened /data/t.diskqueue.000000.dat"
		ack  = "2.000000000 n1.0  | EV pub.ok id=a"
		eio  = "3.000000000 n0.0  disk: EIO fsync ino=4"
		sync = "3.000000000 n0.0  | nsqd ERROR: DISKQUEUE(t) failed to sync - sync /data/t.diskqueue.000000.dat: input/output error"
		kl   = "4.000000000 n0.0  KILL"
		pl   = "6.000000000 n0.1  KILL (power loss)"
		chn  = "8.000000000 n0.2  | nsqd INFO: TOPIC(t): new channel(ch)"
		zero = "8.000000000 n0.2  | nsqd ERROR: DISKQUEUE(t) reading at 4065 of /data/t.diskqueue.000000.dat - invalid message read size (0)"
		jump = "8.000000000 n0.2  | nsqd WARNING: DISKQUEUE(t) jump to next file and saving bad file as /data/t.diskqueue.000000.dat.bad"
		dpt  = "8.000000000 n0.2  | nsqd ERROR: DISKQUEUE(t) positive depth at tail (5), data loss, resetting 0..."
		dec  = "10.000000000 n1.0  | CLIENT dump drained after 3"
		why  = "n0's fsync of /data/t.diskqueue.000000.dat failed at 3.000000000s (EIO), the power loss at 6.000000000s dropped its unflushed pages, and the restarted nsqd read a zero size at 4065 of that file"
	)
	base := []string{open, ack, eio, sync, kl, "5.000000000 n0.1  spawn", pl, "7.000000000 n0.2  spawn", chn, zero, jump, dpt, dec}
	// setIn swaps the line old of ls for the lines with (none: drops it);
	// set does it on base.
	setIn := func(ls []string, old string, with ...string) []string {
		var out []string
		for _, l := range ls {
			if l == old {
				out = append(out, with...)
				continue
			}
			out = append(out, l)
		}
		return out
	}
	set := func(old string, with ...string) []string { return setIn(base, old, with...) }
	syncOn := func(at, node, q, file string) string {
		return at + " " + node + "  | nsqd ERROR: DISKQUEUE(" + q + ") failed to sync - sync " + file + ": input/output error"
	}
	chSync := syncOn("3.000000000", "n0.0", "t:ch", "/data/t:ch.diskqueue.000000.dat")
	// A second syncLoss event of t's file 0 before the base one (early*,
	// its power loss before a's ack) or after it (late*, since 6 s).
	earlyEIO, earlySync, earlyPL := "1.500000000 n0.0  disk: EIO fsync ino=4", syncOn("1.500000000", "n0.0", "t", "/data/t.diskqueue.000000.dat"), "1.800000000 n0.0  KILL (power loss)"
	lateEIO, lateSync, latePL := "8.500000000 n0.2  disk: EIO fsync ino=4", syncOn("8.500000000", "n0.2", "t", "/data/t.diskqueue.000000.dat"), "9.000000000 n0.2  KILL (power loss)"
	// late's own companions after its power loss: the restart, a zero read
	// of the file and its jump (without them syncLosses drops the event).
	lateAfter := []string{"9.200000000 n0.3  spawn", strings.Replace(strings.Replace(zero, "8.000000000 n0.2", "9.500000000 n0.3", 1), "4065", "8161", 1), strings.Replace(jump, "8.000000000 n0.2", "9.500000000 n0.3", 1)}
	// other names a data file of topic t.diskqueue.000000 (a legal nsq
	// topic name), which t's data-file pattern also matches; onOther moves
	// a line that names t's file 0 to it.
	const f0, other = "/data/t.diskqueue.000000.dat", "/data/t.diskqueue.000000.diskqueue.000000.dat"
	onOther := func(l string) string { return strings.Replace(l, f0, other, 1) }
	moved := setIn(setIn(set(open, onOther(open)), zero, onOther(zero)), jump, onOther(jump))
	// middle puts failed syncs of t's files 1 and 2 around the decisive one
	// (file 0), each with its EIO line and, after the power loss, its zero
	// read and jump: three syncLoss events, the middle one the only one of
	// the file the writes were on, and the one with the depth line.
	onFile := func(n, l string) string { return strings.Replace(l, "000000.dat", n+".dat", 1) }
	middle := setIn(setIn(setIn(setIn(set(dpt),
		eio, "2.500000000 n0.0  disk: EIO fsync ino=9", syncOn("2.500000000", "n0.0", "t", onFile("000001", f0)), eio),
		sync, sync, "3.500000000 n0.0  disk: EIO fsync ino=9", syncOn("3.500000000", "n0.0", "t", onFile("000002", f0))),
		zero, onFile("000001", zero), onFile("000001", jump), zero),
		jump, jump, dpt, onFile("000002", zero), onFile("000002", jump))
	for _, c := range []struct {
		name string
		ls   []string
		want bool
	}{
		{"the B2 shape", base, true},
		{"B1: no plain kill before the power loss", set(kl), true},
		{"the failed sync in the incarnation after the plain kill", set(sync, "5.500000000 n0.1  disk: EIO fsync ino=4", syncOn("5.500000000", "n0.1", "t", "/data/t.diskqueue.000000.dat")), true},
		{"ack after the failed sync, just before the power loss", set(ack, "5.900000000 n1.0  | EV pub.ok id=a"), true},
		{"ack at the very time of the power loss", set(ack, "6.000000000 n1.0  | EV pub.ok id=a"), false},
		{"ack after the power loss", set(ack, "6.500000000 n1.0  | EV pub.ok id=a"), false},
		{"ack before an earlier power loss of the node", set(ack, ack, "2.500000000 n0.0  KILL (power loss)"), false},
		{"an earlier power loss at the very time of the failed sync", set(ack, ack, "3.000000000 n0.0  KILL (power loss)"), false},
		{"ack after an earlier power loss of the node", set(ack, "1.500000000 n0.0  KILL (power loss)", ack), true},
		{"ack at the very time of an earlier power loss of the node", set(ack, "1.500000000 n0.0  KILL (power loss)", "1.500000000 n1.0  | EV pub.ok id=a"), false},
		{"ack before the file was opened", set(ack, "0.500000000 n1.0  | EV pub.ok id=a"), false},
		// Two earlier power losses: since is the later one, so an ack
		// between them was durable or lost at the second, not at the
		// failed sync.
		{"ack between two earlier power losses of the node", set(ack, "1.200000000 n0.0  KILL (power loss)", ack, "2.500000000 n0.0  KILL (power loss)"), false},
		{"ack after two earlier power losses of the node", set(ack, "1.200000000 n0.0  KILL (power loss)", "1.800000000 n0.0  KILL (power loss)", ack), true},
		// The lower bound: a publish written after a's record and acked
		// strictly before the failed sync means a's own fsync ran first.
		{"a publish invoked at a's pub.ok, acked before the failed sync", set(ack, ack, "2.000000000 n1.0  | EV pub.inv id=b", "2.500000000 n1.0  | EV pub.ok id=b"), false},
		{"a publish invoked after a's pub.ok, acked just before the failed sync", set(ack, ack, "2.100000000 n1.0  | EV pub.inv id=b", "2.999999999 n1.0  | EV pub.ok id=b"), false},
		{"a publish invoked just before a's pub.ok, acked before the failed sync", set(ack, "1.999999999 n1.0  | EV pub.inv id=b", ack, "2.500000000 n1.0  | EV pub.ok id=b"), true},
		{"a later publish acked at the failed sync's time", set(ack, ack, "2.100000000 n1.0  | EV pub.inv id=b", "3.000000000 n1.0  | EV pub.ok id=b"), true},
		{"a later publish never acked", set(ack, ack, "2.100000000 n1.0  | EV pub.inv id=b"), true},
		{"a's own pub.inv at its pub.ok's time", set(ack, "2.000000000 n1.0  | EV pub.inv id=a", ack), true},
		// The bound reads the failed sync of the event that binds a, not
		// another event's. Two events here: one at 1.5 s whose power loss
		// (1.8 s) comes before a's ack, so it cannot bind a, and the base
		// one at 3 s.
		{"control: an earlier event that cannot bind a", set(ack, earlyEIO, earlySync, earlyPL, ack), true},
		{"a later publish acked between the two events' failed syncs", set(ack, earlyEIO, earlySync, earlyPL, ack, "2.100000000 n1.0  | EV pub.inv id=b", "2.700000000 n1.0  | EV pub.ok id=b"), false},
		// The swap: the base event binds a, and a later event at 8.5 s
		// (since 6 s, after a's ack) cannot.
		{"a later publish acked after the binding failed sync, before a later event's", setIn(set(ack, ack, "2.100000000 n1.0  | EV pub.inv id=b", "3.500000000 n1.0  | EV pub.ok id=b"), jump, append([]string{jump, lateEIO, lateSync, latePL}, lateAfter...)...), true},
		{"an id never acked", set(ack, "2.000000000 n1.0  | EV pub.ok id=b"), false},
		{"the power loss is a plain kill", set(pl, "6.000000000 n0.1  KILL"), false},
		{"the only power loss is before the failed sync", set(pl, "6.000000000 n0.1  KILL", "2.500000000 n0.0  KILL (power loss)"), false},
		{"the power loss on the dead process", set(pl, "6.000000000 n0.1  KILL (power loss, process down)"), true},
		{"the zero read before the power loss", set(zero, "5.500000000 n0.1  | nsqd ERROR: DISKQUEUE(t) reading at 4065 of /data/t.diskqueue.000000.dat - invalid message read size (0)", "5.500000000 n0.1  | nsqd WARNING: DISKQUEUE(t) jump to next file and saving bad file as /data/t.diskqueue.000000.dat.bad"), false},
		{"a non-zero bad size", set(zero, strings.Replace(zero, "size (0)", "size (7)", 1)), false},
		{"the zero read of another file", set(zero, strings.Replace(zero, "000000.dat", "000001.dat", 1)), false},
		{"the zero read of the channel's queue", set(zero, strings.Replace(zero, "DISKQUEUE(t)", "DISKQUEUE(t:ch)", 1)), false},
		{"no jump after the zero read", set(jump), false},
		{"the jump saves another file", set(jump, strings.Replace(jump, "000000.dat.bad", "000001.dat.bad", 1)), false},
		{"the jump of another incarnation", set(jump, strings.Replace(jump, "n0.2", "n0.1", 1)), false},
		{"the jump before the zero read", setIn(set(zero), jump, jump, zero), false},
		{"the jump logged by another node's nsqd", set(jump, strings.Replace(jump, "n0.2", "n1.2", 1)), false},
		{"a second zero read of the name after the file was reopened", setIn(set(dpt), jump, jump, dpt, "8.500000000 n0.2  | nsqd INFO: DISKQUEUE(t): writeOne() opened /data/t.diskqueue.000000.dat", strings.Replace(zero, "8.000000000", "9.000000000", 1), strings.Replace(jump, "8.000000000", "9.000000000", 1)), true},
		{"the jump logged by another queue", set(jump, strings.Replace(jump, "DISKQUEUE(t)", "DISKQUEUE(t:ch)", 1)), false},
		{"the zero read and its jump on the client node", setIn(set(zero, strings.Replace(zero, "n0.2", "n1.0", 1)), jump, strings.Replace(jump, "n0.2", "n1.0", 1)), false},
		{"the zero read and its jump at the power loss's own time", setIn(setIn(set(zero), jump), pl, pl, "6.000000000 n0.2  spawn", strings.Replace(zero, "8.000000000", "6.000000000", 1), strings.Replace(jump, "8.000000000", "6.000000000", 1)), false},
		{"the zero read after the consume decision", set(dec, "7.500000000 n1.0  | CLIENT dump drained after 3"), false},
		// The channel's creation is judged at the power loss, not at the
		// zero read: t's reader runs only once the channel exists and
		// pumps the records before the hole first, which takes time.
		{"the channel created before the power loss", setIn(set(chn), pl, "5.500000000 n0.1  | nsqd INFO: TOPIC(t): new channel(ch)", pl), false},
		{"the channel created just before the power loss", setIn(set(chn), pl, "5.999999999 n0.1  | nsqd INFO: TOPIC(t): new channel(ch)", pl), false},
		{"the channel created at the power loss's own time", setIn(set(chn), pl, pl, "6.000000000 n0.1  | nsqd INFO: TOPIC(t): new channel(ch)"), true},
		{"the channel created between the power loss and the zero read", set(chn, "7.500000000 n0.2  | nsqd INFO: TOPIC(t): new channel(ch)"), true},
		{"no depth line after the zero read", set(dpt), false},
		{"no host EIO fsync line", set(eio), false},
		{"the host EIO line at another time", set(eio, "2.900000000 n0.0  disk: EIO fsync ino=4"), false},
		{"the host EIO line of another incarnation", set(eio, "3.000000000 n0.1  disk: EIO fsync ino=4"), false},
		{"the host EIO line after the sync line", setIn(set(eio), sync, sync, eio), false},
		{"one EIO line backs the channel's sync line first", set(eio, eio, chSync), false},
		{"two EIO lines back both sync lines", set(eio, eio, chSync, eio), true},
		{"the failed sync of the channel's queue", set(sync, chSync), false},
		{"t's own failed sync of a file named like another topic's", setIn(moved, sync, onOther(sync)), true},
		{"the failed sync of that other topic", setIn(moved, sync, syncOn("3.000000000", "n0.0", "t.diskqueue.000000", other)), false},
		{"the decisive failed sync between two of t's other files", middle, true},
		{"the two other failed syncs without the decisive one", setIn(middle, sync), false},
		{"the failed sync of a file not the queue's", set(sync, syncOn("3.000000000", "n0.0", "t", "/data/x.dat")), false},
		{"the failed sync and its EIO line on the client node", setIn(set(sync, syncOn("3.000000000", "n1.0", "t", "/data/t.diskqueue.000000.dat")), eio, strings.Replace(eio, "n0.0", "n1.0", 1)), false},
		{"the host EIO line on the client node", set(eio, strings.Replace(eio, "n0.0", "n1.0", 1)), false},
		{"a failed sync of another file first", set(eio, "2.500000000 n0.0  disk: EIO fsync ino=9", syncOn("2.500000000", "n0.0", "t", "/data/t.diskqueue.000001.dat"), eio), true},
		{"a failed sync of another file after", set(sync, sync, "3.500000000 n0.0  disk: EIO fsync ino=9", syncOn("3.500000000", "n0.0", "t", "/data/t.diskqueue.000001.dat")), true},
		// The name reused: the failed sync was of the file a jump then
		// abandoned, and "a" went into the new file of that name.
		{"the failed sync of an earlier file of the name", setIn(set(ack), kl,
			"3.500000000 n0.0  | nsqd WARNING: DISKQUEUE(t) jump to next file and saving bad file as /data/t.diskqueue.000000.dat.bad",
			"3.600000000 n0.0  | nsqd INFO: DISKQUEUE(t): writeOne() opened /data/t.diskqueue.000000.dat",
			"3.700000000 n1.0  | EV pub.ok id=a", kl), false},
	} {
		got := newCaveats(lines(c.ls...), 1).readLost("a")
		if (got != "") != c.want || (c.name == "the B2 shape" && got != why) {
			t.Errorf("%s: readLost = %q, want excused %v", c.name, got, c.want)
		}
	}
	// The connection rule of the lower bound: a later op of the lost
	// message's own connection was written after it, whatever its pub.inv
	// time says (laterOnConn); here it is invoked before c0-1's pub.ok, so
	// only that rule can place it.
	onConn := func(q string) []string {
		return set(ack, "1.900000000 n1.0  | EV pub.inv id="+q, "2.000000000 n1.0  | EV pub.ok id=c0-1", "2.500000000 n1.0  | EV pub.ok id="+q)
	}
	for _, c := range []struct {
		name string
		ls   []string
		want bool
	}{
		{"control: c0-1 alone", set(ack, "2.000000000 n1.0  | EV pub.ok id=c0-1"), true},
		{"a later op of c0-1's connection acked before the failed sync", onConn("c0-2"), false},
		{"an earlier op of c0-1's connection", onConn("c0-0"), true},
		{"the same seq on another connection", onConn("c1-2"), true},
	} {
		if got := newCaveats(lines(c.ls...), 1).readLost("c0-1"); (got != "") != c.want {
			t.Errorf("%s: readLost = %q, want excused %v", c.name, got, c.want)
		}
	}
}

// syncLost's budget: at most K losses per zero-size read, K the tail depth
// of the one "positive depth at tail (K)" line bound to that read
// (tailDepths, the binding rule 5 uses), shared by every failed sync bound
// to the read; no depth line bound, nothing excused. The trace is
// TestCaveatsSyncLostEdges's B2 shape with n losses x1..xn, all acked after
// the failed sync (so no later write bounds them) and before the plain kill;
// want is how many of them readLost excuses, in id order.
func TestCaveatsSyncLostBudget(t *testing.T) {
	const (
		f0   = "/data/t.diskqueue.000000.dat"
		eio2 = "2.500000000 n0.0  disk: EIO fsync ino=4"
		syn2 = "2.500000000 n0.0  | nsqd ERROR: DISKQUEUE(t) failed to sync - sync " + f0 + ": input/output error"
		eio  = "3.000000000 n0.0  disk: EIO fsync ino=4"
		sync = "3.000000000 n0.0  | nsqd ERROR: DISKQUEUE(t) failed to sync - sync " + f0 + ": input/output error"
		zero = "8.000000000 n0.2  | nsqd ERROR: DISKQUEUE(t) reading at 4065 of " + f0 + " - invalid message read size (0)"
		jump = "8.000000000 n0.2  | nsqd WARNING: DISKQUEUE(t) jump to next file and saving bad file as " + f0 + ".bad"
		// rerr is a rule-5 read-error line of t on the zero read's
		// incarnation (unbacked: it binds no event of its own).
		rerr = "8.000000000 n0.2  | nsqd ERROR: DISKQUEUE(t) reading at 8130 of /data/t.diskqueue.000001.dat - read /data/t.diskqueue.000001.dat: input/output error"
	)
	depth := func(k string) string {
		return "8.000000000 n0.2  | nsqd ERROR: DISKQUEUE(t) positive depth at tail (" + k + "), data loss, resetting 0..."
	}
	// trace is the B2 shape with n losses, the failed syncs syncs, and the
	// lines tail after the zero read and its jump.
	trace := func(n int, syncs []string, tail ...string) []string {
		ls := []string{"1.000000000 n0.0  | nsqd INFO: DISKQUEUE(t): writeOne() opened " + f0}
		ls = append(ls, syncs...)
		for i := 1; i <= n; i++ {
			ls = append(ls, fmt.Sprintf("3.%d00000000 n1.0  | EV pub.ok id=x%d", i, i))
		}
		ls = append(ls, "4.000000000 n0.0  KILL", "5.000000000 n0.1  spawn", "6.000000000 n0.1  KILL (power loss)", "7.000000000 n0.2  spawn",
			"8.000000000 n0.2  | nsqd INFO: TOPIC(t): new channel(ch)", zero, jump)
		ls = append(ls, tail...)
		return append(ls, "10.000000000 n1.0  | CLIENT dump drained after 3")
	}
	one := []string{eio, sync}
	two := []string{eio2, syn2, eio, sync}
	// before puts the depth line before the zero read.
	before := func(ls []string) []string {
		var out []string
		for _, l := range ls {
			if l == zero {
				out = append(out, depth("3"))
			}
			out = append(out, l)
		}
		return out
	}
	for _, c := range []struct {
		name string
		n    int      // losses x1..xn in the trace
		ls   []string // the trace
		want int      // losses excused
	}{
		{"K-1 losses", 2, trace(2, one, depth("3")), 2},
		{"K losses", 3, trace(3, one, depth("3")), 3},
		{"K+1 losses: the excess stays", 4, trace(4, one, depth("3")), 3},
		{"no depth line (fail closed)", 1, trace(1, one), 0},
		{"a depth of 0", 1, trace(1, one, depth("0")), 0},
		// Two failed syncs of the file before the one power loss bind the
		// same zero read: one budget, not one per event.
		{"two failed syncs, one zero read, K+1 losses", 4, trace(4, two, depth("3")), 3},
		{"control: two failed syncs, one zero read, K-1 losses", 2, trace(2, two, depth("3")), 2},
		// The binding: the depth line immediately after the zero read of its
		// node, incarnation and queue, one per read, no fall-back.
		{"the depth line on another incarnation", 1, trace(1, one, strings.Replace(depth("3"), "n0.2", "n0.3", 1)), 0},
		{"the depth line on another node", 1, trace(1, one, strings.Replace(depth("3"), "n0.2", "n1.2", 1)), 0},
		{"the depth line of the channel's queue", 1, trace(1, one, strings.Replace(depth("3"), "DISKQUEUE(t)", "DISKQUEUE(t:ch)", 1)), 0},
		{"the depth line before the zero read", 1, before(trace(1, one)), 0},
		{"a read error of t between the zero read and the depth line", 1, trace(1, one, rerr, depth("3")), 0},
		{"control: a read error of the channel's queue between them", 1, trace(1, one, strings.Replace(rerr, "DISKQUEUE(t)", "DISKQUEUE(t:ch)", 1), depth("3")), 1},
		{"a second depth line adds nothing", 2, trace(2, one, depth("1"), depth("5")), 1},
		// Malformed depth lines bind nothing (readDepthRE, rule 5's one
		// parser of the line).
		{"malformed: a non-numeric depth", 1, trace(1, one, depth("x")), 0},
		{"malformed: a negative depth", 1, trace(1, one, depth("-3")), 0},
		{"malformed: a space in the depth", 1, trace(1, one, depth(" 3")), 0},
		{"malformed: text after the line's end", 1, trace(1, one, depth("3")+" now"), 0},
		{"malformed: the line embedded in a guest line", 1, trace(1, one, "8.000000000 n0.2  | nsqd INFO: x "+depth("3")), 0},
		{"malformed: no data-loss suffix", 1, trace(1, one, strings.TrimSuffix(depth("3"), ", data loss, resetting 0...")), 0},
		// A K that does not parse as nsqd prints it (%d) binds the zero read
		// with no budget (depthK): an overflow must not become MaxInt.
		{"malformed: the overflow depth 99999999999999999999", 4, trace(4, one, depth("99999999999999999999")), 0},
		{"malformed: max int64 + 1", 4, trace(4, one, depth("9223372036854775808")), 0},
		{"control: max int64 exactly", 4, trace(4, one, depth("9223372036854775807")), 4},
		{"malformed: a leading zero", 1, trace(1, one, depth("03")), 0},
		{"malformed: a plus sign", 1, trace(1, one, depth("+3")), 0},
		// The first depth line binds the read even when its K is 0 or does
		// not parse: a later line adds nothing.
		{"depth 0, then depth 5", 2, trace(2, one, depth("0"), depth("5")), 0},
		{"an overflowing depth, then depth 5", 2, trace(2, one, depth("99999999999999999999"), depth("5")), 0},
		{"a leading-zero depth, then depth 5", 2, trace(2, one, depth("05"), depth("5")), 0},
	} {
		p := newCaveats(lines(c.ls...), 1)
		got := 0
		for i := 1; i <= c.n; i++ {
			if p.readLost(fmt.Sprintf("x%d", i)) != "" {
				got++
			}
		}
		if got != c.want {
			t.Errorf("%s: %d of %d losses excused, want %d", c.name, got, c.n, c.want)
		}
	}
}
