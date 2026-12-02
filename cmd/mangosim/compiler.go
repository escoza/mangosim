package main

import (
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"sync"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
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
//
// Where a directory Compiler is made, the dir is trimmed first (host.TrimCacheDir:
// entries older than host.CacheTrimAge go, at most once a day). A trim that
// fails leaves old entries in place and nothing else changes: the cache still
// works, so the error is not the Compiler's.
func compilerFor(dir string) (*host.Compiler, error) {
	return compilerForMax(dir, host.CacheMaxBytes)
}

// compilerForMax is compilerFor with the trim's size cap (host.TrimCacheDir's
// maxBytes): exec reads it from MANGOSIM_CACHE_MAX (compilerForEnv), the -cache
// flags keep host.CacheMaxBytes.
func compilerForMax(dir string, maxBytes int64) (*host.Compiler, error) {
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
	_ = host.TrimCacheDir(abs, host.CacheTrimAge, maxBytes) // the dir exists now: the stamp can be written
	compilers[abs] = c
	return c, nil
}

// compilerForEnv is the Compiler of a process that runs guests by the
// MANGOSIM_CACHE rule (sim.CacheDir, the rule sim.Run follows, so the two
// cannot diverge): compilerFor of that dir, or for "off" an in-memory
// Compiler. Never nil: the builder of a run's host.Config (execHostConfig)
// takes a Compiler and refuses none, so a caller cannot fall back to the
// process default without saying so. A dir that cannot be resolved or opened
// is not an error: the process compiles in memory and says so once on
// stderr, as sim.Run does. The one error is a MANGOSIM_CACHE_MAX that is not
// a byte count of 1 or more (cacheMaxFrom): a usage error, before anything
// is compiled.
func compilerForEnv(getenv func(string) string, stderr io.Writer) (*host.Compiler, error) {
	maxBytes, err := cacheMaxFrom(getenv)
	if err != nil {
		return nil, err
	}
	dir, err := sim.CacheDirFrom(getenv)
	var c *host.Compiler
	if err == nil {
		c, err = compilerForMax(dir, maxBytes)
	}
	if err != nil {
		fmt.Fprintf(stderr, "mangosim: warning: no compile cache (%v); compiling in memory (set MANGOSIM_CACHE=off to silence)\n", err)
		c = nil
	}
	if c == nil { // MANGOSIM_CACHE=off, or the fallback above
		c, _ = host.NewCompiler("") // in memory: never fails
	}
	return c, nil
}

// cacheMaxFrom is the cache size cap from MANGOSIM_CACHE_MAX: unset is
// host.CacheMaxBytes; anything but a decimal byte count of 1 or more is an
// error (0 is not "no cap": there is none).
func cacheMaxFrom(getenv func(string) string) (int64, error) {
	s := getenv("MANGOSIM_CACHE_MAX")
	if s == "" {
		return host.CacheMaxBytes, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("MANGOSIM_CACHE_MAX=%q: want a byte count of 1 or more", s)
	}
	return n, nil
}
