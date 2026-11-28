# driver: the shared sweep driver of the judge hosts (`driver/`)

Status: pilot spec (Code of Code section D, an experiment). Read this before
changing `driver/`; update it in the same PR as any behaviour change.

## Purpose

Every adapter judge host (paxisim and natsim
follow in refactor steps 3-b and 3-c; pebblesim used it until refactor step 6-a
made pebble the registry target `targets/pebble`, nsqsim until step 6-b made
nsq `targets/nsq`, and mlsim until step 6-c made
memberlist `targets/memberlist`) runs a seed range of its guest, judges
each seed with its own checker and prints the same line shapes that
`scripts/sweep_lib.sh` and `scripts/sweep_preflight.sh` parse. `driver` is
that loop once. A target is a `Target[R]` literal in its `main.go`; `R` is the
target's own checker report, which `driver` never reads: the target's
functions do (B1: the reports share no method set, so the boundary is a
function table with a type parameter, not an interface).

## Interface

- Verdict consts: `Clean`, `Violating`, `Known`, `KnownWarn`, `Inconclusive`,
  `Errored` (the strings the drivers have always printed).
- `Target[R]`: `Prog`, `Name`, `DefaultWASM`, `Defaults`, `Timeout`,
  `TimeoutHelp` (each target's own `-timeout` help text), `Cache`, `Check`,
  `RunSeed`, `Verdict`, `Classes`, `WarnClasses`, `Lines`, `Known`,
  `TotalSuffix`, `Extra`, `Ops`. `KnownRule[R]` (the type of `Target.Known`; `Known` is the
  verdict const): `Run`, `Warn`. Field comments in `driver.go` are the
  contract. `Cache` registers the `-cache` flag (the wazero
  compilation cache dir, used by `Main`'s compiler). `RunSeed` replaces the
  default run and check for every seed (paxisim: `paxiadapter.RunCut`, whose
  stop-at-panic re-run and cut no trace-only check can reproduce); with it
  `Check` stays nil.
- `Ops func(*R) int`: the run's workload count (natsim: publish attempts,
  paxisim: client ops). Set, it is every seed's `SeedResult.Ops` and its
  record's `client_ops`, and a count of 0 or less turns a clean or inconclusive
  seed `Errored` (no workload ran; a violating or known seed keeps its verdict).
  Nil: no guard, no count. The empty-workload guard lives here, not in a
  parse of the summary text (TL, 2026-11-22).
- `Extra *Hook[R]`, nil on the drivers the driver fits: the target's own
  command line and run, when its scenario package is another guest's
  (natsim). `Hook[R]` fields, comments in `driver.go` are the contract:
  `Parse` and `Run` are required (`Validate`); `Setup`, `Write` and `Exit`
  are optional and nil keeps the driver's step (the compiler and Warm, the
  non-clean `-out` write, `ExitCode`). A hook `Run` has the same error
  contract as `Run`; a hook `Write` is called for every seed without a run
  error and its error stops the sweep as a `-out` write error does. With
  `TotalSuffix` set the tally keeps every such seed's `SeedResult` until
  TOTAL with `Trace` cleared but `Rep` as the target left it, so a report
  type that carries a seed's run (natsim's traces) drops it in `Write`.
  `Config`
  gains `OptArgs`, the option args the TOTAL line prints (`nil`:
  `sim.Args(O)`), because a hook `Parse` fills `Config` from options the
  driver's `Options` type cannot hold.
