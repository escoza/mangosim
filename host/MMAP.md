# mmap and flock under mangosim

wasm has no virtual memory and WASI preview 1 has no `mmap` or `flock`. Stores such as bbolt (and so raft-boltdb and raft-wal's metadb) need both. The open upstream wasm PRs for bbolt (#976, #1274) copy the file into a byte slice once, which is neither coherent with later writes nor durable. mangosim instead keeps a **mapping registry** in the host.

## Imports (module `mangosim`)

| import | meaning |
|---|---|
| `mmap(fd, off i64, len, ptr, prot) errno` | guest memory `[ptr, ptr+len)` shows file bytes `[off, off+len)` of the file open at `fd`. The host fills it now (zeros past EOF). `prot&2` makes it writable. Overlapping guest ranges are EINVAL. |
| `munmap(ptr, len) errno` | removes the mapping that starts at `ptr` (EINVAL if none). A writable mapping's stores are pulled into the page cache first. |
| `msync(ptr, len) errno` | `msync(MS_SYNC)`: pull, then fsync the **whole file**, through the same path as `fd_sync` (fsync latency, `-eio`, `-lostfsync` draws). |
| `flock(fd, how) errno` | `flock(2)` with Linux bits (SH 1, EX 2, NB 4, UN 8) on the open file description. |
| `fcntl_lock(fd, cmd, type, whence, start i64, len i64, out) errno` | `fcntl(2)` record locks, owned by the process: `cmd` 0 gets, 1 sets; Linux's lock types (read 0, write 1, unlock 2) and whence. A get writes the conflicting lock's type, start, length and pid at `out`; a set that conflicts (`EAGAIN`) writes its own. |

The guest side is `mangosim/mmap` (`Map`, `Unmap`, `Sync`, `Flock`). Libraries that cannot import it carry the same `//go:wasmimport` lines in their overlay files (`compat`). The guest allocates the slice with `make` and keeps it reachable until unmap; the wasm GC does not move objects, so the address stays valid, and a `[]byte` holds no pointers, so host writes cannot confuse the GC.

## Coherence

The guest is one wasm thread, and it only runs between host calls. So coherence needs to hold at host-call boundaries only, and two directions are enough.

- **Page cache to guest (push).** Every change to a file's page cache: `fd_write`/`fd_pwrite` (including the landed prefix of an ENOSPC write), `fd_filestat_set_size` (both shrink and grow), and `path_open` with `O_TRUNC`, copies the changed range into every mapping of that inode before the host function returns. The guest's next instruction sees the new bytes. Bytes past EOF read as zeros, so a mapping larger than the file follows it as it grows. This is what bbolt's "remap after grow" relies on.
- **Guest to page cache (pull, writable mappings only).** Before the host reads, writes, truncates or syncs the file, on `munmap` and `msync`, and when the node dies (kill, power loss, or its own exit), the host compares each writable mapping with the page cache. It stores only the runs of differing bytes, with `disk.Poke`, which draws no fault, marks the sectors dirty and never grows the file (stores past EOF are dropped, which is `SIGBUS` territory on Linux). The pulled runs are pushed to the other mappings of the file. Two writable mappings that changed different bytes of one sector both keep their change.

Limits:
- Two mappings of the same file see each other's stores only at the next host call that touches the file, not instantly as with shared physical pages.
- A store into a read-only mapping is not caught (wasm has no page protection), and it is overwritten by the next push. bbolt's mapping is read-only and bbolt never writes through it.
- `MAP_PRIVATE` is not offered, so a private writable mapping of an `O_RDONLY` fd (legal on Linux) is EINVAL; and there is no `mprotect`, so a mapping's writability is fixed at `mmap`.
- The access mode is checked as `mmap(2)` checks a shared mapping: EACCES for any mapping of an `O_WRONLY` fd, and for a writable one of an `O_RDONLY` fd (`fileFD.mmapAccess`; `TestXsysMmapAccessMode`).
- `munmap` and `msync` take the mapping's start address and act on the whole mapping. A subrange (a `ptr` that is not a mapping start) is EINVAL; Linux allows subranges.
- **msync is stronger than Linux.** Linux `msync(MS_SYNC)` is `vfs_fsync_range(start, end, datasync=1)`: only that range. mangosim fsyncs the whole file, including data from `write()` and other mappings. An engine that msyncs a subrange and relies on the rest staying unsynced (Badger- or LMDB-style) can pass under mangosim while being broken on Linux. Range-limited msync needs a range sync in `disk` and is not built.

The cost is zero for a node with no mappings: every hook checks `len(n.maps)`. With read-only mappings, a write costs one extra copy of the written bytes per mapping.

## Durability

A mapped byte is a page-cache byte, so it has exactly the page cache's durability (`disk/crash.go`):

- A store reaches the page cache at the next pull, as a dirty sector. It becomes durable only through `fsync` of the file or `msync` of the mapping.
- **Power loss** first pulls (on a real OS the stores are already in the page cache), then `disk.Crash` runs. In drop mode an unsynced store is lost. In torn mode it survives or not per sector, like any dirty sector.
- **Kill -9** without power loss keeps the store, because the page cache survives.
- **A crash scope's image** (SPEC.md "Crash scope") gets the stores of the node tree's writable mappings by `pullInto`: the bytes a pull would store, stored into the image's page cache only. The live page cache and the other mappings are left as they are, so a candidate the run takes no image at changes nothing the guest sees.
- A **lost fsync** (`-lostfsync`) or an injected **EIO** on `msync` behaves as on `fd_sync`.
- After a restart the new incarnation maps the post-crash page cache. Mappings and locks belong to the incarnation and die with it.

`host/mmap_test.go` checks each of these with `mangosim/mmap/probeguest`. `TestMmapCoherence` covers a write through another fd being visible at the next instruction; growing writes; truncate; `O_TRUNC`; offset mappings; unmapped slices no longer following the file; and the writable cases. `TestMmapDurability` covers msync-then-power-loss, kill -9, and torn mode giving both outcomes over 12 seeds. `TestMmapMsyncLost` covers lost fsyncs.

## flock

There is one lock table per node incarnation, keyed by inode. Holders are open file descriptions. The node's child processes (X5, `proc.go`) share that table, so a child that opens the locked file itself has a description of its own and conflicts with its parent's lock, as on Linux; a process's locks are released when it exits or is killed. (Before the Pebble spike's `TestLock` finding, each child process had a table of its own.) A child's stdio slot that names a parent file (`cmd.Stdin = f`) is the parent's open file description itself, as on Linux: one offset, and one lock, which a flock through either fd converts or releases, and which stays held until the description's last fd closes (`fileFD.shared`), so a child that exits or is killed does not release a lock its parent's fd still holds, and the parent's close does not release one an inheriting child still holds. `TestProcFlock` runs the same steps natively on Linux and requires the same results. Linux semantics apply (`flock_lock_inode`): a request in the mode already held succeeds; otherwise the description's existing lock is **removed before the conflict check**, so a conversion is not atomic and a failed SH->EX upgrade leaves no lock at all; `close` releases, and death releases everything. The probe test checks two cases against observed Linux behaviour: a failed upgrade lets another description's EX|NB succeed, and two SH holders that both ask for a blocking EX do not deadlock (one wins at once). A conflicting request returns `EAGAIN` **even without `LOCK_NB`**, because blocking in the host would block the whole guest, including the goroutine that holds the lock. The guest wrappers (`mmap.Flock`, the fileutil overlay's `flockLockFile`) retry every millisecond of virtual time, and bbolt's own loop retries every 50 ms. The waits are deterministic, because retry times are virtual. They are not woken by the release event: a wake-up would need a host subscription that `poll_oneoff` can wait on alongside the guest's other goroutines, which is not built. The cost is one host call per waiter per virtual millisecond. There are no cross-node locks: each node has its own disk.

