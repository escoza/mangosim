package host

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// TestCheckImports: a guest whose imports all come from ImportModule or
// wasi_snapshot_preview1 loads; one import from any other module, wherever
// it sits in the section, is refused with a message naming that module and
// the ones this build provides and saying to rebuild the guest. A module
// that does not parse passes (compiling it reports why).
func TestCheckImports(t *testing.T) {
	for _, c := range []struct {
		name string
		wasm []byte
		want string // "" = loads
	}{
		{"ours", importModule([3]string{ImportModule, "sched_seed", "func"}, [3]string{"wasi_snapshot_preview1", "fd_write", "func"}), ""},
		{"no imports", importModule(), ""},
		{"not wasm", []byte("nope"), ""},
		{"made-up module first", importModule([3]string{"nosuchmod", "f", "func"}, [3]string{ImportModule, "sched_seed", "func"}), `nosuchmod.f from host module "nosuchmod"`},
		{"made-up module last", importModule([3]string{"wasi_snapshot_preview1", "fd_write", "func"}, [3]string{ImportModule, "sched_seed", "func"}, [3]string{"nosuchmod", "g", "func"}), `nosuchmod.g from host module "nosuchmod"`},
		{"made-up module global", importModule([3]string{"nosuchmod", "v", "global"}), `host module "nosuchmod"`},
	} {
		err := checkImports(c.wasm)
		if c.want == "" {
			if err != nil {
				t.Errorf("%s: refused: %v", c.name, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: loaded, want refused", c.name)
			continue
		}
		for _, w := range []string{c.want, `it provides "` + ImportModule + `" and "wasi_snapshot_preview1"`, "rebuild the guest"} {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: %q lacks %q", c.name, err, w)
			}
		}
	}
	// Boundary rows on both accepted names: the name itself loads, and its
	// prefix and an extension of it are other modules, refused.
	for _, mod := range []string{ImportModule, "wasi_snapshot_preview1"} {
		for _, b := range []struct {
			mod   string
			loads bool
		}{{mod[:len(mod)-1], false}, {mod, true}, {mod + "x", false}} {
			err := checkImports(importModule([3]string{b.mod, "f", "func"}))
			switch {
			case b.loads && err != nil:
				t.Errorf("module %q: refused: %v", b.mod, err)
			case !b.loads && (err == nil || !strings.Contains(err.Error(), `host module "`+b.mod+`"`)):
				t.Errorf("module %q: %v, want the refusal naming it", b.mod, err)
			}
		}
	}
}

// TestRunRefusesForeignImportModule: Run (plain and Fast) and TakeSnapshot
// refuse a guest importing a made-up module before anything is set up, with
// checkImports' message.
func TestRunRefusesForeignImportModule(t *testing.T) {
	wasm := importModule([3]string{"nosuchmod", "f", "func"})
	for _, c := range []struct {
		name string
		fast bool
	}{{"plain", false}, {"fast", true}} {
		_, err := Run(wasm, Config{RunSpec: RunSpec{Nodes: 1, StopAt: 1}, Harness: Harness{Fast: c.fast}})
		if err == nil || !strings.Contains(err.Error(), `host module "nosuchmod"`) || !strings.Contains(err.Error(), "rebuild the guest") {
			t.Errorf("%s: Run = %v, want the import refusal", c.name, err)
		}
	}
	_, err := TakeSnapshot(wasm, Config{RunSpec: RunSpec{Nodes: 1, StopAt: time.Second, Branch: &Branch{At: time.Millisecond, Seed: 1}}, Harness: Harness{Fast: true}})
	if err == nil || !strings.Contains(err.Error(), `host module "nosuchmod"`) || !strings.Contains(err.Error(), "rebuild the guest") {
		t.Errorf("TakeSnapshot = %v, want the import refusal", err)
	}
}

// TestHostExports: the list TestWasmImportModule checks directives against
// is the builder's: it holds ImportModule's sched_seed and yield_seed and
// WASI's fd_write, and only the two modules.
func TestHostExports(t *testing.T) {
	ex, err := HostExports()
	if err != nil {
		t.Fatal(err)
	}
	if len(ex) != 2 {
		t.Fatalf("modules %v, want 2", ex)
	}
	for _, w := range [][2]string{{ImportModule, "sched_seed"}, {ImportModule, "yield_seed"}, {ImportModule, "sock_listen"}, {"wasi_snapshot_preview1", "fd_write"}} {
		if !slices.Contains(ex[w[0]], w[1]) {
			t.Errorf("%s.%s missing from %v", w[0], w[1], ex[w[0]])
		}
	}
}
