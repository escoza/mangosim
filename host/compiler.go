package host

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/experimental"
)

// ---- compiled module cache ----

// Compiler is the compile cache and the pool of ready runtimes as one value:
// wazero's compilation cache, the Fast rewrite of each module and the idle
// pooled runtimes, under one lock. A Config with Compiler nil uses
// DefaultCompiler(), the process-wide one. A caller (a test, say) that
// needs a cache of its own builds one with NewCompiler and sets
// Config.Compiler. The Compiler never changes a trace, only what is
// compiled again. Concrete on purpose (B1): one implementation and no test
// double (SPEC-compile.md).
type Compiler struct {
	mu       sync.Mutex              // guards the fields below; held across CompileModule, so compiles on one Compiler are serial
	cache    wazero.CompilationCache // compiled modules, shared by every non-profiled runtime this Compiler makes; a profiled compile runs on a cache of the profiler's own (profCacheFor)
	pool     map[string][]*pooled    // idle Fast runtimes by poolKey; an empty list means the next Fast run compiles
	rewrites map[[32]byte]*wasmInfo  // Fast rewrite (rewriteGoWasm) of a module by its sha256; only successes are kept
	retired  bool                    // replaced as the default by UseCompileCacheDir: put closes runtimes instead of pooling them
	compiles int                     // CompileModule calls made through this Compiler, a run's child modules included (Compiles)
	dir      string                  // the absolute, cleaned cache dir NewCompiler was given; "" = in memory (UseCompileCacheDir compares it)
	dirStat  []dirStamp              // dir and wazero's subdirs in it, stat'ed once wazero had made them; nil when dir is "". Never changes (CacheDirOK)
	// profCaches is one wazero compilation cache per profiler, by profiler id
	// (profCacheFor): every run and worker of that profiler shares one engine,
	// and no other profiler can reach it. A stopped profiler's entry is
	// dropped (dropProf), never closed (SPEC-compile.md, Non-goals).
	// nil is not a working value: NewCompiler and the defaultCompiler literal
	// are the only builders, and a &Compiler{} made any other way panics on
	// its first profiled compile (profCacheHeld assigns to the nil map).
	profCaches map[int64]wazero.CompilationCache
	// profCachesMade is the per-profiler caches made so far (profCacheFor);
	// like Compiles, it is the observation a test asserts one cache per
	// profiler with.
	profCachesMade int
}

