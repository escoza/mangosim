package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"go.escoza.com/mangosim/diag"
)

// noVerdictDir is the fixture of the NO VERDICT line.
const noVerdictDir = "testdata/exec/noverdict"

// TestNoVerdictLine is PR D's state matrix: {failed 0, 1} x {unsupported 0,
// 1} x {inconclusive 0, 1} x {skipped 0, 1}, then the three excuses, the
// package-level unsupported path, internal errors, a skip told by the typed
// field and not by its reason text, and tests whose seeds mix a skip with
// another inconclusive, an unsupported call or an unknown class. Each row is
// the exit code execExit gives and the verdict line printVerdict prints
// after it. TestNoVerdictSeedSets covers every seed-class set of one test.
func TestNoVerdictLine(t *testing.T) {
	const uReason = "syscall: statfs is not implemented (the host ended the guest)"
	tst := func(name, rollup, reason string, seeds ...execRecord) execTest {
		return execTest{Name: name, Rollup: rollup, Reason: reason, Seeds: seeds}
	}
	var (
		pass  = tst("TestP", rollStablePass, "", execRecord{Class: clsPass})
		fail  = tst("TestF", rollStableFail, "--- FAIL", execRecord{Class: clsFail})
		uns   = tst("TestU", rollUnsupported, uReason, execRecord{Class: clsUnsupported, Reason: uReason})
		uns2  = tst("TestU2", rollUnsupported, "fs: other is not implemented", execRecord{Class: clsUnsupported})
		inc   = tst("TestI", rollInconclusive, "exit 0 without a verdict for the test", execRecord{Class: clsInconclusive})
		skip  = tst("TestS", rollInconclusive, "t.Skip: x", execRecord{Class: clsInconclusive, Reason: "t.Skip: x", Skipped: true})
		fake  = tst("TestFake", rollInconclusive, "t.Skip: not a skip", execRecord{Class: clsInconclusive, Reason: "t.Skip: not a skip"})
		mixed = tst("TestM", rollInconclusive, "t.Skip: x", execRecord{Class: clsInconclusive, Skipped: true}, execRecord{Class: clsInconclusive}, execRecord{Class: clsPass})
		skipP = tst("TestSP", rollInconclusive, "t.Skip: x", execRecord{Class: clsPass}, execRecord{Class: clsInconclusive, Skipped: true})
		// The fail-closed roll-up: inconclusive with no inconclusive seed (no
		// seed of a known class). It is not a skip.
		noInc = tst("TestN", rollInconclusive, "no seed produced a known class", execRecord{Class: "bogus"})
		zero  = tst("TestZ", rollInconclusive, "no seed produced a known class")
		// A skip beside an unsupported seed rolls up inconclusive (rollup's
		// rank); the line names the first unsupported seed's call.
		skipU = tst("TestSU", rollInconclusive, "t.Skip: x", execRecord{Class: clsInconclusive, Skipped: true}, execRecord{Class: clsUnsupported, Reason: uReason}, execRecord{Class: clsUnsupported, Reason: "fs: other is not implemented"})
		skipB = tst("TestSB", rollInconclusive, "t.Skip: x", execRecord{Class: clsInconclusive, Skipped: true}, execRecord{Class: "bogus"})
		flaky = tst("TestFl", rollFlaky, "1 of 2 seeds fail", execRecord{Class: clsFail}, execRecord{Class: clsPass})
		intl  = tst("TestX", rollInternal, "host: boom", execRecord{Class: clsInternal})
	)
	nv := func(terms, anchor string) string {
		return "mangosim exec: p: NO VERDICT (exit 3): " + terms + "; see " + diag.DocsURL + "#" + anchor
	}
	const u1 = "1 unsupported (TestU: " + uReason + ")"
	const only = " (every test that did not pass called t.Skip)"
	for _, c := range []struct {
		name     string
		o        execOpts
		pkgUns   string // rep.Unsupported: the package-level path, no tests
		tests    []execTest
		wantExit int
		want     string
	}{
		// The 16 cells of {failed} x {unsupported} x {inconclusive} x {skipped}.
		{name: "f0 u0 i0 s0", tests: []execTest{pass}, wantExit: 0, want: "PASS"},
		{name: "f0 u0 i0 s1", tests: []execTest{pass, skip}, wantExit: 3, want: nv("0 failed, 1 skipped"+only, "skipped-tests")},
		{name: "f0 u0 i1 s0", tests: []execTest{pass, inc}, wantExit: 3, want: nv("0 failed, 1 inconclusive", "inconclusive")},
		{name: "f0 u0 i1 s1", tests: []execTest{pass, inc, skip}, wantExit: 3, want: nv("0 failed, 1 inconclusive, 1 skipped", "inconclusive")},
		{name: "f0 u1 i0 s0", tests: []execTest{pass, uns}, wantExit: 3, want: nv("0 failed, "+u1, "unsupported-call")},
		{name: "f0 u1 i0 s1", tests: []execTest{pass, uns, skip}, wantExit: 3, want: nv("0 failed, "+u1+", 1 skipped", "unsupported-call")},
		{name: "f0 u1 i1 s0", tests: []execTest{pass, uns, inc}, wantExit: 3, want: nv("0 failed, "+u1+", 1 inconclusive", "unsupported-call")},
		{name: "f0 u1 i1 s1", tests: []execTest{pass, uns, inc, skip}, wantExit: 3, want: nv("0 failed, "+u1+", 1 inconclusive, 1 skipped", "unsupported-call")},
		{name: "f1 u0 i0 s0", tests: []execTest{pass, fail}, wantExit: 1, want: "FAIL"},
		{name: "f1 u0 i0 s1", tests: []execTest{fail, skip}, wantExit: 1, want: "FAIL"},
		{name: "f1 u0 i1 s0", tests: []execTest{fail, inc}, wantExit: 1, want: "FAIL"},
		{name: "f1 u0 i1 s1", tests: []execTest{fail, inc, skip}, wantExit: 1, want: "FAIL"},
		{name: "f1 u1 i0 s0", tests: []execTest{fail, uns}, wantExit: 1, want: "FAIL"},
		{name: "f1 u1 i0 s1", tests: []execTest{fail, uns, skip}, wantExit: 1, want: "FAIL"},
		{name: "f1 u1 i1 s0", tests: []execTest{fail, uns, inc}, wantExit: 1, want: "FAIL"},
		{name: "f1 u1 i1 s1", tests: []execTest{fail, uns, inc, skip}, wantExit: 1, want: "FAIL"},
		// The excuses: an excused class leaves the line, and the anchor moves
		// to the class that is left.
		{name: "unsOK u1", o: execOpts{excused: exc(rollUnsupported)}, tests: []execTest{pass, uns}, wantExit: 0, want: "PASS"},
		{name: "unsOK u1 s1: no skip-only wording", o: execOpts{excused: exc(rollUnsupported)}, tests: []execTest{uns, skip}, wantExit: 3, want: nv("0 failed, 1 skipped", "skipped-tests")},
		{name: "unsOK u1 i1", o: execOpts{excused: exc(rollUnsupported)}, tests: []execTest{uns, inc}, wantExit: 3, want: nv("0 failed, 1 inconclusive", "inconclusive")},
		{name: "incOK i1 s1", o: execOpts{excused: exc(rollInconclusive)}, tests: []execTest{pass, inc, skip}, wantExit: 0, want: "PASS"},
		{name: "incOK u1 i1 s1", o: execOpts{excused: exc(rollInconclusive)}, tests: []execTest{uns, inc, skip}, wantExit: 3, want: nv("0 failed, "+u1, "unsupported-call")},
		{name: "incOK unsOK u1 i1 s1", o: execOpts{excused: exc(rollInconclusive, rollUnsupported)}, tests: []execTest{uns, inc, skip}, wantExit: 0, want: "PASS"},
		{name: "flakyOK flaky", o: execOpts{excused: exc(rollFlaky)}, tests: []execTest{flaky}, wantExit: 0, want: "PASS"},
		{name: "flakyOK flaky s1: no skip-only wording", o: execOpts{excused: exc(rollFlaky)}, tests: []execTest{flaky, skip}, wantExit: 3, want: nv("0 failed, 1 skipped", "skipped-tests")},
		{name: "flaky u1, no excuse", tests: []execTest{flaky, uns}, wantExit: 1, want: "FAIL"},
		{name: "internal u1 (exit 2)", o: execOpts{excused: exc(rollUnsupported, rollInconclusive, rollFlaky)}, tests: []execTest{intl, uns}, wantExit: 2, want: "FAIL"},
		// The package-level unsupported path (no test run).
		{name: "package unsupported", pkgUns: "client x", wantExit: 3, want: nv("0 failed, 1 unsupported (no test run: client x)", "unsupported-call")},
		{name: "package unsupported, unsOK", o: execOpts{excused: exc(rollUnsupported)}, pkgUns: "client x", wantExit: 0, want: "PASS"},
		// The skip is the typed field: a "t.Skip:" reason without it is an
		// inconclusive, and one non-skip inconclusive seed makes the test one.
		{name: "skip reason text without the field", tests: []execTest{fake}, wantExit: 3, want: nv("0 failed, 1 inconclusive", "inconclusive")},
		{name: "mixed seeds", tests: []execTest{mixed}, wantExit: 3, want: nv("0 failed, 1 inconclusive", "inconclusive")},
		{name: "no inconclusive seed", tests: []execTest{noInc}, wantExit: 3, want: nv("0 failed, 1 inconclusive", "inconclusive")},
		{name: "skip at one seed, pass at another", tests: []execTest{skipP}, wantExit: 3, want: nv("0 failed, 1 skipped"+only, "skipped-tests")},
		{name: "no seed at all", tests: []execTest{zero}, wantExit: 3, want: nv("0 failed, 1 inconclusive", "inconclusive")},
		// A skip beside an unsupported seed: the call wins, the first one is
		// named; with that call excused, the test is no skip but an
		// inconclusive. A skip beside an unknown class is no skip either.
		{name: "skip and unsupported seeds", tests: []execTest{pass, skipU}, wantExit: 3, want: nv("0 failed, 1 unsupported (TestSU: "+uReason+")", "unsupported-call")},
		{name: "skip and unsupported seeds, beside a skip", tests: []execTest{skip, skipU}, wantExit: 3, want: nv("0 failed, 1 unsupported (TestSU: "+uReason+"), 1 skipped", "unsupported-call")},
		{name: "unsOK skip and unsupported seeds", o: execOpts{excused: exc(rollUnsupported)}, tests: []execTest{pass, skipU}, wantExit: 3, want: nv("0 failed, 1 inconclusive", "inconclusive")},
		{name: "skip and unknown-class seeds", tests: []execTest{pass, skipB}, wantExit: 3, want: nv("0 failed, 1 inconclusive", "inconclusive")},
		// Two unsupported tests: the count is 2 and the first is named.
		{name: "two unsupported", tests: []execTest{uns, uns2, skip}, wantExit: 3, want: nv("0 failed, 2 unsupported (TestU: "+uReason+"), 1 skipped", "unsupported-call")},
		{name: "two skipped", tests: []execTest{pass, skip, skipP}, wantExit: 3, want: nv("0 failed, 2 skipped"+only, "skipped-tests")},
	} {
		rep := &execReport{Package: "p", Unsupported: c.pkgUns, Tests: c.tests}
		rep.Exit = execExit(rep, &c.o)
		var b bytes.Buffer
		printVerdict(&b, rep, &c.o)
		if got := strings.TrimSuffix(b.String(), "\n"); rep.Exit != c.wantExit || got != c.want {
			t.Errorf("%s: exit %d, line\n %q\nwant exit %d, line\n %q", c.name, rep.Exit, got, c.wantExit, c.want)
		}
	}
}

