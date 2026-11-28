package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shard"
)

// kvCLI runs the built mangosim binary in the bare mode (no command) with
// args and returns its exit code, stdout and stderr (R26).
func kvCLI(t *testing.T, bin string, args ...string) (int, string, string) {
	t.Helper()
	c := exec.Command(bin, args...)
	var so, se bytes.Buffer
	c.Stdout, c.Stderr = &so, &se
	rc := 0
	if err := c.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("mangosim %v: %v", args, err)
		}
		rc = ee.ExitCode()
	}
	return rc, so.String(), se.String()
}

// capLines returns stderr's "memory cap: " lines, sorted, and whether its
// last line is the bare mode's "mangosim: the guest memory cap (" line.
func capLines(stderr string) ([]string, bool) {
	var caps []string
	lines := strings.Split(strings.TrimSuffix(stderr, "\n"), "\n")
	for _, l := range lines {
		if strings.HasPrefix(l, shard.MemCapPrefix) {
			caps = append(caps, l)
		}
	}
	sort.Strings(caps)
	return caps, strings.HasPrefix(lines[len(lines)-1], "mangosim: the guest memory cap (")
}

// The bare mode (`mangosim -wasm kv.wasm`, the 3-node kv guest, -fixed)
// under -mem: a single run whose guest the cap ended exits 2 and names
// every capped incarnation on stderr, a sweep keeps exit 0 and lists its
// capped seeds as inconclusive; stdout keeps its lines either way, and an
// uncapped run is byte-for-byte the -mem 0 run with an empty stderr. The
// boundaries were measured on 2026-11-26 (the kv guest at -fixed, seeds
// 1..20): the module's minimum is 104 pages (6 MiB = 96 is under it,
// a start refusal), the run's peak 136 pages (8 MiB = 128 dies of a grow,
// 9 MiB = 144 runs clean); a toolchain bump that moves them fails the
// control rows, not passes silently.
func TestKVMemCapExit(t *testing.T) {
	bin, wasm := buildMangosim(t), goldenKVWasm(t)
	sha := regexp.MustCompile(`trace_sha256=([0-9a-f]+)`)
	const peak = "(measured: module minimum 104 pages, peak 136 pages; a moved boundary means a toolchain bump, re-measure)"
	var uncapped string // trace_sha256 of the -mem 0 row
	for _, tc := range []struct {
		name   string
		args   []string
		rc     int
		stdout []string // substrings stdout must hold
		caps   []string // the sorted "memory cap: " lines of stderr; nil = none
		empty  bool     // stderr must be empty
	}{
		{"no cap", []string{"-seed", "1", "-mem", "0"}, 0, []string{"seed=1 ", "diverged=false", "  n2 FINAL "}, nil, true},
		{"just over the peak", []string{"-seed", "1", "-mem", "9"}, 0, []string{"seed=1 ", "diverged=false"}, nil, true},
		{"just under the peak", []string{"-seed", "1", "-mem", "8"}, 2, []string{"seed=1 ", "  n0 FINAL ", "  n2 FINAL "}, []string{"memory cap: n0.0"}, false},
		{"grow refused, no OOM text", []string{"-seed", "1", "-mem", "7"}, 2, []string{"seed=1 ", "  n0 FINAL "}, []string{"memory cap: n0.0", "memory cap: n1.0", "memory cap: n2.0"}, false},
		{"under the module minimum", []string{"-seed", "1", "-mem", "6"}, 2, []string{"seed=1 ", "  n0 FINAL "}, []string{"memory cap: n0.0", "memory cap: n1.0", "memory cap: n2.0"}, false},
		{"sweep, none capped", []string{"-sweep", "3", "-j", "2", "-mem", "9"}, 0, []string{"sweep seeds=1..3 ", "diverged=0 []"}, nil, true},
		{"sweep, all capped by a grow", []string{"-sweep", "3", "-j", "2", "-mem", "8"}, 0, []string{"sweep seeds=1..3 ", "diverged=3 [1 2 3]"}, []string{"memory cap: seeds=3 [1 2 3]"}, false},
		{"sweep, all refused at start", []string{"-sweep", "3", "-j", "2", "-mem", "4"}, 0, []string{"sweep seeds=1..3 ", "diverged=3 [1 2 3]"}, []string{"memory cap: seeds=3 [1 2 3]"}, false},
	} {
		rc, so, se := kvCLI(t, bin, append([]string{"-wasm", wasm, "-fixed"}, tc.args...)...)
		caps, last := capLines(se)
		ok := rc == tc.rc && strings.Join(caps, "|") == strings.Join(tc.caps, "|")
		if tc.empty {
			ok = ok && se == ""
		} else {
			ok = ok && last
		}
		for _, s := range tc.stdout {
			ok = ok && strings.Contains(so, s)
		}
		if strings.HasPrefix(tc.args[0], "-sweep") && !tc.empty {
			ok = ok && strings.Contains(se, " ended a guest in 3 of 3 seeds; those seeds are inconclusive")
		}
		if m := sha.FindStringSubmatch(so); m != nil && tc.name == "no cap" {
			uncapped = m[1]
		} else if m != nil && tc.name == "just over the peak" {
			ok = ok && m[1] == uncapped
		}
		if !ok {
			t.Errorf("%s: mangosim %v: rc=%d, want %d; memory cap lines %q, want %q; stderr empty %v, want %v; stdout must hold %q %s\nstdout:\n%s\nstderr:\n%s",
				tc.name, tc.args, rc, tc.rc, caps, tc.caps, se == "", tc.empty, tc.stdout, peak, so, se)
		}
	}
}

