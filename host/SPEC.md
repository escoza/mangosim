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
`Header.DiskModel` (`:363`), `Header.CheckStreams` (`:245`), `HostRelation`, `Diff`, `DiffSplit`, `DiffBuild` and
`HostChange`.

Files, by responsibility:

| Files | Part |
|---|---|
| `sim.go` | the package doc, the run loop, `Result`, the trace writer (`tracef`), `newRand`, the fnv hash (`fnv`) |
| `config.go` | `Config` and its check (`Config.check`, `checkForkAdjust`, `checkPlan`), `NetConfig`, `CloseMode`, the fault and partition knobs (`Partition`, `Kill`, `Pause`, `ClockStep`, `SlowDisk`, `SlowIO`, `DiskFault`), a run's exit code and errors (`UnsupportedExit`, `Unsupported`, the unimplemented call that ended a guest; `ErrStopped`, `ErrWallLimit`), `File` (one `Config.Files` entry) |
| `state.go` | the sim state: `Sim`, `nodeState`, `node`, `endpoint`, the sub tags (`subDisk`, `subSpin`, `sub`), `fdEntry`, `listener` |
| `event.go` | the event queue: `evKind`, `event`, `evHeap`, `Sim.push`, `Sim.repush`, `Sim.fire` |
| `node.go` | the node lifecycle (`Sim.spawn`, `node.main`, `node.exited`, `Sim.terminate`, `Sim.kill`, `Sim.dieKilled`, `Sim.releaseFDs`, `node.alloc`) and guest stdout (`node.writeOut`, `node.outLine`, `node.flushOut`) |
| `tcp.go` | the simulated TCP network: cuts, latency, holds and drops, dial and handshake, send and close, retransmits, RSTs (`Sim.cut` through `Sim.closeListener`) |
| `wasi.go`, `fs.go` | WASI preview 1 functions and errnos; the per-node simulated disk's file calls |
| `mmap.go` | mmap, munmap, msync, flock (`SPEC-mmap.md`) |
| `memcap.go` | the per-instance memory allocator of `Config.MemPages`: on-demand growth, the cap, `Result.MemCapHit` and `Result.PeakMemPages` (invariant 7) |
| `memgrow.go` | the memory.grow watch: the Go runtime's `growMemory` reports a refused grow, so `Result.MemCapHit` also names a grow wazero's own 65536-page limit refused (invariant 7) |
| `loopback.go`, `udp.go` | TCP sockets on 127.0.0.1 for the stock `net` package; UDP datagrams |
| `udpnomatch.go` | the net set's `mangosim.udp_nomatch` miss report: a datagram a guest's fake UDP send could not deliver traces one line per distinct address of the node and counts into `Result.UdpNomatch`/`UdpNomatchLast` (and `StoppedError`'s), which exec appends to a timeout reason; a guest with no miss never calls it, and a call draws nothing and moves no clock, queue or id (`TestUdpNomatchCostsOnlyItsLine`); a guest's trace can still move with its binary's layout (`scripts/targethash.sh` "When a pin moves") |
| `proc.go` | `os/exec` as child guests of the same node |
| `xsys.go` | the calls of the `golang.org/x/sys/unix` overlay that are not otherwise implemented |
| `sched.go`, `fastpath.go` | the host halves of the `sched` set and of the SHA-256 / CRC-32 fast paths |
| `faults.go`, `mix.go`, `plan.go`, `faultkinds.go`, `opkinds.go`, `arm.go`, `probe.go` | random fault drawing and weights (`FaultMix`, `ParseMix`); explicit fault plans (`GeneratePlan`, the timed draw alone; `LiftPlan`, the same plus the legacy draws as events, `Plan.Lifted`); the fault-kind table `faultKinds` (one row per kind the seeded draw picks, in genFaults' append-only draw order: kind, -mix name, weight field, disk flag, gen, apply, validate, describe — `TestFaultKindsTable`); the op-kind table `opKinds` (one row per op fault kind: kind, arm stream (0 disk, 1 TCP data, 2 UDP, 3 SYN, 4 FIN, 5 accept, -1 for none: `crash-point`, which `armInit` does not key), the noun `String` prints, first plan version, an optional own `Validate` rule (`crash-point`: one node, `Op >= 1`); read by `IsOpFault`, `armInit`, `Validate`, `String` and `Config.checkArm` — `TestOpKindsTable`, `TestOpKindConsts`); arming of per-op faults until a window opens; the setup hold: a run's `mangosim.setup_hold`/`setup_release(id, abnormal)` (the crashtest `Setup` helper) closes the open window for the held span and reopens it on the last release, with no draw and no op counted while held, so no `On` line opens a window under a hold; the TempDir-cleanup hold: the same close, reopen and dropped-at-verdict for `mangosim.cleanup_hold`/`cleanup_release(id)` (the testing package's own removal of a `t.TempDir`, the stdoverlay cleanup set; `mangosim.cleanup_set` is a no-op marker), a hold that counts no Setup call — a dropped one marks no `setupHeld`, and `Sim.setupCalls`/`setupHeld`/`setupBreak` and their result and report fields are as for a test that never calls `Setup` — with the last release of either kind reopening the window (`holdsOpen`); each hold carries the id `setup_hold` returned (metadata: no trace, no draw) and whether a run was open when it began — a hold that began in a run is dropped at that run's verdict (`dropRunHolds`, marking `Sim.setupHeld` sticky) so a leaked setup holds no later test's faults, one that began with no run open (a `TestMain` around `m.Run`) survives every verdict and ends at its release or the run's end, and a release of a dropped or unknown id does nothing; a child process shares the run's holds, a live silent prober closes with the window (`probe.go`), a segment already in flight keeps the fate it drew, and a crash scope (`crashscope.go`) is the helper's own request and runs under a hold; `Sim.setupCalls`/`setupHeld`/`setupBreak`, `Result.SetupCalls`/`SetupHeld`/`SetupBreak`, and `StoppedError`'s same-named fields; the silent-prober network fault (`Arm.ProbeProb`, `FNetProbe`, `probe.go`); the half-open connection fault (`Arm.HalfOpenProb`, `FNetHalfOpen`, `halfopen.go`) |
| `swarm.go` | per-seed swarm configuration (Q6): fault rates, mix weights |
| `liveness.go` | the liveness phase (K5, `Config.Liveness`, `Plan.Liveness`): at `At` heal a quorum core (drawn from its own stream `livenessStream`, or pinned) and make every non-core fault permanent; trace lines `LIVENESS core=.. client=.. at .. bound ..` and, only when a core-to-core direction has a partition-imposed arrival floor after `At` (a held segment, or a `-partdrop` resend due), `LIVENESS clear at T (core links clear)` (`LivenessClearLine`, read by the checker as the window start) — never from a FIN hold, a gone endpoint (reset, RST sent, `-partdrop` give-up) or a gone peer (dead, powered off, or its socket left the owner's fd table — a queued unaccepted end counts as live, an accepted one only while its fd is open); off, no event, draw or trace line |
| `supervisor.go` | the supervisor restart (`Config.Supervisor`, `Plan.Supervisor`, scenario `-restart-on-exit`): a server whose main guest exits by itself with a code other than 0 and 137 restarts `Delay` later, at most `Max` times per server — over the run while `Interval` is 0, else inside one fixed window of `Interval` virtual time opened by the first counted exit, a later exit strictly after `begin+Interval` opening a new one (only the boundary is systemd's, `ratelimit_below`'s — an exit exactly at `begin+Interval` is still inside the old window; the rest deviates from `StartLimitIntervalSec`/`StartLimitBurst`: the first window opens at the first counted exit, not the unit's first start, and `Max` counts restarts, while `StartLimitBurst` counts starts including the first; counted on the `Sim`, copied by a snapshot), only if the incarnation that exited is still the node's latest and dead when the restart fires (`event.supInc`); not a host kill or power loss, a forked child, the client, or a non-core server once a liveness phase started; trace line `SUPERVISOR restart n<id> inc=<inc> after <delay> exit=<code>` (the restart is scheduled, not necessarily spawned: a plan restart inside the delay makes the event a no-op, and the line still counts against `Max`); off, no event, draw or trace line |
| `pick.go` | disk picks (`Config.DiskPicks`, `-faultpick`, plan kind `disk-pick`): one disk op, numbered on its disk from creation, returns ok, EIO or ENOSPC instead of its drawn outcome, with the draws as without it (`disk.FS.SetPicks`); a pick wins over an `Arm` plan and the forced (Min) fault; `Result.DiskFaults` lists each injected disk error with the pick that names it; nil picks, no change |
| `nettime.go` | the silent power loss (D11, `NetConfig.PowerLoss`, `NetConfig.KeepAlive`): a powered-off host sends nothing; the peers' Linux/Go TCP timers (keepalive, data retransmit, SYN retransmit) run as chains of `evTimer`/`evSYN` events and end in `ETIMEDOUT`, or in an RST or connect once the host restarted; the timing constants with their claim ids; a host is off when its current incarnation lost power (`stillOff`), whichever incarnation a socket, SYN or timer belongs to; a keepalive probe or data retransmit across a partition cut in either direction is lost, like a SYN retransmit; the same chains run on a half-open connection (`halfopen.go`), where the peer node is up but answers nothing |
| `netsched.go` | the message-order search (`Config.NetSched`, `SPEC-netsched.md`): per-node-pair latency priorities with d-1 change points; off, no stream, draw or trace line |
| `streams.go` | the random-stream registry |
| `clockcharge.go` | validation of `Config.ClockCharge` |
| `clockphase.go` | `Config.ClockPhase`: the realtime phase, drawn once at init from its own PCG (Seed, `clockPhaseStream`); `Config.Epoch`: the realtime start, the constant `epoch` unless set, whole seconds in [`EpochMin`, `EpochMax`) (`checkEpoch`); `initClockPhase` sets `clk.realEpoch` and the phase once, and `realBase` is the one reader of both (`TestEpochOnlyInRealBase`); both off, no draw and realtime starts at `epoch`; `DefaultEpoch` and `ClockPhaseMax` expose the default start and the phase bound |
| `spinyield.go` | `Config.SpinYield`: a spin wait after every 1024 host calls without a real block; the host-wait check that defers a branch point (`hostWaiting`, `deferBranch`, `HostWaitError`); off, no wait, draw or trace line |
| `spinwatch.go` | the recent-steps ring (`spinWin`, in `simWatch`) behind a stopped run's spin report (`StoppedError.Spin*`): every step of a stoppable run is recorded (wall reading for the report only, no draw, no trace line), read only at a stop — `VirtFlat` says the full window averaged at most `spinMaxVirtPerStep` of virtual advance a step, the measured shape of a spin-wait that yields and equally of work that never waits on a timer (a fact, never a verdict: the host sees nodes' steps, not guest goroutines or channels), `SpinNode` names the node whose guest goroutine ran most of its steps; exec's wall-timeout reason prints the window's numbers and both hypotheses. A fork keeps the source's samples with each sample's node re-pointed to its own (snapshot.go clone), so its window names the fork's nodes and shares none of the source's (`TestSimCloneDeepCopiesClaimedFields`) |
| `snapshot.go` | snapshot and fork of a whole simulation (`Config.Fast`) |
| `compiler.go`, `wasmrw.go` | the compiled-module cache; the rewriter for the fast instantiation path; `ImportFuncNames` (`wasmrw.go`), the strict import-section reader cmd/mangosim's `fastImportNames` uses: it refuses an over-long or over-32-bit LEB, a count past the end and trailing bytes, while at most one import section is enforced by the caller (`fastImportNames`), not the reader |
| `warm.go` | `Warm(wasm, fast, comp)`: the one-step run that caches the compiled guest before a sweep's workers start (`SPEC-compile.md`) |
| `header.go` | the trace header and its diff |
| `prof.go`, `guestprof.go`, `wakes.go`, `cputime_*.go` | wall-time accounting, the guest wasm sampling profiler, wake statistics, process CPU time (all opt-in through `Config`); `prof.go` also holds `wrapProf`, the one wrapper every host import passes and where `Config.SpinYield` counts and `Config.WallLimitCalls` is checked |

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
   (`planFaults`; a lifted plan's run draws nothing from it either). Each PCG is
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
   must report whether the trace matched). `HostRelation` classifies two
   `Host` strings once (`parseHostID`, which accepts only the forms
   `hostVersion` writes: `unknown`, `exe:` and exactly 12 lowercase hex, or a
   non-empty source identity of `[0-9A-Za-z.+_:/-]` bytes, the class of
   viewer's `versionTokenRE`) into `HostMalformed`
   (either side is none of those: absent, null, empty, a bare `exe:`, `exe:`
   with the wrong length or non-hex, fail closed), `HostSame` (equal and
   neither `unknown`, including equal `rev+dirty` as a documented limit),
   `HostDiffers` (both source identities and different) or `HostUnverifiable`
   (either `unknown`, or differing with at least one `exe:...` binary digest).
   `Diff`, `DiffSplit` and `DiffBuild` (hard: guest, `HostDiffers`,
   `HostMalformed`, Go, fork, disk; soft: `HostUnverifiable` only, for exec
   replay and shrink; `DiffSplit` keeps every host relation but `HostSame`
   soft, for raft and sim) are views over
   it, paired with `ReplayHostUnverifiableWarning` and
   `ReplayHostUnverifiableNote`. `Diff` lists guest,
   host, Go, fork and a recorded disk model. An absent `disk` is not
   compared (`diskDiff`, `:209`): the old trace's args name its model, and
   the replay re-derives it from them. The field is part of the header line
   only; the trace body and its sha256 do not change (R15: no baseline bump).
   A fork's `fork` object (`ForkInfo`) is keyed by `base`, `at` (the time
   asked for) and `seed`, and every fork `NewForkHeader` writes also carries
   `point` (`ForkInfo.Point`), the scheduler point the fork was taken at:
   `at`'s first one, or a later one a host wait moved the branch point to
   (invariant 4). Informational and additive: a reader ignores an unknown
   key, a header without it (a fork written before the move) reads with no
   point, and `(base, at, seed)` stays the identity. The field is part of
   the header line only (R15).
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
   this host, whose writer of plans without a filesystem profile
   (`GeneratePlan`) writes version 3, whose record of a run that replayed a
   plan (`RecordVersion`) is at the plan's own version (2 for a version 1
   plan), whose one writer of plans with one (mangosim exec's `opPlan`,
   under every profile: the ext4 default for crash runs, the posix default
   for non-crash runs, and explicit `MANGOSIM_FS=posix`, `ext4` or `xfs`
   alike) writes version 4 (`FSPlanVersion`), and which reads 1 to 4
   (refusing version 4 without exactly one known `PlanFSEnv` argument, and
   versions 1 to 3 carrying `PlanFSEnv`), notes every version 1 plan and
   nothing else: a version 2 plan is a recorded run too, and keeps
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
   `TestMemCapHitFork`). On the compiler engine the cap stops one page
   under wazero's 65536 (`engineMaxPages`, `memCapBytes`: wazevo reads a
   local memory's length as 32 bits, so a memory of exactly 4 GiB is
   empty to it and every access traps; `TestMemCapEngineLimit`), so a Go
   guest that creeps to the limit is refused there and reports its own out
   of memory. wazero itself refuses a grow past 65536 pages (a Go module
   declares no maximum) before the allocator sees it. Either refusal is
   also seen by the watched `runtime.growMemory`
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
8. **The WASI file calls read what Linux's do.** On the disk model of
   `disk` (its own spec is the package doc and its tests): `path_symlink`
   stores the target as given (`ENOENT` only for an empty target,
   `EEXIST` on an existing name, the mkdir's fault gates and journal op,
   so an fsync or a crash's journal prefix keeps the link);
   `path_readlink` answers with the link's own target (a link to a link
   gives the first link's target), `EINVAL` on a path that is not a
   symlink, truncated to the buffer as readlink(2) is, nothing written
   past the buffer and the written length returned; `path_open` and
   `path_filestat_get` read the dirflags argument: follow is
   `LOOKUP_SYMLINK_FOLLOW` (what `Stat` and an open without `O_NOFOLLOW`
   pass), no-follow is its absence (`Lstat`, an open with `O_NOFOLLOW`,
   which is `ELOOP` on a link that names the file, `O_CREAT` included),
   and a set-times
   without the flag acts on the link itself, as utimensat's
   `AT_SYMLINK_NOFOLLOW` does; a link stats as filetype 7 sized like its
   target's text, and a dirent of one reads as type 7 (`os`:
   `ModeSymlink`). A create (`O_CREAT`) through a dangling link makes the
   link's target's file, as Linux's `do_open` does — the link stays a
   link, a target whose parent is missing is `ENOENT`, the follows spend
   the resolution's budget — and `O_CREAT|O_EXCL` on a link, dangling
   included, is `EEXIST`, checked on the link as Linux's does. The two
   set-times calls store what their fstflags name
   through `disk.SetTimes`: an explicit value, or the node's clock for
   `ATIM_NOW`/`MTIM_NOW`, nothing for a flag absent (`UTIME_OMIT`),
   `EINVAL` for both flags of either pair at once or a bit outside the
   four; a
   `Stat` reads the stored pair back until a write or truncate clears it,
   the set bits holding a stored epoch 0 apart from "not stored" (an
   `os.Chtimes(f, time.Unix(0,0), time.Unix(0,0))` pin reads 0, as
   Linux's `os.utime` does),
   and the node's clock stays the answer for every time the inode does
   not hold — which is every trace recorded before stored times, so a
   guest that never sets a time traces byte for byte as before
   (`writeFilestat`, `TestWasiFsGapsLinuxResults`). One draw per
   `path_symlink` call, like the other metadata calls; `path_readlink`
   and the set-times calls draw none, as they did before they were
   served, so their callers' draw counts are theirs to keep.
   Tests: `TestWasiFsGapsLinuxResults` (`fsgaps_test.go`, the raw imports
   the os package cannot reach: `O_NOFOLLOW`, the `_NOW` flags, the
   short-buffer readlink, the readdir's link type), beside
   the disk package's symlink and stored-time tests.
9. **The two fd directories are process state, not disk.** `path_open` of
   `/dev/fd` and `/proc/self/fd` — served, like `/dev/null`, only where the
   disk has no such name — hands out a descriptor of the kind `fdEntry.d`
   whose `fd_readdir` lists the node's open descriptors: `"0"`, `"1"` and
   `"2"` first (the guest's stdio, which the root's table holds no entries
   for), then the table's numbers in fd order, the listing's own fd
   included, every dirent a link as `/proc/self/fd`'s are natively. The
   listing is computed at each `fd_readdir`, not captured at the open, so
   a descriptor closed since the directory was opened is gone from it and
   one opened since is in it. `path_filestat_get` of the directory name
   answers the root's stat (a directory; the model keeps no procfs inode),
   and of `/dev/fd/N` it answers for fd N under either flag value, as
   Linux's magic link does (proc(5); an lstat of it would read the link,
   which the model does not keep). An open of `/dev/fd/N` answers for fd N:
   a file — the preopen's directory included — reopens, a new open file
   description on the same inode whose offset starts at 0 (Linux reopens
   the file, it does not dup, so the two descriptors share no offset); a
   pipe reopens with the access mode of the NEW open, not the old fd's
   direction — an `O_RDONLY` open of the write end is a read end of the
   same pipe (it reads, its write is EBADF), an `O_WRONLY` open of a read
   end writes it — and a read-write ask is `ENOTSUP`, the model keeps one
   direction per end where Linux answers both; the null device reopens in
   any mode (it reads EOF and discards writes); the main process's 0, 1
   and 2 — named by the listing, held by no table entry — reopen as the
   stdio they are: 0 reads EOF, 1 and 2 write the traced output, and so
   does a reopen of any fd that writes it — a reopen of a reopen, a
   child's stdio slot that is such a reopen — every iovec of a write
   landing as fd 1's own write does; a
   directory fd reopens read-only, a write ask is `EISDIR`, as open(2) of
   a directory for writing is; a socket is `ENOTSUP` (one description per
   endpoint); a number that is not open is `ENOENT`. A child's spawn stdio
   still dups the parent's end with the parent's direction — inheritance,
   not a reopen — and a traced end stays traced in the child's slot. A held
   reopen of `/dev/fd/1` or `/dev/fd/2` is a pipe-kind table entry, so it
   refuses the branch-point snapshot as a pipe does (`procSnapshotErr`:
   "has a pipe open"). No draw, no disk call
   and no latency in any of the fd-directory calls: procfs is memory, not
   the disk, so a guest that never opens these paths traces byte for byte
   as before, and they answer in every filesystem state — read-only and
   shut down included — while the reopened file's own reads and stats keep
   the disk's errors. A poll of the directory fd answers ready at once, as
   Linux's poll of a directory fd does, and a fork's clone carries the
   entry. A read of the directory fd itself and a read or seek through a
   reopened one answer EBADF where Linux answers EISDIR for the read and 0
   for the lseek (probed), as the fd-table fall-through answers.
   Tests: the DEVFD rows of `TestWasiFsGapsLinuxResults` (`fsgaps_test.go`),
   `TestDevFdForkCarriesDir`, `TestDevFdSpawnTraced`,
   `TestDevFdChildReopenTraced`, `TestDevFdReopenOfReopenTraced`, the mutants of `testdata/devfd-mutants.tsv`,
   and the boundary fixture (`TestFdCountFlat`, `TestDevFdReopen`,
   `TestDevFdReopenAccessMode`, `TestDevFdStdioReopen`) under exec
   (`TestExecFsGaps`).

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
- `Config.WallLimitCalls` (false = off, the default) is `Config.WallLimit`
  read again at the entry of every host import, in `wrapProf` (`prof.go`,
  `wallStop`), the one wrapper every host function the package defines is
  exported through (`TestEveryImportIsWrapped`). **A host-call wall check
  never changes the trace of a run that finishes**: it reads the wall clock
  only (R12), draws nothing, writes no trace line and moves no virtual time,
  and costs one bool test per host call while off. A run that finishes has
  the same trace under it as with `WallLimit` alone or unbounded
  (`TestWallLimitCallsTraceIdentity`, with `Ctx` as the control for what the
  compiled checks keep; hashcheck). Past the limit a guest that loops on
  non-blocking host calls, which never reaches the step boundary `WallLimit`
  checks at, is unwound at its next call the way a killed node is
  (`flushOut`, exit 137), and the loop's own `wallEnd` test ends the run
  with `WallLimit`'s error: `ErrStopped` and `ErrWallLimit`, no `Result`
  (`TestWallLimitCallsStopsMidStep`, one row per `wrapProf` site a direct
  import reaches: wasi, sockets, fastpath, mmap, proc); the sched and yield
  sites export `sched_seed` and `yield_seed`, which the host exports to
  every guest module and so any guest may loop on, are covered per export
  name: the closure `wrapProf` builds for each name the source scan finds
  stops a call past the limit with the same unwind
  (`TestWallLimitCallsEverySite`). Without
  it `WallLimit` still stops at step boundaries only
  (`TestWallLimitAloneAtStepBoundary`). The
  stopped runtime does not go back to the pool, and the next run on the
  compiler has the trace a fresh one gives (`TestWallLimitCallsPoolReuse`).
  It needs `WallLimit > 0` and no cancellable `Ctx`: `checkWallLimitCalls`
  runs in `checkForkAdjust`, so `Run`, `TakeSnapshot` and a fork's adjust
  all refuse either before any side effect (`TestWallLimitCallsCheck`).
- `Config.DiskTap` (`disktap.go`) nil (the default) is off and changes
  nothing: one nil check per power loss and per output line, no call. A tap
  is shown the disk at three points and nowhere else: `Sim.crashDisk`, the
  one helper both of `kill`'s paths end with, after the node's "disk crash:"
  line (`PowerLoss`: the durable bytes, as recovery reads them; in every
  node state, live, dead or mid-restart, `TestDiskTapNodeStates`);
  `node.writeOut`, after each complete line of stdout or stderr's own row
  (fd 1 and 2 share the output buffer `node.outBuf`) and before the line's
  buffer moves on (`OutLine`; `flushOut`'s unterminated tail is not passed on); and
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
  trace line (hashcheck; Silent without a power loss: `TestSilentOffUnchanged`).
  A power loss, in either mode, cancels the dropped-segment retransmits its
  node has pending (`dropPendingRetransmits`, from `kill`, on the live path
  and on the process-down path): a segment `latencyOp` dropped (`drop
  seg|SYN|FIN n<a>->n<b> (retransmit after ...)`, by `DropProb` or a net-drop,
  syn-drop or fin-drop arm fault) is queued as its retransmit's arrival one
  RTO later (`event.dropped`), and so is each later segment of the same
  endpoint that waits behind it (`lastAt` FIFO). The kernel's queue dies with
  the machine, so none of them is delivered after the power loss, and no line
  says so: the `KILL (power loss)` line is the record. The events left keep
  their `at` and `seq`; nothing is drawn. Not a plain kill: the kernel's queue
  outlives the process and the retransmit is delivered
  (`TestPowerLossCancelsRetransmit`: the data drop, the SYN drop with the data
  and FIN behind it, a plain kill, no fault, and a power loss while the
  process is down; a power loss with nothing pending changes no line,
  `TestPowerLossNoDropUnchanged`; the queue rule per event,
  `TestDropPendingRetransmitsQueue`). Left alone: an RST (the Reset mode's
  own, `releaseFDs`), the D11 SYN chain (`retrySYN` clears the mark: it stops
  with its own line) and a `PartitionDrops` resend that is not behind such a
  drop (`retxPurged`). Model limits: a retransmit due within one latency of
  the power loss is cancelled too (the model has no instant a resend leaves
  its host), and the Reset mode's RST still waits for the cancelled
  retransmit's due time (`lastAt`, the limit below). `PowerLossSilent` draws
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
- A lifted plan (`Plan.Lifted`, `LiftPlan`) is `GeneratePlan`'s plan plus the
  legacy draws as events: each random partition (`Net.RandPartitions`) as a
  `partition` on its side for its window, each random kill (`RandKills`) as a
  `kill` whose `Dur` is its restart delay, with IDs below the timed draw's,
  so a run applies every fault in the order the seed run does. Its run, read
  back from its JSON file and with the Config's counts as they were, is the
  seed's run byte for byte: `planFaults` returns after the copy of the
  explicit partitions when `Config.Plan.Lifted` is set, so nothing is drawn
  from `legacyPlanStream` and the counts change nothing, and the rows' `apply`
  (`faultkinds.go`) writes the list entries and the trace lines the draw
  wrote. The skip is the host's, so no caller needs to zero the counts: a
  lifted plan run twice-faulted is reachable from no entry point. An unlifted
  plan (`GeneratePlan`, every plan file written before) draws the legacy
  faults under a config that counts them, as before; `GeneratePlan` and
  `Validate` are unchanged. The explicit `Net.Partitions` and `Kills` stay
  the Config's. `LiftPlan` refuses a Config with a Plan, and what
  `GeneratePlan` refuses, before any draw (`planFaults` would panic where
  `checkFaults` refuses). `Run` keeps refusing `RandKills > 0` with fewer
  than two servers under a lifted plan too, though nothing is then drawn:
  harmless, and fail-closed. Tests: `TestLiftPlanIsTheSeedRun` (84 rows over
  the count shapes `liftShapes` lists in `plan_test.go`: both legacy counts
  at 0, 1 and 3, both explicit counts at 0, 1 and 2, asymmetric pairs
  included; each with a remove-one control), `TestLiftPlanWithServers`,
  `TestUnliftedPlanStillDrawsLegacy`, `TestLiftedPlanSkipsLegacyDraw` (the
  same shapes), `TestLiftPlanRefuses`.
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

- **Crash scope** (`crashscope.go`, `Config.Crash`). A guest opens a scope on a directory with
  `mangosim.crash_arm(dir)`, keeps running, and closes it with
  `mangosim.crash_end()`; `mangosim.crash_mark()` reads the candidate count;
  `mangosim.crash_faulted()` answers whether a fault that can make a disk or
  network call return an error has been injected so far in this run, or
  could still be injected by the run's configuration (`faultCapable`,
  `faultCapableConfig`). It draws nothing, counts nothing, traces nothing.
  It answers yes when any such fault has been injected (a disk's
  `Stats.EIOs`, `ENOSPCs`, `StateErrs`, `WritebackErrs`, the fault window's
  recorded op faults, whatever their kind) or when the configuration holds
  one that could still fire: a fault window or plan counts only when it
  holds such a fault — an error rate on its disk or net, a forced first
  fault, or an op fault of any kind but a crash-point (`armFaults`,
  `planFaults`, `kindFaults`; a recorded run's plan replays through `Arm`
  with zero rates and crash-points alone, so it answers no and a store
  call's error stays the store's own) — and `DiskFaults`, `DiskPicks`,
  `RandFaults`, `RandKills`, `Kills`, the disk's error rates, the net's
  reset, loss and partition knobs count as before, so the only no is one
  nothing can contradict: a run configured with nothing fault-like on which
  nothing was injected, whose store calls run on a healthy disk and whose
  errors are the store's own. Latency-only knobs, the net's plain drop rate
  (`DropProb`: a dropped segment retransmits and no call returns an error),
  a silent prober and the crash scope's own power loss (which changes the
  image, never a live call's outcome) count for nothing. The crash/recover
  test kit asks it to decide a store call error's verdict: a wrong no would
  fail a run whose error a fault really caused, so every doubtful case
  lands on yes, and while the answer is yes the kit judges nothing — every
  store call error only ends the workload.
  The zero `CrashMode`, `CrashUnset`, refuses a guest that imports
  `crash_arm` before anything is set up (`checkCrashImport`), and changes
  nothing for any other guest; every caller outside `host` sets the field
  (`internal/codecheck` `TestCrashModeEveryConfig`). Under `CrashOff` the
  three calls do nothing (0, 0, -1) and trace nothing. Under `CrashSeeded`
  and `CrashPlan`:
  - a candidate is a disk call of the arming node, or of a child process on
    its disk, that changes the model and returned 0 (`crashCalls`, one row
    per call; `TestCrashCandidateOps`). Candidates are numbered from 1 over
    the whole run; scopes do not overlap (EBUSY) and run on in sequence;
  - `CrashSeeded` keeps, by reservoir sampling, a clone of the disk taken
    right after a candidate chosen uniformly over the scope's candidates
    (`TestCrashScopeUniform`); the draws come from `crashPickStream`, and
    the image taken after candidate k draws from a stream of its own,
    `crashImageAt(k)`, never from the live disk's stream
    (`TestCrashScopeStreams`); none of these streams exists in a run that
    opens no scope (H1). `CrashPlan` clones only at the plan's
    `crash-point` (`Config.Arm.Ops`, matched by op and node) and never
    when the plan has none (`TestCrashScopePlan`);
  - the stores of the node tree's writable mappings go into the image
    only (`pullInto`: the live pull's result, `TestPullIntoEqualsLivePull`),
    never into the live page cache or another mapping, so a candidate the
    run takes no image at changes nothing the guest sees
    (`TestCrashScopeNoLiveEffect`); the image of candidate k is the same
    under `CrashSeeded` and under a plan that names k when the live disk
    at k is the same in both runs (`TestCrashScopePlanImageEqualsSeeded`).
    The image is the whole disk and its crash draws over all of the disk's
    unsynced sectors, including those another scope's crash or graft left
    outside this scope, so whether an earlier scope crashed can change
    this scope's image and outcome (that test's guest removes the first
    scope's directory durably before the second scope opens);
  - `crash_end` crashes the image (`disk.FS.Crash`), traces
    `crash scope: power loss after disk op <k> of <N>` and the power-loss
    lines a node's crash prints (`crashReport`, shared with `crashDisk`,
    disk tap included), counts it in `Result.DiskCrashes`, records a
    `crash-point` with `Op: k` in `Result.OpFaults`, and replaces the
    directory on the live disk with the image's: the live entries are
    removed and the image's re-created through the model's own calls,
    each file and then the directory fsynced, with no injected fault
    (`quietly`), so the grafted tree is durable (`TestCrashScopeGraftDurable`)
    and nothing outside the directory changes
    (`TestCrashScopeOtherFilesUntouched`). It returns k (from 1), 0 when
    the run is `CrashPlan` and the plan has no `crash-point` for a scope
    that had candidates, -2 when the run is `CrashSeeded` and the scope
    counted no candidate (apart from -1, which `CrashOff` answers too, so a
    guest tells a write that gave the crash nothing to follow from a run
    that cannot crash: `crashtest`'s `RunKV` fails it as a vacuous run;
    `TestCrashScopeEmptySeeded`), -1 for no crash otherwise, or
    `-(errno+2)` when the graft failed;
  - `crash_arm` refuses the root, a path that is not an absolute
    directory, a directory not strictly below the node's TMPDIR (EACCES:
    the last `TMPDIR` of its environment as the guest gets it, a child's
    own included, else `/tmp`; a relative one admits nothing;
    `nodeEnv` is the one parse of both, `TestCrashScopeChildTmpdir`), and a disk with disk picks (ENOTSUP: the scope's own disk
    calls would move a pick's op number), and makes the directory's entry
    durable with one quiet directory fsync (`TestCrashScopeRefusals`,
    `TestCrashArmRootDurable`);
  - the image is `disk.FS.CrashImage`: its clock stops at the clone, so its
    crash is judged at the time of the power loss it stands for, and a
    pending cross-file pick stays the live disk's (disk
    `TestCloneThenCrash`, `TestCrashScopeCrossPick`). Its crash is torn
    under disk `Mode.imageTornProfile`: a live disk whose own crash tears
    hands it its effective torn profile, so the image crashes as the live
    disk would; a live disk with `Torn` off has no torn rule of its own,
    and the image tears under `TornOrdered` as ext4 data=ordered does
    (disk `FS.ext4Image`). So under `mangosim exec`, whose disk has
    `Torn` off, the scope's power loss tears the unsynced tail instead of
    dropping it whole: a seeded prefix of the unsynced names survives,
    with every name logged before the last successful file fsync (jbd2
    commits it with the file); a file that grew comes back with a kept
    in-order prefix of the appended 4 KiB pages, its size at a page end
    or at its length (never inside a page below that, never its new size
    over a lost page); a growing truncate keeps its size whole, old or
    new; a truncate that shrinks a file comes back at the new length, or
    at the old length with the old bytes (the range it cut is never
    written before the shrink commits); every truncate, growing,
    shrinking or to 0, comes back at its new length once a later fsync
    of any file or directory committed the journal it was logged in;
    and a 4 KiB page overwritten below the durable size comes back
    whole, old or new, as on a 4 KiB-atomic device, except in the
    page that holds the old end of a file that grew, when the old
    length is not a multiple of 4 KiB. There `tearSplit` splits the
    page at one 512-byte sector boundary, the start of the sector
    holding the old end (past a committed base's low, `Inode.baseLow`,
    the end of the sector holding it): the sectors from the boundary
    up tear with the append, apart from the page, so a write across
    it can come back cut there, part new and part old. The live disk's
    own crash stays the plain one (`TestCrashScopeTornImageUntornDisk`,
    disk `TestCrashImageTearsUntornDisk`, `TestCrashImageAppendPrefix`,
    `TestCrashImageTruncateUp`, `TestCrashImageFsyncCommitsName`,
    `TestCrashImageGrowthCommitted`, `TestCrashImageShrinkKeepsOld`,
    `TestCrashImageSizeCommitted`);
  - the scope is its disk's. One scope is open per run at a time: another
    node's `crash_arm` gets EBUSY, its `crash_end` is refused (-1, the scope
    stays open), its disk calls are not candidates, and a crash-point is
    matched by node (`TestCrashScopeOwner`). A kill or a power loss of the
    owning node closes the scope with no crash, so the next incarnation
    arms afresh (`TestCrashScopeKillCloses`); so does the end of the
    process that armed it, by its own exit without `crash_end` (traced
    `exit`, restarted or not, any exit code: `TestCrashScopeOwnerExit`),
    and for a child by its own exit (`TestCrashScopeChildOwnerExit`) or a
    signal (`kill`); another process's end, a child's on the same
    disk included, and the end of the run leave it as it is
    (`TestCrashScopeChildEnds`);
  - the reservoir and the image never draw from the live disk's stream;
    the scope's own calls (the arm's fsync, the graft) are live-disk ops
    and draw as any op does under a profile that draws on writes
    (`TestCrashScopeStreams`, `TestCrashScopeTorn`);
  - a run that opened a scope refuses a snapshot (`crashSnapshotErr`).
  The guest is never interrupted: descriptors it holds into the directory
  point at unlinked inodes after the graft. Tests: `crashscope_test.go`
  (`TestCrashScopeLosesUnsynced` is the acceptance test).

