package stdoverlay

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tetratelabs/wazero"
)

// wasmImports returns the "module.name" of every function the wasm imports,
// from its import section (as cmd/mangosim's fastImportNames does), not from a
// byte search: a data segment or name-section entry that spells "flock" is
// not an import.
func wasmImports(t *testing.T, wasm []byte) map[string]bool {
	t.Helper()
	ctx := context.Background()
	rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigInterpreter())
	defer rt.Close(ctx)
	cm, err := rt.CompileModule(ctx, wasm)
	if err != nil {
		t.Fatalf("compile wasm: %v", err)
	}
	got := map[string]bool{}
	for _, f := range cm.ImportedFunctions() {
		mod, name, _ := f.Import()
		got[mod+"."+name] = true
	}
	return got
}

// checkImports fails if the wasm's import section lacks any of want.
func checkImports(t *testing.T, root string, wasm []byte, want []string) {
	t.Helper()
	imp := wasmImports(t, wasm)
	for _, name := range want {
		if !imp[name] {
			t.Errorf("%s: the wasm does not import %s", root, name)
		}
	}
}

// TestIdentifyUnique: wasmStdSets (cmd/mangosim) reports a set when the wasm
// imports any of Set.Identify. That is only a statement about the set if
// the import is made by that set's replacements alone: no other set, and no
// code outside the sets (mangosim/mmap, the compat overlays, test guests), may
// call it. This is the guard behind the false "syscall" report for programs
// that import mangosim.flock without the set.
func TestIdentifyUnique(t *testing.T) {
	// owner of each wasm import: "set:<name>" for the sets' replacement
	// sources, or the repo-relative path for anything else.
	users := map[string][]string{}
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// Dot dirs are not source (go ignores them too): adapters/nats/.build
		// holds build.sh's generated copy of the syscall set's overlay.
		if d.IsDir() && p != ".." && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		owner := filepath.ToSlash(p)
		if rel, ok := strings.CutPrefix(owner, "../stdoverlay/_overlay/"); ok {
			owner = "set:" + strings.SplitN(rel, "/", 2)[0]
		}
		for _, line := range strings.Split(string(b), "\n") {
			if rest, ok := strings.CutPrefix(line, "//go:wasmimport mangosim "); ok {
				name := "mangosim." + strings.Fields(rest)[0]
				if !slices.Contains(users[name], owner) {
					users[name] = append(users[name], owner)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(users["mangosim.flock"]) < 7 {
		t.Fatalf("found only %v importing mangosim.flock; the scan of the tree is broken", users["mangosim.flock"])
	}
	for _, s := range Sets {
		id := s.Identify()
		if len(id) == 0 {
			t.Errorf("set %s: nothing identifies it", s.Name)
		}
		for _, name := range id {
			if !slices.Contains(s.Imports, name) {
				t.Errorf("set %s: identifying import %s is not in its Imports", s.Name, name)
			}
			if got, want := users[name], []string{"set:" + s.Name}; !slices.Equal(got, want) {
				t.Errorf("set %s: identifying import %s is also imported by %v; narrow Set.Detect to imports only it calls, or add a marker import", s.Name, name, got)
			}
		}
	}
	// The syscall set's imports are shared (flock) or per-name (statfs), so
	// it is identified by its marker only.
	if got := Syscall.Identify(); !slices.Equal(got, []string{"mangosim.syscall_set"}) {
		t.Errorf("Syscall.Identify() = %v", got)
	}
}