## fcntl locks

`syscall.FcntlFlock` (the `syscall` set) reaches `fcntl_lock` (`host/fcntllock.go`). Each lock is a byte range of a file, and a process owns it: the node's guest or one of its child processes. The rules are Linux's:

- Locks of one process never conflict, whichever fd or goroutine took them. So in a test without child processes, a valid request always succeeds. That is also what makes these locks useless between goroutines on Linux.
- Two processes conflict when their ranges overlap and one of the two locks is a write lock.
- A request replaces what the process held in its range, splitting or joining locks as needed.
- Closing any fd of the file drops all the process's locks on it, and so does the process's end.

The table belongs to the node incarnation, like flock's, and the two kinds do not see each other. `F_SETLKW` waits by retrying every virtual millisecond, for the range it named when the wait began: a conflicting set writes the request's range at `out`, counted from the start of the file, and the wrapper retries that. Two processes that wait for each other never get `EDEADLK`, as they would on Linux: they wait until the run's limit. Open-file-description locks (`F_OFD_SETLK`) are `EINVAL`. `F_GETLK` reports the child's pid as its parent sees it, and 3 for the node's own guest.

`TestFcntlLock` runs `testdata/fcntltest`, a parent with child processes, and `TestFcntlLockNative` runs the same program on Linux: both must print the same lines. `TestRecLockModel` holds the table to a per-byte model over random requests.