- **Silent prober** (`probe.go`, `Arm.ProbeProb`, `FNetProbe`). `Arm.ProbeProb`
  in `[0, 1]` (0 = off, default; refused outside `[0, 1]` or without `Arm.On`
  by `Config.checkArm`) draws nothing, counts nothing visible and writes no
  trace line while off (`TestProbeOffIsByteIdentical`, hashcheck). Armed, each
  guest (non-prober) `sockAccept` inside the window increments `armState.accepts`
  (arm stream 5) and draws one coin from `netProbeStream` (22) when
  `ProbeProb > 0`; accepting a prober does not advance `accepts`, draw from
  `netProbeStream`, or spawn a new prober, so removing an earlier `net-probe`
  event from a plan never shifts later `Op` indices
  (`TestProbeAcceptDoesNotShiftOpStream`). With
  `Arm.Ops` set (plan version >= `ctlPlanVersion`, 3), the coin still draws
  and the plan decides whether to open; without a plan, a hit opens a prober
  only when the listener has no live prober and fewer than 4 probers have
  opened in the run (`probeRunCap`). A prober is a same-node loopback TCP
  connection with no client fd (`endpoint.prober`), whose SYN and FIN arrive
  at `+MinLat` with no `netRng` or coin draw and no arm stream 1, 3 or 4
  count. A prober's SYN is bound to the triggering listener incarnation
  (`synArrive` skips `s.lis[addr]` rebinding and `synLost` for probers):
  unlike a real client's SYN, which connects to a restarted process that
  re-listened on the port, a prober never connects to a restarted incarnation
  (preserving the rule that a prober is never a listener's first connection
  and keeping `c.owner` on the triggering incarnation). Closing the window
  (`Off`) before a prober's SYN arrives (`endpoint.synWait`) marks the prober
  closed silently without tracing or pushing `evFIN`, and `pruneDeadProbers`
  pops every dead prober SYN at the head of the event queue (adjacent ones
  included) before `Sim.loop` reads the next event time, so an untaken prober
  advances no virtual time, counts no event, and emits no refusal/RST/close
  line (`TestProbeSynInFlightWindowOff`, `TestProbeUntakenLeavesNoState`).
  `synArrive` drops a dead prober SYN silently too, as a guard: `Sim.loop`
  never reaches it with one, since the prune runs first; only tests that
  drive events directly do. Connection
  ID (`Sim.connID`), remote port (`probePort`), the drawn `probeRunCap` counter
  (`armState.probes`), the `FNetProbe` fault in `Result.OpFaults` (along with
  `armState.minDone` and `OpFaults` order/timestamps), and the
  `FmtConnProbeOpen` trace line are all allocated and recorded only when the
  prober's SYN is delivered to the listener's accept queue (`probeArrive` in
  `synArrive`); a prober cancelled, refused at arrival, capped in drawn mode, or
  still in flight at run end (`finishProbers`) leaves no simulator or trace
  state, records no `FNetProbe` fault, and under an explicit plan appends its
  plan event to `Result.PlanUntaken` (`TestProbeDeliveredAccountingMatrix`,
  `TestProbeMultiProberSettle`). Server
  writes are discarded on delivery (`FmtConnProbeDiscard` once,
  then silent, so `rbuf` stays empty and close is always FIN); a write in
  flight across `PowerLossSilent` does not arm `timerRetrans` on an inactive
  sender (`armRetrans` skips closed, reset, or dead-owner endpoints,
  `TestPowerLossSilentWriteInFlightNoRetransTimer`); server FIN
  receives a FIN reply only while the prober's owner is alive
  (`c.owner.state != stDead`; after a `CloseLinux` kill or exit `probeClose`
  traces `server FIN` without pushing a reply FIN to the dead owner,
  `TestProbeCloseLinuxKillNoReplyFIN`); server RST ends the prober; closing
  the window (`Off`) sends FIN on every live prober whose SYN has arrived;
  process exit/kill closes the server end as
  today. New trace lines appear only in probed runs (`FmtConnProbeOpen`,
  `FmtConnProbeDiscard`, `FmtConnProbeClose`). Tests: `probe_test.go`,
  `probe_readers_test.go`.

