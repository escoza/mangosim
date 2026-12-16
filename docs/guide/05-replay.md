<!-- doccheck: start=module -->
# Replaying a failing seed

By the end of this chapter you can run a failing seed again and know whether it reproduced: the re-run produces the same trace byte for byte and fails the same way. You will also know which of the three entry points can be replayed, and what a replay cannot do yet.

The example is seed 6 of the buggy payment service from [reading the results](04-reading-results.md). The output is copied from one recorded run, with the checkout shown as `/home/you/mangosim`.

## Run the `replay:` line

Copy the `replay:` line printed under the seed, and run it:

<!-- doccheck: not run: needs the trace that the quickstart sweep writes; output copied from a recorded run -->
```sh
cd /home/you/mangosim && MANGOSIM_REPLAY=/home/you/mangosim/mangosim-out/httpretry-buggy/fail/6/trace.txt go test ./examples/httpretry -run '^TestIdempotencyDemoBug$' -count=1
```

```text
--- FAIL: TestIdempotencyDemoBug (0.64s)
    httpretry_test.go:141: mangosim: replay of seed 6 reproduces /home/you/mangosim/mangosim-out/httpretry-buggy/fail/6/trace.txt exactly (trace sha256 20a6b21c32ab5e3c3ab0a02fca7216fdf86bc451527771ac2ad32a5cc019d20e, 213 lines)
    httpretry_test.go:141: mangosim: replay REPRODUCED the failure: seed 6 is byte-identical to the recording and violates, as it did then (the expected outcome of replaying a failing seed; go test reports it as FAIL):
          at-most-once: effect "c1-pay-3" applied 4 times (n0.0@1.307025419s, n0.0@1.309824085s, n0.0@1.310142821s, n0.0@1.310425777s)
FAIL
FAIL	go.escoza.com/mangosim/examples/httpretry	0.640s
FAIL
```

Exit code 1. A successful replay fails the test again; that is the point. Look for "reproduces ... exactly": the same sha256 as the recording means the same run.

## The shorter form

`mangosim replay` takes the trace file and runs the same line for you:

<!-- doccheck: not run: needs the trace that the quickstart sweep writes; output copied from a recorded run -->
```sh
mangosim replay mangosim-out/httpretry-buggy/fail/6/trace.txt
```

It prints the line it runs, then the same test output, and ends with `mangosim replay: identical-violating (exit 1)`. If the recorded line cannot be run from where you are, it says the trace was written by a `sim.Run` scenario, whose replay is its `go test` command, and that it cannot be run from here. Run it from the checkout.

## What the result means

- **Reproduces exactly, REPRODUCED:** the run is the recorded run. Exit code 1 for a failing seed, 0 for a clean one.
- **DIFFERS, NOT REPRODUCED:** the re-run produced another trace. Exit code 3.
- **Refused:** the trace was written by another build of your service, so the seed no longer applies. Exit code 2.

`go test` can only exit 0 or 1, so a refused `go test` replay exits 1, like a reproduced failure: read the message to tell them apart.

