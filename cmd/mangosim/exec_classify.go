package main

// Classification of one (test, seed) run of a go test binary under the host
// (mangosim exec, spec 14 section 2.5), and the roll-up over seeds.

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shard"
)

// Per-(test, seed) classes.
const (
	clsPass         = "pass"
	clsFail         = "fail"
	clsTimeout      = "timeout"
	clsWatchdog     = "watchdog"
	clsInconclusive = "inconclusive"
	clsUnsupported  = "unsupported"
	// clsInternal is a failure of mangosim itself, not of the test: a Go panic in
	// a host import, a failed InstantiateModule, a host.Run error. It says
	// nothing about the test, and no MANGOSIM_*_OK excuses it (exit 2).
	clsInternal  = "internal"
	clsFaultFail = "fault-fail" // fails under faults, passes with faults off at the same seed
	// tagFaultSurfaced marks a fault-fail that is only the test's own
	// error check reporting an injected error (faultSurfaced).
	tagFaultSurfaced = "fault-surfaced"
)

// Per-test roll-ups over seeds.
const (
	// rollStablePass: every seed passed (verdict PASS, exit 0). A test that
	// fails the same way on every seed is rollStableFail, never this.
	rollStablePass    = "stable-pass"
	rollStableFail    = "stable-fail"
	rollFlaky         = "flaky"
	rollFaultFail     = "fault-fail" // fails only under faults, on seeds whose faults-off baseline passes
	rollTimeout       = "timeout"
	rollWatchdog      = "watchdog" // every seed of it was stopped by the D4 watchdog, not by MANGOSIM_TIMEOUT
	rollInconclusive  = "inconclusive"
	rollUnsupported   = "unsupported"
	rollInternal      = "internal"
	execVerdictMarker = "\x16" // -test.v=test2json frames verdict lines with ^V
	execErrorMarker   = "\x0f" // -test.v=test2json starts a t.Error, t.Errorf, t.Fatal or t.Fatalf line with ^O (testing's markErrBegin)
	execEscapeMarker  = '\x1b' // -test.v=test2json escapes a marker byte of the test's own output with ^[ (testing's markEscape)
)

// execClasses is the registry of every per-(test, seed) class (A3): a class
// that is missing here reaches no roll-up, exit code, shown-seed pick or
// replay verdict except through the fail-closed default, so TestClassesExhaustive
// runs one record per entry through each of those and fails on the default or
// an empty reason. New classes join here and in the same switches.
var execClasses = []string{clsPass, clsFail, clsFaultFail, clsTimeout, clsWatchdog, clsInconclusive, clsUnsupported, clsInternal}

// unsupportedImports maps an import path prefix found in the test binary to
// the unsupported reason of the whole package (spec 14 section 4: keep the
// list in one file). The wasm keeps every package path in its function
// names, so a byte search finds the import.
var unsupportedImports = []struct {
	marker string // import path prefix byte-searched for in the test binary's wasm
	reason string // the cause word ("docker"), the head of packageUnsupported's "<reason>: imports <marker>"
}{
	{"github.com/docker/docker/client.", "docker"},
	{"github.com/testcontainers/testcontainers-go.", "docker"},
	{"github.com/ory/dockertest", "docker"},
}

// packageUnsupported returns the reason the whole test binary cannot run,
// or "".
func packageUnsupported(wasm []byte) string {
	for _, u := range unsupportedImports {
		if bytes.Contains(wasm, []byte(u.marker)) {
			return u.reason + ": imports " + strings.TrimSuffix(u.marker, ".")
		}
	}
	return ""
}

// Run-time unsupported (spec 14 section 2.5) is decided structurally, never
// from text: mangosim exec runs the guest with host.Config.StrictUnsupported,
// so the first unimplemented WASI call ends the guest and the host records
// it in host.Result.Unsupported, which nothing the guest prints or traces
// can set. A run that goes on past an ENOSYS (the guest fell back) and then
// fails in any way is a fail. A failure message that mentions "lookup x: "
// or "dial tcp h:p: " is a failure too. os/exec, and (in a binary built
// without the stdlib net overlay) the in-guest fake network, fail inside the
// guest without calling the host, so until the host can observe them they
// classify as fail, never unsupported. With the overlay a dial outside the
// simulation reaches the host, which ends the guest as unsupported ("net: dial <addr>").
// The syscall set's stubs (syscall.Statfs, syscall.UnixRights; in the
// default -std) reach the host too, through one import per name, so they
// classify unsupported ("syscall: statfs"), not fail
// (testdata/exec/syscallstub).

// testLogLine matches the "file_test.go:12: msg" lines t.Log, t.Error and
// t.Fatal print (streamed under -v). The text cannot tell t.Error from
// t.Log, so before an unsupported call it counts as a recorded failure.
var testLogLine = regexp.MustCompile(`^\s*[\w./-]+\.go:\d+: `)

// outcome is the parsed result of one run.
type outcome struct {
	Class, Reason string    // Class: one of execClasses; Reason: why, "" for pass and for a plain --- FAIL
	Out           guestOut  // guest stdout+stderr lines as written; a sink chooses plain() or framed()
	Exit          int       // -1 when the guest did not exit
	Fault         bool      // a fault was injected before the verdict
	Skipped       bool      // the test called t.Skip (Class is inconclusive); false for every other outcome
	Errs          errBlocks // the run's t.Error and t.Fatal blocks (readErrBlocks), for faultSurfaced; the zero value tags nothing
	// Verdict is scanVerdict's verdict over the same output ("PASS",
	// "FAIL", "SKIP"; "" = none): a run that reached one already has its own
	// ending, which no resource bound rewrites (spinStallBound). "" for a run
	// the host stopped (no output reaches classify).
	Verdict string
	// FailedEarly is scanVerdict's failed-early flag over the same output:
	// the test logged a failure before its end, which no resource bound
	// rewrites either (spinStallBound). false for a run the host stopped.
	FailedEarly bool
	// virtTimeout is whether a clsTimeout is a virtual-time timeout (the two
	// classify cases: the -test.timeout panic, and MANGOSIM_VIRTUAL_LIMIT
	// reached with the test still running); false for a wall timeout and
	// every other class.
	virtTimeout bool
}

