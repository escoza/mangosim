package main

import (
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shrink"
)

// Review 3328's counterexample: two Go runtime fatal errors (no panic:
// line, exit 2) after the same t.Log location must key apart, or shrink
// keeps a candidate that crashes differently.
func TestReviewFatalErrorKeys(t *testing.T) {
	fatal := func(msg string) outcome {
		return outcome{Class: clsFail, Exit: 2, Out: newGuestOut([]string{"=== RUN   TestX", "    x_test.go:20: started", "fatal error: " + msg, "", "goroutine 7 [running]:"})}
	}
	a, b := failKey("TestX", fatal("concurrent map writes")), failKey("TestX", fatal("all goroutines are asleep - deadlock!"))
	if a == b || checker.ClassIs(a, b) || checker.ClassIs(b, a) {
		t.Errorf("two different fatal errors share the key: %q and %q", a, b)
	}
}

// crashTrace is a trace of the test node n0.0 that prints out (each line
// as the guest's) and then the host lines.
func crashTrace(out []string, hostLines ...string) *host.Result {
	var b strings.Builder
	for _, l := range out {
		b.WriteString("0.000000000 n0.0      | " + l + "\n")
	}
	for _, l := range hostLines {
		b.WriteString("0.000000000 n0.0      " + l + "\n")
	}
	return &host.Result{Trace: []byte(b.String())}
}

// TestFailKeyCrashes: crashes go through classify, then failKey. A fatal
// error keys on its first line (goroutine numbers and addresses dropped),
// a host trap on the first line of the host's error, and a panic as
// before; different crashes key apart and never match as classes.
func TestFailKeyCrashes(t *testing.T) {
	run := "=== RUN   TestX"
	fatal := func(msg string, g int) *host.Result {
		return crashTrace([]string{run, "    x_test.go:20: started", "fatal error: " + msg, "", "goroutine " + string(rune('0'+g)) + " [running]:", "main.f(0xc000012340)"}, "exit 2")
	}
	trap := func(errLine string) *host.Result {
		return crashTrace([]string{run, "    x_test.go:20: started"}, "error "+errLine, "exit 255")
	}
	panicRun := func(msg string) *host.Result {
		return crashTrace([]string{run, "    x_test.go:20: started", "panic: " + msg, "", "goroutine 9 [running]:"}, "exit 2")
	}
	// indented: a multi-line t.Log prints an indented "panic: a" (or
	// "fatal error: a") continuation line before the binary crashes with msg.
	indented := func(prefix, msg string) *host.Result {
		return crashTrace([]string{run, "    x_test.go:20: started", "        " + prefix + "a", prefix + msg, "", "goroutine 9 [running]:"}, "exit 2")
	}
	key := func(r *host.Result) string {
		t.Helper()
		o := classify(withErrMarks, "TestX", r, nil, "1s", "0s")
		if o.Class != clsFail {
			t.Fatalf("class %s (%s), want fail", o.Class, o.Reason)
		}
		return failKey("TestX", o)
	}
	pairs := []struct {
		name  string
		a, b  *host.Result
		equal bool
	}{
		{"the same fatal error twice, other stacks", fatal("concurrent map writes", 7), fatal("concurrent map writes", 3), true},
		{"the same fatal error at two addresses", fatal("found bad pointer in Go heap 0xc000012340", 7), fatal("found bad pointer in Go heap 0xc000099990", 7), true},
		{"an indented panic: line is not keyed", indented("panic: ", "b"), indented("panic: ", "c"), false},
		{"an indented fatal error: line is not keyed", indented("fatal error: ", "b"), indented("fatal error: ", "c"), false},
		{"two different fatal errors", fatal("concurrent map writes", 7), fatal("all goroutines are asleep - deadlock!", 7), false},
		{"a fatal error and a panic", fatal("concurrent map writes", 7), panicRun("concurrent map writes"), false},
		{"two traps with different reasons", trap("wasm error: unreachable"), trap("wasm error: out of bounds memory access"), false},
		{"the same trap, other stack traces", trap(`"wasm error: integer divide by zero\nwasm stack trace:\n\tmain.f(i32)"`),
			trap(`"wasm error: integer divide by zero\nwasm stack trace:\n\tmain.g(i32)"`), true},
		{"a trap and a fatal error", trap("wasm error: unreachable"), fatal("unreachable", 7), false},
		{"two different panics", panicRun("a"), panicRun("b"), false},
	}
	for _, p := range pairs {
		ka, kb := key(p.a), key(p.b)
		if (ka == kb) != p.equal {
			t.Errorf("%s: keys %q and %q, want equal=%v", p.name, ka, kb, p.equal)
		}
		if !p.equal && (checker.ClassIs(ka, kb) || checker.ClassIs(kb, ka)) {
			t.Errorf("%s: keys %q and %q match as classes", p.name, ka, kb)
		}
	}
	exact := []struct {
		name string
		r    *host.Result
		want string
	}{
		{"fatal error", fatal("concurrent map writes", 7), "fail (x_test.go:20; fatal error: concurrent map writes)"},
		{"trap", trap("wasm error: unreachable"), "fail (x_test.go:20; host: wasm error: unreachable)"},
		{"quoted multi-line trap", trap(`"wasm error: integer divide by zero\nwasm stack trace:\n\tmain.f(i32)"`),
			"fail (x_test.go:20; host: wasm error: integer divide by zero)"},
		{"quoted one-line trap", trap(`"wasm error: unreachable"`), "fail (x_test.go:20; host: wasm error: unreachable)"},
		{"panic, unchanged", panicRun("node 0xc000012340"), "fail (x_test.go:20; panic: node 0x?)"},
		{"an indented panic: line before the real one", indented("panic: ", "b"), "fail (x_test.go:20; panic: b)"},
		{"an indented fatal error: line before the real one", indented("fatal error: ", "b"), "fail (x_test.go:20; fatal error: b)"},
	}
	for _, e := range exact {
		if got := key(e.r); got != e.want {
			t.Errorf("%s: key %q, want %q", e.name, got, e.want)
		}
	}
	// A trap after a fault keys as the same trap: the "fault: ..." prefix of
	// the Reason is not part of the key.
	o := classify(withErrMarks, "TestX", trap("wasm error: unreachable"), nil, "1s", "0s")
	f := o
	f.Reason = "fault: a fault was injected before the failure; " + o.Reason
	if a, b := failKey("TestX", o), failKey("TestX", f); a != b {
		t.Errorf("a fault before the trap changes the key: %q, %q", a, b)
	}
}

