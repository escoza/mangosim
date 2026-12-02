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
- `Compiler.CacheDir()`: the absolute dir the Compiler keeps compiled
  modules in, "" for an in-memory one. The one place a caller learns which
  it holds (cmd/mangosim's first-compile fallback names it).
- `Compiler.CanFast(wasm)` and `Compiler.FastErr(wasm)`: whether `Config.Fast`
  works for wasm and why not, with the rewrite kept in that Compiler, so a
  caller that then runs on it makes the rewrite once. Each hashes the module
  once per call (`ModuleHashes`); `Compiler.FastErrModule(m)` is the form for
  a Module.
- `TrimCacheDir(dir, maxAge, maxBytes)` (`compiler_trim.go`): deletes the
  entries older than maxAge from dir, then in each versioned subdirectory the
  oldest entries (mtime, then name) until the rest total at most maxBytes,
  never the newest one; at most once a day (a stamp file's mtime), and only
  inside wazero's versioned subdirectories of dir. maxBytes below 1 is an
  error. `CacheTrimAge` and `CacheMaxBytes` (2 GiB) are what cmd/mangosim
  passes (`MANGOSIM_CACHE_MAX` overrides the cap for exec). Called where a
  directory Compiler is made (`compilerFor`); `TestTrimCacheDirSize`.
- `Config.Compiler`: the run's Compiler; nil changes nothing (R2).
- `Precompile(wasm, cfg)` uses cfg's Compiler; `PrecompileModule(m, cfg)` is
  its form for a Module.
- `Warm(wasm, fast, comp)` (`warm.go`): the one-step `Nodes: 1, StopAt: 1`
  run every sweep makes before its workers start, so the compiled module is
  cached. It carries only `Fast` and `Compiler`: a warm-up that sets more of
  `Config` (`MemPages`, `GuestProf`) lands in a different pool entry and
  compile cache (`poolKey`), so those callers keep their own `Run`.
  `WarmModule(m, fast, comp)` is its form for a Module.
- `Module` and `Load(wasm)` (`compiler.go`) (EXPERIMENTAL, exec-speed plan PR 3):
  the guest module as the host compiles it, a private copy of the caller's
  bytes with their sha256, made once per process. The entry points that take
  one: `RunModule(m, cfg)` (`sim.go`), `PrecompileModule`, `WarmModule`,
  `NewModuleHeader(m, seed, args, model)` (`header.go`) and
  `Compiler.FastErrModule(m)`. The `[]byte` forms (`Run`, `Precompile`,
  `Warm`, `NewHeader`, `Compiler.FastErr`) make a Module per call without
  the copy and hash per call, so a caller not converted to `Load` is slower,
  never wrong. `Module` is a record with no methods (B1, B4): other packages
  pass it through their signatures.
- `ModuleHashes()`: process-wide, like `Compiles`: how many times this
  process hashed a guest module whole (`moduleSum`). A test or a log reads
  it to see whether a step hashed the module again.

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
- A directory Compiler never changes a trace: wazero keys an entry by the
  compiled bytes (the Fast rewrite's output for a Fast run), the listener
  flags and the termination flag, so every option that changes compilation
  is a different entry, and the other options are the run's (`poolKey`;
  `TestDirCompilerMatchesMemory`). The key is wazero's: a hash of the module
  bytes and the CPU features, under a subdirectory named for the wazero
  version (`wazero-<version>-GOARCH-GOOS`, the version also in each entry's
  header, a mismatch deleted as stale). Two guests on one dir are two entries
  (`TestDirCompilerTwoGuests`), and a header of another version is not served
  (`TestDirCompilerStaleVersion`, which also pins the subdirectory name). The
  Go version is not an input of the key and needs none: the entry is
  wazero's machine code for the module bytes, and the guest's toolchain is
  already part of those bytes; the host's Go toolchain builds wazero, whose
  version the subdirectory names. A process makes its first compile
  explicitly (`Precompile`) before any run: a damaged entry is an error of
  that compile, wazero does not delete the file, and the caller (cmd/mangosim
  `execFirstCompile`) then compiles in memory for the process and says so
  once. A module compiled mid-run has no such retry.

- One hashing site. Every sha256 of a whole guest module in host and
  cmd/mangosim is `moduleSum` (`compiler.go`), counted in `ModuleHashes`:
  `Load` and each []byte entry point add one per call, a child image's key
  and its compile add one each (`proc.go`), the Module entry points none.
  `TestOneModuleHashSite` (`module_test.go`) fails on any other `sha256.Sum256`
  or `sha256.New` in the non-test code of either package that is not one of
  its allowlisted rows with a reason (trace bodies, the host executable,
  bundle files, the mount, go.mod). `mangosim exec`, the replay and shrink of
  an exec trace, `sweep` and `sim.Run` load the module once:
  `TestExecHashesModuleOnce` (cmd/mangosim) asserts exactly one hash per exec
  process, whatever the seeds and J.
- The copy is what makes a Module exact: nothing outside host can write its
  bytes after the sum was taken, so a write to the caller's slice after
  `Load` changes neither what compiles nor `guest_sha256`
  (`TestModuleCopy`), while the []byte forms see it
  (`TestModuleBytesFormSeesChange`). The zero value and nil are refused by
  `checkModule` in every Module entry point, `NewModuleHeader` included,
  before any hash; `loadModule` is the one place a Module is
  made or its fields written (`TestOneGuestCompileSite`).
- `NewModuleHeader` gives the header `NewHeader` gives for the same bytes,
  byte for byte: `GuestSHA256` is `Load`'s sum
  (`TestModuleHeaderEqualsNewHeader`; hashcheck covers the raft guest).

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
`mangosim exec`, and the replay and shrink of an exec trace, resolve their
Compiler from `MANGOSIM_CACHE` by the rule `sim.Run` follows (`sim.CacheDir`,
through `compilerForEnv`), and every host config they build names it
(`execHostConfig` takes it as a required parameter); `TestExecCompileCacheCounts`
is the counting test.
