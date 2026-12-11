# nutsdb adapter (E campaign, target 1)

Harness for [nutsdb](https://github.com/nutsdb/nutsdb) at `f1e1fe7adff8` (v1.2.0, master of 2026-12-06), unpatched.
Nothing here is an upstream claim.

## Shape

- `guest/main.go`: one wasip1 binary, two roles. n0 opens nutsdb at `/data` with `SyncEnable: true` and serves
  `/put` and `/get` on simnet port 8080. n1 (never faulted) runs 3 closed-loop clients on 2 keys; op ids are
  `c<i>-<k>`, an error or a 1.5 s timeout retries the same id. Clients run 2 s to 16 s. Every put also writes a
  journal entry (bucket `j`) in the same transaction. At 19 s n0 closes and reopens the DB and emits
  `effect id=` for each journal entry, then n1 reads both keys.
- `check/check.go`: `check.Check(trace, Config{Servers: 1})`. The kit (K2: at-most-once, ack-has-effect,
  kv linearizability) judges the trace; `Check` adds vacuity ("vacuous run: ...": no `CLIENT DONE` or nothing
  acked) and exit checks ("restart failure": a server exit other than 0 or 137; "client crash"). A startup `Open` failure on an injected EIO is attempted up to 4 tries (3 retries, 500 ms apart) by `s.open()`; the `/dump` reopen calls `s.openOnce()` once per request so the client's 250 ms retry loop within its 900 ms `dumpWindow` handles transient EIOs without holding `s.mu.Lock()` across 500 ms sleeps, and checks `ctx.Err()` before emitting effects. Every `openOnce()` error (including `ensureBuckets()`, `-bug failreopen`, and close-after-buckets-EIO) carries the `open <dir>: ` prefix so `checker.storeUnreadable` catches non-EIO open failures. If startup retries exhaust on EIO (or fail close after buckets EIO), the guest emits `restart-failed-open` and `Check` excuses that incarnation's sole `exit 1` (and the missing dump while no non-cutoff later incarnation exists) as inconclusive only when that incarnation never printed `| SERVER up `, had no other non-0/137 exit, and the trace backs it with a host EIO line (`disk: EIO ...` or Linux `disk: fsync ino=N EIO (pending errseq)`) within 300 ms before `exit 1` (covering post-EIO `Truncate` rollback under `-oplat` / `slow-io`, at or after `spawn` and strictly after any prior `| RETRY `), `| FATAL ... I/O error` (or `input/output error`) at the exit instant, and `exit 1` on that node and incarnation. A failed `Open` with no injected EIO stays a violation (`-bug failreopen` plants one once the journal is non-empty, alongside `-bug nosync`). `scripts/sweep_lib.sh`
  runs `nutsdb` with `-restart-on-exit -restart-max 3` so a failed start is restarted by the host and the
  store is read back and judged. Sweep verdicts (`mangosim sweep`, `Outcome.Bad()`) come from the kit; the
  vacuity and exit checks are in `check.Check` and in the scenario tests.
- `flockstub/`: see below.
- Seam: the disk only (sim-disk faults). No network seam is used beyond the client link, which is not faulted.

## Promises (what each check holds nutsdb to)

| Promise | Source | Check |
|---|---|---|
| `SyncEnable: true` means persistent | `options.go`: "if SyncEnable is true, slower but persistent." | acked put survives power loss: ack-has-effect |
| `SyncEnable: false` may lose data | `options.go`: "if SyncEnable is false, high write performance but potential data loss likely." | canaries: `-bug nosync` is caught as ack-without-effect (`TestNosyncCanary`) and as kv linearizability (`TestNosyncCanaryKVLinearizability`) |
| a committed tx is visible to later reads | transaction API | kv linearizability on gets and puts, incl. the two final reads |
| a reopen recovers committed data | recovery code | journal entries after the reopen, `restart failure` on exit status |

## flock stub

nutsdb takes a `gofrs/flock` lock on the DB directory. gofrs/flock v0.13.0 has no wasip1 build, so the
module replaces it with `flockstub` (an in-process lock). One simulated node is one process, and the lock does
not affect durability, so the stub changes no persistence behaviour. nutsdb itself is not patched.

## Arms

All commands need `-servers 1` (one nutsdb node plus the client node).

    ./build.sh
    mangosim sweep -shard <image> -wasm nutsdb.wasm -servers 1 -seeds 1:50 -j 4 -faults 0 -out out-pf
    # Arm S (strict, posix disk model)
    mangosim sweep ... -seeds 1:200 -faults 4 -mix kill=3,power=3,slowdisk=1,clock=1 -eio 0.0002 -torn -tornprofile ordered
    # Arm L (liveness control): clock=0
    # Arm E (ext4 model): arm S plus -ext4;  Arm K (kill-only): -mix kill=3,slowdisk=1,clock=1 -eio 0.0002

`scripts/sweep12h.sh` has a `TARGET=nutsdb` entry (one slot, 4000-seed chunks) for long runs.

## Measured (spot VM, 200 seeds each, `-j 4`, 2026-11-04; arms S and E re-measured on the round-3 guest `ca56abea5483`, same counts and classes)

| Arm | bad | note |
|---|---|---|
| fault-free (`-faults 0`, 50 seeds) | 0/50 | workload runs: seeds 1 and 50 ack 1248 and 1270 puts, journal complete after reopen |
| K, kill-only | 0/200 | recovery after process kill is clean |
| S, posix, power loss | 121/200 | not classified here |
| L, as S with `clock=0` | 121/200 | same count; the clock step is not what makes it bad |
| E, S plus `-ext4` | 13/200 | 3 ack-without-effect, 10 kv linearizability; not classified here |

The plan's bar "under 10% bad at the chosen mix" is met only by arm E and arm K. Arm S is 60% bad, so it is a
strict-model arm, not a sweep default.

Re-measured on `f1e1fe7adff8` (2026-12-07, guest `ca2cc1131333`, dispatch job `nutsrepin-scan-1207`): the same
arms over seeds 1:200 at `-j 4`, the strict model spelled `-fs posix -fsyncerr posix` because `-fs` now defaults to
ext4+linux, and D the sweep target's default args on that default.

| Arm | bad | classes |
|---|---|---|
| fault-free (`-faults 0`, 50 seeds) | 0/50 | none |
| K, kill-only | 0/200 | none |
| S, posix, power loss | 2/200 | 2 ack-without-effect (seeds 107, 149) |
| E, S plus `-ext4` | 2/200 | 2 ack-without-effect (seeds 107, 149) |
| D, the target's default args (ext4+linux) | 3/200 | 3 ack-without-effect (seeds 74, 104, 126) |

Seeds 107 and 149 were the two bad seeds of both S and E (reopen failed on an injected EIO, so the dump never ran
and the kit's one `ack-without-effect` was the harness `dump-failed` ack). With the startup-EIO retry and
`-restart-on-exit -restart-max 3`, both seeds now recover (`TestStartupEIORecovers`); `TestDumpNeverRunsIsOneNamedViolation`
covers a failed reopen with no injected disk error before it. The three seeds of D (74, 104, 126) are not read. Not classified here.

Liveness window: not measured.

Trace evidence (recorded with the round-1 guest, before the held acks and the start-of-run `dump-undecided` marker): `testdata/seed17-noclock-events.txt` holds the events of a faulted clean run (two kills, three
`SERVER up`, `CLIENT dump journal=896`, `CLIENT DONE puts 896 acked 896`).

## Findings

Triage notes are not part of this release.