// A shrink whose candidates crash differently is refused (fail closed):
// the original dies with one fatal error, and every candidate without
// fault 0 dies with another, so Shrink keeps fault 0, and a final run that
// crashes the other way does not pass shrinkFinalErr.
func TestShrinkRefusesOtherFatalError(t *testing.T) {
	run := []string{"=== RUN   TestX", "    x_test.go:20: started"}
	oc := func(msg string) outcome {
		return outcome{Class: clsFail, Exit: 2, Out: newGuestOut(append(append([]string(nil), run...), "fatal error: "+msg, "goroutine 1 [running]:"))}
	}
	mapWrites, deadlock := oc("concurrent map writes"), oc("all goroutines are asleep - deadlock!")
	var faults []host.FaultEvent
	for i := 0; i < 4; i++ {
		faults = append(faults, host.FaultEvent{ID: i, Kind: host.FPartition, At: host.Dur(time.Duration(i+2) * time.Second), Dur: host.Dur(2 * time.Second), Nodes: []int{i % 3}})
	}
	p := &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: 1, Faults: faults}
	has0 := func(c shrink.Candidate) bool {
		for _, e := range c.Plan.Faults {
			if e.ID == 0 {
				return true
			}
		}
		return false
	}
	tf := func(c shrink.Candidate) ([]string, string, error) {
		if has0(c) {
			return []string{failKey("TestX", mapWrites)}, "a", nil
		}
		return []string{failKey("TestX", deadlock)}, "b", nil
	}
	want := failKey("TestX", mapWrites)
	res, err := shrink.Shrink(shrink.Candidate{Plan: p}, tf, shrink.Options{Class: want, Budget: 100})
	if err != nil {
		t.Fatal(err)
	}
	if !has0(res.Best) {
		t.Errorf("shrink dropped fault 0, whose candidates crash with another fatal error (steps %q)", res.Steps)
	}
	if msg := shrinkFinalErr(&host.Result{}, failKey("TestX", deadlock), want); !strings.Contains(msg, "did NOT reproduce") {
		t.Errorf("final check with the other fatal error: %q, want a refusal", msg)
	}
	if msg := shrinkFinalErr(&host.Result{}, failKey("TestX", mapWrites), want); msg != "" {
		t.Errorf("final check with the same fatal error: %q", msg)
	}
}