// NewCompiler returns a Compiler with an empty pool. With dir "" compiled
// modules stay in memory; otherwise wazero keeps them in dir, so a new
// process skips the multi-second compile of a guest it has seen before.
func NewCompiler(dir string) (*Compiler, error) {
	cache := wazero.NewCompilationCache()
	if dir != "" {
		var err error
		if dir, err = filepath.Abs(dir); err != nil {
			return nil, err
		}
		if cache, err = wazero.NewCompilationCacheWithDir(dir); err != nil {
			return nil, err
		}
	}
	c := &Compiler{cache: cache, pool: map[string][]*pooled{}, rewrites: map[[32]byte]*wasmInfo{}, dir: dir,
		profCaches: map[int64]wazero.CompilationCache{}}
	if dir != "" {
		var err error
		if c.dirStat, err = stampCacheDir(dir); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// dirStamp is one directory a dir Compiler writes to, as NewCompiler found it.
type dirStamp struct {
	path string      // absolute path
	fi   os.FileInfo // os.Stat(path) in NewCompiler
}

// stampCacheDir stats dir and the subdirs wazero made in it for this build
// (named wazero-<version>-GOARCH-GOOS; other versions' dirs are included too,
// which at worst makes a Compiler be replaced for nothing).
func stampCacheDir(dir string) ([]dirStamp, error) {
	fi, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	stamps := []dirStamp{{dir, fi}}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	suffix := "-" + runtime.GOARCH + "-" + runtime.GOOS
	for _, e := range ents {
		if n := e.Name(); e.IsDir() && strings.HasPrefix(n, "wazero-") && strings.HasSuffix(n, suffix) {
			p := filepath.Join(dir, n)
			if fi, err = os.Stat(p); err != nil {
				return nil, err
			}
			stamps = append(stamps, dirStamp{p, fi})
		}
	}
	return stamps, nil
}

// CacheDirOK reports whether c can still write to its cache dir: true for an
// in-memory Compiler, and for a dir one when the dir and wazero's versioned
// subdir in it still exist and are the same directories NewCompiler found
// (os.SameFile against the stat taken then), not ones deleted or replaced
// since. wazero makes them only when the Compiler is made, so once one is
// gone every compile of a module not already in memory fails (ENOENT). A
// caller that reuses Compilers by dir (UseCompileCacheDir, cmd/mangosim's
// compilerFor) checks this and makes a new Compiler instead. It costs a
// stat per directory (usually two).
func (c *Compiler) CacheDirOK() bool {
	for _, d := range c.dirStat {
		fi, err := os.Stat(d.path)
		if err != nil || !fi.IsDir() || !os.SameFile(fi, d.fi) {
			return false
		}
	}
	return true
}

// CacheDir is the absolute, cleaned directory c keeps compiled modules in,
// "" for an in-memory Compiler. A caller that must say which it got (a first
// compile that failed on a dir Compiler falls back to an in-memory one and
// names the dir) reads it here, not off a second copy of the rule.
func (c *Compiler) CacheDir() string { return c.dir }

var (
	defaultMu       sync.Mutex                                       // guards defaultCompiler
	defaultCompiler = &Compiler{cache: wazero.NewCompilationCache(), // the process-wide Compiler; replaced only by UseCompileCacheDir
		pool: map[string][]*pooled{}, rewrites: map[[32]byte]*wasmInfo{}, profCaches: map[int64]wazero.CompilationCache{}}
)

// DefaultCompiler is the process-wide Compiler: the one a Config with
// Compiler nil uses.
func DefaultCompiler() *Compiler {
	defaultMu.Lock()
	defer defaultMu.Unlock()
	return defaultCompiler
}

// UseCompileCacheDir replaces the process-wide default Compiler with one
// that keeps compiled modules in dir (NewCompiler). It affects every later
// run in the process with Config.Compiler nil; runs with their own Compiler
// are unaffected. The old default's idle runtimes are closed, and a runtime
// still in use is closed when its run ends.
//
// Calling it again with the dir the default already has (the same path
// after Abs; "" for the in-memory default) does nothing: the pool and the
// cached rewrites stay, so a caller that sets its dir before every replay
// does not recompile each time. That holds only while the dir is still the
// one the default made (CacheDirOK): if it was deleted or replaced since,
// the call replaces the default as for a new dir, which makes the dir again.
//
// The old default's compilation cache is not closed. In wazero v1.12.0
// cache.Close unmaps nothing: it only drops the engine's maps of compiled
// modules, and a later compile on that cache then writes to a nil map and
// panics. A retired Compiler can still compile: a run that resolved it
// before the swap, a child module compiled mid-run (proc.go). Knowing that
// none is left would need a count of users on every path that reaches a
// Compiler. The cache is instead left to the garbage collector: wazero
// frees compiled code with finalizers once nothing references it, so not
// closing costs nothing past the last user.
func UseCompileCacheDir(dir string) error {
	if dir != "" {
		var err error
		if dir, err = filepath.Abs(dir); err != nil {
			return err
		}
	}
	defaultMu.Lock()
	if defaultCompiler.dir == dir && defaultCompiler.CacheDirOK() {
		defaultMu.Unlock()
		return nil
	}
	c, err := NewCompiler(dir)
	if err != nil {
		defaultMu.Unlock()
		return err
	}
	old := defaultCompiler
	defaultCompiler = c
	defaultMu.Unlock()
	old.retire() // outside defaultMu: it waits for old.mu, which a compile can hold for seconds
	return nil
}

// compiler is the Compiler a run of cfg uses.
func (cfg Config) compiler() *Compiler {
	if cfg.Compiler != nil {
		return cfg.Compiler
	}
	return DefaultCompiler()
}

// Compiles is how many times c has compiled a module for a run or a
// Precompile: a Fast run that found an idle runtime in the pool adds none,
// a Fast run that had to make a runtime adds one, and so does each non-Fast
// run and each child module a run compiles for exec (once per module per
// run). A test or a log can use it to see whether a step recompiled.
func (c *Compiler) Compiles() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.compiles
}

// retire closes c's idle runtimes and makes put close the rest. The
// per-profiler caches are dropped too (never closed; a run that resolved c
// before the swap can still compile on one it holds).
func (c *Compiler) retire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.retired = true
	for _, l := range c.pool {
		for _, e := range l {
			e.rt.Close(bgCtx)
		}
	}
	c.pool = map[string][]*pooled{}
	c.profCaches = map[int64]wazero.CompilationCache{}
}

