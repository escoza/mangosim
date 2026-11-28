<!-- doccheck: start=module -->
# Reading the results

By the end of this chapter you can look at what `mangosim` printed after a seed sweep, say which seeds failed and why, find the lines in the trace that show it, and know which command to run next. The example is the buggy payment service from the [quickstart](../quickstart.md): a sweep of 50 seeds, 13 of them failing.

The output is copied from one recorded run and trimmed with `...`. Your paths and timings differ.

## The summary block

When the sweep ends, `mangosim` prints one block per test. This block is the part to read:

```text
mangosim: results in mangosim-out
  httpretry-buggy          50 seeds 1:50  13 violating  0 inconclusive  0 errored  3.4s
    seeds where each fault hit during the workload (of 50): partition 38 (held traffic 38, dropped traffic 0), message lost 0, kill 50, power loss 0, disk error 0; ...
    seed 2: at-most-once: effect "c1-pay-2" applied 4 times (n0.0@1.412216504s, ...)
      replay: cd /home/you/mangosim && MANGOSIM_REPLAY=/home/you/mangosim/mangosim-out/httpretry-buggy/fail/2/trace.txt go test ./examples/httpretry -run '^TestIdempotencyDemoBug$' -count=1
      view:   mangosim view mangosim-out/httpretry-buggy/fail/2/trace.txt
    ...
```

The run exits with code 1 when any seed is violating, inconclusive or errored.

## The three counts

- **Violating:** a check you wrote failed. The line under the seed says which check and what it saw.
- **Inconclusive:** no check failed, but a check could not decide. This is never a pass, and it fails the run.
- **Errored:** the seed produced no verdict, for example a timeout.

Zero in all three is a pass only if the faults really happened. The fault line, second in the block, counts the seeds where each fault hit while the service was working. A fault with a count of 0 was never tried. Each count is defined in [reading the results](../writing-tests.md#reading-the-results).

## The two commands under each seed

Every failing seed prints a `replay:` command and a `view:` command. They are the next chapters: [replay](05-replay.md) re-runs the seed and checks that it fails the same way, and [view](07-view.md) draws the trace as a web page. Only failing seeds get a directory, `mangosim-out/<test>/fail/<seed>/`, with `trace.txt`, `report.txt` and `faults.json`. A re-run of the same test replaces it.

## Find the lines in the trace

The violation names an effect, `c1-pay-2`. Search the trace for it:

<!-- doccheck: not run: reads the trace that the quickstart sweep leaves in mangosim-out; output copied from a recorded run -->
```sh
grep -n "c1-pay-2" mangosim-out/httpretry-buggy/fail/2/trace.txt
```

```text
137:1.412216504 n0.0  | EV effect id=c1-pay-2
138:1.412882266 n0.0  | EV effect id=c1-pay-2
139:1.414110612 n0.0  | EV effect id=c1-pay-2
140:1.417784050 n0.0  | EV effect id=c1-pay-2
153:2.019843780 n1.0  | EV ack id=c1-pay-2
```

The number on the left is virtual time in seconds, not wall-clock time. `n0.0` is node 0 in its first life; after a restart its lines read `n0.1`. `EV` lines are events the service emitted. The server charged the same key four times within 6 ms.

## Why: the lines above it

Other line kinds give the cause. `sim` lines record what the simulator planned, and `net` lines record what the network did:

```text
0.000000000 sim   plan partition [1] 285.701873ms..1.377948104s
1.281739395 net   held FIN n1->n0 by partition until 1.377948104s
1.382216504 net   conn=7 deliver 144B 008bef96 to n0.0
1.382882266 net   conn=6 deliver 144B 008bef96 to n0.0
```

A partition cut node 1 off. Its client retried the same payment on several connections, and when the partition healed, four copies of one 144-byte request (the same hash, `008bef96`) arrived together. Read the trace from the violation backwards until you find the fault that started it.

## What a `mangosim exec` run prints instead

A `go test -exec 'mangosim exec'` run prints a roll-up per test, not per seed. Each test falls in a class, for example `flaky` (it fails on some seeds and passes on others), with its failing seeds and one replay command:

```text
mangosim exec: go.escoza.com/mangosim/examples/flaky: 1 tests x seeds 1:200 (faults none): 1 flaky
mangosim exec:   flaky         TestFetch failing seeds [91 106 131]: 3 of 200 seeds fail
mangosim exec:     replay: mangosim replay /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt
```

The traces are under `mangosim-out/exec/`, with a `report.md` beside them. The classes and the exit codes are in the reference.

Next: [replaying a failing seed](05-replay.md).

Reference: [the trace](../concepts.md#the-trace), [reading the results](../writing-tests.md#reading-the-results), [exec classes](../exec.md#classes), [exec exit codes](../exec.md#exit-codes), [where the exec report is](../exec.md#where-the-report-is).
