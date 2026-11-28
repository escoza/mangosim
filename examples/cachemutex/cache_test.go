package cachemutex_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"go.escoza.com/mangosim/examples/cachemutex"
)

// The numbers in README.md come from these constants.
const (
	bugSeed     = 1   // a seed on which the buggy build diverges under -yield yieldPct
	yieldPct    = 10  // percent of Lock/Unlock/chan/time.Now sites that yield
	sweepSeeds  = 200 // seeds 1..sweepSeeds
	minYieldHit = 50  // the buggy yield sweep finds at least this many seeds (measured: 109)
	sampleSeeds = 8   // diverged seeds of that sweep re-run singly and checked for the bug's signature
)

// Std sets of the guest builds. The default scheduler is the plain set; the
// yield build adds only the yield overlay (see stdoverlay).
const (
	stdPlain = "fastpath,net,exec,syscall"
	stdSched = stdPlain + ",sched"
	stdYield = stdPlain + ",yield"
)

// root is the mangosim module root, where the CLI builds from.
func root(t *testing.T) string {
	t.Helper()
	abs, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

var (
	buildOnce sync.Once
	buildDir  string // holds the mangosim binary and the guest builds; removed by TestMain
	buildErr  error  // first build failure, reported by every test that needs a build
)

func TestMain(m *testing.M) {
	code := m.Run()
	if buildDir != "" {
		os.RemoveAll(buildDir)
	}
	os.Exit(code)
}

// run runs name in dir and returns its combined output.
func run(t *testing.T, dir, name string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// mangosim compiles the mangosim CLI once and returns its path. Guests are built per std set by guest.
func mangosim(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		buildDir, buildErr = os.MkdirTemp("", "cachemutex-")
		if buildErr != nil {
			return
		}
		out, err := run(t, root(t), "go", "build", "-o", filepath.Join(buildDir, "mangosim"), "./cmd/mangosim")
		if err != nil {
			buildErr = fmt.Errorf("go build ./cmd/mangosim: %w\n%s", err, out)
		}
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return filepath.Join(buildDir, "mangosim")
}

var (
	guestMu sync.Mutex
	guests  = map[string]string{} // std set -> built wasm path
)

// guest builds examples/cachemutex/guest with the given -std set, once per set.
func guest(t *testing.T, std string) string {
	t.Helper()
	bin := mangosim(t)
	guestMu.Lock()
	defer guestMu.Unlock()
	if w, ok := guests[std]; ok {
		return w
	}
	w := filepath.Join(buildDir, fmt.Sprintf("guest-%d.wasm", len(guests)))
	if out, err := run(t, root(t), bin, "build", "-o", w, "-std", std, "./examples/cachemutex/guest"); err != nil {
		t.Fatalf("mangosim build -std %s: %v\n%s", std, err, out)
	}
	guests[std] = w
	return w
}

// mangosimWasm runs `mangosim -wasm w` over two nodes: node 0 the concurrent
// workload, node 1 the sequential oracle. extra are more mangosim flags.
func mangosimWasm(t *testing.T, w string, fixed bool, extra ...string) string {
	t.Helper()
	args := []string{"-wasm", w, "-mode", "raw", "-nodes", "2", "-stop", "3s", "-args", "-id {id}"}
	if fixed {
		args = append(args, "-fixed")
	}
	out, err := run(t, root(t), mangosim(t), append(args, extra...)...)
	if err != nil {
		t.Fatalf("mangosim %v: %v\n%s", args, err, out)
	}
	return out
}

var sweepLine = regexp.MustCompile(`diverged=(\d+) \[([0-9 ]*)\]`)

// sweep runs seeds 1..sweepSeeds and returns the diverged seeds. It fails
// closed: output without a sweep summary line is an error, not zero seeds.
func sweep(t *testing.T, std string, fixed bool, yield int) []int {
	t.Helper()
	extra := []string{"-sweep", strconv.Itoa(sweepSeeds), "-j", "2"}
	if yield > 0 {
		extra = append(extra, "-yield", strconv.Itoa(yield))
	}
	out := mangosimWasm(t, guest(t, std), fixed, extra...)
	m := sweepLine.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no sweep summary in output:\n%s", out)
	}
	var seeds []int
	for _, f := range strings.Fields(m[2]) {
		n, _ := strconv.Atoi(f)
		seeds = append(seeds, n)
	}
	if want, _ := strconv.Atoi(m[1]); want != len(seeds) {
		t.Fatalf("summary says diverged=%d but lists %v", want, seeds)
	}
	return seeds
}

var oneLine = regexp.MustCompile(`trace_sha256=([0-9a-f]{64}) .* diverged=(true|false)`)

// result is one single-seed run: the summary line plus what the nodes printed.
type result struct {
	sha        string
	diverged   bool
	finals     map[int]string // last FINAL line per node, without the prefix
	violations map[int]int    // VIOLATION lines per node
}

// parseTrace extracts the FINAL and VIOLATION lines per node from a trace.
// Child processes ("n0.0/p4") are not nodes and are skipped.
func parseTrace(trace string) (finals map[int]string, violations map[int]int) {
	finals, violations = map[int]string{}, map[int]int{}
	for _, line := range strings.Split(trace, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || f[2] != "|" || strings.Contains(f[1], "/") {
			continue
		}
		var id, inc int
		if n, _ := fmt.Sscanf(f[1], "n%d.%d", &id, &inc); n != 2 {
			continue
		}
		switch f[3] {
		case "FINAL":
			finals[id] = strings.Join(f[4:], " ")
		case "VIOLATION":
			violations[id]++
		}
	}
	return finals, violations
}

// oracleState is node 1's final state: one load per key, one value per key.
const oracleState = "loads=3 a=1 b=1 c=1"

var loadsRe = regexp.MustCompile(`^loads=(\d+) `)

// signature reports why r is not the cachemutex bug, or "" if it is. The bug:
// both nodes printed a FINAL, node 1 (the oracle) ended in oracleState and
// printed no VIOLATION, and node 0 ended with more than 3 loads (some key was
// loaded twice) and printed VIOLATION (a caller saw two values for a key). A
// node that printed no FINAL (a crash, a hang) also counts as diverged, but is
// not the bug.
func signature(r result) string {
	if len(r.finals) != 2 {
		return fmt.Sprintf("want a FINAL from both nodes, got %v", r.finals)
	}
	if r.finals[1] != oracleState {
		return fmt.Sprintf("oracle node 1 ended %q, want %q", r.finals[1], oracleState)
	}
	m := loadsRe.FindStringSubmatch(r.finals[0])
	if m == nil {
		return fmt.Sprintf("node 0 FINAL %q has no loads count", r.finals[0])
	}
	if n, _ := strconv.Atoi(m[1]); n <= 3 {
		return fmt.Sprintf("node 0 ended %q, want loads>3", r.finals[0])
	}
	if r.violations[0] == 0 {
		return "node 0 printed no VIOLATION"
	}
	if r.violations[1] != 0 {
		return fmt.Sprintf("the sequential oracle printed %d VIOLATION lines", r.violations[1])
	}
	return ""
}

// one runs a single seed and returns the summary and the parsed trace.
func one(t *testing.T, std string, fixed bool, seed uint64, yield int) result {
	t.Helper()
	tracePath := filepath.Join(t.TempDir(), "trace.txt")
	extra := []string{"-seed", strconv.FormatUint(seed, 10), "-trace", tracePath}
	if yield > 0 {
		extra = append(extra, "-yield", strconv.Itoa(yield))
	}
	out := mangosimWasm(t, guest(t, std), fixed, extra...)
	m := oneLine.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no run summary in output:\n%s", out)
	}
	trace, err := os.ReadFile(tracePath)
	if err != nil {
		t.Fatal(err)
	}
	r := result{sha: m[1], diverged: m[2] == "true"}
	r.finals, r.violations = parseTrace(string(trace))
	return r
}

