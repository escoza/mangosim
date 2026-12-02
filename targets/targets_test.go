package targets

import (
	"os"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/artifactreg"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/knownbug"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
)

// TestRegistryHashFilesAndJudges pins the callers a registry target must
// reach outside the table: its step 0 hash file (scripts/targethash/<name>.txt,
// H1), a knownbug.Targets row whose judge is the target's own target.go, and,
// when it has an artifactreg.Targets row, that row's Dir is targets/<name>
// (its traces and its check package moved with it).
func TestRegistryHashFilesAndJudges(t *testing.T) {
	for _, tg := range All {
		if fi, err := os.Stat("../scripts/targethash/" + tg.Name + ".txt"); err != nil || fi.Size() == 0 {
			t.Errorf("target %q: no step 0 hash file scripts/targethash/%s.txt (%v)", tg.Name, tg.Name, err)
		}
		judge := ""
		for _, k := range knownbug.Targets {
			if k.Name == tg.Name {
				judge = k.Judge
			}
		}
		if want := "targets/" + tg.Name + "/target.go"; judge != want {
			t.Errorf("target %q: knownbug judge %q, want %q", tg.Name, judge, want)
		}
		for _, a := range artifactreg.Targets {
			if a.Name == tg.Name && a.Dir != "targets/"+tg.Name {
				t.Errorf("target %q: artifactreg Dir %q, want targets/%s", tg.Name, a.Dir, tg.Name)
			}
		}
	}
}

// TestTargetsRegistered pins the registry against the tree: every
// targets/<name> package is one All entry named like its directory (a target
// package forgotten in the table, or a renamed directory, fails), the table
// is fit for the usage text, and every registered target is a knownbug
// target family whose judge file exists (the adapters register in step 6, so
// the reverse direction is not asserted yet).
func TestTargetsRegistered(t *testing.T) {
	// Every directory with a target.go has exactly one entry named like it,
	// and every entry has such a directory.
	dirents, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, e := range dirents {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			if _, err := os.Stat(e.Name() + "/target.go"); err == nil {
				dirs = append(dirs, e.Name())
			}
		}
	}
	slices.Sort(dirs)
	if names := Names(); !slices.Equal(names, dirs) {
		t.Fatalf("registry names %v, want one entry per target.go directory %v", names, dirs)
	}

	// The table is fit for the usage text: unique sorted names, and no
	// half-filled entry.
	got := Names()
	if !slices.IsSorted(got) {
		t.Errorf("Names() %v is not sorted", got)
	}
	if len(slices.Compact(slices.Clone(got))) != len(got) {
		t.Errorf("Names() %v holds duplicates", got)
	}
	for _, tg := range All {
		if tg.Name == "" || tg.Summary == "" || tg.Guest == "" || tg.WASM == "" || tg.Flags == nil || tg.Seed == nil {
			t.Errorf("All entry %+v: Name, Summary, Guest, WASM, Flags and Seed must all be set", tg)
		}
	}

	// Every registered target is a knownbug target family whose judge file
	// exists (knownbug.Targets' Judge paths are relative to mangosim/).
	for _, tg := range All {
		var judge string
		for _, k := range knownbug.Targets {
			if k.Name == tg.Name {
				judge = k.Judge
			}
		}
		if judge == "" {
			t.Errorf("target %q has no knownbug.Targets row", tg.Name)
			continue
		}
		if _, err := os.Stat("../" + judge); err != nil {
			t.Errorf("target %q: knownbug judge file %s does not exist", tg.Name, judge)
		}
	}
}

// TestLookup pins the lookup: each registry name resolves to its entry, and
// an unknown or empty name is an error whose message lists the known names.
func TestLookup(t *testing.T) {
	for _, want := range All {
		got, err := Lookup(want.Name)
		if err != nil {
			t.Errorf("Lookup(%q): %v", want.Name, err)
			continue
		}
		// sim.Target holds func fields, so it is not comparable as a whole;
		// the unique name identifies the entry.
		if got.Name != want.Name {
			t.Errorf("Lookup(%q) = %+v, want the All entry %+v", want.Name, got, want)
		}
	}
	for _, bad := range []string{"nosuch", ""} {
		got, err := Lookup(bad)
		if err == nil {
			t.Errorf("Lookup(%q) = %+v, want an error", bad, got)
		}
		if got.Name != "" {
			t.Errorf("Lookup(%q) returned %+v with its error, want the zero Target", bad, got)
		}
		for _, n := range Names() {
			if err != nil && !strings.Contains(err.Error(), n) {
				t.Errorf("Lookup(%q) error %q does not list the known target %q", bad, err, n)
			}
		}
	}
}

// TestArtifactsTargetHeader pins the step 7 writer property: every registry
// target's Artifacts writes its trace with Header.Target = the entry's
// registry Name (the one string Lookup accepts), so `mangosim replay` can
// dispatch on it and never judges another target's trace with the raft
// checker. Artifacts never runs the wasm (it only hashes it), so a fake
// guest is enough.
func TestArtifactsTargetHeader(t *testing.T) {
	for _, tg := range All {
		st := tg.Seed(sim.SeedSpec{Wasm: []byte("not a real guest"), O: sim.Defaults()})
		files := st.Artifacts(7, &shard.Outcome{Trace: []byte("0.000000000 sim x\n")})
		h, _, err := host.ReadTraceFile(files["trace.txt"], host.TraceForView)
		if err != nil {
			t.Errorf("target %q: Artifacts trace: %v", tg.Name, err)
			continue
		}
		if h.Target != tg.Name {
			t.Errorf("target %q: trace header Target %q, want the registry name %q", tg.Name, h.Target, tg.Name)
		}
		if _, err := Lookup(h.Target); err != nil {
			t.Errorf("target %q: header Target %q is not a Lookup name: %v", tg.Name, h.Target, err)
		}
	}
}
