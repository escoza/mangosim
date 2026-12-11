package check

// Synthetic traces, one pass and one fail per rule (harness checklist item 6):
// each rule's mutant (the rule disabled) fails a test here, not only a slow
// scenario test.

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/mangosim"
)

// tb builds a synthetic trace of the guest's lines at increasing times.
type tb struct {
	b strings.Builder
	t time.Duration
}

func (t *tb) at() string {
	t.t += time.Millisecond
	return fmt.Sprintf("%d.%09d", int64(t.t/time.Second), int64(t.t%time.Second))
}

// after sets the next line's time to the previous line's plus d instead of
// the default 1 ms: after(0) writes it at the same instant (a tie, which the
// sim writes often), after(time.Nanosecond) one ns later.
func (t *tb) after(d time.Duration) *tb {
	t.t += d - time.Millisecond
	return t
}

// who is "n<node>.<inc>".
func (t *tb) raw(who, s string) *tb {
	fmt.Fprintf(&t.b, "%s %s  %s\n", t.at(), who, s)
	return t
}

// killed is the host's kill of who as the host writes it: the kill line
// ("KILL", "KILL (power loss)") and its "exit 137" at one instant (host/sim.go
// kill, then terminate; viewer/testdata/fixture.txt:30-31). The checker's
// dump-failed excuse reads a kill only at its exit's instant.
func (t *tb) killed(who, kill string) *tb {
	at := t.at()
	fmt.Fprintf(&t.b, "%s %s  %s\n%s %s  exit 137\n", at, who, kill, at, who)
	return t
}

// killedApart writes who's kill line, then between's lines, then its
// "exit 137" at a later instant. The host writes a kill and its exit at one
// instant (killed), so the host never writes this shape: it separates the
// two arms of isEndLine, so a row on it pins the kill line's arm alone.
func (t *tb) killedApart(who, kill string, between func()) *tb {
	t.raw(who, kill)
	between()
	return t.raw(who, "exit 137")
}

func (t *tb) say(who, s string) *tb { return t.raw(who, "| "+s) }
func (t *tb) ev(who, kind string, kv ...any) *tb {
	return t.say(who, mangosim.Format(kind, kv...))
}
func (t *tb) bytes() []byte { return []byte(t.b.String()) }

const cl = "n1.0"

// write is one acked set (val = id) or, with del, delete.
func (t *tb) write(id, key string, del bool) *tb {
	if del {
		t.ev(cl, "kv.inv", "id", id, "op", "put", "key", key, "del", "1")
	} else {
		t.ev(cl, "kv.inv", "id", id, "op", "put", "key", key, "val", id)
	}
	return t.ev(cl, "kv.ok", "id", id)
}

func (t *tb) get(id, key, val string) *tb {
	t.ev(cl, "kv.inv", "id", id, "op", "get", "key", key)
	if val == "" {
		return t.ev(cl, "kv.ok", "id", id)
	}
	return t.ev(cl, "kv.ok", "id", id, "val", val)
}

// started: server up at n0.<inc>, the client's open dump-undecided marker, and
// three acked writes (a set, a two-op batch).
func started(inc int) *tb {
	t := &tb{}
	sv := fmt.Sprintf("n0.%d", inc)
	t.say(sv, `SERVER errtext eio="input/output error" enospc="no space left on device"`)
	t.say(sv, "SERVER up nosync false")
	t.ev(cl, "ack", "scope", "harness", "id", "dump-undecided")
	return t.write("c0-0", "k0", false).write("c1-0.0", "k1", false).write("c1-0.1", "k2", false)
}

var ids = []string{"c0-0", "c1-0.0", "c1-0.1"}

// dumped: the dump on server who found effects, then the client releases the
// held acks, closes the marker, reads, and ends.
func (t *tb) dumped(who string, effects ...string) *tb {
	for _, id := range effects {
		t.ev(who, "effect", "scope", "pebble", "id", id)
	}
	t.ev(who, "effect", "scope", "harness", "id", "restart-failed-eio")
	t.ev(who, "effect", "scope", "harness", "id", "restart-failed-enospc")
	t.say(cl, fmt.Sprintf("CLIENT dump journal=%d", len(effects)))
	for _, id := range ids {
		t.ev(cl, "ack", "scope", "pebble", "id", id)
	}
	return t.closeAndEnd()
}