func skipShort(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("builds the mangosim CLI and guests, then sweeps 200 seeds per case")
	}
}

// Without goroutines the cache loads each key once and returns a stable value,
// buggy or fixed: the bug needs two callers in flight.
func TestSequentialCacheIsCorrect(t *testing.T) {
	for _, fixed := range []bool{false, true} {
		c := cachemutex.New(fixed)
		for r := 0; r < 3; r++ {
			for _, k := range []string{"a", "b", "c"} {
				if v := c.GetOrLoad(k); v != 1 {
					t.Fatalf("fixed=%v: GetOrLoad(%q) = %d, want 1", fixed, k, v)
				}
			}
		}
		if got, want := c.State(), "loads=3 a=1 b=1 c=1"; got != want {
			t.Fatalf("fixed=%v: State = %q, want %q", fixed, got, want)
		}
	}
}

// The fixed build passes every seed, with and without yields.
func TestFixedPassesEverySeed(t *testing.T) {
	skipShort(t)
	for _, yield := range []int{0, yieldPct} {
		std := stdPlain
		if yield > 0 {
			std = stdYield
		}
		if got := sweep(t, std, true, yield); len(got) != 0 {
			t.Errorf("fixed, yield=%d: diverged seeds %v", yield, got)
		}
	}
}

// The default scheduler (and the seeded run-order set, sched) runs a goroutine
// until it blocks, and the buggy window has no blocking call, so a sweep over
// the same seeds finds nothing.
func TestBugHiddenWithoutYield(t *testing.T) {
	skipShort(t)
	for _, std := range []string{stdPlain, stdSched} {
		if got := sweep(t, std, false, 0); len(got) != 0 {
			t.Errorf("-std %s: buggy build diverged on %v without -yield", std, got)
		}
	}
}

