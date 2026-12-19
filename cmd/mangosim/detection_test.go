package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/mangosim/crashtest"
)

// The detection page (docs/detection.md) holds two measured tables between
// marker comments: how often every kitKills row of exec_kit_test.go was
// caught on seeds 1:200, and how often every kitControlList control passed.
// TestDetectionTable keeps the page honest. By default it parses only: the
// page must hold one line per row of kitKills and one per control, with the
// row's own rule and disk model, and no count that cannot be true. With
// DETECTION_TABLE=check it re-measures every row and control and fails on
// any count that differs from the page; DETECTION_TABLE=write does the
// same and rewrites the two tables in place, leaving the text around the
// markers alone. The mode is a switch of this test alone; nothing in the
// product reads it.

// detModeEnv selects what TestDetectionTable does: unset parses the page
// only, "check" measures and compares, "write" measures and rewrites.
const detModeEnv = "DETECTION_TABLE"

// detSeeds is the seed range every measurement runs, and detPageRel is the
// page's path from this package's directory.
const (
	detSeeds   = "1:200"
	detPageRel = "../../docs/detection.md"
)

// The page's two tables sit between these marker comments, each begin
// directly followed some lines later by its end.
const (
	detT1Begin = "<!-- detection: table 1 begin -->"
	detT1End   = "<!-- detection: table 1 end -->"
	detT2Begin = "<!-- detection: table 2 begin -->"
	detT2End   = "<!-- detection: table 2 end -->"
)

// detShapes names each example directory's store shape, as table 1 spells it.
var detShapes = map[string]string{
	crashkvDir:    "key-value",
	crashlogDir:   "log",
	crashqueueDir: "queue",
}

// detBugText is each planted bug in plain words, keyed by
// "<example test>/<MANGOSIM_DEMO_BUG value>": what the store does wrong, at
// most 12 words. A kitKills row without an entry fails the default test.
var detBugText = map[string]string{
	"TestCrashKV/nosync":               "Put returns before the value is fsynced",
	"TestCrashKV/delete-nosync":        "Delete returns before the delete is fsynced",
	"TestCrashKV/nocrc":                "Open accepts a torn last record and checks no checksum",
	"TestCrashKV/strict-open":          "Open refuses a torn last record instead of recovering",
	"TestCrashKV/keep-torn-tail":       "Open keeps a torn last record, so later writes are lost",
	"TestCrashKVBatch/batch-split":     "a batch lands one write at a time, not all or none",
	"TestCrashKVWrites/import-no-sync": "a bulk import returns before its one fsync",
	"TestCrashKVModel/nosync":          "Put returns before the value is fsynced",
	"TestCrashKVModel/delete-nosync":   "Delete returns before the delete is fsynced",
	"TestCrashKVModel/nocrc":           "Open accepts a torn last record and checks no checksum",
	"TestCrashKVModel/strict-open":     "Open refuses a torn last record instead of recovering",

	"TestCrashLog/nosync":         "Sync returns nil without the fsync",
	"TestCrashLog/roll-early":     "a roll does not fsync the old segment",
	"TestCrashLog/nocrc":          "Open accepts a record that is short or has a bad checksum",
	"TestCrashLog/strict-open":    "Open refuses a torn last record instead of recovering",
	"TestCrashLog/keep-torn-tail": "Open keeps a torn last record, so later writes are lost",

	"TestCrashQueue/nosync":         "Sync skips the data fsync",
	"TestCrashQueue/pop-nosync":     "Sync skips the fsync that records a pop",
	"TestCrashQueue/nocrc":          "Open accepts a short or bad-checksum record",
	"TestCrashQueue/strict-open":    "Open refuses a torn or bad record instead of recovering",
	"TestCrashQueue/keep-torn-tail": "Open keeps a torn last record, so later writes are lost",

	"TestCrashLogMaintain/maintain-no-sync":   "a rewrite is renamed into place without its fsync",
	"TestCrashLogReopens/reopen-drops-last":   "reopening drops the last whole record",
	"TestCrashQueueMaintain/maintain-no-sync": "a rewrite is renamed into place without its fsync",
	"TestCrashQueueReopens/reopen-drops-last": "reopening drops the last whole record",
}

