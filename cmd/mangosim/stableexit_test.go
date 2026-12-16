package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/stdoverlay"
)

// The run-result promises of docs/compatibility.md (stable set changes 3, 4,
// 6 and 7): the exit-code table under "When the run fails" against exitOf,
// its list of the nine result names against the roll-up constants, the
// MANGOSIM_FAULTS row against execProfiles' Stable column, and the -std
// sentence against stableStdSets and the parser.

const (
	runFailsHeading = "## When the run fails"
	runExitHeader   = "| code | meaning |"
	classifyFile    = "exec_classify.go" // holds the roll-up constants (rollStablePass, ...)
)

var (
	// backquotedRE is one backquoted run of a page line.
	backquotedRE = regexp.MustCompile("`([^`]*)`")
	// resultNameRE is a backquoted word the exit table may hold as a result
	// name; anything else backquoted there (`MANGOSIM_*_OK`) is prose.
	resultNameRE = regexp.MustCompile(`^[a-z]+(-[a-z]+)*$`)
	// precedenceRE is the page's sentence on rows that apply at once.
	precedenceRE = regexp.MustCompile(`(?m)^When more than one row applies, (\d) wins over (\d) and (\d) over (\d)\.`)
	// resultNamesRE is the page's list of the stable result names.
	resultNamesRE = regexp.MustCompile("(?m)The (\\w+) result names in the table above are stable: (`[a-z-]+`(?:, `[a-z-]+`)*)\\.")
	// excuseRE is a MANGOSIM_<CLASS>_OK setting name; the class is the
	// result name or the tag it excuses in upper case, its hyphens as
	// underscores (MANGOSIM_FAULT_SURFACED_OK).
	excuseRE = regexp.MustCompile(`^MANGOSIM_([A-Z]+(?:_[A-Z]+)*)_OK$`)
	// faultsRowRE is the value cell of the MANGOSIM_FAULTS settings row.
	faultsRowRE = regexp.MustCompile("^a profile name: (`[a-z-]+`(?:, `[a-z-]+`)*) \\(the names are stable; their rates are not\\); (`[a-z-]+`(?:, `[a-z-]+`)*) and (`[a-z-]+`) are experimental$")
	// stdSetsRE is the page's sentence on the -std set names.
	stdSetsRE = regexp.MustCompile("(?m)The `mangosim env` `-std` sets (`[a-z]+`(?:, `[a-z]+`)*) and (`[a-z]+`) are stable; the sets (`[a-z]+`(?:, `[a-z]+`)*) and (`[a-z]+`) are experimental\\.")
)

// rollups returns the value of every constant of src's const blocks whose
// name starts with "roll" (the per-test roll-ups), in source order: a new
// roll-up is seen without a list here to forget.
func rollups(src string) ([]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), classifyFile, src, 0)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, sp := range gd.Specs {
			vs := sp.(*ast.ValueSpec)
			for i, n := range vs.Names {
				if !strings.HasPrefix(n.Name, "roll") {
					continue
				}
				var lit *ast.BasicLit
				if i < len(vs.Values) {
					lit, _ = vs.Values[i].(*ast.BasicLit)
				}
				if lit == nil || lit.Kind != token.STRING {
					return nil, fmt.Errorf("%s: %s is not a string literal constant", classifyFile, n.Name)
				}
				v, _ := strconv.Unquote(lit.Value)
				if slices.Contains(out, v) {
					return nil, fmt.Errorf("%s: roll-up %q twice", classifyFile, v)
				}
				out = append(out, v)
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no roll* constant", classifyFile)
	}
	return out, nil
}

// names splits a list of backquoted names ("`a`, `b`") into the names.
func names(list string) []string {
	var out []string
	for _, m := range backquotedRE.FindAllStringSubmatch(list, -1) {
		out = append(out, m[1])
	}
	return out
}

// runExitRule is the exit rule the page states: the code of each result
// name, the order in which codes win, and the class each MANGOSIM_*_OK setting
// excuses.
type runExitRule struct {
	code    map[string]int    // result name -> the code of its row
	rank    []int             // non-zero codes, the winner first
	excuses map[string]string // MANGOSIM_<CLASS>_OK -> the result name it turns into 0
}

