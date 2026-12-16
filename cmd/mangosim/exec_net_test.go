package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.escoza.com/mangosim/stdoverlay"
)

// buildStdWasm is buildTestWasm with the stdlib overlay sets named by std
// ("net", "fastpath,net", ...) applied, as eval "$(mangosim env -std ...)" does.
func buildStdWasm(t *testing.T, dir, std string) string {
	t.Helper()
	sets, err := stdSets(std)
	if err != nil {
		t.Fatal(err)
	}
	kvs, err := stdEnvPairs(sets, t.TempDir(), os.Getenv("GOFLAGS"), os.Getenv("PATH"))
	if err != nil {
		skipNoOverlay(t, err)
	}
	out := filepath.Join(t.TempDir(), "pkg.test.wasm")
	cmd := exec.Command("go", "test", "-c", "-o", out, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), kvs...)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go test -c in %s (-std %s): %v\n%s", dir, std, err, b)
	}
	return out
}

// ciGomaxprocs is the GOMAXPROCS value that marks a gate run: CI's mangosim
// job (the CI workflow's env) and the unit gate (the gate script,
// "under CI's GOMAXPROCS=2 GOFLAGS=-p=2") both export GOMAXPROCS=2, and a
// developer box does not export it at all (Go defaults GOMAXPROCS internally
// without setting the env var, so even a 2-core box leaves it unset).
const ciGomaxprocs = "2"

// overlaySkipOrFail decides what a caller whose overlay-environment build
// returned err does with it (C1: skip only under both conditions). It skips
// only on stdoverlay.ErrUnknownToolchain (a Go release no set pins, SPEC
// invariant 1) and only outside a gate run: the gates' toolchain is pinned
// (go1.27.3 in ci.yml's local-go step), so an unknown toolchain there is a
// regression that must redden the gate,
// not a machine to skip on. Any other error fails everywhere, and a nil err
// fails too (every caller guards with err != nil; skipping on nil would
// silently skip a build that succeeded).
func overlaySkipOrFail(getenv func(string) string, err error) (skip bool, msg string) {
	if err == nil {
		return false, "nil overlay error: the caller's err != nil guard is missing"
	}
	if !errors.Is(err, stdoverlay.ErrUnknownToolchain) {
		return false, err.Error()
	}
	if getenv("GOMAXPROCS") == ciGomaxprocs {
		return false, fmt.Sprintf("no stdlib overlay for this toolchain under GOMAXPROCS=%s (CI/gate env): the gate's toolchain is pinned, so an unknown one is a regression, not a skip: %v", ciGomaxprocs, err)
	}
	return true, fmt.Sprintf("no stdlib overlay for this toolchain: %v", err)
}

// skipNoOverlay routes an overlay-environment error through overlaySkipOrFail
// (which see for the rule): skip only on an unknown toolchain outside a gate
// run, fail on anything else.
func skipNoOverlay(t testing.TB, err error) {
	t.Helper()
	skip, msg := overlaySkipOrFail(os.Getenv, err)
	if !skip {
		t.Fatal(msg)
	}
	t.Skipf("%s", msg)
}

// skipNoOverlayStderr is skipNoOverlay for an overlay failure that arrives as
// envCmd's output: envCmd prints the error itself and returns only an rc, so
// the decision is on the refusal's stable clause
// (stdoverlay.UnknownVersionPhrase) in the stderr, which carries none of the
// sentinel's words. Any other failure is a regression, not a toolchain to skip.
func skipNoOverlayStderr(t testing.TB, rc int, se string) {
	t.Helper()
	if !strings.Contains(se, stdoverlay.UnknownVersionPhrase) {
		t.Fatalf("mangosim env: exit %d: %s", rc, se)
	}
	t.Skipf("no stdlib overlay for this toolchain (exit %d): %s", rc, se)
}

// skipTB is a testing.TB stand-in for the guards' tests: it records Skipf and
// Fatal instead of running them, so a guard's decision is observable without
// ending the calling test. Like FailNow, Skipf and Fatal do not return: they
// set their flag and panic with skipTBStop, which tryGuard recovers. Any
// other TB call panics on the nil embedded interface, so a guard that grows
// one fails its test loudly.
type skipTB struct {
	testing.TB
	skipped bool // the stand-in saw Skipf; false until then
	failed  bool // the stand-in saw Fatal or Fatalf; false until then
}

type skipTBStop struct{}