// detRow is one line of the page's table 1: one planted bug and its counts.
type detRow struct {
	shape   string   // the store's shape: key-value, log or queue
	test    string   // the example's test name the row ran
	bugText string   // the bug in plain words
	bug     string   // the row's MANGOSIM_DEMO_BUG value
	fs      string   // the disk model the row ran on: ext4 or posix
	rules   []string // the rule ids the row's rule cell names
	crash   int      // runs of 200 where the report injected the crash-point fault
	caught  int      // failing runs of 200 whose trace named one or more of rules, and no other rule
	other   int      // failing runs of 200 whose trace named a rule outside rules, alone or beside one of them
}

// detCtrl is one line of the page's table 2: one correct store on both disk
// models.
type detCtrl struct {
	test       string // the example's test name the control ran
	ext4Crash  int    // runs of 200 with the power cut under the ext4 default
	ext4Fail   int    // runs of 200 that did not pass under the ext4 default; want 0
	posixCrash int    // runs of 200 with the power cut under MANGOSIM_FS=posix
	posixFail  int    // runs of 200 that did not pass under MANGOSIM_FS=posix; want 0
}

// detPage is the page's two parsed tables, in page order.
type detPage struct {
	rows  []detRow  // table 1, one per planted bug
	ctrls []detCtrl // table 2, one per example test
}

// detMarkers returns the line indexes of a begin marker and its end, -1 as
// the second when the end is missing. A marker that appears twice, or an
// end before its begin, is an error.
func detMarkers(lines []string, begin, end string) (int, int, error) {
	b := slices.Index(lines, begin)
	if b < 0 {
		return 0, -1, fmt.Errorf("no %s", begin)
	}
	for _, m := range []string{begin, end} {
		if n := len(lines) - len(slices.DeleteFunc(slices.Clone(lines), func(l string) bool { return l == m })); n > 1 {
			return 0, -1, fmt.Errorf("%s appears twice", m)
		}
	}
	e := slices.Index(lines[b+1:], end)
	if e < 0 {
		return b, -1, fmt.Errorf("no %s after %s", end, begin)
	}
	return b, b + 1 + e, nil
}

// detTable returns the pipe-table rows between begin and end as their
// cells, markers and blank lines left out. A line between the markers that
// is neither blank nor a table row, or a row whose cells do not split into
// want cells, is an error.
func detTable(lines []string, begin, end string, want int) ([][]string, error) {
	b, e, err := detMarkers(lines, begin, end)
	if err != nil {
		return nil, err
	}
	var out [][]string
	for _, ln := range lines[b+1 : e] {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		if !strings.HasPrefix(ln, "|") || !strings.HasSuffix(ln, "|") {
			return nil, fmt.Errorf("%s: line %q between the markers is not a table row", begin, ln)
		}
		cells := strings.Split(strings.TrimSuffix(strings.TrimPrefix(ln, "|"), "|"), "|")
		if len(cells) != want {
			return nil, fmt.Errorf("%s: row %q has %d cells, want %d", begin, ln, len(cells), want)
		}
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		out = append(out, cells)
	}
	if len(out) < 2 {
		return nil, fmt.Errorf("%s: %d table rows between the markers, want a header, a separator and data", begin, len(out))
	}
	sep := true
	for _, c := range out[1] {
		if !strings.HasPrefix(c, "-") {
			sep = false
		}
	}
	if !sep {
		return nil, fmt.Errorf("%s: second table row %q is not a separator", begin, strings.Join(out[1], "|"))
	}
	return out[2:], nil
}

// detClean strips a cell's backticks: rule ids and bug names are spelled
// `like this` in the page.
func detClean(s string) string { return strings.ReplaceAll(strings.TrimSpace(s), "`", "") }

