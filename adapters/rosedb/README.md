# rosedb adapter

Sweep target for `rosedblabs/rosedb` (bitcask-style WAL plus an in-memory btree
index, rebuilt on Open by scanning the WAL).

Pin: `ebb22b66d74d` (v2.4.0-9, includes the #344 sync-condition fix), as the
pseudo-version `v2.4.1-0.20261106074722-ebb22b66d74d` in `go.mod`, with
`rosedblabs/wal` v1.3.8. The file lock (`gofrs/flock`) is stubbed through
`replace ... => ./flockstub`, as in nutsdb.

## Promises (what the harness asserts, no more)

Source: <https://github.com/rosedblabs/rosedb> (README, "Features" and
"Design Overview").

| # | Promise, verbatim | Rule that checks it | Test |
|---|---|---|---|
| P1 | "RoseDB supports batch operations which are atomic, consistent, and durable. The new writes in batch are cached in memory before committing. If the batch is committed successfully, all the writes in the batch will be persisted to disk. If the batch fails, all the writes in the batch will be discarded." | kit ack-has-effect: a batch acked after a committed (`Sync`) batch is in the journal after the dump reopen; the journal entry of a put is `[k, w/id, x/id]`, so a half-applied batch shows as a missing note | `TestNosyncCanary` (planted: `Sync` off), `TestFaultFreeClean`, `TestDeletesAreAcked` |
| P2 | "Crash recovery is easy and fast with RoseDB because RoseDB files are append only and write once. The only items that may be lost are partially written records at the tail of the last file that was opened for writes. Recovery operations need to review the record and verify CRC data to ensure that the data is consistent." | store rule `STORE kind=rosedb`: `Open` after a restart with no disk error injected on the node must not end in FATAL | `TestInvalidCRCAfterPower`, `TestInvalidCRCNeedsTornModel`, `stop_test.go` |

The harness asserts nothing about unsynced writes, nothing about isolation
between batches, and nothing about reads inside an open batch. A put that
returns an error or times out is UNKNOWN (checklist item 1), never retried
under the same op id.

## Workload

1 server (rosedb behind HTTP on simnet port 8080: `/put`, `/del`, `/get`,
`/dump`), 3 client goroutines on the client node, keys k0 and k1. A put is the batch `[k, w/id, x/id]`;
a delete is the batch `[x/target, d/op]`. The client runs from 2 s to 16 s. At
19 s the server closes and reopens the store (the dump) and the client emits an
`effect` per journal entry that survived; the kit durability check matches the
acks against them.

The client holds every `ack` until the dump has an outcome. It emits the
harness ack `dump-undecided` first and closes it with the dump's effects, so a
run cut before the dump (`-stop`) is a violation, never an unobserved `ok`
(`stop_test.go`). If the dump itself fails (`Open` fails after a restart) the
client prints `CLIENT dump FAILED` and emits the harness ack `dump-failed`,
which no effect can match: an acked write is not judged lost for a store that
cannot be read, and the store rule names the failed `Open`.

The one exception is a start whose `Open` fails on an injected disk error: an
`EIO` in the error's chain (`errors.Is(err, syscall.EIO)`, guest
`restartFailedID`). The server then acks the harness ack `restart-failed-open`
before its FATAL and exit 1, as the bbolt guest does (adapters/bbolt/README.md,
"restart failed under injected EIO"). The kit reads that ack, when the trace
backs it (an injected disk error, the FATAL and the exit at one instant), as one
inconclusive warning, and it covers the client's `dump-failed` while the acking
incarnation is the server's last. A fail-stop on an injected I/O error is not a
lost write. Everything else stays a violation: an `invalid crc` `Open` (no
errno in its chain), a later incarnation that fails for another reason, and a
dump that ran and lost an acked put (`judge_restart_test.go`,
`restart_failed_test.go`, `guest/restart_failed_test.go`).

`-bug nosync` turns `Sync` off (canary). Over seeds 1-50 it is bad on 33, of
which 29 lose an acked write by the durability rule; the other 4 (seeds 19,
24, 35, 39) are bad with no lost acked write. A torn crash tears only a file
whose write is in flight, and with `Sync` off a write is not followed by an
fsync that waits on the device, so a power cut mostly drops the unsynced tail
whole. `TestNosyncCanary` counts both rates separately on seeds 1-8. `-seg` sets the WAL segment size
(default 65536, so the workload rotates segments).

## Judge

No check package of its own: the target runs as `KIND=mangosim` and is judged by
the generic judge (`out.Report`: kit rules, the store rule with `STORE
kind=rosedb`, guest-fatal rules, vacuity). The tests read that same verdict, so
there is no second judge to drift (harness-checklist item 12 is not triggered).
The adapter adds no excuse of its own (item 10): it uses the kit's
`restart-failed-` rule (checker/kit.go `ackHasEffect`, checker/restartfail.go
`restartBacked`), which the guest triggers only on an injected EIO at `Open`
(Workload, above).

## Disk model

`-fs ext4 -torn -tornprofile ordered` (the sweep target in
`scripts/sweep_lib.sh`); ext4 is the default for disk targets (item 8). At a power loss the ext4 `ordered` profile
tears only a file whose write is in flight (its writeback is due, an fsync of it
waits on the device, or an fsync's ordered commit pulled it in; `disk.FS.inFlight`)
and keeps the durable data of every other file. A torn file keeps an in-order
prefix of its unsynced data in whole pages and may have its size ahead of the
kept data, with zero-reading bytes in between (grounding.md, row D3).

## Findings

Triage notes are not part of this release.
