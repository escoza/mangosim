package checker

import (
	"os"
	"strings"
	"testing"
)

// dumpFixture is the EV, exit, FATAL and EIO lines of nutsdb seed 454042 (sweep 01lb,
// -mix slowdisk=1,clock=1 -eio 0.002 -fs xfs; trace sha256 cb800032...): an
// injected EIO at 0 s makes n0 exit 1 after its FATAL at the same instant (a
// backed exit, restartBacked's shape), nothing restarts it, the client's dump
// is refused and it ends "dump FAILED puts 3 acked 0" with the harness acks
// dump-failed and no-acked-put. extra lines go in just before the dump fails.
func dumpFixture(t *testing.T, extra ...string) *KitReport {
	t.Helper()
	b, err := os.ReadFile("testdata/dumpfailed/nutsdb-454042.txt")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	const at = "19.900000000 n1.0  | CLIENT dump FAILED"
	if strings.Count(s, at) != 1 {
		t.Fatalf("fixture: want one %q line", at)
	}
	s = strings.Replace(s, at, strings.Join(extra, "")+at, 1)
	return CheckKit([]byte(s), KitConfig{})
}

// The dump never ran and no write was acked: one inconclusive warning that
// names the failed dump, and no ack-without-effect (it failed on old code with
// the dump-failed and no-acked-put violations).
func TestDumpFailedNoAckIsInconclusive(t *testing.T) {
	r := dumpFixture(t)
	wantViol(t, r)
	wantWarn(t, r, `inconclusive: "dump-failed" (scope "harness") by n1.0@19.9s: the final dump never ran and no write was acked`)
	// a get's kv.ok is a read, not an acked write: still inconclusive
	r = dumpFixture(t, "17.000000000 n1.0  | EV kv.inv id=g9-0 op=get key=k0\n", "17.000000000 n1.0  | EV kv.ok id=g9-0\n")
	wantViol(t, r)
	wantWarn(t, r, `"dump-failed" (scope "harness") by n1.0@19.9s: the final dump never ran`)
}

// Any acked write keeps today's verdict: the dump-failed and the no-acked-put
// (here contradicted by the trace) are ack-without-effect, and nothing is
// excused. Exactly one ack each, so a guard of "acked <= 1" is caught.
func TestDumpFailedWithAckStaysViolation(t *testing.T) {
	both := []string{
		`ack-without-effect: "dump-failed" (scope "harness")`,
		`ack-without-effect: "no-acked-put" (scope "harness")`,
	}
	for _, c := range []struct {
		name  string   // the acked write
		extra []string // its lines, before the dump fails
		viol  []string // the violations, in order
	}{
		{"kv put ok", []string{"17.000000000 n1.0  | EV kv.inv id=c3-0 op=put key=k0 val=c3-0\n", "17.000000000 n1.0  | EV kv.ok id=c3-0\n"}, both},
		{"kv ok with no inv", []string{"17.000000000 n1.0  | EV kv.ok id=x-9\n"}, both},
		{"kv ok of an unknown op", []string{"17.000000000 n1.0  | EV kv.inv id=x-9 op=cas key=k0\n", "17.000000000 n1.0  | EV kv.ok id=x-9\n"}, both},
		{"kv ok of an id first invoked as a put", []string{"17.000000000 n1.0  | EV kv.inv id=x-8 op=put key=k0 val=x-8\n", "17.000000000 n1.0  | EV kv.inv id=x-8 op=get key=k0\n", "17.000000000 n1.0  | EV kv.ok id=x-8\n"}, both},
		{"pub ok (nsq)", []string{"17.000000000 n1.0  | EV pub.inv id=p-0\n", "17.000000000 n1.0  | EV pub.ok id=p-0\n"}, both},
		{"client-scope ack", []string{"19.000000000 n1.0  | EV ack scope=nutsdb id=c0-0\n"},
			append([]string{`ack-without-effect: "c0-0" (scope "nutsdb")`}, both...)},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := dumpFixture(t, c.extra...)
			wantViol(t, r, c.viol...)
			for _, w := range r.Warnings { // the kit's own parse warnings may stay
				if strings.Contains(w, "final dump never ran") {
					t.Fatalf("excused with an acked write: %q", w)
				}
			}
		})
	}
}

