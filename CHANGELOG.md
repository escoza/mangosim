# Changelog

All notable changes to this project are listed here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project follows [Semantic Versioning](https://semver.org/spec/v2.0.0.html). Until 1.0, only the commands, flags, settings, Go packages and file formats that [compatibility](docs/compatibility.md#stable-commands-and-settings-in-0x) lists as stable are kept across 0.x releases.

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
