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