// pooled is one ready Fast runtime: host modules installed, guest compiled.
type pooled struct {
	key  string                // poolKey it was made for
	rt   wazero.Runtime        // the runtime; closed, never pooled again, after a stopped or panicked run
	mod  wazero.CompiledModule // the compiled Fast image (info.stripped)
	info *wasmInfo             // the module's Fast rewrite, from the Compiler's rewrites
	sim  *Sim                  // the Sim the host functions are bound to; reset in place per run
	// prof is the profiler this entry's compiled module carries listeners of;
	// nil when the run was not profiled. Stop closes the entry (dropProf,
	// put) instead of leaving it pooled.
	prof *GuestProf
}

// poolKey is what a pooled runtime is reusable for: the module, and every
// option that changes how it is compiled or configured. A profiler enters by
// its id (-1 when there is none), never its address: a pooled entry's
// compiled module carries that profiler's listeners, and the allocator
// reuses a dead profiler's address, which would hand a new profiler a runtime
// instrumented for the old one.
func poolKey(info *wasmInfo, cfg Config) string {
	prof := int64(-1)
	if cfg.GuestProf != nil {
		prof = cfg.GuestProf.id
	}
	return fmt.Sprintf("%p/%v/%d/%d/%v", info, cfg.Interpreter, cfg.MemPages, prof, cfg.preempt())
}

// profCacheFor is the wazero compilation cache of a profiler-instrumented
// compile on c: never c.cache, whose engine is shared and keys a compiled
// module by its bytes and whether each function has a listener, not which
// listener (wasm.Module.AssignModuleID) — an in-memory hit hands the second
// profiler the first one's baked-in listeners, and it samples nothing, with
// no error (the TestGuestProf repeat flake). The hazard is per profiler, so
// the cache is too: ONE per profiler, made lazily here and keyed by the
// profiler's id, so every run and every parallel worker of that profiler
// shares one engine — its own listeners, one compile — and a different
// profiler can never reach it (a run of the same profiler on another
// Compiler takes a cache of its own there, same rule). With a cache dir the
// cache still uses the dir: a disk hit re-attaches the caller's listeners
// (engine_cache.go), so only the engine is per profiler, not the on-disk
// reuse across processes. Stop releases the entry (dropProf).
func (c *Compiler) profCacheFor(g *GuestProf) (wazero.CompilationCache, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.profCacheHeld(g)
}

// profCacheHeld is profCacheFor for a caller that already holds c.mu (get).
func (c *Compiler) profCacheHeld(g *GuestProf) (wazero.CompilationCache, error) {
	if !g.register(c) {
		// Stop has begun: the run still goes (its ticks never fire again; the
		// poller is dead) on a throwaway cache that no Stop has to release.
		return c.freshProfCache()
	}
	if pc, ok := c.profCaches[g.id]; ok {
		return pc, nil
	}
	pc, err := c.freshProfCache()
	if err != nil {
		return nil, err
	}
	c.profCaches[g.id] = pc
	c.profCachesMade++
	return pc, nil
}