// TestFailKeyTermSafe: the crash line and the host's error are the guest's
// text, and shrink prints the key with %v (its classes=%v log lines and its
// "it shows %v" refusal), so a control byte in either reaches the key and
// what shrink prints escaped, never raw. Two crashes that differ only in the
// control byte still key apart, and the same one keys alike.
func TestFailKeyTermSafe(t *testing.T) {
	run := []string{"=== RUN   TestX", "    x_test.go:20: started"}
	key := func(r *host.Result) string {
		t.Helper()
		o := classify(withErrMarks, "TestX", r, nil, "1s", "0s")
		if o.Class != clsFail {
			t.Fatalf("class %s (%s), want fail", o.Class, o.Reason)
		}
		return failKey("TestX", o)
	}
	crash := func(line string) string {
		return key(crashTrace(append(append([]string(nil), run...), line, "", "goroutine 9 [running]:"), "exit 2"))
	}
	trap := func(errLine string) string { return key(crashTrace(run, "error "+errLine, "exit 255")) }
	raw := func(what, s string) {
		t.Helper()
		for _, l := range strings.Split(s, "\n") {
			if termSafe(l) != l {
				t.Errorf("%s holds a raw control byte: %q", what, l)
			}
		}
	}
	rows := []struct{ name, got, want string }{
		{"panic with ESC and BEL", crash("panic: \x1b]0;x\x07"), `fail (x_test.go:20; "panic: \x1b]0;x\a")`},
		{"fatal error with ESC", crash("fatal error: a\x1bb"), `fail (x_test.go:20; "fatal error: a\x1bb")`},
		{"trap with a raw ESC", trap("wasm error: \x1b[31mred"), `fail (x_test.go:20; host: wasm error: \x1b[31mred)`},
	}
	for _, r := range rows {
		if r.got != r.want {
			t.Errorf("%s: key %q, want %q", r.name, r.got, r.want)
		}
		raw(r.name+" key", r.got)
	}
	if a, b := crash("panic: a\x1bb"), crash("panic: a\x07b"); a == b || checker.ClassIs(a, b) || checker.ClassIs(b, a) {
		t.Errorf("two panics that differ in the control byte share the key %q", a)
	}
	if a, b := trap("wasm error: a\x1bb"), trap("wasm error: a\x07b"); a == b {
		t.Errorf("two traps that differ in the control byte share the key %q", a)
	}
	if a, b := crash("panic: a\x1bb"), crash("panic: a\x1bb"); a != b {
		t.Errorf("the same panic keys apart: %q, %q", a, b)
	}
	// What shrink prints: its per-run log and its refusal of a class the
	// original does not show.
	esc := []string{crash("panic: \x1b]0;x\x07"), trap("wasm error: \x1b[31mred")}
	p := &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: 1, Faults: []host.FaultEvent{
		{ID: 0, Kind: host.FPartition, At: host.Dur(2 * time.Second), Dur: host.Dur(2 * time.Second), Nodes: []int{0}},
		{ID: 1, Kind: host.FPartition, At: host.Dur(3 * time.Second), Dur: host.Dur(2 * time.Second), Nodes: []int{1}}}}
	tf := func(shrink.Candidate) ([]string, string, error) { return esc, "a", nil }
	var log strings.Builder
	if _, err := shrink.Shrink(shrink.Candidate{Plan: p}, tf, shrink.Options{Class: esc[0], Budget: 20, Log: &log}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), `\x1b`) {
		t.Fatalf("the shrink log does not show the escaped key: %q", log.String())
	}
	raw("the shrink log", log.String())
	_, err := shrink.Shrink(shrink.Candidate{Plan: p}, tf, shrink.Options{Class: "fail (other)", Budget: 20})
	if err == nil {
		t.Fatal("shrink kept a class the original does not show")
	}
	raw("the shrink refusal", err.Error())
}
