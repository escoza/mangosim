package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"

	"go.escoza.com/mangosim/nightly"
	"go.escoza.com/mangosim/targets"
)

// What nightlyTarget does with a config's target field that Lookup does not
// know: the two outcomes of a nearRow.
const (
	nearFallback = "fallback" // the default target, no error: the field names the system under test
	nearRefused  = "refused"  // the near-miss error naming the field and the registry name it is near
)

// nearRow is one target field: name; near, the registry name it is nearest
// to ("" when it is far from every one: only its distance is checked); dist,
// the edit distance between the two, ignoring case; want, nearFallback or
// nearRefused; edits, how name differs from near, which is what sets dist.
type nearRow struct {
	name, near string
	dist       int
	want       string
	edits      string
}

// handRows are the checked target fields, for the registry as it is
// (badger, memberlist, nsq, pebble, raft, rosedb; no row is near a family name). Each distance is fixed by its edits: two
// words of equal length that differ at k positions are k edits apart (one
// edit changes one position, or the length), and a length difference of k
// needs k edits. So the rows one under the limit (1), at it (2) and one over
// it (3) are exactly that far. A row that names a registry name goes when
// that name does; the limit does not move with it.
func handRows() []nearRow {
	return []nearRow{
		// pebble: one wrong, missing and extra character; two; then one over
		{"pebbie", "pebble", 1, nearRefused, "l replaced by i"},
		{"peble", "pebble", 1, nearRefused, "one b deleted"},
		{"pebbles", "pebble", 1, nearRefused, "s added"},
		{"pebbel", "pebble", 2, nearRefused, "the last two letters swapped (two replacements)"},
		{"pobbli", "pebble", 2, nearRefused, "each e replaced (by o and i)"},
		{"pebb", "pebble", 2, nearRefused, "le deleted"},
		{"pebbl", "pebble", 1, nearRefused, "the last e deleted"},
		{"peb", "", 3, nearFallback, "ble deleted: 3 from pebble, 3 from nsq"},
		{"pe", "", 3, nearFallback, "bble deleted: 3 from nsq, 4 from pebble"},
		{"pebble.yaml", "", 5, nearFallback, "a file name where a target goes (.yaml added to pebble)"},
		{"pebble raft", "", 5, nearFallback, "two names (\" raft\" added to pebble)"},
		{" pebble", "pebble", 1, nearRefused, "a leading space"},
		{"pebbLe", "pebble", 0, nearRefused, "one capital letter"},
		// raft, the default target: its own misspellings are refused too
		{"raaft", "raft", 1, nearRefused, "a typed twice"},
		{"raf", "raft", 1, nearRefused, "t deleted"},
		{"rart", "raft", 1, nearRefused, "f replaced by r"},
		{"raft-", "raft", 1, nearRefused, "a trailing hyphen"},
		{"arft", "raft", 2, nearRefused, "the first two letters swapped (two replacements)"},
		{"rbgt", "raft", 2, nearRefused, "a replaced by b, f by g"},
		{"ra", "raft", 2, nearRefused, "ft deleted"},
		{"räft", "raft", 1, nearRefused, "f replaced by ä (one rune)"},
		{"hashicorp-raft", "raft", 10, nearFallback, "continuous/hashicorp-raft.yaml's target (hashicorp- deleted)"},
		{"raft-mian", "", 5, nearFallback, "a misspelt config name (-mian added to raft): still a config name"},
		// memberlist
		{"memberlst", "memberlist", 1, nearRefused, "i deleted"},
		{"memberslist", "memberlist", 1, nearRefused, "s typed twice"},
		{"memberlisr", "memberlist", 1, nearRefused, "t replaced by r"},
		{"membrlst", "memberlist", 2, nearRefused, "e and i deleted"},
		{"momborlist", "memberlist", 2, nearRefused, "each e replaced by o"},
		// nsq
		{"ns", "nsq", 1, nearRefused, "q deleted"},
		{"nsql", "nsq", 1, nearRefused, "l added"},
		{"nbq", "nsq", 1, nearRefused, "s replaced by b"},
		{"sql", "nsq", 2, nearRefused, "q and s swapped (two replacements)"},
		{"n", "nsq", 2, nearRefused, "sq deleted"},
		// a tie: nsq and raft are both 2 edits away, and the error names the first in registry order
		{"nsft", "nsq", 2, nearRefused, "q replaced by f, t added: as near to raft (r and a replaced)"},
		// fields that fall back
		{"demo", "", 4, nearFallback, "the test configs' target (4 from nsq and from raft)"},
		{"", "", 3, nearFallback, "the empty field (3 from nsq; a config file cannot hold it: nightly.Parse refuses it first)"},
	}
}

