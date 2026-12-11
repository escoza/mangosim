# trace: the trace line reader and the host kinds table

Status: first spec (Code of Code D1, written with the kinds table, refactor
step 11 PR-1). `checker/SPEC.md` invariant 22 is the fail-closed rule this
package keeps; the trace text itself is specified in `host/SPEC-trace.md`
and changes only with a baseline bump (R15).

## Purpose

Package trace parses the lines of a mangosim trace file by the exact shapes
`host/sim.go` tracef prints, and holds the closed table of those shapes
(`Kinds`). It is the one strict line reader the trace consumers route
through (checker, shard, and the readers still to move onto it). It writes
nothing and draws nothing.

## Interface

- `Parse`, `ParseTime`, `ParseWho`: the line grammar and its two field
  readers. `Parse` returns a `Line` with a `Kind` (`Untimed`, `Host`,
  `Guest`, `Refused`), the line's `Prefix` (`T`, `Who`, and for a guest
  line `Node` and `Inc`) and its `Msg`; every shape it cannot pin is
  `Refused`, never silently accepted (checker/SPEC.md invariant 22).
- `HostWords`, `HostPrefixes`: the closed set of the host's trace first
  words, and the literal part of each first word that holds a verb.
  `hostWords` derives both from `Kinds` in the package-level initializer;
  no `init()`.