// parseRunExitRule reads the rule from page: the one table of runFailsHeading
// (a row per code, the result names backquoted in its meaning), the
// precedence sentence after it, and the MANGOSIM_*_OK names of the Settings
// table. Every name of known must be in exactly one row, each code in one
// row, 0 the pass row; any other backquoted lowercase word, a missing or
// malformed sentence, and an excuse of an unknown class are errors.
func parseRunExitRule(page string, known []string) (runExitRule, error) {
	r := runExitRule{code: map[string]int{}, excuses: map[string]string{}}
	sec, err := mdSection(page, runFailsHeading)
	if err != nil {
		return r, err
	}
	rows, _, err := findTable(strings.Split(sec, "\n"), runExitHeader)
	if err != nil {
		return r, err
	}
	seen := map[int]bool{}
	for _, l := range rows {
		cells, err := tableCells(l)
		if err != nil {
			return r, err
		}
		if len(cells) != 2 {
			return r, fmt.Errorf("exit row %q has %d cells, want 2", l, len(cells))
		}
		c, err := strconv.Atoi(cells[0])
		if err != nil || strconv.Itoa(c) != cells[0] || c < 0 {
			return r, fmt.Errorf("exit row %q: %q is not a code", l, cells[0])
		}
		if seen[c] {
			return r, fmt.Errorf("exit code %d has two rows", c)
		}
		seen[c] = true
		for _, n := range names(cells[1]) {
			if !resultNameRE.MatchString(n) {
				continue
			}
			if !slices.Contains(known, n) {
				return r, fmt.Errorf("exit row %d names %q, which is not a result name %v", c, n, known)
			}
			if prev, dup := r.code[n]; dup {
				return r, fmt.Errorf("%s is in the rows of %d and %d", n, prev, c)
			}
			r.code[n] = c
		}
	}
	for _, n := range known {
		if _, ok := r.code[n]; !ok {
			return r, fmt.Errorf("result name %s is in no row of the exit table", n)
		}
	}
	for n, c := range r.code {
		if (c == 0) != (n == known[0]) {
			return r, fmt.Errorf("%s has code %d: 0 is the row of %s alone", n, c, known[0])
		}
	}
	m := precedenceRE.FindStringSubmatch(sec)
	if m == nil {
		return r, fmt.Errorf("%s has no sentence %q", runFailsHeading, precedenceRE)
	}
	if m[2] != m[3] {
		return r, fmt.Errorf("precedence %q is not a chain: a wins over b and b over c", m[0])
	}
	for _, s := range []string{m[1], m[2], m[4]} {
		c, _ := strconv.Atoi(s)
		if c == 0 || slices.Contains(r.rank, c) || !seen[c] {
			return r, fmt.Errorf("precedence %q: %d is not a distinct non-zero code of the table", m[0], c)
		}
		r.rank = append(r.rank, c)
	}
	for c := range seen {
		if c != 0 && !slices.Contains(r.rank, c) {
			return r, fmt.Errorf("precedence %q leaves out code %d", m[0], c)
		}
	}
	stable, _, err := parseSettingsTable(page)
	if err != nil {
		return r, err
	}
	for _, s := range stable {
		if m := excuseRE.FindStringSubmatch(s); m != nil {
			cls := strings.ToLower(strings.ReplaceAll(m[1], "_", "-"))
			if !slices.Contains(known, cls) {
				return r, fmt.Errorf("setting %s excuses %q, which is not a result name", s, cls)
			}
			r.excuses[s] = cls
		}
	}
	if len(r.excuses) == 0 {
		return r, fmt.Errorf("the Settings table lists no MANGOSIM_*_OK setting")
	}
	return r, nil
}

// want is the code the rule gives for one test of each class in classes
// with the settings in on set to 1.
func (r runExitRule) want(classes []string, on map[string]bool) int {
	got := map[int]bool{}
	for _, c := range classes {
		excused := false
		for s, cls := range r.excuses {
			excused = excused || (cls == c && on[s])
		}
		if !excused {
			got[r.code[c]] = true
		}
	}
	for _, c := range r.rank {
		if got[c] {
			return c
		}
	}
	return 0
}

// countVariants are the counts each class of a set takes: -1 is an absent
// key, 0 an explicit zero, then one test and two tests.
var countVariants = []int{-1, 0, 1, 2}

