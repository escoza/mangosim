package driver

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/knownbug"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
)

// wasmPath is the raft guest, built once: the fake target runs it for real
// and replaces only the checker.
var wasmPath string

// TestMain builds ../raftguest for wasip1 with the module's go.mod.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "driver")
	if err != nil {
		panic(err)
	}
	wasmPath = filepath.Join(dir, "raft.wasm")
	gocmd, err := goenv.Tool()
	if err != nil {
		fmt.Fprintf(os.Stderr, "finding go: %v\n", err)
		os.Exit(1)
	}
	cmd := exec.Command(gocmd, "build", "-o", wasmPath, "./raftguest")
	cmd.Dir = ".."
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "building raft guest: %v\n%s", err, b)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// fakeReport is the fake target's report: the classes it claims, by seed.
type fakeReport struct {
	viol []string // violation classes
	warn []string // warning classes
	ops  int      // client ops (opsTarget's Ops hook)
}

// fakeCheck: seeds 1 and 3 violate fake-class (3 also warns), seed 2 only
// warns, seed 5's check fails (a two-line error), seed 6 violates
// other-class (no registry row), every other seed is clean.
func fakeCheck(_ []byte, s uint64, _ sim.RaftOptions) (*fakeReport, error) {
	switch s {
	case 5:
		return nil, errors.New("fake\ncheck error")
	case 1:
		return &fakeReport{viol: []string{"fake-class"}}, nil
	case 2:
		return &fakeReport{warn: []string{"fake-warn"}}, nil
	case 3:
		return &fakeReport{viol: []string{"fake-class"}, warn: []string{"fake-warn"}}, nil
	case 6:
		return &fakeReport{viol: []string{"other-class"}}, nil
	}
	return &fakeReport{}, nil
}

func fakeVerdict(r *fakeReport) string {
	switch {
	case len(r.viol) > 0:
		return Violating
	case len(r.warn) > 0:
		return Inconclusive
	}
	return Clean
}

// unusedHook is a RunSeed that never runs (the targets that set it also nil
// Check, or the sweep stops before a seed starts).
var unusedHook = func([]byte, uint64, sim.RaftOptions, time.Duration) (*scenario.Outcome, *fakeReport, error) {
	return nil, nil, errors.New("unused")
}

// fakeTarget runs the raft guest briefly without faults; known adds a Known
// part (warn: with Warn).
func fakeTarget(known, warn bool) Target[fakeReport] {
	t := Target[fakeReport]{
		Prog:        "fakesim",
		Name:        "raft",
		DefaultWASM: "fake.wasm",
		Defaults:    [][2]string{{"faults", "0"}, {"stop", "2s"}},
		Timeout:     10 * time.Minute, // the first seed's compile is not cancellable; CI run 5300 starved it past 1m (2m40s, 0 steps)
		TimeoutHelp: "fake timeout help",
		Check:       fakeCheck,
		Verdict:     fakeVerdict,
		Classes:     func(r *fakeReport) []string { return r.viol },
		WarnClasses: func(r *fakeReport) []string { return r.warn },
		Lines: func(r SeedResult[fakeReport]) string {
			return fmt.Sprintf("L%d %s %v\n", r.Seed, r.Verdict, r.Known)
		},
	}
	if known {
		t.Known = &KnownRule[fakeReport]{Run: func(r *fakeReport, plan *host.Plan, o sim.RaftOptions) knownbug.Run {
			run := knownbug.Run{FirstFault: FirstFault(plan, o)}
			for _, c := range r.viol {
				run.Violations = append(run.Violations, knownbug.Violation{Class: c, Text: c + ": x", At: -1})
			}
			return run
		}}
		if warn {
			t.Known.Warn = func(r *fakeReport) bool { return len(r.warn) > 0 }
		}
	}
	return t
}

