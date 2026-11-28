package rosedbadapter

// The generic judge (checker.Check, what `mangosim sweep` runs on this target) on
// hand-built traces of the rosedb guest's shape: a server start that fails on
// an injected EIO and acks "restart-failed-open" (guest/main.go
// restartFailedID) is inconclusive, as in adapters/bbolt/check
// restart_failed_test.go; an "invalid crc" Open (no errno in its chain) and an
// acked put that a later dump lost stay violations. The guest's own side of
// the rule, which errors it acks, is guest/restart_failed_test.go, and the
// path through the real host is restart_failed_test.go.

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/mangosim"
)

// rtb builds a trace of the rosedb guest's shape: node 0 the server, node 1
// the client.
type rtb struct {
	// b holds the trace text written so far.
	b strings.Builder
	// t is the virtual time of the last at() call; each call advances it by
	// 1 ms. openFails writes several lines at one instant. Zero means nothing
	// written yet; the first line is at 0.001 s.
	t time.Duration
}

func (t *rtb) at() string {
	t.t += time.Millisecond
	return fmt.Sprintf("%d.%09d", int64(t.t/time.Second), int64(t.t%time.Second))
}

// host is a host line of incarnation inc of a node (spawn, exit, disk).
func (t *rtb) host(node, inc int, s string) *rtb {
	fmt.Fprintf(&t.b, "%s n%d.%d  %s\n", t.at(), node, inc, s)
	return t
}

// say is a guest line.
func (t *rtb) say(node, inc int, s string) *rtb { return t.host(node, inc, "| "+s) }

func (t *rtb) ev(node, inc int, kind string, kv ...any) *rtb {
	return t.say(node, inc, mangosim.Format(kind, kv...))
}

func (t *rtb) bytes() []byte { return []byte(t.b.String()) }

// rStarted: the server's first incarnation serves, the client acks two puts
// (held until the dump), then a kill ends n0.0 and n0.1 is spawned.
func rStarted() *rtb {
	t := &rtb{}
	t.host(0, 0, "spawn").host(1, 0, "spawn")
	t.ev(1, 0, "ack", "scope", "harness", "id", "dump-undecided")
	t.say(0, 0, "STORE kind=rosedb").say(0, 0, "SERVER up sync true seg 65536")
	for _, p := range [][2]string{{"c0-0", "k0"}, {"c1-0", "k1"}} {
		t.ev(1, 0, "kv.inv", "id", p[0], "op", "put", "key", p[1], "val", p[0])
		t.ev(1, 0, "kv.ok", "id", p[0])
	}
	return t.host(0, 0, "exit 137").host(0, 1, "spawn")
}

// openFails is a failed start of n0.<inc>: with ack, the guest's harness ack
// "restart-failed-open" first; with eio, the host's injected EIO; then the
// guest's FATAL and the exit 1, the disk line, the FATAL and the exit at one
// instant as the real host writes them (seed 206253 of sw-rosedb-flip-1114).
func (t *rtb) openFails(inc int, ack, eio bool, fatal string) *rtb {
	if ack {
		t.ev(0, inc, "ack", "scope", "harness", "id", "restart-failed-open")
	}
	ts := t.at()
	if eio {
		fmt.Fprintf(&t.b, "%s n0.%d  disk: EIO read ino=5 off=0\n", ts, inc)
	}
	fmt.Fprintf(&t.b, "%s n0.%d  | FATAL %s\n", ts, inc, fatal)
	fmt.Fprintf(&t.b, "%s n0.%d  exit 1\n", ts, inc)
	return t
}

// dumpFailed is the client's end when no server answers the dump.
func (t *rtb) dumpFailed() *rtb {
	t.say(1, 0, `CLIENT dump retry 0 0 Get "http://n0:8080/dump": dial tcp: Connection refused`)
	t.say(1, 0, "CLIENT dump FAILED puts 2 dels 0 acked 2")
	t.ev(1, 0, "ack", "scope", "harness", "id", "dump-failed")
	t.ev(1, 0, "effect", "scope", "harness", "id", "dump-undecided")
	t.ev(1, 0, "kv.inv", "id", "f-0", "op", "get", "key", "k0").ev(1, 0, "kv.info", "id", "f-0")
	t.ev(1, 0, "kv.inv", "id", "f-1", "op", "get", "key", "k1").ev(1, 0, "kv.info", "id", "f-1")
	return t.say(1, 0, "CLIENT DONE puts 2 dels 0 acked 2 gets 2").host(1, 0, "exit 0")
}

const (
	fatalEIO = "open /data: read /data/000000002.SEG: I/O error"
	fatalCRC = "open /data: invalid crc, the data may be corrupted"
)