// execExitProblems runs exitOf on every class and every pair of classes
// with every combination of countVariants, under every combination of the
// MANGOSIM_*_OK settings (read through execOptions, so a setting the parser
// ignores is seen), and compares each code with the page's rule: a class is
// present when its count is at least one test, and the rule is read off the
// page's table, precedence sentence and Settings table, never off exitOf.
// execOptions runs with MANGOSIM_FAULTS=disk: an excuse that needs faults
// (MANGOSIM_FAULT_SURFACED_OK) is refused without a profile.
func execExitProblems(r runExitRule, known []string, exit func(map[string]int, *execOpts) int) []string {
	var probs []string
	settings := slices.Sorted(maps.Keys(r.excuses))
	var sets [][]string
	for i, a := range known {
		sets = append(sets, []string{a})
		for _, b := range known[i+1:] {
			sets = append(sets, []string{a, b})
		}
	}
	for mask := 0; mask < 1<<len(settings); mask++ {
		on := map[string]bool{}
		for i, s := range settings {
			on[s] = mask&(1<<i) != 0
		}
		o, err := execOptions(func(k string) string {
			switch {
			case on[k]:
				return "1"
			case k == "MANGOSIM_FAULTS":
				return "disk"
			}
			return ""
		})
		if err != nil {
			return append(probs, err.Error())
		}
		for _, set := range sets {
			for v := 0; v < pow(len(countVariants), len(set)); v++ {
				counts := map[string]int{}
				var present []string
				for i, c := range set {
					n := countVariants[v/pow(len(countVariants), i)%len(countVariants)]
					if n >= 0 {
						counts[c] = n
					}
					if n > 0 {
						present = append(present, c)
					}
				}
				if got, want := exit(maps.Clone(counts), o), r.want(present, on); got != want {
					probs = append(probs, fmt.Sprintf("exitOf(%v) counts %v with %v = %d, docs/compatibility.md says %d", set, counts, on, got, want))
				}
			}
		}
	}
	return probs
}

func pow(b, n int) int {
	r := 1
	for ; n > 0; n-- {
		r *= b
	}
	return r
}

// resultNameProblems compares the page's list of stable result names with
// the roll-up constants, in order.
func resultNameProblems(page string, known []string) []string {
	sec, err := mdSection(page, runFailsHeading)
	if err != nil {
		return []string{err.Error()}
	}
	ms := resultNamesRE.FindAllStringSubmatch(sec, -1)
	if len(ms) != 1 {
		return []string{fmt.Sprintf("%d lists of stable result names in %s, want 1", len(ms), runFailsHeading)}
	}
	var probs []string
	if doc := names(ms[0][2]); !slices.Equal(doc, known) {
		probs = append(probs, fmt.Sprintf("docs/compatibility.md lists the stable result names %v, the roll-up constants are %v", doc, known))
	}
	if n, ok := map[int]string{8: "eight", 9: "nine", 10: "ten"}[len(known)]; !ok || ms[0][1] != n {
		probs = append(probs, fmt.Sprintf("docs/compatibility.md says %q result names, the code has %d", ms[0][1], len(known)))
	}
	return probs
}

// faultProfileProblems compares the MANGOSIM_FAULTS row of the Settings table
// (its stable names, then its experimental ones) with the Stable column of
// profiles.
func faultProfileProblems(page string, profiles map[string]execProfile) []string {
	body, err := stableSubsection(page, settingsHeading)
	if err != nil {
		return []string{err.Error()}
	}
	rows, _, err := findTable(body, settingsHeader)
	if err != nil {
		return []string{err.Error()}
	}
	var cell []string
	for _, l := range rows {
		cells, err := tableCells(l)
		if err != nil {
			return []string{err.Error()}
		}
		if len(cells) == 2 && cells[0] == "`MANGOSIM_FAULTS`" {
			cell = append(cell, cells[1])
		}
	}
	if len(cell) != 1 {
		return []string{fmt.Sprintf("%d MANGOSIM_FAULTS rows in %s, want 1", len(cell), settingsHeading)}
	}
	m := faultsRowRE.FindStringSubmatch(cell[0])
	if m == nil {
		return []string{fmt.Sprintf("MANGOSIM_FAULTS row %q is not %q", cell[0], faultsRowRE)}
	}
	stable, exp := names(m[1]), append(names(m[2]), names(m[3])...)
	var probs []string
	for _, side := range []struct {
		doc    []string
		stable bool
	}{{stable, true}, {exp, false}} {
		var want []string
		for n, p := range profiles {
			if p.Stable == side.stable {
				want = append(want, n)
			}
		}
		slices.Sort(want)
		got := slices.Sorted(slices.Values(side.doc))
		if !slices.Equal(got, want) || len(slices.Compact(slices.Clone(got))) != len(got) {
			probs = append(probs, fmt.Sprintf("docs/compatibility.md MANGOSIM_FAULTS row lists %v with stable=%v, execProfiles has %v", got, side.stable, want))
		}
	}
	return probs
}