// errBlocks is the t.Error and t.Fatal blocks of one run's output and the
// rule that read them (faultSurfaced).
type errBlocks struct {
	rule  errRule      // how the blocks were read; the zero value (ruleUnread) tags nothing
	iters [][][]string // under ruleMarks, the blocks of each iteration (iterFrames.done), each block's lines, marks removed, in print order; nil = none; an iteration with no block failed without one, or was cut
}

// errRule is how faultSurfaced finds a run's error blocks.
type errRule int

const (
	// ruleUnread: not read, or the marks do not pair (readErrBlocks). Nothing is tagged.
	ruleUnread errRule = iota
	// ruleMarks: the guest's testing marks every t.Error and t.Fatal line
	// (errMarks), and errBlocks.iters holds the marked spans.
	ruleMarks
	// rulePlain: it does not (a Go 1.25 or 1.26 guest, run with
	// -test.v=true), and errorBlocks reads the plain lines by their shape.
	rulePlain
)

// readErrBlocks reads the error blocks of a run's output as written. A guest
// whose testing marks errors (marks) starts every t.Error, t.Errorf, t.Fatal
// and t.Fatalf message with ^O and ends it with ^N (go1.27.3 testing.go
// writeLine), the same marks errLine reads, so a block is exactly a ^O..^N
// span, and no guest output or t.Log line is one, whatever its shape. The
// spans are read over the whole run and split into iterations at the test's
// own --- FAIL frames (iterFrames): mangosim runs one test per process, so the
// only testing output after such a frame is the next -test.count
// iteration's, and an iteration the run ended inside (no verdict frame of
// its own) counts as a failed one with no block. A guest without marks
// gets rulePlain. Whatever cannot be read as testing writes it is
// ruleUnread, which tags nothing: an ESC that may hide a mark (escHidesMark),
// a ^O or a frame inside an open span, a ^N with no span open, a ^O not
// followed by testing's four-space indent, a span line without the eight
// spaces testing puts before a message's further lines (guest output
// printed into the middle of a message), and a span still open at the end.
// A ^O or ^N before the first frame is the guest's own byte (testing frames
// before a test's first line) and is no mark.
func readErrBlocks(marks errMarks, test string, raw []string) errBlocks {
	if !marks {
		return errBlocks{rule: rulePlain}
	}
	var iters [][][]string // the iterations an own --- FAIL frame closed
	var blocks [][]string  // the current iteration's blocks
	var cur []string       // the open span's lines; nil = no span open
	framed := false
	w := iterFrames{test: test}
	for _, l := range raw {
		if escHidesMark(l) || cur != nil && !strings.HasPrefix(l, "        ") {
			return errBlocks{}
		}
		from := 0 // where the open span's text starts in l
		for i := 0; i < len(l); i++ {
			switch l[i] {
			case execEscapeMarker:
				i++ // the next byte is escaped
			case execVerdictMarker[0]:
				if cur != nil {
					return errBlocks{}
				}
				framed = true
				if w.frame(l[i+1:]) {
					iters, blocks = append(iters, blocks), nil // an iteration's own verdict; with -test.count > 1 the next follows
				}
			case execErrorMarker[0]:
				if !framed {
					continue
				}
				if cur != nil || !strings.HasPrefix(l[i+1:], "    ") {
					return errBlocks{}
				}
				cur, from = []string{}, i+1
			case errEndMarker[0]:
				if !framed {
					continue
				}
				if cur == nil {
					return errBlocks{}
				}
				blocks = append(blocks, append(cur, l[from:i]))
				cur = nil
			}
		}
		if cur != nil {
			cur = append(cur, l[from:])
		}
	}
	if cur != nil {
		return errBlocks{}
	}
	return errBlocks{rule: ruleMarks, iters: w.done(iters, blocks)}
}

// iterFrames follows a run's own iterations through testing's frames
// (readErrBlocks: each ^V frame's text; plainIters: each plain line). An own
// "=== RUN   " line opens one (testing prints it as the test starts; guest
// text printed without a newline may come before it), and the test's own
// "--- PASS: ", "--- SKIP: " or "--- FAIL: " verdict, unindented, closes it.
// Own is the test mangosim runs, or under MANGOSIM_WHOLE (test "") every
// top-level test; a subtest's frames are never own. An iteration the run
// ended inside (log.Fatal, os.Exit, a kill: no verdict of its own), and one
// whose test's === RUN came again before its verdict, is cut.
type iterFrames struct {
	test string          // the test mangosim runs; "" = the whole binary
	open map[string]bool // the own tests whose === RUN has no verdict yet
	cut  bool            // an own === RUN came again before its verdict
}

// own reports whether name is one of the run's own tests (iterFrames).
func (w *iterFrames) own(name string) bool {
	if w.test == "" {
		return !strings.Contains(name, "/")
	}
	return name == w.test
}

// frame reads one frame's text f and reports whether it is an own
// --- FAIL verdict, which ends a failed iteration.
func (w *iterFrames) frame(f string) bool {
	if i := strings.LastIndex(f, "=== RUN   "); i >= 0 {
		if name := f[i+len("=== RUN   "):]; w.own(name) {
			w.cut = w.cut || w.open[name]
			if w.open == nil {
				w.open = map[string]bool{}
			}
			w.open[name] = true
		}
		return false
	}
	for _, v := range []string{"--- PASS: ", "--- SKIP: ", "--- FAIL: "} {
		if rest, ok := strings.CutPrefix(f, v); ok {
			name, _, timed := strings.Cut(rest, " ")
			if !timed || !w.own(name) {
				return false
			}
			delete(w.open, name)
			return v == "--- FAIL: "
		}
	}
	return false
}

