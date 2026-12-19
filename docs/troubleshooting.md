# Troubleshooting

Messages below are copied from runs on Go 1.27.3, Linux/amd64. Your paths will differ. For what runs under mangosim and what does not, start with [compatibility](compatibility.md).

## The guest does not build for wasip1

`mangosim build` builds a package (default `./...`) for `GOOS=wasip1 GOARCH=wasm`, the guest target. When that fails it lists every failing package, not only the first, with the failure class, the file and line, the import chain that pulls it in, a one-line fix, and a link to the section below. Exit codes: 0 builds, 1 diagnosed failures, 2 mangosim itself failed (no `go` tool, unreadable `go list` output, bad flags). `-v` adds the raw `go build` output at the end.

```
$ mangosim build ./badguest
mangosim: 1 package fails to build for GOOS=wasip1 GOARCH=wasm

[mmap] example.com/mine/badguest
  at:  badguest/main.go:7:17
  msg: undefined: syscall.Mmap
  msg: undefined: syscall.PROT_READ
  msg: undefined: syscall.MAP_SHARED
  fix: wasip1 has no mmap; use plain file reads and writes or memory, or guard the mmap code with //go:build !wasip1
  doc: https://github.com/escoza/mangosim/blob/main/docs/troubleshooting.md#mmap
compat: an overlay entry for go.etcd.io/bbolt exists (v1.5.0) but was not applied: -compat=false was given (first failing package: go.etcd.io/bbolt/internal/common)
compat: no overlay was applied: -compat=false was given
```

`sim.Run` (so `go test` and `mangosim test`) prints the same report when the guest build fails, instead of the compiler's output alone. `mangosim test -v` (or `MANGOSIM_BUILD_VERBOSE=1`) keeps the raw output underneath:

```
--- FAIL: TestBadGuest (0.12s)
    bad_test.go:11: mangosim: scenario "TestBadGuest": building guest "./guest" for wasip1: exit status 1
        mangosim: 1 package fails to build for GOOS=wasip1 GOARCH=wasm

        [mmap] go.escoza.com/mangosim/diag/testdata/testbad/guest
          at:  guest/main.go:7:17
          msg: undefined: syscall.Mmap
          ...
          doc: https://github.com/escoza/mangosim/blob/main/docs/troubleshooting.md#mmap

        (raw compiler output: set MANGOSIM_BUILD_VERBOSE=1, or run `mangosim build -v ./guest`)
```

How it works: `go list -e -deps -json` gives the load errors ("build constraints exclude all Go files") and the import graph; `go build` then compiles every package that loaded cleanly (with `-gcflags=-e`, all errors), because it compiles nothing while any package has a load error. A package that fails is blamed once per class. The class comes from the message (`undefined: syscall.Mmap` is mmap, `undefined: syscall.Flock` is flock, any other `undefined: syscall.X` or `unix.X` is syscall), then from a short table of modules whose failure is documented, then from whether `go list` with cgo on shows cgo files in the package. The build's own output blames what the cgo-off list cannot see: a package it loads only with cgo, and one it fails to load at all when cgo is on (a cgo-only dependency; see [cgo](#cgo)). Everything else is `other`. A root package or pattern that go cannot find is `pattern`, with go's message and no wasip1 advice. `go list` and `go build` run with stdout and stderr apart, so `go: downloading ...` lines on a cold module cache are kept (shown with `-v`) and never mixed into the JSON; the first run on a fresh machine gives the same report as the second. Packages that compile are scanned for `import "os/exec"` and for `net.ListenUDP`, `DialUDP`, `ListenMulticastUDP`, `ListenPacket` and `net.Dial("udp...")`; those are the two classes that build and fail at run time, so they are warnings, not failures.

### mmap

`syscall.Mmap` (and `PROT_*`, `MAP_*`, `Madvise`) do not exist on wasip1, and libraries that depend on mmap have no wasip1 files. bbolt v1.5.0 shows as `undefined array length MaxAllocSize or missing type constraint` in `go.etcd.io/bbolt/internal/common` (the compiler stops there, so the rest of its OS layer is never reached). `raft-boltdb` and `raft-wal` (which use bbolt) fail the same way. An mmap emulation that copies the file into a byte slice is neither coherent with later writes nor durable; an emulation of that kind is not a substitute. mangosim supports mmap through its host-side mapping registry instead (`host/MMAP.md`): your own code uses `go.escoza.com/mangosim/mmap` (`Map`, `Unmap`, `Sync`), and bbolt v1.5.0, boltdb/bolt v1.3.1 (and so raft-boltdb/v2) build through the `compat` overlay: `flags=$(go run ./compat/mkoverlay -modfile <your.mod> -o /tmp/ov)`, then `GOOS=wasip1 GOARCH=wasm go build $flags ...`. `github.com/edsrzf/mmap-go` (v1.0.0, v1.1.0, v1.2.0 and the commits ledisdb and prometheus pin) and `github.com/blevesearch/mmap-go` (v1.0.2 to v1.0.4 and v1.2.0) are covered the same way, for shared mappings of a file; a private (`COPY`) or anonymous (`ANON`) mapping is refused with EINVAL. A flush (`Flush`, `msync`) makes the whole file durable here, where Linux promises only the range you flush: a store that flushes one range and forgets another passes a crash test under mangosim and can still lose data on a real disk. Other mmap libraries still need a store without mmap behind your own interface, or an overlay entry in `compat`.

### flock