func (f *skipTB) Helper()                           {}
func (f *skipTB) Fatal(args ...any)                 { f.failed = true; panic(skipTBStop{}) }
func (f *skipTB) Fatalf(format string, args ...any) { f.failed = true; panic(skipTBStop{}) }
func (f *skipTB) Skipf(format string, args ...any)  { f.skipped = true; panic(skipTBStop{}) }

// tryGuard runs f, swallowing the stand-in's stop panic and re-panicking
// anything else.
func tryGuard(f func()) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(skipTBStop); !ok {
				panic(r)
			}
		}
	}()
	f()
}

// TestSkipNoOverlay drives skipNoOverlay directly: a wrapped
// stdoverlay.ErrUnknownToolchain skips (outside the gate env) and fails
// under it, any other overlay error fails in both.
func TestSkipNoOverlay(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		gm   string // GOMAXPROCS value the row runs under ("" = unset, "2" = gate env)
		skip bool
	}{
		{"sentinel skips", fmt.Errorf("go1.99: GOROOT/src/net/x.go has sha256 42: %w", stdoverlay.ErrUnknownToolchain), "", true},
		{"sentinel fails under gate env", fmt.Errorf("go1.99: GOROOT/src/net/x.go has sha256 42: %w", stdoverlay.ErrUnknownToolchain), "2", false},
		{"other overlay error fails", errors.New("stdoverlay: write /cache/mangosim/std-x/overlay.json: permission denied"), "", false},
		{"other overlay error fails under gate env", errors.New("stdoverlay: write /cache/mangosim/std-x/overlay.json: permission denied"), "2", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("GOMAXPROCS", c.gm)
			tb := &skipTB{}
			tryGuard(func() { skipNoOverlay(tb, c.err) })
			if tb.skipped != c.skip || tb.failed == c.skip {
				t.Errorf("skipNoOverlay: skipped=%t failed=%t, want skipped=%t", tb.skipped, tb.failed, c.skip)
			}
		})
	}
}

// TestOverlaySkipOrFail is the decision table for overlaySkipOrFail: the
// product of the gate-env value (GOMAXPROCS == "2" or not, with a row on
// each numeric side and the near-miss shapes that must not read as "2") and
// the error class (nil, the sentinel, a wrapped sentinel, an unrelated
// overlay error).
func TestOverlaySkipOrFail(t *testing.T) {
	sentinel := fmt.Errorf("go1.99: GOROOT/src/net/x.go has sha256 42: %w", stdoverlay.ErrUnknownToolchain)
	other := errors.New("stdoverlay: write /cache/mangosim/std-x/overlay.json: permission denied")
	for _, c := range []struct {
		name    string
		gm      string // GOMAXPROCS value the row feeds the helper ("" = unset)
		err     error  // nil is a row: the decision must fail closed on it
		skip    bool   // wanted decision
		wantMsg string // substring the reported message must carry
	}{
		// Gate env set ("2") x every error class.
		{"gate env: sentinel fails", "2", sentinel, false, "GOMAXPROCS"},
		{"gate env: other overlay error fails", "2", other, false, "permission denied"},
		{"gate env: nil error fails", "2", nil, false, "nil overlay error"},
		// Gate env unset ("") x every error class.
		{"no gate env: sentinel skips", "", sentinel, true, "no stdlib overlay for this toolchain"},
		{"no gate env: other overlay error fails", "", other, false, "permission denied"},
		{"no gate env: nil error fails", "", nil, false, "nil overlay error"},
		// The == "2" boundary, each side and near misses, with the sentinel
		// (the only error whose decision the env can move).
		{"GOMAXPROCS=1: sentinel skips", "1", sentinel, true, "no stdlib overlay for this toolchain"},
		{"GOMAXPROCS=3: sentinel skips", "3", sentinel, true, "no stdlib overlay for this toolchain"},
		{"GOMAXPROCS=02: sentinel skips", "02", sentinel, true, "no stdlib overlay for this toolchain"},
		{"GOMAXPROCS=' 2': sentinel skips", " 2", sentinel, true, "no stdlib overlay for this toolchain"},
		{"GOMAXPROCS='2 ': sentinel skips", "2 ", sentinel, true, "no stdlib overlay for this toolchain"},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := map[string]string{}
			if c.gm != "" {
				env["GOMAXPROCS"] = c.gm
			}
			skip, msg := overlaySkipOrFail(func(k string) string { return env[k] }, c.err)
			if skip != c.skip {
				t.Errorf("overlaySkipOrFail: skip=%t, want %t (msg %q)", skip, c.skip, msg)
			}
			if !strings.Contains(msg, c.wantMsg) {
				t.Errorf("overlaySkipOrFail: msg %q, want it to contain %q", msg, c.wantMsg)
			}
		})
	}
}