- `HostKind`, `Kinds`: the table. `HostKind` is one row — `Name` (the Fmt
  constant's identifier without "Fmt", unique, in no trace byte), `Format`
  (the tracef format exactly as the host prints it), `Doc` (one plain
  sentence: when the host writes it) and `Guest` (true only for the guest
  writer's row, `FmtGuestOut = "| %s"`, whose lines are no host first
  word). `Kinds` is one row per distinct host tracef format, one `Fmt*`
  string constant per row, and is closed: a host format that is no row's
  `Format`, or a row no host site writes, is a test error.
- The `Fmt*` constants: a host call site names its row's constant instead
  of a literal, so `go vet`'s printf check stays on every site and a
  changed format is a change of the constant every reader of the table
  sees with the site. The five disk rows are pinned to `disk`'s own
  `Trace*` constants (disk/trace.go keeps its names and its literals for
  its readers and its `TestDiskTraceFormats`; `TestDiskRowsPinDisk` pins
  the rows to them).
- The exit and cross-file readers (`Exit`, `Exits`, `ExitOf`, `IsExitLine`,
  `WhoLine`, `WhoLines`, `ChildGuestLine`; `CrossFile`, `ParseCrossFile`,
  `CrossFileArmed`, `CrossFileApplied`, `CrossFileRefused`, and the
  `Cross*` reason and b-data words with their closed sets
  `CrossFileReasons`, `CrossFileBData`) read lines `Parse` accepted.
- The kill spellings (the closed sets `KillDeferred` and `KillAfter` of
  the four `FmtKill{Deferred,After}{Fsync,DiskOp}` rows, `IsKillDeferred`,
  `IsKillAfter`): the deferred-kill lines host/sim.go prints, for every
  reader that matches through them. Each spelling has one name, its `Fmt*`
  constant.

## Invariants

- `Kinds` equals the host source both ways: every host tracef site's
  resolved format is exactly one row's `Format`, and every row's `Format`
  is written by at least one site (`TestKindsMatchSource`, over the sites
  golden of `TestTracefSitesGolden`).
- `HostWords` and `HostPrefixes` are derived from `Kinds` and equal the
  hand literal main held (`TestHostWordsDerived`), so a new host first
  word is a visible diff (checker/SPEC.md invariant 22).
- Every host tracef format is a `Kinds` row and a row is covered by the
  re-run golden traces or listed in `testdata/kinds-uncovered.txt`
  (`TestTraceKindsCovered`; the ratchet only shrinks).
- No literal tracef format in `host/`: every host site's format is a
  `Kinds` (or disk) constant (`TestNoLiteral`).
- No draw indexes `Kinds`: the row order is no trace contract, and rows
  may be re-ordered freely (A3's append-only rule does not apply).

## Determinism and trace obligations

The package writes nothing and draws nothing; `Kinds` is read-only after
package initialisation. The trace bytes depend on the formats only
through the values the `Fmt*` constants hold, which the sites golden and
the hashcheck baselines pin; a changed format is a baseline bump (R15).

## Non-goals

- Writing traces, or any knowledge of the guest binary.
- Attributing a trace line to the site that wrote it: that is the sites
  golden's job (layer 1), not the reader's.

## Covers

- `Parse`, `ParseTime`, `ParseWho`, `Line`, `Prefix`, `Kind`, `Untimed`,
  `Host`, `Guest`, `Refused`, `HostWords`, `HostPrefixes`
- `HostKind`, `Kinds`, and the `Fmt*` constants: `FmtAcceptConn`,
  `FmtBADRangeCleared`, `FmtBADRangeNoFile`, `FmtBADRangeUntil`,
  `FmtBranchSeed`, `FmtClockStep`, `FmtCloseListener`, `FmtCloseUDP`,
  `FmtConnAbortedPowerOff`, `FmtConnAbortedRSTAt`, `FmtConnAbortedRSTLost`,
  `FmtConnAnsweredByRST`, `FmtConnCloseFIN`, `FmtConnCloseRST`,
  `FmtConnDataAfterClose`, `FmtConnDeliver`,
  `FmtConnDROP`, `FmtConnDROPHeldByPartitions`, `FmtConnDROPRetxGivenUp`,
  `FmtConnDROPRetxGone`, `FmtConnDROPRetxPartition`, `FmtConnFIN`,
  `FmtConnHalfOpen`, `FmtConnHalfOpenDiscard`, `FmtConnLOSTReset`,
  `FmtConnLostToPartition`, `FmtConnProbeClose`,
  `FmtConnProbeDiscard`, `FmtConnProbeOpen`, `FmtConnRefusedAtArrival`,
  `FmtConnRESETFault`, `FmtConnResendBackoff`, `FmtConnResendBehindChain`,
  `FmtConnResendRTO`, `FmtConnRSTTo`, `FmtConnSYNACKLostPartition`,
  `FmtConnSYNArrived`,
  `FmtConnSYNLostPartition`,
  `FmtConnSYNPoweredOffLost`, `FmtConnSYNRetxStopped`, `FmtConnTimeout`,
  `FmtCrossFile`, `FmtDialConn`, `FmtDialRefused`, `FmtDialUnreachable`,
  `FmtDialUnreachableEndsGuest`, `FmtDiskCrash`, `FmtDiskEIO`,
  `FmtDiskENOSPC`, `FmtDiskEROFS`, `FmtDiskFsyncLost`,
  `FmtDiskFsyncPendingEIO`, `FmtDiskFullCleared`, `FmtDiskFullUntil`,
  `FmtDropRetransmit`, `FmtExecEAGAIN`, `FmtExecENOEXEC`,
  `FmtExecNotFound`, `FmtExit`, `FmtFaultsArmed`, `FmtFaultsDisarmed`,
  `FmtFSReadOnlyCleared`, `FmtFSReadOnlyUntil`, `FmtFSShutdownCleared`,
  `FmtFSShutdownUntil`, `FmtGuestError`, `FmtGuestOut`,
  `FmtHeldBehindInFlight`, `FmtHeldByPartition`, `FmtHeldInFlight`,
  `FmtIsolateLeader`, `FmtIsolateLeaderNone`, `FmtKill`,
  `FmtKillAfterDiskOp`, `FmtKillAfterFsync`, `FmtKillDeferredDiskOp`,
  `FmtKillDeferredFsync`, `FmtKillPowerLoss`, `FmtKillPowerLossDown`,
  `FmtKillSignal`, `FmtLinkEXDEV`, `FmtListen`,
  `FmtLivenessCancelRestart`, `FmtLivenessClear`, `FmtLivenessCore`,
  `FmtLivenessDropPartition`, `FmtLivenessEnd`, `FmtLivenessEndSlowDisk`,
  `FmtLivenessEndSlowIO`, `FmtLivenessHealHold`,
  `FmtLivenessHealPartition`, `FmtLivenessHoldPartition`,
  `FmtLivenessHoldPause`, `FmtLivenessHoldSlowDisk`,
  `FmtLivenessHoldSlowIO`, `FmtLivenessPending`, `FmtLivenessRestart`,
  `FmtLivenessUnpause`, `FmtPause`, `FmtPctcpDemote`, `FmtPipe`,
  `FmtPlanClockStep`, `FmtPlanCrossFile`, `FmtPlanGeneric`,
  `FmtPlanIsolateLeader`, `FmtPlanKill`, `FmtPlanOneWayPartition`,
  `FmtPlanPartition`, `FmtPlanPause`, `FmtPlanPowerLoss`,
  `FmtPlanPowerLossAll`, `FmtPlanSlowDisk`, `FmtPlanSlowIO`,
  `FmtQuiescent`, `FmtRun`, `FmtSlowDisk`, `FmtSlowIO`, `FmtSpawn`,
  `FmtSpawnBy`, `FmtSpinyield`, `FmtStop`, `FmtSupervisorRestart`,
  `FmtUDPBind`, `FmtUDPDROPNoSocket`, `FmtUDPDROPPartition`,
  `FmtUDPDROPQueueFull`, `FmtUDPDROPSend`, `FmtUDPDUP`, `FmtUDPDeliver`,
  `FmtUDPLost`, `FmtUDPReorder`, `FmtUDPSend`, `FmtUDPUnreachable`,
  `FmtUnsupportedENOSYS`, `FmtUnsupportedEndsGuest`,
  `FmtUnsupportedExecEnds`, `FmtXsysGetrlimit`, `FmtXsysGetrlimitEINVAL`,
  `FmtXsysIoctl`, `FmtXsysSetrlimit`, `FmtXsysSetrlimitEINVAL`,
  `FmtXsysUname`
- `Exit`, `Exits`, `ExitOf`, `IsExitLine`, `WhoLine`, `WhoLines`,
  `ChildGuestLine`
- `CrossFile`, `ParseCrossFile`, `CrossFileArmed`, `CrossFileApplied`,
  `CrossFileRefused`, `CrossFileWord`, `CrossFileReasons`,
  `CrossFileBData`, `CrossNotTorn`, `CrossANothing`, `CrossBNothing`,
  `CrossBUnlink`, `CrossSame`, `CrossCarry`, `CrossBKept`, `CrossBNone`,
  `CrossBNotInFlight`, `CrossBBadRange`
- `KillDeferred`, `KillAfter`, `IsKillDeferred`, `IsKillAfter`
- `FormatPath`, `CutPath`
