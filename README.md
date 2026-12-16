# mangosim: run your Go tests under a deterministic simulator

[![go test](https://img.shields.io/github/actions/workflow/status/escoza/mangosim/ci.yml?branch=main&label=go%20test)](https://github.com/escoza/mangosim/actions/workflows/ci.yml) [![Go Reference](https://pkg.go.dev/badge/go.escoza.com/mangosim.svg)](https://pkg.go.dev/go.escoza.com/mangosim) [![codecov](https://codecov.io/gh/escoza/mangosim/branch/main/graph/badge.svg)](https://codecov.io/gh/escoza/mangosim)

**Documentation: [escoza.com/mangosim](https://escoza.com/mangosim/).** Start with the [quick start](https://escoza.com/mangosim/docs/quickstart/), which takes you from install to a found, replayed and viewed bug. The same pages are in this repository under [`docs/`](docs/README.md).

Run your existing Go tests under mangosim, unchanged, and a failing seed leaves a trace that `mangosim replay` re-runs to the same trace: `go test -exec 'mangosim exec'` runs each test once per seed. In our census of the top 120 repos by stars among 246 candidate repos (distributed systems, databases, consensus, messaging, controllers), 73 run at least one existing test package unmodified under mangosim, and 62 have a package that passes (census of 2026-12-01). With schedule exploration on, it reproduced 3 documented upstream flaky tests, each with its own setting; most flakes we tried did not reproduce, and the [limits](https://escoza.com/mangosim/docs/guide/limits/) say why.

Pointed at other projects, it has found 13 bugs in 8 Go projects so far, each linked to the upstream issue or pull request that tracks it: badger ([2371](https://github.com/dgraph-io/badger/issues/2371), [2355](https://github.com/dgraph-io/badger/pull/2355)), bbolt ([1335](https://github.com/etcd-io/bbolt/issues/1335), [1311](https://github.com/etcd-io/bbolt/issues/1311), [1364](https://github.com/etcd-io/bbolt/issues/1364)), go-sqlite3 ([455](https://github.com/ncruces/go-sqlite3/issues/455), fixed), hashicorp/raft ([754](https://github.com/hashicorp/raft/issues/754)), nsq ([go-diskqueue 50](https://github.com/nsqio/go-diskqueue/issues/50)), nutsdb ([707](https://github.com/nutsdb/nutsdb/issues/707), [697](https://github.com/nutsdb/nutsdb/issues/697), the latter fixed), pebble ([6273](https://github.com/cockroachdb/pebble/issues/6273)) and rosedb ([352](https://github.com/rosedblabs/rosedb/issues/352), [wal 51](https://github.com/rosedblabs/wal/issues/51)).

mangosim builds your code for `GOOS=wasip1 GOARCH=wasm` with a stock Go toolchain and runs every node in one process on the wazero WebAssembly runtime: no Docker, no C toolchain and no fork of the Go toolchain. Time, scheduling, the network and the disk belong to the simulator, so it can inject partitions, node kills and restarts, lost writes and disk errors, sweep thousands of seeds, and replay a failing seed's trace byte for byte.

## Install and try it

You need Linux (amd64 or arm64) or macOS, and Go 1.26 or newer. Linux amd64 and arm64 are tested on every push, and macOS on each release tag ([platforms and Go versions](https://escoza.com/mangosim/docs/compatibility/#platforms-and-go-versions)). The module asks for Go 1.27.3, and `go` downloads it by itself without changing the Go you have installed. From a checkout of this repository, at its root (the directory that holds `go.mod`; the module path is `go.escoza.com/mangosim`):

```sh doccheck
go install ./cmd/mangosim
bin="$(go env GOBIN)"; export PATH="${bin:-$(go env GOPATH)/bin}:$PATH"
mangosim test ./examples/httpretry -seeds 1:50 -j 2
```

That puts the install directory first on `PATH`, then runs an HTTP payment service with a retrying client on 50 seeds. It should end with `0 violating` and exit code 0, which means "no violation reported", not proof that the service is correct. The [quick start](https://escoza.com/mangosim/docs/quickstart/) turns on a planted bug, finds it, replays it and views the trace, with the output of every step. To test an existing `*_test.go` suite instead, see [`mangosim exec`](https://escoza.com/mangosim/docs/exec/).

## Read on

- **Get started**: the [quick start](https://escoza.com/mangosim/docs/quickstart/) and the [examples](https://escoza.com/mangosim/docs/examples/).
- **Guide**: eleven chapters read in order, from [testing your own service](https://escoza.com/mangosim/docs/guide/test-your-service/) and [running your existing tests](https://escoza.com/mangosim/docs/guide/run-existing-tests/) to [testing a store with the crash kit](https://escoza.com/mangosim/docs/guide/crash-kit/).
- **Reference**: the [command line](https://escoza.com/mangosim/docs/cli/), [`mangosim exec`](https://escoza.com/mangosim/docs/exec/), [writing tests in Go](https://escoza.com/mangosim/docs/writing-tests/), [concepts](https://escoza.com/mangosim/docs/concepts/) and [compatibility](https://escoza.com/mangosim/docs/compatibility/).
- **Limits**: [what mangosim cannot tell you](https://escoza.com/mangosim/docs/guide/limits/): wasm is single-threaded, there is no cgo, and runs are slower than native.

## Contributing and security

[Contributing](https://escoza.com/mangosim/docs/developers/) says how to build mangosim, run the lint and the tests, and what a pull request needs. To report a vulnerability, see the [security policy](https://escoza.com/mangosim/docs/security/).

Apache-2.0.
