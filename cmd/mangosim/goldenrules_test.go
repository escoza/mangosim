package main

import (
	"fmt"
	"strings"
	"testing"
)

// hex64 is one sha256 value as the exec goldens hold it before the
// exec-mount-sha rule masks it.
const hex64 = "3ededa01460ff7471b08de6193b07d343a2e76b020f0c5b21a19a5f4e63a8b91"

// goldenRuleCase is one case of TestGoldenRules. It names one goldenRules row
// by its name, a golden-file key and a text; want is what that one row makes
// of the text: re.ReplaceAllString(in, repl) when the key has the row's keys
// prefix, as goldenNormaliser applies the table, and in itself otherwise. A
// case pins one hole in the net on its own, whether or not a golden holds a
// line of that shape (none has the bench header away from the start of its
// line, for example). When a row changes what it masks, its cases change with
// it, in the same commit.
type goldenRuleCase struct {
	rule string // the name of a goldenRules row
	key  string // a golden-file key, as goldenNormaliser gets it (for example "bench/kv")
	in   string // a line or a short text of an output, before the rule
	want string // in after that one rule; in itself when the row must leave it alone
	name string // what the case pins; with rule, the subtest's name
}

// goldenRuleCases are the cases of TestGoldenRules. For a row with a keys
// prefix they include one under the key that is the prefix without its last
// character ("bench" for "bench/"): the nearest key the prefix leaves alone,
// and the only one that tells the prefix from a copy one character shorter.
var goldenRuleCases = []goldenRuleCase{
	// wall-ns: the number report.json records, in either spacing of a JSON encoder.
	{"wall-ns", "exec/report.json", `          "wall_ns": 123456789,`, `          "wall_ns": 0,`, "indented report.json"},
	{"wall-ns", "exec/report.json", `{"wall_ns":7,"bad":1}`, `{"wall_ns":0,"bad":1}`, "compact JSON"},
	{"wall-ns", "exec/report.json", `{"wall_ns": "7"}`, `{"wall_ns": "7"}`, "a quoted value is not a number"},
	{"wall-ns", "exec/report.json", `wall_ns=7`, `wall_ns=7`, "no quotes and colon"},

	// wall: sweep, replay and the legacy path print wall= and compile=; virt= is theirs to keep.
	{"wall", "sweep/stdout", `shard s1 runs=4 bad=1 wall=1.234s seeds/s=12.50 (j=2)`, `shard s1 runs=4 bad=1 wall=WALL seeds/s=12.50 (j=2)`, "a sweep line"},
	{"wall", "replay/raft-stdout", `seed=3 lines=10 virt=2s wall=1.5s compile=2m3s diverged=true`, `seed=3 lines=10 virt=2s wall=WALL compile=WALL diverged=true`, "wall and compile to their last unit; virt stays"},
	{"wall", "main/legacy-run", `wall=0s compile=559µs`, `wall=WALL compile=WALL`, "0s and microseconds"},
	// goDuration matches nothing after the last unit, so a stray letter stays visible.
	{"wall", "sweep/stdout", `wall=1.5sx`, `wall=WALLx`, "a stray letter after the unit"},
	{"wall", "sweep/stdout", `wall=1.5sec`, `wall=WALLec`, "a longer unit is cut at its s"},
	{"wall", "sweep/stdout", `wall=1500`, `wall=1500`, "no unit"},
	{"wall", "sweep/stdout", `firewall=1.5s`, `firewall=1.5s`, "a word character before wall is no boundary"},
	{"wall", "sweep/stdout", `walls=1.5s`, `walls=1.5s`, "the = does not follow at once"},
	{"wall", "sweep/stdout", `x/wall=1.5s`, `x/wall=WALL`, "a non-word character before wall is a boundary"},

	// rate: every seeds/s is printed %.2f, so its decimals are part of its shape.
	{"rate", "main/legacy-sweep", `sweep seeds=1..2 fixed=false faults=false diverged=2 [1 2] wall=1.5s seeds/s=12.50 (j=2)`, `sweep seeds=1..2 fixed=false faults=false diverged=2 [1 2] wall=1.5s seeds/s=RATE (j=2)`, "the legacy sweep line; wall= is another row's"},
	{"rate", "sweep/stdout", `seeds/s=12`, `seeds/s=12`, "no decimal part"},
	{"rate", "bench/kv", `seeds/s/core=12.50`, `seeds/s/core=12.50`, "another column: the = does not follow at once"},
	{"rate", "bench/kv", `kvseeds/s=12.50`, `kvseeds/s=12.50`, "a word character before seeds is no boundary"},

	// ncpu: -h text, where flag prints a flag's usage on the line after its own.
	{"ncpu", "help/sweep", "  -j int\n    \tparallel runs (default 8)", "  -j int\n    \tparallel runs (default NCPU)", "sweep's -h text"},
	{"ncpu", "help/bench", "Usage of mangosim bench:\n  -j int\n    \tworkers for the parallel rows (default 16)\n  -gogc string\n    \tguest GOGC: 100, 400, 800, off", "Usage of mangosim bench:\n  -j int\n    \tworkers for the parallel rows (default NCPU)\n  -gogc string\n    \tguest GOGC: 100, 400, 800, off", "not the first line; the next flag's default stays"},
	{"ncpu", "help/guide", "  -batch int\n    \truns per batch (part of the search: the log does not depend on -j) (default 24)", "  -batch int\n    \truns per batch (part of the search: the log does not depend on -j) (default 24)", "a usage line that only mentions -j"},
	{"ncpu", "help/sweep", "see  -j int\n    \tparallel runs (default 8)", "see  -j int\n    \tparallel runs (default 8)", "not at line start"},
	{"ncpu", "help/sweep", "  -j int\n    \tworkers, or 0 for the host's (default auto)", "  -j int\n    \tworkers, or 0 for the host's (default auto)", "a default that is not a number"},
	{"ncpu", "main/help-all", "  -j int\n    \tparallel runs in a sweep (default 1)", "  -j int\n    \tparallel runs in a sweep (default 1)", "a -j int line outside help/ keeps its constant default"},
	{"ncpu", "help", "  -j int\n    \tparallel runs (default 8)", "  -j int\n    \tparallel runs (default 8)", "key is help without the slash: outside the prefix"},
	{"ncpu", "help/", "  -j int\n    \tparallel runs (default 8)", "  -j int\n    \tparallel runs (default NCPU)", "key is the prefix itself"},

	// bench-host: the bench output's one header line, which starts with "mangosim bench: go<version> ".
	{"bench-host", "bench/kv", `mangosim bench: go1.27.3 linux/amd64, 8 cpus, load 1.23, gogc="" mem=0MiB fastpath=false`, `mangosim bench: go1.27.3 OS/ARCH, NCPU cpus, load LOAD, gogc="" mem=0MiB fastpath=false`, "the header"},
	{"bench-host", "bench/kv", "exit 0\n\nstdout\nmangosim bench: go1.27.3 darwin/arm64, 12 cpus, load 2.5, gogc=\"\"", "exit 0\n\nstdout\nmangosim bench: go1.27.3 OS/ARCH, NCPU cpus, load LOAD, gogc=\"\"", "the fourth line, as in the golden: any line's start"},
	{"bench-host", "bench/kv", `note: mangosim bench: go1.0 a/b, 1 cpus, load 1, rest`, `note: mangosim bench: go1.0 a/b, 1 cpus, load 1, rest`, "not at line start"},
	{"bench-host", "bench/kv", `mangosim bench: go1.27.3 linux/arm64, 8 cpus, `, `mangosim bench: go1.27.3 linux/arm64, 8 cpus, `, "no load part"},
	{"bench-host", "bench/kv", `mangosim bench: go1.27.3 linux/arm64, 8 cpus, load 1.23`, `mangosim bench: go1.27.3 linux/arm64, 8 cpus, load 1.23`, "no comma after the load"},
	{"bench-host", "bench/kv", `mangosim sweep: go1.27.3 linux/arm64, 8 cpus, load 1.23, `, `mangosim sweep: go1.27.3 linux/arm64, 8 cpus, load 1.23, `, "another command's header"},
	{"bench-host", "help/bench", `mangosim bench: go1.27.3 linux/amd64, 8 cpus, load 1.23, gogc=""`, `mangosim bench: go1.27.3 linux/amd64, 8 cpus, load 1.23, gogc=""`, "outside bench"},
	{"bench-host", "bench", `mangosim bench: go1.27.3 linux/amd64, 8 cpus, load 1.23, gogc=""`, `mangosim bench: go1.27.3 linux/amd64, 8 cpus, load 1.23, gogc=""`, "key is bench without the slash: outside the prefix"},
	{"bench-host", "bench/", `mangosim bench: go1.27.3 linux/amd64, 8 cpus, load 1.23, gogc=""`, `mangosim bench: go1.27.3 OS/ARCH, NCPU cpus, load LOAD, gogc=""`, "key is the prefix itself"},

	// bench-load: a row's load averages, before and after: three decimals with slashes.
	{"bench-load", "bench/kv", `kv (3 nodes, net/http, 10s virtual)  1  1  0  1.5s  12.5  13.0  8  0.50/0.25/0.10 -> 0.40/0.20/0.10`, `kv (3 nodes, net/http, 10s virtual)  1  1  0  1.5s  12.5  13.0  8  LOAD -> LOAD`, "both load columns"},
	{"bench-load", "bench/kv", `load 0.50/0.25`, `load 0.50/0.25`, "two parts, not three"},
	{"bench-load", "bench/kv", `load 1/5/15`, `load 1/5/15`, "integer parts"},
	{"bench-load", "bench/kv", `load 12.34/10.00/18.00`, `load LOAD`, "two digits before the dot in all three parts, a loaded host"},
	{"bench-load", "help/bench", `load 0.50/0.25/0.10`, `load 0.50/0.25/0.10`, "outside bench"},
	{"bench-load", "bench", `load 0.50/0.25/0.10`, `load 0.50/0.25/0.10`, "key is bench without the slash: outside the prefix"},

	// bench-wall: a duration with two or more spaces on each side, a column of the table.
	{"bench-wall", "bench/kv", `kv (3 nodes, net/http, 10s virtual)  1  1  0  1.5s  12.5  13.0  8  0.50/0.25/0.10 -> 0.40/0.20/0.10`, `kv (3 nodes, net/http, 10s virtual)  1  1  0  WALL  12.5  13.0  8  0.50/0.25/0.10 -> 0.40/0.20/0.10`, "the row's wall column; the scenario's 10s and the number columns stay"},
	{"bench-wall", "bench/kv", `x   1.5s   y`, `x   WALL   y`, "three spaces on each side: over the bound"},
	{"bench-wall", "bench/kv", `x 1.5s  y`, `x 1.5s  y`, "one space before"},
	{"bench-wall", "bench/kv", `x  1.5s y`, `x  1.5s y`, "one space after"},
	{"bench-wall", "bench/kv", `x  12.75s  y`, `x  WALL  y`, "two digits before the dot in the duration and two after"},
	// current behaviour; see Follow-ups: a match takes the spaces the next column needs.
	{"bench-wall", "bench/kv", `a  1.5s  2.5s  x`, `a  WALL  2.5s  x`, "two duration columns: the second stays"},
	{"bench-wall", "help/bench", `x  1.5s  y`, `x  1.5s  y`, "outside bench"},
	{"bench-wall", "bench", `x  1.5s  y`, `x  1.5s  y`, "key is bench without the slash: outside the prefix"},

	// bench-rate: a decimal with two or more spaces before it, a column of the table.
	{"bench-rate", "bench/kv", `kv (3 nodes, net/http, 10s virtual)  1  1  0  WALL  12.5  13.0  8  LOAD -> LOAD`, `kv (3 nodes, net/http, 10s virtual)  1  1  0  WALL  RATE  RATE  8  LOAD -> LOAD`, "both seeds/s columns, as the rows before it leave the line"},
	{"bench-rate", "bench/kv", `x  12  y`, `x  12  y`, "an integer column"},
	{"bench-rate", "bench/kv", `x 12.5`, `x 12.5`, "one space: under the bound"},
	{"bench-rate", "bench/kv", `x  12.5`, `x  RATE`, "two spaces: at the bound"},
	{"bench-rate", "bench/kv", `x   12.5`, `x   RATE`, "three spaces"},
	{"bench-rate", "bench/kv", `x  12.50  y`, `x  RATE  y`, "two digits after the dot"},
	// current behaviour; see Follow-ups: the row has no unit guard; bench-wall runs first.
	{"bench-rate", "bench/kv", `x  1.5s  y`, `x  RATEs  y`, "a duration, left for it only if bench-wall had not run first"},
	{"bench-rate", "sweep/stdout", `x  12.5  y`, `x  12.5  y`, "outside bench"},
	{"bench-rate", "bench", `x  12.5`, `x  12.5`, "key is bench without the slash: outside the prefix"},

	// bench-verdict: a measured target's line ends with its rate, two spaces and MET or NOT MET.
	{"bench-verdict", "bench/kv", `floor        kv >=15 seeds/s/core at j=1: 12.5  MET`, `floor        kv >=15 seeds/s/core at j=1: RATE  VERDICT`, "a met target"},
	{"bench-verdict", "bench/kv", `stretch goal net-bound slowdown <=3x: 2.5x  NOT MET`, `stretch goal net-bound slowdown <=3x: RATE  VERDICT`, "a ratio's x and NOT MET"},
	{"bench-verdict", "bench/kv", `floor        raft >=1 seeds/s/core at j=1: 3  MET`, `floor        raft >=1 seeds/s/core at j=1: RATE  VERDICT`, "an integer, no x"},
	{"bench-verdict", "bench/kv", "floor        kv >=15 seeds/s/core at j=1: 12.5  MET\nstretch goal kv >=25 seeds/s/core at j=1: 0.5  NOT MET\ntail", "floor        kv >=15 seeds/s/core at j=1: RATE  VERDICT\nstretch goal kv >=25 seeds/s/core at j=1: RATE  VERDICT\ntail", "every verdict line, not the first only"},
	{"bench-verdict", "bench/kv", `floor        raft >=0.5 seeds/s/core at j=1: not measured  NOT MEASURED`, `floor        raft >=0.5 seeds/s/core at j=1: not measured  NOT MEASURED`, "an unmeasured target"},
	{"bench-verdict", "bench/kv", `S1: 12.5 MET`, `S1: 12.5 MET`, "one space before MET"},
	{"bench-verdict", "bench/kv", `S1: 12.5x  MET (slow)`, `S1: 12.5x  MET (slow)`, "text after MET: not at line end"},
	{"bench-verdict", "bench/kv", `S1: 12.50  MET`, `S1: RATE  VERDICT`, "two digits after the dot in the rate"},
	{"bench-verdict", "sweep/stdout", `S1: 12.5x  MET`, `S1: 12.5x  MET`, "outside bench"},
	{"bench-verdict", "bench", `S1: 12.5x  MET`, `S1: 12.5x  MET`, "key is bench without the slash: outside the prefix"},

	// bench-columns: any run of two or more spaces, applied last, becomes two.
	{"bench-columns", "bench/kv", "scenario  j  seeds\nkv (3 nodes, net/http, 10s virtual)   1    0     1.5s      12.5", "scenario  j  seeds\nkv (3 nodes, net/http, 10s virtual)  1  0  1.5s  12.5", "padding collapses; the header line is already there"},
	{"bench-columns", "bench/kv", `a b`, `a b`, "one space"},
	{"bench-columns", "bench/kv", `a  b`, `a  b`, "two spaces: at the bound, the same text either way"},
	{"bench-columns", "bench/kv", `a   b`, `a  b`, "three spaces"},
	{"bench-columns", "bench/kv", "a\t\tb", "a\t\tb", "tabs are not padding"},
	{"bench-columns", "help/bench", `a    b`, `a    b`, "outside bench"},
	{"bench-columns", "bench", `a   b`, `a   b`, "key is bench without the slash: outside the prefix"},

	// exec-mount-sha: the mount hash of a -trimpath run (exec/trace-header's
	// JSON field, exec/report.json's and view/report's plain field).
	{"exec-mount-sha", "exec/trace-header", `"mount_sha256":"` + hex64 + `"`, `"mount_sha256":"$MOUNTSHA"`, "the trace header's field"},
	{"exec-mount-sha", "exec/report.json", `"mount_sha256": "` + hex64 + `"`, `"mount_sha256": "$MOUNTSHA"`, "report.json's field, with the space"},
	{"exec-mount-sha", "exec/report.json", `"mount_sha256": "$MOUNTSHA"`, `"mount_sha256": "$MOUNTSHA"`, "the masked form is left alone"},
	{"exec-mount-sha", "exec/report.json", `"guest_sha256": "` + hex64 + `"`, `"guest_sha256": "` + hex64 + `"`, "another hash field keeps its value"},
	{"exec-mount-sha", "exec", `"mount_sha256": "` + hex64 + `"`, `"mount_sha256": "` + hex64 + `"`, "key is exec without the slash: outside the prefix"},
}