// The seeds of TestNoVerdictSeedSets, one bit each.
const (
	sPass = 1 << iota
	sSkip
	sInc
	sUns
	sBogus
	sAll = sPass | sSkip | sInc | sUns | sBogus
)

// uReason is the unsupported seed's reason in TestNoVerdictSeedSets.
const uReason = "syscall: statfs is not implemented (the host ended the guest)"

// nvSeedOf is the record of each seed bit of TestNoVerdictSeedSets.
var nvSeedOf = map[int]execRecord{
	sPass:  {Class: clsPass},
	sSkip:  {Class: clsInconclusive, Reason: "t.Skip: x", Skipped: true},
	sInc:   {Class: clsInconclusive, Reason: "exit 0 without a verdict for the test"},
	sUns:   {Class: clsUnsupported, Reason: uReason},
	sBogus: {Class: "bogus"},
}

// TestNoVerdictSeedSets is the rule as a whole, over one test whose seeds
// are every non-empty set of {pass, skip, inconclusive, unsupported,
// unknown class}, each set in every order (seedOrders, numbered from 1 in
// that order as a run records them), under every combination of
// MANGOSIM_UNSUPPORTED_OK and MANGOSIM_INCONCLUSIVE_OK. The test is rolled
// up by the real rollTest and judged by the real execExit and printVerdict;
// the expected term is written out here, per seed and not per roll-up, and
// does not depend on the order: an unexcused unsupported seed is named, else
// an unexcused skip, inconclusive or unknown-class seed makes the test a
// skip when every seed that is not a pass skipped, else an inconclusive.
func TestNoVerdictSeedSets(t *testing.T) {
	for set := 1; set <= sAll; set++ {
		var bits []int
		for bit := sPass; bit <= sBogus; bit <<= 1 {
			if set&bit != 0 {
				bits = append(bits, bit)
			}
		}
		for _, order := range seedOrders(bits) {
			var recs []execRecord
			for _, bit := range order {
				r := nvSeedOf[bit]
				r.Seed = uint64(len(recs) + 1)
				recs = append(recs, r)
			}
			noVerdictSeedSet(t, set, order, recs)
		}
	}
}

