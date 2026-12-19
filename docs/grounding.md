# Fault-model grounding

For every fault model and option the sim can inject, this table says what Linux
does, how we know, and whether the sim matches. It is the complete
inventory of those models and options. `TestGroundingComplete` in `probes/linux/grounding_test.go`
keeps it honest: exactly the 34 rows below, each with a grounding status, a
sim-vs-Linux verdict and evidence; every `M` row links a validating fixture and has
a `TestGrounding_<id>`; every fixture is linked from a row. Do not patch a sim model
to fit a row here without a new measurement.

## Reading the table

- **Grounding**: `M` measured on real Linux by a committed probe (fixture link),
  `C` cited (a claims.csv row of the research notes), `A` assumed or inferred from reading
  Linux source or from the sim's own comments, `C+A` cited for part of the row,
  assumed for the rest, `pending: <reason>` not grounded yet and why.
- **Sim vs Linux** (read from the sim code, not from running it): `matches`,
  `stricter` (the sim fails guests Linux would not: false-positive risk), or
  `kinder` (the sim hides failures Linux shows: false-negative risk). A row can be
  both; the first word is the dominant direction.
- Go file paths in the code font are relative to the module root (the
  directory holding `go.mod`), and each names a file there
  (`TestGroundingComplete` checks it); every other path in the code font is
  relative to the repository root. Line numbers are those of the commit this
  table was written on.

## Real-Linux measurements

Method. A 512 MiB sparse image on a loop device under `dm-log-writes`; the probe
(`probes/linux/disk/d2/main.go`) runs on the mounted filesystem and takes a
log mark at 0, 1, 5, 10, 30 and 45 s after it starts the create; the replay tool
(`probes/linux/disk/replay/main.go`) rebuilds the disk as of each mark and
loop-mounts it (journal recovery runs). Driver: `probes/linux/disk/run.sh`.
`mkfs.ext4` and `mkfs.xfs` were not on the VM image; `e2fsprogs` and `xfsprogs` were
installed with apt (logged in the ops notes, Decided by agent). One run per
filesystem; the 5 s and 30 s marks sit on the commit and expiry periods below, so a
boundary is known only to lie between two marks.

What a mark's state is. Only the **flushed** state is built: the writes covered by a
flush acknowledged before the mark, plus FUA writes. That is what a power loss leaves
on a drive with a volatile write cache that loses all of it (the strictest legal
drive). The case of a drive that keeps every write it acknowledged (write-through
cache, or a cache that survives power loss) is **not measured**: dm-log-writes logs a
completed plain write only when the next flush completes, but a mark at once, so the
log cannot say which plain writes had completed at a mark (row D16, pending). Every
"absent" or "zeros" below therefore holds for a cache-losing drive only; on a
write-through drive Linux may keep more, earlier.

Settings, as recorded in the fixtures (`env`; they are what the timings depend on):
kernel `6.1.0-54-cloud-amd64` (Debian 6.1.190-1); `vm.dirty_expire_centisecs` 3000,
`vm.dirty_writeback_centisecs` 500, `vm.dirty_ratio` 20, `vm.dirty_background_ratio`
10; `write_cache` `write back` and `fua` 1 on the dm device and both loop devices
(so the filesystems issue flushes and FUA). ext4 (`mke2fs 1.47.0`, defaults plus
`lazy_itable_init=0,lazy_journal_init=0`), from `/proc/fs/ext4/<dev>/options`:
`data=ordered`, `commit=5`, `delalloc`, `dioread_nolock`, `auto_da_alloc`,
`barrier`, `journal_checksum`. XFS (`mkfs.xfs 6.1.0` defaults: `crc=1`, `reflink=1`, internal log of 16384 blocks), mounted `rw,relatime,attr2,inode64,logbufs=8,logbsize=32k,noquota`, `fs.xfs.xfssyncd_centisecs` 3000. The full `xfs_info` and `dumpe2fs -h` are in the fixtures.

A file is created in `base/` (made durable beforehand) or in a new directory `nd/`
and 4 KiB of `A` is written; then, after a power loss at each mark:

| Variant | Guest does | ext4 | XFS |
|---|---|---|---|
| newfile_fsync | create, write, fsync(file), no dir fsync | name and data present from 0 s | name and data present from 0 s |
| newfile_bothfsync | as above plus fsync(dir) | name and data present from 0 s | name and data present from 0 s |
| newdir_fsync | mkdir, create, write, fsync(file) only | dir, name and data present from 0 s | dir, name and data present from 0 s |
| newfile_nofsync | create, write, no fsync | name absent at 0, 1, 5 s; at 10 s name present, size 4096, content all zeros; data present at 30 and 45 s | name absent at 0, 1, 5, 10 s; name and data present at 45 s; at 30 s present in 1 of 3 runs |
| newdir_nofsync | mkdir, create, write, no fsync | as newfile_nofsync (dir and name together) | dir and name absent at 0, 1, 5, 10 s; present with data at 45 s; at 30 s absent in 3 of 3 runs |

So with no fsync at all, on a cache-losing drive: ext4 makes the name durable between
5 and 10 s and the data between 10 and 30 s (in between, the file reads as 4096 zero
bytes); XFS makes name and data durable together between 10 and 45 s (no
zero-filled state seen). The XFS 30 s mark (taken at 30.10 s) falls on the 30 s
expiry and sync periods above, so the state there varies between runs: across three
runs newfile_nofsync was present at it once and absent twice, newdir_nofsync absent
three times. Three runs do not show a difference between the two variants, and none
is claimed. Read the XFS bound as between 10 and 45 s ("about 30 s"), not as a
measured instant; the tests assert only that bound (either state at 30 s). Why ext4 shows zeros at 10 s is not measured: it depends on
how the size and extent reach the journal before the data is written back, which may
depend on `delalloc` and `dioread_nolock` (both on here).

Appends and replacing renames (rows D3 and D7, E1; same method, settings and kernel,
2026-11-05; ext4 5 runs, XFS 3). `append_nofsync`: `base/a` exists, empty and durable;
40 chunks of 4 KiB are appended, chunk i at i s, with no fsync; the replay builds the
flushed state at every mark and also just after every flush in the log (`replay
-flushes`), which is every point at which a cache-losing drive's durable state changes.
`renameover_nofsync`: `base/a` holds 4 KiB of `O`, durable; `base/a.tmp` is written with
4 KiB of `A`, closed and renamed over `base/a`, with no fsync.

