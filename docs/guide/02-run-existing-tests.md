<!-- doccheck: start=module -->
# Run your existing tests under the simulator

At the end of this chapter you will have run the `go test` suite of a Go package under the simulator on many seeds. You will know which tests pass on every seed and which fail on only some, and you will have replayed one failing seed exactly. You change no test code.

## Try it on the example

The example is `examples/flaky` in a checkout of this repository. Install `mangosim` first, as in the [quick start](../quickstart.md#1-install):

```sh doccheck
go install ./cmd/mangosim
bin="$(go env GOBIN)"; export PATH="${bin:-$(go env GOPATH)/bin}:$PATH"
```

Then point `go` at the simulator, and run the tests with `mangosim exec` as the program that executes them:

```sh doccheck
eval "$(mangosim env)"
```

```sh doccheck
go test -exec 'mangosim exec' ./examples/flaky
```

```text
ok  	go.escoza.com/mangosim/examples/flaky	3.638s
```

Exit code 0. Your time will differ. Forget the `eval` and the run stops with `not a wasm module; build with GOOS=wasip1 GOARCH=wasm, for example eval "$(mangosim env)"`.

## What the two commands did

`mangosim env` prints `export` lines for the stock `go` command, so that a test binary is built for the simulator. They apply to this module in this shell only. To go back to native builds, open a new shell.

`-exec 'mangosim exec'` hands each package's test binary to the simulator, which runs every test once per seed. A seed is one number that decides what varies from run to run: I/O delays, random values, faults, and which process goes next when several could. The same seed is the same run. It does not choose the order of goroutines inside a process unless you build with the `sched` set, so a pass over many seeds is not a pass over many goroutine orders ([schedule exploration](../concepts.md#schedule-exploration)).

## Run more seeds

A package passing on the default seeds says little. The settings are environment variables; [the settings you will use](../exec.md#the-settings-you-will-use) lists them. Your own variables do not reach the test, and nothing warns you: a test that reads `MY_MODE` sees it empty ([the guest's environment](../exec.md#the-guests-disk-and-environment)). To switch a variant, read `MANGOSIM_DEMO_BUG` in the test. The setting that matters here is the seed range. This one runs a single test of the example on 200 seeds:

<!-- doccheck: not run: about 20 s, and its seeds are recorded in exec.md -->
```sh
MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec 'mangosim exec' -run '^TestFetch$' ./examples/flaky
```

`-count=1` stops `go test` from caching the result. `-timeout 0` turns off the limit of `go test` on the whole run, which would otherwise kill a long sweep without a summary ([why](../troubleshooting.md#go-test-kills-the-run-ran-too-long)). Use both on your own suite.

```text
=== RUN   TestFetch
    flaky_test.go:19: Fetch: flaky: backend timed out
--- FAIL: TestFetch (0.05s)
mangosim exec: go.escoza.com/mangosim/examples/flaky: 1 tests x seeds 1:200 (faults none): 1 flaky
mangosim exec:   flaky         TestFetch failing seeds [91 106 131]: 3 of 200 seeds fail
mangosim exec:     replay: mangosim replay /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt
mangosim exec:     view:   mangosim view /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt
mangosim exec: unsupported: 0
mangosim exec: report /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/report.md
FAIL
FAIL	go.escoza.com/mangosim/examples/flaky	18.606s
FAIL
```

Exit code 1. Your paths and times will differ; the seeds should not.

## Read the output

The `=== RUN` and `--- FAIL` lines are the test's own output from the first failing seed. They are not the summary.

The `mangosim exec:` lines are the summary. The first says what ran and gives a verdict per test: here `1 flaky`, a test that passed on some seeds and failed on others. The second lists the failing seeds. `unsupported: 0` counts tests that could not run under the simulator at all. `report` names a file with the full table.

Every verdict is one of a fixed set of classes: [classes](../exec.md#classes).

A test that fails on every seed may have hit a limit of the simulator, or a real bug that plain Go shows only once in many runs. To find out which, run the test natively. With faults off, the summary prints the command:

```text
mangosim exec:     native: cd /home/you/mymod/pkg/store && env -u GOOS -u GOARCH -u GOFLAGS go test -count=300 -timeout 0 -run '^TestStoreOpen$' .
```

Or set [`MANGOSIM_NATIVE=300`](../exec.md#experimental-settings), and `mangosim exec` runs it for you, for at most 2 minutes per test, and prints `native: failed 0 of 300 runs`. No failure in 300 runs doesn't prove the bug can't happen natively: see [troubleshooting](../troubleshooting.md#a-test-passes-natively-but-stable-fails-under-mangosim-exec).

## Replay a failing seed

Copy the `replay:` line of the summary:

<!-- doccheck: not run: reads the trace of the 200-seed run above -->
```sh
mangosim replay mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt
```

```text
mangosim replay: exec:TestFetch seed 91: identical trace 337e211766bd2d20fcf17e43a2fefa08b2ccf690791b555063c9eb3fea34e8af; class fail
```

Exit code 1, and that is the right answer: the seed fails again, and "identical trace" says the re-run matched the recording event for event. It is instant, and it does not depend on your shell. `mangosim-out/` lands in your module root; it holds the traces and the reports ([where the report is](../exec.md#where-the-report-is)).

## Your own module

From your module's root, in a shell where you ran the `eval`:

<!-- doccheck: not run: runs the reader's own module -->
```sh
mangosim check ./...
go test -timeout 0 -exec 'mangosim exec' ./...
```

`mangosim check` is experimental. It builds your test binaries for the simulator first, so a build that stops is explained before the tests start. When it exits 0, `go test` reuses its build.

`mangosim exec` supports ordinary `go test` packages. `mangosim test` does not run them: it runs the scenario tests of [chapter 1](01-test-your-service.md). The built-in raft target has its own commands and is not reached this way.

## When the build stops

Under `go test -exec`, a package that does not build prints the compiler's text and `FAIL`. A limit of the simulator and a typo in your code look the same. `mangosim check` tells them apart by its exit code:

| Exit | Meaning |
|---|---|
| 0 | the test binaries build |
| 1 | a compile error that also fails natively, a vet finding, or a pattern that matched nothing: yours to fix |
| 3 | a limit of the simulator: one `mangosim: unsupported:` line per failure, with a link |
| 2 | mangosim could not tell |

To list every failing package, not only the first, with a one-line fix for each:

<!-- doccheck: not run: needs a package that fails to build -->
```sh
mangosim build ./yourpkg
```

To check by hand, build natively; if that passes and the simulated build fails, you have met a limit:

<!-- doccheck: not run: needs the reader's module -->
```sh
env -u GOOS -u GOARCH -u GOFLAGS go build ./...
```

This also drops your own `GOFLAGS`. [When the build fails](../compatibility.md#when-the-build-fails) shows how to keep them.

## When the run fails

`mangosim exec` exits 0 when every test passes on every seed, 1 when a test fails on some or all seeds, and 2 when the runner failed or a setting was refused. Exit 3 is not a pass: no test failed, but some seeds could not decide. Under `go test` all non-zero codes show as `FAIL`, so read the `mangosim exec:` lines. [Exit codes](../exec.md#exit-codes) has the full table.

A test that passes natively and fails on every seed needs a closer look before you set it aside. It may compare times at an exact boundary, or it may hit a real bug that plain Go shows only rarely: [how to tell them apart](../troubleshooting.md#a-test-passes-natively-but-stable-fails-under-mangosim-exec).

Next: [faults](03-faults.md). A store that must survive a power loss has its own test helper: [crash recovery](10-crash-recovery.md).

Reference: [exec](../exec.md), [compatibility](../compatibility.md#what-does-not-run), [mangosim check](../cli.md#mangosim-check-experimental), [troubleshooting](../troubleshooting.md#the-guest-does-not-build-for-wasip1).
