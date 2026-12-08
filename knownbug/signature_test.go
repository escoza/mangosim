package knownbug

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/internal/exporttree"
)

// A row's consequence and root rules on a hand-built registry: the earliest
// matched root sets the bound, an ours row's consequence never helps, and
// Judge refuses a divergent candidate.
func TestConsequenceRules(t *testing.T) {
	r := Registry{
		{ID: "a", Target: "nats", Sig: Signature{Class: "root", Detail: `^root: `, PreFault: true},
			Consequences: []Consequence{{Class: "follow", Detail: `^follow: x$`}}, Status: StatusKnown, Repro: Repro{Seed: 1}},
		{ID: "b", Target: "nats", Sig: Signature{Class: "canon"}, Canon: `^canon: good$`, Status: StatusKnown, Repro: Repro{Seed: 2}},
		// Review 811 B3: a root without PreFault (it may match with no
		// recorded time), and a consequence detail not anchored on its class.
		{ID: "c", Target: "nats", Sig: Signature{Class: "late"},
			Consequences: []Consequence{{Class: "after", Detail: `^after: z$`}}, Status: StatusKnown, Repro: Repro{Seed: 3}},
		{ID: "d", Target: "nats", Sig: Signature{Class: "root2", Detail: `^root2: `},
			Consequences: []Consequence{{Class: "cons", Detail: `boom`}}, Status: StatusKnown, Repro: Repro{Seed: 4}},
	}
	v := func(class, text string, at time.Duration) Violation {
		return Violation{Class: class, Text: text, At: at}
	}
	cases := []struct {
		name string
		run  Run
		ok   bool
	}{
		{"root then follow", Run{Violations: []Violation{v("root", "root: 1", 2), v("follow", "follow: x", 5)}, FirstFault: 10}, true},
		{"follow listed first", Run{Violations: []Violation{v("follow", "follow: x", 5), v("root", "root: 1", 2)}, FirstFault: 10}, true},
		{"follow between two roots", Run{Violations: []Violation{v("root", "root: 1", 2), v("root", "root: 2", 8), v("follow", "follow: x", 5)}, FirstFault: 10}, true},
		{"follow before every root", Run{Violations: []Violation{v("root", "root: 1", 6), v("follow", "follow: x", 5)}, FirstFault: 10}, false},
		{"follow after the first fault", Run{Violations: []Violation{v("root", "root: 1", 2), v("follow", "follow: x", 50)}, FirstFault: 10}, true},
		{"root after the first fault", Run{Violations: []Violation{v("root", "root: 1", 12), v("follow", "follow: x", 50)}, FirstFault: 10}, false},
		{"no faults", Run{Violations: []Violation{v("root", "root: 1", 2)}, FirstFault: -1}, true},
		{"divergent candidate", Run{Violations: []Violation{v("canon", "canon: odd", -1)}, FirstFault: -1}, false},
		{"canonical candidate", Run{Violations: []Violation{v("canon", "canon: good", -1)}, FirstFault: -1}, true},
		// An untimed root bounds nothing, so no consequence matches it (the
		// rootAt < 0 guard), timed or not.
		{"timed non-prefault root then follow", Run{Violations: []Violation{v("late", "late: 1", 2), v("after", "after: z", 5)}, FirstFault: 1}, true},
		{"untimed root, timed follow", Run{Violations: []Violation{v("late", "late: 1", -1), v("after", "after: z", 5)}, FirstFault: 1}, false},
		{"untimed root, untimed follow", Run{Violations: []Violation{v("late", "late: 1", -1), v("after", "after: z", -1)}, FirstFault: 1}, false},
		// A consequence matches its own class only, even when its detail
		// also matches another class's text (the class check).
		{"unanchored detail, own class", Run{Violations: []Violation{v("root2", "root2: 1", 2), v("cons", "cons: boom", 5)}, FirstFault: -1}, true},
		{"unanchored detail, other class", Run{Violations: []Violation{v("root2", "root2: 1", 2), v("other", "other: boom", 5)}, FirstFault: -1}, false},
	}
	for _, c := range cases {
		if _, ok := Judge(r, "nats", c.run); ok != c.ok {
			t.Errorf("%s: Judge ok = %v, want %v", c.name, ok, c.ok)
		}
	}
	// An ours row whose root matches kills the run even with a consequence.
	ours := append(Registry{}, r...)
	ours[0].Status = StatusOurs
	if got := ours.Match("nats", cases[0].run); got != nil {
		t.Errorf("ours row with a consequence: %+v", got)
	}
	// An empty detail never matches, even on a hand-built row that skipped Check.
	empty := append(Registry{}, r...)
	empty[0].Consequences = []Consequence{{Class: "follow"}}
	if got := empty.Match("nats", cases[0].run); got != nil {
		t.Errorf("empty consequence detail matched: %+v", got)
	}
}

