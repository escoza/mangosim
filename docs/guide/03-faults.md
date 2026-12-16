<!-- doccheck: start=scratch -->
# Faults

By the end of this chapter you will know where each fault is set in a `sim.Run` test, and you will have run the counter from [chapter 1](01-test-your-service.md) under three different fault setups and read what each one did. This chapter covers `mangosim test`. A `go test` suite run under `mangosim exec` takes its faults from an environment variable, and the built-in raft target plans its own; both are covered [below](#other-entry-points).

## Where faults are set

`Partitions` and `Kills` are set on the scenario, each a count of random events planned from the seed. Everything else is set in `Tune`, a function that edits the simulator's configuration, `host.Config`, before each run.

A fault you list yourself happens at the time you give. A fault the seed plans, with `Faults: true` or `RandFaults`, lands at a time and place drawn from the seed, and the same seed draws the same fault. What each fault does is in [concepts](../concepts.md#faults); the knobs are in [the reference table](../writing-tests.md#faults).

## Three setups for the counter

Add `faults_test.go` next to `mine_test.go` from chapter 1. It reuses `countMatchesAcks`:

```go
package mine

import (
	"fmt"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
)

func counter() sim.Scenario {
	return sim.Scenario{
		Guest: "./guest",
		Nodes: 2,
		Args:  func(id int) []string { return []string{"-id", fmt.Sprint(id)} },
		Stop:  5 * time.Second,
		Check: []sim.Check{countMatchesAcks},
	}
}

// Partitions that drop segments instead of holding them.
func TestCounterDrops(t *testing.T) {
	s := counter()
	s.Partitions = 1
	s.Tune = func(c *host.Config) { c.Net.PartitionDrops = true }
	sim.Run(t, s)
}

// The server is power-cut at a time you chose, and starts again.
func TestCounterServerRestart(t *testing.T) {
	s := counter()
	s.Tune = func(c *host.Config) {
		c.Kills = append(c.Kills, host.Kill{Node: 0, At: time.Second, RestartAt: 1500 * time.Millisecond, PowerLoss: true})
	}
	sim.Run(t, s)
}

// Faults the seed plans: the default faults.
func TestCounterRandom(t *testing.T) {
	s := counter()
	s.Faults = true
	sim.Run(t, s)
}
```

Run all three:

<!-- doccheck: not run: needs the module whose files this page shows as contents, not commands; exits 1 when a seed violates -->
```sh
mangosim test . -run 'TestCounter(Drops|ServerRestart|Random)$' -seeds 1:30 -j 2
```

## Dropping partitions

By default a partition holds traffic and delivers it when the partition heals, so a request is late but never lost. Setting `PartitionDrops` makes a partition drop segments instead. TCP resends a dropped segment with backoff, as Linux does, so a short partition still ends with the request delivered. The coverage line separates the two:

```text
  TestCounterDrops         30 seeds 1:30  30 violating  0 inconclusive  0 errored  2.7s
    seeds where each fault hit during the workload (of 30): partition 30 (held traffic 28, dropped traffic 30), message lost 0, kill 0, power loss 0, disk error 0; workload window (first to last line a guest printed) starts 0s..0s, ends 2.534s..3.655s
```

All 30 seeds violate, but dropping is not what breaks the counter. The client gives up after 100 ms and retries, and the original request still arrives, so the server counts both. Anything that delays a request past 100 ms does this. With no faults at all, 13 of the same 30 seeds already violate, because the default network sometimes delays or drops a segment; one held partition makes it 29 of 30. Faults make the bug near-certain; they do not create it.

What dropping changes is the coverage line: `dropped traffic 30`. `message lost` is 0 because every dropped segment was resent. [Chapter 8](08-clean-sweeps.md) explains both.

## Killing a node you choose

`Kills: 1` picks a random node other than node 0, so the server is never killed. To restart the server, name it in a `host.Kill`, as `TestCounterServerRestart` does. A kill with `RestartAt` left at zero leaves the node down for the rest of the run.

`PowerLoss: true` is a kill that also discards what the node had not synced to its simulated disk. The coverage line counts it under `power loss`, not under `kill`.

The counter keeps its count in memory, so the power loss changes only what the server remembers. A guest that writes files can lose data, which is where the next section matters.

## A power loss needs something to lose

Cutting power in an idle gap loses nothing. A trace line `disk crash: sectors kept 0/0` says no write was unsynced at that moment. Aim the power loss at a moment the guest is mid-write, and widen the window with `FsyncLat`, so a crash can catch an fsync in flight:

```go
Tune: func(c *host.Config) {
	c.Disk.Torn = true                      // keep a random subset of unsynced sectors
	c.Disk.FsyncLat = 50 * time.Millisecond // an fsync now takes virtual time
	c.Kills = append(c.Kills, host.Kill{Node: 0, At: time.Second, RestartAt: 1500 * time.Millisecond, PowerLoss: true})
},
```

`sim.Run` defaults to strict POSIX semantics with torn writes off, which differs from the built-in raft target; [concepts](../concepts.md#the-simulated-disk) lists the disk modes. Which calls make a write durable is in the same section.

## Faults the seed plans

`Faults: true` plans two partitions that drop segments and two kills, spread over the first three quarters of `Stop`. The kills never pick node 0. These are the **default faults**; setting `Partitions` or `Kills` yourself replaces their count.

Power losses, pauses, clock steps and kills of node 0 are not in the default faults. They come from `RandFaults` and `FaultMix` in `Tune`, which add to the default faults rather than replace them; the kinds and weights are in [the reference](../writing-tests.md#faults).

A fault drawn from the seed can fire before your workload starts or after it ends, so it does nothing. The coverage line counts only faults that hit while a guest was printing. [Chapter 8](08-clean-sweeps.md) shows how to read it, and what a clean sweep with weak faults means.

## Other entry points

- **`mangosim test` (`sim.Run`).** Everything on this page.
- **`mangosim exec`.** It runs an ordinary `go test` suite. Faults come from `MANGOSIM_FAULTS`; see [the settings you will use](../exec.md#the-settings-you-will-use). A test whose setup would take the faults itself — a cluster forming, a server writing its first files — holds them off with `crashtest.Setup`: the faults start when the setup returns. See [faults after setup](../exec.md#faults-after-setup).
- **The raft target.** `mangosim sweep` plans its own faults from the seed. `Tune` and the scenario fields do not apply.

Next: [read the results of a sweep](04-reading-results.md).

Reference: [faults and the knob table](../writing-tests.md#faults), [the simulated network](../concepts.md#the-simulated-network-simnet), [the simulated disk](../concepts.md#the-simulated-disk).