// detNum parses a count cell: a whole number from 0 to n, or an error that
// names the cell.
func detNum(s string, n int) (int, error) {
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("count %q is not a number", s)
	}
	if v < 0 || v > n {
		return 0, fmt.Errorf("count %d is not between 0 and %d", v, n)
	}
	return v, nil
}

// detParsePage reads the page and returns its two tables. Every count must
// be a number between 0 and n.
func detParsePage(path string, n int) (*detPage, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(b), "\n")
	p := &detPage{}
	t1, err := detTable(lines, detT1Begin, detT1End, 9)
	if err != nil {
		return nil, err
	}
	for _, c := range t1 {
		r := detRow{
			shape:   c[0],
			test:    c[1],
			bugText: c[2],
			bug:     detClean(c[3]),
			fs:      detClean(c[4]),
			rules:   strings.Fields(detClean(c[5])),
		}
		for _, i := range []int{6, 7, 8} {
			v, err := detNum(c[i], n)
			if err != nil {
				return nil, fmt.Errorf("table 1 row %s/%s: %v", r.test, r.bug, err)
			}
			switch i {
			case 6:
				r.crash = v
			case 7:
				r.caught = v
			case 8:
				r.other = v
			}
		}
		p.rows = append(p.rows, r)
	}
	t2, err := detTable(lines, detT2Begin, detT2End, 5)
	if err != nil {
		return nil, err
	}
	for _, c := range t2 {
		cr := detCtrl{test: c[0]}
		for i := 1; i <= 4; i++ {
			v, err := detNum(c[i], n)
			if err != nil {
				return nil, fmt.Errorf("table 2 row %s: %v", cr.test, err)
			}
			switch i {
			case 1:
				cr.ext4Crash = v
			case 2:
				cr.ext4Fail = v
			case 3:
				cr.posixCrash = v
			case 4:
				cr.posixFail = v
			}
		}
		p.ctrls = append(p.ctrls, cr)
	}
	return p, nil
}

// detRowProblems returns what is wrong with one parsed table 1 line against
// the kitKills row it stands for and the page-wide count n. detNum already
// bounds every count, so only the counts that cannot be true are left.
func detRowProblems(r detRow, row kitKill, fs string, text string, n int) []string {
	var p []string
	if want := detShapes[row.dir]; want == "" || r.shape != want {
		p = append(p, fmt.Sprintf("%s/%s: shape %q, want detShapes's %q, which is never empty", r.test, r.bug, r.shape, want))
	}
	if !slices.Equal(r.rules, row.rules) {
		p = append(p, fmt.Sprintf("%s/%s: rule cell %q, want the row's rules %q", r.test, r.bug, r.rules, row.rules))
	}
	if r.fs != fs {
		p = append(p, fmt.Sprintf("%s/%s: disk model %q, want %q", r.test, r.bug, r.fs, fs))
	}
	if text == "" {
		p = append(p, fmt.Sprintf("%s/%s: no plain-words description in detBugText", r.test, r.bug))
	} else if r.bugText != text {
		p = append(p, fmt.Sprintf("%s/%s: description %q, want %q", r.test, r.bug, r.bugText, text))
	} else if len(strings.Fields(text)) > 12 {
		p = append(p, fmt.Sprintf("%s/%s: description is %d words, at most 12", r.test, r.bug, len(strings.Fields(text))))
	}
	if r.crash != n {
		p = append(p, fmt.Sprintf("%s/%s: the power was cut in %d of %d runs; every run of a row crashes", r.test, r.bug, r.crash, n))
	}
	if r.caught+r.other > n {
		p = append(p, fmt.Sprintf("%s/%s: %d caught and %d under another rule are more than %d runs", r.test, r.bug, r.caught, r.other, n))
	}
	if r.caught == 0 {
		p = append(p, fmt.Sprintf("%s/%s: caught in 0 of %d runs; a row the kit never catches is a finding, not a table line", r.test, r.bug, n))
	}
	if r.other > 0 {
		p = append(p, fmt.Sprintf("%s/%s: %d of %d runs failed under another rule; a row must fail on its own rule", r.test, r.bug, r.other, n))
	}
	return p
}