// Check rejects a consequence that does not pin its text (review 805), and
// Validate checks a consequence's class against the adapter.
func TestConsequenceCheck(t *testing.T) {
	row := `{"id":"x","target":"paxi","sig":{"class":"c","prefault":true},"consequences":[CONS],"canon":"","status":"known","mask":"","rule":"","repro":{"seed":1,"args":[]},"upstream":""}`
	good := `{"class":"d","detail":"^d: y$"}`
	rr, err := Parse([]byte("[" + strings.Replace(row, "CONS", good, 1) + "]"))
	if err != nil || len(rr[0].Consequences) != 1 || !rr[0].Sig.PreFault {
		t.Fatalf("good row: %+v, %v", rr, err)
	}
	for name, cons := range map[string]string{
		"empty detail":   `{"class":"d","detail":""}`,
		"missing detail": `{"class":"d"}`,
		"empty class":    `{"class":"","detail":"^d"}`,
		"bad detail":     `{"class":"d","detail":"("}`,
		"unknown field":  `{"class":"d","detail":"^d","prefault":true}`,
	} {
		if _, err := Parse([]byte("[" + strings.Replace(row, "CONS", cons, 1) + "]")); err == nil {
			t.Errorf("%s: Parse accepted %s", name, cons)
		}
	}
	c := okChecks()
	c.ClassKnown = func(_, class string) bool { return class != "d" }
	if err := Validate(rr, c); err == nil || !strings.Contains(err.Error(), "consequence 0: class \"d\"") {
		t.Errorf("unknown consequence class: Validate = %v", err)
	}
}

// judgePending lists the targets whose judge does not call Judge yet, each
// with the PR that wires it. Each
// judge PR deletes its own entry; TestJudgesCallKnownbug fails on a stale
// one.
var judgePending = map[string]string{
	"badger": "PR G wires mangosim sweep (targets/raft/target.go), whose family target badger judges the badger guest under its own name",
	"nats":   "PR F wires natsim (adapters/nats/cmd/natsim/main.go)",
	"pebble": "PR D wires the pebble target (targets/pebble/target.go)",
	"raft":   "PR G wires mangosim sweep (targets/raft/target.go)",
	"rosedb": "PR G wires mangosim sweep (targets/raft/target.go), whose family target rosedb judges the rosedb guest under its own name",
}

// driverJudged maps each target whose judge is the shared driver to the
// repo-relative file (from mangosim/) holding its driver.Target literal; the
// driver judges for a target only when that literal sets Known.
var driverJudged = map[string]string{
	"paxi": "adapters/paxi/cmd/paxisim/main.go",
}

// knownRe matches a Known: field assignment in code (a commented-out one
// does not count).
var knownRe = regexp.MustCompile(`^\s*Known:\s*&`)

// knownSet reports whether root/path exists and sets a Known: field outside
// comments in its driver.Target literal.
func knownSet(root, path string) bool {
	src, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		return false
	}
	return slices.ContainsFunc(strings.Split(string(src), "\n"), func(l string) bool {
		code, _, _ := strings.Cut(l, "//")
		return knownRe.MatchString(code)
	})
}

// judgeProblems returns what is wrong with the judges of targets under
// root: a judge file that is missing, one that does not call
// knownbug.Judge( and is not pending, a pending entry whose judge already
// calls it (stale), and a pending entry for a target that does not exist.
// A driver-judged target must have a driverJudged entry whose file sets
// Known, and an entry for a non-driver-judged target is stale.
func judgeProblems(root string, targets []TargetInfo, pending, driverJudged map[string]string) []string {
	var out []string
	known := map[string]bool{}
	for _, tg := range targets {
		known[tg.Name] = true
		src, err := os.ReadFile(filepath.Join(root, tg.Judge))
		calls := err == nil && strings.Contains(string(src), "knownbug.Judge(")
		switch {
		case tg.Judge == "" || err != nil:
			out = append(out, tg.Name+": judge file "+strconv.Quote(tg.Judge)+" missing")
		case tg.Judge == "driver/driver.go":
			if path, ok := driverJudged[tg.Name]; !ok {
				out = append(out, tg.Name+": judge driver/driver.go has no driverJudged entry")
			} else if !knownSet(root, path) {
				out = append(out, tg.Name+": driver target file "+strconv.Quote(path)+" missing or does not set Known")
			}
		case calls && pending[tg.Name] != "":
			out = append(out, tg.Name+": judge calls knownbug.Judge, delete its judgePending entry")
		case !calls && pending[tg.Name] == "":
			out = append(out, tg.Name+": judge "+tg.Judge+" does not call knownbug.Judge(")
		}
		if tg.Judge != "driver/driver.go" && driverJudged[tg.Name] != "" {
			out = append(out, tg.Name+": stale driverJudged entry; its judge is "+tg.Judge)
		}
	}
	for name := range pending {
		if !known[name] {
			out = append(out, name+": judgePending entry for a target not in Targets")
		}
	}
	slices.Sort(out)
	return out
}

