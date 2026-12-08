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
	"go.escoza.com/mangosim/targets/raft"
)

// realRegistry is the registry as the tree and the tables hold it: All, the
// targets/<name>/target.go directories, and the knownbug and artifactreg
// rows. hash and judgeFile answer yes: a test that judges the files sets its
// own.
func realRegistry(t *testing.T) reg {
	t.Helper()
	dirents, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var pkgs []string
	for _, e := range dirents {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			if _, err := os.Stat(e.Name() + "/target.go"); err == nil {
				pkgs = append(pkgs, e.Name())
			}
		}
	}
	yes := func(string) bool { return true }
	g := reg{rows: knownbug.Targets, arts: artifactreg.Targets, hash: yes, judgeFile: yes}
	g.all, g.pkgs = All, pkgs
	return g
}

// TestTargetsRegistered pins the registry against the tree and the tables
// (reg.problems on the real ones): every targets/<name> package is one All
// entry named like its directory (a target package forgotten from the
// table, or a renamed directory, fails), every other entry is a family of a
// registered target (the raft runner's, targets/raft.Families, which have no
// package of their own) and every family is registered under its own name,
// the table is fit for the usage text, and every registered target is a
// knownbug target family with a row of its own whose judge is its own
// target.go (a family's: its runner's) and an artifactreg Dir that followed
// its check package.
func TestTargetsRegistered(t *testing.T) {
	for _, p := range realRegistry(t).problems() {
		t.Error(p)
	}
	for _, f := range raft.Families {
		i := slices.IndexFunc(All, func(t sim.Target) bool { return t.Name == f.Name })
		if i < 0 {
			t.Errorf("raft family %q is missing from All", f.Name)
			continue
		}
		if All[i].Family != raft.Target.Name || All[i].WASM != f.Name+".wasm" {
			t.Errorf("All entry %q: Family %q, WASM %q; want the raft runner's family with its own wasm", f.Name, All[i].Family, All[i].WASM)
		}
	}
}

// TestRegistryHashFilesAndJudges pins the files a registry target must
// reach: its step 0 hash file (scripts/targethash/<name>.txt, H1, non-empty)
// and the judge file its knownbug row names (relative to mangosim/).
func TestRegistryHashFilesAndJudges(t *testing.T) {
	g := realRegistry(t)
	g.hash = func(name string) bool {
		fi, err := os.Stat("../scripts/targethash/" + name + ".txt")
		return err == nil && fi.Size() > 0
	}
	g.judgeFile = func(path string) bool {
		_, err := os.Stat("../" + path)
		return err == nil
	}
	for _, p := range g.problems() {
		t.Error(p)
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
