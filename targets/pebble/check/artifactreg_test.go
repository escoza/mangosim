package check

import (
	"path"
	"testing"

	"go.escoza.com/mangosim/artifactreg"
	"go.escoza.com/mangosim/checker"
)

// TestArtifactReg judges every pebble row of the artifact registry
// (artifactreg/artifacts.json) with this package's own checker: each
// recorded trace must get the verdict its row expects. The root module cannot
// import this package, so artifactreg's presence test requires this file.
func TestArtifactReg(t *testing.T) {
	reg, err := artifactreg.Load()
	if err != nil {
		t.Fatal(err)
	}
	rows := reg.For("pebble")
	if len(rows) == 0 {
		// A runner exists for a target with rows (artifactreg's presence
		// test), so an empty For means the registry or For lost them, and a
		// loop over nothing would pass.
		t.Fatal("the registry has no pebble rows")
	}
	for _, e := range rows {
		t.Run(e.ID, func(t *testing.T) {
			if got, want := path.Dir(e.Trace), "targets/pebble/testdata"; got != want {
				t.Fatalf("trace %q is not in %s, where load() reads", e.Trace, want)
			}
			r := Check(load(t, path.Base(e.Trace)), Config{Servers: 1})
			if err := artifactreg.Verify(e, checker.Texts(r.Violations), r.Warnings); err != nil {
				t.Error(err)
			}
		})
	}
}
