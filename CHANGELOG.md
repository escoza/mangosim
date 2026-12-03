# Changelog

All notable changes to this project are listed here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project follows [Semantic Versioning](https://semver.org/spec/v2.0.0.html). Until 1.0, only the commands, flags, settings, Go packages and file formats that [compatibility](docs/compatibility.md#stable-commands-and-settings-in-0x) lists as stable are kept across 0.x releases.

## [Unreleased]

## [0.2.1] - 2026-12-03

0.2.0 was tagged but never released: its continuous integration failed on the published tree, because four of the tree's own checks read files or caches that exist only in the development repository. 0.2.1 is the first release of the 0.2 line. Everything listed under 0.2.0 below ships in it, plus the changes here.

### Added

- `mangosim exec` builds six more modules on wasip1: etcd's `client/pkg/v3` v3.5.17, v3.5.27 and v3.5.33 (socket options fail as "not supported on WASM", as upstream v3.6 does), bbolt v1.3.10, pb v3.0.8's `termutil`, blevesearch's `mmap-go` v1.2.0 (on mangosim's own memory mappings), the 2022 goleveldb that crossplane pins, and `moby/sys/user` v0.4.0.

### Fixed

- The published tree's own checks pass outside the development repository, with no Go build cache set and an empty home directory: the help-code baseline matches the published commands, the host test's file-count floor counts the published files, `TestExecCompileCacheCounts` no longer depends on `GOCACHE`, and the dead-code test no longer counts a helper whose only caller is not published.
- The user docs name the current commands and flags (`mangosim raftsim`, `shrink -exec`, `-mix slowdisk=N`), and list which commands exit 0 and which exit 2 on `-h`.

## [0.2.0] - 2026-12-02

### Added