// The guard is the dump-failed ack: without the client's no-acked-put (the
// badger guest names it only after a dump that ran) the run is still
// inconclusive; without the dump-failed (the dump ran) the no-acked-put stays
// ack-without-effect.
func TestDumpFailedGuardIsTheDumpFailedAck(t *testing.T) {
	drop := func(id string) *KitReport {
		b, err := os.ReadFile("testdata/dumpfailed/nutsdb-454042.txt")
		if err != nil {
			t.Fatal(err)
		}
		line := "19.900000000 n1.0  | EV ack scope=harness id=" + id + "\n"
		if strings.Count(string(b), line) != 1 {
			t.Fatalf("fixture: want one %q", line)
		}
		return CheckKit([]byte(strings.Replace(string(b), line, "", 1)), KitConfig{})
	}
	r := drop(noAckedPutID)
	wantViol(t, r)
	wantWarn(t, r, `inconclusive: "dump-failed" (scope "harness") by n1.0@19.9s: the final dump never ran`)
	r = drop(dumpFailedID)
	wantViol(t, r, `ack-without-effect: "no-acked-put" (scope "harness")`)
	wantWarn(t, r)
}

// A run with a restart-failed ack keeps that rule's verdict. Backed: its one
// warning, the dump-failed excused, and the no-acked-put still a violation
// (TestAckHasEffectRestartFailed's "other" case, with the dump-failed added).
// Unbacked (the guest's word only): both acks stay violations, and the
// restart-failed ack too.
func TestDumpFailedRestartFailedKeepsItsVerdict(t *testing.T) {
	build := func(backed bool) *KitReport {
		var x tr
		x.ev(1*ms, 0, "ack", "scope", HarnessScope, "id", "restart-failed-open")
		if backed {
			backing(&x, 1*ms, 0, 0)
		}
		x.ev(5*ms, 1, "ack", "scope", HarnessScope, "id", dumpFailedID)
		x.ev(5*ms, 1, "ack", "scope", HarnessScope, "id", noAckedPutID)
		return x.kit(KitConfig{})
	}
	r := build(true)
	wantViol(t, r, `ack-without-effect: "no-acked-put" (scope "harness")`)
	wantWarn(t, r, `inconclusive: "restart-failed-open" (scope "harness")`)
	r = build(false)
	wantViol(t, r, `"restart-failed-open" (scope "harness")`, `"dump-failed" (scope "harness")`, `"no-acked-put" (scope "harness")`)
	for _, w := range r.Warnings {
		if strings.Contains(w, "final dump never ran") {
			t.Fatalf("unbacked restart-failed run excused: %q", w)
		}
	}
}

// An adapter check adds its own violation on top of the kit (the nutsdb and
// badger checks' "restart failure" for the exit the kit does not judge): the
// run is then not OK, its only class is that violation's, and the kit's
// dump-failed warning sits in Inconclusive beside it. Callers rank violations
// first (shard Verdicts and Run's meta switch, replay, shrink's Classes), so
// the seed is violating, never inconclusive.
func TestDumpFailedNoAckWithAdapterViolation(t *testing.T) {
	k := dumpFixture(t)
	wantViol(t, k)
	wantWarn(t, k, `inconclusive: "dump-failed" (scope "harness") by n1.0@19.9s`)
	r := &Report{Kit: k, Violations: append(k.Violations, Violationsf("restart failure: n0.0 exited with status 1 at 0.000000000s"))}
	if r.OK() {
		t.Fatalf("a run with an adapter violation is OK: %q", Texts(r.Violations))
	}
	if got := r.Classes(); len(got) != 1 || got[0] != "restart failure" {
		t.Fatalf("classes = %q, want [restart failure]", got)
	}
	if inc := r.Inconclusive(); len(inc) != 1 || !strings.Contains(inc[0], "final dump never ran") {
		t.Fatalf("inconclusive = %q, want the one dump-failed warning", inc)
	}
}

// fixtureEdit is the nutsdb fixture through edit, judged by CheckKit.
func fixtureEdit(t *testing.T, edit func(string) string) *KitReport {
	t.Helper()
	b, err := os.ReadFile("testdata/dumpfailed/nutsdb-454042.txt")
	if err != nil {
		t.Fatal(err)
	}
	return CheckKit([]byte(edit(string(b))), KitConfig{})
}