// TestGoldenRules checks each row of goldenRules against goldenRuleCases on
// its own: what it masks, a near miss it leaves alone and, for a row with a
// keys prefix, the same text under a key outside the prefix. The cases are
// also a guard on the table (goldenRuleCoverage): a row without a case fails
// the test by name, so a new row brings its cases, and a case whose row is
// gone fails with it. The guard reads the table, not the subtests that ran,
// so -run may select one row's subtests to debug it.
func TestGoldenRules(t *testing.T) {
	byName := make(map[string]goldenRule, len(goldenRules))
	for _, r := range goldenRules {
		byName[r.name] = r
	}
	for _, c := range goldenRuleCases {
		t.Run(c.rule+"/"+c.name, func(t *testing.T) {
			r, ok := byName[c.rule]
			if !ok {
				t.Fatalf("case names rule %q, which is not in goldenRules: a row was renamed or deleted", c.rule)
			}
			got := c.in
			if strings.HasPrefix(c.key, r.keys) {
				got = r.re.ReplaceAllString(c.in, r.repl)
			}
			if got != c.want {
				t.Errorf("key %q\n got: %q\nwant: %q", c.key, got, c.want)
			}
		})
	}
	for _, lack := range goldenRuleCoverage(goldenRules, goldenRuleCases) {
		t.Error(lack)
	}
	t.Logf("%d cases over %d rows", len(goldenRuleCases), len(goldenRules))
}

