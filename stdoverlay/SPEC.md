# stdoverlay: pinned standard-library overlays (`stdoverlay/`)

Status: pilot spec (Code of Code section D, an experiment). Read this before
changing `stdoverlay/` or any file under `stdoverlay/_overlay/`; update it in
the same PR as any behaviour change. The package comment (`stdoverlay.go:1-22`)
is the short reference; this file states what must stay true.

## Purpose

A wasip1 guest is built with the stock Go toolchain. Where the standard library
cannot do what the simulator needs (SHA-256 and CRC-32 on the host, TCP sockets
on the host loopback, child processes, seed-driven goroutine order, the dozen
Unix names `syscall` lacks), `stdoverlay` replaces **whole upstream files**
through `go build -overlay`. The replacements are named **sets**. Every upstream
file a set replaces, or relies on without replacing, is pinned by sha256, so a
Go release that edits any of them is refused instead of silently mis-patched.

## Interface

- `Set` (`stdoverlay.go:58`: `Name`, `Desc`, `Files`, `Deps`, `Imports`,
  `Detect`, `Fix`), `File` (`:50`, `Rel`, `Pins`; `Added()` `:72` is true for
  a file with no pin; `Hashes()` its accepted sha256s), `Pin` (`:64`, `SHA256`,
  `Go`: the releases whose file has that hash), `Set.Identify()`.
- The sets: `Fastpath` (`stdoverlay.go:116`), `Net` (`:159`), `Exec`
  (`exec.go`), `Sched` (`sched.go`), `Syscall` (`syscall.go`), `Yield`
  (`yield.go`), `Leak` (`leak.go`), `Cleanup` (`cleanup.go`); the registry
  `Sets` (`:188`) and `Lookup` (`:191`).
- `Source(s, rel)` (`:201`): the embedded replacement source,
  `_overlay/<set>/<rel>`.
