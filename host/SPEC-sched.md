# host: run-queue scheduling (the sched set's host half)

Status: pilot spec (Code of Code section D, an experiment). Read this before
changing `host/sched.go` or anything that touches the sched stream; update it
in the same PR as any behaviour change. Design history:
the plan document. Measurements stay in `PERF.md`.

## Purpose

On wasm, Go's goroutine run queue is strict FIFO, so a seed never reorders
goroutines inside one node. The stdoverlay `sched` set (`stdoverlay/sched.go`)
patches the guest runtime so that the order is drawn from a seed; this file is
the host half. It supplies the seed and the mode through one import,
`mangosim.sched_seed`, parses and validates the mode name (`Config.Sched`), and
owns the stream the seed comes from. It must not change the trace of a guest
built without the set, and must not draw from any other stream.

This spec is about the run-queue order of goroutines inside a node. Which node
the host runs next (`Sim.schedRng`, stream key 1, drawn in `Sim.loop`) is part of
the sim loop and belongs to `SPEC-sim`; it appears here only where the two
streams must stay apart.

## Interface

- Mode names: `ParseSched(v) (Sched, error)` accepts `""` or
  `SchedRandom` ("random", the default), `SchedFIFO` ("fifo"), `pct:<d>`
  with `0 <= d <= SchedMaxDepth` (16), and `pct:<d>/<h>` with
  `1 <= d <= SchedMaxDepth` and `1 <= h < SchedCPSpan` (2^20), canonical
  decimal only. `Config.Sched` carries the name; `Config.sched()` wraps it
  with a `host: Config.Sched:` prefix. `Sched` is `{Mode, Depth, Span}`;
  `Span` is 0 for every mode but `pct:<d>/<h>`.
- Guest detection: `SchedMode(wasm) string` (in `wasmrw.go`) returns
  `SchedRandom` if the module imports the function `mangosim.sched_seed`, else `""`.
  `Header.Sched` records the mode for such a guest only (metadata).
- The imports: `Sim.installSched` registers `mangosim.sched_seed(out) -> 0`
  and `mangosim.sched_span() -> i32`; `Sim.schedSeedBytes() [16]byte` is
  the seed payload (seed u64, mode u32, depth u32, little endian);
  `Sim.schedSeed` and `Sim.schedSpan` are the wasm entries. The payload did
  not grow: a guest built before the span import still reads 16 bytes.
- Span: `checkSchedSpan` (called from `Sim.run` beside `checkCrashImport`)
  refuses `Span != 0` on a guest that does not import
  `mangosim.sched_span`, so an old guest never runs `pct:<d>/<h>` as
  `pct:<d>` silently.
- Mode constants reported to the guest: `schedModeFIFO` 0, `schedModeRandom` 1,
  `schedModePCT` 2.
- Swarm: `SwarmScheds` (draw order of the sched knob) and `SwarmModeSched`
  live in `swarm.go`; see `SPEC-swarm`.
- Callers outside the package validate with `ParseSched` before a run
  (`cmd/mangosim`, `raftguest/scenario`) and decline to apply a non-default mode to
  a guest where `SchedMode` is `""`.

## Invariants

1. **A guest without the set is unaffected.** It never imports `sched_seed`,
   so nothing here runs for it, no stream is drawn, and `Header.Sched` is absent
   (its trace files stay byte-identical). `defaultStd` is `fastpath,net,exec,syscall,cleanup` (`cmd/mangosim/env.go`);
   `sched` is opt-in. Tests: `TestHeaderSched`, `TestSchedModeImports`,
   `TestSwarmSchedNotAppliedWithoutSet` (`raftguest/scenario`),
   `TestCheckSchedMode` (`cmd/mangosim`).
2. **`sched_seed` is one draw of one stream.** Each call returns the next
   `Uint64` of PCG `(Config.Seed, schedChaosStream=4)` plus mode and depth. It
   writes no trace line, does not advance virtual time, and moves no other
   stream (node choice key 1, network key 2, node streams, disks, clock charge
   key 6, swarm keys 5 and 7). Test: `TestSchedSeedStream`.
3. **One sim-wide stream is enough.** The order of the guests' `sched_seed`
   calls is itself fixed by the seed, so the draws are reproducible. Key 4 is
   reserved here and must not be reused (listed in the comments of
   `clockcharge.go` and `swarm.go`). Test: `TestSwarmStreamIsOwn` checks the
   swarm side of the split.
4. **A mode has exactly one spelling.** `"pct:04"`, `"pct:+4"`, `"Random"`,
   `"pct:17"` and the like are refused, so a trace header, a replay line and a
   sweep ID cannot name one mode two ways. Test: `TestSchedMode`; callers:
   `TestSchedModeRejected`, `TestSweepRunIDSchedMode`.
5. **A bad mode is refused before any guest starts**, by `Run`,
   `TakeSnapshot` and `Snapshot.ForkWith`. Reaching `schedSeedBytes` with an
   unvalidated mode is a host bug and panics. Test: `TestSchedMode`.
