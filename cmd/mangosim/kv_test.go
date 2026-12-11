package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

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
	seed     uint64   // the run's seed
	nodes    int      // the run's node count
	diverged bool     // whether the finished trace diverges
	memCap   []string // the run's Result.MemCapHit
}

// kvTrace returns a finished trace of nodes nodes that all print the same
// FINAL line; diverged makes it one node's line only, which needs nodes 2 or
// more to diverge.
func kvTrace(nodes int, diverged bool) []byte {
	if diverged {
		return []byte("0.0 n0.0  | FINAL x\n")
	}
	var b strings.Builder
	for i := 0; i < nodes; i++ {
		fmt.Fprintf(&b, "0.%d n%d.0  | FINAL x\n", i, i)
	}
	return []byte(b.String())
}

// kvTally decides the bare mode's exit code from built run results: a seed
// with a MemCapHit is reported whether or not it diverged, a sweep lists the
// capped seeds ascending and once each (exit 0), one run exits 2, a -mem 0
// hit (the 4 GiB limit) is reported the same way, and a tally with no hit
// prints nothing and exits 0, diverged or not.
func TestKVTally(t *testing.T) {
	const one = "mangosim: the guest memory cap (-mem 8 MiB; 0 = the 4 GiB wasm limit) ended a guest; a host bound, not the guest, so this is not a result (exit 2)\n"
	hit := func(n ...string) kvRun { return kvRun{nodes: 3, memCap: n} }
	var mixed []kvRun // seeds 1..10, 9, 2 and 5 capped (5 twice), added out of order, 3 and 9 diverged
	for _, s := range []uint64{9, 1, 2, 10, 5, 3, 4, 8, 6, 7} {
		r := kvRun{seed: s, nodes: 3, diverged: s == 3 || s == 9}
		switch s {
		case 9, 2:
			r.memCap = []string{"n1.0"}
		case 5:
			r.memCap = []string{"n0.0", "n0.1"}
		}
		mixed = append(mixed, r)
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
		{"capped, not diverged", []kvRun{hit("n1.0")}, false, 8, 2, "memory cap: n1.0\n" + one, "[]"},
		{"capped and diverged", []kvRun{{seed: 1, nodes: 3, diverged: true, memCap: []string{"n2.0"}}}, false, 8, 2, "memory cap: n2.0\n" + one, "[1]"},
		{"diverged, not capped", []kvRun{{seed: 1, nodes: 3, diverged: true}}, false, 8, 0, "", "[1]"},
		{"hit at -mem 0", []kvRun{hit("n0.0")}, false, 0, 2, "memory cap: n0.0\nmangosim: the guest memory cap (-mem 0 MiB; 0 = the 4 GiB wasm limit) ended a guest; a host bound, not the guest, so this is not a result (exit 2)\n", "[]"},
		{"two reasons, one run", []kvRun{{seed: 4, nodes: 3, memCap: []string{"n2.0", "n2.1"}}}, false, 8, 2, "memory cap: n2.0\nmemory cap: n2.1\n" + one, "[]"},
		{"two reasons, sweep", []kvRun{{seed: 1, nodes: 3}, {seed: 4, nodes: 3, memCap: []string{"n2.0", "n2.1"}}}, true, 8, 0, "memory cap: seeds=1 [4]\nmangosim: the guest memory cap (-mem 8 MiB; 0 = the 4 GiB wasm limit) ended a guest in 1 of 2 seeds; those seeds are inconclusive, not results (exit 0, as a sweep with no capped seed does)\n", "[]"},
		{"two nodes, converged", []kvRun{{seed: 1, nodes: 2}}, false, 8, 0, "", "[]"},
		{"two nodes, one FINAL", []kvRun{{seed: 1, nodes: 2, diverged: true}}, false, 8, 0, "", "[1]"},
	} {
		tl := &kvTally{}
		for _, r := range tc.runs {
			res := host.Result{Trace: kvTrace(r.nodes, r.diverged), Nodes: r.nodes, MemCapHit: r.memCap}
			tl.add(r.seed, &res)
		}
		var se bytes.Buffer
		rc := tl.exit(&se, tc.memMiB, tc.sweep)
		if d := fmt.Sprint(tl.sortedDiverged()); rc != tc.rc || se.String() != tc.stderr || d != tc.diverged {
			t.Errorf("%s: rc=%d, want %d; diverged %s, want %s\nstderr:\n%s\nwant:\n%s", tc.name, rc, tc.rc, d, tc.diverged, se.String(), tc.stderr)
		}
	}
}