func (t *tb) closeAndEnd() *tb {
	t.ev(cl, "effect", "scope", "harness", "id", "dump-undecided")
	t.get("f-0", "k0", "c0-0").get("f-1", "k1", "c1-0.0").get("f-2", "k2", "c1-0.1")
	t.say(cl, "CLIENT DONE puts 3 acked 3 gets 3 flushes 0")
	return t.raw(cl, "exit 0")
}

// dumpFailed: the client gave up on the dump.
func (t *tb) dumpFailed() *tb {
	t.say(cl, "CLIENT dump FAILED puts 3 acked 3")
	t.ev(cl, "ack", "scope", "harness", "id", "dump-failed")
	t.ev(cl, "effect", "scope", "harness", "id", "dump-undecided")
	t.say(cl, "CLIENT DONE puts 3 acked 3 gets 0 flushes 0")
	return t.raw(cl, "exit 0")
}

func check(t *testing.T, tr []byte) *Report {
	t.Helper()
	return Check(tr, Config{Servers: 1})
}

func hasClass(r *Report, c string) bool { return slices.Contains(r.Classes(), c) }

func wantOK(t *testing.T, what string, r *Report) {
	t.Helper()
	if !r.OK() || len(r.Warnings) != 0 {
		t.Fatalf("%s: want clean, got %s %v %v", what, r.Summary(), r.Violations, r.Warnings)
	}
}

func wantClass(t *testing.T, what string, r *Report, c string) {
	t.Helper()
	if !hasClass(r, c) {
		t.Fatalf("%s: want class %q, got %s %v", what, c, r.Summary(), r.Violations)
	}
}

func TestCleanRun(t *testing.T) {
	r := check(t, started(0).dumped("n0.0", ids...).raw("n0.0", "exit 137").bytes())
	wantOK(t, "clean", r)
	if r.Stats.Acked != 3 || r.Stats.AckedSeen != 3 || r.Stats.Effects != 3 || !r.Stats.Dumped {
		t.Fatalf("stats: %s", r.Summary())
	}
}

// Durability: an acked write missing after the reopen.
func TestLostAckedWrite(t *testing.T) {
	wantClass(t, "lost", check(t, started(0).dumped("n0.0", ids[1:]...).bytes()), "ack-without-effect")
}

// A delete is a put of the empty value: a final read that still sees the
// deleted value after an acked delete is not linearizable; reading absent is.
func TestDeleteLinearizable(t *testing.T) {
	ok := started(0).write("c2-1", "k0", true).get("g-1", "k0", "")
	if r := check(t, ok.bytes()); hasClass(r, "kv linearizability") {
		t.Fatalf("absent after delete flagged: %v", r.Violations)
	}
	bad := started(0).write("c2-1", "k0", true).get("g-1", "k0", "c0-0")
	wantClass(t, "stale read after delete", check(t, bad.bytes()), "kv linearizability")
}

func TestVacuous(t *testing.T) {
	tr := started(0).dumped("n0.0", ids...).bytes()
	noDone := strings.ReplaceAll(string(tr), "CLIENT DONE", "CLIENT XDONE")
	wantClass(t, "no CLIENT DONE", check(t, []byte(noDone)), "vacuous run")
	z := &tb{}
	z.say("n0.0", "SERVER up nosync false").ev(cl, "ack", "scope", "harness", "id", "dump-undecided")
	z.say(cl, "CLIENT dump journal=0").closeAndEnd()
	zero := strings.Replace(string(z.bytes()), "acked 3", "acked 0", 1)
	wantClass(t, "zero acked", check(t, []byte(zero)), "vacuous run")
}

func TestHarnessIncomplete(t *testing.T) {
	wantClass(t, "dump failed", check(t, started(0).dumpFailed().bytes()), "harness-incomplete")
	tr := string(started(0).dumped("n0.0", ids...).bytes())
	mism := strings.Replace(tr, "acked 3 gets", "acked 2 gets", 1)
	wantClass(t, "count mismatch", check(t, []byte(mism)), "harness-incomplete")
	short := strings.Replace(tr, "EV ack scope=pebble id=c0-0\n", "EV xack\n", 1)
	wantClass(t, "acks not released", check(t, []byte(short)), "harness-incomplete")
}

func TestBatchTorn(t *testing.T) {
	tr := started(0)
	tr.say("n0.0", "BATCH TORN c1-0")
	tr.ev("n0.0", "ack", "scope", "harness", "id", "batch-torn-c1-0")
	r := check(t, tr.dumped("n0.0", ids...).bytes())
	wantClass(t, "torn", r, "batch-atomicity")
	wantClass(t, "torn (kit)", r, "ack-without-effect")
}

