package sim

// Goldens of Register and HostConfig (R28), recorded from
// raftguest/scenario's hand-written writers while they existed (refactor
// step 4, the plan document PR b): the refusal of every
// generated bad command line and which refusal wins in a two-refusal line,
// the options every probe set's Args parse to, and the host config of every
// probe set. Regenerate with go test ./sim -run Golden -update.

import (
	"crypto/sha256"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

// registerFunc and hostFunc are the shapes of Register and HostConfig.
type (
	registerFunc = func(*flag.FlagSet, *RaftOptions) func() error
	hostFunc     = func(uint64, RaftOptions) host.Config
)

// goldenBases are the bases the Register goldens parse over, by name.
var goldenBases = []struct {
	name string      // the base's name in subtest names
	o    RaftOptions // the options the flags parse over
}{{"defaults", Defaults()}, {"zero", RaftOptions{}}}

// parseLine runs argv through a flag set of reg over base: the options, and
// the parse or resolve error ("" if none).
func parseLine(reg registerFunc, base RaftOptions, argv []string) (RaftOptions, string) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	done := reg(fs, &base)
	if err := fs.Parse(argv); err != nil {
		return base, "parse: " + err.Error()
	}
	if err := done(); err != nil {
		return base, "resolve: " + err.Error()
	}
	return base, ""
}

// dump is v as text, pointers followed and funcs named, so that two equal
// values print the same in every run.
func dump(v reflect.Value) string {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return "nil"
		}
		return "&" + dump(v.Elem())
	case reflect.Func:
		if v.IsNil() {
			return "nil"
		}
		return "func"
	case reflect.Struct: // field by field: a String method may leave fields out
		var f []string
		for i := range v.NumField() {
			f = append(f, v.Type().Field(i).Name+":"+dump(v.Field(i)))
		}
		return "{" + strings.Join(f, " ") + "}"
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.IsNil() {
			return "nil"
		}
		var e []string
		for i := range v.Len() {
			e = append(e, dump(v.Index(i)))
		}
		return "[" + strings.Join(e, " ") + "]"
	case reflect.Map:
		var e []string
		for _, k := range v.MapKeys() {
			e = append(e, dump(k)+":"+dump(v.MapIndex(k)))
		}
		slices.Sort(e)
		return "map[" + strings.Join(e, " ") + "]"
	}
	return fmt.Sprint(v)
}

// fieldDiff is "Name=value" for every exported field of the struct b that
// differs from a, in field order.
func fieldDiff(a, b reflect.Value) string {
	var d []string
	for i := range b.NumField() {
		if !b.Type().Field(i).IsExported() {
			continue // set only inside its own package, never by sim
		}
		if x, y := dump(a.Field(i)), dump(b.Field(i)); x != y {
			d = append(d, b.Type().Field(i).Name+"="+y)
		}
	}
	return strings.Join(d, " ")
}

// badWords are the flag words of row r with values its flag refuses, or that
// a rule should: a negative for every number, out-of-range or junk text for
// the rest, a junk bool. Nil only for a row with no flag.
func badWords(r Option) [][]string {
	if r.Flag == "" {
		return nil
	}
	f := "-" + r.Flag
	if r.Raw {
		return [][]string{{f, "bogus"}, {f, "bogus=1"}}
	}
	var o RaftOptions
	switch r.Ptr(&o).(type) {
	case *bool:
		return [][]string{{f + "=x"}}
	case *int:
		return [][]string{{f, "-1"}}
	case *float64:
		return [][]string{{f, "-0.1"}, {f, "-1"}}
	case *time.Duration:
		return [][]string{{f, "-1s"}, {f, "-1"}}
	case *uint32:
		return [][]string{{f, "-1"}, {f, "101"}}
	default: // strings, enums, picks
		return [][]string{{f, "bogus"}}
	}
}

// registerErrArgs are hand-written command lines each validation rule refuses.
var registerErrArgs = [][]string{
	{"-schedmode", "bogus"},
	{"-liveness-at", "1s"},
	{"-liveness-bound", "1s"},
	{"-keepalive", "1s"},
	{"-liveness", "-liveness-at", "-1s"},
	{"-restart-delay", "1s"},
	{"-restart-max", "2"},
	{"-restart-interval", "2s"},
	{"-restart-on-exit", "-restart-max", "-1"},
	{"-restart-on-exit", "-restart-interval", "-1s"},
	{"-swarm-modes", "fsyncerr"},
	{"-swarm", "-swarm-modes", "bogus"},
	{"-torn=false", "-tornprofile", "ordered"},
	{"-torn=false", "-swarm", "-swarm-modes", "tornprofile"},
	{"-mix", "bogus=1"},
	{"-yield", "101"},
	{"-faultpick", "x"},
	{"-fsyncerr", "bogus"},
	{"-args", " -a  -b "},
	{"-mix", ""},
	{"-swarm", "-swarm-modes", "sched,fsyncerr"},
}