| Variant | ext4 | XFS |
|---|---|---|
| append_nofsync | the data is an in-order prefix in every state; empty to 10 s, then growing (24 of 40 chunks at 30 s in 5 of 5 runs), all 40 after the log ends; in 2 of 5 runs the 45 s state had the size of all 40 chunks with zeros in it: chunks 36-39, a tail, in the run that recorded which (the other run's replay predates that detail) | an in-order prefix in every state, the size never past the data (plain); empty to 10 s, empty or 6 chunks at 10 s, empty or 6, 16, 26 or 30 chunks at 30 s, 6-40 at 45 s (torn: holes of 17-40 chunks too), all 40 after the log ends (known gap: writeback timing below) |
| renameover_nofsync | the old data at 0, 1, 5 s, the new from 10 s | the old data at 0, 1, 5, 10, 30 s, the new at 45 s |

The ext4 zero tail is `dioread_nolock` (on here): the size and the unwritten extents
commit before the data I/O completes, and an unwritten extent reads as zeros; it is
the same mechanism as the d2 zeros at 10 s. Neither filesystem ever exposed the
replaced file empty or zero-filled, so the rename-over case is not lost data on
either (ext4's `auto_da_alloc`; XFS commits the rename and the data together).

What these rows can and cannot say about today's suspected artefacts:

- **File fsynced, its directory not (row D1).** Linux keeps the new name and data at
  every mark from 0 s on both filesystems (newfile_fsync, newdir_fsync). A guest
  whose file fsync succeeded and whose directory fsync was skipped or lost is in this
  case: nutsdb F1 (new files without a directory fsync), and etcdraft seed 26973 if
  the WAL file's own fsync succeeded (the trace records the directory fsync of
  `/data/etcd` as the lost one, then power loss 12.45 s later).
- **No successful fsync at all (rows D2, P2).** The no-fsync timings apply. At 12.45 s
  the nearest marks are 10 s and 30 s: on ext4 the name is present at 10 s and the
  data is zeros at 10 s and present at 30 s; on XFS name and data are absent at 10 s
  (at 30 s either state is possible, see above). etcdraft 26973 is in this case only if no fsync covering the WAL file and
  its directory chain succeeded before the cut.

Limits of the checker. `TestGroundingComplete` checks that rows, statuses, links,
fixtures and tests exist and agree in form; it does not tie a row's verdict word to
the fixture (a D1 marked `kinder` would pass). The `TestGrounding_<id>` tests assert
the observations; the verdicts are read from the sim code.

## Inventory

| ID | Model / option (code) | Sim vs Linux | Grounding | Evidence | Claim and risk |
|---|---|---|---|---|---|
| D1 | Dir fsync commits new names; file fsync does not unless `-ext4` (`Mode.FileSyncCommitsJournal`, `disk/model.go`, `disk/strict.go`; `-ext4` default off) | stricter: the default (posix) loses a created, written, fsynced file whose directory was never fsynced; `-ext4` and `-fs ext4` and `-fs xfs` (`Mode.FS`, `disk/writeback.go`, E1) match (`TestGrounding_D1` in `disk/grounding_test.go`) | M | [ext4](../probes/linux/testdata/d2-ext4.json), [xfs](../probes/linux/testdata/d2-xfs.json): file fsync alone leaves the new name and data durable at every mark from 0 s on both, even on a cache-losing drive (newfile_fsync, newdir_fsync) | The default is POSIX-strict, Linux on ext4 and XFS is not. The guests that depend on this row: nutsdb F1 (27/27 tagged seeds: new files fsynced, directory not), etcdraft store bug (b), and etcdraft 26973 if the WAL file's own fsync succeeded and only the directory fsync of `/data/etcd` was lost. Confirms the C78 inference. |
| D2 | `-lostfsync p`: fsync returns OK and persists nothing until the next successful fsync, dir fsync included (the lost draw in `Sync`, `disk/persist.go`) | stricter by default: the loss lasts until a later successful fsync, with no time bound; `-fs ext4` and `-fs xfs` (E1) end it at the measured periodic commit (names) and writeback (data), as for no fsync, and the `lost-fsync` tag is raised only by a crash before that rescue (`TestGrounding_D2` in `disk/grounding_test.go`, `disk/lostbound_test.go`); on Linux the no-fsync state is rescued by periodic writeback and commit after a bounded time that differs per filesystem and between name and data | M | [ext4](../probes/linux/testdata/d2-ext4.json), [xfs](../probes/linux/testdata/d2-xfs.json): the nofsync variants are the nearest native equivalent (a fsync that did nothing); on a cache-losing drive the name is durable between 5 and 10 s on ext4 and between 10 and 45 s on XFS (the 30 s mark is on the boundary and varies between runs); the data between 10 and 30 s on ext4 (zeros at 10 s) and with the name on XFS | No native "lost fsync" exists; the variants bound what a no-op fsync leaves, and only for a cache-losing drive (D16). A loss the sim keeps past the Linux bound is FP; within it, not. For a power loss 12.45 s after a lost fsync (etcdraft 26973, if no fsync on that path succeeded): on ext4 the name was present at 10 s, the data zeros at 10 s and present at 30 s; on XFS name and data were absent at 10 s (at 30 s either state is possible). If the WAL file's own fsync succeeded, the case is D1, not this row. |
| D3 | `-tornprofile posix` (default with `-torn`): any un-fsynced sector of an append may be lost, non-prefix (`disk/crash.go`, `disk/states.go`); `-fs ext4` and `-fs xfs` give `-torn` the `ordered` rule instead (`fsProfile.torn`, `disk/writeback.go`, E1) | stricter by default (non-prefix loss); `-fs xfs` matches (`ordered`: the appended data persists as an in-order prefix and the size ends with it); `-fs ext4` matches (`ordered`, and the size may run past the kept prefix over chunks that read as zeros, `fsProfile.sizeAhead`, at most to the file's last already-allocated block unless its own I/O is in flight, `tearOrdered`'s ahead bound) (`TestGrounding_D3` in `disk/grounding_test.go`) | M | [ext4](../probes/linux/testdata/d3-ext4.json), [xfs](../probes/linux/testdata/d3-xfs.json): 40 appends of 4 KiB, one a second, no fsync, the flushed state after every flush and at each mark (see "Appends and replacing renames" above): XFS an in-order prefix in every state (3 runs); ext4 an in-order prefix of the data in every state (5 runs), and in 2 of 5 runs a 45 s state whose size covered all 40 chunks with zeros in it (chunks 36-39, a tail, in the run whose replay recorded which chunks; run 2's replay predates that detail); never other bytes and never data after a zero hole on either | FP with the default; nutsdb F3 panic seeds 15 and 41 (re-run under `-fs`, E1). C43-C45's "ext4 data=ordered keeps an in-order prefix" holds for the data and not for the size on ext4 6.1 defaults (`dioread_nolock`). Sizes and timings at a mark are not matched (writeback timing, D4). |
| D4 | Power loss drops every un-fsynced write; kill keeps the page cache (`Crash` vs kill in `disk/crash.go`). A power loss empties the page cache regardless of process state: it is a machine-level event, so it crashes the disk of a node whose process is already down too (`kill` in `host/sim.go`) | matches for kill (a kill during an fsync lets it complete, P3); kinder for power loss | C | C111 (page cache survives process death, not power loss); memo gap 6 | FN: if writeback ran before the cut Linux keeps data, the sim never persists un-fsynced data under power loss. The D2/P2 measurement shows the data durable with no fsync by 30 s on ext4 and by 45 s on XFS, even on a cache-losing drive, so this gap is real. |
| D5 | `-fsyncerr` modes posix and linux (fsyncgate); `btrfs` is accepted as an alias of linux (`disk/disk.go`, `disk/fsyncerr_test.go`) | matches on `linux`: errseq_t (kernel >= 4.13), the page cache keeps the new bytes and the size after the EIO, and a retry returns OK and persists the size with zeros over the dropped pages (`TestFsyncErrRetryPersistsSize`, `TestFsyncErrNoRevert`); kinder on `posix` (a retry persists the bytes) | C | C4-C6, C114 (source reading of 6.12); real-Linux probe the research notes: ext4 and btrfs on 6.18.60 and 7.2.15, 5 of 5 runs each, size 8192 with zeros after a retry and after a crash | FN on posix. Gaps: (a) btrfs's own non-fsync commit (the probe's umount state, 4096 bytes of A) needs a `-fs btrfs` profile; (b) with no retry, `-fs ext4` and `-fs xfs` carry the size (zeros) at the data writeback timer (30 s, or the drawn early/late delay), not at the journal commit (5.1 s under ext4, 30 s under xfs), and a replacing rename of the file carries it too under `-fs ext4` in every mode (its auto_da_alloc writeback, `TestFsyncErrRenameAfterEIOCarriesSize`) and otherwise only with the ordered torn rule in force: under `-fs xfs`, which has no rename flush in the model, that is `-tornprofile ordered`, or torn crashes on with the flag posix or unset (xfs resolves both to ordered), while `-tornprofile writeback` or torn crashes off leave the rename strict; before this row changed both kept the old size; Linux ext4 reached size 8192 in the probe, XFS is not measured; (c) no page-cache eviction, so a read after the EIO always returns the new bytes; (d) a later append with no fsync, then a torn crash before the writeback timer, keeps the old size only with the ordered torn rule in force (`-tornprofile ordered`, or `-fs ext4`/`-fs xfs` with torn crashes on, which resolve to ordered; the tear cuts at the first dropped page), while the posix rule (`-fs posix` torn, or `-tornprofile writeback` under any `-fs`, which draws the size the same) flips a coin between the old and the in-memory size, unmeasured on Linux. |
| D6 | `-eio p`, `-enospc p`, memoryless per op (`disk/fault.go`, `disk/states.go`) | stricter: an EIO that vanishes on retry is not disk behaviour; for ENOSPC the `full` state's gate (only an allocating write fails) is measured to match, and the memoryless draw is gated the same way (an ENOSPC it draws, picks or a Hook forces on an op that allocates nothing becomes OK), so it no longer fails an overwrite; name ops follow the `-fs` profile's measured rule on both paths (`fsProfile.createSpace`, `renameSpace` in `disk/writeback.go`): mkdir can take ENOSPC on every profile, a create on `posix` and `xfs` only (D10 `spc_empty`: ext4 created an empty file on a full disk, XFS failed it), a rename on `posix` only (D10 `spc_rename_over`, `spc_rename_new`: both filesystems renamed); the coin is still tossed on every create and rename, so the random stream does not depend on the profile; under `-fs xfs` a drawn write ENOSPC lands only the bytes in already-allocated blocks (`fsProfile.drawPrefix`, D10 xfs `spc_extend`, `spc_hole`); at the level a Go guest sees, its (k, ENOSPC) differs from Linux's only in that the errno comes with the count in one call: the sim's `fileWrite` returns the landed count together with the errno (`host/fs.go`, the return in `fileWrite`), where on Linux the pwrite returns the short count as a success and a Go `WriteAt` loop calls again for the rest (that next call is inferred to take the ENOSPC, not itself measured: the d10 fixtures record one pwrite per file), so k ends at a block boundary — as the sim's rounded prefix does, on both ENOSPC paths: the injected draw's and the `full` state's, which lands the bytes before the first block that needs space (row D10); measured from block-aligned offsets (0, 4096, 32768) and from the unaligned offset 1000, inside the file's last partly-filled block (row D10) | C+A | C for the EIO states; the ENOSPC-on-a-full-filesystem part is measured (the d10 fixtures, row D10: an overwrite of allocated blocks never failed and a failed write landed nothing); assumed for the memoryless EIO path: pending a probe of repeated EIO on a bad range | FP: guests retry and "pass" or "fail" for reasons Linux would not produce. Real EIO is per-sector and persistent; real ENOSPC on a full filesystem takes only allocating writes, lands nothing from a block-aligned offset and the tail of the file's last allocated block from an unaligned one, and reports short progress as a success — syscall level; a Go guest's `WriteAt` loop still reads that as (k, ENOSPC), k a prefix ending at a block boundary (row D10). |
| D7 | rename-over of an unsynced file is strict by default (tag `rename-over-unsynced`, `disk/strict.go`); `-fs ext4` makes the renamed file's data, as it was at the rename, durable when the rename commits, with or without `-torn` (`fsProfile.renameFlush`, `disk/writeback.go`, E1); `-fs xfs` reaches the measured states by its 30 s commit and writeback, with no rename flush | stricter by default, on ext4 and on XFS; `-fs ext4` and `-fs xfs` match (`TestGrounding_D7` in `disk/grounding_test.go`) | M | [ext4](../probes/linux/testdata/d7-ext4.json), [xfs](../probes/linux/testdata/d7-xfs.json): a durable 4 KiB file replaced by the rename of a new, never-fsynced 4 KiB file: ext4 the old data at 0, 1, 5 s and the new from 10 s (5 of 5 runs); XFS the old at 0 to 30 s and the new at 45 s (3 of 3); never empty or zeros on either | FP by default on ext4 and XFS (C52's "XFS assumed" is now measured for this sequence: XFS did not expose the empty file); FN only under `noauto_da_alloc`. Not measured: a rename that another file's fsync commits early on XFS (the log force), which `-fs xfs` keeps strict (the data can be lost). |
| D8 | `-ext4` carry keys on the durable name, ext4 on the live name (`disk/strict.go`, known gap, review 384 B4) | stricter (rare) | A | the ext4 journal replays the live namespace; not measured | FP, rare. |
| D9 | A growing truncate under `full` succeeds: it allocates no block, a hole, as on ext4 and XFS (`disk/states.go`, `spaceErr`); an un-fsynced truncate-down becomes durable with the profile's commit (`-fs ext4` from about 5 s, `-fs xfs` about 30 s; strict `posix` never, the old size survives) | matches: a growing truncate under full succeeds on both filesystems; truncate-down: `-fs ext4` and `-fs xfs` match, `posix` stricter | M | [ext4](../probes/linux/testdata/d9-ext4.json), [xfs](../probes/linux/testdata/d9-xfs.json) (copies of the 6.18.60 r7 run; `TestGrounding_D9` in `probes/linux/grounding_e1_test.go` checks all 12 runs against its table, the D9 table below lists them, qemu set d9 in `probes/linux/testdata/kernel-sets.txt`; the sim pin is `TestGrounding_D9` in `disk/grounding_d9_test.go`): a durable 16-block file shrunk with no fsync stays the old file to n5 on ext4 and on XFS to n10 or n30 (n30-n45 is a race: new at n30 on 6.1.190 and 7.2.15 for the unaligned shrink only), then is the new size with the kept bytes intact (never zeros, a hole or another size); with an fsync it is new at every mark; on a full filesystem `ftruncate` to 1 MiB returns 0 and the fsync returns 0 on ext4 and XFS, 6.1.190, 6.18.60 and 7.2.15 | FP: the `posix` profile's never-durable truncate-down is FP for a guest that relies on the commit, as the other un-fsynced rows. No FN measured: the sim never exposes a torn shrink, and Linux showed none. |
| D10 | both sim paths are block-gated: under the `full` state only a write that allocates fails, and it returns (k, ENOSPC) with the bytes before the first block that needs space landed — the tail of the file's last allocated block, which the page cache holds without an allocation (`enospcPrefix` with k 0, no draw, `disk/data.go`; the gate is `writeErr` (`disk/states.go:151`) and `needsSpace` (`disk/states.go:169`), and `spaceErr` (`disk/states.go`) for created names, under the per-profile rule: mkdir on every profile, a create on `posix` and `xfs`, a rename on `posix` only, from the D10 name-op cells below, which `TestD10ProfileRule` in `disk/grounding_e1_test.go` ties to the profile fields); the injected `-enospc p` draw applies only to the same allocating writes (a drawn, picked or Hook-forced ENOSPC on any other op becomes OK, counted nowhere, no fault recorded) and its landed prefix ends at a block boundary: the larger of the bytes before the first block that needs space and the draw `k` rounded down to the block of the offset (`enospcPrefix` in `disk/data.go`; on `-fs xfs` the draw is ignored and only the bytes before the first block that needs space land, `fsProfile.drawPrefix`, as every measured XFS cell) | matches on both paths for the measured shapes: under `full` the sim fails exactly the writes Linux phase zero failed (only the allocating ones); every write measured in this repo's fixtures starts block-aligned, where nothing landed (the fstat size was unchanged) and the sim's k is 0 (`TestGrounding_D10` in `probes/linux/grounding_e1_test.go`), and the later shapes of the same 12 runs measure the unaligned shapes the sim's landed prefix now matches: a zero-length write at offset 0 and at the file end and a write inside the last partly-filled block succeed, and a 16384-byte write at offset 1000 of a 1000-byte file returns a short success of 3096 — the rest of block 0 — on ext4 and XFS at phase zero. Each fixture file holds that one pwrite and then an fsync, so what a Go `WriteAt` loop's next call for the rest returns is not measured (and XFS still had `bavail=4` at phase zero). The sim returns (3096, ENOSPC) in one call with those bytes landed (`disk/data.go` `writeAt`, `enospcPrefix` in `disk/data.go`): its `full` state has no free block, so it takes the rest as failing and returns the errno with the count, which keeps the state path draw-free and one call. The sim has no almost-full state, so phase small (2 free blocks) has no sim counterpart. The injected `-enospc p` draw now fails only the same allocating writes and its k is a prefix ending at a block boundary (the draw is rounded down to the block), so a Go guest's (k, ENOSPC) has Linux's shape; what stays sim-only is that the errno comes with the count in one call — the sim's `fileWrite` returns the landed count together with the errno (`host/fs.go`, the return in `fileWrite`) — where on Linux a Go `WriteAt` loops: the loop's reading of a short success plus a next call that fails (inferred, not measured: the fixtures record one pwrite per file, so `f.WriteAt` of 16 KiB with 2 free ext4 blocks would return (8192, ENOSPC) only if that next call takes the ENOSPC), a difference a Go guest cannot see. Syscall level, kept: the pwrite itself returned (0, ENOSPC) or a count ending at a block boundary with err=ok (same block-aligned-offset scope), never a count together with ENOSPC | M | [ext4](../probes/linux/testdata/d10-ext4.json), [xfs](../probes/linux/testdata/d10-xfs.json) (copies of the 6.18.60 r8 run; `TestGrounding_D10` checks all 12 runs against its table, the D10 table below lists them, qemu set d10): buffered pwrite on a filesystem filled until a write fails, phase zero (no free space) and phase small (8192 bytes freed by shrinking the fill file): ext4 4096 and 16384 over allocated blocks ok at both phases; extend, first create write and hole fill (16384 at offset 32768) ENOSPC with nothing landed at zero, 8192 of 16384 ok at small; XFS the same at zero, still whole-write ENOSPC at small (cause not measured: allocation group, or XFS's per-write worst-case extent reservation) and the create itself ENOSPC at both phases; fsync ok after every failed write, 6.1.190, 6.18.60 and 7.2.15; later shapes (same 12 runs, re-measured with them): a len-0 pwrite at 0 and at the file's end returns (0, ok) on both at both phases; 1000 at 6000, inside the partly filled last block of a 6000-byte file, ok whole on both at zero; 4000 at 6000, crossing into a new block, ok whole on both at small (1 new block, 2 free); 16384 at the unaligned 1000 of a 1000-byte file: w=3096 err=ok (size 4096) on both at zero, w=11288 err=ok (size 12288) on ext4 at small and still w=3096 (size 4096) on XFS at small — the landed count of every short write ends at a block boundary of the offset | FP: a raw pwrite returns a short count as a success and the ENOSPC only on the next call (inferred, not measured: the fixtures record one pwrite per file) — the sim's short write always carries the errno — so a raw-syscall guest that treats a short success as done sees Linux stop it one call later; a Go guest cannot tell the two apart. Under `full` the sim's partial shape is the measured one: nothing from a block-aligned offset, the last allocated block's tail from an unaligned one. The `full` state's needsSpace gate is confirmed: an overwrite of allocated blocks never takes ENOSPC on ext4 or XFS. Not measured: O_DIRECT, other filesystems, an allocating write that fails after part of the file's own pages landed (ext4's folio loop reports the landed count and swallows the error — the measured short successes), an ENOSPC on fsync (none: the failed writes left nothing to write back); unaligned offsets are measured at one offset only: 1000 of a 1000-byte file (with the write inside the last partly-filled block, 1000 at 6000). |
| D11 | `close()` never reports writeback errors (memo gap 19, C32) | kinder only for guests that check close; ext4 does not report there either | C | C32 | FN on NFS-like filesystems, not on ext4. |
| D12 | Sector 512 B is the unit of dirty tracking; a torn overwrite below the durable size tears per 4 KiB page under `ordered` on ext4, xfs and an ext4 image, and per sector under `-tornprofile posix`, `writeback` and `ordered512` and under `-fs posix` (`overGrain`, `disk/crash.go`); in a file that grew, `tearSplit` splits the page holding the durable end at one 512-byte sector boundary: the sectors from it up are the append, the ones below it the page's overwrites | kinder on a disk with atomic 4 KiB writes, which the default assumes, in one state: two writes into one page with a writeback of the page between them, which the disk can leave first new and second old, and the sim gives only when its own timeline made the first write durable before the crash (both dirty at the crash means both or neither); stricter on that disk in the page that holds the durable end of a file that grew: the sectors from a sector boundary beside the durable end follow the append's prefix draw, apart from the page's other sectors, so a write across that boundary can come back cut there, where the disk writes the page back at once; matches otherwise, every page wholly below the durable size coming back whole, old or new; kinder on a disk that tears inside a page (a 512e drive without power-loss protection), which `-tornprofile ordered512` models | A | modern devices have 4 KiB physical sectors, ext4 block 4 KiB; a 512e drive without power-loss protection can tear inside a page, so a guest assuming 4 KiB atomicity is not safe on Linux either | The default's page grain is an assumption about the device, not probed; on a sector-atomic disk use `-tornprofile ordered512`. FN: a store that writes a record's header and body in two calls into a preallocated file can lose a real torn-record state. FP: a write cut at a sector boundary beside the old end of a grown file is a state a disk with atomic 4 KiB writes does not leave. |
| D13 | Only fsync costs time by default in the host (`FsyncLat`, `-mix slowdisk=N`, `host/faults.go`; with no `-fsynclat`, the fixed 1 ms fsync cost, `fsProfile.syncCost`, under ext4 and xfs); reads, writes and metadata calls cost time only under the opt-in `ReadLat`/`WriteLat`/`OpLat` knobs (L1) — off by default in the host and `sim.Run`; `mangosim exec` defaults a write to 8us and a metadata call to 2us (the exec defaults `execWriteLatDefault`/`execOpLatDefault`, the clock-fidelity plan's PR D) | kinder: reads and writes do not slow down (the host's runs) | A | `SlowDisk{Factor}` scales fsync only | FN for timing bugs. |
| D14 | Fault interaction: EIO on the first dir fsync, then reopen sees the file (etcdraft 36690 b; `disk/disk.go`) | kinder: the sim keeps running with a clean-but-undurable dentry where ext4 would abort the journal and go read-only | C+A | C14, C136 (journal abort, `errors=remount-ro`); the `fs-readonly` state exists but has weight 0 in `DefaultMix` (`host/faults.go`) | The sim is FP-ish here: a clean-looking continuation that Linux would not allow. |
| D15 | Fault interaction: `-lostfsync` plus `-torn`: a lost fsync then a torn crash drops the whole append | stricter, composition unverified | A | both models apply independently; no measurement of the composition | FP, probably. |
| D16 | No drive-cache model: a power loss keeps exactly the fsynced state, whatever the drive (`disk/crash.go`) | stricter: a write-through drive keeps every write it acknowledged, which the sim drops if it was not fsynced | pending | pending: the D1/D2/P2 fixtures measure only a cache-losing drive (the flushed state); dm-log-writes logs a completed plain write only at the next flush, so building the write-through state needs completion-order capture (blktrace completion events or a target that logs on completion), not done in E0; the torn-crash-state probe (`replay -torn`, `TORN=1` in `probes/linux/disk/run.sh`, QEMU sets `b5torn` and `l1torn`) builds the writes in flight at a mark as any subset applied, and `TestConformTable` (`disk/conform_test.go`, `disk/testdata/conform-table.txt`) compares sim and kernel states per cell in both directions, on the plain side and the torn side; the kernel torn tables are recorded (kernels 6.1.190, 6.18.60 and 7.2.15, ext4 and xfs, `disk/testdata/b5torn` and `disk/testdata/l1torn`, 3 reps each), and every torn-side difference is a listed exception in `convExceptions`. Since the torn-crash fidelity change (`FS.inFlight`: a torn crash tears only a file whose write is in flight; `FS.tearGrain`: a torn append keeps whole pages and a page-end size) the torn side has one sim-only state of its own, `b5 ext4 n7.52 zeros` (rule 3 of `inFlight` pulls in a file whose delayed-allocation data the kernel commit never flushes, then sizeAhead; a sim over-reach and a tool-artifact risk); its other differences are also plain-side ones (sim-only: the 5 s early landing, `convEarly`, and the torn side's `l1_commit ext4 committed old`; kernel-only: `l1_wait ext4 committed old`, where the kernel's periodic commit had not landed by the mark and the sim's 5.1 s commit has, carrying the in-block size, see the paragraph on the in-block size commit below; `b5 ext4 n35 empty` is reached since the late writeback draws its kupdate phase and a fresh file's torn size waits for that landing, `FS.ownMapped`, see the paragraph under this table). A window of over 8 plain writes is sampled, not enumerated (`subsets`: empty, full, singletons, leave-one-out and up to 256 random sets), and its d2r lines carry `sampled=<built>/2^<n>`: a state no sampled subset builds is "not seen (sampled)", and one that no subset of an enumerated window builds is "not seen (all subsets)" (`tornReach` in `disk/conform_test.go`). Neither label says "unreachable": the subsets leave out FUA and discard writes in the window (they are not enumerated) and a write in flight at the mark that completes after the next flush | The D2/P2 "absent" and "zeros" observations hold for a cache-losing drive only; on a write-through drive Linux may keep names and data earlier. |
| D17 | A read of an empty byte range reads no sector: it is cached (device-bound nowhere) and marks nothing cached (`cached`/`markCached`, `disk/data.go`) | matches | A | kernel source reading: `generic_file_read_iter` returns at once when count is 0 (no page-cache lookup) and `filemap_read` breaks at `ki_pos >= i_size` before `filemap_get_pages` issues any read (fs/read_write.c, mm/filemap.c), so a zero-length read and a read at EOF reach no device sector, however the offset is aligned | Both used to touch one sector when the empty range started inside it: a zero-length read marked the sector cached (fail-open: a later read of a bad sector was served without EIO) and an unaligned-EOF read could take an injected EIO. Not yet probed on real Linux. |
| D18 | Read-only errno order: the mount check precedes the victim lookup in unlink, rmdir and rename; every mutating name op returns EROFS before ENOENT/ENOTDIR/EISDIR/ENOTEMPTY/EINVAL (`remove`/`Rename`, `disk/name.go`) | matches | A | kernel source reading: `do_unlinkat`, `do_rmdir` and `do_renameat2` (fs/namei.c) call `mnt_want_write` (EROFS when the mount is read-only) right after resolving the parent, before they look up the victim or the source; mkdir of an existing name keeps EEXIST (`filename_create` order), and the empty-name EPERM stays a path-resolution error | EROFS used to lose to the lookup errors, so a guest's "remove if present" (os.Remove ignoring ENOENT) saw a name error on a dead filesystem. Not yet probed on real Linux. |
| D19 | An O_SYNC write cut short syncs its landed prefix before returning the write's error, and when that sync itself fails the write returns the sync's errno with no bytes and without advancing the file position (`fileWrite`, `host/fs.go`) | matches | A | kernel source reading: `ext4_buffered_write_iter` and `xfs_file_buffered_write` call `generic_write_sync(iocb, ret)` whenever `ret > 0`, so the landed prefix is durable when the call returns its error; the short-write shape is D10's measured pwrite (16384 at offset 1000 of a 1000-byte file on a full ext4/XFS lands 3096). When the sync fails, `generic_write_sync` returns `vfs_fsync_range`'s error (include/linux/fs.h), the two callers return it in turn, and `ksys_write` advances the file position only when `ret >= 0` — so the call fails with the sync's EIO, reports no bytes and leaves the position alone; the landed bytes stay in the page cache, not durable | The landed prefix used to return un-synced, so a power loss dropped bytes Linux had made durable; then the sync's error was swallowed, so the guest saw the write's ENOSPC with a count and had every reason to trust bytes that were not durable. Not yet probed on real Linux (the O_SYNC prefix itself, not the shape). |
| D20 | `fd_seek` returns EIO on a shut-down filesystem, as the stat calls do; a read-only filesystem does not affect it (`fdSeek`, `host/fs.go`) | matches | A | kernel source reading: `xfs_file_llseek` (fs/xfs/xfs_file.c) returns -EIO first thing when `xfs_is_shutdown`, before any whence handling; a read-only ext4 leaves seek working, since `generic_file_llseek` reads no metadata and mutates nothing | lseek used to return the size on a shut-down XFS while the fstat right after it failed EIO. Not yet probed on real Linux. |
| D21 | Every successful fsync commits the journal: a directory fsync always, a file fsync under `-fs ext4` and `-fs xfs` and under the commands' default ext4+linux (`disk.DefaultModel()`, `disk/model.go`; `sim.Defaults()`, `sim/options.go:170`, README "under the default ext4+linux disk model"; `Mode.FileSyncCommitsJournal`), with no test of whether the fsynced inode itself has anything in the running transaction (`Sync`'s `fs.commitAll`, `disk/persist.go`; the profiles set the flag at `disk/disk.go:751`) | kinder: after `rename x->y` and an fsync of an unrelated, clean file, the sim under the default (ext4+linux) and under `-fs ext4` and `-fs xfs` keeps `y` at the crash and Linux keeps `x` — the journal commit the sim forces does not happen when the fsynced inode is clean; `-fs posix` (the zero `Mode`) commits nothing on a file fsync and matches Linux here. What a clean DIRECTORY fsync commits alone is not measured by this row: pending, no verdict (in the create family the file's own fsync had already committed the name, below). The in-block size floor (the paragraph on the in-block size commit) does not ride on such a commit: `Sync` passes the commit's `carries` from `syncCarries`, false for a clean inode | M | [ext4](../probes/linux/testdata/d17-ext4.json), [xfs](../probes/linux/testdata/d17-xfs.json) (copies of the 6.18.60 r10 run; `TestGrounding_D21` in `probes/linux/grounding_e1_test.go` checks all 12 runs against its table; QEMU set d17): the starting names durable, the journal waited out 35 s past the periodic commit, then one uncommitted `rename x->y` next to one fsync of the unrelated, clean and durable `base/a`; marks `done` at once (the `done` marks at 10-43 ms after setup, the probe's `elapsed_ms` lines) and `late` +40 s, past the next periodic commit. At `done`, `x` is present and `y` absent on ext4 and XFS, 6.1.190, 6.18.60 and 7.2.15, 2 runs each — the same state as `nofsync_rename`; the control `dirty_file_fsync_rename` (1 byte written to `a` first) holds `y` at `done` on all, so the same fsync call carries the rename exactly when the inode is dirty (row D1's mechanism; `a` reads its written byte back, content class `dirty`). At `late` every variant holds its committed name. `clean_dir_fsync_create` and its control hold `d1/f` at `done` on all, but there the create, write and file-fsync of `d1/f` had already committed the name (row D1), so the dir fsync — of the clean `d2`, or of the changed `d1` — is not the carrier | FP (kinder under the default ext4+linux and `-fs ext4`/`-fs xfs`): a guest that renames, fsyncs an unrelated clean FILE and crashes before the periodic commit (5 s ext4, 30 s XFS) loses the rename on Linux and keeps it in the sim; `-fs posix` keeps `x` as Linux does. The kernel-source reading behind the expectation is now measured at the clean-file shape (ext4 `jbd2_complete_transaction` returns without a commit when the inode's tid is old; XFS forces the log only when the inode is pinned). Pending, unmeasured, no verdict: a clean DIRECTORY fsync with an uncommitted name change of its own to carry — in the create family the file's own fsync commits first — so what a clean dir fsync carries alone is not isolated by this row |
| D22 | An fsync waits a fixed device time when no latency is drawn: with `Mode.FsyncLat` 0 (no `-fsynclat`) and no slow-disk window, every fsync under `-fs ext4` and `-fs xfs` (the commands' default) blocks the node for `fsProfile.syncCost`, 1 ms, a constant with no draw (`SyncBegin`, `disk/fault.go`; the values in `fsProfiles`, `disk/writeback.go`). All four entry points are charged (fd_sync, fd_datasync, `mangosim.msync`, a write to an O_SYNC or O_DSYNC file, all through `syncInode` in `host/fs.go`), directory fsyncs too; nothing else is (creates, writes, unlinks stay free unless `-writelat`/`-oplat`). An explicit `-fsynclat` and a slow-disk window draw as before and never add the cost. `-fs posix` stays at 0 | kinder than a slow drive, stricter than a drive with power-loss protection: one value for every device (a consumer flash drive with a volatile cache, the case the profiles model); a power loss or a kill can now land inside a default fsync (the wait is an in-flight window for a torn crash, rule 2 of `inFlight`, and a plain kill defers to its end) | pending | pending: provisional value; the measured fsync p50s are context only, none is ext4 or xfs on a free physical flash device: VM ext4 on a cloud disk 1.366/1.423/1.387 ms (3 runs of 1,000), rpi5 ZFS on a PM991a NVMe 1.908/1.976/1.914 ms, an x86 server btrfs on loop 1.048 ms per create-write-fsync iteration, a 12-thread x86 server ZFS on NVMe 0.349 ms per iteration (the fsync-cost plan's calibration and step 0 measurements). Three of four are at or above 1 ms, so the value rule (the ext4 p50, capped at 1 ms so the shortest slow-disk fsync, 1 ms, is never faster than a normal one; `TestSyncCostTable` in `disk/synccost_test.go`) gives 1 ms; calibration on ext4 and xfs on physical flash is still open | Why it exists: a retry loop that fsyncs (pebble's create, write, fsync, unlink until a disk-full window closes) froze virtual time, so the window never closed and the seed ran without end; with the cost it ends (`TestSyncCostEndsDiskFullRetry` in `host/synccost_test.go`). Gap: a retry loop with no fsync and no other blocking call still freezes virtual time (the CPU-spin class; `-spinyield` is the knob). A `-branch` point asked for inside any node's fsync wait moves to the first later scheduler point with no node in a host wait (`Snapshot.Waited`; before, it was refused with `HostWaitError`), now in default runs too. Changing the value moves every ext4 and xfs trace. |
| L1 | Disk-call latency: `ReadLat`, `WriteLat`, `OpLat` (`-readlat`/`-writelat`/`-oplat`, `disk/fault.go` `CallDelay`/`WriteBegin`, `host/fs.go`): each read, data write or metadata call (open, stat, readdir, truncate, rename, unlink, mkdir) takes a uniform draw in [x/2, 3x/2) of virtual time, one draw per call from the per-node stream; the node blocks in the wait; a plain kill during any of the three waits defers as for an fsync (`KILL (deferred: disk op)`); a waiting write marks the file in flight for a torn crash under ext4 and XFS (`disk/writeback.go` `ownFlight`), reads and metadata calls mark nothing | stricter: with a knob on, the sim slows calls down and defers kills where real Linux's per-call latency and kill timing are unmeasured, so guests fail on deadlines the sim invents | pending | pending: no probe has measured a per-call p50/p99 of 4 KiB read, write and fsync on ext4 and XFS (kernels 6.18/7.2) yet, so the draw shape is copied from the fsync draw (D13) and the write-wait in-flight mark and the kill deferral are assumptions. `mangosim exec` turned the write and metadata-call knobs on by default (the clock-fidelity plan's PR D), standing so far on the native bench of the shape, not on a kernel probe: 2000 files of 64 KiB created with `O_EXCL`, one write, a `Stat`, a close each, three runs on pg (AMD Ryzen 7 8845HS, the job dir on btrfs over /dev/loop0; provisional until a bench box is named, compute.md) measured a write p50 of 8.075/7.654/8.195us over the three runs — the write default — and pooled metadata (create, stat, close) p50 of 1.152/0.991/1.162us, under the 2us the metadata default keeps; the create alone measured 19.8/18.2/19.7us p50, which one metadata value cannot hold (it models stat and close too), named here as the cost a guest of this disk loses under the 2us default. The host's knobs stay off and no sweep turns them on | Timing-bug coverage is the point (a deadline sized for zero-cost I/O expires under the knob); ungrounded, so every trace with a knob on is a hypothesis, not a finding — with the exec defaults, that is true of every exec trace of a guest with disk calls, which is why the defaults are the plan's least values where the bench does not raise them |
| N1 | `-drop p` hard drop: nothing later delivered, reset after the RTO (the `ep.lost` branch in `host/sim.go`, traced `LOST <n>B ... (reset after <RTO>)`) | stricter: Linux retransmits up to `tcp_retries2` (924.6 s, C16) before ETIMEDOUT | A | contradicts C16 | FP: guests see a reset after 200 ms that Linux would deliver after a retransmit. |
| N2 | `DropProb` 0.01 with fixed RTO 200 ms (`DefaultNet` in `host/arm.go`) | kinder on timing: Linux recovers a LAN loss in milliseconds (TLP, fast retransmit); the sim waits 200 ms | C+A | C for timers; no TLP or fast-retransmit model | FN for timing only; not a correctness risk. |
| N3 | Partition holds segments and delivers on heal (post-#320); `-partdrop` drops them and resends on the Linux backoff, RTO doubling to 120 s, resetting the sender only after the tcp_retries2 budget, 924.6 s (`partDrop`, `partDropTick` in `host/sim.go`) | matches for cuts shorter than 924 s, with or without `-partdrop`; kinder after longer cuts in hold mode; the `-partdrop` give-up reports ECONNRESET where Linux reports ETIMEDOUT | C | C15, C16; kernel v6.18 quotes under "Linux sources: TCP retransmission" below; `TestPartDropLinuxSchedule` checks the resend times against `tcp_model_timeout` | Before the backoff, `-partdrop` reset after one 200 ms RTO: FP (307 of 310 non-clean NATS network-sweep seeds). No guest socket option reaches the sim (wasip1 has no setsockopt), so a guest's TCP_USER_TIMEOUT is not modelled; `Net.PartDropGiveUp` sets one for every socket. |
| N4 | `-netpower reset` (default): the peer of a powered-off node gets RST; `silent`: writes fail after 924.6 s, dials after 131 s (`host/nettime.go`) | kinder with the default (a dead host sends nothing) | C | Linux reality is silent; RST only from a restarted host (host-bughunt F1) | FN with default: guests detect the dead peer instantly. |
| N5 | SYN give-up 131 s (`synWait` in `host/nettime.go`) = `tcp_syn_retries` 6 with `tcp_syn_linear_timeouts` 4 | matches on kernel >= 6.7; 127 s on 6.1 | pending | pending: the sysctl spike result lives only in the plan and the VM kernel 6.1 has no `tcp_syn_linear_timeouts`; commit a net probe fixture in E2 | timing only; document the kernel split. |
| N6 | Go keepalive 15 s idle plus 9 probes of 15 s = 150 s (`goKeepAliveIdle`, `goKeepAliveInterval` in `host/nettime.go`) | matches Go defaults; kinder for guests relying on OS keepalive (7200 s) | C | C30, C151 | Applies only when the guest enables keepalive. |
| N7 | `-netclose linux`: RST on unread data at close, FIN otherwise; RST never overtakes FIN (`host/netrealism_test.go`) | matches with `-netclose linux`; kinder on the posix default | C | C1-C3 (`__tcp_close`, source) | FN on posix default. |
| N8 | One-way partition (`OneWay` in `host/faults.go`) | kinder (as N3); under `-partdrop` the resend chain follows the data direction only (the sim has no ACKs), so a cut of the ACK direction alone never resets | C | the sender keeps retransmitting, ACKs are lost, both sides time out at 924.6 s | FN for one-way cuts of the ACK direction longer than 924.6 s; otherwise as N3. |
| N9 | Kill sends FIN (`TestKillSendsFINLinux` in `host/netrealism_test.go`); power loss sends nothing | matches | C | Linux closes the sockets of a dead process with FIN (RST on unread data) | none known. |
| C1 | `ClockStep{Mono, Real}`: monotonic and realtime stepped independently; `Pause` makes timers fire late (`host/faults.go`) | stricter if `Mono` steps backwards (the sim panics on a negative step; Linux never steps `CLOCK_MONOTONIC`); kinder if `Pause` does not step realtime on resume | A | `CLOCK_MONOTONIC` only slews; `CLOCK_REALTIME` steps via `settimeofday`; a VM pause advances both (kvmclock) | FP/FN as stated. |
| P1 | `kill` keeps the page cache, closes fds, sends FIN; `power` drops the cache, silent net; a `kill` during an fsync waits for it (P3) | matches | C | C111, C1-C3 | none known. |
| P2 | `-ext4` names a filesystem but models only "file fsync commits dir ops"; no periodic journal commit in any mode (`disk/disk.go`) | stricter by default: the posix model never persists un-fsynced names or data, whatever the elapsed time; `-fs ext4` (names after 5.1 s, zeros until data after 30 s) and `-fs xfs` (both after 30 s) match the fixtures (E1, `TestGrounding_P2` in `disk/grounding_test.go`) | M | [ext4](../probes/linux/testdata/d2-ext4.json), [xfs](../probes/linux/testdata/d2-xfs.json): with no fsync, on a cache-losing drive, ext4 commits the name between 5 and 10 s and the data between 10 and 30 s; XFS commits both together between 10 and 45 s, at about 30 s (no zero-filled state seen); settings in the fixtures' `env` (`commit=5`, `vm.dirty_expire_centisecs` 3000) | FP for every "un-fsynced data lost after N s" case with N past the Linux bound for that filesystem and for name or data; D2 is the acute one. Also a FN of a different kind: Linux ext4 can expose a full-size file of zeros (seen at 10 s). |
| P3 | A plain `kill` that lands in an fsync wait is deferred: the fsync completes, then the process dies (`Sim.kill` and `dieKilled` in `host/node.go`, `syncInode` in `host/fs.go`; traced `KILL (deferred: fsync in progress)`, then `KILL (after fsync)`) | matches | C | native probe, the research notes: ext4 and xfs on kernels 6.18.60 and 7.2.15, 12/12 kills during an fsync left the data durable after a later power loss, and every kill found the process in D until the fsync ended | FP before this change (the sim dropped the fsync). Still stricter in one place: a child process's kill and the run's end abandon an in-flight fsync. |

D16, the in-block size commit (2026-11-08; modelled 2026-12-13). The kernels make an in-block append's size durable before its data: `l1_commit ext4` committed was zerotail in 5 of 5 plain runs on each of 6.1.190, 6.18.60 and 7.2.15, xfs 0 of 5 (`disk/testdata/l1/counts.txt`), and the pageend probe's arm g (another file's fsync after the append) has exactly one flushed state at mark `end` per cell: the durable size rounded up to the page (or the full size when the append ends first) with the appended bytes zero in 21 of 21 such cells on the three kernels, the old size in the 3 page-aligned cells, and the old size in 24 of 24 on xfs (`disk/testdata/pageend/<kernel>/r1`, `TestFixtureArmGEnd` in `probes/linux/disk/pageend`). Cause, by reading: ext4's delalloc write-end raises `i_disksize` at once when the write ends in an already-mapped block (`ext4_da_should_update_i_disksize`), so data=ordered has nothing to order and the next journal commit carries the size. The sim models it on ext4 alone: `Inode.floorSize` is the size the last commit real ext4 performs carried (the periodic commit, or an fsync with something of the fsynced inode in the running transaction, `syncCarries`; not a clean file's or directory's fsync, which Linux answers without a commit), and a crash that does not tear the file grows its durable data with zeros to it (`commitFloor`, plain crashes included; `TestCommitFloor*` in `disk/commitfloor_test.go`). The carried size is the one the write-end raised (`Inode.sizeUp`, `FS.wrote`), judged at the write as ext4 judges it: the end of the write's part in a block with a durably written byte, only when that end is past the size then, page by page; a map landing that brings the durable data back to the flusher wakeup's snapshot keeps the raise for the next commit (`TestCommitFloorRenameInWindow`). So it keeps the old size, the lax side, where the block holds no byte that a write put there and an fsync, writeback, replacing rename's commit or Preload made durable (`Inode.wDur`, a run of written blocks that survives a power loss: a block a growing truncate left sparse, before or after a remount, a hole or unwritten extent below a written block a shrink cut off, and an unwritten extent from fallocate, which ext4's `buffer_unwritten` test excludes; a write a failed fsync dropped or one made after the flusher wakeup's snapshot does not count), for a write past a hole or one that fills a gap below the size (no raise, whether a commit came before or after it), and while the file waits in its map window. `l1_wait ext4 committed` is zerotail in 0, 1 and 4 of 5 runs on 6.1.190, 6.18.60 and 7.2.15 and old in the others: the kernel's periodic commit had not landed by the mark there, while the sim's lands at exactly 5.1 s, so that row's old is a `kernel-only` exception in `convExceptions` (a timing difference: the sim reaches old before 5.1 s). A torn crash still keeps old among its draws (`tearOrdered` does not read the floor), the sim-only `l1_commit ext4 committed old`; the floor inside the tears is a follow-up. Not probed: a clean directory's fsync, an in-place rewrite's fsync and a hole at the durable end; the model keeps old there.

## What the simulated network does not model

The rows above compare each model with Linux. This list says, in one place, what the simulated TCP leaves out, so a reader can judge a network verdict without reading `host/sim.go`. Each line below was checked against the code and the Linux sources it names.

- **No ACK segments.** The receiver sends nothing back for the data it gets. A one-way cut of the return direction alone never stalls the sender.
- **No window, no congestion control, no Nagle, no delayed ACK.** `SetNoDelay` and `SetLinger` are accepted and ignored (`stdoverlay/_overlay/net/net/sockopt_fake.go`). No guest socket option reaches the sim.
- **The accept queue is unbounded** (`synArrive` in `host/sim.go`). Linux bounds it by the `listen()` backlog, so a guest that floods a listener sees no refused or dropped SYNs here.
- **Partitions hold segments by default** and deliver them on heal. `-partdrop` drops them and resends on the Linux backoff instead.
- **A power loss resets the peer by default** (`-netpower reset`). Linux sends nothing from a dead host; `-netpower silent` models that.
- **`-drop` resets after one RTO** where Linux retransmits. A fix is planned.
- **Kernel versions:** 6.18 and 7.2 have the same RTO backoff line (`icsk->icsk_rto = min(icsk->icsk_rto << 1, tcp_rto_max(sk))`, `net/ipv4/tcp_timer.c`), so the bounds above hold on both.
- **An open gap:** on the raft part mix, a run on gVisor's network stack found 26 bad seeds of 2000 where the simulated network found 0 (measured with a gVisor probe that is not part of this repository). Under `-partdrop` it found 1 of 2000, so hold mode's delivery at heal is not the cause. The remaining candidate is the missing ACK model; it is untested.

## Linux sources: TCP retransmission

Rows N1, N3 and N8 rest on these, quoted from Linux v6.18 (v7.2 has the same
text and values for each quote checked: `TCP_RTO_MIN`, `TCP_RTO_MAX_SEC`, the
`tcp_retries2` paragraph).

- `TCP_RTO_MIN` and `TCP_RTO_MAX`, [include/net/tcp.h](https://github.com/torvalds/linux/blob/v6.18/include/net/tcp.h#L161-L163):
  `#define TCP_RTO_MAX_SEC 120`, `#define TCP_RTO_MAX	((unsigned)(TCP_RTO_MAX_SEC * HZ))`,
  `#define TCP_RTO_MIN	((unsigned)(HZ / 5))` (200 ms).
- `tcp_retries2`, [Documentation/networking/ip-sysctl.rst](https://github.com/torvalds/linux/blob/v6.18/Documentation/networking/ip-sysctl.rst#L799-L811):
  "Given a value of N, a hypothetical TCP connection following exponential
  backoff with an initial RTO of TCP_RTO_MIN would retransmit N times before
  killing the connection at the (N+1)th RTO. The default value of 15 yields a
  hypothetical timeout of 924.6 seconds and is a lower bound for the effective
  timeout. TCP will effectively time out at the first RTO which exceeds the
  hypothetical timeout."
- `tcp_rto_min_us` and `tcp_rto_max_ms`, [ip-sysctl.rst](https://github.com/torvalds/linux/blob/v6.18/Documentation/networking/ip-sysctl.rst#L1387-L1409):
  "Minimal TCP retransmission timeout (in microseconds) ... Default: 200000";
  "Maximal TCP retransmission timeout (in ms) ... Default: 120,000".
- The backoff, [net/ipv4/tcp_timer.c](https://github.com/torvalds/linux/blob/v6.18/net/ipv4/tcp_timer.c#L674-L681)
  `tcp_retransmit_timer`: "Use normal (exponential) backoff unless linear
  timeouts are activated." then `icsk->icsk_backoff++;`
  `icsk->icsk_rto = min(icsk->icsk_rto << 1, tcp_rto_max(sk));` and
  `tcp_reset_xmit_timer(sk, ICSK_TIME_RETRANS, tcp_clamp_rto_to_user_timeout(sk), false);`.
  The budget is checked before the retransmit (`if (tcp_write_timeout(sk)) goto out;`,
  [L600](https://github.com/torvalds/linux/blob/v6.18/net/ipv4/tcp_timer.c#L600)),
  and only after one: `retransmits_timed_out` starts with
  `if (!inet_csk(sk)->icsk_retransmits) return false;`
  ([L220](https://github.com/torvalds/linux/blob/v6.18/net/ipv4/tcp_timer.c#L213-L238)).
  With no user timeout the budget is `tcp_model_timeout(sk, boundary, rto_base)`
  with `rto_base = TCP_RTO_MIN`: `timeout = ((2 << boundary) - 1) * rto_base`
  up to `ilog2(tcp_rto_max(sk) / rto_base)`, then `+ (boundary - linear_backoff_thresh) * tcp_rto_max(sk)`
  ([L186-L199](https://github.com/torvalds/linux/blob/v6.18/net/ipv4/tcp_timer.c#L186-L199)).
- TCP_USER_TIMEOUT: `expired = retransmits_timed_out(sk, retry_until, READ_ONCE(icsk->icsk_user_timeout));`
  ([tcp_write_timeout](https://github.com/torvalds/linux/blob/v6.18/net/ipv4/tcp_timer.c#L241-L300)),
  and `tcp_clamp_rto_to_user_timeout` returns `min_t(u32, icsk->icsk_rto, msecs_to_jiffies(remaining));`, or
  "`return 1; /* user timeout has passed; fire ASAP */`" (one jiffy;
  [L27-L47](https://github.com/torvalds/linux/blob/v6.18/net/ipv4/tcp_timer.c#L27-L47)).
- Keepalive does not decide it while data is unacked: `tcp_keepalive_timer` has
  `if (tp->packets_out || !tcp_write_queue_empty(sk)) goto resched;`
  ([L820](https://github.com/torvalds/linux/blob/v6.18/net/ipv4/tcp_timer.c#L820)).
- The give-up: `tcp_write_err` calls `tcp_done_with_error(sk, READ_ONCE(sk->sk_err_soft) ? : ETIMEDOUT);`
  ([L75-L79](https://github.com/torvalds/linux/blob/v6.18/net/ipv4/tcp_timer.c#L75-L79)).

## What to change (input to E1)

E1 did D1, D2, P2, D3 and D7 as an opt-in profile, `-fs ext4|xfs` (`disk.Mode.FS`);
the default stays posix, stricter than both. The delays and why each lies in its
measured bound, the torn rule and the rename flush are in `fsProfiles`
(`disk/writeback.go`).

Known gaps of the `-fs` profiles (review 603 of PR #350):

- Full directory blocks (D10 `spc_rename_full`). A create, link or rename to a new
  name in a directory whose block is full needs a new block, and on a full disk ext4
  failed it at zero and XFS in both phases. `-fs ext4` models the first block
  (`fsProfile.dirBlock`, `dirNeedsBlock` in `disk/states.go`): a create or a
  rename to a new name fails under full or a drawn ENOSPC when the live names'
  `8 + roundup4(len)` sizes plus the new one pass 4060 bytes (4096 less the 12-byte
  `.`, `..` and `metadata_csum` tail); 15 names of 255 bytes fit, the 16th fails, as
  measured. A mkdir adds its dirent the same way, so a create, a mkdir, a rename to
  a new name or a preload that adds the entry past the first block on a disk with
  room grows the directory (`Inode.dirGrown`); a mkdir itself always fails under
  full (a new inode and block). Two gaps remain. Once a directory has grown past its
  first block (an htree on ext4) the rule is off for good, so a full htree
  leaf succeeds in the sim: kinder than Linux. The sim has no link op. `-fs xfs` keeps
  no block model and lets such a rename succeed (kinder, never a false finding). An
  XFS rename to a new name in a block-form directory with room is not measured (the
  probe's directory stayed short-form); the profile treats it as the short-form
  cell, ok. The 4060-byte budget assumes `metadata_csum` (the probe's mkfs
  default); without it the block holds 4072 bytes, so there the sim's rule is
  stricter than Linux (a name that would just fit fails).

- Inode exhaustion (ext4). Real ext4 fails a create, mkdir or symlink with ENOSPC
  when it has no free inode, even with room in the directory. The sim models no
  inode count, so such an op succeeds: kinder than Linux, never a false finding.

- Fault states. The periodic writeback and commit obey the persistent fault states
  as an explicit fsync does (`FS.tick`): a read-only (journal aborted) or shut down
  filesystem writes back and commits nothing, and a power loss drops what was dirty;
  a writeback of a file with a dirty sector in a bad range fails, and under
  `-fsyncerr linux` the next fsync reports EIO through errseq. When the fault plan
  clears read-only or shutdown without a power loss (not possible on Linux without a
  remount), writeback resumes at the next period. A `-torn` power loss while read-only
  or shut down is a plain one (nothing was in flight: the filesystem issued no I/O
  after the fault), and a torn crash never keeps a dirty sector in a bad range (its
  write fails); on every profile, posix included (review N1 of #350,
  `disk` `TestTornCrashDeadOrBad`).
- Writeback timing (D3, P2). The model writes back a file's whole dirty set at a
  drawn delay after it was first dirtied (ext4 5, 30 or 35 s, XFS 30 or 60 s; "Kernel
  versions" below). An ext4 early draw on a file whose data runs past its durable
  end's page lands 5 s later (`fsProfile.mapCommit`): the new size rides the block
  map's journal handle, durable at the next jbd2 commit, so D3's append is empty at
  1 and 5 s on every kernel (`probes/linux` `TestKernelCrossCheck`, per mark). D3 measured ext4 appends as a growing prefix from 10 s
  (24 of 40 chunks at 30 s in 5 of 5 runs). The map commit carries only the chunks
  dirty at the wakeup (`FS.landWriteback`), so D3 at 10 s is empty or 6 chunks, as
  on 6.1.190, and before it a torn crash keeps no size past the durable one
  (`FS.mapWait`); the rest gets a new timer drawn at the landing. Known gap in the
  counts: D3 at 30 s gives 6, 16, 26 or 30 chunks (kernels 24-28), at 45 s a prefix
  of 6-40 chunks (kernels 31-40), and the torn 45 s holes have the size of 17-40
  chunks (kernels: all 40), because the model writes the remainder back at one drawn
  delay where the kernel flusher writes a growing prefix every 5 s
  (`probes/linux/testdata/profile-sets.txt` keeps the sim's sets). A lost
  fsync before the writeback is still tagged `lost-fsync`, which covers the strict side.
- XFS log phase. The XFS log worker runs periodically from mount, so a name can
  commit anywhere in 0-30 s after the op. The model commits 30 or 32.048 s after the
  first uncommitted op; its "rename durable, data not" window opens at that commit
  when the data drew the 60 s delay (the zero-length replacement 6.18/7.2 gave), or
  earlier through another fsync's log force. A commit earlier than 30 s is not
  modelled (no probe saw one before n30). TODO: a mount-phased timer.
- ext4 zeros wait for the flusher (D2). A journal commit makes a new, never
  written-back file durable at its size in zeros only once the file is 5 s old
  (`fsProfile.flusher`, the fixtures' `vm.dirty_writeback_centisecs` 500); a commit
  before that, periodic or forced by another file's fsync, leaves it durable empty
  (delalloc keeps `i_disksize` 0 until writeback maps the extents; the kernel lines
  are in the field's comment). The bound is fixed, not a drawn flusher phase, so it
  is the lax side: a busy 6.1 box can map a file earlier and give zeros before 5 s.
  Gap until measured: the D2 variant `newfile_foreignfsync` (write B, fsync a
  sibling A at 1 s, power loss at n2, n4, n6, n10, n30 on 6.1, 6.18 and 7.2); any
  `zeros` on 6.1 at n2 or n4 calls for a phase draw (`disk` `TestZeroSizeWaitsForFlusher`).
  Second gap, the other direction: a name committed while the file is young is never
  zero-filled later (the commit consumed its link op, and the file stays empty until its
  own writeback). So a foreign-fsync file that committed empty at 1 s is empty at n6 and
  n10 in the model, where a 6.1 flusher that maps it at 5 s plus a later commit could
  leave zeros; `zeros` at n6 or n10 in that variant calls for a change too.
- Failed fsync model. `-fs ext4|xfs` does not set `-fsyncerr linux`. With the default
  `-fsyncerr posix`, a retry after a failed fsync still persists the data, which ext4
  and XFS do not. Pass both flags to get Linux behaviour for failed fsyncs.
- ext4 size ahead (D3). Under `-torn` the model gives a torn crash with un-fsynced
  appends a size past the kept prefix with probability 1/2, ending at a sector drawn
  uniformly from the rest of the append. Measured: in the run that recorded chunks, 2
  of 8 in-flight crash states (the 45 s mark and the flush after it), both a tail
  that ended at the full size; across runs, 2 of 5 at the 45 s mark. The states are
  reachable, but the model draws them more often than measured. Pending: re-measure
  the frequency over more runs. Until then, before reporting an ext4-only finding
  (for example nutsdb F1's 47 of 200 under ext4 against 13 under xfs), check that the
  violation is not only a zero tail.
- Torn crash inside a file's own fsync (D3, `inFlight` rule 2 alone, `FS.syncOnly`).
  A build-box QEMU probe (kernels 6.18.60 and 7.2.15, dm-log-writes replay of every
  flushed state and torn window up to the fsync's end; a file durable at 57341, 57320
  or 57250 bytes, one write() of 127 or 6000 bytes, then its fsync) left the size old or
  full only (ext4 data=ordered 1188 old and 18 full states per kernel; xfs 108 old and
  18 full), unless a journal commit landed between the write and the fsync (another
  file's fsync: 1188 of 1224 ext4 states, or the 5 s commit: 132 of 204), which made
  the durable size rounded up to the page durable (57344, never a later page end:
  ext4's delalloc write-end raises i_disksize only in the already-mapped page); xfs
  never showed a size inside the append. The model: under `-fs ext4|xfs` such a crash
  gives old, full or, on ext4, the size the last other commit carried
  (`Inode.commitSize`, `tearSynced`), with that page's appended bytes written or, on
  the sizeAhead coin, zero (the commit carried the size over a page not yet written
  back, as the kernels showed; reachable with one appended sector too); a commit that
  lands during the fsync's own device wait or while the file's writeback is in flight
  (`Inode.syncCommit`) keeps tearOrdered's draws on both: on ext4 the prefix and
  sizeAhead draws (the probe saw full size with a zero page there once per kernel), on
  xfs the page-end prefixes, as before this rule (`TestPageEndSyncCommit`, a cell
  matrix over ext4 and xfs and the commit's place: none, inside the wait, in flight
  and applied before the fsync or by the crash's tick, due before the fsync and
  applied late; its draw-kept cells pin origin/main's states). The probe's xfs arms
  had no commit inside the wait or the writeback's flight; the xfs case is read from
  the source: an ioend of the fsync's or the writeback's I/O, once that I/O completed,
  logs its end as the size before `iomap_finish_ioends` ends writeback (`xfs_end_ioend`
  -> `xfs_setfilesize` -> `xfs_trans_commit`, fs/xfs/xfs_aops.c:164, :75, :79, :168
  on 6.18.60, `xfs_end_ioend_write` :176, :76, :80, :180 on 7.2.15), so another
  file's fsync or the log worker's force then makes a page end inside the append
  durable with its data written, a state the probe's xfs positive control (split)
  showed.
  Kernel order, read on 6.18.60 and 7.2.15: `ext4_sync_file` writes and waits the data
  (`file_write_and_wait_range`, fs/ext4/fsync.c:166 and :167) before the jbd2 commit,
  whose block goes out with `REQ_PREFLUSH | REQ_FUA` (fs/jbd2/commit.c:152-154 and
  :151-153); `ext4_da_do_write_end` raises i_disksize for a write ending in an
  already-mapped block (`ext4_da_should_update_i_disksize`, fs/ext4/inode.c:3207 and
  :3220) and logs it with no ordered data (`ext4_mark_inode_dirty`, :3290 and :3299).
  A write that raises the size past an old end in the durable end's page arms the
  5.1 s commit (`FS.sizeRaised`): `ext4_da_do_write_end` raises i_disksize and opens a
  handle (fs/ext4/inode.c:3268-3269 and :3285 on 6.18.60, :3281-3282 and :3296 on
  7.2.15), and `start_this_handle` with no running transaction calls
  `jbd2_get_transaction` (fs/jbd2/transaction.c:385 and :392 on both), which sets
  `t_expires = jiffies + j_commit_interval` and adds `j_commit_timer` (:87, :97-98 on
  both); `commit_timeout` wakes `kjournald2` (fs/jbd2/journal.c:135-139; :133-137),
  which requests the commit once `t_expires` passed (:242-243; :240-241). So the commit
  route needs nothing between the write and the fsync but 5.1 s. A writeback in flight
  beside the fsync (rule 1 with rule 2) is no exception: `mpage_map_and_submit_extent`
  raises i_disksize in a handle (fs/ext4/inode.c:2538-2550; :2550-2562), and the inode
  reaches the disk only as journaled metadata (`ext4_mark_iloc_dirty` ->
  `ext4_do_update_inode` -> `ext4_handle_dirty_metadata`, :6367, :5718; :6457, :5804),
  so with no commit since the file's own I/O was issued the size stays old, committed
  or full there too (ext4); a commit that closes while the writeback is in flight or the
  fsync waits (`Inode.syncCommit`, ext4 and xfs) keeps tearOrdered's draws. What remains: the kernel opens a
  handle on more writes than the sim arms on (a write past the end, `zero_len`,
  fs/ext4/inode.c:3277-3285 on 6.18.60 and :3290-3296 on 7.2.15; any write that changes mtime, `file_modified` -> `ext4_dirty_inode`,
  fs/ext4/file.c:279 and fs/ext4/inode.c:6605 on 6.18.60, :281 and :6695 on 7.2.15), so
  a kernel commit can land earlier than the sim's; a torn crash with the writeback in
  flight and no fsync of the file (rule 1 alone) keeps the sizeAhead coin with no check
  that a commit carried the size, an over-reach of the same family left to
  the ops notes (D3's measured zero tail had a commit every 5 s); and with one
  appended sector, two writes into it with a commit between them reach the committed
  size zero but not written below full. Tests: `TestPageEnd*` in
  `disk/pageend_test.go`.


- P2/D2: a periodic commit per filesystem profile, from the fixtures: ext4 makes
  un-fsynced names durable between 5 and 10 s and data between 10 and 30 s (with a
  zero-filled state in between), XFS both at about 30 s (between 10 and 45 s); so a lost fsync stops
  being amnesia once that bound passes. Whether this reclassifies etcdraft 26973
  depends on which row it is in (see "What these rows can and cannot say" above).
- D1: make the ext4/XFS "file fsync commits the new name" behaviour the default for
  those filesystems, keeping POSIX-strict as an explicit option.
- D16: measure the write-through-drive state before relying on the D2/P2 lower bounds.
- N1: hard drop should retransmit rather than reset after one RTO.

## Kernel versions

Do the 6.1 measurements hold on newer kernels? The same probes (rows D1, D2, P2, D3,
D7) run under QEMU TCG on kernel.org 6.1.190, 6.18.60 and 7.2.15
(`probes/linux/qemu/`), each built from x86_64 defconfig plus Debian's timer config
(`CONFIG_HZ=250`, `NO_HZ_FULL`, as in Debian's 6.1.0-54, 6.12.107 and 7.2.15
kernels; every fixture records `kernel.hz` and `kernel.no_hz`). The timer config
matters: a 30 s kernel timer (dirty expire, the XFS log worker) is rounded up to the
timer wheel's level-3 granularity, 512 jiffies, which is 2.048 s at HZ=250 and
0.512 s at HZ=1000, and that decides which side of the 30 s mark it fires on. A
first round built with defconfig's HZ=1000 disagreed with the VM at XFS n30 for
that reason; booting Debian's own 6.1 binary under the same runner reproduced the
VM.

Several marks are races even on one machine (the 5 s flusher wakeup's phase, a
timer near a mark), so a kernel's fixture is the set of crash states over at least
5 runs per cell (`testdata/kernel-sets.txt`, D3 chunk counts as the range seen).
The 6.1 set is the spot VM's: the E0/E1 fixture, 5 repeats, and the 6 runs of the
cross-check's verify job (3 quiet, 3 with global dirty over the background
threshold). `TestKernelCrossCheck` fails when a run falls outside its kernel's set
and when a QEMU 6.1.190 run falls outside the VM's 6.1 set, the check that QEMU and
the build stand for real Linux. Cells list mark ranges with the set at each;
`a,b` = either was seen.

<!-- kernel-table -->
| Row, fs | Probe | 6.1 VM (Debian 6.1.0-54) | 6.1.190 QEMU | 6.18.60 QEMU | 7.2.15 QEMU | `-fs` profile vs 6.18.60 / 7.2.15 |
|---|---|---|---|---|---|---|
| D1 ext4 | file fsync, no dir fsync | n0-n45 full | n0-n45 full | n0-n45 full | n0-n45 full | 6.18.60: inside / 7.2.15: inside |
| D1 ext4 | file + new dir fsync, no parent fsync | n0-n45 full | n0-n45 full | n0-n45 full | n0-n45 full | 6.18.60: inside / 7.2.15: inside |
| D2,P2 ext4 | new file, no fsync | n0-n5 absent; n10 full,zeros; n30-n45 full | n0-n5 absent; n10 empty,full,zeros; n30-n45 full | n0-n5 absent; n10-n30 empty; n45 full | n0-n5 absent; n10-n30 empty; n45 full | 6.18.60: inside / 7.2.15: inside |
| D2,P2 ext4 | new dir + file, no fsync | n0-n5 absent; n10 empty,full,zeros; n30-n45 full | n0-n5 absent; n10 empty,zeros; n30-n45 full | n0-n5 absent; n10-n30 empty; n45 full | n0-n5 absent; n10-n30 empty; n45 full | 6.18.60: inside / 7.2.15: inside |
| D3 ext4 | 40 x 4 KiB appends 1 s apart, no fsync | n0-n5 empty; n10 empty,prefix:4; n30 prefix:24-28; n45 hole:40,prefix:36-40 | n0-n5 empty; n10 empty,prefix:6; n30 prefix:24; n45 hole:40,prefix:36-40 | n0-n30 empty; n45 prefix:31 | n0-n30 empty; n45 prefix:31 | 6.18.60: inside / 7.2.15: inside |
| D7 ext4 | rename over a durable file, no fsync | n0-n5 old; n10-n45 full | n0-n5 old; n10-n45 full | n0-n5 old; n10-n45 full | n0-n5 old; n10-n45 full | 6.18.60: inside / 7.2.15: inside |
| D1 xfs | file fsync, no dir fsync | n0-n45 full | n0-n45 full | n0-n45 full | n0-n45 full | 6.18.60: inside / 7.2.15: inside |
| D1 xfs | file + new dir fsync, no parent fsync | n0-n45 full | n0-n45 full | n0-n45 full | n0-n45 full | 6.18.60: inside / 7.2.15: inside |
| D2,P2 xfs | new file, no fsync | n0-n10 absent; n30 absent,full; n45 full | n0-n10 absent; n30 absent,full; n45 full | n0-n30 absent; n45 empty,full | n0-n10 absent; n30 absent,empty; n45 empty,full | 6.18.60: inside / 7.2.15: inside |
| D2,P2 xfs | new dir + file, no fsync | n0-n10 absent; n30 absent,full; n45 full | n0-n10 absent; n30 absent,full; n45 full | n0-n30 absent; n45 empty,full | n0-n30 absent; n45 empty,full | 6.18.60: inside / 7.2.15: inside |
| D3 xfs | 40 x 4 KiB appends 1 s apart, no fsync | n0-n30 empty; n45 prefix:27-30 | n0-n30 empty; n45 prefix:30 | n0-n30 empty; n45 empty,prefix:31 | n0-n30 empty; n45 empty,prefix:31 | 6.18.60: inside / 7.2.15: inside |
| D7 xfs | rename over a durable file, no fsync | n0-n30 old; n45 full | n0-n30 old; n45 full | n0-n10 old; n30 empty,old; n45 empty,full | n0-n10 old; n30 empty,old; n45 empty,full | 6.18.60: inside / 7.2.15: inside |
<!-- /kernel-table -->

Why 6.18 and 7.2 differ: from 6.14 a device that has done little writeback gets a
background-writeback threshold floor. Commit 6aeb991c54b2 ("mm/page-writeback:
consolidate wb_thresh bumping logic into __wb_calc_thresh", Jim Zhao, reviewed by
Jan Kara; in v6.14, not v6.13) moved `wb_thresh = max(wb_thresh, (thresh -
dtc->dirty) / 8)` with the comment "It's very possible that wb_thresh is close to 0
not because the device is slow, but that it has remained inactive for long time"
from `wb_position_ratio()` (dirty throttling only) into `__wb_calc_thresh()`, which
`wb_over_bg_thresh()` reaches through `wb_bg_dirty_limits()`. On 6.1 the fresh probe
device's share of recent writeout is about 0, so its background threshold is about
0, and its first dirty page goes out at the next 5 s flusher wakeup. On 6.18 and
7.2 its threshold is at least an eighth of the free background budget (tens of MB),
so a small un-fsynced write waits for the 30 s dirty expiry; on XFS its size update
then waits in the CIL for the next log worker. Checked in the source of 6.1.190 and
6.18.60 (`mm/page-writeback.c`), not traced.

The 6.18/7.2 sets are QEMU runs of an otherwise idle guest. Global dirty over the
background threshold (another writer) makes writeback start early again on every
kernel, so on a busy machine 6.18/7.2 also give the 6.1-like outcomes; the verify
job saw that on 6.18 and 7.2 under load.

### D9: truncate

Qemu set `d9` (`probes/linux/qemu/guest-init.sh`) runs the `trunc_*` variants of
`probes/linux/disk/d2` on 6.1.190, 6.18.60 and 7.2.15 only (no VM run), 2 runs per
kernel and filesystem (testdata `r6`, `r7`; the rows in `testdata/kernel-sets.txt` are
`<kernel> <fs> trunc_*`). Each writes and fsyncs a 16-block file (block i is byte i),
then shrinks it with `ftruncate`, or, for `trunc_up_full`, fills the filesystem (fallocate until
ENOSPC, then 4 KiB writes until ENOSPC) and grows a 4 KiB file to 1 MiB, then fsyncs.
The replay classifies the crash state (`probe.ClassifyTrunc`): `old` the 16 blocks,
`new` the target size with the kept bytes, `zerotail`/`holetail` the target size with
zeros in the kept part, `between` a size between the two, `short` a prefix of the kept
part. The `truncated` mark is a power loss after the grow, before its fsync. Cells as in
the kernel table, then the result of each op (`ftruncate`/`fsync`, the size by fstat
after it) over the runs.

<!-- d9-table -->
| Row, fs | Probe | 6.1.190 QEMU | 6.18.60 QEMU | 7.2.15 QEMU |
|---|---|---|---|---|
| D9 ext4 | 16 blocks shrunk to 5 blocks + 100 B, no fsync | n0-n5 old; n10-n45 new; ftruncate ok size 20580 | n0-n5 old; n10-n45 new; ftruncate ok size 20580 | n0-n5 old; n10-n45 new; ftruncate ok size 20580 |
| D9 ext4 | 16 blocks shrunk to 8 blocks, no fsync | n0-n5 old; n10-n45 new; ftruncate ok size 32768 | n0-n5 old; n10-n45 new; ftruncate ok size 32768 | n0-n5 old; n10-n45 new; ftruncate ok size 32768 |
| D9 ext4 | 16 blocks shrunk to 5 blocks + 100 B, then fsync | n0-n45 new; fsync ok size 20580, ftruncate ok size 20580 | n0-n45 new; fsync ok size 20580, ftruncate ok size 20580 | n0-n45 new; fsync ok size 20580, ftruncate ok size 20580 |
| D9 ext4 | full filesystem, 4 KiB grown to 1 MiB, then fsync | n0-n45 new; fsync ok size 1048576, ftruncate ok size 1048576, power loss before the fsync old | n0-n45 new; fsync ok size 1048576, ftruncate ok size 1048576, power loss before the fsync old | n0-n45 new; fsync ok size 1048576, ftruncate ok size 1048576, power loss before the fsync old |
| D9 xfs | 16 blocks shrunk to 5 blocks + 100 B, no fsync | n0-n10 old; n30-n45 new; ftruncate ok size 20580 | n0-n30 old; n45 new; ftruncate ok size 20580 | n0-n10 old; n30-n45 new; ftruncate ok size 20580 |
| D9 xfs | 16 blocks shrunk to 8 blocks, no fsync | n0-n30 old; n45 new; ftruncate ok size 32768 | n0-n30 old; n45 new; ftruncate ok size 32768 | n0-n30 old; n45 new; ftruncate ok size 32768 |
| D9 xfs | 16 blocks shrunk to 5 blocks + 100 B, then fsync | n0-n45 new; fsync ok size 20580, ftruncate ok size 20580 | n0-n45 new; fsync ok size 20580, ftruncate ok size 20580 | n0-n45 new; fsync ok size 20580, ftruncate ok size 20580 |
| D9 xfs | full filesystem, 4 KiB grown to 1 MiB, then fsync | n0-n45 new; fsync ok size 1048576, ftruncate ok size 1048576, power loss before the fsync old | n0-n45 new; fsync ok size 1048576, ftruncate ok size 1048576, power loss before the fsync old | n0-n45 new; fsync ok size 1048576, ftruncate ok size 1048576, power loss before the fsync old |
<!-- /d9-table -->

Sim, same sequences (`TestGrounding_D9`, 64 seeds): `-fs ext4` n0-n1 old, n5 new or old,
n10-n45 new; `-fs xfs` n0-n10 old, n30 new or old, n45 new; `posix` old at every mark;
with the fsync new everywhere on all three. Every measured kernel cell is inside the
`-fs ext4` or `-fs xfs` set. Under `full` the sim's grow succeeds on every profile
(`TestGrounding_D9` reads `ok new` at every mark), as every kernel returned 0 from
`ftruncate` and from the fsync, and the file was 1 MiB after the power loss.

### D10: writes on a full filesystem

Qemu set `d10` (`probes/linux/qemu/guest-init.sh`) runs the `spc_*` variants of
`probes/linux/disk/d2` on 6.1.190, 6.18.60 and 7.2.15 only (no VM run), 2 runs per kernel and
filesystem (testdata `r8`, `r9`; no rows in `testdata/kernel-sets.txt`: the probe takes no timed
marks, so the replay builds no crash states — row D10 makes no power-loss claim). Each variant
fills the filesystem (fallocate until ENOSPC, then 4 KiB writes until ENOSPC, as row D9's
`trunc_up_full` fill), records statfs, then pwrite()s at a chosen offset and fsyncs, first with
the filesystem full (phase zero), then, after shrinking the fill file by 8192 bytes (2
filesystem blocks; 6 KiB is not block-sized), on a second, identical file (phase small). The
first five variants write from block-aligned offsets; the later three (`spc_zerolen`,
`spc_tail`, `spc_unaligned`, same runs) add the shapes a block-aligned set cannot see: a len-0
write (at 0 and at the file's end), a write at the end of a 6000-byte file whose last block is
partly filled (1000 bytes at zero, staying inside that block; 4000 bytes at small, crossing
into a new block), and an extending 16384-byte write at the unaligned offset 1000 of a
1000-byte file. Each
op's result (`ok`, `ENOSPC` or the error text), the returned count `w` and the file's size by
fstat are the measurement, one fixture line per op. statfs at phase zero: ext4 `bfree` 2621
blocks but `bavail` 0. Those 2621 are the reserved-cluster pool, 2% of the filesystem's blocks —
the fixture's env dump (`dumpe2fs_h`, recorded before any fill: `Free blocks: 124719`) holds
`Block count: 131072`, and 2% of 131072 is 2621 — which statfs still counts as free while the
allocator hands none of it out: the fill's own 4 KiB write had just failed with those 2621 free.
The root reserve proper was used up by the fill (it runs as root); its size is the same dump's
`Reserved block count: 6553`. XFS `bfree` 4. The fill's fallocated size and the free op's target are per
variant (the pre files' metadata); the small phase's bfree is the zero phase's plus exactly 2
blocks in every run. Cells as in the kernel table, then the result of each write over the
runs (`w=-1` is the errno return; the size by fstat after it says nothing landed).

<!-- d10-table -->
| Row, fs | Probe | 6.1.190 QEMU | 6.18.60 QEMU | 7.2.15 QEMU |
|---|---|---|---|---|
| D10 ext4 | 4096 over allocated blocks | zero and small: w=4096 ok, fsync ok | zero and small: w=4096 ok, fsync ok | zero and small: w=4096 ok, fsync ok |
| D10 ext4 | 16384 over 4 allocated blocks | zero and small: w=16384 ok, fsync ok | zero and small: w=16384 ok, fsync ok | zero and small: w=16384 ok, fsync ok |
| D10 ext4 | 16384 at the end of a 1-block file | zero w=-1 ENOSPC (size 4096, fsync ok); small w=8192 ok (size 12288, fsync ok) | zero w=-1 ENOSPC (size 4096, fsync ok); small w=8192 ok (size 12288, fsync ok) | zero w=-1 ENOSPC (size 4096, fsync ok); small w=8192 ok (size 12288, fsync ok) |
| D10 ext4 | new file, first 16384 at 0 | zero open ok, w=-1 ENOSPC (size 0, fsync ok); small open ok, w=8192 ok (size 8192, fsync ok) | zero open ok, w=-1 ENOSPC (size 0, fsync ok); small open ok, w=8192 ok (size 8192, fsync ok) | zero open ok, w=-1 ENOSPC (size 0, fsync ok); small open ok, w=8192 ok (size 8192, fsync ok) |
| D10 ext4 | 16384 at offset 32768 into the hole of a 64 KiB sparse file | zero w=-1 ENOSPC (size 65536, fsync ok); small w=8192 ok (size 65536, fsync ok) | zero w=-1 ENOSPC (size 65536, fsync ok); small w=8192 ok (size 65536, fsync ok) | zero w=-1 ENOSPC (size 65536, fsync ok); small w=8192 ok (size 65536, fsync ok) |
| D10 xfs | 4096 over allocated blocks | zero and small: w=4096 ok, fsync ok | zero and small: w=4096 ok, fsync ok | zero and small: w=4096 ok, fsync ok |
| D10 xfs | 16384 over 4 allocated blocks | zero and small: w=16384 ok, fsync ok | zero and small: w=16384 ok, fsync ok | zero and small: w=16384 ok, fsync ok |
| D10 xfs | 16384 at the end of a 1-block file | zero and small: w=-1 ENOSPC (size 4096, fsync ok) | zero and small: w=-1 ENOSPC (size 4096, fsync ok) | zero and small: w=-1 ENOSPC (size 4096, fsync ok) |
| D10 xfs | new file, first 16384 at 0 | zero and small: open ENOSPC (no write) | zero and small: open ENOSPC (no write) | zero and small: open ENOSPC (no write) |
| D10 xfs | 16384 at offset 32768 into the hole of a 64 KiB sparse file | zero and small: w=-1 ENOSPC (size 65536, fsync ok) | zero and small: w=-1 ENOSPC (size 65536, fsync ok) | zero and small: w=-1 ENOSPC (size 65536, fsync ok) |
| D10 ext4 | len-0 at 0 and at the end of a 1-block file | zero and small: both writes w=0 ok (size 4096, fsync ok) | zero and small: both writes w=0 ok (size 4096, fsync ok) | zero and small: both writes w=0 ok (size 4096, fsync ok) |
| D10 ext4 | 1000 at 6000 inside the last block of a 6000-byte file (zero); 4000 at 6000 crossing into a new block (small) | zero w=1000 ok (size 7000, fsync ok); small w=4000 ok (size 10000, fsync ok) | zero w=1000 ok (size 7000, fsync ok); small w=4000 ok (size 10000, fsync ok) | zero w=1000 ok (size 7000, fsync ok); small w=4000 ok (size 10000, fsync ok) |
| D10 ext4 | 16384 at offset 1000 of a 1000-byte file | zero w=3096 ok (size 4096, fsync ok); small w=11288 ok (size 12288, fsync ok) | zero w=3096 ok (size 4096, fsync ok); small w=11288 ok (size 12288, fsync ok) | zero w=3096 ok (size 4096, fsync ok); small w=11288 ok (size 12288, fsync ok) |
| D10 xfs | len-0 at 0 and at the end of a 1-block file | zero and small: both writes w=0 ok (size 4096, fsync ok) | zero and small: both writes w=0 ok (size 4096, fsync ok) | zero and small: both writes w=0 ok (size 4096, fsync ok) |
| D10 xfs | 1000 at 6000 inside the last block of a 6000-byte file (zero); 4000 at 6000 crossing into a new block (small) | zero w=1000 ok (size 7000, fsync ok); small w=4000 ok (size 10000, fsync ok) | zero w=1000 ok (size 7000, fsync ok); small w=4000 ok (size 10000, fsync ok) | zero w=1000 ok (size 7000, fsync ok); small w=4000 ok (size 10000, fsync ok) |
| D10 xfs | 16384 at offset 1000 of a 1000-byte file | zero and small: w=3096 ok (size 4096, fsync ok) | zero and small: w=3096 ok (size 4096, fsync ok) | zero and small: w=3096 ok (size 4096, fsync ok) |
| D10 ext4 | name op: new empty file, O_CREAT and O_EXCL, then fsync (measured) | zero and small: open ok (size 0, fsync ok) | zero and small: open ok (size 0, fsync ok) | zero and small: open ok (size 0, fsync ok) |
| D10 ext4 | name op: mkdir (measured) | zero mkdir ENOSPC; small ok | zero mkdir ENOSPC; small ok | zero mkdir ENOSPC; small ok |
| D10 ext4 | name op: rename onto an existing name, same dir (measured) | zero and small: ok | zero and small: ok | zero and small: ok |
| D10 ext4 | name op: rename to a new name, room in the dir block (measured) | zero and small: ok | zero and small: ok | zero and small: ok |
| D10 ext4 | name op: rename to a new 255-byte name in a dir whose block is full (15 names, 4096 bytes) (measured) | zero ENOSPC (dir 4096); small ok (dir 12288) | zero ENOSPC (dir 4096); small ok (dir 12288) | zero ENOSPC (dir 4096); small ok (dir 12288) |
| D10 ext4 | name op: link, unlink (measured) | zero and small: ok | zero and small: ok | zero and small: ok |
| D10 xfs | name op: new empty file, O_CREAT and O_EXCL, then fsync (measured) | zero and small: open ENOSPC | zero and small: open ENOSPC | zero and small: open ENOSPC |
| D10 xfs | name op: mkdir (measured) | zero and small: ENOSPC | zero and small: ENOSPC | zero and small: ENOSPC |
| D10 xfs | name op: rename onto an existing name, same dir (measured) | zero and small: ok | zero and small: ok | zero and small: ok |
| D10 xfs | name op: rename to a new name, short-form dir (measured) | zero and small: ok | zero and small: ok | zero and small: ok |
| D10 xfs | name op: rename to a new 255-byte name in a dir whose block is full (14 names, 4096 bytes) (measured) | zero and small: ENOSPC (dir 4096) | zero and small: ENOSPC (dir 4096) | zero and small: ENOSPC (dir 4096) |
| D10 xfs | name op: link, unlink (measured) | zero and small: ok | zero and small: ok | zero and small: ok |
<!-- /d10-table -->

Name ops (variants `spc_empty`, `spc_mkdir`, `spc_rename_over`, `spc_rename_new`, `spc_rename_full`, `spc_link`, `spc_unlink`; same 12 runs, every run identical): one op per phase on empty files made before the fill, then an fsync of the changed directory. On a full ext4 an empty create, a rename (over a name or to a new one in a block with room), link and unlink succeed; mkdir and a rename into a full directory block fail at zero and succeed with 2 blocks free. On a full XFS create and mkdir fail even with 2 blocks free; a rename over a name or into a short-form directory, link and unlink succeed; a rename into a full directory block fails in both phases. The sim follows these cells per profile, under `full` and the `-enospc` draw (`spaceErr` in `disk/states.go`, `fsProfile.createSpace` and `renameSpace` in `disk/writeback.go`; `TestD10ProfileRule` checks the fields against the zero-phase cells): `-fs ext4` fails mkdir only, `-fs xfs` create and mkdir, and `posix` (stricter than Linux) all three. A rename or create into a full directory block is the gap listed under "Known gaps of the `-fs` profiles".

Every run of a cell was identical (12 runs, 2 per kernel and fs), so each cell is one state,
not a set. Five readings the table pins down. First, on both filesystems an overwrite of
already-allocated blocks never took ENOSPC: the sim's `full` gate (`needsSpace`) matches.
Second, a write that lands entirely inside blocks the file already holds never took ENOSPC
either — one shape measured: the 1000 bytes at 6000 of the 6000-byte file, into the unwritten
tail of the last, partly filled block, at phase zero, 12 writes (2 per kernel and filesystem),
succeeding on both. The sim's gate is per block (`needsSpace`, `disk/states.go:169`:
a write needs space only where it touches a block with no allocated byte), so under `full`
that write succeeds whole too. Third, a len-0 pwrite returns (0, ok) — at 0 and at the file's
end, on both, at both phases — which the sim matches (`writeErr`'s n==0 return precedes the
`full` check, `disk/states.go:155-156`).
Fourth, the error's shape: a failing buffered pwrite always returned the errno with nothing
landed (the fstat size unchanged), and every short write was a successful count ending at
a block boundary of the file offset (every run's block size equals the page size, 4096, so a
block boundary cannot be told apart from a folio/page boundary here) — 8192 of 16384 with 2 free
blocks from the block-aligned
4096; 3096 of 16384 at zero from the unaligned 1000 (the boundary 4096 minus the offset, on
both filesystems: the part inside the file's held first block lands and the folio loop swallows
the error into a short success, so even an allocating write from an unaligned offset does not
fail whole); 11288 of 16384 on ext4 at small (the boundary 12288 minus the offset, 2 free blocks
landed) — the 4 KiB folio loop reports what landed and swallows the error. XFS landed nothing in
any failing write, even the 16384-byte hole write at offset 32768 with 2 free blocks (cause not
measured: allocation group, or XFS's per-write worst-case extent reservation), would not extend
past a held block for the 16384-byte unaligned write even at small (w=3096 there too), yet
landed the whole 4000-byte crossing write at small (1 new block needed, 2 free) — consistent
with its refusal scaling with the write's reservation rather than the free-block count alone
(the cause was not measured); and its create needs more than 2 free blocks.
The fsync after every write — failed, short or whole — returned 0. Those shapes are syscall
level (one raw pwrite's count and errno, which is what the fixtures record): at the level a Go
guest sees, `f.WriteAt` of 16 KiB with 2 free ext4 blocks returns (8192, ENOSPC) — the loop's
reading of the short success plus the next call's ENOSPC — the same guest shape the sim's
`fileWrite` gives with the count and errno together (`host/fs.go:473-508`); the
sim's k is a prefix ending at a block boundary of the offset too, so the shapes match at
this level. The boundary's counts are measured at the syscall level,
from aligned and unaligned offsets; the Go-level (k, ENOSPC) is the loop's derived reading of
those counts, not itself measured.

Sim, split by path (`WriteAt`): under the `full` state the gate is `writeErr`'s
`needsSpace` check (`disk/states.go:151`; `needsSpace` at `states.go:169`) plus
`spaceErr` for created names (the per-profile rule above): only a write that needs a new block
fails, and it lands the bytes before its first block that needs space — the tail of the
file's last allocated block — and returns (that count, ENOSPC), no draw (`enospcPrefix`
with k 0, `disk/data.go`). Which writes fail: Linux phase zero failed only
the allocating writes from block-aligned offsets (extend, create, hole; an overwrite
never failed), and the sim fails exactly those: the spc_tail write at zero, 1000 at 6000
inside the unwritten tail of the file's last block, needs no new block and succeeds
whole, as on Linux (w=1000 err=ok); the spc_unaligned write at zero, 16384 at 1000,
lands the 3096-byte prefix inside the held first block and returns (3096, ENOSPC), where
Linux landed the same 3096 bytes and returned them as a short success (w=3096 err=ok) —
the shapes that used to mismatch now match; the one difference left is that the sim
returns the count and the errno in one call, where on Linux the pwrite returns the short
count as a success and a Go `WriteAt` loop takes the ENOSPC on its next call (inferred,
not measured). The sim has no almost-full state, so phase small has no sim counterpart.
The injected `-enospc p` draw (row D6's path) fails only the same allocating writes — an
ENOSPC it draws, picks or Hook forces on a write that allocates no block is dropped to
OK (`faultDrawn`, `disk/fault.go`) — and its landed prefix ends at a block boundary: the
larger of the bytes before the first block that needs space and the draw rounded down to
the block of the offset (`enospcPrefix` in `disk/data.go`). Under `-fs xfs` the
draw is not used and the landed part is only the bytes before the first block that needs
space (`fsProfile.drawPrefix` false): XFS landed nothing past the allocated blocks in every
measured cell, at phase small (24 KiB free by statfs) too, so the draw's block-rounded
prefix, ext4's 8192 of 16384, would be a shape XFS never produced. Free space between 1
and 16 blocks above the write's need is not measured for XFS.

### The `-fs` profiles cover 6.1, 6.18 and 7.2

The `-fs ext4|xfs` profiles (#350) were fitted to 6.1. Against the idle 6.18/7.2 sets
above they needed these changes:

1. **ext4, un-fsynced new file (D2, P2):** the name commits by n10 at size 0, so
   the result is `empty`, never `zeros`; the data lands only after n30 (n45 full).
   Needed for the newer kernels: no `zeros` state, and a data delay above 30 s
   (about the 30 s dirty expiry plus one 5 s flusher period).
2. **xfs, un-fsynced new file and rename-over (D2, P2, D7):** the name or rename
   commits at about 30 s, before the data, which gives `empty`. The data lands after
   n30 and sometimes not by n45. The profile's `full` at n30 is outside both kernels.
   Needed: a data delay above 30 s (the next log worker, about 60 s) and a "name
   durable, size 0" state. For D7 that is a zero-length replacement, which 6.1 never
   gave.
3. **ext4 D3 (appends):** the profile can produce `hole`; idle 6.18/7.2 never did
   (n45 is prefix:31). That is harsher than idle 6.18/7.2 but right for busy machines.
4. **No change needed:** D1 on both filesystems, D7 ext4, D3 xfs.

Because busy machines bring back the 6.1 outcomes on every kernel (above), each
profile is the union: it keeps the 6.1 states and adds the newer ones. There is one
profile per filesystem and no sub-profile flag: which kernel and how busy the
machine is are not known to a test, and a crash state any of them gives is one a
deployment can see. The seed picks among the union (`disk/writeback.go`
`fsProfiles`): each writeback timer, when a file's data is first dirtied, draws its
delay, and each XFS commit timer draws its slack.

| `-fs` | name commit (no fsync) | data written back (no fsync) | at a commit before the data |
|---|---|---|---|
| ext4 | 5.1 s | 5 s (6.1's first flusher wakeup), 30 s (the dirty expiry), or 35 s (idle 6.14+: expiry plus a flusher wakeup) | zeros (size durable), or empty if the timer drew 35 s |
| xfs | 30 s, or 32.048 s (the log worker rounded up by one level-3 timer-wheel slot at HZ=250) | 30 s, or 60 s (idle 6.14+: the next log worker) | empty |

`disk` `TestProfileSets` runs each probe sequence on the sim over 200 seeds and
records the states at each mark in `probes/linux/testdata/profile-sets.txt`;
`TestKernelCrossCheck` here fails when the profile gives a state no kernel gave at
that mark (the union of the four sets) or misses one any kernel gave. That is the
last column of the table above. Three states are allowed as twins
(`profileExceptions`, logged by the test): XFS `empty` at n30 for the new
directory and `full` at n30 for the rename (each seen at n30 for the twin new-file
rows, the same log-worker race on the same op shape: the sim cannot tell the rows
apart, and each row had 5 or 6 runs), and ext4 D3 `zeros` (the size committed
before any appended data, as 6.1's new file is at n10). `disk`
`TestProfileSetsMutants` removes each added state in turn and shows the sim stops
giving it.

## The disk model in detail

The exact rules of the simulated disk, for readers who need to know what a crash can and cannot produce. [concepts.md](concepts.md#the-simulated-disk) has the short version. The `C` numbers in parentheses name the published sources each rule was checked against.

- **Durability.** File data and size become durable only when you `fsync` the file. Create, mkdir, unlink, rmdir and rename form one ordered journal, and `fsync` of a **directory** makes all of it durable. By default, `fsync` of a file does **not** also make its directory entry durable (strict POSIX): a new file you wrote and synced can vanish after a crash if you did not sync its directory. `Disk.FileSyncCommitsJournal` switches to ext4-like behaviour.
- **Kill vs power loss.** A kill keeps the page cache, as `kill -9` does on a real OS. A **power loss** (`Kill.PowerLoss`) rebuilds the cache from durable state first. A power loss is a machine fault, so it crashes the disk whatever the process state: on a node whose process is already down it is traced `KILL (power loss, process down)` and the disk still crashes, while the process state is left alone. A plain kill of an already-down process is a no-op. A plain kill that lands while the process waits in an `fsync` lets that fsync finish first, as on Linux: the trace has `KILL (deferred: fsync in progress)` at the kill and `KILL (after fsync)` at the death, and the fsynced data is durable even if a power loss follows.
- **The `disk crash:` trace line.** Right after `KILL (power loss)` or `KILL (power loss, process down)` the trace has, for that node, `disk crash: sectors kept K/D, journal ops kept k/J, files F`. `D` is the number of 512-byte sectors of file data that were written but not yet durable at the crash, and `K` how many of them survived. `J` is the number of namespace operations (create, mkdir, unlink, rmdir, rename) not yet durable, and `k` how many survived; the survivors are always the first `k`, in order. `F` is the number of files (directories not counted) reachable from `/` after the crash. Without `Disk.Torn`, `K` and `k` are always 0. ` profile=<name>` and ` fs=<name>` are appended when `Disk.TornProfile` or `-fs` is not `posix`. Example: `sectors kept 1/1, journal ops kept 0/1, files 0` means the file's data sector survived, but its create, the one pending journal op, did not, so the file is gone.
- **Why a power loss does not lose unsynced data on every seed.** With `Disk.Torn` each crash draws what survives: the number of journal ops kept is uniform over 0 to `J`, so a lone unsynced create survives half of the crashes, and under the default `posix` profile each dirty sector, and a changed file size, survives on its own coin flip. A guest that never fsyncs therefore loses data on only part of the seeds that lose power, and the fraction depends on how much was pending at the crash. Without `Disk.Torn` every unsynced write and journal op is lost on every power loss.
- **What a power loss does.** In the default mode every write and journal operation that was not fsynced is lost. With `Disk.Torn`, each dirty 512-byte sector survives or not independently, the file size is either the old or the new one (with zero-filled holes), and a random prefix of the unsynced journal survives. The sector is the smallest unit of loss: a write that stays inside one sector and does not move the file's size is never split, so a record that starts and ends inside one sector, below the durable size, never comes back half new and half old. It can still come back wrong as a whole. Under `posix` and `writeback` the size and each sector draw separate coins, so when the new size survives but the record's sector does not, the record reads as the old durable bytes (an overwrite), as zeros (an append past the durable size) or, under `writeback`, as stale garbage. When the sector survives and the new size does not, a write that crossed the durable size is cut at the old size: its part below is new and the rest is gone, even inside one sector (a 20-byte write at offset 90 of a 100-byte file comes back as its first 10 bytes), so a half-written record does not need a sector boundary. A bug that only a half-written record can expose therefore needs a write that crosses a sector boundary or the file's durable size; one that a zero-filled or stale record of the right length exposes (a skipped checksum, say) does not. Under `-fs ext4` or `-fs xfs` only files whose write was in flight at the power loss tear, and there torn appends and torn overwrites both move by whole pages (the in-flight gate and page-granular appends and overwrites, below): under the `ordered` rule a page overwritten wholly below the durable size comes back whole, old or new (the page that holds the durable end of a file that grew can mix: page-granular overwrites, below). `-tornprofile ordered512` keeps the overwrite at the sector. Rename is atomic, but it needs a directory fsync to be durable, and a rename without a data fsync can give an empty file. A rename **over an existing durable file** without the directory fsync keeps the old content: write `/state.tmp`, fsync it, rename it over `/state`, lose power before the directory fsync, and `/state` is still there with its previous durable content, while the acked update is durable only in a file that is no longer reachable under any name. The rename is one of the pending journal ops of the `disk crash:` line (in this section); in the default mode a crash keeps none of them, and with `Disk.Torn` a random prefix of them, so unless it survived, the durable tree comes back as it was and a write the service had already confirmed to a client looks lost. `Disk.TornProfile ordered` carries the renamed file's data with the rename (in this section), but the rename itself still commits only by a directory fsync, or by landing inside the crash's kept journal prefix. `Disk.TornProfile` (flag `-tornprofile`, implies `-torn`) picks how torn file data comes back (the `C` numbers in parentheses name the published sources each rule was checked against; you do not need them to use the profiles):
  - `posix` (the default): the rule above. It is ALICE's permissive model (C127); real filesystems with delayed allocation or ordered data do not produce its zero holes in an append or its size ahead of the data, so a violation that needs one is a portability finding, not a Linux one.
  - `ordered`: ext4 `data=ordered` (also `nodelalloc`), XFS and btrfs. A dirty sector wholly below the durable size is an overwrite, and an overwrite tears per 4 KiB page under `-fs ext4`, `-fs xfs` and on an ext4 image (page-granular overwrites, below) and per sector under `-fs posix`; fsynced bytes are never dropped. Appended data persists as an in-order prefix, and the size ends with the kept prefix, so it never runs ahead of the data and an append never leaves a zero hole (under `-fs ext4` the size may run ahead, see page-granular appends below) (C43, C45, C48, C55, C128). A rename over an existing durable name makes the renamed file's data, as it was at the rename, durable when the rename commits, by a directory fsync or the crash's journal prefix (ext4 `auto_da_alloc` flushes the pages dirty at rename time; C45 "[Append, rename] → any op", C52); writes made after the rename tear by the rules above, and a rename to a new name carries nothing (C51). A rewrite after `O_TRUNC` (or a truncate to 0) persists as truncate-then-append: after a crash the file holds the old data, or a prefix of the new, never a mix (C45 "O_TRUNC Append → any op"). Any other file that shrank tears as under `posix`.
  - `writeback`: ext4 `data=writeback`. The same outcomes as `posix`, except that a lost appended sector inside the kept size holds stale garbage instead of zeros (C47, C129).
  - `ordered512`: the `ordered` rule on a sector-atomic disk (a 512e drive without power-loss protection, C44). Every outcome of `ordered`, except that an overwrite below the durable size keeps its own coin per 512-byte sector, so a page can come back half old and half new. It is what `ordered` did before overwrites tore per page.
  - **In-flight gate** (`-fs ext4` and `-fs xfs`, which use `ordered`). A torn crash tears only a file the kernel could have been writing at that instant; every other unsynced file comes back as after a plain power loss (its durable data, nothing of the unsynced writes), as the measured kernels left a file whose writeback had not started. A file's write is in flight when (1) its periodic writeback is due within 4 s; (2) an fsync of it is waiting on the device (`Disk.FsyncLat`; it stays in flight however long a `slowdisk` stretches the wait); or (3) on ext4 only, within 4 s after another file's fsync committed the journal while this file's size was not durable (an append, or a truncate to 0 since its last persist), since `data=ordered` flushes that data before the commit. The 4 s is fitted to the kernel fixtures, not measured: the sim lands a writeback at one instant, 5 s after the write at the earliest, and 4 s is the smallest whole second that reaches the states the kernels showed without reaching ones they did not. Rule 1 opens the window up to 4 s before the timer that lands the data, so for the 30, 35 and 60 s timers a file is in flight up to 4 s before `dirty_expire` when the kernel flusher has not yet issued it: an over-reach of at most 4 s per file. A kill (not a power loss) during an fsync leaves the file in flight until the next fsync of it, its next writeback or the next power loss. Only a file fsync's commit pulls other files in; the periodic commit and a directory fsync do not (an under-reach). Under `-fs posix` every dirty file is a tear candidate, as before.
  - **Page-granular appends** (`-fs ext4` and `-fs xfs`). A torn append keeps whole 4 KiB pages (`Mode.PageSize`): the kept prefix runs to the end of the page of its last kept sector, sparse holes inside that page included, and the durable size ends at that page end or at the file's size, whichever is lower. When a bad sector (`bad-range`) or a page dropped by a failed fsync cuts the append short, the size never covers the cut and never drops below the durable size. On xfs it ends at most at the start of the cutting sector's page (or at the durable size, if that is higher). For a bad sector that is because XFS does not move the on-disk size for a write that failed (`xfs_end_ioend` skips `xfs_setfilesize` on an error) and that write covers at least the whole page; the floor is an upper bound over ioend splits (a size at an earlier page end needs those pages written by an earlier write), not the one-write case, where the size stays at the durable size. For a dropped page no write fails (the failed one was the earlier fsync's), so the floor there is a sim choice that under-reaches: on XFS a later successful write moves the size over a dropped page, whether the page was dirtied again or not. On ext4 it ends at most at the start of the cutting sector: a sim choice, since no kernel fixture has a bad range. On xfs the size never runs ahead of the data. On ext4 it may, on a coin, run ahead over appended sectors whose data was not kept, which then read as zeros up to a page end, the file's size or the cut (the `sizeAhead` state the kernels showed); it never runs past the cut. Under `-fs posix` the grain stays the 512-byte sector.
  - **Page-granular overwrites** (`-fs ext4` and `-fs xfs`, and the `mangosim exec` crash scope). An overwrite below the durable size is kept or dropped per 4 KiB page (`Mode.PageSize`): the page's dirty sectors are written back with the page, so every page wholly below the durable size comes back whole, with its old bytes or its new ones, as on a disk with atomic 4 KiB writes. One page can mix: the page that holds the durable end of a file that grew, when the durable size is not a multiple of the page. `tearSplit` splits that page at one 512-byte sector boundary: the sectors from it up are the append's first (kept or dropped by the append's prefix draw), the ones below it take the page's coin. The boundary is the start of the sector holding the durable end, and on an ext4 image past a committed base's low (`Inode.baseLow`) the end of the sector holding that low. A write that overwrites bytes on both sides of the boundary can come back cut there, new below it and old above, or the reverse. A disk with atomic 4 KiB writes writes that page back at once, so in it the sim is stricter than the disk. A page with a dirty sector in a bad range (`bad-range`) keeps none of its dirty bytes. The rule decides only which unsynced bytes reach the disk: fsynced bytes are never dropped. The page grain is kinder than a disk with atomic 4 KiB writes in one other state: two separate writes into one page, with a writeback of the page between them, can on the disk leave the first new and the second old after a power loss. The sim gives that state only when its own timeline made the first write durable before the crash (the flusher's writeback, a journal commit, or another file's fsync pulling the file in); when both writes are still dirty at the crash, the page comes back with both or neither. A store that writes a record's header and body in two calls into a preallocated file can lose a real torn-record state. `-tornprofile ordered512` is the same `ordered` rule for a disk whose 512-byte sectors are atomic but not its 4 KiB pages (a 512e drive without power-loss protection): there an overwrite tears per sector, and a page can come back half old and half new. Under `-fs posix`, and under `posix` and `writeback` on every filesystem, an overwrite tears per sector.
  - Not modelled: cross-file ordering (no profile orders an append before a later operation on another file, which none of these filesystems guarantee, C45); page-granular tearing under `-fs posix` (the unit there is the 512-byte sector); ext4's in-block size commit (an append that ends inside an already written block can have its size committed before its data lands, a state the sim never builds); garbage taken from another file's stale blocks (`writeback` uses a pseudo-random fill).
- **Lost fsync** (`Disk.LostFsyncProb`). An fsync returns success and does nothing. This breaks an assumption most storage code relies on, so violations under it are expected; use it to test whether your code notices.
- **EIO** (`Disk.EIOProb`). A read, write, truncate, allocate, fsync, create, mkdir, unlink, rmdir or rename fails with `EIO` and has no effect, and so does an open with `O_TRUNC` of an existing file. The trace names a create or an `O_TRUNC` open `disk: EIO open <path>`, and appends `path=<p>` to inode-based disk-fault lines (`read`, `write`, `fsync`, `truncate`, `allocate`, `seek`, `fstat`, `readdir`, `futimes`, lost fsyncs, and pending-errseq fsync errors) and `BAD RANGE` lines (quoting `<p>` when empty or containing spaces, quotes, or control bytes). A read fails only when part of it is not in the page cache (written, truncated or read since the last power loss). A failed fsync persists nothing and leaves the data dirty, so a retry can succeed. With `Disk.FsyncErr` set to `disk.FsyncErrLinux` (a `disk.FsyncErrMode`, from `disk`; flag `-fsyncerr linux`), a failed fsync behaves as on Linux ext4, XFS and btrfs ("fsyncgate"): the kernel marks the dirty pages clean and drops them from the durable state, and a retry returns success and persists the file's size with zeros over the dropped bytes (measured on Linux 6.18.60 and 7.2.15, ext4 and btrfs). Reads, the size and an `O_APPEND` offset still see the new bytes until a power loss. Dirtiness is tracked per 4 KiB page (`Mode.PageSize`): a later write anywhere in a dropped page makes the next successful fsync write the whole page, dropped bytes included, so only a page that nothing touched again stays lost. The error is reported once per file descriptor (errseq, Linux 4.17+): another descriptor opened before the failure gets `EIO` once on its next fsync, and one opened after the error was reported does not. `btrfs` is accepted as an alias of `linux`: btrfs keeps the page cache too. The default `posix` (`disk.FsyncErrPosix`) keeps the data dirty so a retry persists it. A failed directory fsync is not affected.
- **ENOSPC** (`Disk.ENOSPCProb`). A write or allocate that needs new space, and a create, mkdir or rename, fail with `ENOSPC`. A growing truncate never does (it allocates no block, only a hole; ext4 and XFS grow a file on a full filesystem too). The trace names a create `disk: ENOSPC open <path>` and appends `path=<p>` to inode-based `write` and `allocate` errors. A failed write lands a random prefix of the buffer (possibly none) and returns the short count.
- **fsync latency** (`Disk.FsyncLat`). Each fsync takes a random time between half and one-and-a-half times this value, of virtual time. The whole node blocks (wasm is single-threaded), and the sync takes effect **at the end**, so a kill or power loss in the middle leaves it unapplied. A `slowdisk` fault multiplies the latency of one node by 20-99 for a while (a `FsyncLat` of 0 counts as 1 ms while it lasts).
- **Disk-call latency** (`Disk.ReadLat`, `Disk.WriteLat`, `Disk.OpLat`; flags `-readlat`, `-writelat`, `-oplat`; env `MANGOSIM_READ_LAT` and so on for `mangosim exec`). Each read, data write or metadata call (open, stat, readdir, truncate, rename, unlink, mkdir) takes a random time between half and one-and-a-half times the value, of virtual time, drawn from the same per-node stream as the fsync's (one draw per call, at the entry of the call). The whole node blocks during the wait. A plain kill during any of these waits is deferred, as for an fsync, spelled `KILL (deferred: disk op)`. While a **write** waits, the file's writes are in flight for a torn crash under `-fs ext4`/`xfs` (the same rule an fsync wait's are); reads and metadata calls mark nothing in flight. All three are off by default in the host, draw nothing when off, and leave every earlier trace byte-identical; `mangosim exec` defaults the write to 8us (the bench's write p50) and the metadata call to 2us (the least value whose lowest draw is one microsecond), recorded in the header (`read_lat` and so on, only when on), which replays and shrinking read back, so a trace recorded before the defaults replays as it was recorded. Not grounded yet (row L1 of the inventory above): the draw shape is assumed, no kernel probe has measured real per-call latencies, and the native bench of the shape (three runs on pg, the numbers in the row) is the ground the exec defaults stand on; no sweep turns the host's knobs on.
- **Slow I/O** (fault-plan kind `slow-io`, `-mix` name `slowio`, weight 0 by default; `Config.SlowIOs`). Like `slowdisk` for the other calls: one node's `ReadLat`, `WriteLat` and `OpLat` are multiplied by 20-99 for 500 ms to 4 s (a latency of 0 counts as 1 ms while the window lasts, as `slowdisk` does for fsync). Fsync keeps `slowdisk`'s factor. The trace shows `SLOW IO x<factor> until <t>` on the node. The latencies are ungrounded (row L1 of the inventory above).
- **Cross-file pick** (fault-plan kind `cross-file`, `-mix` name `crossfile`, weight 0 by default; plan fields `path` = a, `path2` = b). A point event on one node: its next torn crash (`-torn`) forces an outcome the model can already draw, a's unsynced data lost and b's latest pending journal op kept, with b's unsynced data written as far as the profile lets any draw write it (dropped pages, ext4's pulled unmapped file and the other tear bounds still hold), and every crash coin drawn as without it. Empty paths resolve when the event fires: a to the node's largest file with unsynced data, b to the file the latest pending journal op names, else the latest-dirtied other file. The trace shows `CROSS-FILE "<a>","<b>" armed` at the event and, at the crash, `CROSS-FILE "<a>","<b>": keep <drawn>-><kept>, b data <kept|none|not in flight|bad range>`; a pick the crash cannot apply (torn off, a with nothing unsynced, b with nothing pending, b's latest op an unlink, a and b one file, a carry rename in the raised journal prefix) prints `CROSS-FILE "<a>","<b>": <reason>, ignored`. An applied pick raises the strictness tag `cross-file-tear`. It does not model cross-file ordering (in this section): it raises the hit rate of one outcome.
- **Persistent disk faults** (fault-plan kinds `disk-full`, `bad-range`, `fs-readonly`, `fs-shutdown`; `-mix` names `diskfull`, `badrange`, `fsro`, `fsshutdown`, weight 0 by default). The probabilities above are memoryless: each op flips its own coin. These are states with memory, applied to the disks of the event's `nodes` from `at` for `dur` (0: until the run ends). A state stays on while any window of its kind is open on the node: an inner or overlapping window ending does not clear it, and a window with `dur` 0 is never closed by another. They draw no randomness, and an op a state fails makes no injected-error draw, so the rest of the run's random stream is as it was; an op-fault plan's op numbers (`disk-eio` and so on) do not count these ops.
  - `disk-full`: every write that needs new space (past the end of the file, or into a hole a growing truncate or a write past the end left), create, mkdir and rename fails with `ENOSPC`, since the disk is already full. A failing write first lands the bytes of its range before the first block that holds no allocated byte, wherever it starts: nothing when its first block is such a block (for example a write at or past the file's allocated end, or into a hole), otherwise up to that block (a 16384-byte write at offset 1000 of a 1000-byte file lands 3096 bytes; an 8192-byte write at offset 0 of a 4096-byte file lands 4096), and the call returns that count together with the `ENOSPC` (`enospcPrefix`, `disk/data.go`). An in-place overwrite of already-written bytes succeeds, as on ext4 and XFS. Opens, reads, fsyncs, unlinks and truncates still work: a growing truncate succeeds, as a hole that allocates no block. A power loss does not clear it.
  - `bad-range` (`path`, `from`, `to`; an empty path picks the node's largest file, `to` 0 means to the end of the file): bad media under a byte range of one file, found when the fault fires. A read that needs a sector of the range from the device fails with `EIO`. Data still in the page cache reads fine, and after a power loss nothing is cached. Writes land in the page cache, but an fsync while a dirty sector is in the range fails with `EIO`. Under `-fsyncerr linux` that failed fsync drops the file's dirty pages, as an injected fsync `EIO` does, so the data reads back old after a power loss. Under `posix` the data stays dirty. A power loss does not clear it. ATC'20 shows a block that keeps failing only for btrfs (C115); for ext4 and XFS it is an assumption.
  - `fs-readonly`: ext4 after a journal fault, which aborts the journal and remounts read-only (C14, C136; ATC'20, kernel 5.2.11). Every mutating op fails with `EROFS`: write, truncate, create, mkdir, unlink, rmdir, rename, and an open for writing or with `O_TRUNC`. Reads and read-only opens work. Every fsync, clean or dirty, returns `EROFS` (ext4 v5.10 `ext4_sync_file`; v6.6 returns `EIO` there, not modelled), persists nothing and leaves the data dirty, so a power loss drops it. A power loss (remount) clears the state. ext4's `errors=continue|panic` mount options are not modelled.
  - `fs-shutdown`: XFS after a journal fault, which shuts the whole filesystem down (C34). Every op fails with `EIO`, including reads, opens, stat and readdir. A power loss clears it. XFS first retries failed metadata writes, forever by default (C13); that is not modelled, and the shutdown is immediate.
- Not modelled (until you set them): any virtual time for reads, writes and other calls besides fsync (`-readlat`/`-writelat`/`-oplat`, above).
- **Strictness tags**. Several of the default models are stricter than Linux under its common settings. When a power loss exposes one of those choices, the disk records a tag. Tags draw no randomness and never appear in the trace (`CrashReport.String` ignores them). They are labels: no checker, exit code, relax check or nightly filing reads them, so a tag never makes a violation clean. A tag is raised when the strict choice changed an outcome, such as data lost or a dentry gone that ext4 would have kept. Where a rule cannot be exact it errs towards firing, because a false "no tag" would mark an artefact as model-independent. The tests show, with torn crashes off, that `needs-dir-fsync` fires exactly when the outcome differs from `-ext4`'s, that under `-tornprofile posix` `rename-over-unsynced` fires whenever it differs from `-tornprofile ordered`'s, and that under `ordered` some tag fires whenever it differs from `-ext4 -tornprofile ordered`'s. With torn crashes `needs-dir-fsync` compares against `-ext4` with the same journal prefix and `rename-over-unsynced` can only over-fire. One known gap: the model's ordered rename flush keys on the target name being durable, while ext4's `auto_da_alloc` keys on it being live. A rename over a name that is durable but was unlinked or renamed away is flushed by the model and not by ext4, so there the model is the lenient side and `-ext4 -tornprofile ordered` can differ from `ordered` with no tag; the untagged side is the one that matches ext4. So no tag means the run did not depend on these five rules as far as those checks go, not that every relaxed mode gives the same outcome. A tagged run is not proven to be a model artefact; the relax check and a causal A/B decide that. Each crash's tags are in `CrashReport.Strict`, and the per-disk counts are in `FS.Strict`. `host.Result.DiskModel` names the models (for example `fsync=posix torn=posix`, plus `fs=ext4` or `fs=xfs` for a filesystem profile (the legacy `-ext4` flag also reads `fs=ext4`) and `lostfsync` when that is on), and `host.Result.StrictTags` is the union over nodes. raftsim prints `model="…" tags=…` on each `BAD` line (`tags=none` if empty) and under a violating single run. `mangosim sweep` writes `disk_model` and `strict_tags` on violating seeds in `summary.jsonl`, and `mangosim nightly` writes them on each hit in `run.json`.

  | tag | fires at a power loss when | what Linux does | the knob that removes it |
  |---|---|---|---|
  | `needs-dir-fsync` | the names left by the crash (path to inode) differ from the ones `-ext4` would leave for the same crash. `-ext4` commits the whole journal on every successful file fsync, so it keeps every name change made before one: a create, mkdir, rename (to a new name or over an old one), unlink or rmdir that the strict crash dropped. Examples: the WAL pattern "rename, append, fsync, crash", an atomic replace or a log-segment unlink followed by an fsync of another file. Changes that cancel out (a->b->a) do not fire. A torn crash keeps a random journal prefix; `-ext4` is taken to keep the same prefix plus everything before the last file fsync | ext4 and XFS persist the dentry on file fsync (C74; XFS is a C78 inference) | `-ext4` |
  | `rename-over-unsynced` | a rename over an existing name (live or durable) was committed (by a dir fsync, an `-ext4` file fsync, or the crash's journal prefix) while its source had data unsynced at the rename and not fsynced since, the model did not flush it, and the crash lost some of that file's data while it is still reachable. Under `-tornprofile posix` that is any such rename. Under `ordered` it is a rename over a name that was live but not yet durable, such as a file created and fsynced without a dir fsync: the model's ordered flush keys on the durable name and ext4's on the live one. Writes after the rename never count (auto_da_alloc does not flush them either); a source dirty at the rename and written again after it fires even if only the later writes were lost | ext4's `auto_da_alloc`, XFS and btrfs flush the data with the rename (C45, C52) | `-tornprofile ordered`, when the target name was durable at the rename (fsync its directory after creating it) |
  | `torn-append-nonprefix` | under `-tornprofile posix`, a file kept its new size while a dropped appended sector held non-zero data (a zero tail or hole) | ext4 data=ordered, XFS and btrfs persist appends as an in-order prefix (C43-C45, C48) | `-tornprofile ordered` |
  | `fsync-retry-persisted` | under `-fsyncerr posix`, an fsync returned `EIO` with dirty data, a later fsync of the file persisted it, and then the power failed | ext4, XFS and btrfs mark the failed pages clean, so the retry persists none of their bytes (fsyncgate, C4-C6) | `-fsyncerr linux` |
  | `lost-fsync` | an fsync returned OK and persisted nothing (`-lostfsync`) | no filesystem does this; only a device that lies about flushes | `-lostfsync 0` |

Every disk decision comes from a per-node random stream, so disk faults replay. The error knobs (EIO, ENOSPC) draw randomness only when their probability is above 0, so a run that leaves them at 0 is byte-identical to one from before they existed.
