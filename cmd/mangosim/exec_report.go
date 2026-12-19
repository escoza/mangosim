package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/diag"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/diskkeep"
	"go.escoza.com/mangosim/viewer"
)

// ---- report, exit codes and replay ----

// report rolls up every test, prints the shown seed's output of each test
// that is not a stable pass (every test with -test.v), writes the report and
// prints the summary and the verdict line: the exit code.
func (x *execPlan) report(tests []string, recs [][]execRecord, stdout io.Writer) (int, error) {
	rep := x.rep
	if rep.Hint == "" {
		rep.Hint = execHint(x.imp, x.sqliteLockless, x.o, recs)
	}
	counts := map[string]int{}
	for ti, test := range tests {
		t := rollTest(test, recs[ti])
		t.SetupNote = setupNote(&t, x.o.arm != nil)
		counts[t.Rollup]++
		rep.Tests = append(rep.Tests, t)
		if x.verbose || t.Rollup != rollStablePass {
			if i := shownSeed(recs[ti]); i >= 0 {
				out := recs[ti][i].out
				if x.json {
					out = recs[ti][i].rawOut.framed() // the one raw print: go test -json's test2json reads the frames
				}
				for _, l := range trimFooter(out) {
					fmt.Fprintln(stdout, l)
				}
			}
		}
	}
	// The native command of every eligible stable-fail test, and — under
	// MANGOSIM_NATIVE — its native runs. It fills only the fields the
	// printed line, report.md and report.json show, so the exit code below
	// and every trace are the run's own (nativeFill).
	x.nativeFill()
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		rep.Counts = append(rep.Counts, [2]any{k, counts[k]})
	}
	rep.Exit = execExit(rep, x.o)
	if err := writeExecReport(x.o.out, rep); err != nil {
		return 0, err
	}
	printExecSummary(stdout, rep, x.o)
	printVerdict(stdout, rep, x.o)
	return rep.Exit, nil
}

// rollTest is one test's report entry: its roll-up, the fault-surfaced tag
// of a fault-fail, the failing seeds, a replay command (a failing seed's,
// else the first seed's that has one) and the emulated tables its seeds
// read.
func rollTest(test string, recs []execRecord) execTest {
	t := execTest{Name: displayName(test), Seeds: recs}
	t.Rollup, t.Reason = rollup(recs)
	if t.Rollup == rollFaultFail {
		t.Tag = faultSurfacedTag(recs)
	}
	t.Emulated = emulatedRead(recs)
	t.Pairs, t.pairsWant = pairUnion(recs)
	t.PairsMissing = missingPairs(t.pairsWant, t.Pairs)
	for _, r := range recs {
		if r.Class == clsFail || r.Class == clsFaultFail {
			t.Failing = append(t.Failing, r.Seed)
			if t.Replay == "" {
				t.Replay, t.View, t.knobs = r.Replay, r.view, r.Knobs
			}
		}
	}
	if t.Replay == "" {
		for _, r := range recs {
			if r.Replay != "" {
				t.Replay, t.View, t.knobs = r.Replay, r.view, r.Knobs
				break
			}
		}
	}
	return t
}

// emulatedDoc is where the summary's note on an emulated read points: the
// limits of exec mode, which name the fixed tables the host answers from.
const emulatedDoc = diag.DocsBase + "docs/exec.md#limits-of-exec-mode"

// emulatedRead is the union of the records' Emulated: the fixed tables any
// of the test's seeds read, sorted, each once; nil = none.
func emulatedRead(recs []execRecord) []string {
	var names []string
	for _, r := range recs {
		for _, n := range r.Emulated {
			if !slices.Contains(names, n) {
				names = append(names, n)
			}
		}
	}
	sort.Strings(names)
	return names
}

// pairUnion is the union of the records' reached pairs and of their declared
// pairs, each sorted and each once; nil = none. A pair one seed declared and
// another reached counts as reached: the union is over the whole test, not
// per seed.
func pairUnion(recs []execRecord) (seen, want []string) {
	s, w := map[string]bool{}, map[string]bool{}
	for _, r := range recs {
		for _, p := range r.Pairs {
			s[p] = true
		}
		for _, p := range r.pairsWant {
			w[p] = true
		}
	}
	return pairSet(s), pairSet(w)
}

