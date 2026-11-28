package host

import (
	"context"
	"fmt"
	"sort"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

// ImportModule is the name of the host module this build provides beside
// wasi_snapshot_preview1: the module field of every //go:wasmimport
// directive in the guest shim and the overlay that is not a WASI one. Host
// code spells it only here (internal/codecheck TestWasmImportModule holds
// the directives to it).
const ImportModule = "mangosim"

// checkImports refuses a guest that imports from a module this build does
// not provide, before anything is set up: such a guest was built against
// another build's shim, and the run would otherwise fail inside wazero's
// instantiation with a message that does not say what to do. A module that
// does not parse passes; compiling it reports why.
func checkImports(wasm []byte) error {
	var err error
	eachImport(wasm, func(mod, name string, _ byte) bool {
		if mod == ImportModule || mod == wasi_snapshot_preview1.ModuleName {
			return true
		}
		err = fmt.Errorf("the guest imports %s.%s from host module %q, which this build does not provide (it provides %q and %q): rebuild the guest with this build", mod, name, mod, ImportModule, wasi_snapshot_preview1.ModuleName)
		return false
	})
	return err
}

// HostExports returns, for each host module this build provides, the sorted
// names of the functions it exports, as installHost builds them. It is the
// list a guest's imports are checked against (TestWasmImportModule).
func HostExports() (map[string][]string, error) {
	ctx := context.Background()
	rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigInterpreter())
	defer rt.Close(ctx)
	s := &Sim{rt: rt, ctx: ctx}
	if err := s.installHost(); err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, mod := range []string{ImportModule, wasi_snapshot_preview1.ModuleName} {
		m := rt.Module(mod)
		if m == nil {
			return nil, fmt.Errorf("host module %q was not instantiated", mod)
		}
		var names []string
		for name := range m.ExportedFunctionDefinitions() {
			names = append(names, name)
		}
		sort.Strings(names)
		out[mod] = names
	}
	return out, nil
}
