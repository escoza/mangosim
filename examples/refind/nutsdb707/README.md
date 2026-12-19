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

One command, from this directory:

```sh
./demo.sh
```

The script finds `mangosim` on `PATH` — `go install ./cmd/mangosim` puts it in
`$(go env GOPATH)/bin`, which must be on `PATH` — or, when it is not, builds
it from the checkout into a temporary `GOBIN`. Each build runs in its own
subshell with the caller's `GOFLAGS` cleared, in its own temporary copy of
this directory with the `go.mod` replace lines edited only there, so no
tracked file changes; the copies are removed on exit, except the bug arm's
when it fails as expected, which is kept (see below); the script also
runs in a shell that has already evaluated the manual steps'
`eval "$(mangosim env)"`. It exits 0 only when the bug build fails with the
lost write and the fixed build passes. On stdout (the two `=== … ===`
headers, the `mangosim not on PATH; building it from …` line and each arm's
log go to stderr):

```text
bug build: FAIL, as expected (nutsdb v1.1.1-0.20261003025722-a74d70d521f7)
nutsdb707_test.go:33: acked key post/0 lost after recovery (crashed=true, 34 acked)
mangosim exec:     replay: mangosim replay /tmp/nutsdb707-bug.XXXXXX/nutsdb707/mangosim-out/exec/nutsdb707/TestNutsDB707/1/trace.txt
replay: cd /tmp/nutsdb707-bug.XXXXXX/nutsdb707 && mangosim replay /tmp/nutsdb707-bug.XXXXXX/nutsdb707/mangosim-out/exec/nutsdb707/TestNutsDB707/1/trace.txt
fixed build: PASS
```

(the `replay: cd …` line is pasteable after the demo exits. The bug arm runs
in `${TMPDIR:-/tmp}/nutsdb707-bug.XXXXXX/nutsdb707`, outside the demo's
temporary directory, because a replay refuses a package directory that moved
or changed since the run; when the arm fails as expected that directory stays
(its `mangosim-out` capture is inside it), and when the script built
`mangosim` itself a copy stays beside it in `bin/` and the line names that
copy. Pasted, it prints `identical trace <sha256>; class fail` and exits 1:
the same lost write, replayed. Delete `nutsdb707-bug.XXXXXX` when you are done
with it. Every other file of the run is removed on exit; on any other outcome
nothing is kept and no such line is printed). Measured at 9-16 s with a warm build cache and 21-25 s
with a cold one on an idle 16-core box (load below 6; module cache warm,
`mangosim` built by the script each time; 3 runs of each, all exiting 0).
The same box under load stretched it to 27-50 s — expect more on a loaded or
slower machine. `./demo.sh bug` and `./demo.sh fixed` run one build each
(6.4 s and 4.7 s warm).

### Manual steps

Install `mangosim` from the repository root (`go install ./cmd/mangosim`; it
lands in `$(go env GOPATH)/bin`, so that directory must be on `PATH`), then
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
