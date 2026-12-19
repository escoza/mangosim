# mangosim: crash tests for Go code that stores data

[![go test](https://img.shields.io/github/actions/workflow/status/escoza/mangosim/ci.yml?branch=main&label=go%20test)](https://github.com/escoza/mangosim/actions/workflows/ci.yml) [![Go Reference](https://pkg.go.dev/badge/go.escoza.com/mangosim.svg)](https://pkg.go.dev/go.escoza.com/mangosim) [![codecov](https://codecov.io/gh/escoza/mangosim/branch/main/graph/badge.svg)](https://codecov.io/gh/escoza/mangosim)

**Documentation: [escoza.com/mangosim](https://escoza.com/mangosim/).** The same pages are in this repository under [`docs/`](docs/README.md). The [quick start](https://escoza.com/mangosim/docs/quickstart/) takes a distributed example from install to a found, replayed and viewed bug.

A crash test cuts the power while a store is writing, opens the store again, and checks that everything the store said was saved is still there. `mangosim init crash` writes that test for a Go key-value store or an append-only log; you fill in the calls that open your store. mangosim runs the test on many seeds, and each seed cuts the power at a disk operation it picks. A failing seed replays.

Your code must build for wasm, with no cgo. The power loss is a model of one Linux file system on one kind of disk, not a real power cut ([what mangosim cannot tell you](https://escoza.com/mangosim/docs/guide/limits/)).

## Catch a lost write

You need Linux (amd64 or arm64) or macOS, and Go 1.26 or newer. Linux amd64 and arm64 are tested on every push, and macOS on each release tag ([platforms and Go versions](https://escoza.com/mangosim/docs/compatibility/#platforms-and-go-versions)). The module asks for Go 1.27.3, and `go` downloads it by itself without changing the Go you have installed. From a checkout of this repository, at its root (the directory that holds `go.mod`; the module path is `go.escoza.com/mangosim`):

```sh doccheck
go install ./cmd/mangosim
bin="$(go env GOBIN)"; export PATH="${bin:-$(go env GOPATH)/bin}:$PATH"
eval "$(mangosim env)"
test "$(go env GOOS) $(go env GOARCH)" = "wasip1 wasm"
```

The first two lines install `mangosim` and put it first on `PATH`. The third points `go` at the simulator, so that `go test` builds your test for it: `GOOS=wasip1`, `GOARCH=wasm` and the overlays' `GOFLAGS`. The last line fails if that did not take, so a broken `eval` cannot leave `go` building for your own machine as if all was well. Stay in this directory.

`examples/crashkv` is a small key-value store in this repository with a planted bug: with `MANGOSIM_DEMO_BUG=nosync`, its `Put` returns before its fsync. Its crash test is the test `mangosim init crash` writes, filled in for this store. Run it on 50 seeds. The output below is one run on Linux with Go 1.27.3, trimmed where a line says `...` — the run prints the package's three other crash tests too, and the summary lists them one entry each — with the checkout shown as `/home/you/mangosim`. Times and paths differ on your machine.

```sh
MANGOSIM_DEMO_BUG=nosync MANGOSIM_SEEDS=1:50 go test -count=1 -timeout 0 -exec "mangosim exec" ./examples/crashkv
```

```text
...
=== RUN   TestCrashKV
    kv.go:863: crashtest: kv workload gen=1 seed=5317317372947428216 ops=200 keys=16 clients=1 sync=call
    kv.go:1203: crashtest: acked-survives: key k000000: holds the older value of put version 1 (began after candidate 57, acked at 58), want put version 2 (began after candidate 63, acked at 64); crash after candidate 67
    kv.go:1203: crashtest: acked-survives: key k000001: absent, want put version 4 (began after candidate 66, acked at 67); crash after candidate 67
    ...
    rules.go:167: acked-survives: key k000000: holds the older value of put version 1 (began after candidate 57, acked at 58), want put version 2 (began after candidate 63, acked at 64); crash after candidate 67 (seed=5317317372947428216)
--- FAIL: TestCrashKV (0.05s)
...
mangosim exec: go.escoza.com/mangosim/examples/crashkv: 23 tests x seeds 1:50 (faults none + crash helper): 4 fault-fail, 19 stable-pass
...
mangosim exec:   fault-fail    TestCrashKV failing seeds [1 2 3 5 6 7 8 9 10 11 ... (38)]: 38 of 50 seeds fail only under faults: fails under faults (1 crash-point injected), passes with faults off at this seed
mangosim exec:     replay: mangosim replay /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/crashkv/TestCrashKV/1/trace.txt
...
FAIL
```

Exit code 1. `acked-survives` is the rule the store broke: after the crash `k000000` holds an older value and `k000001` is absent, though the `Put` of each had returned before the power went. `fault-fail` is the verdict: the test fails with the power loss and passes at the same seed without one, so the power loss is what lost the writes. 38 of 50 seeds fail: each seed cuts the power at another disk operation, and most of them after a `Put` returned. `4 fault-fail` counts this test and the package's three other crash tests, which run the same store with a batch, with writes of its own, and through the kit's model.

## Replay the failing seed

The `replay:` line of the summary re-runs seed 1 and cuts the power at the same disk operation:

```sh
mangosim replay mangosim-out/exec/go.escoza.com/mangosim/examples/crashkv/TestCrashKV/1/trace.txt
```

```text
mangosim replay: exec:TestCrashKV seed 1: identical trace 0044ab7008b96f4280f2824ee547c9c94f503844dd64121c55650e1d7338cb46; class fail
```

Exit code 1 again, the right answer: the seed fails again. `identical trace` says the re-run matched the recording, event for event. This is the command to put in a bug report. It replays the same code: once you edit the package, the replay is refused, and you run the seeds again.

## Write a crash test for your own store

In the package that can call your store, `mangosim init crash -shape kv -dir ./mystore` writes `crash_test.go`: the test above, with the calls to your store left blank. `-shape log` is for an append-only log. It also writes the steps for filling in the blanks into a section of `AGENTS.md` at the root of the module, for you or a coding agent to follow. To see what it prints, run it on an empty module:

```sh doccheck
d="$(mktemp -d)"
printf 'module example.com/mystore\n\ngo 1.26\n' > "$d/go.mod"
printf 'package mystore\n' > "$d/store.go"
mangosim init crash -shape kv -dir "$d"
```

```text
wrote /tmp/tmp.YBsvMh4cPP/crash_test.go
wrote /tmp/tmp.YBsvMh4cPP/AGENTS.md (section mangosim:crash)
next: fill in openCrashKV in that file, then run
  go -C /tmp/tmp.YBsvMh4cPP get go.escoza.com/mangosim@latest
  go test -race -count=1 -run '^TestCrashKV$' /tmp/tmp.YBsvMh4cPP
  eval "$(mangosim env)"
  MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec "mangosim exec" -run '^TestCrashKV$' /tmp/tmp.YBsvMh4cPP
```

It then prints the two commands to run once the blanks are filled: the test natively, with no power cut, then 200 seeds under mangosim. Run the first in a new shell: after the `eval` line above, `go` builds for wasm. [Test that your store survives a power loss](https://escoza.com/mangosim/docs/guide/crash-recovery/) writes the test by hand, and [test a store with the crash kit](https://escoza.com/mangosim/docs/guide/crash-kit/) walks through `mangosim init crash`.

## Bugs it has found

Pointed at other projects, it has found 13 bugs in 8 Go projects so far, each linked to the upstream issue or pull request that tracks it: badger ([2371](https://github.com/dgraph-io/badger/issues/2371), [2355](https://github.com/dgraph-io/badger/pull/2355)), bbolt ([1335](https://github.com/etcd-io/bbolt/issues/1335), [1311](https://github.com/etcd-io/bbolt/issues/1311), [1364](https://github.com/etcd-io/bbolt/issues/1364)), go-sqlite3 ([455](https://github.com/ncruces/go-sqlite3/issues/455), fixed), hashicorp/raft ([754](https://github.com/hashicorp/raft/issues/754)), nsq ([go-diskqueue 50](https://github.com/nsqio/go-diskqueue/issues/50)), nutsdb ([707](https://github.com/nutsdb/nutsdb/issues/707), [697](https://github.com/nutsdb/nutsdb/issues/697), the latter fixed), pebble ([6273](https://github.com/cockroachdb/pebble/issues/6273)) and rosedb ([352](https://github.com/rosedblabs/rosedb/issues/352), [wal 51](https://github.com/rosedblabs/wal/issues/51)).

## Other uses

mangosim builds your code for `GOOS=wasip1 GOARCH=wasm` with a stock Go toolchain and runs every node in one process on the wazero WebAssembly runtime: no Docker, no C toolchain and no fork of the Go toolchain. Time, scheduling, the network and the disk belong to the simulator, so it can inject partitions, node kills and restarts, lost writes and disk errors, sweep thousands of seeds, and replay a failing seed's trace byte for byte.

- **Run the tests you already have.** `go test -exec 'mangosim exec'` runs each test of a package once per seed, unchanged, and a failing seed leaves a trace that `mangosim replay` re-runs to the same trace. With schedule exploration on, mangosim reproduced 3 documented upstream flaky tests, each with its own setting; most flakes we tried did not reproduce, and the [limits](https://escoza.com/mangosim/docs/guide/limits/) say why. See [`mangosim exec`](https://escoza.com/mangosim/docs/exec/) and [run your existing tests](https://escoza.com/mangosim/docs/guide/run-existing-tests/).
- **Test a service you write a scenario for.** `mangosim test` runs it with faults such as partitions, kills and restarts. See [test your service](https://escoza.com/mangosim/docs/guide/test-your-service/) and the [examples](https://escoza.com/mangosim/docs/examples/).

## Read on

- **Get started**: the [quick start](https://escoza.com/mangosim/docs/quickstart/) and the [examples](https://escoza.com/mangosim/docs/examples/).
- **Guide**: eleven chapters read in order, from [testing your own service](https://escoza.com/mangosim/docs/guide/test-your-service/) and [running your existing tests](https://escoza.com/mangosim/docs/guide/run-existing-tests/) to [testing a store with the crash kit](https://escoza.com/mangosim/docs/guide/crash-kit/).
- **Reference**: the [command line](https://escoza.com/mangosim/docs/cli/), [`mangosim exec`](https://escoza.com/mangosim/docs/exec/), [writing tests in Go](https://escoza.com/mangosim/docs/writing-tests/), [concepts](https://escoza.com/mangosim/docs/concepts/) and [compatibility](https://escoza.com/mangosim/docs/compatibility/).
- **Limits**: [what mangosim cannot tell you](https://escoza.com/mangosim/docs/guide/limits/): wasm is single-threaded, there is no cgo, and runs are slower than native.

## Contributing and security

[Contributing](https://escoza.com/mangosim/docs/developers/) says how to build mangosim, run the lint and the tests, and what a pull request needs. To report a vulnerability, see the [security policy](https://escoza.com/mangosim/docs/security/).

Apache-2.0.