// detProblems returns everything wrong with the parsed page against
// kitKills, kitControlList and detBugText: a row of kitKills with no line,
// a line no row backs, a control missing from or invented in table 2, a
// rule, disk model or shape the row does not have, and any count that
// cannot be true.
func detProblems(p *detPage, n int) []string {
	var probs []string
	fs := func(row kitKill) string {
		if row.fs == "" {
			return "ext4"
		}
		return row.fs
	}
	// matched marks the page line a row or control stands for, so a line
	// invented in the page, and a second line for one row, both stay
	// unmatched and are named below.
	matched := make([]bool, len(p.rows))
	for _, row := range kitKills {
		key := row.test + "/" + row.bug
		idx := -1
		for i := range p.rows {
			if !matched[i] && p.rows[i].test == row.test && p.rows[i].bug == row.bug {
				idx = i
				break
			}
		}
		if idx < 0 {
			probs = append(probs, fmt.Sprintf("table 1 has no line for kitKills row %s", key))
			continue
		}
		matched[idx] = true
		probs = append(probs, detRowProblems(p.rows[idx], row, fs(row), detBugText[key], n)...)
	}
	for i, r := range p.rows {
		if !matched[i] {
			probs = append(probs, fmt.Sprintf("table 1 line %s/%s has no kitKills row", r.test, r.bug))
		}
	}
	matched2 := make([]bool, len(p.ctrls))
	for _, c := range kitControlList {
		idx := -1
		for i := range p.ctrls {
			if !matched2[i] && p.ctrls[i].test == c.test {
				idx = i
				break
			}
		}
		if idx < 0 {
			probs = append(probs, fmt.Sprintf("table 2 has no line for control %s", c.test))
			continue
		}
		matched2[idx] = true
		r := p.ctrls[idx]
		for _, v := range []struct {
			what string
			n    int
		}{{"failures under ext4", r.ext4Fail}, {"failures under posix", r.posixFail}} {
			if v.n > 0 {
				probs = append(probs, fmt.Sprintf("control %s: %d of %d runs %s; a correct store fails none", c.test, v.n, n, v.what))
			}
		}
		for _, v := range []struct {
			what string
			n    int
		}{{"with the power cut under ext4", r.ext4Crash}, {"with the power cut under posix", r.posixCrash}} {
			if v.n != n {
				probs = append(probs, fmt.Sprintf("control %s: %d of %d runs %s; every run of a control crashes", c.test, v.n, n, v.what))
			}
		}
	}
	for i, r := range p.ctrls {
		if !matched2[i] {
			probs = append(probs, fmt.Sprintf("table 2 line %s is not a control of kitControlList", r.test))
		}
	}
	return probs
}

// detCount says which count a failing seed belongs to, from the rules its
// trace named and the row's: caught when it named one or more of the row's
// and no other (one crash may break two rules of a row that lists two),
// another rule when it named any outside them, neither when it named none.
func detCount(named, rules []string) (caught, other bool) {
	for _, name := range named {
		if !slices.Contains(rules, name) {
			return false, true
		}
	}
	return len(named) > 0, false
}

// TestDetectionCount pins detCount: one rule of the row, two of them, one
// beside an outside rule, an outside rule alone, and none.
func TestDetectionCount(t *testing.T) {
	const a, b, c = crashtest.RuleAckedSurvives, crashtest.RuleNoResurrection, crashtest.RulePrefixConsistency
	for _, tt := range []struct {
		named         []string // the rules the failing seed's trace named
		caught, other bool     // the counts it belongs to
	}{
		{[]string{a}, true, false},
		{[]string{a, b}, true, false},
		{[]string{a, c}, false, true},
		{[]string{c}, false, true},
		{nil, false, false},
	} {
		if caught, other := detCount(tt.named, []string{a, b}); caught != tt.caught || other != tt.other {
			t.Errorf("rules %q: caught %v, other %v, want %v and %v", tt.named, caught, other, tt.caught, tt.other)
		}
	}
}