`syscall.Flock` and `LOCK_EX`/`LOCK_NB` do not exist in stock wasip1 Go (`undefined: syscall.Flock`, for example in etcd's `fileutil/lock_flock.go`). mangosim's `syscall` standard-library overlay set, which is in the default `-std` of `mangosim build -o` and `mangosim env`, adds them: `syscall.Flock` is the per-node flock table with Linux `flock(2)` semantics (`host/MMAP.md#flock`; a conflicting lock without `LOCK_NB` waits in virtual time, with it the call returns `syscall.EWOULDBLOCK`), so unmodified libraries that lock files (etcd `fileutil` of any version, gofrs/flock, nsq's dirlock) build. `mangosim/mmap.Flock` stays for code that wants to be explicit. `syscall.FcntlFlock` and `syscall.Flock_t` (byte-range locks, `F_GETLK`, `F_SETLK` and `F_SETLKW`) are in the same set. As on Linux, these locks belong to the process: in a test without child processes they never conflict, so two stores opened on one directory in the same test are not kept apart by them ([details](../host/MMAP.md#fcntl-locks)). `F_OFD_SETLK` locks, and `unix.FcntlFlock` of `golang.org/x/sys`, are not supported. The same set adds `EWOULDBLOCK`, `ForkLock`, `O_DIRECT`, `MSG_PEEK`, `MSG_DONTWAIT` and `RawSockaddrUnix` (compile-only), and `syscall.Statfs` and `syscall.UnixRights` as stubs the host sees: they return ENOSYS with an `unsupported syscall: statfs returns ENOSYS` trace line, and under `mangosim exec` the host ends the test at the call, which classifies `unsupported(syscall: statfs)` rather than fail. Round 3 of syscall coverage adds, in the same set: `O_NONBLOCK` and `O_NDELAY` (Linux's flag value; the wasip1 open ignores it, so a regular file opens as without it, as Linux's open(2) does), `Access` with `F_OK`, `R_OK`, `W_OK` and `X_OK` (a stat and the owner bits; `X_OK` passes only for a directory, `EINVAL` for a bit Linux does not know), `Getpgrp` (the caller's pid: the simulation has no process groups), and `Mkfifo` as a stub the host refuses the same way (`unsupported syscall: mkfifo returns ENOSYS`, nothing created). `unix.Mkfifo` of the x/sys overlay is the same refusal, and so is `unix.Linkat` with one `AT_FDCWD` and one opened directory (`unsupported xsys: linkat`: WASI's `path_link` has no working directory to name for that side, and `EBADF`, the answer handing it `-100` would give, is Linux's answer for a descriptor that is not open, which `AT_FDCWD` is not), and `unix.Link`, `unix.Linkat`, `unix.Chmod`, `unix.Fchmod`, `unix.SignalName`, `unix.SignalNum` and `unix.IoctlSetPointerInt` are covered there too ([details](../host/MMAP.md#xsysunix-overlay-compat-any-version)). A binary built with `-std fastpath,net,exec` (without the set) still fails to compile on these names. `mangosim build` without `-o` does not apply the overlay sets, so its check still lists these failures.

### cgo

Cross-compiling turns cgo off, so a file with `import "C"` is dropped. A package that is only cgo then reports `build constraints exclude all Go files`; a package with one cgo file and plain files that call into it reports `undefined: <helper>` (the report says which cgo files were dropped). cgo itself cannot work on wasm: with `CGO_ENABLED=1` the toolchain stops at `# runtime/cgo` / `cgo: unknown ptrSize for $GOARCH "wasm"` — a failure whose output names no package, because the module that pulled cgo in never got that far. The report names it: when the build ran cgo and failed without blaming a package, the blame goes to the cgo-only dependency (its only wasip1 files are cgo files), the message says the build ran with cgo on, and the fix is `set CGO_ENABLED=0 (or unset it): <importer> then builds without cgo and no longer imports <pkg>` — an importer that builds without cgo is named as the fallback, so a library that has one is never called replaceable. It doesn't find every one: a package that imports DataDog/zstd directly gets go's raw output, and you look for the cgo package among its imports yourself. When go fails the dependency's load instead (`package <root>` over a tab-indented `imports <dep>: build constraints exclude all Go files in <dir>`), the report blames the dependency with go's own line. DataDog/zstd v1.4.1 is the worked example: badger v2/v3 (2020-2021) import it from `y/zstd_cgo.go` behind `//go:build cgo`, so the build with cgo off takes the pure-Go `zstd_nocgo.go` path and never loads zstd, while the same build with `CGO_ENABLED=1` dies at `# runtime/cgo` and the report names zstd with the CGO_ENABLED=0 fix. Use a pure-Go library, or keep the cgo file behind `//go:build cgo` with a pure-Go fallback.

### noport

Not cgo: a package that is pure Go (or C transpiled to Go) but has files only for other operating systems. Every package under `modernc.org/` is listed here. `modernc.org/sqlite` v1.61.1 depends on `modernc.org/libc` and `modernc.org/memory`, which ship files only for linux, darwin, the BSDs, illumos and windows. v1.61.1 reports `build constraints exclude all Go files` for `libc/errno`, `limits`, `pthread`, `signal`, `stdio`, `sys/types`, `time` and `unistd`, and `undefined: pageSizeLog` in `modernc.org/memory`. `CGO_ENABLED` does not matter. For SQLite, switch to `github.com/ncruces/go-sqlite3` v0.36.0 or later (pure Go, builds for wasip1 unchanged; see [compat/X4.md](../compat/X4.md) for the build tag, journal mode and disk model).

### pattern

Not a wasip1 problem: `go list` could not find the package you named (a typo, a directory that does not exist, `./...` at a `go.work` root, an import with no module providing it). The message is go's own, unchanged; fix the path or `go.mod`. Exit code 1.

### syscall

Any other `undefined: syscall.<Name>` (epoll, `Sysinfo`, ...): only the calls WASI preview 1 offers exist, plus what the `syscall` set adds. Guard the call with a build tag or find a pure-Go path.

`undefined: unix.<Name>` means the `golang.org/x/sys/unix` overlay does not cover that symbol: the supported list, with which calls are real, emulated or host stubs, is [host/MMAP.md](../host/MMAP.md#xsysunix-overlay-compat-any-version) (summary in [compat/X7.md](../compat/X7.md#xsysunix-what-a-guest-gets)). A symbol that is in the list but ends a `mangosim exec` test as `unsupported(xsys: <name>)` is a host stub, not a missing symbol. The overlay applies to `mangosim build` and, through `eval "$(mangosim env)"`, to `go test -exec 'mangosim exec'`. Under a `go.work`, `mangosim env` sets the `go.work` aside with `GOWORK=off` when the module builds the same without it; when the workspace changes the build, no compat overlay is applied and stderr says why (`# mangosim env: compat overlay not applied: workspace mode (/path/to/go.work), which -modfile cannot be combined with; not set aside with GOWORK=off: ...`).

A `mmap`-class question this list has already confused: **`os.Link` (and `unix.Link`, `unix.Linkat`) always fails with `EXDEV` on the simulated disk** — `invalid cross-device link` — however the two paths are spelled, and whatever they name. The disk model holds no hard links: there is nothing the link could share, so the host's `path_link` answers as link(2) does across mounts, after Linux's own checks in their order (a missing source is `ENOENT`, an existing target `EEXIST`, a target whose parent is missing or not a directory `ENOENT` or `ENOTDIR`; a directory source is `EXDEV` too, because Linux's mount check comes before `vfs_link`'s `EPERM`). Nothing is created, the error is not a permission error and not `ErrUnsupported`, which is what a Pebble-style `LinkOrCopy` keys its copy fallback on (the trace line reads `link src dst ...: EXDEV (no hard links)`; `host` `TestLinkNotSupported` pins the whole shape). Write the copy path your store already has for `EXDEV`, and it takes it, as it would between two real mounts. A `unix.Linkat` with one `AT_FDCWD` and one opened directory does not reach `EXDEV`: it is refused (`unsupported xsys: linkat`), because the simulation has no working directory to name beside a descriptor; pass `AT_FDCWD` for both dirfds, or handle the refusal, whichever the caller already does.

### udp

Compiles for wasip1 and does not fail when it runs; it just never delivers to another node. The standard `net` package on wasip1 is an in-process fake (`net/net_fake.go`: "Fake networking for js/wasm and wasip1/wasm"), so a UDP socket is not connected to the simulator: a packet between two sockets of the same guest process arrives, and one to another process or node never does. In a one-node run, `net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127,0,0,1)})` returns no error, and so does `WriteToUDP` to another node's address; the packet never leaves the process. The failure is silent, and every seed would see total packet loss.

Inside one guest the fake delivers across wildcard binds as Linux does: a listener on no address, `0.0.0.0` or `[::]` receives what another socket sends to a loopback address of its port — the `127.0.0.1:port` that Go rewrites a wildcard dial to, included — and a socket bound to a wildcard address sends with `127.0.0.1` as its source (`::1` to a v6-only receiver), so a reply to the address `ReadFrom` reported arrives; Linux's kernel picks the source from the route and a wildcard address is never a peer. The slots are per family, as on Linux: a `udp4` wildcard and a `udp6` `[::]` one of one port bind side by side (the two-sockets dual-stack server), a dual-stack `[::]` bind holds both, and a v6-only listener hears no v4 send; a datagram to a non-loopback address — another node's, any foreign one — still arrives nowhere, and a wildcard sender's datagram to one carries no loopback source. The node's own address is no exception: the interfaces (`net.Interfaces`, `net.InterfaceAddrs`) list `lo` and `eth0` at the node's own `10.0.0.1` (`10.0.0.(X+1)` on node X), but a datagram to it is delivered only to a socket bound exactly to it (a listener on `10.0.0.1:0` answers a send to `10.0.0.1:port`); the wildcard fallback is a loopback one. Over TCP the simulated network routes the node's own address like any other, so a listener on `0.0.0.0` is reached by a dial to it, which is what a framework that advertises the address its interface walk picked (`ifaddrs` fixture, `TestExecIFAddrs`) does. A bind whose family's wildcard slot is held — another wildcard bind of that family, or a specific one a dual-stack `[::]` holder covers — is refused with `address already in use`, as `bind(2)` without `SO_REUSEADDR` refuses it (a wildcard bind beside specific binds of the port is accepted, as with `SO_REUSEADDR`, and the specific address is the one its packets reach). Closing the socket frees the port again (UDP has no TIME_WAIT). The `udpwild` fixture (`cmd/mangosim/testdata/exec/udpwild`, run by `TestExecUDPWild` and natively by `TestUDPWildNative`) holds each of these.

A send to an address with no socket still fails as it does on Linux with a closed port: a connected write answers `write udp ...: connection reset by peer` (Linux queues the ICMP port unreachable and fails the next call), and an unconnected send reports success and the datagram goes nowhere. Neither says why, so under `mangosim exec` each such send reports to the host (one `udp to <addr>: no socket` trace line per distinct address of the node), and a run that then stalls carries the cause in its verdict: a `timeout` record's reason ends `; N UDP datagrams to addresses with no socket (last <addr>)` ([exec](exec.md#each-test-seed)). The `udpnomatch` fixture (`cmd/mangosim/testdata/exec/udpnomatch`, run by `TestClosedPortIsReported`, `TestNoNoteWithoutAMiss`, `TestNoteCountPerSeed`, `TestNoNoteOnFail` and natively by `TestUdpNomatchNative`) holds the shapes.

The simulator has UDP, but only through `simnet.ListenPacket`, a `net.PacketConn` the guest opens itself; the standard `net` calls stay a fake, so these checks still apply to them:

- `mangosim build` prints UDP findings as warnings and still exits 0.
- `mangosim test` (and `sim.Run`) print them too, in the summary and in `mangosim-out/<scenario>/build-warnings.txt`, even when the guest builds.
- A guest whose **own module** calls UDP APIs (`net.ListenUDP`, `DialUDP`, `ListenMulticastUDP`, `ListenPacket`, `net.Dial("udp...")`) is **refused**: the sweep returns an error. Run it anyway with `mangosim test -allow-udp`, `Scenario.AllowUDP` or `MANGOSIM_ALLOW_UDP=1`.
- UDP found only in a dependency is a warning, never a refusal (hashicorp/raft pulls in go-metrics, whose statsd sink dials UDP when configured).
- Traces of a guest that uses UDP carry `"udp":"guest"` or `"udp":"deps"` in the trace header, so a finding from such a run can be discounted as possibly an artifact of the loss.

Use TCP through `simnet`, or put UDP behind your own transport interface (memberlist's `Transport`, a statsd client's writer, ...) and give the simulated build an implementation on `simnet.ListenPacket`; `adapters/memberlist/guest/transport.go` is a complete one. Datagram semantics there: on a quiet network every datagram arrives once, whole and in order per node pair; a datagram crossing a partition is lost (held partitions too), `Net.DropProb` and `Net.LossProb` lose it without a retransmission delay, `Net.UDPReorderProb` lets it overtake others, `Net.UDPDupProb` delivers it twice, an unbound port drops silently, and addresses are `10.0.0.(X+1):port` for node `X`.

### exec

Warning, not a failure: `os/exec` compiles for wasip1 and, in a build without mangosim's standard-library `exec` overlay, fails when it runs, usually as `exec: "echo": executable file not found in $PATH`. Build with the overlay (`eval "$(mangosim env)"` before `go test -exec 'mangosim exec'`; `mangosim build -o` applies it by default) and `exec.Command` runs a wasm child of the same node, including your own test binary as a helper process (`exec.Command(os.Args[0], "-test.run=TestHelperProcess")`).

A test binary that is itself not a wasm module (a native one, because the build lacked `GOOS=wasip1 GOARCH=wasm`) is refused first, with exit 2 and `not a wasm module; build with GOOS=wasip1 GOARCH=wasm, for example eval "$(mangosim env)"`, and no warning. A file that cannot be read keeps its own error.

What still cannot run is a program that is not a wasm module: a shell script from `testdata/`, or any other file on the simulated disk that is not wasm. `mangosim exec` classifies such a test `unsupported(exec: ./testdata/hello.sh)` (the host refuses the spawn and ends the guest; the name is the path the test passed). `git` and `docker` are not on the simulated disk at all, so running them fails with `executable file not found in $PATH`. Put the call behind an interface and stub it, or run that test natively. A test that runs `exec.LookPath("git")` and skips when it is missing still skips: the name is not on the simulated disk, so `LookPath` returns the stock `exec.ErrNotFound`.

A test that finds its fixtures with `runtime.Caller(0)` (or `go/build`, or `os.Executable`) fails under `eval "$(mangosim env)"`: `go test` builds with `-trimpath`, so the file name is module-relative (`example.com/mod/pkg/x_test.go`), not a directory on disk, and `filepath.Dir` of it does not exist. Open fixtures with a path relative to the package, such as `os.ReadFile("testdata/case.json")`: `go test` runs a test in its package directory, `mangosim exec` does too, and the module root around it is copied onto the simulated disk, so a file beside the package (`os.ReadFile("../testdata/case.json")`, a sibling package's fixture) is there too. What is still missing is anything above the module root (`$GOROOT/src/...`, another module of the checkout) and, when the module was over 256 MiB and the run warned that it mounted the package directory alone, everything outside the package. (The alternative is to build without `-trimpath`: put `-trimpath=false` in `GOFLAGS` after `eval "$(mangosim env)"`. Then the binary holds your checkout's path, `mangosim exec` warns, and the trace differs from another checkout's.)

If the `mangosim exec` report says `std overlay: none` with a hint, the test binary was built by a plain `go test` without the overlay.

### arch

A name the package uses is declared only in files for a list of processor types (`alloc_amd64.go`, `alloc_arm64.go`, or a `//go:build amd64 || arm64` line), and wasm is not in the list, so the wasip1 build leaves those files out and the compiler reports `undefined: <name>` (or `undefined array length <name>`). The native build takes the files in, which is how `mangosim check` tells this from a real compile error. Add a file for wasm, often a copy of the 64-bit one (wasm is 64-bit), or keep the package out of the simulated build.

### oshelper

A name the package uses is declared only in files for a list of operating systems (`terminal_linux.go`, `//go:build unix`), and wasip1 is not one of them; or every file of a package is such a file, so the import reports `build constraints exclude all Go files`. The native build takes the files in. Add a file for wasip1, often a copy of the generic or unix one, or keep the package out of the simulated build.

### vet

`go test` runs go vet on each package after it compiles and fails on a finding, with or without mangosim; `go test -c` prints the findings under a `# [<pkg>]` header. This is not a mangosim limit: a finding in the wasip1 build is a `mangosim: vet:` line, which exits 1 unless a limit makes it 3. A finding only the native build reaches (in a test file the wasip1 build leaves out, or in a package that does not compile for wasip1, since vet runs only after a package compiles) is a `mangosim: fails natively only:` line and decides no exit code. Fix the code it points at, or give `go test` `-vet=off`.

### other

The message did not match a known class. The usual cause is a package with no wasip1 files; check its build tags and its issue tracker.

### Examples from the libraries

Run from a module that imports them (the module in `diag/testdata/extmod` does). The paths are your module cache. By default `mangosim build` applies the compat overlay, and both bbolt and raftwal then build (exit 0; raftwal prints only the `[udp]` warning below). The two examples pass `-compat=false` to show what the libraries do without the overlay, and a failing build ends with `compat:` lines that say the overlay was not applied.

```
$ mangosim build -compat=false ./bbolt
mangosim: 1 package fails to build for GOOS=wasip1 GOARCH=wasm

[mmap] go.etcd.io/bbolt/internal/common
  at:  /home/user/go/pkg/mod/go.etcd.io/bbolt@v1.5.0/internal/common/unsafe.go:26:12
  msg: undefined array length MaxAllocSize or missing type constraint
  via: extfixtures/bbolt -> go.etcd.io/bbolt
  fix: bbolt needs mmap and flock, which wasip1 lacks; use a store without mmap (a file-based or in-memory log and stable store) in the simulated build
  doc: https://github.com/escoza/mangosim/blob/main/docs/troubleshooting.md#mmap
```

```
$ mangosim build -compat=false ./raftwal
mangosim: 2 packages fail to build for GOOS=wasip1 GOARCH=wasm

[flock] go.etcd.io/etcd/client/pkg/v3/fileutil
  at:  /home/user/go/pkg/mod/go.etcd.io/etcd/client/pkg/v3@v3.6.4/fileutil/lock_flock.go:30:19
  msg: undefined: syscall.Flock
  msg: undefined: syscall.LOCK_EX
  msg: undefined: syscall.LOCK_NB
  ... and 3 more
  via: extfixtures/raftwal -> github.com/hashicorp/raft-wal -> github.com/hashicorp/raft-wal/fs
  fix: wasip1 has no flock; a simulated node is one process, so drop the lock or guard it with //go:build !wasip1
  doc: https://github.com/escoza/mangosim/blob/main/docs/troubleshooting.md#flock

[mmap] go.etcd.io/bbolt/internal/common
  at:  /home/user/go/pkg/mod/go.etcd.io/bbolt@v1.5.0/internal/common/unsafe.go:26:12
  msg: undefined array length MaxAllocSize or missing type constraint
  via: extfixtures/raftwal -> github.com/hashicorp/raft-wal -> github.com/hashicorp/raft-wal/metadb -> go.etcd.io/bbolt
  fix: bbolt needs mmap and flock, which wasip1 lacks; use a store without mmap (a file-based or in-memory log and stable store) in the simulated build
  doc: https://github.com/escoza/mangosim/blob/main/docs/troubleshooting.md#mmap

mangosim: 1 warning: builds, but fails or does nothing useful when run

[udp] github.com/hashicorp/go-metrics
  at:  /home/user/go/pkg/mod/github.com/hashicorp/go-metrics@v0.7.0/statsd.go:191:14
  msg: calls net.Dial
  via: extfixtures/raftwal -> github.com/hashicorp/raft-wal -> github.com/hashicorp/raft
  fix: builds and does not fail, but Go's wasip1 net is an in-process fake: UDP packets from net.ListenUDP, DialUDP or net.Dial never reach another node; open the socket with simnet.ListenPacket (go.escoza.com/mangosim/simnet) behind a transport interface, or use TCP
  doc: https://github.com/escoza/mangosim/blob/main/docs/troubleshooting.md#udp
compat: an overlay entry for go.etcd.io/bbolt exists (v1.5.0) but was not applied: -compat=false was given (first failing package: go.etcd.io/bbolt/internal/common)
compat: an overlay entry for go.etcd.io/etcd/client/pkg/v3 exists (v3.6.4, v3.6.12) but was not applied: -compat=false was given (first failing package: go.etcd.io/etcd/client/pkg/v3/fileutil)
compat: no overlay was applied: -compat=false was given
```

`mangosim build ./sqlite` lists nine packages (eight under `modernc.org/libc` and `modernc.org/memory`), all `[noport]`, ending with the one fix line shown in the noport section.

To see the raw compiler output without mangosim, build the guest yourself:

```
GOOS=wasip1 GOARCH=wasm go build -o /dev/null ./guest
```

The line starting with `# ` names the package that failed. It can be a dependency of yours, not your own code.

If the guest compiles but fails at run time, the usual causes are:

- `os/exec`: `exec: "echo": executable file not found in $PATH`. The binary was built without the `exec` overlay (`eval "$(mangosim env)"`), or the program is not a wasm module (see [exec](#exec)).
- DNS and untied dials: `lookup example.com on [::1]:53: write udp ...: write: Connection reset by peer`, and the same for `net.Dial("tcp", "n0:8080")`. The standard `net` dialer does not reach the simulator. Use `simnet.Net{}.Dial` and node names `n0`, `n1`...; see [writing-tests.md](writing-tests.md#porting-a-service-the-dialer-and-listener-seam).
- A node that exits by itself shows up as `crashed (exit N)` when N is not 0 or 137. `panic` exits with 2.

## mangosim env says compat overlay not applied offline

On a machine with no network, `mangosim env` and `mangosim build` read the build list with `go list -m all`, which needs the `go.mod` of every module the module graph names — including those of a dependency's own requirements that nothing imports. A cache that holds only what `go build` and `go test` fetched has none of those, so the command failed with `go: module lookup disabled by GOPROXY=off` and the overlay was not applied at all, although the build itself needs none of them. compat now reads the modules from the packages the build needs instead: `go list -deps -test -e` of the build's own patterns, for wasip1 and for the platform the go command picks itself, and applies the overlay as anywhere else. One line on stderr says so: `# mangosim env: compat read the modules from the packages the build needs, because go list -m all failed: go: <module>@<version>: module lookup disabled by GOPROXY=off`.

What that costs: a module that `go.mod` requires but that no package of the build imports is overlaid only where `go list -m all` reads the build list (with the network, or a complete cache) — the packages listing cannot see it, and a module that no needed package comes from cannot matter to the build. `mangosim env` keys its compat directory by the way the build list was read and, where the packages listing read it, by the modules that listing found, so an overlay one way wrote is never served to a shell whose build list the other way reads, and adding an import (with `go.mod` unchanged) is another compat directory: the next eval applies the overlay to a build the listing sees with the new module in it. A shell whose eval predates the other way's eval keeps working until the next eval prunes its directory: an offline eval keeps the online key of the same build beside its own, and an online eval cannot know the offline key (it is the modules an offline listing found), so it prunes the offline directory and says so on stderr.

When even the listing fails — a module a needed package comes from is not in the cache at all, or a replace directive names a directory whose `go.mod` is broken — the note says both failures (the first line of each) and the way out: `# mangosim env: compat overlay not applied: go list -m all: exit status 1: go: <module>@<version>: module lookup disabled by GOPROXY=off; the packages the build needs do not read either: <reason>; run go mod download (or go mod vendor) once where there is a network and eval again`. Run `go mod download` (or `go mod vendor`) once where there is a network, then `eval "$(mangosim env)"` again. A vendored tree and a `go.work` behave offline exactly as online: the vendor tree is read from `vendor/modules.txt`, and a `go.work` whose build changes without it is still not set aside.

## `go test -exec 'mangosim exec'` stops at a compiler error

`go test` builds the test binary for wasip1 before `mangosim exec` runs, so a mangosim limit (a package with no wasip1 files, `syscall.Mmap`) reaches you as compiler text and `FAIL`, exit 1, the same as a typo. `mangosim check` (experimental) tells the two apart before the tests run. It builds the test binaries with the environment `mangosim env` prints for the directory, whether or not the shell evaluated it, so a passing check leaves the build cache warm for the `go test` that follows. Only when that build fails does it diagnose the failure and build the same packages natively:

```
$ mangosim check ./...
mangosim: unsupported: example.com/mine/store: mmap: undefined: syscall.Mmap at store/map.go:10:17 (your module): not a test failure; see https://github.com/escoza/mangosim/blob/main/docs/troubleshooting.md#mmap
$ echo $?
3
```

Exit 0: the test binaries build for wasip1. Exit 3: a wasip1 failure that the native build does not report at its file:line with its message, a mangosim limit, even beside a compile error; each line names the package, the [class](#the-guest-does-not-build-for-wasip1), the first message, whether the code is your module's or a dependency's, and the section to read. Exit 1: every wasip1 failure is a native error too at the same file:line and with the same message, a compile error (`mangosim: compile error: <pkg>: <message>: also fails for linux/amd64, so this is not a mangosim limit`), a go vet finding (`mangosim: vet:`, see [vet](#vet)), or a package or pattern that was not found (`mangosim check ./typo`). Each message of a failure is judged by its own file:line and message, never by its package, so a package can hold a limit and an error at once. A native error no wasip1 failure is gets a `mangosim: fails natively only:` line and decides no exit code. Exit 2: mangosim could not tell (no `go` tool, a build that failed without naming a package, unless every wasip1 failure is a pattern not found, a native build that fails in a failing package with no error line to compare or that stops early there at a `syntax error` or `too many errors` or never compiles it (a compile error in a package it imports, or `[setup failed]` on its package or on every target that imports it), an interrupt, bad flags); 2 wins over 3, and 3 over 1. `MANGOSIM_UNSUPPORTED_OK` does not change the code: it excuses tests that ran, and a build that failed ran none. `-v` adds the grouped report and the raw output of both builds, `-x` prints the environment and the commands first, and `-tags` and `-modfile` go to both builds.

## `go test -exec 'mangosim exec'` refuses: the mangosim env of this shell is for another module

```
$ cd /src/b && go test -count=1 -exec 'mangosim exec' .
mangosim exec: the mangosim env of this shell is for /src/a/go.mod, not for /src/b/go.mod: rerun eval "$(mangosim env)"
FAIL	xsysmod	0.010s
FAIL
```

This shell ran `eval "$(mangosim env)"` in one module (`/src/a`, module path `xsysmod`) and `go test` in another (`/src/b`, module path `example.com/b`). The output is from such a run, with the two directories shortened to `/src/a` and `/src/b`. The `GOFLAGS` the eval exported carry the first module's `-modfile` and overlays, so `go test` builds the second module's package as a package of the first one: that is why the `FAIL` line names `xsysmod`, the path of the module the eval was made in, and the run would say nothing about the module you meant to test. `mangosim exec` refuses the binary before any seed runs or any file is written (its exit 2, which `go test` reports as `FAIL` and exit 1).

The fix is in the message: rerun `eval "$(mangosim env)"` in the module you test, in this shell or a new one. The eval replaces what the earlier one exported. A test of a package outside the main module is not refused from any module's shell: a standard-library package (`go test -exec 'mangosim exec' unicode/utf16`), or a dependency's. When the second path is a directory followed by `(no go.mod above it)`, `go test` ran in a directory outside every module, so no eval was made for it.

A shell whose `GOFLAGS` carry a file of a mangosim env (its `-modfile`, or the `-overlay` of an env that wrote no modfile: a vendor tree, the module under test alone) but not the variable `MANGOSIM_ENV_GOMOD`, which names the module that overlay is for, is refused the same way, with this line (the path is the file's, here the `-modfile` an eval in `/src/a` exports; an overlay-only env names `-overlay=.../compat-<key>/overlay.json`). In another checkout of the same module the keys of such an overlay name the first checkout's files, which `go test` there misses: the run would build without the overlay and report it:

```
mangosim exec: the GOFLAGS of this shell carry the -modfile /src/a/.mangosim/compat-<key>/mangosim.mod of a mangosim env, but not the module it is for (MANGOSIM_ENV_GOMOD is unset or empty): rerun eval "$(mangosim env)"
```

The eval was made by a mangosim older than the variable (a shell left open across an upgrade), or `GOFLAGS` were copied to another shell without it. The fix is the same: rerun `eval "$(mangosim env)"` in the module you test.

`mangosim replay` and `mangosim shrink` run a recorded binary, not one built in this shell, and are not refused this way.

## `go test -exec 'mangosim exec'` passes, and warns of no mangosim env

```
$ cd /src/b && go test -exec 'mangosim exec' ./...
ok  	example.com/b	2.006s
```

`ok`, and no warning in sight — because `go test` shows the `-exec` tool's stderr only for a package that fails (or with `-test.v`). The warning is there, in `report.md`'s directory mate and on the stderr a failing run would have printed:

```
mangosim exec: warning: this shell shows no mangosim env (no eval "$(mangosim env)"), so this binary was built without the standard-library overlays and any module compat overlay, and the run goes ahead without them: run eval "$(mangosim env)" in this shell, then re-run go test
```

This shell never ran `eval "$(mangosim env)"` (an eval that did, with any `-std`, exports `MANGOSIM_ENV_GOFLAGS` and is not warned about): `go test` built the binary with the stock module graph, so the guest ran on wasip1's own `net`, sha256 and syscalls instead of the simulated ones (the report's `std overlay:` line says `none`, its `compat overlay:` line `none`), and the binary has no `-trimpath`, so its traces hold the checkout's path. The run still goes ahead — a module whose tests need none of the overlays passes — which is why nothing forced the step earlier. The fix is the line's: run `eval "$(mangosim env)"` in this shell, then re-run `go test`. A `-test.list` run prints no such warning: it runs no test, so no overlay is missed.

## A `MANGOSIM_` setting does nothing under `mangosim exec`

```
mangosim exec: warning: MANGOSIM_YIELD has no effect under mangosim exec (build the guest with the sched standard-library set and set MANGOSIM_SCHED instead; see "Schedule exploration" in docs/concepts.md)
```

`mangosim exec` reads its options from the environment alone (there is no command line to carry them), so a variable it does not use would otherwise be silent. At the start of a run it prints one stderr line per `MANGOSIM_` name in its environment that it does not use: `has no effect under mangosim exec` for a setting of another command (`MANGOSIM_YIELD` belongs to `mangosim` and `mangosim sweep`, whose guests were built with the `yield` set; an exec run orders goroutines with the `sched` set and `MANGOSIM_SCHED` instead), and `unknown setting` for any other unused name, with a `did you mean` naming the nearest setting of this command when it is strictly nearer than every other and within two edits of it (`MANGOSIM_SEED=1:200` meant `MANGOSIM_SEEDS`; the lab probe's own `MANGOSIM_SEED` is the near miss that names the rule). Nothing else changes: the same seeds classify the same way, and the exit code, the report and the trace hashes are the run's. At most five lines print, then one line with the count of the rest, once per process, never once per seed. The variables `mangosim env` exports and the ones `mangosim shrink` and `mangosim replay` set for their own children are never named ([settings this command ignores](exec.md#settings-this-command-ignores)). Under `go test`, remember that the `-exec` tool's stderr shows only when the package fails or `-test.v` is on.

## A replay is refused

```
mangosim: refusing to replay .../fail/11/trace.txt (seed 11): the build differs from the one that wrote it
      guest_sha256: trace has 81a9814b..., this build has 6a801ed9...
```

This is by design: the seed is a key for one (guest, host, Go) triple (see [concepts](concepts.md#what-a-seed-covers)). The message names which field differs:

- **guest_sha256**: you changed your service, a dependency, or the `simnet` package since the trace was written. That is expected after a bug fix, and it is how you know the old seed no longer applies. To replay the old failure, check out the old commit. For an `exec` trace the refusal ends with a command that runs the same seed on the code as it is now; see [add log lines to a failing seed](guide/05-replay.md#add-log-lines-to-a-failing-seed).
- **host** (a warning, not a refusal, unless you pass `-strict-host`): the replay runs anyway and says whether the trace still came out identical. If it does not, the message reads "trace DIFFERS ... host changed from X to Y, so this may be a mangosim behaviour change, not your bug ... NOT REPRODUCED" and `mangosim replay` exits 3; replay with the mangosim that wrote the trace to tell the two apart. For a `go test` run, the test binary changed. Editing the test file, changing a flag in `Scenario`, or updating any package the test imports changes it. For `mangosim raftsim` or `mangosim sweep` traces, the `mangosim` or `raftsim` binary is a different git revision or is `+dirty` (any uncommitted change, including an untracked file, when built with vcs stamping on). `go run` does not stamp a revision; use `go build`/`go install`.
- **go**: a different Go toolchain version built the host. Also a warning, handled like host.

When the host changed and the trace is still identical, the report says "trace identical (the system did the same thing); violations above come from this mangosim's checks and were not compared with the recording", and never "reproduced" or "as recorded": the checks run in the host and the trace header records no verdict, so a changed `Scenario.Check` (or a mangosim with different built-in checks) can report a violation the recording never had. Exit codes are unchanged (1 if this run violates). Replay with the mangosim that wrote the trace for a verdict that is comparable. `mangosim exec` traces (`exec:` target, report bundles and `mangosim shrink -exec`) still refuse a different release or revision and any Go toolchain difference, but when the host identity cannot be checked (for example, an `exe:...` binary digest or `unknown`) they warn once on stderr and go ahead, appending a note to the verdict line; `-strict-host` on `mangosim replay` refuses those too.

`go test` can only exit 0 or 1, so a refused `go test` replay exits 1 like a reproduced failure; the message says which ("replay REFUSED" or "replay REPRODUCED the failure"). `mangosim replay <trace>` tells them apart by exit code, for raft traces and for `sim.Run` traces (it runs the trace's go test command for you): 0 reproduced with no violations, 1 reproduced with violations (the normal result for a failing seed), 2 refused or could not run, 3 DIFFERS.

If you see `trace has no "# mangosim-trace-header" header line (the trace was written by an older mangosim, before traces had a header)`, the file is a trace from an old tool and cannot be checked against a build.

A `mangosim exec` trace replays from any checkout of the same module, if the test binary was built with `-trimpath` (what `mangosim env` sets; the trace header then has `guest_dir`). `mangosim replay -dir DIR` (and `mangosim shrink -exec -dir DIR`) names the package directory to mount, alone: it is accepted only when its mount sha256 is the trace's, and a wrong or missing one is refused (exit 2) naming the flag, never replaced by the recorded directory. When the trace header says `mount: module` (the module root was mounted), the module around the given package directory is what is mounted, so a copy of the package alone, without its module's `go.mod`, is refused as `not the recorded module <path>`. Without `-dir`, `mangosim replay` looks for the package directory in the module around the working directory, then the one around the trace file, at the recorded module-relative path, and takes the time zone database from the current `$ZONEINFO` or `$GOROOT` (time reads `$ZONEINFO` as a zip with stored (uncompressed) entries only, so a `$ZONEINFO` that names a readable file time cannot read as a zip database — not a zip archive, bytes before or after it, an archive comment, a compressed entry, a zip64 entry, a local header that disagrees with the central directory — would leave the guest with no zones: `mangosim exec` refuses it (`is not a zip time zone database`, or the matching entry message), and replay skips it and tries the recorded database). When the header records a time zone database (`zoneinfo_sha256`) and a file named `zoneinfo` sits next to the trace, that file is tried first, before the current `$ZONEINFO` or `$GOROOT`: so `mangosim replay -wasm <bundle>/test.wasm <bundle>/trace.txt` on a report bundle's own files takes the bundle's database, as `mangosim replay <bundle>` does. The mount hash still decides for every candidate, so an edited `zoneinfo` is refused like any other changed database. `mangosim shrink -exec` and `mangosim report` refuse a bundle's `trace.txt` (exit 2, nothing written): its header names no test binary. It refuses with `package ... is not in the current checkout` when there is none, and with `... changed since the run` when the files differ (the mount hash). A trace from a binary built without `-trimpath` records no `guest_dir`, so its replay runs from the recorded directory, or from what `-dir` names, alone — the checkout is not searched, whatever the header's `mount` says.

When no test binary has the trace's `guest_sha256` — the out directory's copy and the recorded path are both gone — the replay, `mangosim shrink -exec` and `mangosim report` build the binary again instead of refusing, and take it only when its sha256 is the trace's: `go test -count=1 -vet=off -exec '<mangosim> exec-copy' .` in each package directory above that exists (the recorded directory first, then the module around the working directory and the one around the trace file), under the environment `mangosim env` leaves in force there, or, with none, what `mangosim env` computes by default (with the `sched` set, or without the compat overlays, when the trace records that). A match prints one line on stderr (`rebuilt the test binary from <dir>: its sha256 matches the trace`) and the command goes on exactly as with the saved binary. A rebuilt binary whose sha256 differs is refused (exit 2) like a changed build, with every binary and build tried, and the refusal then names what to check: the trace's commit, the Go version, the `-std` list of `mangosim env`, a recording made from a `go test -c` binary, and the build flags — a recording made with `-tags` or other flags rebuilds to the same bytes only with those flags in `GOFLAGS`, as `eval "$(mangosim env)"` keeps them (`-wasm <the test binary>` is the other way out). A build that fails is refused with its first error line. `-no-build` turns the rebuild off and gives the refusal as before the rebuild existed.

```
mangosim replay: refusing to replay .../classify/rep/trace.txt: it is inside the package directory .../classify, which mangosim exec copies onto the simulated disk, so its own files change the mount; move it (a bundle: its whole directory) outside .../classify or under a mangosim-out directory; tried:
```

A bundle (or a trace) copied into the package directory becomes part of that directory's snapshot, so the mount it is checked against is never the recorded one. Move the bundle's whole directory out of the package directory, or under a `mangosim-out` directory, which the snapshot skips. Remove it from the package directory too: while it is there, every later `mangosim exec` run mounts it, and those runs' traces replay on no other checkout.

## The first run is slow

Two caches are involved.

1. **Go's build cache** holds the compiled standard library for wasip1. On a machine that has never built for wasip1 the first guest build is much slower than the next ones, which come from the cache. It is the same effect as the first `go build` of any project.
2. **The wazero compile.** The simulator compiles the guest's wasm to machine code once per process. For a small guest such as `httpretry` a `go test` process that runs one seed spends most of its time on this step and the guest build. `sim.Run` compiles once per test process and reuses it for every seed in that process, but a new `go test` process compiles again.

What to do:

- Run many seeds per process (a larger `-seeds` range) rather than many processes with one seed each.
- `sim.Run` keeps the compiled guest in a persistent cache, so only the first `go test` process pays the compile. The default is `<os.UserCacheDir()>/mangosim/wazero` (`~/.cache/mangosim/wazero` on Linux). Set `MANGOSIM_CACHE=dir` (or `mangosim test -cache dir`) to move it, or `MANGOSIM_CACHE=off` to turn it off. For `mangosim replay` and `mangosim raftsim` there is `-cache DIR`, which cuts a single raft replay from about 6 s to about 1.5 s.

## A run hangs or times out

wasm has no preemption. A goroutine that loops without ever calling anything that yields (`for !flag.Load() {}`) takes the whole node, and so the simulator, with it. Worse, it can hang the **whole process**: Go's garbage collector must stop every goroutine ("stop the world"), and it cannot interrupt one that is executing wazero's machine code, so the next GC waits forever.

`sim.Run` (and `sim.Sweep`) compile the guest with wazero's termination checks: every wasm loop calls into Go, which both lets the GC interrupt it and lets `Scenario.Timeout` (default 60 s of wall time) stop it. A seed that runs past the timeout is stopped, even if it spins before its first yield, and listed as errored:

```
seed 1 errored: timeout: seed 1 did not finish within 3s of wall time and was stopped (a guest spinning without yielding?): host: run stopped before it finished after 3.008s of wall time (virtual 0s, 1 steps): context deadline exceeded
```

That is a guest that spins at once, `Timeout: 3 * time.Second`, seeds 1:2 at `-j 2`: `go test` exited 1 after 5 s. Things to know:

- A timeout says nothing about your invariants. It is listed as errored, never as clean or violating.
- The checks cost guest speed: 1.5-1.9x (the kv example 1.52x, raft 1.87x). This cost applies only to `sim.Run` and `sim.Sweep`.
- Without the checks a busy-looping guest still hangs the process. That covers `Timeout: -1` (which turns them off), `mangosim raftsim`, `mangosim sweep` and `mangosim bench`. Stop those with `timeout` or Ctrl-C.
- `mangosim sweep` stops a seed after `-seed-timeout` of wall time (default 10m0s, `0` = off) and records it as errored with a reason starting `wall limit:`; the sweep goes on. The check runs between scheduler steps, so it is free but a guest that does not yield is not bounded by it. With `-seed-timeout-preempt` the limit is enforced with the termination checks above (1.5-1.9x slower), so it stops a spinning guest too; its reason then starts with `timeout:`.

Finding the loop: it is a loop with no function call that parks, in any code the node runs, including a library. Add a `time.Sleep(0)`, a channel receive or a `runtime.Gosched()` in the loop, or restructure it to wait on a channel or `sync.Cond`.

A loop that polls `time.Now()` or waits for a TTL or deadline to pass (`for time.Since(start) < ttl {}`) never ends, because virtual time is frozen while a node runs. Set `MANGOSIM_CLOCK_CHARGE=1us` (`mangosim exec`; `-clockcharge 1us` for `mangosim` and `mangosim raftsim`; `c.ClockCharge = time.Microsecond` in `Tune` for `sim.Run`, which is `host.Config.ClockCharge`): every clock read then advances that node's own clock by a seeded amount of about 1 us on average, so the loop reaches its deadline. It is off by default, per node, and recorded in the trace header, so replays use it; see [concepts](concepts.md#virtual-time).

## A test with many sleeping goroutines dies with `invalid runtime symbol table`

A test that starts tens of thousands of goroutines, each in `time.Sleep` (a goroutine-pool load test that submits 100000 tasks, each sleeping 10 ms), can end under `mangosim exec` with a Go runtime crash instead of a test result:

```
fatal error: invalid runtime symbol table

runtime stack:
runtime.throw({0xa2eb, 0x1c})
...
runtime.resetForSleep(0x106f81c0, 0x0)
runtime.park_m(0x106f81c0)
runtime.mcall(0x3a02a8)
runtime: g 0: unexpected return pc for internal/runtime/atomic.(*Uint64).Store called from 0x3a02a800
```

The crash is a Go runtime bug on wasm, not a bug in your test, and it also happens under a plain wasm runtime (we reproduced it on stock wazero with no mangosim). When the memory profiler samples an allocation made while a goroutine parks, the stack unwinder can read that goroutine's address as a code address. It only does so when the live heap is roughly 256-400 MB, so that goroutine structs sit at addresses that look like code.

What brings a test into that range here is virtual time. Under `mangosim exec`, virtual time does not move while a node runs, so no sleep can expire while the test is still starting goroutines. Every sleeper stays alive: a 100000-iteration loop of 10 ms sleepers had a peak of 100000 live sleepers (34864 under plain wazero, where real time drains them as the loop runs), and the heap grows into the range above.

Two workarounds, each 3 of 3 seeds passing on the test that crashed:

- `MANGOSIM_CLOCK_CHARGE=1us`: every clock read advances the node's clock a little, so sleeps expire while the loop runs and fewer goroutines are alive at once. See [virtual time](concepts.md#virtual-time).
- `runtime.MemProfileRate = 0` in the test package's `init`, which turns the memory profiler off, so nothing samples the allocation:

```go
func init() { runtime.MemProfileRate = 0 }
```

`GODEBUG=memprofilerate=0` does not help: `mangosim exec` does not pass `GODEBUG` (or any other variable of your shell) to the guest.

## go test kills the run: ran too long

`go test -exec 'mangosim exec'` without `-timeout 0` can end like this, with no `mangosim exec:` summary and no `report.md`:

```
SIGQUIT: quit
goroutine 0 gp=... [idle]:
...
*** Test killed with quit: ran too long (1m2s).
FAIL	go.escoza.com/mangosim/examples/flaky	62.110s
```

That is not a mangosim crash. `go test` gives the whole package run one limit, `-timeout` (10 minutes by default), and kills the `-exec` program one minute after it with SIGQUIT, which prints the goroutines of the process running the guests: on Linux that is the worker `mangosim exec` started (it gets the SIGQUIT forwarded and dumps, the running guest's goroutines included), and `mangosim exec` then exits 2. `mangosim exec` runs every test once per seed inside that limit, so a large package or a long `MANGOSIM_SEEDS` range passes it (that run was `MANGOSIM_SEEDS=1:3000` with `-timeout 2s`). The seeds that finished are lost, because the report is written after the last seed. Add `-timeout 0`, as `mangosim test` does:

```
MANGOSIM_SEEDS=1:3000 go test -count=1 -timeout 0 -exec 'mangosim exec' -run '^TestFetch$' ./examples/flaky
```

`MANGOSIM_TIMEOUT` (default `60s`) still bounds each seed, so a seed that hangs is stopped and classed `timeout`.

## Non-determinism reports

The check: the replay re-runs the seed and compares the new trace with the one in the file. If they differ you get:

```
mangosim: replay of seed 1 DIFFERS from .../mangosim-out/TestNondet/fail/1/trace.txt (trace sha256 70719390..., file says ba3ba6ac...): the run is not deterministic
```

(exit 1, like every failed `go test`). The build matched (the header check passed) and yet the run changed, so something other than the seed influences it. Check these, in this order:

1. **Host-side code that depends on the world.** `Scenario.Args`, `Tune`, and anything they call run on the host. The message above came from `Args` that passed `time.Now().UnixNano()` to the guest. Wall-clock time, `os.Getenv`, a global counter, or a map iteration used to build `Args` all change the guest's input. Make them functions of `id` only.
2. **State shared between runs in one process.** Runs of different seeds in the same `go test` process share your test package's globals. A cache or counter updated by `Args`, `Tune` or a check carries from one seed to the next, so the same seed can give different results depending on what ran before it.
3. **The guest reads something the simulator does not own.** Everything it can see through WASI is virtual: clocks, randomness, network, disk. Files outside `/` and the environment are not available. If a guest still varies, it is probably shared host state as in point 2.
4. **`WallClockLeak`** in `host.Config` makes the clock follow real time. It exists for benchmarks and breaks determinism; do not set it in `Tune`.

A non-reproducing failure found in the sweep (the same seed passes on re-run) is the same signal. Do not trust a replay that "DIFFERS"; fix the cause first. The project's own check is that the same seed gives the same trace hash across processes, `GOMAXPROCS` values and machines; to test yours, run the same seed twice in separate processes and compare `trace_sha256` in the headers of the two trace files (lines after the first, `tail -n +2 trace.txt | sha256sum`).

## Other

- **`go: updates to go.mod needed; to update it: go mod tidy`**: run `go mod tidy` after adding the `replace` for `mangosim`.
- **`[setup failed]` with `missing go.sum entry`** (for example for `github.com/tetratelabs/wazero`): the test directory's `go.sum` lacks the module; run `go mod tidy` there.
- **`signal: killed` in a many-seed `mangosim exec` run**: most likely the kernel's out-of-memory killer. Lower `MANGOSIM_J` (parallel runs, each with its own simulated guest); see [exec](exec.md#the-settings-you-will-use).
- **`mangosim: go test failed (exit N) before any scenario sweep finished`**: `go test` itself failed before any scenario's sweep wrote its `shard.json` (a sweep that started and was cut short, by a kill or a timeout, lands here too): a compile error, a Go older than `go.mod` asks for (`go: go.mod requires go >= ...`), a bad `go test` flag, or a test that failed first. Its output is above this line.
- **`mangosim: no scenario sweeps ran (a test must call sim.Run)`**: `go test` passed, and the package you named has no test that reaches `sim.Run`.
- **Results from an earlier sweep in the summary.** `mangosim test` lists every scenario directory in `mangosim-out` that finished during this run's window. A leftover from a previous run of another scenario can appear; delete `mangosim-out` to start clean.

## `mangosim exec` shows `net: in-guest fake, no faults`

This is a note about one test binary, not an error. The report header (`report.md`, the line after the title) says `net: simnet` when the binary's standard `net` package reaches the simulated network and `net: in-guest fake, no faults` when it does not. mangosim reads it off the compiled program: it prints `simnet` exactly when the wasm imports `mangosim.sock_name`, the host socket call that the `net` overlay's `net` package adds, and only a program that uses stock `net.Listen`/`net.Dial` TCP links that code in. Without the import, `net` talks to Go's own fake network on wasip1, nothing reaches the host, and no `MANGOSIM_FAULTS=net` fault (partition, message loss) has anything to land on. Only sockets from `simnet` reach the host in that case.

The `std overlay:` line below it tells the two causes apart:

- `std overlay: none`: the test binary was built by a plain `go test`, without the overlay. If the program uses stock `net`, this is the problem. Build with it: `eval "$(mangosim env)" && go test -exec 'mangosim exec' ./...` (`mangosim env -std none` prints `GOOS`, `GOARCH` and `GOFLAGS` with no standard-library overlay, plus the compat overlay's flags unless you also pass `-compat none`; `mangosim build -o x.wasm -std fastpath,net pkg` for a guest). A toolchain whose `net` files the overlay does not know is refused with the file and its sha256; one where a pinned file does not exist (a Go that moved or dropped it) is refused the same way, naming the file, and `mangosim env` then adds a line naming the Go versions the overlays know. Use `-std fastpath` or `-std none` there. Any other read error (a permission error, a directory) keeps its own text.
- `std overlay: fastpath,syscall` or another list without `net`: the overlay is applied, and the program simply does not use stock `net` TCP: it has no network (as `examples/flaky`, which prints this line even under `eval "$(mangosim env)"`), or it talks only through `simnet`. The line is then correct and there is nothing to fix.

If you asked for network faults and the line says `in-guest fake, no faults`, treat the run as having covered no stock-`net` faults, whatever the exit code says.

## A test passes natively but `stable-fail`s under `mangosim exec`

Don't set the test aside yet. First read the failing check. A common reason is that simulated time is not wall time: the clock stands still while code runs, and one clock read is only one `MANGOSIM_CLOCK_STEP` (1ns, the exec default) later than the one before, so two events that plain Go puts some milliseconds apart can land a nanosecond apart — inside one millisecond, so a name cut from the clock cannot tell them. That leads to two kinds of failure:

- **A real bug that is rare natively.** The code breaks when two events share a timestamp, for example when it names a file after the current millisecond and two files are written close together. Plain Go hits that only when both fall in the same millisecond.
- **A test that expects time to pass.** The test asks that a sleep took strictly longer than its duration, or that two clock reads differ. The code under test is fine.

For the first kind, a few native passes prove little: a test that fails one time in three still passes three runs in a row about 30% of the time. Run it a few hundred times natively. When faults are off, the summary prints the command:

```text
mangosim exec:     native: cd /home/you/mangosim/examples/boundary && env -u GOOS -u GOARCH -u GOFLAGS go test -count=300 -timeout 0 -run '^TestSleepOvershoots$' .
```

[`MANGOSIM_NATIVE=300`](exec.md#experimental-settings) makes `mangosim exec` do these runs itself, for at most 2 minutes per test, and print `native: failed 0 of 300 runs`. Zero failures doesn't prove the bug can't happen natively. If it never fails, write a plain Go test that makes the two events coincide, and see whether the code breaks.

The first kind can also be something only the simulator does: two clock reads one read apart are 1ns apart at the default (the step), so names made from nanoseconds never match. Under `mangosim exec` each disk call also takes virtual time by default (a write 8us, a metadata call such as the create 2us; `MANGOSIM_WRITE_LAT`, `MANGOSIM_OP_LAT`), so a store that creates and writes a file under each microsecond name gets a new name each time, as plain Go does ([examples/usname](../examples/usname) measures it); with both set to `0` (the frozen-disk run of releases before this default) two microsecond names usually match. Names cut from microseconds with no disk call between the reads, and names cut from milliseconds, usually still match, while plain Go normally gives two files different names, since writing the first one takes longer than that. A test that still meets a taken name with the defaults on is more likely a real collision. `MANGOSIM_CLOCK_CHARGE=100us` (experimental, off by default) makes each clock read move the node's own clock by an amount drawn from the seed, between 1 ns and 200 µs, so two microsecond names rarely match. Millisecond names usually still do. If the test then passes, readings too close together are the likely cause; whether they can happen natively is still yours to judge.

If neither kind fits, the cause may be [a limit of the simulator](guide/09-limits.md).

The second kind is a strict comparison at a boundary. Natively `time.Sleep(d)` returns a little after its deadline (scheduler overshoot), so `time.Now()` is strictly after `start.Add(d)`; two reads with a thousand reads between them are strictly apart — under the exec default at least 1000ns apart; a file rewritten later stats a later mtime. At the exec default each of those holds the same way — one read is later than the one before — and the strict tests pass on every seed (measured on [examples/boundary](../examples/boundary), whose five tests are these forms). With the step off (`MANGOSIM_CLOCK_STEP=0`: matching a trace recorded before the default, or a run beside the host commands, which leave the step and the disk-call latencies off) the virtual clock reads the same twice while the guest computes, it is exactly on the sleep's deadline when the sleep returns, so `time.Now().After(start.Add(d))` is false, and a strict "the sleep overshot" check fails on every seed. The two-readings and two-spans forms fail the same way with only the step off: no disk call separates their readings, so nothing moves the clock between them. The rewritten-file form does not — its rewrite is a write, and the exec default gives a write 8us of latency (`MANGOSIM_WRITE_LAT`, the taken-names entry above), which moves the clock across the rewrite, so with only the step off the second mtime is later and a strict check still passes; that form needs the disk frozen too (`MANGOSIM_WRITE_LAT=0 MANGOSIM_OP_LAT=0`), which is how [examples/boundary](../examples/boundary)'s own step-off run sets it. `TestSleepOvershoots` in [examples/boundary](../examples/boundary) is an 8-line test of the sleep form, run both ways in the shell `eval "$(mangosim env)"` set up:

```sh
$ env -u GOOS -u GOARCH -u GOFLAGS go test -count=3 -run '^TestSleep' ./examples/boundary
ok  	go.escoza.com/mangosim/examples/boundary	0.204s
$ MANGOSIM_CLOCK_STEP=0 MANGOSIM_SEEDS=1:5 go test -count=1 -exec 'mangosim exec' -run '^TestSleep' ./examples/boundary
=== RUN   TestSleepOvershoots
    boundary_test.go:24: time.Sleep(100ms) returned at exactly start+100ms
--- FAIL: TestSleepOvershoots (0.10s)
mangosim exec: go.escoza.com/mangosim/examples/boundary: 2 tests x seeds 1:5 (faults none): 1 stable-fail, 1 stable-pass
mangosim exec:   stable-fail   TestSleepOvershoots failing seeds [1 2 3 4 5]
mangosim exec:     replay: mangosim replay /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/boundary/TestSleepOvershoots/1/trace.txt
mangosim exec:     view:   mangosim view /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/boundary/TestSleepOvershoots/1/trace.txt
mangosim exec:     native: cd /home/you/mangosim/examples/boundary && env -u GOOS -u GOARCH -u GOFLAGS go test -count=300 -timeout 0 -run '^TestSleepOvershoots$' .
mangosim exec: unsupported: 0
mangosim exec: report /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/boundary/report.md
FAIL
FAIL	go.escoza.com/mangosim/examples/boundary	0.139s
$ MANGOSIM_SEEDS=1:5 go test -count=1 -exec 'mangosim exec' -run '^TestSleep' ./examples/boundary
ok  	go.escoza.com/mangosim/examples/boundary	1.162s
```

The first command runs the tests natively: it unsets the three variables that decide what `go test` builds, `GOOS`, `GOARCH` and `GOFLAGS` (which `mangosim env` set to the overlay flags plus `-trimpath`). The other variables `mangosim env` exports (`MANGOSIM_ENV_USER_GOFLAGS`, `MANGOSIM_ENV_GOFLAGS`, `MANGOSIM_ENV_USER_GOFLAGS_FILE`, `MANGOSIM_ENV_GOMOD` and, when the toolchain lives in the module cache, `GOROOT`, `GOTOOLCHAIN`, `PATH` and three more `MANGOSIM_ENV_` variables that record what those replaced) do not need unsetting: a native build ignores the `MANGOSIM_ENV_` ones, and the shadow toolchain the others point at builds native binaries too. The second command exits 1 on every seed: the step is off, the clock is exactly on the sleep's deadline when the sleep returns, and the strict check cannot hold. The third is the same run at the default step, and it passes on every seed: the read after the wake is one step (1ns) past the deadline.

For the second kind with the step off, the fix is in the test: compare inclusively (`!now.Before(start.Add(d))`, true when the clock is exactly on the deadline) or move the boundary inside a margin (`now.After(start.Add(d - time.Millisecond))`). `TestSleepDeadlineMet` beside it is the fixed form, and passes natively and under mangosim at the step's default and off. At the default the step has already made the strict comparison hold. Of the package's other three fixtures, `TestReadsAdvance` and `TestEqualSpans` (two readings ordered, two spans of the same work) are stable-fails at `MANGOSIM_CLOCK_STEP=0` alone — no disk call separates their readings — while `TestMtimeAfterRewrite` (a rewritten file's mtime) passes there: its rewrite is a write, and the default 8us of write latency moves the clock across it, so it is a stable-fail only with the disk frozen with the step (`MANGOSIM_WRITE_LAT=0 MANGOSIM_OP_LAT=0`, as the package's own step-off run sets). With the disk frozen too, that run is four stable-fails beside the one inclusive pass.

## A test fails with `x509: certificate is not yet valid`

```
=== RUN   TestHTTPSRequireVerify
    ... x509: certificate has expired or is not yet valid: current time 2026-01-01T00:00:00Z is before 2026-07-16T04:09:00Z
--- FAIL: TestHTTPSRequireVerify (0.00s)
mangosim exec: github.com/nsqio/nsq/nsqd: 3 tests x seeds 1:20 (faults none): 3 stable-fail
mangosim exec: hint: the simulated clock starts at 2026-01-01T00:00:00Z, before this certificate's notBefore 2026-07-16T04:09:00Z; set MANGOSIM_CLOCK_EPOCH=2026-07-17T00:00:00Z
```

The simulated real-time clock starts at 2026-01-01T00:00:00Z in every run ([virtual time](concepts.md#virtual-time)), so a certificate, token or fixture whose validity starts after that date is not yet valid on every seed, while the same test passes natively at today's date. The time in the message is the simulation's, not your machine's: `current time 2026-01-01T00:00:00Z`.

When a non-passing test prints `current time <T> is before <notBefore>` with both times in RFC3339 and `<T>` inside the run's simulated real-time range, `mangosim exec` adds the `hint:` line to the summary and to `report.md` (`hint` in `report.json`), naming `MANGOSIM_CLOCK_EPOCH` set to the next UTC midnight after `<notBefore>`. The hint is report text only: it does not change any test's class, roll-up or exit code, and if the binary also fails on a missing `os/exec` overlay, that hint takes priority.

Start the clock on a date the certificate is valid on, at or after its notBefore, with `MANGOSIM_CLOCK_EPOCH` (an RFC3339 date with whole seconds):

```sh
MANGOSIM_CLOCK_EPOCH=2026-12-01T00:00:00Z go test -count=1 -exec 'mangosim exec' ./nsqd
```

`go test` does not cache a run under `-exec`, so the changed variable always takes effect; `-count=1` does no harm. The setting is recorded in each trace header, so a replay or a shrink uses it whatever the shell has. The file times the guest sees move with it; the monotonic clock and timers do not. `MANGOSIM_CLOCK_PHASE=seed` does not help here: its latest start is 2026-06-30.

## A test fails with `sqlite3: disk I/O error`

```
    db_test.go:21: create table: sqlite3: disk I/O error
--- FAIL: TestOpen (0.00s)
mangosim exec: example.com/me/db: 12 tests x seeds 1:20 (faults none): 12 stable-fail
mangosim exec: hint: TestOpen prints sqlite3's disk I/O error, and the test binary's github.com/ncruces/go-sqlite3 was built without file locking: ...
```

`github.com/ncruces/go-sqlite3` builds for wasip1 unchanged, but there it has file locking only in its `sqlite3_dotlk` build. Without that build tag the driver compiles its `vfs/lock_other.go` instead, whose `Lock` fails on every call, so every test that opens a file database fails on its first statement with `sqlite3: disk I/O error`, on every seed, while the same test passes natively. An in-memory database (`:memory:`) never takes a lock, so tests that use only that pass without the tag.

Build the test binary with the tag:

```sh
go test -tags sqlite3_dotlk -exec 'mangosim exec' ./...
```

In a shell that ran `eval "$(mangosim env)"`, give the tag to `mangosim env` itself instead, appending it to the `GOFLAGS` that eval exported (`eval "$(GOFLAGS="$GOFLAGS -tags=sqlite3_dotlk" mangosim env)"`; a prefix on `eval` does not reach the command substitution, which runs first): appending to `$GOFLAGS` rather than replacing it keeps your own flags, which `mangosim env` keeps first in what it exports.

Two alternatives do not work. `?nolock` in the database URI takes no lock, so the error goes away, but SQLite then silently keeps the rollback journal: `PRAGMA journal_mode=wal` leaves the mode at `delete`. And `-tags sqlite3_flock`, the driver's other locking build, does not compile for wasip1. The settings to use with the `sqlite3_dotlk` build (journal mode, single connection, stale lock files, the disk model) are under [No cgo](concepts.md#limits-of-the-platform).

When a non-passing test prints `disk I/O error` and the test binary's Go function table has the driver's `Lock` but not `osGetSharedLock` (the function only the `sqlite3_dotlk` build compiles), `mangosim exec` adds the `hint:` line to the summary and to `report.md` (`hint` in `report.json`). The hint is report text only: it does not change any test's class, roll-up or exit code, and the missing `os/exec` overlay and clock epoch hints take priority.

## A `sched` guest fails with an unknown import `mangosim.sched_seed`

The guest was built with the `sched` stdlib overlay set (`mangosim env -std ...,sched`), which imports `mangosim.sched_seed` from the host to seed its goroutine order, and the `mangosim` binary running it is older than that import, so it does not define it. The failure is wazero's unknown-import error at instantiation, before any guest code runs, and it is intended: running such a guest on a host that cannot seed it would silently give FIFO order. Rebuild `mangosim` from the same commit as the overlay, or rebuild the guest without the set (`-std fastpath,net,exec`). To see which variant a binary is, read `sched:` in the `mangosim exec` report (`random` or `none`; the `std overlay:` line lists `sched` too), or `"sched"` in a trace header (absent without the set).

A related surprise: with the set on, a fork (`-from ... -at`) shows the base run's goroutine order for up to 4096 picks after the branch point, because the guest only refreshes its seed from the host every 4096 picks. The runs still diverge afterwards; this is not a failed branch.

## `mangosim exec` ends with `NO VERDICT (exit 3)`

When no test failed but some test could not be judged, `mangosim exec` exits 3 and ends with one line in place of a bare `FAIL`:

```
mangosim exec: <package>: NO VERDICT (exit 3): 0 failed, 1 unsupported (TestStatfs: syscall: statfs is not implemented (the host ended the guest)); see https://github.com/escoza/mangosim/blob/main/docs/troubleshooting.md#unsupported-call
FAIL	<package>	0.512s
```

The second line is `go test`'s own: it fails the package on any non-zero exit, so `go test -exec 'mangosim exec'` exits 1 and `go test -json` reports `fail`. Run the test binary directly (`mangosim exec <pkg>.test`) to see the 3. The counts are tests. A term that is zero is left out, except `0 failed`, and so is a class that `MANGOSIM_UNSUPPORTED_OK=1` or `MANGOSIM_INCONCLUSIVE_OK=1` excuses; a flaky test that `MANGOSIM_FLAKY_OK=1` excuses is not counted as failed. The link names the first of the three sections below whose count is not zero. Exits 1 and 2 keep the bare `FAIL`.

### unsupported-call

A test called something mangosim does not implement (the line names the first such test and the call), and mangosim ended the run there rather than return an error the test would never see natively. With no test run at all (a package that imports a known-unsupported client), the entry reads `no test run: <why>`. Look the call up in [compatibility](compatibility.md); `MANGOSIM_UNSUPPORTED_OK=1` excuses these tests for the exit code.

`os.Symlink`, `os.Readlink` and `os.Chtimes` are served now: the simulated disk holds symlinks (an open and a `Stat` follow a link, `Lstat` and `Readlink` act on the link itself, a link that names itself is `ELOOP`, a create through a dangling link makes the link's target's file, as `open(O_CREAT)` does on Linux) and stored file times (a `Stat` reads back what `os.Chtimes` set, an epoch-0 pin included, until a write moves mtime again). What reaches this entry today is `unix.Utimes` and `unix.Lutimes` (`xsys: lutimes`): the x/sys overlay's set-times of a path is still a host stub, its link form included. Compare file contents, not mtimes, where the caller goes through `unix.Utimes`, and take the copy path where the code under test would link (`os.Link` is still `EXDEV`: the disk holds no hard links).

A dial reaches the entry too: in a binary built with the `net` standard-library set, `net.Dial` to an address nothing in the simulation owns ends the run there, and the reason names the address and the ones the node owns — `net: dial 8.8.8.8:53 is not implemented (the host ended the guest): outside the simulation; the node owns 127/8 and 10.0.0.1`. A dial the node owns (`127/8`, its `10.0.0.1`) goes through the simulated network as on a loopback-only Linux box ([limits of the platform](concepts.md#limits-of-the-platform)); for any other address, take it from configuration you can point at `127.0.0.1`, or run that test natively.

### inconclusive

A test ended without a verdict: it exited 0 before `--- PASS`, or the guest neither exited nor reached the virtual limit, or the guest ran out of its 4 GiB wasm32 linear memory (reason `memory cap: n0.0`; the output shows `fatal error: out of memory`). Natively a test has no such ceiling, so the out-of-memory exit is not counted as its failure; a test that printed `--- FAIL` before it (its own or a subtest's) is still a fail. With a test binary built by Go 1.27 or later, under plain `go test` and `go test -json` alike, a test that called `t.Error` or `t.Fatal` first (or whose subtest failed) is a fail and one that only logged is inconclusive. A Go 1.25 or 1.26 binary marks no `t.Error` line, so there a seed that logged anything before running out is a fail; rebuild with Go 1.27 or later for the precise class. The test's line in the summary above gives the reason. `MANGOSIM_INCONCLUSIVE_OK=1` excuses it.

### skipped-tests

A test called `t.Skip`. Natively a skip passes; under mangosim it is no verdict, because a test that skips on wasip1 (for example on a failing `os.Executable`) tested nothing. A test counts as skipped only when every seed that did not pass skipped: if another seed hit an unsupported call, the line counts the test under `unsupported` and names that call; any other mix counts as `inconclusive`. When every test that did not pass skipped, the line says `(every test that did not pass called t.Skip)`. `MANGOSIM_INCONCLUSIVE_OK=1` excuses skips too.
