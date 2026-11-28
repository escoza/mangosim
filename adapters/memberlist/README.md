# memberlist adapter

A mangosim target for [hashicorp/memberlist](https://github.com/hashicorp/memberlist) v0.7.0, the SWIM gossip
membership library (MPL-2.0, linked unmodified). Five memberlist servers gossip over simnet UDP (packets) and
TCP (push/pull, fallback pings) on the transport copied from `lab/probes/memberlist` (copied, not imported,
so the probe's pinned seed-1 hash cannot drift). Everything this adapter reports is **untriaged**; nothing here
is a claim that memberlist is wrong.

## Layout

| Path | What |
|---|---|
| `guest/` | the wasip1 program: `main.go` (flags, workload, lines), `transport.go` (copy of the probe's) |
| `check/` | the trace checker (`check.Check`): synthetic both-side tests per rule and recorded-trace tests |
| `testdata/` | four recorded, filtered, gzipped traces (regenerate: `MEMBERLIST_RECORD=1 go test -run TestRecordTestdata .`) |
| `build.sh` | builds the guest through `mangosim build`, which applies the go-sockaddr compat overlay |
| `main_test.go`, `record_test.go` | scenario tests through `raftguest/scenario.Run` (the `mangosim sweep` path) |

## Harness

`raftguest/scenario` runs `-servers 5`: nodes 0..4 are memberlist servers `node<id>` at `10.0.0.<id+1>:7946`,
node 5 is the scenario's client node, which idles (memberlist has no client). The guest accepts and ignores the
raft-shaped scenario flags (`-read`, `-client-stop`, `-dump`). The workload is membership itself:

- **join**: every server joins all the others at start; a reconnect loop (`-reconnect`, 2 s) re-joins each peer
  that is not in its member list. memberlist alone never re-admits a node it declared dead; serf's reconnect and
  consul's `retry_join` do this in real deployments.
- **leave**: server 4 (`-leaver`) leaves gracefully 8 s after its boot (`-leave-at`): it fsyncs `/data/left` and
  its directories, prints `LEAVE start`, calls `Leave(2s)` and `Shutdown`, prints `LEFT` and stays out for good,
  also after a host restart (`STAYOUT`).
- **events**: the event delegate (`EVENT join|update <name>`, `EVENT leave <name> state=left|dead inc=<k>`) and
  memberlist's INFO/WARN/ERR log lines (`ML ...`); `MEMBERS <names>` every 500 ms. memberlist v0.7.0 calls
  `NotifyLeave` both for a failure (`StateDead`: a dead message from another node) and for a graceful leave
  (`StateLeft`: the node's own), but it sets the state on its unexported `nodeState` wrapper, not on the `Node`
  it passes (`state.go:1292-1305`). The guest reads the wrapper's `State` and `Incarnation` (the dead message's,
  `state.go:1292`) through a read-only mirror of that struct (`nodeStateMirror`; the library is unmodified). It
  exits with `ERR layout` (exit 3) if a callback reads a state memberlist never sets there. `TestLeaveState`
  guards the mirror by behaviour: a graceful leave reads `left` on every server, at the incarnation the leaver's
  own line reads, and a killed node reads `dead`, at one incarnation on every observer.

memberlist runs with `DefaultLANConfig()` unchanged (probe 1 s, probe timeout 500 ms, suspicion mult 4, max
mult 6, 3 indirect checks, push/pull 30 s); the guest prints them on a `CONFIG` line and the checker sizes its
windows from that line, not from constants.

## Promises checked

| Promise | Rule (class) | How reachability / settledness is decided |
|---|---|---|
| Convergence | `convergence`: kit `checker.Convergence` over the live servers' `MEMBERS` lines from `After` on, plus every such line must equal the live set | `After` = last heal + memberlist's own repair bound: `max(push/pull, (n-1-g) x probe + g x max(8 x probe, probe timeout) + max suspicion) + reconnect + probe`, with `g` = members not live at the end (leaver, stayed out, exited) = 38 s for the sweep defaults (5 servers, one leaver; 33 s when nobody is gone). The probe term models the synchronous probe loop: a probe of a down peer blocks its slot for the awareness-scaled probe interval (up to 8 x probe, `awareness.go`), not one interval, and push/pull stops carrying a gone node `GossipToTheDeadTime` (30 s) after it left, so it cannot be leaned on. Last heal is the latest of the host's fault plan ends, a live server's last start, and the leave. A run that stops before `After` is inconclusive, and so is one whose window `end - After` is shorter than one `MEMBERS` period (`-every`, 500 ms by default): a live server may have had no line in it, so "no state" is not a finding there — but a `MEMBERS` line the window does hold is still judged |
| No false death without a partition | `false-death`: a `Marking X as failed` decision by D | Excused when, in the window `[t - W, t]` with `W` = max suspicion (24 s) + 3 probe intervals: X was not running for all of it (kill, restart, leaving), X or D was paused or had a clock step, or a planned partition (symmetric or one-way) cut D from X. All of these come from the host's own `sim plan ...` lines and the `spawn`/`exit` lines, not from guest guesses. Random UDP loss (`-drop`, the default 1%) and delay spikes do not excuse a death: they are what suspicion and indirect probes are for |
| No resurrection | `resurrection`: an observer re-admits (`EVENT join`) or lists the leaver after it saw the leaver go after its `LEAVE start`: an `EVENT leave ... state=left`, or a `state=dead` at the leaver's final incarnation or later (the `inc=` of the leaver's own `state=left` line) | the leaver never runs memberlist again (marker), so any later sighting is stale state. Once an observer holds `StateLeft` or `StateDead` at incarnation k, only an alive with a higher incarnation re-admits the node (`state.go:1073`), and the leaver sends none above its final one. A `state=dead` at an older incarnation does not arm the rule: a failure declared before the leave can be refuted, and be delivered after `LEAVE start` (seed 2795, `TestRealResurrection2795`); a failure at the final incarnation, as by an observer cut off during the leave (seed 41, `TestRealResurrectionMissedLeave`), does. If the leaver printed no own `state=left` line, its `state=dead` leaves are not judged (inconclusive) |

Fail-closed rules: `vacuous run` (no `CONFIG`, no join that reached a peer, a server that never started),
`guest crash` (an exit other than 0 or 137), `guest error` (an `ERR` line), `malformed-event` (an `EVENT` line
outside the format above, such as one from a guest older than `state=` or `inc=`: the trace is refused, not judged), and inconclusive (a warning) for a
`sim plan` line the checker does not model (`unknown-fault`) or a `CONFIG` without the timing fields.

A decision made by a process **after its own `LEFT`** is counted (`afterleave=`), not judged: memberlist v0.7.0's
`Shutdown` stops the probe and gossip tickers but not the suspicion timers (`nodeTimers`), so a suspicion started
before the leave fires up to 24 s later on the shut-down node, logs `Marking X as failed` and calls
`NotifyLeave`. Its transport is closed, so the cluster never hears it. A decision during `Leave` (before `LEFT`)
is judged as usual.

## Canary

`-bug nosuspect` sets `SuspicionMult 0`, `SuspicionMaxTimeoutMult 1`, `IndirectChecks 0` and
`DisableTcpPings`: one lost UDP ping or ack declares a reachable node dead. `TestNoSuspectCaught` requires
`false-death` on fault-free seeds 1-3, where the unbugged guest is clean (`TestFaultFreeClean`). An unknown
`-bug` exits 2 and is a vacuous run (`TestUnknownBugVacuous`).

## How the sweep judges it

`mangosim sweep` judges every seed with the generic `checker.Check`, which knows raft and the K2 kit events, not
this package. This guest prints no kit events, so `mangosim sweep` reads every seed as vacuous. The sweep wiring
(`sweep_lib.sh`) is therefore not part of this adapter: it needs a sweep path that runs `check.Check` (see the
PR). Until then, `TestExplore` (`MEMBERLIST_SEEDS=a:b`, `MEMBERLIST_FAULTS`, `MEMBERLIST_BUG`,
`MEMBERLIST_DROP`) is the arm driver.

## Not checked

- serf (user events, coordinates) and memberlist's encryption, labels and `Ping` delegate.
- Clock steps are excused but not modelled further; a large real-time step is not separated from a monotonic one.
- Power loss is not in the mix (memberlist keeps nothing on disk but the leaver's marker).
- Real-Linux behaviour: the transport is simnet's UDP and TCP, not the kernel's; UDP loss, reorder and delay
  follow the host's network model (`docs/grounding.md`), not a measured Linux profile.

## Sensitivity

The checker's sensitivity to memberlist's own redundancy is low, and that is memberlist absorbing the loss, not
the checker being lenient. Review 646 planted three defects in a patched memberlist v0.7.0 (through `replace`):

| Mutant | Arm | Caught |
|---|---|---|
| `norefute`: `suspectNode` never refutes, so incarnation handling is broken | `-faults 4 -drop 0.002` | 1/20 (a real `false-death`, seed 1) |
| `norefute` | `-faults 4 -drop 0.02` | 0/20 |
| `norefute` | `-faults 0` | 0/10 |
| `short`: `ProbeTimeout` 20 ms, below the 80 ms delay spikes, `SuspicionMult 1` | faulted | 0/20 |
| `noind`: no indirect probes and no TCP ping | `-drop 0.02` | 0/20 |

In each mutant the extra deaths fell inside fault windows. They were excused, correctly, because the pair was
cut off: indirect probes and refutation absorb 2% loss. Faults happen only in about the 3-13 s window, and the
27 s suspicion lookback excuses those pairs until about 40 s. The lookback is needed: a node suspected while cut
off can legally be declared dead after the heal without having heard the suspicion. A tighter excuse would use
the logged `Suspect X has failed` start where the decider was the prober; that is not done. The `-bug nosuspect`
canary, which removes the suspicion period and all redundancy, is caught on 48/50 fault-free and 50/50 faulted
seeds.

The leaver (node4) is judged as a live member up to its `LEAVE start` like any other node, so a false death of
it before then is flagged (`TestLeaverFalseDeath`, `TestRealLeaverFalseDeath`). After its `LEFT`, and for a
restarted leaver that stays out (a process that prints `STAYOUT` instead of `CONFIG`), it is not a member and a
death of it is excused.

## Sweeps

The sweep is `mangosim sweep -target memberlist` (the registry target `targets/memberlist`, which judges each seed
with `check` and the known-bug registry; the `mlsim` driver it replaced is gone, refactor step 6-c). `scripts/
sweep12h.sh` has a `TARGET=memberlist` entry (one slot, 300-seed chunks, 5 servers, `-stop 60s`), and `scripts/
sweep_preflight.sh memberlist` runs the pre-flight (a faults-0 arm that must be clean, and ops>0). The planted-bug
canary is a separate run: `mangosim sweep -target memberlist -wasm W -seeds 1:10 -faults 0 -bug nosuspect`
must report bad seeds (10/10 `false-death` on 2026-11-05).

The default mix is `partition=3,oneway=2,kill=2,pause=2,clock=2`. Memberlist has no leader and no durable log,
so the raft-specific kinds are off: `isolate-leader`, `power` and `powerall` are not drawn (the checker would
call a planned `isolate-leader` an unknown fault and the seed inconclusive). `TestDefaultMixIsSweepMix` allowlists
the kinds with weight, and `TestRunDefaultMixNoIsolateLeader` checks a faulted run plans none.
