# Concepts and limits

mangosim compiles your Go service to WebAssembly with the stock Go toolchain and runs every node of your system inside one host process, one node at a time. The host owns everything a node can observe from outside itself: the clock, random numbers, the network, the disk, and which node runs next. All of it comes from one number, the seed, so the same seed gives the same run, and a failing run can be replayed, shrunk to the few faults that matter, and read step by step. This page explains those pieces in the order you meet them, then says plainly what mangosim cannot do.

Speed numbers depend on the workload and the machine, and none are given here. How to write a test is in [writing-tests.md](writing-tests.md); how to run an existing `go test` suite is in [exec.md](exec.md).

## The seed

For a fixed build and fixed options, a run is a pure function of the seed. The seed decides:

- **Time.** Clocks return virtual time, so `time.Sleep(10 * time.Second)` returns at once in wall time. The monotonic clock starts at 1 s and the real-time clock at 2026-01-01T00:00:00Z (a setting, [below](#virtual-time), moves that start date). Under `mangosim exec` every clock read is a step (`MANGOSIM_CLOCK_STEP`, 1ns by default there) later than the one before, so two reads never read equal; the other commands leave the step off ([below](#virtual-time)).
- **Randomness.** Every source of randomness in the guest (`math/rand`, `math/rand/v2`, `crypto/rand`, the runtime's map hash seed, and so **map iteration order**, and `select` order) is drawn from the seed, separately for each node and each restart of it.
- **The network and the disk.** Delays, drops, resets, partitions, crash outcomes, injected disk errors and latencies are drawn from the seed.
- **Node order.** Which node runs when more than one is runnable is drawn from the seed.
- **Inside a node.** A node is single-threaded (wasm has one thread, `GOMAXPROCS` is 1), and Go's own scheduler is deterministic given the same inputs.

### What a seed covers

A seed replays one guest binary under one mangosim binary with the same options. Change the guest, or an option such as the node count, the fault count, or the stop time where the fault window is the default, and the same seed is a different run; a longer stop time with a fixed fault window keeps the run up to the old stop time. `mangosim replay` reports whether a newer mangosim kept the run. The practical rule: replay with the same checkout, the same Go version and no edits.

Within that build and those options, the same seed gave byte-identical traces across runs and processes, with host `GOMAXPROCS` 1 and 12, on wazero's compiler and its interpreter, and on two machines.

### What a seed does not cover

- **Anything your host-side code does.** `Scenario.Args`, `Scenario.Tune` and your `Check` functions run in the host process, outside the simulation. If `Args` reads the wall clock, an environment variable or a counter, two runs of one seed differ, and the replay says "DIFFERS ... the run is not deterministic" (see [troubleshooting](troubleshooting.md#non-determinism-reports)). A check that depends on wall time or map order can change the verdict, though not the trace.
- **The environment of a `mangosim test` run.** The trace records the build, the seed and the replay command, not your shell's environment. If your scenario reads a variable (`MYSVC_BUGGY=1 mangosim test .`, see [Switching between a fixed and a buggy variant](writing-tests.md#switching-between-a-fixed-and-a-buggy-variant)), export it again for the replay; without it the replay reports "trace DIFFERS" and exits 3. A `mangosim exec` trace does not have this problem: `mangosim exec` gives the guest a fixed environment of its own (`PWD`, `TMPDIR`, `HOME`, plus `ZONEINFO` when needed), records it in the trace header, and the replay uses exactly that.
- **Wall-clock timeouts.** `Scenario.Timeout` is wall time. A run that is slow because the machine is busy can time out on one machine and not another.
- **Real parallelism.** Not simulated: there is one thread (see Limits).

## The run

A run starts the nodes, lets them talk over the simulated network and write to the simulated disk, injects the seed's faults, and ends at `Scenario.Stop` (default 10 s of virtual time) or when nothing is left to run. Your checks then judge what the nodes printed.

### Virtual time

Virtual time moves only when every goroutine of every runnable node is parked. The host then advances the clock to the earliest of the next network event, the next timer, or the next fault. So:

- Time is **frozen while a node computes**. CPU-bound work takes zero virtual time, so a handler that computes for a second still looks instant to its peers, and a timeout that fires because of slow code will not fire.
- On the disk, **only fsync takes time** by default, and only if you set a latency. Reads, writes and metadata calls take zero unless you opt in (below).
- Virtual time says nothing about speed: wall time per run depends on the work the guests do.

Four clock knobs exist for code that misbehaves only when time moves during compute, when two clock readings must differ, or when the real-time clock starts at the wrong instant. Three are off by default (the compute charge, the clock phase, the clock epoch), and off leaves every trace byte-identical to a run without them; the clock step is off in `mangosim raftsim`, `mangosim sweep` and `mangosim bench` and on at 1ns in `mangosim exec`, where it is the default answer to the frozen clock. All are recorded in the trace header, so replays and shrinking use them; a header recorded before the step's default has no `clock_step` key and replays as off.

- **Compute charge.** `-clockcharge 1us` (`mangosim raftsim`, `mangosim sweep`, `mangosim shrink`) or `MANGOSIM_CLOCK_CHARGE=1us` (`mangosim exec`) makes every clock read advance that node's own clock by a seeded amount, on average the charge. Two `time.Now()` calls are then never equal and a spinning guest reaches its own timers. Other nodes and the trace timestamps are unaffected, so peers still see the node as instant.
- **Clock step.** `MANGOSIM_CLOCK_STEP` (the `mangosim exec` default is `1ns`; `0` is off, as the other commands leave it) makes every clock read exactly that much later than the one before, on each clock id, and a stat's file times with them: two reads never read equal, so a strict comparison of two readings — a block time after the last one, a rewritten file's mtime, a twice-slower span guard — holds as it does natively ([examples/boundary](../examples/boundary) is the fixture package, its README quotes both runs). The step moves the readings, not the scheduler's clock: `time.Sleep` still returns on its deadline (the read after the wake is one step past it), peers still see the node as instant, and the trace timestamps are unchanged. A guest that derives no deadline from the clock traces unchanged; a sleeping guest's trace body moves (its wake time shifts, measured), which is why a header without the key must replay as off. A guest that spins on the clock still needs the compute charge: the step moves the readings 1ns a read, not the timers.
- **Clock phase.** `-clockphase seed` or `MANGOSIM_CLOCK_PHASE=seed` starts the real-time clock at 2026-01-01T00:00:00Z plus a per-seed phase in [0, 180 days). The monotonic clock, timers and the trace timestamps are unchanged.
- **Clock epoch.** `MANGOSIM_CLOCK_EPOCH=2026-12-01T00:00:00Z` (`mangosim exec` only) starts the real-time clock, file times and real-time deadlines at that date instead of 2026-01-01T00:00:00Z: for a test whose certificate or fixture is not yet valid in January 2026 ([troubleshooting](troubleshooting.md#a-test-fails-with-x509-certificate-is-not-yet-valid)). The clock phase adds on top; the monotonic clock, timers and the trace timestamps are unchanged.

## The trace

The trace is the record of a run: every spawn, listen, dial, accept, delivered segment (its length and a hash of its bytes), fault, kill, exit and line of node output, each with its virtual timestamp. The identity of a run is the sha256 of the trace body.

A trace file starts with a header line that records what the run needs to be reproduced:

```
# mangosim-trace-header {"guest_sha256":"c074e1e1...","host":"exe:4972a7386b65","go":"go1.27.3","seed":2,"args":null,"trace_sha256":"f7851215...","target":"sim:httpretry-buggy","replay":"cd ... && MANGOSIM_REPLAY=... go test ..."}
```

The header is not part of the trace body; `trace_sha256` is the hash of everything after it.

- **guest_sha256.** The wasm is built with `-trimpath -buildvcs=false`, so the same source and Go version give the same bytes on any machine. Any change to your service, a dependency or the `simnet` package changes the hash.
- **host.** For a `mangosim test` or `sim.Run` run the host is the test binary, and its version is a digest of the executable (`exe:...`): editing your test file, or anything the test binary imports, changes it. For `mangosim raftsim` and `mangosim sweep` it is the git revision of the binary (`+dirty` if modified), so use `go build`, not `go run`.
- **go.** The toolchain that built the host.

## Replay

`mangosim replay <trace>` re-runs the recorded seed and compares the new trace with the recorded one. It checks the header first. A different guest is refused, naming the field. A different host or Go toolchain is only a warning: the replay runs anyway and reports either "trace identical ... despite the change" or "trace DIFFERS ... may be a mangosim behaviour change, not your bug ... NOT REPRODUCED" (exit 3). `-strict-host` (`MANGOSIM_STRICT_HOST=1` for a `go test` replay) refuses instead. What each message means and what to do is in [troubleshooting](troubleshooting.md#a-replay-is-refused).

A fixed bug is a new build, so its old traces are refused. To keep a failure, turn it into a regression test (a fixed seed in a scenario) once the bug is fixed; see [writing-tests.md](writing-tests.md#fixing-a-bug-and-keeping-the-seed). The seed keeps hitting the bug only while your code makes the same sends and draws before it, and only on a mangosim that `mangosim replay` reports as matching; keep the shrunk fault plan as well.

### Resuming and forking a run

For a trace of the built-in raft target (from `mangosim sweep -shard` or `mangosim raftsim -trace`), `mangosim replay` can start in the middle of the run and fork it. The raft commands need the raft guest, `raft.wasm`, in the directory you run them from (`mangosim replay` also looks next to the trace). Build it once from the module root and record a trace to work on:

```
GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false -modfile=targets/raft/modfiles/raft-4c8f61a.mod -o raft.wasm ./raftguest
mangosim raftsim -seed 415 -trace t.txt
```

The build line is the one the [raft reproduction walkthrough](reproducing-695.md) uses; the walkthrough's `mangosim raftsim` exits 1 for seed 415 because that seed violates. Then:

```
mangosim replay -from t.txt -at 2s                              # resume from 2 s
mangosim replay -from t.txt -at 2s -branch 1:50 -out forks/     # fork seeds 1..50 from 2 s
mangosim replay forks/fork-<base>-2s-<seed>.trace               # replay one fork
```

- **Resume.** `-from t.txt -at 2s` runs the trace's seed to the first scheduler point at or after 2 s where every node has booted and no node is in a host wait (an fsync, or a spin wait under `-spinyield`: a snapshot cannot hold a node parked in one), snapshots the whole simulation there, continues from the snapshot, and checks that the result reproduces the whole trace byte for byte (it prints `resumed at <time of the snapshot> (asked 2s); trace matches t.txt`). `-stop 3s` ends it early, and the output then says which part was compared. An `-at` past the end of the run prints `nothing left to resume` and exits 0.
- **A point moved by a host wait.** The same rule moves every branch point (`-branch` below, `mangosim raftsim -branch`, `sweep -branch`). When it moves yours, `mangosim replay` says so once on stderr: `mangosim replay: -at 2s: n1.0 is waiting on an fsync; using the next branch point with no node in a host wait, 2.0003s (300µs later)`. The move is counted from the first point that waited, and may be at most 1 s: past that the command refuses (exit 2, nothing written, no `-out`) and names the instant to ask for instead, `mangosim replay: -at 2s: n1.0 is waiting on an fsync, and no branch point with no node in a host wait comes within 1s; the next one is at 3.4071s: rerun with -at 3.4071s`. A run that ends with a node still waiting prints `nothing left to branch: the run of t.txt ends before a branch point at or after 5.9995s (n1.0 is waiting on an fsync from 5.9995s to the end)` and exits 0 within the 1 s, and past it is refused: `... and a node is in a host wait from there to the end of the run (6s), more than 1s: no branch point`. The bound is the command's policy, not part of a run's identity: a fork replays under any bound, and when its recorded point is not the one this build takes, `mangosim replay` says so on stderr before its verdict.
- **Branch.** `-branch A:B` forks each seed of A..B from the same snapshot: every random stream is re-seeded at the branch point and the random faults are planned from there. Each fork is checked, written as `fork-<base>-<at>-<seed>.trace` in `-out` (`<at>` is the time you asked for), and summarised; the exit code is 1 if any fork violates. Each fork's header records the point it was taken at (`fork.point`, beside `fork.at`, the time asked for). A fork's trace equals a fresh `mangosim raftsim -branch <at> -base <base> -seed <seed>` run, and `mangosim replay <fork trace>` reproduces it like a seed.
- **Forks are not seeds.** A fork shares its prefix with its base seed, and the guest runtime's own random state (map order, `select` order, `math/rand`) is shared across forks taken after boot. Forks are therefore expected to explore less than fresh seeds (this is not measured) and must not be counted as seeds. `mangosim hashes` ignores fork records.
- **Not yet:** `mangosim test` and `mangosim exec` traces cannot be resumed or forked, a run made from a fault plan can be resumed but not forked, and `-fast=false` runs and runs with live `os/exec` children cannot be snapshotted.

## Shrink

A failing seed usually carries more faults than the failure needs. `mangosim shrink` turns it into a minimal **fault plan** (a `faults.json` file): it moves the run's random knobs toward their defaults, removes faults one by one (delta debugging), shortens fault windows and shrinks the client workload, re-running after every step and keeping a change only if the same class of violation still occurs.

- For a built-in target: `mangosim shrink -target raft -seed 415 -o shrunk.json` (only `raft` has a shrinker so far; the other built-in targets are refused with "has no mangosim shrink yet"). Run the plan with `mangosim raftsim -plan shrunk.json`.
- For a `mangosim exec` run that failed under faults: `mangosim shrink -exec <trace>` (the `mangosim exec` report prints this line). Run the plan with `MANGOSIM_PLAN=shrunk.json`.

`-budget` caps the number of runs (default 50). A shrink that reaches it before every step has run says `budget reached: may not be minimal` on its summary line. A shrunk plan is a new run and need not be a subset of the original seed's faults; the output says when it is not.

## Faults

Every fault below is drawn from the seed, or placed exactly by a fault plan. How to ask for them from a test is in [writing-tests.md](writing-tests.md#faults); how each one compares with real Linux, with measurements, is in [grounding.md](grounding.md). The control for "does this failure need a timed fault" is `-dropfaults` or `-faults 0`: the fault plan draws from a random stream of its own, so neither changes a message latency, and a run with one more or one fewer fault keeps the delays before it. `-dropfaults` removes the plan's timed faults only: the per-op faults (`-eio`, `-enospc`, `-lostfsync`, `-drop`, `-faultpick`) stay as set. Each network coin (`-drop` and the other per-segment and per-datagram coins) draws from a stream of its own too, so `-drop 0` keeps every message delay and the run is the same up to the first drop. The disk faults still share their disk's stream with its other draws: zeroing `-eio`, `-enospc` or `-lostfsync` stops their draws, which moves that disk's later draws and changes the run.

### The simulated network (simnet)

Your code uses ordinary `net/http` or `net`, with one seam for traffic between nodes: the guest gets its listener and dialer from `simnet`. Nodes are addressed `n0`, `n1`, ... and a node listens on a port: `simnet.Net{}.Listen(8080)`, `simnet.Net{}.Dial(ctx, "tcp", "n0:8080")`. See [writing-tests.md](writing-tests.md#porting-a-service-the-dialer-and-listener-seam). (Loopback traffic of a test through the stock `net` package needs no seam; see Limits.)

The network is **TCP only**. A write becomes a segment with a seeded delivery time, and bytes stay in order within a connection.

| fault | what it means |
|---|---|
| Delay | Each segment takes 1-10 ms (uniform), and 5% of segments take an extra 80 ms (`DefaultNet`). |
| Reordering | Segments of different connections can overtake each other. Inside one connection delivery is in order, as in TCP. |
| Drop (`DropProb`) | The segment is **retransmitted** after the 200 ms RTO. This is how TCP shows loss to the application: as delay. Default 1%. |
| Loss (`LossProb`) | The segment is lost for good. The connection is reset after the RTO, as when TCP gives up. Default 0. |
| Reset (`ResetProb`) | A per-segment chance that the connection gets an RST. Default 0. |
| Partition | A set of nodes is cut off from all others for a window. By default traffic across the cut is **held** until the partition heals, then delivered, and new connections' SYNs are held too. A fire-and-forget request is therefore only late, not lost: use `PartitionDrops` to lose it. |
| Partition with `PartitionDrops` | Data segments across the cut are dropped and resent on Linux's backoff (the RTO, doubling to 120 s): the first resend after the heal gets through, and the sender's connection resets only once Linux's retry budget (about 925 s) is spent. |
| One-way partition | Only traffic from the cut side to the rest is blocked. |
| Refusal | Dialing a port nobody listens on is refused. |
| Kill | The node's process is stopped (`kill -9`). Every socket it had sends an RST to its peer. A restart starts a fresh process (incarnation `n2.1` after `n2.0`) on the same address. All in-memory state is gone; the disk is not. |
| Silent power loss (`-netpower silent`) | The powered-off machine sends nothing: peers' reads block until their deadline or the keepalive (Go's default keepalive); writes time out with `ETIMEDOUT` after 924.6 s; a dial gives `ETIMEDOUT` after 131 s. The default behaves like a kill. |
| Pause | The node is not scheduled for a while (a GC or VM stall). Its timers fire late when it resumes. |
| Clock step | One node's monotonic clock jumps forward and its real-time clock jumps either way, in one event; the jump sizes and what they move are in the next paragraph. |

**Clock step, in detail.** A random fault draws the monotonic jump in [100 ms, 5 s) and the real-time jump in [-1 h, +1 h); an explicit `host.ClockStep` takes any `Mono` >= 0. A node blocked on a clock deadline (`time.Sleep`, a pending timer) wakes earlier by the monotonic jump; the real-time jump moves no deadline.

What a client call sees when a fault hits it in flight, measured by [examples/clientview](../examples/clientview) (one POST at 500 ms of virtual time; the partition starts at 600 ms and heals at 2.5 s; the kill lands at 700 ms; seeds 1-5; with no fault the call answers in time):

| fault under a call in flight | what the client's `net/http` call returns | when (virtual time) |
|---|---|---|
| held partition (the default), `Client.Timeout` 300 ms | `Post "http://n0:8080/slow": context deadline exceeded` | at send + the timeout (0.800 s); the answer is held at the cut, so the client never learns it was on its way |
| held partition, no timeout | the answer, intact | at the heal (2.502-2.509 s): late, not lost |
| dropped partition (`PartitionDrops`), `Client.Timeout` 300 ms | the same `context deadline exceeded` | at send + the timeout: a caller that gives up at its own deadline cannot tell held from dropped |
| dropped partition, no timeout | the answer, intact, on the server's TCP resend | at the first resend due after the heal (2.903-2.908 s) |
| server node killed mid-request | `Post "http://n0:8080/slow": read tcp :0->:0: fd_read: Connection reset by peer` | at the kill (0.701 s) |

A partition that starts before the dial holds the client's SYN too, so the call returns `ok` at the heal plus the handshake and the answer (3.510-3.515 s), with no error at all.

UDP exists only through `simnet.ListenPacket` (`net.ListenUDP` reaches no one); see [troubleshooting](troubleshooting.md#udp). There is no DNS; address nodes by `nX` or `10.0.0.(X+1)`.

### The simulated disk

Each node has its own in-memory filesystem, mounted at `/`. The stock `os` package works on it: open, read, write, pread/pwrite, seek, truncate, fsync on files and directories, rename, unlink, mkdir, readdir, stat. It keeps two copies of the data: the **page cache** (what reads see) and the **durable** state (what survives a crash).

The defaults differ by command. `mangosim raftsim`, `mangosim sweep` and `mangosim shrink` run with torn crashes on, `-fs ext4` and `-fsyncerr linux`; `-fs posix -fsyncerr posix` selects the strict model but leaves `-torn` on, so a strict-POSIX crash without torn sectors also needs `-torn=false`. `sim.Run` — and `mangosim test`, which runs the tests that call it — leaves `host.Config.Disk` zero, and the zero `disk.Mode` is strict POSIX with torn sectors off. `mangosim exec` uses the strict POSIX profile, and its `MANGOSIM_FAULTS` profiles add disk errors but no crashes. The rules below describe each switch.

- **Durability.** File data and size become durable only when you `fsync` the file. Create, mkdir, unlink, rmdir and rename become durable only when you `fsync` their **directory**. Under the strict POSIX profile an `fsync` of a file does not also make its directory entry durable: a new file you wrote and synced can vanish after a crash if you did not sync its directory. `-ext4` (`Disk.FileSyncCommitsJournal`) switches to ext4-like behaviour.
- **Kill and power loss.** A kill keeps the page cache, as `kill -9` does on a real OS. A **power loss** throws the page cache away and keeps only the durable state. A kill that lands during an `fsync` lets that fsync finish first, as on Linux (the trace shows `KILL (deferred: fsync in progress)`).
- **Torn crashes** (`-torn`, on by default in the built-in commands). Without it a power loss loses every write and directory change that was not fsynced. With `-torn`, each crash draws what survives instead. Under the `posix` rule each dirty 512-byte sector survives or not on its own, the file size is the old or the new one, and an in-order prefix of the pending directory changes survives. Under the `ordered` rule, which `-fs ext4` and `-fs xfs` (the built-in commands' default) give a torn crash, an in-place overwrite below the file's durable size tears per 4 KiB page (each dirty page wholly below the durable size is kept whole, old or new; the page holding the old end of a grown file can come back mixed at a sector boundary beside the old end) and appended data persists as an in-order prefix of pages; under `-fs posix` an overwrite tears per 512-byte sector. So a guest that never fsyncs loses data on only some of the seeds that lose power. A write inside one sector is never split, unless it crosses the file's durable size: under `posix` and `writeback` such a write can come back cut at the old size, its first part new and the rest lost.
- **Filesystem profiles.** `-fs ext4` and `-fs xfs` make torn crashes behave as those filesystems were measured to (appends persist in order, by whole 4 KiB pages, and only files being written back at the crash tear); `-tornprofile` picks the rule for torn data directly (`posix`, the most permissive; `ordered`; `writeback`; `ordered512`, the `ordered` rule for a disk whose 512-byte sectors are atomic but not its 4 KiB pages, where an overwrite tears per sector). The exact rules, with the kernel measurements behind them, are in [grounding.md](grounding.md#the-disk-model-in-detail).
- **Injected errors.** `-eio` and `-enospc` make a disk call fail with `EIO` or `ENOSPC` at the given per-call probability. A failed fsync persists nothing; with `-fsyncerr linux` (the built-in commands' default; `MANGOSIM_FAULTS=disk-linux` or `all-linux` for `mangosim exec`) it also drops the dirty pages, as Linux ext4, XFS and btrfs do, so a retry returns success without the data. `-lostfsync` makes an fsync return success and do nothing, which no real filesystem does; use it to test whether your code notices.
- **Latency.** `-fsynclat` (`Disk.FsyncLat`) makes each fsync take virtual time, and the sync takes effect at the end, so a crash in the middle leaves it unapplied. `-readlat`, `-writelat` and `-oplat` (`MANGOSIM_READ_LAT`, `MANGOSIM_WRITE_LAT`, `MANGOSIM_OP_LAT` for `mangosim exec`) do the same for reads, writes and metadata calls. They are off by default in the host and in `sim.Run`; `mangosim exec` defaults a write to 8us (the bench's write p50) and a metadata call to 2us (the least value whose lowest draw is one microsecond; a read keeps no latency), so a store that names files by the microsecond no longer meets its own name; `MANGOSIM_WRITE_LAT=0 MANGOSIM_OP_LAT=0` gives the frozen-disk run. A `slowdisk` or `slow-io` fault multiplies one node's latencies for a while.
- **Disk states.** Fault plans can also put a disk into a state that lasts: `disk-full` (allocating calls fail with `ENOSPC`), `bad-range` (bad media under part of a file), `fs-readonly` (ext4 after a journal fault: mutating calls fail with `EROFS`) and `fs-shutdown` (XFS after a journal fault: every call fails with `EIO`).

The trace shows each crash as `disk crash: sectors kept K/D, journal ops kept k/J, files F` after the `KILL (power loss)` line: `K` of `D` unsynced sectors survived, the first `k` of `J` pending directory changes survived, and `F` files are left. When a power loss exposes a choice where the model is stricter than Linux under its usual settings, the run's result carries a **strictness tag** naming the knob that would remove it. A tag is a label, not a verdict: it never makes a violation clean, and a tagged run is not proven to be a model artefact. See [grounding.md](grounding.md#the-disk-model-in-detail).

## Schedule exploration

The host decides which **node** runs: when every goroutine of a node is parked, the host parks the node and picks the next runnable node with a seeded random choice, or advances virtual time if none is runnable.

Inside a node, **by default the seed does not choose the order of goroutines.** Go's wasm run queue is strict FIFO, so the order is deterministic, but two goroutines that are ready at once always resume in the order the Go runtime picks. The seed reaches other interleavings only indirectly, through timing, random values and pauses. If your bug needs a particular order of two goroutines in one process, a plain sweep may never reach it.

- **The `sched` set (opt-in).** A guest built with the `sched` standard-library set (`mangosim env -std fastpath,net,exec,syscall,sched`, or `mangosim build -o out.wasm -std ...,sched`) picks a seeded runnable goroutine at each step instead of the head of the queue, so two goroutines that become runnable together can run in either order, chosen by the seed. `MANGOSIM_SCHED` picks the mode for `mangosim exec`: `random` (the default; a seeded uniform pick at each dequeue), `fifo` (Go's order) or `pct:D` (random priorities with D change points, which reaches orders where one goroutine is overtaken by several). The choice is replayable: a mode other than `random` is recorded in the trace header, and a recording or plan with no sched entry is `random`. The set itself is off by default so that existing traces do not change.
- **The `yield` set (opt-in, experimental).** Built with `mangosim build -o out.wasm -std ...,yield`, the guest may yield at every channel operation, `select`, mutex lock and unlock, and `time.Now`, with a chance of `-yield N` percent at each such operation (`MANGOSIM_YIELD`). It does not split plain memory accesses or `sync/atomic` calls. It is experimental because a 2,000-seed comparison found no bug it reaches that the default and `sched` modes miss. It applies to `mangosim` and `mangosim sweep` alone, not to `mangosim exec`: an exec run reads no `-yield`, and when `MANGOSIM_YIELD` is in its environment it says so and names the `sched` set above as the way to reach other goroutine orders there.
- **By hand.** In your own guest you can call `runtime.Gosched()` at chosen places, optionally guarded by a seeded `rand` draw.

None of this replaces `go test -race`, which runs goroutines on real threads and checks memory accesses: keep it in your CI. What mangosim adds, for an order bug a seed reaches, is that seed: the failing order replays.

## Limits of the platform

- **Flaky tests: most do not reproduce.** Schedule exploration (`MANGOSIM_SCHED=pct:N` with the `sched` set) reproduced a few documented upstream flaky tests that the default scheduler never failed. A stricter test on flaky tests found in open-source Go repositories counted a reproduction only if seeds that failed before the upstream fix passed after it, and none reproduced. Most passed every seed tried; the others needed an outside service, failed on every seed, or ran out of CPU time or memory before they could be judged. The likely reason is the model: most real flakes depend on real parallelism or on how long code takes to run, and mangosim runs one thread and charges no virtual time for computation (the compute charge above reaches a few of these, but it also makes correct code fail, so it is off by default). The frozen clock's own shape — two readings the same, so a strict comparison cannot hold — is what `mangosim exec`'s clock step (above) is on for by default: the strict comparisons of [examples/boundary](../examples/boundary) pass under it on every seed and stable-fail with the step off (the mtime one with the disk frozen with it: its rewrite is a write whose default latency moves the clock), measured; whether a given real-world flake is that shape is still yours to judge. The counts behind this are not reproduced in these docs. What mangosim does give every test is replay: a failure it does find replays from its seed.
- **Single thread.** `runtime.GOMAXPROCS(8)` leaves it at 1 and `NumCPU` reports 1. Bugs that need two threads running at the same instant cannot happen. There is no `-race`.
- **No cgo.** `import "C"` does not build (see [troubleshooting](troubleshooting.md#the-guest-does-not-build-for-wasip1)). Libraries built on cgo, such as `mattn/go-sqlite3`, are out. For sqlite use `github.com/ncruces/go-sqlite3`, which is pure Go (the notes below were written against v0.36.0); the build tag, journal mode and disk model to use are in [the sqlite notes](../compat/X4.md).
- **`os/exec` runs wasm children only.** WASI has no process spawning, so mangosim supplies it: a binary built with the standard-library `exec` set (`eval "$(mangosim env)"`, or `mangosim build`) runs `exec.Command(...)` as a child guest on the same simulated node, with pipes, an exit code, `Wait` and `Kill`. The two supported shapes are the Go helper-process pattern (`exec.Command(os.Args[0], "-test.run=TestHelperProcess")`) and a wasm file on the simulated disk. `os.Executable()` is not implemented on wasip1 and returns an error — except in a guest built with the `exec` set under mangosim, where it answers `/mangosim/self.wasm`, the path the guest's binary runs by. A test whose guest cannot run to a verdict is reported `inconclusive`, never as a pass. A shell script or another program that is not a wasm module on the simulated disk is refused and the test is `unsupported(exec: <path>)`; a name that is not on the disk (`git`, `docker`) fails with `executable file not found in $PATH`. Signals other than termination, process groups and extra file descriptors are not modelled: a spawn whose `SysProcAttr` sets any of the Linux fields — a new session or process group (`Setsid`, `Setpgid`, `Pgid`), a foreground or controlling terminal (`Foreground`, `Setctty`, `Ctty`, `Noctty`), a parent-death signal (`Pdeathsig`) or another user (`Credential`) — is refused before anything spawns, the refusal names the fields it set, and the test is `unsupported(exec: sysprocattr <fields>)`.
- **Busy loops hang.** wasm has no preemption. A goroutine that spins (`for !flag.Load() {}`) never yields, so its node never lets the simulator continue. `sim.Run` and `sim.Sweep` compile the guest with termination checks, so `Scenario.Timeout` (default 60 s of wall time) stops the run and the seed is reported as errored; this costs guest speed. With `Timeout: -1`, and in `mangosim raftsim`, `mangosim sweep` and `mangosim bench`, a busy loop still hangs the process. See [troubleshooting](troubleshooting.md#a-run-hangs-or-times-out). Calls like `time.Sleep`, channel operations and I/O are fine.
- **wasip1 library gaps.** Packages that use `syscall` or `golang.org/x/sys/unix` directly may not compile for wasip1:
  - **mmap**: `syscall.Mmap` is undefined, so bbolt, and the raft stores built on it (`raft-boltdb`, `raft-wal`), do not build.
  - **flock**: undefined in stock wasip1 Go; a guest built with the `syscall` set (in the default `-std` of `mangosim build -o` and `mangosim env`) has it. See [troubleshooting](troubleshooting.md#flock).
  - **DNS**: there is no DNS server to query. `mangosim exec` provides `/etc/hosts` and an `/etc/nsswitch.conf` (`hosts: files`) that keeps the Go resolver files-only, so the guest's own hostname (`wasip1`) resolves to the node's `10.0.0.1` (and `127.0.0.1`), `localhost` resolves as on Linux, and an unknown name fails with `no such host` (`IsNotFound`), never a socket error. Between nodes use `simnet` and node names such as `n0`.
- **Standard `net` on loopback only.** In a guest built with the `net` set (the default of `mangosim build -o`; for `go test -exec 'mangosim exec'`, run `eval "$(mangosim env)"` first), the stock `net.Listen`, `net.Dial`, `httptest.NewServer` and `http.Get("http://127.0.0.1:...")` go through the simulated network of the node itself, with its delays and faults, and the node's interfaces are the ones a Linux box lists: `net.Interfaces` and an interface's `Addrs` answer `lo` (up|loopback|running; `127.0.0.1/8` and `::1/128`) and `eth0` (up|broadcast|multicast|running), whose IPv4 is the node's own address — `10.0.0.1/24` on node 0, `10.0.0.(X+1)/24` on node X — with Linux's MTU, flags and a MAC derived from that address, and `net.InterfaceAddrs`, `net.InterfaceByIndex` and `net.InterfaceByName` read the same table. A framework that walks the interfaces for the first non-loopback IPv4 and advertises it finds one, and a dial to it is a dial to the node itself. `MulticastAddrs` stays empty (a simulated node joins no multicast groups). Not covered: UDP, Unix sockets and `net.ListenPacket` through stock `net` stay Go's in-process fake network (they deliver inside one guest process, with no network delays or faults, and never to another process or node; a server's UDP reply reaches a connected and an unconnected client, and a UDP socket's buffer sizes are accepted, as Linux's are; a Unix socket bound to a path makes an empty file there, which `UnixListener.Close` removes, so a test that waits for the file runs, a bare relative name binds in the working directory as bind(2) does, and an abstract `@name` binds no file, as on Linux; the bind is a disk op, which a disk fault profile can fail, as bind(2)'s can), IPv6 other than `[::1]`, `SO_REUSEADDR`/`SO_REUSEPORT`, and a dial to an address outside the simulation (`EHOSTUNREACH`, or under `mangosim exec` the test is `unsupported(network)`). In `sim.Run` and `mangosim test` runs and in the built-in targets (the default network, `host.DefaultNet`), and under a `mangosim exec` profile with network faults (`MANGOSIM_FAULTS=net`, `all`, `all-linux` or `default`), a loopback hop costs 1-10 ms of virtual time like any other, so a client timeout under 20 ms can fail even without other faults. `mangosim exec` under the profiles without network faults (`none`, the default, `disk` and `disk-linux`) keeps zero latency. Under `mangosim exec` the latency applies only inside a test's window, from the testing package's `=== RUN` line to that test's `--- PASS/FAIL/SKIP` line: process init, `TestMain` code before the first test and after the last one, and the gaps between tests keep zero latency. The host opens and closes the window by reading the guest's stdout, so a test binary that prints such a line itself moves the window.
- **CPU cost.** Wasm is slower than native, by a factor that depends on the workload. Work that relies on assembly (hashing, crypto) or reflection (JSON) is hit hardest.
- **Compile time.** The first compile of a guest takes seconds and is paid again by every new process (see [troubleshooting](troubleshooting.md#the-first-run-is-slow)).
- **Checks see text.** Your checks see what the nodes print, plus the host's result fields. For common properties a guest emits structured events with `mangosim.Event`, which the invariant kit checks without a check of yours; see [structured events](writing-tests.md#emitting-events-and-invariants).
- **The disk model is a model.** Where it is stricter or looser than Linux, and which parts are not measured yet, is listed in [grounding.md](grounding.md).

## Where to go next

- [quickstart.md](quickstart.md): find a bug, replay it and view the trace.
- [writing-tests.md](writing-tests.md): the `sim` API for your own service.
- [exec.md](exec.md): run an existing `go test` suite once per seed.
- [troubleshooting.md](troubleshooting.md): messages and fixes.
- [grounding.md](grounding.md): each fault model against real Linux.