// TestFinals is the parser's shape and boundary table, the same one as
// host/finals_test.go and sim/finals_test.go.
func TestFinals(t *testing.T) {
	for _, tc := range []struct {
		name  string         // the row, named in a failure
		trace string         // the finished trace
		nodes int            // the run's node count
		want  map[int]string // the last FINAL line per node
		div   bool           // whether the nodes diverged
	}{
		{"last line wins", "0.0 n0.0  | FINAL a\n0.1 n0.0  | FINAL b\n", 1, map[int]string{0: "b"}, false},
		{"a restart's line wins", "0.0 n0.0  | FINAL a\n0.1 n0.1  | FINAL b\n", 1, map[int]string{0: "b"}, false},
		{"a node with no line diverges", "0.0 n0.0  | FINAL x\n", 2, map[int]string{0: "x"}, true},
		{"empty payload", "0.0 n0.0  | FINAL \n", 1, map[int]string{0: ""}, false},
		{"child process skipped", "0.0 n0.0  | FINAL x\n0.1 n0.0/p4  | FINAL y\n", 1, map[int]string{0: "x"}, false},
		{"child only is no FINAL", "0.0 n0.0/p4  | FINAL y\n", 1, map[int]string{}, true},
		{"plain node without incarnation", "0.0 n0  | FINAL x\n", 1, map[int]string{0: "x"}, false},
		{"XFINAL without the pipe", "0.0 n0.0 XFINAL x\n", 1, map[int]string{}, true},
		{"nodes-1 FINALs diverge", "0.0 n0.0  | FINAL x\n", 2, map[int]string{0: "x"}, true},
		{"nodes FINALs converge", "0.0 n0.0  | FINAL x\n0.1 n1.0  | FINAL x\n", 2, map[int]string{0: "x", 1: "x"}, false},
		{"nodes+1 FINALs diverge", "0.0 n0.0  | FINAL x\n0.1 n1.0  | FINAL x\n0.2 n2.0  | FINAL x\n", 2, map[int]string{0: "x", 1: "x", 2: "x"}, true},
		{"all equal at three nodes", "0.0 n0.0  | FINAL x\n0.1 n1.0  | FINAL x\n0.2 n2.0  | FINAL x\n", 3, map[int]string{0: "x", 1: "x", 2: "x"}, false},
		{"divergence at the last node", "0.0 n0.0  | FINAL x\n0.1 n1.0  | FINAL x\n0.2 n2.0  | FINAL y\n", 3, map[int]string{0: "x", 1: "x", 2: "y"}, true},
		{"divergence at node 1 only", "0.0 n0.0  | FINAL x\n0.1 n1.0  | FINAL y\n0.2 n2.0  | FINAL x\n", 3, map[int]string{0: "x", 1: "y", 2: "x"}, true},
		{"node 0 differs from the equal others", "0.0 n0.0  | FINAL x\n0.1 n1.0  | FINAL y\n0.2 n2.0  | FINAL y\n", 3, map[int]string{0: "x", 1: "y", 2: "y"}, true},
		{"carriage return stays in the payload", "0.0 n0.0  | FINAL x\r\n", 1, map[int]string{0: "x\r"}, false},
		{"one node", "0.0 n0.0  | FINAL x\n", 1, map[int]string{0: "x"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, div := finals([]byte(tc.trace), tc.nodes)
			if !reflect.DeepEqual(got, tc.want) || div != tc.div {
				t.Fatalf("finals(%q, %d) = %v, %v; want %v, %v", tc.trace, tc.nodes, got, div, tc.want, tc.div)
			}
		})
	}
}

// TestPrintFinals pins the exact bytes of the bare mode's FINAL lines, for
// node counts 2 and 3 and a node that printed no line.
func TestPrintFinals(t *testing.T) {
	trace := []byte("0.0 n0.0  | FINAL a\n0.1 n1.0  | FINAL b\n0.2 n2.0  | FINAL b\n")
	for _, tc := range []struct {
		nodes int    // the run's node count
		want  string // the exact output
	}{
		{2, "  n0 FINAL a\n  n1 FINAL b\n"},
		{3, "  n0 FINAL a\n  n1 FINAL b\n  n2 FINAL b\n"},
		{4, "  n0 FINAL a\n  n1 FINAL b\n  n2 FINAL b\n  n3 FINAL \n"},
	} {
		var b bytes.Buffer
		printFinals(&b, trace, tc.nodes)
		if b.String() != tc.want {
			t.Errorf("printFinals(nodes=%d) = %q, want %q", tc.nodes, b.String(), tc.want)
		}
	}
}

// TestKVRowBad pins bench's kv bad column: it reads the finished trace with
// the run's own node count.
func TestKVRowBad(t *testing.T) {
	if kvRowBad(&host.Result{Trace: kvTrace(2, false), Nodes: 2}) {
		t.Error("a converged two-node trace reported bad")
	}
	if !kvRowBad(&host.Result{Trace: kvTrace(2, true), Nodes: 2}) {
		t.Error("a diverged two-node trace reported not bad")
	}
}