// TestSkipNoOverlayStderr drives the stderr decision: Check's real refusal
// text, built from UnknownVersionPhrase, skips; any other overlay error fails.
func TestSkipNoOverlayStderr(t *testing.T) {
	refusal := fmt.Sprintf("go1.99: GOROOT/src/net/override.go has sha256 0123abcd, %s net knows (5678abcd); build without the net",
		stdoverlay.UnknownVersionPhrase)
	for _, c := range []struct {
		name string
		se   string
		skip bool
	}{
		{"unknown-version refusal skips", refusal, true},
		// Near misses: the refusal's other words without the exact phrase.
		// A Contains on any one of those words instead of the phrase would
		// skip a real regression's stderr (an overlay mismatch on a
		// toolchain mangosim pins) as a toolchain to skip.
		{"refusal wording without the phrase fails", "go1.99: GOROOT/src/net/override.go has sha256 0123abcd, net knows (5678abcd); build without the net", false},
		{"sha256 mismatch line without the phrase fails", "go1.99: GOROOT/src/net/x.go has sha256 42", false},
		{"other overlay error fails", "stdoverlay: write /cache/mangosim/std-x/overlay.json: permission denied", false},
	} {
		tb := &skipTB{}
		tryGuard(func() { skipNoOverlayStderr(tb, 1, c.se) })
		if tb.skipped != c.skip || tb.failed == c.skip {
			t.Errorf("%s: skipNoOverlayStderr: skipped=%t failed=%t, want skipped=%t", c.name, tb.skipped, tb.failed, c.skip)
		}
	}
}

// skipViolations scans src, named f in its diagnostics, and returns one
// string per blanket skip line (t.Skip, t.Skipf, t.SkipNow) in a function
// that calls an overlay or env-build producer. The two guards, the skipAllow
// table's own lines in skipViolations (they name skips), and an allowlisted
// skip at a test's top level in short mode — its previous line exactly one tab
// and "if testing.Short() {" and its code part exactly a skipAllow entry — are
// exempt.
func skipViolations(f, src string) []string {
	// skipAllow: skips inside overlay-error functions that handle no overlay
	// or env-build error, each with the reason.
	skipAllow := []string{
		`t.Skip("writes the standard library overlay")`, // short mode: the test would write the overlay, no error handled
		`t.Skip("builds a guest")`,                      // short mode: the test builds a guest, no error handled
	}
	skipRe := regexp.MustCompile(`t\.SkipNow\(|t\.Skipf?\(`)
	producers := []string{"stdEnvPairs(", "stdEnvBuild(", "stdoverlay.Write(", "stdoverlay.Check(", "envCmd(", "computeEnv(", "checkCmd(", "planCheck(", "checkRun("}
	var out []string
	lines := strings.Split(src, "\n")
	for i := 0; i < len(lines); {
		if !strings.HasPrefix(lines[i], "func ") {
			i++
			continue
		}
		fn, _, _ := strings.Cut(lines[i][len("func "):], "(")
		j := i + 1
		for j < len(lines) && !strings.HasPrefix(lines[j], "func ") {
			j++
		}
		guard := fn == "skipNoOverlay" || fn == "skipNoOverlayStderr"
		body := strings.Join(lines[i:j], "\n")
		prod := false
		for _, p := range producers {
			prod = prod || strings.Contains(body, p)
		}
		// In skipViolations only the skipAllow table's own lines are exempt:
		// they name skips, and nothing else in the scanner may.
		tblStart, tblEnd := -1, -1
		if fn == "skipViolations" {
			for k, l := range lines[i:j] {
				s := strings.TrimSpace(l)
				if tblStart < 0 {
					if s == "skipAllow := []string{" {
						tblStart = k
					}
				} else if s == "}" {
					tblEnd = k
					break
				}
			}
		}
		for k, l := range lines[i:j] {
			if tblStart >= 0 && k >= tblStart && k <= tblEnd {
				continue
			}
			code, _, _ := strings.Cut(l, "//")
			if guard || !prod || !skipRe.MatchString(code) {
				continue
			}
			allowed := false
			if k > 0 && lines[i+k-1] == "\tif testing.Short() {" {
				for _, a := range skipAllow {
					allowed = allowed || strings.TrimSpace(code) == a
				}
			}
			if !allowed {
				out = append(out, fmt.Sprintf("%s:%d: %s: skip %q is not routed through skipNoOverlay/skipNoOverlayStderr and not in skipAllow", f, i+k+1, fn, strings.TrimSpace(l)))
			}
		}
		i = j
	}
	return out
}