func joinedV(r *checker.Report) string { return strings.Join(checker.Texts(r.Violations), "\n") }

// The cells of the rule. Each excused cell has a twin that stays bad.
func TestJudgeRestartFailedOpen(t *testing.T) {
	// An EIO at Open, acked: inconclusive, no violation.
	r := checker.Check(rStarted().openFails(1, true, true, fatalEIO).dumpFailed().bytes(), 1)
	if !r.OK() {
		t.Errorf("EIO at Open with the ack: want no violation, got %v", r.Violations)
	}
	if w := strings.Join(r.Warnings, "\n"); !strings.Contains(w, "inconclusive") || !strings.Contains(w, "restart-failed-open") {
		t.Errorf("EIO at Open with the ack: want an inconclusive restart-failed-open warning, got %v", r.Warnings)
	}

	// The same run without the ack (the main guest before this change): the
	// named dump-failed is ack-without-effect, the violation the sweep saw.
	r = checker.Check(rStarted().openFails(1, false, true, fatalEIO).dumpFailed().bytes(), 1)
	if !strings.Contains(joinedV(r), `ack-without-effect: "dump-failed" (scope "harness")`) {
		t.Errorf("EIO at Open without the ack: want the dump-failed violation, got %v", r.Violations)
	}

	// An invalid crc at Open after an earlier EIO on the node: the guest does
	// not ack, so the dump-failed stays.
	crc := rStarted()
	crc.host(0, 1, "disk: EIO write ino=3 off=28116 len=122 landed=0").host(0, 1, "exit 137").host(0, 2, "spawn")
	r = checker.Check(crc.openFails(2, false, false, fatalCRC).dumpFailed().bytes(), 1)
	if !strings.Contains(joinedV(r), `"dump-failed"`) {
		t.Errorf("invalid crc at Open: want the dump-failed violation, got %v", r.Violations)
	}
	// With no disk error on the node at all the store rule names it too.
	r = checker.Check(rStarted().openFails(1, false, false, fatalCRC).dumpFailed().bytes(), 1)
	if !strings.Contains(joinedV(r), "store recovery") || !strings.Contains(joinedV(r), "invalid crc") {
		t.Errorf("invalid crc at Open, no disk error: want store recovery, got %v", r.Violations)
	}
	// A restart-failed ack on an invalid crc (a guest that acked every failed
	// Open) has no injected disk error at its exit: the kit does not trust it,
	// so the run stays bad. The guest-side guard is TestRestartFailedID.
	r = checker.Check(rStarted().openFails(1, true, false, fatalCRC).dumpFailed().bytes(), 1)
	if r.OK() {
		t.Errorf("restart-failed ack on an invalid crc: want a violation, got ok with %v", r.Warnings)
	}

	// A later incarnation that fails for another reason is judged on its own:
	// n0.1's ack does not cover n0.2's invalid crc and the missing dump.
	later := rStarted().openFails(1, true, true, fatalEIO).host(0, 2, "spawn")
	r = checker.Check(later.openFails(2, false, false, fatalCRC).dumpFailed().bytes(), 1)
	if !strings.Contains(joinedV(r), `"dump-failed"`) {
		t.Errorf("invalid crc on n0.2 after n0.1's EIO: want the dump-failed violation, got %v", r.Violations)
	}

	// The ack excuses a missing dump, not a missing put: n0.2 comes up, the dump
	// runs and finds only c1-0, so c0-0 is ack-without-effect.
	lost := rStarted().openFails(1, true, true, fatalEIO).host(0, 2, "spawn")
	lost.say(0, 2, "STORE kind=rosedb").say(0, 2, "SERVER up sync true seg 65536")
	lost.ev(0, 2, "effect", "scope", "rosedb", "id", "c1-0")
	lost.say(1, 0, "CLIENT dump journal=1")
	lost.ev(1, 0, "ack", "scope", "rosedb", "id", "c0-0").ev(1, 0, "ack", "scope", "rosedb", "id", "c1-0")
	lost.ev(1, 0, "effect", "scope", "harness", "id", "dump-undecided")
	lost.say(1, 0, "CLIENT DONE puts 2 dels 0 acked 2 gets 0").host(1, 0, "exit 0")
	r = checker.Check(lost.bytes(), 1)
	if !strings.Contains(joinedV(r), `ack-without-effect: "c0-0" (scope "rosedb")`) {
		t.Errorf("dump ran after n0.1's EIO and lost c0-0: want ack-without-effect on c0-0, got %v", r.Violations)
	}
	if strings.Contains(joinedV(r), "c1-0") {
		t.Errorf("c1-0 has its effect: got %v", r.Violations)
	}
}
