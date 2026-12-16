package main

// A guest the linear memory cap ended (host.Result.MemCapHit) is
// inconclusive, not fail: the RE-4 bbolt run's TestDB_Put_VeryLarge died of
// "fatal error: out of memory" at wasm32's 4 GiB on 11 of 20 seeds and rolled
// up flaky.

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// capTrace is a synthetic trace of the test node n0.0, one line per entry,
// with MemCapHit set to hit.
func capTrace(hit []string, lines ...string) *host.Result {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString("0.000000000 n0.0      " + l + "\n")
	}
	return &host.Result{Trace: []byte(b.String()), MemCapHit: hit}
}

// withLines is base followed by more, in a new slice.
func withLines(base []string, more ...string) []string {
	return append(append([]string(nil), base...), more...)
}

// oomLines are the RE-4 seed's output shape under go test -json
// (-test.v=test2json, so the RUN line is ^V-framed): the Go runtime's own
// death on the refused memory.grow, with no verdict for the test.
var oomLines = []string{
	"| \x16=== RUN   TestDB_Put_VeryLarge",
	"|     btesting.go:54: Opening bbolt DB at: /tmp/TestDB_Put_VeryLarge4214751875/001/db",
	"| runtime: out of memory: cannot allocate 1073741824-byte block (3893723136 in use)",
	"| fatal error: out of memory",
	"|",
	"| goroutine 8 gp=0x503180 m=0 mp=0x466f00 [running]:",
	"| runtime.throw({0x1982f, 0xd})",
}

// plainOOM is oomLines under plain go test or -v: no ^V frame.
var plainOOM = withLines([]string{"| === RUN   TestDB_Put_VeryLarge"}, oomLines[1:]...)

// withErrMarks and noErrMarks are classify's marks argument in tests: a Go
// 1.27+ guest, whose testing marks a t.Error line with ^O, and an older one.
const (
	withErrMarks errMarks = true
	noErrMarks   errMarks = false
)

