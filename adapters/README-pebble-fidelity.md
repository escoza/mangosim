# Pebble under mangosim: what the simulator gives it, against Linux

Scope: `github.com/cockroachdb/pebble/v2` v2.1.7 with the compat entries in
`compat/compat.go` (pebble/v2 vfs and rawalloc, procfs v0.10.1; rows in
`compat/X7.md`). This list is the input to the pebble adapter's
triage: a sweep finding that rests on a row marked **kinder**, **stricter** or
**not compared** is a simulator question first, and is not reported until it
reproduces on the Linux path pebble really takes (`vfs/default_linux.go`).

How it was made: every OS call in pebble's `vfs` (`default_linux.go`,
`default_unix.go`, `file_lock_unix.go`, `disk_usage_linux.go`,
`fadvise_linux.go`, `vfs.go`), the wasm imports of a guest that opens,
writes 1000 synced keys, closes, reopens and reads them back (the spike in
the compat PR), and that guest's trace. The guest imports exactly these host
calls: WASI `path_open`, `fd_close`, `fd_read`, `fd_write`, `fd_pread`,
`fd_pwrite`, `fd_seek`, `fd_sync`, `fd_filestat_get`, `fd_filestat_set_size`,
`fd_fdstat_get`, `fd_fdstat_set_flags`, `fd_readdir`, `path_filestat_get`,
`path_create_directory`, `path_remove_directory`, `path_rename`,
`path_unlink_file`, `path_link`, `path_readlink`, `clock_time_get`,
`poll_oneoff`, `random_get`, `sched_yield`, and `mangosim.flock`. No mmap
(`mangosim.mmap` is not imported), no `fd_allocate`, `fd_advise`,
`fd_datasync` or statfs call. Neither trace run showed an ENOSYS, EINVAL or
nosys line. The host does not trace every call: it traces calls it does not
support (`unsupported ... returns ENOSYS`) and the refusals it names (the
`link ...: EXDEV (no hard links)` line), so the absence of those lines plus
the import list is the evidence, not a per-call log.

Columns: **Linux** is what pebble does on Linux (the path CockroachDB runs);
**mangosim** is what the overlay calls and what the host does; **vs Linux** is
matches / stricter (the sim loses or refuses more, a false-positive risk) /
kinder (the sim keeps or allows more, a false-negative risk) / not compared;
**Grounding** cites `docs/grounding.md` rows (whose evidence is the
`probes/linux/testdata` fixtures) or says that nothing compares it.