- `Write(Options, out, sets...) (Build, error)` (`:288`), `WriteFor` (`:328`),
  `Check(goroot, version, sets...)` (`:299`), `Options` (`:220`, `Go`, `Dir`,
  `Env`, `Shadow`, `Edit`), `GoEnv` (`:233`) and `Options.GoEnv()` (`:240`),
  `Build` (`:209`) with `Flags()` (`:217`), `Sum` (`:265`), and the sentinel
  `ErrUnknownToolchain` (Check's unknown-version refusal of invariant 1 wraps
  it as an `unknownToolchain` whose `Error` is the refusal text itself, so the
  text stays byte-identical — the golden and build tests pin it — with none of
  the sentinel's words in it; `UnknownVersionPhrase` is the clause of that
  text a caller that sees only text, a subprocess's stderr, matches on. The
  added-exists refusal of invariant 2 and read errors other than a pinned file
  being absent do not carry the sentinel), and `KnownGoVersions()` (the
  releases every set's pins name for each of its pinned files, oldest first).
- `Key(GoEnv, sets...)` (`exec.go:118`) and `KeyFormat` (`exec.go:108`): the
  cache-directory name for an overlay.

Written layout: `out/files/<GOROOT/src path>` (the replacements),
`out/overlay.json` (the `-overlay` JSON) and, for a shadow GOROOT,
`out/goroot`.

Callers: `cmd/mangosim` (`build.go:89`, `:190`; `env.go` `stdSets`, `stdEnvBuild`,
`Key`) and `fastpath` (through `Options.Edit`).

## Invariants

1. **A toolchain file that is not a pinned version is refused.** `Check` hashes
   every pinned file (`Files` that replace an upstream file, then `Deps`) of
   every given set under `GOROOT/src` and fails, naming the file, the hash found
   and the hashes known, with "build without the <Desc>" (`stdoverlay.go:312-322`).
   That refusal wraps `ErrUnknownToolchain` (its text is the refusal itself,
   without the sentinel's words), so a caller that builds without the
   overlay skips only a version no set pins and fails on every other overlay
   error. A pinned file that does not exist (a Go that moved or dropped it)
   is such a version too and carries it; the added-exists refusal (invariant 2)
   and every other read error (a directory, a permission error) do not. A caller that sees only the refusal's text matches
   `UnknownVersionPhrase`. A `File` lists every accepted hash as a `Pin` that names the releases with it; a new Go release needs a re-read of the
   replacement, then a new hash. Tests: `TestPins` (the running toolchain),
   `TestPinsGoroots` (other toolchains, with `STDOVERLAY_GOROOTS`),
   `TestWriteRefuses` case "pin".
2. **An added file must not exist upstream.** A `Files` entry with no hash
   (`syscall/mangosim_wasip1.go`, `runtime/mangosim_sched_*.go`,
   `runtime/mangosim_leak_*.go`) is refused if the
   toolchain already has it (`stdoverlay.go:301-310`). Tests: `TestWriteRefuses`
   cases "added-exists", `TestSyscallAddedFileRefused`, `TestLeakAddedFileRefused`.
3. **`Write` refuses before it writes.** No sets; two sets replacing the same
   file; a file one set replaces and another pins as an unchanged `Dep`;
   a failed pin check; a missing source or a failing `Fix` or `Edit` are all
   errors with `out` untouched (`stdoverlay.go:330-349`, sources and edits are
   computed first, `:359-372`). Only an I/O error after every check passed can
   leave a partial `out`. A refused rewrite of an existing `out` keeps the old
   one. Test: `TestWriteRefuses`.
4. **The order of sets never changes the overlay.** No file belongs to two sets
   (invariant 3), so `Write`'s output depends only on the set of sets. Tests:
   `TestWriteMerges`, `TestKey` (the key ignores order too).
5. **Fix fails closed.** `fixSched` inserts the hook snippet into `runqget` only
   if upstream has exactly one `func runqget(pp *p)` with an end and exactly one
   anchor line in its body (`sched.go:63`); `fixExec` renames `lookPath` to
   `LookPath` in `os/exec/lp_wasm.go` only when upstream defines `LookPath` and
   the source has exactly one `lookPath` (`exec.go:78`); `fixCleanup` replaces
   `testing/testing.go`'s TempDir cleanup closure only when upstream has
   exactly one of it and the replacement keeps the closure's lines once each —
   the removal and upstream's `Errorf` among them, so a removal that fails for
   a reason no fault injected still fails the test — and opens and releases
   the hold (`cleanup.go`, `cleanupAnchor`). Anything else is an
   error, not a guess. Tests: `TestFixSchedFailsClosed`, `TestFixSchedInserts`,
   `TestFixExec`, `TestFixCleanupFailsClosed`, `TestFixCleanupInserts`.
6. **A set's pinned sources compile.** Each set builds a wasip1 program on the
   running toolchain with its overlay. Tests: `TestExecBuilds`, `TestSchedBuilds`,
   `TestSyscallBuilds`, `TestLeakBuilds`. `TestPins` also requires that the sources call exactly the set's
   `Imports`.
7. **The registry is complete and ordered.** `Sets` lists every `Set` value and
   every `_overlay/<name>` directory exactly once, names unique and non-empty,
   in the order fastpath, net, exec, sched, syscall, yield, leak, cleanup (`stdoverlay.go:188`). Test:
   `TestSetsTable`. `cmd/mangosim` iterates this order.
8. **A wasm can be told to have a set only by an import that set alone makes.**
   `Identify()` returns `Detect` if set, else `Imports`; every such import is
   called by that set's replacements and by nothing else in the repository.
   Test: `TestIdentifyUnique`. Sets whose imports are shared use a marker
   (`mangosim.syscall_set`, called by the overlay's init; `mangosim.sock_name`;
   `mangosim.sha256_block`). The Leak set has no marker: its imports are
   made by the `os.Exit` hook alone, so a wasm has them exactly where
   `os.Exit` is reachable, and a program that does not link `os`, or never
   reaches `os.Exit`, is told not to have the set (as one that does not link
   a set's package is of any set). Test: `TestLeakOverlayDeadCode`.
9. **The overlay cache key covers everything the overlay depends on.**
   `Key` hashes `KeyFormat`, GOROOT, GOVERSION and each set's name, pins and
   replacement sources, with the sets sorted by name (`exec.go:118`). Code that
   changes what `Write` writes for the same inputs (a `Fix`, the layout, a
   generated file) must bump `KeyFormat` (now `stdoverlay/4`; `/3` was this set's first draft, whose Rdev was 0 for every file), or an old cache
   directory is reused for a different overlay. Test: `TestKey`.
10. **A GOROOT under GOMODCACHE gets a shadow GOROOT.** The go command refuses
    an overlay of files under GOMODCACHE, so `Write` builds `out/goroot` of
    symlinks with real directories only on the paths to replaced files and sets
    `GOROOT` and `GOTOOLCHAIN=local` in `Build.Env` (`stdoverlay.go:388-403`,
    `shadow` `:436`). `-trimpath` output is byte-identical with and without it
    (`fastpath` `TestShadowGorootSameBytes`). `Options.Shadow` forces it for
    tests. Tests: `TestUnder`, `TestWriteMerges`.
11. **A set's Deps never include a file another set replaces.** The Syscall set
    must not pin `syscall/syscall_wasip1.go` (Exec replaces it); the failure is
    the "relies on unchanged (a Dep)" error of invariant 3.
12. **Guests see Linux's errno text; errno values and `errors.Is` are
    upstream's.** The Syscall set replaces `syscall/tables_wasip1.go` with
    upstream's file in which only the `errorstr` strings differ: each is the
    text of the same-named errno in the running toolchain's
    `syscall/zerrors_linux_amd64.go` (`errors` table), except `ENOTCAPABLE`,
    which Linux lacks and which keeps its wasip1 text. The Errno constants,
    `errnoErr` and `Errno.Is` (in `syscall_wasip1.go`, untouched or the Exec
    set's copy) are unchanged. Tests: `TestSyscallErrnoTable` (every other
    declaration equal to upstream's, each string equal to Linux's, the
    Linux-only errnos listed), `host` `TestSyscallErrnoText` (a guest's
    `Error()`, an ENOSPC `*os.PathError`, `errors.Is`). The compat x/sys overlay's
    ENODATA and EREMOTEIO (0x1000+N, outside `errorstr`) print as
    `errno 4157`-style text (compat/_overlay/.../unix/mangosim_wasip1.go), not
    Linux's; nothing returns them today.

13. **Guests see Linux's 4096-byte page size; the runtime keeps wasm's.**
    With the Syscall set, `syscall.Getpagesize`, and through it
    `os.Getpagesize` and the compat x/sys overlay's `unix.Getpagesize`,
    return 4096 on wasip1. The set's `Fix` (`fixSyscall`, `syscall.go`)
    replaces exactly one whole line of upstream `runtime/runtime.go`, the
    one-line `syscall_Getpagesize`, with the snippet
    `_overlay/syscall/runtime/runtime.go`; the line missing, twice, or
    changed is an error naming the set (as invariant 5). `physPageSize`,
    which the runtime grows linear memory by, stays 64 KiB, and a non-wasip1
    build with the overlay gets upstream's value. Tests:
    `TestFixSyscallFailsClosed`, `TestFixSyscallReplaces` (the running
    toolchain and `STDOVERLAY_GOROOTS`), `host` `TestSyscallPagesize`
    (a guest's os and syscall values, then a 32 MiB allocation),
    `adapters/bbolt` `TestDBPageSize4096` (the DB's meta pages).
14. **`syscall.Stat_t.Rdev` exists: 0 for a file on the disk, 0x103 for a
    character device.** The set's `Fix` also adapts upstream
    `syscall/fs_wasip1.go`: it replaces upstream's whole `type Stat_t`
    (`syscallStatBlock`, the same text in every pinned version) with the
    snippet `_overlay/syscall/syscall/fs_wasip1.go`, which adds `Rdev uint64`
    after `Gid`, past the 64 bytes WASI's filestat writes, and adds lines to
    `setDefaultMode` (which `Stat`, `Lstat` and `Fstat` call after the host
    fills the struct) that set `Rdev` from the filetype (`syscallRdevLines`).
    Either text missing or present twice is an error naming the set (as
    invariant 5). Soundness rests on two facts of the host. **The simulated
    disk holds no device nodes** (there is no `Mknod`), so every file a path
    names is not a device, and 0 is Linux's `st_rdev` for those. **The host's
    only character devices are the null device and fds 0-2**: an opened
    `/dev/null` and a child's stdio slot with no parent fd
    (`host/proc.go` `pipeFiletype`), and the guest's fds 0-2
    (`host/wasi.go` `fdFilestatGet`). They get Linux's `/dev/null` number,
    1:3, as Linux encodes it in `st_rdev` (0x103). For an opened `/dev/null`
    that is Linux's value. For fds 0-2 Linux's value depends on how the
    process was started (a terminal is 136:n, `/dev/null` 1:3, a pipe or a
    file is no character device at all); the sim's are character devices
    that are not terminals, and 1:3 is Linux's value for a process started
    with its stdio on `/dev/null`. A change that lets the disk hold a device
    node, or adds a character device to the host, must report its `Rdev`
    here. `os.Stat("/dev/null")` stays ENOENT: only `path_open` serves the
    null device, the disk has no such path. Tests: `TestFixSyscallStat`
    (fails closed; the output is upstream with the two edits, for the
    running toolchain and `STDOVERLAY_GOROOTS`), `host` `TestSyscallRdev` (a
    file and a directory through `os.Stat`, `os.Lstat` and `File.Stat`, a
    reused `syscall.Stat_t`, fd 1 through `File.Stat` and a reused
    `syscall.Fstat`, an opened `/dev/null`, and `os.Stat("/dev/null")`; the
    disk has no symlinks, so the test shows only that `os.Symlink` fails
    with ENOSYS).
15. **`SetsockoptLinger`, `Getrusage` and `Mkfifo` are host-visible stubs.**
    Like `Statfs`, each calls its own import (`mangosim.setsockopt_linger`,
    `mangosim.getrusage`, `mangosim.mkfifo`), which the host registers with
    `nosys`: ENOSYS and a trace line, or the end of the guest under
    `StrictUnsupported` with `Unsupported{Call: "syscall: <name>"}`;
    `Mkfifo` refuses because the simulated disk holds no FIFOs, so the name it
    asks for must not appear. `SOL_SOCKET`, `SO_LINGER`, `RUSAGE_SELF` and
    `Linger` are compile-only, with Linux values and layout. Names of the set
    that reach no import: `O_NONBLOCK` and `O_NDELAY` are Linux's open(2) flag
    value and the wasip1 open ignores it, so a regular file opens as without
    it, as Linux's does; `Access` with `F_OK`, `X_OK`, `W_OK`, `R_OK` is a
    `syscall.Stat` checked against the owner bits, the x/sys overlay's
    emulation (one user; `X_OK` only for a directory; `EINVAL` for another
    bit); `Getpgrp` is the caller's pid, the model where every process leads
    its own group. Tests: `host` `TestSyscallStubsLenient`,
    `TestSyscallStubsStrict`, `TestSyscallNames`, `TestSyscallNamesNative`,
    `cmd/mangosim` `TestExecSyscallStub`.
16. **The Leak set's `os/proc.go` is upstream's file plus the hook.** The
    one file has one hash from go1.24.4 to go1.27.3. `os.Exit` calls
    `mangosimBeforeExit(code)` right before `runtime_beforeExit`, and the
    file ends with that name's bodyless declaration, which the runtime of a
    guest built with the set defines (`mangosim_leak_wasip1.go`, a push
    linkname as `os.runtime_beforeExit`'s; off wasip1 a no-op,
    `mangosim_leak_other.go`). Nothing else differs from upstream
    (`leak.go`). The hook asks the host for a settle time
    (`mangosim.leak_settle`, nanoseconds), sleeps it when the host gives
    one (`timeSleep`: virtual time, guest timers fire) and hands the host
    the goroutines parked in a socket read and every goroutine's stack from
    one consistent snapshot, retrying on buffer growth or netpoll change
    across `Stack` (`mangosim.leak_report`). A second `os.Exit` while
    settling parks so the first caller finishes settling, reports, and exits
    with its code. What the host makes of that is not the set's; an answer of
    0 makes the hook return at once without parking. The host excludes
    `leak_settle` and `leak_report` from `SpinYield` counting (`noSpinCount`).
    Tests: `TestLeakProcIsUpstreamPlusHook` (each pinned toolchain),
    `TestLeakBuilds` (linux/amd64 too), `host` `TestLeakSetStubTraceIdentity`
    and `TestLeakSetStubSpinYieldIdentity` (with the host's stubs a build
    with the set gives the run a build without it gives, including under
    `SpinYield > 0`), `host` `TestLeakHookReport`, `TestLeakScanIgnoresPdWait`,
    `TestLeakReentrantExit`, `TestLeakSnapshotConsistent` and
    `TestLeakReadersRetryOnGrowth` (non-zero settle, > 256 readers, > 64 KiB
    stack dump, 0-settle no-report, `pdWait` guard, re-entrant `os.Exit`,
    consistent reader/stack snapshots, and retry on reader growth).

## Determinism and trace obligations

- `stdoverlay` runs at build time and touches no simulator stream. It changes
  what code the guest runs, so a change to any `_overlay` source, a pinned hash
  that admits another upstream version, or a `Fix` changes guest binaries and so
  possibly traces. Hashcheck and the golden tests of `cmd/mangosim` and `fastpath`
  are the guard; a source change needs them re-run and `Key` already changes
  with the source.
- The Sched set draws from its own wyrand state seeded through
  `mangosim.sched_seed` (stream key 4 in `host/SPEC-sched.md`); the overlay source
  `_overlay/sched/runtime/mangosim_sched_wasip1.go` is the guest half, and its
  draw order is part of the trace contract of `host/SPEC-sched.md`.
- The Exec set's `StartProcess` refuses a spawn whose `SysProcAttr` sets any
  of its Linux fields — `Setsid`, `Setpgid`, `Pgid`, `Foreground`,
  `Setctty`, `Ctty`, `Noctty`, `Pdeathsig`, `Credential` (declared so that
  code which sets them builds; a child guest has no session, process group,
  controlling terminal, parent-death signal or other user). The refusal is
  the host import `mangosim.sysprocattr`, which the guest calls with a mask,
  one bit per field set in struct order (`sysProcMask` of the overlay,
  `sysProcFields` of `host/proc.go`), and the host registers as a refusal
  that names them: ENOSYS and the trace line
  `unsupported exec: sysprocattr setsid credential returns ENOSYS`, or under
  `StrictUnsupported` the end of the guest with `Unsupported{Call: "exec:
  sysprocattr setsid credential"}`. The zero mask keeps the plain name; a bit
  the host does not know is reported `unknown`, never dropped. Nothing is
  spawned and the import returns no success, so a refused spawn is never
  silent. Pgid alone, which Linux ignores without Setpgid, and Ctty alone,
  which Linux ignores without Setctty or Foreground, are refused too. A
  guest that never sets the fields makes no new host call and its trace is
  unchanged. Tests: `host` `TestProcSysProcAttr`,
  `cmd/mangosim` `TestExecSysProcAttr`.
- The Exec set's `os/executable_wasm.go` answers `os.Executable` with
  `host.SelfExe`'s value (the literal `/mangosim/self.wasm` in the overlay; a
  standard-library file cannot import the host) for a guest whose `argv[0]` is
  one mangosim gives — `SelfExe`, what mangosim exec gives a test binary built
  with the set, and `host.DefaultArgv0` (`guest`), what every other guest
  gets — and keeps upstream's error for any other `argv[0]`, so a binary run
  by anything else behaves as before. The answer is pure guest code: no host
  call, no draw, no trace line, and a guest that never calls `os.Executable`
  is unchanged. In a binary built without the set the call still fails on the
  stock wasip1 error (`cmd/mangosim` `TestExecOsExecutable`,
  `TestExecOsExeconly`, `host` `TestProcExecutable`).
- The Syscall set's errno table (invariant 12) changes the text of every
  error a guest prints from a `syscall.Errno`, so a trace with such a line
  differs from the plain build's there, and only there (`host`
  `TestSyscallSameTraces` compares the kv guest's traces modulo errno text).
  The set's page size (invariant 13) changes what a guest that reads
  `Getpagesize` does (bbolt's and boltdb's DB page size, so their file
  offsets, I/O sizes and traces); a guest that never reads it is unchanged.
  `Stat_t.Rdev` (invariant 14) makes every `os.FileInfo` 8 bytes larger, so
  every guest built with the set is a different wasm; no host call, draw or
  clock read changes, and the stubs (invariant 15) add a trace line only when
  a guest calls them.
  Guests built without the set (the raft pin guest, `hashcheck.sh` without
  `STD=1`, `adapters/nutsdb/build.sh`) are unaffected. `adapters/nats/build.sh`
  and the patched guests of `adapters/nats/nb1vs8659.sh` use the set (`STD`,
  default `syscall`). `hashcheck.sh`'s sched lane builds with the baseline
  guest's sets plus `sched`, so it compares like with like.
- The Leak set draws from no stream and writes no trace line. Its hook
  sleeps only the virtual time the host answers `mangosim.leak_settle`
  with, as a guest's own `time.Sleep` does, and the report is the host's to
  keep out of the trace; the host's stubs (`host/wasi.go`) answer 0 and
  drop it, and the host excludes both imports from `SpinYield` counting, so a
  guest built with the set traces as one built without it (`host`
  `TestLeakSetStubTraceIdentity`, `TestLeakSetStubSpinYieldIdentity`). No
  `hashcheck.sh` lane builds with it.
- The Cleanup set's hold moves the fault window only: under a fault profile
  a test whose testing package runs a `t.TempDir` removal gains the window's
  own two trace lines around it (`faults disarmed`, `faults armed`), the
  removal's ops draw and count nothing, and everything else draws exactly
  what the run without the set draws (`host` `TestCleanupHoldFaultsContinue`,
  `TestCleanupHoldHeldRemoveAll`). Under no profile the hold traces nothing,
  and the host keeps the set's three imports (the two holds and the
  `cleanup_set` marker, a no-op the added testing file calls always) out of
  `SpinYield` counting, so a guest with no fault profile traces as one built
  without the set (`host` `TestCleanupHoldSpinYieldIdentity`); a test that
  never calls `t.TempDir` makes none of the calls. A hold counts no
  `crashtest.Setup` call: `SetupCalls`, `SetupHeld`, `SetupBreak` and the
  exec report's `setup*` fields and summary lines are as for a test that
  never calls `Setup` (`host` `TestCleanupHoldCounters`, cmd/mangosim
  `TestExecCleanupHoldTempDirSurvives`). No `hashcheck.sh` lane builds with
  it (the pin guests are main programs; `testing` is not linked).
- Some files under `_overlay/fastpath` mention `README.md` by name and are
  covered by hash pins and a golden file; do not edit them for documentation
  (the same applies to `compat/_overlay`, which cites `host/MMAP.md`).
17. **The net set's fake network delivers as Linux does across wildcard
    binds.** A bind of no IP, `0.0.0.0` or `[::]` is registered under the
    port's wildcard slots a second time (`net_fake.go`'s
    `mangosimWildcardRegister`; two slots per socket type, one per family:
    a v4 socket holds the v4 slot, a `udp6`/`tcp6` socket the v6 slot, and
    a dual-stack v6 socket — `udp`/`tcp`, `IPV6_V6ONLY=0` — both, as its
    `[::]` bind receives for v4 addresses too), and a lookup of a loopback
    destination (`mangosimSockLookup`) tries the exact key first and the
    destination's family's slot second, so a specific bind shadows the
    wildcard on its address and a wildcard-bound socket is reached by the
    loopback addresses of its port — the `127.0.0.1:port` a wildcard dial
    is rewritten to included. A datagram to any non-loopback address
    (another node's, any foreign one) arrives nowhere, as before the rule
    and as on main: the fake has no route to it. A datagram from a
    wildcard-bound socket carries the loopback of the route to its
    destination (`mangosimFromLoopback`), never the wildcard address, so a
    reply to the source a peer read arrives; to a non-loopback destination
    the source stays the sender's own (Linux answers there from another
    route's source, which needs host data — the plan's interfaces step). A
    bind whose family's wildcard slot is held — another wildcard bind of
    that family, or a specific one of a family a dual-stack `[::]` holder
    covers — is `EADDRINUSE`; binds of the other family do not conflict (a
    v4 wildcard and a `udp6` `[::]` one bind side by side, the two-sockets
    dual-stack server), and a wildcard bind beside specific binds of the
    port is accepted, as with `SO_REUSEADDR`, the specific address the one
    its packets reach (without `SO_REUSEADDR` on Linux that bind is
    refused, which the fixture tolerates). Closing the socket takes the
    slots back, so the port re-binds (UDP has no TIME_WAIT). The wildcard
    keys live in upstream's `sockets` map, so no registry or draw changes;
    the host's TCP path (`mangosimSocket`) is not on it — a tcp wildcard
    listener's reachability is the host's. Tests: cmd/mangosim
    `TestExecUDPWild` (the `udpwild` fixture under exec),
    `TestUDPWildNative` (the same fixture on Linux).

18. **The net set's interfaces are the node's two, as a Linux box lists
    them.** `net.Interfaces`, `InterfaceAddrs`, `InterfaceByIndex`/
    `InterfaceByName` and an interface's `Addrs` answer `lo` (index 1,
    MTU 65536, up|loopback|running, `127.0.0.1/8` and `::1/128`) and
    `eth0` (index 2, MTU 1500, up|broadcast|multicast|running, MAC
    `02:0a:00:00:01:<ip[3]>`, the node's own IPv4 as a `/24`), where the
    IPv4 is what `mangosim.sock_name(-1)` answers (host/loopback.go: the
    node's own address, `10.0.0.(id+1)`), so two nodes of one run list
    different `eth0` rows and a framework that walks the interfaces for a
    non-loopback IPv4 finds one and dials it (`TestOwnAddressDials`). The
    flags are Linux's as Go's `net` lists them: `lo` has no
    `FlagMulticast` (the loopback device has none) and both rows have
    `FlagRunning` (the carrier is up). An
    interface the guest did not get from this table has no addresses, and
    `MulticastAddrs` stays empty (the node joins no multicast groups).
    Everything is a pure function of the node's address: no draw, no clock,
    no trace line, so a guest that never calls these traces as before. The
    replacement is upstream's `net/interface_stub.go` whole (one hash from
    go1.24.4 to go1.27.3); it calls the set's existing `sock_name` import,
    declared by `net_fake.go`, so `Imports` and `Identify` are unchanged.
    Tests: cmd/mangosim `TestExecIFAddrs` (the `ifaddrs` fixture under
    exec: the rows whole, the flags exact, `MulticastAddrs` of `lo` and
    `eth0` empty, a foreign interface's `Addrs` empty),
    `TestIFAddrsNative` (the same fixture on Linux, which asserts what
    Linux guarantees: lo's flags and those of the first up interface with
    a carrier (running) among the box's own, the two calls' errors), host
    `TestInterfacesTwoNodes` (a two-node run: node 1 lists `10.0.0.2` and
    a MAC that differs from node 0's).

## Non-goals

- No patching of upstream files line by line, except the one marked insertion of
  `Sched` (`fixSched`), the rename of `fixExec` and the replacements of
  `Syscall` (`fixSyscall`: one line of `runtime/runtime.go`, and `type Stat_t`
  plus one added line in `syscall/fs_wasip1.go`; both files differ between
  pinned versions, so a whole file would need one source per version).
  Everything else is a whole file.
- No automatic support of a new Go release: a new pin is a human re-read.
- No overlays of third-party modules: that is `compat`.
- No host side: the `mangosim.*` imports are implemented in `host`
  (`host/SPEC-sched.md`, `host/SPEC-mmap.md`, `fastpath`, `host/loopback.go`,
  `host/proc.go`; `host/wasi.go` holds the Leak set's stubs).

## Covers

- `File`, `File.Added`, `File.Hashes`, `Pin`, `Set`, `Set.Identify`
- `Fastpath`, `Net`, `Exec`, `Sched`, `Syscall`, `Yield`, `Leak`, `Cleanup`, `Sets`, `Lookup`, `Source`
- `Build`, `Build.Flags`, `Options`, `GoEnv`, `Options.GoEnv`, `Sum`
- `Write`, `WriteFor`, `Check`, `ErrUnknownToolchain`, `UnknownVersionPhrase`, `KnownGoVersions`
- `Key`, `KeyFormat`