// shown is what the cases of one row claim for it, read off the table as
// written: a case that fails is reported by its own subtest.
type shown struct {
	masked bool // an in-scope case whose want differs from its in; false = none, no case shows the row masking anything
	kept   bool // an in-scope near miss, a case whose want is its in; false = none
	short  bool // a case keyed by the keys prefix without its last character; false = none (never set for a row without a keys prefix, which is not asked for one)
}

// goldenRuleShortKey returns keys without its last character (keys are ASCII
// paths): the key at the prefix's boundary, which a keys prefix one character
// shorter would take and keys itself leaves. "" for "", which takes every key.
func goldenRuleShortKey(keys string) string {
	if keys == "" {
		return ""
	}
	return keys[:len(keys)-1]
}

// goldenRuleCoverage lists what cases lacks for rows, one line per lack, in
// the rows' order: a row with no case, with no case it masks, with no near
// miss and, for a keys prefix, with no case under the key one character short
// of it. That key is the one a case under an unrelated key cannot stand in
// for: only it fails when the prefix is cut to that length, and so a prefix
// of any shorter length. The function reads the table as written and nothing
// about the subtests that ran, so a -run that selects one row's subtests
// reports nothing about the others.
func goldenRuleCoverage(rows []goldenRule, cases []goldenRuleCase) []string {
	var lack []string
	for _, r := range rows {
		var s shown
		n := 0
		for _, c := range cases {
			if c.rule != r.name {
				continue
			}
			n++
			if !strings.HasPrefix(c.key, r.keys) {
				s.short = s.short || c.key == goldenRuleShortKey(r.keys)
				continue
			}
			s.masked = s.masked || c.want != c.in
			s.kept = s.kept || c.want == c.in
		}
		if n == 0 {
			hint := ""
			if r.keys != "" {
				hint = fmt.Sprintf(" and one with the key %q, the keys prefix without its last character", goldenRuleShortKey(r.keys))
			}
			lack = append(lack, fmt.Sprintf("goldenRules row %q has no case in goldenRuleCases: bring one it masks, one near miss it leaves alone%s", r.name, hint))
			continue
		}
		if !s.masked {
			lack = append(lack, fmt.Sprintf("goldenRules row %q: no case shows it masking anything", r.name))
		}
		if !s.kept {
			lack = append(lack, fmt.Sprintf("goldenRules row %q: no near miss, an in-scope text the row leaves alone", r.name))
		}
		if r.keys != "" && !s.short {
			lack = append(lack, fmt.Sprintf("goldenRules row %q (keys %q): no case with the key %q, the prefix without its last character, which a prefix one character shorter would take", r.name, r.keys, goldenRuleShortKey(r.keys)))
		}
	}
	return lack
}