6. **Branch and fork keep the stream.** A `Branch` re-seed restarts the stream
   at `(branch seed, 4)` (`applyBranch`); `clone` and snapshot restore give each
   copy its own copy of the stream at the same position. Test:
   `TestSchedSeedStream` (re-seed and clone parts); a real snapshot and its
   restores, `TestSchedSeedSnapshotRestore`.
7. **Header sched is metadata.** `Header.Diff` ignores it, because
   `GuestSHA256` already pins the guest variant; a non-default mode is
   replayed from the recorded args. Test: `TestHeaderSched`.
8. **The swarm sched knob has its own stream (7) and always draws once**,
   whether or not the mode is on, so turning it on shifts no other knob.
   Changing `SwarmScheds` or its order changes every sched-mode seed. Tests:
   `TestSwarmSchedIndependent`, `TestSwarmModesOn`, `TestSwarmDrawDeterministic`.
9. **`SchedMode` never panics on a truncated or non-wasm module**; it reads
   the import section only. Test: `TestSchedModeImports`.
10. **The span only narrows the draw; it never changes the default.**
    `pct:<d>/<h>` spreads the change points over the first h picks: the
    guest draws `e := rand % bitlen(h)`, `cp := 1<<e + rand % (1<<e)`,
    clamped to h. For `pct:<d>` the host reports `SchedCPSpan` (2^20), so
    `bitlen` is 21 and every existing run draws exactly what it did before.
    The span arrives through its own import, which draws nothing, so the
    default trace is unchanged. Tests: `TestSchedSpanPlacesChangePoints`,
    `TestSchedSpanRefusesOldGuest`, `TestParseSched`.
11. **An old guest is refused, never silently run at 2^20.** `Span != 0`
    on a guest without `mangosim.sched_span` is an error from `Sim.run`,
    before any side effect, naming the rebuild. Test:
    `TestSchedSpanRefusesOldGuest`.

Not covered by a test in this package: that a guest built with the set
actually follows the drawn order (the `host` test guest has no set). The guest
half is tested in `stdoverlay` (`TestSchedBuilds`, `TestFixSchedFailsClosed`,
`TestFixSchedInserts`); `hashcheck.sh` has a lane that builds the set (below).

## Determinism and trace obligations

- Streams: draws from `(Config.Seed, 4)` only, one `Uint64` per call, in the
  order the guests call. The guest keeps its own wyrand state seeded from the
  draw on its first pick with more than one runnable goroutine and refreshed
  every 4096 picks; the host does not see the picks. It draws from no other
  stream and `swarmSchedStream` (7) is a different PRNG.
- Trace: nothing is written. The call does not charge virtual time. The only
  record of the mode is `Header.Sched` (and `mangosim` report `sched:` metadata
  in `cmd/mangosim`), for sets-built guests.
- `hashcheck.sh` lanes kv 1-300, raft 1-60 and raft 1-12 at j=1 build guests
  without `sched`, so they prove the "unaffected without the set" half of
  invariant 1. The sched lane (`SCHED=N`, default 20 seeds) builds the kv guest
  with `-std fastpath,net,exec,syscall,sched`, runs it in `-schedmode fifo`
  and cmp's the hashes with the baseline's plain-guest ones (fifo keeps Go's
  order, so the set must be trace-neutral); it also checks random mode is the
  same at j=1 and j=J and differs from fifo (so the hook is exercised). The
  baseline host predates the set, so random mode has no baseline.
- Table order: `SwarmScheds` is a trace contract (invariant 8); the mode
  constants are the wire values the overlay reads and must not be renumbered
  without the overlay (`stdoverlay/_overlay/sched`) and its pin.
- Hot path: `sched_seed` is called about once per 4096 picks per guest, so it is
  off the per-event path; it uses `wrapProf` like other host imports.

## Non-goals

- Not a node scheduler: choosing which node runs next is the sim loop.
- Not a general scheduler plugin. Under B1/B2 there is one implementation
  (the overlay) and the modes are a closed enum plus the PCT depth; adding a
  policy needs a new mode value in both halves.
- Does not control guest goroutine preemption or timers (`preempt_test.go`
  concerns the host context and the spinning-guest stop, not run-queue order).
- Does not make a guest without the set honour `Config.Sched`; the flag is
  ignored there and the command layer warns or refuses.

## Covers

- `ParseSched`, `Sched`, `SchedMaxDepth`, `SchedCPSpan`, `SchedFIFO`,
  `SchedRandom`, `SchedMode`
- `schedChaosStream`, `schedModeFIFO`, `schedModeRandom`, `schedModePCT`
- `RunSpec.Sched`, `Header.Sched`
- `installSched`, `schedSeedBytes`, `schedSeed`, `schedSpan`, `sched`,
  `checkSchedSpan`
- `SwarmScheds`, `SwarmModeSched`