// A capped run still writes its outputs: -trace of a single run that exits
// 2, -hashes of a sweep whose seeds are inconclusive.
func TestKVMemCapWritesOutputs(t *testing.T) {
	bin, wasm := buildMangosim(t), goldenKVWasm(t)
	dir := t.TempDir()
	tr, hs := filepath.Join(dir, "t.txt"), filepath.Join(dir, "h.txt")
	if rc, so, se := kvCLI(t, bin, "-wasm", wasm, "-fixed", "-seed", "1", "-mem", "6", "-trace", tr); rc != 2 {
		t.Errorf("-seed 1 -mem 6 -trace: rc=%d, want 2\nstdout:\n%s\nstderr:\n%s", rc, so, se)
	}
	if rc, so, se := kvCLI(t, bin, "-wasm", wasm, "-fixed", "-sweep", "2", "-j", "2", "-mem", "6", "-hashes", hs); rc != 0 || !strings.Contains(se, "memory cap: seeds=2 [1 2]") {
		t.Errorf("-sweep 2 -mem 6 -hashes: rc=%d, want 0 and the seeds listed\nstdout:\n%s\nstderr:\n%s", rc, so, se)
	}
	for _, p := range []string{tr, hs} {
		if b, err := os.ReadFile(p); err != nil || len(b) == 0 {
			t.Errorf("%s: %d bytes, %v; want written and non-empty", filepath.Base(p), len(b), err)
		}
	}
	if b, _ := os.ReadFile(hs); !regexp.MustCompile(`^1 [0-9a-f]{64}\n2 [0-9a-f]{64}\n$`).Match(b) {
		t.Errorf("-hashes: %q, want one 'seed trace_sha256' line per seed", b)
	}
}

