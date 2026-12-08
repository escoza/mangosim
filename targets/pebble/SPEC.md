# targets/pebble: the cockroachdb/pebble target (`targets/pebble/`)

Status: spec (Code of Code section D). Read this before changing
`targets/pebble`; update it in the same PR as any behaviour change.

## Purpose

`targets/pebble` is the pebble store (the guest `adapters/pebble/guest`, its
own module, built by `adapters/pebble/build.sh`) as a `sim.Target`: the
registry entry `Target` (in `targets.All`), the per-seed runner `New`
returns (a `shard.Target`), and the verdict mapping `Outcome`, judged by the
pebble checker (`targets/pebble/check`) alone. `mangosim sweep -target pebble`
runs it; it replaced the `cmd/pebblesim` judge host in refactor step 6-a
with the same verdicts, classes, traces and artifacts. It must not hold
command plumbing (`cmd/mangosim` owns flags beyond the scenario's, output dirs
and exit codes).

## Interface

- `Target`: name "pebble", guest `./adapters/pebble/guest`, default wasm
  `pebble.wasm`, `Flags` = `flags` (the scenario flags of `sim.Register`
  with the defaults table set over `sim.Defaults()`: one server, faults 4,
  mix `kill=3,power=3,slowdisk=1,clock=1`, torn, tornprofile ordered; no
  disk error rate), `Seed` = `New`.
- `New(sim.SeedSpec) shard.Target`: `Run` runs one bounded scenario
  (`raft.RunBounded`) and judges it with `check.Check`; `Artifacts` writes
  `trace.txt` (the driver's replay header: `-seed N` plus `sim.Args`, the
  disk model) and `faults.json` (target "pebble"); `Options` is the run id
  (`sim.RunID`).
- `Outcome(*scenario.Outcome, *check.Report) (*shard.Outcome, error)`: the
  verdict table below.

## Invariants

The verdict of one seed, from the pebble report (pebblesim's `Verdict`):

| Report | Result |
|---|---|
| a violation whose class is not `vacuous run` | bad; one violation per distinct class (`classes`, first-occurrence order); trace kept |
| only `vacuous run` violations, or ops (acked writes in the trace plus gets) = 0 | error `vacuous: <summary>` (errored, never ok) |
| warnings, no violation | inconclusive: the warning classes (`warnClasses`), or the raw warnings when every one is `vacuous run`; trace kept |
| none of the above | ok |

- The record summary is `ops=N <check.Report.Summary()>`: the pre-flight and
  `sweep12h.sh` read the client ops from `ops=` (the driver's seed line
  printed it; the checker's summary has none).
- The generic `checker.Check` and the generic `Report.Vacuous` are not read:
  the pebble report alone decides, as the driver did.
- `-no-relax-check` (`SeedSpec.NoRelax`) has no effect: pebble has no relax
  re-run.
- The seed bound is `sim.Bounds` (`-seed-timeout`, default 10 min), where
  pebblesim used a 5 min timeout; a seed the bound stops is an error, as
  before, and no finished seed changes.
- `Options()` is exactly `sim.RunID(t.o)`.

## Determinism and trace obligations

The runner draws from no stream itself; the draws are the scenario's
(`raftguest/scenario`). Byte identity is held by
`scripts/targethash.sh check pebble` (the rows recorded under the driver)
and the testdata traces, which must not move on a change here.

The dump phase's timing is the guest's own, not a target flag: `-dump` 18 s
and a 1.2 s window (`adapters/pebble/timing.go`, sized to cover one
supervisor restart during the dump's reopen, so the outcome is in the trace
before the default 20 s stop). A change there moves every recorded row after
the dump's start: `scripts/targethash/pebble.txt` is re-recorded with it and
the diff named in the PR.

## Non-goals

- No command surface beyond `Target.Flags`.
- No knownbug judging in the sweep (the driver's `-known` stays with the
  driver hosts); `knownbug.Targets` names this package as the judge.

## Covers

- `Target`, `New`, `Outcome`, `flags`, `classes`, `warnClasses`