// freshProfCache is a new wazero compilation cache over c's dir, if it has
// one, or in memory. Its error return is the one newRuntime and get can now
// report: wazero makes the dir, which fails once it is gone (CacheDirOK).
func (c *Compiler) freshProfCache() (wazero.CompilationCache, error) {
	if c.dir == "" {
		return wazero.NewCompilationCache(), nil
	}
	return wazero.NewCompilationCacheWithDir(c.dir)
}

// dropProf releases profiler g's state on c: its pooled runtimes are closed
// and its cache entry dropped — never closed (SPEC-compile.md, Non-goals) —
// so a process that creates and stops profilers in a row does not keep their
// engines alive. Called by GuestProf.Stop. (retire releases every profiler's
// cache entry too, by resetting profCaches itself; it never calls dropProf.)
func (c *Compiler) dropProf(g *GuestProf) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.profCaches, g.id)
	for key, l := range c.pool {
		n := 0
		for _, e := range l {
			if e.prof == g {
				e.rt.Close(bgCtx)
				continue
			}
			l[n] = e
			n++
		}
		if n == 0 {
			delete(c.pool, key)
		} else {
			c.pool[key] = l[:n]
		}
	}
}

// profCacheStats reports how many per-profiler caches c holds now and has
// made in total. Compiles counts CompileModule calls, which an engine hit
// does not distinguish; this is what a test uses to assert one profiler
// means one cache (TestGuestProfBounded).
func (c *Compiler) profCacheStats() (held, made int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.profCaches), c.profCachesMade
}

// getModule takes an idle runtime for m and cfg from the pool, or makes
// one. m is a Module already made (Load, or loadModule in the []byte forms):
// it is not hashed again here, whatever the seed count.
func (c *Compiler) getModule(m *Module, cfg Config) (*pooled, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	info, err := c.rewrite(m)
	if err != nil {
		return nil, err
	}
	key := poolKey(info, cfg)
	if l := c.pool[key]; len(l) > 0 {
		e := l[len(l)-1]
		c.pool[key] = l[:len(l)-1]
		return e, nil
	}
	ctx := context.Background()
	rc := runtimeConfig(cfg)
	var prof *GuestProf
	if cfg.GuestProf != nil {
		prof = cfg.GuestProf
		ctx = experimental.WithFunctionListenerFactory(ctx, cfg.GuestProf)
		pc, err := c.profCacheHeld(cfg.GuestProf)
		if err != nil {
			return nil, err
		}
		rc = rc.WithCompilationCache(pc)
	} else {
		rc = rc.WithCompilationCache(c.cache)
	}
	e := &pooled{key: key, info: info, sim: &Sim{ctx: ctx}, prof: prof}
	e.rt = wazero.NewRuntimeWithConfig(ctx, rc)
	e.sim.rt = e.rt
	if err := e.sim.installHost(); err != nil {
		return nil, err
	}
	c.compiles++
	if e.mod, err = compileGuest(ctx, e.rt, m, info); err != nil {
		return nil, err
	}
	return e, nil
}

