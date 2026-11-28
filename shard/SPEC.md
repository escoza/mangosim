# shard: the sweep runner (`shard/`)

Status: pilot spec (Code of Code section D, an experiment). Read this before
changing `shard/`; update it in the same PR as any behaviour change.

## Purpose

`shard` runs a seed range of one target (a system under test), writes one
summary line per seed plus the artifacts of every failing seed, and stamps every
record with the build identity (image digest, guest sha, host build, Go). The
results go through a `Backend`, so the same code writes to a local directory or
to object storage. `Collect` is the reverse: it accepts a set of finished shards
only if they are complete and consistent. The package is the data model of
`mangosim sweep` (`cmd/mangosim/sweep.go`) and of `sim.Run`'s `Sweep` (`sim/sim.go`).

## Interface

- `Target` (`runner.go:63`, `Name`, `Options`, `Run`, `Artifacts`): one seed of
  one system. `Run` must be safe to call from several goroutines.
- `Spec{Target, Identity, A, B, Jobs}`, `Spec.RunID` (`runner.go:134`),
  `Spec.ShardID`, `Spec.Prefix` (`runner.go:150`).
- `Run(ctx, Spec, Backend) (*Meta, error)` (`runner.go:190`).
- Records: `Record`, `Meta` (`shard.json`), `Outcome`, `Identity`;
  `ReadSummary` (`runner.go:322`), `Hashes`, `SeedRecords` (`runner.go:111`).
- Per-target hash files (format: `host/SPEC-trace.md`): `Record.Classes`
  (the seed's distinct violation classes, sorted; the `classes` key of
  `summary.jsonl`, `omitempty`); `HashRow` and `HashRows` (`hashrow.go`), the
  one writer of the four-column rows, used by `Verdicts` and by every judge
  host's `-hashes`; `RowVerdict` (a host's verdict names in the file's
  vocabulary); `Verdicts` (records as rows; the verdict precedence is Run's
  meta switch).
- `Backend` (`backend.go:23`: `Put`, `Get`, `List`, `DeletePrefix`, `String`),
  `DirBackend`, `ObjectBackend` over an `ObjectClient`, `Open(dest, client)`
  (`backend.go:220`), `MemClient` (tests), `ErrNotFound`, `ErrNoObjectClient`,
  `ErrShardExists`.
- `Collect`, `CollectWithForks` (`collect.go:29`, `:45`), `Range`.
- Seed ranges (`seeds.go`): `SeedRange` (`First`, `Last`; both inclusive),
  `ParseSeeds` (bare `N` = `1:N`, or `a:b`), `ParseSeedRange` (`a:b` only),
  `SeedRange.Count` (inclusive seed count; an inverted range is 0, a range
  wider than an int saturates). The parsers check
  syntax only — decimal digits, one colon, uint64 range — and return `0` and
  inverted ranges as parsed; every caller keeps its own zero, order and count
  checks and its own error text. All 12 flag sites parse through
  `ParseSeeds`/`ParseSeedRange` (no `fmt.Sscanf("%d:%d")` site remains); the
  laxer set Sscanf used to accept — spaces around the numbers, trailing text
  after the second number — is now refused (TL decision: those inputs are
  typos, not silent runs).
- Seed iteration (`foreach.go`): `ForEachSeed(jobs, r, fn)` runs `fn` once per
  seed of `r` on `min(jobs, r.Count())` goroutines (jobs below 1 is one
  worker), handing seeds out in increasing order from one atomic counter with
  the wrap guard of `Run`; when any `fn` call returns `false` it sets a shared
  stop flag, and no worker takes another seed (each checks the flag before
  every hand-out) — seeds already taken by other workers may finish. It
  returns once every worker has. It takes no
  context: a caller that must stop on cancellation or record results keeps
  its own loop (`Run`). Every judge host's sweep and `raftsim -sweep` iterate
  through it; `Run`, `mangosim exec`'s (test, seed) channel and the guide's plan
  loop keep their own.
- Search coverage (Q2): `Outcome.Cover` (a `coverage.Set`, nil if the target
  does not report it), `Record.Coverage` and `Meta.Coverage` (`*coverage.Counts`,
  `omitempty`; `runner.go:104`, `:188`).
