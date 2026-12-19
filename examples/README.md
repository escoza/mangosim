# Example gallery

Seven small services, each with one planted bug that mangosim finds from a named
seed, and the fixed version beside it. Each is under 210 lines of non-test
code (the longest, httpretry, is 204 with its guest `main.go`) and is meant to be copied. In (a)-(d) the service is ordinary Go code
with one seam (`Listen`/`Dial`, satisfied by `simnet` in the guest);
the test builds a guest, runs a seeded sweep with faults, and reads
`VIOLATION` lines or the invariant kit's verdicts. (f) is a storage example
with no network seam: its test sweeps torn-disk and power-loss faults and reads
`VIOLATION` lines. (e) and (g) differ. (g) runs
under `mangosim exec`. (e) is in-process: no network seam and no faults. Its test
runs `mangosim -wasm` with two nodes, node 0 the concurrent workload and node 1 a
sequential oracle, sweeps with `-yield 10` and takes the bug's own signature as
the find: both nodes print `FINAL`, the oracle ends in `loads=3 a=1 b=1 c=1`
and prints no `VIOLATION`, and node 0 ends with `loads>3` and prints
`VIOLATION`. Two nodes that merely disagree (one printed no `FINAL`) do not
count.

| | Example | Class | Planted bug | Seed | Found by | Fixed build |
|---|---|---|---|---|---|---|
| (a) | [httpretry](httpretry) | HTTP service | the handler releases the idempotency lock before the charge; a retry charges again | 4 | 34 of 100 seeds, 2.1 s | clean on 200 seeds |
| (b) | [grpcpool](grpcpool) | gRPC pool | calls use `context.Background()` plus `WaitForReady`, so a call to a dead server never returns | 1 | 33 of 40 seeds, 2.0 s | clean (`WithTimeout` per call, and no `WaitForReady`) |
| (c) | [lockclient](lockclient) | coordination | the server accepts `/work` without checking the lease; a write whose SYN or data segment the net drops (TCP retransmits after its 200 ms RTO) or a partition holds in flight lands after the 150 ms lease lapsed or passed to another client — with no partition at all the retransmit alone is late (the off arm of [matrix](matrix/testdata/matrix.md)'s N-partition row) | 5 | 12 of 40 seeds, 1.1 s | clean on 200 seeds (fencing token, checked on the server) |
| (d) | [controller](controller) | k8s-style controller | reconcile trusts a lagging watch cache and creates a fourth pod | 2 | 35 of 40 seeds, 1.8 s | clean (expectations) |
| (e) | [cachemutex](cachemutex) | in-process concurrency | `GetOrLoad` unlocks between the miss and the load; two callers both load and the later store wins | 1 (`-yield 10`) | 109 of 200 seeds with `-yield 10`, 0 of 200 without, 1 s | clean on 200 seeds (lock held across the load) |
| (f) | [wal](wal) | storage | recovery trusts the length prefix; a torn write loses acknowledged records | 1 | 33 of 40 seeds, 5.4 s | clean (checksum scan) |
| (g) | [flaky](flaky) | flaky test | a timer races a 0-49 ms backend against a 48.5 ms deadline | 91 | 3 of 200 seeds under `mangosim exec` | `TestFetchFixed` passes |

Times are the sweep wall clock on one build box (loaded, 4 jobs), so they vary from run to run. The
"found by" column counts violating seeds in the range the test sweeps, as measured in one recorded run (the counts depend on timing and can differ on another run); the
named seed reproduces the bug by itself, and each test also checks that the
fixed build passes on that seed.

## Run one

```
go test ./examples/wal                                  # fixed passes, planted bug is caught
MANGOSIM_DEMO_BUG=1 mangosim test ./examples/wal -seeds 1:40  # the bug as a failing test, with replay lines
```

The general form is the same command with `<name>` for `wal`, and works for
every sweep example, (a) httpretry, (c) lockclient, (d) controller and (f) wal
(each `*_test.go` has the `MANGOSIM_DEMO_BUG` test):

```
go test ./examples/<name>                                  # fixed passes, planted bug is caught
MANGOSIM_DEMO_BUG=1 mangosim test ./examples/<name> -seeds 1:40  # the bug as a failing test, with replay lines
```

Measured on httpretry (the build box): `go test ./examples/httpretry` exits 0,
and `MANGOSIM_DEMO_BUG=1 mangosim test ./examples/httpretry -seeds 1:50` exits 1
with 22 violating seeds (`httpretry-buggy 50 seeds 1:50  22 violating  0
inconclusive  0 errored`), each reported with a `replay:` line (the terminal lists the first few and then `... and N more`), while the fixed
scenario in the same run is clean (`httpretry-fixed 50 seeds 1:50  0
violating`). Every example in the table above has a planted bug; none is
bug-free. (b) grpcpool is a nested module: `go test ./examples` covers it
through `TestGRPCPoolExample`, and the two `refind/` modules through
`TestRefindExamples`. (e) cachemutex and (g) flaky run under other
paths (see their READMEs). Three packages are docs companions with no planted
bug: [clientview](clientview) measures the client-view table in
[docs/concepts.md](../docs/concepts.md), [boundary](boundary) is the
worked example for the `stable-fail` caveat in
[docs/troubleshooting.md](../docs/troubleshooting.md) (a test comparing times at an exact boundary
passes natively and fails on every seed under `go test -exec 'mangosim exec'`,
which is why it is not inside flaky, the `mangosim exec` fixture whose every
test must keep its historic verdict), and [usname](usname) is the same for a
store that names files by the microsecond: with the disk-call latencies off
(`MANGOSIM_WRITE_LAT=0 MANGOSIM_OP_LAT=0`) two files created in a row get one
name under `mangosim exec` and O_EXCL refuses the second. The exec defaults
(2us of write and metadata-call latency, [docs/exec.md](../docs/exec.md))
separate every name — the shape they were chosen for; usname's README quotes
the measured table.

(b) is a nested module because it needs `google.golang.org/grpc`;
`TestGRPCPoolExample` in this directory runs its tests so `go test ./...`
covers it. It needs the grpc modules in the module cache or a reachable
`GOPROXY`, and adds about 25 s.

The two crash-recovery examples under [refind/](refind/) are nested modules
too (each needs a third-party store): `TestRefindExamples` there runs their
native tests the same way. Natively there is no power loss, so they pass; the
failing runs are the ones under `go test -exec 'mangosim exec'` that
[diskqueue50/README.md](refind/diskqueue50/README.md) and
[nutsdb707/README.md](refind/nutsdb707/README.md) give. nutsdb707 also has
`demo.sh`: one command that runs its bug build (which fails with the lost
write) and its fixed build, in temporary copies, with no tracked file edited.

(g) is the one that uses `mangosim exec` rather than a sweep; see
[flaky/README.md](flaky/README.md).

(e) is the one that needs the `yield` overlay: its bug is a check-then-act race
with no blocking call inside the window, so it is found only by
`mangosim -wasm ... -yield N` on a guest built with `-std ...,yield`. It uses that
CLI path rather than `mangosim test`; see [cachemutex/README.md](cachemutex/README.md).

## Detection matrix

One row per mangosim feature, with three arms over a fixed seed range: the buggy
build with the feature on finds the bug, the same build with the feature off
does not, and the fixed twin does not. A gap row names a feature no example
covers yet. Spec: [matrix/SPEC.md](matrix/SPEC.md); the nightly job runs the
full ranges (`MANGOSIM_MATRIX=1 go test ./examples/matrix`).

<!-- matrix:begin (generated by examples/matrix; go test ./examples/matrix -update) -->

| Row | Feature | Example | Path | Seeds | On finds at least | Status |
|---|---|---|---|---|---|---|
| D-torn | Disk.Torn | [wal](wal) | sweep | 1-40 | 16 (seed 1 alone) | on, off, fixed |
| S-yield | -yield 10 with the yield overlay | [cachemutex](cachemutex) | mangosim CLI | 1-200 | 54 (seed 1 alone) | on, off, fixed |
| D-tornprofile | Disk.TornProfile | - | - | - | - | gap: M2: rerun D-torn per D7 profile |
| D-eio | Disk.EIOProb | - | - | - | - | gap: M1 readerr |
| D-enospc | Disk.ENOSPCProb | - | - | - | - | gap: M1 enospcq |
| D-lostfsync | Disk.LostFsyncProb | - | - | - | - | gap: M1 enospcq: no application fix exists, decision pending |
| D-fsyncerr | Disk.FsyncErr | - | - | - | - | gap: M1 fsyncretry |
| D-ext4 | Disk.FileSyncCommitsJournal | - | - | - | - | gap: M1 dirsync |
| D-fs | Disk.FS (ext4/xfs periodic commit, grounding D1 D2 P2) | - | - | - | - | gap: M1 dirsync: needs an example whose bug shows only past the measured commit delay |
| D-crash-kill | FKill without power loss | - | - | - | - | gap: M1 bufack |
| D-crash-power | FPowerLoss kind | - | - | - | - | gap: M1 bufack: examples/wal exercises Kill{PowerLoss} only together with Torn, so the kind has no arm of its own |
| D-powerall | FPowerLossAll | - | - | - | - | gap: M2 replack |
| D-diskfull | FDiskFull | - | - | - | - | gap: M1 enospcq |
| D-fsro | FFSReadonly | - | - | - | - | gap: M1 ackcache |
| D-fsshutdown | FFSShutdown | - | - | - | - | gap: M1 readerr |
| D-badrange | FBadRange | - | - | - | - | gap: M1 readerr |
| D-slowdisk | FSlowDisk | - | - | - | - | gap: M2 leaselapse |
| D-slowio | FSlowIO | - | - | - | - | gap: M2 leaselapse |
| D-crossfile | FCrossFile | - | - | - | - | gap: M1 bufack: needs an example whose bug shows only when a later file's op survives an earlier file's lost append |
| N-partition | held partitions (Scenario.Partitions, Net.RandPartitions) | - | - | - | - | gap: M2 failover. examples/lockclient was measured as a row and refused: its off arm (Net.RandPartitions = 0) still violated on 11 of 40 seeds (5 7 10 14 19 23 25 26 31 37 39), because the lease race needs no partition; it grounds nothing |
| N-partition-plan | explicit and planned partitions | - | - | - | - | gap: M2: N-partition covers the seeded RandPartitions draw only |
| N-oneway | FOneWay | - | - | - | - | gap: M2 failover |
| N-isolate-leader | FIsolate | - | - | - | - | gap: M2 failover: no example plants a bug a leader cut-off finds |
| N-partdrop | Net.PartitionDrops | - | - | - | - | gap: M2 fireforget |
| N-partdrop-giveup | Net.PartDropGiveUp (TCP_USER_TIMEOUT budget) | - | - | - | - | gap: M2 fireforget: needs an example whose bug shows only once a sender gives up inside a cut shorter than tcp_retries2 |
| N-drop | Net.DropProb | - | - | - | - | gap: M2: measure examples/httpretry with DropProb only |
| N-netclose | Net.Close | - | - | - | - | gap: M2 earlyclose, gated on E |
| N-synreturn | Net.SYNReturn (-synreturn) | - | - | - | - | gap: M2 failover: needs an example whose bug shows only when a connect waits out a one-way cut |
| N-netpower | Net.PowerLoss and Net.KeepAlive | - | - | - | - | gap: M2 readhang |
| T-clockstep | FClockStep | - | - | - | - | gap: M2 leaselapse |
| P-pause | FPause | - | - | - | - | gap: M2 leaselapse |
| S-sched | Config.Sched (-sched) | - | - | - | - | gap: M3: wmrepro with a fixed twin |
| S-liveness | Config.Liveness (-liveness) | - | - | - | - | gap: M3 electstall |
| S-supervisor | Config.Supervisor (-restart-on-exit) | - | - | - | - | gap: M3: a fail-stop example whose bug shows only after the restart reads the store back |
| S-swarm | -swarm | - | - | - | - | gap: M3: swarm draw on enospcq |
| S-shrink | mangosim shrink | - | - | - | - | gap: M3: shrink on examples/wal |
| S-exec | go test -exec "mangosim exec" | - | - | - | - | gap: M3 execdisk: the exec path arrives with its first row |
| S-exec-faults | MANGOSIM_FAULTS profiles | - | - | - | - | gap: M3 execdisk |
| S-exec-probe | MANGOSIM_FAULTS=probe | - | - | - | - | gap: needs an example of a server that hangs on a connection that sends nothing (a close/handshake hang), not execdisk |

<!-- matrix:end -->
