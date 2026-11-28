package sim

import (
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var updateProbeSet = flag.Bool("update", false, "rewrite sim/testdata/probeset.txt")

// rowField is the RaftOptions field r's Ptr points at, by address.
func rowField(t *testing.T, r Option) string {
	t.Helper()
	var o RaftOptions
	p := reflect.ValueOf(r.Ptr(&o)).Pointer()
	v := reflect.ValueOf(&o).Elem()
	for i := 0; i < v.NumField(); i++ {
		if v.Field(i).Addr().Pointer() == p && v.Field(i).Addr().Type() == reflect.TypeOf(r.Ptr(&o)) {
			return v.Type().Field(i).Name
		}
	}
	t.Fatalf("row -%s: Ptr is not the address of a RaftOptions field", r.Flag)
	return ""
}

// Every RaftOptions field has exactly one row (replaces the hand maps of
// raftguest/scenario/options_cover_test.go), and every row says how it
// reaches a run: a flag with its Doc, a run-id key, or a Why.
func TestTableFieldsCovered(t *testing.T) {
	rows := map[string]int{}
	for i, r := range Table {
		if r.Ptr == nil || r.Probe == nil {
			t.Fatalf("row %d (-%s): Ptr and Probe are required", i, r.Flag)
		}
		f := rowField(t, r)
		if j, dup := rows[f]; dup {
			t.Errorf("RaftOptions.%s has rows %d and %d", f, j, i)
		}
		rows[f] = i
		switch {
		case r.Flag != "" && r.Doc == "":
			t.Errorf("RaftOptions.%s: flag -%s has no Doc", f, r.Flag)
		case r.Flag == "" && r.Doc != "":
			t.Errorf("RaftOptions.%s: Doc without a flag", f)
		case (r.Flag == "" || r.RunID == "") && r.Why == "":
			t.Errorf("RaftOptions.%s: no flag or no run-id key, and no Why", f)
		case r.Flag != "" && r.RunID != "" && r.Why != "":
			t.Errorf("RaftOptions.%s: a Why on a row with a flag and a key", f)
		}
	}
	ty := reflect.TypeFor[RaftOptions]()
	for i := 0; i < ty.NumField(); i++ {
		if _, ok := rows[ty.Field(i).Name]; !ok {
			t.Errorf("RaftOptions.%s has no Table row: add one (flag, Args, run-id key, Host setter, Probe) or a row with a Why", ty.Field(i).Name)
		}
	}
}

// Every rule a row sets is read by a writer: Always and Pos only steer the
// generic Args rule (not a custom Arg, not a bool, not both), RunVal and Omit
// only a keyed row, Raw only a flag. A dead knob reads as a rule the output
// does not follow.
func TestTableRulesLive(t *testing.T) {
	for _, r := range Table {
		var o RaftOptions
		isBool := reflect.ValueOf(r.Ptr(&o)).Elem().Kind() == reflect.Bool
		for _, bad := range []struct {
			dead bool
			what string
		}{
			{(r.Always || r.Pos) && (r.Arg != nil || isBool || r.Flag == ""), "Always/Pos on a row without the generic Args rule"},
			{r.Always && r.Pos, "both Always and Pos"},
			{(r.RunVal != nil || r.Omit) && r.RunID == "", "RunVal/Omit without a run-id key"},
			{(r.Raw || r.Arg != nil) && r.Flag == "", "Raw/Arg without a flag"},
		} {
			if bad.dead {
				t.Errorf("RaftOptions.%s: %s", rowField(t, r), bad.what)
			}
		}
	}
}

// withDefault is o with r's field set back to Defaults()'s value.
func withDefault(r Option, o RaftOptions) RaftOptions {
	d := Defaults()
	reflect.ValueOf(r.Ptr(&o)).Elem().Set(reflect.ValueOf(r.Ptr(&d)).Elem())
	return o
}

// Each row's Probe changes what the row claims: a flag row's Args, a keyed
// row's run id, a Host row's config (replaces optionsInArgs).
func TestTableProbesChange(t *testing.T) {
	for _, r := range Table {
		o := Defaults()
		r.Probe(&o)
		base := withDefault(r, o)
		name := rowField(t, r)
		if reflect.DeepEqual(o, base) {
			t.Errorf("RaftOptions.%s: Probe sets the default", name)
			continue
		}
		if r.Flag != "" && slices.Equal(Args(o), Args(base)) {
			t.Errorf("RaftOptions.%s: Probe does not change Args %q", name, Args(base))
		}
		if r.RunID != "" && string(RunID(o)) == string(RunID(base)) {
			t.Errorf("RaftOptions.%s: Probe does not change the run id %s", name, RunID(base))
		}
		if r.Host != nil && !o.Swarm {
			c, cb := HostConfig(1, o), HostConfig(1, base)
			c.Args, cb.Args = nil, nil
			if reflect.DeepEqual(c, cb) {
				t.Errorf("RaftOptions.%s: Probe does not change HostConfig", name)
			}
		}
	}
}

// The run-id positions are 0..n-1, each once, and keyless rows have 0.
func TestTableRunPosDense(t *testing.T) {
	var pos []int
	for _, r := range Table {
		switch {
		case r.RunID != "":
			pos = append(pos, r.RunPos)
		case r.RunPos != 0:
			t.Errorf("-%s: RunPos %d without a RunID", r.Flag, r.RunPos)
		}
	}
	slices.Sort(pos)
	for i, p := range pos {
		if p != i {
			t.Fatalf("RunPos values %v: want 0..%d, each once", pos, len(pos)-1)
		}
	}
}

// Flag names and run-id keys are unique, and keys need no JSON escaping ([a-z0-9_]).
func TestTableFlagsUnique(t *testing.T) {
	flags, keys := map[string]bool{}, map[string]bool{}
	key := regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	for _, r := range Table {
		if r.Flag != "" {
			if flags[r.Flag] {
				t.Errorf("flag -%s twice", r.Flag)
			}
			flags[r.Flag] = true
		}
		if r.RunID != "" {
			if keys[r.RunID] || !key.MatchString(r.RunID) {
				t.Errorf("run-id key %q repeated or not [a-z_]", r.RunID)
			}
			keys[r.RunID] = true
		}
	}
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	o := Defaults()
	Register(fs, &o) // panics on a field type bind has no arm for
	n := 0
	fs.VisitAll(func(*flag.Flag) { n++ })
	if n != len(flags) {
		t.Errorf("Register defined %d flags, the table has %d", n, len(flags))
	}
}

// probeLine is one set's recorded writer output.
func probeLine(i int, o RaftOptions) string {
	a, _ := json.Marshal(Args(o))
	return fmt.Sprintf("%d args %s\n%d runid %s\n", i, a, i, RunID(o))
}

// Args and RunID over probeSet are recorded in testdata/probeset.txt (R28):
// the singles line by line, the pairs as one sha256. When the old writers
// are deleted this is what they are compared against. Regenerate with
// go test ./sim -run TestProbeSetGolden -update.
func TestProbeSetGolden(t *testing.T) {
	set, n := probeSet(), len(probeSingles())
	var b strings.Builder
	for i, o := range set[:n] {
		b.WriteString(probeLine(i, o))
	}
	h := sha256.New()
	for i, o := range set[n:] {
		fmt.Fprint(h, probeLine(n+i, o))
	}
	fmt.Fprintf(&b, "pairs %d sha256 %x\n", len(set)-n, h.Sum(nil))
	const path = "testdata/probeset.txt"
	if *updateProbeSet {
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (go test ./sim -run TestProbeSetGolden -update writes it)", err)
	}
	if got := b.String(); got != string(want) {
		gl, wl := strings.Split(got, "\n"), strings.Split(string(want), "\n")
		for i := range min(len(gl), len(wl)) {
			if gl[i] != wl[i] {
				t.Fatalf("%s line %d:\n got  %s\n want %s", path, i+1, gl[i], wl[i])
			}
		}
		t.Fatalf("%s: %d lines, want %d", path, len(gl), len(wl))
	}
}
