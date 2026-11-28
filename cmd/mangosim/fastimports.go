package main

import (
	"context"

	"go.escoza.com/mangosim/stdoverlay"

	"github.com/tetratelabs/wazero"
)

// fastImportNames returns the "module.name" of every function the wasm
// imports, read from its import section (wazero CompileModule), not from a
// byte search: a string literal, data segment or name-section entry that
// merely spells "sha256_block" is not an import.
func fastImportNames(wasm []byte) (map[string]bool, error) {
	ctx := context.Background()
	rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigInterpreter())
	defer rt.Close(ctx)
	cm, err := rt.CompileModule(ctx, wasm)
	if err != nil {
		return nil, err
	}
	got := map[string]bool{}
	for _, f := range cm.ImportedFunctions() {
		mod, name, _ := f.Import()
		got[mod+"."+name] = true
	}
	return got, nil
}

// fastApplied splits sha256 and crc32 by whether the wasm guest really
// imports their mangosim.* functions. A wasm that does not parse reports
// neither as used.
func fastApplied(wasm []byte) (used, missing []string) {
	imp, _ := fastImportNames(wasm)
	for _, f := range []struct {
		name string // short name appended to used or missing: "sha256", "crc32"
		imp  string // the mangosim.* import whose presence marks the fast path used
	}{{"sha256", "mangosim.sha256_block"}, {"crc32", "mangosim.crc32_update"}} {
		if imp[f.imp] {
			used = append(used, f.name)
		} else {
			missing = append(missing, f.name)
		}
	}
	return
}

// fastImports reports whether a wasm guest imports both fast-path functions
// (prebuilt guests too).
func fastImports(wasm []byte) bool {
	used, _ := fastApplied(wasm)
	return len(used) == 2
}

// netNote says how the guest's stock net package reaches the network: "simnet"
// when the wasm imports mangosim.sock_name (it was built with the stdoverlay net
// set, so net.Listen and net.Dial TCP, loopback included, go through the host
// and see MANGOSIM_FAULTS net faults), else "in-guest fake, no faults" (Go's own
// fake network on wasip1; only simnet sockets reach the host).
func netNote(wasm []byte) string {
	if imp, _ := fastImportNames(wasm); imp["mangosim.sock_name"] {
		return "simnet"
	}
	return "in-guest fake, no faults"
}

// wasmStdSets names the stdoverlay sets a wasm was built with, from its
// imports (fastImportNames; it needs the import section, not a byte search):
// a set is applied when the wasm imports any of the mangosim.* functions that
// identify the set (Set.Identify: imports only that set's replacements make,
// so mangosim.flock from mangosim/mmap or a compat overlay does not claim the
// syscall set). A set whose replaced package the program does not link
// imports nothing and reads as not applied. A wasm that does not parse
// reports none.
func wasmStdSets(imp map[string]bool) []string {
	var got []string
	for _, s := range stdoverlay.Sets {
		for _, name := range s.Identify() {
			if imp[name] {
				got = append(got, s.Name)
				break
			}
		}
	}
	return got
}

// hasExecSet reports whether a wasm with these imports can spawn child
// guests: it imports mangosim.proc_spawn, so it was built with the stdoverlay
// exec set.
func hasExecSet(imp map[string]bool) bool { return imp["mangosim.proc_spawn"] }