A different host or Go version only warns, unless you pass `-strict-host`. The causes and the fixes are in [a replay is refused](../troubleshooting.md#a-replay-is-refused).

## After you fix the bug

A fixed bug is a new build, so the old trace is refused. That is how you know the old seed no longer applies. Keep a scenario and the seed range that failed, not the trace file. See [fixing a bug and keeping the seed](../writing-tests.md#fixing-a-bug-and-keeping-the-seed).

## Add log lines to a failing seed

A trace replays only the test binary that wrote it, so a print you add later never shows up in a replay. Run the seed again instead:

1. Add your prints.
2. Run the same `go test` command as before, with the same settings and `MANGOSIM_SEEDS` set to the failing seed alone, such as `MANGOSIM_SEEDS=7:7`.
3. Check that the seed still fails with the same message before you trust the new lines.

If you no longer have the settings, they are in the trace. When `mangosim replay` finds no test binary that matches an `exec` trace, its refusal ends with the whole command:

```text
to run this seed again with the code as it is now: cd /home/you/mangosim/examples/crashkv && MANGOSIM_FAULTS=disk MANGOSIM_FAULT_RATE=1 MANGOSIM_TIMEOUT=1m0s MANGOSIM_VIRTUAL_LIMIT=1h0m0s MANGOSIM_WATCHDOG=0s MANGOSIM_FS=ext4 MANGOSIM_DEMO_BUG=nosync ZONEINFO=/home/you/sdk/go/lib/time/zoneinfo.zip MANGOSIM_SEEDS=1:1 go test -count=1 -exec 'mangosim exec' -run '^TestCrashKV$' .
```

Paste it into a shell where you ran `eval "$(mangosim env)"`.

Print to stderr, not to a file. Disk faults are drawn per disk operation, so writing a log file moves every later fault: in one small test, 19 of 69 failing seeds still failed with a log file, and 69 of 69 with prints to stderr. In a large program even a print can change the run: on a 3-server cluster, 12 of 13 failing seeds still failed with the same message, and 5 of 27 passing seeds started to fail.

## Which entry points can be replayed

| Entry point | Replay today |
|---|---|
| `mangosim test` (`sim.Run` scenarios) | Yes. The `replay:` line, or `mangosim replay <trace>`. |
| `go test -exec 'mangosim exec'` | Yes. `mangosim replay <trace>`. |
| Raft target (`mangosim raftsim`, `mangosim sweep`) | Yes. `mangosim replay`, and `-from`, `-at` and `-branch` to resume or fork. |
| Other registered targets | No. `mangosim replay` says the target has no replay yet. |

For an exec trace, `mangosim replay` re-runs the one test with the seed and the settings the trace records:

<!-- doccheck: not run: needs the trace that the exec run in exec.md writes; output copied from a recorded run -->
```sh
mangosim replay mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt
```

```text
mangosim replay: exec:TestFetch seed 91: identical trace 337e211766bd2d20fcf17e43a2fefa08b2ccf690791b555063c9eb3fea34e8af; class fail
```

Exit code 1.

The replay needs the run's test binary: the copy the exec out directory keeps beside the trace, or the path the trace header records. When both are gone, it builds the binary again instead of refusing: it runs `go test -count=1 -vet=off -exec '<mangosim> exec-copy' .` in the package directory it would mount (each existing one, the recorded directory first), under the environment `mangosim env` leaves in force there — with none, what `mangosim env` computes by default (with the `sched` set, or without the compat overlays, when the trace records that) — and replays only when the new bytes' sha256 is the trace's `guest_sha256`:

The output (copied from a recorded run; it needs a trace whose out directory is gone):

```text
no saved test binary matches; rebuilding it in /home/you/mangosim/examples/crashkv
rebuilt the test binary from /home/you/mangosim/examples/crashkv: its sha256 matches the trace
mangosim replay: exec:TestCrashKV seed 6: identical trace 337e211766bd2d20fcf17e43a2fefa08b2ccf690791b555063c9eb3fea34e8af; class fail
```

A build whose sha256 differs — you changed the code since the recording — still refuses, exit 2, with every binary and build it tried, and the refusal then names what to check: the trace's commit, the Go version, and the build flags (a recording made with `-tags` or other flags rebuilds to the same bytes only with those flags in `GOFLAGS`, as `eval "$(mangosim env)"` keeps them). A build that fails is refused with its first error line. `-no-build` (`mangosim replay`, `mangosim shrink -exec`, `mangosim report`) turns the rebuild off and refuses as before it existed.

## Resuming and forking: raft only

`-from`, `-at` and `-branch` resume a run from a snapshot and fork it. They work on raft traces only. On a `mangosim test` or an exec trace they are refused, with exit code 2:

<!-- doccheck: not run: refusal printed by a recorded run on the trace above -->
```sh
mangosim replay -from mangosim-out/httpretry-buggy/fail/6/trace.txt -at 1s
```

```text
mangosim replay -from: mangosim-out/httpretry-buggy/fail/6/trace.txt is a sim:httpretry-buggy trace; -from resumes raft traces only (sim: and exec: traces are replayed by their own commands, and have no snapshot yet)
```

Next: [shrinking a failing seed](06-shrink.md).

Reference: [replay](../concepts.md#replay), [resuming and forking a run](../concepts.md#resuming-and-forking-a-run), [`mangosim replay`](../cli.md#mangosim-replay), [a replay is refused](../troubleshooting.md#a-replay-is-refused), [exec: replay](../exec.md#replay).
