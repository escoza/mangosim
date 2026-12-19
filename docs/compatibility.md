# Compatibility: what runs and what does not

This is the page to read when your program does not build or does not run under mangosim. Each limit is explained once, in the page this one links to.

## What runs

A Go program runs when it builds for `GOOS=wasip1 GOARCH=wasm` (the guest target) with mangosim's standard-library overlays, and the packages it imports build for wasip1 too. Under the simulator:

- **Disk.** Each node has an in-memory filesystem with fsync, power loss and torn writes. See [concepts](concepts.md#the-simulated-disk) and [grounding](grounding.md).
- **Network.** `simnet` sockets, and stock `net` TCP on loopback in a guest built with the `net` set, go through the simulated network with its delays and faults. See [concepts](concepts.md#limits-of-the-platform).
- **Clock.** Time is virtual: `time.Sleep` and timers cost no wall time.
- **Scheduler.** One thread: one node runs at a time. The seed picks which node runs next when more than one is runnable. Inside a node, goroutines run in Go's own first-in, first-out order. The `sched` set (opt-in) makes the seed pick among the goroutines that are runnable at the same time in its default `random` mode (`MANGOSIM_SCHED=random`, a uniform pick); `MANGOSIM_SCHED=fifo` keeps Go's own order, the head of the queue, and `MANGOSIM_SCHED=pct:D` has the seed rank the goroutines and run the highest-ranked runnable one, dropping the goroutine about to run below all others at each of `D` change points; the ranks and the drops reset every 4096 scheduling choices (picks among two or more runnable goroutines), and the change points are spread log-uniformly over the first 2^20 scheduling choices, or over the first H with `pct:D/H`, so a short run may reach fewer than `D` of them.
- **Processes.** With the `exec` set, an `os/exec` child runs as a wasm guest on the same simulated node, so it meets that node's faults: a kill or power loss ends it, a pause freezes it, a clock step moves its timers, and its files and sockets meet the node's disk and network faults. A shell script or another program that is not a wasm module is `unsupported`; a name that is not on the simulated disk (`git`, `docker`) fails with `executable file not found in $PATH`.

Faked, with no faults:

- **Stock `net` without the `net` overlay.** On wasip1 it is Go's in-process fake network. Nothing reaches the host, so no network fault has anything to land on. The `mangosim exec` report says `net: in-guest fake, no faults` ([troubleshooting](troubleshooting.md#mangosim-exec-shows-net-in-guest-fake-no-faults)).
- **DNS.** There is no resolver; `localhost` resolves through `/etc/hosts`.

Also true of every run: no `-race`, and a goroutine that spins without yielding hangs its node. The full list is [Limits of the platform](concepts.md#limits-of-the-platform).

## Platforms and Go versions

- **Linux amd64:** CI tests this.
- **Linux arm64:** gives the same results. On 2026-11-27, 360 seeds of the kv and raft guests (300 and 60) gave the same per-seed trace hashes on an arm64 machine as on amd64, from byte-identical guest wasm. CI's arm64 job (`bash scripts/ci.sh portable-foreign`) records the portable corpus itself and replays the traces and the report bundle the amd64 `portable` job recorded.
- **macOS:** release binaries are built for darwin (amd64 and arm64). CI runs its `test` and `quickstart` jobs on macOS for each release tag (CircleCI; GitHub's runner ran them through v0.2.1, and both passed on its release commit, 2026-12-03): that is `go test -short` of every package but `host` and `cmd/mangosim`, then steps 1 and 2 of the [quickstart](quickstart.md) and the `mangosim exec` lines of [exec.md](exec.md).

Go versions:

- You need Go 1.26 or newer installed. The module asks for Go 1.27.3 (the `toolchain` line in `go.mod`), so `go` downloads 1.27.3 and builds with it. Your installed Go is not changed.
- To build the host with your own Go 1.26 instead, set `GOTOOLCHAIN=local`. Without it, Go 1.26 hands the build to 1.27.3. CI tests a 1.26.10 host this way.
- The code under test can be built by Go 1.25, 1.26 or 1.27. CI builds the raft guest with each and checks its trace against that version's own pinned trace. Go 1.24 cannot build that guest, so 1.25 is the oldest.
- A different Go gives different failing seeds, because the toolchain is part of the build. The seeds in these docs come from Go 1.27.3.

## What does not run

Each class below is a failure class of `mangosim build`, explained in [troubleshooting](troubleshooting.md#the-guest-does-not-build-for-wasip1):

- [mmap](troubleshooting.md#mmap): `syscall.Mmap` does not exist on wasip1, and mangosim adds no `syscall.Mmap`, so a library that calls it does not build. mmap itself works: `unix.Mmap` from `golang.org/x/sys/unix` is defined by the compat overlay that `mangosim build` and `mangosim env` apply by default, and runs on the host's mapping registry. Under a `go.work`, both set the `go.work` aside with `GOWORK=off` when the module builds the same without it (saying so on stderr; `mangosim env` exports `GOWORK=off`), and apply no overlay otherwise. bbolt v1.5.0 and boltdb/bolt v1.3.1 build through the same overlay; your own code uses `mangosim/mmap`. Any other mmap library needs a compat entry.
- [flock](troubleshooting.md#flock): undefined in stock wasip1 Go; the `syscall` set has it. `github.com/gofrs/flock` v0.8.1 (rosedb) and `go.etcd.io/etcd/client/pkg/v3` also have compat overlays that route `flock` to the host's flock table without needing the `syscall` set.
- [cgo](troubleshooting.md#cgo): cross-compiling turns cgo off, so `import "C"` is dropped.
- [noport](troubleshooting.md#noport): pure-Go packages that ship files only for other operating systems.
- [pattern](troubleshooting.md#pattern): `go list` could not find the package you named. Not a wasip1 limit.
- [syscall and `unix` names](troubleshooting.md#syscall): any other `undefined: syscall.<Name>` or `unix.<Name>`.
- [udp](troubleshooting.md#udp): stock `net` UDP builds, and never delivers. The `net` set routes TCP only. UDP reaches the simulated network through `simnet`'s `ListenPacket`, which is experimental.
- [exec](troubleshooting.md#exec): a child that is not a wasm module.
- [other](troubleshooting.md#other): the message did not match a known class.

Two build limits that are not classes: a compat overlay (such as `golang.org/x/sys/unix`) is not applied under a `go.work` that changes the module's build (`mangosim build` and `mangosim env` set the `go.work` aside with `GOWORK=off` only when the build is unchanged without it), and the `-std` overlay sets of `mangosim build` apply only with `-o`.

### Overlays on the module under test

A module whose own code does not build for wasip1 gets the compat overlay of the entry for its module path, when there is one and the tree is the one the entry was written for: any module path compat has an entry for (among the census repos: `go.etcd.io/bbolt` and `github.com/syndtr/goleveldb`, the entries the [mmap](troubleshooting.md#mmap) and [flock](troubleshooting.md#flock) fixes are made of). Nothing is copied and no file of yours is edited: `mangosim env`, `mangosim build` and `mangosim exec` apply it through Go's `-overlay`, which feeds the compiler other bytes for the listed files. Before applying it, mangosim checks every file the entry patches (its sha256), that the files it adds are absent, and that no file of your packages already declares what the added files declare; if anything differs (you edited a patched file, or upstream moved on), the overlay is not applied, the build fails as it does without mangosim, and the run says why.

Every apply and every skip is printed, never silent:

- `mangosim env` and `mangosim check` print on stderr `# mangosim env: compat overlay on main module <module path> (matched <version>; disk unchanged): <action> <file>, ...`, or `# mangosim env: compat overlay skipped for main module <module path> (supported: <versions>): <reason>`.
- `mangosim build` prints the same on stderr after `mangosim build: compat:`, and names the module and the reason in its diagnosis when a package fails.
- `mangosim exec` prints `mangosim exec: main module overlay: ...` right after its summary line, and `report.md` (`main module overlay: ...`), `report.json` (`main_overlay`) and the trace header name each file built differently.

Editing a patched file after `eval "$(mangosim env)"` makes that shell's environment stale (a warning names the file): rerun the `eval`. A module path without a compat entry gets no overlay; that takes a new entry.

The same structural check applies to a dependency replaced by a local directory in `go.mod` (such as `replace go.etcd.io/etcd/client/pkg/v3 => ../client/pkg` in etcd's `server/go.mod`): when the directory's `go.mod` declares the replaced module path and its files match a covered version, mangosim applies the overlay in place through `-overlay` without modifying disk and prints what it overlaid; otherwise it skips the overlay, and `mangosim build` prints a warning naming the module, the replace directive and how to work around it.

## When the build fails

Under `go test -exec 'mangosim exec'`, a guest that does not build prints the compiler's text and `FAIL`. That is all. `go test` cannot tell a mangosim limit from a real compile error in your code, and it does not run `mangosim build`.

Run `mangosim check` (experimental) before the tests, in the same shell:

```sh
mangosim check ./... && go test -exec 'mangosim exec' ./...
```

It builds the test binaries for wasip1 with the environment `mangosim env` prints, and only when that fails builds them natively too. Its exit code tells the cases apart:

| Exit | Meaning |
|---|---|
| 0 | the test binaries build for wasip1 |
| 1 | every wasip1 failure is a native error too, at the same file:line and with the same message (`mangosim: compile error:`): a compile error in your code or a dependency, not a mangosim limit; or go vet, which `go test` runs, has a finding in the wasip1 build (`mangosim: vet:`); or a package or pattern was not found |
| 3 | a wasip1 failure that the native build does not report at its file:line with its message: a mangosim limit, one `mangosim: unsupported:` line per failure with its class and a link to the section above |
| 2 | mangosim could not tell: no `go` tool, a failed build that names no package, an interrupt, or bad flags |

2 outranks 3, and a limit (3) outranks a compile error (1): a build with both prints a line for each and exits 3, so an error on another line never hides a limit. Each wasip1 failure is judged by itself, and each of its messages by its own file:line and text (the column may differ), or by its text alone when it has no position, never by its package: one package can hold a limit and an error at once, and one failure is a native error only when every message of it is. A limit on a line where the native build reports another error is still a limit, printed beside that error. A native error that no wasip1 failure is (in a file the wasip1 build leaves out, such as a `_linux_test.go` file, or a go vet finding that only the native build reaches, because vet runs only on a package that compiled) gets a `mangosim: fails natively only:` line and decides no exit code. When the native build fails in a failing package and prints no error line to compare, or stops early there (a `syntax error`, after which the compiler type-checks nothing, or its `too many errors` cap), or never compiles it (a compile error in a package it imports, directly or not, since go compiles a package only after its imports; or a load error such as a missing import or an import cycle, which `go test` ends `[setup failed]` and names by the target, which may be a package that imports the failing one), mangosim cannot tell, and exits 2. `MANGOSIM_UNSUPPORTED_OK` does not turn 3 into 0, because no test ran. [troubleshooting](troubleshooting.md#go-test--exec-mangosim-exec-stops-at-a-compiler-error) has an example.

To see every failing package of a guest, run `mangosim build` on it:

```sh
mangosim build ./yourpkg
```

It lists every failing package, not only the first, with the class, the file and line, the import chain, a one-line fix and a link to the section above. It exits 0 when the package builds, 1 with diagnosed failures, 2 when mangosim itself failed. `-v` adds the raw `go build` output.

To tell a mangosim limit from a real compile error by hand, build natively for linux. Unset what `eval "$(mangosim env)"` set:

```sh
env -u GOOS -u GOARCH -u GOFLAGS go build ./...
```

That also drops your own `GOFLAGS`, such as a `-tags`: `mangosim env` puts them first in the `GOFLAGS` it exports, and saves them in `MANGOSIM_ENV_USER_GOFLAGS`. To keep them:

```sh
env -u GOOS -u GOARCH GOFLAGS="$MANGOSIM_ENV_USER_GOFLAGS" go build ./...
```

If that fails too, the error is in your code or its dependencies, and mangosim is not the cause. If it passes and the wasip1 build fails, you have met a limit from the list above.

## When the run fails

Each test ends in one of the result classes of [exec](exec.md#exit-codes). `mangosim exec` exits:

| code | meaning |
|---|---|
| 0 | every test is `stable-pass` |
| 1 | at least one test is `stable-fail`, `flaky`, `fault-fail`, `timeout` or `watchdog`, a fault-fail test tagged `fault-surfaced` unless `MANGOSIM_FAULT_SURFACED_OK=1` excuses it |
| 2 | the runner failed, a setting was refused, or a seed was `internal`. No `MANGOSIM_*_OK` excuses this |
| 3 | no failure, but some seeds were `inconclusive` or `unsupported` |

When more than one row applies, 2 wins over 1 and 1 over 3. A `MANGOSIM_*_OK` setting (Settings, below) turns only its own class into 0. `TestStableExecExit` in `cmd/mangosim` checks this table against the exit rule.

Exit 3 is not a pass. Under `go test -exec`, any non-zero code makes `go test` print `FAIL` for the package and exit 1, so read the `mangosim exec:` summary and the `report.md` header (`... exit 3`), not only the `FAIL`.

The classes are counted per seed, not per test. A test with an `unsupported` seed and an `inconclusive` seed needs both `MANGOSIM_UNSUPPORTED_OK` and `MANGOSIM_INCONCLUSIVE_OK` to exit 0. `MANGOSIM_FLAKY_OK` excuses failing seeds beside passing ones, and never a `timeout`, `watchdog`, `inconclusive` or `unsupported` seed of the same test. At exit 3 the `NO VERDICT` line names no excused class, and one class for each test, the one to fix first: an `unsupported` call ahead of an `inconclusive` or skipped seed. A test with both an unexcused `unsupported` seed and an unexcused `inconclusive` seed counts as `1 unsupported`, so setting `MANGOSIM_UNSUPPORTED_OK` alone still exits 3, and the line then names the `inconclusive` one. `MANGOSIM_FAULT_SURFACED_OK` excuses the `fault-fail` seeds of a test tagged `fault-surfaced` ([exec](exec.md#faults)) and that test's roll-up; a `fail` or an untagged `fault-fail` seed clears the tag, and the test's other seeds keep their own classes.

Script against the exit code. The text the command prints, `report.md`, `report.json` and the names of the files under the report directory are experimental. A published run report is one self-contained page: reading it needs no install; replaying from it needs the release it names. The nine result names in the table above are stable: `stable-pass`, `stable-fail`, `flaky`, `fault-fail`, `timeout`, `watchdog`, `inconclusive`, `unsupported`, `internal`.

A test that passes natively and is `stable-fail` on every seed is usually a test that compares times at an exact boundary, not a mangosim limit: [troubleshooting](troubleshooting.md#a-test-passes-natively-but-stable-fails-under-mangosim-exec).

## What a result does not say

No violation reported is not a proof. A sweep that finds nothing says that no sampled run broke your checks. Detection of a given bug class is shown only by a planted-bug canary on the same options; see [reading the results](writing-tests.md#reading-the-results).

## Stable commands and settings in 0.x

Until 1.0, this section is what a later 0.x release promises not to break on the command line. Everything else may change or be removed in any 0.x release, and says so where you meet it: `mangosim help -all` lists such a command under `experimental commands`, a flag's `-h` text starts with `experimental: `, and `mangosim exec -h` lists such a setting under `experimental options`.

### Commands

The promise on a stable flag is its name and its value type, not its default or its help text.

| Command | Stable flags | Experimental flags |
|---|---|---|
| `mangosim test` | `-seeds`, `-j`, `-out`, `-cache`, `-run`, `-timeout`, `-v` | `-allow-udp` |
| `mangosim exec` | none | none |
| `mangosim env` | `-std`, `-dir` | `-compat`, `-modfile` |
| `mangosim replay` | `-wasm`, `-cache`, `-strict-host` | `-from`, `-at`, `-branch`, `-dir`, `-no-build`, `-keep-disk`, `-keep-disk-max-mb`, `-out`, `-rate`, `-sched`, `-stop`, `-no-relax-check` |
| `mangosim view` | `-o` | none |
| `mangosim build` | `-v`, `-o`, `-std`, `-tags` | `-fastpath`, `-overlay`, `-modfile`, `-compat` |
| `mangosim version` | none | none |

`mangosim exec` has no flags of its own: its options are the settings below, and `-test.*` flags pass through to the test binary. The `mangosim env` `-std` sets `fastpath`, `net`, `exec`, `syscall` and `none` are stable; the sets `sched`, `yield`, `leak` and `cleanup` are experimental. The `mangosim replay` trace argument is stable. `TestStableStdSets` checks the sentence on the `-std` sets against the set table and the parser; the other two sentences are not checked by a test; the table above is.

Experimental: the commands `check`, `report`, `serve`, `shrink`, `sweep`, `raftsim`, `nightly`, `guide`, `hashes`, `knownbug`, `init`, `targets` and `bench`, and `mangosim` with no command (the 3-node kv guest) with its flags.

### Exit codes

| Command | Exit codes | Meaning |
|---|---|---|
| `mangosim test` | 0, 1, 2 | 0 every test passed; 2 a usage or setup error; otherwise the code of the `go test` it ran (1 when a test failed) |
| `mangosim exec` | 0, 1, 2, 3 | 0 every test `stable-pass`; 1 a failure; 2 a runner or internal error; 3 no failure, but a test inconclusive or unsupported ([exit codes](exec.md#exit-codes)); with `MANGOSIM_REPLAY`, `mangosim replay`'s codes |
| `mangosim env` | 0, 2 | 0 the shell lines were printed; 2 a usage or setup error |
| `mangosim replay` | 0, 1, 2, 3 | 0 the seed now passes; 1 identical trace and the failure reproduced (also an inconclusive replay); 2 refused; 3 the trace differs |
| `mangosim view` | 0, 1, 2 | 0 written; 1 the trace could not be read or the file written; 2 a usage error |
| `mangosim build` | 0, 1, 2 | 0 built; 1 a package failed (each is listed with its class and fix); 2 a usage or setup error |
| `mangosim version` | 0, 2 | 0 the line was printed (also on `-h`); 2 a flag or an argument. The contents of the line are not promised |

0 always means the same thing. A listed code keeps its meaning. A later 0.x release may add a new non-zero code.

`TestStableCLI`, `TestStableExitCodes` and `TestStableCommandsTable` in `cmd/mangosim` tie the command, flag and exit-code columns of the Commands and Exit codes tables to the command table, the `-h` goldens and `sim.ReplayStatus`. The Exit codes meaning column is prose; for `mangosim exec`, `TestStableExecExit` checks the table under [When the run fails](#when-the-run-fails) against the exit rule, and no test checks the others.

### Settings

The promise on a stable setting is its name and its value form, not its default.

| Setting | Values |
|---|---|
| `MANGOSIM_SEEDS` | a seed range `a:b`, inclusive |
| `MANGOSIM_J` | a count of parallel runs |
| `MANGOSIM_TIMEOUT` | a Go duration, the wall-clock limit per (test, seed) |
| `MANGOSIM_OUT` | the report directory |
| `MANGOSIM_REPLAY` | a trace file to replay |
| `MANGOSIM_PLAN` | a fault plan file to re-run (the replay command printed for a fault failure uses it); its reading by a `sim.Run` test, the run of a shrunk plan of a scenario, is experimental |
| `MANGOSIM_FAULTS` | a profile name: `none`, `disk`, `net`, `all` (the names are stable; their rates are not); `default`, `disk-linux`, `all-linux` and `probe` are experimental |
| `MANGOSIM_FLAKY_OK`, `MANGOSIM_INCONCLUSIVE_OK`, `MANGOSIM_UNSUPPORTED_OK`, `MANGOSIM_FAULT_SURFACED_OK` | `1` excuses that class from the exit code |

Experimental: `MANGOSIM_FAULT_RATE`, `MANGOSIM_FAULTS_MIN`, `MANGOSIM_NATIVE`, `MANGOSIM_NETCLOSE`, `MANGOSIM_WATCHDOG`, `MANGOSIM_VIRTUAL_LIMIT`, `MANGOSIM_CLOCK_CHARGE`, `MANGOSIM_CLOCK_STEP`, `MANGOSIM_CLOCK_PHASE`, `MANGOSIM_CLOCK_EPOCH`, `MANGOSIM_READ_LAT`, `MANGOSIM_WRITE_LAT`, `MANGOSIM_OP_LAT`, `MANGOSIM_SPIN_YIELD`, `MANGOSIM_WHOLE`, `MANGOSIM_YIELD`, `MANGOSIM_CACHE`, `MANGOSIM_CACHE_MAX`, `MANGOSIM_FASTPATH`, `MANGOSIM_BUILD_VERBOSE`, `MANGOSIM_ALLOW_UDP`, `MANGOSIM_STRICT_HOST`, `MANGOSIM_SCHED`, `MANGOSIM_FS`, `MANGOSIM_KEEP_DISK`, `MANGOSIM_KEEP_DISK_MAX_MB`, `MANGOSIM_TIMEOUT_PREEMPT`, `MANGOSIM_DEMO_BUG`, `MANGOSIM_KNOBS`, `MANGOSIM_PAIRS_REQUIRE`. The variables `mangosim env` exports for itself (`MANGOSIM_ENV_GOFLAGS`, `MANGOSIM_ENV_USER_GOFLAGS`, `MANGOSIM_ENV_USER_GOFLAGS_FILE`, `MANGOSIM_ENV_GOMOD`, `MANGOSIM_ENV_USER_GOWORK` and, with a shadow toolchain, `MANGOSIM_ENV_GOROOT`, `MANGOSIM_ENV_USER_GOROOT`, `MANGOSIM_ENV_USER_GOTOOLCHAIN`) are not settings. `TestEnvVars` and `TestEnvVarsDocumented` in `cmd/mangosim` tie the tiers to the code and the help, and `TestStableSettingsTable` ties the table and this list to the tiers, and `TestStableFaultProfiles` the `MANGOSIM_FAULTS` row to the profile table.

## Stable Go API and file formats in 0.x

Until 1.0, this section is what a later 0.x release promises not to break in the Go packages and in the files mangosim writes. Everything else may change or be removed in any 0.x release, and says so where you meet it: a Go declaration that is not stable carries a doc paragraph that starts `Experimental:`.

The installed command and the module in your `go.mod` must be the same release.

### Go packages

| Package | Stable | Experimental |
|---|---|---|
| `sim` | `TB`, `Scenario`, `Check`, `Result`, `Line`, `Result.Lines`, `Result.DiskCrashes`, `Converge`, `AtMostOnce`, `Options`, `EnvOptions`, `CacheDir`, `Build`, `Failure`, `SeedError`, `Report`, `Sweep`, `Run`, `ReplayStatus` with its five constants and its methods `ExitCode` and `String` | `Scenario.AllowUDP`; `Report.FaultLine`, `Report.FaultWarning` and `Report.Warnings`; the raft sweep's option set: `RaftOptions` and its methods, `Defaults`, `Option`, `Table`, `Register`, `Args`, `RunID`, `HostConfig`, `Target`, `SeedSpec`, `Bounds` and `Bounds.Apply`, `BoundsFlags`, `DefaultSeedTimeout` |
| `simnet` | `Net`, `Net.Listen`, `Net.Dial` | UDP: `Net.ListenPacket`, `PacketConn` and its methods |
| `mangosim` | `Prefix`, `Event`, `Format` | the pair coverage markers: `Op`, `Begin`, `End`, `Want` and their event kinds `KindOpBegin`, `KindOpEnd`, `KindBgBegin`, `KindBgEnd`, `KindPairWant`; the log-line markers `Mark`, `MarkLine` and `LogMarks` |
| `mangosim/crashtest` | none | the whole package: `CrashRecover`, `Setup`, `TB`, `Crash` with its field `Crash.Dir` and its methods `Crash.Ack`, `Crash.Acked` and `Crash.Crashed`; the rule ids `RuleOpensAfterCrash`, `RuleReadableAfterCrash`, `RulePrefixConsistency`, `RuleAckedSurvives`, `RuleNoResurrection`, `RuleAtomicBatch` and `RuleWritesAfterRecovery`; the KV workload `RunKV`, `KVWorkload` with its fields `KVWorkload.Open`, `KVWorkload.Ops`, `KVWorkload.Keys`, `KVWorkload.MaxValue`, `KVWorkload.Clients`, `KVWorkload.Reopens`, `KVWorkload.CloseDuringReads` and `KVWorkload.Seed`, and `KVStore` with its fields `KVStore.Put`, `KVStore.Delete`, `KVStore.Get`, `KVStore.Close`, `KVStore.Sync`, `KVStore.Maintain`, `KVStore.Batch` and `KVStore.Writes`; the batch op `KVOp` with its fields `KVOp.Key`, `KVOp.Value` and `KVOp.Delete`; the store's own writes `KVWrite` with its fields `KVWrite.Name`, `KVWrite.Do`, `KVWrite.Keys`, `KVWrite.Atomic`, `KVWrite.PutsOnly` and `KVWrite.DeletesOnly`; the KV model layer `NewKVModel`, `KVModel` with its methods `KVModel.Put`, `KVModel.Delete`, `KVModel.Sync` and `KVModel.Check`, and `Op` with its method `Op.Done`; the log workload `RunLog`, `LogWorkload` with its fields `LogWorkload.Open`, `LogWorkload.Ops`, `LogWorkload.MaxValue`, `LogWorkload.Reopens` and `LogWorkload.Seed`, and `LogStore` with its fields `LogStore.Append`, `LogStore.Records`, `LogStore.Close`, `LogStore.Sync` and `LogStore.Maintain`; the queue workload `RunQueue`, `QueueWorkload` with its fields `QueueWorkload.Open`, `QueueWorkload.Ops`, `QueueWorkload.MaxValue`, `QueueWorkload.Seed`, `QueueWorkload.DurablePop` and `QueueWorkload.Reopens`, and `QueueStore` with its fields `QueueStore.Push`, `QueueStore.Pop`, `QueueStore.Close`, `QueueStore.Sync` and `QueueStore.Maintain` |
| `mangosim/knob` | none | the whole package: `Int`, `Choice` and `Validate` |

The promise on a stable declaration is its name, its signature or type, its exported fields and methods, and a constant's value. A test pins each package's list (`TestAPISurface` in `internal/codecheck`), and checks that each name in the Experimental column is declared in that package and marked `Experimental:`.

Four stable `sim` declarations reach into packages that are not stable: `Scenario.Tune` is a `func(*host.Config)`, `Scenario.Kit` is a `*checker.KitConfig`, `Result` embeds `*host.Result`, and `Failure.Violations` is a `[]checker.Violation`. These four names and their types are stable; what you reach through them (the fields and methods of `host.Config`, `host.Result`, `checker.KitConfig` and `checker.Violation`) is experimental, except one field: `Result.Trace`, the run's trace text as a `[]byte`, is stable (`TestResultTraceStable` in `sim`). One more field reached through `host.Result` is stable: `Result.DiskCrashes`, its name, its type `int` and its meaning, one per `disk crash:` line in the trace (`TestResultDiskCrashesStable` in `sim` pins its name and type, and `TestResultDiskCrashes` in `host` pins the count). `Result.Lines` returns only what guests printed, so a check that reads the host's lines (a `disk crash:`, a fault) reads `r.Trace`. This list only shrinks.

### File formats

| Format | Promise |
|---|---|
| Trace header: the first line of a trace file, `# mangosim-trace-header ` and then the header as JSON | A later 0.x release reads a header an earlier one wrote. Keys are never renamed or re-typed, and new keys are left out when empty. The header's `version` key is absent at version 1. A release refuses a header or a plan whose version is above the one it reads, and, for a trace, names the build that recorded it. |
| Fault plan: the JSON file with `"format": "mangosim-fault-plan"` and `"version": 1` | A later 0.x release reads a version 1 plan. A new version keeps the version 1 reader. |

The promise runs one way: an older release refuses a plan with a key it does not know, and a header or a plan with a higher version. Every fault plan `mangosim exec` writes records its filesystem profile (`MANGOSIM_FS`: `ext4`, `xfs` or `posix`, with `ext4` the default for crash tests and `posix` otherwise) and is plan version 4, so it needs this release or newer to re-run: an older release refuses it as written by a newer mangosim instead of running it under its own default filesystem. A version 3 plan, which those releases wrote without a profile, still replays here, on `posix`, as it was recorded. The trace body, the lines after the header, is not in the promise. A trace, and a report bundle, replays byte for byte on any linux/amd64 or linux/arm64 machine, from any working directory with the package's source present, under the same build: the same guest (`guest_sha256`), the same mangosim release and the same Go toolchain. The machine and the paths of the recording are not part of the build: replay finds the guest by its sha256, and an exec trace's package directory at the recorded path, in the module around the working directory or the trace, or where `-dir` names it (accepted only when its mount sha256 is the trace's). For an exec trace and a report bundle, `mangosim replay` refuses a different guest, release or Go toolchain and names the field; for a raft or `sim.Run` trace it refuses a different guest, and for a different release or Go toolchain it warns and goes ahead, so the trace comparison decides (`-strict-host` refuses instead). A mangosim built without a version cannot prove its release: replay says so, and the trace comparison decides. A mangosim built from a source tree with uncommitted changes carries `+dirty` after its revision, so replay tells it from the clean build, but not from another `+dirty` build of the same revision: a `+dirty` build is not covered by the promise. On macOS a trace replays byte for byte on the build that recorded it; replay of a trace recorded on another machine is not promised there. Replay under another release or another Go toolchain is not promised; a fault plan re-runs on later builds: it applies the same faults at the same virtual times, and the run it gives can differ. The plan keys `args` and `generator` are read but belong to the experimental raft target. Viewing a trace an older release wrote is not promised. The Go types behind both files (package `host`) are experimental; only their JSON shape is pinned, by `TestStableFormats` in `internal/codecheck`.
