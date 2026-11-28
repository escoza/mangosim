# examples/matrix: spec

Status: M0 of the plan document. Read this before
changing the package; update it in the same PR as any behaviour change.

## Purpose

Show, per mangosim detection feature, that the feature is what finds a planted
bug. A row names a feature, an example that plants a bug only that feature can
reach, and three arms over a seed range:

- `on`: the buggy build with the feature on. At least `MinOn` seeds violate,
  and the row's named `Seed` is one of them (the smoke seed).
- `off`: the same buggy build with only that feature switched off (the row's
  `Off` hook, applied after the scenario's own `Tune`, or a CLI overlay set
  without the feature). No seed violates.
- `fixed`: the fixed twin with the feature on. No seed violates.

No arm may have an inconclusive or errored seed, and an arm with no runs fails.
A row whose off arm still violates grounds nothing and is refused (see
`N-partition` in `rows.go`: `examples/lockclient`'s lease race needs no
partition; 11 of 40 seeds violated with `Net.RandPartitions = 0`).

A row with `Gap` set has no arms. It accounts for its feature keys and names the
milestone that adds the example. A gap is a visible hole, not a pass.

## Interface

- `Row`, `PathKind` (`PathSweep` runs `sim.Sweep` in-process; `PathCLI` builds
  and runs the `mangosim` CLI with a `-std` overlay set, which the yield feature
  needs), `CLISpec`, `Arm`, `Counts`.
- `Features()` returns every feature key; `account(rows, exempt)` reports keys
  no row or exempt entry names, keys named twice, and names that are not keys.
- `Render(rows)` and the `-update` flag regenerate `testdata/matrix.md` and the
  marked section of `examples/README.md`.

## Invariants

- **Completeness.** Every key of `Features()` is claimed exactly once, by a row's
  `Features` or by an `exempt` entry with a reason. Keys come from reflection on
  `disk.Mode`, `host.NetConfig`, `host.FaultMix`; every `host.Config` field
  (each is in `cfgFeatures` or in `cfgWiring` with a reason, and a name in
  either list that is no field is an error, see `classifyConfig`); the `F*` kinds and `execProfiles` parsed from the host source with
  `go/parser` (with a minimum-count guard, so a parse that finds too little fails
  closed); and a hand list for the search modes. A new field or kind in any of
  these fails `TestMatrixComplete` until it is placed.
- **Fails closed.** Missing README markers, an unparsable CLI output line, an
  empty arm and an unknown key are errors, never a pass.
- **Environment through an argument.** `matrixEnabled(getenv)`; no `os.Getenv`
  outside the test that injects it.
- **Deterministic.** Seeds are explicit; a rerun gives the same counts.

## Tests

- `TestMatrixComplete`, `TestAccount`: completeness and its negative cases.
- `TestRowsWellFormed`, `TestVerdict`, `TestParsersFailClosed`,
  `TestReplaceSection`, `TestMatrixEnabled`: the harness's own rules.
- `TestMatrixSmoke`: one seed (`Row.Seed`) per real row, all three arms; runs in
  the 2-hourly `go test ./...`. The CLI row is skipped under `-short`.
- `TestMatrix`: the full seed range, three arms. Needs `MANGOSIM_MATRIX=1`; the
  nightly `matrix` job in the CI workflow file sets it. About 30 s at
  `GOMAXPROCS=2`.
- `TestReadme`: golden `testdata/matrix.md` and the README section.

## Known risks

- The real rows re-declare the scenario of the example whose own test asserts
  the on and fixed arms (`examples/wal`, `examples/cachemutex`), because those
  scenarios live in `_test.go` files. The two can drift. `TestMatrix` is the
  check: a drift that changes the finding moves the counts. Moving the scenarios
  into importable packages is a candidate follow-up.
- `MinOn` is about half the measured on count, so a real regression in detection
  fails and ordinary seed-set noise does not. Seeds are fixed, so the counts are
  exact until the simulator's draws change; a change to draw order re-measures
  every row.

## How to add a row

1. Plant the bug in an example with a fixed twin. Measure the three arms with a
   sweep first; if `off` finds the bug, the feature is not what finds it.
2. Add the `Row` in `rows.go` (replace the gap row that holds its keys, or move
   keys out of `exempt.go`). Set `MinOn` to about half the measured on count.
3. `go test ./examples/matrix -run TestReadme -update`, then
   `MANGOSIM_MATRIX=1 go test ./examples/matrix`.