// noVerdictSeedSet judges one order of one seed set of TestNoVerdictSeedSets.
func noVerdictSeedSet(t *testing.T, set int, order []int, recs []execRecord) {
	t.Helper()
	nv := func(terms, anchor string) string {
		return "mangosim exec: p: NO VERDICT (exit 3): 0 failed, " + terms + "; see " + diag.DocsURL + "#" + anchor
	}
	// rollup's rank on these classes: inconclusive > unsupported >
	// unknown class (inconclusive, fail-closed) > pass.
	wantRoll := rollStablePass
	switch {
	case set&(sSkip|sInc) != 0:
		wantRoll = rollInconclusive
	case set&sUns != 0:
		wantRoll = rollUnsupported
	case set&sBogus != 0:
		wantRoll = rollInconclusive
	}
	tt := rollTest("TestT", recs)
	if tt.Rollup != wantRoll {
		t.Fatalf("seed set %05b in order %v: rollup %s, want %s", set, order, tt.Rollup, wantRoll)
	}
	for _, o := range []execOpts{{}, {excused: exc(rollUnsupported)}, {excused: exc(rollInconclusive)}, {excused: exc(rollInconclusive, rollUnsupported)}} {
		want := "PASS"
		switch {
		case set&sUns != 0 && !o.excused[rollUnsupported]:
			want = nv("1 unsupported (TestT: "+uReason+")", "unsupported-call")
		case set&(sSkip|sInc|sBogus) != 0 && !o.excused[rollInconclusive] && set&^sPass == sSkip:
			want = nv("1 skipped (every test that did not pass called t.Skip)", "skipped-tests")
		case set&(sSkip|sInc|sBogus) != 0 && !o.excused[rollInconclusive]:
			want = nv("1 inconclusive", "inconclusive")
		}
		wantExit := 3
		if want == "PASS" {
			wantExit = 0
		}
		rep := &execReport{Package: "p", Tests: []execTest{tt}}
		rep.Exit = execExit(rep, &o)
		var b bytes.Buffer
		printVerdict(&b, rep, &o)
		if got := strings.TrimSuffix(b.String(), "\n"); rep.Exit != wantExit || got != want {
			t.Errorf("seed set %05b in order %v, %s: exit %d, line\n %q\nwant exit %d, line\n %q", set, order, okSet(o), rep.Exit, got, wantExit, want)
		}
	}
}

