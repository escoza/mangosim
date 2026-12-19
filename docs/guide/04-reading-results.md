<!-- doccheck: start=module -->
# Reading the results

By the end of this chapter you can look at what `mangosim` printed after a seed sweep, say which seeds failed and why, find the lines in the trace that show it, and know which command to run next. The example is the buggy payment service from the [quickstart](../quickstart.md): a sweep of 50 seeds, 22 of them failing.

The output is copied from one recorded run and trimmed with `...`. Your paths and timings differ.

## The summary block

When the sweep ends, `mangosim` prints one block per test. This block is the part to read:

```text
mangosim: results in mangosim-out
  httpretry-buggy          50 seeds 1:50  22 violating  0 inconclusive  0 errored  2.5s
    seeds where each fault hit during the workload (of 50): partition 43 (held traffic 43, dropped traffic 0), message lost 0, kill 50, power loss 0, disk error 0; ...
    ...
    seed 6: at-most-once: effect "c1-pay-3" applied 4 times (n0.0@1.307025419s, ...)
      replay: cd /home/you/mangosim && MANGOSIM_REPLAY=/home/you/mangosim/mangosim-out/httpretry-buggy/fail/6/trace.txt go test ./examples/httpretry -run '^TestIdempotencyDemoBug$' -count=1
      view:   mangosim view mangosim-out/httpretry-buggy/fail/6/trace.txt
    ...
```

The run exits with code 1 when any seed is violating, inconclusive or errored.

The block details only the first five failing seeds of a test, the lowest seed numbers, and cuts its inconclusive and errored lists at five the same way; the rest are one line, `... and 17 more under mangosim-out/httpretry-buggy/fail/`. Every violating or inconclusive seed has its own directory there all the same (an errored seed has none; its detail is in `summary.jsonl`), so to see another seed open its `report.txt`, replay it ([the next chapter](05-replay.md)), or run it alone (`mangosim test . -run '^TestIdempotencyDemoBug$' -seeds 21:21`).

## The three counts

- **Violating:** a check you wrote failed. The line under the seed says which check and what it saw.
- **Inconclusive:** no check failed, but a check could not decide. This is never a pass, and it fails the run.
- **Errored:** the seed produced no verdict, for example a timeout.

Zero in all three is a pass only if the faults really happened. The fault line, second in the block, counts the seeds where each fault hit while the service was working. A fault with a count of 0 was never tried. Each count is defined in [reading the results](../writing-tests.md#reading-the-results).

## The two commands under each seed

Every failing seed prints a `replay:` command and a `view:` command. They are the next chapters: [replay](05-replay.md) re-runs the seed and checks that it fails the same way, and [view](07-view.md) draws the trace as a web page. Only failing seeds get a directory, `mangosim-out/<test>/fail/<seed>/`, with `trace.txt`, `report.txt` and `faults.json`. A re-run of the same test replaces it.

## Find the lines in the trace

The violation names an effect, `c1-pay-3`. Search the trace for it:

<!-- doccheck: not run: reads the trace that the quickstart sweep leaves in mangosim-out; output copied from a recorded run -->
```sh
grep -n "c1-pay-3" mangosim-out/httpretry-buggy/fail/6/trace.txt
```

```text
123:1.307025419 n0.0  | EV effect id=c1-pay-3
124:1.309824085 n0.0  | EV effect id=c1-pay-3
125:1.310142821 n0.0  | EV effect id=c1-pay-3
126:1.310425777 n0.0  | EV effect id=c1-pay-3
162:1.463720434 n1.0  | EV ack id=c1-pay-3
```

The number on the left is virtual time in seconds, not wall-clock time. `n0.0` is node 0 in its first life; after a restart its lines read `n0.1`. `EV` lines are events the service emitted. The server charged the same key four times within 4 ms.

## Why: the lines above it

Other line kinds give the cause. `sim` lines record what the simulator planned, and `net` lines record what the network did:

```text
0.000000000 sim   plan partition [0] 427.273608ms..1.272026121s
0.436767957 net   held SYN n1->n0 by partition until 1.272026121s
0.436767957 n1.0  dial n0:8080 conn=8 fd=7 syn@1.273737682s
1.277025419 net   conn=9 deliver 144B af1487a2 to n0.0
1.279824085 net   conn=8 deliver 144B af1487a2 to n0.0
```

A partition cut node 0, the server, off. Client 1 retried the same payment on several connections, and when the partition healed, four copies of one 144-byte request (the same hash, `af1487a2`) arrived together. Read the trace from the violation backwards until you find the fault that started it.

## What a `mangosim exec` run prints instead

A `go test -exec 'mangosim exec'` run prints a roll-up per test, not per seed. Each test falls in a class, for example `flaky` (it fails on some seeds and passes on others), with its failing seeds and one replay command:

```text
mangosim exec: go.escoza.com/mangosim/examples/flaky: 1 tests x seeds 1:200 (faults none): 1 flaky
mangosim exec:   flaky         TestFetch failing seeds [91 106 131]: 3 of 200 seeds fail
mangosim exec:     replay: mangosim replay /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt
mangosim exec:     view:   mangosim view /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt
```

The traces are under `mangosim-out/exec/`, with a `report.md` beside them. The classes and the exit codes are in the reference.

Next: [replaying a failing seed](05-replay.md).

Reference: [the trace](../concepts.md#the-trace), [reading the results](../writing-tests.md#reading-the-results), [exec classes](../exec.md#classes), [exec exit codes](../exec.md#exit-codes), [where the exec report is](../exec.md#where-the-report-is).
