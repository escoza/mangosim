package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets/raft"
)

// The golden CLI test (Code of Code R28, gap step G0) pins what a user sees
// from mangosim: stdout and stderr, with the exit code, of every run below.
//
//   - In-process (goldenOutputs): `mangosim exec`, `sweep`, `shrink` and
//     `replay` on small fixtures, with report.json and report.md, the trace
//     headers, the sweep's summary and the shrunk plan.
//   - Through main() (goldenMainOutputs): a mangosim binary built by the test
//     and run as a subprocess. It covers the usage text of `mangosim help`,
//     `mangosim -h` and `mangosim help -all`, the unknown-command exit, and
//     the legacy no-subcommand path
//     (one run, a sweep, a -cache error). It also covers every command's -h
//     text, `mangosim bench` (a one-seed kv row) and `mangosim build` (a clean
//     package, a clean -o build, a diagnosed failure). Last come the error
//     exits: replay 2 (refused) and 3 (differs), an exec runner error, an
//     exec run where every test passes, exec runs that end in NO VERDICT
//     (exit 3) and in a failure beside an unsupported test, and a shrink
//     error.
//
// hashcheck pins the sim traces. This test pins everything printed or written
// around them, so a refactor of main, execMain, sweep, shrink, replay, bench
// or build cannot change that output unseen. Not covered: view, nightly,
// test, env and hashes beyond their -h text, and sweep's stderr warnings
// beyond the pinned run's.
//
//	go test -run Golden ./cmd/mangosim/            compare with testdata/golden/
//	go test -run Golden ./cmd/mangosim/ -update    rewrite testdata/golden/
//
// The outputs are compared after the normalisation in goldenNormaliser
// (paths, host revision, the built guests' hashes) and goldenRules, and
// nothing else is masked: trace hashes stay, so a guest edit that changes
// behaviour fails the test while a comment-only edit does not. A toolchain
// change can move the traces too; the golden records the Go version and
// asks for -update. -update writes nothing when the two runs disagree.
// Every golden file must be tracked by git and not git-ignored
// (goldenGitProblems), or a fresh checkout would miss it.
var updateGolden = flag.Bool("update", false, "rewrite testdata/golden/ from this run (TestGoldenCLI) and the plainout captures (TestPlainOutCaptured)")

// goldenDir holds one file per output, under <command>/.
const goldenDir = "testdata/golden"

// goldenFixtureDir is the exec fixture: TestTCPEcho fails under net faults
// on some seeds with two or more faults (shrinkable); TestNoIO passes.
const goldenFixtureDir = faultsDir

// goldenRule is one normalisation: every match of re in an output becomes
// repl. Each rule is a hole in the net, so each says why the value is not
// deterministic.
type goldenRule struct {
	name string         // short label, listed in every mismatch message
	why  string         // why the masked value differs between two correct runs
	keys string         // golden-file name prefix the rule applies to; "" = every output
	re   *regexp.Regexp // what is masked
	repl string         // its replacement (regexp.ReplaceAllString syntax)
}

// goDuration matches one time.Duration as %v prints it (1.5s, 559ms, 1m2s,
// 0s) and nothing after its last unit, so a stray letter stays visible.
const goDuration = `(?:\d+(?:\.\d+)?(?:ns|µs|us|ms|s|m|h))+`

