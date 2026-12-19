# mangosim exec reference

`mangosim exec` runs a package's ordinary `*_test.go` tests, unchanged, under the simulator: every top-level test, once per seed, each run in its own guest. This page lists everything it reads, does, writes and promises. The walk-through is [guide chapter 2](guide/02-run-existing-tests.md); [ci.md](ci.md) runs the same `go test` line in GitHub Actions; the other commands are in [cli.md](cli.md).

## Synopsis

```text
go test [go test flags] -exec 'mangosim exec' [packages]
mangosim exec <test.wasm> [-test.* flags]
mangosim exec -h | -help | --help
```

- `go test -exec 'mangosim exec'` is the usual form. `go test` builds each package's test binary and runs `mangosim exec <binary> <-test.* flags>` in the package directory. The binary must be a wasip1 build (`GOOS=wasip1 GOARCH=wasm`); `eval "$(mangosim env)"` sets that, mangosim's standard-library overlays, a compatibility `-modfile` and `-overlay`, `-mod=mod` and `-trimpath` in the shell.
- Called directly, the first argument is the test binary and the rest are passed to it as test flags. `mangosim exec` has no flags of its own: `go test` passes none, so every option is an environment variable.
- `-test.*` flags reach the binary, with the exceptions under [test selection](#test-selection). `-test.v` is always on in the guest. A binary built with Go 1.27 or later runs with `-test.v=test2json`, so its testing marks `t.Error` and `t.Fatal` lines; mangosim prints that output in the layout plain `go test -v` prints, and prints the framed lines as written only for `go test -json`. A binary built with Go 1.25 or 1.26 runs with `-test.v=true`, or `-test.v=test2json` when `go test -json` asked for it. The printed layout differs from native `go test -v` in two cases. A test that dies before its own verdict (the memory cap, a runtime `fatal error`, a timeout) also shows the verdicts of the subtests that finished, at the end of its output, indented as plain `go test -v` indents them. A raw stdout print (not `t.Log`) that starts with four spaces, printed between a subtest's return and the parent's next log line, can move one `=== NAME` line up by a few lines. `go test -json` prints the stream untouched.
- With no arguments it prints its help to stderr and exits 2. `-h`, `-help` or `--help` as the first argument prints the help to stdout and exits 0.
- `mangosim check ./...` (experimental) builds the test binaries for the simulator first and tells a mangosim limit from a compile error ([compatibility](compatibility.md#when-the-build-fails)); when it exits 0, `go test` reuses its build.

The module-wide form:

```sh
mangosim check ./...
go test -timeout 0 -exec 'mangosim exec' ./...
```

`-timeout 0` turns off `go test`'s own limit on the whole package run (10 minutes by default): `mangosim exec` runs every test once per seed inside that one limit, and `go test` kills it one minute after the limit with a goroutine dump and no summary or report ([troubleshooting](troubleshooting.md#go-test-kills-the-run-ran-too-long)). `MANGOSIM_TIMEOUT` bounds each run instead. `go test` does not cache a run under `-exec`, so every command runs the tests again, whatever changed; the `-count=1` in the examples is not needed for that and does no harm.

## Example

The outputs below were recorded at the repository root on Linux (amd64) with Go 1.27.3, the checkout's path shown as `/home/you/mangosim`. Timings and paths differ between machines; seeds do not, nor do trace hashes under the same Go toolchain (the trace header records the Go version that built mangosim and the guest's sha256).

```sh doccheck
eval "$(mangosim env)"
```

```sh doccheck
go test -count=1 -timeout 0 -exec 'mangosim exec' ./examples/flaky
```

```text
ok  	go.escoza.com/mangosim/examples/flaky	3.638s
```

The same package on 200 seeds, one test:

```sh
MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec 'mangosim exec' -run '^TestFetch$' ./examples/flaky
```

```text
=== RUN   TestFetch
    flaky_test.go:19: Fetch: flaky: backend timed out
--- FAIL: TestFetch (0.05s)
mangosim exec: go.escoza.com/mangosim/examples/flaky: 1 tests x seeds 1:200 (faults none): 1 flaky
mangosim exec:   flaky         TestFetch failing seeds [91 106 131]: 3 of 200 seeds fail
mangosim exec:     replay: mangosim replay /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt
mangosim exec:     view:   mangosim view /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt
mangosim exec: unsupported: 0
mangosim exec: report /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/report.md
FAIL
FAIL	go.escoza.com/mangosim/examples/flaky	18.606s
FAIL
```

Exit code 1. The lines are described under [terminal output](#terminal-output).

## What one run does

### Test selection

- The tests are the names the binary's own `-test.list` prints that are top-level `Test`, `Fuzz` or `Example` functions declared in the package under test (read from the binary's function table), each once, in listed order. Benchmarks are not listed. A line that `TestMain` prints is never taken for a test name.
- The listing run runs `init` and `TestMain` but no test. It is bounded by the larger of `MANGOSIM_TIMEOUT` and 5 minutes of wall time, and by `MANGOSIM_VIRTUAL_LIMIT`. A listing that exits non-zero or does not exit is a runner error (exit 2), with the binary's output on stderr.
- `-test.run`: the part before the first top-level `/` selects the tests to list; each listed test then runs with `-test.run=^<name>$/<rest>`, so a `/` pattern selects subtests as `go test` does.
- `-test.run` with a top-level `|` where any alternative has a `/` (`'TestA/x|TestB'`) is refused (exit 2): `go test` runs each alternative on its own, which a per-test run cannot reproduce. A `|` without `/` is accepted.
- `-test.skip`: tests it excludes are dropped from the list, and the flag also reaches every run (it skips subtests there).
- A non-empty `-test.bench` is refused (exit 2) unless `MANGOSIM_WHOLE=1`.
- `-test.list=<pattern>` given by the caller runs the binary once, prints its output unchanged, and exits with the binary's exit code.
- `MANGOSIM_WHOLE=1` replaces the list: the whole binary runs once per seed with the flags as given, reported as one test named `(whole binary)`.

### Each (test, seed)

- Every (test, seed) runs in a fresh guest instance of the test binary on one simulated node: a new disk from the package snapshot, a new clock, a new scheduler. Nothing carries over between runs.
- Seeds run from the low to the high end of `MANGOSIM_SEEDS`, inclusive, for every test. `MANGOSIM_J` runs that many guests at once; each record is filed under its (test, seed).
- Time is virtual: the clock does not move while the guest computes (unless `MANGOSIM_CLOCK_CHARGE` is set) and jumps to the next deadline when it blocks, so `time.Sleep` and timers fire exactly on their deadline and take no wall time. Each clock read is `MANGOSIM_CLOCK_STEP` (default 1ns) later than the one before, so two reads never read equal and a strict comparison of two readings — a block time after the last one, a sleep that overshot, a rewritten file's mtime — holds as it does natively; `0` turns the step off, and a trace recorded before the default was recorded at `0` (an absent header key reads as that off). A guest that spins on the clock still stalls the virtual clock at 0s so `time.Sleep` and timers never fire (`MANGOSIM_CLOCK_CHARGE` and `MANGOSIM_SPIN_YIELD` advance the clock for such loops; the step moves the readings, not the timers). The clock also moves by each disk call's latency draw: a write waits 8us and a metadata call 2us by default (`MANGOSIM_WRITE_LAT`, `MANGOSIM_OP_LAT`; a read stays free, `MANGOSIM_READ_LAT`), so timers and `-test.timeout` count those waits, and a kill that lands inside a call's wait is deferred to the wait's end. The real-time clock starts at 2026-01-01T00:00:00Z (`MANGOSIM_CLOCK_EPOCH` sets another start date and `MANGOSIM_CLOCK_PHASE` moves it per seed). `-test.timeout` counts virtual time.
- Randomness: the guest's random source (`random_get`) is seeded from the run's seed.
- Scheduling: a binary built with the `sched` standard-library set runs goroutines in a seeded random order by default (`random`; `MANGOSIM_SCHED` picks another); any other binary runs them in Go's own order. The report's `sched:` line names which.
- Each run is bounded by `MANGOSIM_TIMEOUT` of wall time and `MANGOSIM_VIRTUAL_LIMIT` of virtual time, and by `MANGOSIM_WATCHDOG` when that is set.
- How the wall limit is enforced (Linux, with `MANGOSIM_WATCHDOG` off and `MANGOSIM_TIMEOUT_PREEMPT` unset): `mangosim exec` starts itself once more as a worker process that makes every run. The worker's guest is compiled without wazero's loop-termination checks (a Go call at every loop header, most of the wall on a loop-heavy test), and the run stops at its first host call past the limit, with the same `timeout` class and reason as before. A guest that makes no host call cannot be stopped from inside the worker: the `mangosim exec` process you started holds no guest, notes each run the worker begins, and when one is still running a quarter of the limit later (2s to 30s) kills the worker and runs the package again itself with the checks compiled, as it always did, which stops the spinner and classes it. That fallback costs the limit plus the grace once per package and prints one `mangosim exec:` line on stderr naming the test; the report is the checked run's. A run that goes quiet just before the limit and finishes inside the grace passes where the checked run would have classed it `timeout`. Anywhere else (another OS, the watchdog armed, `MANGOSIM_TIMEOUT_PREEMPT=1`, `replay -exec`, `shrink -exec`) every run is made with the checks compiled, in one process.
- **If the process that started `mangosim exec` dies mid-run** (a `go test` that was killed, a `timeout` that ended it), nothing is left behind (Linux). The supervisor watches its parent's pid a few times a second, and when it is no longer the one that started the process — the parent died and the process was re-parented — it stops the worker and exits 2, printing one `mangosim exec:` line on stderr. The worker also carries a parent-death signal (of the thread that started it), so a `SIGKILL` to the supervisor process alone ends the worker directly. A live parent keeps its pid and its children, so the watch cannot fire in a run whose `go test` is alive: a run that finishes normally behaves exactly as before. A signal that reaches the whole process group (a terminal's Ctrl-C, or a `timeout` that forwards its signal) already ends both processes; the watch is for the death of `go test` alone. On another OS every run is checked in one process, and there is no worker to outlive anything.
- What the reason says. A wall timeout keeps today's text, `wall timeout <limit> (MANGOSIM_TIMEOUT): the guest did not finish`, unless the host's step record — the last 1024 scheduler steps of a stoppable run, kept only for this report — measures a full window whose steps advanced the virtual clock by at most 250µs a step; then it reads `wall timeout <limit> (MANGOSIM_TIMEOUT): virtual time advanced <d> (or: did not advance) over the last <N> steps (<W> of wall): a spin-wait, or work that never waits on a timer; the most-run node was <node>`. That shape is reported as the measured facts, never as a verdict: a spin-wait that yields produces it (each turn of the wait ends in a `poll_oneoff` whose deadline the clock reaches at once, so every turn is a short step and the watchdog, `MANGOSIM_WATCHDOG`, which judges one step that never yields, never sees it), and so does work that never waits on a timer — a CPU-bound guest's goroutine handoffs take steps at a frozen clock too (with `MANGOSIM_SPIN_YIELD` armed, the forced waits step it like a spinner's) — and the host sees nodes' steps, not guest goroutines or channels, so it cannot tell the two apart and names both. A spin-wait that yields can only end when the scheduler runs the goroutine it waits for: if nothing ever sets the condition it waits on, no amount of wall time will end it; work that never waits runs until it is done, so the remedy is a bigger `MANGOSIM_TIMEOUT` (or the spin-stall hint, under [terminal output](#terminal-output)). The node is named as a node (`n0.0`, a child process `n0.0/p3`); the guest's function is never named, because a stopped wasm guest exposes no stack. A guest whose steps advance the clock in milliseconds (real sleeps and timers) keeps today's text: it is slow, not flat, and the same remedy applies.
- A `timeout` reason carries, after a `; `, the count of UDP datagrams the run sent to addresses with no socket and the last such address — `; 1 UDP datagrams to addresses with no socket (last 127.0.0.1:9)` — when the run made any (`MANGOSIM_TIMEOUT`, `MANGOSIM_VIRTUAL_LIMIT` and `-test.timeout` endings alike). In a binary built with the standard-library `net` set, a UDP send to an address no socket held is refused (a connected write's `connection reset by peer`) or dropped without a word (an unconnected send reports success), where Linux's ICMP port unreachable would fail a later call; each such send traces `udp to <addr>: no socket` in the run's trace, and a guest that stalls waiting for a reply to it gets the note in its verdict. A run that misses no socket, and a miss whose verdict is not a timeout (a pass, a fail), carries no note.
- A run's output, exit code and the host's own records decide its [class](#classes).

### The guest's disk and environment

- **Disk.** A snapshot of the module root around the package, taken once at start, mounted at the root's real path (with any `.` and `..` components cleaned: a directory reached through `..`, as a temporary directory under a `TMPDIR` that has one is, is mounted, and is the guest's `PWD`, at the clean path), or at `/mangosim/mod` for a `-trimpath` binary, whose `PWD` is `/mangosim/mod/<the package directory relative to the module root>`. So a test finds a file beside its package: the module root's `testdata/`, a sibling package's, opened by a path relative to the package (`os.ReadFile("../testdata/case.json")`). Symlinks inside the module root are copied as what they point to. A symlink is left out, with a warning on stderr, if it leads outside the module root or into its `.git`, `mangosim-out` or `.mangosim`, if it is broken or loops, if its target is not a regular file or a directory, if `Stat` on the target fails, or if the directory holding the symlink cannot be resolved. `.git`, `mangosim-out`, `.mangosim` and `node_modules` directories are not copied. A module root over 256 MiB falls back to the package directory alone, with one warning on stderr (a file the test reads outside the package is then still missing); a package snapshot over 256 MiB is refused (exit 2). The trace header's `mount` key says `module` when the module root was mounted; a header without the key is a package snapshot.
- Beside the snapshot: an empty `/tmp`, `/etc/hosts` (`localhost` for 127.0.0.1 and ::1; the guest's own hostname, `wasip1`, for the node's 10.0.0.1 and 127.0.0.1), `/etc/nsswitch.conf` (`hosts: files`, so name lookups answer from the hosts file alone and an unknown name is `no such host`, with no DNS query), and the time zone database (see `ZONEINFO` under [other variables read](#other-variables-read)), mounted at `<GOROOT>/lib/time/zoneinfo.zip`, or at `/mangosim/zoneinfo.zip` for a `-trimpath` binary.
- **Environment.** Exactly `PWD` (the package directory as the guest sees it), `TMPDIR=/tmp` and `HOME=/tmp` (a directory that exists and is writable, so `os.UserHomeDir`, `os.UserCacheDir` and `os.UserConfigDir` work), plus `ZONEINFO` for a `-trimpath` binary with a time zone database mounted, and `MANGOSIM_DEMO_BUG` when the caller sets it (the examples' switch to their planted bug), and `MANGOSIM_KNOBS` when the caller sets it (a test's `knob` calls: [experimental settings](#experimental-settings)). The rest of the caller's shell environment does not reach the guest.
- **Processes.** In a binary built with the standard-library `exec` set, `os/exec` starts a child guest of the same node (same disk and address, own pipes, exit code, `Wait` and `Kill`). The test binary is `argv[0]` (`/mangosim/self.wasm`), so `exec.Command(os.Args[0], "-test.run=TestHelperProcess")` works. `os.Executable` answers `/mangosim/self.wasm` in every guest built with the set, whatever its `argv[0]` — a binary that never spawns keeps the bare default `argv[0]` (`guest`) and no marker file, but the name it runs by is still the test binary.
- **Network.** In a binary built with the standard-library `net` set, Go's TCP goes through the simulated network (the report's `net:` line says `simnet`); otherwise Go's in-guest fake network is used and network faults do not reach it (`in-guest fake, no faults`).
- A binary built without `-trimpath` gets a warning on stderr: its traces hold the checkout's path and differ between checkouts.
- A binary run in a shell that shows no mangosim env at all — `go test -exec` before any `eval "$(mangosim env)"` — gets a warning on stderr naming the step, `run eval "$(mangosim env)" in this shell, then re-run go test`, and saying what the run does meanwhile: it goes ahead, on the binary as `go test` built it, without the standard-library overlays and any module compat overlay (a [troubleshooting](troubleshooting.md#go-test--exec-mangosim-exec-passes-and-warns-of-no-mangosim-env) entry shows where the warning hides under `go test`). A listing run (`-test.list`) prints none: it runs no test, so no overlay is missed. A shell an eval has run in, whatever its `-std` and whether it applied any overlay, shows the variables the eval exported and is not warned here; one whose `GOFLAGS` carry the `-modfile` or `-overlay` of an eval is this shell's env, warned about only when stale, or refused ([other variables read](#other-variables-read)).

### Faults

`MANGOSIM_FAULTS` names a profile. Faults are drawn per operation from the run's seed, and only inside a test's window: from the testing package's `=== RUN ` line to its unindented `--- PASS/FAIL/SKIP` line, so not during process start or `TestMain` teardown — and not inside a `crashtest.Setup` the test holds open, nor while the testing package itself removes a `t.TempDir()` directory after the test ([faults after setup](#faults-after-setup)). The window is read from the guest's stdout, so a guest that prints such a line itself moves it.

| profile | stable | what it injects |
|---|---|---|
| `none` | yes | nothing (the default) |
| `disk` | yes | per disk operation: EIO on 1% of the ops that reach the device — a read of data not in the page cache, any write whether or not it needs a new block, a fallocate, a truncate, an fsync, an msync or a name op (a failed write lands no bytes, unlike an ENOSPC one, and a failed fsync's data is the profile's failed-fsync model's), ENOSPC on 0.5% of the writes and fallocates that need a new block, the mkdirs, creates and renames (a growing truncate never takes it; a failed write lands a seeded prefix), 2 ms mean fsync latency. Never on the package files, which are cached. No power loss or torn writes |
| `net` | yes | per TCP segment on simulated sockets: 1-10 ms latency, 5% delayed 80 ms more, 5% dropped and held until the 200 ms retransmit, 0.5% reset, 0.2% lost (reset after the retransmit timeout) |
| `all` | yes | `disk` and `net` |
| `default` | experimental | the same as `all` |
| `disk-linux` | experimental | `disk`, with Linux failed-fsync behaviour: a failed fsync drops the data it was writing, a retry returns OK, and each open file sees the error once |
| `all-linux` | experimental | `disk-linux` and `net` |
| `probe` | experimental | per accepted TCP connection inside the test window (50% chance, at most 1 live per listener and 4 per run): opens one silent client connection on loopback that sends nothing, discards writes, and closes with FIN when the server closes or the test ends (needs `simnet` or the stdlib `net` overlay; no disk or segment faults) |

The profile names are stable; the rates are not. `mangosim exec -h` prints the current rates.

A (test, seed) that failed or hit a virtual-time timeout and injected at least one fault, or that ran under `MANGOSIM_PLAN`, is run again at the same seed with faults off. It is `fault-fail` when that re-run passes, and a plain `fail` otherwise (a hang stays a `timeout` when the re-run does not pass). A `fault-fail` from a failing run whose every `t.Error` or `t.Fatal` block (subtests and every `-test.count` iteration included, and each failed iteration with one) names an injected error (I/O error, no space left on device, connection reset), that did not panic, and that did not end inside the test, is tagged `fault-surfaced`: the test's own check reported the injected error. A run that ends inside an iteration of the test (under `MANGOSIM_WHOLE=1`, of any top-level test; its `=== RUN` line with no `--- PASS`, `--- FAIL` or `--- SKIP` of its own after it: `log.Fatal`, `os.Exit`, zap `Fatal`) is never tagged, whatever the blocks before it named: that iteration failed with no block. Untagged, it failed some other way. A block is what the test's `t.Error` or `t.Fatal` call printed, as Go 1.27's testing marks it, so a line the code under test logs is never one, whatever it says. A test binary built with Go 1.25 or 1.26 marks nothing, and there a block is read by its shape: a `file.go:N:` line indented by four spaces or more, with its deeper-indented lines; a line the code under test prints indented like those can then count. `mangosim shrink -exec <trace>` minimises a `fault-fail` plan.

A test is tagged `fault-surfaced` when every failing seed of it is a surfaced `fault-fail`. The summary gives such a test no row of its own when every other seed of it passed: one `mangosim exec:   fault-surfaced: <n> tests failed only on an injected error their own check reported (<kinds>); list: <report path>` line replaces the rows, after the other rows; `report.md` names the tests under its table and `report.json` keeps every seed, class and tag as before. A tagged test with a `timeout`, `inconclusive` or other non-passing seed keeps its row. `MANGOSIM_FAULT_SURFACED_OK=1` excuses the `fault-fail` seeds of a tagged test in the exit code ([exit codes](#exit-codes)); unset, the exit code is what it was.

### Faults after setup

A test that starts a cluster or a server takes faults while it forms: at the default rates, most seeds of such a test die before they reach what the test is about. `crashtest.Setup` (package `go.escoza.com/mangosim/mangosim/crashtest`, experimental) holds the faults off while the setup runs. Hold faults only while creating what must exist before the thing you test; if creating it is the thing you test, keep it outside `Setup` — a write that never takes a fault says nothing about how the code handles one.

```go
package store

import (
	"fmt"
	"os"
	"testing"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

// writeStep makes one file: a create, a write and a sync, three operations
// the profile can fault. Every step's error is checked: a failed write must
// never count as done.
func writeStep(dir string, i int) error {
	f, err := os.Create(fmt.Sprintf("%s/f%d", dir, i))
	if err != nil {
		return err
	}
	if _, err := f.WriteString("data"); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func TestStore(t *testing.T) {
	dir := t.TempDir()
	crashtest.Setup(t, func() {
		// The setup: 300 files that must each succeed. No fault reaches it.
		for i := 0; i < 300; i++ {
			if err := writeStep(dir, i); err != nil {
				t.Fatalf("setup write %d: %v", i, err)
			}
		}
	})
	// The faults start here. This work tolerates them: it retries each write
	// until it succeeds.
	for i := 0; i < 400; i++ {
		for try := 0; ; try++ {
			if err := writeStep(dir, 10000+i); err == nil {
				break
			} else if try >= 500 {
				t.Fatalf("work write %d: %v", i, err)
			}
		}
	}
}
```

Outside `mangosim exec` (plain `go test`) `Setup` only calls the function. Under `mangosim exec`:

- Entering `Setup` closes the test's window (the trace prints `faults disarmed`); leaving it reopens the window, if the test's window was open (the trace prints `faults armed`). Leaving happens on every path out of the function: return, panic, `t.Fatal`/`t.Skip`. A panic is not caught: the failure reads as it would without `Setup`.
- Nothing is drawn or counted while the window stays off, and the op numbers continue when it reopens, so `MANGOSIM_PLAN`, `mangosim replay`, `mangosim shrink -exec` and `MANGOSIM_FAULTS_MIN=1` all behave: a forced minimum fault falls on the first eligible operation after the setup, never inside it.
- Setups nest and overlap: the faults stay off while at least one `Setup` is open, so one parallel subtest's `Setup` also holds the others' faults. A hold left open when its test's verdict line arrives (a leaked goroutine's) is dropped, so the next test keeps its faults; the run that left it still counts as one that ended inside `Setup`.
- `TestMain` has no `*testing.T` to pass, so `Setup` there takes a `crashtest.TB` of your own (the interface has four methods). A hold opened before any test holds the whole run's faults off — every test runs unfaulted, and the summary's `faults: <k> of <n> tests had no fault injected at any seed` line is what shows it.
- A power loss is not a window fault: a `CrashRecover` the setup calls, or one whose write calls `Setup`, runs as asked ([crash and recover](#crash-and-recover)).
- A run whose tests never call `Setup` is unchanged, byte for byte: same trace, same faults, same draws. With `MANGOSIM_FAULTS=none`, `Setup` adds no trace line. Importing the package for `Setup` alone does not make the run a crash run: the disk stays `posix` unless a test calls the crash helper.
- The testing package's own removal of a `t.TempDir()` — it runs after the test's function, before the `--- PASS` line, so inside the window — is held the same way, by the standard-library `cleanup` overlay set (on by default in `mangosim env`; drop it with `-std fastpath,net,exec,syscall` and a binary built without it behaves as before). The removal draws and counts nothing, and a removal that fails for a reason no fault injected still fails the test, as before. A `t.Cleanup` of your own keeps its faults: the hold covers that one removal and nothing else.

The summary names the two ways a setup goes wrong, once per test, after the result rows, with at least five seeds and more than half of them on one side; both lines change no verdict, class or exit code, and both are in `report.json` (the test's `setup_note`, and the seeds' `setup`, `setup_end` and `setup_break`) and `report.md`:

- The test calls `Setup`, and most of its seeds ended inside one — the run ended with a hold open, or a setup's function left by panic or `Goexit` without the test passing:

```text
mangosim exec: 12 of 20 seeds of TestCluster ended inside crashtest.Setup, with no faults on: fix the setup first; these seeds tested nothing after it
```

- A fault profile is on, the test never calls `Setup`, and most of its seeds failed only on an injected error the test's own check reported (`fault-surfaced`), or skipped after a fault was injected — possibly its setup dying under faults that `Setup` would have held off:

```text
mangosim exec: 18 of 20 seeds of TestCluster stopped on an injected error the test itself reported; if that is while it sets up, wrap the setup in crashtest.Setup so faults start after it (docs/exec.md#faults-after-setup)
```

### A suite that does not expect faults

Most suites check every error a call returns, so the first injected error fails the test through its own check: under a fault profile such a suite fails many tests on many seeds, each a `fault-fail` tagged `fault-surfaced`, and that says little about how the code handles a fault it does not return. The summary names these tests in one `fault-surfaced:` line, and `MANGOSIM_FAULT_SURFACED_OK=1` also takes them out of the exit code, so what is left, the tests that failed on wrong data, a panic, a hang or with faults off, is what the run is for. The excuse is off by default: a bug whose only symptom is an error that names an injected one (`input/output error`) is excused with the rest, so the report keeps every seed and the line always prints the count.

### Crash and recover

A test that calls `crashtest.CrashRecover(t, write, recover)` (package `go.escoza.com/mangosim/mangosim/crashtest`, experimental) gets a power loss under `mangosim exec` under every `MANGOSIM_FAULTS` profile (`none` included): calling the helper is the request. Exceptions:

- A `MANGOSIM_PLAN` crashes only at its `crash-point` (if any), and a plan with a `disk-pick` event fails the test: the host refuses the scope (`ENOTSUP`).
- If `write` makes no disk-modifying call, no crash is injected.
- In the faults-off baseline re-run (no crash) and the listing run, crashes are off and no crash is injected.

How it works:

- **The scope.** `write` runs to its end on a fresh directory `c.Dir`. Every disk call of the test process and its children that changes the disk and succeeds while `write` runs is a candidate (writes, syncs, creates, renames, removes, `msync`; reads and stats are not). The seed picks one candidate uniformly; what a power loss right after it leaves is the disk model's torn crash (the Limits bullet below), and `c.Dir` is replaced by exactly that before `recover` runs. Files outside `c.Dir` are not touched. `c.Acked()` holds the keys `write` acked up to the chosen operation.
- **Classes.** The power loss is an injected fault, kind `crash-point`. A run that fails with one is run again at the same seed with faults off, where the helper runs both funcs with no crash: `fault-fail` when that re-run passes (the store lost what it acked), plain `fail` when it fails too (the test fails without a crash). The terminal's seed line names the operation: `(1 crash-point; crash-point: power loss after disk op 17 of 212)`, and the summary line's `(faults none)` reads `(faults none + crash helper)` when any run crashed.
- **Replay.** The run's `faults.json` holds the `crash-point` (its `op` is the candidate number), also under `MANGOSIM_FAULTS=none`. `mangosim replay <trace>` (with `-keep-disk` too, and `MANGOSIM_REPLAY`) re-runs the seed in the mode the trace header records, under any profile, and meets the same point; `MANGOSIM_PLAN` re-runs that point and no other (a plan without a `crash-point` crashes nothing). A point the run never reaches (its scope counts fewer disk ops than when the plan was recorded, for example after the store changed its writes) crashes nothing too, and the summary names it ([terminal output](#terminal-output)). Under a fault profile `mangosim shrink -exec` keeps the `crash-point` when the failure needs it, like any other fault. Under `none` the trace keeps no plan: `mangosim shrink -exec <trace>` starts from the `faults.json` beside it and drops any crash-point the failure does not need; the summary prints the `shrink:` line when that plan holds more than one event, and leaves it out for a one-point plan.
- **The trace.** `crash scope: armed dir=<dir> mode=<mode>`, `crash scope: power loss after disk op <k> of <n>`, the `disk crash:` line, and `crash scope: <files> files, <bytes> bytes survive in <dir>`.
- **Limits.** The process is not restarted: `recover` runs in the process that ran `write`, so open a fresh store in `recover` and keep no state in globals. Scopes do not overlap: a second `CrashRecover` while one is open (a parallel subtest, or a call inside `write`) fails the test with `crashtest: the host refused a crash scope on <dir>: another CrashRecover is running (EBUSY): calls do not overlap, so parallel subtests cannot each call it`. The crash is at an operation boundary, and it tears as ext4 in its default data=ordered mode does (under every `MANGOSIM_FAULTS` profile, `none` included): a seeded prefix of the unsynced creates, renames and removes survives, and every name logged before the last successful file `fsync` survives with it (ext4's file `fsync` commits the journal); a file that grew comes back at its old length or with a kept in-order prefix of the appended 4 KiB pages, its size at a page end or at its length, never inside a page below that; a growing truncate or fallocate keeps its size whole (the old length or the new one, read as zeros where no write landed); a truncate that shrinks a file comes back at the new length, or at the old length with the old bytes (the range it cut is never written before the shrink commits); every truncate, growing, shrinking or to 0, comes back at its new length once a later `fsync` of any file or directory committed the journal it was logged in; and a 4 KiB page overwritten below the file's durable length comes back whole, with its old bytes or with its new ones, as on a disk with atomic 4 KiB writes (as most NVMe drives have), with one exception: the page that holds the old end of a file that grew, when the old length is not a multiple of 4 KiB. There a 512-byte sector boundary beside the old end splits the page: the sectors from it up are torn with the append, the ones below it with the page, so a write across that boundary can come back part new and part old; a disk with atomic 4 KiB writes writes that page back at once, so there the crash is stricter than the disk. In every other page, a page half old and half new, which a disk with atomic 512-byte sectors and not 4 KiB writes can leave, is never built here. So an unsynced append can come back torn (shorter than written), a new file can be missing when neither it nor its directory was fsynced, and losing every unsynced byte remains one of the outcomes. A run whose disk model has a torn crash of its own tears its scope by that model's rule instead.
- **The filesystem profile.** When the power loss commits what `write` wrote, and so what is left to tear, is the run's `MANGOSIM_FS` profile ([experimental settings](#experimental-settings)): the default, `ext4`, follows the measured kernel's writeback timers, so an image commits as an ext4 disk does at that moment; `MANGOSIM_FS=posix`, the default of the releases before this one, has no in-flight window and tears any unsynced append at any instant. A failure only `posix` shows is one no measured filesystem reached. The profile is recorded in the trace header and in the run's `faults.json`, and a replay runs under the recorded one whatever the shell says.

## The settings you will use

These are stable: a later 0.x release keeps their names and value forms ([compatibility](compatibility.md#stable-commands-and-settings-in-0x)). Durations are Go durations (`500ms`, `2m`). A refused value stops the run before any test runs or anything is written, with one `mangosim exec: <VAR>=...` line on stderr and exit 2.

| variable | values | default | what it does | other values |
|---|---|---|---|---|
| `MANGOSIM_SEEDS` | `a:b`, two decimal integers, `a <= b`, at most 2^31 seeds | `1:5` | the seed range per test, inclusive | refused |
| `MANGOSIM_FAULTS` | `none`, `disk`, `net`, `all`; `default`, `disk-linux`, `all-linux`, `probe` are experimental | `none` | the fault profile ([faults](#faults)). Network faults need a binary that uses the simulated network | a value that is not a profile name is read as a plan file, as `MANGOSIM_PLAN`; an unreadable one is refused |
| `MANGOSIM_PLAN` | path of a `faults.json` that `mangosim exec` or `mangosim shrink -exec` wrote | unset | re-runs that exact fault plan: its profile, its filesystem profile, its faults and no others, and its seed unless `MANGOSIM_SEEDS` is set. `MANGOSIM_FAULTS`, `MANGOSIM_FAULT_RATE`, `MANGOSIM_FAULTS_MIN`, `MANGOSIM_NETCLOSE`, `MANGOSIM_SCHED` and `MANGOSIM_FS` may only repeat what the plan recorded | unreadable, invalid or contradicted: refused |
| `MANGOSIM_TIMEOUT` | positive duration | `60s` | wall-clock limit per (test, seed), enforced as described under [each (test, seed)](#each-test-seed). A test runs slower than natively, so a test that takes about 1 s natively can reach 60 s here. A `timeout` from it means "too slow for this limit", not a hang | refused |
| `MANGOSIM_OUT` | absolute directory | `<module root>/mangosim-out/exec` | the report root: each package writes `<DIR>/<package import path>/` | a relative path, or one inside the package directory (except under a `mangosim-out` there), is refused; the inside-one refusal names the default, which would be accepted from every package directory of the module |
| `MANGOSIM_J` | positive integer | `1` | how many guests run at once. Each holds its own simulated guest in memory, so a large value on a small machine can end in `signal: killed` (the kernel's out-of-memory killer) | refused |
| `MANGOSIM_FLAKY_OK` | `1` | unset | `flaky` tests do not fail the package ([exit codes](#exit-codes)) | off |
| `MANGOSIM_INCONCLUSIVE_OK` | `1` | unset | `inconclusive` seeds do not fail the package | off |
| `MANGOSIM_UNSUPPORTED_OK` | `1` | unset | `unsupported` seeds do not fail the package | off |
| `MANGOSIM_FAULT_SURFACED_OK` | `1`, `0` | unset (`0`) | a `fault-fail` test tagged `fault-surfaced` does not fail the package ([faults](#faults), [exit codes](#exit-codes)): the excuse covers the `fault-fail` seeds of such a test, whose every failing seed is a surfaced fault-fail, and never an untagged `fault-fail`, a `fail`, a `timeout` or a `watchdog` seed | refused; `1` is refused with `MANGOSIM_FAULTS=none` |
| `MANGOSIM_REPLAY` | path of a `trace.txt` | unset | replays that one recorded (test, seed) instead of running tests, as `mangosim replay <trace>`; the arguments are ignored and the exit codes are [replay's](#replay) | |

"off" means the value is read as unset, not refused. `MANGOSIM_FAULT_SURFACED_OK` is strict where the other three are not: `1` is on, `0` or unset is off, and any other value is refused, like `MANGOSIM_FAULTS_MIN`.

## Experimental settings

These may change or be removed in any 0.x release. `mangosim exec -h` lists them under `experimental options`. "Recorded" means the value is written into each trace header (and fault plan), and a replay uses it whatever the environment says.

| variable | values | default | what it does | other values |
|---|---|---|---|---|
| `MANGOSIM_SCHED` | `random`, `fifo`, `pct:D` with 0 <= D <= 16, `pct:D/H` with 1 <= D <= 16 and 1 <= H < 1048576 | `random` | goroutine order of a binary built with the `sched` set: a seeded uniform pick at each dequeue (`random`), Go's own order (`fifo`), seeded per-goroutine priorities with D change points (`pct:D`), or the same with the change points spread over the first H picks (`pct:D/H`). Recorded when not `random`; a recording or plan with no sched entry is `random` | refused; any value, `random` included, is refused for a binary built without the `sched` set, and `pct:D/H` is refused for one built before span support |
| `MANGOSIM_FS` | `ext4`, `xfs`, `posix` | `ext4` for crash tests (`crashtest`), `posix` otherwise | the filesystem profile of the test's disk (`disk.FSProfile`): `ext4` (the default for test binaries using the crash helper, `crashtest`) and `xfs` follow the measured kernels' writeback timers, commit and full-disk rules, and an fsync costs 1ms of virtual time; `posix` (the default for every other exec run, so non-crash traces do not move) keeps every ordering a power loss may keep. `posix` has no in-flight window, so any unsynced append can be torn at any instant, a state none of the measured filesystems (ext4, xfs, btrfs, f2fs: 0 of 3,852 crash states) showed; `MANGOSIM_FS=posix` keeps the behaviour of the releases before this one for crash tests. The crash helper's image tears under the profile, so under `ext4` a test can reach a committed file size over zeros, and a short test that never fsyncs a fresh file sees it empty. The summary and `report.md` name a profile other than the run kind's default (`ext4` for crash tests, `posix` otherwise). Recorded (the header's `disk`, and every fault plan this release writes, as plan version 4); the printed plan replay line sets it, and with `MANGOSIM_PLAN` the environment may only repeat the plan's. A plan of version 3, which a release before this one wrote without a profile, runs on `posix`, as it was recorded | refused, exit 2 |
| `MANGOSIM_KEEP_DISK` | a directory that does not exist, or is empty | unset | with `MANGOSIM_REPLAY`: writes the replayed seed's surviving files to the directory. Run it on one package (`MANGOSIM_REPLAY=<trace> MANGOSIM_KEEP_DISK=<dir> go test -count=1 -exec 'mangosim exec' ./pkg`). An exec tree has two captures that matter: `fail-n<node>`, taken at the first `t.Error` or `t.Fatal` line, before testing's cleanup removes the test's files (what a `t.TempDir()` database looks like at the failure), and `end-n<node>`, the end of the run, after the cleanup; `MANIFEST.json` comes last. Needs a test binary built with Go 1.27 or newer, whose `testing` package marks a failing line. A failure with no such line (a panic, a bare `t.Fail`, an exit) has the end of the run only, and the replay prints a line saying so (`hidden-n<node>` is added when an escape byte may hide the mark). A `sim.Run` trace is captured by its own `go test` run, whose `sim` package reads the setting: the power losses and the end, no failing-line capture; when that run wrote no `MANIFEST.json` of the trace, the replay exits 2. Not recorded: it changes no run | an older binary, or a value without `MANGOSIM_REPLAY` (a seed range is not captured): refused, exit 2, with no directory made |
| `MANGOSIM_KEEP_DISK_MAX_MB` | integer MiB, 1 to 8796093022207 | `1024` | with `MANGOSIM_KEEP_DISK`: the most MiB the tree may take; a tree over it is an error (exit 2) and has no `MANIFEST.json` | not an integer, or without `MANGOSIM_KEEP_DISK`: refused |
| `MANGOSIM_FAULT_RATE` | number >= 0 | unset | multiplies every probability of the profile (each clamped to 1); latencies stay. Unset, every seed draws its own rate from 1, 0.3 and 0.1, one third each, a pure function of the seed, so one seed range covers the rates a test may need; `MANGOSIM_FAULT_RATE=1` gives the run of the releases before the draw. The rate a seed ran at is recorded (the header's `fault_rate`, the plan's `MANGOSIM_FAULT_RATE`, and `report.json`'s per-seed `fault_rate` when it is not 1); a seed that drew 1 records none, and an absent rate reads as 1, for ever | refused; refused with `MANGOSIM_FAULTS=none` |
| `MANGOSIM_FAULTS_MIN` | `1`, `0` | unset (`0`) | at least one fault in every test that does a faultable disk operation or TCP segment in its window: the first eligible one is faulted when nothing was injected by then. It spends no random draw, so the rest of the run is the unforced run's. Recorded | refused; `1` is refused with `MANGOSIM_FAULTS=none` |
| `MANGOSIM_NETCLOSE` | `posix`, `linux` | `posix` | `linux` closes simulated sockets as Linux does: an exiting process sends FIN, or RST where it left received data unread; `close()` with unread data sends RST. Not a fault: needs no profile. Recorded | refused |
| `MANGOSIM_WATCHDOG` | duration >= 0 | `0` (off) | stops a run, class `watchdog`, when one scheduler step has held its thread's CPU for this much wall time without yielding. A correct test that computes longer than this without yielding is stopped too. A guest that blocks, or a starved machine, never trips it. Recorded. Armed, it turns the worker off: every run is made with the loop checks compiled | refused |
| `MANGOSIM_TIMEOUT_PREEMPT` | `1` | unset | enforces `MANGOSIM_TIMEOUT` through the compiled loop checks in one process, without the worker: slower on a loop-heavy test, and the way to turn the worker off | off |
| `MANGOSIM_VIRTUAL_LIMIT` | positive duration | `1h` | virtual-time limit per run. Recorded | refused |
| `MANGOSIM_CLOCK_CHARGE` | duration >= 0 | `0` (off) | each clock read advances the node's clock by a seeded amount with this mean, so a guest that spins on `time.Now()` reaches its deadline ([virtual time](concepts.md#virtual-time)). Recorded | refused |
| `MANGOSIM_CLOCK_PHASE` | `none`, `seed` | `none` | `none` starts the real-time clock at 2026-01-01T00:00:00Z in every run; `seed` adds a per-seed offset in [0, 180 days). The monotonic clock is unchanged. Recorded | refused |
| `MANGOSIM_CLOCK_EPOCH` | an RFC3339 time with whole seconds, e.g. `2026-12-01T00:00:00Z`, from 2000-01-01 to before 2100-01-01 | unset | starts the real-time clock at that instant instead of 2026-01-01T00:00:00Z: for a test whose certificate or fixture is not yet valid on 2026-01-01 ([troubleshooting](troubleshooting.md#a-test-fails-with-x509-certificate-is-not-yet-valid)). An offset is read as the instant it names and recorded in UTC; `MANGOSIM_CLOCK_PHASE` adds on top; the monotonic clock, timers and trace timestamps are unchanged. Recorded | refused |
| `MANGOSIM_CLOCK_STEP` | duration >= 0 | `1ns` | each clock read is this much later than the one before, on every clock id, and a stat's file times with them ([virtual time](concepts.md#virtual-time)), so two reads never read equal and a strict comparison of two readings holds as it does natively ([examples/boundary](../examples/boundary) is the fixture package); a sleeping guest's trace body moves with the step on (its wake time shifts), a guest that derives no deadline from the clock traces unchanged, and a guest that spins on the clock still needs `MANGOSIM_CLOCK_CHARGE`, which moves the clock, not only the readings. `0` is off — the host's own default, so `mangosim raftsim`, `sweep` and `bench` keep replaying their pins — and every trace recorded before this default was recorded at it, which is why a header without the `clock_step` key replays as off. Recorded | refused |
| `MANGOSIM_READ_LAT` | duration >= 0 | `0` (off) | mean virtual time of one disk read. Reads keep no default: the shape the write and call defaults fix ([virtual time](concepts.md#virtual-time)) needs no read, and every read is on a store's hot path. Recorded | refused |
| `MANGOSIM_WRITE_LAT` | duration >= 0 | `8us` | mean virtual time of one disk write, the measured p50 of the shape's 64 KiB write (box pg: an AMD Ryzen 7 8845HS, the job dir on btrfs over /dev/loop0; the three runs in [grounding](grounding.md#the-disk-model-in-detail)), raised from the 2us least value whose lowest draw is one microsecond: one write moves the clock past the next microsecond, so a store that names files by the microsecond (`examples/usname`) no longer meets its own name under exec. The clock moves only where a real disk would also take time ([virtual time](concepts.md#virtual-time)). `0` turns it off (the frozen-disk run every release before this one recorded). Recorded | refused |
| `MANGOSIM_OP_LAT` | duration >= 0 | `2us` | mean virtual time of one metadata disk call (open, stat, readdir, truncate, rename, unlink, mkdir), for the same reason as `MANGOSIM_WRITE_LAT`: the create that follows each name is one of these calls. `0` turns it off. Recorded | refused |
| `MANGOSIM_SPIN_YIELD` | duration from 0 to 1s | `0` (off) | after every 1024 host calls without a real block, the test blocks for this much virtual time, so a loop of non-blocking calls cannot freeze the clock. Recorded | refused |
| `MANGOSIM_WHOLE` | `1` | unset | runs the whole binary once per seed with the flags as given, instead of each test ([test selection](#test-selection)) | off |
| `MANGOSIM_CACHE` | a directory, `off` | `<user cache dir>/mangosim/wazero` | the compile cache, the same setting `sim.Run` reads: the guest's compiled code is kept there across processes, so a `go test -exec` process after the first skips the multi-second compile. Entries older than 7 days are removed, at most once a day. Not recorded | `off`: every process compiles in memory. A directory that cannot be opened, or whose entry for this binary fails to load, is reported once on stderr and that process compiles in memory |
| `MANGOSIM_CACHE_MAX` | a byte count of 1 or more | `2147483648` (2 GiB) | the size cap of the compile cache per wazero version: in the same once-a-day trim, after the 7-day age rule, the oldest entries (by mtime, then name) go until the rest fit; the newest entry always stays. Not recorded | `0`, a negative or a malformed value is an error (exit 2) |
| `MANGOSIM_DEMO_BUG` | any non-empty value | unset | passed to the test binary as it is: the switch the examples' tests read to test their planted bug (`examples/crashstore`). Recorded in the trace header's environment, so `mangosim replay` runs the same variant, and a `plan replay:` line repeats it | unset or empty: not passed |
| `MANGOSIM_KNOBS` | `off`, `draw`, or a comma list of `name=<int>` pins with an optional `draw,` in front | unset (`off`) | passed to the test binary as it is. A test's `knob.Int` and `knob.Choice` calls (package `go.escoza.com/mangosim/mangosim/knob`, experimental) give each tunable its default under `off`, a value drawn from the run's seed under `draw`, and its pinned value under a pin list, which leaves every other tunable at its default unless `draw,` comes first. Each drawn or pinned value is one `EV knob` line of the trace. Recorded in the trace header's environment, so `mangosim replay` draws the same values, and a `plan replay:` line repeats it | unset or empty: not passed; every tunable its default. A malformed value is refused (exit 2) before the guest runs, naming the bad value (or the pin and both values when a name is pinned twice) |
| `MANGOSIM_PAIRS_REQUIRE` | `1`, `0` | unset (`0`) | `1` fails the package (exit 1) when a test declares a pair (`mangosim.Want`) that no seed reached, and the summary names each such test in a `mangosim exec: pairs required: <test>: never overlapped: <pairs>` line; a seed's `internal` failure (exit 2) still wins. Not recorded: it changes the exit code only, and off it changes nothing | any other value is refused (exit 2) |
| `MANGOSIM_NATIVE` | integer from 1 to 10000 | unset (off) | runs each `stable-fail` test of a plain run this many times with plain Go, for at most 2 minutes per test and 5 per package. It prints `native: failed X of N runs`, `failed X of M runs (stopped at the time limit)` or `not run: <reason>`, as [terminal output](#terminal-output) describes. It never changes a verdict, the exit code or a trace | refused (exit 2) |

## Other variables read

| variable | what `mangosim exec` does with it |
|---|---|
| `GOROOT` | locates `<GOROOT>/lib/time/zoneinfo.zip`; unset, it runs `go env GOROOT` (30 s limit). With no GOROOT found, no time zone database is mounted |
| `ZONEINFO` | the time zone database to mount, when it names a readable file. A readable file that Go's time package cannot load every entry from (not a zip archive, bytes before or after it, an archive comment, compressed or zip64 entries) is refused (exit 2). A value that names no readable file falls back to `$GOROOT/lib/time/zoneinfo.zip`, with a warning. A relative path resolves against the package directory |
| `GOFLAGS` | read for the `-modfile` or `-overlay` that `mangosim env` set. A binary whose package is in another module than the one this shell's `mangosim env` was evaluated for is refused (exit 2; [troubleshooting](troubleshooting.md#go-test--exec-mangosim-exec-refuses-the-mangosim-env-of-this-shell-is-for-another-module)); a variable `mangosim env` exports beside its `-modfile` names that module. The same files decide the report's `compat overlay:` line, its `main module overlay:` line (the `-overlay`'s `source.json` records the overlay `mangosim env` applied to the module under test, with the sha256 of each file it checked: Go leaves no record of an overlay in a binary, so `mangosim exec` reads it from there, and a pinned file edited since the `eval` makes the environment stale) and whether the shell's environment is stale. A test binary run in a bare shell, without the `GOFLAGS` of an `eval`, reports no main-module overlay: it cannot know — and `mangosim exec` warns that the shell shows no mangosim env (no variable of an eval, no file of one in `GOFLAGS`) and names the step, `eval "$(mangosim env)"` in this shell, then re-run `go test` |

`mangosim exec` reads no other environment variable.

## Settings this command ignores

At the start of a run, `mangosim exec` prints one stderr line for every variable of its environment whose name starts with `MANGOSIM_` and that it does not use. A setting of another command (`MANGOSIM_YIELD`, `MANGOSIM_ALLOW_UDP`, `MANGOSIM_BUILD_VERBOSE`, `MANGOSIM_FASTPATH`, `MANGOSIM_STRICT_HOST`) reads `has no effect under mangosim exec`; `MANGOSIM_YIELD`'s line names what does work here, the `sched` standard-library set with `MANGOSIM_SCHED` ([schedule exploration](concepts.md#schedule-exploration)). Any other unused name reads `unknown setting`, with a `did you mean` naming the setting this command does use that stands strictly nearer to it than every other setting and within two edits of it, letter case aside; when nothing is that near, or when two settings stand equally near, the line names no setting ([troubleshooting](troubleshooting.md#a-mangosim_-setting-does-nothing-under-mangosim-exec) holds the worked example). At most five lines print, then one line with how many were left out, and the lines print once per `mangosim exec` process, never once per seed. The lines precede everything else the run writes and change no verdict, exit code, report field or trace.

What the lines never name: the variables `mangosim env` exports (`MANGOSIM_ENV_*`; a shell after an `eval` holds them and runs clean), the variable the supervisor sets for the worker it starts, the names `mangosim shrink` and `mangosim replay` set for their own `go test` children, and the viewer's internal placeholder. The lab probe's two names are not exempt — no command of the tool takes either from a user, and one of them is one edit off the seed range's name, which is the misspelling the `did you mean` rule exists for. The `-h` and `MANGOSIM_REPLAY` forms of the command print none of this: one prints only the help, and the other is `mangosim replay`, whose own settings are recorded in the trace.

## Output

### Terminal output

Warnings and refusals go to stderr, each line starting `mangosim exec:`. Everything else goes to stdout, in this order:

1. For each test that is not `stable-pass` (every test, with `-test.v`): the output of one of its seeds, the first seed of the class that decided its roll-up, without the binary's closing `PASS`/`FAIL`/`ok` line. `go test -json` reads this output.
2. `mangosim exec: <package>: <n> tests x seeds <a:b> (faults <profile>): <count> <roll-up>, ...`, with the roll-up counts in name order.
   Right after it, when the shell's `mangosim env` overlaid the module under test (see [overlays on the module under test](compatibility.md#overlays-on-the-module-under-test)): `mangosim exec: main module overlay: <module path> (matched <version>; disk unchanged): <action> <file>, ...`, one entry per file built differently (`add`, `replace` or `retag`, then the file's path in the module).
3. `mangosim exec: hint: ...`, when a failure looks like a binary built without the `exec` set, a certificate `notBefore` past the simulated clock (`MANGOSIM_CLOCK_EPOCH`), a resource-bound stop whose test reached no verdict of its own while a clock subscription it waits on stayed pending, its scheduler read the monotonic clock 1024 times without one block beyond the reads TestMain carried into the test, or the guest memory cap ended the run after a fresh 1024-read streak without one block (the reads since the last successful `memory.grow` that was not itself inside a clock-read run, of the incarnation whose refusal ended the run; for a cap ending the end-of-run streak is not used) while virtual time stayed within 10 ms of the test's start (a whole-binary run, `MANGOSIM_WHOLE=1`, has no per-test start, so the clock-read evidence never fires there, and a cap refusal some other ending followed is not this test's stall; Go's runtime reads the monotonic clock on every 8th goroutine switch, whether or not a timer is pending, and also parks briefly in `poll_oneoff` after a refused `memory.grow` before throwing out of memory; runnable goroutines stalled the virtual clock; the hint names a pending timer only when a clock wait was pending, and otherwise says the test kept reading the clock without blocking and makes the timer conditional; a single-goroutine loop of file writes, logging or `time.Now` calls that is only slow gets no hint (an allocation loop's GC workers can grow the streak, so it sometimes gets the clock-read text); a test that hands work between goroutines for longer than `MANGOSIM_TIMEOUT` can get the clock-read text, which then also says to raise `MANGOSIM_TIMEOUT`; `MANGOSIM_CLOCK_CHARGE`, `MANGOSIM_SPIN_YIELD`), or a `github.com/ncruces/go-sqlite3` built without file locking ([troubleshooting](troubleshooting.md#a-test-fails-with-sqlite3-disk-io-error)).
4. Under a fault profile: `mangosim exec: faults: <k> of <n> tests had no fault injected at any seed (their passes say nothing about faults)`. Then, with `MANGOSIM_FAULT_RATE` and `MANGOSIM_PLAN` unset: `mangosim exec: faults: each seed drew its own fault rate, runs per rate: <a> at 1, <b> at 0.3, <c> at 0.1 (MANGOSIM_FAULT_RATE sets one rate for all)`.
5. For each test that is not `stable-pass`, and for a `stable-pass` test that read an emulated table: `mangosim exec:   <roll-up> <test> failing seeds [<seeds>]: <reason>` (the first 10 seeds, then `... (<count>)`). Under the row of a test that read an emulated table ([resource limits and uname](#limits-of-exec-mode)), `mangosim exec:     note: emulated <tables> (fixed values; see <docs link>)`, for example `note: emulated rlimit, uname`; then `mangosim exec:     replay: <command>` when a trace was written, and under it `mangosim exec:     view:   mangosim view <trace>`, the same trace opened in the viewer. For a test with a `fault-fail` seed, three lines for the first such seed: `seed <n> fault plan <path> (<kinds>)` (the path quoted for a shell), `plan replay: <command>` and `shrink: mangosim shrink -exec <trace>` (the last under a fault profile, or under `none` when the [crash helper](#crash-and-recover) injected more than one crash-point). After the rows, for each run under `MANGOSIM_PLAN` that opened a [crash scope](#crash-and-recover) and never reached a `crash-point` of its plan, one line per event: `mangosim exec:   <test> seed <n>: plan event <id> (<kind> at disk op <op>) not reached: the plan no longer matches this test` (the event's scope counted fewer disk ops than when the plan was recorded, so it ended with no crash; the line prints for a test without a row too, since a run that passed only because its crash never happened is `stable-pass`). The line changes no verdict. A test tagged `fault-surfaced` whose other seeds passed has no row ([faults](#faults)); after the rows, one line for all of them: `mangosim exec:   fault-surfaced: <n> tests failed only on an injected error their own check reported (<kinds>); list: <report path>`, the report path quoted for a shell as the replay, fault plan and shrink lines quote theirs. After the rows, also one [faults-after-setup](#faults-after-setup) line per test that earned one, once per test and never per seed; the line changes no verdict, class or exit code.

   Under the `view:` line of a `stable-fail` test comes the command that runs it with plain Go: `mangosim exec:     native: cd <package dir> && env -u GOOS -u GOARCH -u GOFLAGS go test -count=300 -timeout 0 -run '^<test>$' .` It undoes what `mangosim env` set in your shell and keeps your own `GOFLAGS`. Only a plain run prints it: no fault profile, no plan, no `MANGOSIM_KNOBS` or `MANGOSIM_DEMO_BUG`, and no power loss from the [crash helper](#crash-and-recover). At most 3 are printed per package; the report has them all. With [`MANGOSIM_NATIVE=N`](#experimental-settings), the result of the native runs is printed above the command.
6. `mangosim exec: unsupported: <count>`, with up to 20 test names.
7. `mangosim exec: report <dir>/report.md`, the path quoted for a shell as the summary lines above quote theirs.
8. The verdict: `PASS` at exit 0, `FAIL` at exit 1 or 2, and at exit 3 `mangosim exec: <package>: NO VERDICT (exit 3): 0 failed, <counts>; see <docs link>`, naming per test the class to fix first and no excused class ([troubleshooting](troubleshooting.md#unsupported-call)).

A test's row gives the `replay:` and `view:` lines of its first failing seed only. Every other seed that did not pass and ran to a result keeps its own trace at `mangosim-out/exec/<package>/<test>/<seed>/trace.txt` (a wall timeout or a watchdog stop writes none; [where the report is](#where-the-report-is)), so to see another seed, replay or view that file, or run that seed alone with `MANGOSIM_SEEDS=<n>:<n>`. The `replay:` command is `mangosim replay <trace>`. The `view:` command is `mangosim view <trace>`, which opens the replay's trace in the viewer ([viewing a trace](guide/07-view.md)). The `plan replay:` command is a full `cd <package dir> && MANGOSIM_PLAN=... mangosim exec ...` line that sets every recorded setting the plan file does not carry (`MANGOSIM_TIMEOUT`, `MANGOSIM_VIRTUAL_LIMIT`, `MANGOSIM_WATCHDOG`, the clock, latency and spin-yield settings, and `MANGOSIM_WHOLE=1` for a whole-binary run), so it runs the recorded configuration in a shell with no `MANGOSIM_` variable set. It also sets `ZONEINFO=<path>` (the absolute path, shell-quoted) to the time zone database the run mounted, whenever the run mounted one, so the line reproduces in any shell whatever its `$ZONEINFO` or `$GOROOT`; the `mangosim shrink -exec` replay line does the same. A run that mounted no database names none.

Under `go test -exec`, the exit code does not reach the shell as it is: any non-zero code makes `go test` print `FAIL` for the package and exit 1. The exact code is in the `report.md` header line and `report.json`.

A package whose binary imports a client the simulator cannot run (the Docker client, testcontainers, dockertest) runs no test: `mangosim exec: <package>: unsupported(docker: imports ...); no test run`, then lines 6 and 8; exit 3, or 0 with `MANGOSIM_UNSUPPORTED_OK=1`.

### Where the report is

Under `MANGOSIM_OUT` (default `<module root>/mangosim-out/exec`), one directory per package import path:

| path under `<out>/<package import path>/` | holds |
|---|---|
| `report.md` | the header line (`seeds, faults, wall timeout, guest <first 12 hex of the binary's sha256>, net:, exit`), the `std overlay:`, `sched:` and `compat overlay:` lines, then `main module overlay: <module path> (matched <version>; disk unchanged): <action> <file>, ...` when the module under test was overlaid, any warning or hint, and one table row per listed test: roll-up, failing seeds, reason, replay command, view command; then, when a test has a [native command](#terminal-output), a `Native commands` list with one line per test, its result first when `MANGOSIM_NATIVE` ran it; then, when tests failed only on an injected error their own check reported, one line under the table naming them with their failing seeds: `fault-surfaced: <n> tests failed only on an injected error their own check reported (<kinds>): <test> [<seeds>], ...`; then, one [faults-after-setup](#faults-after-setup) line per test that earned one |
| `report.json` | the same, for scripts, with one record per (test, seed) ([fields](#reportjson)) |
| `.gitignore` | the single line `*`, so git leaves the directory alone. Written only when missing |
| `test-<12 hex>.wasm` | a copy of the test binary, named by its sha256; replays run it. A copy that differs from the binary (a truncated one) is replaced |
| `<test>/<seed>/trace.txt` | the trace of a (test, seed) that did not pass and ran to a result: a header (binary, host and Go versions, arguments, environment, disk snapshot hash, every recorded setting) and one line per event. Whole-binary runs use `_whole/<seed>/` |
| `<test>/<seed>/faults.json` | the fault plan of that run, under a fault profile or `MANGOSIM_PLAN`, or when the [crash helper](#crash-and-recover) injected a `crash-point` (under `none` too): every fault it injected, for `MANGOSIM_PLAN` |

A passing seed writes no trace, and no setting keeps one. A wall timeout or a watchdog stop writes no trace either; a virtual-limit timeout does.

Retention: each run of a package rewrites `report.md` and `report.json`. Nothing deletes trace directories: a `<test>/<seed>/` from an earlier run stays until a later run writes the same test and seed, and test binary copies accumulate, one per binary. `report.json` names the traces of its own run only.

### report.json

Top level: `package`, `dir`, `guest_sha256`, `mount_sha256` (the disk snapshot), `guest_dir` (`-trimpath` binaries), `zoneinfo_sha256`, `host`, `seeds`, `faults`, `timeout`, `unsupported` (why no test ran), `net`, `std_sets`, `sched`, `compat`, `compat_stale`, `hint`, `counts` (roll-up and count pairs), `tests`, `exit`. When the module under test was overlaid, `main_overlay`: `path` (the module path), `matched` (the version of the compat entry, or `any`) and `files` (one `<action> <file>` per file built differently, sorted by action then path); it is left out when none was.

`tests[]`: `name`, `rollup`, `reason`, `tag` (`fault-surfaced`), `failing_seeds` (the `fail` and `fault-fail` seeds), `replay`, `seeds`, `emulated` (the fixed tables any seed's guest read: `rlimit`, `uname`; sorted, each once; left out when none), `pairs` (the pairs any seed reached, as `<operation>@<activity>`; sorted, each once; left out when none), `pairs_missing` (the pairs some seed declared with `mangosim.Want` that no seed reached; sorted, each once; left out when none missing), `setup_note` (the one [faults-after-setup](#faults-after-setup) line the test earned; left out when none) and `native` (the exact native command of a `stable-fail` test of a plain run, the line the summary prints; left out when the test has none). A pair one seed declared and another reached counts as reached. The summary prints `mangosim exec:   pairs <test>: <n> seen, <m> of <k> declared` under the test's row, with `; never overlapped: <pairs>` when `m < k`; a test with no pair declared and none reached gets no line and no field, so a run without the markers reports as before. With `MANGOSIM_NATIVE`, the test also carries `native_failed` and `native_runs` (how many of the N native runs failed and how many finished; left out when none was made) and `native_note` (`stopped at the time limit`, or a `not run: ...` reason; left out when the N runs were made and finished).

`tests[].seeds[]`, one per seed: `test`, `seed`, `class`, `reason`, `skipped` (the test called `t.Skip`), `virtual_ns`, `wall_ns`, `trace_sha256` (the trace body's hash, for passing seeds too), `trace`, `replay`, `fault_plan`, `faults_injected`, `fault_rate` (the run's fault rate when it is not 1), `net`, `fault_kinds`, `baseline` (the class of the faults-off re-run), `tag`, `plan_replay`, `knobs` (the tunable values this seed's `knob` calls resolved, by name), `pairs` (the pairs this seed reached, as `<operation>@<activity>`), `emulated` (the fixed tables this seed's guest read), `setup` (the run made a `crashtest.Setup` call), `setup_end` (its faults were held off at its end: a hold was open, or the verdict dropped one) and `setup_break` (a setup's function left by panic or `Goexit`). Empty fields are left out.

`knobs` holds the values the seed's `knob` calls drew or pinned (the trace's `EV knob` lines), for a passing seed too, and is left out when the run resolved none. The summary prints them in one `mangosim exec:     knobs: a=<n>, b=<n>` line under the failing seed's `replay:` and `view:` lines. A fault plan written under `MANGOSIM_KNOBS` pins those values in its args (`MANGOSIM_KNOBS=a=<n>,b=<n>`, or `MANGOSIM_KNOBS=off` when the run resolved none), so a plan re-run does not depend on where the knob draw sits in the guest's random stream: a `plan replay:` line then names the plan and does not repeat `MANGOSIM_KNOBS`, and `MANGOSIM_KNOBS` in the environment must repeat the plan's pins byte for byte or the run is refused (`MANGOSIM_KNOBS=<value> differs from the plan <file> (<pins>); drop it`). A plan written before the pins carries no argument and keeps the recorded environment's value, so its re-run is the recorded one. A run whose resolved names the argument cannot carry (empty, or holding a comma, an equals sign or whitespace) also carries no argument: its `plan replay:` line repeats the recorded environment's value, and the re-run draws as the recorded run did.

### report -by-class

`mangosim report -by-class <report.json, or the exec out directory holding it>` prints a recorded run's failures by class and reason and writes nothing: a summary of `report.json` for a script to read or an agent to skim after a seed sweep. The argument is the report file itself, or the directory that holds it (the per-package directory under `MANGOSIM_OUT`; the `MANGOSIM_OUT` root holds none and is refused). It takes no `-o`, `-repo`, `-commit` or `-analysis`, exits 0 when the report was read and printed, and 2 otherwise: no such file, a directory without `report.json`, or a file that is not a mangosim exec report (not JSON, or an object without a package).

The summary is one head line, then one block per seed class of every test that is not `stable-pass` (a `stable-pass` test is named in no block), the class with the most seeds first, ties by test and then class name:

```text
mangosim report: go.escoza.com/mangosim/cmd/mangosim/testdata/exec/classify: 6 of 7 tests not stable-pass, exit 1
mangosim report:   timeout TestBusy: 12 of 12 seeds: wall timeout 3s (MANGOSIM_TIMEOUT): the guest did not finish
mangosim report:     seeds: 1 2 3 4 5 6 7 8 9 10 ... (12)
mangosim report:     replay: none (the class's runs wrote no trace)
mangosim report:   fail TestExec: 12 of 12 seeds
mangosim report:     seeds: 1 2 3 4 5 6 7 8 9 10 ... (12)
mangosim report:     replay: mangosim replay $OUT/TestExec/1/trace.txt
```

A run that ran no test names why instead of a count: `mangosim report: <package>: no test ran: <reason>, exit <e>`. A block's reason is its lowest seed's, and a class whose runs wrote no trace (a wall timeout, a watchdog stop) prints `replay: none (the class's runs wrote no trace)`. The report holds no output lines (a record keeps none), so a block cannot show its seed's failing line; the replay command and `mangosim view` show it.

## Classes

Each (test, seed) gets one class:

| class | when |
|---|---|
| `pass` | the test printed `--- PASS` and the binary exited 0 |
| `fail` | the test printed `--- FAIL`; or the binary exited non-zero any other way (a panic, also after `--- PASS`, `log.Fatal`, a crash that traps the guest); or it printed failure output before the host ended it on an unsupported call or at the memory cap. A failing run that injected faults is `fail` when its faults-off re-run fails or ends in any class but `pass` |
| `fault-fail` | it failed, or hung (a virtual-time timeout), under faults and passed at the same seed with faults off ([faults](#faults)) |
| `timeout` | the run hit `MANGOSIM_TIMEOUT` (wall), `MANGOSIM_VIRTUAL_LIMIT` (virtual) with the test still running, or `-test.timeout` fired (virtual) |
| `watchdog` | `MANGOSIM_WATCHDOG` stopped the run |
| `inconclusive` | no verdict: the test called `t.Skip`; the binary exited 0 without a verdict for the test; the guest neither exited nor reached the virtual limit; or it ran out of its 4 GiB wasm32 memory (reason `memory cap: ...`) before any failure output |
| `unsupported` | the host ended the guest on a call it does not implement (such as `os.Symlink`), or on an attempt to run a program that is not a wasm module (`unsupported(exec: <path>)`), or a dial outside the simulation (`net: dial 8.8.8.8:53`; the node owns only `127/8` and `10.0.0.1`) in a binary with the `net` set, before any failure output |
| `internal` | the simulator itself failed (a panic in a host call, a module that would not start). It says nothing about the test |

On the memory cap: for a test binary built with Go 1.27 or later, with or without `go test -json`, only `t.Error` and `t.Fatal` lines count as failure output, and a subtest's `--- FAIL` counts even when it printed no message. A binary built with Go 1.25 or 1.26 marks no `t.Error` line, so there any test log line before the cap counts as failure output, and the seed is `fail`; so does the replay of a trace recorded by mangosim 0.1.x, which ran the guest with `-test.v=true`. The same holds when a line has an escape byte right before one of testing's `-json` marks: a test that prints a bare ESC, or logs a ^O or ^V byte, may hide a mark.

### Roll-up per test

The seeds of one test roll up into one word, the first row that applies:

| roll-up | when |
|---|---|
| `internal` | any seed is `internal` |
| `fault-fail` | seeds are `fault-fail` and others `fail` |
| `flaky` | seeds are `fail` and others `pass` |
| `stable-fail` | seeds are `fail`, none `pass` or `fault-fail` ([a test passes natively but `stable-fail`s](troubleshooting.md#a-test-passes-natively-but-stable-fails-under-mangosim-exec)) |
| `fault-fail` | seeds are `fault-fail`, none `fail` |
| `timeout` | any seed is `timeout` |
| `watchdog` | any seed is `watchdog` |
| `inconclusive` | any seed is `inconclusive`, or no seed has a known class |
| `unsupported` | any seed is `unsupported` |
| `stable-pass` | every seed is `pass` |

A single-seed run is never `flaky`.

## Exit codes

| code | when |
|---|---|
| 0 | every test is `stable-pass`, after the excuses below; or `-h` |
| 1 | any test is `stable-fail`, `fault-fail`, `timeout` or `watchdog`, or `flaky` without `MANGOSIM_FLAKY_OK=1`; or any seed is `fault-fail`, `timeout` or `watchdog`; a `fault-fail` test or seed of a test tagged `fault-surfaced` counts here unless `MANGOSIM_FAULT_SURFACED_OK=1` excuses it |
| 2 | any seed is `internal`; a setting or test flag was refused; the binary is not a wasm module or cannot be read; the shell's `mangosim env` is for another module; the package directory is over 256 MiB; the listing run failed; a trace or report could not be written; no arguments |
| 3 | none of the above, and a seed is `inconclusive` without `MANGOSIM_INCONCLUSIVE_OK=1` or `unsupported` without `MANGOSIM_UNSUPPORTED_OK=1` |

Exit 3 is not a pass. Classes are counted per seed, not only per roll-up: each `MANGOSIM_*_OK` excuses seeds of its own class only. A test with an `unsupported` and an `inconclusive` seed needs both excuses to exit 0. `MANGOSIM_FLAKY_OK` never excuses a `fault-fail`, `timeout`, `watchdog`, `inconclusive` or `unsupported` seed, and no excuse covers `internal`. `MANGOSIM_FAULT_SURFACED_OK` excuses only the `fault-fail` seeds of a test tagged `fault-surfaced` and that test's roll-up: the tag is set only when no seed of the test is a `fail` or an untagged `fault-fail`, so the excuse never reaches those, and the test's `timeout`, `watchdog`, `inconclusive` or `unsupported` seeds are judged as before, by their own classes and excuses. An excuse also hides the class from the terminal verdict; the report keeps it.

With `-test.list` given by the caller, the code is the binary's. With `MANGOSIM_REPLAY`, the codes are [replay's](#replay).

## Replay

`mangosim replay <trace>`, or `MANGOSIM_REPLAY=<trace>`, re-runs one recorded (test, seed) from its trace header: the recorded binary copy, arguments, environment, disk snapshot, fault plan and every recorded setting, whatever the current shell says. It compares the new trace with the recorded one.

```sh
mangosim replay mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt
```

```text
mangosim replay: exec:TestFetch seed 91: identical trace 337e211766bd2d20fcf17e43a2fefa08b2ccf690791b555063c9eb3fea34e8af; class fail
```

| code | when |
|---|---|
| 0 | the seed now passes |
| 1 | identical trace, and the failure reproduced |
| 2 | refused (the binary or the package directory differs from the recording), or an identical trace reproduced an `internal` error |
| 3 | the trace differs; there was none to compare (the replay hit the wall timeout); or an identical trace reproduced an `unsupported` or `inconclusive` run |

For a `-trimpath` binary, replay looks for the package in the module around the working directory, not at the recorded host path, so a trace replays from another checkout. A trace recorded by a different release or Go toolchain is refused (exit 2); when the host identity cannot be checked (for example, two unstamped builds with `exe:...` digests or `unknown`), replay warns once on stderr and goes ahead, ending its verdict line with a note that the recording mangosim could not be identified (`-strict-host` refuses instead). `MANGOSIM_SEEDS=N:N` re-runs one seed from scratch instead. `mangosim view <trace>` renders a trace as HTML ([quickstart](quickstart.md#5-view-the-trace)).

## Guarantees

- **Same inputs, same trace.** The same test binary, test, seed and recorded settings, on the same disk snapshot and time zone database, give a byte-identical trace and the same class, in any process.
- **Parallelism, by construction.** `MANGOSIM_J` sets how many guests run at once; each runs in its own simulator, so `MANGOSIM_J` is not an input to a trace. No test yet compares runs at two `MANGOSIM_J` values.
- **Across checkouts and machines.** A `-trimpath` binary (what `mangosim env` builds) gives the same trace hash for the same test and seed from any checkout path or machine with the same toolchain and host version.
- **Replay.** A recorded trace replays to an identical trace, from the checkout it was recorded in or another one holding the same package files, or the replay says it differs or refuses. A replay never reads the current shell's settings.
- **Plan replay.** A `plan replay:` line reproduces the recorded fault-fail run identically.
- **Exit code.** Only `stable-pass` (or an explicitly excused class) exits 0; a class the runner does not know counts as `inconclusive`.
- **Refusals come first.** A refused setting or flag stops the run before any test runs and before anything is written under `MANGOSIM_OUT`.
- **Rate 1 leaves traces alone.** With `MANGOSIM_FAULT_RATE=1` (and `MANGOSIM_FAULTS_MIN` unset), a run gives each (test, seed) the same trace as the same seed under plain `mangosim exec` of the releases before the draw: rate 1 scales no probability and forces no fault; set explicitly, it is recorded in the plan's arguments and the trace header, and the trace body is the same. With `MANGOSIM_FAULT_RATE` unset under a fault profile, each seed draws its own rate from 1, 0.3 and 0.1 (one third each, a pure function of the seed); a seed that drew 1 still gives the trace of that list, byte for byte, and one that drew another rate gives the trace of an explicit `MANGOSIM_FAULT_RATE` run at that value — the draw consumes nothing from the run's seeded streams. Unset `MANGOSIM_FAULTS_MIN` still forces no fault. `TestExecFaultsRate1Unchanged` guards the first two sentences with the fault fixtures' trace hashes at rate 1, `TestExecFaultRateDrawTable` and `TestExecFaultRateDrawShares` pin the draw, and the rate-1 pins are in `cmd/mangosim/testdata/exec/faults-profiles.golden.json`.

## Not guaranteed

- **Wall-clock classes.** `timeout` from `MANGOSIM_TIMEOUT` and `watchdog` depend on the machine's speed and load; the same seed can pass on a fast machine and time out on a loaded one.
- **Where an overdue run stops.** A run past `MANGOSIM_TIMEOUT` stops at its next host call, or at the worker's kill a grace later when it makes none, not at the next loop header: a run that goes quiet just before the limit and finishes inside the grace is a pass.
- **A binary without `-trimpath`.** Its traces hold the checkout's path and GOROOT, so they differ between checkouts.
- **Other toolchains or mangosim versions.** A different Go toolchain or host build gives a different binary or trace; replay refuses a different binary.
- **Fault rates.** Profile names are stable; their rates, and with them the traces of faulted runs, can change between releases.
- **A setting given explicitly at its default.** Only the unset case above is tested; a run with an experimental setting written out at its default value is not promised to give the same trace as a run without it.
- **Natively passing means passing here.** The guest's disk, environment and timing differ from the machine's ([limits of exec mode](#limits-of-exec-mode)).
- **Completeness of a seed range.** A passing range says those seeds pass, not that the test is free of schedule-dependent failures.

## Limits of exec mode

The limits of the platform (one thread, no cgo, busy loops, wasip1 library gaps) are in [concepts](concepts.md#limits-of-the-platform). On top of those, a test under `mangosim exec` runs on the simulator's own disk and in its own environment, so a test that passes natively can come out `stable-fail` or `unsupported` because of its surroundings:

- **Files.** The test sees a snapshot of its module root (plus `/tmp`, `/etc/hosts` and the time zone file), not the repository or the machine: a file beside its package - the module root's `testdata/`, a sibling package's - is there, opened by a path relative to the package (`os.ReadFile("../testdata/case.json")`). A read of anything above the module root, or of `$GOROOT/src/...`, fails with `no such file or directory`; when the module was over 256 MiB and the run fell back to the package directory alone, a read outside the package fails the same way, with a warning on stderr naming the fallback. A test that finds fixtures with `runtime.Caller(0)` fails in a `-trimpath` binary, whose file names are module-relative. There is no `/proc` and no `/dev` beyond `/dev/null` and the two descriptor directories `/dev/fd` and `/proc/self/fd`, so a read of one of the other names fails with `no such file or directory`. The two descriptor directories list the test's own open descriptors - `0`, `1` and `2` first, then the rest in fd order, the listing's own fd included, a descriptor closed since the directory was opened gone from it, each entry a link as on Linux - and an open of `/dev/fd/N` reopens descriptor N's file at offset 0, as Linux's `/proc/self/fd` does (a pipe reopens with the NEW open's access mode: an `O_RDONLY` open of a write end reads it, an `O_WRONLY` open of a read end writes it; the null device reopens in any mode; the main process's 0, 1 and 2 reopen as the stdio they are; a directory fd reopens read-only, a write ask is `EISDIR`; a socket has no reopen, `ENOTSUP`). A `Stat` of any other `/proc` or `/dev` name fails with `no such file or directory`. Descriptor numbers are handed out in order and never reused, so a check on a number, not a count, fails. `os.Symlink`, `os.Readlink` and `os.Lstat` work on the simulated disk: an open and a `Stat` follow a link, `Lstat` and `Readlink` act on the link itself, a link that names itself is `ELOOP`, a symlinked path component is walked through, and a write through a link lands in its target. `os.Chtimes` stores the times it is given and a `Stat` reads them back until a write moves mtime; `unix.Utimes` and `unix.Lutimes` (the x/sys overlay) are still a host stub the run ends on (`unsupported xsys: lutimes`).
- **File modes.** The snapshot has no permission bits: `os.Stat` of a package file reports `-rw-------`, so a check for execute bits fails on every seed.
- **Processes.** `os/exec` runs only a wasm child of the same node, such as the test's own binary as a helper process. A program on the simulated disk that is not a wasm module is `unsupported(exec: <path>)`; a name not on the disk (`go`, `bash`) fails with `executable file not found in $PATH` ([troubleshooting](troubleshooting.md#exec)). A binary built without the `exec` set fails inside `os/exec` and the seed is `fail`.
- **Test flags.** Each top-level test runs on its own, so `-bench` with a non-empty pattern and a `-run` whose top-level `|` alternatives contain a `/` are refused; `MANGOSIM_WHOLE=1` runs them as given.
- **Environment.** The guest gets only `PWD`, `TMPDIR`, `HOME` and, for a `-trimpath` binary with a time zone database mounted, `ZONEINFO`. `HOME` is `/tmp`, so a cache or config directory under it starts empty on every seed. In a binary built with the standard-library `exec` set, `os.Executable` answers `/mangosim/self.wasm`, the path mangosim runs the binary by; in one built without it, `os.Executable` is not implemented on wasip1, so a test that skips when it fails is `inconclusive`.
- **Time.** `time.Sleep` returns on its deadline, where natively it overshoots a little, so a strict check that the sleep overshot fails with the step off (`MANGOSIM_CLOCK_STEP=0`) and passes at the default — the read after the wake is a step (1ns) past the deadline, measured on [examples/boundary](../examples/boundary) ([troubleshooting](troubleshooting.md#a-test-passes-natively-but-stable-fails-under-mangosim-exec) has the two runs). Disk calls take virtual time (a write waits 8us and a metadata call 2us by default, `MANGOSIM_WRITE_LAT` and `MANGOSIM_OP_LAT`), so a workload that names or writes very many files spends virtual time where the machine spends real microseconds: a deadline the real disk meets can fail here, and `-test.timeout` counts the waits. Those waits also move the clock, so the step off alone freezes only what no disk call separates: the two-readings and two-spans forms of [examples/boundary](../examples/boundary) fail with only `MANGOSIM_CLOCK_STEP=0`, while its strict mtime-after-rewrite check passes — its rewrite is a write, and the write's default 8us moves the clock across it — and needs the disk frozen too (`MANGOSIM_WRITE_LAT=0 MANGOSIM_OP_LAT=0`). Virtual time is frozen while a node runs, so a test that starts very many goroutines that each `time.Sleep` keeps every one alive, which can grow the heap until the Go runtime crashes ([troubleshooting](troubleshooting.md#a-test-with-many-sleeping-goroutines-dies-with-invalid-runtime-symbol-table)).
- **Memory.** Each guest's linear memory is at most 4 GiB (wasm32), one 64 KiB wasm page less on the default build: its engine reads a memory of exactly 4 GiB as empty, so the host refuses the grow that would reach it and the guest runs out of memory one page early. `mangosim exec` sets no memory cap of its own; `MANGOSIM_J` guests share the machine's memory.
- **Resource limits and uname.** `unix.Getrlimit`, `unix.Setrlimit` and `unix.Uname` (what `golang.org/x/sys/unix` compiles to through the compat overlay) do not reach the machine: the host answers them from fixed tables with what a Go program sees on a stock Linux machine (`RLIMIT_NOFILE` 1<<20 soft and hard, an 8 MiB stack, the rest as in `host/MMAP.md`; `Linux`, release `6.8.0-mangosim`, machine `x86_64`), and enforces no limit: an open past a set `RLIMIT_NOFILE` succeeds. The summary notes each test that read one (`note: emulated rlimit` or `uname`), and `report.json` lists the tables per test and per seed (`emulated`). A `Setrlimit` the host answers from those limits counts (accepted, or `EPERM` for raising `Max`); one it rejects on the call's own words (a resource outside the table, a `Cur` above `Max`) reads none.