func TestRestartFailureAndClientCrash(t *testing.T) {
	tr := started(0).raw("n0.0", "exit 1")
	tr.say("n0.1", "SERVER up nosync false")
	wantClass(t, "server exit 1", check(t, tr.dumped("n0.1", ids...).bytes()), "restart failure")
	c := strings.Replace(string(started(0).dumped("n0.0", ids...).bytes()), "n1.0  exit 0", "n1.0  exit 2", 1)
	wantClass(t, "client exit 2", check(t, []byte(c)), "client crash")
}

// failStopped is a run where n0.0 hits an injected fault, says so with stop
// (a FAILSTOP or panic line) and exits code; n0.1 comes back and dumps.
func failStopped(fault, stop string, code int, comesBack bool, extra ...func(*tb)) []byte {
	tr := started(0)
	if fault != "" {
		tr.raw("n0.0", fault)
	}
	tr.say("n0.0", stop)
	if strings.HasPrefix(stop, "FAILSTOP io=") {
		tr.ev("n0.0", "ack", "scope", "harness", "id", "restart-failed-"+strings.Fields(stop)[1][3:])
	}
	tr.raw("n0.0", fmt.Sprintf("exit %d", code))
	if comesBack {
		tr.say("n0.1", "SERVER up nosync false")
		return tr.dumped("n0.1", ids...).bytes()
	}
	for _, f := range extra {
		f(tr)
	}
	return tr.dumpFailed().bytes()
}

const (
	eioLine    = "disk: EIO fsync ino=6"
	enospcLine = "disk: ENOSPC write ino=9 off=0 len=10 landed=3"
	stopEIO    = "FAILSTOP io=eio fatal: pebble: fatal commit error: sync /data/000002.log: input/output error"
)

func TestFailStopExcused(t *testing.T) {
	for name, tr := range map[string][]byte{
		"fatal eio":     failStopped(eioLine, stopEIO, 1, true),
		"fatal enospc":  failStopped(enospcLine, "FAILSTOP io=enospc fatal: x", 1, true),
		"open eio":      failStopped(eioLine, "FAILSTOP io=eio open: open /data: input/output error", 1, true),
		"recovered eio": failStopped(eioLine, "FAILSTOP io=eio panic: write /data/000004.log: input/output error", 2, true),
		"pending errno": failStopped("disk: fsync ino=7 EIO (pending errseq)", stopEIO, 1, true),
	} {
		r := check(t, tr)
		wantOK(t, name, r)
		if r.Stats.FailStops != 1 {
			t.Fatalf("%s: failstops %d, want 1", name, r.Stats.FailStops)
		}
	}
}

// Each guard of the excuse, broken in turn: the exit stays a restart failure.
func TestFailStopNotExcused(t *testing.T) {
	for name, tr := range map[string][]byte{
		"no fault":   failStopped("", stopEIO, 1, true),
		"wrong kind": failStopped(enospcLine, stopEIO, 1, true),
		"exit 3":     failStopped(eioLine, stopEIO, 3, true),
		// The exit code is the one of the path that named the stop.
		"fatal, exit 2":     failStopped(eioLine, stopEIO, 2, true),
		"recovered, exit 1": failStopped(eioLine, "FAILSTOP io=eio panic: write /data/000004.log: input/output error", 1, true),
		// A runtime panic line carrying the errno text names no site.
		"panic eio":        failStopped(eioLine, "panic: write /data/000004.log: input/output error", 2, true),
		"nested panic":     failStopped(eioLine, "\tpanic: sync /data/x: input/output error", 2, true),
		"fatal error":      failStopped(enospcLine, "fatal error: no space left on device", 2, true),
		"panic, no errno":  failStopped(enospcLine, "panic: pebble: evicting in-use file 000017(sstable): runtime error: invalid memory address or nil pointer dereference", 2, true),
		"not a panic line": failStopped(eioLine, "PEBBLE ERROR sync: input/output error", 1, true),
		"unnamed fatal":    failStopped(eioLine, "PEBBLE fatal (not an injected disk error): MANIFEST", 1, true),
	} {
		wantClass(t, name, check(t, tr), "restart failure")
	}
	// The fault was in an earlier incarnation, not the one that exits.
	tr := started(0).raw("n0.0", eioLine).raw("n0.0", "exit 137")
	tr.say("n0.1", stopEIO).raw("n0.1", "exit 1")
	tr.say("n0.2", "SERVER up nosync false")
	wantClass(t, "fault in another incarnation", check(t, tr.dumped("n0.2", ids...).bytes()), "restart failure")
}