// goldenRules are the only differences the test tolerates, applied in order.
// The path and host-revision rules are built per run (goldenNormaliser).
var goldenRules = []goldenRule{
	{"wall-ns", "wall-clock ns of a run, as recorded in report.json", "", regexp.MustCompile(`("wall_ns": ?)\d+`), `${1}0`},
	{"wall", "wall-clock durations printed by sweep, replay and the legacy path", "", regexp.MustCompile(`\b(wall|compile)=` + goDuration), `$1=WALL`},
	{"rate", "seeds per wall-clock second", "", regexp.MustCompile(`\bseeds/s=\d+\.\d+`), `seeds/s=RATE`},
	{"ncpu", "a -j default that is runtime.NumCPU() (or a min with it), in -h text", "help/", regexp.MustCompile(`(?m)^(  -j int\n\s+[^\n]*\(default )\d+\)`), `${1}NCPU)`},
	{"bench-host", "the bench header's host OS/arch (the host's GOOS/GOARCH), CPU count and load average", "bench/", regexp.MustCompile(`(?m)^(mangosim bench: go\d\S* )\S+/\S+, \d+ cpus, load \S+, `), `${1}OS/ARCH, NCPU cpus, load LOAD, `},
	{"bench-load", "load averages in the bench table", "bench/", regexp.MustCompile(`\d+\.\d+/\d+\.\d+/\d+\.\d+`), `LOAD`},
	{"bench-wall", "a wall-clock column of the bench table", "bench/", regexp.MustCompile(`( {2,})` + goDuration + `( {2,})`), `${1}WALL${2}`},
	{"bench-rate", "a seeds/s column of the bench table", "bench/", regexp.MustCompile(`( {2,})\d+\.\d+`), `${1}RATE`},
	{"bench-verdict", "a measured S1/S2 bench target: its rate and whether it is met", "bench/", regexp.MustCompile(`(?m)(: )\d+(?:\.\d+)?x?  (?:MET|NOT MET)$`), `${1}RATE  VERDICT`},
	{"bench-columns", "tabwriter padding, which follows the masked widths (applied last)", "bench/", regexp.MustCompile(` {2,}`), `  `},
	{"exec-mount-sha", "the mount hash of a -trimpath run covers the module root around the fixture, this checkout's whole module, so it moves with every checkout edit; the fixture-local pin is TestExecModuleMountHash", "exec/", regexp.MustCompile(`("mount_sha256": ?")[0-9a-f]{64}`), `${1}$$MOUNTSHA`},
}

// goldenRuleNames lists every normalisation, the per-run ones included, for
// mismatch messages: a reader of a failure sees what was masked.
func goldenRuleNames() string {
	names := []string{"paths", "host-rev", "guests (sha256, 12-hex prefix and raft shard id of each built guest)"}
	for _, r := range goldenRules {
		on := ""
		if r.keys != "" {
			on = "; " + r.keys + " only"
		}
		names = append(names, r.name+" ("+r.why+on+")")
	}
	return strings.Join(names, ", ")
}

// goldenCleanForms returns lit with the filepath.Clean form of each literal
// that is not clean appended after the raw ones, under the same replacement.
// A path that is not clean (a TMPDIR containing ".." makes t.TempDir and
// os.MkdirTemp return one) may be printed in its cleaned form (Join and
// Abs clean) while the needle is the raw form, or the other way round; both
// name the same directory, so both are replaced. The clean form is the
// shorter one and comes last, so a raw path that contains its clean form is
// replaced whole.
func goldenCleanForms(lit [][2]string) [][2]string {
	for _, l := range lit {
		if c := filepath.Clean(l[0]); c != l[0] {
			lit = append(lit, [2]string{c, l[1]})
		}
	}
	return lit
}

// goldenReplaceAll replaces in s every literal of lit, a needle and its
// replacement, in the order of the list; an empty needle replaces nothing.
func goldenReplaceAll(s string, lit [][2]string) string {
	for _, l := range lit {
		if l[0] != "" {
			s = strings.ReplaceAll(s, l[0], l[1])
		}
	}
	return s
}