// TestNoBlanketOverlaySkips: in this package's test sources, a t.Skip inside a
// function that can produce an overlay or env-build error (stdEnvPairs,
// stdEnvBuild, stdoverlay.Write, stdoverlay.Check, envCmd, computeEnv,
// checkCmd, planCheck, checkRun) must be guarded — routed through
// skipNoOverlay or skipNoOverlayStderr, whose Skipf lines are
// the only ones allowed in such a function — or an allowlisted skip in short
// mode at the test's top level, whose previous line is exactly one tab and
// "if testing.Short() {" and whose code part is exactly a skipAllow entry, so
// it handles no such error. A blanket skip under new wording, or an
// allowlisted wording in an error branch, fails here instead of hiding a
// broken overlay on a pinned toolchain.
func TestNoBlanketOverlaySkips(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range skipViolations(f, string(b)) {
			t.Error(v)
		}
	}
}

// TestSkipScanFixtures drives skipViolations on small fixture sources under
// testdata/skipscan: the package's real test files are clean, so only
// fixtures can show the scan still sees what it exists to see — a violation
// in the first, a middle and the last function of a file (a walk that stops
// at the first producer misses the rest), a guard Skipf exempt even inside a
// producer function while the same skip in any other producer still
// violates, a skip inside a comment (a comment makes no decision), an
// allowlisted skip after an err != nil (fails: it is not in short mode), an
// allowlisted skip whose previous line is not exactly one tab and
// "if testing.Short() {" — an || condition, a bare line, or the same if nested
// in an error branch — or whose code part is not exactly an entry (fails), the
// yield_test helper shape (a t.Helper() line before the short-mode if:
// passes), a bare allowlisted skip whose previous line is the func line
// (fails), a skip anywhere in skipViolations outside its skipAllow table
// (fails: only the table lines are exempt), and a blanket skip in a function
// whose only producer is stdoverlay.Write or stdoverlay.Check, so dropping
// either producer from the scan fails. The fixtures are
// files, not string literals here, because the real-file scan reads every
// line of every *_test.go: fixture text that looks like a skip would itself
// scan as a violation.
func TestSkipScanFixtures(t *testing.T) {
	for _, c := range []struct {
		file string   // fixture source under testdata/skipscan, ".txt" added
		want []string // function names skipViolations must report, in order
	}{
		{file: "first", want: []string{"a"}},
		{file: "middle", want: []string{"b"}},
		{file: "last", want: []string{"c"}},
		{file: "guard", want: []string{"a"}},
		{file: "comment", want: []string{}},
		{file: "allowlist", want: []string{"a", "b"}},
		{file: "allowshort", want: []string{"orcond", "bare", "trailing", "nested"}},
		{file: "self", want: []string{"skipViolations", "notScanner"}},
		{file: "write", want: []string{"a"}}, // stdoverlay.Write's own fixture
		{file: "check", want: []string{"a"}}, // stdoverlay.Check's own fixture
	} {
		b, err := os.ReadFile(filepath.Join("testdata", "skipscan", c.file+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		got := skipViolations(c.file+".txt", string(b))
		if len(got) != len(c.want) {
			t.Errorf("%s: %d violations\n%s\nwant %d, in %v", c.file, len(got), strings.Join(got, "\n"), len(c.want), c.want)
			continue
		}
		for i, w := range c.want {
			if !strings.Contains(got[i], c.file+".txt:") || !strings.Contains(got[i], w+": skip") {
				t.Errorf("%s: violation %d %q, want one naming %s", c.file, i, got[i], w)
			}
		}
	}
}

const (
	httptestDir    = "testdata/exec/httptest"
	nettimeoutDir  = "testdata/exec/nettimeout"
	netNoteSimnet  = "simnet"
	netNoteInGuest = "in-guest fake, no faults"
)

// TestExecHTTPTest: a stock httptest test classifies pass, and the record
// says where its sockets went: net: simnet when built with the net overlay,
// the in-guest fake otherwise.
func TestExecHTTPTest(t *testing.T) {
	for _, c := range []struct{ std, note string }{{"net", netNoteSimnet}, {"none", netNoteInGuest}} {
		var wasm string
		if c.std == "none" {
			wasm = buildTestWasm(t, filepath.Join(testWd, httptestDir))
		} else {
			wasm = buildStdWasm(t, filepath.Join(testWd, httptestDir), c.std)
		}
		rc, out, rep := runExec(t, httptestDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:6", "MANGOSIM_J": "2"})
		if rc != 0 {
			t.Fatalf("-std %s: exit %d\n%s", c.std, rc, out)
		}
		tt := testByName(rep, "TestStockHTTPTest")
		if tt == nil || tt.Rollup != rollStablePass {
			t.Fatalf("-std %s: %+v\n%s", c.std, tt, out)
		}
		if rep.Net != c.note || tt.Seeds[0].Net != c.note {
			t.Errorf("-std %s: net note report %q, record %q, want %q", c.std, rep.Net, tt.Seeds[0].Net, c.note)
		}
	}
}

// TestExecNetFault: a loopback request with a 190ms client timeout. Faults
// off, and a binary without the overlay, pass at every seed; with the
// overlay and net faults some seeds fail as fault-fail (the faults-off
// baseline passes), attributed to a traced net fault.
func TestExecNetFault(t *testing.T) {
	dir := filepath.Join(testWd, nettimeoutDir)
	wasm := buildStdWasm(t, dir, "net")
	env := func(kv ...string) map[string]string {
		m := map[string]string{"MANGOSIM_SEEDS": "1:24", "MANGOSIM_J": "4"}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	if rc, out, rep := runExec(t, nettimeoutDir, wasm, env()); rc != 0 || len(rep.Tests) == 0 || rep.Tests[0].Rollup != rollStablePass {
		t.Fatalf("faults off: exit %d\n%s", rc, out)
	}
	for _, prof := range []string{"net", "default"} {
		rc, out, rep := runExec(t, nettimeoutDir, wasm, env("MANGOSIM_FAULTS", prof, "MANGOSIM_FAULTS_MIN", "1"))
		tt := testByName(rep, "TestRequestWithinTimeout")
		if rc != 1 || tt == nil || tt.Rollup != rollFaultFail {
			t.Fatalf("MANGOSIM_FAULTS=%s: exit %d, %.300v, want fault-fail\n%s", prof, rc, tt, out)
		}
		rec := firstSeed(tt, clsFaultFail)
		if rec.Baseline != clsPass || rec.FaultsInjected == 0 || !strings.Contains(rec.FaultKinds, "net-") {
			t.Errorf("MANGOSIM_FAULTS=%s seed %d: %+v", prof, rec.Seed, rec)
		}
		tr, err := os.ReadFile(rec.Trace)
		if err != nil {
			t.Fatal(err)
		}
		ia, ifl := bytes.Index(tr, []byte("sim   faults armed")), bytes.Index(tr, []byte("--- FAIL: TestRequestWithinTimeout"))
		if ia < 0 || ifl < ia {
			t.Errorf("MANGOSIM_FAULTS=%s: trace order: armed %d, FAIL %d", prof, ia, ifl)
		}
		if !bytes.Contains(tr, []byte("n0:")) || !bytes.Contains(tr, []byte("dial")) {
			t.Errorf("MANGOSIM_FAULTS=%s: no dial in the trace: loopback did not go through the host", prof)
		}
	}
	// The same binary built without the overlay: no fault can land.
	plain := buildTestWasm(t, dir)
	rc, out, rep := runExec(t, nettimeoutDir, plain, env("MANGOSIM_FAULTS", "net", "MANGOSIM_FAULTS_MIN", "1"))
	if rc != 0 || rep.Net != netNoteInGuest || len(rep.Tests) == 0 {
		t.Fatalf("no overlay: exit %d, %d tests, net %q\n%s", rc, len(rep.Tests), rep.Net, out)
	}
	for _, s := range rep.Tests[0].Seeds {
		if s.FaultsInjected != 0 {
			t.Errorf("no overlay: seed %d injected %d faults", s.Seed, s.FaultsInjected)
		}
	}
}

// TestExecStructuralUnsupportedNetwork: a dial to an address outside the
// simulation, in a binary built with the net overlay, ends the guest in the
// host and classifies unsupported by Result.Unsupported, not by text. Without
// the overlay the same test fails inside the guest, as before.
func TestExecStructuralUnsupportedNetwork(t *testing.T) {
	dir := filepath.Join(testWd, classifyDir)
	run := "-test.run=^TestNetwork$"
	wasm := buildStdWasm(t, dir, "net")
	rc, out, rep := runExec(t, classifyDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:2"}, run)
	tt := testByName(rep, "TestNetwork")
	if tt == nil || tt.Rollup != rollUnsupported || !strings.Contains(tt.Reason, "net: dial 8.8.8.8:53") {
		t.Fatalf("overlay: exit %d, %+v\n%s", rc, tt, out)
	}
	plain := buildTestWasm(t, dir)
	_, out, rep = runExec(t, classifyDir, plain, map[string]string{"MANGOSIM_SEEDS": "1:2"}, run)
	if tt := testByName(rep, "TestNetwork"); tt == nil || tt.Rollup != rollStableFail {
		t.Errorf("no overlay: %+v\n%s", tt, out)
	}
}

const wildaddrDir = "testdata/exec/wildaddr"

// TestExecWildcardListen: built with the net overlay, a listen on no IP or an
// unspecified IP reports [::] or 0.0.0.0 by socket family, as on Linux, an
// explicit loopback listen reports 127.0.0.1, the reported wildcard address
// dials back to the listener, the reported wildcard IP is a fresh value
// (writing into it cannot touch net.IPv6unspecified or net.IPv4zero, what
// mangosimUnspecified promises), and raft's not-advertisable check sees an
// unspecified address. Each test passes at every seed.
func TestExecWildcardListen(t *testing.T) {
	wasm := buildStdWasm(t, filepath.Join(testWd, wildaddrDir), "net")
	rc, out, rep := runExec(t, wildaddrDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:3", "MANGOSIM_J": "2"})
	if rc != 0 {
		t.Errorf("exit %d\n%s", rc, out)
	}
	for _, name := range []string{"TestWildcardAddr", "TestWildcardAddrFreshIP", "TestWildcardRedial", "TestRaftEmptyAddr"} {
		tt := testByName(rep, name)
		if tt == nil || len(tt.Seeds) == 0 {
			t.Errorf("%s: not in the report\n%s", name, out)
			continue
		}
		if tt.Rollup != rollStablePass {
			// The guest's own failure lines, from the first seed's trace.
			tr, _ := os.ReadFile(tt.Seeds[0].Trace)
			var why []string
			for _, l := range strings.Split(string(tr), "\n") {
				if strings.Contains(l, "wildaddr_test.go:") {
					why = append(why, l)
				}
			}
			t.Errorf("%s %q, want %q:\n%s", name, tt.Rollup, rollStablePass, strings.Join(why, "\n"))
		}
	}
}

// TestEnvCmd: mangosim env prints the lines that select the overlay; -std none
// prints none; an unknown set is refused.
func TestEnvCmd(t *testing.T) {
	var so, se bytes.Buffer
	if rc := envCmd([]string{"-std", "net", "-dir", t.TempDir(), "-compat", "none"}, &so, &se); rc != 0 {
		skipNoOverlayStderr(t, rc, se.String())
	}
	got := so.String()
	for _, want := range []string{"export GOOS=wasip1\n", "export GOARCH=wasm\n", "-overlay="} {
		if !strings.Contains(got, want) {
			t.Errorf("mangosim env: missing %q in\n%s", want, got)
		}
	}
	so.Reset()
	// -std none still sets -trimpath (the test binary must not hold the
	// checkout's path, mangosim exec -h) and nothing else. Pin GOFLAGS: CI
	// sets -p=2, which env must keep.
	t.Setenv("GOFLAGS", "")
	if rc := envCmd([]string{"-std", "none", "-compat", "none"}, &so, &se); rc != 0 || !strings.Contains(so.String(), "export GOFLAGS=-trimpath\n") || strings.Contains(so.String(), "overlay") {
		t.Errorf("-std none: rc %d\n%s", rc, so.String())
	}
	so.Reset()
	t.Setenv("GOFLAGS", "-p=2")
	if rc := envCmd([]string{"-std", "none", "-compat", "none"}, &so, &se); rc != 0 || !strings.Contains(so.String(), "export GOFLAGS='-p=2 -trimpath'\n") {
		t.Errorf("-std none, GOFLAGS=-p=2: rc %d\n%s", rc, so.String())
	}
	se.Reset()
	if rc := envCmd([]string{"-std", "bogus"}, &so, &se); rc != 2 || !strings.Contains(se.String(), "unknown set") {
		t.Errorf("-std bogus: rc %d\n%s", rc, se.String())
	}
	if sets, err := stdSets(defaultStd); err != nil || stdSetNames(sets) != "fastpath,net,exec,syscall,cleanup" {
		t.Errorf("default sets %v %v", sets, err)
	}
}