// The last incarnation fail-stopped and the dump never ran: inconclusive, not a
// violation; the kit's dump-failed and restart-failed acks are the warning.
func TestFailStopUnreadIsInconclusive(t *testing.T) {
	r := check(t, failStopped(eioLine, stopEIO, 1, false))
	if !r.OK() || !slices.ContainsFunc(r.Warnings, func(w string) bool { return strings.Contains(w, "fail-stopped") }) {
		t.Fatalf("want inconclusive, got %s %v %v", r.Summary(), r.Violations, r.Warnings)
	}
	// Not excused: an unnamed exit, so the dump-failed is a violation.
	wantClass(t, "unnamed", check(t, failStopped("", "PEBBLE fatal (not an injected disk error): x", 1, false)), "harness-incomplete")
	// A later incarnation came up (no exit line: up at the stop) but the dump
	// still failed: that is not explained by the fail-stop.
	r = check(t, failStopped(eioLine, stopEIO, 1, false, func(t *tb) { t.say("n0.1", "SERVER up nosync false") }))
	wantClass(t, "came back, dump failed", r, "harness-incomplete")
	wantClass(t, "came back, dump failed (kit)", r, "ack-without-effect")
	// Any other unmatched harness ack stays a violation in an unread run.
	tr := failStopped(eioLine, stopEIO, 1, false, func(t *tb) { t.ev("n0.0", "ack", "scope", "harness", "id", "batch-torn-c9") })
	wantClass(t, "other harness ack", check(t, tr), "ack-without-effect")
}

// Pebble's panic at a failed WAL rotation: the runtime prints the error as a
// bare pointer and dies of an unlock of an unlocked mutex, so only the stack
// names the site. Excused with an injected fault in the incarnation, not
// without one.
func TestRotateWALPanic(t *testing.T) {
	r := check(t, rotate(rotateCase{}))
	wantOK(t, "rotateWAL after EIO", r)
	if r.Stats.FailStops != 1 {
		t.Fatalf("failstops %d", r.Stats.FailStops)
	}
	r = check(t, rotate(rotateCase{fault: enospcRename, walErr: walErrENOSPC}))
	wantOK(t, "rotateWAL after ENOSPC", r)
	// Each tie of the excuse broken in turn (place, time, site, exit code).
	for name, c := range map[string]rotateCase{
		"no fault":            {fault: "-"},
		"no walerr":           {walErr: "-"},
		"walerr other kind":   {walErr: walErrENOSPC},
		"fault too early":     {gap: 2 * rotateWindow},
		"walerr before fault": {walErrFirst: true},
		"other site line":     {site: "db.go:2697"},
		"panic not called by rotateWAL (nil deref below it)": {frames: []string{
			"runtime.panicmem(...)", "\truntime/panic.go:262",
			"runtime.sigpanic()", "\truntime/signal_unix.go:925 +0x9",
			"github.com/cockroachdb/pebble/v2/record.(*LogWriter).Close(0xe94000)", "\tgithub.com/cockroachdb/pebble/v2@v2.1.7/record/log_writer.go:690 +0x12",
		}},
		"rotateWAL only in another goroutine": {otherGoroutine: true},
		"exit 1":                              {code: 1},
	} {
		wantClass(t, name, check(t, rotate(c)), "restart failure")
	}
}

const (
	eioRename    = "disk: EIO rename data/000018.log data/000024.log"
	enospcRename = "disk: ENOSPC rename data/000018.log data/000024.log"
	walErrEIO    = "PEBBLE walerr create /data/000024.log: rename /data/000018.log /data/000024.log: input/output error"
	walErrENOSPC = "PEBBLE walerr create /data/000024.log: rename /data/000018.log /data/000024.log: no space left on device"
)

// rotateCase is one variant of the recorded rotateWAL panic (testdata seed 15):
// zero values are that recording; "-" drops a line.
type rotateCase struct {
	fault, walErr  string
	gap            time.Duration // fault and walerr this much before the panic line
	walErrFirst    bool          // the walerr line before the fault line
	site           string        // the rotateWAL frame's file:line, default db.go:2835
	frames         []string      // frames between panic( and rotateWAL
	otherGoroutine bool          // the panicking goroutine is another one; rotateWAL in goroutine 7
	code           int           // exit code, default 2
}

