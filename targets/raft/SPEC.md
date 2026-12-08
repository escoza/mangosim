# targets/raft: the hashicorp/raft target (`targets/raft/`)

Status: spec (Code of Code section D). Read this before changing
`targets/raft`; update it in the same PR as any behaviour change.

## Purpose

`targets/raft` is the hashicorp/raft system under test (the `raftguest`
scenario) as a `sim.Target`: the registry entry `Target` (in
`targets.All`), the per-seed runner `New` returns (a `shard.Target`), and
the bounded scenario runs behind both. The kit guests of its family
(`Families`: badger, rosedb) run through the same runner, each under its own
registry name. It must not hold command plumbing:
flags outside the scenario flags, output dirs and exit codes belong to
`cmd/mangosim`.

## Interface

- `Target`: the `sim.Target` registry entry (name "raft", guest build,
  default wasm, `Flags` = `flags`, `Seed` = `New`).
- `Families`: the family entries, each a `targets.All` entry of its own
  (`Badger`, `Rosedb`): kit guests this runner sweeps under their own names.
  An entry is `Target` with its own `Name`, `Summary`, `WASM` (`<name>.wasm`)
  and `Guest`, and `Family` set to the raft target's name (the `sim.Target`
  field; `mangosim replay` reads it: a trace whose header names such an entry
  replays through the default target's scenario). `Flags` are the raft
  target's and `Seed` is `newNamed(name)`.
- `New(sim.SeedSpec) shard.Target`: the per-seed runner; `Run` runs one
  bounded scenario (with the vacuous, inconclusive and relax handling),
  `Artifacts` writes the failing seed's trace, fault plan and relax record,
  `Options` is the run id (`sim.RunID`).
- `RunBounded(b sim.Bounds, ...)`: one `scenario.Run` under bounds `b`, with
  the "watchdog:" / "wall limit:" / "timeout:" / "panic:" error prefixes.
- `RelaxBounded(b sim.Bounds, ...)`: the relax-check replay under the same
  bounds.
- `Outcome(*scenario.Outcome) *shard.Outcome`: the shard record of one run
  (also the nightly's).
- `RunBounded`/`RelaxBounded`/`Outcome` are exported for the nightly, which
  keeps per-case options and its own bounds until refactor step 8 dispatches
  it through the registry; `cmd/mangosim` reaches the runner itself only
  through `targets.Lookup("raft").Seed`.

## Invariants

- `Options()` is exactly `sim.RunID(t.o)`; every results-changing option the
  flags set reaches it through sim's option table (A4). The bounds and
  `-no-relax-check` are not in it (metadata, no result change).
- Every scenario run and relax replay a seed causes goes through
  `Bounds.Apply` (`RunBounded`/`RelaxBounded`), so no bounded copy can be
  forgotten (`TestRelaxCheckGoesThroughBounds` pins the call shape).
- `Header.Target` is the registry name the runner was built under, read from
  the runner's one `name` field, as `Name()` and the shard record's target
  are: `"raft"` for `Target` (recorded traces and shards key on it, and its
  bytes do not move), the family's name for a `Families` entry
  (`TestFamilyTargets`, `targets.TestArtifactsTargetHeader`).
- A family runner is the raft runner under another name: the same flags, the
  same checks and the same run id, so a family seed and the raft seed drawn
  from the same guest and options have the same trace. The name differs where
  a run is named: `Name()`, the trace header, the record and the shard
  prefix (`<name>/<image>/<shard-id>/`). The shard run id does not include
  the name, so a root re-swept under a family's new name holds the new shard
  beside the old `raft/` one (`shard.Collect` refuses the root as mixed
  targets).
- The fault plan (`faults.json`) keeps `"target":"raft"`, the name
  `scenario.PlanFor` writes: the target whose scenario and flags replay and
  shrink the plan (`mangosim shrink -plan` takes it as the default target's).
- A family seed is judged as a raft seed is (`checker.Check` through the
  scenario). The known-bug judge of the raft path is not wired yet
  (`knownbug.judgePending`); no row excuses a badger or rosedb seed until it is.

## Determinism and trace obligations

The runner draws from no stream itself; the draws are the scenario's
(`raftguest/scenario`), behind `scenario.Run`. Byte identity is held by the
step-5 gates: `scripts/targethash.sh check raft`, `hashcheck.sh` and the pin
(`scripts/pingate.sh`) must not move on a change here.

## Non-goals

- No command surface: no flag set of its own beyond `Target.Flags` (the
  scenario flags), no output-dir or exit-code logic.
- `sim.RaftOptions` keeps its raft name in step 5; widening it to other
  targets' options is step 6's port, one adapter per PR.
- No family of its own for other kit guests (bbolt, nutsdb): each is one line
  in `Families` and one in `targets.All` when a known-bug row needs it.

## Covers

- `Target`, `Badger`, `Rosedb`, `Families`, `New`, `newNamed`, `RunBounded`,
  `RelaxBounded`, `Outcome`, `flags`