// guardCases returns for rule a case per letter of kinds: M one the row
// masks (want is not in) and K a near miss, both under an in-scope key; and,
// for a row with the keys prefix "bench/", keys around its boundary: S the
// prefix without its last character, N one shorter, X one longer, F another
// prefix of the same length, P the prefix itself (in scope).
func guardCases(rule, kinds string) []goldenRuleCase {
	var cs []goldenRuleCase
	for _, k := range kinds {
		c := goldenRuleCase{rule: rule, key: "bench/kv", in: "in", want: "in"}
		switch k {
		case 'M':
			c.want = "MASKED"
		case 'K': // in and want stay "in"
		case 'S':
			c.key = "bench"
		case 'N':
			c.key = "benc"
		case 'X':
			c.key = "benchx"
		case 'F':
			c.key = "help/"
		case 'P':
			c.key, c.want = "bench/", "MASKED"
		}
		cs = append(cs, c)
	}
	return cs
}

// TestGoldenRulesGuard runs goldenRuleCoverage on two small rows with cases
// from guardCases: each lack on its own and with the others, both rows
// independent of each other, and the keys at the "bench/" boundary told
// apart. wide takes every key and is not asked for a boundary case; scoped
// takes the keys with the prefix "bench/".
func TestGoldenRulesGuard(t *testing.T) {
	rows := []goldenRule{{name: "wide"}, {name: "scoped", keys: "bench/"}}
	const (
		noCase  = ` has no case in goldenRuleCases`
		noMask  = `: no case shows it masking anything`
		noKept  = `: no near miss`
		noShort = ` (keys "bench/"): no case with the key "bench", the prefix without its last character`
	)
	for _, tc := range []struct {
		name   string // the subtest's name
		wide   string // the kinds of wide's cases
		scoped string // the kinds of scoped's cases
		want   string // a piece of each lack's line, in order, "|" between two; "" for no lack
	}{
		// scoped: every combination of the three kinds, wide complete.
		{"scoped without a case", "MK", "", `row "scoped"` + noCase},
		{"scoped with only what it masks", "MK", "M", `row "scoped"` + noKept + "|" + `row "scoped"` + noShort},
		{"scoped with only a near miss", "MK", "K", `row "scoped"` + noMask + "|" + `row "scoped"` + noShort},
		{"scoped with only the boundary key", "MK", "S", `row "scoped"` + noMask + "|" + `row "scoped"` + noKept},
		{"scoped with what it masks and a near miss", "MK", "MK", `row "scoped"` + noShort},
		{"scoped with a near miss and what it masks", "MK", "KM", `row "scoped"` + noShort},
		{"scoped with what it masks and the boundary key", "MK", "MS", `row "scoped"` + noKept},
		{"scoped with a near miss and the boundary key", "MK", "KS", `row "scoped"` + noMask},
		{"scoped with all three", "MK", "MKS", ""},
		{"scoped with all three and later keys", "MK", "MKSN", ""},
		// wide: every combination of its two kinds, scoped complete.
		{"wide without a case", "", "MKS", `row "wide"` + noCase},
		{"wide with only what it masks", "M", "MKS", `row "wide"` + noKept},
		{"wide with only a near miss", "K", "MKS", `row "wide"` + noMask},
		{"wide with both", "KM", "MKS", ""},
		// both rows.
		{"neither row with a case", "", "", `row "wide"` + noCase + "|" + `row "scoped"` + noCase},
		// scoped: keys at the boundary of "bench/", each in place of S.
		{"a key one character shorter than the boundary", "MK", "MKN", `row "scoped"` + noShort},
		{"another prefix of the boundary key's length", "MK", "MKF", `row "scoped"` + noShort},
		{"the prefix itself", "MK", "MKP", `row "scoped"` + noShort},
		{"a key one character longer than the boundary", "MK", "MKX", `row "scoped"` + noShort},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cs []goldenRuleCase
			cs = append(cs, guardCases("wide", tc.wide)...)
			cs = append(cs, guardCases("scoped", tc.scoped)...)
			var want []string
			if tc.want != "" {
				want = strings.Split(tc.want, "|")
			}
			got := goldenRuleCoverage(rows, cs)
			if len(got) != len(want) {
				t.Fatalf("%d lacks, want %d:\n%s", len(got), len(want), strings.Join(got, "\n"))
			}
			for i := range want {
				if !strings.Contains(got[i], want[i]) {
					t.Errorf("lack %d:\n got: %q\nwant it to hold: %q", i, got[i], want[i])
				}
			}
		})
	}
}