// detMeasureRow runs one kitKills row on detSeeds and returns its counts.
// Every failing seed lands in one count: caught when its trace named rules
// of the row alone, another rule when it named one outside them. A failing
// seed whose trace names no rule of the kit fails the measurement, and so
// does a seed with no verdict, such as a timeout: the page has no column for
// either.
func detMeasureRow(t *testing.T, wasm string, row kitKill, n int) detRow {
	t.Helper()
	env := map[string]string{
		"MANGOSIM_DEMO_BUG": row.bug,
		"MANGOSIM_SEEDS":    detSeeds,
		"MANGOSIM_J":        "12",
		"MANGOSIM_TIMEOUT":  "180s",
	}
	if row.fs != "" {
		env[execFSEnv] = row.fs
	}
	rc, out, rep := runExec(t, row.dir, wasm, env, "-test.run=^"+row.test+"$")
	tt := testByName(rep, row.test)
	if tt == nil {
		t.Fatalf("kill row %s bug %q: exit %d and no such test in the report\n%s", row.test, row.bug, rc, out)
	}
	if rc != 1 || len(tt.Seeds) != n {
		t.Fatalf("kill row %s bug %q: exit %d, %d seeds in the report, want exit 1 and %d\n%s", row.test, row.bug, rc, len(tt.Seeds), n, out)
	}
	r := detRow{
		shape:   detShapes[row.dir],
		test:    row.test,
		bugText: detBugText[row.test+"/"+row.bug],
		bug:     row.bug,
		fs:      row.fs,
		rules:   row.rules,
	}
	if r.fs == "" {
		r.fs = "ext4"
	}
	for i := range tt.Seeds {
		s := &tt.Seeds[i]
		if strings.Contains(s.FaultKinds, host.FCrashPoint) {
			r.crash++
		}
		switch s.Class {
		case clsPass:
			continue
		case clsFail, clsFaultFail:
		default:
			t.Fatalf("kill row %s bug %q: seed %d ended as %s (%s); the page has no column for it, so measure again", row.test, row.bug, s.Seed, s.Class, s.Reason)
		}
		if s.Trace == "" {
			t.Fatalf("kill row %s bug %q: seed %d failed (%s) and kept no trace", row.test, row.bug, s.Seed, s.Class)
		}
		tr, err := os.ReadFile(s.Trace)
		if err != nil {
			t.Fatalf("kill row %s bug %q: seed %d: its trace: %v", row.test, row.bug, s.Seed, err)
		}
		caught, other := detCount(kitRulesIn(string(tr)), row.rules)
		if !caught && !other {
			t.Fatalf("kill row %s bug %q: seed %d failed (%s) and its trace %s names no rule of the crash kit", row.test, row.bug, s.Seed, s.Class, s.Trace)
		}
		if caught {
			r.caught++
		} else {
			r.other++
		}
	}
	return r
}

