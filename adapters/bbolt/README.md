# bbolt adapter

A mangosim target for [bbolt](https://github.com/etcd-io/bbolt) v1.5.0 (`go.etcd.io/bbolt`), the embedded
B+tree key/value store. One server node runs bbolt on its simulated disk; one client node drives it over
simnet. This is Tier 2: a K2 kit run (`checker.CheckKit`) plus the checks below. Everything it reports is
**untriaged**; nothing here is a claim that bbolt is wrong.

## Layout

| Path | What |
|---|---|
| `guest/` | the wasip1 program: HTTP on simnet :8080 (`POST /put`, `GET /get`, `GET /dump`), bbolt in `/data/my.db` |
| `check/` | the trace checker (`check.Check`), with synthetic tests and real-trace mutation tests |
| `testdata/` | two recorded, filtered, gzipped traces the mutation tests use (regenerate: `BBOLT_RECORD=1 go test -run TestRecordTestdata .`) |
| `build.sh` | builds the guest through `mangosim build` (see Build) |
| `main_test.go`, `faults_test.go`, `record_test.go` | scenario tests through `scenario.Run` |

## Build

bbolt memory-maps its file and takes `flock`. The mangosim compat overlay maps both onto the host mapping
registry, but only `mangosim build` applies it: a plain `GOOS=wasip1 go build` fails. Always build with
`./build.sh [out.wasm]`. `sweep_lib.sh` `sweep_build` does this for any adapter that has a `build.sh`.

## What is checked

`mangosim sweep` judges with the generic `checker.Check` (kit plus the guest fatal rules), not with this
package's `check.Check`. `check.Check` is the triage namer used by the tests and by replay: it names
`consistency-check` and `harness-incomplete`. A sweep BAD line for a `tx.Check` failure reads
`ack-without-effect "check-failed-<ns>"`, and `harness-incomplete` is never named in a sweep.

- **Durability** (kit ack-has-effect): every acknowledged put is in the journal bucket after the server
  closes and reopens the DB at the end (`/dump`). The guest holds the kit acks back until the dump decides.
- **At-most-once** and **kv linearizability** (porcupine) over the client's puts and gets, including two
  final reads after the reopen.
- **consistency-check**: `tx.Check()` after every open; a failure prints `CHECK FAIL` and the checker names
  the class and the first line.
- **vacuous run**: no `CLIENT DONE`, or no acked put, is a violation, never a pass.
- **harness-incomplete**: the dump never ran, or the client's acked count differs from the trace's, or the
  dump released fewer acks than puts were acked.
- **restart failure** / **client crash**: a node exits with anything but 0 or 137 (the host kill).
- **restart failed under injected EIO** (inconclusive, a warning): the guest acks `restart-failed-<sync|write|open>`
  (harness scope) before it exits 1 on a disk error at start. The kit and `check.Check` then report the missing
  dump as inconclusive and not as `ack-without-effect "dump-failed"` or `restart failure`. The ack covers the
  incarnation that emitted it (its own exit 1; the missing dump only while it is the node's last incarnation). A
  later incarnation that fails for another reason, such as `invalid database`, is judged on its own: a violation.

Why `POST` and one attempt per op id: a replayed `GET` or a retried put under one op id produced false
linearizability violations (a connection reset after the server applied the put). With one attempt, a
failed put is recorded as `kv.info` (unknown outcome). Kill-only faults are 0/41 bad after that fix.

## Canary and checker sensitivity

`-bug droplast` (recovery deletes the newest journal entry on every open) is the fault-free guest-level
regression: `TestDropLastCaught` requires `ack-without-effect` on seeds 1-3 and a clean unbugged control.

**Sensitivity limit (review 617, scratch mutant `ackfirst`: the put handler replies `ok`, then runs
`db.Update` in a goroutine).** Fault-free it was caught on 0 of 6 seeds. With `-faults 4 -mix kill=3,power=3,...`
it was caught on 2 of 6, and both catches were the last put racing the dump close, not a power loss: a power
loss almost never lands inside the commit window. This checker is therefore weak on "ack before commit" on its
own. Ack before fsync is covered by the NoSync canary below. Treat a clean sweep as "no durability loss
visible at fsync granularity", not as proof the ack follows the commit.

`-bug nometasync` sets `db.NoSync = true`. `TestNoSyncCanary` (power loss, `-ext4`) must catch it on seeds
1-8 while the unbugged build is clean on the same seed. With NoSync the file can also be left torn, so the
allowed classes are ack-without-effect, restart failure and harness-incomplete.

## Sweep row

The sweep registers `-fs ext4` (unmodified bbolt on the real-FS crash profile from the
disk `-fs` flag, no `-syncdir`) and the supervisor-restart flags `-restart-on-exit -restart-max 3` (a start
that fails on an injected disk error is retried, as systemd `Restart=on-failure` would, so the store is read
back and judged: a lost write the read-back finds is a violation. Unlike pebble's own check, the kit judge
keeps the `restart-failed` warning on a clean read-back too, so such a seed stays inconclusive unless it
violates; inert in the pre-flight's faults-0 stage, where nothing self-exits). The pre-flight is run
under `-fs ext4` and `-fs xfs` (`ARGS` override). `-syncdir` (a diagnostic flag: the guest fsyncs `/data`
and `/` after every open at process start) is the strict-posix diagnostic arm.

## Findings

Triage notes are not part of this release.

## Tests and mutation evidence

`go test ./...` in this module. `check/real_test.go` plants one mutant per checker failure path in the
recorded clean trace (effect removed, no `CLIENT DONE`, zero ops, dump missing, malformed line, exit status
on server and client, `CHECK FAIL`), each preceded by a control proving the unmutated trace is clean and
live, plus benign mutants (shifted times, noise lines, trailing spaces) that must stay clean.
The recorded traces are filtered to the lines the checker reads.

## Limitations

- An injected EIO in `bolt.Open` or in `syncDirs` at process start exits the server with 1 and no retry (a real
  disk error persists per sector, so a retry would hit it again). The guest first acks `restart-failed-<op>`
  and the run is reported as inconclusive (warning); the sweep row's supervisor restart (`-restart-on-exit
  -restart-max 3`, as systemd `Restart=on-failure`) brings the server back, so the store is read back and
  judged, and a run whose restarts are all spent stays unread (the warning is right either way: the kit
  keeps it on a clean read-back too). The ack covers its own incarnation only: that incarnation's
  exit 1, and the missing dump only while it is the node's last incarnation. A later incarnation that serves
  and dumps is judged on its own. Seeds 288 and 4287 of the 2026-11-05 sweep hit this; `TestStartupEIO*` force it
  with `-faultpick n0:1080=eio` (and the ops after it), `n0:1081`, `n0:4352` and `n0:4353` instead of the seed's
  draws (which #372 moved; #566's phase draw for a late writeback timer shifted the disk's random stream and the seed's
  EIO draws with it, which moved seed 4287's restart from op 4054 to 4178; the 4096-byte DB pages then moved
  893/894 to 1080/1081 and 4178/4179 to 4352/4353), fail on a precondition if the pick did not fire, and run the same picks `=ok` as the
  control. A dump that ran and lost an acked put, a later incarnation's exit, any other exit status and a client
  exit stay violations.

- msync syncs the whole mapped file (the host mapping registry has no page-range sync), so a run cannot
  separate "this page was synced" from "the file was synced".
- The wasm page is 64 KiB; the mmap overlay grows in that unit.
- The DB page size is bbolt's default, os.Getpagesize(). The stdoverlay syscall set (in `mangosim build`'s default)
  makes that Linux's 4096 (`TestDBPageSize4096`). Runs before that change (every sweep and finding up to
  2026-11-13) used wasm's 64 KiB pages, so their page offsets, I/O sizes and seeds do not carry over.
- One server node and one DB; bbolt has a single writer by design.
- nutsdb's guest uses GET puts; that is an observation about that adapter, not used here.
