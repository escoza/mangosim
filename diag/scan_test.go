package diag

import (
	"go/token"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// A package whose directory is not on disk (a virtual overlay directory) is
// reported by the scan, not passed as clean.
func TestScanMissingDirWarns(t *testing.T) {
	r := &Report{}
	p := lpkg{ImportPath: "example.com/virtual", Dir: filepath.Join(t.TempDir(), "gone"), GoFiles: []string{"a.go"}}
	d := &differ{by: map[string]*lpkg{p.ImportPath: &p}, ps: []lpkg{p}, rep: r}
	d.parents()
	d.scan()
	if len(r.Warnings) != 1 || r.Warnings[0].Package != p.ImportPath || !strings.Contains(r.Warnings[0].Msgs[0], "cannot be read") {
		t.Fatalf("warnings: %+v", r.Warnings)
	}
}

// TestFindingKeepsEachPosition: a Finding that merges several messages of
// one package and class keeps each message's own position in Poss, parallel
// to Msgs, with Pos the first's; a build failure (parseBuild) and a scan
// warning alike. mangosim check judges each message by it (review 3229).
func TestFindingKeepsEachPosition(t *testing.T) {
	r := &Report{}
	d := &differ{rep: r}
	d.parseBuild("# fx/p\np/p.go:5:24: undefined: syscall.Mmap\np/p.go:7:21: undefined: syscall.Mmap\n", map[string]bool{})
	var lim *Finding
	for i := range r.Failures {
		if r.Failures[i].Class == Mmap {
			lim = &r.Failures[i]
		}
	}
	if lim == nil || lim.Pos != "p/p.go:5:24" || !reflect.DeepEqual(lim.Poss, []string{"p/p.go:5:24", "p/p.go:7:21"}) || len(lim.Msgs) != 2 {
		t.Errorf("mmap finding: %+v in %+v", lim, r.Failures)
	}
	p := lpkg{ImportPath: "fx/q"}
	d.warn(Exec, p, token.Position{Filename: "q/q.go", Line: 3, Column: 8}, `imports "os/exec"`)
	d.warn(Exec, p, token.Position{Filename: "q/q.go", Line: 9, Column: 2}, `imports "os/exec"`)
	if w := r.Warnings; len(w) != 1 || w[0].Pos != "q/q.go:3:8" || !reflect.DeepEqual(w[0].Poss, []string{"q/q.go:3:8", "q/q.go:9:2"}) {
		t.Errorf("warnings: %+v", w)
	}
}