// detMeasureCtrl runs one control on detSeeds under fs ("" is the ext4
// default) and returns its counts. A control seed that did not pass fails
// the test at once, with the seed's trace: the table never records one.
func detMeasureCtrl(t *testing.T, wasm string, c kitControl, fs string, n int) (crash, fails int) {
	t.Helper()
	env := map[string]string{
		"MANGOSIM_SEEDS":   detSeeds,
		"MANGOSIM_J":       "12",
		"MANGOSIM_TIMEOUT": "180s",
	}
	if fs != "" {
		env[execFSEnv] = fs
	}
	rc, out, rep := runExec(t, c.dir, wasm, env, "-test.run=^"+c.test+"$")
	tt := testByName(rep, c.test)
	if tt == nil {
		t.Fatalf("control %s (fs %q): exit %d and no such test in the report\n%s", c.test, fs, rc, out)
	}
	if len(tt.Seeds) != n {
		t.Fatalf("control %s (fs %q): exit %d, %d seeds in the report, want %d\n%s", c.test, fs, rc, len(tt.Seeds), n, out)
	}
	var bad []string
	for i := range tt.Seeds {
		s := &tt.Seeds[i]
		if strings.Contains(s.FaultKinds, host.FCrashPoint) {
			crash++
		}
		if s.Class == clsPass {
			continue
		}
		fails++
		bad = append(bad, fmt.Sprintf("seed %d: class %s (%s), trace %s", s.Seed, s.Class, s.Reason, s.Trace))
	}
	if fails > 0 {
		t.Fatalf("control %s (fs %q): %d of %d seeds did not pass; a correct store failing is a finding, not a table line:\n%s\nmangosim exec printed:\n%s", c.test, fs, fails, n, strings.Join(bad, "\n"), out)
	}
	if rc != 0 {
		t.Fatalf("control %s (fs %q): every seed passed and exit is %d\n%s", c.test, fs, rc, out)
	}
	return crash, fails
}

// detT1Lines renders table 1's lines: header, separator, one line per entry
// of got, in kitKills order.
func detT1Lines(got []detRow, n int) []string {
	lines := []string{
		fmt.Sprintf("| shape | test | the bug | `MANGOSIM_DEMO_BUG` | disk | rule | power cut of %d | caught of %d | another rule of %d |", n, n, n),
		"|---|---|---|---|---|---|---|---|---|",
	}
	for _, r := range got {
		rule := ""
		for i, name := range r.rules {
			if i > 0 {
				rule += " "
			}
			rule += "`" + name + "`"
		}
		lines = append(lines, fmt.Sprintf("| %s | %s | %s | `%s` | %s | %s | %d | %d | %d |",
			r.shape, r.test, r.bugText, r.bug, r.fs, rule, r.crash, r.caught, r.other))
	}
	return lines
}

// detT2Lines renders table 2's lines: header, separator, one line per
// entry of ctrls.
func detT2Lines(ctrls []detCtrl, n int) []string {
	lines := []string{
		fmt.Sprintf("| test | power cut ext4 of %d | failures ext4 of %d | power cut posix of %d | failures posix of %d |", n, n, n, n),
		"|---|---|---|---|---|",
	}
	for _, c := range ctrls {
		lines = append(lines, fmt.Sprintf("| %s | %d | %d | %d | %d |", c.test, c.ext4Crash, c.ext4Fail, c.posixCrash, c.posixFail))
	}
	return lines
}

// detSplice replaces the lines between begin and end with body and returns
// the page's new lines. Text outside the markers is kept byte for byte.
func detSplice(lines []string, begin, end string, body []string) ([]string, error) {
	b, e, err := detMarkers(lines, begin, end)
	if err != nil {
		return nil, err
	}
	out := append(slices.Clone(lines[:b+1]), body...)
	return append(out, lines[e:]...), nil
}

// detWrite rewrites the page's two tables in place, leaving the text around
// the markers alone.
func detWrite(path string, t1, t2 []string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(b), "\n")
	if lines, err = detSplice(lines, detT1Begin, detT1End, t1); err != nil {
		return err
	}
	if lines, err = detSplice(lines, detT2Begin, detT2End, t2); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644)
}

