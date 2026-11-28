// Package canary holds the badger adapter's canary tests: runs with durability
// turned off on purpose, which the checker must report as violations.
package canary

// The nosync canary of the badger adapter: the unbugged build is clean and
// -bug nosync is caught under power loss. Split from the root package so that
// `go test ./...` runs it in parallel with the other scenario packages (it was
// the longest test, about 170 s). The rate test runs its seeds through a
// bounded worker pool (canaryPar, runSeeds, rateTally, reportLines): a
// 50-seed rate measurement is about 100 runs, too slow serially (44 min; job
// canary-time-0707), and scenario.Run is safe beside other runs (raftsim -j
// already sweeps seeds concurrently through the same host pool; runSeeds adds
// no host state). Every piece the pool, its reporting and the determinism
// check touch is a named helper with a guest-free unit test, so a planted
// mutant dies in seconds (harness checklist item 14), not only in a
// 10-minute canary run.

import (
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"

	"badgeradapter/check"
	"badgeradapter/internal/harness"
)

func TestMain(m *testing.M) { harness.Main(m) }

// Canary: with SyncWrites off (-bug nosync) puts are acked before they reach
// the disk, so a power loss loses acked data. Run under -fs ext4 the unbugged
// build is clean on the same seeds, while the bugged one produces violations.
// Seeds are fixed and the threshold is deliberately low; canaryRate measures
// the rate over 50 seeds.
func canaryOpts(t *testing.T) sim.RaftOptions {
	o := harness.Opts(t, 2, "power=1,kill=1")
	o.FS = disk.FSExt4
	return o
}

func TestCanaryNoSync(t *testing.T) {
	o := canaryOpts(t)
	const seeds = 8
	caught := 0
	for seed := uint64(1); seed <= seeds; seed++ {
		if out, r := harness.Run(t, seed, o); !harness.Clean(out, r) {
			t.Fatalf("unbugged seed %d not clean under -fs ext4: %s / %v", seed, r.Summary(), r.Violations)
		}
		b := o
		b.Bugs = "nosync"
		out, r := harness.Run(t, seed, b)
		if out.Bad() {
			caught++
			t.Logf("seed %d nosync: %v", seed, r.Classes())
		}
	}
	if caught < 2 {
		t.Fatalf("nosync canary caught on only %d of %d seeds", caught, seeds)
	}
}

// canaryPar is the rate test's seed parallelism: BADGER_CANARY_PAR when set
// (a positive integer; a malformed value is an error, never a silent
// default), else min(4, GOMAXPROCS(0)). Each worker holds a wazero runtime
// and a guest, so the default stays small even on a big box.
func canaryPar(getenv func(string) string) (int, error) {
	if v := getenv("BADGER_CANARY_PAR"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return 0, fmt.Errorf("BADGER_CANARY_PAR=%q: want a positive integer", v)
		}
		return n, nil
	}
	return min(4, runtime.GOMAXPROCS(0)), nil
}

// armRes is one arm (unbugged, or -bug nosync) of one seed: what the serial
// loop printed and what the determinism check compares.
type armRes struct {
	runErr     error               // the run failed before a verdict (a scenario.Run error); nil = the arm ran to a verdict
	bad        bool                // out.Bad(): the outcome holds a violation; false = the outcome names none
	ok         bool                // harness.Clean: the run reads clean, no violation and no inconclusive reason in either report; false = a not-clean line
	summary    string              // report.Summary(), then the kit's inconclusive reasons if any: the not-clean message; "" = no summary (an errored arm)
	violations []checker.Violation // report.Violations, the list the determinism key compares; nil = no violation named
	classes    []string            // report.Classes(), the caught message's classes; nil = no class named
	hash       string              // out.Result.TraceHash, sha256 of the run's whole trace; "" = no hash (only beside runErr)
}

// seedRes is one seed's two arms as runSeeds collected them.
type seedRes struct {
	done          bool   // a worker produced this seed's two arms; false = no result, a hard failure every caller reports, never a skip
	clean, bugged armRes // the unbugged and the -bug nosync arm; zero value = no result (only read when done)
}

// runArm is one arm of one seed: harness.RunE so a worker goroutine never
// calls t.Fatal; the error travels back in the result.
func runArm(seed uint64, o sim.RaftOptions) armRes {
	out, rep, err := harness.RunE(seed, o)
	if err != nil {
		return armRes{runErr: err}
	}
	return armVerdict(out, rep)
}

// armVerdict is the armRes of an arm that ran to a verdict. Its own helper so
// the reading is pinned without a guest (TestArmOK): ok is harness.Clean, so a
// run that could not be fully checked (a warning in the adapter report, or an
// inconclusive reason in the kit's) is not a pass, and the rate tally reports
// it as a dirty unbugged seed, never as clean.
func armVerdict(out *scenario.Outcome, rep *check.Report) armRes {
	summary := rep.Summary()
	if k := out.Report.Inconclusive(); len(k) > 0 {
		summary += "; kit INCONCLUSIVE: " + strings.Join(k, "; ")
	}
	return armRes{bad: out.Bad(), ok: harness.Clean(out, rep), summary: summary,
		violations: rep.Violations, classes: rep.Classes(), hash: out.Result.TraceHash}
}

// nosyncOpts is o with the nosync bug switched on: the canary's bugged arm.
// Its own helper so TestNosyncOpts can pin it without a guest, and a mutant
// that drops the bug (the bugged arm would silently run unbugged) dies in
// seconds instead of in the 12-minute rate run.
func nosyncOpts(o sim.RaftOptions) sim.RaftOptions {
	b := o
	b.Bugs = "nosync"
	return b
}