func rotate(c rotateCase) []byte {
	c.fault = cmp.Or(c.fault, eioRename)
	c.walErr = cmp.Or(c.walErr, walErrEIO)
	c.site = cmp.Or(c.site, "db.go:2835")
	c.code = cmp.Or(c.code, 2)
	tr := started(0)
	lines := []string{}
	if c.fault != "-" {
		lines = append(lines, "R"+c.fault)
	}
	if c.walErr != "-" {
		lines = append(lines, c.walErr)
	}
	if c.walErrFirst {
		slices.Reverse(lines)
	}
	for _, l := range lines {
		if r, ok := strings.CutPrefix(l, "R"); ok {
			tr.raw("n0.0", r)
		} else {
			tr.say("n0.0", l)
		}
	}
	tr.t += c.gap
	stack := []string{
		"panic: (*withstack.withStack) 0xd8c828",
		"\tfatal error: sync: unlock of unlocked mutex",
		"",
	}
	rot := []string{
		"panic({0xaacdb8, 0xd8c828})", "\truntime/panic.go:859 +0x1c",
	}
	rot = append(rot, c.frames...)
	rot = append(rot,
		"github.com/cockroachdb/pebble/v2.(*DB).rotateWAL(0xe76508)", "\tgithub.com/cockroachdb/pebble/v2@v2.1.7/"+c.site+" +0x40",
		"github.com/cockroachdb/pebble/v2.(*DB).makeRoomForWrite(0xe76508, 0x0)", "\tgithub.com/cockroachdb/pebble/v2@v2.1.7/db.go:2697 +0x10")
	if c.otherGoroutine {
		stack[0] = "panic: pebble: inconsistent batch count: 2 vs 3"
		stack = append(stack, "goroutine 1 [running]:",
			"github.com/cockroachdb/pebble/v2.(*Batch).apply(0xe41450)", "\tgithub.com/cockroachdb/pebble/v2@v2.1.7/batch.go:1101 +0x20",
			"", "goroutine 7 [semacquire]:")
		stack = append(stack, rot...)
	} else {
		stack = append(stack, "goroutine 20 [running]:",
			"internal/sync.fatal({0x52bce, 0x1e})", "\truntime/panic.go:1205 +0x2",
			"sync.(*Mutex).Unlock(...)", "\tsync/mutex.go:65")
		stack = append(stack, rot...)
	}
	for _, l := range stack {
		tr.say("n0.0", l)
	}
	tr.raw("n0.0", fmt.Sprintf("exit %d", c.code))
	tr.say("n0.1", "SERVER up nosync false")
	return tr.dumped("n0.1", ids...).bytes()
}

// A panic inside pebble.Open after an injected fault is its own class; the same
// panic after Open returned, or with no injected fault, is a restart failure.
func TestOpenTeardownPanic(t *testing.T) {
	type c struct {
		begin, done, failStop bool
		fault, panic          string
		code                  int
	}
	mk := func(c c) []byte {
		tr := &tb{}
		if c.begin {
			tr.say("n0.0", "SERVER open begin")
		}
		if c.done {
			tr.say("n0.0", "SERVER open done")
		}
		if c.fault != "" {
			tr.raw("n0.0", c.fault)
		}
		if c.failStop {
			tr.say("n0.0", "FAILSTOP io=eio open: open /data: open /data/temporary.000011.dbtmp: input/output error")
		}
		tr.say("n0.0", cmp.Or(c.panic, "panic: runtime error: invalid memory address or nil pointer dereference [recovered]"))
		tr.say("n0.0", "\tpanic: pebble: evicting in-use file 000005(sstable): runtime error: invalid memory address or nil pointer dereference")
		tr.raw("n0.0", fmt.Sprintf("exit %d", cmp.Or(c.code, 2)))
		rest := started(1).dumped("n0.1", ids...).bytes()
		return append(tr.bytes(), shift(rest, tr.t)...)
	}
	const fault = "disk: EIO open data/temporary.000011.dbtmp"
	for name, tc := range map[string]c{
		"inside Open": {begin: true, fault: fault},
		// The open path named the stop (FAILSTOP ... open:) and a background
		// job panicked after Open returned (P3); with and without the begin
		// line, so the FAILSTOP alone decides.
		"after FAILSTOP open":                {begin: true, fault: fault, failStop: true},
		"after FAILSTOP open, no begin line": {fault: fault, failStop: true},
		// A teardown panic whose value carries the errno text (P2).
		"errno text": {begin: true, fault: fault, failStop: true, panic: "panic: open /data/temporary.000011.dbtmp: input/output error"},
	} {
		r := check(t, mk(tc))
		wantClass(t, name, r, "open-teardown-panic")
		if hasClass(r, "restart failure") || r.Stats.FailStops != 0 {
			t.Fatalf("%s: also a restart failure or excused: %s %v", name, r.Summary(), r.Violations)
		}
	}
	for name, tc := range map[string]c{
		"after Open returned":   {begin: true, done: true, fault: fault},
		"inside Open, no fault": {begin: true},
		// The open-teardown verdict with a code a runtime panic does not
		// exit with (P4): not excused either.
		"inside Open, exit 1":         {begin: true, fault: fault, code: 1},
		"after FAILSTOP open, exit 1": {fault: fault, failStop: true, code: 1},
	} {
		r := check(t, mk(tc))
		wantClass(t, name, r, "restart failure")
		if r.Stats.FailStops != 0 {
			t.Fatalf("%s: excused: %s", name, r.Summary())
		}
	}
}

