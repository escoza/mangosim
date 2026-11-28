# host: the compile cache (`compiler.go`)

Spec draft for the `host.Compiler` sub-component (Code of Code §D pilot;
gap plan G2c).

## What it is
`Compiler` is one value holding everything a run reuses from earlier runs:
wazero's compilation cache, the Fast rewrite of each module (by sha256) and
the pool of idle Fast runtimes (by `poolKey`), under one mutex that is also
held across `CompileModule`.

## Surface
- `NewCompiler(dir)`: dir "" keeps compiled modules in memory; otherwise
  wazero keeps them in dir.
- `DefaultCompiler()`: the process-wide Compiler. `Config.Compiler` nil
  means this one.
- `UseCompileCacheDir(dir)`: process-wide. Replaces the default with
  `NewCompiler(dir)`. The old default's idle runtimes are closed, and a
  runtime still in use is closed when its run ends. A call naming the
  current default's (absolute) dir is a no-op: the pool and cache survive,
  unless the dir was deleted or replaced since (`CacheDirOK`, an
  `os.SameFile` check of the dir and of wazero's versioned subdir in it
  against the stats taken in `NewCompiler`); then the
  default is replaced as for a new dir, which makes the dir again.
- `Compiler.CacheDirOK()`: the dir still exists and is the one the Compiler
  set up. Reusers by dir (`UseCompileCacheDir`, cmd/mangosim's `compilerFor`)
  check it, because wazero creates the dir only once and later compiles
  into a deleted dir fail with ENOENT.
- `Config.Compiler`: the run's Compiler; nil changes nothing (R2).
- `Precompile(wasm, cfg)` and `CanFast(wasm)` use cfg's Compiler and the
  default, respectively.
- `Warm(wasm, fast, comp)` (`warm.go`): the one-step `Nodes: 1, StopAt: 1`
  run every sweep makes before its workers start, so the compiled module is
  cached. It carries only `Fast` and `Compiler`: a warm-up that sets more of
  `Config` (`MemPages`, `GuestProf`) lands in a different pool entry and
  compile cache (`poolKey`), so those callers keep their own `Run`.

## Invariants
- A Compiler never changes a trace, only what is compiled again (H1). The
  hashcheck covers the default; `TestCompilerNilIsDefault` covers a private
  Compiler against the default.
- A profiler-instrumented compile runs on a wazero cache of the profiler's
  own, never the Compiler's: wazero's engine keys a compiled module by its
  bytes and whether each function has a listener, not which listener
  (`wasm.Module.AssignModuleID`), so a shared engine would hand a second
  profiler the first one's baked-in listeners and it would sample nothing
  (`Compiler.profCacheFor`; `TestGuestProfRepeat`, `TestGuestProfRepeatTable`).
  The hazard is per profiler, so the cache is too: one per profiler, made
  lazily and keyed by the profiler's id, so every run and parallel worker of
  that profiler shares one engine and one compile, and no other profiler can
  reach it. With a cache dir the cache still uses the dir: a disk hit
  re-attaches the caller's listeners, so on-disk reuse across processes
  survives. `poolKey` names a profiler by its id (-1 when there is none),
  never its address: the allocator reuses a dead profiler's address.
- `GuestProf.Stop` releases the profiler's state on every Compiler it ran on:
  its pooled runtimes are closed (a runtime still in flight is closed by
  `put`) and its cache entry dropped (`Compiler.dropProf`; `retire` drops
  every profiler's), so a process that creates and stops profilers in a row
  does not keep their engines (`TestGuestProfBounded`). A dropped cache is
  never closed (Non-goals).
- A runtime from a stopped or panicked run is closed, never pooled.
- An idle pooled runtime holds nothing of its run. `put` resets the pooled
  `Sim` to `{ctx, rt}` (a database test's nodes and disks are several GB);
  `Sim.run` overwrites the whole `Sim` on the next use, so nothing reads the
  idle one. The reset drops the lists `closeLeftovers` reads, so a run closes
  its guest modules (`closeLeftovers`, deferred after the `put` defer, so it
  runs first) before `put`, and `put` panics if a module is still open.
  `TestPooledSimHoldsNothingOfItsRun`, `TestPoolPutRefusesRuntimeWithOpenModule`
  and `TestRunClosesLeftoversBeforePooling` cover it.
- A run resolves its Compiler once (`Sim.comp`); child modules compile under
  that Compiler's lock, so a `UseCompileCacheDir` mid-run cannot split one
  run across two Compilers.

## Non-goals
- No interface. `Compiler` is concrete on purpose (B1): there is one
  implementation and no test double; tests that need isolation build their
  own with `NewCompiler("")`.
- Retired Compilers are not closed. In wazero v1.12.0 `cache.Close` unmaps
  nothing: it drops the engine's maps of compiled modules, and a later
  compile on the closed cache (a run that resolved the old Compiler before
  the swap, or a child module compiled mid-run in proc.go) writes to a nil
  map and panics. Closing safely needs a user refcount for no gain. Idle
  runtimes are closed on retire (see Surface); the cache is left to the
  garbage collector, and wazero frees compiled code with finalizers once
  nothing references it.

## Callers
`cmd/mangosim` (`compilerFor(dir)`, memoized per absolute dir), `mangosim raftsim` (cmd/mangosim)
and `adapters/nats/cmd/natsim` pass `Config.Compiler` (via
`scenario.Options.Compiler`) and no longer call `UseCompileCacheDir`.
Commands that name the same `-cache` dir share one Compiler, so a nightly's
sweep, replays and shrinks compile the guest once. `Compiler.Compiles()`
counts CompileModule calls, child modules compiled for exec included, and
is how tests show it.