// done is a run's iterations: iters, each closed by an own --- FAIL frame
// and kept even with no block (a failure that printed none, which tags
// nothing), then tail, the blocks after the last such frame (an iteration
// that passed), kept when it has any, and then, when an iteration was cut,
// one with no block: the run ended inside a failed iteration (log.Fatal,
// os.Exit), so whatever its earlier blocks named, faultSurfaced tags
// nothing.
func (w *iterFrames) done(iters [][][]string, tail [][]string) [][][]string {
	if len(tail) > 0 {
		iters = append(iters, tail)
	}
	if w.cut || len(w.open) > 0 {
		iters = append(iters, nil)
	}
	return iters
}

// guestOut is a guest's stdout+stderr lines as written: test2json-framed
// (^V frames, ^O/^N error marks, ^[ escapes) when the run passed
// -test.v=test2json (execArgs), plain -test.v=true lines otherwise. It is a
// struct, not a named []string, so that no []string sink (a print, the
// report's Output, a failure key) can take the framed lines by accident: a
// named slice type is assignable to []string. Classification in this file
// reads asWritten(); every other reader chooses plain() or framed(), and
// internal/codecheck's TestGuestOutSinks pins that framed() has one caller,
// the go test -json print in exec_report.go.
//
// The lines sit behind a func, so that no fmt print can reach them by
// reflection: fmt prints a func value as an address for every verb, at every
// depth, its bad-verb path included (fmt/print.go printValue: case
// reflect.Chan, reflect.Func, reflect.UnsafePointer: p.fmtPointer), and the
// lines the func returns are a captured variable, which reflection cannot
// see. So a guestOut in an unexported struct field, a slice or a map of them,
// %p, and %s or %q on a holder (a bad verb, which fmt re-prints with %v at
// the top level, where a pointer to a slice would print its elements) all
// print an address, never the marker bytes (TestGuestOutNoMarkerBytes). The
// zero value is usable: a nil func is no lines. Build one with newGuestOut.
type guestOut struct {
	get func() []string // the lines as written, framed or not; nil is no lines
}

// newGuestOut is a guestOut of lines, kept as written.
func newGuestOut(lines []string) guestOut { return guestOut{func() []string { return lines }} }

// asWritten is the lines as written, framed or not. Only this file reads
// them (classification); a sink uses plain() or framed().
func (g guestOut) asWritten() []string {
	if g.get == nil {
		return nil
	}
	return g.get()
}

// plain is the lines plain go test -v prints: plainOut re-lays a framed
// stream (a ^V outside an escape pair on any line, at any column), and an
// unframed one (-test.v=true: a guest without error marks, a 0.1.x trace's
// replay) comes back unchanged, but for any ^V, ^O or ^N, which go
// (plainStrip: no marker byte testing wrote reaches a plain sink).
func (g guestOut) plain() []string { return plainOut(g.asWritten()) }

// framed is the lines as written, for go test -json, whose test2json reads
// the frames (exec_report.go's print sink when execPlan.json).
func (g guestOut) framed() []string { return g.asWritten() }

// Format makes every top-level fmt print of a guestOut (or a *guestOut) the
// plain lines, whatever the verb (%v, %+v, %#v, %s, %q, width, precision and
// flags). fmt calls it only on a value it can interface, and not for %p;
// every other print reaches the func in get, which fmt shows as an
// address. The framed lines come out only through framed().
func (g guestOut) Format(f fmt.State, verb rune) {
	spec := "%"
	for _, c := range "+-# 0" {
		if f.Flag(int(c)) {
			spec += string(c)
		}
	}
	if w, ok := f.Width(); ok {
		spec += strconv.Itoa(w)
	}
	if p, ok := f.Precision(); ok {
		spec += "." + strconv.Itoa(p)
	}
	fmt.Fprintf(f, spec+string(verb), g.plain())
}

// guestLines extracts node n0.0's output lines (as written, in a guestOut:
// no caller gets them as a bare []string), its exit code (-1 if none),
// whether the virtual stop hit, whether any disk fault was traced before
// the first FAIL, and the host error line if any.
func guestLines(trace []byte) (g guestOut, exit int, stopped, faultBeforeFail bool, hostErr string) {
	exit = -1
	var out []string
	failed := false
	for _, ln := range strings.Split(string(trace), "\n") {
		// "<sec>.<ns> <who> <text>"
		_, rest, ok := strings.Cut(ln, " ")
		if !ok {
			continue
		}
		who, text, _ := strings.Cut(strings.TrimLeft(rest, " "), " ")
		text = strings.TrimLeft(text, " ")
		if strings.Contains(who, "/p") {
			// A child guest ("n0.0/p4", host/proc.go): its exit and
			// error lines say nothing about the test binary's, and its
			// output is not the test's verdict (a helper process prints
			// PASS too).
			continue
		}
		switch {
		case who == "sim" && text == "stop":
			stopped = true
		case strings.HasPrefix(text, "| "), text == "|":
			l := strings.TrimPrefix(strings.TrimPrefix(text, "|"), " ")
			out = append(out, l)
			if strings.Contains(l, "--- FAIL") || strings.HasPrefix(l, "panic: ") {
				failed = true
			}
		case isDiskFaultText(text),
			who == "net" && (strings.HasPrefix(text, "drop seg ") || strings.Contains(text, " LOST ") || strings.HasSuffix(text, " RESET fault")):
			if !failed {
				faultBeforeFail = true
			}
		case strings.HasPrefix(text, "exit ") && !stopped:
			// After "sim stop" the exit line (137) is the host's own kill at
			// the end of the run (host/sim.go hostKill), not the guest's
			// exit: the guest did not exit, it reached the virtual limit.
			exit, _ = strconv.Atoi(strings.TrimPrefix(text, "exit "))
		case strings.HasPrefix(text, "error "):
			hostErr = strings.TrimPrefix(text, "error ")
		}
	}
	return newGuestOut(out), exit, stopped, faultBeforeFail, hostErr
}

