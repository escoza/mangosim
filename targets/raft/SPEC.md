# targets/raft: the hashicorp/raft target (`targets/raft/`)

Status: spec (Code of Code section D). Read this before changing
`targets/raft`; update it in the same PR as any behaviour change.

## Purpose

`targets/raft` is the hashicorp/raft system under test (the `raftguest`
scenario) as a `sim.Target`: the registry entry `Target` (in
`targets.All`), the per-seed runner `New` returns (a `shard.Target`), and
the bounded scenario runs behind both. It must not hold command plumbing:
flags outside the scenario flags, output dirs and exit codes belong to
`cmd/mangosim`.

## Interface

- `Target`: the `sim.Target` registry entry (name "raft", guest build,
  default wasm, `Flags` = `flags`, `Seed` = `New`).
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
- `Header.Target` bytes stay `"raft"`: recorded traces and shards key on it.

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

## Covers

- `Target`, `New`, `RunBounded`, `RelaxBounded`, `Outcome`, `flags`
