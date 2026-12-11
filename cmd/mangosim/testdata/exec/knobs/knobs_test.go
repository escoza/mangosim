// Package knobs is the fixture of the knob package's exec tests
// (exec_knob_test.go): TestKnobsShow and TestKnobsFail draw the same two
// knobs first, a over a wide range and b among three values, and
// TestPlainFail is TestKnobsFail without the knob calls.
package knobs

import (
	"os"
	"path/filepath"
	"testing"

	"go.escoza.com/mangosim/mangosim/knob"
)

// draw asks for the fixture's two knobs and logs them: a over 1 to 1000
// (default 7), so seeds differ, and b among 10, 20 and 30 (default 3).
func draw(t *testing.T) {
	t.Helper()
	a := knob.Int("a", 1, 1000, 7)
	b := knob.Choice("b", 3, 10, 20, 30)
	t.Logf("a=%d b=%d", a, b)
}

// TestKnobsShow draws the two knobs and passes.
func TestKnobsShow(t *testing.T) { draw(t) }

// TestKnobsFail draws the two knobs, writes one file, and fails on purpose,
// so every seed records a trace that holds its knob lines.
func TestKnobsFail(t *testing.T) { fail(t, true) }

// TestPlainFail is TestKnobsFail without the knob calls: the control the
// trace with the calls is compared against (TestExecKnobsOffIdentical).
func TestPlainFail(t *testing.T) { fail(t, false) }

// TestKnobsNeedA draws a and b over 1 to 1000 (default 0), does one disk op
// so MANGOSIM_FAULTS=disk injects a fault, and fails only while a is not its
// default: the disk error is only logged, so a reset of a to the default
// makes the run pass even with the fault armed, and mangosim shrink -exec
// keeps a and resets b (TestShrinkExecKnobNeeded).
func TestKnobsNeedA(t *testing.T) {
	a := knob.Int("a", 1, 1000, 0)
	b := knob.Int("b", 1, 1000, 0)
	t.Logf("a=%d b=%d", a, b)
	// os.MkdirTemp, not t.TempDir: a faulted mkdir must not fail the test.
	if dir, err := os.MkdirTemp(".", "k3"); err != nil {
		t.Logf("mkdtemp: %v", err)
	} else {
		if err := os.WriteFile(filepath.Join(dir, "data"), []byte("knobs"), 0o644); err != nil {
			t.Logf("write: %v", err)
		}
		os.RemoveAll(dir)
	}
	if a != 0 {
		t.Fatal("planted")
	}
}

// TestKnobsNeedOne is TestKnobsNeedA with one knob: it draws a over 1 to
// 1000 (default 0), does one disk op so MANGOSIM_FAULTS=disk injects a fault,
// and fails only while a is not its default. A reset of a makes the run pass,
// so mangosim shrink -exec keeps a and rejects the reset, and its knobs line
// says so (TestShrinkExecKnobOne).
func TestKnobsNeedOne(t *testing.T) {
	a := knob.Int("a", 1, 1000, 0)
	t.Logf("a=%d", a)
	if dir, err := os.MkdirTemp(".", "k3"); err != nil {
		t.Logf("mkdtemp: %v", err)
	} else {
		if err := os.WriteFile(filepath.Join(dir, "data"), []byte("knobs"), 0o644); err != nil {
			t.Logf("write: %v", err)
		}
		os.RemoveAll(dir)
	}
	if a != 0 {
		t.Fatal("planted")
	}
}

// TestKnobsPassAtTwo draws one choice knob a among 1, 2 and 3 (default 1)
// and passes only at 2. A plan that pins a=2 passes where the recorded draw
// (1 or 3) fails: TestShrinkExecKnobStartPlan runs its first run under the
// plan, not the header's draw. The disk op gives the recorded plan a fault
// the outcome does not depend on.
func TestKnobsPassAtTwo(t *testing.T) {
	a := knob.Choice("a", 1, 1, 2, 3)
	if dir, err := os.MkdirTemp(".", "k3"); err == nil {
		os.RemoveAll(dir)
	}
	if a != 2 {
		t.Fatal("planted")
	}
}

// TestKnobsExtraOp draws one knob a over 1 to 1000 (default 0). Away from
// the default its second disk op is a mkdir, which takes ENOSPC; at the
// default it is an unlink, which cannot, so a plan's event at disk op 1 is
// untaken there. It fails on purpose either way, at one location and with no
// error logged, so a reset of a keeps the failure and the written plan must
// drop the untaken event (TestShrinkExecKnobUntaken).
func TestKnobsExtraOp(t *testing.T) {
	a := knob.Int("a", 1, 1000, 0)
	dir := filepath.Join(".", "k3extra")
	os.Mkdir(dir, 0o755) // op 0: always
	if a != 0 {
		os.Mkdir(dir+"2", 0o755) // op 1: takes ENOSPC
	} else {
		os.Remove(dir) // op 1: cannot take ENOSPC
	}
	os.Remove(dir)
	os.Remove(dir + "2")
	t.Fatal("planted")
}

// The named tests draw one knob whose name a plan's MANGOSIM_KNOBS
// argument cannot carry (empty, a comma, an equals sign, whitespace) or
// whose name mangosim.Format quotes in the trace (a space, a quote, a
// backslash), and fail with a file written, so each records a trace and a
// fault plan (TestExecKnobsPlanNames).
func TestKnobsSpace(t *testing.T)     { failNamed(t, "a b") }
func TestKnobsQuote(t *testing.T)     { failNamed(t, `a"b`) }
func TestKnobsBackslash(t *testing.T) { failNamed(t, `a\b`) }
func TestKnobsEmpty(t *testing.T)     { failNamed(t, "") }
func TestKnobsComma(t *testing.T)     { failNamed(t, "a,b") }
func TestKnobsEquals(t *testing.T)    { failNamed(t, "a=b") }
func TestKnobsTab(t *testing.T)       { failNamed(t, "\ta") }

// failNamed draws one knob named name over 1 to 1000, writes one file and
// fails on purpose.
func failNamed(t *testing.T, name string) {
	t.Helper()
	v := knob.Int(name, 1, 1000, 7)
	t.Logf("knob %q = %d", name, v)
	if err := os.WriteFile(filepath.Join(t.TempDir(), "data"), []byte("knobs"), 0o644); err != nil {
		t.Logf("write: %v", err) // an injected fault: the failure below is the test's own
	}
	t.Fatal("planted")
}

// fail draws the two knobs when knobs, logs them, writes one file, and
// fails on purpose. It does not call t.Helper on purpose: both tests' log
// lines carry this file and line, so their two traces differ in the knob
// calls alone (TestExecKnobsOffIdentical).
func fail(t *testing.T, knobs bool) {
	a, b := 7, 3 // the two knobs' defaults
	if knobs {
		a, b = knob.Int("a", 1, 1000, 7), knob.Choice("b", 3, 10, 20, 30)
	}
	t.Logf("a=%d b=%d", a, b)
	if err := os.WriteFile(filepath.Join(t.TempDir(), "data"), []byte("knobs"), 0o644); err != nil {
		t.Logf("write: %v", err) // an injected fault: the failure below is the test's own
	}
	t.Fatal("planted")
}