// isDiskFaultText reports whether a host trace text is an injected disk
// error: disk.IsFaultTrace, the one allowlist of the disk fault trace
// formats host/fs.go writes (disk.FaultTraceFormats), shared with
// checker/store.go and shard/faults.go. An unknown "disk:" line is not a
// fault.
func isDiskFaultText(text string) bool { return disk.IsFaultTrace(text) }

// watchdogStarvedNote is the suffix host.Run's stopped-run error carries when
// the watchdog was armed and its sampler last saw the step in flight starved
// (host/watchdog.go stopWatchdog): the run's own report of why an armed
// watchdog did not trip. classify surfaces it in the timeout reason so a
// starved box is told apart from a watchdog that was never armed.
const watchdogStarvedNote = " (step starved: thread cpu/wall="

// udpNomatchNote is the note classify appends to a timeout reason when the
// run's guests sent UDP datagrams to addresses no socket held
// (host.Result.UdpNomatch, host/udpnomatch.go): the net set's fake network
// refused or silently dropped them where Linux's ICMP port unreachable would
// fail a later call, so a stall whose sends went nowhere names its cause (the
// net-gaps plan, PR B). It belongs to a timeout only: a pass and a fail keep
// today's reasons.
func udpNomatchNote(n int, last string) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("; %d UDP datagrams to addresses with no socket (last %s)", n, last)
}

// classify maps one run of test (or of the whole binary, test == "") to its
// class. marks is guestErrMarks of the test binary; runErr is host.Run's
// error; watchdog is the armed MANGOSIM_WATCHDOG ("0s" = off).
func classify(marks errMarks, test string, r *host.Result, runErr error, timeout, watchdog string) outcome {
	if runErr != nil {
		return runErrOutcome(runErr, timeout, watchdog)
	}
	g, exit, stopped, fault, hostErr := guestLines(r.Trace)
	out := g.asWritten()
	o := outcome{Out: g, Exit: exit, Fault: fault, Errs: readErrBlocks(marks, test, out)}
	verdict, skipMsg, panicLine, failedEarly := scanVerdict(marks, test, out)
	o.Verdict, o.FailedEarly = verdict, failedEarly
	switch {
	case goTimeoutPanic(out):
		o.Class, o.Reason = clsTimeout, "-test.timeout fired in virtual time"+udpNomatchNote(r.UdpNomatch, r.UdpNomatchLast)
		o.virtTimeout = true
		return o
	case exit < 0 && stopped && verdict != "FAIL":
		// exec-runner.md: a timeout is the limit reached with the test still
		// running. A test that already printed --- FAIL has finished: its
		// verdict stands (below), even if the binary then outlives the limit.
		o.Class, o.Reason = clsTimeout, fmt.Sprintf("virtual time reached MANGOSIM_VIRTUAL_LIMIT (%v) with the test still running", r.VirtEnd)+udpNomatchNote(r.UdpNomatch, r.UdpNomatchLast)
		o.virtTimeout = true
		return o
	case exit < 0 && !(stopped && verdict == "FAIL"):
		o.Class, o.Reason = clsInconclusive, "the guest neither exited nor reached the virtual limit"
		return o
	}
	// Spec 2.5: "--- FAIL or a panic with exit 1 or 2" is fail. Any nonzero
	// exit is a fail unless the host ended the guest before a --- FAIL, out
	// of band: on an unimplemented call (r.Unsupported) or at the memory cap
	// (r.MemCapHit). A real assertion failure is never unsupported or capped,
	// and a panic after --- PASS is inconclusive only if the cap caused it.
	switch {
	case verdict == "FAIL":
		o.Class = clsFail
		switch {
		case fault:
			o.Reason = "fault: a fault was injected before the failure"
		case r.Unsupported != nil:
			o.Reason = "--- FAIL, then the host ended the guest on unsupported " + r.Unsupported.Call
		}
		return o
	case len(r.MemCapHit) > 0 && failedEarly && (hostErr == "" || guestTrap(hostErr)):
		// The test called t.Error or t.Fatal before the cap ended it (or,
		// where the output cannot tell t.Error from t.Log, may have:
		// scanVerdict): it had already failed, so the cap hides nothing
		// (memCapReason).
		o.Class, o.Reason = clsFail, "a failure (t.Error or t.Fatal output, a subtest's --- FAIL, or any test log line where the output cannot tell t.Error from t.Log: a guest built by Go older than 1.27, a trace recorded with -test.v=true, or an escape byte before a testing mark), then "+memCapReason(r.MemCapHit)
		return o
	case len(r.MemCapHit) > 0 && (hostErr == "" || guestTrap(hostErr)): // a host bound, not the test, ended it (memCapReason)
		o.Class, o.Reason = clsInconclusive, memCapReason(r.MemCapHit)
		return o
	case hostErr != "" && guestTrap(hostErr):
		// The host ended the test binary on a wasm trap (natively a SIGSEGV,
		// SIGBUS or a fatal runtime error): the binary crashed, as a failing
		// test does natively, so it is a fail, never inconclusive (which
		// MANGOSIM_INCONCLUSIVE_OK excuses). A genuine unsupported call never
		// gets here: the host ends the guest with an exit (UnsupportedExit,
		// host/fs.go nosys) and r.Unsupported, and traces no error line.
		o.Class = clsFail
		o.Reason = fmt.Sprintf(trapReason+"(exit %d): host: %s", exit, hostErr)
		if fault {
			o.Reason = "fault: a fault was injected before the failure; " + o.Reason
		}
		return o
	case hostErr != "":
		// Any other host error is mangosim's own fault, not the test's: a Go
		// panic in a host import (wazero's "(recovered by wazero)") or a
		// failed InstantiateModule (an import the host lacks). It says
		// nothing about the test, so it is an internal error (exit 2, which
		// no MANGOSIM_*_OK excuses).
		o.Class, o.Reason = clsInternal, "host: "+hostErr
		return o
	case r.Unsupported != nil && failureOutput(out) != "":
		// The guest reported a failure (t.Error/t.Fatal output) before the
		// host ended it, so natively the test fails: it is not unsupported.
		o.Class = clsFail
		o.Reason = fmt.Sprintf("failure output before the host ended the guest on unsupported %s: %s", r.Unsupported.Call, failureOutput(out))
		return o
	case r.Unsupported != nil:
		// A dial the node owns never reaches the host: ipNode (host/udp.go)
		// maps 127/8 and 10.0.0.(id+1) to a node, so a "net: dial" call named
		// a literal address outside the simulation, and the reason says so
		// (the net-gaps plan, gap 1).
		reason := r.Unsupported.Call + " is not implemented (the host ended the guest)"
		if strings.HasPrefix(r.Unsupported.Call, "net: dial ") {
			reason += ": outside the simulation; the node owns 127/8 and 10.0.0.1"
		}
		o.Class, o.Reason = clsUnsupported, reason
		return o
	case exit != 0:
		o.Class = clsFail
		switch {
		case fault:
			o.Reason = "fault: a fault was injected before the failure"
		case verdict == "PASS" && panicLine != "":
			o.Reason = fmt.Sprintf("exit %d after --- PASS: %s", exit, panicLine)
		case verdict != "":
			o.Reason = fmt.Sprintf("exit %d after --- %s", exit, verdict)
		case panicLine != "":
			o.Reason = fmt.Sprintf("exit %d without a verdict for the test: %s", exit, panicLine)
		default:
			o.Reason = fmt.Sprintf("exit %d without a verdict for the test", exit)
		}
		return o
	}
	switch verdict {
	case "PASS":
		o.Class = clsPass
		return o
	case "SKIP":
		if skipMsg == "" {
			skipMsg = "(no message)"
		}
		o.Class, o.Reason, o.Skipped = clsInconclusive, "t.Skip: "+skipMsg, true
		return o
	}
	o.Class, o.Reason = clsInconclusive, "exit 0 without a verdict for the test"
	return o
}