// replace1 replaces the one old text of the fixture with repl; a fixture that
// moved fails loudly.
func replace1(t *testing.T, old, repl string) func(string) string {
	return func(s string) string {
		if strings.Count(s, old) != 1 {
			t.Fatalf("fixture: want one %q", old)
		}
		return strings.Replace(s, old, repl, 1)
	}
}

const (
	fxDisk  = "0.000000000 n0.0  disk: EIO truncate ino=4 size=65536\n"
	fxFatal = "0.000000000 n0.0  | FATAL open /data: db.buildIndexes error: truncate /data/0.dat: I/O error\n"
	fxExit  = "0.000000000 n0.0  exit 1\n"
	fxDump  = "19.900000000 n1.0  | CLIENT dump FAILED"
)

// wantDumpViolations: the dump-failed and no-acked-put stay ack-without-effect
// and the kit gives no warning at all (no inconclusive).
func wantDumpViolations(t *testing.T, r *KitReport) {
	t.Helper()
	wantViol(t, r, `ack-without-effect: "dump-failed" (scope "harness")`, `ack-without-effect: "no-acked-put" (scope "harness")`)
	wantWarn(t, r)
}

// (b) The nutsdb shape: n0.0's exit 1 is backed (its FATAL and an injected EIO
// at the exit's instant) and the client exits 0. A host kill ("KILL" and
// exit 137) of another server, and a second backed exit, leave it
// inconclusive.
func TestDumpFailedBackedExitIsInconclusive(t *testing.T) {
	const warn = `inconclusive: "dump-failed" (scope "harness") by n1.0@19.9s: the final dump never ran`
	r := dumpFixture(t)
	wantViol(t, r)
	wantWarn(t, r, warn)
	r = dumpFixture(t, "17.000000000 n2.0  KILL\n", "17.000000000 n2.0  exit 137\n")
	wantViol(t, r)
	wantWarn(t, r, warn)
	r = dumpFixture(t, "5.000000000 n0.1  disk: EIO fsync ino=16\n", "5.000000000 n0.1  | FATAL open: input/output error\n", "5.000000000 n0.1  exit 1\n")
	wantViol(t, r)
	wantWarn(t, r, warn)
}

// (a) An exit with a status other than 0 and 137 that the trace does not back
// keeps both ack-without-effect violations and gives no warning: the server
// stopped on its own (badger's half-created file, an exit with no FATAL), and
// the adapter's restart failure is the result. Each case changes one thing
// of the backed nutsdb shape.
func TestDumpFailedUnbackedExitStaysViolation(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(string) string
	}{
		{"exit 1, no FATAL", replace1(t, fxFatal, "")},
		{"exit 1, no disk error", replace1(t, fxDisk, "")},
		{"exit 1, FATAL at another instant", replace1(t, fxFatal, strings.Replace(fxFatal, "0.000000000", "0.000000001", 1))},
		{"exit 1, FATAL on another incarnation", replace1(t, fxFatal, strings.Replace(fxFatal, "n0.0", "n0.1", 1))},
		{"exit 2, with FATAL and EIO", replace1(t, fxExit, "0.000000000 n0.0  exit 2\n")},
		{"exit 134, a signal other than the kill", replace1(t, fxDump, "17.000000000 n2.0  exit 134\n"+fxDump)},
		{"exit 136", replace1(t, fxDump, "17.000000000 n2.0  exit 136\n"+fxDump)},
		{"exit 138", replace1(t, fxDump, "17.000000000 n2.0  exit 138\n"+fxDump)},
		// two non-zero exits, one backed: the unbacked one comes last or first
		{"unbacked exit after the backed one", replace1(t, fxDump, "17.000000000 n2.0  exit 1\n"+fxDump)},
		{"unbacked exit before the backed one", replace1(t, fxDisk, "0.000000000 n2.0  exit 1\n"+fxDisk)},
		// n0 restarts after its backed exit, n0.1 exits unbacked, and n0.2's
		// exit is backed again: the last incarnation is down, so only the
		// walk over every exit line (unbackedExit) keeps the verdict, and the
		// unbacked exit is neither its first nor its last
		{"restarted, mid exit 1 unbacked", restartedMid(t, "exit 1")},
		{"restarted, mid exit 2", restartedMid(t, "exit 2")},
		{"restarted, mid exit 134", restartedMid(t, "exit 134")},
		{"restarted, mid exit 136", restartedMid(t, "exit 136")},
		{"restarted, mid exit 138", restartedMid(t, "exit 138")},
		{"restarted, mid exit x", restartedMid(t, "exit x")},
		{"restarted, mid exited 1", restartedMid(t, "exited 1")},
	} {
		t.Run(c.name, func(t *testing.T) { wantDumpViolations(t, fixtureEdit(t, c.edit)) })
	}
}

