# mangosim exec action

A composite GitHub Action that runs a Go module's tests under the mangosim
deterministic simulator over a seed range, uploads the reports, traces and
replay commands as an artefact, writes the report to the job summary, and fails
the job according to a configurable policy.

Internal and unpublished: nothing here is released, and the only actions it
uses are `actions/setup-go` and `actions/upload-artifact`. Reference it by
path.

```yaml
jobs:
  sim:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: ./mangosim/action          # placeholder: path to this directory
        with:
          packages: ./...
          seeds: 1:200
```

## What it does

1. Sets up Go from `go.mod` in `working-directory` (`actions/setup-go`).
2. Builds `mangosim` from `mangosim-path` (default: the mangosim module that contains
   this action) and puts it on `PATH`.
3. Runs `eval "$(mangosim env)"` then `go test -count=1 -exec "mangosim exec" <packages>`
   with `MANGOSIM_SEEDS` and `MANGOSIM_SCHED` taken from the inputs. The exit status of
   `go test` is recorded, not returned, so the later steps always run.
4. Collects this run's `mangosim exec` reports into one directory, writes
   `REPRO.md`, appends the report to `$GITHUB_STEP_SUMMARY`, and uploads the
   directory as an artefact.
5. Applies the exit policy as the last step, so a failing job still has its
   artefact.

## Inputs

| input | default | meaning |
|---|---|---|
| `packages` | `./...` | package patterns for `go test`, space separated |
| `seeds` | mangosim's `1:5` | seed range per test, `lo:hi` (`MANGOSIM_SEEDS`) |
| `schedmode` | mangosim's `random` | goroutine order: `random`, `fifo` or `pct:D` (`MANGOSIM_SCHED`). A non-empty value adds the `sched` set to `std` |
| `std` | mangosim's default | overlay sets for `mangosim env -std`, comma separated |
| `fail-on` | `stable-fail,flaky` | exit policy, see below |
| `working-directory` | `.` | module under test, relative to the workspace |
| `go-version-file` | `go.mod` in `working-directory` | file that names the Go version |
| `mangosim-path` | the mangosim module above this action | module to build `mangosim` from |
| `mangosim-ref` | empty (build the tree as checked out) | git ref to build `mangosim` from, in a separate worktree. A ref that is not in the checkout (a tag or another branch, under `actions/checkout`'s default `fetch-depth: 1`) is fetched from `origin`, one commit deep; one that `origin` does not have either fails the step with a message that names `fetch-depth: 0` |
| `artifact-name` | `mangosim-repro` | name of the uploaded artefact |

Outputs: `failed` (`"true"` when the policy failed the job) and `artifact-dir`
(the directory that was uploaded).

## Exit policy

`fail-on` is a comma-separated list of per-test rollups. The job fails when any
test in any report has one of them. The rollups are `stable-fail`, `flaky`
(alias `flaky-under-sim`), `fault-fail`, `timeout`, `watchdog`,
`inconclusive` and `unsupported`. The default `stable-fail,flaky` fails on a test that fails on
every seed and on one that fails on only some.

Always fatal, whatever `fail-on` says:

- a test with rollup `internal`: mangosim itself failed (a host-import panic, a
  guest trap inside mangosim), which says nothing about the test. Listing
  `internal` in `fail-on` is accepted and changes nothing;
- a test with a rollup this action does not know (a mangosim newer than the
  action). The job fails closed and the reason names the rollup;
- a package printed `FAIL` in `test.log` but this run's report for it has no
  non-passing test (a crash, a build or setup error, a `TestMain` exit). This
  is checked per package, so another package's excluded outcome does not hide
  it;
- `go test` exited non-zero with no failing package in `test.log`, or its
  status is missing;
- a package printed `[build failed]` or `[setup failed]`;
- `fail-on` names an unknown rollup or is empty after parsing.

## Artefact layout

```
report.json            JSON array: one mangosim exec report per package
report.md              the packages' report.md files, concatenated
REPRO.md               each non-passing test's replay command
summary.md             what went to the job summary
test.log               go test output
<package>/report.json  per-package report (as mangosim exec wrote it)
<package>/report.md
<package>/<Test>/<seed>/trace.txt   one per failing seed (plus faults.json)
```

The wasm test binary copy is left out.

## Reproducing a failure

`REPRO.md` has, for each failing test, the replay command mangosim printed and the
same command with the trace path pointing into the downloaded artefact. Check
out the same commit, install mangosim, and in the module directory run:

```sh
eval "$(mangosim env)"
mangosim replay <artifact>/<package>/TestFetch/91/trace.txt   # prints "identical trace"
```

Replays are exact: the same seed gives the same trace.

## Tests

```sh
cd mangosim && go test ./action/
```

`TestActionStructure` checks `action.yml` against the composite-action rules
and the scripts. `TestActionRunsLocally` and `TestActionExitPolicy` execute the
action's own `run:` steps (inputs, `github.action_path` and step outputs
substituted, `GITHUB_*` variables faked) against `examples/flaky` and check
the artefact files, the job summary and the exit status. They skip under
`-short` or without `bash`, `jq`, `tar` or `go`. The `uses:` steps are not run
locally. `TestInstallRef` runs `install_test.sh`, which checks `install.sh`'s
ref handling offline (a local bare repository, a stand-in `go`): `bash install_test.sh`
on its own, or `bash install_test.sh mutants` to plant one wrong version per
guard and require the suite to fail on each. The Go test bounds its run
(`installTestTimeout`, 2 minutes): a fetch that hangs fails the test instead
of hanging the package, which `TestInstallRefHungFetch` checks with a stand-in
`git` that never answers.

## CLI changes wanted

None are required. Two would simplify the scripts:

- a `mangosim exec` summary mode that prints the non-passing tests as JSON, so
  `collect.sh` need not read every report;
- a per-run `MANGOSIM_OUT` that is honoured by the report location in `go test`
  output, so the "newer than the start marker" filter is not needed.