// runErrOutcome is the outcome of a run host.Run ended with an error: the
// watchdog, the wall timeout, or mangosim's own failure. The guest's output
// says nothing then.
func runErrOutcome(runErr error, timeout, watchdog string) outcome {
	var wd *host.WatchdogError
	if errors.As(runErr, &wd) {
		// The watchdog stopped the run before MANGOSIM_TIMEOUT could: one
		// scheduler step held the CPU without yielding. This branch is
		// above ErrStopped (host.Run wraps the WatchdogError together
		// with it), or every watchdog seed would be a timeout. The reason
		// names the remedy (raise the knob, or turn it off) because a
		// correct test that computes longer than the window without
		// yielding is stopped here too; it carries no measured quantity
		// (node, virtual time, step, cpu/wall): those vary per run and
		// the report is golden; the detail line and the trace tail go
		// into Out instead, which the report prints for the seed it
		// shows.
		o := outcome{Class: clsWatchdog, Reason: "a busy loop, or one step that computes longer than MANGOSIM_WATCHDOG=" + watchdog + " without yielding; raise it, or unset it to turn the watchdog off; the run was stopped before MANGOSIM_TIMEOUT (" + timeout + ")", Exit: -1}
		o.Out = newGuestOut(watchdogOut(wd))
		return o
	}
	if errors.Is(runErr, host.ErrStopped) {
		return outcome{Class: clsTimeout, Reason: wallTimeoutReason(runErr, timeout, watchdog), Exit: -1}
	}
	return outcome{Class: clsInternal, Reason: "host: " + runErr.Error(), Exit: -1}
}

// wallTimeoutReason is the reason of a run host.Run stopped at the wall
// timeout. When the host's spin report (host.StoppedError's Spin* fields,
// host/spinwatch.go) measured a full window of steps that barely advanced
// the clock (VirtFlat), it replaces "the guest did not finish" with the
// measured facts - the window's virtual advance (or none) over its step
// count and wall span - and names both hypotheses, a spin-wait or work that
// never waits on a timer: the host sees nodes' steps, not guest goroutines
// or channels, so it cannot tell the two apart and claims neither. The most
// steps' node is named as a node ("n0.0"); the guest's function is never
// named, because a stopped wasm guest exposes no stack. The class and exit
// code are the same either way, and a run with no measured window keeps
// today's text. The reason also says when an armed watchdog saw the step
// starved (its thread had under half the window's wall as CPU: the box is
// oversubscribed) and so did not trip: without that note a timeout says
// nothing about whether the watchdog was armed.
func wallTimeoutReason(runErr error, timeout, watchdog string) string {
	reason := "wall timeout " + timeout + " (MANGOSIM_TIMEOUT): the guest did not finish"
	var st *host.StoppedError
	if errors.As(runErr, &st) && st.VirtFlat {
		advanced := "did not advance"
		if st.SpinVirt > 0 {
			advanced = "advanced " + st.SpinVirt.String()
		}
		reason = "wall timeout " + timeout + " (MANGOSIM_TIMEOUT): " +
			fmt.Sprintf("virtual time %s over the last %d steps (%v of wall): a spin-wait, or work that never waits on a timer; the most-run node was %s",
				advanced, st.SpinSteps, st.SpinWall.Round(time.Microsecond), st.SpinNode)
	}
	if st != nil {
		// A wall timeout is a timeout verdict too: its reason carries the
		// same no-socket note (StoppedError.UdpNomatch, where no Result is
		// built), before the box caveat.
		reason += udpNomatchNote(st.UdpNomatch, st.UdpNomatchLast)
	}
	if strings.Contains(runErr.Error(), watchdogStarvedNote) {
		reason += "; MANGOSIM_WATCHDOG=" + watchdog + " was armed and saw the step starved, so it did not trip"
	}
	return reason
}

