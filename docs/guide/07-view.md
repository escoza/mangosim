<!-- doccheck: start=module -->
# Viewing a trace

By the end of this chapter you will have a single HTML file that draws a failing run: one lane per node, the network traffic between them, and the faults, with a link from each mark to its line in the trace. `mangosim view` works on a trace from any of the three entry points.

The example is seed 2 of the buggy payment service from [reading the results](04-reading-results.md). The output is copied from one recorded run, with the checkout shown as `/home/you/mangosim`.

## Write the page

Copy the `view:` line printed under the failing seed:

<!-- doccheck: not run: needs the trace that the quickstart sweep writes; output copied from a recorded run -->
```sh
mangosim view mangosim-out/httpretry-buggy/fail/2/trace.txt
```

```text
wrote mangosim-out/httpretry-buggy/fail/2/trace.html (36213 bytes, 192 trace lines)
```

Exit code 0. The page is written beside the trace. `-o` chooses another path. Your byte count depends on the path, so expect a different number.

Open the file in a browser. It is one self-contained HTML file, so you can attach it to a bug report.

## What the page shows

- **Lanes.** One per node.
- **Network.** TCP segments are drawn as rungs between the lanes.
- **Faults.** The faults of the run are drawn.
- **Links.** A click on a mark goes to its trace line, so you can read the lines around it.

## Which entry points it supports

`mangosim view` takes any trace. It supports all three entry points today:

| Entry point | View |
|---|---|
| `mangosim test` (`sim.Run` scenarios) | Yes. The `view:` line. |
| `go test -exec 'mangosim exec'` | Yes. Give it the exec trace. |
| Raft target | Yes, and it draws the raft invariant checks. |

For an exec trace the command is the same:

<!-- doccheck: not run: needs the trace that the exec run in exec.md writes; output copied from a recorded run -->
```sh
mangosim view mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt
```

```text
wrote mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.html (25672 bytes, 7 trace lines)
```

## What it does not draw

The invariant boxes at the top come from the built-in raft checks only. For a trace with no raft events the page says `NOT CHECKED: no raft events in this trace`. That is not a pass. Your own checks are not drawn: their violations are in `report.txt` and in the trace lines, so use [reading the results](04-reading-results.md) for them.

## When it refuses

- A trace written by another trace version is refused, exit code 1.
- If `-o` points at the input trace, it refuses to overwrite it, exit code 2.

Next: [clean sweeps](08-clean-sweeps.md). For the next failing seed, go back to [reading the results](04-reading-results.md).

Reference: [`mangosim view`](../cli.md#mangosim-view), [view the trace](../quickstart.md#5-view-the-trace), [the trace](../concepts.md#the-trace).