// detCompare fails on any measured count that differs from the page, naming
// the row, the page's number and the measured one.
func detCompare(t *testing.T, p *detPage, got []detRow, ctrls []detCtrl) {
	t.Helper()
	var diffs []string
	for _, r := range got {
		i := slices.IndexFunc(p.rows, func(x detRow) bool { return x.test == r.test && x.bug == r.bug })
		if i < 0 {
			diffs = append(diffs, fmt.Sprintf("row %s/%s: the page has no line for it", r.test, r.bug))
			continue
		}
		page := p.rows[i]
		for _, c := range []struct {
			what  string
			pageN int
			gotN  int
		}{{"power cut", page.crash, r.crash}, {"caught", page.caught, r.caught}, {"another rule", page.other, r.other}} {
			if c.pageN != c.gotN {
				diffs = append(diffs, fmt.Sprintf("row %s/%s, %s: page says %d, measured %d", r.test, r.bug, c.what, c.pageN, c.gotN))
			}
		}
	}
	for _, c := range ctrls {
		i := slices.IndexFunc(p.ctrls, func(x detCtrl) bool { return x.test == c.test })
		if i < 0 {
			diffs = append(diffs, fmt.Sprintf("control %s: the page has no line for it", c.test))
			continue
		}
		page := p.ctrls[i]
		for _, v := range []struct {
			what  string
			pageN int
			gotN  int
		}{{"power cut ext4", page.ext4Crash, c.ext4Crash}, {"failures ext4", page.ext4Fail, c.ext4Fail},
			{"power cut posix", page.posixCrash, c.posixCrash}, {"failures posix", page.posixFail, c.posixFail}} {
			if v.pageN != v.gotN {
				diffs = append(diffs, fmt.Sprintf("control %s, %s: page says %d, measured %d", c.test, v.what, v.pageN, v.gotN))
			}
		}
	}
	if len(diffs) > 0 {
		t.Fatalf("docs/detection.md differs from the measured runs:\n%s", strings.Join(diffs, "\n"))
	}
}

// TestDetectionTable is the one source of docs/detection.md's numbers: by
// default it parses the page against kitKills, kitControlList and detBugText
// and runs nothing heavy; DETECTION_TABLE=check re-measures every row and
// control on detSeeds and fails on any count that differs; write does the
// same and rewrites the two tables between their markers. Every count is
// read from the run's report: the power was cut in the seeds whose
// fault_kinds holds the crash-point fault, and detCount says what a
// failing seed counts as.
func TestDetectionTable(t *testing.T) {
	n := kitSeeds(t, detSeeds)
	page := filepath.Join(testWd, detPageRel)
	p, err := detParsePage(page, n)
	if err != nil {
		t.Fatalf("parsing %s: %v", page, err)
	}
	switch mode := os.Getenv(detModeEnv); mode {
	case "":
		if probs := detProblems(p, n); len(probs) > 0 {
			t.Fatalf("docs/detection.md does not match the kit's rows and controls:\n%s", strings.Join(probs, "\n"))
		}
		return
	case "check", "write":
		wasm := map[string]string{}
		for _, row := range kitKills {
			if wasm[row.dir] == "" {
				wasm[row.dir] = buildTestWasm(t, row.dir)
			}
		}
		got := make([]detRow, len(kitKills))
		for i, row := range kitKills {
			got[i] = detMeasureRow(t, wasm[row.dir], row, n)
		}
		ctrls := make([]detCtrl, len(kitControlList))
		for i, c := range kitControlList {
			ctrls[i].test = c.test
			ctrls[i].ext4Crash, ctrls[i].ext4Fail = detMeasureCtrl(t, wasm[c.dir], c, "", n)
			ctrls[i].posixCrash, ctrls[i].posixFail = detMeasureCtrl(t, wasm[c.dir], c, "posix", n)
		}
		if mode == "check" {
			detCompare(t, p, got, ctrls)
			return
		}
		if err := detWrite(page, detT1Lines(got, n), detT2Lines(ctrls, n)); err != nil {
			t.Fatalf("rewriting %s: %v", page, err)
		}
		p, err := detParsePage(page, n)
		if err != nil {
			t.Fatalf("the rewritten %s does not parse: %v", page, err)
		}
		if probs := detProblems(p, n); len(probs) > 0 {
			t.Fatalf("the rewritten docs/detection.md does not match the kit's rows and controls:\n%s", strings.Join(probs, "\n"))
		}
	default:
		t.Fatalf("%s=%q: unknown mode; want unset, check or write", detModeEnv, mode)
	}
}
