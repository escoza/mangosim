# host: mmap and flock (`mmap.go`)

Status: pilot spec (Code of Code section D, an experiment). Read this before
changing `host/mmap.go`, the mapping hooks it calls in the file imports
(`fd_write`, `fd_pwrite`, `fd_filestat_set_size`, `path_open` with `O_TRUNC`,
`fd_sync`) or `mangosim/mmap`; update it in the same PR as any behaviour change.
`MMAP.md` is the reference (imports table, coherence and durability details,
the bbolt/etcd/x-sys build); this file states what must stay true. It is not
folded into one file because `compat/_overlay` sources cite `host/MMAP.md`.

## Purpose

wasm has no virtual memory and WASI preview 1 has no `mmap` or `flock`.
`mmap.go` gives the guest a **mapping registry** (guest memory
`[ptr, ptr+len)` shows file bytes `[off, off+len)`) kept coherent with the
simulated disk's page cache, and a per-node-incarnation `flock` table, so that
stores such as bbolt run under the sim with the page cache's durability.

## Interface

- Imports in module `mangosim`, installed by `Sim.installMmap` (`mmap.go:64`):
  `mmap(fd, off, len, ptr, prot)`, `munmap(ptr, len)`, `msync(ptr, len)`,
  `flock(fd, how)`, `fcntl_lock(fd, cmd, type, whence, start, len, out)`; each
  returns an errno (`mangosimMmap`, `mangosimMunmap`, `mangosimMsync`,
  `mangosimFlock`, `mangosimFcntlLock`).
- Node state: `node.maps []*mapping`, `node.mmem`, and the lock table
  `root().locks`, a map from inode number to `*flockState`; `root().recLocks`,
  the fcntl locks per inode number, sorted by start (`fcntllock.go`).
- Hooks: `push(in, from, to)` (page cache to mappings), `pull(in)` and
  `pullAll()` (writable mappings to page cache), `closeFile`, `unlock`,
  `hasWritableMaps()` (snapshot guard), `cloneMaps` (snapshot copy).
- Guest side: package `mangosim/mmap`; libraries that cannot import it
  carry the same `//go:wasmimport` lines in `compat/_overlay`.

## Invariants

1. **Mapping arguments are validated before any state changes.** A bad fd or a
   directory is `BADF`; negative offset, zero length, a range outside guest
   memory, or an overlap with a live mapping's guest range is `EINVAL`
   (`mmap.go:87-105`). `munmap` and `msync` act on the whole mapping and need
   its start address; any other `ptr` is `EINVAL` (`findMap`, `mmap.go:113`;
   `mangosimMsync`, `mmap.go:141`).
2. **Coherence holds at host-call boundaries.** Every change to a file's page
   cache is pushed into every mapping of that inode before the host function
   returns; writable mappings are pulled before the host reads, writes,
   truncates or syncs the file, on `munmap`/`msync`, and when the node dies.
   Test: `TestMmapCoherence`.
3. **A mapping has the page cache's durability and no more.** A pulled store is
   a dirty sector, durable only after fsync or msync; power loss pulls, then
   crashes the disk; kill -9 keeps it; lost fsync and injected EIO apply to
   `msync` as to `fd_sync` (`msync` calls `syncInode`, `mmap.go:149`). `msync`
   syncs the whole file, which is stronger than Linux (`MMAP.md`). Tests:
   `TestMmapDurability`, `TestMmapMsyncLost`.
4. **Pull never grows a file and draws no fault.** It stores only runs that
   differ, with `disk.Poke`; stores past EOF are dropped (`MMAP.md`,
   Coherence).
5. **flock has Linux semantics on open file descriptions, with one
   difference.** A request in the held mode succeeds; otherwise the
   description's existing lock is removed before the conflict check
   (`mmap.go:182-189`); a conflict is `EAGAIN` even without `LOCK_NB`, because
   blocking in the host would block the holder's goroutine (`mmap.go:153-159`).
   Guest wrappers retry in virtual time. Child processes of a node share its
   table (`node.root`). Tests: `TestProcFlock`, `TestProcFlockNative` (the
   same steps natively on Linux).
6. **Snapshots refuse writable mappings** (`hasWritableMaps`, `mmap.go:347`);
   read-only mappings and locks are cloned with inodes and holders remapped
   (`cloneMaps`, `mmap.go:363`).
7. **Zero cost without mappings**: the hooks test `len(n.maps)` first.
8. **Mappings and locks belong to the incarnation** and die with it.
9. **fcntl locks have Linux semantics on processes, with one difference.** The
   node's guest and its child processes are the processes. A lock of one never
   conflicts with another of its own, a request replaces what the process held
   in its range, and any close of the file or the process's end drops them.
   The difference: a wait that Linux ends with `EDEADLK` goes on. Tests:
   `TestFcntlLock`, `TestFcntlLockNative` (the same program on Linux),
   `TestRecLockModel` (the table against a per-byte model), `TestCloneRecLocks`.

## Determinism and trace obligations

- `mmap.go` draws from no stream and writes no trace line. The only fault
  draws are those of the disk path `msync` calls (`syncInode`), the same as
  `fd_sync`.
- Copies between guest memory and the page cache charge no virtual time beyond
  the disk model's own. Lock waits are the guest's virtual sleeps, so they are
  deterministic, and cost one host call per waiter per virtual millisecond.
- A change to which stores reach the page cache, or when, changes disk
  contents and so the traces of any guest that maps files. The hashcheck
  lanes (kv, raft) do not map files, so the `TestMmap*` tests and the bbolt
  probes are the guard.

## Non-goals

- No `MAP_PRIVATE`, no sub-range `munmap`/`msync`, no page protection (a store
  into a read-only mapping is not caught), no cross-node locks, no wake-up on
  lock release (`MMAP.md`, Coherence limits and flock).
- Range-limited msync is not built (it needs a range sync in `disk`).
- Snapshots of writable mappings are not supported.

## Covers

- `installMmap`, `mangosimMmap`, `mangosimMunmap`, `mangosimMsync`, `mangosimFlock`
- `fcntllock.go`: `mangosimFcntlLock`, `recRange`, `recConflict`, `setRecLock`,
  `dropRecLocks`, `putRecLocks`, `cloneRecLocks`
- `mapping`, `flockState`, `findMap`, `push`, `pushOne`, `pull`, `pullAll`,
  `setLock`, `unlock`, `closeFile`, `hasWritableMaps`, `cloneMaps`
