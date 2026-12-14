# nutsdb#707 crash-recovery example

Re-finds [nutsdb/nutsdb#707](https://github.com/nutsdb/nutsdb/issues/707) with
`crashtest.CrashRecover` under `go test -exec 'mangosim exec'`.

## The bug

In `db.go:597-617` of the pinned bug build, recovery holds one in-progress
transaction state across data-file scans. When an uncommitted entry of a
transaction split across a data-file rotation remains at the end of a segment
after a crash, the next acknowledged, fsynced transaction (`post/0`) has a
different `TxID`: recovery skips appending its first entry, and when the entry
carries `Status == Committed` it drops `post/0` altogether after a clean reopen.

## Versions (`go.mod` replace lines)

- **Bug build**: `github.com/nutsdb/nutsdb v1.1.1-0.20261003025722-a74d70d521f7`
- **First fixing commit**: `github.com/nutsdb/nutsdb v1.1.1-0.20261128161141-fcd347e9100f`
  (resets the in-progress transaction on `TxID` mismatch before appending and
  clears uncommitted tails at active-file EOF)
- **After build (default in `go.mod`)**: `github.com/nutsdb/nutsdb v1.2.0` (the
  first release containing the fix)

`go.mod` ships with the `v1.2.0` replace line active and the bug build's
replace line commented out below it. Swap the two lines (and run `go mod tidy`)
to switch between the after build and the bug build.

## Run

Install `mangosim` from the repository root (`go install ./cmd/mangosim`), then
inside this directory:

```sh
eval "$(mangosim env)"
MANGOSIM_SEEDS=1:1000 go test -count=1 -timeout 0 -exec 'mangosim exec' .
```

To reproduce the bug, toggle the two `replace github.com/nutsdb/nutsdb` lines
in `go.mod` and run, in a shell that has not evaluated `mangosim env`
(`go mod tidy` fails after it: `GOFLAGS` then carries the `-modfile` and
`-overlay` of the previous module state):

```sh
go mod tidy
eval "$(mangosim env)"
MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec 'mangosim exec' .
```

Any failing seed prints a `mangosim replay <trace>` command that re-runs that
exact crash point byte for byte.

Without `mangosim` there is no power loss and either build passes natively
(`go test ./...`), as does the workload run by hand (`go run ./guest` prints
`ok: 49 acknowledged keys recovered`).
