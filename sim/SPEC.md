# sim: the Go API (`sim/`)

Status: pilot spec (Code of Code section D, an experiment). Read this before
changing `sim/`; update it in the same PR as any behaviour change. The
package comment (`sim.go:1-62`) is the user-facing reference (a worked
example, the `MANGOSIM_*` table and the output layout); this file states what must
stay true.

## Purpose

`sim` lets a Go test run a **scenario** (a stock Go `main` package compiled to
wasip1, one instance per node) under the deterministic host over a range of
seeds, check every run, and report failures with a ready-to-run replay command.
It is the library behind `mangosim test`; it builds the guest, adapts the scenario
to a `shard.Target`, and lets `shard.Run` do the sweep.

`sim` also holds the raft run-option table (refactor step 4,
the plan document): `RaftOptions`, one `Table` row per
field, and the writers generated from it (`Register`, `Args`, `RunID`,
`HostConfig`). They are the only writers of the run options: raftsim,
cmd/mangosim, the driver and the adapters parse, print, identify and run with
them (`raftguest/scenario.Config` is `HostConfig`). This part is not the
user-facing test API.

## Interface

- `Run(t TB, s Scenario)` (`sim.go:728`): the test entry point. It reads the
  environment (`EnvOptions`, `sim.go:279`), sweeps, logs one summary line and
  calls `t.Errorf` once per scenario on any violation, inconclusive or errored
  seed.
- `Sweep(s, o Options) (*Report, error)` (`sim.go:636`): the same sweep with no
  test; `Report`, `Failure`, `SeedError`.
- `Scenario` (`sim.go:87`: `Name`, `Guest`, `Nodes`, `Servers`, `Args`, `Stop`,
  `Timeout`, `Faults`, `Partitions`, `Kills`, `Tune`, `Check`, `Kit`,
  `AllowUDP`), `TB` (`sim.go:79`), `Options`.
- Checks: `Check func(*Result) []string`, `Result` (`Seed`, the embedded
  `*host.Result`, `Final`, `Diverged`), `Line`, `Result.Lines`, `Converge`,
  `AtMostOnce`.
- `Build(guest)` (`sim.go:389`), `CacheDir()` (`sim.go:359`).
- `ReplayStatus` and its constants `ReplayClean`, `ReplayViolates`,
  `ReplayDiffers`, `ReplayRefused`, `ReplayInconclusive`; `ExitCode`, `String`
  (`sim.go:858-890`).
- Environment (`sim.go:24-29`, plus `MANGOSIM_ALLOW_UDP`, `MANGOSIM_BUILD_VERBOSE`,
  `MANGOSIM_REPLAY_STATUS`): `MANGOSIM_SEEDS`, `MANGOSIM_J`, `MANGOSIM_OUT`, `MANGOSIM_CACHE`,
  `MANGOSIM_REPLAY`, `MANGOSIM_FASTPATH`; the re-runs `MANGOSIM_PLAN`
  (experimental for `sim.Run`, with `MANGOSIM_PLAN_STATUS`) and
  `MANGOSIM_SHRINK` (internal: the request file `mangosim shrink -sim`
  writes), all three re-runs in the table `reruns` (`shrink.go`); the disk
  capture `MANGOSIM_KEEP_DISK` and `MANGOSIM_KEEP_DISK_MAX_MB` (experimental,
  `internal/diskkeep`), which only the `MANGOSIM_REPLAY` row takes (its
  `kept` column).
- Internal: `runTarget` (the `shard.Target` of `Run`/`Sweep`, `runtarget.go`; renamed from `target` by refactor step 5 so `sim.Target` is unambiguous) and `flat`
  (`flat.go:15`, a `shard.Backend` that drops the first three key elements).