// stdSetProblems compares the page's sentence on the -std sets with tiers
// (stableStdSets) and the set names the parser accepts.
func stdSetProblems(page string, tiers map[string]bool, accepted []string) []string {
	sec, err := mdSection(page, stableSection)
	if err != nil {
		return []string{err.Error()}
	}
	ms := stdSetsRE.FindAllStringSubmatch(sec, -1)
	if len(ms) != 1 {
		return []string{fmt.Sprintf("%d sentences %q in %s, want 1", len(ms), stdSetsRE, stableSection)}
	}
	doc := map[string]bool{}
	var probs []string
	for i, l := range []string{ms[0][1], ms[0][2], ms[0][3], ms[0][4]} {
		for _, n := range names(l) {
			if _, dup := doc[n]; dup {
				probs = append(probs, "the -std sentence lists "+n+" twice")
			}
			doc[n] = i < 2
		}
	}
	if !maps.Equal(doc, tiers) {
		probs = append(probs, fmt.Sprintf("the -std sentence gives the tiers %v, stableStdSets %v", doc, tiers))
	}
	if got, want := slices.Sorted(maps.Keys(tiers)), slices.Sorted(slices.Values(accepted)); !slices.Equal(got, want) {
		probs = append(probs, fmt.Sprintf("stableStdSets names %v, the -std parser accepts %v", got, want))
	}
	return probs
}

// stdAccepted is every name stdSets accepts alone: the stdoverlay sets, and
// "none".
func stdAccepted(t *testing.T) []string {
	t.Helper()
	out := []string{"none"}
	for _, s := range stdoverlay.Sets {
		if _, err := stdSets(s.Name); err != nil {
			t.Fatalf("stdSets(%q): %v", s.Name, err)
		}
		out = append(out, s.Name)
	}
	if _, err := stdSets("none"); err != nil {
		t.Fatalf("stdSets(none): %v", err)
	}
	return out
}

func readRollups(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(testWd, classifyFile))
	if err != nil {
		t.Fatal(err)
	}
	known, err := rollups(string(b))
	if err != nil {
		t.Fatal(err)
	}
	return known
}

// exitClasses is the set of classes TestStableExecExit judges exitOf on: the
// result names (readRollups), then the fault-surfaced tag, which
// MANGOSIM_FAULT_SURFACED_OK excuses and exitCounts counts a tagged
// fault-fail under.
func exitClasses(known []string) []string {
	return append(slices.Clone(known), tagFaultSurfaced)
}

// TestStableExecExit: exitOf gives, for every result name and pair of
// names under every MANGOSIM_*_OK combination, the code the page's table,
// precedence sentence and Settings table give.
func TestStableExecExit(t *testing.T) {
	known := exitClasses(readRollups(t))
	r, err := parseRunExitRule(readCompatibility(t), known)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range execExitProblems(r, known, exitOf) {
		t.Error(p)
	}
}

// TestStableResultNames: the page's list of stable result names is the
// roll-up constants of exec_classify.go, in order.
func TestStableResultNames(t *testing.T) {
	for _, p := range resultNameProblems(readCompatibility(t), readRollups(t)) {
		t.Error(p)
	}
}

