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
- The false-death excuse (`check.excuse`) exempts a victim that began its
  graceful leave before `f.at` (`LEAVE start < f.at`), and excuses a decider
  with a clock step from its spawn through `f.at` (never a clock step on the
  victim alone). Without a decider clock step, non-clock faults (kill,
  active pause, partition) must overlap the half-open start window
  `[max(0, f.at - w), f.at - minSusp)`. A pause planned while its node is
  dead (`stDead`) is a no-op and does not excuse or advance `LastHeal`, and a
  clock step heals at its instant `A` (not `A + mono`).
- The false-death excuse for accuser-origin suspicions
  (`check.accuserExcuse`) judges the accusing lines, never the confirmation
  count: a "Marking X as failed" decision is excused only when `k` was not
  clamped (the decider existed by the initiator deadline and at least
  `SuspicionMult` servers could still be in its `nodeMap` when the suspicion
  was created — over `[f.at - maxSusp, initTo]`, requiring each counted server
  to have started by `initTo` and either overlapped the decider's lifetime or
  joined it via `EVENT join`, and stopping its count only once more than
  `GossipToTheDeadTime` of the decider's monotonic time has elapsed after the
  decider's own last `EVENT leave <node> state=dead|left` with no later
  `EVENT join` by `initTo`; a server the decider never marked dead/left stays
  counted), every
  "Suspect X has failed" line in its window (ignoring lines at or after the
  accuser's own `LEFT`) was born under an active pause, clock step or
  partition on the accuser's side (never a prior kill or `Leave()`), and at
  least one such line sits at or before the initiator deadline: `f.at -
  maxSusp` for 0 confirmations, or `f.at - confirmTimeout(c, k, min, max)`
  for 1 or more. With 1 or more confirmations the window still extends to
  `f.at`, so a healthy accuser's line anywhere in the window keeps the death
  reported whatever the count says.
- The no-resurrection rule arms on `EVENT leave <leaver> state=left` or
  `state=dead` at `inc >= finalInc`, even when observed before `LEAVE start`
  (cleared only if re-admitted before `LEAVE start` after
  `GossipToTheDeadTime` on the observer's monotonic clock, when the leaver
  was still live). A `MEMBERS` line of the observer at the same instant as
  its own armed leave line is not judged for that leaver: the guest snapshots
  `Members()` and prints the line in two steps, and memberlist sets the
  leaver's state to `StateLeft`/`StateDead` under `nodeLock` before the leave
  event fires while `Members()` omits `DeadOrLeft` nodes, so that list was
  taken before the state change (the armed leave stays armed, so a strictly
  later line still listing the leaver is a violation, and any other leaver
  already armed on the observer is still judged on the same line); the
  re-admission branch has no same-instant exemption.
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