// scanVerdict reads test's verdict (test == "": the binary's PASS or FAIL),
// the t.Skip message, the first panic line, and failedEarly: whether the
// output shows a failure before the run ended (a ^O t.Error or t.Fatal
// line, or a --- FAIL of test or of a subtest), which denies the memory
// cap's excuse (memCapReason).
//
// Markers and that --- FAIL are matched anywhere in a line, not only at its
// start: the host splits guest stdout per newline (node.writeOut), so output
// printed without a newline (fmt.Print(".")) joins the line testing writes
// next. In -test.v=test2json mode testing escapes a marker byte of the
// test's own output with ^[ (testing's escapeMarkers), so only an unescaped
// marker is testing's. Only that mode marks a t.Error line, and only it
// escapes: plain go test and -v print the test's own ^O raw (a t.Log of
// one), so a ^O counts only once a ^V frame showed the mode (testing frames
// "=== RUN" with ^V before the test's first output line). With no ^V frame
// (plain mode) a t.Error line looks like a t.Log line, so any test log line
// (failureOutput) counts as a failure: fail closed, as if there were no cap.
// The same plain rule applies to a framed run when marks is false (a guest
// built with Go older than 1.27 frames with ^V but marks no t.Error), and
// when a line holds an unescaped ^[ right before a ^O or ^V (escHidesMark):
// a bare ESC the test printed without a newline then reads as testing's
// escape of the mark that follows, so the mark may be hidden.
func scanVerdict(marks errMarks, test string, out []string) (verdict, skipMsg, panicLine string, failedEarly bool) {
	framed := false    // a ^V frame was seen: -test.v=test2json mode
	ambiguous := false // a line where an ESC may hide a mark (escHidesMark)
	for i, l := range out {
		if panicLine == "" && strings.HasPrefix(l, "panic: ") {
			panicLine = l
		}
		j := lastMark(l, execVerdictMarker[0])
		var mark, hidden bool
		framed, mark, hidden = errLine(framed, l)
		ambiguous = ambiguous || hidden
		failedEarly = failedEarly || mark || failText(l, test)
		if j >= 0 {
			l = l[j+1:]
		} else {
			l = strings.TrimLeft(l, " ")
		}
		for _, v := range []string{"PASS", "FAIL", "SKIP"} {
			p := "--- " + v + ": "
			// a FAIL verdict sticks: a later PASS (-test.count > 1) does not hide it
			if test != "" && strings.HasPrefix(l, p+test+" ") && verdict != "FAIL" {
				verdict = v
				if v == "SKIP" && i > 0 {
					// -v prints the t.Skip message just before the verdict
					prev := strings.TrimSpace(strings.TrimPrefix(out[i-1], execVerdictMarker))
					if !strings.HasPrefix(prev, "=== ") {
						skipMsg = prev
					}
				}
			}
		}
		if test == "" && (l == "PASS" || l == "FAIL") && verdict != "FAIL" {
			verdict = l
		}
	}
	failedEarly = failedEarly || (!framed || !bool(marks) || ambiguous) && failureOutput(out) != ""
	return
}

// isNoTestsProbe reports whether (r, runErr) is the trace of a test binary
// whose m.Run() ran and found no registered tests: no run error, exit 0, not
// stopped at the virtual limit, no host error or unsupported/memcap stop, a
// closing PASS verdict (framed with an unescaped ^V when requireFrame is true,
// i.e. -test.v=test2json) with no panic, the "testing: warning: no tests to
// run" line, and no "=== RUN " line. When runErr is non-nil it returns false
// and a wrapped error so the listing fails closed instead of passing. It also
// returns the set of top-level test names that printed "=== RUN   <name>" so
// declaredFallback can tell which candidates m.Run() actually executed.
func isNoTestsProbe(marks errMarks, requireFrame bool, r *host.Result, runErr error) (noTests bool, ran map[string]bool, err error) {
	if runErr != nil {
		return false, nil, fmt.Errorf("listing tests: %w", runErr)
	}
	if r == nil || r.Unsupported != nil || len(r.MemCapHit) > 0 {
		return false, nil, nil
	}
	g, exit, stopped, _, hostErr := guestLines(r.Trace)
	plain := g.plain()
	ran = probeRanTests(plain)
	if exit != 0 || stopped || hostErr != "" {
		return false, ran, nil
	}
	raw := g.asWritten()
	verdict, _, panicLine, _ := scanVerdict(marks, "", raw)
	if verdict != "PASS" || panicLine != "" {
		return false, ran, nil
	}
	if requireFrame && !hasFramedPass(raw) {
		return false, ran, nil
	}
	warned := false
	for _, l := range plain {
		if strings.Contains(l, "=== RUN ") {
			return false, ran, nil
		}
		if strings.Contains(l, "testing: warning: no tests to run") {
			warned = true
		}
	}
	return warned, ran, nil
}

// hasFramedPass reports whether raw holds a closing PASS verdict framed by an
// unescaped ^V marker (execVerdictMarker), as testing writes under
// -test.v=test2json. An unframed "PASS" (for example from a child subprocess
// forwarded by TestMain) or an escaped ^[^VPASS is rejected.
func hasFramedPass(raw []string) bool {
	for _, l := range raw {
		if j := lastMark(l, execVerdictMarker[0]); j >= 0 && l[j+1:] == "PASS" {
			return true
		}
	}
	return false
}

// probeRanTests extracts the top-level test names from "=== RUN   <name>"
// lines in plain guest output (subtest suffixes after "/" are stripped).
func probeRanTests(plain []string) map[string]bool {
	var ran map[string]bool
	for _, l := range plain {
		if _, after, ok := strings.Cut(l, "=== RUN   "); ok {
			name, _, _ := strings.Cut(strings.TrimSpace(after), "/")
			if name != "" {
				if ran == nil {
					ran = map[string]bool{}
				}
				ran[name] = true
			}
		}
	}
	return ran
}