// Every exit-2 return of kvMain except the -cache one (golden
// main/legacy-cache-error): one row per site, in source order. A row must
// reach its own site, so each one is clean up to it (a valid guest, no
// other bad flag) and asserts the site's own stderr text, an empty stdout
// (no run happened) and no cap line. A new `return 2` in kvMain needs a
// row here (R26); planting `return 0` at any one site fails its row.
func TestKVExit2Sites(t *testing.T) {
	bin, wasm := buildMangosim(t), goldenKVWasm(t)
	dir := t.TempDir()
	missing := filepath.Join(dir, "no", "such", "dir")
	notWasm := filepath.Join(dir, "not.wasm")
	if err := os.WriteFile(notWasm, []byte("this is not a wasm module\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		site string // the kvMain site the row reaches
		env  string // MANGOSIM_YIELD
		args []string
		want string // a substring of stderr
	}{
		{"-cpuprofile", "", []string{"-wasm", wasm, "-cpuprofile", filepath.Join(missing, "p.prof")}, "open " + filepath.Join(missing, "p.prof") + ": no such file or directory"},
		{"wasm read", "", []string{"-wasm", filepath.Join(missing, "g.wasm")}, "open " + filepath.Join(missing, "g.wasm") + ": no such file or directory"},
		{"-schedmode", "", []string{"-wasm", wasm, "-schedmode", "bogus"}, "-schedmode: "},
		{"yield env", "bogus", []string{"-wasm", wasm}, yieldEnv + ": yield \"bogus\""},
		{"-yield", "", []string{"-wasm", wasm, "-yield", "50"}, "-yield 50: the guest has no yield set"},
		{"single run, host.Run error", "", []string{"-wasm", notWasm, "-seed", "1"}, "not a wasm module"},
		{"sweep warm-up, host.Run error", "", []string{"-wasm", notWasm, "-sweep", "2", "-j", "2"}, "not a wasm module"},
	} {
		t.Run(tc.site, func(t *testing.T) {
			t.Setenv(yieldEnv, tc.env)
			rc, so, se := kvCLI(t, bin, tc.args...)
			t.Logf("mangosim %v: rc=%d\nstdout:\n%s\nstderr:\n%s", tc.args, rc, so, se)
			if rc != 2 || so != "" || !strings.Contains(se, tc.want) || strings.Contains(se, shard.MemCapPrefix) {
				t.Errorf("mangosim %v (%s): rc=%d, want 2; stdout %q, want empty; stderr must hold %q and no cap line\nstderr:\n%s", tc.args, tc.site, rc, so, tc.want, se)
			}
		})
	}
}

// The bare mode's one exit-2 site that is not a kvMain return: the seed
// run's host.Run error in kvSweep. The warm-up is always one node with no
// fault flag, so a config the host refuses only for the seed runs passes
// it: -nodes 1 -faults (-faults sets RandKills=1, which host.Config.check
// refuses on one node). The first seed's error must end the process with
// exit 2 and its text on stderr, before the sweep line and the -hashes file
// are written; with two workers the second may print its own error first.
// The same sweep without -nodes 1 -faults runs its two seeds and exits 0,
// so the error rows are not vacuous. Planting os.Exit(0), os.Exit(1) or a
// `return true` (go on with the next seed) at that site fails the rc of
// every error row.
func TestKVSweepSeedRunErrorExit(t *testing.T) {
	bin, wasm := buildMangosim(t), goldenKVWasm(t)
	const refused = "host: RandKills=1 has no follower to kill on 1 node(s): need at least 2 nodes\n"
	for _, tc := range []struct {
		name string
		args []string
		rc   int
		errs [2]int // the fewest and the most times stderr holds refused; nothing else may be on stderr
		ran  bool   // the sweep ran to its end: stdout holds its line and -hashes is written
	}{
		{"runs, one worker", []string{"-sweep", "2"}, 0, [2]int{0, 0}, true},
		{"runs, two workers", []string{"-sweep", "2", "-j", "2"}, 0, [2]int{0, 0}, true},
		{"seed run refused, one worker", []string{"-sweep", "2", "-nodes", "1", "-faults"}, 2, [2]int{1, 1}, false},
		{"seed run refused, two workers", []string{"-sweep", "2", "-j", "2", "-nodes", "1", "-faults"}, 2, [2]int{1, 2}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hs := filepath.Join(t.TempDir(), "h.txt")
			rc, so, se := kvCLI(t, bin, append([]string{"-wasm", wasm, "-fixed", "-hashes", hs}, tc.args...)...)
			t.Logf("mangosim -fixed -hashes h.txt %v: rc=%d\nstdout:\n%s\nstderr:\n%s", tc.args, rc, so, se)
			n := strings.Count(se, refused)
			_, statErr := os.Stat(hs)
			line := strings.Contains(so, "sweep seeds=1..2 ") // a refused sweep prints nothing
			ok := rc == tc.rc && n >= tc.errs[0] && n <= tc.errs[1] && strings.ReplaceAll(se, refused, "") == "" && line == tc.ran && (statErr == nil) == tc.ran
			if !tc.ran {
				ok = ok && so == ""
			}
			if !ok {
				t.Errorf("mangosim -fixed -hashes h.txt %v: rc=%d, want %d; stderr holds the refusal %d times, want %d..%d, and nothing else; stdout %q (the sweep line: want %v); -hashes written: %v, want %v\nstderr:\n%s",
					tc.args, rc, tc.rc, n, tc.errs[0], tc.errs[1], so, tc.ran, statErr == nil, tc.ran, se)
			}
		})
	}
}