| Behaviour | Linux (pebble v2.1.7) | mangosim | vs Linux | Grounding |
|---|---|---|---|---|
| File fsync (WAL sync on a `Sync` commit, sstable and MANIFEST finish) | `SyncData` = `fdatasync`; `Sync` = `fsync` | both are `os.File.Sync`, host `fd_sync` (the host serves `fd_datasync` the same way) | matches for durability; `fdatasync` may skip metadata on Linux, which the sim never does (kinder, metadata only) | D1, D5 (`-fsyncerr linux`); `fdatasync` vs `fsync` not compared |
| `SyncTo` (sstable and WAL writer periodic sync, `BytesPerSync`) | on ext2/3/4: `sync_file_range(WRITE\|WAIT_BEFORE)`, **not** a durability point, `fullSync` false; other filesystems: `fdatasync` | full `fsync`, `fullSync` true (`default_unix.go`'s behaviour) | **kinder** on ext4: data the sim makes durable at `SyncTo` is only queued for writeback on Linux. A bug that needs `SyncTo` not to persist is invisible here. Also **stricter**: `-fsyncerr` and `-lostfsync` faults land on these fsyncs, which Linux ext4 does not issue as fsyncs, and a lost one leaves the file unsynced. A full `SyncTo` also ratchets pebble's `syncOffset` to the whole offset, so `Close` skips its catch-up sync when nothing was written after it, where ext4 on Linux (`fullSync` false) still syncs at `Close`. A finding that needs a fault on a `SyncTo` fsync is not a Linux finding | not compared on Linux. `TestPebbleSyncTo` (`compat/pebble_test.go`) shows the sim reaches `SyncTo` and makes the data durable: a power loss keeps every key up to the WAL's last `SyncTo`, where a `SyncTo` that does not fsync keeps only up to the last WAL rotation (about 1000 to 1700 fewer keys in the test's kills); the test fails with "precondition not met" if no `SyncTo` reached the overlay on the current WAL before the kill |
| Directory fsync (after creating the WAL, MANIFEST, marker files) | `OpenDir` (`O_CLOEXEC`) then `fsync` | `OpenDir` (`O_RDONLY`) then `fd_sync` on the dir | matches with `-fs ext4` / `-fs xfs`; the posix default is **stricter** (file fsync alone does not commit a new name) | D1, P2 ([d2-ext4](../probes/linux/testdata/d2-ext4.json), [d2-xfs](../probes/linux/testdata/d2-xfs.json)) |
| Un-fsynced data and names at a power loss | lost or written back by the periodic commit (ext4 names ~5 s, data ~30 s) | posix: never persisted; `-fs ext4` / `-fs xfs`: measured commit and writeback times | posix **stricter**; `-fs` profiles match the 6.1 fixtures; idle 6.18/7.2 differ for un-fsynced new files (grounding "Profile changes needed for 6.18/7.2", items 1-2) | D2, D4, P2 ([d2-ext4](../probes/linux/testdata/d2-ext4.json)) |
| Torn appends at a power loss (WAL tail, sstable tail) | in-order prefix on ext4 `data=ordered` / XFS | `-torn`: `posix` (any sector) by default, `ordered` under `-fs ext4` / `-fs xfs`, 512 B sectors | posix **stricter**; `ordered` matches | D3, D12 ([d3-ext4](../probes/linux/testdata/d3-ext4.json), [d3-xfs](../probes/linux/testdata/d3-xfs.json)) |
| Overwrite in place (WAL recycling writes over an old log file) | old or new per block after a crash | under `ordered` (`-fs ext4` / `-fs xfs`) a 4 KiB page wholly below the durable size comes back whole, old or new; the page holding the old end of a grown file can come back mixed at a sector boundary beside the old end; `posix`, `writeback`, `ordered512` and `ordered` under `-fs posix` tear per 512-byte sector | **kinder** than a disk with atomic 4 KiB writes for two writes into one page with a writeback of the page between them (both or neither here when both are dirty at the crash); **stricter** in the page holding a grown file's old end (the disk writes the page back at once); not compared otherwise (no overwrite fixture) | D12 (the page grain is assumed from the device, not probed) |
| Rename (CURRENT/marker/OPTIONS temp file renamed over, `atomicfs`) | atomic; on ext4 the renamed file's data is durable when the rename commits (old data before, new after; measured) | `path_rename`; `-fs ext4` flushes the renamed file's data at the rename commit; posix default strict (`rename-over-unsynced`) | matches with `-fs ext4` / `-fs xfs`; posix **stricter** | D7 ([d7-ext4](../probes/linux/testdata/d7-ext4.json), [d7-xfs](../probes/linux/testdata/d7-xfs.json)) |
| Hard link (`vfs.LinkOrCopy`: checkpoints, ingestion with `Link`) | `link(2)` succeeds, same inode | `path_link` always `EXDEV` (`host/fs.go`, `pathLink`), nothing created; `LinkOrCopy` copies instead (EXDEV is not exist/not-exist/permission) | **differs**: a copy is a new inode with its own durability; checkpoint and ingest tests see copy semantics (a later write to the source does not show in the "link") | not compared; sim side `TestLinkNotSupported` (`host/syscall_test.go`), `TestPebbleUnderHost` (`LINK true`, `COPY linked`) |
| Unlink, mkdir, rmdir (obsolete file deletion, `RemoveAll`) | as POSIX; durability needs a dir fsync | `path_unlink_file`, `path_create_directory`, `path_remove_directory` on the namespace journal | matches for the namespace rules D1 covers (new names); removals' durability without a dir fsync not compared | D1 (names), removals not compared |
| `ftruncate` (`fd_filestat_set_size`) | ordered with the journal; growing truncate sparse | host truncate with fault draws | truncate-up under `full` matches (both sparse, a hole); truncate-down ordering unknown | D9 |
| Preallocation (`Preallocate`, WAL `PreallocateSize`) | `fallocate(FALLOC_FL_KEEP_SIZE)` | no-op (`default_unix.go`'s) | **kinder**: ENOSPC cannot surface at preallocation, only at the write; no space is reserved | not compared |
| Readahead and fadvise (`Prefetch`, `FADV_SEQUENTIAL`/`RANDOM`) | `readahead(2)`, `posix_fadvise` | no-ops (`fadvise_generic.go`, `default_unix.go`) | performance only, no correctness effect | not compared (none needed) |
| File lock (`Lock`, the `LOCK` file) | `fcntl(F_SETLK, F_WRLCK)` whole-file POSIX record lock, per process; plus the in-process `lockedFiles` map | `flock(LOCK_EX\|LOCK_NB)` on the host's per-node flock table (per open file description, released at close or death); same `lockedFiles` map | matches for one pebble per process and for a second process (EAGAIN while held); differs where the lock kinds differ: a POSIX lock is dropped when the process closes *any* fd of the file, a flock is not | host flock vs Linux: `TestProcFlock`/`TestProcFlockNative` (`host/proc_test.go`), `host/MMAP.md` "flock"; fcntl vs flock not compared; sim side `TestPebbleUnderHost` (`LOCKED true`) |
| Disk usage (`GetDiskUsage`: compaction disk-space checks, `DiskFull` detection) | `statfs` | `ErrUnsupported`, which pebble treats as "keep the last value" (`compaction.go`) | **kinder**: low-disk-space and disk-full paths never run; `-enospc` still fails writes | not compared |
| ENOSPC and EIO on writes and syncs | per-sector, persistent EIO; ENOSPC by space | `-eio p`, `-enospc p` memoryless per op; short writes per folio | **stricter** (EIO vanishing on retry is not disk behaviour); short-write granularity unverified | D6, D10 |
| Failed fsync then retry (fsyncgate) | errseq_t: the error is reported once, the dirty pages are dropped | `-fsyncerr linux` | matches on `linux`; posix default **kinder** (a retry persists) | D5 |
| Lost fsync (`-lostfsync`) | not a Linux behaviour on a healthy drive | fsync returns OK and persists nothing until a later fsync or (with `-fs`) the periodic commit | **stricter** by design: an adversarial fault, not a Linux model | D2, D15, D16 |
| Kill -9 vs power loss | kill keeps the page cache; power loss drops it | same | matches | D4, P1 |
| Fsync and I/O latency (WAL group commit, disk-health stall detector) | real latencies on every op | only fsync takes virtual time (`FsyncLat`); reads and writes take 0 s; `Config.Ctx` / wall limits | **kinder** for timing: the disk-health checker's stall detector does not fire (C5 spike), write stalls from slow writes cannot happen | D13 |
| `stat` fields pebble reads (size, mode, `DeviceID` from `st_dev`) | real values | size and type real; `st_dev` 1 (major 0, minor 1 by the overlay's `new_decode_dev` split), `nlink` 1, all times the current virtual time | size and type match; times and `nlink` differ (pebble's correctness does not read them); not compared | not compared |
| Directory listing order (`List` at open, obsolete file scan) | ext4 hash order | the host's order | not compared (pebble sorts what it lists) | not compared |
| mmap, `O_DIRECT`, `O_SYNC`/`O_DSYNC`, `copy_file_range` | pebble v2.1.7's library code uses none of them on Linux | not imported | n/a | n/a |

## What this means for the pebble sweep

- Run disk arms under `-fs ext4` with `-torn` (`ordered`) and `-fsyncerr linux`:
  that is where rows D1, D3, D5, D7 and P2 match Linux. The posix defaults are
  stricter and give findings Linux would not.
- Treat as simulator gaps until shown on Linux: anything that needs `SyncTo`
  to not persist (sync_file_range), a hard link's shared inode, preallocation
  ENOSPC, the disk-space checks, the disk-health stall detector, and
  fcntl-specific lock release.
- `-lostfsync` is an adversarial arm by design (row D2): a durability loss it
  causes is the expected result (C5: 35 of 100 seeds at p 0.05), not a pebble
  bug.
- EIO and ENOSPC end in pebble's deliberate fatal or panic (C5); a finding
  there needs the D6 caveat (memoryless EIO).

## The spike (compat PR)

`mangosim exec` has no `-fs` flag (the filesystem profile is a scenario flag of
the raft commands and a `disk.Mode.FS` field of `host.Config`), so the spike
ran the guest twice ways: as a test binary under `mangosim exec` (default posix
disk, seeds 1:2, 2 runs: stable-pass both) and as a main guest built with
`mangosim build -o` under the plain runner with `-trace` (2 runs, seed 1,
identical traces). `TestPebbleUnderHost` and `TestPebbleCrash` in
`compat/pebble_test.go` run pebble under `disk.FSExt4` with 1 ms
fsyncs, including a power loss and a kill -9 in the middle of 1000 synced
writes.