- Fault coverage: `Analyze(trace)`, `FillFaults` (sets an `Outcome`'s `Faults`,
  `WorkFrom`, `WorkTo`, `HasWork` from `Analyze`; every target that builds its
  own Outcome calls it, and sim's `runTarget.Run` too), `FaultKinds`,
  `Coverage`, `WorkWindow`, `Meta.FaultCoverage`, the `Fault*` kind constants
  (`FaultDiskFull`, `FaultBadRange`, `FaultFSRO` and `FaultFSShut` for the
  host's persistent disk-state windows), `DestructiveMin` (`faults.go`).

Layout under a backend: `<target>/<image with : to - and / to _>/<a>-<b>-<run
id>/` holding `summary.jsonl`, `shard.json` and `fail/<seed>/<artifact>`
(`Spec.Prefix`, `runner.go:150`; keys in `Run`, `runner.go:245`).

## Invariants

1. **The run ID is a function of everything that determines the results.** It
   hashes image digest, guest sha, the target's `Options` JSON and the seed
   range, and is 16 hex chars (`runner.go:134`). Two configurations never share
   a key. Test: `TestDifferentConfigsNeverShareAKey`.
2. **`shard.json` is written last, so its presence means the shard completed.**
   `Run` writes the failing seeds' artifacts as they are found, then
   `summary.jsonl`, then `shard.json` (`runner.go:300-307`). `Collect` treats
   `summary.jsonl` without `shard.json` as an incomplete shard
   (`collect.go:93`).
3. **A finished shard is never overwritten or merged into; an unfinished one
   is cleared first.** `Run` returns `ErrShardExists` if `shard.json` exists
   at the key, otherwise `DeletePrefix`es the key before running
   (`runner.go:199-206`). A re-run of a preempted shard is therefore
   idempotent.
4. **A bad spec is refused before anything is written**: `B < A`, or an
   identity without image digest or guest sha (`runner.go:191-196`). Test:
   `TestRunRejectsBadSpec`.
5. **The summary is sorted by seed and byte-stable**, whatever `Jobs` is
   (`runner.go:269`). Seeds are handed out from one atomic counter, with a
   wrap guard (`runner.go:221-224`). Tests: `TestSummaryIsByteStable`,
   `TestShardsEqualSingleRun` (sharded hashes equal a single process).
6. **Four outcomes per seed, never conflated.** A run error gives a record with
   `Error` and goes to `Meta.Errors`; no violation and no reason is `OK`; a
   seed with inconclusive reasons and no violation goes to
   `Meta.Inconclusive` (never counted clean, artifacts kept); anything else
   not OK is `Meta.Bad` (`runner.go:377-386`). A seed a wall-time bound
   stopped is an errored seed like any other (never ok, no trace hash), and
   is also listed in `Meta.WallLimit` (`wall_limit_seeds` in `shard.json`):
   `WallStopped` matches the record's error as a prefix against
   `WallStopPrefixes` ("wall limit:", "timeout:"), an allowlist, so another
   error class is never counted as a stop. The shard is complete, so a
   resume does not re-run the seed. A seed whose guest the `-mem` cap
   refused memory (`host.Result.MemCapHit`) carries one `MemCapReasons`
   reason per capped incarnation, `"memory cap: nX.Y"` (`MemCapPrefix`), in
   the record's `Inconclusive`: inconclusive with no violation, bad with one
   (the cap kill itself is never a violation: the targets drop its exit,
   e.g. `sim`'s built-in crash check), never clean. The runner adds the
   reasons, not the target: a target builds its `Outcome` with `FromRun`,
   which fills a private host-bound list from `MemCapHit`, and `seal`
   (called on the `Outcome` right after `Target.Run` returns, before the
   verdict is read) appends each reason that `Outcome.Inconclusive` does not
   hold yet, after the target's own, so whatever the target set there
   cannot hide it. An `Outcome` written as a literal gets no reasons from
   `seal`: a target that builds one must not, and
   `TestTargetsBuildOutcomeThroughFromRun` fails on a target package that
   does. `FromRun` also keeps `Outcome.Trace` for a capped seed, so its
   artifacts are kept as for any inconclusive seed. The seed is also listed in
   `Meta.MemCap` (`mem_cap_seeds` in `shard.json`, ascending, absent when
   none): `MemCapped` matches a reason by the prefix. Tests:
   `TestInconclusiveSeeds`, `TestBoundsCountedAsErrors`,
   `TestBoundsAbsentWhenNone`, `TestBoundsResumeNotRerun`, `TestWallStopped`,
   `TestMemCapReasons`, `TestMemCapSeeds`, `TestSealBoundaries` (the runner
   adds the reasons once, after the target's own, and never to a literal
   `Outcome`), `TestTargetOutcomeMemCap` (one per target package: a capped
   seed of the target is never ok), `TestTargetsBuildOutcomeThroughFromRun`.
7. **A run that errors does not fail the shard**: `Run` returns nil and the
   caller decides from `Meta` (`runner.go:183-189`). A backend `Put` error, or
   a cancelled context, does fail it (`runner.go:263-268`), and then no
   `shard.json` exists.
8. **Backends are atomic and key-checked.** `DirBackend.Put` writes a temp
   file, syncs, renames and syncs the directory, so a reader never sees half a
   file (`backend.go:55-89`); `List` skips the `.put-` temps. Every key is
   rejected unless relative and clean (`checkKey`, `backend.go:41`).
   `ObjectBackend` applies the same check. Test: `TestBackendContract` (both
   backends).
9. **`Collect` accepts a set only if it is complete and consistent, and reports
   every problem at once.** Each shard has both files; its summary covers
   exactly its declared range, in order, with no errored seed, no empty trace
   hash, and records matching the shard's identity; all shards share target,
   image digest, guest sha and options (compared as compact JSON); the ranges
   tile one interval with no gap or overlap, equal to `want` if given
   (`collect.go:93-185`). Test: `TestCollectRefusesBadSets`.
10. **Forks are not seeds.** A record with `Fork` set is skipped by
    `CollectWithForks` and `SeedRecords` and counted apart, so it never pads a
    seed count, hash list or coverage figure (`runner.go:111`,
    `collect.go:45`).
11. **Fault kinds are read off the trace, and count only inside the workload
    window**: from the first line a guest printed to the last
    (`faults.go:80-180`). A kind that fired only outside it is listed as
    `outside:<kind>` and does not count; with no guest line there is no window,
    every hit counts, and `no-window` is added. `partition` is derived from
    held or dropped, `destructive` from message loss, kill or power loss. The
    host's persistent disk-state windows — disk-full, bad-range, fs-readonly,
    fs-shutdown — count at the window's open line only; the `cleared` close
    lines and the BAD RANGE no-such-file refusal never count
    (`faults.go:138-154`). `FillFaults` (`faults.go:187`) is the one setter of
    the fault fields: every target that builds its own Outcome calls it on the
    trace, so `Outcome.Faults` is nil only before the target sets it, never
    because the target does not report. Tests:
    `TestFaultKindsCountOnlyTheWorkloadWindow`,
    `TestFaultKindsCountPendingErrseqEIO`, `TestRunCountsFaultSeeds`,
    `TestFaultKindsCountDiskStateWindows` (the host's exact window-open,
    `cleared` and refusal lines), `TestFaultKindsCountCorpusDiskState` (a real
    recorded trace), and the targets' `TestRunFaultsReported` (each registry
    target's Outcome carries the kinds).
12. **A clean sweep that did not exercise destructive faults is flagged.**
    `Meta.FaultCoverage` returns a warning when no violation was found but
    fewer than `DestructiveMin` (0.5) of the seeds with a verdict lost a
    message or crashed a node in the window, or the window is unknown
    (`faults.go:257-320`). Its line and its outside list print every kind from
    `faultKindNames` (`faults.go:233`), the one table both loops range over,
    so a kind `Analyze` counts cannot be missing from the summary — the
    positive control a negative sweep result relies on. Tests:
    `TestFaultCoverageWarnsOnVacuousCleanSweep`,
    `TestFaultCoveragePrintsEveryKindRow` (every row of the table, in the line
    and in the outside list).
13. **Swarm choices are recorded, not interpreted**: `Outcome.Swarm` is copied
    to `Record.Swarm`, and `Meta.Swarm` is true if any record has one
    (`runner.go:234`, `:279`). Test: `TestSwarmChoiceInRecordsAndMeta`.
14. **The cloud client is not linked.** `Open` of a `gs://` URL without an
    `ObjectClient` returns `ErrNoObjectClient`. Test:
    `TestOpenObjectStubWithoutClient`.
15. **Search coverage is counted from the results, never from the run.** A
    target that sets `Outcome.Cover` gets `Record.Coverage`, the counts of that
    seed's keys, and `Meta.Coverage`, the counts of the union over the shard's
    seeds, which is not the sum of the records' (a key two seeds reach counts
    once). A target that does not report leaves both absent, so its
    `summary.jsonl` and `shard.json` bytes do not change. A seed that errors
    adds nothing to the union (`runner.go:243-250`, `:272-277`, `:294-297`).
    Test: `TestCoverageInRecordsAndMeta`.
16. **A sweep that is mostly errors says so first.** `ErroredWarning(errored,
    wallLimit, runs)` is a `WARNING:` line when more than `ErroredWarnMin`
    (1%) of the seeds errored, or when no seed ran; `wallLimit` of the
    errored seeds were stopped by a wall-time bound (`len(Meta.WallLimit)`),
    and the line names them, from one seed up. `mangosim sweep` and
    `raftsim -sweep` print it before their summary line. A target turns a
    run that exercised nothing into an error (`mangosim sweep`:
    `checker.Report.Vacuous`), so it is counted in `Meta.Errors`, never
    `OK`. Tests: `TestErroredWarning`, `TestErroredWarningOneWallSeed`;
    end to end, `cmd/mangosim` `TestSweepVacuousIsErrored`.

## Determinism and trace obligations

- `shard` draws from no simulator stream and writes no trace. What it writes
  derives from the target's results: for the same seeds, identity and options,
  `summary.jsonl` is byte-identical (Invariant 5).
- The only non-deterministic field is `Meta.WallSecs`, the wall time of the
  shard (`runner.go:303`); it is in `shard.json` only, never in
  `summary.jsonl`, and nothing hashes it.
- Changing a `Record` or `Meta` JSON field changes `summary.jsonl` bytes and
  so any golden that stores sweep output (`cmd/mangosim` golden tests); a new
  field needs `omitempty` and an update there in the same PR.
- Adding a field that changes results to the target's `Options` changes the run
  ID, which is the intent.

## Non-goals

- No cloud backend: the GCS client is W2 (`backend.go:37`).
- No retry, scheduling or distribution of shards; the caller (`mangosim sweep`,
  an orchestrator) does that.
- No merging of results across run IDs: results from different identities are
  never compared (`runner.go:20-21`).
- Fault coverage is trace-text based; it knows only the kinds listed in
  `faults.go`.

## Covers

- `Backend`, `DirBackend`, `ObjectBackend`, `ObjectClient`, `MemClient`,
  `Open`, `ErrNotFound`, `ErrNoObjectClient`, `ErrShardExists`
- `Identity`, `Outcome`, `Target`, `Record`, `Spec`, `Meta`, `Run`,
  `SeedRecords`, `Hashes`, `Verdicts`, `ReadSummary`
- `HashRow`, `HashRows`, `RowVerdict`
- `Range`, `Collect`, `CollectWithForks`
- `SeedRange`, `ParseSeeds`, `ParseSeedRange`, `SeedRange.Count`, `ForEachSeed`
- `WallStopPrefixes`, `WallStopped`, `ErroredWarning`, `ErroredWarnMin`,
  `Meta.WallLimit`
- `MemCapPrefix`, `MemCapReasons`, `MemCapped`, `Meta.MemCap`, `FromRun`
- `Coverage`, `WorkWindow`, `Analyze`, `FillFaults`, `FaultKinds`,
  `Meta.FaultCoverage`, `DestructiveMin`, `FaultPartition`, `FaultHeld`,
  `FaultDropped`, `FaultMsgLost`, `FaultKill`, `FaultPowerLoss`,
  `FaultDiskErr`, `FaultPause`, `FaultClock`, `FaultSlowDisk`, `FaultDiskFull`,
  `FaultBadRange`, `FaultFSRO`, `FaultFSShut`, `FaultDestructive`,
  `FaultOutsidePrefix`, `FaultNoWindow`