// kvRun is one run fed to a kvTally in TestKVTally.
type kvRun struct {
	seed uint64      // the run's seed
	r    host.Result // only Diverged and MemCapHit are read
}

// kvTally decides the bare mode's exit code from built host.Result values:
// a seed with a MemCapHit is reported whether or not it diverged, a sweep
// lists the capped seeds ascending and once each (exit 0), one run exits 2,
// a -mem 0 hit (the 4 GiB limit) is reported the same way, and a tally with
// no hit prints nothing and exits 0, diverged or not.
func TestKVTally(t *testing.T) {
	const one = "mangosim: the guest memory cap (-mem 8 MiB; 0 = the 4 GiB wasm limit) ended a guest; a host bound, not the guest, so this is not a result (exit 2)\n"
	hit := func(n ...string) host.Result { return host.Result{MemCapHit: n} }
	var mixed []kvRun // seeds 1..10, 9, 2 and 5 capped (5 twice), added out of order, 3 and 9 diverged
	for _, s := range []uint64{9, 1, 2, 10, 5, 3, 4, 8, 6, 7} {
		r := host.Result{Diverged: s == 3 || s == 9}
		switch s {
		case 9, 2:
			r.MemCapHit = []string{"n1.0"}
		case 5:
			r.MemCapHit = []string{"n0.0", "n0.1"}
		}
		mixed = append(mixed, kvRun{s, r})
	}
	for _, tc := range []struct {
		name     string
		runs     []kvRun
		sweep    bool
		memMiB   int
		rc       int
		stderr   string // exact
		diverged string // fmt of sortedDiverged
	}{
		{"empty, one run", nil, false, 8, 0, "", "[]"},
		{"empty, sweep", nil, true, 8, 0, "", "[]"},
		{"mixed sweep", mixed, true, 8, 0, "memory cap: seeds=3 [2 5 9]\nmangosim: the guest memory cap (-mem 8 MiB; 0 = the 4 GiB wasm limit) ended a guest in 3 of 10 seeds; those seeds are inconclusive, not results (exit 0, as a sweep with no capped seed does)\n", "[3 9]"},
		{"capped, not diverged", []kvRun{{1, hit("n1.0")}}, false, 8, 2, "memory cap: n1.0\n" + one, "[]"},
		{"capped and diverged", []kvRun{{1, host.Result{Diverged: true, MemCapHit: []string{"n2.0"}}}}, false, 8, 2, "memory cap: n2.0\n" + one, "[1]"},
		{"diverged, not capped", []kvRun{{1, host.Result{Diverged: true}}}, false, 8, 0, "", "[1]"},
		{"hit at -mem 0", []kvRun{{1, hit("n0.0")}}, false, 0, 2, "memory cap: n0.0\nmangosim: the guest memory cap (-mem 0 MiB; 0 = the 4 GiB wasm limit) ended a guest; a host bound, not the guest, so this is not a result (exit 2)\n", "[]"},
		{"two reasons, one run", []kvRun{{4, hit("n2.0", "n2.1")}}, false, 8, 2, "memory cap: n2.0\nmemory cap: n2.1\n" + one, "[]"},
		{"two reasons, sweep", []kvRun{{1, host.Result{}}, {4, hit("n2.0", "n2.1")}}, true, 8, 0, "memory cap: seeds=1 [4]\nmangosim: the guest memory cap (-mem 8 MiB; 0 = the 4 GiB wasm limit) ended a guest in 1 of 2 seeds; those seeds are inconclusive, not results (exit 0, as a sweep with no capped seed does)\n", "[]"},
	} {
		tl := &kvTally{}
		for _, r := range tc.runs {
			tl.add(r.seed, &r.r)
		}
		var se bytes.Buffer
		rc := tl.exit(&se, tc.memMiB, tc.sweep)
		if d := fmt.Sprint(tl.sortedDiverged()); rc != tc.rc || se.String() != tc.stderr || d != tc.diverged {
			t.Errorf("%s: rc=%d, want %d; diverged %s, want %s\nstderr:\n%s\nwant:\n%s", tc.name, rc, tc.rc, d, tc.diverged, se.String(), tc.stderr)
		}
	}
}