// TestNoVerdictAnchors: every anchor the NO VERDICT line can name is a
// heading of the limits page it links to.
func TestNoVerdictAnchors(t *testing.T) {
	// From the module root, not the repo root: a dispatched copy holds the module dir only, so drop
	// DocsFile's first element (the module dir's name). After the export the module root is the
	// repository root and DocsFile already starts with docs/: keep it whole.
	rel := diag.DocsFile
	if !strings.HasPrefix(rel, "docs/") {
		_, rel, _ = strings.Cut(rel, "/")
	}
	b, err := os.ReadFile(filepath.Join(moduleRoot(), rel))
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"unsupported-call", "inconclusive", "skipped-tests"} {
		if !regexp.MustCompile(`(?m)^#+ ` + regexp.QuoteMeta(a) + `$`).Match(b) {
			t.Errorf("%s has no heading for #%s", diag.DocsFile, a)
		}
	}
}

// noVerdictPkg is the fixture's import path: the module path (taken from an
// imported package's type, so the release rename needs no edit here) plus the
// fixture's directory.
func noVerdictPkg() string {
	return path.Dir(reflect.TypeOf(diag.Finding{}).PkgPath()) + "/cmd/mangosim/" + noVerdictDir
}

// TestExecNoVerdict runs the fixture: an exit-3 run ends with the NO VERDICT
// line in place of FAIL, a run with a failure keeps FAIL, and report.json,
// read as raw JSON and not back into execReport, has the key "skipped": true
// on the skipped test's records and no "skipped" key on any other.
func TestExecNoVerdict(t *testing.T) {
	wasm := buildStdWasm(t, noVerdictDir, "syscall")
	pkg := noVerdictPkg()
	for _, c := range []struct {
		name, run string
		env       map[string]string
		wantExit  int
		want      string
	}{
		{"unsupported and skip", "^(TestPass|TestStatfs|TestSkip)$", nil, 3,
			"mangosim exec: " + pkg + ": NO VERDICT (exit 3): 0 failed, 1 unsupported (TestStatfs: syscall: statfs is not implemented (the host ended the guest)), 1 skipped; see " + diag.DocsURL + "#unsupported-call"},
		{"skip only", "^(TestPass|TestSkip)$", nil, 3,
			"mangosim exec: " + pkg + ": NO VERDICT (exit 3): 0 failed, 1 skipped (every test that did not pass called t.Skip); see " + diag.DocsURL + "#skipped-tests"},
		{"inconclusive and skip", "^(TestExitZero|TestSkip)$", nil, 3,
			"mangosim exec: " + pkg + ": NO VERDICT (exit 3): 0 failed, 1 inconclusive, 1 skipped; see " + diag.DocsURL + "#inconclusive"},
		{"failure and unsupported", "^(TestFail|TestStatfs)$", nil, 1, "FAIL"},
		{"unsupported excused", "^(TestPass|TestStatfs)$", map[string]string{"MANGOSIM_UNSUPPORTED_OK": "1"}, 0, "PASS"},
		// One test whose seeds skip or make the unsupported call: each excuse
		// covers only its own seeds.
		{"mixed seeds, inconclusive excused", "^TestMixed$", map[string]string{"MANGOSIM_SEEDS": "1:8", "MANGOSIM_INCONCLUSIVE_OK": "1"}, 3,
			"mangosim exec: " + pkg + ": NO VERDICT (exit 3): 0 failed, 1 unsupported (TestMixed: syscall: statfs is not implemented (the host ended the guest)); see " + diag.DocsURL + "#unsupported-call"},
		{"mixed seeds, unsupported excused", "^TestMixed$", map[string]string{"MANGOSIM_SEEDS": "1:8", "MANGOSIM_UNSUPPORTED_OK": "1"}, 3,
			"mangosim exec: " + pkg + ": NO VERDICT (exit 3): 0 failed, 1 inconclusive; see " + diag.DocsURL + "#inconclusive"},
		{"mixed seeds, both excused", "^TestMixed$", map[string]string{"MANGOSIM_SEEDS": "1:8", "MANGOSIM_INCONCLUSIVE_OK": "1", "MANGOSIM_UNSUPPORTED_OK": "1"}, 0, "PASS"},
	} {
		env := map[string]string{"MANGOSIM_OUT": t.TempDir(), "MANGOSIM_SEEDS": "1:2", "MANGOSIM_J": "2"}
		for k, v := range c.env {
			env[k] = v
		}
		t.Chdir(filepath.Join(testWd, noVerdictDir))
		var so, se bytes.Buffer
		// No -test.paniconexit0: with it, TestExitZero's os.Exit(0) panics
		// and the test fails instead of ending without a verdict.
		rc := execMain([]string{wasm, "-test.timeout=10m0s", "-test.run=" + c.run}, func(k string) string { return env[k] }, &so, &se)
		lines := strings.Split(strings.TrimSuffix(so.String(), "\n"), "\n")
		if rc != c.wantExit || lines[len(lines)-1] != c.want {
			t.Errorf("%s: exit %d, last line\n %q\nwant exit %d, last line\n %q\nstdout:\n%s\nstderr:\n%s", c.name, rc, lines[len(lines)-1], c.wantExit, c.want, so.String(), se.String())
		}
		b, err := os.ReadFile(filepath.Join(execPkgOut(t, env["MANGOSIM_OUT"], noVerdictDir), "report.json"))
		if err != nil {
			t.Fatal(err)
		}
		var rep struct {
			Tests []struct {
				Name  string                       `json:"name"`
				Seeds []map[string]json.RawMessage `json:"seeds"`
			} `json:"tests"`
		}
		if err := json.Unmarshal(b, &rep); err != nil {
			t.Fatal(err)
		}
		skips := 0
		for _, tt := range rep.Tests {
			if tt.Name == "TestMixed" {
				continue // its seeds' two classes are pinned by the rows' lines
			}
			for _, s := range tt.Seeds {
				v, ok := s["skipped"]
				if tt.Name != "TestSkip" {
					if ok {
						t.Errorf("%s: %s seed %s: key \"skipped\": %s, want no such key", c.name, tt.Name, s["seed"], v)
					}
					continue
				}
				if string(v) != "true" || string(s["class"]) != `"inconclusive"` {
					t.Errorf("%s: TestSkip seed %s: \"class\": %s, \"skipped\": %s; want \"inconclusive\", true", c.name, s["seed"], s["class"], v)
				}
				skips++
			}
		}
		if want := strings.Contains(c.run, "TestSkip"); (skips == 2) != want {
			t.Errorf("%s: %d TestSkip seeds in report.json, want 2 if the run has TestSkip (seeds 1:2), else 0", c.name, skips)
		}
	}
}