// TestStableFaultProfiles: the MANGOSIM_FAULTS row lists execProfiles' stable
// names, then its experimental ones, and mangosim exec -h marks exactly the
// experimental ones.
func TestStableFaultProfiles(t *testing.T) {
	for _, p := range faultProfileProblems(readCompatibility(t), execProfiles) {
		t.Error(p)
	}
	help := profileHelp()
	for n, p := range execProfiles {
		re := regexp.MustCompile(`(?m)^ +` + regexp.QuoteMeta(n) + `(\n +| +)` + regexp.QuoteMeta(experimentalFlag))
		if re.MatchString(help) == p.Stable {
			t.Errorf("profile %s: Stable=%v, but mangosim exec -h marks it experimental=%v:\n%s", n, p.Stable, !p.Stable, help)
		}
	}
}

// TestStableStdSets: the page's -std sentence gives each set the tier of
// stableStdSets, which names exactly the sets the parser accepts.
func TestStableStdSets(t *testing.T) {
	for _, p := range stdSetProblems(readCompatibility(t), stableStdSets, stdAccepted(t)) {
		t.Error(p)
	}
}

// eq1 is the wrong guard of a mutant: "exactly one test" for "at least one".
func eq1(n int) bool { return n == 1 }

// exitModel is exitOf with one guard changed, the way a mutant would; the
// zero value is exitOf. A nil field keeps the guard's n > 0.
type exitModel struct {
	internal, flaky, inconclusive, unsupported func(int) bool
	failSum, failFirst, failLast               func(int) bool // the four-class sum; stable-fail alone; watchdog alone
	internalKey                                bool           // internal is present when its key is
}

func (m exitModel) exit(c map[string]int, o *execOpts) int {
	gt0 := func(f func(int) bool, n int) bool {
		if f == nil {
			return n > 0
		}
		return f(n)
	}
	_, has := c[rollInternal]
	if gt0(m.internal, c[rollInternal]) || (m.internalKey && has) {
		return 2
	}
	sum := c[rollStableFail] + c[rollFaultFail] + c[rollTimeout] + c[rollWatchdog]
	fail := gt0(m.failSum, sum)
	if m.failFirst != nil {
		fail = m.failFirst(c[rollStableFail]) || c[rollFaultFail]+c[rollTimeout]+c[rollWatchdog] > 0
	}
	if m.failLast != nil {
		fail = m.failLast(c[rollWatchdog]) || c[rollStableFail]+c[rollFaultFail]+c[rollTimeout] > 0
	}
	if fail || (gt0(m.flaky, c[rollFlaky]) && !o.excused[rollFlaky]) {
		return 1
	}
	if gt0(m.inconclusive, c[rollInconclusive]) && !o.excused[rollInconclusive] {
		return 3
	}
	if gt0(m.unsupported, c[rollUnsupported]) && !o.excused[rollUnsupported] {
		return 3
	}
	return 0
}

