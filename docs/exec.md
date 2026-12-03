# mangosim exec reference

`mangosim exec` runs a package's ordinary `*_test.go` tests, unchanged, under the simulator: every top-level test, once per seed, each run in its own guest. This page lists everything it reads, does, writes and promises. The walk-through is [guide chapter 2](guide/02-run-existing-tests.md); the other commands are in [cli.md](cli.md).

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

`-timeout 0` turns off `go test`'s own limit on the whole package run (10 minutes by default): `mangosim exec` runs every test once per seed inside that one limit, and `go test` kills it one minute after the limit with a goroutine dump and no summary or report ([troubleshooting](troubleshooting.md#go-test-kills-the-run-ran-too-long)). `MANGOSIM_TIMEOUT` bounds each run instead. `-count=1` stops `go test` from reusing a cached result when only a `MANGOSIM_` variable changed.

## Example

The outputs below were recorded at the repository root on Linux (amd64) with Go 1.27.3, the checkout's path shown as `/home/you/mangosim`. Timings and paths differ between machines; seeds and trace hashes do not.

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
- Time is virtual: the clock does not move while the guest computes (unless `MANGOSIM_CLOCK_CHARGE` is set) and jumps to the next deadline when it blocks, so `time.Sleep` and timers fire exactly on their deadline and take no wall time. The real-time clock starts at 2026-01-01T00:00:00Z (`MANGOSIM_CLOCK_PHASE` moves it). `-test.timeout` counts virtual time.
- Randomness: the guest's random source (`random_get`) is seeded from the run's seed.
- Scheduling: a binary built with the `sched` standard-library set runs goroutines in a seeded random order (`MANGOSIM_SCHED` picks another); any other binary runs them in Go's own order. The report's `sched:` line names which.
- Each run is bounded by `MANGOSIM_TIMEOUT` of wall time and `MANGOSIM_VIRTUAL_LIMIT` of virtual time, and by `MANGOSIM_WATCHDOG` when that is set.
- A run's output, exit code and the host's own records decide its [class](#classes).

### The guest's disk and environment

- **Disk.** A snapshot of the package directory, taken once at start, mounted at the directory's real path (with any `.` and `..` components cleaned: a directory reached through `..`, as a temporary directory under a `TMPDIR` that has one is, is mounted, and is the guest's `PWD`, at the clean path), or at `/mangosim/pkg` for a `-trimpath` binary. Symlinks inside it are copied as what they point to. A symlink is left out, with a warning on stderr, if it leads outside the directory or into its `.git`, `mangosim-out` or `.mangosim`, if it is broken or loops, if its target is not a regular file or a directory, if `Stat` on the target fails, or if the directory holding the symlink cannot be resolved. `.git`, `mangosim-out` and `.mangosim` directories are not copied. A package directory over 256 MiB is refused (exit 2).
- Beside the snapshot: an empty `/tmp`, `/etc/hosts` (`localhost` for 127.0.0.1 and ::1), and the time zone database (see `ZONEINFO` under [other variables read](#other-variables-read)), mounted at `<GOROOT>/lib/time/zoneinfo.zip`, or at `/mangosim/zoneinfo.zip` for a `-trimpath` binary.
- **Environment.** Exactly `PWD` (the package directory as the guest sees it) and `TMPDIR=/tmp`, plus `ZONEINFO` for a `-trimpath` binary with a time zone database mounted. The caller's shell environment does not reach the guest.
- **Processes.** In a binary built with the standard-library `exec` set, `os/exec` starts a child guest of the same node (same disk and address, own pipes, exit code, `Wait` and `Kill`). The test binary is `argv[0]` (`/mangosim/self.wasm`), so `exec.Command(os.Args[0], "-test.run=TestHelperProcess")` works.
- **Network.** In a binary built with the standard-library `net` set, Go's TCP goes through the simulated network (the report's `net:` line says `simnet`); otherwise Go's in-guest fake network is used and network faults do not reach it (`in-guest fake, no faults`).
- A binary built without `-trimpath` gets a warning on stderr: its traces hold the checkout's path and differ between checkouts.

### Faults

`MANGOSIM_FAULTS` names a profile. Faults are drawn per operation from the run's seed, and only inside a test's window: from the testing package's `=== RUN ` line to its unindented `--- PASS/FAIL/SKIP` line, so not during process start or `TestMain` teardown. The window is read from the guest's stdout, so a guest that prints such a line itself moves it.

| profile | stable | what it injects |
|---|---|---|
| `none` | yes | nothing (the default) |
| `disk` | yes | per disk operation: EIO on 1% of reads of data not in the page cache, ENOSPC on 0.5% of the writes and fallocates that need a new block, the mkdirs, creates and renames (a growing truncate never takes it; a failed write lands a seeded prefix), 2 ms mean fsync latency. Never on the package files, which are cached. No power loss or torn writes |
| `net` | yes | per TCP segment on simulated sockets: 1-10 ms latency, 5% delayed 80 ms more, 5% dropped and held until the 200 ms retransmit, 0.5% reset, 0.2% lost (reset after the retransmit timeout) |
| `all` | yes | `disk` and `net` |
| `default` | experimental | the same as `all` |
| `disk-linux` | experimental | `disk`, with Linux failed-fsync behaviour: a failed fsync drops the data it was writing, a retry returns OK, and each open file sees the error once |
| `all-linux` | experimental | `disk-linux` and `net` |

The profile names are stable; the rates are not. `mangosim exec -h` prints the current rates.

A failing (test, seed) that injected at least one fault, or ran under `MANGOSIM_PLAN`, is run again at the same seed with faults off. It is `fault-fail` when that re-run passes, and a plain `fail` otherwise. A `fault-fail` whose last `t.Error` or `t.Fatal` line names an injected error (I/O error, no space left on device, connection reset), and that did not panic, is tagged `fault-surfaced`: the test's own check reported the injected error. Untagged, it failed some other way. `mangosim shrink -exec <trace>` minimises a `fault-fail` plan.

## The settings you will use

These are stable: a later 0.x release keeps their names and value forms ([compatibility](compatibility.md#stable-commands-and-settings-in-0x)). Durations are Go durations (`500ms`, `2m`). A refused value stops the run before any test runs or anything is written, with one `mangosim exec: <VAR>=...` line on stderr and exit 2.

| variable | values | default | what it does | other values |
|---|---|---|---|---|
| `MANGOSIM_SEEDS` | `a:b`, two decimal integers, `a <= b`, at most 2^31 seeds | `1:5` | the seed range per test, inclusive | refused |
| `MANGOSIM_FAULTS` | `none`, `disk`, `net`, `all`; `default`, `disk-linux`, `all-linux` are experimental | `none` | the fault profile ([faults](#faults)). Network faults need a binary that uses the simulated network | a value that is not a profile name is read as a plan file, as `MANGOSIM_PLAN`; an unreadable one is refused |
| `MANGOSIM_PLAN` | path of a `faults.json` that `mangosim exec` or `mangosim shrink -exec` wrote | unset | re-runs that exact fault plan: its profile, its faults and no others, and its seed unless `MANGOSIM_SEEDS` is set. `MANGOSIM_FAULTS`, `MANGOSIM_FAULT_RATE`, `MANGOSIM_FAULTS_MIN`, `MANGOSIM_NETCLOSE` and `MANGOSIM_SCHED` may only repeat what the plan recorded | unreadable, invalid or contradicted: refused |
| `MANGOSIM_TIMEOUT` | positive duration | `60s` | wall-clock limit per (test, seed). A test runs slower than natively, so a test that takes about 1 s natively can reach 60 s here. A `timeout` from it means "too slow for this limit", not a hang | refused |
| `MANGOSIM_OUT` | absolute directory | `<module root>/mangosim-out/exec` | the report root: each package writes `<DIR>/<package import path>/` | a relative path, or one inside the package directory (except under a `mangosim-out` there), is refused |
| `MANGOSIM_J` | positive integer | `1` | how many guests run at once. Each holds its own simulated guest in memory, so a large value on a small machine can end in `signal: killed` (the kernel's out-of-memory killer) | refused |
| `MANGOSIM_FLAKY_OK` | `1` | unset | `flaky` tests do not fail the package ([exit codes](#exit-codes)) | off |
| `MANGOSIM_INCONCLUSIVE_OK` | `1` | unset | `inconclusive` seeds do not fail the package | off |
| `MANGOSIM_UNSUPPORTED_OK` | `1` | unset | `unsupported` seeds do not fail the package | off |
| `MANGOSIM_REPLAY` | path of a `trace.txt` | unset | replays that one recorded (test, seed) instead of running tests, as `mangosim replay <trace>`; the arguments are ignored and the exit codes are [replay's](#replay) | |

"off" means the value is read as unset, not refused.

## Experimental settings

These may change or be removed in any 0.x release. `mangosim exec -h` lists them under `experimental options`. "Recorded" means the value is written into each trace header (and fault plan), and a replay uses it whatever the environment says.

| variable | values | default | what it does | other values |
|---|---|---|---|---|
| `MANGOSIM_SCHED` | `random`, `fifo`, `pct:D` with 0 <= D <= 16 | `random` | goroutine order of a binary built with the `sched` set: a seeded uniform pick at each dequeue (`random`), Go's own order (`fifo`), or seeded per-goroutine priorities with D change points (`pct:D`). Recorded when not `random` | refused; any value, `random` included, is refused for a binary built without the `sched` set |
| `MANGOSIM_FAULT_RATE` | number >= 0 | `1` | multiplies every probability of the profile (each clamped to 1); latencies stay. Recorded | refused; refused with `MANGOSIM_FAULTS=none` |
| `MANGOSIM_FAULTS_MIN` | `1`, `0` | unset (`0`) | at least one fault in every test that does a faultable disk operation or TCP segment in its window: the first eligible one is faulted when nothing was injected by then. It spends no random draw, so the rest of the run is the unforced run's. Recorded | refused; `1` is refused with `MANGOSIM_FAULTS=none` |
| `MANGOSIM_NETCLOSE` | `posix`, `linux` | `posix` | `linux` closes simulated sockets as Linux does: an exiting process sends FIN, or RST where it left received data unread; `close()` with unread data sends RST. Not a fault: needs no profile. Recorded | refused |
| `MANGOSIM_WATCHDOG` | duration >= 0 | `0` (off) | stops a run, class `watchdog`, when one scheduler step has held its thread's CPU for this much wall time without yielding. A correct test that computes longer than this without yielding is stopped too. A guest that blocks, or a starved machine, never trips it. Recorded | refused |
| `MANGOSIM_VIRTUAL_LIMIT` | positive duration | `1h` | virtual-time limit per run. Recorded | refused |
| `MANGOSIM_CLOCK_CHARGE` | duration >= 0 | `0` (off) | each clock read advances the node's clock by a seeded amount with this mean, so a guest that spins on `time.Now()` reaches its deadline ([virtual time](concepts.md#virtual-time)). Recorded | refused |
| `MANGOSIM_CLOCK_PHASE` | `none`, `seed` | `none` | `none` starts the real-time clock at 2026-01-01T00:00:00Z in every run; `seed` adds a per-seed offset in [0, 180 days). The monotonic clock is unchanged. Recorded | refused |
| `MANGOSIM_READ_LAT` | duration >= 0 | `0` (off) | mean virtual time of one disk read. Recorded | refused |
| `MANGOSIM_WRITE_LAT` | duration >= 0 | `0` (off) | mean virtual time of one disk write. Recorded | refused |
| `MANGOSIM_OP_LAT` | duration >= 0 | `0` (off) | mean virtual time of one metadata disk call (open, stat, readdir, truncate, rename, unlink, mkdir). Recorded | refused |
| `MANGOSIM_SPIN_YIELD` | duration from 0 to 1s | `0` (off) | after every 1024 host calls without a real block, the test blocks for this much virtual time, so a loop of non-blocking calls cannot freeze the clock. Recorded | refused |
| `MANGOSIM_WHOLE` | `1` | unset | runs the whole binary once per seed with the flags as given, instead of each test ([test selection](#test-selection)) | off |
| `MANGOSIM_CACHE` | a directory, `off` | `<user cache dir>/mangosim/wazero` | the compile cache, the same setting `sim.Run` reads: the guest's compiled code is kept there across processes, so a `go test -exec` process after the first skips the multi-second compile. Entries older than 7 days are removed, at most once a day. Not recorded | `off`: every process compiles in memory. A directory that cannot be opened, or whose entry for this binary fails to load, is reported once on stderr and that process compiles in memory |
| `MANGOSIM_CACHE_MAX` | a byte count of 1 or more | `2147483648` (2 GiB) | the size cap of the compile cache per wazero version: in the same once-a-day trim, after the 7-day age rule, the oldest entries (by mtime, then name) go until the rest fit; the newest entry always stays. Not recorded | `0`, a negative or a malformed value is an error (exit 2) |

## Other variables read

| variable | what `mangosim exec` does with it |
|---|---|
| `GOROOT` | locates `<GOROOT>/lib/time/zoneinfo.zip`; unset, it runs `go env GOROOT` (30 s limit). With no GOROOT found, no time zone database is mounted |
| `ZONEINFO` | the time zone database to mount, when it names a readable file. A readable file that Go's time package cannot load every entry from (not a zip archive, bytes before or after it, an archive comment, compressed or zip64 entries) is refused (exit 2). A value that names no readable file falls back to `$GOROOT/lib/time/zoneinfo.zip`, with a warning. A relative path resolves against the package directory |
| `GOFLAGS` | read for the `-modfile` or `-overlay` that `mangosim env` set. A binary whose package is in another module than the one this shell's `mangosim env` was evaluated for is refused (exit 2; [troubleshooting](troubleshooting.md#go-test--exec-mangosim-exec-refuses-the-mangosim-env-of-this-shell-is-for-another-module)); a variable `mangosim env` exports beside its `-modfile` names that module. The same files decide the report's `compat overlay:` line and whether the shell's environment is stale |

`mangosim exec` reads no other environment variable.

## Output

### Terminal output

Warnings and refusals go to stderr, each line starting `mangosim exec:`. Everything else goes to stdout, in this order:

1. For each test that is not `stable-pass` (every test, with `-test.v`): the output of one of its seeds, the first seed of the class that decided its roll-up, without the binary's closing `PASS`/`FAIL`/`ok` line. `go test -json` reads this output.
2. `mangosim exec: <package>: <n> tests x seeds <a:b> (faults <profile>): <count> <roll-up>, ...`, with the roll-up counts in name order.
3. `mangosim exec: hint: ...`, when a failure looks like a binary built without the `exec` set.
4. Under a fault profile: `mangosim exec: faults: <k> of <n> tests had no fault injected at any seed (their passes say nothing about faults)`.
5. For each test that is not `stable-pass`, and for a `stable-pass` test that read an emulated table: `mangosim exec:   <roll-up> <test> failing seeds [<seeds>]: <reason>` (the first 10 seeds, then `... (<count>)`). Under the row of a test that read an emulated table ([resource limits and uname](#limits-of-exec-mode)), `mangosim exec:     note: emulated <tables> (fixed values; see <docs link>)`, for example `note: emulated rlimit, uname`; then `mangosim exec:     replay: <command>` when a trace was written. For a test with a `fault-fail` seed, three lines for the first such seed: `seed <n> fault plan <path> (<kinds>)`, `plan replay: <command>` and `shrink: mangosim shrink -exec <trace>`.
6. `mangosim exec: unsupported: <count>`, with up to 20 test names.
7. `mangosim exec: report <dir>/report.md`.
8. The verdict: `PASS` at exit 0, `FAIL` at exit 1 or 2, and at exit 3 `mangosim exec: <package>: NO VERDICT (exit 3): 0 failed, <counts>; see <docs link>`, naming per test the class to fix first and no excused class ([troubleshooting](troubleshooting.md#unsupported-call)).

The `replay:` command is `mangosim replay <trace>`. The `plan replay:` command is a full `cd <package dir> && MANGOSIM_PLAN=... mangosim exec ...` line that sets every recorded setting the plan file does not carry (`MANGOSIM_TIMEOUT`, `MANGOSIM_VIRTUAL_LIMIT`, `MANGOSIM_WATCHDOG`, the clock, latency and spin-yield settings, and `MANGOSIM_WHOLE=1` for a whole-binary run), so it runs the recorded configuration in a shell with no `MANGOSIM_` variable set. It also sets `ZONEINFO=<path>` (the absolute path, shell-quoted) to the time zone database the run mounted, whenever the run mounted one, so the line reproduces in any shell whatever its `$ZONEINFO` or `$GOROOT`; the `mangosim shrink -exec` replay line does the same. A run that mounted no database names none.

Under `go test -exec`, the exit code does not reach the shell as it is: any non-zero code makes `go test` print `FAIL` for the package and exit 1. The exact code is in the `report.md` header line and `report.json`.

A package whose binary imports a client the simulator cannot run (the Docker client, testcontainers, dockertest) runs no test: `mangosim exec: <package>: unsupported(docker: imports ...); no test run`, then lines 6 and 8; exit 3, or 0 with `MANGOSIM_UNSUPPORTED_OK=1`.

### Where the report is

Under `MANGOSIM_OUT` (default `<module root>/mangosim-out/exec`), one directory per package import path:

| path under `<out>/<package import path>/` | holds |
|---|---|
| `report.md` | the header line (`seeds, faults, wall timeout, guest <first 12 hex of the binary's sha256>, net:, exit`), the `std overlay:`, `sched:` and `compat overlay:` lines, any warning or hint, and one table row per test: roll-up, failing seeds, reason, replay command |
| `report.json` | the same, for scripts, with one record per (test, seed) ([fields](#reportjson)) |
| `.gitignore` | the single line `*`, so git leaves the directory alone. Written only when missing |
| `test-<12 hex>.wasm` | a copy of the test binary, named by its sha256; replays run it. A copy that differs from the binary (a truncated one) is replaced |
| `<test>/<seed>/trace.txt` | the trace of a (test, seed) that did not pass and ran to a result: a header (binary, host and Go versions, arguments, environment, disk snapshot hash, every recorded setting) and one line per event. Whole-binary runs use `_whole/<seed>/` |
| `<test>/<seed>/faults.json` | the fault plan of that run, under a fault profile or `MANGOSIM_PLAN`: every fault it injected, for `MANGOSIM_PLAN` |

A passing seed writes no trace, and no setting keeps one. A wall timeout or a watchdog stop writes no trace either; a virtual-limit timeout does.

Retention: each run of a package rewrites `report.md` and `report.json`. Nothing deletes trace directories: a `<test>/<seed>/` from an earlier run stays until a later run writes the same test and seed, and test binary copies accumulate, one per binary. `report.json` names the traces of its own run only.

### report.json

Top level: `package`, `dir`, `guest_sha256`, `mount_sha256` (the disk snapshot), `guest_dir` (`-trimpath` binaries), `zoneinfo_sha256`, `host`, `seeds`, `faults`, `timeout`, `unsupported` (why no test ran), `net`, `std_sets`, `sched`, `compat`, `compat_stale`, `hint`, `counts` (roll-up and count pairs), `tests`, `exit`.

`tests[]`: `name`, `rollup`, `reason`, `tag` (`fault-surfaced`), `failing_seeds` (the `fail` and `fault-fail` seeds), `replay`, `seeds`, `emulated` (the fixed tables any seed's guest read: `rlimit`, `uname`; sorted, each once; left out when none).

`tests[].seeds[]`, one per seed: `test`, `seed`, `class`, `reason`, `skipped` (the test called `t.Skip`), `virtual_ns`, `wall_ns`, `trace_sha256` (the trace body's hash, for passing seeds too), `trace`, `replay`, `fault_plan`, `faults_injected`, `net`, `fault_kinds`, `baseline` (the class of the faults-off re-run), `tag`, `plan_replay`, `emulated` (the fixed tables this seed's guest read). Empty fields are left out.

## Classes

Each (test, seed) gets one class:

| class | when |
|---|---|
| `pass` | the test printed `--- PASS` and the binary exited 0 |
| `fail` | the test printed `--- FAIL`; or the binary exited non-zero any other way (a panic, also after `--- PASS`, `log.Fatal`, a crash that traps the guest); or it printed failure output before the host ended it on an unsupported call or at the memory cap. A failing run that injected faults is `fail` when its faults-off re-run fails or ends in any class but `pass` |
| `fault-fail` | it failed under faults and passed at the same seed with faults off ([faults](#faults)) |
| `timeout` | the run hit `MANGOSIM_TIMEOUT` (wall), `MANGOSIM_VIRTUAL_LIMIT` (virtual) with the test still running, or `-test.timeout` fired (virtual) |
| `watchdog` | `MANGOSIM_WATCHDOG` stopped the run |
| `inconclusive` | no verdict: the test called `t.Skip`; the binary exited 0 without a verdict for the test; the guest neither exited nor reached the virtual limit; or it ran out of its 4 GiB wasm32 memory (reason `memory cap: ...`) before any failure output |
| `unsupported` | the host ended the guest on a call it does not implement (such as `os.Symlink`), or on an attempt to run a program that is not a wasm module (`unsupported(exec: <path>)`), or a dial outside the simulation (`net: dial 8.8.8.8:53`) in a binary with the `net` set, before any failure output |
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
| 1 | any test is `stable-fail`, `fault-fail`, `timeout` or `watchdog`, or `flaky` without `MANGOSIM_FLAKY_OK=1`; or any seed is `fault-fail`, `timeout` or `watchdog` |
| 2 | any seed is `internal`; a setting or test flag was refused; the binary is not a wasm module or cannot be read; the shell's `mangosim env` is for another module; the package directory is over 256 MiB; the listing run failed; a trace or report could not be written; no arguments |
| 3 | none of the above, and a seed is `inconclusive` without `MANGOSIM_INCONCLUSIVE_OK=1` or `unsupported` without `MANGOSIM_UNSUPPORTED_OK=1` |

Exit 3 is not a pass. Classes are counted per seed, not only per roll-up: each `MANGOSIM_*_OK` excuses seeds of its own class only. A test with an `unsupported` and an `inconclusive` seed needs both excuses to exit 0. `MANGOSIM_FLAKY_OK` never excuses a `fault-fail`, `timeout`, `watchdog`, `inconclusive` or `unsupported` seed, and no excuse covers `internal`. An excuse also hides the class from the terminal verdict; the report keeps it.

With `-test.list` given by the caller, the code is the binary's. With `MANGOSIM_REPLAY`, the codes are [replay's](#replay).

## Replay

`mangosim replay <trace>`, or `MANGOSIM_REPLAY=<trace>`, re-runs one recorded (test, seed) from its trace header: the recorded binary copy, arguments, environment, disk snapshot, fault plan and every recorded setting, whatever the current shell says. It compares the new trace with the recorded one.

```sh
mangosim replay mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt
```

```text
mangosim replay: exec:TestFetch seed 91: identical trace 082ac3a89eca208368db1a5e71fe9ce17eed50c3b2dafb44c7b5d5d9dd65c57a; class fail
```

| code | when |
|---|---|
| 0 | the seed now passes |
| 1 | identical trace, and the failure reproduced |
| 2 | refused (the binary or the package directory differs from the recording), or an identical trace reproduced an `internal` error |
| 3 | the trace differs; there was none to compare (the replay hit the wall timeout); or an identical trace reproduced an `unsupported` or `inconclusive` run |

For a `-trimpath` binary, replay looks for the package in the module around the working directory, not at the recorded host path, so a trace replays from another checkout. `MANGOSIM_SEEDS=N:N` re-runs one seed from scratch instead. `mangosim view <trace>` renders a trace as HTML ([quickstart](quickstart.md#5-view-the-trace)).

## Guarantees

- **Same inputs, same trace.** The same test binary, test, seed and recorded settings, on the same disk snapshot and time zone database, give a byte-identical trace and the same class, in any process.
- **Parallelism, by construction.** `MANGOSIM_J` sets how many guests run at once; each runs in its own simulator, so `MANGOSIM_J` is not an input to a trace. No test yet compares runs at two `MANGOSIM_J` values.
- **Across checkouts and machines.** A `-trimpath` binary (what `mangosim env` builds) gives the same trace hash for the same test and seed from any checkout path or machine with the same toolchain and host version.
- **Replay.** A recorded trace replays to an identical trace, from the checkout it was recorded in or another one holding the same package files, or the replay says it differs or refuses. A replay never reads the current shell's settings.
- **Plan replay.** A `plan replay:` line reproduces the recorded fault-fail run identically.
- **Exit code.** Only `stable-pass` (or an explicitly excused class) exits 0; a class the runner does not know counts as `inconclusive`.
- **Refusals come first.** A refused setting or flag stops the run before any test runs and before anything is written under `MANGOSIM_OUT`.
- **Unset faults leave traces alone.** With `MANGOSIM_FAULT_RATE` and `MANGOSIM_FAULTS_MIN` unset, a run gives each (test, seed) the same trace as the same seed under plain `mangosim exec`, a run without the two settings: unset, they scale no probability, force no fault, and add nothing to the plan's arguments or the trace header. `TestExecFaultsUnsetUnchanged` guards it with the fault fixtures' trace hashes.

## Not guaranteed

- **Wall-clock classes.** `timeout` from `MANGOSIM_TIMEOUT` and `watchdog` depend on the machine's speed and load; the same seed can pass on a fast machine and time out on a loaded one.
- **A binary without `-trimpath`.** Its traces hold the checkout's path and GOROOT, so they differ between checkouts.
- **Other toolchains or mangosim versions.** A different Go toolchain or host build gives a different binary or trace; replay refuses a different binary.
- **Fault rates.** Profile names are stable; their rates, and with them the traces of faulted runs, can change between releases.
- **A setting given explicitly at its default.** Only the unset case above is tested; a run with an experimental setting written out at its default value is not promised to give the same trace as a run without it.
- **Natively passing means passing here.** The guest's disk, environment and timing differ from the machine's ([limits of exec mode](#limits-of-exec-mode)).
- **Completeness of a seed range.** A passing range says those seeds pass, not that the test is free of schedule-dependent failures.

## Limits of exec mode

The limits of the platform (one thread, no cgo, busy loops, wasip1 library gaps) are in [concepts](concepts.md#limits-of-the-platform). On top of those, a test under `mangosim exec` runs on the simulator's own disk and in its own environment, so a test that passes natively can come out `stable-fail` or `unsupported` because of its surroundings:

- **Files.** The test sees a snapshot of its package directory (plus `/tmp`, `/etc/hosts` and the time zone file), not the repository or the machine. A read of `../testdata/...`, a sibling package or `$GOROOT/src/...` fails with `no such file or directory`. Fixtures belong under the package's own `testdata/`, opened by a relative path (`os.ReadFile("testdata/case.json")`). A test that finds fixtures with `runtime.Caller(0)` fails in a `-trimpath` binary, whose file names are module-relative.
- **File modes.** The snapshot has no permission bits: `os.Stat` of a package file reports `-rw-------`, so a check for execute bits fails on every seed.
- **Processes.** `os/exec` runs only a wasm child of the same node, such as the test's own binary as a helper process. A program on the simulated disk that is not a wasm module is `unsupported(exec: <path>)`; a name not on the disk (`go`, `bash`) fails with `executable file not found in $PATH` ([troubleshooting](troubleshooting.md#exec)). A binary built without the `exec` set fails inside `os/exec` and the seed is `fail`.
- **Test flags.** Each top-level test runs on its own, so `-bench` with a non-empty pattern and a `-run` whose top-level `|` alternatives contain a `/` are refused; `MANGOSIM_WHOLE=1` runs them as given.
- **Environment.** The guest gets only `PWD`, `TMPDIR` and, for a `-trimpath` binary with a time zone database mounted, `ZONEINFO`. `$HOME` is unset, so `os.UserCacheDir()` and `os.UserHomeDir()` return an error. `os.Executable` is not implemented on wasip1, so a test that skips when it fails is `inconclusive`.
- **Time.** `time.Sleep` returns exactly on its deadline, where natively it overshoots a little, so a test that compares times at an exact boundary can pass natively and fail on every seed. Virtual time is frozen while a node runs, so a test that starts very many goroutines that each `time.Sleep` keeps every one alive, which can grow the heap until the Go runtime crashes ([troubleshooting](troubleshooting.md#a-test-with-many-sleeping-goroutines-dies-with-invalid-runtime-symbol-table)).
- **Memory.** Each guest's linear memory is at most 4 GiB (wasm32). `mangosim exec` sets no memory cap of its own; `MANGOSIM_J` guests share the machine's memory.
- **Resource limits and uname.** `unix.Getrlimit`, `unix.Setrlimit` and `unix.Uname` (what `golang.org/x/sys/unix` compiles to through the compat overlay) do not reach the machine: the host answers them from fixed tables with what a Go program sees on a stock Linux machine (`RLIMIT_NOFILE` 1<<20 soft and hard, an 8 MiB stack, the rest as in `host/MMAP.md`; `Linux`, release `6.8.0-mangosim`, machine `x86_64`), and enforces no limit: an open past a set `RLIMIT_NOFILE` succeeds. The summary notes each test that read one (`note: emulated rlimit` or `uname`), and `report.json` lists the tables per test and per seed (`emulated`). A `Setrlimit` the host answers from those limits counts (accepted, or `EPERM` for raising `Max`); one it rejects on the call's own words (a resource outside the table, a `Cur` above `Max`) reads none.