- `Validate(t)`: the first required field not set (`Known.Run` is required
  when `Known` is set; `Check` and `RunSeed` are mutually exclusive;
  `Extra.Parse` and `Extra.Run` are required when `Extra` is set, and `Check`
  is then optional — the hook's `Run` replaces it). Each adapter's
  `TestTargetComplete` calls it.
- Stages (R18): `Parse(t, args, stderr) (*Config, error)` (flags over
  `sim.Defaults()` and `t.Defaults` — whose values become the shown
  defaults, so `-h` names what a run uses — then the `-seeds a:b` check);
  `Run(t, c, g, seed, reg) (SeedResult[R], error)` (the one place a seed runs:
  `t.RunSeed`, or `scenario.Run` + `t.Check`, then `t.Verdict`, the plan and
  its kinds, `Judge`);
  `Judge(t, reg, *SeedResult)`; `NewTally(t)`, `Tally.Add(r)`,
  `Tally.Report(w, c)`; `ExitCode(verdicts)`; `OutSub(verdict)`;
  `FirstFault(plan, o)`; `Main(t, args, stdout, stderr) int`.
- `SeedResult[R]`, `Config`: plain data, fields commented in `driver.go`.
  `SeedResult.Trace` carries the trace to `-out`.

## Output (stdout), in order

1. Per seed, under one lock, in completion order: `seed=N ERROR <err>` for a
   run error, else `t.Lines(r)` (the target's seed line and detail lines).
2. `TOTAL seeds=A:B <verdicts> kinds=<kinds> wall=<rounded to 1s> (j=J)
   options=<sim.Args or Config.OptArgs>`, then ` known=N` when `t.Known != nil` (N = known plus
   known-warn seeds, not rows), then `t.TotalSuffix(results)` when set.
3. `KNOWN "ID" xN [seeds]` per registry row (only targets with `Known`).
4. `CLASS "class" xN [seeds]` per hard class of the violating seeds.
5. `WCLASS "class" xN [seeds]` per warning class of the inconclusive and
   known-warn seeds (a row explains violations, never a warning).

Seed lists are sorted and capped at 10 (`(first [...])`); lines are sorted.

**`Known == nil` guarantee:** no `knownbug.Load`, no judging, no ` known=`
suffix, no KNOWN line, `-out` writes only `fail/`. Such a target's stdout is
the pre-driver judge host's byte for byte.

## Known rule

Only a `Violating` seed is judged: `knownbug.Judge(reg, t.Name,
t.Known.Run(rep, plan, options))`; ok gives `Known` with the row IDs, and
`KnownWarn` when `t.Known.Warn` is set and holds. The registry is loaded once
before the pool.

## Files and exit

`-out D`: `D/summary.jsonl` holds one `shard.Record` JSON line per seed, in
completion order, appended under the seed-line lock: `seed`, `target`
(`t.Name`), `trace_sha256`, `virt_end`, `faults`, `client_ops` (`Ops`),
`known`, and by verdict `ok` (clean), `inconclusive` (the warning classes, or
the verdict when there are none), `classes` (sorted, distinct) and
`violations` (their count, at least 1) for violating and known seeds, `error`
(the run error, or `vacuous: <target> judged the run errored (client_ops=N)`
for an errored verdict without one). The sweep scripts read a judge-host chunk
from this file alone (`scripts/sweep_lib.sh` `driver_records`). A create or
write error of the file stops the hand-out of seeds and exits 2 without TOTAL;
without `-out` there is no file. Every non-clean seed without a run error also gets
`D/<OutSub>/<seed>/trace.txt` (with its replay header) and `faults.json`
(`OutSub` is `known` for both known verdicts, else `fail`). A write error stops
the hand-out of seeds and exits 2 without TOTAL. `-hashes F`: one
`shard.HashRows` row per seed. Exit: 0 every seed clean or known; 1 any
violating, inconclusive, errored or known-warn seed, or any other (unknown) verdict (`ExitCode` is an allowlist of clean and known, so it fails closed); 2 a usage, setup or write
error (`<prog>: <err>` on stderr).

## Tests

`driver_test.go` runs a fake target (the raft guest with a fake checker and a
synthetic registry, made-up row IDs only): `TestMainLineFormats` (exact stdout
for `Known` nil, `Known` set, `Known.Warn` set, known and violating seeds in one
run (the closing-line order); `-out` layout; `-hashes`; exit 0/1/2; `-h` exits
0), `TestMainInvalidTarget` (Validate runs before anything else),
`TestKnownNilNoLoad`, `TestWriteSeedErrors`, `TestValidate`, `TestJudge`,
`TestErrorsAndFields` (a run error's line and row, Parse errors, the fields `Run`
fills), `TestRunSeedHook` (every seed through the hook), `TestCacheFlag`,
`TestTallyKnownCountsSeeds`, `TestExitCode`, `TestOutSub`, `TestClassLines`,
`TestFirstFault`, `TestExtraHook` (a target with `Extra`: the hook's steps run
in order and the driver's do not, `OptArgs` reaches the TOTAL line, a `Write`
or `Setup` error exits 2 without TOTAL). `records_test.go`:
`TestMainRecordsMatchStdout` (one record per seed whose verdict is the stdout
verdict, seed for seed; `client_ops`; the guard's errored seed),
`TestMainRecordsOnlyWithOut`, `TestMainRecordsWriteError` (exit 2, no TOTAL),
`TestGuardOps`, `TestRecordFailsClosed`. Each
target's bytes are pinned in its own adapter tests.