// Module is a guest module as the host compiles it: the bytes, and their
// sha256. Load makes one from a private copy of the caller's bytes, so no
// write to the caller's slice after Load reaches the compile or the sum,
// and the entry points that take a Module (RunModule, PrecompileModule,
// WarmModule, NewModuleHeader, Compiler.FastErrModule) never hash it again:
// a process that runs many seeds of one Module hashes it once (ModuleHashes;
// TestExecHashesModuleOnce in cmd/mangosim). The []byte forms (Run,
// Precompile, Warm, NewHeader, Compiler.FastErr) make a Module per call
// without the copy and hash per call, so a caller not converted to Load is
// slower, never wrong. The zero value is not a Module: every Module entry
// point refuses one that loadModule did not make (checkModule).
// A record with no methods on purpose: other packages pass it through
// their signatures (Code of code B1, B4).
//
// Experimental: the once-per-process module hash of the exec-speed plan;
// marked experimental in SPEC-compile.md until a release lists it.
type Module struct {
	fixedBytes []byte   // the module to compile: Load's private copy, or the caller's slice for a []byte form (never written by the host); nil in the zero value
	fixedSum   [32]byte // sha256 of fixedBytes, taken in loadModule through moduleSum; zero = not made there (the zero value, or a sum set by hand)
}

// errNotLoaded refuses a Module that loadModule did not make (checkModule).
var errNotLoaded = errors.New("host: guest module not made by Load")

// errNilModule is the panic value of a Module entry point handed nil, a
// programmer error at the API boundary (R21), for the forms that return no
// error.
var errNilModule = errors.New("host: nil Module (not made by Load)")

// checkModule refuses a Module that loadModule did not make: nil, the zero
// value, or one whose fields were set by hand. Every Module entry point calls
// it before any side effect (R22): RunModule, PrecompileModule,
// Compiler.FastErrModule and NewModuleHeader (which panics with it), then
// (*Compiler).rewrite and compileGuest again, so a load path that skips the
// one hashing site fails before it compiles or writes a header.
func checkModule(m *Module) error {
	if m == nil || m.fixedSum == ([32]byte{}) {
		return errNotLoaded
	}
	return nil
}

// moduleHashes is the process-wide count of moduleSum's calls; read through
// ModuleHashes.
var moduleHashes atomic.Int64

// ModuleHashes is how many times this process has hashed a guest module
// whole (moduleSum). Process-wide, like Compiles. Every full-module sha256
// in host and cmd/mangosim goes through moduleSum (TestOneModuleHashSite):
// Load and each []byte entry point add one per call, a child image's key
// and its compile add one each (proc.go), and the Module entry points add
// none. A test or a log uses it to see whether a step hashed the module
// again (TestExecHashesModuleOnce in cmd/mangosim).
func ModuleHashes() int64 { return moduleHashes.Load() }

// moduleSum is the host's one sha256 of a whole guest module, counted
// (ModuleHashes). A hash of the module written anywhere else would sit
// outside the count, which TestOneModuleHashSite refuses. Not for a trace
// body, a file of the mount or the host executable: those are not modules
// and hash where they are.
func moduleSum(wasm []byte) [32]byte {
	moduleHashes.Add(1)
	return sha256.Sum256(wasm)
}

// Load makes the Module of wasm: one hash of it (ModuleHashes) and one copy
// of it, so a write to the caller's slice afterwards changes neither what
// compiles nor the header's guest_sha256 (TestModuleCopy). A process that
// runs the module many times loads it once and uses the Module entry points.
//
// Experimental: as Module.
func Load(wasm []byte) *Module {
	return loadModule(bytes.Clone(wasm))
}

// loadModule is Load without the copy: the one place a Module is made or
// its fields written (TestOneGuestCompileSite). The []byte entry points
// call it on the caller's slice, which the host never writes; Load calls it
// on the copy, so the sum is of the very bytes that compile.
func loadModule(wasm []byte) *Module {
	return &Module{fixedBytes: wasm, fixedSum: moduleSum(wasm)}
}