// goldenNormaliser returns the full normalisation of the output for golden
// file key in one run: the literal rules first (longest first, so a scratch
// dir inside the source tree maps to $SCRATCH), then the goldenRules that
// apply to key.
//
//	paths      the scratch dir (a fresh t.TempDir per run), the module
//	           root (the checkout's location), GOROOT and the shared compile
//	           cache move with the machine and the run.
//	host-rev   host.HostVersion() of a test binary is a hash of the binary
//	           itself, so it changes with every edit of the package.
//	guests     the sha256 of each guest the test builds (raft, exec, kv),
//	           in full and as the 12-hex prefix mangosim prints, and the raft
//	           sweep's shard id, which hashes the raft guest's sha256: a
//	           comment-only edit of a guest moves its bytes and so these,
//	           but no behaviour. Each is derived here from the built guest,
//	           not read from the output under test. trace_sha256 is not
//	           masked: it is the determinism signal.
func goldenNormaliser(t *testing.T, fx goldenFixtures, scratch string) func(key, s string) string {
	t.Helper()
	root, _ := filepath.Abs(filepath.Join(testWd, "..", ".."))
	goroot, err := goenv.GOROOT()
	if err != nil {
		t.Fatal(err)
	}
	lit := [][2]string{
		{scratch, "$SCRATCH"},
		{root, "$MODULE"},
		{goroot, "$GOROOT"},
		{nightlyCache(), "$CACHE"},
		{host.HostVersion(), "$HOSTREV"},
	}
	lit = goldenCleanForms(lit)
	for _, g := range []struct{ name, wasm string }{{"RAFT", fx.raftWasm}, {"EXEC", fx.execWasm}, {"NOVERDICT", fx.nvWasm}, {"KV", fx.kvWasm}} {
		sha := goldenGuestSHA(t, g.wasm)
		lit = append(lit, [2]string{sha, "$" + g.name + "_GUEST"}, [2]string{sha[:12], "$" + g.name + "_GUEST12"})
		if g.name == "RAFT" {
			lit = append(lit, [2]string{goldenShardID(t, sha, 13, 16, planted), "$RAFT_SHARD"})
		}
	}
	sort.SliceStable(lit, func(i, j int) bool { return len(lit[i][0]) > len(lit[j][0]) })
	return func(key, s string) string {
		s = goldenReplaceAll(s, lit)
		for _, r := range goldenRules {
			if strings.HasPrefix(key, r.keys) {
				s = r.re.ReplaceAllString(s, r.repl)
			}
		}
		return s
	}
}

// goldenGuestSHA is the guest_sha256 mangosim records for the guest at path.
func goldenGuestSHA(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return host.NewHeader(b, 0, nil, disk.Strict).GuestSHA256
}

// goldenShardID is the shard id (<a>-<b>-<run id>) `mangosim sweep` gives a
// raft shard of seeds a:b with raft options opts, for the guest guestSHA
// and the test's image digest: the options are resolved as sweepCmd
// resolves them.
func goldenShardID(t *testing.T, guestSHA string, a, b uint64, opts []string) string {
	t.Helper()
	fs := flag.NewFlagSet("sweep", flag.ContinueOnError)
	o, resolve := raft.Target.Flags(fs)
	if err := fs.Parse(opts); err != nil {
		t.Fatal(err)
	}
	if err := resolve(); err != nil {
		t.Fatal(err)
	}
	spec := shard.Spec{Target: raft.New(sim.SeedSpec{O: *o}), Identity: shard.Identity{Image: digest, GuestSHA256: guestSHA}, A: a, B: b}
	return spec.ShardID()
}

// goldenTrimpathWasm builds the exec fixture in dir (relative to testWd)
// with -trimpath, so the guest's bytes, and the failure output in its
// traces, do not hold the checkout's path: the guest sha256 and the trace
// hashes are then the same on every machine with this toolchain.
func goldenTrimpathWasm(t *testing.T, dir string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), filepath.Base(dir)+".test.wasm")
	cmd := exec.Command("go", "test", "-c", "-trimpath", "-o", out, ".")
	cmd.Dir = filepath.Join(testWd, dir)
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "GOFLAGS=")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go test -c -trimpath: %v\n%s", err, b)
	}
	return out
}

