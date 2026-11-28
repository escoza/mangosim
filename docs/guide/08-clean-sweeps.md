<!-- doccheck: start=scratch -->
# Clean sweeps

By the end of this chapter you will be able to tell a sweep that found nothing because the service is correct from one that found nothing because the faults never touched it. You will see one bug pass 100 seeds, then fail 23 of 100, and learn which numbers explain the difference. It uses the module from [chapter 1](01-test-your-service.md).

## What clean means

A clean sweep means no violation was reported in the runs that were made. It does not prove the service correct, and it does not say the faults did anything: a kill can land before the client starts. So the summary also counts the seeds in which each fault hit while a guest was working.

## The example

The service is in the checkout, at `sim/testdata/replguest`; you need not write it. A leader (node 0) has two followers and a client. The client writes ten keys and prints `ACK <key>` when the leader answers; a follower prints `APPLIED <key>` on a write.

The bug: the leader forwards each write without waiting and acknowledges at once. Write `repl_test.go`; its check says every acknowledged key reached both followers:

```go
package mine

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/sim"
)

func ackedMeansReplicated(r *sim.Result) []string {
	applied := map[string]bool{}
	for _, l := range r.Lines("APPLIED ") {
		applied[fmt.Sprintf("n%d %s", l.Node, strings.TrimPrefix(l.Text, "APPLIED "))] = true
	}
	var bad []string
	for _, a := range r.Lines("ACK ") {
		key := strings.TrimPrefix(a.Text, "ACK ")
		for _, f := range []int{1, 2} {
			if !applied[fmt.Sprintf("n%d %s", f, key)] {
				bad = append(bad, fmt.Sprintf("%s was acknowledged but never reached n%d", key, f))
			}
		}
	}
	return bad
}

func replicated(fixed bool) sim.Scenario {
	return sim.Scenario{
		Guest: "go.escoza.com/mangosim/sim/testdata/replguest",
		Nodes: 4, // leader, two followers, client
		Stop:  8 * time.Second,
		Args: func(id int) []string {
			a := []string{"-id", fmt.Sprint(id)}
			if fixed {
				a = append(a, "-fixed")
			}
			return a
		},
		Check: []sim.Check{ackedMeansReplicated},
	}
}

func TestReplicatedPartitionsOnly(t *testing.T) {
	s := replicated(false)
	s.Partitions = 1
	sim.Run(t, s)
}

func TestReplicated(t *testing.T) {
	for _, v := range []struct {
		name  string
		fixed bool
	}{{"buggy", false}, {"fixed", true}} {
		t.Run(v.name, func(t *testing.T) {
			s := replicated(v.fixed)
			s.Faults = true
			sim.Run(t, s)
		})
	}
}
```

## A clean result that says little

Run the buggy service with one held partition per seed:

<!-- doccheck: not run: needs the module whose files this page shows as contents, not commands -->
```sh
mangosim test . -run TestReplicatedPartitionsOnly -seeds 1:100 -j 2
```

It exits 0:

```text
  TestReplicatedPartitionsOnly 100 seeds 1:100  0 violating  0 inconclusive  0 errored  2.1s
    seeds where each fault hit during the workload (of 100): partition 100 (held traffic 100, dropped traffic 0), message lost 0, kill 0, power loss 0, disk error 0; fired only outside the workload, not counted: held traffic 1; workload window (first to last line a guest printed) starts 3ms..141ms, ends 1.611s..3.17s
    WARNING: clean, but only 0/100 seeds lost any message or crashed any node during the workload; the faults were mostly no-ops or fired outside it, so this sweep says little about message loss or crashes. Consider PartitionDrops (a partition otherwise only holds segments and delivers them after the heal) and Kills, or Faults: true for the default mix.
```

The warning is the point. The partition held traffic in every seed, but a held write is delivered at the heal, so it was only late. The bug needs a lost message or a crashed node.

## Reading the coverage line

- **`partition N`.** Seeds in which a partition touched traffic, split into `held traffic` and `dropped traffic`.
- **`message lost`.** Seeds in which a segment was lost for good. A dropped segment is resent, so `dropped traffic` above 0 with `message lost 0` is normal.
- **`kill`, `power loss`, `disk error`.** Seeds with that fault. A power loss counts under `power loss` only.
- **`fired only outside the workload`.** Faults that happened before the first or after the last line a guest printed, and are not counted.

## The same bug under the default faults

`Faults: true` adds the default faults: two partitions that drop segments and two kills, never of node 0 ([chapter 3](03-faults.md#faults-the-seed-plans)). Run both variants:

<!-- doccheck: not run: needs the module whose files this page shows as contents, not commands; exits 1 by design -->
```sh
mangosim test . -run 'TestReplicated$' -seeds 1:100 -j 2
```

The buggy leader now fails, and a kill hit most seeds:

```text
  TestReplicated-buggy     100 seeds 1:100  23 violating  0 inconclusive  0 errored  3.6s
    seeds where each fault hit during the workload (of 100): partition 59 (held traffic 58, dropped traffic 10), message lost 0, kill 82, power loss 0, disk error 0; fired only outside the workload, not counted: held traffic 2, dropped traffic 1, kill 43; workload window (first to last line a guest printed) starts 5ms..461ms, ends 1.623s..7.985s
    seed 7: k4 was acknowledged but never reached n1 (+2 more)
    ...
```

The fixed leader acknowledges only after both followers answered. It reports no violation, and the line says what that covers: a partition touched traffic in 72 of 100 seeds and a node was killed in 93.

```text
  TestReplicated-fixed     100 seeds 1:100  0 violating  0 inconclusive  0 errored  2.9s
    seeds where each fault hit during the workload (of 100): partition 72 (held traffic 71, dropped traffic 22), message lost 0, kill 93, power loss 0, disk error 0; fired only outside the workload, not counted: dropped traffic 1, kill 35; workload window (first to last line a guest printed) starts 9ms..463ms, ends 2.093s..7.986s
```

The coverage lines are alike: they count fault hits, not outcomes.

## When the faults miss the workload

A fault counts only inside the workload window, from the first line any guest printed to the last. `Partitions` and `Kills` fire early, so a service whose clients start late gets none of them during its work: the line reads `kill 0` with `fired only outside the workload, not counted: kill 100`. Move the faults into the workload with `Faults: true` or an explicit `host.Kill` ([chapter 3](03-faults.md)). Have the guest print a line when it starts and when it ends; a guest that prints nothing has no window.

## Three more ways a sweep says nothing

- **A check that cannot fire.** Keep the buggy build as a canary that must find something. Only a canary the sweep finds shows it can find that class of bug.
- **A check that cannot see the damage.** `APPLIED` lines stay in the trace after a follower restarts and loses its state, so the check above cannot catch a restart that forgets data. For state, print `FINAL <state>` from every node and use `sim.Converge`.
- **A crash with nothing to lose.** `power loss` counts crashes, not data lost. A disk sweep means something only if its traces show `disk crash: sectors kept K/D` with `D` above 0.

Next: [the limits of the tool](09-limits.md).

Reference: [is my sweep meaningful](../writing-tests.md#my-sweep-is-clean-is-that-meaningful), [fixed and buggy variants](../writing-tests.md#switching-between-a-fixed-and-a-buggy-variant), [the invariant kit](../writing-tests.md#emitting-events-and-invariants).