// refusalGroup is the generated bad lines of one flag ("hand" for
// registerErrArgs).
type refusalGroup struct {
	name  string     // the flag's name, or "hand"
	lines [][]string // the bad argv lines, each one refused
}

// refusalLines are generated from Table: every flag row's bad words, alone
// and after each row's probe Args as a parent (-liveness, -restart-on-exit,
// -netpower silent, ...); then registerErrArgs.
func refusalLines(t *testing.T) []refusalGroup {
	parents, seen := [][]string{nil}, map[string]bool{}
	for _, r := range Table {
		o := Defaults()
		r.Probe(&o)
		if a := Args(o); !seen[strings.Join(a, " ")] {
			seen[strings.Join(a, " ")] = true
			parents = append(parents, a)
		}
	}
	var gs []refusalGroup
	for _, r := range Table {
		if r.Flag == "" {
			continue
		}
		g := refusalGroup{name: "-" + r.Flag}
		for _, w := range badWords(r) {
			for _, p := range parents {
				g.lines = append(g.lines, append(slices.Clip(p), w...))
			}
		}
		if len(g.lines) == 0 {
			t.Fatalf("-%s: no bad words", r.Flag)
		}
		gs = append(gs, g)
	}
	return append(gs, refusalGroup{"hand", registerErrArgs})
}

// refusalGolden is reg's refusals of the generated lines: each distinct
// refusal with its shortest line, the refusal of every line by flag and
// base (an index into that list, "-" if accepted), and for every ordered
// pair of distinct refusals the one that wins when both lines are joined.
func refusalGolden(t *testing.T, reg registerFunc) string {
	gs := refusalLines(t)
	rep := map[string][]string{} // refusal -> its shortest line
	for _, b := range goldenBases {
		for _, g := range gs {
			for _, argv := range g.lines {
				if _, e := parseLine(reg, b.o, argv); e != "" {
					if old, ok := rep[e]; !ok || len(argv) < len(old) {
						rep[e] = argv
					}
				}
			}
		}
	}
	keys := slices.Sorted(maps.Keys(rep))
	if len(keys) < 2 {
		t.Fatalf("%d distinct refusals: the generator is vacuous", len(keys))
	}
	idx := func(e string) string {
		if e == "" {
			return "-"
		}
		if i := slices.Index(keys, e); i >= 0 {
			return fmt.Sprint(i)
		}
		return fmt.Sprintf("%q", e)
	}
	var b strings.Builder
	for i, k := range keys {
		fmt.Fprintf(&b, "refusal %d %q <- %q\n", i, k, rep[k])
	}
	for _, base := range goldenBases {
		for _, g := range gs {
			var w []string
			for _, argv := range g.lines {
				_, e := parseLine(reg, base.o, argv)
				w = append(w, idx(e))
			}
			fmt.Fprintf(&b, "lines %s %s: %s\n", base.name, g.name, strings.Join(w, " "))
		}
	}
	for _, base := range goldenBases {
		for i, a := range keys {
			var w []string
			for _, c := range keys {
				if c != a {
					_, e := parseLine(reg, base.o, append(slices.Clip(rep[a]), rep[c]...))
					w = append(w, idx(e))
				}
			}
			fmt.Fprintf(&b, "pairs %s %d: %s\n", base.name, i, strings.Join(w, " "))
		}
	}
	return b.String()
}

// registerLine is what reg parses o's Args to from base: the fields that
// differ from base, or the error.
func registerLine(reg registerFunc, base RaftOptions, o RaftOptions) string {
	p, e := parseLine(reg, base, Args(o))
	if e != "" {
		return "error " + e
	}
	return fieldDiff(reflect.ValueOf(base), reflect.ValueOf(p))
}

// registerGolden is what reg parses every probeSet set's Args to, from both
// bases: the singles line by line, the pairs as one sha256.
func registerGolden(reg registerFunc) string {
	set, n := probeSet(), len(probeSingles())
	var b strings.Builder
	h := sha256.New()
	for i, o := range set {
		for _, base := range goldenBases {
			l := fmt.Sprintf("%d %s %s\n", i, base.name, registerLine(reg, base.o, o))
			if i < n {
				b.WriteString(l)
			} else {
				io.WriteString(h, l)
			}
		}
	}
	fmt.Fprintf(&b, "pairs %d sha256 %x\n", len(set)-n, h.Sum(nil))
	return b.String()
}