// (c) An exit line the parser does not take counts as unbacked (fail closed):
// the violations stay and there is no warning. The lines are the client's
// (n1.0), so serverNotDown, which reads only servers, does not see them.
func TestDumpFailedUnparsableExitStaysViolation(t *testing.T) {
	for _, line := range []string{
		"17.000000000 n1.0  exit\n",        // no status
		"17.000000000 n1.0  exit x\n",      // a status that is not a number
		"17.000000000 n1.0  exit -1\n",     // a sign
		"17.000000000 n1.0  exit 0x1\n",    // hex
		"17.000000000 n1.0  exit 1 more\n", // trailing text
		"17.000000000 n1.0  exit 137 0\n",  // a 137 with trailing text
		"17.000000000 n1.0  exit 0\r\n",    // a carriage return
		"17.0 n1.0  exit 1\n",              // a time of the wrong form
		"17.000000000 n2  exit 1\n",        // no incarnation
		"17.000000000 n1.0  exited 1\n",    // another word
		"exit 1\n",                         // no time, no node
	} {
		t.Run(strings.TrimSpace(line), func(t *testing.T) {
			wantDumpViolations(t, fixtureEdit(t, replace1(t, fxDump, line+fxDump)))
		})
	}
	// the same words in a guest's text are not host exits
	r := dumpFixture(t, "17.000000000 n1.0  | exit 1\n", "17.000000000 n1.0  | CLIENT exit x\n")
	wantViol(t, r)
	wantWarn(t, r, `inconclusive: "dump-failed" (scope "harness") by n1.0@19.9s`)
}

// AckHasEffect has no trace, so no exit can be shown backed: the fixture's
// dump-failed and no-acked-put stay violations, with no warning.
func TestDumpFailedAckHasEffectWithoutTrace(t *testing.T) {
	b, err := os.ReadFile("testdata/dumpfailed/nutsdb-454042.txt")
	if err != nil {
		t.Fatal(err)
	}
	evs, _ := ParseEvents(b)
	if v, w := AckHasEffect(evs); len(v) != 2 || len(w) != 0 {
		t.Fatalf("want the dump-failed and no-acked-put violations and no warning, got %q / %q", Texts(v), w)
	}
}

// restartedMid is the fixture with n0 restarted twice after its backed exit:
// n0.1 writes mid at 5 s, and n0.2 exits backed at 10 s (the fixture's disk,
// FATAL and exit lines), so n0's last incarnation is down.
func restartedMid(t *testing.T, mid string) func(string) string {
	n02 := func(l string) string { return strings.Replace(l, "0.000000000 n0.0", "10.000000000 n0.2", 1) }
	return replace1(t, fxDump, "5.000000000 n0.1  "+mid+"\n"+n02(fxDisk)+n02(fxFatal)+n02(fxExit)+fxDump)
}

// upThen is the fixture with n0's disk, FATAL and exit lines replaced by its
// start line (a server that is up, the P1 hang) and later appended after the
// client's last line: what n0 did after the dump failed.
func upThen(t *testing.T, later string) func(string) string {
	return func(s string) string {
		return replace1(t, fxDisk+fxFatal+fxExit, "0.000000000 n0.0  | SERVER up sync true seg 65536\n")(s) + later
	}
}

