# artifactreg

The registry of recorded runs that are *not* target bugs: a checker that was
stricter than the spec, a model that differs from Linux, a harness failure. It
mirrors `knownbug` (which pins real violations) and is fail-closed.

`artifacts.json` is a JSON array of rows, embedded in the package. `Load`
parses it with unknown fields rejected and trailing data rejected, then
`Validate`s every row; any problem errors, and a bad registry returns no rows.

## Row

| field | meaning |
|---|---|
| `id` | unique, `^[a-z0-9][a-z0-9-]*$` |
| `target` | a name in `Targets` |
| `trace` | recorded trace, a clean slash path inside `adapters/<target>/` |
| `seed`, `faults` | the run that recorded it (>= 0) |
| `expect` | `clean` (no violation, no warning) or `excused` (no violation, a warning containing `reason`). `bad` is parsed and rejected: a pinned violation belongs in knownbug |
| `reason` | for `excused` only: the substring the warning must contain |
| `cause` | a name in `Causes` (closed set) |
| `evidence` | where the triage lives (file and line or bucket) |
| `fixed_by` | the PR that fixed the tool, `#N` |
| `found_in` | optional `{job, seeds, flagged, tally}`: the sweep that flagged it. `flagged` is the sweep's count of bad or inconclusive seeds, read from the file and line in `tally`. All rows of one job must agree, and a job's rows may not outnumber its `flagged` |

## Who judges

The adapter's own checker judges, in the adapter's module: each
`adapters/<t>/check/artifactreg_test.go` runs `Check` on every row of its
target and passes the report to `artifactreg.Verify`. The root module cannot
import adapter packages, so `presence_test.go` requires that the trace exists
and that the runner exists, iterates `.For("<t>")` and calls `Verify`.

Run them: `cd adapters/<t> && go test ./check/ -run TestArtifactReg`.

## Add a row

1. Put the trace under `adapters/<t>/testdata/`.
2. Add the row to `artifacts.json`; `go test ./artifactreg/` rejects unknown
   targets, causes, duplicate ids and a missing trace or runner.
3. Run the adapter's `TestArtifactReg`. A row must fail on the old checker.

`go run ./artifactreg/cmd/artifacts` prints the share per target and sweep.

## Causes

`Causes` is the closed set; each has a name and a meaning. A cause needs a row
or an entry in `Reserved` with a reason (`TestCausesUsedOrReserved`), and the
first row of a reserved cause removes its entry. See SPEC.md.