// titleName upper-cases the first rune of name and leaves the rest
// ("pebble" becomes "Pebble").
func titleName(name string) string {
	r := []rune(name)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// nightlyTarget: every registry name is what it was before the rule (the
// default target for raft, the known-target refusal naming it for the
// others), and any other case of a registry name is a near miss, refused.
// Then, for every registry name, one character added is one edit from it,
// two the limit, three one over: refused, refused, fallback.
func TestNightlyTargetNearMiss(t *testing.T) {
	for _, n := range targets.Names() {
		rt, err := nightlyTarget(n)
		if n == defaultTargetName {
			if err != nil || rt.Name != defaultTargetName {
				t.Errorf("nightlyTarget(%q) = %+v, %v; want the default target, no error", n, rt, err)
			}
			continue
		}
		if msg := errString(err); rt.Name != "" || !strings.Contains(msg, fmt.Sprintf("the config's target %q is known but has no mangosim nightly yet", n)) {
			t.Errorf("nightlyTarget(%q) = %+v, %v; want the known-target refusal", n, rt, err)
		}
	}
	for _, n := range targets.Names() {
		t.Run("registry "+n, func(t *testing.T) {
			checkNearRows(t, []nearRow{
				{strings.ToUpper(n), n, 0, nearRefused, "upper case"},
				{titleName(n), n, 0, nearRefused, "title case"},
				{n + "~", n, 1, nearRefused, "one character added"},
				{n + "~~", n, 2, nearRefused, "two characters added: at the limit"},
				{n + "~~~", "", 3, nearFallback, "three characters added: one over the limit"},
			})
		})
	}
	t.Run("hand rows", func(t *testing.T) { checkNearRows(t, handRows()) })
}

// errString is an error's text, or "" for none: two errors compare equal
// when they say the same thing.
func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// checkNearRows runs each row through nearestRegistryName (the distance and,
// for a near miss, the name named) and nightlyTarget (the outcome).
func checkNearRows(t *testing.T, rows []nearRow) {
	t.Helper()
	for _, tc := range rows {
		near, dist := nearestRegistryName(tc.name)
		if dist != tc.dist || (tc.near != "" && near != tc.near) {
			t.Errorf("nightlyTarget(%q): the nearest registry name is %q at %d edits; want %d edits from %q (%s)",
				tc.name, near, dist, tc.dist, tc.near, tc.edits)
			continue
		}
		rt, err := nightlyTarget(tc.name)
		switch tc.want {
		case nearFallback:
			if err != nil || rt.Name != defaultTargetName {
				t.Errorf("nightlyTarget(%q) = %+v, %v; want the default target, no error (%s)", tc.name, rt, err, tc.edits)
			}
		case nearRefused:
			want := fmt.Sprintf("the config's target %q is not a registry target but is close to %q: fix the spelling, or pick a name that is not near a registry name", tc.name, tc.near)
			if errString(err) != want {
				t.Errorf("nightlyTarget(%q) = %+v, %v; want the near-miss error (%s):\n%s", tc.name, rt, err, tc.edits, want)
			}
		default:
			t.Fatalf("row %q: unknown want %q", tc.name, tc.want)
		}
	}
}

// A night whose config's target field is a misspelling of a registry name
// (the default's included) is refused with exit 2 naming the field and the
// registry name, before any output directory is written and before any seed
// runs: stdout is empty. Before the rule these fell back to the default
// target and the night ran raft.
func TestNightlyTargetNearMissRefused(t *testing.T) {
	for _, tc := range []struct{ target, near string }{
		{"pebbel", "pebble"},
		{"raaft", "raft"},
		{"memberlst", "memberlist"},
		{"nsql", "nsq"},
	} {
		dir := t.TempDir()
		cfg := nightlyTargetConfig(t, dir, tc.target)
		out := filepath.Join(dir, "out")
		rc, so, se := runNightly("-config", cfg, "-out", out, "-wasm", filepath.Join(dir, "no.wasm"))
		want := fmt.Sprintf("the config's target %q is not a registry target but is close to %q: fix the spelling", tc.target, tc.near)
		if rc != 2 || !strings.Contains(se, want) {
			t.Errorf("target %s: rc=%d\nstdout %s\nstderr %s\nwant rc=2 and %q", tc.target, rc, so, se, want)
		}
		if so != "" {
			t.Errorf("target %s: the refusal printed to stdout: %q", tc.target, so)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Errorf("target %s: the refusal wrote %s (stat err %v)", tc.target, out, err)
		}
	}
}

// Every continuous/<target>.yaml names a system under test, not a registry
// target, so its target field falls back to the default: none is a near
// miss of a registry name. The configs are read here, not listed, so a new
// one that trips the rule fails this test.
func TestNightlyTargetContinuousConfigs(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "continuous", "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no continuous/*.yaml: nothing was checked")
	}
	for _, f := range files {
		cfg, err := nightly.Load(f)
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		rt, err := nightlyTarget(cfg.Target)
		if err != nil || rt.Name != defaultTargetName {
			t.Errorf("%s: nightlyTarget(%q) = %+v, %v; want the default target, no error", f, cfg.Target, rt, err)
		}
	}
}
