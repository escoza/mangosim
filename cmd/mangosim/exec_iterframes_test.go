package main

import (
	"maps"
	"slices"
	"testing"
)

// TestIterFramesTwoOpen drives (*iterFrames).frame directly: a verdict
// closes only its own name (delete), not every open test, so a second own
// test stays open when the first gets its verdict, and that second test's
// === RUN again before its verdict still sets cut. Each row is whole mode
// (test "") unless it says otherwise; the frames are the lines go test
// prints, without the caller's verdict marker (exec_classify.go,
// exec_faults.go plainIters).
func TestIterFramesTwoOpen(t *testing.T) {
	for i, c := range []struct {
		test     string   // the test the run's frames are own for; "" = the whole binary
		frames   []string // the frame texts in order, each one line without a newline
		wantRet  []bool   // each frame's wanted return: true only for an own --- FAIL verdict
		wantOpen []string // the sorted keys of open after the last frame; empty = none open
		wantCut  bool     // cut after the last frame; false = no own === RUN came again before its verdict
	}{
		{
			// 1: TestA's verdict deletes TestA alone; TestB is still open.
			test:     "",
			frames:   []string{"=== RUN   TestA", "=== RUN   TestB", "--- PASS: TestA (0.00s)"},
			wantRet:  []bool{false, false, false},
			wantOpen: []string{"TestB"},
		},
		{
			// 2: row 1 again, then TestB's === RUN again before its verdict: cut.
			test:     "",
			frames:   []string{"=== RUN   TestA", "=== RUN   TestB", "--- PASS: TestA (0.00s)", "=== RUN   TestB"},
			wantRet:  []bool{false, false, false, false},
			wantOpen: []string{"TestB"},
			wantCut:  true,
		},
		{
			// 3: SKIP closes TestB; TestA was still open, so its === RUN again sets cut.
			test:     "",
			frames:   []string{"=== RUN   TestA", "=== RUN   TestB", "--- SKIP: TestB (0.00s)", "=== RUN   TestA"},
			wantRet:  []bool{false, false, false, false},
			wantOpen: []string{"TestA"},
			wantCut:  true,
		},
		{
			// 4: the verdicts close both, so TestA's third === RUN opens it again, no cut.
			test:     "",
			frames:   []string{"=== RUN   TestA", "=== RUN   TestB", "--- FAIL: TestA (0.00s)", "--- PASS: TestB (0.00s)", "=== RUN   TestA"},
			wantRet:  []bool{false, false, true, false, false},
			wantOpen: []string{"TestA"},
		},
		{
			// 5: a subtest is never own in whole mode; TestA stays open through TestA/sub's frames.
			test:     "",
			frames:   []string{"=== RUN   TestA", "=== RUN   TestA/sub", "--- PASS: TestA/sub (0.00s)"},
			wantRet:  []bool{false, false, false},
			wantOpen: []string{"TestA"},
		},
		{
			// 6: a named run's own test is TestA alone; TestB's frames are not own.
			test:     "TestA",
			frames:   []string{"=== RUN   TestA", "=== RUN   TestB", "--- PASS: TestB (0.00s)"},
			wantRet:  []bool{false, false, false},
			wantOpen: []string{"TestA"},
		},
		{
			// 7: a --- PASS line with no timing part is not a verdict; TestA stays open.
			test:     "",
			frames:   []string{"=== RUN   TestA", "--- PASS: TestA"},
			wantRet:  []bool{false, false},
			wantOpen: []string{"TestA"},
		},
		{
			// 8: a subtest's === RUN again while it is still open is not own, so cut stays false.
			test:     "",
			frames:   []string{"=== RUN   TestA", "=== RUN   TestA/sub", "=== RUN   TestA/sub"},
			wantRet:  []bool{false, false, false},
			wantOpen: []string{"TestA"},
		},
	} {
		w := iterFrames{test: c.test}
		for j, f := range c.frames {
			if got := w.frame(f); got != c.wantRet[j] {
				t.Errorf("row %d frame %d (%q): frame returned %v, want %v", i+1, j+1, f, got, c.wantRet[j])
			}
		}
		if got := slices.Sorted(maps.Keys(w.open)); !slices.Equal(got, c.wantOpen) {
			t.Errorf("row %d: open %v, want %v", i+1, got, c.wantOpen)
		}
		if w.cut != c.wantCut {
			t.Errorf("row %d: cut %v, want %v", i+1, w.cut, c.wantCut)
		}
	}
}