// synthetic is a registry with one made-up raft row for fake-class.
func synthetic(t *testing.T) knownbug.Registry {
	t.Helper()
	reg, err := knownbug.Parse([]byte(`[{"id":"drv-test-row","target":"raft","sig":{"class":"fake-class"},"canon":"","status":"known","mask":"","rule":"","repro":{"seed":1,"args":[]},"upstream":""}]`))
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

var wallRE = regexp.MustCompile(`wall=\S+`)

// sweepOut runs mainWith with the synthetic registry and returns stdout (wall
// normalised), stderr and the exit status.
func sweepOut(t *testing.T, tg Target[fakeReport], args ...string) (string, string, int) {
	t.Helper()
	var out, errb bytes.Buffer
	reg := synthetic(t)
	rc := mainWith(tg, append([]string{"-wasm", wasmPath}, args...), &out, &errb, func() (knownbug.Registry, error) { return reg, nil })
	return wallRE.ReplaceAllString(out.String(), "wall=W"), errb.String(), rc
}

// opts is the options= field the fake target's TOTAL prints.
func opts(t *testing.T) string {
	t.Helper()
	c, err := Parse(fakeTarget(false, false), nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprint(sim.Args(c.O))
}

// Main's stdout, byte for byte: the seed blocks, TOTAL (with " known=N" only
// when the target has Known), KNOWN, CLASS, WCLASS; -out sub-directories and
// -hashes rows; exit codes 0/1/2.
func TestMainLineFormats(t *testing.T) {
	o := opts(t)
	t.Run("known nil", func(t *testing.T) {
		dir := t.TempDir()
		got, stderr, rc := sweepOut(t, fakeTarget(false, false), "-seeds", "1:3", "-out", dir, "-hashes", filepath.Join(dir, "h"))
		want := "L1 violating []\nL2 inconclusive []\nL3 violating []\n" +
			"TOTAL seeds=1:3 map[inconclusive:1 violating:2] kinds=map[] wall=W (j=1) options=" + o + "\n" +
			"CLASS \"fake-class\" x2 [1 3]\n" +
			"WCLASS \"fake-warn\" x1 [2]\n"
		if got != want || rc != 1 || stderr != "" {
			t.Fatalf("rc=%d stderr=%q stdout:\n%s\nwant:\n%s", rc, stderr, got, want)
		}
		for _, d := range []string{"fail/1/trace.txt", "fail/1/faults.json", "fail/2/trace.txt", "fail/3/trace.txt"} {
			if _, err := os.Stat(filepath.Join(dir, d)); err != nil {
				t.Errorf("-out: %v", err)
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "known")); err == nil {
			t.Errorf("-out has known/ for a target without Known")
		}
		h, err := os.ReadFile(filepath.Join(dir, "h"))
		if err != nil {
			t.Fatal(err)
		}
		rows := strings.Split(strings.TrimSuffix(string(h), "\n"), "\n")
		if len(rows) != 3 || !strings.HasPrefix(rows[0], "1 ") || !strings.Contains(rows[0], " violating fake-class") || !strings.Contains(rows[1], " inconclusive") {
			t.Errorf("-hashes rows %q", rows)
		}
	})
	t.Run("known, Warn nil", func(t *testing.T) {
		dir := t.TempDir()
		got, stderr, rc := sweepOut(t, fakeTarget(true, false), "-seeds", "1:3", "-out", dir)
		want := "L1 known [drv-test-row]\nL2 inconclusive []\nL3 known [drv-test-row]\n" +
			"TOTAL seeds=1:3 map[inconclusive:1 known:2] kinds=map[] wall=W (j=1) options=" + o + " known=2\n" +
			"KNOWN \"drv-test-row\" x2 [1 3]\n" +
			"WCLASS \"fake-warn\" x1 [2]\n"
		if got != want || rc != 1 || stderr != "" {
			t.Fatalf("rc=%d stderr=%q stdout:\n%s\nwant:\n%s", rc, stderr, got, want)
		}
		for _, d := range []string{"known/1/trace.txt", "known/3/trace.txt", "fail/2/trace.txt"} {
			if _, err := os.Stat(filepath.Join(dir, d)); err != nil {
				t.Errorf("-out: %v", err)
			}
		}
		for _, d := range []string{"fail/1", "fail/3", "known/2"} {
			if _, err := os.Stat(filepath.Join(dir, d)); err == nil {
				t.Errorf("-out has %s", d)
			}
		}
	})
	t.Run("known, Warn set", func(t *testing.T) {
		got, _, rc := sweepOut(t, fakeTarget(true, true), "-seeds", "1:3")
		want := "L1 known [drv-test-row]\nL2 inconclusive []\nL3 known-warn [drv-test-row]\n" +
			"TOTAL seeds=1:3 map[inconclusive:1 known:1 known-warn:1] kinds=map[] wall=W (j=1) options=" + o + " known=2\n" +
			"KNOWN \"drv-test-row\" x2 [1 3]\n" +
			"WCLASS \"fake-warn\" x2 [2 3]\n"
		if got != want || rc != 1 {
			t.Fatalf("rc=%d stdout:\n%s\nwant:\n%s", rc, got, want)
		}
	})
	t.Run("known and violating", func(t *testing.T) {
		// Seed 3 is known, seed 6 still violates (no row for other-class): the
		// closing lines come in the order TOTAL, KNOWN, CLASS, WCLASS.
		got, stderr, rc := sweepOut(t, fakeTarget(true, false), "-seeds", "2:6")
		want := "L2 inconclusive []\nL3 known [drv-test-row]\nL4 clean []\nseed=5 ERROR fake check error\nL6 violating []\n" +
			"TOTAL seeds=2:6 map[clean:1 errored:1 inconclusive:1 known:1 violating:1] kinds=map[] wall=W (j=1) options=" + o + " known=1\n" +
			"KNOWN \"drv-test-row\" x1 [3]\n" +
			"CLASS \"other-class\" x1 [6]\n" +
			"WCLASS \"fake-warn\" x1 [2]\n"
		if got != want || rc != 1 || stderr != "" {
			t.Fatalf("rc=%d stderr=%q stdout:\n%s\nwant:\n%s", rc, stderr, got, want)
		}
	})
	t.Run("exit 0", func(t *testing.T) {
		got, _, rc := sweepOut(t, fakeTarget(true, false), "-seeds", "1:1")
		want := "L1 known [drv-test-row]\n" +
			"TOTAL seeds=1:1 map[known:1] kinds=map[] wall=W (j=1) options=" + o + " known=1\n" +
			"KNOWN \"drv-test-row\" x1 [1]\n"
		if got != want || rc != 0 {
			t.Fatalf("rc=%d stdout:\n%s\nwant:\n%s", rc, got, want)
		}
		if got, _, rc := sweepOut(t, fakeTarget(false, false), "-seeds", "4:4"); rc != 0 || !strings.HasPrefix(got, "L4 clean []\nTOTAL seeds=4:4 map[clean:1] ") {
			t.Fatalf("clean seed: rc=%d stdout:\n%s", rc, got)
		}
	})
	t.Run("exit 2", func(t *testing.T) {
		for _, args := range [][]string{{"-seeds", "3:1"}, {"-seeds", "1"}, {"-nosuchflag"}, {"extra"}} {
			got, stderr, rc := sweepOut(t, fakeTarget(false, false), args...)
			if rc != 2 || got != "" || stderr == "" {
				t.Errorf("%q: rc=%d stdout=%q stderr=%q, want 2, nothing on stdout", args, rc, got, stderr)
			}
		}
		_, stderr, rc := sweepOut(t, fakeTarget(false, false), "-seeds", "3:1")
		if rc != 2 || stderr != "fakesim: bad -seeds \"3:1\" (want a:b with a <= b)\n" {
			t.Errorf("rc=%d stderr=%q", rc, stderr)
		}
		var out, errb bytes.Buffer
		load := func() (knownbug.Registry, error) { return nil, errors.New("no registry") }
		if rc := mainWith(fakeTarget(true, false), []string{"-wasm", wasmPath}, &out, &errb, load); rc != 2 || out.Len() != 0 || errb.String() != "fakesim: no registry\n" {
			t.Errorf("registry load error: rc=%d stdout=%q stderr=%q", rc, out.String(), errb.String())
		}
	})
	t.Run("help", func(t *testing.T) {
		got, stderr, rc := sweepOut(t, fakeTarget(false, false), "-h")
		if rc != 0 || got != "" || !strings.HasPrefix(stderr, "Usage of fakesim:\n") || !strings.Contains(stderr, "\tfake timeout help (default 10m0s)\n") {
			t.Fatalf("-h: rc=%d stdout=%q stderr=%q, want 0 and the usage with Target.TimeoutHelp", rc, got, stderr)
		}
	})
}

// An incomplete target exits 2 with the missing field before any seed runs,
// on a command line that would otherwise run (the guest exists). Timeout
// first: without the check its seed would run and error (rc 1), not panic.
// A target with both Check and RunSeed is refused the same way.
func TestMainInvalidTarget(t *testing.T) {
	for _, c := range []struct {
		unset func(*Target[fakeReport])
		want  string
	}{
		{func(t *Target[fakeReport]) { t.Timeout = 0 }, "fakesim: driver: Target.Timeout not set\n"},
		{func(t *Target[fakeReport]) { t.TimeoutHelp = "" }, "fakesim: driver: Target.TimeoutHelp not set\n"},
		{func(t *Target[fakeReport]) { t.Check = nil }, "fakesim: driver: Target.Check or Target.RunSeed not set\n"},
		{func(t *Target[fakeReport]) { t.RunSeed = unusedHook }, "fakesim: driver: Target.Check and Target.RunSeed both set (RunSeed replaces Check)\n"},
		{func(t *Target[fakeReport]) { t.Lines = nil }, "fakesim: driver: Target.Lines not set\n"},
	} {
		bad := fakeTarget(false, false)
		c.unset(&bad)
		var out, errb bytes.Buffer
		rc := Main(bad, []string{"-wasm", wasmPath, "-seeds", "4:4"}, &out, &errb)
		if rc != 2 || out.Len() != 0 || errb.String() != c.want {
			t.Fatalf("invalid target: rc=%d stdout=%q stderr=%q, want 2 and %q", rc, out.String(), errb.String(), c.want)
		}
	}
}

// A target without Known never loads the registry (R6): a failing loader
// changes nothing.
func TestKnownNilNoLoad(t *testing.T) {
	called := false
	load := func() (knownbug.Registry, error) { called = true; return nil, errors.New("no registry") }
	var out, errb bytes.Buffer
	rc := mainWith(fakeTarget(false, false), []string{"-wasm", wasmPath, "-seeds", "4:4"}, &out, &errb, load)
	if rc != 0 || called || !strings.HasPrefix(out.String(), "L4 clean []\nTOTAL seeds=4:4 map[clean:1] ") || errb.Len() != 0 {
		t.Fatalf("rc=%d loaded=%v stdout=%q stderr=%q", rc, called, out.String(), errb.String())
	}
}

// A run error prints "seed=N ERROR <err>" (newlines folded), counts the seed
// errored with an empty -hashes row and exits 1; Parse names a bad default
// and stray arguments; Run fills the result from the outcome (End is VirtEnd,
// as the drivers printed it).
func TestErrorsAndFields(t *testing.T) {
	dir := t.TempDir()
	h := filepath.Join(dir, "h")
	got, _, rc := sweepOut(t, fakeTarget(false, false), "-seeds", "5:5", "-out", dir, "-hashes", h)
	if want := "seed=5 ERROR fake check error\nTOTAL seeds=5:5 map[errored:1] kinds=map[] wall=W (j=1) options=" + opts(t) + "\n"; got != want || rc != 1 {
		t.Errorf("errored seed: rc=%d stdout:\n%s\nwant:\n%s", rc, got, want)
	}
	if b, err := os.ReadFile(h); err != nil || string(b) != "5  errored -\n" {
		t.Errorf("-hashes %q (%v)", b, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "fail")); err == nil {
		t.Errorf("-out written for a run error")
	}
	bad := fakeTarget(false, false)
	bad.Defaults = [][2]string{{"faults", "x"}}
	if _, err := Parse(bad, nil, io.Discard); err == nil || !strings.HasPrefix(err.Error(), "default -faults x: ") {
		t.Errorf("bad default: %v", err)
	}
	if _, err := Parse(fakeTarget(false, false), []string{"extra", "x"}, io.Discard); err == nil || err.Error() != `unexpected arguments ["extra" "x"]` {
		t.Errorf("stray arguments: %v", err)
	}
	c, err := Parse(fakeTarget(false, false), []string{"-wasm", wasmPath}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if c.Wasm, err = os.ReadFile(c.WasmPath); err != nil {
		t.Fatal(err)
	}
	r, err := Run(fakeTarget(false, false), c, scenario.GuestOf(c.Wasm), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.Seed != 1 || len(r.SHA) != 64 || r.Virt <= 0 || r.End != r.Virt || len(r.Trace) == 0 || r.Verdict != Violating || r.Plan == nil || r.Plan.Target != "raft" || r.Rep == nil {
		t.Errorf("Run: seed %d sha %q virt %v end %v trace %d verdict %s plan %v", r.Seed, r.SHA, r.Virt, r.End, len(r.Trace), r.Verdict, r.Plan)
	}
}

// A target with RunSeed runs every seed through the hook instead of
// scenario.Run + Check: the hook's outcome fills the result (SHA, Virt, End,
// Trace, Options) and its report is judged, its error is the seed's run error
// (an ERROR line, an errored -hashes row, exit 1). The hook sees the parsed
// -wasm, the seed, the resolved options and the -timeout. The hook's Trace
// reaches -out as the written body, under a header naming the seed and the
// outcome's options.
func TestRunSeedHook(t *testing.T) {
	hooked := fakeTarget(false, false)
	hooked.Check = nil
	var gotSeed uint64
	var gotWasm []byte
	var gotTimeout time.Duration
	var gotOpts sim.RaftOptions
	hooked.RunSeed = func(wasm []byte, s uint64, o sim.RaftOptions, timeout time.Duration) (*scenario.Outcome, *fakeReport, error) {
		gotSeed, gotWasm, gotTimeout, gotOpts = s, wasm, timeout, o
		switch s {
		case 1:
			return &scenario.Outcome{Options: o, Result: &host.Result{TraceHash: "hook-sha", VirtEnd: 3 * time.Second, Trace: []byte("t1")}},
				&fakeReport{viol: []string{"hook-class"}}, nil
		case 2:
			return nil, nil, errors.New("hook\nfailed")
		}
		return &scenario.Outcome{Options: o, Result: &host.Result{TraceHash: "hook-sha", VirtEnd: time.Second, Trace: []byte("t3")}}, &fakeReport{}, nil
	}
	dir := t.TempDir()
	h := filepath.Join(dir, "h")
	got, stderr, rc := sweepOut(t, hooked, "-seeds", "1:3", "-timeout", "7s", "-out", dir, "-hashes", h)
	want := "L1 violating []\n" +
		"seed=2 ERROR hook failed\n" +
		"L3 clean []\n" +
		"TOTAL seeds=1:3 map[clean:1 errored:1 violating:1] kinds=map[] wall=W (j=1) options=" + opts(t) + "\n" +
		"CLASS \"hook-class\" x1 [1]\n"
	if got != want || rc != 1 || stderr != "" {
		t.Fatalf("rc=%d stderr=%q stdout:\n%s\nwant:\n%s", rc, stderr, got, want)
	}
	if gotSeed != 3 || gotTimeout != 7*time.Second || !bytes.Equal(gotWasm, mustRead(t, wasmPath)) {
		t.Errorf("hook saw seed %d timeout %v wasm %d bytes", gotSeed, gotTimeout, len(gotWasm))
	}
	if b, err := os.ReadFile(h); err != nil || !strings.HasPrefix(string(b), "1 hook-sha violating") || !strings.Contains(string(b), "\n2  errored -\n") {
		t.Errorf("-hashes %q (%v), want the hook's sha on seed 1 and the errored row", b, err)
	}
	hd, body, err := host.ReadTraceFile(mustRead(t, filepath.Join(dir, "fail", "1", "trace.txt")), host.TraceForView)
	if err != nil {
		t.Fatalf("hook's trace not written to -out: %v", err)
	}
	if string(body) != "t1" {
		t.Errorf("trace body %q, want the hook's Trace", body)
	}
	wantArgs := append([]string{"-seed", "1"}, sim.Args(gotOpts)...)
	if hd.Seed != 1 || !slices.Equal(hd.Args, wantArgs) {
		t.Errorf("header seed %d args %q, want seed 1 and the outcome's options %q", hd.Seed, hd.Args, wantArgs)
	}
}

// mustRead is os.ReadFile with the error fatal.
func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// -cache exists only on a target with Cache, its default is "" (the in-memory
// compiler: a run without the flag writes no wazero cache directory), and Main
// uses the dir as the wazero compilation cache (a wazero-<goos>-<goarch>
// directory appears in it).
func TestCacheFlag(t *testing.T) {
	plain := fakeTarget(false, false)
	if _, err := Parse(plain, []string{"-cache", "d"}, io.Discard); err == nil || !strings.Contains(err.Error(), "-cache") {
		t.Errorf("target without Cache accepted -cache: %v", err)
	}
	cached := fakeTarget(false, false)
	cached.Cache = true
	c, err := Parse(cached, []string{"-cache", "gone"}, io.Discard)
	if err != nil || c.Cache != "gone" {
		t.Fatalf("Parse -cache: %v, cache %q", err, c.Cache)
	}
	c, err = Parse(cached, nil, io.Discard)
	if err != nil || c.Cache != "" {
		t.Errorf("Parse without -cache: %v, cache %q, want \"\" (in-memory)", err, c.Cache)
	}
	dir := t.TempDir()
	got, _, rc := sweepOut(t, cached, "-seeds", "4:4", "-cache", dir)
	if rc != 0 || !strings.HasPrefix(got, "L4 clean []\n") {
		t.Fatalf("rc=%d stdout:\n%s", rc, got)
	}
	ents, err := os.ReadDir(dir)
	if err != nil || len(ents) == 0 {
		t.Errorf("cache dir %v: %d entries, want the wazero cache written there", err, len(ents))
	}
}

// -h shows the target's Defaults as the shown defaults (Parse sets each
// flag's DefValue to the default it applied), not the registration-time
// scenario defaults a run without the flag never uses.
func TestHelpShowsDefaults(t *testing.T) {
	tg := fakeTarget(false, false)
	tg.Defaults = [][2]string{{"faults", "4"}, {"stop", "2s"}}
	_, stderr, rc := sweepOut(t, tg, "-h")
	if rc != 0 || !strings.HasPrefix(stderr, "Usage of fakesim:\n") {
		t.Fatalf("-h: rc=%d stderr=%q", rc, stderr)
	}
	for _, want := range []string{"(default 4)", "(default 2s)"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("-h lacks %q, the target's default:\n%s", want, stderr)
		}
	}
	for _, stale := range []string{"(default 6)", "(default 20s)"} {
		if strings.Contains(stderr, stale) {
			t.Errorf("-h shows %q, a default no run uses:\n%s", stale, stderr)
		}
	}
}

// A failing -out write stops the sweep: exit 2 with the error, no TOTAL. A
// file named fail fails the first seed's trace write (the records file opens);
// an -out that is a file fails before any seed runs.
func TestWriteSeedErrors(t *testing.T) {
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, "fail"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	got, stderr, rc := sweepOut(t, fakeTarget(false, false), "-seeds", "1:3", "-out", d)
	if rc != 2 || got != "L1 violating []\n" || !strings.HasPrefix(stderr, "fakesim: ") {
		t.Fatalf("rc=%d stdout=%q stderr=%q", rc, got, stderr)
	}
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	got, stderr, rc = sweepOut(t, fakeTarget(false, false), "-seeds", "1:3", "-out", f)
	if rc != 2 || got != "" || !strings.HasPrefix(stderr, "fakesim: ") {
		t.Fatalf("-out a file: rc=%d stdout=%q stderr=%q", rc, got, stderr)
	}
}

// A target with Extra runs the hook's steps, not the driver's: Parse replaces
// the parse (its OptArgs reaches the TOTAL line), Setup replaces the compiler
// and Warm, Run replaces Run (here by Run itself, the pass-through a hook
// keeps), Write is called for every seed without a run error, and Exit
// replaces ExitCode, and the driver writes no -out file but summary.jsonl beside the hook's
// Write. Seeds 1 and 2 are non-clean (fakeCheck); a run error
// (seed 5) prints the ERROR line and gets no Write; a Write or Setup error
// exits 2 without TOTAL.
func TestExtraHook(t *testing.T) {
	var rec []string
	tg := fakeTarget(false, false)
	tg.Extra = &Hook[fakeReport]{
		Parse: func(args []string, stderr io.Writer) (*Config, error) {
			rec = append(rec, "parse")
			c, err := Parse(tg, args, stderr)
			c.OptArgs = []string{"-opt", "args"}
			return c, err
		},
		Setup: func(c *Config) error {
			rec = append(rec, "setup")
			cc, err := host.NewCompiler("")
			if err != nil {
				return err
			}
			c.O.Compiler = cc
			return host.Warm(c.Wasm, c.O.Fast, cc)
		},
		Run: func(t Target[fakeReport], c *Config, s uint64, reg knownbug.Registry) (SeedResult[fakeReport], error) {
			rec = append(rec, fmt.Sprint(s))
			return Run(t, c, scenario.GuestOf(c.Wasm), s, reg)
		},
		Write: func(c *Config, r SeedResult[fakeReport]) error {
			rec = append(rec, "w"+fmt.Sprint(r.Seed))
			return nil
		},
		Exit: func(c *Config, verdicts map[string]int) int { return 7 },
	}
	var out, errb bytes.Buffer
	dir := t.TempDir()
	if rc := Main(tg, []string{"-wasm", wasmPath, "-seeds", "1:2", "-out", dir}, &out, &errb); rc != 7 {
		t.Fatalf("rc=%d, want the hook's Exit 7 (stderr %q):\n%s", rc, errb.String(), out.String())
	}
	if ents, err := os.ReadDir(dir); err != nil || len(ents) != 1 || ents[0].Name() != "summary.jsonl" {
		t.Errorf("-out with a hook Write: %v %v, want the driver to write only summary.jsonl", ents, err)
	} else if data, err := os.ReadFile(filepath.Join(dir, "summary.jsonl")); err != nil || strings.Count(string(data), "\n") != 2 {
		t.Errorf("-out with a hook Write: records %q %v, want one per seed", data, err)
	}
	if !slices.Equal(rec, []string{"parse", "setup", "1", "w1", "2", "w2"}) {
		t.Fatalf("steps %q", rec)
	}
	if !strings.Contains(out.String(), "TOTAL seeds=1:2") || !strings.Contains(out.String(), "options=[-opt args]") {
		t.Errorf("TOTAL without the hook's OptArgs:\n%s", out.String())
	}
	rec = nil
	out.Reset()
	if rc := Main(tg, []string{"-wasm", wasmPath, "-seeds", "5:5"}, &out, &errb); rc != 7 || !strings.Contains(out.String(), "seed=5 ERROR fake check error\n") {
		t.Fatalf("run error: rc=%d stdout:\n%s", rc, out.String())
	}
	if !slices.Equal(rec, []string{"parse", "setup", "5"}) {
		t.Fatalf("errored seed's steps %q, want no Write", rec)
	}
	// A Write error stops the sweep: exit 2, the error on stderr, no TOTAL.
	tg.Extra.Write = func(c *Config, r SeedResult[fakeReport]) error { return errors.New("hook write failed") }
	out.Reset()
	errb.Reset()
	if rc := Main(tg, []string{"-wasm", wasmPath, "-seeds", "1:1"}, &out, &errb); rc != 2 || strings.Contains(out.String(), "TOTAL") || errb.String() != "fakesim: hook write failed\n" {
		t.Fatalf("Write error: rc=%d stderr=%q stdout:\n%s", rc, errb.String(), out.String())
	}
	// A Setup error exits 2 before any seed runs.
	tg.Extra.Setup = func(c *Config) error { return errors.New("hook setup failed") }
	rec = nil
	out.Reset()
	errb.Reset()
	if rc := Main(tg, []string{"-wasm", wasmPath, "-seeds", "1:1"}, &out, &errb); rc != 2 || out.Len() != 0 || errb.String() != "fakesim: hook setup failed\n" || !slices.Equal(rec, []string{"parse"}) {
		t.Fatalf("Setup error: rc=%d steps %q stderr=%q stdout:\n%s", rc, rec, errb.String(), out.String())
	}
}

// Every required field is checked; Known.Run is required with Known, and
// RunSeed replaces Check (a target with RunSeed and no Check validates, one
// with both is refused: Run never reads Check beside RunSeed). Extra.Parse
// and Extra.Run are required with Extra, which also makes Check optional.
func TestValidate(t *testing.T) {
	if err := Validate(fakeTarget(true, true)); err != nil {
		t.Fatalf("full target: %v", err)
	}
	hook := fakeTarget(false, false)
	hook.Check = nil
	hook.RunSeed = func([]byte, uint64, sim.RaftOptions, time.Duration) (*scenario.Outcome, *fakeReport, error) {
		return nil, nil, errors.New("unused")
	}
	if err := Validate(hook); err != nil {
		t.Fatalf("RunSeed without Check: %v", err)
	}
	hook.Check = fakeCheck
	if err := Validate(hook); err == nil || !strings.Contains(err.Error(), "both set") {
		t.Fatalf("Check and RunSeed both set: %v", err)
	}
	parse := func(args []string, stderr io.Writer) (*Config, error) { return &Config{}, nil }
	run := func(t Target[fakeReport], c *Config, s uint64, reg knownbug.Registry) (SeedResult[fakeReport], error) {
		return SeedResult[fakeReport]{}, nil
	}
	extra := fakeTarget(true, true)
	extra.Check = nil
	extra.Extra = &Hook[fakeReport]{Parse: parse, Run: run}
	if err := Validate(extra); err != nil {
		t.Fatalf("Extra.Run without Check: %v", err)
	}
	for name, mod := range map[string]func(*Target[fakeReport]){
		"Prog":        func(t *Target[fakeReport]) { t.Prog = "" },
		"Name":        func(t *Target[fakeReport]) { t.Name = "" },
		"DefaultWASM": func(t *Target[fakeReport]) { t.DefaultWASM = "" },
		"Timeout":     func(t *Target[fakeReport]) { t.Timeout = 0 },
		"TimeoutHelp": func(t *Target[fakeReport]) { t.TimeoutHelp = "" },
		"Check":       func(t *Target[fakeReport]) { t.Check = nil },
		"Verdict":     func(t *Target[fakeReport]) { t.Verdict = nil },
		"Classes":     func(t *Target[fakeReport]) { t.Classes = nil },
		"WarnClasses": func(t *Target[fakeReport]) { t.WarnClasses = nil },
		"Lines":       func(t *Target[fakeReport]) { t.Lines = nil },
		"Known.Run":   func(t *Target[fakeReport]) { t.Known.Run = nil },
		"Extra.Parse": func(t *Target[fakeReport]) { t.Extra = &Hook[fakeReport]{} },
		"Extra.Run":   func(t *Target[fakeReport]) { t.Extra = &Hook[fakeReport]{Parse: parse} },
	} {
		tg := fakeTarget(true, true)
		mod(&tg)
		if err := Validate(tg); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s unset: %v", name, err)
		}
	}
}

// Judge turns only a violating seed known, known-warn only through Warn.
func TestJudge(t *testing.T) {
	reg := synthetic(t)
	for _, c := range []struct {
		name        string
		known, warn bool
		rep         *fakeReport
		v, want     string
	}{
		{"violating, explained", true, false, &fakeReport{viol: []string{"fake-class"}, warn: []string{"w"}}, Violating, Known},
		{"violating, explained, Warn holds", true, true, &fakeReport{viol: []string{"fake-class"}, warn: []string{"w"}}, Violating, KnownWarn},
		{"violating, explained, Warn false", true, true, &fakeReport{viol: []string{"fake-class"}}, Violating, Known},
		{"violating, not explained", true, false, &fakeReport{viol: []string{"other"}}, Violating, Violating},
		{"inconclusive", true, false, &fakeReport{viol: []string{"fake-class"}}, Inconclusive, Inconclusive},
		{"errored", true, false, &fakeReport{viol: []string{"fake-class"}}, Errored, Errored},
		{"Known nil", false, false, &fakeReport{viol: []string{"fake-class"}}, Violating, Violating},
	} {
		r := SeedResult[fakeReport]{Rep: c.rep, Verdict: c.v, Plan: &host.Plan{}}
		Judge(fakeTarget(c.known, c.warn), reg, &r)
		if r.Verdict != c.want || (r.Known != nil) != (c.want == Known || c.want == KnownWarn) {
			t.Errorf("%s: verdict %s known %v, want %s", c.name, r.Verdict, r.Known, c.want)
		}
	}
}

// TOTAL known=N counts seeds, not rows: 3 known seeds over 2 rows print
// known=3, and each row gets its own KNOWN line with its own seed count.
func TestTallyKnownCountsSeeds(t *testing.T) {
	y := NewTally(fakeTarget(true, false))
	for _, r := range []SeedResult[fakeReport]{
		{Seed: 5, Verdict: Known, Known: []string{"row-b"}, Rep: &fakeReport{}},
		{Seed: 7, Verdict: Known, Known: []string{"row-b"}, Rep: &fakeReport{}},
		{Seed: 9, Verdict: Known, Known: []string{"row-a", "row-b"}, Rep: &fakeReport{}},
		{Seed: 1, Verdict: Clean, Rep: &fakeReport{}},
		{Seed: 2, Err: errors.New("x")},
	} {
		y.Add(r)
	}
	var b bytes.Buffer
	y.Report(&b, &Config{Jobs: 2})
	got := strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
	if len(got) != 3 || !strings.HasSuffix(got[0], " known=3") || !strings.Contains(got[0], " map[clean:1 errored:1 known:3] ") {
		t.Fatalf("lines = %q", got)
	}
	if got[1] != `KNOWN "row-a" x1 [9]` || got[2] != `KNOWN "row-b" x3 [5 7 9]` {
		t.Errorf("KNOWN lines = %q", got[1:])
	}
	if len(y.rows) != 5 {
		t.Errorf("rows = %v, want one per seed", y.rows)
	}
	var none bytes.Buffer
	NewTally(fakeTarget(false, false)).Report(&none, &Config{})
	zero := fmt.Sprint(sim.Args(sim.RaftOptions{}))
	if s := none.String(); strings.Contains(s, "known") || !strings.HasSuffix(s, " options="+zero+"\n") {
		t.Errorf("no Known: %q", s)
	}
	// A known-warn seed: every warning class it carries becomes a WCLASS line
	// (all entries, not the first or the last only), and its rows are KNOWN.
	yw := NewTally(fakeTarget(true, true))
	yw.Add(SeedResult[fakeReport]{Seed: 8, Verdict: KnownWarn, Known: []string{"row-a", "row-b"},
		Rep: &fakeReport{viol: []string{"fake-class"}, warn: []string{"w1", "w2", "w3"}}})
	var wb bytes.Buffer
	yw.Report(&wb, &Config{})
	wantW := []string{`KNOWN "row-a" x1 [8]`, `KNOWN "row-b" x1 [8]`,
		`WCLASS "w1" x1 [8]`, `WCLASS "w2" x1 [8]`, `WCLASS "w3" x1 [8]`}
	for _, w := range wantW {
		if !strings.Contains(wb.String(), w+"\n") {
			t.Errorf("known-warn report missing %q:\n%s", w, wb.String())
		}
	}
	tg := fakeTarget(false, false)
	tg.TotalSuffix = func(rs []SeedResult[fakeReport]) string { return fmt.Sprintf(" n=%d", len(rs)) }
	ys := NewTally(tg)
	ys.Add(SeedResult[fakeReport]{Seed: 1, Verdict: Clean, Rep: &fakeReport{}, Trace: []byte("t")})
	ys.Add(SeedResult[fakeReport]{Seed: 2, Err: errors.New("x")})
	var sb bytes.Buffer
	ys.Report(&sb, &Config{})
	if s := sb.String(); !strings.HasSuffix(s, " options="+zero+" n=1\n") || ys.results[0].Trace != nil {
		t.Errorf("TotalSuffix: %q", s)
	}
}

// Known and errored-free failing seeds keep the sweep's exit at 1; a
// known-warn seed exits 1 like an inconclusive one, known alone exits 0.
func TestExitCode(t *testing.T) {
	for _, c := range []struct {
		m    map[string]int
		want int
	}{
		{map[string]int{}, 0},
		{map[string]int{Clean: 3}, 0},
		{map[string]int{Clean: 3, Inconclusive: 1}, 1},
		{map[string]int{Violating: 1}, 1},
		{map[string]int{Errored: 1}, 1},
		{map[string]int{Known: 3}, 0},
		{map[string]int{Known: 2, Violating: 1}, 1},
		{map[string]int{Known: 2, Inconclusive: 1}, 1},
		{map[string]int{KnownWarn: 2, Errored: 1}, 1},
		// A known-warn seed fails the sweep like an inconclusive one: a row
		// explains violations, never a warning.
		{map[string]int{KnownWarn: 1, Known: 1, Clean: 1}, 1},
	} {
		if got := ExitCode(c.m); got != c.want {
			t.Errorf("ExitCode(%v) = %d, want %d", c.m, got, c.want)
		}
	}
}

func TestOutSub(t *testing.T) {
	for v, want := range map[string]string{Known: "known", KnownWarn: "known", Violating: "fail", Inconclusive: "fail", Errored: "fail"} {
		if got := OutSub(v); got != want {
			t.Errorf("OutSub(%s) = %s, want %s", v, got, want)
		}
	}
}

// classLines sorts each class's seeds and the lines, and caps at 10 seeds.
func TestClassLines(t *testing.T) {
	many := []uint64{12, 11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1}
	got := classLines(map[string][]uint64{"b": {3, 1, 2}, "a": many})
	want := []string{`"a" x12 (first [1 2 3 4 5 6 7 8 9 10])`, `"b" x3 [1 2 3]`}
	if !slices.Equal(got, want) {
		t.Errorf("classLines = %q, want %q", got, want)
	}
	if many[0] != 12 {
		t.Errorf("classLines sorted its input in place")
	}
	ten := []uint64{10, 9, 8, 7, 6, 5, 4, 3, 2, 1}
	eleven := append([]uint64{11}, ten...)
	got = classLines(map[string][]uint64{"ten": ten, "eleven": eleven})
	want = []string{`"eleven" x11 (first [1 2 3 4 5 6 7 8 9 10])`, `"ten" x10 [1 2 3 4 5 6 7 8 9 10]`}
	if !slices.Equal(got, want) {
		t.Errorf("classLines at the cap = %q, want %q", got, want)
	}
}

// FirstFault is the minimum planned fault time, -1 without faults, 0 when it
// cannot say.
func TestFirstFault(t *testing.T) {
	two := &host.Plan{Faults: []host.FaultEvent{{ID: 1, At: host.Dur(3 * time.Second)}, {ID: 0, At: host.Dur(2 * time.Second)}}}
	o := sim.RaftOptions{Faults: 4}
	if got := FirstFault(two, o); got != 2*time.Second {
		t.Errorf("min of the plan's faults = %v, want 2s", got)
	}
	if got := FirstFault(&host.Plan{}, sim.RaftOptions{}); got != -1 {
		t.Errorf("no faults = %v, want -1", got)
	}
	if got := FirstFault(&host.Plan{}, o); got != 0 {
		t.Errorf("faults asked, none planned = %v, want 0", got)
	}
	if got := FirstFault(nil, o); got != 0 {
		t.Errorf("no plan = %v, want 0", got)
	}
	for name, set := range map[string]func(*sim.RaftOptions){
		"eio":         func(o *sim.RaftOptions) { o.EIO = 0.1 },
		"enospc":      func(o *sim.RaftOptions) { o.ENOSPC = 0.1 },
		"lostfsync":   func(o *sim.RaftOptions) { o.LostFsync = 0.1 },
		"drop":        func(o *sim.RaftOptions) { o.Drop = 0.1 },
		"torn":        func(o *sim.RaftOptions) { o.Torn = true },
		"tornprofile": func(o *sim.RaftOptions) { o.TornProfile = disk.TornOrdered },
		"picks":       func(o *sim.RaftOptions) { o.Picks = []host.DiskPick{{Node: 1, Op: 3, Errno: disk.EIO}} },
	} {
		oo := o
		set(&oo)
		if got := FirstFault(two, oo); got != 0 {
			t.Errorf("%s = %v, want 0 (the plan does not list it)", name, got)
		}
	}
}

// TestWriteSeedTargetHeader: writeSeed's trace header names the target that
// ran (Header.Target = Target.Name, the judge host's registry-side name), so
// a reader of the stored trace — mangosim replay — can tell whose trace it is
// instead of judging it with the default target's checker. The name is the
// target's own, not a default: this target is "paxi", not "raft".
func TestWriteSeedTargetHeader(t *testing.T) {
	tg := fakeTarget(false, false)
	tg.Name = "paxi"
	dir := t.TempDir()
	if _, stderr, rc := sweepOut(t, tg, "-seeds", "1:1", "-out", dir); rc != 1 || stderr != "" {
		t.Fatalf("sweep: rc=%d stderr=%q", rc, stderr)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "fail", "1", "trace.txt"))
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if h.Target != "paxi" {
		t.Fatalf("writeSeed header Target %q, want the target's own name %q", h.Target, "paxi")
	}
}