// runSeed is one seed's whole canary work: the unbugged run, then the nosync
// run of the same seed, both through arm (runArm in the gated tests; a
// recording fake in TestRunSeed). The arm is a parameter so a mutant that
// gives the bugged arm the plain options — the canary would silently run
// unbugged — dies in a guest-free unit test, not only in the 12-22 minute
// gated rate run.
func runSeed(seed uint64, o sim.RaftOptions, arm func(uint64, sim.RaftOptions) armRes) seedRes {
	return seedRes{done: true, clean: arm(seed, o), bugged: arm(seed, nosyncOpts(o))}
}

// runSeeds runs seeds 1..seeds through a pool of par workers calling run and
// returns the results indexed by seed-1. Each worker writes only its own
// seed's slot; the caller reports, in seed order, after every worker has
// finished, so the log is the same at every parallelism. A seed no worker
// produced a result for keeps done=false, which every caller treats as a
// failure, never as a skip.
func runSeeds(seeds uint64, par int, run func(seed uint64) seedRes) []seedRes {
	if par < 1 {
		// Programmer error (R21): zero workers would hang on jobs forever,
		// so a caller that dropped canaryPar's error fails here, not at the
		// test timeout.
		panic("runSeeds: par must be >= 1")
	}
	res := make([]seedRes, seeds)
	jobs := make(chan uint64)
	var wg sync.WaitGroup
	for w := 0; w < par; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for seed := range jobs {
				res[seed-1] = run(seed)
			}
		}()
	}
	for seed := uint64(1); seed <= seeds; seed++ {
		jobs <- seed
	}
	close(jobs)
	wg.Wait()
	return res
}

// rateLine is one line of the rate test's report: err true = a test failure
// (the rate test passes it to t.Errorf), false = information (t.Logf).
type rateLine struct {
	err  bool   // true = the line fails the test through Errorf; false = it only logs (the zero value: an unset line can never fail a test)
	text string // the whole message, seed included; "" = no message (a zero line reports nothing)
}

// reporter is where the rate test's lines go: *testing.T satisfies it, and
// the unit test's fake records what each line was passed through.
type reporter interface {
	Errorf(format string, args ...any)
	Logf(format string, args ...any)
}

// reportLines sends each line where it belongs: an err line through Errorf
// (it fails the test), the rest through Logf. Its own helper so
// TestReportLines can pin the dispatch without a guest: a mutant that
// downgrades failures to logs passes everything else, because a clean canary
// run produces no failing line to lose.
func reportLines(rep reporter, lines []rateLine) {
	for _, ln := range lines {
		if ln.err {
			rep.Errorf("%s", ln.text)
		} else {
			rep.Logf("%s", ln.text)
		}
	}
}

// rateTally is the rate test's tally over res, the serial test's messages in
// seed order, plus the counts behind the CANARY RATE line and the threshold.
// A seed without a result is itself a failure line and counts as an error,
// never a skip (fail closed); errs counts it with the arms that errored
// before a verdict.
func rateTally(res []seedRes) (lines []rateLine, caught, dirty, errs int) {
	for i := range res {
		seed := uint64(i + 1)
		r := res[i]
		if !r.done {
			errs++
			lines = append(lines, rateLine{err: true, text: fmt.Sprintf("seed %d produced no result", seed)})
			continue
		}
		if r.clean.runErr != nil {
			errs++
			lines = append(lines, rateLine{err: true, text: fmt.Sprintf("unbugged seed %d: %v", seed, r.clean.runErr)})
		} else if r.clean.bad || !r.clean.ok {
			dirty++
			lines = append(lines, rateLine{err: true, text: fmt.Sprintf("unbugged seed %d not clean: %s / %v", seed, r.clean.summary, r.clean.violations)})
		}
		if r.bugged.runErr != nil {
			errs++
			lines = append(lines, rateLine{err: true, text: fmt.Sprintf("nosync seed %d: %v", seed, r.bugged.runErr)})
		} else if r.bugged.bad {
			caught++
			lines = append(lines, rateLine{err: false, text: fmt.Sprintf("seed %d nosync caught: %v", seed, r.bugged.classes)})
		}
	}
	return lines, caught, dirty, errs
}

