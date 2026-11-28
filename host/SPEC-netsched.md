# host: message-order search (`Config.NetSched`, `netsched.go`)

Status: spec of an experimental knob (Code of Code section D). Read this before
changing `host/netsched.go` or the `latencyOp` hook in `tcp.go`; update it in
the same PR as any behaviour change. Design and the experiment that decides
whether the knob stays: the plan document.

## Purpose

`-netsched pctcp:<d>` is a **heuristic** search over the order in which TCP
segments of different node pairs arrive, after PCTCP (Ozkan et al., OOPSLA
2018). The host's real ordering choice is the per-segment latency draw in
`latencyOp`; each TCP direction is already FIFO (`send`'s `lastAt` clamp), so
what a seed still chooses is the arrival order of segments on *different*
directed node pairs whose latency windows overlap. Instead of drawing that
order independently per segment, pctcp gives each pair one priority for the
whole run and changes it at most d-1 times. It does not claim a probability
bound for any bug.

## Interface

- `ParseNetSched(v) (mode, d, err)` accepts `""` (off, the default) and
  `pctcp:<d>` with `1 <= d <= NetSchedMaxDepth` (8), canonical decimal only
  (`pctcp:02`, `PCTCP:2`, `pctcp:0`, `pctcp:9`, `pctcp`, `random` are refused).
- `Config.NetSched` carries the name. `Config.check` (`checkNetSched`) refuses
  a bad spelling, `StopAt <= 0` (the change times are drawn in `[0, StopAt)`)
  and any `Branch` (a fork would share the chain table and change times drawn
  at the start); `ForkWith` runs the same check after its `adjust`, so a fork
  cannot turn the knob on.
- `Sim.netSched` (`*netSched`) is nil when off; `initNetSched` builds it in
  `Run` after the other streams.
- Hook: `latencyOp` calls `netSched.latency(s, from, to, data)` after the
  uniform draw, with `data` true for `send`'s segments (`what == "seg"`) and
  false for the SYN (`dial`) and FIN (`sendFIN`). RST (`sendRST`,
  `rstDataAfterClose`), partition-held re-queues (`heldAtArrival`, `repush`),
  power-loss timers (`nettime.go`) and UDP (`udp.go`) do not call it.

## Invariants

1. **Off changes nothing.** With `NetSched == ""` no stream is registered,
   nothing is drawn and no trace line is added: `TestNetSchedDefaultUnchanged`
   (kv with random partitions and kills, netrealism kill, power and unread,
   seeds 1-20, golden recorded at the base SHA before the knob existed),
   `TestNetSchedOffNoState`, `hashcheck.sh`.
2. **A chain is a directed node pair (from, to)**, by node id, so it outlives
   its connections and the incarnations of its nodes. Its priority `p` in
   `[0,1)` is drawn on its first segment (data, SYN or FIN), and each of its
   segments gets latency `MinLat + floor((MaxLat-MinLat) * p)` before the slow
   and drop additions. Tests: `TestNetSchedChainLatencyFixed`,
   `TestNetSchedReconnectKeepsChain` (real dial path, restarts).
3. **What the search changes, and what it does not.** For segments on chains
   A and B sent at `tA <= tB`, `g = tB - tA`, `W = MaxLat - MinLat`:
   `P[B arrives first] = (1 - g/W)^2 / 2` for `g < W` and 0 for `g >= W`,
   the same marginal as the default draw. What changes is consistency: at
   d=1 one `pA - pB` holds for every overlapping pair of A and B in the run,
   so "A always before B" has probability 1/2 instead of `2^-m` over m
   pairs, and a given chain is the fastest of n with probability 1/n.
   `TestNetSchedPairOrder` (2,000 seeds, g in {0, 3, 6, 12} ms).
4. **Change points.** d-1 change times are drawn uniform in `[0, StopAt)` at
   start, sorted. Each data segment is counted (`seg`); before its latency,
   every unfired change time `<= now` fires: the sending chain is demoted to
   `p = 1 - 2^-52` (latency `MaxLat - 1` ns, the slowest), and the line
   `net pctcp change j=<J> seg=<N> at=<t_J> demote n<A>->n<B>` is written.
   A demoted chain stays demoted; a second point on it is consumed with its
   line and changes nothing. A change due at a chain's first segment draws `p`
   and demotes in the same call. SYN and FIN are not counted and never fire a
   point. At most d-1 lines per run; fewer if a change time falls after the
   last data segment. Tests: `TestNetSchedChangePointDemotes`,
   `TestNetSchedNewChainDemoted`, `TestNetSchedCollidingChanges`,
   `TestNetSchedControlSegments`, `TestNetSchedDepthOne`.
5. **The net stream is untouched.** The uniform `Int64N` draw is still made
   and discarded, so the slow, drop, loss and reset draws, the fault plan and
   every later `netRng` draw are the same in both arms on the same seed;
   only the latency differs. `TestNetSchedFaultDrawsUnchanged`.
6. **Replayable.** Same seed, mode and binary give the same trace bytes,
   also across partitions (held at send and in flight, `PartitionDrops`
   resends), power loss and RST paths: `TestNetSchedReplayable`,
   `TestNetSchedFaultPaths`.

## Determinism and trace obligations

- Stream: `(Config.Seed, pctcpStream = 10)`, only when on. Draw order: the
  d-1 change times (`Int64N(StopAt)`) at `Run`, then one `Float64` per chain
  in first-send order. The chain map is only indexed, never iterated.
- Trace: the `pctcp change` line above, under `net`, only when on and a
  change point fires.
- Not guaranteed (documented limits): pairs with `g >= W` are never
  reordered by either arm; races against timers move by at most W, but
  consistently; a chain with a FIFO backlog (`lastAt` beyond `now + MaxLat`)
  is not slowed further by a demotion; a segment held by a partition arrives
  at `heal + lat` or on a re-queue that reads no latency; RST and UDP keep
  their own timing.
- Hot path: one nil check per TCP segment when off; when on, one map lookup
  per segment.

## Non-goals

- No causal chains across nodes (receive-to-send); node pairs are the cheap
  approximation.
- No UDP ordering and no swarm mode yet; both wait for the experiment.
- No snapshot or fork support (refused, invariant in Interface).
- The `cmd/mangosim` flag, `MANGOSIM_NETSCHED`, run ids and the trace header are
  PR B of the plan, not this file.

## Covers

- `ParseNetSched`, `NetSchedMaxDepth`, `netSchedMode`, `netSchedOff`, `netSchedPCTCP`, `netSchedDemoted`
- `RunSpec.NetSched`, `Sim.netSched`, `netSched`, `checkNetSched`, `initNetSched`, `newNetSched`
- `pctcpStream`
