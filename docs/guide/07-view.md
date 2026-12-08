<!-- doccheck: start=module -->
# Viewing a trace

By the end of this chapter you will have a single HTML file that draws a failing run: one lane per node, the network traffic between them, and the faults, with a link from each mark to its line in the trace. `mangosim view` works on a trace from any of the three entry points.

The example is seed 6 of the buggy payment service from [reading the results](04-reading-results.md). The output is copied from one recorded run, with the checkout shown as `/home/you/mangosim`.

## Write the page

Copy the `view:` line printed under the failing seed:

<!-- doccheck: not run: needs the trace that the quickstart sweep writes; output copied from a recorded run -->
```sh
mangosim view mangosim-out/httpretry-buggy/fail/6/trace.txt
```

```text
wrote mangosim-out/httpretry-buggy/fail/6/trace.html (44579 bytes, 213 trace lines)
```

Exit code 0. The page is written beside the trace. `-o` chooses another path. Your byte count depends on the path, so expect a different number.

Open the file in a browser. It is one self-contained HTML file, so you can attach it to a bug report.

## What the page shows

- **Lanes.** One per node.
- **Network.** TCP segments are drawn as rungs between the lanes.
- **Faults.** The faults of the run are drawn.
- **Events.** Every `EV` line the service wrote with `mangosim.Event` is a small mark in its node's lane, one colour per event kind, whatever else the line says (an event whose text ends in `refused` is the service's own event, not an injected fault). Above the timeline there is one checkbox per kind, with its colour and its count of lines. With more than 12 kinds the checkboxes give way to a text filter.
- **Assertions.** A `VIOLATION ...` line printed by the service is a red mark.
- **Output.** Any other line the service printed is a small grey mark. The "output" checkbox is on when the trace has no `EV` line, so a service that has not adopted events still shows where it printed. When many lines of one node fall close together in virtual time they draw as one mark, standing for the first of them; the tooltip says how many lines it holds.
- **Links.** A click on a mark goes to its trace line, so you can read the lines around it.
- **The run's own verdict.** When the `faults.json` that the sweep wrote sits beside the trace, the page lists every violation the run recorded, marked `run`, next to the ones the viewer finds itself (marked `view`). A click on one shows the trace lines it is about, such as all the lines of an effect that was applied more than once, and the faults just before it. A violation with no line in the trace says so. Without that file the page says there is no run record and shows only its own check. For an exec trace there is no `faults.json` with a verdict: the verdict is the test binary's own output in the trace, every `--- FAIL: <test>` line and `panic:` line it printed is a `run` hit, linked to the test's output lines, and an output with neither reads as an inconclusive run record, never a clean run.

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
wrote mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.html (30828 bytes, 8 trace lines)
```

## What it does not draw

The invariant boxes at the top come from the built-in raft checks only. For a trace with no raft events the page says `NOT CHECKED: no raft events in this trace`. That is not a pass. Your own checks are not drawn: their violations are in `report.txt` and in the trace lines, so use [reading the results](04-reading-results.md) for them. For an exec trace the page draws what the test binary printed — its `--- FAIL` and `panic:` lines are `run` hits — but when its output holds neither, the run record reads inconclusive (never a clean run: exec writes a trace only for a run that did not pass), and `mangosim exec`'s own class for the run is in its report, not in the trace.

## When it refuses

- A trace written by another trace version is refused, exit code 1.
- If `-o` points at the input trace, it refuses to overwrite it, exit code 2.

Next: [clean sweeps](08-clean-sweeps.md). For the next failing seed, go back to [reading the results](04-reading-results.md).

Reference: [`mangosim view`](../cli.md#mangosim-view), [view the trace](../quickstart.md#5-view-the-trace), [the trace](../concepts.md#the-trace).