// kvNodesConfig is the bare mode's config for one seed, built as kvMain's mk
// builds it: nodes as given (0 = host.Run's default, 3).
func kvNodesConfig(seed uint64, nodes int, stop time.Duration, fixed bool) host.Config {
	args := func(id int) []string {
		a := []string{"-id", fmt.Sprint(id), "-mode", "kv", "-bench", "2000"}
		if fixed {
			a = append(a, "-fixed")
		}
		return a
	}
	return host.Config{
		RunSpec: host.RunSpec{Crash: host.CrashOff, Seed: seed, Nodes: nodes, StopAt: stop, Net: host.DefaultNet(), Args: args},
		Harness: host.Harness{Fast: true},
	}
}

// kvNodesWasm builds the kv guest and returns its bytes.
func kvNodesWasm(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(goldenKVWasm(t))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestKVOneNodesDefault pins kvOne at -nodes 0, the golden main/legacy-run
// case: host.Run defaults the run to 3 nodes, so the seed line says
// diverged=true and three FINAL lines print (the guest dumps at 8s, after
// the 2s stop). Reading the caller's cfg.Nodes (0) would report converged
// and print no FINAL lines.
func TestKVOneNodesDefault(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and runs it")
	}
	wasm := kvNodesWasm(t)
	var out bytes.Buffer
	if _, err := kvOne(&out, wasm, kvNodesConfig(1, 0, 2*time.Second, false), "", true); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "diverged=true") {
		t.Errorf("-nodes 0: stdout has no diverged=true:\n%s", got)
	}
	if n := strings.Count(got, " FINAL "); n != 3 {
		t.Errorf("-nodes 0: %d FINAL lines, want 3:\n%s", n, got)
	}
	for _, want := range []string{"  n0 FINAL \n", "  n1 FINAL \n", "  n2 FINAL \n"} {
		if !strings.Contains(got, want) {
			t.Errorf("-nodes 0: stdout lacks %q:\n%s", want, got)
		}
	}
}

// TestKVOneNodesTwo pins kvOne's printed verdict at -nodes 2: the two nodes
// print the same FINAL line (the guest dumps at 8s, the run stops at 10s),
// so the run converges. A literal 3 compares the two FINAL lines with three
// and reports diverged=true.
func TestKVOneNodesTwo(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and runs it")
	}
	wasm := kvNodesWasm(t)
	var out bytes.Buffer
	if _, err := kvOne(&out, wasm, kvNodesConfig(1, 2, 10*time.Second, true), "", true); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "diverged=false") {
		t.Errorf("-nodes 2, both nodes print the same FINAL line: stdout has no diverged=false:\n%s", got)
	}
	if n := strings.Count(got, " FINAL "); n != 2 {
		t.Errorf("-nodes 2: %d FINAL lines, want 2:\n%s", n, got)
	}
	if strings.Contains(got, "n2 FINAL") {
		t.Errorf("-nodes 2: stdout has a node 2 line:\n%s", got)
	}
}

// TestKVSweepNodesDefault pins kvSweep at -nodes 0 to the -nodes 3 sweep:
// host.Run defaults 0 to 3, so every seed's trace hash is identical and the
// diverged list is the same. Reading the caller's cfg.Nodes (0) would call
// every seed diverged (three FINAL lines at the 8s dump against 0 nodes)
// instead of the -nodes 3 verdict.
func TestKVSweepNodesDefault(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and sweeps")
	}
	wasm := kvNodesWasm(t)
	dir := t.TempDir()
	run := func(nodes int) (map[uint64]string, []uint64) {
		hs := filepath.Join(dir, fmt.Sprintf("h%d.txt", nodes))
		mk := func(seed uint64) host.Config { return kvNodesConfig(seed, nodes, 30*time.Second, false) }
		tl, _, err := kvSweep(wasm, mk, 4, 1, hs)
		if err != nil {
			t.Fatalf("-nodes %d: %v", nodes, err)
		}
		b, err := os.ReadFile(hs)
		if err != nil {
			t.Fatalf("-nodes %d: %v", nodes, err)
		}
		hashes := map[uint64]string{}
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			var s uint64
			var h string
			if _, err := fmt.Sscan(line, &s, &h); err != nil {
				t.Fatalf("-nodes %d: hashes line %q: %v", nodes, line, err)
			}
			hashes[s] = h
		}
		return hashes, tl.sortedDiverged()
	}
	h0, d0 := run(0)
	h3, d3 := run(3)
	if !reflect.DeepEqual(h0, h3) {
		t.Errorf("-nodes 0 trace hashes differ from -nodes 3:\n0: %v\n3: %v", h0, h3)
	}
	if !reflect.DeepEqual(d0, d3) {
		t.Errorf("-nodes 0 diverged %v, -nodes 3 diverged %v", d0, d3)
	}
}