// errLine is scanVerdict's per-line mark test, shared with the keep-disk tap
// (execKeepTap) so the two cannot read a line differently. framed is whether a
// ^V frame was seen before l; nowFramed is that after l (a frame in l counts).
// mark is a testing error mark (^O, unescaped) on a line of a framed run:
// the line a t.Error or t.Fatal wrote. hidden is a line where an ESC may hide
// a mark (escHidesMark): the mark may be there, so the plain rule applies.
func errLine(framed bool, l string) (nowFramed, mark, hidden bool) {
	nowFramed = framed || lastMark(l, execVerdictMarker[0]) >= 0
	mark = nowFramed && lastMark(l, execErrorMarker[0]) >= 0
	return nowFramed, mark, escHidesMark(l)
}

// escHidesMark reports whether l holds an unescaped ^[ (one lastMark reads
// as an escape) right before a ^O or ^V: testing's escape of the test's own
// marker byte, or a bare ESC the test printed with testing's real mark
// joined after it. plainOut tells the two apart only in part (plainGuestRun
// and its comment at plainOut: a frame after the ^V in a line that ends in
// ^N is the test's; the shapes it lists there are misread), so scanVerdict does
// not try: on every such line it falls back to the plain rule, which fails
// closed under either reading.
func escHidesMark(l string) bool {
	for i := 0; i+1 < len(l); i++ {
		if l[i] != execEscapeMarker {
			continue
		}
		if l[i+1] == execErrorMarker[0] || l[i+1] == execVerdictMarker[0] {
			return true
		}
		i++ // the next byte is escaped
	}
	return false
}

// failText reports whether l holds a --- FAIL of test or of one of its
// subtests (test == "": of any test) anywhere in the line, framed or not.
func failText(l, test string) bool {
	if test == "" {
		return strings.Contains(l, "--- FAIL: ")
	}
	return strings.Contains(l, "--- FAIL: "+test+" ") || strings.Contains(l, "--- FAIL: "+test+"/")
}

// lastMark is the index of the last test2json marker m in l that testing
// wrote, or -1: a byte right after an unescaped ^[ is the test's own output
// (testing's escapeMarkers), not a marker.
func lastMark(l string, m byte) int {
	at := -1
	for i := 0; i < len(l); i++ {
		switch l[i] {
		case execEscapeMarker:
			i++ // the next byte is escaped
		case m:
			at = i
		}
	}
	return at
}

// memCapReason is the inconclusive reason of a run the guest memory cap
// ended: shard.MemCapReasons of host.Result.MemCapHit ("memory cap: n0.0"),
// and the bound that fired.
//
// The host refused a memory.grow past the guest's linear memory limit
// (exec sets no Config.MemPages outside its own tests, so it is wasm32's
// 4 GiB, which wazero
// itself enforces; host/memgrow.go records the refusal from the guest's
// runtime.growMemory, at any grow size) and the Go runtime died of it
// ("fatal error: out of memory", or a trap on the refused grow). Natively the test has no such ceiling, so its exit
// says nothing about the test: classify makes the seed inconclusive, as a
// capped seed is for sim.Run and the kv sweep. The case sits above the trap
// case, so a trap the dying runtime takes does not turn it back into a
// fail, and above unsupported, which it hides only behind another exit 3.
// It sits below a --- FAIL (the test failed before the cap: a fail), a
// t.Error or t.Fatal line or a subtest's --- FAIL before the cap
// (scanVerdict's failedEarly: the test failed already, a fail; only
// -test.v=test2json, which go test -json runs, marks a t.Error line, so
// under plain go test or -v any test log line before the cap reads fail,
// and only a seed that logged nothing is inconclusive), the timeouts (stricter,
// exit 1) and a non-trap host error (internal: mangosim itself broke).
func memCapReason(hit []string) string {
	return strings.Join(shard.MemCapReasons(hit), ", ") + " (guest linear memory limit 4 GiB: a bound of the simulator's wasm32 guest, not the test's failure)"
}

// watchdogOut is the output a watchdog-stopped run's record shows: the
// error's own line (node, virtual time, step, cpu/wall of the window that
// tripped) and the trace tail it kept (WatchdogError.LastTrace), as lines.
func watchdogOut(wd *host.WatchdogError) []string {
	out := []string{"watchdog: " + wd.Error()}
	if tail := strings.TrimRight(string(wd.LastTrace), "\n"); tail != "" {
		out = append(out, strings.Split(tail, "\n")...)
	}
	return out
}

// trapReason starts the Reason of a run the host ended on a guest trap
// (guestTrap); failKey keys the host error after it.
const trapReason = "the test binary crashed "

// guestTrap reports whether a host error line (the text after "error ") is
// a wasm trap of the guest: wazero's "wasm error: <trap>" for its own
// *wasmruntime.Error (out of bounds memory access, unreachable, divide by
// zero, stack overflow...). The line may be quoted (guestStr quotes the
// multi-line stack trace). A panic in a host import is wrapped as
// "<panic> (recovered by wazero)" and an InstantiateModule failure has
// neither form, so neither is a guest trap.
func guestTrap(hostErr string) bool {
	// A host panic whose message starts like a trap (the panic value can carry
	// guest-controlled text) is still the host's: wazero appends
	// "(recovered by wazero)" to the end of the first line of the message of
	// every panic it recovers (the stack trace follows). The marker is
	// matched there only: later lines are a trap's stack trace, and a
	// function name there cannot make a guest trap look like a host panic.
	first, _, _ := strings.Cut(hostErr, "\n")
	first, _, _ = strings.Cut(first, `\n`) // guestStr's quoted form
	if strings.HasSuffix(strings.TrimSuffix(first, `"`), "(recovered by wazero)") {
		return false
	}
	return strings.HasPrefix(strings.TrimPrefix(hostErr, `"`), "wasm error: ")
}

