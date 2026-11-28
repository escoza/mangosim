# targets: the registry of systems mangosim runs (`targets/`)

Status: spec (Code of Code section D). Read this before changing `targets/`;
update it in the same PR as any behaviour change.

## Purpose

`targets` holds the registry of the systems under test: one `sim.Target`
entry per target package (`targets/<name>/target.go`), looked up by name for
the `-target` flag (`mangosim sweep`) and by the commands that do not take
`-target` yet (they resolve its default, raft). It must not hold target
behaviour: an entry's behaviour lives in its package, and this package only
lists, looks up and names the entries.

## Interface

- `All`: the registry table literal, one `sim.Target` per target package, in
  package-path order (memberlist, nsq, pebble, raft). A new target is one line here
  plus its package.
- `Lookup(name)`: resolves a name (the `-target` value) to its entry; the
  empty name and unknown names are errors whose message lists `Names()`.
- `Names()`: the entry names in table order, for the usage text.
- Tests add entries only through `targetstest.With` (`targets/targetstest`,
  R7), never by assigning `All`.

## Invariants

- The table is a literal (no `init()`, A3); `TestTargetsRegistered` fails on
  a `targets/<name>` package missing from it, a duplicate, an unsorted or
  half-filled entry, or an entry with no `knownbug.Targets` row.
- Nothing draws from `All`, so its order is not a trace contract; it is kept
  stable because `Names()` prints it into the `-target` flag's usage text
  (`cmd/mangosim/target.go:24`), which the sweep help golden pins
  (`cmd/mangosim/testdata/golden/help/sweep:94`) and `cmd/mangosim/target_test.go:30`
  asserts.
- `Lookup` never falls back to a default: the default (`raft`) is a flag
  default in `cmd/mangosim`, not a registry fact.
- Every entry's `Seed` runner writes its traces with `Header.Target` = the
  entry's `Name` (`TestArtifactsTargetHeader`), the one string `Lookup`
  accepts, so `mangosim replay` dispatches on the registry name (an empty
  `Target` is a trace from before this held and means the default, raft)
  and never judges one target's trace with another target's checker.

## Determinism and trace obligations

The package holds data only; it draws from no stream and writes no trace.
The traces come from the entry's `Seed` runner (see `targets/raft/SPEC.md`, `targets/pebble/SPEC.md`).

## Non-goals

- No behaviour: no running, no flag parsing, no guest building. That is the
  target package's (`Flags`, `Seed`) and the command's job.
- No per-target knowledge: nothing here may name a target except the `All`
  table lines.

## Covers

- `All`, `Lookup`, `Names`