// With the yield overlay the same sweep finds the bug, bugSeed among the
// seeds, and the single-seed replay agrees with the sweep and is deterministic.
func TestBugFoundWithYield(t *testing.T) {
	skipShort(t)
	got := sweep(t, stdYield, false, yieldPct)
	if len(got) < minYieldHit {
		t.Fatalf("-yield %d found %d of %d seeds, want at least %d", yieldPct, len(got), sweepSeeds, minYieldHit)
	}
	found := false
	for _, s := range got {
		found = found || s == bugSeed
	}
	if !found {
		t.Fatalf("bugSeed %d not among the diverged seeds %v", bugSeed, got)
	}
	r1 := one(t, stdYield, false, bugSeed, yieldPct)
	r2 := one(t, stdYield, false, bugSeed, yieldPct)
	for _, r := range []result{r1, r2} {
		if !r.diverged {
			t.Fatalf("seed %d with -yield %d: not diverged", bugSeed, yieldPct)
		}
		if why := signature(r); why != "" {
			t.Fatalf("seed %d with -yield %d: not the cache bug: %s", bugSeed, yieldPct, why)
		}
	}
	if r1.sha != r2.sha {
		t.Fatalf("seed %d replays differ: %s vs %s", bugSeed, r1.sha, r2.sha)
	}
	// The sweep reports "diverged", which a node that crashes before its FINAL
	// also is; re-run seeds spread over the diverged list and check the bug.
	for i := 0; i < sampleSeeds; i++ {
		s := got[i*len(got)/sampleSeeds]
		if why := signature(one(t, stdYield, false, uint64(s), yieldPct)); why != "" {
			t.Errorf("seed %d is diverged in the sweep but is not the cache bug: %s", s, why)
		}
	}
	if r := one(t, stdPlain, false, bugSeed, 0); r.diverged || len(r.finals) != 2 {
		t.Fatalf("seed %d without -yield: diverged=%v finals=%v, want both FINALs equal", bugSeed, r.diverged, r.finals)
	}
	if r := one(t, stdYield, true, bugSeed, yieldPct); r.diverged || len(r.finals) != 2 {
		t.Fatalf("seed %d, fixed under -yield: diverged=%v finals=%v, want both FINALs equal", bugSeed, r.diverged, r.finals)
	}
}

// signature must tell the bug from a node that merely prints no FINAL; this
// keeps a crash under -yield from counting as a find.
func TestSignature(t *testing.T) {
	bug := "loads=7 a=2 b=3 c=1"
	v0 := map[int]int{0: 2}
	for _, tc := range []struct {
		name    string
		r       result
		wantBug bool
	}{
		{"bug", result{finals: map[int]string{0: bug, 1: oracleState}, violations: v0}, true},
		{"node 0 no FINAL", result{finals: map[int]string{1: oracleState}}, false},
		{"node 1 no FINAL", result{finals: map[int]string{0: bug}}, false},
		{"no FINAL at all", result{finals: map[int]string{}}, false},
		{"converged", result{finals: map[int]string{0: oracleState, 1: oracleState}}, false},
		{"oracle wrong", result{finals: map[int]string{0: bug, 1: "loads=4 a=1 b=1 c=1"}}, false},
		{"garbage", result{finals: map[int]string{0: "boom", 1: oracleState}}, false},
		{"node 0 no VIOLATION", result{finals: map[int]string{0: bug, 1: oracleState}}, false},
		{"oracle violates", result{finals: map[int]string{0: bug, 1: oracleState}, violations: map[int]int{0: 2, 1: 1}}, false},
	} {
		if got := signature(tc.r) == ""; got != tc.wantBug {
			t.Errorf("%s: signature ok = %v, want %v (%q)", tc.name, got, tc.wantBug, signature(tc.r))
		}
	}
	trace := "0.000000000 n0.0  | VIOLATION node 0: key a returned 3 and 1\n" +
		"1.000000000 n0.0  | FINAL " + bug + "\n" +
		"1.000000000 n0.0/p4  | FINAL child\n" +
		"1.000000000 n1.0  | FINAL " + oracleState + "\n"
	finals, viol := parseTrace(trace)
	if finals[0] != bug || finals[1] != oracleState || len(finals) != 2 || viol[0] != 1 || len(viol) != 1 {
		t.Errorf("parseTrace = %v, %v", finals, viol)
	}
}

// The planted bug as a failing test, for trying it by hand:
//
//	MANGOSIM_DEMO_BUG=1 go test ./examples/cachemutex -run DemoBug
//
// It fails and prints the diverged seeds of the buggy build under -yield.
func TestCacheMutexDemoBug(t *testing.T) {
	if os.Getenv("MANGOSIM_DEMO_BUG") == "" {
		t.Skip("set MANGOSIM_DEMO_BUG=1 to run the buggy build as a failing test")
	}
	skipShort(t)
	if got := sweep(t, stdYield, false, yieldPct); len(got) != 0 {
		t.Fatalf("buggy build under -yield %d diverged on %d of %d seeds: %v", yieldPct, len(got), sweepSeeds, got)
	}
}
