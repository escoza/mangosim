// Package plainout is the fixture of TestPlainOutMatchesTesting: a test
// binary whose -test.v=test2json stream plainOut re-lays into the lines
// -test.v=true prints. Its tests cover the shapes the plan names (a flat
// test, siblings, depth 3, parent logs before, between and after subtests,
// skips at both levels, a multi-line failure, t.Fatal in a subtest, a logging
// t.Cleanup, parallel subtests, t.Run("a/b") beside a nested a then b, a
// duplicate name, raw prints, t.Log of the marker bytes, a panicking subtest,
// a subtest that exits the binary (TestExit; TestExit2 in its second run under
// -test.count=2), each last because it ends it). It is built natively with the
// host's Go, 1.27 or newer (an older one is refused). The testing package fixes
// the order of every line except TestConcurrent's, which runs only with PLAINOUT_CONCURRENT=1.
package plainout

import (
	"fmt"
	"os"
	"sync/atomic"
	"testing"
)

func TestMain(m *testing.M) {
	fmt.Println("testmain: before")
	code := m.Run()
	fmt.Println("testmain: after")
	os.Exit(code)
}

// TestFlat has no subtests; its first log carries the marker bytes test2json
// escapes, and its attribute prints an === ATTR line.
func TestFlat(t *testing.T) {
	t.Attr("kind", "plainout")
	t.Log("raw ctrl-O:\x0f and raw esc:\x1b and raw ctrl-V:\x16 end")
	t.Log("second")
}

// TestErr fails with a two-line message at the top level.
func TestErr(t *testing.T) { t.Errorf("plain error\nsecond line") }

// TestSiblings logs before, between and after three subtests; the middle one
// has a space in its name (testing rewrites it) and fails with a two-line
// message.
func TestSiblings(t *testing.T) {
	t.Log("parent before")
	t.Run("a", func(t *testing.T) { t.Log("in a") })
	t.Run("b fails", func(t *testing.T) { t.Errorf("b fails\nwith two lines") })
	t.Log("parent between")
	t.Run("c", func(t *testing.T) {
		t.Run("deep", func(t *testing.T) { t.Log("deep log") })
	})
	t.Log("parent after")
}

// TestDeep is four levels deep; the second fails after its children, so its
// held verdicts follow its own.
func TestDeep(t *testing.T) {
	t.Log("level 1 before")
	t.Run("l2", func(t *testing.T) {
		t.Log("level 2 before")
		t.Run("l3", func(t *testing.T) {
			t.Log("level 3 before")
			t.Run("l4", func(t *testing.T) { t.Log("level 4 log") })
			t.Log("level 3 after")
		})
		t.Error("level 2 fails after its children")
	})
	t.Log("level 1 after")
}

// TestSkips skips a subtest and runs its sibling.
func TestSkips(t *testing.T) {
	t.Run("skipped sub", func(t *testing.T) { t.Skip("sub skip reason") })
	t.Run("runs", func(t *testing.T) { t.Log("ran") })
}

// TestSkipTop skips at the top level.
func TestSkipTop(t *testing.T) { t.Skip("top skip reason") }

// TestFatal: t.Fatal in a subtest ends that subtest only.
func TestFatal(t *testing.T) {
	t.Run("fatal", func(t *testing.T) {
		t.Log("before the fatal")
		t.Fatal("fatal here")
	})
	t.Run("after", func(t *testing.T) { t.Log("after the fatal sibling") })
}

// TestCleanup: a logging cleanup at the top level and in a subtest; cleanup
// runs before the verdict.
func TestCleanup(t *testing.T) {
	t.Cleanup(func() { t.Log("top cleanup") })
	t.Run("sub", func(t *testing.T) {
		t.Cleanup(func() { t.Log("sub cleanup") })
		t.Log("sub body")
	})
}

// TestParallel gives each of two sequential subtests one parallel child: the
// order of the lines is then the testing package's, not the scheduler's
// (siblings released by one barrier race for === CONT).
func TestParallel(t *testing.T) {
	t.Log("parent before")
	for _, n := range []string{"a", "b"} {
		t.Run(n, func(t *testing.T) {
			t.Run("p", func(t *testing.T) {
				t.Log("p before the pause")
				t.Parallel()
				t.Log("p after the cont")
			})
			t.Logf("%s after its parallel child paused", n)
		})
	}
	t.Log("parent after")
}

// TestTopParallel calls t.Parallel at the top level: it pauses, and resumes
// after every other top-level test's function returned.
func TestTopParallel(t *testing.T) {
	t.Log("top before the pause")
	t.Parallel()
	t.Log("top after the cont")
	t.Run("sub", func(t *testing.T) { t.Log("sub of a parallel top") })
}

// TestSlashFlatFirst and TestSlashNestedFirst name a subtest TestX/a/b with
// t.Run("a/b"), which makes no test TestX/a, beside a nested a then b (the
// second a/b gets #01). One order runs the flat name first, the other the
// nested one, where a finished TestX/a is the longest started prefix of the
// flat name and yet not its parent.
func TestSlashFlatFirst(t *testing.T) {
	t.Run("a/b", func(t *testing.T) { t.Log("flat a/b") })
	t.Run("a", func(t *testing.T) {
		t.Run("b", func(t *testing.T) { t.Log("nested a/b") })
	})
}

