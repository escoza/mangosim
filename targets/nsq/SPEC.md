# targets/nsq: the nsqio/nsq target (`targets/nsq/`)

Status: spec (Code of Code section D). Read this before changing
`targets/nsq`; update it in the same PR as any behaviour change.

## Purpose

`targets/nsq` is the nsq guest (nsqd v1.3.0 plus a never-faulted go-nsq
client, `adapters/nsq/guest`, its own module, built by
`adapters/nsq/build.sh`) as a `sim.Target`: the registry entry `Target` (in
`targets.All`), the per-seed runner `New` returns (a `shard.Target`), and
the verdict mapping `Outcome`, judged by the nsq checker
(`targets/nsq/check`) alone. `mangosim sweep -target nsq` runs it; it replaced
the `cmd/nsqsim` judge host in refactor step 6-b with the same verdicts,
classes, traces and artifacts. It must not hold command plumbing
(`cmd/mangosim` owns flags beyond the scenario's, output dirs and exit codes).

## Interface

- `Target`: name "nsq", guest `adapters/nsq/guest` (built by the adapter's
  `build.sh`), default wasm `nsq.wasm`, `Flags` = `flags` (the scenario
  flags of `sim.Register` with the defaults table set over
  `sim.Defaults()`: one server, faults 4, mix
  `kill=3,power=3,slowdisk=1,clock=1`, torn writes on with the ordered
  profile, stop 47s, at least `nsqadapter.StopFloor`, which
  `adapters/nsq/stop_test.go` pins), `Seed` = `New`. The sweep row adds
  `-eio 0.0002` (`sweepEIO`), deliberately not a default: a faults-0 run
  drops `-eio` and then has no disk errors.
- `New(sim.SeedSpec) shard.Target`: `Run` runs one bounded scenario
  (`raft.RunBounded`) and judges the trace with `check.Check` under
  `checkConfig` (the run's server count and its network config,
  `scenario.Config(seed, o).Net`, which the checker's same-instant order
  rule needs); `Artifacts` writes `trace.txt` (the driver's replay header:
  `-seed N` plus `sim.Args`, the disk model) and `faults.json` (target
  "nsq"); `Options` is the run id (`sim.RunID`).
- `Outcome(*scenario.Outcome, *check.Report) (*shard.Outcome, error)`: the
  verdict table below; on a violating report it also judges (`judge`,
  `knownbug.Judge` over `knownRun`: every violation at -1, FirstFault 0;
  nsq records no violation time, so a PreFault row can never match, as in
  memberlist), so a
  seed whose every violation a registry row explains carries the ids in
  `Known` (still bad) and ` known=<ids>` before ` end=` in its summary. nsq
  has no known-warn rule. A registry that fails to load errors every seed
  (`regErr`), never runs unjudged.

## Invariants

The verdict of one seed, from the nsq report (nsqsim's `verdict`):

| Report | Result |
|---|---|
| a violation that is not `vacuous run` (and, with ops = 0, not `ack-without-effect` or `harness-incomplete`) | bad; one violation per distinct class (`classes`, first-occurrence order, `vacuous run` dropped); trace kept; judged (`Known` when every violation has a row) |
| only `vacuous run` violations, only the cut run's harness classes with ops = 0, or ops = 0 | error `vacuous: <checker summary>` (errored, never ok, never judged) |
| warnings, no violation | inconclusive: the warning classes (`warningClasses`, `vacuous run` dropped), or the warnings themselves when every one is of class `vacuous run` (never ok, as pebble); trace kept |
| none of the above | ok |

- A known seed is a bad seed: `Bad` stays true, the ids ride `Known` and the
  summary's ` known=` field; the shard's hash row is `violating` either way.
- The record summary is the nsqsim seed line's middle (`seedSummary`): the
  checker's counters (`ops=N puts=... done=...`), ` known=<ids>` on a known
  seed, ` end=<virtual end>: ` and the checker's verdict text. The checker's
  summary has no `end=` of its own; the sweep's readers find the verdict
  after `end=<t>: ` as on the nsqsim line.
- An errored seed's record has no trace hash (`shard.Run` records the error
  only), where nsqsim's `-hashes` row kept the sha of a judged-errored seed.
  The recorded `scripts/targethash/nsq.txt` has no errored row.
- The generic `checker.Check` report is not read: the nsq report alone
  decides, as the driver did.
- The seed bound is `sim.Bounds` (`-seed-timeout`, default 10 min), where
  nsqsim used a 5 min timeout; a seed the bound stops is an error, as
  before, and no finished seed changes.
- `Options()` is exactly `sim.RunID(t.o)`.

## Determinism and trace obligations

The runner draws from no stream itself; the draws are the scenario's
(`raftguest/scenario`), and `PlanFor` re-derives the plan the run drew.
`Known` ids are in registry order (`knownbug.Judge`), so `summary.jsonl` is
deterministic. Byte identity is held by `scripts/targethash.sh check nsq`
(the rows recorded under the driver) and the testdata traces, which must
not move on a change here.

## Non-goals

- No command surface beyond `Target.Flags`: no per-seed stdout line, no
  TOTAL/KNOWN/CLASS/WCLASS tallies and no `-hashes` file (the nsqsim
  binary's; the sweep prints the shard line, and `sweep12h.sh` and
  `sweep_lib.sh` build classes from `summary.jsonl`).
- `-no-relax-check` (`SeedSpec.NoRelax`) has no effect: nsq has no relax
  re-run.

## Covers

- `Target`, `New`, `Run`, `Outcome`, `flags`, `checkConfig`, `verdict`,
  `classes`, `warningClasses`, `judge`, `seedSummary`, `knownRun`,
  `Artifacts`
