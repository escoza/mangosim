# host: the deterministic simulator (`host/`), index

Status: pilot spec (Code of Code section D, an experiment). Read this before
changing `host/`; update it in the same PR as any behaviour change. This is the
index: the sub-specs hold the invariants of the parts that have one, and this
file holds the package-wide ones and says which file does what.

## Purpose

`host` runs N `GOOS=wasip1` Go programs as wazero instances in one process,
deterministically: virtual time, seeded randomness, a simulated network and
disk with seeded faults, and a seeded scheduler that decides which instance runs
next (`sim.go:1-7`). It is the engine behind `sim`, `shard` and `mangosim run`.

## Sub-specs

| Spec | Part |
|---|---|
| `SPEC-sched.md` | run-queue scheduling, the host half of the stdoverlay `sched` set (`sched.go`) |
| `SPEC-compile.md` | the compiled-module cache (`compiler.go`) |
| `SPEC-mmap.md` | mmap and flock (`mmap.go`; reference `MMAP.md`) |
| `SPEC-netsched.md` | the message-order search `Config.NetSched` (`netsched.go`, the `latencyOp` hook) |
| `../stdoverlay/SPEC.md` | the guest half of the sets |
| `../compat/SPEC.md` | third-party source overlays |

Parts without a spec of their own are listed below with their files.

## Interface

Entry points: `Config` (`config.go`), `Result` (`sim.go`), `Run(wasm, cfg)`
(`sim.go`). `Config` embeds its two halves: `RunSpec` (`runspec.go`), the identity —
what can change the trace of a run that finishes — and `Harness`
(`harness.go`), bounds, observation and engine speed. Trace header: `Header`,
`NewHeader` (`header.go:187`),
`NewForkHeader` (`:118`), `HostVersion` (`:132`), `ReadTraceFile` (`:427`), and the methods
`Header.DiskModel` (`:363`), `Header.CheckStreams` (`:245`), `Diff` (`:476`), `DiffSplit` (`:503`) and
`HostChange` (`:532`).

Files, by responsibility:

