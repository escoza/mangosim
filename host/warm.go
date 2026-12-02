package host

// Warm runs the guest for one step on one node so the compiled module is
// cached before the sweep's workers start: the Nodes: 1, StopAt: 1 shape
// every judge host and sweep command warms up with. It carries only Fast and
// Compiler; a warm-up that sets more of Config (MemPages, GuestProf) changes
// which pool entry and compile cache the run lands in (poolKey), so that
// caller keeps its own host.Run. The module is hashed once per call
// (ModuleHashes).
func Warm(wasm []byte, fast bool, comp *Compiler) error {
	_, err := RunModule(loadModule(wasm), Config{RunSpec: RunSpec{Nodes: 1, StopAt: 1}, Harness: Harness{Fast: fast, Compiler: comp}})
	return err
}

// WarmModule is Warm of a Module made by Load: the same warm-up, and no hash
// (ModuleHashes).
//
// Experimental: as Module.
func WarmModule(m *Module, fast bool, comp *Compiler) error {
	_, err := RunModule(m, Config{RunSpec: RunSpec{Nodes: 1, StopAt: 1}, Harness: Harness{Fast: fast, Compiler: comp}})
	return err
}
