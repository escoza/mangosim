# targets/memberlist: the hashicorp/memberlist target (`targets/memberlist/`)

Status: spec (Code of Code section D). Read this before changing
`targets/memberlist`; update it in the same PR as any behaviour change.

## Purpose

`targets/memberlist` is the memberlist guest (the gossip membership library
`adapters/memberlist/guest`, its own module, built by
`adapters/memberlist/build.sh`) as a `sim.Target`: the registry entry
`Target` (in `targets.All`), the per-seed runner `New` returns (a
`shard.Target`), and the verdict mapping `Outcome`, judged by the
memberlist checker (`targets/memberlist/check`) alone. `mangosim sweep -target
memberlist` runs it; it replaced the `cmd/mlsim` judge host in refactor step
6-c with the same verdicts, classes, traces and artifacts. It must not hold
command plumbing (`cmd/mangosim` owns flags beyond the scenario's, output dirs
and exit codes).

## Interface

- `Target`: name "memberlist", guest `adapters/memberlist/guest` (built by
  the adapter's `build.sh`; a plain wasip1 build does not link), default
  wasm `memberlist.wasm`, `Flags` = `flags` (the scenario flags of
  `sim.Register` with the defaults table set over `sim.Defaults()`: five
  servers, faults 4, stop 60s, mix `partition=3,oneway=2,kill=2,pause=2,
  clock=2` — memberlist has no leader, so no isolate-leader), `Seed` =
  `New`.
- `New(sim.SeedSpec) shard.Target`: `Run` runs one bounded scenario
  (`raft.RunBounded`) and judges it with `check.Check` (the run's own
  options, their `-every` read by `guestEvery`); `Artifacts` writes
  `trace.txt` (the driver's replay header: `-seed N` plus `sim.Args`, the
  disk model) and `faults.json` (target "memberlist"); `Options` is the run
  id (`sim.RunID`).
- `Outcome(*scenario.Outcome, *check.Report) (*shard.Outcome, error)`: the
  verdict table below; on a bad report it also judges (`judge`,
  `knownbug.Judge` over `knownRun`), so a seed whose every violation a
  registry row explains carries the ids in `Known` (still bad) and
  ` known=<ids>` before ` end=` in its summary (`withKnown`), with its
  warning classes as `Inconclusive` when it also warns (the driver's
  known-warn). A registry that fails to load errors every seed (`regErr`),
  never runs unjudged.

## Invariants

The verdict of one seed, from the memberlist report (mlsim's `verdict`):

| Report | Result |
|---|---|
| a violation whose class is not `vacuous run` | bad; one violation per distinct class (`classes`, first-occurrence order); trace kept; judged (`Known` when every class has a row) |
| only `vacuous run` violations, or ops (`JoinsOK + Events`) = 0 | error `vacuous: <summary>` (errored, never ok) |
| warnings, no violation | inconclusive: the warning classes (`WarningClasses`); trace kept |
| none of the above | ok |

- A known seed is a bad seed: `Bad` stays true, the ids ride `Known` and the
  summary's ` known=` field; the shard's hash row is `violating` either way.
- The record summary is the checker's own (`check.Report.Summary`:
  `ops=N ... end=<t>: <verdict>`), the mlsim seed line's middle, with
  ` known=<ids>` inserted before ` end=` on a known seed.
- The generic `checker.Check` report is not read: the memberlist report
  alone decides, as the driver did.
- The false-death excuse for accuser-origin suspicions
  (`check.accuserExcuse`) judges the accusing lines, never the confirmation
  count: a "Marking X as failed" decision is excused only when every
  "Suspect X has failed" line in its window was born under a fault on the
  accuser's side. With 0 confirmations the window ends at the suspicion's
  exact start (`f.at - maxSuspicion`); with 1 or more it ends at the
  decision itself (`f.at`), because the firing confirmation — possibly a
  push/pull relay of another node's suspicion that the receiver booked
  against its own timer — arrives by then. A healthy accuser's line inside
  the window keeps the death reported whatever the count says.
- The seed bound is `sim.Bounds` (`-seed-timeout`, default 10 min), where
  mlsim used a 5 min timeout; a seed the bound stops is an error, as before,
  and no finished seed changes.
- `Options()` is exactly `sim.RunID(t.o)`.

## Determinism and trace obligations

The runner draws from no stream itself; the draws are the scenario's
(`raftguest/scenario`). `Known` ids are in registry order (`knownbug.Judge`),
so `summary.jsonl` is deterministic. Byte identity is held by
`scripts/targethash.sh check memberlist` (the rows recorded under the
driver) and the testdata traces, which must not move on a change here.

## Non-goals

- No command surface beyond `Target.Flags`: no per-seed stdout line, no
  TOTAL/CLASS/WCLASS tallies and no `-hashes` file (the mlsim binary's; the
  sweep prints the shard line and `sweep12h.sh` builds classes from
  `summary.jsonl`), and no rc 1 on a known seed with warnings (`mangosim
  sweep` returns 0 for a known seed whatever its warnings; unpinned and
  unreachable today — the registry has no memberlist row).
- `-no-relax-check` (`SeedSpec.NoRelax`) has no effect: memberlist has no
  relax re-run.

## Covers

- `Target`, `New`, `Outcome`, `flags`, `classes`, `judge`, `knownRun`,
  `withKnown`, `guestEvery`
