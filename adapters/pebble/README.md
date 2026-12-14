# pebble adapter (M1)

A mangosim target for [pebble](https://github.com/cockroachdb/pebble) v2.1.7 (`github.com/cockroachdb/pebble/v2`),
CockroachDB's storage engine. One server node runs pebble on `vfs.Default` (the mangosim disk, through the compat
entries of #374); one client node drives it over simnet. Tier 2: a K2 kit run (`checker.CheckKit`) plus the
checks below. Everything it reports is **untriaged**.

## Layout

| Path | What |
|---|---|
| `guest/` | the wasip1 program: HTTP on simnet :8080 (`POST /write`, `GET /get`, `POST /flush`, `POST /dump`), pebble in `/data` |
| `timing.go` | the dump phase's timing the guest reads (`DumpAt`, `DumpWindow`, `RetryBackoff`; `timing_test.go` pins its harness constants through the target's flags) |
| `targets/pebble/check/` | the trace checker (`check.Check`): synthetic tests per rule, real-trace tests and mutants |
| `targets/pebble/testdata/` | twelve recorded, filtered, gzipped traces (regenerate in `mangosim/`: `PEBBLE_RECORD=1 go test -run TestRecordTestdata ./targets/pebble`) |
| `build.sh` | builds the guest through `mangosim build` (a plain wasip1 `go build` fails: pebble's `vfs` has no wasip1 FS upstream) |
| `targets/pebble/arms_test.go`, `arms.sh` | `TestArm`: one fault arm over a seed range through the real path, with a total by class |
| `targets/pebble/target.go` | the registry target the sweep runs (`mangosim sweep -target pebble`; `scripts/sweep_lib.sh` TARGET=pebble, KIND=mangosim): runs seeds and judges each with `check.Check` |
| `targets/pebble/{main,faults,stop,record}_test.go` | scenario tests through `scenario.Run` |
| `targets/pebble/dumpwindow_test.go` | the dump window over one supervisor restart (sweep seed 703853), and its fail-closed side |
| `verify.sh` | `tests`, `lint`, `pin` (the CI determinism gate) and `seeds` (the fsync-cost plan's two arm seeds through `mangosim sweep`) in the CI environment |

## Workload and promises

Every write is one pebble batch of one or two sub-ops (set or delete), committed with `pebble.Sync`. Each sub-op
also writes a journal entry `w/<op id>` in the same batch. Mix per client op: 25% get, 10% delete, 20% two-key
batch, 45% single set, on three keys. Client 0 asks for a `Flush` every 40 ops and a whole-range `Compact` every
150. A 256 KiB memtable with ~1 KiB journal values and `L0CompactionThreshold` 2 give, fault-free on seed 1, 16
flushes, 16 compactions and 17 WALs (14 over recycled files) in 1768 writes.

The dump starts at 18 s (`-dump`), two seconds after the clients stop issuing, and the client decides at most
`DumpWindow` later (`timing.go`: the supervisor's 500 ms restart delay + the 250 ms retry backoff + the reopen
allowance + one 200 ms retransmit = 1.2 s), so the outcome, the final reads and `CLIENT DONE` are in the trace
before the default stop at 20 s. The window covers one supervisor restart of the store during the dump's reopen:
sweep seed 703853's dump reopen hit an EIO on the MANIFEST sync, the store came back 500 ms later, and the dump
landed 973 ms after it began; the earlier 900 ms window (dump at 19 s) had given up on it, `dump-failed` and
`harness-incomplete` over a store that held every acked write (`targets/pebble/dumpwindow_test.go`). A store that
stays down is still `dump-failed`.

| Promise | Checked by |
|---|---|
| A write acked with `Sync: true` survives kill -9 and power loss | kit ack-has-effect: the dump closes and reopens the DB and emits one effect per journal entry |
| Unknown outcomes are maybe-applied | a write that errors or times out is `kv.info`; never retried under its op id (harness checklist 1-3) |
| Reads see the latest acked write (a delete is a put of the empty value) | kit kv-linearizable, including one final read per key after the reopen |
| A `Sync` batch is readable once published, before its WAL sync returns (pebble v2.1.7 commit.go:174-178, documented) | a get may read a pending `Sync` put; if a power loss in that window drops the record, `check/linexcuse.go` drops that put and the gets that read it inside the window — the put's key, a return at or after its invoke, an invoke at or before the kill line — from the kv history, re-checks it, and warns `read before WAL sync, lost at power loss` when it is then linearizable (seeds 173, 329, 844682; never an acked put, never at a kill -9). A put counts only if invoked in the incarnation's serve window, from its listen line (the host's `listen`, or the guest's `SERVER up`) to its end; the history before the cut also keeps a never-acked put an earlier incarnation served whose effect is in the dump, done at the killed incarnation's first line |
| A batch is atomic across a crash | the dump names a batch with one of its two journal entries (`BATCH TORN`, harness ack `batch-torn-<id>`): class `batch-atomicity` |
| Each op takes effect once | kit at-most-once |

Harness classes (as bbolt's): `vacuous run`, `harness-incomplete`, `restart failure`, `client crash`, the
`dump-undecided` marker for runs stopped before the dump (`stop_test.go`, the bbolt state matrix).

## Fail-stop on an injected disk error (pebble's design)

Pebble ends the process on a failed commit (`Logger.Fatalf("pebble: fatal commit error")`, db.go:885: "the commit
pipeline will be horked") and panics on a failed WAL close or create (`rotateWAL`, db.go:2822/2835). That is its
design, treated like bbolt's startup EIO (#376): not a violation. The guest's `Logger.Fatalf`, its handler
`recover` and its startup path print `FAILSTOP io=<eio|enospc>`; the startup path (a failed restart) also emits
the harness ack `restart-failed-<cause>` (the #376 prefix) when the error wraps `syscall.EIO` or `ENOSPC` —
a fatal commit or a WAL rotation panic of a running store is that store's fail-stop, not a failed restart
(seed 2478's EIO was on a WAL write of a live DB), so it emits no such ack; a later successful
dump emits the matching effects. The checker excuses a server exit only if that same incarnation traced a
host-injected fault of that kind at most 10 ms (sim) before the FAILSTOP line (`failStopWindow`; measured on
c5-eio seeds 1-100: 224 FAILSTOP lines, fault-to-line gap 0 ns in all 224, open-path ones included), and the
exit code is the one of the path that named the stop (harness checklist item 10: place, time, site). The one
exception is a failed WAL write, whose error pebble's async WAL writer surfaces only at the next commit, which
can be much later than the window (seed 2478, `testdata/late-wal-eio-seed2478.txt.gz`: the injected EIO on the
WAL write at 7.339 s, the guest's `PEBBLE walerr` at the same ns, the fatal commit error at 7.407 s, 68 ms).
Such a stop is excused past the window only when the FAILSTOP text and a `walerr` line of that kind name the
same absolute file path and that walerr came within the window of the injected fault (`incarnation.walStopCause`;
the walerr proves the faulted file was a WAL file — the guest prints walerr only for WAL ops). The second late leg
is a stop that names the failed fsync itself: the FAILSTOP text is `sync <absolute path>: <errno of the kind>` read
strictly, os.PathError's fsync format (`incarnation.syncStopCause` / `namesFailedSync`: the verb exactly `sync` —
not `fsync` or any other `*sync` — the path absolute, longer than `/`, holding no space and no colon and closed by
the `: ` os.PathError prints, the errno text the whole rest of the line — byte for byte, the single spaces as
printed, no tab, no doubled space, nothing trailing), an injected fsync fault of that kind was traced at or before the stop,
and the incarnation traced no other line of its own between that fault and the stop — host lines (a lost fsync, an
EROFS fault) count like guest-printed ones; only injected fault lines are skipped. The fault line is stamped at the
fsync's completion (host/fs.go `syncInode` traces after the latency wait), so the gap is the guest's error path, not
blocked time: seed 7978 (`testdata/late-opensync-eio-seed7978.txt.gz`) printed the stop 33 ms after the EIO on its
temporary OPTIONS file's fsync, all of it pebble.Open's deferred closes and successful, untraced fsyncs stretched by
the run's slow-disk fault (factor 50). Like the WAL leg the tie is causal, so it has no upper time bound; a trace
without the guest's `SERVER errtext` line cannot verify the errno pairing and fails closed (no excuse). Everything
else keeps the 10 ms bound. The nearest
fault of the kind decides; an older one does not excuse the stop (`TestFailStopWindow*`, `TestLateWALFailStop*`,
`TestLateSyncFailStop*`, `TestLateSyncStopTextShapes`, `TestLateSyncStopTextProperty` (every single-byte edit of
seed 7978's stop against an independent regexp oracle), `TestLateSyncNoErrtextFailClosed`,
`TestLateSyncMatchingFaultPosition`, `TestLateSyncHostLineBreaksTie`, `TestRealLateOpenSyncIsFailStop`,
`TestRealFailStopTimeWindow`: seed 15's EIO moved to 0 s is flagged):

- `FAILSTOP io=<kind> fatal:` or `open:` (pebble's `Fatalf`, the startup path), exit 1;
- `FAILSTOP io=<kind> panic:` (the guest's handler `recover`, the error wraps the errno), exit 2;
- a runtime panic, exit 2, whose **panicking goroutine** (the first `goroutine N [` block of the dump) has its
  `panic(` called by `(*DB).rotateWAL` at db.go:2822 or 2835, with a WAL fault of that kind at most 10 ms (sim)
  before the panic line: a fault line, then the guest's `PEBBLE walerr <op> <file>.log: <error>` (its `vfs.FS`
  wrapper prints a failed write, sync or close of a WAL file; the `WALCreated` listener prints a failed create).
  There the runtime dies of "sync: unlock of unlocked mutex" while unwinding and prints the error as a bare
  pointer, so the frame and the walerr line name the site. All 4 rotateWAL panics in c5-eio seeds 1-50 had the
  fault, the walerr and the panic at the same sim time.

The deliberate fsyncgate panic at `atomicfs.(*Marker).Move` (marker.go:231, a failed directory fsync while the
manifest marker moves; seed 1134, trace `testdata/marker-move-eio-seed1134.txt.gz`) is excused the same way: that
frame raised it, the panic text is the errno text, and an injected fsync fault of that kind came at most 10 ms
before. It is checked before the Open case because the Open replay's flush can raise it.
A runtime panic inside `pebble.Open`, or after a `FAILSTOP … open:`, with an injected fault (EIO or ENOSPC) at or
before it, is `open-teardown-panic`, never excused: an Open that fails must return its error. Without such a
fault the exit is a `restart failure`. If the store was
read back later, the run is judged in full (the kit's #376 `restart-failed-*` warning, "never read back", is
dropped when the dump closed that ack). If the dump never ran and a server's
incarnation at the dump cutoff (built from `SERVER up` and exit lines strictly before
the earliest of `CLIENT dump FAILED`, the `dump-failed` harness ack, and
`CLIENT DONE`) fail-stopped with no later incarnation reaching `SERVER up`
strictly before that instant, the run is **inconclusive** (a warning), and the
kit's `dump-failed` / backed `restart-failed-*` acks are folded into that
warning; a restarted incarnation still inside `pebble.Open` at the cutoff does
not clear that fail-stop, while an exit at or after the cutoff leaves
`harness-incomplete` and `dump-failed` standing. Nothing else is excused. The generic `checker.Check` (#376) of `mangosim sweep` reads every
`restart-failed-*` ack as inconclusive, read back or not, and calls the seed-32 trace inconclusive, so the sweep
judges pebble with the `pebble` registry target (below), which calls `check.Check`.

## Disk model and the fidelity list

Default `-fs ext4 -torn -tornprofile ordered -fsyncerr linux`, the rows of `../README-pebble-fidelity.md` that
match Linux; `-fs xfs` is the second arm. Rows that make the sim harsher than Linux, and what the harness does:

| Row (stricter or not compared) | Handling |
|---|---|
| `SyncTo` is a full fsync here (sync_file_range on ext4) and faults land on it | `BytesPerSync` 1 GiB: no `SyncTo` is ever issued, so no fault lands on a sync Linux ext4 would not make; WAL `WALBytesPerSync` is 0 (default) |
| Disk-health stall detector not modelled | `FS: vfs.Default`, not `WithFSDefaults`: no disk-health wrapper |
| posix model: names, renames, torn appends stricter | target is `-fs ext4`; posix only in the C5 baseline arms (where pebble is still clean) |
| EIO/ENOSPC memoryless per op (D6) | the fail-stop rule above; `-enospc` is not in the target mix (preallocation is a no-op here, so ENOSPC only surfaces at writes: kinder and stricter at once) |
| `-lostfsync` (adversarial by design) | not in the target mix; only the C5 baseline arm |
| Overwrite in place (WAL recycling, not compared) | left on (pebble's default; 14 of 17 WALs recycled fault-free). A finding resting on a recycled WAL tail is a sim question first |
| Hard links (copy semantics), `GetDiskUsage`, flock vs fcntl | not exercised: no checkpoint or ingest, one process |

## Sweep target

`scripts/sweep_lib.sh` TARGET=pebble, KIND=mangosim: `mangosim sweep -target pebble` (`targets/pebble`, the
registry target; before refactor step 6-a the `cmd/pebblesim` judge host) runs each seed through `scenario.Run` and
judges it with `check.Check` (verdict table: `targets/pebble/SPEC.md`). The row's args are the target's
defaults plus `-eio 0.00005` and the supervisor-restart flags
`-restart-on-exit -restart-max 3` (`TestHostConfigEqualsDriverPath`; no default error rate, so the pre-flight's faults-0
stage, which drops `-eio`, runs without one; the restart flags stay in it, where nothing self-exits):
`-servers 1 -faults 4 -mix kill=3,power=3,slowdisk=1,clock=1 -eio 0.00005 -torn -tornprofile ordered -fsyncerr linux -fs ext4 -restart-on-exit -restart-max 3`.
`-eio 0.00005`, a quarter of bbolt's and badger's: pebble fsyncs every write, and at 0.0002 3 of 8 exploratory
seeds fail-stopped (2 unread, inconclusive). The supervisor restarts a failed start, as systemd `Restart=on-failure`
would, so the store is read back and judged instead of leaving an unread fail-stop; a run whose fail-stop is still
never read back (restarts spent, or the read itself fails) stays a WCLASS (inconclusive) seed. Seed 47 is a fail-stop
that was read back and is clean
(`targets/pebble` `TestRunTargetArmFailStops`, `TestVerdictRecorded`).
The fault arms by hand: `bash targets/pebble/arms.sh J ARM:A:B ...` (its usage line still names the old path; it cds to its own directory).

## Pre-flight and C5 baseline (TestArm, 50 seeds per pre-flight arm; see the PR for the commit)

Re-measured 2026-12-08 on the page-grain model for the ext4, xfs, canary, torn-ordered and lost-fsync rows; the other rows and the min ops column are from the first run. Every clean arm stayed `bad=0`. The same five rows gave the same counts on origin/main `f4459a1e` (2026-12-14), after the trace freeze.

| Arm | Seeds | Clean | Bad | Inconclusive | min ops |
|---|---|---|---|---|---|
| faults 0 | 50 | 50 | 0 | 0 | 1996 |
| ext4 (target) | 50 | 48 | 0 | 2 (unread fail-stop, EIO) | 1081 |
| xfs | 50 | 47 | 0 | 3 | 1074 |
| canary `-bug nosync` | 50 | 0 | **50** (ack-without-effect 50, kv linearizability 35) | 0 | 1354 |
| C5 kill -9 only (posix) | 20 | 20 | 0 | 0 | 1617 |
| C5 power loss, torn ordered (posix) | 100 | 100 | 0 | 0 | 1360 |
| C5 lost fsync 0.05, torn ordered | 50 | 34 | 16 (C5: 35) | 0 | 161 |
| C5 EIO 0.002, fsyncerr linux | 100 | see PR | | | |
| C5 ENOSPC 0.002 | 100 | 40 | 3 (restart failure 1, 2 other) | 57 | 307 |

The lost-fsync arm's bad seeds are the expected damage (`restart failure` on an open that finds a corrupt
MANIFEST/OPTIONS, `ack-without-effect`). EIO and ENOSPC end in pebble's fail-stop, as C5 found.

## Findings

Triage notes are not part of this release.

## Tests and mutation evidence

`go test ./...` in this module. `check/check_test.go` has one pass and one fail trace per rule; planted
mutants of `check.go` and `check/linexcuse.go` (each guard of the fail-stop excuse and its late WAL leg, each
hard limit of the read-before-sync excuse, incarnation tracking, the unread rule, batch-atomicity,
vacuity, restart failure, harness-incomplete, the kit verdict) each fail a fast test (see the PR).
`check/real_test.go` checks the recorded traces for their classes and plants mutants in the clean one.

## Limitations

- An unread fail-stop is inconclusive, not judged: the server is restarted only by a later kill fault.
- One server, one DB, no checkpoints, ingestion or `Link` (copy semantics here).
- The guest's Sync is per batch; group commit across clients happens inside pebble and is not separately checked.