// tornExit: who panics in pebble.Open's teardown after an injected fault and
// exits 2 (open-teardown-panic).
func (t *tb) tornExit(who string) *tb { return t.tornLines(who).raw(who, "exit 2") }

// tornLines: tornExit without its exit line.
func (t *tb) tornLines(who string) *tb {
	t.say(who, "SERVER open begin")
	t.raw(who, "disk: EIO open data/temporary.000011.dbtmp")
	t.say(who, "panic: runtime error: invalid memory address or nil pointer dereference [recovered]")
	return t.say(who, "\tpanic: pebble: evicting in-use file 000005(sstable): runtime error: invalid memory address or nil pointer dereference")
}

// stopExit: who fail-stops on an injected fsync EIO (excused) and exits 1.
func (t *tb) stopExit(who string) *tb { return t.stopLines(who).raw(who, "exit 1") }

// stopLines: stopExit without its exit line.
func (t *tb) stopLines(who string) *tb {
	t.raw(who, eioLine).say(who, stopEIO)
	return t.ev(who, "ack", "scope", "harness", "id", "restart-failed-eio")
}

// Named cells of the last incarnation's ending (serverExits' last.end: the
// last server incarnation died in Open's teardown / fail-stopped; the dump
// never ran). The run ends with the client giving up on the dump unless the
// cell says it ran. TestLastEndingPermutations covers every sequence of up to
// 3 endings against a reference model; these are the cells the PR body's
// state matrix names, and the mutants they fail are listed there.
//
//	cell                                          expected
//	A torn last, nothing after                    teardown violation + teardown warning
//	B torn, then a later incarnation dumped       teardown violation, no warning
//	C torn, then a later one spawned, still up    harness-incomplete
//	D torn, then a later one spawned and killed   harness-incomplete
//	E torn, then a later one fail-stopped         violation + fail-stopped warning
//	F fail-stopped, then a later one torn         violation + teardown warning
//	G torn incarnation killed (exit 137), no dump harness-incomplete, no teardown violation
//
// Close does not apply: the harness has one exit line per incarnation, and a
// power loss or a kill is the exit 137 of D and G; a restart is the spawn of
// C; a partition leaves the server up (C); a fork does not exist in the
// pebble guest (one process per node).
func TestLastTornMatrix(t *testing.T) {
	const tornWarn, stopWarn = "died in pebble.Open's teardown", "fail-stopped on an injected disk error"
	up := func(tr *tb, who string) *tb { return tr.say(who, "SERVER up nosync false") }
	killed := strings.NewReplacer("n0.0  exit 2", "n0.0  exit 137", "n0.0  | panic", "n0.0  | note", "n0.0  | \tpanic", "n0.0  | \tnote")
	for _, tc := range []struct {
		name     string
		tr       []byte
		classes  []string // each must be among the violations
		not      []string // none may be
		warn     string   // the one warning's text, "" = no warning
		failStop int
	}{
		{"A torn last", started(0).tornExit("n0.0").dumpFailed().bytes(),
			[]string{"open-teardown-panic"}, []string{"harness-incomplete", "restart failure"}, tornWarn, 0},
		{"B torn, later incarnation dumped", up(started(0).tornExit("n0.0"), "n0.1").dumped("n0.1", ids...).bytes(),
			[]string{"open-teardown-panic"}, []string{"harness-incomplete", "restart failure"}, "", 0},
		{"C torn, later incarnation up, no dump", up(started(0).tornExit("n0.0"), "n0.1").dumpFailed().bytes(),
			[]string{"open-teardown-panic", "harness-incomplete"}, []string{"restart failure"}, "", 0},
		{"D torn, later incarnation killed, no dump", up(started(0).tornExit("n0.0"), "n0.1").raw("n0.1", "exit 137").dumpFailed().bytes(),
			[]string{"open-teardown-panic", "harness-incomplete"}, []string{"restart failure"}, "", 0},
		{"E torn, later incarnation fail-stopped", up(started(0).tornExit("n0.0"), "n0.1").stopExit("n0.1").dumpFailed().bytes(),
			[]string{"open-teardown-panic"}, []string{"harness-incomplete", "restart failure"}, stopWarn, 1},
		{"F fail-stopped, later incarnation torn", up(started(0).stopExit("n0.0"), "n0.1").tornExit("n0.1").dumpFailed().bytes(),
			[]string{"open-teardown-panic"}, []string{"harness-incomplete", "restart failure"}, tornWarn, 1},
		// The panic lines are gone and the exit is a kill: no teardown class.
		{"G teardown panic killed", []byte(killed.Replace(string(started(0).tornExit("n0.0").dumpFailed().bytes()))),
			[]string{"harness-incomplete"}, []string{"open-teardown-panic", "restart failure"}, "", 0},
	} {
		r := check(t, tc.tr)
		for _, c := range tc.classes {
			if !hasClass(r, c) {
				t.Errorf("%s: want class %q: %s %v", tc.name, c, r.Summary(), r.Violations)
			}
		}
		for _, c := range tc.not {
			if hasClass(r, c) {
				t.Errorf("%s: unwanted class %q: %s %v", tc.name, c, r.Summary(), r.Violations)
			}
		}
		w := strings.Join(r.Warnings, "\n")
		switch {
		case tc.warn == "" && len(r.Warnings) != 0:
			t.Errorf("%s: unwanted warning: %v", tc.name, r.Warnings)
		case tc.warn != "" && (len(r.Warnings) != 1 || !strings.Contains(w, tc.warn)):
			t.Errorf("%s: want one warning containing %q, got %v", tc.name, tc.warn, r.Warnings)
		}
		if r.Stats.FailStops != tc.failStop {
			t.Errorf("%s: want %d fail-stops, got %d", tc.name, tc.failStop, r.Stats.FailStops)
		}
	}
}