- Targets (refactor step 5, `target.go`): `Target` (one simulated system:
  name, summary, guest build, default wasm, `Flags` and `Seed`), `SeedSpec`
  (what the per-seed runner needs that the flags do not hold), `Bounds` /
  `Bounds.Apply` (the harness-side wall bounds; not run identity),
  `BoundsFlags` and `DefaultSeedTimeout` (mangosim sweep's flags and default).
  The registry table itself is `targets.All` (`targets/targets.go`); `sim`
  defines the type, `targets` the entries.
- The run-option table (refactor step 4): `RaftOptions` (`options.go:19`,
  with `SwarmSpace` and `Model`), `Defaults()` (`options.go:170`), `Option`
  (`table.go:19`, one row: flag, doc, field, Args rule, run-id key, host
  setter, probe; its unexported `scope`, `table.go:38`, is metadata only),
  `Table` (`table.go:49`); the writers `Register` (`writers.go:26`), `Args`
  (`writers.go:38`), `RunID` (`writers.go:54`), `HostConfig`
  (`writers.go:79`). The probe sets the goldens run on (`probeSet`) are test
  code (`probeset_test.go`).

## Invariants

1. **One seed is one deterministic run.** `Scenario.config(seed)` builds the
   `host.Config` (`sim.go:545`); everything the seed does not choose is fixed
   by the scenario (default `Stop` 10 s, `Nodes` at least 1). `Faults: true`
   means 2 random partitions with `PartitionDrops`, 2 random kills when there
   are 2 or more fault targets (`Servers`, 0 = all nodes) and none otherwise,
   spread over the first three quarters of `Stop`; explicit `Partitions` and
   `Kills` win over the defaults, and the kill default is final before `Tune`
   runs (a count `Tune` writes, any value, wins verbatim; a negative count —
   `Kills` here, `RandKills` at host — is refused, never read as 0). Test:
   `TestFaultsDefaultMix`, `TestFaultsKillCounts`, `TestFaultsTuneSeesDefaultKills`.
2. **A seed's verdict is the built-in checks, then the invariant kit, then the
   scenario's checks, in that order** (`verdict`, `sim.go:577`). Built-in: any
   guest exit code other than 0 or 137 (a kill), and every `VIOLATION ` line
   (`sim.go:255`). The kit's warnings make the seed inconclusive, not
   violating. An incarnation the `-mem` cap refused memory
   (`host.Config.MemPages`, `host.Result.MemCapHit`) died of a host bound:
   `builtin` skips its exit (every other incarnation's crash still counts),
   and `runOne` adds its `shard.MemCapReasons` reason ("memory cap: n0.3"),
   so the seed is inconclusive, or bad if another check fires, and never
   clean; `shard.json` lists it under `mem_cap_seeds`. Tests:
   `TestVerdictRunsKit`, `TestVerdictInconclusive`,
   `TestRunInconclusiveSeeds`, `TestLinesAndChecks`, `TestBuiltinMemCap`,
   `TestRunMemCapInconclusive` (a capped guest alone is inconclusive; with
   another node's own crash the seed stays bad).
3. **The four outcomes of a sweep are reported apart**: violating seeds
   (`Report.Failures`), inconclusive seeds (`Inconclusive`), errored seeds
   (`Errors`, with `Sweep` returning an error and the report) and clean ones.
   They come from `Meta.Bad`, `Meta.Inconclusive` and `Meta.Errors` of the
   shard (`sim.go:681-715`). `Run` never passes with any of the first three
   present (`sim.go:761`).
4. **A run that does not finish is an errored seed, not a hang.** `runOne`
   stops the run with a context at `Timeout` (default 60 s wall time,
   `sim.go:544`); a backstop of `Timeout` + 30 s abandons a run whose stop
   failed (`sim.go:1032-1070`); a panic in a run becomes an error. The error
   says nothing about the invariants. Tests: `TestTimeoutIsAnErroredSeed`,
   `TestSpinningSeedsFinish`.
5. **The output directory belongs to the scenario and is cleared first.**
   `sweep` removes `<Out>/<name>` and the `flat` backend lays results out as
   `summary.jsonl`, `shard.json` and `fail/<seed>/{trace.txt, faults.json,
   report.txt}` without the shard runner's `<target>/<image>/<shard-id>/`
   prefix (`sim.go:662-672`, `flat.go:11-14`). Test: `TestFlatBackendLayout`.
   `Out` gets a `.gitignore` of the single line `*` when it has none, and one
   that is there is kept (`internal/gitignore.Write`), only while `Out` is the
   module's own `mangosim-out` (`defaultOut`, what a sweep uses when
   `MANGOSIM_OUT` names none; compared as absolute, cleaned paths). An `Out`
   the user named (`MANGOSIM_OUT`, `mangosim test -out`, `Options.Out`) is
   left alone, not even made: `mangosim test -out .` from a module root must
   not hide the module from git. The scenario's own directory gets none, since
   the backend lists every file under it. Tests: `TestSweepGitignore`,
   `TestSweepWritesGitignore`.
   The scenario name must match `nameRE` (`sim.go:492`); an empty `Guest` or a
   bad name is refused before anything is built. Tests: `TestScenarioValidation`,
   `TestDefaultNameFromTest`.
6. **The shard options are part of the run ID.** `target.Options` is the
   canonical JSON of name, nodes, stop, partitions, kills, drops, node 0's args
   and the number of checks (`sim.go:1009`); the identity is `Image: "local"`
   with the guest sha, host and Go of the trace header (`sim.go:666`).
7. **Compile once.** `Build` is cached per working dir, package and
   `MANGOSIM_FASTPATH`; `precompile` compiles before the workers start; the wazero
   cache is `MANGOSIM_CACHE` (a directory, `off`, or the user cache dir). Test:
   `TestCompileCache`.
8. **Replay is byte-exact or refused.** `MANGOSIM_REPLAY=<trace>` replays one
   trace of this scenario (target `sim:<name>` in its header; another
   scenario's trace is skipped, `sim.go:941`), refuses when the build differs
   in the header's hard fields, and reports one of five `ReplayStatus` values.
   `ExitCode` maps `ReplayInconclusive` to 1 (`sim.go:882`). Nothing is
   written. Test: `TestRunFailsOnBuggyKVWithReplay`.
   With `MANGOSIM_KEEP_DISK=<dir>` the replay also writes the seed's
   surviving files to dir (`replayStatus`): the request is opened after the
   trace is loaded and checked (a skipped scenario or a refused build makes
   no dir) and before the run, the host shows it each power loss and the end
   (`host.TapFor`), and it is closed after the run with whether the run's
   trace is the recorded body byte for byte. `MANIFEST.json` is written only
   then, and only when the tree is whole; a reproduced run whose tree failed
   (the size bound, a write error) is `ReplayRefused`, never clean or
   violating, and a run that differs keeps its own status with no manifest.
   The capture draws nothing and traces nothing, so the replay's status and
   trace are the same with and without it. The setting with a sweep,
   `MANGOSIM_PLAN` or `MANGOSIM_SHRINK` is an error before anything runs or
   is written (`reruns`' `kept` is nil there). `mangosim replay -keep-disk`
   of a `sim:` trace passes both settings to the `go test` child and
   requires this trace's `MANIFEST.json` after an identical replay. Tests:
   `TestSimReplayKeepDisk`, `TestSimKeepDiskRefusals`, and in
   `cmd/mangosim` `TestKeepDiskSimChildWithoutManifest`, `TestKeepDiskSimEnv`
   and the `sim trace` row of `TestKeepDiskEveryReplayKind`.
9. **UDP use is detected and refused unless allowed** (`scanGuest`,
   `sim.go:448-470`; `AllowUDP` or `MANGOSIM_ALLOW_UDP`). Test:
   `TestScanGuestUDPPolicy`.
10. **Fault coverage is passed through**: `Report.FaultLine` and `FaultWarning`
    come from `Meta.FaultCoverage`, and `Run` logs both (`sim.go:755-760`).
    Tests: `TestRunLogsCoverageAndWarning`,
    `TestVacuousSweepWarnsAndDefaultMixFindsTheBug`,
    `TestDelayedClientFaultsAreMatchedToTheWorkload`.
11. **The table's writers are pinned by goldens** (R28), recorded from the
    hand-written writers they replaced while both existed (refactor step 4
    PR b's first commit): over every probe set (`probeSet`), `Args` and
    `RunID` (`testdata/probeset.txt`), the options `Register` parses each
    probe set's Args to from `Defaults()` and from the zero options
    (`testdata/register.txt`), and `HostConfig` in full, guest argv included
    (`testdata/hostconfig.txt`); every refused command line generated from
    `Table` (each numeric flag's negative with and without each row's probe
    as parent, every pair of refusals in both orders) with its error text
    and which refusal wins (`testdata/refusals.txt`, 37 refusals). Every
    field has a row, every row's probe changes a writer's output, every row
    rule is read. Tests: `TestRegisterRefusalsGolden`, `TestRegisterGolden`,
    `TestHostConfigGolden`, `TestProbeSetGolden`, `TestTableFieldsCovered`,
    `TestTableRulesLive`, `TestTableProbesChange`, `TestTableRunPosDense`,
    `TestTableFlagsUnique`, `TestCheckTornSwarmModesAnyPosition`.
12. **A plan run is the plan's seed with the plan's faults, and a shrink
    starts only from the seed's own run.** `runPlan` (`sim.go`) is the one
    setter of `host.Config.Plan` for a `Scenario` run (`RaftOptions.Plan`,
    `table.go`, sets it for raft runs): `config(p.Seed)` with `Plan = p`, so
    a lifted plan (`host.LiftPlan`) makes the host skip the legacy draw and
    no fault applies twice (a plan without `Lifted` still draws them). `MANGOSIM_PLAN` runs one plan
    whose `Target` is `sim:<name>` (any other target, the empty one included,
    is skipped) and writes its outcome to `MANGOSIM_PLAN_STATUS`.
    `MANGOSIM_SHRINK` (`shrinkTrace`, `shrink.go`) refuses unless, in order:
    the trace passes `loadTrace` (the checks a replay makes); the seed's
    replay is byte-identical and violating (otherwise the refusal carries the
    replay's status word); the lifted plan is `Lifted` and its run, through
    the plan's JSON form, is the trace byte for byte; `shrink.Shrink` keeps
    the requested class (default: the seed's first); and the written plan,
    read back from its bytes, runs to the shrink's class and trace hash (a
    plan that does not is removed). The explicit partitions and kills of the
    config (a `Tune`'s) are counted, never shrunk. Nothing is written under
    the output directory, and two of `MANGOSIM_REPLAY`, `MANGOSIM_PLAN` and
    `MANGOSIM_SHRINK` at once are refused (`rerunOf`). Tests:
    `TestShrinkSimKeepsClass`, `TestShrinkSimKeepsTheClassNotAnyFailure`,
    `TestShrinkSimRefusesWhenPlanRunDiffers`,
    `TestShrinkSimChecksTheWrittenPlan`, `TestShrinkSimRefuses`,
    `TestPlanRunSeedAndTarget`, `TestPlanRunHasNoLegacyDraw`, `TestRerunOf`.

## Determinism and trace obligations

- `sim` draws from no stream and adds no trace line. A run's trace is whatever
  `host.Run` produces for `Scenario.config(seed)`; two sweeps of the same
  scenario, guest build and host give identical `summary.jsonl` apart from the
  wall-time fields of `shard.json` and `Report.Wall`.
- Changing a default in `config` (stop time, the `Faults` mix, `Fast: true`)
  changes every scenario's traces, so it needs a note in the PR and the golden
  tests of `sim` and `cmd/mangosim` re-run.
- Wall-clock parts (`Timeout`, the backstop, `Report.Wall`) never reach the
  guest; a timeout produces an errored seed, not a different trace.

## Non-goals

- No scenario DSL beyond `Scenario`; richer fault schedules are `Tune`, which
  edits the `host.Config`.
- No distribution of seeds across machines: that is `mangosim sweep` with
  `--shard` and the `shard` package.
- `Guest` is a directory or package built by `go build` (`Build`); `sim` takes
  no prebuilt wasm.

## Covers

- `TB`, `Scenario`, `Check`, `Result`, `Result.Final`, `Result.Diverged`,
  `Line`, `Result.Lines`, `Converge`, `AtMostOnce`
- `Options`, `EnvOptions`, `CacheDir`, `Build`
- `Failure`, `SeedError`, `Report`, `Sweep`, `Run`
- `ReplayStatus`, `ReplayClean`, `ReplayViolates`, `ReplayInconclusive`,
  `ReplayRefused`, `ReplayDiffers`, `ReplayStatus.ExitCode`,
  `ReplayStatus.String`
- `RaftOptions`, `RaftOptions.SwarmSpace`, `RaftOptions.Model`, `Defaults`,
  `Option`, `Table`, `Register`, `Args`, `RunID`, `HostConfig`
- `Target`, `SeedSpec`, `Bounds`, `Bounds.Apply`, `BoundsFlags`,
  `DefaultSeedTimeout`