func TestSlashNestedFirst(t *testing.T) {
	t.Run("a", func(t *testing.T) {
		t.Run("b", func(t *testing.T) { t.Log("nested a/b") })
	})
	t.Run("a/b", func(t *testing.T) { t.Log("flat a/b") })
}

// TestDup runs two subtests of one name; the second is dup#01.
func TestDup(t *testing.T) {
	t.Run("dup", func(t *testing.T) { t.Log("first dup") })
	t.Run("dup", func(t *testing.T) { t.Log("second dup") })
}

// TestRaw prints to stdout between subtests, a partial line before a log
// (no newline between them) and one before a subtest's verdict (the frame
// lands on the same line), and a raw ANSI sequence, which test2json does not
// escape.
func TestRaw(t *testing.T) {
	fmt.Println("raw between subtests")
	t.Run("x", func(t *testing.T) {
		fmt.Print("raw partial ")
		t.Log("after the partial")
		fmt.Print("raw before the verdict")
	})
	fmt.Println("raw    four spaces inside, not at the start")
	t.Run("y", func(t *testing.T) { t.Log("in y") })
	fmt.Println("raw ansi \x1b[31m red \x1b[0m end")
}

// TestMarkers logs the marker bytes (escaped by test2json) and fails with a
// two-line message that carries them, ^O...^N in the stream.
func TestMarkers(t *testing.T) {
	t.Log("ctrl-O:\x0f ctrl-V:\x16 ctrl-N:\x0e esc:\x1b end")
	t.Log("ansi \x1b[31m red \x1b[0m end")
	t.Errorf("err with markers \x0f\x16\x0e\x1b and\n\x16 a second line")
}

// TestConcurrent releases two parallel subtests with one barrier, so the
// order of their lines is the scheduler's: only PLAINOUT_CONCURRENT=1 runs
// it, and TestPlainOutMatchesTesting pairs a plain run with a test2json run
// of the same order. The two logs alternate whatever that order is: the
// first subtest to resume logs, hands the token over and waits for it back,
// the other waits, logs and hands it over (-test.parallel=2 or more).
func TestConcurrent(t *testing.T) {
	if os.Getenv("PLAINOUT_CONCURRENT") != "1" {
		t.Skip("set PLAINOUT_CONCURRENT=1: the order of its lines is the scheduler's")
	}
	var resumed atomic.Int32
	token := make(chan struct{})
	for _, n := range []string{"p1", "p2"} {
		t.Run(n, func(t *testing.T) {
			t.Parallel()
			if resumed.Add(1) == 1 {
				for i := 1; i <= 3; i++ {
					t.Logf("%s step %d", n, i)
					token <- struct{}{}
					<-token
				}
				return
			}
			for i := 1; i <= 3; i++ {
				<-token
				t.Logf("%s step %d", n, i)
				token <- struct{}{}
			}
		})
	}
}

// TestPanic: a subtest that panics. testing flushes every verdict up to the
// top-level test before the panic ends the binary, so both layouts hold
// both verdicts; the traceback after them is the runtime's raw output.
func TestPanic(t *testing.T) {
	t.Run("boom", func(t *testing.T) {
		t.Log("before the panic")
		panic("boom")
	})
}

// TestExit is last: a subtest that calls os.Exit ends the binary at once,
// with no verdict and no flush, so plain loses the verdicts it held. The
// memory cap and a timeout end a binary the same way.
func TestExit(t *testing.T) {
	t.Run("x", func(t *testing.T) { t.Log("x passes") })
	t.Run("dies", func(t *testing.T) { os.Exit(3) })
}

// exit2Runs counts the runs of TestExit2.
var exit2Runs atomic.Int32

// TestExit2 is last with TestExit. Its subtest a exits the binary in the
// test's second iteration only (-test.count=2), right after a's own subtest
// x passed: iteration 2 then ends with x's verdict held in a and never
// flushed, as a death ends it, so the re-lay prints x's verdict in its tail
// once, not once per iteration.
func TestExit2(t *testing.T) {
	n := exit2Runs.Add(1)
	t.Run("a", func(t *testing.T) {
		t.Run("x", func(t *testing.T) { t.Log("x passes") })
		if n == 2 {
			os.Exit(3)
		}
	})
}

// countNamesRuns counts the runs of TestCountNames: -test.count runs the
// whole package again, so its second iteration sees 2.
var countNamesRuns atomic.Int32

// TestCountNames is last: past the tests that end the binary, it runs in
// the rows that skip them. It names its subtest after the iteration of
// -test.count it runs in: with -test.count=2 the second run of the test has
// a subtest name the first never had, and the restarted parent has to
// adopt it.
func TestCountNames(t *testing.T) {
	n := countNamesRuns.Add(1)
	t.Run(fmt.Sprintf("iter%d", n), func(t *testing.T) { t.Logf("iteration %d", n) })
}