// shippedTargets returns targets, pending and driverJudged without the
// targets whose judge file (for a driver-judged one, its driverJudged file)
// root does not hold. Only the export tree calls it: the export leaves out
// some adapters (scripts/export-deny.txt), so a judge absent there is
// unshipped, while in the private tree it is missing.
func shippedTargets(root string, targets []TargetInfo, pending, dj map[string]string) ([]TargetInfo, map[string]string, map[string]string) {
	var kept []TargetInfo
	pending, dj = maps.Clone(pending), maps.Clone(dj)
	for _, tg := range targets {
		file := tg.Judge
		if f, ok := dj[tg.Name]; ok && tg.Judge == "driver/driver.go" {
			file = f
		}
		if _, err := os.Lstat(filepath.Join(root, file)); file != "" && err != nil {
			delete(pending, tg.Name)
			delete(dj, tg.Name)
			continue
		}
		kept = append(kept, tg)
	}
	return kept, pending, dj
}

// TestShippedTargets: shippedTargets keeps a target whose judge file root
// holds, reads a driver-judged target's driverJudged file instead of
// driver/driver.go (which root holds), and drops each other target with its
// pending and driverJudged rows (the first and the last are absent); its
// input maps are left alone.
func TestShippedTargets(t *testing.T) {
	root := t.TempDir()
	for _, f := range []string{"a/judge.go", "driver/driver.go", "d/drv.go"} {
		p := filepath.Join(root, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	targets := []TargetInfo{
		{Name: "gone", Judge: "gone/judge.go"},
		{Name: "a", Judge: "a/judge.go"},
		{Name: "d", Judge: "driver/driver.go"},
		{Name: "dgone", Judge: "driver/driver.go"},
		{Name: "gone2", Judge: "gone2/judge.go"},
	}
	pending := map[string]string{"gone": "p", "a": "p", "gone2": "p"}
	dj := map[string]string{"d": "d/drv.go", "dgone": "dgone/drv.go"}
	got, gotPending, gotDJ := shippedTargets(root, targets, pending, dj)
	if want := []TargetInfo{targets[1], targets[2]}; !slices.Equal(got, want) {
		t.Errorf("shippedTargets targets = %v, want %v", got, want)
	}
	if want := map[string]string{"a": "p"}; !maps.Equal(gotPending, want) {
		t.Errorf("shippedTargets pending = %v, want %v", gotPending, want)
	}
	if want := map[string]string{"d": "d/drv.go"}; !maps.Equal(gotDJ, want) {
		t.Errorf("shippedTargets driverJudged = %v, want %v", gotDJ, want)
	}
	if len(pending) != 3 || len(dj) != 2 {
		t.Errorf("shippedTargets changed its inputs: %v, %v", pending, dj)
	}
}

// Every target's judge calls knownbug.Judge, or is pending with a reason;
// a driver-judged target's Target literal sets Known; forgetting either is
// a test error.
func TestJudgesCallKnownbug(t *testing.T) {
	targets, pending, dj := Targets, judgePending, driverJudged
	if exporttree.Exported(t) {
		targets, pending, dj = shippedTargets("..", targets, pending, dj)
	}
	if p := judgeProblems("..", targets, pending, dj); len(p) != 0 {
		t.Errorf("judges: %v", p)
	}
	dir := t.TempDir()
	write := func(name, src string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a/main.go", "package main\nvar _, _ = knownbug.Judge(reg, \"a\", run)\n")
	write("b/main.go", "package main\n")
	write("d/main.go", "package main\nvar target = driver.Target{\n\tKnown: &rule,\n}\n")
	write("e/main.go", "package main\nvar target = driver.Target{}\n")
	write("f/main.go", "package main\nvar target = driver.Target{\n\tKnown: &rule,\n}\n")
	write("driver/driver.go", "package main\nvar _ = knownbug.Judge(reg, \"a\", run)\n")
	tg := []TargetInfo{{Name: "a", Judge: "a/main.go"}, {Name: "b", Judge: "b/main.go"}}
	for _, c := range []struct {
		name    string
		targets []TargetInfo
		pending map[string]string
		dj      map[string]string
		want    int
	}{
		{"b pending", tg, map[string]string{"b": "later"}, nil, 0},
		{"b not pending", tg, nil, nil, 1},
		{"a stale pending", tg, map[string]string{"a": "x", "b": "later"}, nil, 1},
		{"pending unknown target", tg, map[string]string{"b": "later", "zz": "x"}, nil, 1},
		{"missing judge file", append(slices.Clone(tg), TargetInfo{Name: "c", Judge: "c/main.go"}), map[string]string{"b": "later", "c": "x"}, nil, 1},
		{"empty judge path", []TargetInfo{{Name: "a", Judge: ""}}, nil, nil, 1},
		{"d sets Known", []TargetInfo{{Name: "d", Judge: "driver/driver.go"}}, nil, map[string]string{"d": "d/main.go"}, 0},
		{"e does not set Known", []TargetInfo{{Name: "e", Judge: "driver/driver.go"}}, nil, map[string]string{"e": "e/main.go"}, 1},
		{"f has no entry", []TargetInfo{{Name: "f", Judge: "driver/driver.go"}}, nil, nil, 1},
		{"stale entry on a non-driver target", []TargetInfo{{Name: "a", Judge: "a/main.go"}}, nil, map[string]string{"a": "a/main.go"}, 1},
	} {
		if p := judgeProblems(dir, c.targets, c.pending, c.dj); len(p) != c.want {
			t.Errorf("%s: problems %v, want %d", c.name, p, c.want)
		}
	}
}