| Files | Part |
|---|---|
| `sim.go` | the package doc, the run loop, `Result`, the trace writer (`tracef`), `newRand`, the finals hash (`fnv`, `finals`) |
| `config.go` | `Config` and its check (`Config.check`, `checkForkAdjust`, `checkPlan`), `NetConfig`, `CloseMode`, the fault and partition knobs (`Partition`, `Kill`, `Pause`, `ClockStep`, `SlowDisk`, `SlowIO`, `DiskFault`), a run's exit code and errors (`UnsupportedExit`, `Unsupported`, the unimplemented call that ended a guest; `ErrStopped`, `ErrWallLimit`), `File` (one `Config.Files` entry) |
| `state.go` | the sim state: `Sim`, `nodeState`, `node`, `endpoint`, the sub tags (`subDisk`, `subSpin`, `sub`), `fdEntry`, `listener` |
| `event.go` | the event queue: `evKind`, `event`, `evHeap`, `Sim.push`, `Sim.repush`, `Sim.fire` |
| `node.go` | the node lifecycle (`Sim.spawn`, `node.main`, `node.exited`, `Sim.terminate`, `Sim.kill`, `Sim.dieKilled`, `Sim.releaseFDs`, `node.alloc`) and guest stdout (`node.writeOut`, `node.flushOut`) |
| `tcp.go` | the simulated TCP network: cuts, latency, holds and drops, dial and handshake, send and close, retransmits, RSTs (`Sim.cut` through `Sim.closeListener`) |
| `wasi.go`, `fs.go` | WASI preview 1 functions and errnos; the per-node simulated disk's file calls |
| `mmap.go` | mmap, munmap, msync, flock (`SPEC-mmap.md`) |
| `memcap.go` | the per-instance memory allocator of `Config.MemPages`: on-demand growth, the cap, `Result.MemCapHit` and `Result.PeakMemPages` (invariant 7) |
| `memgrow.go` | the memory.grow watch: the Go runtime's `growMemory` reports a refused grow, so `Result.MemCapHit` also names a grow wazero's own 65536-page limit refused (invariant 7) |
| `loopback.go`, `udp.go` | TCP sockets on 127.0.0.1 for the stock `net` package; UDP datagrams |
| `proc.go` | `os/exec` as child guests of the same node |
| `xsys.go` | the calls of the `golang.org/x/sys/unix` overlay that are not otherwise implemented |
| `sched.go`, `fastpath.go` | the host halves of the `sched` set and of the SHA-256 / CRC-32 fast paths |
| `faults.go`, `mix.go`, `plan.go`, `faultkinds.go`, `arm.go` | random fault drawing and weights (`FaultMix`, `ParseMix`); explicit fault plans; the fault-kind table `faultKinds` (one row per kind the seeded draw picks, in genFaults' append-only draw order: kind, -mix name, weight field, disk flag, gen, apply, validate, describe — `TestFaultKindsTable`); arming of per-op faults until a window opens |
| `swarm.go` | per-seed swarm configuration (Q6): fault rates, mix weights |
| `liveness.go` | the liveness phase (K5, `Config.Liveness`, `Plan.Liveness`): at `At` heal a quorum core (drawn from its own stream `livenessStream`, or pinned) and make every non-core fault permanent; trace lines `LIVENESS core=.. client=.. at .. bound ..` and, only when a core-to-core direction has a partition-imposed arrival floor after `At` (a held segment, or a `-partdrop` resend due), `LIVENESS clear at T (core links clear)` (`LivenessClearLine`, read by the checker as the window start) — never from a FIN hold, a gone endpoint (reset, RST sent, `-partdrop` give-up) or a gone peer (dead, powered off, or its socket left the owner's fd table — a queued unaccepted end counts as live, an accepted one only while its fd is open); off, no event, draw or trace line |
| `supervisor.go` | the supervisor restart (`Config.Supervisor`, `Plan.Supervisor`, scenario `-restart-on-exit`): a server whose main guest exits by itself with a code other than 0 and 137 restarts `Delay` later, at most `Max` times per server — over the run while `Interval` is 0, else inside one fixed window of `Interval` virtual time opened by the first counted exit, a later exit strictly after `begin+Interval` opening a new one (only the boundary is systemd's, `ratelimit_below`'s — an exit exactly at `begin+Interval` is still inside the old window; the rest deviates from `StartLimitIntervalSec`/`StartLimitBurst`: the first window opens at the first counted exit, not the unit's first start, and `Max` counts restarts, while `StartLimitBurst` counts starts including the first; counted on the `Sim`, copied by a snapshot), only if the incarnation that exited is still the node's latest and dead when the restart fires (`event.supInc`); not a host kill or power loss, a forked child, the client, or a non-core server once a liveness phase started; trace line `SUPERVISOR restart n<id> inc=<inc> after <delay> exit=<code>` (the restart is scheduled, not necessarily spawned: a plan restart inside the delay makes the event a no-op, and the line still counts against `Max`); off, no event, draw or trace line |
| `pick.go` | disk picks (`Config.DiskPicks`, `-faultpick`, plan kind `disk-pick`): one disk op, numbered on its disk from creation, returns ok, EIO or ENOSPC instead of its drawn outcome, with the draws as without it (`disk.FS.SetPicks`); a pick wins over an `Arm` plan and the forced (Min) fault; `Result.DiskFaults` lists each injected disk error with the pick that names it; nil picks, no change |
| `nettime.go` | the silent power loss (D11, `NetConfig.PowerLoss`, `NetConfig.KeepAlive`): a powered-off host sends nothing; the peers' Linux/Go TCP timers (keepalive, data retransmit, SYN retransmit) run as chains of `evTimer`/`evSYN` events and end in `ETIMEDOUT`, or in an RST or connect once the host restarted; the timing constants with their claim ids; a host is off when its current incarnation lost power (`stillOff`), whichever incarnation a socket, SYN or timer belongs to; a keepalive probe or data retransmit across a partition cut in either direction is lost, like a SYN retransmit |
| `netsched.go` | the message-order search (`Config.NetSched`, `SPEC-netsched.md`): per-node-pair latency priorities with d-1 change points; off, no stream, draw or trace line |
| `streams.go` | the random-stream registry |
| `clockcharge.go` | validation of `Config.ClockCharge` |
| `clockphase.go` | `Config.ClockPhase`: the realtime phase, drawn once at init from its own PCG (Seed, `clockPhaseStream`), and `realBase`, the one reader of `epoch` (`TestEpochOnlyInRealBase`); off, no draw and realtime starts at `epoch` |
| `spinyield.go` | `Config.SpinYield`: a spin wait after every 1024 host calls without a real block; the host-wait check that defers a branch point (`hostWaiting`, `deferBranch`, `HostWaitError`); off, no wait, draw or trace line |
| `snapshot.go` | snapshot and fork of a whole simulation (`Config.Fast`) |
| `compiler.go`, `wasmrw.go` | the compiled-module cache; the rewriter for the fast instantiation path |
| `warm.go` | `Warm(wasm, fast, comp)`: the one-step run that caches the compiled guest before a sweep's workers start (`SPEC-compile.md`) |
| `header.go` | the trace header and its diff |
| `prof.go`, `guestprof.go`, `wakes.go`, `cputime_*.go` | wall-time accounting, the guest wasm sampling profiler, wake statistics, process CPU time (all opt-in through `Config`) |

## Invariants

1. **Exactly one instance executes at any moment, and an instance yields only
   when it blocks in `poll_oneoff`** (every goroutine in that guest parked), so
   a guest run is a function of the values the host returns from its imports
   (`sim.go:3-7`). Test: `TestSameSeedSameTrace` (`host_test.go`). The
   exceptions are the host waits, where the host parks the whole guest inside
   an import: a sub with one of these tags is the node's only sub.

   | tag | wait | woken by | clock steps | snapshot |
   |---|---|---|---|---|
   | `subDisk` (3) | fsync latency (`hostWait`, `fs.go`) | its deadline (`sub.timed`) | not shifted | the branch point waits for it to end (`deferBranch`; `Snapshot.Waited`) |
   | `subProc` (4) | `proc_wait` on a child (`proc.go`) | the child's exit | n/a | refused (children) |
   | `subSpin` (5) | `Config.SpinYield` (`hostWait`, `spinyield.go`) | its deadline (`sub.timed`) | not shifted | the branch point waits for it to end (`deferBranch`; `Snapshot.Waited`) |

   With `Config.SpinYield` on, a node also yields after every 1024 host
   calls without a real block (`poll_oneoff` blocking, a host wait), traced
   `spinyield <d>`. The count depends only on the node's host-call sequence.
   The fastpath imports (`fastpath.Imports`) are not counted, so a guest
   built with the overlay keeps the trace of one built without it
   (fastpath/SPEC.md invariant 2; `TestSpinYieldFastpathSameTrace`).
   Tests: `spinyield_test.go`.
2. **Every generator has its own registered stream.** One stream can serve
   several draw sites; `netStream` serves the message delays (latency jitter
   and the slow coin), each per-operation network coin has its own (14 to 19:
   the TCP drop, loss and reset coins, the UDP loss, reorder and dup coins;
   each draws only while its probability is above 0), and the fault plan has
   two of its own: `faultPlanStream` (12) for the timed plan
   (`planRandom`, `GeneratePlan`; a plan run draws nothing from it) and
   `legacyPlanStream` (13) for the kv harness's random partitions and kills
   (`planFaults`). Each PCG is
   `rand.NewPCG(key, stream)` with the stream from `streams.go`. Two consumers
   on one (key, stream) pair would draw the same numbers and change traces
   silently, so the registry is checked: `TestStreamsDisjoint`,
   `TestStreamLiterals` (call sites), `TestStreamChecksCatchMutations`, and
   `TestStreamsGolden` pins the values. A new draw takes a new stream in
   `streams.go`, whose const block (`streams.go:26-42`) is the list of current keys.
   `StreamLayout` (`streams.go`) names the whole table of consumers: 1, the
   layout of every 0.1.x release (the plan drew from `netStream`), 2 when the
   plan moved to streams 12 and 13, 3 since the network coins moved to
   streams 14 to 19. A change that moves a draw from one stream
   to another bumps it; a new consumer on a stream of its own moves no other
   draw and does not. `TestStreamsGolden` pins the value,
   `TestStreamLayoutGolden` pins trace hashes per layout
   (`testdata/streamlayout/<N>.txt`, never rewritten), and
   `TestNoPlanDrawKeepsLayout1` holds layout 2's promise: a run with no plan
   draw and every coin probability 0 is its layout 1 run byte for byte.
   `TestCoinOffKeepsDelays` (`coinstreams_test.go`) holds layout 3's: a run
   with every coin probability 0 is its layout 2 run, and a coin turned on
   leaves the run as it was up to the coin's first fault. `TestPlanDrawLeavesNetStream`,
   `TestFaultCountPrefix`, `TestFaultsOffKeepsDelays` and
   `TestRemoveOneFaultKeepsDelays` (`planstreams_test.go`) hold that planning
   moves no other stream.
3. **A trace says which build wrote it, and a replay compares.** The header
   holds the guest sha256, host revision, Go version, seed and args
   (`header.go:22-86`), and the run's disk model in `disk`
   (`disk.Model.String()`, "ext4+linux"; `:85`), which `NewHeader` takes from
   every caller (no default). A trace written before the field has none, and
   `DiskModel` (`:197`) reads an absent field as `disk.Strict`, never
   `disk.DefaultModel`: a replay seeds that model and then applies the
   recorded args (the plan's, then the trace's), so a model flag recorded
   there wins, as it did in the run. `ReadTraceFile` refuses a header whose
   `disk` is not a model name (`:227-240`, fail closed). `DiffSplit` makes a
   different guest, fork or recorded disk model a hard difference (replay is
   meaningless) and a different host or Go a soft one (replay may go on and
   must report whether the trace matched, `:272-295`). `Diff` lists guest,
   host, Go, fork and a recorded disk model. An absent `disk` is not
   compared (`diskDiff`, `:209`): the old trace's args name its model, and
   the replay re-derives it from them. The field is part of the header line
   only; the trace body and its sha256 do not change (R15: no baseline bump).
   Tests: `TestHeaderMismatch`, `TestHeaderSched`, `TestHeaderUDPMark`,
   `TestForkHeaderRoundTrip`, `TestHeaderAbsentModelIsStrict`,
   `TestHeaderDiskRoundTrip`, `TestHeaderBadDiskRefused`,
   `TestHeaderDiffDisk`; every writer's header round-trips through its
   replay site: `TestHeaderWritersRoundTrip`, `TestExecReplayRecordedModel`
   (cmd/mangosim), `TestRaftsimReplayDiskModel` (internal/raftcmd),
   `TestReplayRecordedDiskModel` (sim).

   **A reader refuses a file from a newer release.** The header's `version`
   key is absent at version 1 (`Header.Version`); `Marshal` writes the
   highest `since` of the hard keys the header uses (`headerKeys`, one row
   per JSON key) and nothing at 1, so a version 1 header keeps its bytes.
   `ReadTraceFile` calls `CheckTraceVersion` right after the prefix check,
   before the full decode and the disk model check: a header version above
   `HeaderVersion`, or an embedded plan version above `maxPlanVersion` (the
   highest plan version this release reads), is "recorded by a newer
   mangosim" and names the recording host; a negative header version is a
   bad header. `ParsePlan` reads `format` and `version` loosely first and
   refuses a plan of this format above `maxPlanVersion` as "written by a
   newer mangosim" before the strict decode, so a newer plan's new keys are
   not reported as unknown fields. Tests: `TestTraceVersionRows`,
   `TestPlanVersionRows`, `TestHeaderMarshalVersion`, `TestHeaderVersionFunc`,
   `TestHeaderKeysTable`, `TestPlanParseVersions`.

   **A rerun refuses a trace of another stream layout; a view shows it.**
   `streams` is the since-2 hard key (`Header.Streams`, `header.go:35`): the
   random-stream layout the run drew with (`StreamLayout`), 1 for every
   0.1.x release, in which the fault plan draws from `netStream` together
   with the message delays, 2 for main between the two stream changes (the
   plan on its own streams, never released), and 3 for this one. Absent or 0 reads as layout
   1; every writer sets it (`NewHeader`, the exec writer), so every header
   this release writes is version 2 (`TestHeaderMarshalVersion`).
   `ReadTraceFile(b, use)` takes the use, a struct with one unexported field
   (R1): outside package `host` the only uses are `TraceForRerun`,
   `TraceForView` and the zero `TraceUse{}`, which `ReadTraceFile` refuses
   with an error, so a caller cannot forge or forget the use
   (`TestTraceUseConstructors`, R30, pins that nothing in `host` builds
   another). `TraceForRerun` (a replay, a shrink, a resume, a report) runs
   `Header.CheckStreams` after
   the version and disk model checks and before the body check, and refuses
   another layout with the release to replay it with; no flag goes ahead,
   since the same seed gives another run at another layout. `TraceForView`
   (serve, which shows a bundle and runs nothing) skips it. A negative
   `streams` is a bad header for either use. `traceViewSites`
   (`traceuse_test.go`) lists the sites that may name `TraceForView` and
   `TestTraceHeadersDecodeChecked` (cmd/mangosim) the funcs that may read a
   trace file. Tests: `TestTraceStreamsRows`, `TestTraceForViewSites`,
   `TestTraceForViewSitesCatchMutations`, `TestTraceUseConstructors`,
   `TestTraceUseConstructorsCatchMutations`. The embedded plan's version is
   bounded by `maxPlanVersion` (`TestEmbeddedPlanBound`).
   `ParsePlan` returns the plan, a `PlanNote` and the error. The note says
   what a run of the plan here does and how to replay that run
   (`PlanNoteV1`); it is "" except for a version 1 plan (`planNote`), so
   this host, which writes version 3 and reads 1 to 3, notes every version 1
   plan and nothing else: a version 2 plan is a recorded run too, and keeps
   the SYN and FIN drops its seed drew, which its op faults do not decide
   (`Arm.OpsVersion` below `ctlPlanVersion`, `armCtl`). Every caller keeps
   the note and prints it before the plan runs. A record this host writes of
   a run that replayed a plan (`opPlan` in cmd/mangosim, raftsim's
   `-faultsout` file and trace header) carries `RecordVersion` of the plan's
   version: the lowest version that replays the record to the run's trace
   and is not version 1, whose replay would print the note about a record
   this host wrote; so a version 1 plan's record is version 2, and a later
   plan's is at its own version. Tests: `TestPlanNote`, `TestRecordVersion`,
   `TestParsePlanNoteHandled`, `TestParsePlanNoteHandledCatchMutations`,
   `TestArmCtlOldPlan`.
   The host field is `HostVersion()`, the first source that is set, in this
   order (`hostVersion`, `header.go:248`): the linked-in `BuildRev`; the vcs
   revision from the build info, `+dirty` when modified (a checkout build);
   the main module's version from the build info, a release or
   pseudo-version, never `""` or `(devel)` (a `go install <module>@<version>`
   binary, which has no vcs revision); else `exe:` and a digest of the
   executable. A build with a `BuildRev` or a vcs revision records what it
   did before the module version was a source. A checkout build at a tag
   keeps its revision even when Go stamps a clean release version: a local
   tag can name any commit, and the revision is what tells two such builds
   apart. Test: `TestHostVersionOrder`.
4. **A fork is equivalent to a fresh run.** `Config.Fast` snapshots; a forked
   child run equals the run from scratch with the same seed (keep and reseed
   forms). Tests: `TestForkKeepEqualsFresh`, `TestForkReseedEqualsFresh`
   (`snapshot_test.go`). A snapshot refuses writable mmap mappings
   (`SPEC-mmap.md`). The branch point (`Branch`, `branchDue` at the top of
   `Sim.loop`, the one place a branch fires or a snapshot is taken) is the
   first scheduler point at or after `At` with no node booting and no live
   node in a host wait, so a fresh run with `Branch`, `TakeSnapshot` and a
   fork agree on it, inside a wait too, and asking for that point again
   gives the same point. The first deferral by a wait is recorded
   (`Snapshot.Waited`: the first waiter in node order and the first point);
   a run that ends while still deferred makes `TakeSnapshot` return a
   `*HostWaitError` that `Is(ErrNoBranchPoint)`. `snapshot()` keeps its
   refusal of a waiting node as a fail-closed guard. Tests:
   `TestBranchPointSkipsHostWait`, `TestForkEqualsFreshAcrossHostWait`,
   `TestBranchPointIdempotent`, `TestBranchPointWaitToEnd`,
   `TestHostWaitingTable` (every order of its node sets:
   `TestHostWaitingPermutations`), `TestBranchPointReportsFirstWaiter`,
   `TestBranchPointRestartThenWait`, and `TestBranchWaitRecordNotPooled`
   (a run on a pooled Sim reports its own record, never the earlier run's)
   (`branchwait_test.go`).
5. **A host change that must not change traces is checked by hashcheck.**
   `../hashcheck.sh` compares per-seed trace hashes of this tree with a
   baseline git ref (default origin/main) and requires them cmp-equal;
   `../hashcheck-fastpath.sh` does so across base, fastpath off and on, and
   pins raft seed 1. `../hashcheck-cachetest.sh` tests the baseline cache of
   `hashcheck.sh`. A change to any draw, ordering, virtual-time charge or trace
   line moves the hashes; a PR that does so on purpose says so and why.
6. **Wall-clock measurements stay on the host side.** `Result.Wall` and
   `Result.Compile` (`sim.go`) and the opt-in profilers (`Config.Prof`,
   `prof.go:3`; `guestprof.go`; `Config.Wakes`, `wakes.go:3`) measure the host
   and are fields of the host's `Result`, not inputs of a guest.
7. **The guest memory cap is a host bound, reported, never traced.**
   `Config.MemPages` (0 = wazero's 4 GiB) caps every guest instance's
   linear memory and preallocates nothing: each instance gets its own
   `capAlloc` (`memcap.go`), which grows the memory on demand (the host
   buffer's capacity at least doubles when a grow outruns it, never past
   the cap, and the bytes it exposes are zero; the cap, the hit and the
   peak count the length, never that headroom: `TestCapMemGrow`) and refuses a
   grow past the cap (a guest that grows to exactly the cap runs as
   uncapped: `TestMemCapBoundary`). A refusal is the same failed
   `memory.grow` wazero's own limit gives, so no trace changes below the
   cap (`TestMemPagesTraceInvariant`, hashcheck); it marks the
   incarnation, and `Result.MemCapHit` names every capped incarnation in
   exit order (`TestMemCapHitExact`, `TestMemCapRunTotals`, forks:
   `TestMemCapHitFork`). wazero itself refuses a grow past 65536 pages
   (a Go module declares no maximum) before the allocator sees it, so at
   the default cap the hit comes from the watched `runtime.growMemory`
   (`memgrow.go`): its body moves into a new function that sets an exported
   global when `memory.grow` returns -1, every other function body keeps
   its offset and index, and `exited` reads the global. -1 means refused,
   and with no declared maximum a refusal means past the bound, so the
   record is exact; a module the rewrite does not fit runs unchanged and
   its refusal goes unrecorded (`TestMemCapDefaultJump`; the creep to
   the bound, `TestMemCapDefaultBound`, runs with `MANGOSIM_MEMCAP_BIG=1`;
   `TestWatchGrowFits`). `Result.PeakMemPages` is the largest memory any
   instance of the run reached (`TestMemCapRunTotals`). Both are metadata,
   outside the trace (H1, R15). A module whose declared minimum is past the
   cap is refused at instantiation with an error naming the memory, its
   minimum and the cap, and `Result.MemCapHit` names that incarnation too,
   so a cap that ended a guest before it ran is reported like a refused
   grow (`TestMemCapStartRefused`). The class a target
   records for a hit is `shard.MemCapReasons` (inconclusive, never clean;
   `shard/SPEC.md` item 6). An exited incarnation's node drops its closed
   module and its last mmap memory (`node.mod`, `node.mmem`) after it has
   pulled its writable mappings into the page cache, so a dead
   incarnation's memory is garbage while the run goes on
   (`TestExitedIncarnationReleased`, `TestExitedPullsBeforeRelease`).

## Determinism and trace obligations

- The per-part specs list their stream keys and trace lines. Package-wide: a new
  trace line, a changed line format, a new draw or a changed charge of virtual
  time changes golden traces and the hashcheck hashes; it needs the stream
  registry updated and a note in the PR.
- Anything iterated in a map must be sorted before it affects a draw, a trace
  line or an order of wake-ups.
- `Config.Watchdog` (`watchdog.go`) off (the default) starts no goroutine,
  derives no context and locks no thread (`TestWatchdogOffNoSampler`,
  `TestWatchdogThreadLockOnlyArmed`). Armed, its sampler goroutine never
  draws, writes the trace or moves virtual time: it reads the step in flight
  through two atomics `step` sets around the guest's turn, and its only
  action is to cancel the run's child of `Config.Ctx` with a cause, which
  stops the run like `Config.Ctx` does. A run that finishes has the same
  trace armed or not (`TestWatchdogSameHash`, against the
  `TestSimnetUnchanged` golden, also with a 1 ms sampler; hashcheck). It
  trips only when one step was in flight for `Watchdog` of wall time
  without yielding control back to the scheduler and the step's own OS
  thread had at least half of the window as CPU (`watchdogVerdict`). The
  step's thread is the node's guest goroutine (`node.main`,
  `node.mainRestore`), which runs the guest and every host import handler
  and which an armed run locks to its OS thread (`node.bindThread`,
  `TestWatchdogBindThreadPins`); the sampler reads that thread's CPU clock
  (`threadCPU`, `clock_gettime` on the per-thread clockid) of the node in
  flight (`TestWatchdogReadsStepNodeClock`). So a step blocked in the host
  never trips while other goroutines of the process burn CPU
  (`TestWatchdogBlockedStepOtherCPU`), and several runs in one process do
  not count each other's work. A step whose goroutine has not recorded its
  thread yet is not judged (`TestWatchdogUnboundStepNotJudged`), and a
  fork's nodes start unbound (`TestWatchdogForkClearsThread`). Host-side
  sections inside the step leave and re-enter the window instead
  (`hostSection`; a child-module compile and its lock wait, `proc.go`
  resolveExe: `TestWatchdogChildCompileExcluded`), so host work is never
  judged as the guest's. A window under the CPU share is starved, not a
  trip: the window resets without diluting the next one
  (`TestWatchdogWindowResetsAfterStarved`), the note about the last starved
  window belongs to the step in flight
  (`TestWatchdogStarvedNoteClearedOnStepChange`), and `Config.Ctx` stays
  the bound. The guard is never silently off: where the per-thread clock
  cannot be read (not Linux, or `clock_gettime` fails) an armed `Run`,
  `TakeSnapshot` or `ForkWith` is refused with `ErrWatchdogClock`, and a
  read that fails mid-run stops the run with it
  (`TestWatchdogClockFailureRefused`). The report's trace tail and virtual
  time are read on the scheduler goroutine after the sampler has exited.
- `Config.WallLimit` (0 = off, the default) is a wall-clock harness bound,
  checked at the top of `Sim.loop` before any step is picked (wall clock,
  R12; one `time.Now` per step, measured at under 1% of a step in
  `BenchmarkWallLimitSpike`). Past it the run stops like a `Config.Ctx` stop
  but with its own cause: no `Result`, an error wrapping `ErrStopped` and
  `ErrWallLimit`. It compiles no termination checks, draws nothing and
  writes no trace line, so a run that finishes has the same trace armed or
  not (`TestWallLimitTraceUnchanged`); it is outside the trace (H1) and not
  run identity. The deadline spans the compile, and it is checked before
  run end, so a run whose last step crosses the limit is stopped, not
  finished — errored either way, never ok. Branch, snapshot and fork runs
  carry it: a wall stop during a snapshot prefix fails `TakeSnapshot` and a
  fork past it is stopped (`TestWallLimitStopsBranchSnapshotFork`). A
  spinning (never-yielding) guest is not bounded by it — only `Config.Ctx`
  or the watchdog is (`TestWallLimitStopsYieldingGuest` pins the yielding
  case on both engines).
- `Config.DiskTap` (`disktap.go`) nil (the default) is off and changes
  nothing: one nil check per power loss and per output line, no call. A tap
  is shown the disk at three points and nowhere else: `Sim.crashDisk`, the
  one helper both of `kill`'s paths end with, after the node's "disk crash:"
  line (`PowerLoss`: the durable bytes, as recovery reads them; in every
  node state, live, dead or mid-restart, `TestDiskTapNodeStates`);
  `node.writeOut`, after each complete line of stdout or stderr's own row
  (fd 1 and 2 share the output buffer) and before the line's buffer moves on
  (`OutLine`; `flushOut`'s unterminated tail is not passed on); and
  `Sim.result`, after its stopped-run return, so a stopped run gets no end
  capture (`TestDiskTapStoppedNoEnd`; `End`: every node's disk in the page
  cache view). Every call carries the disk of the node it names, never
  another node's, and no node is skipped (`TestDiskTapPerNode`: three nodes
  with distinct disks, on the host tap and through `TapFor`).
  The calls draw from no stream, write no trace row and read no clock, so a
  run that finishes has the same trace with any tap
  (`TestDiskTapTraceIdentical`: nil, a recording tap, one that walks the
  disk at every line, and a `diskkeep.Sink` through `TapFor`; hashcheck).
  A tap may only read the disk (`disk.FS.Walk`) and keeps nothing of the
  bytes it is handed. It does not go with a branch: `checkForkAdjust` refuses
  it, so `Run`, `TakeSnapshot` and a fork's adjust all do
  (`TestDiskTapRefusedWithBranch`). `TapFor` adapts a `DiskSink` (a
  `*diskkeep.Sink`, whose `Tree` is `disk.Tree`) to the tap for the replays
  whose captures are the power-loss and end points.
- `NetConfig.PowerLoss` `PowerLossReset` (the default) adds no event, draw or
  trace line (hashcheck; Silent without a power loss: `TestSilentOffUnchanged`). `PowerLossSilent` draws
  nothing new: its timers are `now` plus constants of `nettime.go`, stopped
  by endpoint state, never removed from the queue, and a fork carries them
  (`TestSilentForkEqualsStraight`). `NetConfig.KeepAlive` is refused unless
  the mode is Silent (`checkNet`, `TestCheckNet`). A segment written while
  the SYN is lost waits for the connect (`behindSYN`,
  `TestDialWriteDuringPowerOff`); a SYN retransmit is not sent once the
  client is closed or dead (`TestSYNStopsWithClient`) and is lost across a
  partition (`TestSYNRetransmitPartitioned`).
- With `NetConfig.SYNReturn` (off by default; off keeps every trace: the
  return cut is computed but never acted on, `TestSYNReturnOff`) a handshake needs the
  return path (`synLost`, in every power-loss mode): a SYN, the first send included, whose SYN-ACK or closed-port RST would
  cross a cut return path is lost (`SYN-ACK lost to partition`) and retried
  on the SYN schedule, so connect and accept complete at the first send
  that finds both directions open, or the connect gives up with ETIMEDOUT
  (`TestSYNReturnCutCells`, `TestSYNReturnCutTimesOut`); data written
  meanwhile waits (`TestSYNReturnCutDataWaits`). The powered-off test comes
  first (`TestSYNReturnCutPoweredOffFirst`). `dial` refuses a closed port at
  once only when neither direction is cut (`cutEither`,
  `TestDialRefusalGuard`, `TestSYNReturnCutClosedPort`); the cut is read at
  the SYN's arrival, `[From, To)` (`TestSYNReturnCutEdges`). No draw is added;
  a trace changes only where a SYN or a refusal meets a cut return path.
- `Config.Disk` with Torn off and a torn profile other than posix is refused by `Run` and `TakeSnapshot` before any side effect (`Config.check` calls `disk.Mode.Check`, which returns `disk.ErrTornProfileNeedsTorn`; `TestRunChecksDiskMode`). Torn off therefore always means no torn crashes; before this rule a non-posix profile silently turned them back on.
- The seeded random faults pick their targets from `Servers` (0 = all nodes, default `Nodes`): `planFaults` draws each random partition on node `IntN(Servers)` and each random kill on node `1 + IntN(Servers-1)` (so nodes at or above `Servers`, e.g. a client node, are never faulted by them), and the `RandFaults` mix (`genFaults`) draws node `IntN(Servers)`. Rate-based disk and net faults (`Disk.EIOProb` and friends, `Net.DropProb` and friends) and explicit `Net.Partitions`, `Kills` and plan entries still hit any node. `Servers` outside `0..Nodes` is refused by `Run` and `GeneratePlan` before any side effect (`Config.check` and `GeneratePlan` call `checkFaults`; the draws would index nodes that do not exist, or panic on `IntN` of a negative; `TestCheckFaultsServersRange`), and `RandKills > 0` with no follower to kill (`Nodes < 2`, or `Servers < 2`) is refused the same way, before the kill draw could panic on `IntN(0)` (both checks run before the `Plan` early return because `planFaults` draws the legacy kills under a plan too; `TestRandKillsOneNodeIsAnErrorNotAPanic`, `TestCheckFaultsRandKillsServers`).
- `NetConfig.PartitionDrops` off (the default) adds no event, draw or trace
  line (hashcheck). On, a dropped data segment (at send, or in flight at
  arrival) is resent at drop+RTO, with `RTO` 0 read as Linux's floor
  `tcpRTOMin` (`partDropRTO`: a zero RTO kept every resend at its drop
  instant, a livelock; `TestPartDropZeroRTONoHang`) (`partDrop`, `event.retx`; traced
  `DROP ... (partition[, in flight])` then `resend <n>B nA->nB due <t> (RTO)`);
  the sender's later segments wait behind it. Each direction has one resend
  chain (`endpoint.retxAt`): a segment dropped while it runs joins it
  (`... due <t> (behind the resend chain)`) and the chain resends in seq
  order (`TestPartDropChainFIFO`). A resend that finds the path still cut is
  lost and the next is due on Linux's backoff, the RTO doubling to
  `tcpRTOMax` (`partDropTick`, traced `resend ... still cut, next due <t>
  (RTO backoff <k>)`; `TestPartDropLinuxSchedule` against the kernel's
  `tcp_model_timeout`). If the path is open when a resend is due it is
  delivered and nothing is reset (`TestInFlightPartitionDropsResend`,
  `TestPartDropHealSurvives`, `*/heal-before`, `linux/cut-3s`). From the
  second resend on, the budget is checked first, as `tcp_write_timeout`
  does: once `tcpRetransTimeout` (tcp_retries2, 924.6 s) since the chain's
  first drop is spent, or `NetConfig.PartDropGiveUp` if set (a
  TCP_USER_TIMEOUT: the RTO is clamped to its end, then one 1 ms jiffy), the
  sender gives up, even if the cut healed since its last resend, and only
  its socket is aborted (`retxLost`, `endpoint.partAbort`;
  `TestPartDropBudgetBeforeResend`, `TestPartDropGiveUpBudget`,
  `TestInFlightPartitionDrops`). The give-up resets the socket (ECONNRESET);
  Linux reports ETIMEDOUT there (model limit). A resend
  whose socket was reset, aborted with an RST, or whose host lost power
  (also if it restarted since) is never sent, as Linux purges the write
  queue, and nothing behind it is delivered (`retxPurged`, traced `DROP ...
  (RTO resend of a gone socket: <node>)`; `TestInFlightPartitionDropsResendGone`).
  Model limit: an RST the socket sends while a resend is pending is ordered
  behind the resend's due time (`lastAt`), so it reaches the peer up to one
  backoff wait (at most `tcpRTOMax`) later than on Linux. Shard coverage counts a drop as `msg-lost` only
  when its resend gives up. Data a
  client writes before its SYN arrived is never dropped: it waits behind the
  SYN (`endpoint.synWait`, `syn/*`). A later data segment or FIN that reaches the gone
  socket is answered by its kernel (`rstAborted`), also after its process
  died: an RST after MinLat, traced `data|FIN to aborted socket: RST to
  <node> at <t>`, when gone->peer is open and the host is up. Else the
  segment is unanswered (`... lost to partition` or `... powered off, no
  RST`) and the sender's retransmit chain runs (`armRetrans`): the first
  retransmit on the RTO backoff that reaches an up host over an open path
  gets the RST, never the heal itself, and a cut or power-off past
  tcpRetransTimeout ends in ETIMEDOUT. No client is aborted before its SYN
  arrives: only a resend aborts a socket, and synWait keeps a client's
  data out of the resend chain until then, so `synArrive` has no
  aborted-client case. A peer that sends nothing stays half-open (no keepalive outside
  PowerLossSilent)
  (`TestPartDropHalfOpenMatrix`, `TestPartDropNATSSeed8`). Nothing is drawn.

- A fault that takes a node's machine down (a power loss, `Kill.PowerLoss`,
  applied by `Sim.kill`, `node.go`) crashes the node's disk whatever its
  process state. A live process is killed and traced `KILL (power loss)`. A
  process that is already down (between its kill or its own exit and its
  restart's spawn, `stDead`) is traced `KILL (power loss, process down)`
  instead: the disk still crashes (`disk crash:` follows) and its remounted
  windows close (`closeRemountedWindows`), while the process state is left
  alone — no `exit` line, no child teardown, no supervisor event. A plain
  kill of a down process stays a no-op (no line, nothing else). Each
  `disk crash:` line, from either path, is one `Result.DiskCrashes`, the
  run's count of disk crashes (metadata, never traced; `finish` sums the
  disks' `Stats.Crashes`, which a fork inherits with its snapshot). Tests:
  `TestKillPowerLossDeadProcess*` (`powerloss_dead_test.go`),
  `TestKillPowerLossDeadProcessOtherNode` (`powerloss_dead_test.go`),
  `TestResultDiskCrashes*` (`diskcrashes_test.go`),
  `TestFaultKindsCountDeadProcessPowerLoss` (`../shard`),
  `TestDeadPowerLossKeepsOneDownBand` (`../viewer`).

- A plain kill (no `PowerLoss`) that finds the process parked in an fsync
  wait (`hostWait` with `subDisk`, the fsync latency of `syncInode`) does
  not end the wait: SIGKILL leaves a Linux process in D until its fsync
  completes. `Sim.kill`
  traces `KILL (deferred: fsync in progress)` at the kill's instant and sets
  `node.killPending`; the process stays alive to its peers. When the wait
  ends, `syncInode` completes the fsync (its traces, its injected EIO or
  lost fsync included) and `dieKilled` tears the process down in kill's
  order, traced `KILL (after fsync)` and then `exit 137`; the guest never
  sees the fsync return. A plan or liveness restart (supInc 0) that comes
  due in the window is held (`node.restartPending`) and pushed at a deferred
  kill's death (`dieKilled`); a power loss in the window drops it;
  a liveness phase restarts a core node with a deferred kill as if it were
  down. A second plain kill in the window is traced deferred again and
  changes nothing; a power loss in the window ends the wait at once, as
  before (the fsync is not applied). `FaultLines` records the deferred line
  as `KILL`. Tests: `TestKillFsync*`, `TestPowerLossInFsyncWindowLoses`,
  `TestKillOutsideFsyncIsImmediate`, `TestFaultLinesDeferredKill`
  (`killfsync_test.go`), and one per trace reader (`../shard`,
  `../viewer`, `../targets/nsq/check`).

## Non-goals

- No parallel execution of guest code inside one run.
- No preemption of pure CPU spins: a guest that loops without a host call is
  stopped only by `Config.Ctx` (`TestCtxStopsSpinningGuest`), or earlier by
  `Config.Watchdog` through a child of it (`TestWatchdogTripsSpin`);
  `Config.WallLimit` cannot see it either (it is checked at step
  boundaries). wazero v1.12 has no fuel or epoch interruption.
- No in-guest scheduling from a spin wait: `Config.SpinYield` lets the other
  nodes run, not the spinner's own goroutines (Go on wasip1 has no sysmon,
  and `findRunnable` takes the run queues before `netpoll(0)`), so a sibling
  parked on a socket read stays starved for the spin
  (`TestSpinYieldSiblingStillStarved`).
- No real network or real time for a guest.
- This index does not restate the sub-specs; the parts without one (the network
  model in `tcp.go` (its events queue through `event.go`), kills and restarts in `node.go`, the fault
  model in `faults.go` and `plan.go`, `swarm.go`, `snapshot.go`, `fs.go`,
  `proc.go`) are not yet specified. SPEC-swarm, SPEC-trace (today only the
  `-hashes` file formats), SPEC-sim and SPEC-plan are the planned follow-ups.

## Covers

- `Config`, `Result`, `Run`, `Warm`, `WatchdogError`, `ErrWatchdogClock`, `ErrWallLimit`
- `Branch`, `Snapshot`, `Snapshot.Waited`, `TakeSnapshot`, `ErrNoBranchPoint`, `HostWaitError`, `HostWaitError.Wait`
- `HeaderVersion`, `HasTraceHeader`, `CheckTraceVersion`
- `Header`, `NewHeader`, `NewForkHeader`, `HostVersion`, `ReadTraceFile`, `Header.DiskModel`, `Header.CheckStreams`, `ReplayHostWarning`,
  `ReplayHostIdentical`, `ReplayHostDiffers`
- `TraceUse`, `TraceForRerun`, `TraceForView`
- `PlanNote`, `PlanNoteV1`, `RecordVersion`
- `FaultMix`, `ParseMix`
- `LivenessSpec`, `ResolveLiveness`
- `PowerLossMode`, `PowerLossReset`, `PowerLossSilent`, `ParsePowerLoss`
- `ClockPhaseMode`, `ClockPhaseNone`, `ClockPhaseSeed`, `ParseClockPhase`
- `DiskPick`, `ParsePick`, `PickFlag`, `PickFlagUsage`, `PickArgs`, `FDiskPick`, `InjectedFault`, `DiskFaultLines`
- `DiskTap`, `DiskSink`, `TapFor`