// pairSet returns the names of m sorted; nil when m is empty.
func pairSet(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for p := range m {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// missingPairs returns the pairs of want that seen lacks, in want's order (so
// sorted and each once). nil = none missing.
func missingPairs(want, seen []string) []string {
	has := make(map[string]bool, len(seen))
	for _, p := range seen {
		has[p] = true
	}
	var out []string
	for _, p := range want {
		if !has[p] {
			out = append(out, p)
		}
	}
	return out
}

// shownSeed is the index of the seed whose output mangosim exec prints for a
// test: the first seed of the class that decides the test's roll-up, in the
// same rank as rollup (internal, a fail, a fault-fail, a timeout, a
// watchdog, an inconclusive, an unsupported seed), else the first seed of
// any other class but pass, else the first seed; -1 for no seeds.
// go test -json (test2json) reads only that output, so a test that
// fails at any seed must show a --- FAIL, not the lowest seed's --- PASS.
func shownSeed(recs []execRecord) int {
	for _, c := range []string{clsInternal, clsFail, clsFaultFail, clsTimeout, clsWatchdog, clsInconclusive, clsUnsupported} {
		for i, r := range recs {
			if r.Class == c {
				return i
			}
		}
	}
	for i, r := range recs {
		if r.Class != clsPass {
			return i
		}
	}
	if len(recs) == 0 {
		return -1
	}
	return 0
}

func displayName(test string) string {
	if test == "" {
		return "(whole binary)"
	}
	return test
}

// execExit is the run's exit code: exitOf over exitCounts, so every class
// that any seed of the run has is judged, not only each test's roll-up. A
// MANGOSIM_*_OK excuse covers only seeds of its own class: a test with an
// inconclusive and an unsupported seed needs both excuses, and a flaky
// test's timeout, watchdog, inconclusive or unsupported seed is not excused
// by MANGOSIM_FLAKY_OK. It takes the report, not roll-up counts, so no caller
// can judge a run by its roll-ups alone. MANGOSIM_PAIRS_REQUIRE=1 makes a
// test with a missing pair (declared in some seed, reached in none) exit 1,
// over any class but mangosim's own internal failure (2).
func execExit(rep *execReport, o *execOpts) int {
	code := exitOf(exitCounts(rep), o)
	if code == 2 {
		return 2 // a failure of mangosim itself: no excuse and no setting applies
	}
	if o.pairsReq {
		for _, t := range rep.Tests {
			if len(t.PairsMissing) > 0 {
				return 1
			}
		}
	}
	return code
}

// exitCounts is the input of exitOf for a run: one unsupported for a
// package with no test run, and per test its roll-up plus seedExitClass of
// each of its seeds, each through exitClass with the test's tag. exitOf
// reads each count only through > 0, so a test counted twice under one
// class changes nothing.
func exitCounts(rep *execReport) map[string]int {
	counts := map[string]int{}
	if rep.Unsupported != "" {
		counts[rollUnsupported]++
	}
	for _, t := range rep.Tests {
		counts[exitClass(t.Rollup, t.Tag)]++
		for _, r := range t.Seeds {
			counts[exitClass(seedExitClass(r.Class), t.Tag)]++
		}
	}
	return counts
}

// exitClass is the class a test's roll-up, or the roll-up class of one of
// its seeds (seedExitClass), adds to exitCounts when the test's roll-up tag
// is tag: the fault-fail of a test tagged fault-surfaced (every failing
// seed of it a fault-fail whose own check reported the injected error) is
// counted as tagFaultSurfaced, the class MANGOSIM_FAULT_SURFACED_OK excuses,
// and every other class as itself. A tag is set only on a fault-fail roll-up
// with no fail and no untagged fault-fail seed, so the excuse never reaches
// those; the test's other seeds keep their own classes and excuses.
func exitClass(class, tag string) string {
	if class == rollFaultFail && tag == tagFaultSurfaced {
		return tagFaultSurfaced
	}
	return class
}

// surfacedOnly reports whether test t failed only on injected errors its
// own check reported: it is tagged fault-surfaced and every seed of it
// passed or is a fault-fail. Such a test is named in the summary's one
// fault-surfaced line and in no row of its own. A tagged test with a
// timeout, watchdog, inconclusive, unsupported or internal seed, or one of
// an unknown class, is not: it did not fail only on an injected error, so
// its row stays with the others.
func surfacedOnly(t *execTest) bool {
	if t.Tag != tagFaultSurfaced {
		return false
	}
	for _, r := range t.Seeds {
		if r.Class != clsPass && r.Class != clsFaultFail {
			return false
		}
	}
	return true
}

// minSetupSeeds is the least seed count both crashtest.Setup summary lines
// need: with fewer, half a test's seeds is one or two runs, too few to say
// "most seeds".
const minSetupSeeds = 5

// setupNote is the one crashtest.Setup line the test earned, or "" (none).
// Both lines need at least minSetupSeeds seeds and more than half of them on
// their side, print once per test, and change no verdict, class or exit
// code. Line one, for a test that calls Setup (any seed of it): most of its
// seeds ended inside Setup — the run ended with a hold open (SetupEnd), or a
// Setup's function left by panic or Goexit without the test passing
// (SetupBreak) — so those seeds failed, skipped or timed out there, with no
// faults on, and tested nothing after the setup. Line two, for a test that
// never calls Setup under a fault profile: most of its seeds failed only on
// an injected error the test's own check reported (the fault-surfaced tag),
// or skipped after a fault was injected, which may be its setup dying under
// faults that crashtest.Setup would have held off.
func setupNote(t *execTest, profileOn bool) string {
	m := len(t.Seeds)
	if m < minSetupSeeds {
		return ""
	}
	callsSetup := false
	for _, r := range t.Seeds {
		callsSetup = callsSetup || r.Setup
	}
	if callsSetup {
		n := 0
		for _, r := range t.Seeds {
			if r.SetupEnd || (r.SetupBreak && r.Class != clsPass) {
				n++
			}
		}
		if 2*n > m {
			return fmt.Sprintf("mangosim exec: %d of %d seeds of %s ended inside crashtest.Setup, with no faults on: fix the setup first; these seeds tested nothing after it", n, m, t.Name)
		}
		return ""
	}
	if !profileOn {
		return ""
	}
	n := 0
	for _, r := range t.Seeds {
		if r.Tag == tagFaultSurfaced || (r.Skipped && r.FaultsInjected > 0) {
			n++
		}
	}
	if 2*n > m {
		return fmt.Sprintf("mangosim exec: %d of %d seeds of %s stopped on an injected error the test itself reported; if that is while it sets up, wrap the setup in crashtest.Setup so faults start after it (docs/exec.md#faults-after-setup)", n, m, t.Name)
	}
	return ""
}

// printSetupNotes prints, after the result rows, the one crashtest.Setup line
// each test earned (setupNote; at most one per test). The line changes no
// verdict, class or exit code.
func printSetupNotes(w io.Writer, rep *execReport) {
	for _, t := range rep.Tests {
		if t.SetupNote != "" {
			fmt.Fprintln(w, t.SetupNote)
		}
	}
}

// seedExitClass is the class one seed adds to exitCounts beside its test's
// roll-up: "" for pass and fail, whose meaning (stable-fail, flaky or
// fault-fail) only the roll-up knows; the roll-up of that class alone for
// every other class of execClasses; rollInconclusive for a class not in
// execClasses (fail-closed: an unknown seed is never a pass).
func seedExitClass(class string) string {
	switch class {
	case clsPass, clsFail:
		return ""
	case clsFaultFail:
		return rollFaultFail
	case clsTimeout:
		return rollTimeout
	case clsWatchdog:
		return rollWatchdog
	case clsInconclusive:
		return rollInconclusive
	case clsUnsupported:
		return rollUnsupported
	case clsInternal:
		return rollInternal
	}
	return rollInconclusive
}

// exitOf is the honest exit code over class counts: nothing but stable-pass
// is ever 0, except that each excuse of execExcuses (MANGOSIM_FLAKY_OK,
// MANGOSIM_INCONCLUSIVE_OK, MANGOSIM_UNSUPPORTED_OK,
// MANGOSIM_FAULT_SURFACED_OK) excuses its own class. Unsupported and
// inconclusive could not be evaluated, so both are exit 3.
// A watchdog hung in a busy loop, which no excuse covers either. An internal
// error (a failure of mangosim, not of the test) is exit 2 ahead of
// everything, since no excuse covers it. Of the unexcused classes the least
// code wins, whatever the table's order: 1 before 3.
func exitOf(counts map[string]int, o *execOpts) int {
	if counts[rollInternal] > 0 {
		return 2 // a failure of mangosim itself: no excuse applies
	}
	if counts[rollStableFail]+counts[rollFaultFail]+counts[rollTimeout]+counts[rollWatchdog] > 0 {
		return 1
	}
	code := 0
	for _, e := range execExcuses {
		if counts[e.cls] > 0 && !o.excused[e.cls] && (code == 0 || e.code < code) {
			code = e.code
		}
	}
	return code
}

// noVerdictLine is the verdict line of an exit-3 run: no test failed, and
// the tests that kept the run from a verdict, by kind (noVerdictKind), with
// the first unsupported test's call and a link to the limits page. Each
// test counts once, so the line's terms can differ from the summary line's
// roll-ups (a skip there is an inconclusive); the line leaves out the
// classes an excuse covers (MANGOSIM_UNSUPPORTED_OK, MANGOSIM_INCONCLUSIVE_OK)
// and every zero term but "0 failed". The anchor is the first of
// unsupported-call, inconclusive and skipped-tests whose count is not zero;
// the skip-only wording is added only when every test that is not a stable
// pass is a skip (skippedTest). A package with no test run
// (rep.Unsupported) is one unsupported entry.
func noVerdictLine(rep *execReport, o *execOpts) string {
	var uns, inc, skip int
	first := ""
	if rep.Unsupported != "" && !o.excused[rollUnsupported] {
		uns, first = 1, "no test run: "+rep.Unsupported
	}
	// onlySkips: every test that is not a stable pass skipped, excused or
	// not; only then does the skip-only wording hold.
	onlySkips := rep.Unsupported == ""
	for _, t := range rep.Tests {
		if t.Rollup != rollStablePass && !(t.Rollup == rollInconclusive && skippedTest(t)) {
			onlySkips = false
		}
		switch kind, call := noVerdictKind(t, o); kind {
		case rollUnsupported:
			if uns == 0 {
				first = t.Name + ": " + call
			}
			uns++
		case termSkipped:
			skip++
		case rollInconclusive:
			inc++
		}
	}
	terms := []string{"0 failed"}
	if uns > 0 {
		terms = append(terms, fmt.Sprintf("%d unsupported (%s)", uns, first))
	}
	if inc > 0 {
		terms = append(terms, fmt.Sprintf("%d inconclusive", inc))
	}
	if skip > 0 {
		terms = append(terms, fmt.Sprintf("%d skipped", skip))
	}
	anchor := "inconclusive" // also the fail-closed anchor when no count is set
	switch {
	case uns > 0:
		anchor = "unsupported-call"
	case inc > 0:
	case skip > 0:
		anchor = "skipped-tests"
		if onlySkips {
			terms[len(terms)-1] += " (every test that did not pass called t.Skip)"
		}
	}
	return fmt.Sprintf("mangosim exec: %s: NO VERDICT (exit 3): %s; see %s#%s", rep.Package, strings.Join(terms, ", "), diag.DocsURL, anchor)
}

// termSkipped is noVerdictKind's kind for a test that is a skip.
const termSkipped = "skipped"

// noVerdictKind is the one term of the NO VERDICT line that test t counts
// under, read from the same classes as exitCounts (its roll-up and
// seedExitClass of each seed). The line names no excused class and, per
// test, only the class to fix first, so a test with an unexcused unsupported
// seed and an unexcused inconclusive one counts as unsupported alone, and
// once MANGOSIM_UNSUPPORTED_OK is set it counts as inconclusive (the run
// still exits 3): rollUnsupported with the call to name when
// the roll-up or a seed is unsupported and MANGOSIM_UNSUPPORTED_OK is unset;
// else termSkipped or rollInconclusive when the roll-up or a seed is
// inconclusive (an unknown class too) and MANGOSIM_INCONCLUSIVE_OK is
// unset; else "". An unsupported seed wins over t's other no-verdict seeds,
// in the line's anchor order, whatever t's roll-up: rollup ranks
// inconclusive above unsupported, so a test with a skipping seed and an
// unsupported one rolls up inconclusive, and the line must still name the
// call rather than call the test a skip.
func noVerdictKind(t execTest, o *execOpts) (kind, call string) {
	if t.Rollup == rollUnsupported && !o.excused[rollUnsupported] {
		return rollUnsupported, t.Reason
	}
	inc := t.Rollup == rollInconclusive
	for _, r := range t.Seeds {
		if r.Class == clsUnsupported && !o.excused[rollUnsupported] {
			return rollUnsupported, r.Reason
		}
		inc = inc || seedExitClass(r.Class) == rollInconclusive
	}
	switch {
	case !inc || o.excused[rollInconclusive]:
		return "", ""
	case skippedTest(t):
		return termSkipped, ""
	}
	return rollInconclusive, ""
}

// skippedTest reports whether a test is a skip: it has a seed that is not a
// pass, and every such seed is an inconclusive that called t.Skip. Any
// other seed (unsupported, an unknown class, an inconclusive without the
// skip) makes it no skip, so a skip never stands for another outcome.
func skippedTest(t execTest) bool {
	n := 0
	for _, r := range t.Seeds {
		if r.Class == clsPass {
			continue
		}
		if r.Class != clsInconclusive || !r.Skipped {
			return false
		}
		n++
	}
	return n > 0
}

// trimFooter drops the per-instance "PASS"/"FAIL"/"ok" footer: mangosim exec
// prints one verdict line for the whole package at the end.
func trimFooter(out []string) []string {
	for len(out) > 0 {
		l := strings.TrimPrefix(out[len(out)-1], execVerdictMarker)
		if l == "PASS" || l == "FAIL" || l == "" {
			out = out[:len(out)-1]
			continue
		}
		break
	}
	return out
}

// execPackage is the module root around the package directory dir, the
// package's import path and its directory relative to the module root ("."
// for the root).
func execPackage(dir string) (modRoot, pkg, pkgRel string) {
	modRoot, modPath := findModule(dir)
	pkg, pkgRel = modPath, "."
	if rel, err := filepath.Rel(modRoot, dir); err == nil && rel != "." {
		pkg = modPath + "/" + filepath.ToSlash(rel)
		pkgRel = filepath.ToSlash(rel)
	}
	return modRoot, pkg, pkgRel
}

// findModule walks up from dir to the nearest go.mod and returns its
// directory and the module path goModPath reads there. The directory's base
// name stands in when there is no go.mod or no path can be read.
func findModule(dir string) (root, path string) {
	for d := dir; ; d = filepath.Dir(d) {
		if b, err := os.ReadFile(filepath.Join(d, "go.mod")); err == nil {
			if p := goModPath(string(b)); p != "" {
				return d, p
			}
			return d, filepath.Base(d)
		}
		if filepath.Dir(d) == d {
			return dir, filepath.Base(dir)
		}
	}
}

// goModPath is the module path a go.mod file declares, or "" when none can be
// read. The first top-level `module` statement decides: `module path` with a
// trailing // comment or a "..." or `...` quoted path, as
// golang.org/x/mod/modfile.ModulePath reads it, and the block `module (` (or
// `module(`) with the path on a line of its own. The lines of any other
// `verb (` ... `)` block are arguments of that verb, never a module directive.
// go rejects `module` with no or two paths, a path on the `(` line, a
// block with two paths or no lone `)`, and a line up to the statement that
// holds a rune its lexer rejects outside quotes; each reads as "".
func goModPath(mod string) string {
	lines := strings.Split(mod, "\n")
	for i := 0; i < len(lines); i++ {
		toks, ok := modTokens(lines[i])
		switch {
		case !ok:
			return ""
		case len(toks) == 0, len(toks) == 3 && toks[1] == "(" && toks[2] == ")":
			// no statement, or `verb ( )`: an empty block
		case len(toks) == 2 && toks[1] == "(":
			body, end := modBlock(lines, i+1)
			if end < 0 {
				return ""
			}
			if toks[0] == "module" && len(body) > 0 {
				if len(body) == 1 {
					return pathOf(body[0])
				}
				return ""
			}
			i = end
		case toks[0] == "module":
			if len(toks) == 2 {
				return pathOf(toks[1])
			}
			return ""
		}
	}
	return ""
}

// modBlock is the tokens of the lines of the block that starts at lines[i]
// and the index of the line that closes it, -1 when none does. Only a `)`
// alone on its line closes a block, as in golang.org/x/mod/modfile; a `)`
// with more on its line closes nothing.
func modBlock(lines []string, i int) (body []string, end int) {
	for ; i < len(lines); i++ {
		toks, ok := modTokens(lines[i])
		switch {
		case !ok:
			return nil, -1
		case len(toks) == 0:
		case toks[0] != ")":
			body = append(body, toks...)
		case len(toks) == 1:
			return body, i
		default:
			return nil, -1
		}
	}
	return body, -1
}

// modTokenRE is one token of a go.mod line as golang.org/x/mod/modfile lexes
// it: ( ) [ ] { } , stand alone; every other run without space, tab or CR is
// one token.
var modTokenRE = regexp.MustCompile(`[()\[\]{},]|[^ \t\r()\[\]{},]+`)

// modTokens is the tokens of a go.mod line; a // comment ends it. ok is false
// when a token that is not one quoted string holds a rune go's lexer rejects
// outside quotes: one that fails modfile's isIdent,
// !unicode.IsSpace(r) && unicode.IsPrint(r).
func modTokens(l string) (toks []string, ok bool) {
	if i := strings.Index(l, "//"); i >= 0 {
		l = l[:i]
	}
	toks = modTokenRE.FindAllString(l, -1)
	for _, t := range toks {
		if strings.ContainsFunc(t, notIdent) && !modQuoted(t) {
			return nil, false
		}
	}
	return toks, true
}

// modQuoted reports whether tok is one "..." or `...` string. Those are the
// only quotes modfile's lexer knows; to it a ' is a bare-token rune, so a Go
// rune literal such as '\f' is a bare token.
func modQuoted(tok string) bool {
	if tok[0] != '"' && tok[0] != '`' {
		return false
	}
	_, err := strconv.Unquote(tok)
	return err == nil
}

// notIdent is a rune modfile's lexer takes for no part of a bare token.
func notIdent(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }

// pathOf is the path a module statement's one token names: the token, or
// the string its "..." or `...` quotes hold; "" when the quotes do not close
// or hold nothing.
func pathOf(tok string) string {
	if tok[0] != '"' && tok[0] != '`' {
		return tok
	}
	u, err := strconv.Unquote(tok)
	if err != nil || u == "" {
		return ""
	}
	return u
}

// writeExecTrace stores a non-pass (test, seed) trace with its D1 header and
// fills the record's trace path and replay command.
func writeExecTrace(o *execOpts, rep *execReport, wasmCopy, test string, seed uint64, guestArgs, env []string, r *host.Result, rec *execRecord) error {
	name := test
	if name == "" {
		name = "_whole"
	}
	d := filepath.Join(o.out, name, strconv.FormatUint(seed, 10))
	if err := os.MkdirAll(d, 0o755); err != nil {
		return err
	}
	p := filepath.Join(d, "trace.txt")
	plan := o.plan
	if o.arm != nil {
		plan = opPlan(o, test, seed, r)
	}
	// The plan file: the header's plan, or under no fault profile the
	// crash-points the helper injected (the run had no arm, so the header
	// keeps no plan: a replay re-runs the seed without one, which adds no
	// "faults armed" line, and meets the same point). Under MANGOSIM_PLAN it
	// replays with that point and no other.
	filePlan := plan
	if filePlan == nil && len(r.OpFaults) > 0 {
		filePlan = opPlan(o, test, seed, r)
	}
	// The header's host is the report's (execPrepare's one evaluation of
	// host.HostVersion), never a second one per written trace.
	h := host.Header{GuestSHA256: rep.GuestSHA256, Host: rep.Host, Go: goVersion(), Seed: seed, Args: guestArgs, Streams: host.StreamLayout,
		Target: "exec:" + displayName(test), Replay: "mangosim replay " + shellQuote(p), Env: env, Plan: plan,
		Exec: map[string]string{"wasm": wasmCopy, "dir": rep.Dir, "mount_sha256": rep.MountSHA256, "zoneinfo_src": rep.zoneSrc, "zoneinfo_guest": rep.zoneGuest, "zoneinfo_sha256": rep.ZoneinfoSHA, "virtual_limit": o.vlimit.String(),
			"timeout": o.timeout.String(), "watchdog": o.watchdog.String(), "faults": o.faults, "test": test},
		Disk: execModel(o.profile, o.fs).String()}
	if rep.GuestDir != "" {
		h.Exec["pkg"], h.Exec["pkg_rel"] = rep.Package, rep.pkgRel // where to find the package in another checkout
		h.Exec["guest_dir"] = rep.GuestDir                         // only for a -trimpath build, so older headers stay as they were
	}
	if v := rep.mountScope.headerVal(); v != "" {
		h.Exec["mount"] = v // only when the module root was mounted, so older headers stay as they were
	}
	if rep.Sched != "none" {
		h.Sched = rep.Sched // metadata; absent for a default build
	}
	// Metadata too: what the test binary was built with. Replay and shrink
	// rerun the recorded wasm copy and do not read them.
	h.Exec["compat"] = rep.Compat
	if rep.CompatStale {
		h.Exec["compat_stale"] = "true"
	}
	if mo := rep.MainOverlay; mo != nil {
		h.Exec["main_overlay"] = fmt.Sprintf("%s (%s): %s", mo.Path, mo.Matched, strings.Join(mo.Files, ", ")) // metadata; absent when none
	}
	if t := o.seedTune(seed); t.Rate != "" {
		h.Exec["fault_rate"] = t.Rate // the seed's drawn rate, or the explicit one
	}
	if o.tune.Min {
		h.Exec["faults_min"] = "1"
	}
	if o.tune.Close != host.ClosePosixSim {
		h.Exec["net_close"] = o.tune.Close.String()
	}
	if o.clockCharge > 0 {
		h.Exec["clock_charge"] = o.clockCharge.String()
	}
	if o.clockStep > 0 {
		h.Exec["clock_step"] = o.clockStep.String() // only when on: a header without the key is the recorded off (the frozen clock), so an old trace replays as it was recorded
	}
	if o.readLat > 0 {
		h.Exec["read_lat"] = o.readLat.String() // only when on, so older headers stay as they were
	}
	if o.writeLat > 0 {
		h.Exec["write_lat"] = o.writeLat.String()
	}
	if o.opLat > 0 {
		h.Exec["op_lat"] = o.opLat.String()
	}
	if o.clockPhase != host.ClockPhaseNone {
		h.Exec["clock_phase"] = o.clockPhase.String() // only when on, so older headers stay as they were
	}
	if !o.epoch.IsZero() {
		h.Exec["clock_epoch"] = o.epoch.Format(clockEpochForm) // only when set, so older headers stay as they were; the one form the header reader takes back
	}
	if o.spinYield > 0 {
		h.Exec["spinyield"] = o.spinYield.String()
	}
	if o.sched != "" && o.sched != host.SchedRandom {
		h.Exec["sched"] = o.sched // only when not random, so older headers stay as they were
	}
	if m := execCrashMode(o); m != host.CrashSeeded {
		h.Exec["crash"] = m.String() // only when not the default (headerCrashMode), so older headers stay as they were
	}
	if err := os.WriteFile(p, h.Marshal(r.Trace), 0o644); err != nil {
		return err
	}
	rec.Trace, rec.Replay = p, h.Replay
	// The view line names the same trace path, quoted for a shell, so it
	// opens the trace the replay runs.
	rec.view = "mangosim view " + shellQuotePath(p)
	if filePlan != nil {
		f, err := writePlanFile(d, filePlan)
		if err != nil {
			return err
		}
		rec.FaultPlan = f
		// The line goes through mangosim exec, which picks the pasting shell's
		// time zone database: it names the one this run mounted
		// (replayZoneinfo).
		rec.PlanReplay = fmt.Sprintf("cd %s && MANGOSIM_PLAN=%s MANGOSIM_OUT=%s%s%s mangosim exec %s %s", shellQuote(rep.Dir), shellQuote(f),
			shellQuote(filepath.Join(d, "plan-replay")), replayEnvPrefix(h, filePlan), replayZoneinfo(rep.zoneSrc), shellQuote(wasmCopy), shellJoin(planReplayArgs(guestArgs)))
	}
	return nil
}

// planReplayArgs is a run's guest args as the plan_replay command a user
// types at a terminal passes them: -test.v=test2json becomes -test.v=true,
// so exec prints the plain layout (execPlan.json is false). A guest with
// error marks still runs under -test.v=test2json (execArgs), so its re-run
// is the recorded one; one without them runs unframed, which changes only
// its output's framing.
func planReplayArgs(args []string) []string {
	out := slices.Clone(args)
	for i, a := range out {
		if a == "-test.v=test2json" {
			out[i] = "-test.v=true"
		}
	}
	return out
}

// execReplayKnobs is every knob of mangosim exec that a trace header's exec
// section records (writeExecTrace) and a plan file does not carry, in the
// order execOptions reads them. The fault tune (MANGOSIM_FAULTS,
// FAULT_RATE, FAULTS_MIN, NETCLOSE, SCHED) is not here: the plan file's args
// carry it (opPlan), setFaults and setSched take it from there, and the
// environment may only repeat it.
var execReplayKnobs = []struct {
	key string // the key of Header.Exec the knob is recorded under
	env string // the MANGOSIM_ variable mangosim exec reads the knob from
}{
	{"timeout", "MANGOSIM_TIMEOUT"},
	{"virtual_limit", "MANGOSIM_VIRTUAL_LIMIT"},
	{"watchdog", "MANGOSIM_WATCHDOG"},
	{"clock_charge", "MANGOSIM_CLOCK_CHARGE"},
	{"clock_step", "MANGOSIM_CLOCK_STEP"},
	{"clock_phase", "MANGOSIM_CLOCK_PHASE"},
	{"clock_epoch", "MANGOSIM_CLOCK_EPOCH"},
	{"read_lat", "MANGOSIM_READ_LAT"},
	{"write_lat", "MANGOSIM_WRITE_LAT"},
	{"op_lat", "MANGOSIM_OP_LAT"},
	{"spinyield", "MANGOSIM_SPIN_YIELD"},
}

// execReplayDefaultOn holds the header key of every exec knob whose default
// is on, with that default: the clock step (execClockStepDefault) and the
// two disk-call latencies (execWriteLatDefault, execOpLatDefault;
// MANGOSIM_READ_LAT keeps no default). replayEnvPrefix gives these a
// recorded value only when it was not the default, and turns an absent key
// (the recorded off) into an explicit =0s; every other knob is printed
// whatever its value.
var execReplayDefaultOn = map[string]time.Duration{
	"clock_step": execClockStepDefault,
	"write_lat":  execWriteLatDefault,
	"op_lat":     execOpLatDefault,
}

// replayEnvPrefix is the environment a plan replay line sets before
// `mangosim exec`, so that the pasted command re-runs the recorded
// configuration in a shell that inherits no MANGOSIM_ variable (P5):
// MANGOSIM_WHOLE=1 when the header's test is the whole binary (Exec["test"]
// recorded as ""; without it the line lists the tests and runs each alone),
// then every knob of execReplayKnobs the header's exec section records, as
// NAME=value assignments in that order, each after one space ("" when there
// is none). mangosim exec reads these from the environment only, so a
// line without them ran the defaults and recorded another trace. Both
// printers of a plan replay line (writeExecTrace, shrinkExecCmd) take it from
// the header they name. A recorded knob is printed whatever its value,
// default or not: the helper then holds no default that could drift from
// execOptions, and the line shows the limits the recorded run had. The
// exception is a knob whose default is on (execReplayDefaultOn: clock_step,
// and the disk-call latencies write_lat and op_lat, whose exec defaults are
// execWriteLatDefault and execOpLatDefault): the line names a recorded value
// only when it was not that default, which a pasted command runs anyway; the
// writer records the key only when the value is on, so a header without it
// (a trace recorded before the default, or with the variable at 0) was
// recorded with the knob off, and the line turns it off explicitly with
// =0s. Both spellings come from the one constant the option parse reads, so
// they cannot drift apart.
// A duration's µs (time.Duration.String) is printed as us, which
// time.ParseDuration reads the same, so the line stays ASCII; then the value
// goes through shellQuote. MANGOSIM_KNOBS is left out when p, the plan the
// line names, carries its own pins (planKnobsArg): the plan file sets them,
// and the line would otherwise repeat a value the plan contradicts.
func replayEnvPrefix(h host.Header, p *host.Plan) string {
	var b strings.Builder
	if t, ok := h.Exec["test"]; ok && t == "" {
		b.WriteString(" MANGOSIM_WHOLE=1")
	}
	// A header whose disk model this release cannot read is refused before any
	// line is printed (loadExecRunZone, report): the helper prints nothing for
	// one, whatever its knobs (TestExecReplayLineFS).
	if _, err := execReplayModel(h); err != nil {
		return ""
	}
	for _, k := range execReplayKnobs {
		v := h.Exec[k.key]
		if def, on := execReplayDefaultOn[k.key]; on {
			if v == "" { // absent is the recorded off (writeExecTrace records the key only when on)
				v = "0s"
			}
			if v == def.String() {
				continue // the default: a pasted command runs it without the setting
			}
		}
		if v != "" {
			b.WriteString(" " + k.env + "=" + shellQuote(strings.ReplaceAll(v, "µs", "us")))
		}
	}
	// A plan that carries MANGOSIM_KNOBS pins its own values (opPlan): the
	// line names the plan file, and repeating the recorded environment's
	// value would contradict the pins. A plan without the argument (one
	// written before the pins) still needs the recorded value, which is what
	// K1's replay lines carry.
	// The filesystem: the profile a replay of this header runs
	// (execReplayModel: the header's disk model, or the posix legacy model of
	// a header that records none), printed whatever it is, default or not.
	// The line is pasted in a shell the printer cannot see: an inherited
	// MANGOSIM_FS must not reach the run, and a plan file without the entry
	// (version 3, written under the posix default) runs under the pasting
	// release's default unless the line says posix. A plan that carries the
	// entry agrees with it (setFS refuses any other).
	if m, err := execReplayModel(h); err == nil {
		b.WriteString(" " + execFSEnv + "=" + m.FS.String())
	}
	_, planPins := planKnobsArg(p)
	for _, kv := range h.Env {
		if k, v, _ := strings.Cut(kv, "="); slices.Contains(execGuestEnv, k) {
			if k == knobsEnv && planPins {
				continue
			}
			b.WriteString(" " + k + "=" + shellQuote(v))
		}
	}
	return b.String()
}

// replayZoneinfo is the " ZONEINFO=<path>" a plan replay line sets before
// `mangosim exec` ("" when the run mounted no database): zoneinfo is the time
// zone database file the recorded run mounted (the header's
// exec.zoneinfo_src; "" when it mounted none). The line names it whenever
// there is one, whatever the printing process's environment holds: the line
// is pasted in a shell the printer cannot see, and mangosim exec picks that
// shell's database (execZoneinfo: $ZONEINFO, else $GOROOT/lib/time/
// zoneinfo.zip), which is the recorded one only by luck. The recording
// process and the printing one are the same process with the same
// environment, so a comparison of the two could never find a difference. The
// path is absolute (execZoneinfo made both of its sources so, zoneAbs; this
// is the recorded zoneinfo_src, which execZoneBeside never reaches), so the
// line's cd cannot move it.
// Both printers of a plan replay line
// (writeExecTrace, shrinkExecCmd) take it from here; neither names the
// database by a rule of its own. execSeedAgainLine does the same.
func replayZoneinfo(zoneinfo string) string {
	if zoneinfo == "" {
		return ""
	}
	return " ZONEINFO=" + shellQuote(zoneinfo)
}

// execSeedAgainLine is the last line of resolveExecWasm's refusal, "" when
// the header does not hold what it needs: the shell command that runs the
// trace's one seed again under the code as it is now — a fresh go test build,
// which is the point, since the recorded binary is gone or changed or the
// replay would not be refused. The command starts with cd, so it runs from
// any directory the reader pastes it in, and names the package directory as
// ".", the way the report's plan replay line does. The settings are the
// header's, assembled by the kind of run the trace holds. A trace of a run
// under MANGOSIM_PLAN (headerCrashMode, CrashPlan) names the plan's copy
// beside the trace and no fault tune of its own: the plan file's args carry
// the profile, the rate, min, net close and the schedule, and setFaults
// refuses a tune setting that differs from the plan it sits beside;
// replayEnvPrefix takes the plan, so a knob the plan pins is not repeated.
// That copy gone, the tune the header recorded is not the plan's args but
// what that run's environment happened to hold, so the line is left out
// rather than guess. Every other trace — a seeded run, the fault profile's
// arm included — prints the
// fault tune the header recorded and no plan: the seed draws the same faults
// again. A header that records no rate beside a profile other than none or
// empty records a rate of 1 (rateText writes no "1"), so the line says
// MANGOSIM_FAULT_RATE=1 rather than let today's default draw the seed a
// 0.3. Then replayEnvPrefix's knobs, filesystem and guest environment, the
// recorded time zone database (replayZoneinfo), and MANGOSIM_SEEDS pinning
// the one seed. A header that names no test (a whole-binary run) or no
// package directory (a bundle's trace, hostPathKeys) gets no -run pattern
// and no package argument to print, so the line is left out, never guessed.
func execSeedAgainLine(file string, h host.Header) string {
	test, dir := h.Exec["test"], h.Exec["dir"]
	if test == "" || dir == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString("cd " + shellQuote(dir) + " &&")
	plan := (*host.Plan)(nil)
	if crash, err := headerCrashMode(h); err == nil && crash == host.CrashPlan {
		// Absolute: file is as the user typed it, and the line changes directory.
		f, err := filepath.Abs(filepath.Join(filepath.Dir(file), "faults.json"))
		if err != nil || !regularFile(f) {
			return ""
		}
		plan = h.Plan
		b.WriteString(" MANGOSIM_PLAN=" + shellQuote(f))
	} else {
		if v := h.Exec["faults"]; v != "" {
			b.WriteString(" MANGOSIM_FAULTS=" + shellQuote(v))
		}
		if v := h.Exec["fault_rate"]; v != "" {
			b.WriteString(" MANGOSIM_FAULT_RATE=" + shellQuote(v))
		} else if v := h.Exec["faults"]; v != "" && v != "none" {
			b.WriteString(" MANGOSIM_FAULT_RATE=1")
		}
		if h.Exec["faults_min"] == "1" {
			b.WriteString(" MANGOSIM_FAULTS_MIN=1")
		}
		if v := h.Exec["net_close"]; v != "" {
			b.WriteString(" MANGOSIM_NETCLOSE=" + shellQuote(v))
		}
		if v := h.Exec["sched"]; v != "" {
			b.WriteString(" MANGOSIM_SCHED=" + shellQuote(v))
		}
	}
	b.WriteString(replayEnvPrefix(h, plan))
	b.WriteString(replayZoneinfo(h.Exec["zoneinfo_src"]))
	seed := strconv.FormatUint(h.Seed, 10)
	b.WriteString(" MANGOSIM_SEEDS=" + seed + ":" + seed)
	b.WriteString(" go test -count=1 -exec 'mangosim exec' -run " + shellQuote("^"+test+"$") + " .")
	return "\nto run this seed again with the code as it is now: " + b.String()
}

// goVersion is the Go version a header records (host.Header.Go is
// runtime.Version() too): read here directly, since a NewHeader call would
// count as a module hash (host.ModuleHashes) for the sake of one field.
func goVersion() string { return runtime.Version() }

// replayExec re-runs one recorded mangosim exec (test, seed): exit 0 when it
// now passes, 1 when it reproduces a failing class, 2 when refused (the test
// binary, a provably different host, Go toolchain or package directory differ,
// or an unverifiable host under execHostStrict), 3 when the trace
// differs, there is no trace to compare (the replay hit the wall timeout), or
// an identical trace reproduces an unsupported or inconclusive run (not a
// failure; see replayExecExit). dirPath is replay's -dir ("" = no flag): the
// package directory to mount, alone when given. allowBuild lets the test
// binary be rebuilt when no candidate has the trace's guest_sha256
// (execBuildWasm); -no-build turns that off.
func replayExec(file string, h host.Header, body []byte, wasmPath, dirPath string, policy execHostPolicy, keep *diskkeep.Request, stdout, stderr io.Writer, allowBuild bool) int {
	return replayExecKept(h, body, keep, func(kr *keepRun) (runOnce, string, error) {
		x, err := loadExecRun(file, h, wasmPath, dirPath, policy, allowBuild, stderr)
		if err != nil {
			return nil, "", err
		}
		run, err := kr.attach(x, h, body)
		return run, x.hostWarn, err
	}, stdout, stderr)
}

// replayExecWith is replayExec past its seam: open is loadExecRun (a stub in
// tests), returning the run, any unverifiable-host warning line ("" = none)
// and any refusal error. Its refusal can name header text (a Header.Diff line,
// a recorded path), so it prints through termSafeErr.
func replayExecWith(h host.Header, body []byte, open func() (runOnce, string, error), stdout, stderr io.Writer) int {
	run, hostWarn, err := open()
	if err != nil {
		fmt.Fprintf(stderr, "mangosim replay: %v\n", termSafeErr(err))
		return 2
	}
	hostNote := printHostWarn(hostWarn, stderr)
	rc, _ := replayRun(h, body, "", hostNote, run, stdout)
	return rc
}

// mangosimInstallPath is the package `go install` fetches the released tool
// from: the path the report page's reproduce block prints
// (viewer/report.html; TestBuildHintMatchesPage).
const mangosimInstallPath = "go.escoza.com/mangosim/cmd/mangosim"

// buildHint is what replay <bundle-dir> prints after a refusal for a
// different build (errBuildDiffers, RR2): how to get the build that recorded
// the bundle, from its document's tool fields, as the report page states it.
// A release prints the go install line; any other build names its revision
// and Go toolchain.
//
// GOTOOLCHAIN takes a toolchain name, so the install line drops a
// GOEXPERIMENT suffix from t.Go (toolchainName); the build line keeps it.
func buildHint(t viewer.ReportTool) string {
	if t.InstallVersion != "" {
		return fmt.Sprintf("to replay it, install the recording toolchain:\n  GOTOOLCHAIN=%s go install %s@%s", toolchainName(t.Go), mangosimInstallPath, t.InstallVersion)
	}
	return fmt.Sprintf("to replay it, build mangosim at %s with %s", t.Host, t.Go)
}

// toolchainName is runtime.Version v without its GOEXPERIMENT suffix, the
// one-token form ("go1.27.3-X:arenas,cgocheck2") or the older spaced one
// ("go1.25.0 X:nodwarf5"): the name GOTOOLCHAIN takes.
func toolchainName(v string) string {
	for _, sep := range []string{"-X:", " X:"} {
		if i := strings.Index(v, sep); i >= 0 {
			v = v[:i]
		}
	}
	return v
}

// osNote is the note replay <bundle-dir> prints before the run, and appends to
// a "trace differs" line, when the bundle was recorded on another OS or
// architecture than goos/goarch ("" when both match). The OS is not part of
// the build check: the trace comparison decides (RR2).
func osNote(t viewer.ReportTool, goos, goarch string) string {
	if t.OS == goos && t.Arch == goarch {
		return ""
	}
	return fmt.Sprintf("recorded on %s/%s; this machine is %s/%s", t.OS, t.Arch, goos, goarch)
}

// replayExecExit is the exit code of an identical replay whose run has class
// cls, and a note to print: 0 for a pass, 1 (the failure reproduced) only for
// a failing class, and 3 for anything else: the same unsupported or
// inconclusive (t.Skip, no verdict) run again is not a failure, and an
// unknown class is neither a reproduced failure nor a pass.
func replayExecExit(cls string) (int, string) {
	switch cls {
	case clsPass:
		return 0, ""
	case clsFail, clsFaultFail, clsTimeout, clsWatchdog:
		// A watchdog replay never gets here with a trace to compare (a
		// watchdog stop leaves no Result), but the class ranks with the
		// failures everywhere else, so it does here too.
		return 1, ""
	case clsInternal:
		return 2, "internal error reproduced (a failure of mangosim, not of the test)"
	case clsUnsupported, clsInconclusive:
		return 3, cls + " reproduced (not a failure)"
	}
	return 3, fmt.Sprintf("class %q is not a known mangosim exec class: not counted as reproduced", cls)
}

// writeExecReport writes report.json and report.md into out. A report that
// cannot be written is a runner error: the caller exits 2 (help: "2 runner
// error"), not with the tests' code and the report path printed.
func writeExecReport(out string, rep *execReport) error {
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return fmt.Errorf("report: %w", err)
	}
	if err := os.WriteFile(filepath.Join(out, "report.json"), append(b, '\n'), 0o644); err != nil {
		return fmt.Errorf("report: %w", err)
	}
	var md strings.Builder
	fmt.Fprintf(&md, "# mangosim exec: %s\n\nseeds %s, faults %s, wall timeout %s, guest %s, net: %s, exit %d\n\n", rep.Package, rep.Seeds, rep.Faults, rep.Timeout, rep.GuestSHA256[:12], rep.Net, rep.Exit)
	fmt.Fprintf(&md, "std overlay: %s\n\nsched: %s\n\ncompat overlay: %s\n\n", rep.StdSets, rep.Sched, rep.Compat)
	if mo := rep.MainOverlay; mo != nil {
		fmt.Fprintf(&md, "main module overlay: %s\n\n", mo.line())
	}
	if rep.CompatStale {
		fmt.Fprintf(&md, "warning: the mangosim env that built this test binary is stale (its base modfile changed since eval); rerun eval \"$(mangosim env)\" and go test again\n\n")
	}
	if rep.Hint != "" {
		fmt.Fprintf(&md, "hint: %s\n\n", rep.Hint)
	}
	if rep.Unsupported != "" {
		fmt.Fprintf(&md, "unsupported(%s): no test run\n", rep.Unsupported)
	}
	fmt.Fprintf(&md, "| test | class | failing seeds | reason | replay | view |\n|---|---|---|---|---|---|\n")
	var surfaced []execTest
	for _, t := range rep.Tests {
		if surfacedOnly(&t) {
			surfaced = append(surfaced, t)
			continue
		}
		cls := t.Rollup
		if t.Tag != "" {
			cls += " (" + t.Tag + ")"
		}
		fmt.Fprintf(&md, "| %s | %s | %s | %s | %s | %s |\n", t.Name, cls, seedList(t.Failing), mdCell(t.Reason), mdCell(t.Replay), mdCell(t.View))
	}
	writeNativeCommands(&md, rep)
	if len(surfaced) > 0 {
		fmt.Fprintf(&md, "\n%s: %s\n", surfacedHead(len(surfaced), surfacedKinds(surfaced)), surfacedNames(surfaced))
	}
	for _, t := range rep.Tests {
		if t.SetupNote != "" {
			fmt.Fprintf(&md, "\n%s\n", t.SetupNote)
		}
	}
	if err := os.WriteFile(filepath.Join(out, "report.md"), []byte(md.String()), 0o644); err != nil {
		return fmt.Errorf("report: %w", err)
	}
	return nil
}

// mdCell escapes s for a GitHub-flavoured Markdown table cell: a raw `|`
// ends the cell, so each one is written as `\|`. The reason, replay and view
// cells go through it; a trace path can hold a `|` (MANGOSIM_OUT under a
// directory whose name does), and an unescaped one would split the row past
// its six columns.
func mdCell(s string) string {
	return strings.ReplaceAll(s, "|", "\\|")
}

func seedList(s []uint64) string {
	var b []string
	for i, x := range s {
		if i == 10 {
			b = append(b, fmt.Sprintf("... (%d)", len(s)))
			break
		}
		b = append(b, strconv.FormatUint(x, 10))
	}
	return strings.Join(b, " ")
}

func printExecSummary(w io.Writer, rep *execReport, o *execOpts) {
	var cs []string
	for _, c := range rep.Counts {
		cs = append(cs, fmt.Sprintf("%v %v", c[1], c[0]))
	}
	crashed := false
	for _, t := range rep.Tests {
		for _, r := range t.Seeds {
			crashed = crashed || r.crash != ""
		}
	}
	faults := rep.Faults
	if crashed {
		faults += " + crash helper"
	}
	fmt.Fprintf(w, "mangosim exec: %s: %d tests x seeds %s (faults %s): %s\n", rep.Package, len(rep.Tests), rep.Seeds, faults, strings.Join(cs, ", "))
	printMainOverlay(w, rep)
	if rep.Hint != "" {
		fmt.Fprintf(w, "mangosim exec: hint: %s\n", rep.Hint)
	}
	if o.arm != nil || crashed {
		none := 0
		for _, t := range rep.Tests {
			n := 0
			for _, r := range t.Seeds {
				n += r.FaultsInjected
			}
			if n == 0 {
				none++
			}
		}
		fmt.Fprintf(w, "mangosim exec: faults: %d of %d tests had no fault injected at any seed (their passes say nothing about faults)\n", none, len(rep.Tests))
	}
	if o.drawsRate() {
		// Every seed drew its own rate (drawsRate): say how many runs (one per
		// test and seed) had each,
		// so a reader can tell which rate a passing or failing run had.
		c := map[string]int{}
		for _, t := range rep.Tests {
			for _, r := range t.Seeds {
				c[r.FaultRate]++ // "" is rate 1 (rateText)
			}
		}
		var parts []string
		for _, r := range execFaultRates {
			parts = append(parts, fmt.Sprintf("%d at %v", c[rateText(r)], r))
		}
		fmt.Fprintf(w, "mangosim exec: faults: each seed drew its own fault rate, runs per rate: %s (MANGOSIM_FAULT_RATE sets one rate for all)\n", strings.Join(parts, ", "))
	}
	var surfaced []execTest
	nativePrinted, nativeTotal := 0, 0
	for _, t := range rep.Tests {
		// A stable pass that read an emulated table gets a row too: only
		// under a row can its note be printed. A test that failed only on
		// an injected error its own check reported gets no row: one line
		// names all of them, after the rows (printSurfaced).
		if surfacedOnly(&t) {
			surfaced = append(surfaced, t)
			continue
		}
		if t.Rollup == rollStablePass && len(t.Emulated) == 0 && len(t.Pairs) == 0 && len(t.pairsWant) == 0 {
			continue
		}
		cls := t.Rollup
		if t.Tag != "" {
			cls += " (" + t.Tag + ")"
		}
		fmt.Fprintf(w, "mangosim exec:   %-13s %s", cls, t.Name)
		if len(t.Failing) > 0 {
			fmt.Fprintf(w, " failing seeds [%s]", seedList(t.Failing))
		}
		if t.Reason != "" {
			fmt.Fprintf(w, ": %s", t.Reason)
		}
		fmt.Fprintln(w)
		if len(t.Emulated) > 0 {
			fmt.Fprintf(w, "mangosim exec:     note: emulated %s (fixed values; see %s)\n", strings.Join(t.Emulated, ", "), emulatedDoc)
		}
		if t.Replay != "" {
			fmt.Fprintf(w, "mangosim exec:     replay: %s\n", t.Replay)
			if t.View != "" {
				fmt.Fprintf(w, "mangosim exec:     view:   %s\n", t.View)
			}
		}
		if len(t.knobs) > 0 {
			fmt.Fprintf(w, "mangosim exec:     knobs: %s\n", knobList(t.knobs, ", "))
		}
		if t.Native != "" {
			nativeTotal++
			printNativeLines(w, &t, &nativePrinted)
		}
		if len(t.Pairs) > 0 || len(t.pairsWant) > 0 {
			fmt.Fprintf(w, "mangosim exec:   pairs %s: %d seen, %d of %d declared", t.Name, len(t.Pairs), len(t.pairsWant)-len(t.PairsMissing), len(t.pairsWant))
			if len(t.PairsMissing) > 0 {
				fmt.Fprintf(w, "; never overlapped: %s", strings.Join(t.PairsMissing, ", "))
			}
			fmt.Fprintln(w)
		}
		for _, r := range t.Seeds {
			if r.Class == clsFaultFail {
				kinds := r.FaultKinds
				if r.crash != "" {
					kinds += "; " + host.FCrashPoint + ": " + r.crash
				}
				rate := ""
				if r.FaultRate != "" {
					rate = " rate " + r.FaultRate
				}
				fmt.Fprintf(w, "mangosim exec:     seed %d%s fault plan %s (%s)\n", r.Seed, rate, shellQuote(r.FaultPlan), kinds)
				fmt.Fprintf(w, "mangosim exec:     plan replay: %s\n", r.PlanReplay)
				if o.arm != nil || r.FaultsInjected > 1 {
					// Without a profile the trace holds no plan (writeExecTrace);
					// a one-point plan is already shrunk, while a multi-point
					// plan (e.g. several CrashRecover scopes) can be shrunk.
					fmt.Fprintf(w, "mangosim exec:     shrink: mangosim shrink -exec %s\n", shellQuote(r.Trace))
				}
				break
			}
		}
	}
	if more := nativeTotal - nativePrinted; more > 0 {
		fmt.Fprintf(w, "mangosim exec: native: %d more stable-fail tests have a native command in the report\n", more)
	}
	printSetupNotes(w, rep)
	printUnreached(w, rep)
	printSurfaced(w, surfaced, filepath.Join(o.out, "report.md"))
	printPairsRequired(w, rep, o)
	var uns []string
	for _, t := range rep.Tests {
		if t.Rollup == rollUnsupported {
			uns = append(uns, t.Name)
		}
	}
	printUnsupported(w, uns)
	fmt.Fprintf(w, "mangosim exec: report %s\n", shellQuote(filepath.Join(o.out, "report.md")))
}

// execMainOverlayOf is mo as the report records it; nil when mo is nil.
func execMainOverlayOf(mo *compat.MainOverlay) *execMainOverlay {
	if mo == nil {
		return nil
	}
	r := &execMainOverlay{Path: mo.Path, Matched: mo.Matched}
	for _, f := range mo.Files {
		r.Files = append(r.Files, f.Action+" "+f.Path)
	}
	return r
}

// line is the overlay as report.md names it: the module, the entry that
// matched, and every file built differently.
func (m *execMainOverlay) line() string {
	return fmt.Sprintf("%s (matched %s; disk unchanged): %s", m.Path, m.Matched, strings.Join(m.Files, ", "))
}

// printMainOverlay says on stdout, right after the package's line, that and
// how the module under test was built differently; nothing when it was not.
func printMainOverlay(w io.Writer, rep *execReport) {
	if mo := rep.MainOverlay; mo != nil {
		fmt.Fprintf(w, "mangosim exec: main module overlay: %s\n", mo.line())
	}
}

// printUnreached prints, for each run under MANGOSIM_PLAN that never reached
// a crash-point of its plan (unreachedPoints), one line per event after the
// rows, whether or not the test has a row: a run that passed only because
// its crash never happened is stable-pass and has none. The line changes no
// verdict; the test's class is the run's.
func printUnreached(w io.Writer, rep *execReport) {
	for _, t := range rep.Tests {
		for _, r := range t.Seeds {
			for _, u := range r.unreached {
				fmt.Fprintf(w, "mangosim exec:   %s seed %d: %s not reached: the plan no longer matches this test\n", t.Name, r.Seed, u)
			}
		}
	}
}

// surfacedHead is what the summary says of n tests that failed only on an
// injected error their own check reported (surfacedOnly), then the kinds
// injected across their failing seeds: the head of report.md's line and of
// the terminal's.
func surfacedHead(n int, kinds []string) string {
	s := fmt.Sprintf("%s: %d tests failed only on an injected error their own check reported", tagFaultSurfaced, n)
	if len(kinds) > 0 {
		s += " (" + strings.Join(kinds, ", ") + ")"
	}
	return s
}

// surfacedKinds is the kinds of fault injected across the failing seeds of
// the surfaced tests, each once and sorted.
func surfacedKinds(tests []execTest) []string {
	var kinds []string
	for _, t := range tests {
		for _, r := range t.Seeds {
			if r.Class == clsFaultFail {
				for _, k := range faultKindNames(r.FaultKinds) {
					if !slices.Contains(kinds, k) {
						kinds = append(kinds, k)
					}
				}
			}
		}
	}
	sort.Strings(kinds)
	return kinds
}

// faultKindNames are the kinds of faultSummary's "<count> <kind>, ..." list,
// in its order.
func faultKindNames(summary string) []string {
	if summary == "" {
		return nil
	}
	var kinds []string
	for _, entry := range strings.Split(summary, ", ") {
		_, kind, _ := strings.Cut(entry, " ")
		kinds = append(kinds, kind)
	}
	return kinds
}

// surfacedNames is report.md's list of the surfaced tests: each with its
// failing seeds in the summary rows' bracket form.
func surfacedNames(tests []execTest) string {
	var names []string
	for _, t := range tests {
		names = append(names, fmt.Sprintf("%s [%s]", t.Name, seedList(t.Failing)))
	}
	return strings.Join(names, ", ")
}

// printSurfaced prints the one line that replaces the rows of the tests
// that failed only on an injected error their own check reported
// (surfacedOnly): how many, the kinds injected, and the report that lists
// them, quoted as one shell word like every path a summary hint prints
// (shellQuote). Nothing when there are none.
func printSurfaced(w io.Writer, tests []execTest, report string) {
	if len(tests) == 0 {
		return
	}
	fmt.Fprintf(w, "mangosim exec:   %s; list: %s\n", surfacedHead(len(tests), surfacedKinds(tests)), shellQuote(report))
}

// printPairsRequired prints one line per test with a missing pair under
// MANGOSIM_PAIRS_REQUIRE=1, the setting that makes that exit 1 (execExit).
// Off, it prints nothing.
func printPairsRequired(w io.Writer, rep *execReport, o *execOpts) {
	if !o.pairsReq {
		return
	}
	for _, t := range rep.Tests {
		if len(t.PairsMissing) > 0 {
			fmt.Fprintf(w, "mangosim exec: pairs required: %s: never overlapped: %s\n", t.Name, strings.Join(t.PairsMissing, ", "))
		}
	}
}

// printUnsupported always prints the count of unsupported tests and their
// names, up to 20.
func printUnsupported(w io.Writer, names []string) {
	shown := names
	if len(shown) > 20 {
		shown = shown[:20]
	}
	fmt.Fprintf(w, "mangosim exec: unsupported: %d", len(names))
	if len(shown) > 0 {
		fmt.Fprintf(w, " (%s", strings.Join(shown, ", "))
		if len(names) > len(shown) {
			fmt.Fprintf(w, ", ... and %d more", len(names)-len(shown))
		}
		fmt.Fprint(w, ")")
	}
	fmt.Fprintln(w)
}