func TestClassifyMemCap(t *testing.T) {
	const test = "TestDB_Put_VeryLarge"
	n0 := []string{"n0.0"}
	const trap = "error wasm error: unreachable"
	const hostPanic = "error runtime error: index out of range [3] with length 3 (recovered by wazero)"
	timeoutPanic := []string{"| === RUN   " + test, "| panic: test timed out after 1s", "| \trunning tests:", "exit 2"}
	// jrun is the ^V-framed RUN line of -test.v=test2json: only after one is
	// a ^O testing's mark (scanVerdict)
	jrun := "| \x16=== RUN   " + test
	unsup := func(r *host.Result) *host.Result {
		r.Unsupported = &host.Unsupported{Node: "n0.0", Call: "fs: path_link"}
		return r
	}
	for _, c := range []struct {
		name, class, reason string // reason: a substring the Reason must hold
		r                   *host.Result
	}{
		{"capped, no verdict", clsInconclusive, "memory cap: n0.0 (guest linear memory limit 4 GiB", capTrace(n0, withLines(oomLines, "exit 2")...)},
		{"capped after --- PASS", clsInconclusive, "memory cap: n0.0", capTrace(n0, withLines([]string{"| === RUN   " + test, "| --- PASS: " + test + " (0.10s)"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, exit 0 after --- PASS", clsInconclusive, "memory cap: n0.0", capTrace(n0, "| --- PASS: "+test+" (0.10s)", "| PASS", "exit 0")},
		{"capped, a child's hit", clsInconclusive, "memory cap: n0.0/p4", capTrace([]string{"n0.0/p4"}, "| --- PASS: "+test+" (0.10s)", "| PASS", "exit 0")},
		{"capped, two incarnations", clsInconclusive, "memory cap: n0.0, memory cap: n0.0/p4", capTrace([]string{"n0.0", "n0.0/p4"}, withLines(oomLines, "exit 2")...)},
		{"capped after --- FAIL stays fail", clsFail, "", capTrace(n0, withLines([]string{"| === RUN   " + test, "|     x_test.go:9: bad", "| --- FAIL: " + test + " (0.10s)"}, withLines(oomLines[2:], "exit 2")...)...)},
		// a failure marked before the cap is a fail wherever it sits in the
		// line: guest output with no newline joins the next line (scanVerdict)
		{"capped, ^O at line start", clsFail, "then memory cap: n0.0", capTrace(n0, withLines([]string{jrun, "| \x0f    x_test.go:9: boom\x0e"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, ^O mid-line after a partial line", clsFail, "then memory cap: n0.0", capTrace(n0, withLines([]string{jrun, "| .\x0f    x_test.go:9: boom\x0e"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, ^O at line end", clsFail, "then memory cap: n0.0", capTrace(n0, withLines([]string{jrun, "| ...\x0f"}, withLines(oomLines[2:], "exit 2")...)...)},
		// a t.Log of a ^O: testing escapes it, and ESC ^O may also be a bare
		// ESC the test printed before testing's mark (escHidesMark), so the
		// plain rule decides: fail closed, the cost of the ambiguity rule
		{"capped, escaped ^O (t.Log of one) is a fail", clsFail, "then memory cap: n0.0", capTrace(n0, withLines([]string{jrun, "| .    x_test.go:9: note \x1b\x0f"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, escaped ^[ then ^O is a fail", clsFail, "then memory cap: n0.0", capTrace(n0, withLines([]string{jrun, "| .    x_test.go:9: note \x1b\x1b\x0f    x_test.go:10: boom"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped after a subtest's --- FAIL", clsFail, "then memory cap: n0.0", capTrace(n0, withLines([]string{"| === RUN   " + test, "|     --- FAIL: " + test + "/sub (0.00s)"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped after a joined --- FAIL", clsFail, "", capTrace(n0, withLines([]string{"| === RUN   " + test, "| .--- FAIL: " + test + " (0.10s)"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped after a ^V --- FAIL mid-line", clsFail, "", capTrace(n0, withLines([]string{jrun, "| .\x16--- FAIL: " + test + " (0.10s)"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, ^O then a trap", clsFail, "then memory cap: n0.0", capTrace(n0, withLines([]string{jrun, "| .\x0f    x_test.go:9: boom"}, withLines(oomLines[2:], trap, "exit 255")...)...)},
		{"capped, ^O then a host panic is internal", clsInternal, "recovered by wazero", capTrace(n0, withLines([]string{jrun, "| .\x0f    x_test.go:9: boom"}, withLines(oomLines[2:], hostPanic, "exit 255")...)...)},
		{"capped, unsupported after ^O", clsFail, "then memory cap: n0.0", unsup(capTrace(n0, jrun, "| .\x0f    x_test.go:9: boom", "exit 199"))},
		{"uncapped, ^O then exit 2", clsFail, "exit 2 without a verdict", capTrace(nil, withLines([]string{jrun, "| .\x0f    x_test.go:9: boom"}, withLines(oomLines[2:], "exit 2")...)...)},
		// plain go test and -v mark nothing and print a t.Log's ^O raw: with
		// no ^V frame a ^O is the test's text, and any test log line (it may
		// be a t.Error) is a fail (scanVerdict)
		{"capped, plain: a raw ^O (test output) stays inconclusive", clsInconclusive, "memory cap: n0.0", capTrace(n0, withLines([]string{"| === RUN   " + test, "| .note \x0f"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, plain: a ^O at line start stays inconclusive", clsInconclusive, "memory cap: n0.0", capTrace(n0, withLines([]string{"| === RUN   " + test, "| \x0fboom"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, plain: no log line stays inconclusive", clsInconclusive, "memory cap: n0.0", capTrace(n0, withLines(plainOOM[:1], withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, plain: the RE-4 seed (one log line) is a fail", clsFail, "then memory cap: n0.0", capTrace(n0, withLines(plainOOM, "exit 2")...)},
		{"capped, plain: a t.Log of a ^O is a fail", clsFail, "then memory cap: n0.0", capTrace(n0, withLines([]string{"| === RUN   " + test, "|     x_test.go:9: note \x0f"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, plain: a joined log line is a fail", clsFail, "then memory cap: n0.0", capTrace(n0, withLines([]string{"| === RUN   " + test, "| .    x_test.go:9: boom"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, plain: a log line at column 0 is a fail", clsFail, "then memory cap: n0.0", capTrace(n0, withLines(plainOOM[:1], withLines([]string{"| x_test.go:9: boom"}, withLines(oomLines[2:], "exit 2")...)...)...)},
		{"capped, plain: a log line then a trap is a fail", clsFail, "then memory cap: n0.0", capTrace(n0, withLines(plainOOM, trap, "exit 255")...)},
		// The plain: rows are a -test.v=true stream from a guest with marks:
		// since PR C exec runs such a guest under -test.v=test2json, so they
		// are a 0.1.x trace's replay (its recorded args) and output before
		// the first frame (TestMain); the plain rule still reads them.
		{"capped, plain: a 0.1.x trace's t.Log, replayed, is a fail", clsFail, "then memory cap: n0.0", capTrace(n0, withLines([]string{"| === RUN   " + test, "|     x_test.go:9: note: not a failure"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, json: a log line stays inconclusive", clsInconclusive, "memory cap: n0.0", capTrace(n0, withLines([]string{jrun, "|     x_test.go:9: note"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, json: a t.Log after TestMain output stays inconclusive", clsInconclusive, "memory cap: n0.0", capTrace(n0, withLines([]string{"| setup done", jrun, "|     x_test.go:9: note"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, TestMain output before the first frame", clsFail, "then memory cap: n0.0", capTrace(n0, withLines([]string{"| setup done", jrun, "| \x0f    x_test.go:9: boom"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, an escaped ^V is no frame", clsInconclusive, "memory cap: n0.0", capTrace(n0, withLines([]string{"| \x1b\x16=== RUN   " + test, "| \x0fboom"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, another test's --- FAIL text", clsInconclusive, "memory cap: n0.0", capTrace(n0, withLines([]string{jrun, "|     x_test.go:9: --- FAIL: " + test + "X (0.10s)"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, then a trap", clsInconclusive, "memory cap: n0.0", capTrace(n0, withLines(oomLines, trap, "exit 255")...)},
		{"capped, host panic is internal", clsInternal, "recovered by wazero", capTrace(n0, withLines(oomLines, hostPanic, "exit 255")...)},
		{"capped, -test.timeout panic is timeout", clsTimeout, "-test.timeout", capTrace(n0, timeoutPanic...)},
		{"capped, virtual limit is timeout", clsTimeout, "MANGOSIM_VIRTUAL_LIMIT", &host.Result{Trace: []byte("0.0 n0.0 | === RUN   " + test + "\n0.0 sim stop\n0.0 n0.0 exit 137\n"), MemCapHit: []string{"n0.0/p4"}}},
		{"capped and unsupported", clsInconclusive, "memory cap: n0.0", unsup(capTrace(n0, "| === RUN   "+test, "exit 199"))},
		{"capped, unsupported after json log output", clsInconclusive, "memory cap: n0.0", unsup(capTrace(n0, jrun, "|     x_test.go:9: bad", "exit 199"))},
		{"capped, plain: unsupported after log output is a fail", clsFail, "then memory cap: n0.0", unsup(capTrace(n0, "| === RUN   "+test, "|     x_test.go:9: bad", "exit 199"))},
		// negatives: without the hit the same runs keep their classes
		{"uncapped, no verdict", clsFail, "exit 2 without a verdict for the test", capTrace(nil, withLines(oomLines, "exit 2")...)},
		{"uncapped, after --- PASS", clsFail, "exit 2 after --- PASS", capTrace(nil, withLines([]string{"| --- PASS: " + test + " (0.10s)"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"uncapped, trap", clsFail, "crashed", capTrace(nil, withLines(oomLines, trap, "exit 255")...)},
		{"uncapped, empty hit", clsFail, "exit 2 without a verdict", capTrace([]string{}, withLines(oomLines, "exit 2")...)},
		{"uncapped pass", clsPass, "", capTrace(nil, "| --- PASS: "+test+" (0.10s)", "| PASS", "exit 0")},
		{"uncapped, ^V --- PASS mid-line", clsPass, "", capTrace(nil, "| .\x16--- PASS: "+test+" (0.10s)", "| \x16PASS", "exit 0")},
		{"uncapped, escaped ^V is the test's text", clsInconclusive, "exit 0 without a verdict", capTrace(nil, "| .\x1b\x16--- PASS: "+test+" (0.10s)", "exit 0")},
		{"unsupported after joined failure output", clsFail, "failure output before", unsup(capTrace(nil, "| === RUN   "+test, "| .    x_test.go:9: bad", "exit 199"))},
		{"unsupported after ^O failure output", clsFail, "failure output before", unsup(capTrace(nil, "| === RUN   "+test, "| \x0f    x_test.go:9: bad\x0e", "exit 199"))},
		{"unsupported, no failure output", clsUnsupported, "fs: path_link", unsup(capTrace(nil, "| === RUN   "+test, "| .=x.go:9: bad", "exit 199"))},
		{"uncapped, two ^V: the last frames the verdict", clsPass, "", capTrace(nil, "| \x16x\x16--- PASS: "+test+" (0.10s)", "exit 0")},
	} {
		o := classify(withErrMarks, test, c.r, nil, "60s", "0s")
		if o.Class != c.class || !strings.Contains(o.Reason, c.reason) {
			t.Errorf("%s: %s (%s); want %s with a reason holding %q", c.name, o.Class, o.Reason, c.class, c.reason)
		}
		if c.class == clsInconclusive && o.Skipped {
			t.Errorf("%s: Skipped set on a capped run", c.name)
		}
	}
	// The error-mark gate and the ESC ambiguity rule (scanVerdict): a
	// framed run uses the plain rule (any test log line before the cap is a
	// fail) when the guest's testing writes no ^O (Go older than 1.27) or
	// when an ESC may hide a mark. The ambiguous line sits between the
	// first and the last line, so a check of either end alone misses it.
	capped := func(lines ...string) *host.Result {
		return capTrace(n0, withLines(lines, withLines(oomLines[2:], "exit 2")...)...)
	}
	// lastCapped is capped with last as the guest's last line, after the OOM text.
	lastCapped := func(last string) *host.Result {
		return capTrace(n0, withLines(withLines([]string{jrun, "|     x_test.go:9: note"}, oomLines[2:]...), last, "exit 2")...)
	}
	for _, c := range []struct {
		name  string
		marks errMarks
		class string
		r     *host.Result
	}{
		{"json, no error marks: a t.Error-shaped line is a fail", noErrMarks, clsFail, capped(jrun, "|     x_test.go:9: boom: a real failure")},
		{"json, no error marks: a log line is a fail", noErrMarks, clsFail, capped(jrun, "| .    x_test.go:9: note")},
		{"json, no error marks: nothing logged stays inconclusive", noErrMarks, clsInconclusive, capped(jrun)},
		{"json, marks: a log line stays inconclusive", withErrMarks, clsInconclusive, capped(jrun, "|     x_test.go:9: note")},
		{"json, marks: ESC ^O then a log line is a fail", withErrMarks, clsFail, capped(jrun, "| .\x1b\x0f    x_test.go:9: boom")},
		{"json, marks: ESC ^V then a log line is a fail", withErrMarks, clsFail, capped(jrun, "| .\x1b\x16=== NAME  "+test, "|     x_test.go:9: note")},
		{"json, marks: ESC ESC ^O is a fail by the mark", withErrMarks, clsFail, capped(jrun, "| .\x1b\x1b\x0f    x_test.go:9: boom")},
		{"json, marks: ESC ESC ^V then a log line stays inconclusive", withErrMarks, clsInconclusive, capped(jrun, "| .\x1b\x1b\x16=== NAME  "+test, "|     x_test.go:9: note")},
		{"json, marks: an ESC before other text then a log line stays inconclusive", withErrMarks, clsInconclusive, capped(jrun, "| .\x1b[0m", "|     x_test.go:9: note")},
		{"json, marks: a t.Log of an escaped ^O, no other log line, is a fail", withErrMarks, clsFail, capped(jrun, "|     x_test.go:9: note \x1b\x0f")},
		// the ESC at a line's first byte (a bare ESC the test printed, then
		// t.Error: escHidesMark starts at byte 0), and the ambiguous line as
		// the output's first and last line (scanVerdict checks every line)
		{"json, marks: ESC ^O at a line's first byte is a fail", withErrMarks, clsFail, capped(jrun, "| \x1b\x0f    x_test.go:9: boom")},
		{"json, marks: ESC ^V at a line's first byte, then a log line is a fail", withErrMarks, clsFail, capped(jrun, "| \x1b\x16=== NAME  "+test, "|     x_test.go:9: note")},
		{"json, marks: ESC ^O on the first line, then a log line is a fail", withErrMarks, clsFail, capped("| \x1b\x0f    setup: note", jrun, "|     x_test.go:9: note")},
		{"json, marks: ESC ^O on the last line after a log line is a fail", withErrMarks, clsFail, lastCapped("| \x1b\x0f")},
		{"json, no error marks: ESC ESC ^V then a log line is a fail", noErrMarks, clsFail, capped(jrun, "| .\x1b\x1b\x16=== NAME  "+test, "|     x_test.go:9: note")},
	} {
		if o := classify(c.marks, test, c.r, nil, "60s", "0s"); o.Class != c.class {
			t.Errorf("%s: %s (%s); want %s", c.name, o.Class, o.Reason, c.class)
		}
	}
	// host.Run's own errors stay first: a wall timeout of a capped run is a
	// timeout, its reason the wall limit's.
	if o := classify(withErrMarks, test, capTrace(n0, oomLines...), host.ErrStopped, "60s", "0s"); o.Class != clsTimeout {
		t.Errorf("capped, wall timeout: %s (%s); want timeout", o.Class, o.Reason)
	}
}

// TestMemCapFaultFail: a faulted run that printed --- FAIL before the cap is
// a fail, so the faults-off baseline still runs and a passing one makes it a
// fault-fail; a faulted run the cap ended with no verdict is inconclusive and
// is never attributed.
func TestMemCapFaultFail(t *testing.T) {
	const test = "TestX"
	n0 := []string{"n0.0"}
	faulted := capTrace(n0, "| === RUN   TestX", "disk: EIO write /tmp/db", "| --- FAIL: TestX (0.00s)", "| fatal error: out of memory", "exit 2")
	o := classify(withErrMarks, test, faulted, nil, "60s", "0s")
	if o.Class != clsFail || !o.Fault || !strings.Contains(o.Reason, "fault: a fault was injected") {
		t.Fatalf("capped after a faulted --- FAIL: %s (%s, fault %v); want a fault fail", o.Class, o.Reason, o.Fault)
	}
	faults := []host.FaultEvent{{Kind: "EIO"}}
	rec := execRecord{Test: test, Class: o.Class, Reason: o.Reason}
	attribute(&rec, test, o.Out.plain(), o.Errs, faults, classify(withErrMarks, test, capTrace(nil, "| --- PASS: TestX (0.00s)", "| PASS", "exit 0"), nil, "60s", "0s"))
	if rec.Class != clsFaultFail {
		t.Errorf("baseline pass: %s (%s); want fault-fail", rec.Class, rec.Reason)
	}
	// a capped baseline (no verdict) does not attribute the failure, and
	// does not hide it either: the record stays a fail
	rec = execRecord{Test: test, Class: o.Class, Reason: o.Reason}
	attribute(&rec, test, o.Out.plain(), o.Errs, faults, classify(withErrMarks, test, capTrace(n0, withLines(oomLines, "exit 2")...), nil, "60s", "0s"))
	if rec.Class != clsFail || !strings.Contains(rec.Reason, "baseline was inconclusive (memory cap: n0.0") {
		t.Errorf("capped baseline: %s (%s); want fail, baseline inconclusive", rec.Class, rec.Reason)
	}
	// a fault before the cap with no verdict: inconclusive, never a fail
	if o := classify(withErrMarks, test, capTrace(n0, "| === RUN   TestX", "disk: EIO write /tmp/db", "| fatal error: out of memory", "exit 2"), nil, "60s", "0s"); o.Class != clsInconclusive {
		t.Errorf("faulted, capped, no verdict: %s (%s); want inconclusive", o.Class, o.Reason)
	}
}

// TestMemCapRollup: the RE-4 mix, 9 passing seeds and 11 capped ones, rolls
// up inconclusive (exit 3), never flaky or a pass. MANGOSIM_FLAKY_OK does not
// excuse it; MANGOSIM_INCONCLUSIVE_OK does. A real failing seed beside the
// capped ones still makes the test flaky (the cap hides no failure).
func TestMemCapRollup(t *testing.T) {
	const test = "TestDB_Put_VeryLarge"
	capped := classify(withErrMarks, test, capTrace([]string{"n0.0"}, withLines(oomLines, "exit 2")...), nil, "60s", "0s")
	passed := classify(withErrMarks, test, capTrace(nil, "| --- PASS: "+test+" (0.10s)", "| PASS", "exit 0"), nil, "60s", "0s")
	failed := classify(withErrMarks, test, capTrace(nil, "| --- FAIL: "+test+" (0.10s)", "| FAIL", "exit 1"), nil, "60s", "0s")
	recs := func(cls ...outcome) []execRecord {
		var out []execRecord
		for i, o := range cls {
			out = append(out, execRecord{Test: test, Seed: uint64(i + 1), Class: o.Class, Reason: o.Reason})
		}
		return out
	}
	var mix []outcome
	for s := 1; s <= 20; s++ {
		if s <= 4 || s == 10 || s == 11 || s == 12 || s == 14 || s == 16 || s == 17 || s == 19 {
			mix = append(mix, capped)
		} else {
			mix = append(mix, passed)
		}
	}
	for _, c := range []struct {
		name       string
		recs       []execRecord
		roll       string
		exit       [4]int // default, MANGOSIM_FLAKY_OK, MANGOSIM_INCONCLUSIVE_OK, both
		reasonPart string
	}{
		{"9 pass + 11 capped", recs(mix...), rollInconclusive, [4]int{3, 3, 0, 0}, "memory cap: n0.0"},
		{"every seed capped", recs(capped, capped, capped), rollInconclusive, [4]int{3, 3, 0, 0}, "memory cap: n0.0"},
		{"capped beside a real fail and a pass", recs(passed, capped, failed), rollFlaky, [4]int{1, 3, 1, 0}, "1 of 3 seeds fail"},
		{"capped beside a real fail", recs(capped, failed), rollStableFail, [4]int{1, 1, 1, 1}, ""},
	} {
		tr := rollTest(test, c.recs)
		if tr.Rollup != c.roll || !strings.Contains(tr.Reason, c.reasonPart) {
			t.Errorf("%s: rollup %s (%s); want %s holding %q", c.name, tr.Rollup, tr.Reason, c.roll, c.reasonPart)
		}
		rep := &execReport{Tests: []execTest{tr}}
		for i, o := range []*execOpts{{}, {excused: exc(rollFlaky)}, {excused: exc(rollInconclusive)}, {excused: exc(rollFlaky, rollInconclusive)}} {
			if got := execExit(rep, o); got != c.exit[i] {
				t.Errorf("%s: exit %d under %s; want %d", c.name, got, okSet(*o), c.exit[i])
			}
		}
	}
}

const memcapDir = "testdata/exec/memcap"

// TestExecMemCapReal: real guests at exec's default 4 GiB cap, through
// mangosim exec, with and without go test -json. A guest with error marks
// runs under -test.v=test2json either way (execArgs), so plain go test reads
// its cap class as precisely as -json does: a t.Log before the cap is
// inconclusive, and a subtest's bare t.Fail before the parent hits the cap
// is a fail (its --- FAIL is printed when the subtest ends). A guest without
// marks keeps -test.v=true without -json (plain-no-marks), where that held
// --- FAIL is lost with the parent: inconclusive, a known hole of the plain
// rule. A grow that
// jumps past the limit is inconclusive with the cap reason
// (host/memgrow.go records the refused grow wazero itself refuses); a
// make the runtime rejects without growing and an exit that only prints
// the out-of-memory text stay fail. A t.Error before the cap is a fail
// under -test.v=test2json, whose ^O marks the line, also when a partial
// line joins it (TestDotThenError), and so is a subtest's t.Error before
// the parent hits the cap (its ^O, and its --- FAIL printed at once); a
// t.Log before the cap is inconclusive there, but a t.Log of a ^O is a fail
// (test2json escapes it to ESC ^O, which a bare ESC before testing's mark
// also prints: escHidesMark). Plain mode marks no t.Error, and nor does a
// guest whose function table lacks testing.escapeMarkers, so there any test
// log line before the cap is a fail (docs/exec.md), t.Log included, and only a
// seed that logged nothing (TestJump) is inconclusive. That guest is the
// host's build with the name renamed in the wasm (test2json-no-marks: no
// second toolchain, so it never skips), and Go 1.26 itself (test2json-go1.26,
// skipped when that toolchain is not in the module cache). The replay check
// below covers both callers: the run's planGuest and the replay's loadExecRun
// must each read the marks off the binary they were given. Every refused grow
// is never allocated, so the run is cheap (max RSS in the PR body);
// TestExecMemCapCreep is the heap that creeps up to it.
func TestExecMemCapReal(t *testing.T) {
	wasm := buildTestWasm(t, memcapDir)
	const capped = "memory cap: n0.0"
	for _, mode := range []struct {
		name    string
		args    []string
		errT    string // the class of a t.Error with no --- FAIL before the cap
		subT    string // the class of a subtest's t.Error before the parent hits the cap
		logT    string // the class of a t.Log before the cap
		bareT   string // the class of a subtest's bare t.Fail before the parent hits the cap
		escT    string // the class of a t.Log of a ^O before the cap (test2json writes ESC ^O: escHidesMark)
		tc      string // GOTOOLCHAIN of the guest's build, "" = the host's Go
		noMarks bool   // the host's build with testing.escapeMarkers renamed in the wasm (noMarksFile)
	}{
		{"test2json", []string{"-test.v=test2json"}, clsFail, clsFail, clsInconclusive, clsFail, clsFail, "", false},
		{"plain", nil, clsFail, clsFail, clsInconclusive, clsFail, clsFail, "", false},
		{"plain-no-marks", nil, clsFail, clsFail, clsFail, clsInconclusive, clsFail, "", true},
		// A guest whose table lacks the name: the plain rule. Go 1.26's
		// testing is a real one; the host's build with the function renamed
		// has the same table, so a caller that passes guestErrMarks of its
		// binary (not a constant) reads the plain rule for it too.
		{"test2json-go1.26", []string{"-test.v=test2json"}, clsFail, clsFail, clsFail, clsFail, clsFail, memcapOldGo, false},
		{"test2json-no-marks", []string{"-test.v=test2json"}, clsFail, clsFail, clsFail, clsFail, clsFail, "", true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			wasm := wasm
			switch {
			case mode.noMarks:
				wasm = noMarksFile(t, wasm)
			case mode.tc != "":
				wasm = buildWasmToolchain(t, memcapDir, mode.tc)
			}
			_, _, rep := runExec(t, memcapDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_J": "1", "MANGOSIM_TIMEOUT": "120s"}, mode.args...)
			checkMemCapReport(t, rep, map[string]struct{ class, reason string }{
				"TestJump":               {clsInconclusive, capped},
				"TestErrorThenCap":       {mode.errT, capped},
				"TestDotThenError":       {mode.errT, capped},
				"TestSubFailThenCap":     {mode.subT, capped},
				"TestLogThenCap":         {mode.logT, capped},
				"TestSubBareFailThenCap": {mode.bareT, capped},
				"TestDotThenLog":         {mode.escT, capped},
				"TestMakeslice":          {clsFail, "exit 2"},
				"TestFakeOOM":            {clsFail, "exit 2"},
			})
			// replay, report and shrink re-classify through loadExecRun's
			// execRun, which must carry the recording's binary's marks
			tt := testByName(rep, "TestLogThenCap")
			if tt == nil || len(tt.Seeds) != 1 || tt.Seeds[0].Trace == "" {
				t.Fatalf("TestLogThenCap: %+v, want one seed with a recorded trace", tt)
			}
			b, err := os.ReadFile(tt.Seeds[0].Trace)
			if err != nil {
				t.Fatal(err)
			}
			h, _, err := host.ReadTraceFile(b, host.TraceForView)
			if err != nil {
				t.Fatal(err)
			}
			x, err := loadExecRun(tt.Seeds[0].Trace, h, "", "", execHostWarn, false, io.Discard)
			if err != nil {
				t.Fatalf("loadExecRun: %v", err)
			}
			if _, o := x.run(context.Background(), x.crash, nil); o.Class != mode.logT {
				t.Errorf("TestLogThenCap replayed: %s (%s), want %s", o.Class, o.Reason, mode.logT)
			}
		})
	}
}

// memcapOldGo is the Go 1.26 release TestExecMemCapReal builds the memcap
// fixture with: under -json it framed with ^V and marked no t.Error.
const memcapOldGo = "go1.26.11"

// buildWasmToolchain is buildTestWasm with GOTOOLCHAIN=tc. It skips, naming
// the reason, when tc is not in the module cache: the test never downloads a
// toolchain.
func buildWasmToolchain(t *testing.T, dir, tc string) string {
	t.Helper()
	mc, err := exec.Command("go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatalf("go env GOMODCACHE: %v", err)
	}
	tdir := filepath.Join(strings.TrimSpace(string(mc)), "golang.org", "toolchain@v0.0.1-"+tc+"."+runtime.GOOS+"-"+runtime.GOARCH)
	if _, err := os.Stat(filepath.Join(tdir, "bin", "go")); err != nil {
		t.Skipf("toolchain %s is not in the module cache (%s): run GOTOOLCHAIN=%s go version once to fetch it", tc, tdir, tc)
	}
	out := filepath.Join(t.TempDir(), "pkg.test.wasm")
	cmd := exec.Command("go", "test", "-c", "-o", out, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "GOTOOLCHAIN="+tc)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("GOTOOLCHAIN=%s go test -c in %s: %v\n%s", tc, dir, err, b)
	}
	return out
}

// errMarksRenamed and errMarksOtherPkg are errMarksFunc under another name of
// the same byte length: the last byte changed, and its package replaced by
// one of 7 bytes. A rename in place keeps the function table's offsets.
const (
	errMarksRenamed  = "testing.escapeMarkerz"
	errMarksOtherPkg = "somepkg.escapeMarkers"
)

// noMarksWasm is wasm with every errMarksFunc renamed to to, which must have
// the same byte length (host.FuncTableNames reads the names out of the data
// section, so a longer or shorter name would move them). It fails when the
// lengths differ or wasm does not hold the name.
func noMarksWasm(t *testing.T, wasm []byte, to string) []byte {
	t.Helper()
	if len(to) != len(errMarksFunc) {
		t.Fatalf("%q is %d bytes; want the %d of %q", to, len(to), len(errMarksFunc), errMarksFunc)
	}
	renamed := bytes.ReplaceAll(wasm, []byte(errMarksFunc), []byte(to))
	if bytes.Equal(renamed, wasm) {
		t.Fatalf("the binary does not hold %q", errMarksFunc)
	}
	return renamed
}

// superstringWasm is wasm with the first runtime function name longer than
// errMarksFunc replaced in place by errMarksFunc and x's up to that name's
// length: a table entry that holds errMarksFunc and is not it. It fails when
// the table has no such name.
func superstringWasm(t *testing.T, wasm []byte) []byte {
	t.Helper()
	names, err := host.FuncTableNames(wasm)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if strings.HasPrefix(n, "runtime.") && len(n) > len(errMarksFunc) {
			renamed := bytes.ReplaceAll(wasm, []byte(n), []byte(errMarksFunc+strings.Repeat("x", len(n)-len(errMarksFunc))))
			if bytes.Equal(renamed, wasm) {
				t.Fatalf("the binary does not hold %q", n)
			}
			return renamed
		}
	}
	t.Fatalf("no runtime function name longer than %q in the table", errMarksFunc)
	return nil
}

// noMarksFile is the test binary wasm as a file whose function table lacks
// errMarksFunc (noMarksWasm to errMarksRenamed): a guest the host's own Go
// built whose testing frames with ^V but, as far as the table says, marks no
// t.Error, the shape of a Go 1.26 build, with no second toolchain. It fails
// when the renamed table still reads as marking.
func noMarksFile(t *testing.T, wasm string) string {
	t.Helper()
	b, err := os.ReadFile(wasm)
	if err != nil {
		t.Fatal(err)
	}
	b = noMarksWasm(t, b, errMarksRenamed)
	if guestErrMarks(b) {
		t.Fatalf("%s with %q renamed still reads as marking t.Error", wasm, errMarksFunc)
	}
	out := filepath.Join(t.TempDir(), "pkg.test.wasm")
	if err := os.WriteFile(out, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestGuestErrMarks: guestErrMarks is true for a test binary the host's Go
// (1.27+) built, and false when its function table holds no name that is
// exactly testing.escapeMarkers: the name changed, the function in another
// package, a longer name that holds it, a Go 1.26 build (skipped when that
// toolchain is not in the module cache), and bytes with no Go function table.
func TestGuestErrMarks(t *testing.T) {
	wasm, err := os.ReadFile(buildTestWasm(t, memcapDir))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		wasm []byte
		want errMarks
	}{
		{"host Go build", wasm, true},
		{"no escapeMarkers in the table", noMarksWasm(t, wasm, errMarksRenamed), false},
		{"escapeMarkers in another package", noMarksWasm(t, wasm, errMarksOtherPkg), false},
		{"a longer name that holds it", superstringWasm(t, noMarksWasm(t, wasm, errMarksRenamed)), false},
		{"not wasm", []byte("not a wasm module"), false},
		{"empty", nil, false},
		{"cut in half", wasm[:len(wasm)/2], false},
	} {
		if got := guestErrMarks(c.wasm); got != c.want {
			t.Errorf("%s: guestErrMarks = %v, want %v", c.name, got, c.want)
		}
	}
	t.Run(memcapOldGo, func(t *testing.T) {
		old, err := os.ReadFile(buildWasmToolchain(t, memcapDir, memcapOldGo))
		if err != nil {
			t.Fatal(err)
		}
		if guestErrMarks(old) {
			t.Errorf("guestErrMarks(%s build) = true, want false", memcapOldGo)
		}
	})
}

// TestEscHidesMark: an ESC right before a ^O or ^V at every position of a
// line (the start, after one byte, the middle, before the last byte, the last
// two bytes), so the walk starts at byte 0 and reaches the last pair; a lone
// ESC and a lone mark at those positions hide nothing; the empty and the
// one-byte line; and the ESC ESC parity, where lastMark reads the byte after
// an unescaped ESC as escaped and escHidesMark walks the same way. The last
// check reads every line of up to 4 bytes over a, ESC, ^O and ^V by runs: a
// maximal run of an odd number of ESCs that a mark follows.
func TestEscHidesMark(t *testing.T) {
	esc := string(execEscapeMarker)
	for _, m := range []struct {
		name string
		b    byte
	}{{"^O", execErrorMarker[0]}, {"^V", execVerdictMarker[0]}} {
		mark, pair := string(m.b), esc+string(m.b)
		for _, c := range []struct {
			name string
			l    string
			want bool
		}{
			{"pair at the start", pair, true},
			{"pair after one byte", "a" + pair, true},
			{"pair mid-line", "ab" + pair + "cd", true},
			{"pair before the last byte", "abc" + pair + "d", true},
			{"pair as the last two bytes", "abc" + pair, true},
			{"ESC alone at the start", esc + "abcd", false},
			{"ESC alone after one byte", "a" + esc + "bcd", false},
			{"ESC alone mid-line", "ab" + esc + "cd", false},
			{"ESC alone before the last byte", "abc" + esc + "d", false},
			{"ESC alone as the last byte", "abcd" + esc, false},
			{"mark alone at the start", mark + "abcd", false},
			{"mark alone as the last byte", "abcd" + mark, false},
			{"empty line", "", false},
			{"ESC, a one-byte line", esc, false},
			{"mark, a one-byte line", mark, false},
			// parity: the first ESC escapes the second, so the mark is testing's
			{"ESC ESC " + m.name, esc + esc + mark, false},
			{"ESC ESC " + m.name + " as the last bytes", "ab" + esc + esc + mark, false},
			{"ESC ESC as the last bytes", "ab" + esc + esc, false},
			{"ESC ESC ESC " + m.name, esc + esc + esc + mark, true},
			{"ESC then another byte, then the mark", esc + "a" + mark, false},
			{"ESC then another byte, then the pair", esc + "a" + pair, true},
			{"a mark, then the pair", mark + pair, true},
		} {
			if got := escHidesMark(c.l); got != c.want {
				t.Errorf("%s, %s: escHidesMark = %v, want %v", m.name, c.name, got, c.want)
			}
		}
	}
	// byRuns is the reading by runs of escHidesMark's question
	byRuns := func(l string) bool {
		for i := 0; i < len(l); {
			if l[i] != execEscapeMarker {
				i++
				continue
			}
			j := i
			for j < len(l) && l[j] == execEscapeMarker {
				j++
			}
			if (j-i)%2 == 1 && j < len(l) && (l[j] == execErrorMarker[0] || l[j] == execVerdictMarker[0]) {
				return true
			}
			i = j
		}
		return false
	}
	var lines []string
	var grow func(string)
	grow = func(l string) {
		lines = append(lines, l)
		if len(l) == 4 {
			return
		}
		for _, b := range []byte{'a', execEscapeMarker, execErrorMarker[0], execVerdictMarker[0]} {
			grow(l + string(b))
		}
	}
	grow("")
	for _, l := range lines {
		if got, want := escHidesMark(l), byRuns(l); got != want {
			t.Errorf("%q: escHidesMark = %v, the reading by runs %v", l, got, want)
		}
	}
	if len(lines) != 341 {
		t.Errorf("%d lines of up to 4 bytes over 4 bytes; want 341", len(lines))
	}
}

// TestExecMemCapCreep: a real guest whose heap creeps up to exec's default
// 4 GiB cap in 256 MiB slabs is inconclusive with the cap reason. The
// host's linear memory grows by copying, so it costs gigabytes of RSS
// (measured in the PR body): it runs only with MANGOSIM_MEMCAP_BIG=1, alone
// (go test -p=1, never beside another package's tests).
func TestExecMemCapCreep(t *testing.T) {
	if os.Getenv("MANGOSIM_MEMCAP_BIG") != "1" {
		t.Skip("set MANGOSIM_MEMCAP_BIG=1 to run (a 4 GiB guest heap; run alone)")
	}
	const dir = "testdata/exec/memcapbig"
	wasm := buildTestWasm(t, dir)
	_, _, rep := runExec(t, dir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_J": "1", "MANGOSIM_TIMEOUT": "120s"}, "-test.v=test2json")
	checkMemCapReport(t, rep, map[string]struct{ class, reason string }{"TestCreep": {clsInconclusive, "memory cap: n0.0"}})
}

// checkMemCapReport checks that rep holds every test of want with one seed
// of its class and a reason holding its text, and that a fail's reason
// names the cap exactly when its reason text does.
func checkMemCapReport(t *testing.T, rep *execReport, want map[string]struct{ class, reason string }) {
	t.Helper()
	seen := 0
	for _, tt := range rep.Tests {
		w, ok := want[tt.Name]
		if !ok {
			continue
		}
		seen++
		if len(tt.Seeds) != 1 || tt.Seeds[0].Class != w.class || !strings.Contains(tt.Seeds[0].Reason, w.reason) {
			t.Errorf("%s: seeds %+v, want one %s seed with reason containing %q", tt.Name, tt.Seeds, w.class, w.reason)
		}
		if len(tt.Seeds) == 1 && w.class == clsFail && strings.Contains(tt.Seeds[0].Reason, "memory cap") != strings.Contains(w.reason, "memory cap") {
			t.Errorf("%s: reason %q names the cap wrongly", tt.Name, tt.Seeds[0].Reason)
		}
	}
	if seen != len(want) {
		t.Fatalf("report has %d of the %d tests: %+v", seen, len(want), rep.Tests)
	}
}
