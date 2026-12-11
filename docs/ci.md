# Run mangosim in GitHub Actions

Run your existing Go tests under `mangosim exec` on every push, with one workflow file. The commands are the ones [exec.md](exec.md) explains; this page only puts them in a job. The shell lines of the workflow below (its `run:` steps) were run as written on Linux (amd64), not on a GitHub runner, with Go 1.27.3 from go.dev and mangosim v0.2.1 from the module proxy, with `./...` standing for the package `examples/flaky` of this repository. Its `uses:` steps are each action's documented inputs. Timings and paths differ between machines.

## The workflow

Save this as `.github/workflows/mangosim.yml` in your repository:

```
name: mangosim
on: [push, pull_request]
permissions:
  contents: read

jobs:
  mangosim:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
      - uses: actions/setup-go@v7
        with:
          go-version-file: go.mod # its toolchain line, else its go line
      - name: Install mangosim
        run: go install go.escoza.com/mangosim/cmd/mangosim@latest
      - name: go test under mangosim
        env:
          MANGOSIM_SEEDS: '1:20' # seeds per test, both ends included; quote the range
          MANGOSIM_J: '2' # guests at once; the default is 1
        run: |
          eval "$(mangosim env)"
          go test -count=1 -timeout 0 -exec 'mangosim exec' ./...
      - name: Upload reports and traces
        if: failure()
        uses: actions/upload-artifact@v7
        with:
          name: mangosim-out
          path: mangosim-out/
```

What each step does:

- **Go version.** `actions/setup-go` reads your `go.mod`: its `toolchain` line when it has one, else its `go` line. mangosim needs Go 1.26 or newer. Keep the version fixed, because the toolchain is part of the build: a different Go gives different failing seeds ([platforms and Go versions](compatibility.md#platforms-and-go-versions)).
- **Install.** `go install` puts `mangosim` in `$GOPATH/bin`, which `actions/setup-go` adds to `PATH`, so the next step finds it. `@latest` is the newest release. Once a run passes, pin the release: replace `@latest` with a release tag, such as `@v0.2.1` (the newest release when this page was written; the [releases page](https://github.com/escoza/mangosim/releases) lists them). A new release is a new build of the simulator: it can fail other seeds, and a trace it did not record does not replay byte for byte ([file formats](compatibility.md#file-formats)).
- **The run.** The next section explains its two lines.
- **The upload.** `if: failure()` runs the step only when an earlier step failed, and uploads what is inside `mangosim-out/`: the reports, the traces and the test binary of that run. A passing run uploads nothing.

The run step works in the repository root, where `go.mod` is: `mangosim env` reads the module around the working directory. If your module lives in a subdirectory, set `working-directory:` on the run step.

## One step for `mangosim env` and `go test`

Each `run:` is a new shell. `eval "$(mangosim env)"` sets `GOOS=wasip1`, `GOARCH=wasm` and the `GOFLAGS` that build with mangosim's standard-library overlays, for that shell only. So the `eval` and the `go test` that needs it are two lines of one step, and every other step (the install above, a linter, your normal `go test`) runs with the usual settings. In two steps it fails: the second builds a test binary for the runner's own system, and `mangosim exec` stops with `not a wasm module; build with GOOS=wasip1 GOARCH=wasm`.

About two flags of the `go test` line ([exec.md](exec.md#synopsis)):

- `-timeout 0` turns off `go test`'s own limit on the whole package run (10 minutes by default), which tests multiplied by seeds can outgrow. `MANGOSIM_TIMEOUT` bounds each (test, seed) instead.
- `-count=1` turns off `go test`'s cache of test results (`go help test` names it as the way to do that). Under `mangosim exec` it makes no difference: `go test` saves a result only from the test log that the test binary writes, and it asks for that log only when it runs the binary itself, not through `-exec`, so there is no result to reuse with or without the flag. The line keeps it because it is the line [exec.md](exec.md#synopsis) shows.

## Choosing packages

Start with the packages that pass under mangosim on your machine. To see which ones do, run the step's two lines there, once per package. A package that passes ends with `ok`. Any other package ends with `FAIL` and `mangosim exec:` lines that name each test and its class: `flaky` fails on some seeds and passes on others, `stable-fail` fails on every seed, `unsupported` made a call the simulator does not implement, and `inconclusive` reached no verdict (a skipped test, for one). The classes and what to do about each are in [classes](exec.md#classes), [limits of exec mode](exec.md#limits-of-exec-mode) and [troubleshooting](troubleshooting.md).

Then name those packages in the `go test` line, in place of `./...`. One package that does not pass fails the job, so add the others as they come to pass.

## Settings that matter in CI

Each name here is a row of [the settings table](exec.md#the-settings-you-will-use), which has the rest. Set them in the step's `env:`, as the workflow does.

- [`MANGOSIM_SEEDS`](exec.md#the-settings-you-will-use): the seed range per test, `a:b`, both ends included. The default is `1:5`. Every seed re-runs every test.
- [`MANGOSIM_J`](exec.md#the-settings-you-will-use): how many guests run at once. The default is `1`. Each guest is a simulated machine in memory, so raise it only as far as the runner's memory allows.
- [`MANGOSIM_TIMEOUT`](exec.md#the-settings-you-will-use): the wall-clock limit per (test, seed), a Go duration such as `60s` (the default). A test runs slower under the simulator than natively, so a `timeout` here means too slow for this limit, not a hang.
- [`MANGOSIM_FLAKY_OK`](exec.md#the-settings-you-will-use): `1` lets a `flaky` test leave the job green. The report still lists it.
- [`MANGOSIM_FAULTS`](exec.md#the-settings-you-will-use): the fault profile ([faults](exec.md#faults)). The default, `none`, injects nothing.
- [`MANGOSIM_FAULT_SURFACED_OK`](exec.md#the-settings-you-will-use): `1` excuses a test that failed only on an injected error its own check reported. It needs a fault profile: `1` is refused with `MANGOSIM_FAULTS=none`.

## When it fails

When every package passes, the step's log holds one `ok` line per package, and the job is green:

```text
ok  	go.escoza.com/mangosim/examples/flaky	1.948s
```

Otherwise the log ends with the `mangosim exec:` summary and `go test`'s `FAIL`. Here is the end of the step on `examples/flaky`, with `MANGOSIM_SEEDS=1:200` and the paths cut:

```text
=== RUN   TestFetch
    flaky_test.go:19: Fetch: flaky: backend timed out
--- FAIL: TestFetch (0.05s)
mangosim exec: go.escoza.com/mangosim/examples/flaky: 3 tests x seeds 1:200 (faults none): 1 flaky, 2 stable-pass
mangosim exec:   flaky         TestFetch failing seeds [91 106 131]: 3 of 200 seeds fail
mangosim exec:     replay: mangosim replay .../mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt
mangosim exec:     view:   mangosim view .../mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt
mangosim exec: unsupported: 0
mangosim exec: report .../mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/report.md
FAIL
FAIL	go.escoza.com/mangosim/examples/flaky	3.208s
FAIL
```

What to know:

- **The exit code.** The job fails with `go test`'s own 1, whatever `mangosim exec` exited with (1, 2 or 3). Its code is in the header line of `report.md`, which ends `... exit 1` here ([terminal output](exec.md#terminal-output)). Read the summary, not only the `FAIL`: exit 3 means no test failed, but one was `inconclusive` or `unsupported`, and that is not a pass ([exit codes](exec.md#exit-codes)).
- **Where the files are.** On the runner, in `mangosim-out/exec/<package import path>/` at the module root: `report.md`, with one row per test and its failing seeds; `<test>/<seed>/trace.txt`, one trace per failing (test, seed); and `test-<12 hex>.wasm`, a copy of the test binary, which the replay runs ([where the report is](exec.md#where-the-report-is)). The upload takes what is inside `mangosim-out/`, so the zip holds `exec/<package import path>/...` and no `mangosim-out` directory of its own.
- **How to get them.** On the run's page, the job's artifact is `mangosim-out`. Download the zip.

To replay a failure on your machine:

1. Check out the commit the job ran on.
2. Install the release the workflow installed (the same `go install` line), and use the Go version the workflow used. A trace replays only on the build that recorded it.
3. Unzip the artifact into a new directory named `mangosim-out` outside the checkout, for example `unzip ~/Downloads/mangosim-out.zip -d ~/mangosim-out`. The zip's path is wherever the browser saved it.
4. In the directory that holds `go.mod`, run the `replay:` line of the log with two changes: `-wasm` names the test binary that lies beside the traces in the artifact, because the path recorded for it was the runner's, and the trace's path points at the unzipped copy: `mangosim replay -wasm ~/mangosim-out/exec/<package import path>/test-*.wasm ~/mangosim-out/exec/<package import path>/<Test>/<seed>/trace.txt`. The package, the test and the seed are those of the log's line; `test-*.wasm` is the directory's one `.wasm` file.

Why a directory outside the checkout: `mangosim replay` refuses a trace that lies inside the package directory, which `mangosim exec` copies onto the simulated disk, unless the trace is under a directory named `mangosim-out` ([a replay is refused](troubleshooting.md#a-replay-is-refused)). The module root's own `mangosim-out/` is such a directory, so `unzip ~/Downloads/mangosim-out.zip -d mangosim-out` there works as well: drop `~/` from both paths of the line. The zip holds no `.gitignore` (the upload leaves hidden files out), so `git status` then lists the directory.

A replay that reproduces the failure prints `identical trace` and `class fail`, and exits 1. That is the expected outcome of replaying a failing seed ([replay](exec.md#replay)). Exit 3 says the trace differs now, and exit 2 that the replay was refused ([a replay is refused](troubleshooting.md#a-replay-is-refused)).

## Cost

Every seed re-runs every test in a fresh guest, so the time of the step grows with the number of seeds and of tests. To size a seed range to your CI budget: run one seed (`MANGOSIM_SEEDS=1:1`), time the step, and multiply by the seeds you want. One seed includes the builds, so the product is an upper bound. `MANGOSIM_J` runs that many guests at once and shortens the step when the runner has cores and memory to spare.

A fresh runner also pays for the first build of Go's standard library for wasip1 and for the simulator's compile of each test binary ([the first run is slow](troubleshooting.md#the-first-run-is-slow)). Give the job a `timeout-minutes` you can afford: GitHub cancels a job after 360 minutes when the workflow sets none.