// TestExecNoVerdictGoTest is the user's path: go test -exec 'mangosim exec' on
// a package with an unsupported test prints the NO VERDICT line directly
// above go test's own FAIL line and exits 1, and go test -json ends the
// package with a fail action (go test decides it from the exit status, not
// from the runner's last line). test2json files the runner's closing lines
// under the last test that ran (TestStatfs, which has no --- line), so the
// NO VERDICT line is looked for in every output event of the package.
func TestExecNoVerdictGoTest(t *testing.T) {
	if testing.Short() {
		t.Skip("builds mangosim and runs go test twice")
	}
	bin := buildMangosim(t)
	pkg := noVerdictPkg()
	// the fixture compiles only with the syscall set (its unsupported test
	// calls syscall.Statfs, undefined on stock wasip1)
	sets, err := stdSets("syscall")
	if err != nil {
		t.Fatal(err)
	}
	kvs, err := stdEnvPairs(sets, t.TempDir(), os.Getenv("GOFLAGS"), os.Getenv("PATH"))
	if err != nil {
		skipNoOverlay(t, err)
	}
	want := "mangosim exec: " + pkg + ": NO VERDICT (exit 3): 0 failed, 1 unsupported (TestStatfs: syscall: statfs is not implemented (the host ended the guest)); see " + diag.DocsURL + "#unsupported-call"
	goTest := func(asJSON bool) (string, error) {
		args := []string{"test", "-count=1", "-exec", bin + " exec", "-run", "^(TestPass|TestStatfs)$"}
		if asJSON {
			args = append(args, "-json")
		}
		c := exec.Command("go", append(args, ".")...)
		c.Dir = filepath.Join(testWd, noVerdictDir)
		c.Env = append(os.Environ(), append(kvs, "GOOS=wasip1", "GOARCH=wasm", "MANGOSIM_OUT="+t.TempDir(), "MANGOSIM_SEEDS=1:2", "MANGOSIM_J=2")...)
		var so, se bytes.Buffer
		c.Stdout, c.Stderr = &so, &se
		err := c.Run()
		return so.String() + se.String(), err
	}

	out, err := goTest(false)
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 1 {
		t.Fatalf("go test -exec: %v, want exit 1\n%s", err, out)
	}
	// go test ends with its own lone FAIL summary after the package's FAIL
	// line; the runner's lines all come before that package line.
	lines := strings.Split(out, "\n")
	found := false
	for i, l := range lines {
		if strings.HasPrefix(l, "FAIL\t"+pkg+"\t") {
			break
		}
		if l == want {
			found = true
			if i+1 >= len(lines) || !strings.HasPrefix(lines[i+1], "FAIL\t"+pkg+"\t") {
				t.Errorf("the line after the NO VERDICT line is not go test's FAIL line\n%s", out)
			}
		}
		if l == "FAIL" {
			t.Errorf("a bare FAIL line from the runner at exit 3\n%s", out)
		}
	}
	if !found {
		t.Errorf("no NO VERDICT line %q\n%s", want, out)
	}

	out, err = goTest(true)
	if !errors.As(err, &ee) || ee.ExitCode() != 1 {
		t.Fatalf("go test -json -exec: %v, want exit 1\n%s", err, out)
	}
	var last, lastOut string
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var ev struct{ Action, Package, Test, Output string }
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Package != pkg {
			continue
		}
		if ev.Action == "output" && strings.HasPrefix(ev.Output, "mangosim exec: ") {
			lastOut = strings.TrimSuffix(ev.Output, "\n")
		}
		if ev.Action != "output" && ev.Test == "" {
			last = ev.Action
		}
	}
	if last != "fail" || lastOut != want {
		t.Errorf("go test -json: last package action %q (want fail), last runner line %q (want the NO VERDICT line)\n%s", last, lastOut, out)
	}

	// One test whose seeds skip or make the unsupported call: under go test
	// -exec each excuse alone leaves the other class's exit 3 (go test exits
	// 1 and the line names that class); only both together pass.
	nv := "mangosim exec: " + pkg + ": NO VERDICT (exit 3): 0 failed, "
	for _, c := range []struct {
		env  []string
		exit int
		want string // the start of a line of the output
	}{
		{[]string{"MANGOSIM_INCONCLUSIVE_OK=1"}, 1, nv + "1 unsupported (TestMixed: syscall: statfs is not implemented (the host ended the guest)); see " + diag.DocsURL + "#unsupported-call"},
		{[]string{"MANGOSIM_UNSUPPORTED_OK=1"}, 1, nv + "1 inconclusive; see " + diag.DocsURL + "#inconclusive"},
		{[]string{"MANGOSIM_INCONCLUSIVE_OK=1", "MANGOSIM_UNSUPPORTED_OK=1"}, 0, "ok  \t" + pkg + "\t"},
	} {
		cmd := exec.Command("go", "test", "-count=1", "-exec", bin+" exec", "-run", "^TestMixed$", ".")
		cmd.Dir = filepath.Join(testWd, noVerdictDir)
		cmd.Env = append(append(append(os.Environ(), kvs...), "GOOS=wasip1", "GOARCH=wasm", "MANGOSIM_OUT="+t.TempDir(), "MANGOSIM_SEEDS=1:8", "MANGOSIM_J=2"), c.env...)
		b, err := cmd.CombinedOutput()
		rc := 0
		if errors.As(err, &ee) {
			rc = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("%v: go test -exec: %v\n%s", c.env, err, b)
		}
		hit := false
		for _, l := range strings.Split(string(b), "\n") {
			hit = hit || strings.HasPrefix(l, c.want)
		}
		if rc != c.exit || !hit {
			t.Errorf("%v: go test -exec exits %d (want %d), want a line starting %q\n%s", c.env, rc, c.exit, c.want, b)
		}
	}
}
