# artifactreg

## Purpose

The registry of tool artifacts: recorded runs where a sweep flagged a seed and
triage showed the flag came from mangosim's own side (a checker rule stricter
than the spec, a model unlike Linux, a harness failure), not from the target.
Each row pins a trace in the repo and the verdict the target's own checker
must give on it today. It is the counterpart of `knownbug`, which pins what a
target does wrong. It must not pin a violation (a row that expects `bad` is
rejected), must not judge a trace itself (the adapter's checker does, from
the adapter module), and must not hold a number that can be re-derived from
the rows (the share is computed, never stored).

## Interface

Rows and tables:
- `Artifact`, `FoundIn`, `Registry`: the typed rows, parsed once from the
  embedded `artifacts.json` by `Load` or `Parse`.
- Closed sets (A1/A2 style tables of `Entry{Name, Doc}`): `Causes` with the
  `Cause` constants, `Expects` with the `Expect` constants, `Targets` with
  `TargetInfo`. `Reserved` lists the causes with no row yet, each with a reason.

Functions:
- `Load`, `Parse`: strict JSON (unknown fields and trailing data rejected),
  then `Validate`; a bad registry returns no rows.
- `Validate`: reports every problem of a registry, not the first.
- `Registry.For(target)`: the rows of one target, for the adapter runner.
- `Verify(row, violations, warnings)`: compares a checker's report with the
  row; called by `adapters/<t>/check/artifactreg_test.go`.
- `Registry.Share(target)`: rows per cause and per sweep, for
  `go run ./artifactreg/cmd/artifacts`.

## Invariants

- An unknown target, cause or expect, a duplicate id, a trace path outside
  `adapters/<target>/` and a missing trace cannot be loaded.
- A `clean` row has no violation and no warning when verified; an `excused`
  row has no violation and a warning containing its `reason`; any other
  expect fails `Verify`.
- A `found_in` carries `tally`, the file and line its counts were read from.
  Rows citing one job agree on `seeds` and `flagged`, `flagged <= seeds`, and
  the rows citing a job are at most `flagged` (flagged counts bad and
  inconclusive seeds), so the share denominator cannot be smaller than its
  numerator.
- Every cause in `Causes` has a row or an entry in `Reserved` with a reason,
  and a cause with a row is not reserved (`TestCausesUsedOrReserved`).
- A target with rows has a runner in its adapter module, the runner uses
  `.For("<target>")` and `Verify`, and it fails when `For` returns no rows
  (`presence_test.go`, the runner tests).

## Determinism and trace obligations

None. The package draws no randomness, reads no clock and writes nothing to a
trace; it reads recorded traces only through the adapter checkers. It is not
part of any `hashcheck` lane. Table order is not a trace contract; `Share.Jobs`
follows the order of first appearance in `artifacts.json`.

## Non-goals

- Real target bugs (`knownbug`).
- Running a sweep, or re-deriving `flagged` from raw sweep output: the counts
  are read by a person from the cited triage file and checked for consistency
  only.
- Judging traces in the root module: it cannot import adapter packages.

## Covers

- `Artifact`
- `FoundIn`
- `Registry`
- `Load`
- `Parse`
- `Validate`
- `Verify`
- `Registry.For`
- `Registry.Share`
- `Causes`
- `Reserved`
- `Expects`
- `Targets`
- `TargetInfo`
- `Entry`
- `Cause`
- `Expect`
- `Share`
- `JobShare`
- `IsTarget`