// The 50-seed canary rate (BADGER_CANARY=1; about 100 runs, so it is off by
// default and run on a compute box): the unbugged build must be clean on every
// seed, and the share of seeds on which -bug nosync is caught is logged and
// must be at least 20%. Seeds run through canaryPar workers; verdicts,
// thresholds and messages are the serial test's.
func TestCanaryRate50(t *testing.T) {
	if os.Getenv("BADGER_CANARY") == "" {
		t.Skip("set BADGER_CANARY=1 to measure the 50-seed canary rate")
	}
	par, err := canaryPar(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("CANARY PAR: %d", par)
	o := canaryOpts(t)
	const seeds = 50
	res := runSeeds(seeds, par, func(seed uint64) seedRes { return runSeed(seed, o, runArm) })
	lines, caught, dirty, errs := rateTally(res)
	reportLines(t, lines)
	t.Logf("CANARY RATE: nosync caught %d/%d seeds (%.0f%%); unbugged dirty %d/%d", caught, seeds, 100*float64(caught)/seeds, dirty, seeds)
	if errs > 0 {
		t.Fatalf("%d canary runs errored before a verdict", errs)
	}
	if caught*5 < seeds {
		t.Fatalf("nosync caught on only %d of %d seeds", caught, seeds)
	}
}

// armKey is a's outcome as one comparable string: what armRes holds that the
// determinism check ties to the seed. summary and classes describe a verdict
// the key already names (bad, violations), so they are not part of it.
func armKey(a armRes) string {
	if a.runErr != nil {
		return "run error: " + a.runErr.Error()
	}
	return fmt.Sprintf("bad=%v ok=%v violations=%v hash=%s", a.bad, a.ok, a.violations, a.hash)
}

// compareArm is whether the same seed's arm agrees between two runSeeds
// passes ("" = agrees); a disagreement is described naming both outcomes.
func compareArm(a, b armRes) string {
	ka, kb := armKey(a), armKey(b)
	if ka == kb {
		return ""
	}
	return fmt.Sprintf("par 1: %s\n par 3: %s", ka, kb)
}

// noResultSeeds lists the seeds of res no worker produced a result for;
// empty = every seed has one. The determinism check runs it on each pass
// (a seed missing from only one pass would otherwise hide behind a hash
// compared against a zero armRes).
func noResultSeeds(res []seedRes) []string {
	var missing []string
	for i := range res {
		if !res[i].done {
			missing = append(missing, fmt.Sprintf("seed %d produced no result", i+1))
		}
	}
	return missing
}

// compareRuns is the determinism check over two runSeeds passes of the same
// seeds (a nil first pass is the test's first arm: nothing to compare yet):
// one message per arm that disagrees between the passes, and one per arm
// that errored before a verdict in either pass. A run error is never "equal"
// to another run error, not even to the same error in both passes: a guest
// or option regression that fails every run must fail the check, not pass it
// vacuously as agreement. Empty = the passes agree and every arm ran.
func compareRuns(a, b []seedRes) []string {
	var diffs []string
	for i := range a {
		seed := i + 1
		for _, arm := range []struct {
			name string // the arm's label in the message: "unbugged" (the clean arm) or "nosync" (the bugged arm)
			x, y armRes // the arm's outcome in the first pass (x, printed "par 1") and the second (y, "par 3"); zero value = that pass holds no result for the seed
		}{{"unbugged", a[i].clean, b[i].clean}, {"nosync", a[i].bugged, b[i].bugged}} {
			if arm.x.runErr != nil || arm.y.runErr != nil {
				diffs = append(diffs, fmt.Sprintf("seed %d %s: run error, never equal to another outcome: %v / %v", seed, arm.name, arm.x.runErr, arm.y.runErr))
				continue
			}
			if d := compareArm(arm.x, arm.y); d != "" {
				diffs = append(diffs, fmt.Sprintf("seed %d %s: parallelism 1 and 3 disagree:\n%s", seed, arm.name, d))
			}
		}
	}
	return diffs
}

// distinctHashes is "" when every arm of res ran to a verdict and all its
// trace hashes are pairwise distinct, else the first problem found: an arm
// that errored before a verdict, an arm without a hash, or the first
// duplicate pair. Every arm counts, errored ones included: the check must
// notice a regression that fails every run, not skip the hashes it never saw
// (the 6 seeds are 12 runs, and the check fails unless all 12 produced a
// hash). The determinism check needs the hashes distinct: only then does
// comparing per-seed outcomes notice a result stored under the wrong seed
// (the completion-order mutant passes at parallelism 1 and can only be
// caught beside other seeds). The trace header carries the seed and the
// guest args, so two arms sharing a hash means something is wrong in itself.
func distinctHashes(res []seedRes) string {
	seen := map[string]string{}
	for i := range res {
		for _, arm := range []struct {
			name string // the arm's label in the message: "unbugged" (the clean arm) or "nosync" (the bugged arm)
			a    armRes // the arm's outcome in this pass; zero value = the pass holds no result for the seed (noResultSeeds reports that first)
		}{{"unbugged", res[i].clean}, {"nosync", res[i].bugged}} {
			if arm.a.runErr != nil {
				return fmt.Sprintf("seed %d %s errored before a verdict: %v", i+1, arm.name, arm.a.runErr)
			}
			if arm.a.hash == "" {
				return fmt.Sprintf("seed %d %s produced no trace hash", i+1, arm.name)
			}
			if other, ok := seen[arm.a.hash]; ok {
				return fmt.Sprintf("seed %d %s and %s share trace hash %s", i+1, arm.name, other, arm.a.hash)
			}
			seen[arm.a.hash] = fmt.Sprintf("seed %d %s", i+1, arm.name)
		}
	}
	return ""
}

// TestCanaryParDeterminism (BADGER_CANARY=1): a seed's canary outcome must
// not depend on how many workers ran beside it. Seeds 1-6 run at parallelism
// 1 and 3; no seed may lack a result, no arm may error before a verdict, each
// arm must give the same verdict, the same violation list and the same trace
// hash at both parallelisms, and the 12 hashes must be pairwise distinct.
func TestCanaryParDeterminism(t *testing.T) {
	if os.Getenv("BADGER_CANARY") == "" {
		t.Skip("set BADGER_CANARY=1 to run the canary parallelism determinism check")
	}
	o := canaryOpts(t)
	const seeds = 6
	var prev []seedRes
	for _, par := range []int{1, 3} {
		res := runSeeds(seeds, par, func(seed uint64) seedRes { return runSeed(seed, o, runArm) })
		for _, m := range noResultSeeds(res) {
			t.Fatalf("par %d: %s", par, m)
		}
		for _, d := range compareRuns(prev, res) {
			t.Errorf("%s", d)
		}
		prev = res
	}
	if d := distinctHashes(prev); d != "" {
		t.Fatalf("%s", d)
	}
}

// TestCanaryPar pins canaryPar: the env override, the default and the refusal
// of malformed values (fail closed, never a silent default).
func TestCanaryPar(t *testing.T) {
	def := min(4, runtime.GOMAXPROCS(0))
	for _, tc := range []struct {
		env  string // BADGER_CANARY_PAR ("" = unset)
		want int    // expected parallelism, valid cases only
		err  string // non-empty = the exact error text wanted
	}{
		{env: "", want: def},
		{env: "1", want: 1},
		{env: "3", want: 3},
		{env: "16", want: 16},
		{env: "0", err: `BADGER_CANARY_PAR="0": want a positive integer`},
		{env: "-2", err: `BADGER_CANARY_PAR="-2": want a positive integer`},
		{env: "x", err: `BADGER_CANARY_PAR="x": want a positive integer`},
		{env: "1.5", err: `BADGER_CANARY_PAR="1.5": want a positive integer`},
	} {
		got, err := canaryPar(func(string) string { return tc.env })
		if tc.err != "" {
			if err == nil || err.Error() != tc.err {
				t.Errorf("BADGER_CANARY_PAR=%q: error %v, want %q", tc.env, err, tc.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("BADGER_CANARY_PAR=%q: %v", tc.env, err)
			continue
		}
		if got != tc.want {
			t.Errorf("BADGER_CANARY_PAR=%q: parallelism %d, want %d", tc.env, got, tc.want)
		}
	}
}

// TestRunSeedsOrder pins runSeeds' collection without a guest: results land
// in the slot of their seed whatever order the workers finish in (seed 1 is
// slowed so it finishes last), and every seed has a result. This is the cheap
// killer of the completion-order and skip-a-seed mutants; the guest-backed
// TestCanaryParDeterminism covers the real runs.
func TestRunSeedsOrder(t *testing.T) {
	run := func(seed uint64) seedRes {
		if seed == 1 {
			time.Sleep(50 * time.Millisecond) // finish after every other seed
		}
		return seedRes{done: true, clean: armRes{hash: fmt.Sprint(seed)}}
	}
	res := runSeeds(6, 4, run)
	for i := range res {
		if !res[i].done {
			t.Errorf("seed %d produced no result", i+1)
			continue
		}
		if got := res[i].clean.hash; got != fmt.Sprint(i+1) {
			t.Errorf("slot %d holds seed %s's result", i+1, got)
		}
	}
	if r := recoverFromZeroWorkers(); r == nil {
		t.Error("runSeeds(0 workers) did not panic; it would hang on jobs")
	}
}

// recoverFromZeroWorkers is runSeeds' refusal of a pool with no workers: the
// panic it must raise, or nil when none came. The call runs under a deadline:
// a runSeeds that accepted zero workers would block forever on the jobs
// channel (no worker ever receives), so a hang is reported as "no panic"
// within seconds instead of at the package's test timeout. The 5 s bound is
// a hang bound, not an ordering assumption (R25): the panic path returns in
// microseconds, so it holds under load.
func recoverFromZeroWorkers() any {
	c := make(chan any, 1)
	go func() {
		defer func() { c <- recover() }()
		runSeeds(1, 0, func(uint64) seedRes { return seedRes{done: true} })
		c <- nil
	}()
	select {
	case r := <-c:
		return r
	case <-time.After(5 * time.Second):
		return nil // no panic within the deadline: runSeeds hung on jobs
	}
}

// TestRateTally pins the tally on synthetic results, in seed order: every
// verdict class is counted and every message exact, with the deciding cases
// in the middle of the list and a seed without a result last (harness
// checklist items 14 and 16).
func TestRateTally(t *testing.T) {
	clean := armRes{bad: false, ok: true}
	caught1 := armRes{bad: true, ok: false, classes: []string{"ack-without-effect"}}
	res := []seedRes{
		{done: true, clean: clean, bugged: clean},
		{done: true, clean: clean, bugged: caught1},
		{done: false}, // a missing result in the middle: every later seed must still be tallied (a break here would drop them)
		{done: true, clean: armRes{bad: true, ok: false, summary: "s", violations: []checker.Violation{checker.NewViolation("v")}}, bugged: armRes{bad: true, classes: []string{"c"}}},
		{done: true, clean: armRes{runErr: fmt.Errorf("boom")}, bugged: armRes{runErr: fmt.Errorf("boom")}},
		{done: false}, // and one last
	}
	lines, caught, dirty, errs := rateTally(res)
	want := []rateLine{
		{err: false, text: "seed 2 nosync caught: [ack-without-effect]"},
		{err: true, text: "seed 3 produced no result"},
		{err: true, text: "unbugged seed 4 not clean: s / [v]"},
		{err: false, text: "seed 4 nosync caught: [c]"},
		{err: true, text: "unbugged seed 5: boom"},
		{err: true, text: "nosync seed 5: boom"},
		{err: true, text: "seed 6 produced no result"},
	}
	if len(lines) != len(want) {
		t.Fatalf("rateTally: %d lines, want %d: %+v", len(lines), len(want), lines)
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Errorf("rateTally line %d: %+v, want %+v", i, lines[i], want[i])
		}
	}
	if caught != 2 || dirty != 1 || errs != 4 {
		t.Errorf("rateTally: caught %d, dirty %d, errs %d, want 2, 1, 4", caught, dirty, errs)
	}
}

// TestCompareArmDistinct pins the determinism helpers on synthetic arms:
// equal arms agree, each differing field disagrees, and a duplicate hash is
// named wherever it sits (first and last, a seed's own two arms, behind an
// errored arm).
func TestCompareArmDistinct(t *testing.T) {
	base := armRes{bad: true, ok: false, violations: []checker.Violation{checker.NewViolation("v")}, hash: "h1"}
	if d := compareArm(base, base); d != "" {
		t.Errorf("equal arms disagree: %s", d)
	}
	for name, other := range map[string]armRes{
		"hash":       {bad: true, ok: false, violations: []checker.Violation{checker.NewViolation("v")}, hash: "h2"},
		"violations": {bad: true, ok: false, violations: []checker.Violation{checker.NewViolation("w")}, hash: "h1"},
		"bad":        {bad: false, ok: false, violations: []checker.Violation{checker.NewViolation("v")}, hash: "h1"},
		"ok":         {bad: true, ok: true, violations: []checker.Violation{checker.NewViolation("v")}, hash: "h1"},
		"no hash":    {bad: true, ok: false, violations: []checker.Violation{checker.NewViolation("v")}, hash: ""},
	} {
		if d := compareArm(base, other); d == "" {
			t.Errorf("%s: arms agree though they differ", name)
		}
	}
	if d := compareArm(base, armRes{runErr: fmt.Errorf("boom")}); d == "" {
		t.Error("an errored arm agrees with a verdict arm")
	}
	// summary and classes describe a verdict the key already names, so they
	// must not make two same-verdict arms disagree.
	for name, other := range map[string]armRes{
		"summary": {bad: true, ok: false, violations: []checker.Violation{checker.NewViolation("v")}, hash: "h1", summary: "s"},
		"classes": {bad: true, ok: false, violations: []checker.Violation{checker.NewViolation("v")}, hash: "h1", classes: []string{"c"}},
	} {
		if d := compareArm(base, other); d != "" {
			t.Errorf("%s: arms disagree though their key is the same: %s", name, d)
		}
	}
	// mk builds a seed whose two arms have distinct hashes; two mk calls with
	// the same argument collide on the clean arm, and with different
	// arguments nothing collides (the "#" suffix never equals an argument).
	mk := func(h string) seedRes {
		return seedRes{done: true, clean: armRes{hash: h}, bugged: armRes{hash: h + "#"}}
	}
	if d := distinctHashes([]seedRes{mk("a"), mk("a"), mk("b")}); d == "" {
		t.Error("duplicate clean-hash pair (middle) not reported")
	}
	if d := distinctHashes([]seedRes{mk("a"), mk("a'"), mk("a")}); d == "" {
		t.Error("duplicate clean-hash pair (first and last) not reported")
	}
	if d := distinctHashes([]seedRes{mk("a"), mk("a'"), mk("b")}); d != "" {
		t.Errorf("distinct hashes reported as duplicate: %s", d)
	}
	dup := mk("a")
	dup.bugged = armRes{hash: "a"}
	if d := distinctHashes([]seedRes{mk("b"), dup}); d == "" {
		t.Error("a seed's two arms sharing a hash not reported")
	}
	// Fail closed on errored arms: a run error is not a hash, so it must
	// itself fail the count (every one of the runs is counted), never be
	// skipped as excused — otherwise a regression that errors every run
	// passes the check vacuously.
	errored := seedRes{done: true, clean: armRes{runErr: fmt.Errorf("boom")}, bugged: armRes{runErr: fmt.Errorf("boom")}}
	if d := distinctHashes([]seedRes{mk("a"), errored, mk("b")}); d == "" {
		t.Error("an errored arm must fail the hash count, not be skipped")
	}
	if d := distinctHashes([]seedRes{mk("a"), errored, mk("a")}); d == "" {
		t.Error("errored arms must not excuse a duplicate hash")
	}
	if d := distinctHashes([]seedRes{mk("a"), {done: false}, mk("b")}); d == "" {
		t.Error("a seed without a result must fail the hash count")
	}
	// A lone arm without a hash must itself fail the count (the deciding seed
	// in the middle): with the empty-hash check dropped, "" collides with
	// nothing and the pass would look clean.
	nohash := []seedRes{mk("a"), mk("b"), mk("c")}
	nohash[1].clean = armRes{bad: true, ok: false, violations: []checker.Violation{checker.NewViolation("v")}}
	if d, want := distinctHashes(nohash), "seed 2 unbugged produced no trace hash"; d != want {
		t.Errorf("a lone missing hash = %q, want %q", d, want)
	}
}

// TestCompareRuns pins the determinism walk on synthetic passes: agreeing
// passes produce no message (a nil first pass is the test's first arm), the
// deciding seed sits in the middle (harness checklist item 16: a walk that
// keeps only the first or last seed misses it), and a run error is a message
// even when both passes errored the same way — a run error is never "equal"
// to another run error, so a regression that fails every run fails the check
// instead of passing vacuously.
func TestCompareRuns(t *testing.T) {
	mk := func(h string) seedRes {
		return seedRes{done: true, clean: armRes{bad: true, ok: false, violations: []checker.Violation{checker.NewViolation("v")}, hash: h}, bugged: armRes{bad: true, hash: h + "#"}}
	}
	a := []seedRes{mk("a"), mk("b"), mk("c")}
	if diffs := compareRuns(nil, a); len(diffs) != 0 {
		t.Errorf("nil first pass reported: %q", diffs)
	}
	if diffs := compareRuns(a, a); len(diffs) != 0 {
		t.Errorf("equal passes disagree: %q", diffs)
	}
	b := append([]seedRes{}, a...)
	b[1] = mk("b2") // the deciding seed in the middle
	if diffs := compareRuns(a, b); len(diffs) == 0 {
		t.Error("a differing middle seed not reported")
	}
	e := append([]seedRes{}, a...)
	e[1] = seedRes{done: true, clean: armRes{runErr: fmt.Errorf("boom")}, bugged: armRes{runErr: fmt.Errorf("boom")}}
	if diffs := compareRuns(e, e); len(diffs) == 0 {
		t.Error("the same run error on both passes passed as agreement")
	}
	if diffs := compareRuns(a, e); len(diffs) == 0 {
		t.Error("a run error against a verdict not reported")
	}
	m := append([]seedRes{}, a...)
	m[1] = seedRes{}
	if got := noResultSeeds(m); len(got) != 1 || got[0] != "seed 2 produced no result" {
		t.Errorf("noResultSeeds = %q, want [seed 2 produced no result]", got)
	}
	if got := noResultSeeds(a); len(got) != 0 {
		t.Errorf("noResultSeeds on a complete pass = %q, want none", got)
	}
	if diffs := compareRuns(m, a); len(diffs) == 0 {
		t.Error("a seed without a result in one pass not reported")
	}
}

// TestCompareRunsCells pins compareRuns one cell at a time: for every seed i
// and arm k of a 4-seed pass, perturbing only cell (i,k) of the second pass —
// once by hash, once by a run error — must produce exactly one message, and
// that message must name seed i+1 and arm k (harness checklist items 14 and
// 16: a walk that keeps one arm, compares an arm with itself, stops at the
// first arm of a seed, or mislabels an arm, survives any test that perturbs
// both arms of its deciding seed). Two middle cells are pinned by exact text
// (which side each pass's outcome prints on, and that a one-sided run error
// is a run-error message, never a disagreement), and a seed whose two arms
// both move must report the unbugged arm first. This is also what kills the
// first-only and last-only seed mutants without relying on the nil-pass case.
func TestCompareRunsCells(t *testing.T) {
	mk := func(h string) seedRes {
		return seedRes{done: true, clean: armRes{bad: true, ok: false, violations: []checker.Violation{checker.NewViolation("v")}, hash: h}, bugged: armRes{bad: true, hash: h + "#"}}
	}
	const n = 4
	base := make([]seedRes, n)
	for i := range base {
		base[i] = mk(string(rune('a' + i)))
	}
	checkEveryCell(t, base)
	// Middle cells pinned by exact text: which pass prints on which side, and
	// a one-sided run error reported as a run error, never as a disagreement.
	b := append([]seedRes{}, base...)
	b[1].bugged = armRes{bad: true, hash: "zz"}
	want := fmt.Sprintf("seed 2 nosync: parallelism 1 and 3 disagree:\npar 1: %s\n par 3: %s", armKey(base[1].bugged), armKey(b[1].bugged))
	if diffs := compareRuns(base, b); len(diffs) != 1 || diffs[0] != want {
		t.Errorf("nosync hash cell: diffs = %q, want exactly [%q]", diffs, want)
	}
	e := append([]seedRes{}, base...)
	e[2].clean = armRes{runErr: fmt.Errorf("boom")}
	if diffs := compareRuns(base, e); len(diffs) != 1 || diffs[0] != "seed 3 unbugged: run error, never equal to another outcome: <nil> / boom" {
		t.Errorf("unbugged runErr cell: diffs = %q, want the one-sided run-error message", diffs)
	}
	// A seed whose two arms both move reports the unbugged arm first: the
	// walk's arm order is part of the report.
	both := append([]seedRes{}, base...)
	both[1].clean = armRes{bad: true, ok: false, violations: []checker.Violation{checker.NewViolation("v")}, hash: "zz"}
	both[1].bugged = armRes{runErr: fmt.Errorf("boom")}
	diffs := compareRuns(base, both)
	if len(diffs) != 2 || !strings.Contains(diffs[0], "seed 2 unbugged") || !strings.Contains(diffs[1], "seed 2 nosync: run error") {
		t.Errorf("both arms moved: diffs = %q, want the unbugged disagreement first, then the nosync run error", diffs)
	}
	// A run error never ends the walk: the same seed's other arm, and later
	// seeds, are still reported (the runErr branch continues, never breaks —
	// a break there would drop every message after the first run error).
	sameSeed := append([]seedRes{}, base...)
	sameSeed[1].clean = armRes{runErr: fmt.Errorf("boom")}
	sameSeed[1].bugged = armRes{bad: true, hash: "zz"}
	if diffs := compareRuns(base, sameSeed); len(diffs) != 2 ||
		!strings.Contains(diffs[0], "seed 2 unbugged: run error") || !strings.Contains(diffs[1], "seed 2 nosync") {
		t.Errorf("arms after a run error: diffs = %q, want seed 2's run error and its nosync disagreement", diffs)
	}
	laterSeed := append([]seedRes{}, base...)
	laterSeed[1].clean = armRes{runErr: fmt.Errorf("boom")}
	laterSeed[2].bugged = armRes{bad: true, hash: "zz"}
	if diffs := compareRuns(base, laterSeed); len(diffs) != 2 ||
		!strings.Contains(diffs[0], "seed 2 unbugged: run error") || !strings.Contains(diffs[1], "seed 3 nosync") {
		t.Errorf("seeds after a run error: diffs = %q, want seed 2's run error and seed 3's disagreement", diffs)
	}
}

// checkEveryCell perturbs each cell of base (every seed, both arms, both
// passes) by a hash change and by a run error, and requires exactly one
// message for it, naming that seed and arm with the right message kind.
func checkEveryCell(t *testing.T, base []seedRes) {
	t.Helper()
	n := len(base)
	for i := 0; i < n; i++ {
		for _, arm := range []struct {
			name string                 // the arm's label, as the message must name it
			get  func(seedRes) armRes   // the arm's cell in a pass
			set  func(*seedRes, armRes) // writes the perturbed outcome into the cell
		}{
			{"unbugged", func(s seedRes) armRes { return s.clean }, func(s *seedRes, a armRes) { s.clean = a }},
			{"nosync", func(s seedRes) armRes { return s.bugged }, func(s *seedRes, a armRes) { s.bugged = a }},
		} {
			for _, how := range []struct {
				name string              // the perturbation, for the failure message
				res  func(armRes) armRes // the perturbed outcome: only the hash changes, or the arm errors before a verdict
				kind string              // the message kind it must produce: a disagreement, or a run error (never reported as a disagreement)
			}{
				{"hash", func(a armRes) armRes { c := a; c.hash = "zz"; return c }, "parallelism 1 and 3 disagree"},
				{"run error", func(a armRes) armRes { return armRes{runErr: fmt.Errorf("boom")} }, "run error"},
			} {
				// Each cell is perturbed in each pass: the run-error guard and
				// the comparison read both sides, so a check of one pass only
				// would let a guard that ignores the other pass through.
				for _, pass := range []string{"first", "second"} {
					b := append([]seedRes{}, base...)
					arm.set(&b[i], how.res(arm.get(base[i])))
					x, y := base, b
					if pass == "first" {
						x, y = b, base
					}
					diffs := compareRuns(x, y)
					want := fmt.Sprintf("seed %d %s: %s", i+1, arm.name, how.kind)
					if len(diffs) != 1 || !strings.HasPrefix(diffs[0], want) {
						t.Errorf("perturbing the %s of seed %d %s in the %s pass: diffs = %q, want exactly one message starting %q", how.name, i+1, arm.name, pass, diffs, want)
					}
				}
			}
		}
	}
}

// TestNosyncOpts pins the nosync arm's options without a guest: nosyncOpts
// switches on exactly the nosync bug and changes nothing else. A mutant that
// drops the bug would run the bugged arm unbugged, and only the 12-minute
// rate run (or the 8-minute determinism run) would notice.
func TestNosyncOpts(t *testing.T) {
	o := canaryOpts(t)
	o.Bugs = ""
	b := nosyncOpts(o)
	if b.Bugs != "nosync" {
		t.Fatalf("nosyncOpts: Bugs = %q, want %q", b.Bugs, "nosync")
	}
	o.Bugs = "nosync"
	if !reflect.DeepEqual(b, o) {
		t.Errorf("nosyncOpts changed a field beside Bugs: %+v vs %+v", b, o)
	}
}

// TestRunSeed pins runSeed's arm wiring without a guest: the clean arm runs
// with the caller's options and the bugged arm with the nosync bug switched
// on, each recorded in its own slot, and each arm's result lands in its own
// field of the seed (harness checklist item 14: a mutant that gives the
// bugged arm the plain options, or swaps the two arms, runs the canary
// unbugged, and only the gated 12-22 minute rate run would notice).
func TestRunSeed(t *testing.T) {
	o := canaryOpts(t)
	o.Bugs = ""
	// The check below is only as strong as o is far from the zero value: an
	// arm handed sim.RaftOptions{} must differ from o in more than Bugs.
	if zero := (sim.RaftOptions{}); reflect.DeepEqual(o, zero) || reflect.DeepEqual(nosyncOpts(o), nosyncOpts(zero)) {
		t.Fatalf("canaryOpts is the zero Options; TestRunSeed could not tell the caller's options from none")
	}
	wantClean, wantBugged := o, nosyncOpts(o) // copies taken before the call, so an arm that edits its options in place cannot move them
	type call struct {
		seed uint64          // the seed runSeed passed to the arm
		o    sim.RaftOptions // the whole options runSeed passed to the arm, clean or nosync
	}
	var calls []call // every arm call, in call order, with the whole options it got
	arm := func(seed uint64, o sim.RaftOptions) armRes {
		calls = append(calls, call{seed, o})
		return armRes{hash: fmt.Sprintf("%d:%s", seed, o.Bugs)}
	}
	r := runSeed(7, o, arm)
	// The whole call, not one field: an arm that dropped or replaced the
	// caller's options (guest, schedule, faults) or its seed must fail here,
	// not only in the gated 22-minute rate row.
	if len(calls) != 2 || !reflect.DeepEqual(calls[0], call{7, wantClean}) || !reflect.DeepEqual(calls[1], call{7, wantBugged}) {
		t.Fatalf("runSeed arm calls = %+v, want [{7 o} {7 nosyncOpts(o)}] (clean, then nosync, each with the caller's whole options)", calls)
	}
	if !r.done || r.clean.hash != "7:" || r.bugged.hash != "7:nosync" {
		t.Errorf("runSeed slots: clean %q, bugged %q, done %v; want 7: and 7:nosync", r.clean.hash, r.bugged.hash, r.done)
	}
}

// fakeReporter records what reportLines passed through each sink.
type fakeReporter struct {
	errs []string // the formatted lines Errorf got, in order; empty = no line failed the test through the fake
	logs []string // the formatted lines Logf got, in order; empty = no information line was logged
}

func (f *fakeReporter) Errorf(format string, args ...any) {
	f.errs = append(f.errs, fmt.Sprintf(format, args...))
}
func (f *fakeReporter) Logf(format string, args ...any) {
	f.logs = append(f.logs, fmt.Sprintf(format, args...))
}

// TestReportLines pins the dispatch of report lines without a guest: an err
// line fails the test through Errorf, an information line only logs. The
// deciding (err) line sits in the middle (harness checklist item 16): a
// mutant that downgrades failures to logs passes every other test, because a
// clean canary run produces no failing line to lose.
func TestReportLines(t *testing.T) {
	lines := []rateLine{
		{err: false, text: "seed 2 nosync caught: [ack-without-effect]"},
		{err: true, text: "unbugged seed 3 not clean: s / [v]"},
		{err: false, text: "seed 3 nosync caught: [c]"},
	}
	var f fakeReporter
	reportLines(&f, lines)
	if len(f.errs) != 1 || f.errs[0] != lines[1].text {
		t.Errorf("Errorf got %q, want exactly [%q]", f.errs, lines[1].text)
	}
	if len(f.logs) != 2 || f.logs[0] != lines[0].text || f.logs[1] != lines[2].text {
		t.Errorf("Logf got %q, want [%q %q]", f.logs, lines[0].text, lines[2].text)
	}
}

// TestRunArmError pins runArm's error path without a guest run: a sched the
// badger guest cannot honour is refused by scenario.Run before any run, and
// runArm must carry that in armRes.runErr (the rate test then reports it; a
// worker never calls t.Fatal).
func TestRunArmError(t *testing.T) {
	o := canaryOpts(t)
	o.Sched = "fifo" // the guest is built without the sched set, so this cannot be honoured
	a := runArm(1, o)
	if a.runErr == nil {
		t.Fatal("runArm reported no error for a sched the guest cannot honour")
	}
	if a.bad || a.ok || a.hash != "" {
		t.Errorf("runArm filled a verdict beside the error: %+v", a)
	}
}

// TestArmOK is the product of {a kit violation, none} x {a kit inconclusive
// reason (host bound, unreadable, vacuous), none} x {an adapter violation,
// none} x {an adapter warning, none} fed to armVerdict, then each unbugged arm
// through the rate tally: every row but the clean one must be a dirty
// (failing) seed. The rows with only a warning, or only a kit inconclusive
// reason, are the ones that read ok before, and their line must name the
// reason.
func TestArmOK(t *testing.T) {
	const warn = "inconclusive: restart failed under injected EIO"
	viol := checker.NewViolation("ack-without-effect: \"k7\" (scope \"badger\") acknowledged")
	for _, inc := range []struct {
		name   string                // the reason's kind; "" = the kit report carries none
		reason string                // the reason the kit report carries; "" = none
		set    func(*checker.Report) // adds reason to the kit report; nil = none
	}{
		{"", "", nil},
		{"host bound", "host bound: memcap ended n0", func(k *checker.Report) { k.HostBound = []string{"host bound: memcap ended n0"} }},
		{"unreadable", "client line does not parse", func(k *checker.Report) { k.Unreadable = []string{"client line does not parse"} }},
		{"vacuous", "no client op ran", func(k *checker.Report) { k.Vacuous = []string{"no client op ran"} }},
	} {
		for mask := 0; mask < 8; mask++ {
			kit, bad, warned := mask&1 != 0, mask&2 != 0, mask&4 != 0
			name := fmt.Sprintf("kit violation=%v, kit inconclusive=%q, adapter violation=%v, warning=%v", kit, inc.name, bad, warned)
			out := &scenario.Outcome{Result: &host.Result{}, Report: &checker.Report{}}
			r := &check.Report{}
			if kit {
				out.Report.Violations = []checker.Violation{viol}
			}
			if inc.set != nil {
				inc.set(out.Report)
				if !kit && (out.Bad() || len(out.Report.Inconclusive()) == 0) {
					t.Fatalf("%s: Bad()=%v Inconclusive()=%q, want an inconclusive kit report with no violation", name, out.Bad(), out.Report.Inconclusive())
				}
			}
			if bad {
				r.Violations = []checker.Violation{viol}
			}
			if warned {
				r.Warnings = []string{warn}
			}
			want := !kit && inc.set == nil && !bad && !warned
			a := armVerdict(out, r)
			if a.ok != want {
				t.Errorf("%s: armVerdict ok = %v, want %v", name, a.ok, want)
			}
			lines, _, dirty, _ := rateTally([]seedRes{{done: true, clean: a}})
			if want {
				if dirty != 0 {
					t.Errorf("%s: a clean unbugged arm tallied dirty: lines=%+v", name, lines)
				}
				continue
			}
			if dirty != 1 || len(lines) != 1 || !lines[0].err {
				t.Errorf("%s: dirty=%d lines=%+v, want one failing line", name, dirty, lines)
				continue
			}
			if !kit && !bad && warned && !strings.Contains(lines[0].text, "INCONCLUSIVE: "+warn) {
				t.Errorf("%s: line %q does not name the warning", name, lines[0].text)
			}
			if !kit && inc.set != nil && !strings.Contains(lines[0].text, "kit INCONCLUSIVE: "+inc.reason) {
				t.Errorf("%s: line %q does not name the kit reason", name, lines[0].text)
			}
		}
	}
}