- **Half-open connection** (`halfopen.go`, `Arm.HalfOpenProb`,
  `FNetHalfOpen`). `Arm.HalfOpenProb` in `[0, 1]` (0 = off, default;
  refused outside `[0, 1]` or without `Arm.On` by `Config.checkArm`) draws
  nothing, counts nothing and writes no trace line while off, and with
  `Arm.Ops` set to an empty plan its coin moves no other draw
  (`TestHalfOpenOffIsByteIdentical`, pinned to origin/main's tcponce hash;
  hashcheck). Armed, each established guest TCP data segment (`Sim.send`,
  after `armSeg`: not one written before its SYN arrived, not a prober's,
  not one of a connection already half-open) draws one coin from
  `netHalfOpenStream` (23) when `HalfOpenProb > 0`; with `Arm.Ops` set the
  coin still draws and the plan decides (a planned `FNetHalfOpen` on an
  ineligible op — pre-SYN or a prober's; a half-open end's write takes no
  op number, and `armHalfOpen` refuses one defensively — is recorded in
  `Result.PlanUntaken` with its plan ID rather than silently dropped, like
  `FDiskENOSPC`); without a plan a hit cuts only
  while fewer than `halfOpenRunCap` (1) connections were cut by the draw.
  A cut drops its segment with no latency draw, marks both ends
  (`endpoint.halfOpen`, `halfOpenAt`) and from then on nothing crosses:
  `send` discards (`FmtConnHalfOpenDiscard` once per end, no op number,
  no draw; checked before `ep.lost` and `PartitionDrops`), `sendFIN` and
  `sendRST` update local state only (a FIN sent by a shutdown after the cut
  stays unacknowledged, so it starts the retransmit chain as a write does;
  a close sets `closed` first and starts none: `closeFIN`,
  `TestHalfOpenFINAfterCut`), and `fire` drops every segment, FIN,
  RST (including local `a == nil` `evRST` from `fireTimer`'s answered-by-RST,
  which models a wire RST from the peer kernel — intentionally stricter than
  the plan's line 83 note) and pending `evReset` (both an in-flight
  `net-reset` and a pending `net-loss` RTO reset: once cut half-open, the
  silent timer chains supersede the loss reset so neither end gets
  `ECONNRESET`). The sender starts the tcp_retries2 retransmit chain, and
  so does a peer the cut leaves with data or a FIN of its own
  unacknowledged (`unackedGiveUp`: a pending `net-loss` reset, a `net-reset`
  segment, data or a FIN in flight or held, all counted from the cut; a
  `PartitionDrops` resend chain keeps its budget from its first drop, also
  when its resend is due at the cut's instant and still queued), as
  Linux runs no keepalive while data is unacknowledged; an idle peer starts
  the keepalive chain (skipped with `KeepAlive < 0`; `fireTimer` answers a
  half-open endpoint with no RST and loses no probe to a partition), so
  each fails with `ETIMEDOUT` at 924.6 s (retransmit) or 150 s (keepalive)
  unless its socket closed first
  (`TestHalfOpenTimersAndBlackhole`, `TestHalfOpenStateMatrix`,
  `TestHalfOpenInFlightReset`, `TestHalfOpenPartDrop`). A plain
  kill, restart or power loss of the peer node sends nothing either
  (`TestHalfOpenPeerNodeGone`), the window's `Off` heals nothing, and
  `Config.Arm` with a branch re-seed is refused as for every arm stream.
  A cut is one recorded op fault (`Result.OpFaults`, stream 1), so a replay
  reproduces it and removing it shifts no op number by itself (the cut
  segment keeps its op); writes the cut connection would have made after it
  are numbered once it is removed
  (`TestHalfOpenCapAndReplayRemove`). New trace lines appear only in cut
  runs (`FmtConnHalfOpen`, `FmtConnHalfOpenDiscard`). Tests:
  `halfopen_test.go`, `halfopen_readers_test.go`.

- **Guest stdout and stderr buffering and event marker** (`node.writeOut`,
  `node.outLine`, `node.flushOut`, `node.outBuf`, `eventMark`). Each node keeps
  one pending-line buffer (`node.outBuf`) shared by fd 1 and fd 2, so every run
  without `mangosim.Event` lines keeps its exact trace bytes and `LEADER `
  behaviour. Under `GOOS=wasip1`, `mangosim.Event` prefixes its single-write
  `EV <kind> ...` line with ASCII RS (`\x1e`, `mangosim/event_wasip1.go`);
  native builds write no marker (`mangosim/event_other.go`). `writeOut`
  recognises the exact four-byte sequence `"\x1eEV "` (`eventMark`) wherever it
  appears in the stream—at write start, after a `\n` inside a bulk write,
  mid-line inside a write, or split across writes (partial prefixes stay in
  `node.outBuf` across write boundaries). When `"\x1eEV "` appears, any
  preceding partial line in `node.outBuf` is ended through the same per-line
  path a newline takes (`node.outLine`: trace line, `armCheck`,
  `DiskTap.OutLine`, `LEADER ` detection), and only that RS byte is stripped so
  the `"EV ..."` line starts cleanly without reaching the trace, per-line
  handlers or coverage. Every other `\x1e` byte (json-seq `"\x1e{...}"`, a lone
  `\x1e` at write end not followed by `"EV "`, or any near-miss) and every
  unmarked write (including plain text starting with `"EV "` or `"XV "`, even at
  an iovec boundary) stays verbatim and never splits a pending line; an
  unterminated tail left in `node.outBuf` at exit or kill is flushed verbatim
  by `flushOut`. Tests: `TestWriteOutSharedBuffer`,
  `TestWriteOutUnmarkedNotSplit`, `TestWriteOutMarkedEndsPartial`
  (`node_out_test.go`), and `TestExecEventLineSplit` (`cmd/mangosim`).

## Non-goals

- No parallel execution of guest code inside one run.
- No preemption of pure CPU spins: a guest that loops without a host call is
  stopped only by `Config.Ctx` (`TestCtxStopsSpinningGuest`), or earlier by
  `Config.Watchdog` through a child of it (`TestWatchdogTripsSpin`);
  `Config.WallLimit` cannot see it either (it is checked at step
  boundaries), nor `Config.WallLimitCalls` (a pure spin makes no host
  call). wazero v1.12 has no fuel or epoch interruption.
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
- `Header`, `NewHeader`, `NewForkHeader`, `HostVersion`, `ReadTraceFile`, `Header.DiskModel`, `Header.CheckStreams`, `HostRelation`, `HostSame`, `HostDiffers`, `HostUnverifiable`, `HostMalformed`, `Header.HostRelation`, `Header.DiffBuild`, `ReplayHostWarning`,
  `ReplayHostUnverifiableWarning`, `ReplayHostUnverifiableNote`, `ReplayHostIdentical`, `ReplayHostDiffers`
- `TraceUse`, `TraceForRerun`, `TraceForView`
- `PlanNote`, `PlanNoteV1`, `RecordVersion`, `FSPlanVersion`, `PlanFSEnv`
- `GeneratePlan`, `LiftPlan`, `ParsePlan`
- `FaultMix`, `ParseMix`
- `LivenessSpec`, `ResolveLiveness`
- `PowerLossMode`, `PowerLossReset`, `PowerLossSilent`, `ParsePowerLoss`
- `ClockPhaseMode`, `ClockPhaseNone`, `ClockPhaseSeed`, `ParseClockPhase`, `ClockPhaseMax`, `DefaultEpoch`, `EpochMin`, `EpochMax`
- `DiskPick`, `ParsePick`, `PickFlag`, `PickFlagUsage`, `PickArgs`, `FDiskPick`, `InjectedFault`, `DiskFaultLines`
- `DiskTap`, `DiskSink`, `TapFor`
- `CrashMode`, `CrashUnset`, `CrashOff`, `CrashSeeded`, `CrashPlan`, `ParseCrashMode`, `FCrashPoint`
- `FNetProbe`, `FNetHalfOpen`
- `Result.SetupCalls`, `Result.SetupHeld`, `Result.SetupBreak`, `StoppedError.SetupCalls`, `StoppedError.SetupHeld`, `StoppedError.SetupBreak`
- `ImportFuncNames`