// goldenTrimpathStdWasm is goldenTrimpathWasm with the std sets of std
// applied (stdEnvPairs): the noverdict fixture's unsupported test calls
// syscall.Statfs, which compiles only with the syscall set.
func goldenTrimpathStdWasm(t *testing.T, dir, std string) string {
	t.Helper()
	sets, err := stdSets(std)
	if err != nil {
		t.Fatal(err)
	}
	kvs, err := stdEnvPairs(sets, t.TempDir(), "", os.Getenv("PATH"))
	if err != nil {
		skipNoOverlay(t, err)
	}
	out := filepath.Join(t.TempDir(), filepath.Base(dir)+".test.wasm")
	cmd := exec.Command("go", "test", "-c", "-trimpath", "-o", out, ".")
	cmd.Dir = filepath.Join(testWd, dir)
	cmd.Env = append(os.Environ(), kvs...)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go test -c -trimpath in %s (-std %s): %v\n%s", dir, std, err, b)
	}
	return out
}

// traceHeader is the first line of a trace file (the JSON header).
func traceHeader(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	line, _, _ := bytes.Cut(b, []byte("\n"))
	return string(line) + "\n"
}

func readOut(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// goldenFixtures are the guests and the mangosim binary that both golden runs
// share (built once per test).
type goldenFixtures struct {
	execWasm string // the exec fixture's test binary, built with -trimpath (goldenTrimpathWasm)
	nvWasm   string // the NO VERDICT fixture's (noVerdictDir) test binary, built the same way
	raftWasm string // the raft guest (buildRaft)
	kvWasm   string // the 3-node kv guest of the legacy path and bench (goldenKVWasm)
	bin      string // the mangosim binary main() runs from (goldenBuildMangosim)
}

// goldenOutputs runs every command once in a fresh scratch dir and returns
// the normalised outputs by golden file name.
func goldenOutputs(t *testing.T, fx goldenFixtures) map[string]string {
	t.Helper()
	execWasm, raftWasm := fx.execWasm, fx.raftWasm
	scratch := t.TempDir()
	got := map[string]string{}

	// mangosim exec, as go test -exec runs it. MANGOSIM_FAULT_RATE=1 pins
	// the recorded scenario (which seeds fault, what the run prints): the
	// exec goldens pin output shape, not the per-seed draw, and unset now
	// draws a rate per seed (TestExecFaultRateDrawTable).
	execOut := filepath.Join(scratch, "exec")
	env := map[string]string{"MANGOSIM_OUT": execOut, "MANGOSIM_FAULTS": "net", "MANGOSIM_FAULT_RATE": "1", "MANGOSIM_SEEDS": "1:6", "MANGOSIM_J": "2"}
	var so, se bytes.Buffer
	t.Chdir(filepath.Join(testWd, goldenFixtureDir))
	rc := execMain([]string{execWasm, "-test.paniconexit0", "-test.timeout=10m0s", "-test.run=^(TestTCPEcho|TestNoIO)$"}, func(k string) string { return env[k] }, &so, &se)
	got["exec/stdout"] = fmt.Sprintf("exit %d\n%s", rc, so.String())
	got["exec/stderr"] = se.String()
	got["exec/report.json"] = readOut(t, filepath.Join(execPkgOut(t, execOut, goldenFixtureDir), "report.json"))
	got["exec/report.md"] = readOut(t, filepath.Join(execPkgOut(t, execOut, goldenFixtureDir), "report.md"))
	var rep execReport
	if err := json.Unmarshal([]byte(got["exec/report.json"]), &rep); err != nil {
		t.Fatal(err)
	}
	tt := testByName(&rep, "TestTCPEcho")
	var rec *execRecord
	for i := range tt.Seeds {
		if s := &tt.Seeds[i]; s.Class == clsFaultFail && s.FaultsInjected >= 2 {
			rec = s
			break
		}
	}
	if rec == nil {
		t.Fatalf("no TestTCPEcho fault-fail seed with 2+ faults:\n%s", so.String())
	}
	got["exec/trace-header"] = traceHeader(t, rec.Trace)

	// mangosim shrink -exec on that seed's trace.
	plan := filepath.Join(scratch, "shrunk.json")
	so.Reset()
	se.Reset()
	rc = shrinkCmd([]string{"-exec", rec.Trace, "-o", plan, "-budget", "40"}, &so, &se)
	got["shrink/stdout"] = fmt.Sprintf("exit %d\n%s", rc, so.String())
	got["shrink/stderr"] = se.String()
	got["shrink/plan.json"] = readOut(t, plan)
	// mangosim shrink -exec TRACE -h, through the binary: the usage of the
	// exec flag set (help/shrink is `mangosim shrink -h`, the raft one).
	got["shrink/exec-h"] = goldenRun(t, fx.bin, scratch, nil, "shrink", "-exec", rec.Trace, "-h")

	// mangosim replay of the exec trace.
	so.Reset()
	se.Reset()
	rc = replayCmd([]string{rec.Trace}, &so, &se)
	got["replay/exec-stdout"] = fmt.Sprintf("exit %d\n%s", rc, so.String())
	got["replay/exec-stderr"] = se.String()

	// mangosim sweep: one shard of the planted-bug raft target. 13:16 at stream
	// layout 3 (8:11 before it): its first failing seed, 13, prints all three
	// violation classes the replay goldens pin (state machine safety, acked
	// write lost, linearizability) in 5 lines, and 14 and 16 pass.
	sweepOut := filepath.Join(scratch, "sweep")
	rc, sso, sse := sweep(t, raftWasm, sweepOut, "13:16", planted) // the shard goldenShardID(.., 13, 16, planted) names
	got["sweep/stdout"] = fmt.Sprintf("exit %d\n%s", rc, sso)
	got["sweep/stderr"] = sse
	dirs := shardDirs(t, sweepOut)
	if len(dirs) != 1 {
		t.Fatalf("sweep shard dirs %v", dirs)
	}
	got["sweep/summary.jsonl"] = readOut(t, filepath.Join(dirs[0], "summary.jsonl"))
	fails := failSeeds(t, dirs[0])
	got["sweep/fail-seeds"] = strings.Join(fails, "\n") + "\n"
	if len(fails) == 0 {
		t.Fatalf("planted-bug sweep 13:16 has no failing seed:\n%s", sso)
	}
	failDir := filepath.Join(dirs[0], "fail", fails[0])
	ents, _ := os.ReadDir(failDir)
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	got["sweep/fail-files"] = strings.Join(names, "\n") + "\n"
	got["sweep/trace-header"] = traceHeader(t, filepath.Join(failDir, "trace.txt"))

	// mangosim replay of the sweep's first failing raft trace.
	so.Reset()
	se.Reset()
	rc = replayCmd([]string{"-wasm", raftWasm, "-cache", nightlyCache(), filepath.Join(failDir, "trace.txt")}, &so, &se)
	got["replay/raft-stdout"] = fmt.Sprintf("exit %d\n%s", rc, so.String())
	got["replay/raft-stderr"] = se.String()

	goldenMainOutputs(t, fx, scratch, filepath.Join(failDir, "trace.txt"), got)

	norm := goldenNormaliser(t, fx, scratch)
	for k, v := range got {
		got[k] = norm(k, v)
	}
	got["go-version"] = runtime.Version() + "\n"
	return got
}

// TestGoldenCLI runs the commands twice, in two scratch dirs, and requires
// the two normalised outputs to be equal (determinism) and equal to
// testdata/golden/ (or rewrites it under -update).
func TestGoldenCLI(t *testing.T) {
	if testing.Short() {
		t.Skip("builds two guests and runs exec, shrink, sweep and replay twice")
	}
	fx := goldenFixtures{execWasm: goldenTrimpathWasm(t, goldenFixtureDir), nvWasm: goldenTrimpathStdWasm(t, noVerdictDir, "syscall"), kvWasm: goldenKVWasm(t), bin: goldenBuildMangosim(t)}
	raftWasm, _ := buildRaft(t)
	fx.raftWasm = raftWasm
	// Warm the shared compile cache (nightlyCache, process-global), so the
	// first golden sweep does not print the cache-miss warning when it
	// happens to run first in the package (TestSweepWarnsOnCompileCacheMiss
	// pins that warning).
	if rc, so, se := sweep(t, raftWasm, t.TempDir(), "1:1", planted); rc != 0 {
		t.Fatalf("warm-up sweep rc=%d\n%s\n%s", rc, so, se)
	}
	a := goldenOutputs(t, fx)
	b := goldenOutputs(t, fx)
	if bad := goldenDisagree(t, a, b); bad > 0 && *updateGolden {
		t.Fatalf("-update: refusing to write %s: %d outputs differ between the two runs (above)", goldenDir, bad)
	}
	dir := filepath.Join(testWd, goldenDir)
	if *updateGolden {
		os.RemoveAll(dir)
		for k, v := range a {
			p := filepath.Join(dir, k)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(v), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("rewrote %d files under %s", len(a), dir)
		for _, p := range goldenGitProblems(t, dir, sortedKeys(a)) {
			if strings.Contains(p, "git-ignored") {
				t.Errorf("-update: %s", p)
			} else {
				t.Logf("-update: %s", p)
			}
		}
		return
	}
	for _, p := range goldenGitProblems(t, dir, sortedKeys(a)) {
		t.Errorf("%s", p)
	}
	if want, err := os.ReadFile(filepath.Join(dir, "go-version")); err == nil && string(want) != a["go-version"] {
		t.Fatalf("golden recorded with %s; this toolchain is %s: the traces can move with the toolchain, regenerate with -update and review the diff", strings.TrimSpace(string(want)), runtime.Version())
	}
	var files []string
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	for _, f := range files {
		if _, ok := a[f]; !ok {
			t.Errorf("%s/%s: golden file with no output (stale; -update removes it)", goldenDir, f)
		}
	}
	for _, k := range sortedKeys(a) {
		want, err := os.ReadFile(filepath.Join(dir, k))
		if err != nil {
			t.Errorf("%s/%s: %v (run with -update)", goldenDir, k, err)
			continue
		}
		if string(want) != a[k] {
			t.Errorf("%s/%s differs from this run (-update rewrites it; review the diff; masked: %s):\n%s", goldenDir, k, goldenRuleNames(), lineDiff(string(want), a[k]))
		}
	}
}

// TestGoldenCleanForms: a literal that is not clean gets its filepath.Clean
// form after it, under the same replacement, and a clean one gets nothing;
// goldenReplaceAll then replaces both forms, the raw one whole where it
// contains the clean one, and skips an empty needle.
func TestGoldenCleanForms(t *testing.T) {
	raw, clean := "/a/../t/x/b/001", "/t/x/b/001" // Clean(raw) = clean, and raw contains clean
	for _, c := range []struct {
		name string
		lit  [][2]string
		want [][2]string
	}{
		{"clean", [][2]string{{"/t/b/001", "$MOD"}, {"linux/amd64", "$HOST"}}, [][2]string{{"/t/b/001", "$MOD"}, {"linux/amd64", "$HOST"}}},
		{"not clean", [][2]string{{raw, "$MOD"}, {"linux/amd64", "$HOST"}}, [][2]string{{raw, "$MOD"}, {"linux/amd64", "$HOST"}, {clean, "$MOD"}}},
	} {
		if got := goldenCleanForms(c.lit); !slices.Equal(got, c.want) {
			t.Errorf("%s: goldenCleanForms = %v, want %v", c.name, got, c.want)
		}
	}
	lit := append(goldenCleanForms([][2]string{{raw, "$MOD"}}), [2]string{"", "$NONE"})
	for _, c := range []struct{ in, want string }{
		{"at " + raw + " and " + clean + "\n", "at $MOD and $MOD\n"},
		{"at " + clean + "\n", "at $MOD\n"},
	} {
		if got := goldenReplaceAll(c.in, lit); got != c.want {
			t.Errorf("goldenReplaceAll(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// goldenGitProblems lists the golden files rels (relative to dir) that a
// fresh checkout would not have: git-ignored ones (a pattern matches them,
// tracked or not; the root .gitignore's build/ hid three goldens once) and
// untracked ones. It returns nil, and logs why, when git or a work tree is
// not available (a source tarball, say). Its git calls keep only
// GIT_CEILING_DIRECTORIES of the process's GIT_* variables (a test sets it).
func goldenGitProblems(t *testing.T, dir string, rels []string) []string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Logf("golden git check skipped: %v", err)
		return nil
	}
	env := scratchGitEnv()
	if v, ok := os.LookupEnv("GIT_CEILING_DIRECTORIES"); ok {
		env = append(env, "GIT_CEILING_DIRECTORIES="+v)
	}
	inside := exec.Command("git", "-C", dir, "rev-parse", "--is-inside-work-tree")
	inside.Env = env
	if out, err := inside.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "true" {
		t.Logf("golden git check skipped: %s is not in a git work tree (%v: %s)", dir, err, bytes.TrimSpace(out))
		return nil
	}
	var probs []string
	ci := exec.Command("git", "-C", dir, "check-ignore", "--no-index", "--stdin")
	ci.Env = env
	ci.Stdin = strings.NewReader(strings.Join(rels, "\n") + "\n")
	out, err := ci.Output()
	var ee *exec.ExitError
	switch {
	case err == nil: // exit 0: some path is ignored
		for _, p := range strings.Fields(string(out)) {
			probs = append(probs, fmt.Sprintf("%s/%s is git-ignored, so a fresh checkout has no such golden: rename its directory (see `git check-ignore -v`)", goldenDir, p))
		}
	case errors.As(err, &ee) && ee.ExitCode() == 1: // exit 1: none is
	default:
		t.Fatalf("git check-ignore in %s: %v", dir, err)
	}
	ls := exec.Command("git", "-C", dir, "ls-files", "-z", "--", ".")
	ls.Env = env
	out, err = ls.Output()
	if err != nil {
		t.Fatalf("git ls-files in %s: %v", dir, err)
	}
	tracked := map[string]bool{}
	for _, p := range strings.Split(string(out), "\x00") {
		tracked[p] = true
	}
	for _, r := range rels {
		if !tracked[r] {
			probs = append(probs, fmt.Sprintf("%s/%s is not tracked by git, so a fresh checkout has no such golden: git add it", goldenDir, r))
		}
	}
	return probs
}

// goldenDisagree reports, as test errors, every output that differs between
// the two runs a and b, and returns how many did (outputs of only one run
// count too).
func goldenDisagree(t *testing.T, a, b map[string]string) int {
	t.Helper()
	keys := sortedKeys(a)
	for _, k := range sortedKeys(b) {
		if _, ok := a[k]; !ok {
			keys = append(keys, k)
		}
	}
	n := 0
	for _, k := range keys {
		if a[k] != b[k] {
			n++
			t.Errorf("%s differs between two runs in two scratch dirs (not deterministic, or a normalisation rule is missing; masked: %s):\n%s", k, goldenRuleNames(), lineDiff(a[k], b[k]))
		}
	}
	return n
}

func sortedKeys(m map[string]string) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// lineDiff shows the first differing line of want and got, with two lines
// of context and both line counts.
func lineDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	i := 0
	for i < len(w) && i < len(g) && w[i] == g[i] {
		i++
	}
	var b strings.Builder
	fmt.Fprintf(&b, "first difference at line %d (want %d lines, got %d)\n", i+1, len(w), len(g))
	for j := max(0, i-2); j < i; j++ {
		fmt.Fprintf(&b, "  %s\n", w[j])
	}
	if i < len(w) {
		fmt.Fprintf(&b, "- %s\n", w[i])
	}
	if i < len(g) {
		fmt.Fprintf(&b, "+ %s\n", g[i])
	}
	return b.String()
}