// goTimeoutPanic reports whether out holds the testing package's own
// -test.timeout panic: an unindented "panic: test timed out after " line of
// the test binary (guestLines drops child guests' lines) with no verdict
// line after it. When the alarm fires the testing package prints the panic
// and exits with no verdict, so a test that logs the text (an indented
// file.go:N: line) or prints it and then reaches a verdict did not time out.
func goTimeoutPanic(out []string) bool {
	timedOut := false
	for _, l := range out {
		switch {
		case strings.HasPrefix(l, "panic: test timed out after "):
			timedOut = true
		case timedOut && verdictLine(l):
			timedOut = false
		}
	}
	return timedOut
}

// verdictLine reports whether l is a test verdict ("--- PASS: T" at any
// subtest depth, with or without test2json framing) or the binary's
// closing PASS or FAIL.
func verdictLine(l string) bool {
	l = strings.TrimPrefix(strings.TrimLeft(l, " "), execVerdictMarker)
	for _, p := range []string{"--- PASS: ", "--- FAIL: ", "--- SKIP: "} {
		if strings.HasPrefix(l, p) {
			return true
		}
	}
	return l == "PASS" || l == "FAIL"
}

// joinedLogLine is a testLogLine anywhere in a line after a blank: after a
// ^O, or after guest output printed without a newline (scanVerdict).
var joinedLogLine = regexp.MustCompile(`\s[\w./-]+\.go:\d+: `)

// failureOutput returns the first t.Error/t.Fatal-style output line, or "".
func failureOutput(out []string) string {
	for _, l := range out {
		l = strings.TrimPrefix(l, execVerdictMarker)
		if testLogLine.MatchString(l) || joinedLogLine.MatchString(l) {
			return strings.TrimSpace(l)
		}
	}
	return ""
}

// rollup combines a test's per-seed classes. An internal error of mangosim wins
// over everything. Otherwise a failing seed always wins:
// an unsupported, timed-out or inconclusive seed never hides it, and an
// unsupported seed never hides a timeout or an inconclusive one either.
//
// The rank the switch below implements, which TestClassPairs checks for every
// pair of classes: internal > fail > fault-fail > timeout > watchdog >
// inconclusive > unsupported > pass, with two mixes a bare rank cannot say:
// fail beside fault-fail rolls up fault-fail (the fault window is not the
// excuse), and fail beside pass rolls up flaky.
func rollup(recs []execRecord) (class, reason string) {
	var pass, fail, faultFail, timeout, watchdog, inconc, unsup, internal int

	for _, r := range recs {
		switch r.Class {
		case clsUnsupported:
			unsup++
		case clsPass:
			pass++
		case clsFail:
			fail++
		case clsFaultFail:
			faultFail++
		case clsTimeout:
			timeout++
		case clsWatchdog:
			watchdog++
		case clsInconclusive:
			inconc++
		case clsInternal:
			internal++
		}
	}
	first := func(c string) string {
		for _, r := range recs {
			if r.Class == c {
				return r.Reason
			}
		}
		return ""
	}
	switch {
	case internal > 0:
		// mangosim itself failed on a seed: the run is not trustworthy, so this
		// outranks every verdict (execExit: 2, whatever the MANGOSIM_*_OK excuses).
		r := first(clsInternal)
		if n := fail + faultFail + timeout + watchdog; n > 0 {
			r += fmt.Sprintf(" (%d other seeds also fail or time out)", n)
		}
		return rollInternal, r
	case fail > 0 && faultFail > 0:
		// A fault-fail seed fails the package even with MANGOSIM_FLAKY_OK=1:
		// another seed failing with faults off too must not turn the test
		// into an excusable flaky.
		return rollFaultFail, fmt.Sprintf("%d of %d seeds fail only under faults, and %d more fail with faults off too: %s", faultFail, len(recs), fail, first(clsFaultFail))
	case fail > 0 && pass > 0:
		return rollFlaky, fmt.Sprintf("%d of %d seeds fail", fail, len(recs))
	case fail > 0:
		return rollStableFail, first(clsFail)
	case faultFail > 0:
		return rollFaultFail, fmt.Sprintf("%d of %d seeds fail only under faults: %s", faultFail, len(recs), first(clsFaultFail))
	case timeout > 0:
		return rollTimeout, first(clsTimeout)
	case watchdog > 0:
		// Ranks with the failures (exit 1, no MANGOSIM_*_OK excuse) but under
		// a plain fail or timeout seed, and above inconclusive and
		// unsupported: a watchdog seed says the test hung, which an
		// inconclusive or unsupported seed must not hide.
		return rollWatchdog, first(clsWatchdog)
	case inconc > 0:
		return rollInconclusive, first(clsInconclusive)
	case unsup > 0:
		return rollUnsupported, first(clsUnsupported)
	}
	if pass == 0 {
		// Fail closed: no seed ran, or no record carries a known class.
		// Neither is a pass; execExit counts inconclusive as exit 3
		// instead of reporting stable-pass with exit 0.
		return rollInconclusive, "no seed produced a known class"
	}
	if pass < len(recs) {
		return rollInconclusive, fmt.Sprintf("%d of %d seeds have an unknown class", len(recs)-pass, len(recs))
	}
	return rollStablePass, ""
}

// faultSurfacedTag is the roll-up tag of a fault-fail test: tagFaultSurfaced
// only if every failing seed is a surfaced fault-fail. A fail seed (it fails
// with faults off too, or no fault fired) is a failure of some other kind
// that the tag would hide, as would a fault-fail seed that is not surfaced.
func faultSurfacedTag(recs []execRecord) string {
	for _, r := range recs {
		if r.Class == clsFail || (r.Class == clsFaultFail && r.Tag != tagFaultSurfaced) {
			return ""
		}
	}
	return tagFaultSurfaced
}
