package main

import (
	"path/filepath"
	"sync"

	"go.escoza.com/mangosim/host"
)

var (
	compilersMu sync.Mutex
	compilers   = map[string]*host.Compiler{}
)

// compilerFor is the host.Compiler for a -cache dir: nil when dir is "" (the
// run uses host.DefaultCompiler(), as before the flag existed), else one
// Compiler per directory for the life of the process. Every call with the
// same dir returns the same Compiler, so its idle runtimes and rewritten
// modules carry over from one run to the next: mangosim nightly replays several
// hits in one process and must not recompile the guest for each. It replaces
// host.UseCompileCacheDir, which swapped the process-wide default and so
// made every nil-Compiler run in the process depend on the last -cache seen.
//
// A Compiler whose dir was deleted or replaced since (host.Compiler.CacheDirOK)
// is not reused: its compiles would fail with ENOENT, so the call makes a new
// one, which creates the dir again. A run still holding the old one finishes
// on it (its compiled code is in memory).
//
// The Compiler is never retired: the process owns it until it exits.
func compilerFor(dir string) (*host.Compiler, error) {
	if dir == "" {
		return nil, nil
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	compilersMu.Lock()
	defer compilersMu.Unlock()
	if c := compilers[abs]; c != nil && c.CacheDirOK() {
		return c, nil
	} // else none yet, or its dir was deleted or replaced since: a new one makes the dir again
	c, err := host.NewCompiler(abs)
	if err != nil {
		return nil, err
	}
	compilers[abs] = c
	return c, nil
}