// TestStableExitRuleFixtures: one planted edit per class the four tests
// above must catch, on the real page, the real exec_classify.go source and
// the real tables; the clean row shows the base passes.
func TestStableExitRuleFixtures(t *testing.T) {
	page := readCompatibility(t)
	b, err := os.ReadFile(filepath.Join(testWd, classifyFile))
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	accepted := stdAccepted(t)
	type input struct {
		page, src string
		exit      func(map[string]int, *execOpts) int
		profiles  map[string]execProfile
		tiers     map[string]bool
		accepted  []string
	}
	pageEdit := func(old, new string) func(*input) {
		return func(in *input) {
			if strings.Count(in.page, old) != 1 {
				t.Fatalf("page edit %q is not unique", old)
			}
			in.page = strings.Replace(in.page, old, new, 1)
		}
	}
	srcEdit := func(old, new string) func(*input) {
		return func(in *input) {
			if strings.Count(in.src, old) != 1 {
				t.Fatalf("source edit %q is not unique", old)
			}
			in.src = strings.Replace(in.src, old, new, 1)
		}
	}
	// exitWith is exitOf with one rule changed, the way a mutant would.
	exitWith := func(f func(counts map[string]int, o *execOpts) int) func(*input) {
		return func(in *input) { in.exit = f }
	}
	const (
		row1 = "| 1 | at least one test is `stable-fail`, `flaky`, `fault-fail`, `timeout` or `watchdog`, a fault-fail test tagged `fault-surfaced` unless `MANGOSIM_FAULT_SURFACED_OK=1` excuses it |"
		row3 = "| 3 | no failure, but some seeds were `inconclusive` or `unsupported` |"
		prec = "When more than one row applies, 2 wins over 1 and 1 over 3."
	)
	rows := []struct {
		name string
		edit func(*input)
		want string // a substring of one problem; "" = none at all
	}{
		{"clean", func(*input) {}, ""},
		{"old page: fail for stable-fail", pageEdit(row1, strings.Replace(row1, "`stable-fail`", "`fail`", 1)), `names "fail", which is not a result name`},
		{"result name in no row", pageEdit(row1, strings.Replace(row1, "`watchdog`", "watchdog", 1)), "result name watchdog is in no row"},
		{"result name in two rows", pageEdit(row3, strings.Replace(row3, "`unsupported`", "`unsupported` or `flaky`", 1)), "flaky is in the rows of 1 and 3"},
		{"code twice", pageEdit(row3, strings.Replace(row3, "| 3 |", "| 1 |", 1)), "exit code 1 has two rows"},
		{"a code the precedence leaves out", pageEdit(row3, strings.Replace(row3, "`inconclusive` or ", "", 1)+"\n| 4 | `inconclusive` |"), "leaves out code 4"},
		{"page row moves inconclusive to 1", func(in *input) {
			pageEdit(row1, strings.Replace(row1, "or `watchdog`", "`watchdog` or `inconclusive`", 1))(in)
			pageEdit(row3, strings.Replace(row3, "`inconclusive` or ", "", 1))(in)
		}, "= 3, docs/compatibility.md says 1"},
		{"precedence sentence gone", pageEdit(prec, "Rows may overlap."), "has no sentence"},
		{"precedence not a chain", pageEdit(prec, "When more than one row applies, 2 wins over 1 and 3 over 1."), "is not a chain"},
		{"precedence inverted", pageEdit(prec, "When more than one row applies, 1 wins over 2 and 2 over 3."), "= 2, docs/compatibility.md says 1"},
		{"excuse of an unknown class", pageEdit("`MANGOSIM_FLAKY_OK`, ", "`MANGOSIM_FLAKY_OK`, `MANGOSIM_SLOW_OK`, "), `excuses "slow"`},
		{"exit: inconclusive is 1", exitWith(func(c map[string]int, o *execOpts) int {
			if c[rollInconclusive] > 0 && !o.excused[rollInconclusive] {
				return 1
			}
			return exitOf(c, o)
		}), "exitOf([inconclusive])"},
		{"exit: MANGOSIM_INCONCLUSIVE_OK ignored", exitWith(func(c map[string]int, o *execOpts) int {
			cp := *o
			cp.excused[rollInconclusive] = false
			return exitOf(c, &cp)
		}), "MANGOSIM_INCONCLUSIVE_OK:true"},
		{"exit: internal below the failures", exitWith(func(c map[string]int, o *execOpts) int {
			if c[rollStableFail]+c[rollFaultFail]+c[rollTimeout]+c[rollWatchdog] > 0 {
				return 1
			}
			return exitOf(c, o)
		}), "exitOf([stable-fail internal])"},
		{"exit: MANGOSIM_FLAKY_OK excuses fault-fail", exitWith(func(c map[string]int, o *execOpts) int {
			if o.excused[rollFlaky] && c[rollFaultFail] > 0 {
				cp := maps.Clone(c)
				delete(cp, rollFaultFail)
				return exitOf(cp, o)
			}
			return exitOf(c, o)
		}), "exitOf([fault-fail])"},
		{"exit: internal needs exactly one test", exitWith(exitModel{internal: eq1}.exit), "exitOf([internal]) counts map[internal:2]"},
		{"exit: flaky needs exactly one test", exitWith(exitModel{flaky: eq1}.exit), "exitOf([flaky]) counts map[flaky:2]"},
		{"exit: inconclusive needs exactly one test", exitWith(exitModel{inconclusive: eq1}.exit), "exitOf([inconclusive]) counts map[inconclusive:2]"},
		{"exit: unsupported needs exactly one test", exitWith(exitModel{unsupported: eq1}.exit), "exitOf([unsupported]) counts map[unsupported:2]"},
		{"exit: the failure sum must be exactly one", exitWith(exitModel{failSum: eq1}.exit), "counts map[stable-fail:2]"},
		{"exit: stable-fail needs exactly one test", exitWith(exitModel{failFirst: eq1}.exit), "exitOf([stable-fail]) counts map[stable-fail:2]"},
		{"exit: watchdog needs exactly one test", exitWith(exitModel{failLast: eq1}.exit), "exitOf([watchdog]) counts map[watchdog:2]"},
		{"exit: an explicit zero counts as present", exitWith(exitModel{internalKey: true}.exit), "exitOf([internal]) counts map[internal:0]"},
		{"result list: a name renamed on the page", pageEdit("`fault-fail`, `timeout`, `watchdog`, `inconclusive`, `unsupported`, `internal`.", "`faultfail`, `timeout`, `watchdog`, `inconclusive`, `unsupported`, `internal`."), "lists the stable result names"},
		{"result list: count word", pageEdit("The nine result names", "The eight result names"), `says "eight" result names`},
		{"result list: gone", pageEdit("The nine result names in the table above are stable:", "These result names are stable:"), "0 lists of stable result names"},
		{"roll-up constant value renamed", srcEdit(`rollWatchdog      = "watchdog"`, `rollWatchdog      = "hung"`), `"watchdog", which is not a result name`},
		{"new roll-up constant", srcEdit(`rollInternal      = "internal"`, `rollInternal      = "internal"`+"\n\trollSlow = \"slow\""), "result name slow is in no row"},
		{"profile: page lists disk-linux as stable", pageEdit("`none`, `disk`, `net`, `all` (the names", "`none`, `disk`, `net`, `all`, `disk-linux` (the names"), "MANGOSIM_FAULTS row lists [all disk disk-linux net none] with stable=true"},
		{"profile: Stable flipped on disk-linux", func(in *input) {
			in.profiles = maps.Clone(in.profiles)
			p := in.profiles["disk-linux"]
			p.Stable = true
			in.profiles["disk-linux"] = p
		}, "execProfiles has [all disk disk-linux net none]"},
		{"profile: a new profile", func(in *input) {
			in.profiles = maps.Clone(in.profiles)
			in.profiles["slow"] = execProfile{}
		}, "execProfiles has [all-linux default disk-linux probe slow]"},
		{"profile: row reshaped", pageEdit("their rates are not); `default`", "their rates are not), `default`"), "MANGOSIM_FAULTS row"},
		{"std: sched listed stable", pageEdit("`syscall` and `none` are stable; the sets `sched`, `yield`, `leak` and `cleanup` are", "`syscall`, `sched` and `none` are stable; the sets `yield`, `leak` and `cleanup` are"), "the -std sentence gives the tiers"},
		{"std: tier flipped in the table", func(in *input) {
			in.tiers = maps.Clone(in.tiers)
			in.tiers["sched"] = true
		}, "the -std sentence gives the tiers"},
		{"std: set renamed in the table", func(in *input) {
			in.tiers = maps.Clone(in.tiers)
			delete(in.tiers, "yield")
			in.tiers["yields"] = false
		}, "the -std sentence gives the tiers"},
		{"std: a new set the parser accepts", func(in *input) { in.accepted = append(slices.Clone(in.accepted), "trace") }, "the -std parser accepts"},
		{"std: sentence gone", pageEdit("The `mangosim env` `-std` sets", "The `mangosim env` `-std` names"), "0 sentences"},
	}
	for _, tt := range rows {
		t.Run(tt.name, func(t *testing.T) {
			in := input{page, src, exitOf, execProfiles, stableStdSets, accepted}
			tt.edit(&in)
			var probs []string
			known, err := rollups(in.src)
			if err != nil {
				probs = append(probs, err.Error())
			}
			classes := exitClasses(known)
			if r, err := parseRunExitRule(in.page, classes); err != nil {
				probs = append(probs, err.Error())
			} else {
				probs = append(probs, execExitProblems(r, classes, in.exit)...)
			}
			probs = append(probs, resultNameProblems(in.page, known)...)
			probs = append(probs, faultProfileProblems(in.page, in.profiles)...)
			probs = append(probs, stdSetProblems(in.page, in.tiers, in.accepted)...)
			if tt.want == "" {
				if len(probs) > 0 {
					t.Fatalf("problems on the clean input: %q", probs)
				}
				return
			}
			for _, p := range probs {
				if strings.Contains(p, tt.want) {
					return
				}
			}
			t.Fatalf("no problem contains %q; got %q", tt.want, probs)
		})
	}
}