- The raft checker has a new violation class, `acked write lost everywhere`: an acknowledged write whose index no readable final log holds and no snapshot covers, when at least a quorum of the final logs (`servers/2 + 1`) is readable (a node's latest dump, finished, whole and later than the ack). The `acked write lost` rules judged each final log that holds the index and skipped the ones that lack it, so a store that lost every acknowledged write at once (a WAL that is never fsynced, then a power loss on every node) passed as clean. A trace that passed under 0.1.x can now replay red: that is the point. Under a quorum of readable final logs the rule does not judge the write and prints a warning (`N acked writes not judged for total loss: only K/M final logs`); a refused line in a final log makes it `not decided` instead. `mangosim view` lists the class among its checks, and the sweep report buckets it under `kv`.

- The raft checker has a new violation class, `leader completeness`: an index that was applied is later stored at a term above every term the trace showed before that APPLY, with another entry (`leader completeness: index 66 applied as (t2,ccc91951) by n1.0, then stored as (t3,1/811c9dc5) by n2.1`). Raft's Leader Completeness forbids such an entry on any node, so it is a lost write or a torn store; the old rules saw APPLY lines against each other (state machine safety) and one (index, term) against itself (log matching), and a final log's entry at a committed index (committed entry lost), but not a higher-term APPEND after an APPLY. The bound is the highest APPEND term before the first APPLY, not the APPLY's own term, because a stale leader may legally replicate an entry of a term above the applied one (Figure 8); the same entry at a higher term is not flagged. A refused APPEND or APPLY line that the bound may depend on makes a would-be violation `not decided` (once per run). Three pinned etcdraft traces with lost fsyncs (s26973, s36690, s83807) gain violations of the class; a trace that passed under 0.1.x can now replay red. `mangosim view` lists the class among its checks, and the sweep report buckets it under `raft-safety`.

### Changed

- The fault plan draws from random streams of its own, no longer from the stream of the message delays. `-faults 0`, `-dropfaults` and a plan with one fault more or fewer now keep every message delay, so a run with and without its timed faults is the same run up to the first fault. Each per-operation network coin (the TCP drop, loss and reset coins and the UDP loss, reorder and dup coins) also draws from a stream of its own (stream layout 3), so `-drop 0` or any other coin's probability keeps every message delay and every other coin: a run with and without a coin is the same run up to that coin's first fault. A seed gives a different run than in 0.1.x when it has timed faults (`-faults N`, the kv harness's random partitions and kills) or any coin probability above 0, which includes every run on the default network (1% drops); only a run with neither gives the same run. `mangosim replay`, `raftsim -replay`, `shrink -exec` and a replay inside `go test` refuse every 0.1.x trace, with or without faults: `trace header: recorded with random-stream layout 1 (mangosim 0.1.x); this mangosim draws the fault plan and the message delays from separate streams (layout 3), so the seed gives a different run here. Replay it with the release that recorded it`. Record the run again with this release; a seed with no faults and every coin probability 0 gives the same run. `mangosim view` still shows an old trace. Trace headers are now version 2, with a `streams` key. Fault plans are now version 2; a version 1 plan still runs, its faults as written, and prints `fault plan version 1 (mangosim 0.1.x): its faults apply as written, but message delays are drawn differently in this release, so this is not the 0.1.x run`.

- An fsync now takes virtual time by default: under `-fs ext4` and `-fs xfs` (the default), an fsync with no `-fsynclat` blocks the node for a fixed 1 ms, with no random draw; an explicit `-fsynclat` and a slow-disk window are unchanged, and `-fs posix` still takes no time. A guest that retries create, write and fsync until a full disk frees up no longer freezes virtual time, so the window closes and the seed ends. Every run under ext4 or xfs in which a node fsyncs gives a different run than before; a run under `-fs posix`, a run with `-fsynclat`, and a run that never fsyncs give the same run. A `-branch` fork whose branch point falls inside an fsync is refused, as it already was under `-fsynclat`. The raft example seed and the checked-in regression plan were re-seeded (see `docs/reproducing-695.md`).

### Fixed

- Under `go test -json`, a Go 1.25 or 1.26 guest that logged a test error before the memory cap was reported inconclusive instead of fail. Those Go versions do not mark `t.Error` lines, so mangosim now reads any test log line before the cap as a failure for them, as it does for plain `go test`. A line where a stray escape byte the test printed sits right before a testing mark is read the same way.
- A record this release writes of a run that replayed a version 1 fault plan (a 0.1.x plan: `mangosim exec`'s `faults.json` and trace header, `raftsim -faultsout` and trace header) is a version 2 plan, no longer version 1. The run is this release's, and version 2 is the lowest version that replays the record to the same trace; a version 1 record replays it too, but printed the 0.1.x warning on its own replay, about a record this release wrote. The warning now also says what to do: `fault plan version 1 (mangosim 0.1.x): its faults apply as written with this release's message delays, so the run is not the 0.1.x one; to replay this run, replay a record of it (faults.json, the trace header), not this file`.

## [0.1.1] - 2026-11-27

First release.

### Added

- A deterministic simulator for Go code: it builds your program for `GOOS=wasip1 GOARCH=wasm` with a stock Go toolchain and runs every node in one process on the wazero WebAssembly runtime, with no Docker and no C toolchain; a small standard-library overlay replaces one line of the Go runtime by default. The same seed gives the same run with the same binaries and options, and a failing seed replays to the same trace.
- Simulated time, scheduling, network and disk. Time is virtual. The seed picks which node runs next. Each node has an in-memory filesystem with fsync, power loss and torn writes. TCP on loopback and the `simnet` sockets go through a simulated network.
- Fault injection drawn from the seed: network delays, drops, resets and partitions, node kills and restarts, lost and torn writes, injected disk errors and fsync latency.
- Schedule exploration (the opt-in `sched` set), where the seed picks among goroutines that are runnable at the same time: `random`, `fifo` and `pct:D`.
- The `mangosim` command: `test` runs the tests of a package once per seed, `exec` runs an existing `*_test.go` suite unchanged once per seed (`go test -exec 'mangosim exec'`) to find out whether a test is flaky, `replay` re-runs a failing trace, `view` writes a trace as an HTML page, `build` builds a guest, and `env` prints the shell lines that set up the toolchain.
- Generic checkers any guest can use: at-most-once effects, lease and lock exclusivity, eventual convergence after a quiescence window, and linearizability for a key-value history.
- Seven small example services, each with one planted bug that mangosim finds from a named seed, and the fixed version beside it.
- A Dockerfile for building the `mangosim` binary, and a script that builds release binaries for linux and darwin on amd64 and arm64 with a `SHA256SUMS` file, reproducibly from a git tag. The script also writes `mangosim_licenses.tar.gz` (the licence texts for the upstream files compiled into the binaries, listed in `SHA256SUMS`), and the image carries the same texts in `/usr/share/doc/mangosim/`.

### Changed

- `mangosim check`: a build with both a mangosim limit and a compile error exits 3 (a limit), not 1 as development builds before this release did, so an error on another line never hides a limit. Each message of a wasip1 failure is judged by its own file:line, and a native build that stops early (a `syntax error`, or `too many errors`) or never compiles a failing package (`[setup failed]`, on that package or on every target that imports it) exits 2.

### Known limits

- Single thread: there is no `-race`, bugs that need two threads at the same instant cannot happen, a goroutine that spins without yielding hangs its node, and cgo is not supported.
- Traces are not guaranteed to replay across 0.x releases. A trace replays byte for byte only on the build that recorded it (the same guest, host and Go toolchain); see [compatibility](docs/compatibility.md#file-formats).
- Slower than native, by about 5x to 36x depending on the workload and the machine.
- A seed names one run of one guest binary under one mangosim binary with one set of options, not a source tree, and the Go toolchain is part of both binaries.
- Your host-side code (scenario arguments, tuning functions and `Check` functions) runs in the host process and is not deterministic.
- Stock `net` without the `net` overlay is Go's in-process fake network, with no faults. There is no DNS resolver, and UDP through stock `net` builds but never delivers.
- A shell script on the simulated disk, or a program that is not a wasm module, run through `os/exec` is reported as unsupported; `git` is not on the simulated disk, so running it fails with "executable file not found in $PATH"; a test that imports a docker client is reported as unsupported.