// configFields are c's exported fields as "Name=value", the guest command
// lines of nodes 0..Nodes+1 in place of the Args func. Config's embedded
// halves (host.RunSpec, host.Harness) are descended into, so the fixture
// names every field by its own name as it did before the split.
func configFields(c host.Config) map[string]string {
	m := map[string]string{}
	addFields(m, reflect.ValueOf(c))
	for id := 0; id <= c.Nodes+1; id++ {
		if c.Args == nil {
			m[fmt.Sprintf("Args(%d)", id)] = "nil"
		} else {
			m[fmt.Sprintf("Args(%d)", id)] = fmt.Sprintf("%q", c.Args(id))
		}
	}
	return m
}

// addFields adds v's exported fields to m, descending into embedded structs.
func addFields(m map[string]string, v reflect.Value) {
	for i := range v.NumField() {
		f := v.Type().Field(i)
		switch {
		case f.Anonymous && f.Type.Kind() == reflect.Struct:
			addFields(m, v.Field(i))
		case f.IsExported() && f.Name != "Args":
			m[f.Name] = dump(v.Field(i))
		}
	}
}

// hostLine is hc(seed, o) as the fields that differ from hc(seed,
// Defaults()), or "panics" (a -swarm o).
func hostLine(hc hostFunc, seed uint64, o RaftOptions) string {
	var c host.Config
	if panicked(func() { c = hc(seed, o) }) {
		return "panics"
	}
	got, ref := configFields(c), configFields(hc(seed, Defaults()))
	var d []string
	for _, k := range slices.Sorted(maps.Keys(got)) {
		if got[k] != ref[k] {
			d = append(d, k+"="+got[k])
		}
	}
	for _, k := range slices.Sorted(maps.Keys(ref)) {
		if _, ok := got[k]; !ok {
			d = append(d, k+" absent")
		}
	}
	return strings.Join(d, " ")
}

// panicked reports whether f panics.
func panicked(f func()) (p bool) {
	defer func() { p = recover() != nil }()
	f()
	return false
}

// hostGolden is hc's config of Defaults() in full, then of every probeSet
// set (seed = index+1) as its difference from Defaults()'s: the singles line
// by line, the pairs as one sha256.
func hostGolden(hc hostFunc) string {
	set, n := probeSet(), len(probeSingles())
	var b strings.Builder
	ref := configFields(hc(1, Defaults()))
	for _, k := range slices.Sorted(maps.Keys(ref)) {
		fmt.Fprintf(&b, "defaults %s=%s\n", k, ref[k])
	}
	h := sha256.New()
	for i, o := range set {
		l := fmt.Sprintf("%d %s\n", i, hostLine(hc, uint64(i+1), o))
		if i < n {
			b.WriteString(l)
		} else {
			io.WriteString(h, l)
		}
	}
	fmt.Fprintf(&b, "pairs %d sha256 %x\n", len(set)-n, h.Sum(nil))
	return b.String()
}

// checkGolden compares got with testdata/name, or writes it under -update.
func checkGolden(t *testing.T, name, got string) {
	t.Helper()
	path := "testdata/" + name
	if *updateProbeSet {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (go test ./sim -run Golden -update writes it)", err)
	}
	if got == string(want) {
		return
	}
	gl, wl := strings.Split(got, "\n"), strings.Split(string(want), "\n")
	for i := range min(len(gl), len(wl)) {
		if gl[i] != wl[i] {
			t.Fatalf("%s line %d:\n got  %s\n want %s", path, i+1, gl[i], wl[i])
		}
	}
	t.Fatalf("%s: %d lines, want %d", path, len(gl), len(wl))
}

// Register refuses every generated bad command line as recorded, and in a
// line with two refusals the recorded one wins (rule order).
func TestRegisterRefusalsGolden(t *testing.T) {
	checkGolden(t, "refusals.txt", refusalGolden(t, Register))
}

// Register parses every probe set's Args to the recorded options.
func TestRegisterGolden(t *testing.T) {
	checkGolden(t, "register.txt", registerGolden(Register))
}

// HostConfig of every probe set is the recorded config, guest argv included.
func TestHostConfigGolden(t *testing.T) {
	checkGolden(t, "hostconfig.txt", hostGolden(HostConfig))
}

// The -h text Register defines (each row's Doc and default) is recorded too;
// TestTableDocsMatchHelp held it equal to the old writer's help until the
// old writer went.
func TestRegisterHelpGolden(t *testing.T) {
	var b strings.Builder
	fs := flag.NewFlagSet("raftsim", flag.ContinueOnError)
	fs.SetOutput(&b)
	o := Defaults()
	Register(fs, &o)
	fs.PrintDefaults()
	checkGolden(t, "help.txt", b.String())
}
