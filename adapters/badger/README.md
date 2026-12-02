# badger adapter (M1)

Target: badger v4.9.6 (`github.com/dgraph-io/badger/v4`), one server node (n0) running
an HTTP front-end over an embedded DB, one client node (n1) doing puts, gets and a final
dump. Built with `mangosim build` (ristretto/v2 mmap compat from PR #348); a plain `go build`
guest gets ENOSYS on mmap. Sweep target name `badger` in `scripts/sweep_lib.sh`.

Guest options: MemTableSize 1 MiB, ValueThreshold 1 KiB, SyncWrites true (`-bug nosync`
turns it off). After every open the guest fsyncs every file in /data.

## wasip1 quirks (harness-visible, not badger bugs)

- badger's `O_DSYNC` is 0 on wasip1, so KEYREGISTRY is never synced by badger. The guest
  fsyncs it itself after each open. Not counted as a badger bug.
- badger skips its directory lock on wasip1.
- DefaultOptions-sized structures fit in wasm memory.

## Checker (`check/`)

Kit checkers (ack-has-effect, kv linearizability) plus harness classes: vacuous run,
harness-incomplete (dump never ran / ack count mismatch), restart failure, client crash.
The `dump-failed` ack is a harness ack: the client could not read the final dump (the
server never came back after the last fault).

Mutation evidence: each of the seven `bad(...)` sites in `check.go` disabled in turn,
`go test ./check` then fails (2, 2, 2, 1, 1, 2, 1 failing tests respectively).

## Start retry, dump window, and what is excused (tool classes A, B, C)

- **Start retry (classes A, B).** The guest stands in for a supervisor restart: an EIO
  from `badger.Open` (class B) or from the guest's own fsync of every file in /data after
  open (class A) is tried again, 4 attempts 500 ms apart, and each retry prints
  `RETRY <what> try N after <err>`. Only an EIO is retried; any other error stays a FATAL
  on the first try (badger's own finding), except an ENOSPC (below). The one in-place
  exception is the `KEYREGISTRY` fsync: its EIO fails the whole open attempt (the
  never-durable registry is removed, the directory fsynced and the db closed, as
  `badger.Open` failing on Linux would leave the directory), and the open retry starts on
  a fresh registry — under `-fsyncerr linux` a retried fsync reports success with the
  pages lost, and a registry left behind kills the next start with
  `FATAL open /data: Encryption key mismatch`. An EIO on another file that its in-place
  retry cannot get past still ends the start (FATAL, `restart-failed-open`), with that
  attempt's db closed first. Known residual: a power loss after badger's rename of the
  registry and before the guest's directory fsync brings back an empty `KEYREGISTRY`
  (`Error while reading IV`), as it did before; closing it needs `O_DSYNC` on wasip1
  (a badger compat entry), which moves every badger op number.
- **Disk-full window (`diskfull=1` in the mix).** A kill or power restart can land inside
  a disk-full window, and `badger.Open` then fails writing the `LOCK` pid file with
  ENOSPC. The guest retries an ENOSPC apart from the EIO budget: 10 tries 500 ms apart
  (4.5 s), past the longest window the host plans. `TestDiskFullWindowMatchesHost` draws
  disk-full faults through `host.GeneratePlan` and fails if the guest's window is below the
  longest one drawn or more than 100 ms above it, so a change to the window in
  `host/plan.go` (any expression) breaks the test until the guest follows
  (`TestRetryBudgetsSeparate` covers the separate EIO budget). The span covers one window;
  two overlapping disk-full windows on one node can still outlast it, and the verdict is
  then inconclusive, never a violation (a follow-up). If it still fails, it is named
  like an EIO (below), and the verdict is inconclusive. Before this, the server exited
  and the client's `dump-failed` was a false `ack-without-effect` (pre-flight seeds 5,
  23, 36; `TestScenarioDiskFullHarnessArtifacts`).
- **Vanished file in the fsync loop.** The stand-in fsync lists /data and opens each
  file; badger's memtable flush deletes a `.mem` file between the two. An ENOENT there
  is skipped (`syncFile`), not a FATAL (pre-flight seeds 42, 44).
- **Restart-failed excuse.** If all 4 attempts fail with an EIO (or all 10 with an ENOSPC), the guest names
  `restart-failed-open`, and two checks believe it only when the trace backs it, with
  the same node and incarnation and every leg at one instant. They are two backings on
  purpose, and the badger one is the stricter:
  - the badger check (`restartBacking` in `check/check.go`): `exit 1`, a host
    `disk: EIO` line and a `| FATAL` line naming `input/output error` (or the same
    pair for ENOSPC: `disk: ENOSPC` and `no space left on device`; an EIO line never
    backs an ENOSPC FATAL or the other way round). The guest retries, and names
    restart-failed, only on those two errnos, so the badger check can ask for them;
  - the sweep verdict (`checker.CheckKit`, `restartBacked` in
    `checker/restartfail.go`, shared by every adapter, so it names no errno): `exit 1`,
    a `| FATAL` or `| FAILSTOP` line and a host disk line that returned an error
    (`disk.IsErrorTrace`: EIO, ENOSPC, EROFS or a pending-EIO fsync, never a LOST
    fsync, which reported success).

  The badger check runs `CheckKit` too, so its verdict needs both. An unbacked ack
  excuses nothing (`TestRestartFailedAckNeedsTraceBacking`, and
  `TestRestartBackingRealTrace` on a real bbolt run, edited). The verdict is then inconclusive (a warning), not a violation. A run
  with 0 acked puts is "vacuous" unless that excuse holds on the node's last incarnation
  and the dump never ran (`startupEIO` in `check.go`).
- **`no-acked-put`.** The client emits this harness ack only when the dump returned and
  no put was acked. With no dump, `dump-failed` already names the run.
- **Dump window (class C).** The dump starts at 16 s and gets 3 s (never past 19.5 s). A
  `db.Close` that meets an EIO on its memtable flush retries every 1 s, so the answer
  comes about 1 s late, past the old 900 ms window.
- **Tests.** `recovery/retry_test.go` (scenario, op numbers pinned to seed 1 and this guest
  build), `check/never_up_test.go` and `check/restart_failed_test.go` (one cell per leg
  of the excuse).

Known limits, not excused and not fixed here:

- An EIO on the `.mem` truncate (n0:16) or the `.vlog` truncate (n0:21) inside
  `badger.Open` leaves a half-created file and gives the seed 851 shape. It stays a violation (`TestScenarioNotExcused`).
- An EIO on the DISCARD open (n0:18) exits 1 with no FATAL line; stays a violation.
- Picking `n0:2562` hangs the dump; undiagnosed.

## Pre-flight (`scripts/sweep_preflight.sh badger`, 50 seeds each, J=4)

Fault argv: `-servers 1 -faults 4 -mix kill=3,power=3,slowdisk=1,clock=1 -eio 0.0002 -torn -tornprofile ordered`

| disk model | (b) -faults 0 | (c) with faults | ops (kit_ops) min / median | verdict |
|---|---|---|---|---|
| `-fs ext4` (badger target default) | 0/50 bad | 1/50 bad (2%) | 1430 / 2329 | PASS |
| `-fs xfs` | 0/50 bad | 1/50 bad (2%) | 1430 / 2329 | PASS |
| posix (context only) | 0/50 bad | 19/50 bad (38%) | 200 / 2055 | WARN: above 20% |

These rows were measured before the harness fix below. The one bad seed under ext4 is seed 4
and the posix rate includes seed 44; both are now clean (see the violations table). The sweep
target runs `-fs ext4` and the supervisor-restart flags `-restart-on-exit -restart-max 3`: a start
that fails on an injected disk error after the guest's own retries is retried by the host, as systemd
`Restart=on-failure` would, so the store is read back and judged (a lost write the read-back finds is a
violation; the kit keeps the `restart-failed` warning on a clean read-back too, so such a seed stays
inconclusive unless it violates). Inert at `-faults 0` (nothing self-exits), so the faults-0 stage (b)
keeps them.

Ops confirmed from one trace (ext4, seed 4): the client acked 1032 puts, 1572 network
deliveries reached each of n0 and n1, 1034 server log lines. (`ops=` in the summary is the
raft-checker field and is 0 for kit guests; the kit count is `kit_ops`.)

## Violations

| class | count | model | status |
|---|---|---|---|
| `dump-failed` ack-without-effect (a server's restart exits 1 with a FATAL that names no errno, and it is not restarted again) | 18 | posix | posix disk model only (context, as in the table above); absent under `-fs ext4`. |
| kv linearizability, 1206 ops (seed 44) | 1 | posix | fixed-harness (see below) |
| kv linearizability, 1570 ops (seed 4) | 1 | ext4 | fixed-harness (see below) |

Seeds 4 and 44 were a guest bug, not a badger bug. Badger applies a put to the memtable
before the WAL sync (db.go ~861; the commit is visible even on error, txn.go:599-603), so a
put that fails with HTTP 500 on an injected fsync EIO is already visible. The guest then
re-sent it under the same op id and value, applying one logged write twice. The guest now
sends each op id once: a failed or timed-out put ends as `kv.info` (unknown outcome) and any
retry is a new op id. `TestPutErrorIsUnknownNotRetried` runs seed 4 (`-fs ext4`), seed 6
(posix, seed 44 at stream layout 1) and seed 4 with `-faultpick n0:1160=ok`; all three are clean and no op id is
invoked twice.

No violation here is claimed to be a badger bug. The fault options were not tuned to hide
the posix rate.

## Pending

- Triage of the `dump-failed` class (posix only).
- Done: golden PASS trace (`check/testdata/pass-seed1-ext4.trace.gz`, with four mutants);
  the A/B is the pre-flight table above plus the seed 4 / 44 test.
- Canary rate: `BADGER_CANARY=1 go test -run CanaryRate50` logs the 50-seed rate. Unit test (`-bug nosync`, `-fs ext4`, `-faults 2 -mix power=1,kill=1`,
  seeds 1..8): unbugged clean on all 8, bugged caught on 4/8 (seeds 3, 4, 6, 7; all
  ack-without-effect, seed 7 also kv linearizability).