// shift moves every line's time d later.
func shift(trace []byte, d time.Duration) []byte {
	var out strings.Builder
	for _, l := range strings.Split(strings.TrimRight(string(trace), "\n"), "\n") {
		ts, rest, _ := strings.Cut(l, " ")
		var s, ns int64
		fmt.Sscanf(ts, "%d.%d", &s, &ns)
		at := time.Duration(s)*time.Second + time.Duration(ns) + d
		fmt.Fprintf(&out, "%d.%09d %s\n", int64(at/time.Second), int64(at%time.Second), rest)
	}
	return []byte(out.String())
}

func TestFaultKindAndFsyncWithPath(t *testing.T) {
	cases := []struct {
		rest string // host trace text
		want string // expected faultKind
	}{
		{"disk: EIO fsync ino=4", "eio"},
		{"disk: EIO fsync ino=4 path=data/ENOSPC.log", "eio"},
		{"disk: ENOSPC write ino=5 off=0 len=9 path=data/EIO.sst", "enospc"},
		{"disk: fsync ino=7 LOST path=data/EIO.sst", ""},
		{"disk: EROFS write ino=5 off=0 len=9 path=data/ENOSPC", ""},
		{"disk: fsync ino=4 EIO (pending errseq)", "eio"},
		{"disk: fsync ino=4 EIO (pending errseq) path=data/ENOSPC.log", "eio"},
		{`disk: EIO write ino=5 off=0 len=8 landed=0 path="tmp/a fsync b"`, "eio"},
	}
	for _, tc := range cases {
		if got := faultKind(tc.rest); got != tc.want {
			t.Errorf("faultKind(%q) = %q, want %q", tc.rest, got, tc.want)
		}
	}
}