// The dump-failed excuse needs every server shown down: at the dump-failed
// ack's instant, each server node (0 to the client's id - 1, and any other
// node on a trace line) is stopped by an exit 1 that legs.backedAt backs, or
// an exit 137 at the instant of a host kill line of that incarnation,
// strictly before that instant (serverNotDown; the restart shapes are in
// TestDumpFailedStateAtTheAck). Each row edits the real nutsdb-454042 fixture.
// Excused rows give the one warning and no violation; the others keep both
// violations and give no warning (the review's probes P1, P2, P3 and P5,
// and B2's moved exit, were excused before this rule; Q1 and Q2, an exit
// after the dump failed, before the time bound).
func TestDumpFailedNeedsEveryServerDown(t *testing.T) {
	n0 := fxDisk + fxFatal + fxExit
	const up = "0.000000000 n0.0  | SERVER up sync true seg 65536\n" // nutsdb's start line (adapters/nutsdb/testdata/seed17-noclock-events.txt)
	kill := func(who, at, line string) string {
		return at + " " + who + "  " + line + "\n" + at + " " + who + "  exit 137\n"
	}
	backed1 := "5.000000000 n0.1  disk: EIO fsync ino=16\n5.000000000 n0.1  | FATAL open: input/output error\n5.000000000 n0.1  exit 1\n"
	const up1 = "5.000000000 n0.1  | SERVER up sync true seg 65536\n" // n0.1 ready to serve
	for _, c := range []struct {
		name    string
		edit    func(string) string
		excused bool
	}{
		// shown down: the 33-seed shape, host kills, restarts that end down
		{"backed exit 1, no restart (the 33 seeds)", func(s string) string { return s }, true},
		{"host kill", replace1(t, n0, kill("n0.0", "0.000000000", "KILL")), true},
		{"host kill on power loss", replace1(t, n0, kill("n0.0", "0.000000000", "KILL (power loss)")), true},
		{"host kill after a deferred fsync", replace1(t, n0, "0.000000000 n0.0  KILL (deferred: fsync in progress)\n"+kill("n0.0", "0.000000001", "KILL (after fsync)")), true},
		{"host kill after a deferred disk op", replace1(t, n0, "0.000000000 n0.0  KILL (deferred: disk op)\n"+kill("n0.0", "0.000000001", "KILL (after disk op)")), true},
		{"backed, restarted, backed again", replace1(t, fxDump, backed1+fxDump), true},
		{"backed, restarted, killed", replace1(t, fxDump, kill("n0.1", "5.000000000", "KILL")+fxDump), true},
		{"killed, restarted, backed", replace1(t, n0, kill("n0.0", "0.000000000", "KILL")+backed1), true},
		{"a second server killed", replace1(t, fxDump, kill("n2.0", "17.000000000", "KILL")+fxDump), true},
		// not shown down
		{"P1: no line of n0 at all", replace1(t, n0, ""), false},
		{"P1: n0 up, no exit (a hang)", replace1(t, n0, up), false},
		{"P2: exit 0", replace1(t, n0, "0.000000000 n0.0  exit 0\n"), false},
		{"P3: exit 137 with no host kill", replace1(t, n0, "0.000000000 n0.0  exit 137\n"), false},
		{"P5: backed, restarted, no exit", replace1(t, fxDump, "5.000000000 n0.1  | SERVER up sync true seg 65536\n"+fxDump), false},
		{"backed, restarted, exit 0", replace1(t, fxDump, "5.000000000 n0.1  exit 0\n"+fxDump), false},
		{"backed, restarted, exit 137 with no host kill", replace1(t, fxDump, "5.000000000 n0.1  exit 137\n"+fxDump), false},
		{"killed, restarted, no exit", replace1(t, n0, kill("n0.0", "0.000000000", "KILL")+"5.000000000 n0.1  | SERVER up sync true seg 65536\n"), false},
		{"exit 137, host kill at another instant", replace1(t, n0, "0.000000000 n0.0  KILL\n0.000000001 n0.0  exit 137\n"), false},
		// a synthetic builder's 1 ms step between the two lines (pebble's tb before #870 round 1)
		{"exit 137, host kill 1 ms before", replace1(t, n0, "0.000000000 n0.0  KILL\n0.001000000 n0.0  exit 137\n"), false},
		{"exit 137, host kill of another incarnation", replace1(t, fxDump, "5.000000000 n0.0  KILL\n5.000000000 n0.1  exit 137\n"+fxDump), false},
		{"exit 137, a deferred kill only", replace1(t, n0, kill("n0.0", "0.000000000", "KILL (deferred: fsync in progress)")), false},
		{"exit 137, a deferred disk-op kill only", replace1(t, n0, kill("n0.0", "0.000000000", "KILL (deferred: disk op)")), false},
		{"exit 137, a power loss of a node that is down", replace1(t, n0, kill("n0.0", "0.000000000", "KILL (power loss, process down)")), false},
		// the host writes "KILL signal" for a child process (n0.0/p4), never as a node's own line
		{"exit 137, a child's KILL signal text", replace1(t, n0, kill("n0.0", "0.000000000", "KILL signal 9")), false},
		{"exit 137, a guest's KILL text", replace1(t, n0, kill("n0.0", "0.000000000", "| KILL")), false},
		// B2: the FATAL and the EIO stay at one instant, and the exit moves
		{"exit 1 at another instant than its FATAL and EIO", replace1(t, fxExit, "0.000000001 n0.0  exit 1\n"), false},
		// every server: the one not shown down comes first or last
		{"n0 backed, n2 up", replace1(t, fxDump, "17.000000000 n2.0  | SERVER up sync true seg 65536\n"+fxDump), false},
		{"n0 up, n2 killed", func(s string) string {
			return replace1(t, fxDump, kill("n2.0", "17.000000000", "KILL")+fxDump)(replace1(t, n0, up)(s))
		}, false},
		// B3: the down exit comes strictly before the dump-failed ack
		// (19.900000000, n1.0). An exit at the ack's own instant is not
		// down (fail closed: the client had not seen it when its dump failed).
		{"Q1: n0 up, killed 50 ms after the dump failed", upThen(t, kill("n0.0", "19.950000000", "KILL")), false},
		{"Q2: n0 up, backed exit 1 50 ms after the dump failed", upThen(t, strings.ReplaceAll(n0, "0.000000000 n0.0", "19.950000000 n0.0")), false},
		// n0.1 is up (its ready line at 5 s) before it stops, so the stop
		// alone decides n0's state at the ack (an n0.1 never up leaves n0.0's
		// backed exit as that state: TestDumpFailedStateAtTheAck)
		{"killed at the dump-failed ack's instant", replace1(t, fxDump, up1+kill("n0.1", "19.900000000", "KILL")+fxDump), false},
		{"backed exit 1 at the dump-failed ack's instant", replace1(t, fxDump, up1+strings.ReplaceAll(backed1, "5.000000000", "19.900000000")+fxDump), false},
		{"killed 1 ns before the dump-failed ack", replace1(t, fxDump, up1+kill("n0.1", "19.899999999", "KILL")+fxDump), true},
		{"backed exit 1 1 ns before the dump-failed ack", replace1(t, fxDump, up1+strings.ReplaceAll(backed1, "5.000000000", "19.899999999")+fxDump), true},
		// a time past time.Duration's range is not before anything
		{"killed at a time past the Duration range", replace1(t, fxDump, up1+kill("n0.1", "9223372037.000000000", "KILL")+fxDump), false},
		{"n0.0 killed at a time past the Duration range", replace1(t, n0, kill("n0.0", "9223372037.000000000", "KILL")), false},
		// the bound is the client's dump-failed ack, not another node's ack
		{"a second server killed, with a harness ack of its own at 0 s", func(s string) string {
			return "0.000000000 n2.0  | EV ack scope=harness id=dump-undecided\n" + replace1(t, fxDump, kill("n2.0", "17.000000000", "KILL")+fxDump)(s)
		}, true},
		// the last exit line of the incarnation decides (the host writes one
		// exit per incarnation; this pins the last over the first)
		{"killed, then exit 0 in the same incarnation", replace1(t, n0, kill("n0.0", "0.000000000", "KILL")+"1.000000000 n0.0  exit 0\n"), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := fixtureEdit(t, c.edit)
			if c.excused {
				wantViol(t, r)
				wantWarn(t, r, `inconclusive: "dump-failed" (scope "harness") by n1.0@19.9s: the final dump never ran`)
				return
			}
			wantDumpViolations(t, r)
		})
	}
}