## stdlib `syscall` set (`stdoverlay`)

`installMmap` also registers the imports of the stdoverlay `syscall` set (`stdoverlay/syscall.go`, `stdoverlay/SPEC.md`). Each stub has its own import, so the host fixes the name it reports; the guest passes no string.

| import | class | meaning |
|---|---|---|
| `syscall_set() 0` | marker | no-op, no trace line; the set's init calls it so a built wasm shows the set |
| `statfs() errno` | stub | `syscall.Statfs`: `nosys("syscall: ", "statfs")` |
| `unixrights() errno` | stub | `syscall.UnixRights` (returns nil): `nosys("syscall: ", "unixrights")` |
| `setsockopt_linger() errno` | stub | `syscall.SetsockoptLinger`: `nosys("syscall: ", "setsockopt_linger")`. The guest's `net` is the fake net, and a raw fd from `RawConn.Control` is not a simulated connection |
| `getrusage() errno` | stub | `syscall.Getrusage`: `nosys("syscall: ", "getrusage")`. A real answer would invent CPU time |
| `mkfifo() errno` | stub | `syscall.Mkfifo`: `nosys("syscall: ", "mkfifo")`. The disk holds no FIFOs, so the name it asks for must not appear |

A stub traces `unsupported syscall: <name> returns ENOSYS` and returns ENOSYS, or under `StrictUnsupported` ends the guest with `Unsupported{Call: "syscall: <name>"}`. `syscall.Flock` uses `flock` above and `syscall.FcntlFlock` uses `fcntl_lock`. `SOL_SOCKET`, `SO_LINGER`, `RUSAGE_SELF`, `Linger` and `Stat_t.Rdev` (0 for a file on the disk, which holds no device nodes; 0x103, Linux's `/dev/null`, for the null device and fds 0-2, set in the guest from the filetype the host reports) are compile-only and reach no import. The set's names that need no import: `O_NONBLOCK` and `O_NDELAY` are Linux's flag value, and the wasip1 open ignores it, so a regular file opens as without it, as Linux's open(2) does; `Access` is a `syscall.Stat` checked against the owner bits (one user; `X_OK` only for a directory; `EINVAL` for an unknown mode bit), like the x/sys overlay's; `Getpgrp` is the caller's pid, since a process always leads its own group (`StartProcess` refuses `Setpgid`/`Pgid`).

## Snapshots (fork)

Read-only mappings and locks are copied into a snapshot, with inodes and holders remapped to the cloned disk. The restored guest memory already holds the mapped bytes. A snapshot with a **writable** mapping is refused, because unpulled stores live only in guest memory and the restored instance's memory would need a pull before the first host call.

## Build: bbolt, boltdb/bolt, etcd fileutil (`compat`)

`go build -overlay` refuses to replace or add files under GOMODCACHE. So `compat.Write` (CLI: `go run ./compat/mkoverlay`) does three things:
- it copies each supported module **unchanged** into an output directory;
- it adds `replace` directives for the copies to a copy of the build's modfile;
- it writes an overlay JSON that maps our files over the copies.

The build info of a binary records each directory `replace` path (`-trimpath` leaves it), so that binary depends on the output directory. For a guest's `go build`, `compat.WriteGuest` (`mkoverlay -guest`; `mangosim build -o` does the same) copies nothing: the modules, and any module the modfile replaces with an absolute directory, sit at fixed paths under `/mangosim-compat-virtual/` that exist only in the overlay, so the wasm is the same for any output directory, checkout path and module cache. `go test` and `go vet` cannot use those flags (vet runs in each package's directory, which is not on disk); `compat.Write` and `compat.Prepare` (used for `go test -exec 'mangosim exec'`) keep the copies.