// compileGuest compiles a guest module on rt: m with runtime.growMemory
// watched (watchGrow, memgrow.go), or with fast its Fast form,
// fast.stripped, which rewrite made from the watched module. m must come
// from loadModule and fast from (*Compiler).rewrite of m; compileGuest
// refuses anything else, so neither raw bytes nor a rewrite of raw bytes
// compiles. It is the host's one CompileModule call for guests
// (TestOneGuestCompileSite).
func compileGuest(ctx context.Context, rt wazero.Runtime, m *Module, fast *wasmInfo) (wazero.CompiledModule, error) {
	if err := checkModule(m); err != nil {
		return nil, err
	}
	var b []byte
	if fast == nil {
		b, _ = watchGrow(m.fixedBytes)
	} else {
		if fast.fixedSum != m.fixedSum {
			return nil, errors.New("host: Fast module is not (*Compiler).rewrite of this Module")
		}
		b = fast.stripped
	}
	return rt.CompileModule(ctx, b)
}

// put returns e to the pool (or closes it if c is retired, or if the entry's
// profiler has stopped: nothing of a stopped profiler is pooled again).
func (c *Compiler) put(e *pooled) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.retired || (e.prof != nil && e.prof.isStopped()) {
		e.rt.Close(bgCtx)
		return
	}
	// Clearing the Sim below drops the lists closeLeftovers reads, so a run
	// must have closed its modules first (defer order in Sim.run). A module
	// left open would also make the pooled runtime refuse the next run's
	// names. Fail loudly rather than pool such a runtime.
	if name := e.sim.openModule(); name != "" {
		panic("host: Compiler.put before closeLeftovers: guest module " + name + " is still open")
	}
	// An idle runtime keeps only what makes it reusable: the host functions
	// bound to the Sim pointer, and the compiled module. Everything else in
	// the Sim is the last run's (its nodes, the guest memory they point to,
	// the simulated disks), which a pooled Sim would hold until the key's
	// next run replaces it: several GB after a run of a database test
	// (compat's bbolt). Run overwrites the whole Sim, ctx and rt included,
	// before it uses it, and nothing reads an idle Sim; ctx and rt stay only
	// because they are small and tie the Sim to the runtime it was built for.
	*e.sim = Sim{ctx: context.Background(), rt: e.sim.rt}
	c.pool[e.key] = append(c.pool[e.key], e)
}

// openModule is the name of a guest module the Sim's run left open on its
// runtime ("" if none): a node module, or a child module (childMods).
func (s *Sim) openModule() string {
	for name := range s.byName {
		if s.rt.Module(name) != nil {
			return name
		}
	}
	if len(s.procs.childMods) > 0 {
		return "(child module)"
	}
	return ""
}

// newRuntime is a runtime for cfg on c's compilation cache, or on the
// profiler's own cache when cfg profiles the guest (profCacheFor).
func (c *Compiler) newRuntime(ctx context.Context, cfg Config) (wazero.Runtime, error) {
	cache := c.cache
	if cfg.GuestProf != nil {
		pc, err := c.profCacheFor(cfg.GuestProf)
		if err != nil {
			return nil, err
		}
		cache = pc
	}
	return wazero.NewRuntimeWithConfig(ctx, runtimeConfig(cfg).WithCompilationCache(cache)), nil
}

// Precompile compiles wasm for runs of cfg (with cfg.Fast it also leaves a
// ready runtime in the pool of cfg's Compiler) without running anything:
// parallel workers do not all compile, and a guest that spins at start
// cannot hang it. The module is hashed once per call (ModuleHashes).
func Precompile(wasm []byte, cfg Config) error {
	return PrecompileModule(loadModule(wasm), cfg)
}

// PrecompileModule is Precompile of a Module made by Load: the same compile,
// and no hash (ModuleHashes).
//
// Experimental: as Module.
func PrecompileModule(m *Module, cfg Config) error {
	if err := checkModule(m); err != nil {
		return err
	}
	c := cfg.compiler()
	if !cfg.Fast {
		rt, err := c.newRuntime(bgCtx, cfg)
		if err != nil {
			return err
		}
		defer rt.Close(bgCtx)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.compiles++
		_, err = compileGuest(bgCtx, rt, m, nil)
		return err
	}
	e, err := c.getModule(m, cfg)
	if err != nil {
		return err
	}
	c.put(e)
	return nil
}