Upstream bytes are never edited. Each edit is pinned to the upstream file's sha256, and other versions are refused.

| module | edits |
|---|---|
| `go.etcd.io/bbolt` v1.5.0 | add `bolt_wasip1.go` (flock, funlock, mmap, munmap, mlock no-ops on the registry; `fdatasync` is upstream's `boltsync_unix.go`), add `internal/common/bolt_wasm.go` (`MaxMapSize`, `MaxAllocSize` = 2 GiB), retag `bolt_unix.go` and `mlock_unix.go` with `&& !wasip1` (`unix_test.go` too, for `go test`) |
| `github.com/boltdb/bolt` v1.3.1 | the same for the old package, which raft-boltdb/v2 links for its migration helper |
| `go.etcd.io/etcd/client/pkg/v3` v3.6.4 | replace `fileutil/lock_flock.go` (the one-file flock overlay) |
| `github.com/gofrs/flock` v0.8.1 | replace `flock_unix.go` (the same host `mangosim.flock`, with a retry loop for the blocking `Lock`/`RLock`; rosedb's lock) |

`targets/raft/modfiles/raft-x2.mod` is `targets/raft/modfiles/raft-4c8f61a.mod` plus raft-boltdb/v2 v2.4.2 and raft-wal v0.5.0. It keeps `hashicorp/raft` at 4c8f61a and go-metrics at v0.5.4 (which has `compat`) by `replace`, because raft-wal requires raft v1.8.0. The raft guest's `-store bolt|wal` exists only with `-tags mangosim_x2` (`raftguest/store_x2.go`, `raftguest/x2store`). The default build still uses the in-repo store and does not link any of this.

`compat/compat_test.go` runs 66 of bbolt v1.5.0's own tests under the host: open and its error paths, put/get, every `TestTx_*`, initial mmap size, large puts and deletes that grow the file through several remaps, and read-only open. It also runs all 64 tests of `internal/freelist`. Two open tests are excluded because they skip themselves: they need the OS page size to equal bbolt's 4 KiB, and wasm pages are 64 KiB.

## x/sys/unix overlay (`compat`, any version)

`golang.org/x/sys/unix` gets one overlay file
(`compat/_overlay/golang.org/x/sys@any/unix/mangosim_wasip1.go`, `compat/X7.md`).
Its calls are real (a host or stdlib path with Linux semantics), emulated
(a deterministic answer from the host, traced), or host stubs (`nosys`,
`xsys: <name>`: `ENOSYS`, or the end of the guest under `StrictUnsupported`,
which `mangosim exec` classifies `unsupported`). No call answers `ENOSYS` in the
guest. Anything not listed is undefined: a build error names it.

| Calls | Class | How |
|---|---|---|
| `Mmap`, `Munmap`, `Msync`, `Flock` | real | the imports above; `MAP_SHARED` of a file only; `Msync` start page-aligned in its mapping |
| `Fallocate` (mode 0) | real | WASI `fd_allocate`, posix_fallocate; other modes `EOPNOTSUPP` |
| `Open` ... `Rmdir`, `Fsync`, `Stat`, `Get*id` | real | `syscall` |
| `Link`, `Linkat` | real; the mixed-dirfd shape a stub | WASI `path_link`. The disk holds no hard links, so the host answers as link(2) does across mounts, `EXDEV`, after Linux's own checks in their order (a missing source, a new parent that is missing or not a directory, an existing target); nothing is created. Both dirfds `AT_FDCWD` go through `syscall.Link` (upstream's cwd resolution); one `AT_FDCWD` and one real dirfd is refused by the host (`mangosim.xsys_linkat`, `xsys: linkat`), because WASI's `path_link` has no working directory to name for that side and handing it `-100` would answer `EBADF`, Linux's answer for a descriptor that is not open, which `AT_FDCWD` is not; two real dirfds go to `path_link`, where a descriptor that is not open is `EBADF` and one that is not a directory is `ENOTDIR`, as Linux answers a bad dirfd. Flags other than 0 and `AT_SYMLINK_FOLLOW` are `EINVAL`, and `AT_SYMLINK_FOLLOW` changes nothing (no symlink to follow) |
| `Access` | emulated | a stat, owner bits |
| `Chmod`, `Fchmod` | emulated | a stat, the mode not stored (WASI has no permission bits), upstream's own wasip1 body: succeeds iff the stat does |
| `Major`, `Minor`, `Mkdev` | pure function | bit arithmetic of Linux's 64-bit device number (x/sys `dev_linux.go`); computes a value from its arguments, keeps no state; no file, no host call, no trace line |
| `SignalName`, `SignalNum` | pure function | the syscall package's 28 signals, its constants as values; `SignalNum` wants the `SIG` prefix, 0 for a name it lacks, as x/sys's does |
| `Getpgrp` | emulated in the guest | the caller's pid: no process groups, a process leads its own group, as the exec set's refusal of `Setpgid`/`Pgid` says; no host call |
| `Umask` | emulated in the guest | a per-process mask tracked in guest memory (default `0o022`, kept as `mask & 0777` as Linux's kernel keeps it, set returns the old one, as `umask(2)` does); nothing applies it to a created mode, whichever package opened the file |
| `Madvise`, `Mlock*`, `Munlock*` | no-op | |
| `Getrlimit`, `Setrlimit` | emulated | `mangosim.xsys_getrlimit`, `xsys_setrlimit` |
| `Uname` | emulated | `mangosim.xsys_uname` |
| `IoctlGetTermios`, `IoctlSetTermios`, `IoctlGetWinsize`, `IoctlSetWinsize`, `IoctlGetInt`, `IoctlSetInt`, `IoctlSetPointerInt` | emulated for terminal requests, stub otherwise | `mangosim.xsys_ioctl`; `TIOCGPGRP` and `TIOCSPGRP` are terminal requests (`ENOTTY`) |
| `Mkfifo` | stub | `mangosim.xsys_mkfifo`: the disk holds no FIFOs, so the name must not appear |
| `Linkat`, one `AT_FDCWD` and one real dirfd | stub | `mangosim.xsys_linkat`: WASI's `path_link` has no working directory to name for the `AT_FDCWD` side, and `-100` there would be `EBADF`, Linux's answer for a descriptor that is not open, which `AT_FDCWD` is not |
| `Lutimes`, `Statfs`, `Kill`, `Setsid` | stub | `mangosim.xsys_lutimes`, `xsys_statfs`, `xsys_kill`, `xsys_setsid` |

Why each part D call is what it is. The callers are from the census clones
on the build box (a clones directory: incus 61d80fe, loki's vendor tree, nats,
minio and 12 others), counted with `grep -rhoE 'unix\.(Getrlimit|...)\('`:

- **Getrlimit** (21 calls). incus `incusd/daemon.go` reads `RLIMIT_NOFILE`
  and raises the soft limit to the hard one; `tklauser/go-sysconf` (via
  gopsutil) turns `NOFILE`, `NPROC`, `STACK` and `SIGPENDING` into sysconf
  values and treats an error as "unknown". A stub would end every such guest
  under `mangosim exec` at startup, which says nothing about the program. The
  host answers what a Go program sees on a stock Linux machine: `NOFILE`
  1<<20 soft and hard (the Go runtime raises soft to hard since Go 1.19, and
  1<<20 is docker's and many distributions' hard limit), `STACK` 8 MiB soft,
  `MEMLOCK` 8 MiB, `CORE` 0 soft, `MSGQUEUE` 819200, `NICE` and `RTPRIO` 0,
  the rest `RLIM_INFINITY`. A resource outside 0-15 is `EINVAL`. Trace line:
  `xsys: getrlimit 7 = 1048576 1048576`.
- **Setrlimit** (3). incus `daemon.go` sets `NOFILE`'s soft limit to its
  hard one (and fails startup on an error); `forkqemu` sets the limits a
  user configured. Linux's unprivileged checks: `Cur` above `Max` is `EINVAL`,
  raising `Max` is `EPERM`; otherwise the new limits last for the node's
  incarnation (a restart, or a child process, starts from the table; a
  snapshot copies them). No limit is enforced: an open past `NOFILE`
  succeeds. Trace line: `xsys: setrlimit 7 1024 4096 = ok`.
- **Uname** (17). incus `shared/osarch`, `internal/linux/kernel.go` and
  `shared/resources` map `Machine` to an architecture and parse `Release`
  as a kernel version; prometheus logs it. The answer is `Linux`, node name
  `mangosim`, release `6.8.0-mangosim`, version `#1 SMP PREEMPT_DYNAMIC mangosim`,
  machine `x86_64` (the guest's GOARCH is wasm, but callers want a Linux
  architecture name), domain name `(none)`. Trace line: `xsys: uname`.
- **Ioctl\*** (33, all `Ioctl` variants). `x/term`, `mattn/go-isatty` and logrus ask
  `TCGETS`/`TIOCGWINSZ` whether a descriptor is a terminal; incus
  `internal/linux/pty.go` sets termios and window sizes on a pty;
  `BLKGETSIZE64` asks a block device's size. No descriptor in the
  simulation is a terminal or a block device, and Linux answers these
  requests `ENOTTY` on a file, a pipe or a socket, so the host does too
  (`EBADF` on a closed descriptor; 0, 1 and 2 are always open): a terminal
  check says "not a terminal", as under CI. The host never returns success,
  so nothing is read or written through the argument. Any other request
  (`FIONREAD`, `FIONBIO`, ...) has semantics on such a descriptor that the
  host does not model, so it is a stub named with the request,
  `xsys: ioctl 0x541b`. Trace line: `xsys: ioctl 1 TCGETS = ENOTTY`.
- **Lutimes** (1, incus `internal/io` `SetModTime`, used when copying and
  unpacking). The host keeps no settable file times (`os.Chtimes` is
  accepted and changes nothing), so a success would claim a change no stat
  shows; it is a stub until a run needs it. Its build is what part D fixes
  for incus.
- **Statfs** (15). incus storage drivers and `shared/archive` read free
  space and the filesystem type (`Type` decides btrfs, zfs and tmpfs paths).
  The disk model has a capacity but no filesystem type that would mean
  anything to these callers; a stub, like the syscall set's `syscall.Statfs`.
- **Kill** (20). incus signals instance and helper processes it started;
  modernc libc signals itself to abort. The host delivers no signals (child
  guests, `proc.go`, are killed by `proc_kill`, not by pid and signal), so a
  stub. The wasip1 `syscall.Kill` would have exited the guest for its own
  pid and said `ESRCH` for any other, both wrong.
- **Setsid** (1, modernc libc's `setsid`). The simulation has no sessions; a
  stub.

Nothing here draws randomness or reads time, and a guest that does not
call them gets no new trace lines.
