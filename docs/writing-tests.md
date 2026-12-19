# Writing tests for your own service

A mangosim test is an ordinary Go test that calls `sim.Run`. It names a **guest**, a `main` package that runs one node of your system, says how many nodes to start and which faults to throw, and lists the **checks** that must hold on every run. `sim.Run` builds the guest for wasip1, runs it once per seed, and fails the test if a check fails on any seed.

This page starts with one complete test you can copy, then gives the reference in the order you will need it. It assumes you have done the [quickstart](quickstart.md). What a seed, a trace and a fault are is in [concepts](concepts.md); running an existing `go test` suite unchanged is in [exec.md](exec.md).

## Your first test

The service is a counter. Node 0 serves `/incr`; node 1 is a client that sends 20 increments and retries each one until it is acknowledged. The bug: an increment is not idempotent, so a retry after a timeout counts twice.

### The module

Install `mangosim` as in the [quickstart](quickstart.md#1-install). Your test module is an ordinary Go module that takes the library from the latest release:

```sh doccheck
mkdir mine && cd mine
```

Run `go mod init example.com/mine` and `go get go.escoza.com/mangosim@latest` there. After you have written the two files below, run `go mod tidy` once, and only then: tidy before them drops the mangosim requirement again, because nothing in the module imports a mangosim package yet. Without the tidy `go test` stops with `go: updates to go.mod needed`, or `go test` and `mangosim test` print `[setup failed]` for a missing `go.sum` entry (wazero, for one).

To test against a local checkout instead, add `replace go.escoza.com/mangosim => /path/to/checkout` to `go.mod`: the right-hand side is the repository root, the directory that holds mangosim's `go.mod`.

### The guest

The guest is your service plus a `main` that reads its node id from a flag and gets its network from `simnet`. It prints what the check needs: `SEND` once per increment, `ACK` per acknowledgement, and the server prints `COUNT` per increment it applies. `guest/main.go`:

```go
package main

import (
	"flag"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"go.escoza.com/mangosim/simnet"
)

func main() {
	id := flag.Int("id", 0, "node id")
	flag.Parse()
	nw := simnet.Net{}
	if *id == 0 {
		var mu sync.Mutex
		n := 0
		mux := http.NewServeMux()
		mux.HandleFunc("/incr", func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			n++
			v := n
			mu.Unlock()
			fmt.Println("COUNT", v)
			fmt.Fprint(w, v)
		})
		ln, err := nw.Listen(8080)
		if err != nil {
			panic(err)
		}
		http.Serve(ln, mux)
		return
	}
	c := &http.Client{
		Transport: &http.Transport{DialContext: nw.Dial},
		Timeout:   100 * time.Millisecond,
	}
	for i := 0; i < 20; i++ {
		fmt.Println("SEND", i) // once per increment, however often it is retried
		for { // retry until acknowledged
			resp, err := c.Post("http://n0:8080/incr", "text/plain", nil)
			if err != nil {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			break
		}
		fmt.Println("ACK", i)
		time.Sleep(100 * time.Millisecond) // pace the workload so faults can land in it
	}
	fmt.Println("DONE")
	time.Sleep(time.Hour)
}
```

### The test

`mine_test.go`:

```go
package mine

import (
	"fmt"
	"testing"
	"time"

	"go.escoza.com/mangosim/sim"
)

// Every increment the client sent is counted at most once, and every
// acknowledged one is counted. Lines covers every incarnation of every node,
// so a restarted client's SEND and ACK lines are included.
func countMatchesAcks(r *sim.Result) []string {
	sends, acks, counts := len(r.Lines("SEND ")), len(r.Lines("ACK ")), len(r.Lines("COUNT "))
	if counts > sends || counts < acks {
		return []string{fmt.Sprintf("server counted %d increments; clients sent %d and were acknowledged for %d (want acks <= counts <= sends)", counts, sends, acks)}
	}
	return nil
}

func TestCounter(t *testing.T) {
	sim.Run(t, sim.Scenario{
		Guest:      "./guest",
		Nodes:      2,
		Args:       func(id int) []string { return []string{"-id", fmt.Sprint(id)} },
		Stop:       5 * time.Second,
		Partitions: 1,
		Kills:      1,
		Check:      []sim.Check{countMatchesAcks},
	})
}
```

### Run it

`mangosim test` is `go test` plus a seed range and a summary:

```sh
mangosim test . -seeds 1:30 -j 2
```

It exits 1, and ends with this summary (trimmed at `...`; your paths and wall times differ):

```
mangosim: results in mangosim-out
  (violating: a check failed. inconclusive: no violation, but a check could not decide; never a pass, fails the run. errored: no verdict, e.g. a timeout)
  TestCounter              30 seeds 1:30  29 violating  0 inconclusive  0 errored  1.0s
    seeds where each fault hit during the workload (of 30): partition 30 (held traffic 30, dropped traffic 0), message lost 0, kill 30, power loss 0, disk error 0; workload window (first to last line a guest printed) starts 0s..0s, ends 3.214s..4.518s
    seed 1: server counted 30 increments; clients sent 24 and were acknowledged for 24 (want acks <= counts <= sends)
      replay: cd /home/you/mine && MANGOSIM_REPLAY=/home/you/mine/mangosim-out/TestCounter/fail/1/trace.txt go test . -run '^TestCounter$' -count=1
      view:   mangosim view mangosim-out/TestCounter/fail/1/trace.txt
...
```

Read it top down:

- **The counts.** 29 of the 30 seeds broke the check. The three outcomes are defined under [Reading the results](#reading-the-results).
- **The coverage line.** In all 30 seeds a partition held traffic and a node was killed while the client was working. The client sleeps between increments so that its workload lasts long enough for the faults to land in it; a client that finished before the first fault would show `partition 0 ... kill 0`, and the faults would have done nothing. See [My sweep is clean](#my-sweep-is-clean-is-that-meaningful).
- **One block per failing seed**: your check's message, a `replay:` command that runs exactly that seed again under `go test`, and a `view:` command that opens its trace. `mangosim replay mangosim-out/TestCounter/fail/1/trace.txt` does the same replay and says whether it reproduced.

Faults make the bug more likely but are not required for it: with `Partitions` and `Kills` removed, the same check fails on 13 of the 30 seeds (an ordinary timeout, then the retry), and the coverage line reads zero everywhere.

Plain `go test` runs the same test on seeds 1 to 20. The environment variables `MANGOSIM_SEEDS=a:b`, `MANGOSIM_J=n` and `MANGOSIM_OUT=dir` set the range, the parallelism and the output directory, and `MANGOSIM_REPLAY=<trace file>` replays one trace instead of sweeping. `mangosim test` sets them from its flags, and its flags win: an exported `MANGOSIM_OUT` is ignored under `mangosim test`, so move its output with `-out`.

## Restarts: what your check sees

A killed node comes back (50 to 550 ms later) as a new **incarnation**: the simulator runs `main` again from the top, with the same `Args`, in the same node. Nothing is carried over except what the node wrote to its simulated disk. The trace labels the incarnations `n1.0`, `n1.1`, and so on. For a check this means:

- `Result.Lines(prefix)` returns the lines of **every** incarnation of every node, in time order. After a client restart `SEND 0` through `SEND 19` appear again, so a check that expects "20 sends" breaks. Each `Line` has `Node` and `Inc` (0 for the first run, 1 after the first restart), so a check can count per incarnation or keep only the last one.
- A request in flight when its client was killed may still be applied: the server counted it and replied to nobody. So `counts` can legitimately exceed `acks`, and "counted equals acknowledged" is the wrong property. The check above states what must hold: every acknowledged increment is counted (`acks <= counts`), and nothing is counted more often than it was sent (`counts <= sends`).

## Scenario options

| field | meaning |
|---|---|
| `Name` | Output directory name under `mangosim-out`. Default: the test name. Give explicit names when one test runs several scenarios. |
| `Guest` | The guest's main package, as `go build` takes it (a path relative to the test's directory, or an import path). |
| `Nodes` | Number of instances. Default 1. Every node runs the same binary. |
| `Args` | argv of node `id`, without argv[0]. This is how nodes learn their role. |
| `Stop` | Virtual run length. Default 10 s. |
| `Servers` | Number of server nodes. The seeded random faults that pick a node (`Faults`, `Partitions`, `Kills`, and `RandFaults` in `Tune`) draw their targets from nodes `0..Servers-1` only, so a client node above them is never faulted at random. Default 0, meaning all nodes. The rate-based disk and network faults and your own explicit fault entries still hit every node. |
| `Partitions` | Random network partitions per run. Each cuts one server off from all others, starts within the first 1.5 s (`Tune`: `c.Net.RandWindow`) and lasts 0.1 to 1.1 s. **By default a partition holds traffic** and delivers it when it heals: late, never lost. That finds timeout and retry bugs, and cannot find a request acknowledged before it was replicated; set `Faults` or `c.Net.PartitionDrops` for loss. |
| `Kills` | Random kill-then-restart events per run. Never node 0: the targets are nodes `1..Servers-1`, so it needs at least two servers. A kill lands between 0.1 and 1.3 s (`Tune`: `c.RandKillWindow` widens that) and the node stays down 50 to 550 ms. To restart node 0, see [Faults](#faults). A negative count is refused. |
| `Faults` | `true` turns on a default mix, a **starting point** when you do not know yet which faults your bug needs: two partitions that **drop** traffic and, when there are at least two servers, two kill-and-restarts of servers other than node 0. They are spread over the first three quarters of `Stop`, so a client that starts late is still faulted; set `Stop` near the end of your workload. `Partitions` and `Kills`, when set, replace the mix's counts, and `Tune` runs afterwards and can change anything. The mix suits lost-message bugs; for timeout, retry and duplicate bugs also sweep with held `Partitions` and `Kills` and no `Faults`. |
| `Tune` | `func(c *host.Config)` that edits the host configuration of every run before the seed is applied. Every other fault is set here (next section). |
| `Timeout` | Wall-clock limit per seed. Default 60 s. A seed past it is stopped, even inside a spinning guest, and reported as errored. Enforcing it makes the guest about 1.5-1.9x slower (kv 1.52x, raft 1.87x, measured in `sim.Run` and `sim.Sweep`: every wasm loop checks for the stop); `-1` turns it off, and a busy-looping guest then hangs the test process. |
| `Kit` | Tunes the invariant kit, which checks `mangosim.Event` lines (see [Emitting events and invariants](#emitting-events-and-invariants)). |
| `AllowUDP` | Runs a guest whose own module calls the standard UDP APIs, which reach no one on wasip1 (see [troubleshooting](troubleshooting.md#udp)). |
| `Check` | The invariants (see [Emitting events and invariants](#emitting-events-and-invariants)). |

## Porting a service: the dialer and listener seam

On wasip1, Go's `net.Listen` and `net.Dial` go to an in-process fake network and never reach the simulator. `simnet` is the only non-standard code a guest needs: `simnet.Net{}` has

```go
Listen(port int) (net.Listener, error)
Dial(ctx context.Context, network, addr string) (net.Conn, error)
```

Addresses are `nX:port`, where `X` is the node id. Most Go servers and clients let you pass these in:

| you use | pass |
|---|---|
| `net/http` server | `http.Serve(ln, handler)` or `(&http.Server{...}).Serve(ln)` with `ln` from `Listen` |
| `net/http` client | `&http.Transport{DialContext: nw.Dial}` |
| gRPC client / server | `grpc.WithContextDialer(...)` (adapting `nw.Dial`) / `server.Serve(ln)` |
| your own protocol | call `nw.Listen` / `nw.Dial` where you called `net.Listen` / `net.Dial` |

If your service calls `net.Listen("tcp", ":8080")` internally, add a field for a listener and a dial function, default them to the `net` versions in production, and set them in the guest; the `examples/httpretry` package does this with a two-method `Net` interface. `simnet.Net{}` also builds for a normal (non-wasip1) target, where it maps `nX:port` to loopback ports, so one guest `main` can run natively as well.

What fails on wasip1 instead (mmap, flock, cgo, DNS) is in [troubleshooting](troubleshooting.md#the-guest-does-not-build-for-wasip1) and [concepts](concepts.md#limits-of-the-platform).

## Emitting events and invariants

A check reads what the guests printed. Anything a guest prints to stdout or stderr is in the trace as `<time> n<node>.<incarnation> | <text>`, and `Result.Lines(prefix)` returns those lines as `[]Line{At, Node, Inc, Text}` in trace order. Print a line when something you care about happens (`EFFECT <key>`, `ACK <key>`) and write checks over the lines.

`Line.Text` is the **whole line, including the prefix you passed**: for a guest that printed `APPLIED k1`, `r.Lines("APPLIED ")[0].Text` is `"APPLIED k1"`, and the key is `strings.TrimPrefix(l.Text, "APPLIED ")`. `At` is the virtual time since the start of the run, `Node` the node id, `Inc` the incarnation. `Result.Lines("")` returns every guest line; the host's own lines (faults, network, `disk crash:`) are never included.

```go
for _, l := range r.Lines("APPLIED ") {
	key := strings.TrimPrefix(l.Text, "APPLIED ") // "k1"
	applied[fmt.Sprintf("n%d %s", l.Node, key)] = true
}
```

A check is a `func(*sim.Result) []string` that returns one message per violation. It must be deterministic and safe to call from several goroutines. Besides `Lines`, a `Result` has `Trace` (the whole trace text, a `[]byte`), `TraceHash`, `Steps`, `VirtEnd`, `Final` and `Disks` (the final per-node filesystems).

Always on: a node that exits with any code other than 0 or 137 (137 is a host kill) is reported as crashed, so a `panic` is a failure. Two prefixes mean something to the host:

- `VIOLATION <msg>`: a guest-side assertion, always a failure.
- `FINAL <state>`: the last one per node is recorded in `Result.Final`. The ready-made check `sim.Converge` fails when the nodes' last `FINAL` lines differ or a node never printed one.

The other ready-made check is `sim.AtMostOnce(prefix)`, which fails when the same `<prefix><key>` line appears twice in a run.

**Structured events.** For the common cases you do not have to parse lines. A guest imports `go.escoza.com/mangosim/mangosim` (the package `mangosim`, in the `mangosim/` directory of the module) and calls `mangosim.Event("effect", "id", key)`, which prints `EV effect id=<key>`; a guest that prints that line with `fmt` gets the same result; the invariant kit then checks at-most-once effects, acknowledged-means-applied, leases and fencing tokens, convergence and linearizability of a key-value history on every seed, with no check written by you. For leases, the authority that grants and releases the lease emits `mangosim.Event("lease.acquire", "lease", name, "holder", id, "ttl", 150*time.Millisecond)` and `mangosim.Event("lease.release", "lease", name, "holder", id)`. The kit checks that no two holders of one lease overlap in virtual time: a hold is the half-open interval `[acquire, end)`, and it ends at the first of the ttl running out, a `lease.release` by that holder, or that holder acquiring again. With no `ttl` the lease is held until released, so a holder that crashes without a release keeps it forever and the next grant is a violation. The event kinds are in the [invariant kit reference](../checker/SPEC.md#appendix-the-invariant-kit-event-reference) (also reachable from [KIT.md](../checker/KIT.md)); `Scenario.Kit` tunes it.

## Faults

Beyond `Partitions` and `Kills`, every fault is set in `Tune` through `host.Config` (import `host`). Faults you list explicitly happen at the time you give; `RandFaults` plans more from the seed. What each fault does is in [concepts](concepts.md#the-simulated-network-simnet) and [the disk section](concepts.md#the-simulated-disk); how each compares with Linux is in [grounding.md](grounding.md).

```go
Tune: func(c *host.Config) {
	c.Net.DropProb = 0.05       // a segment is resent after the retransmit timeout
	c.Net.LossProb = 0.002      // a segment is lost for good; the connection resets
	c.Net.PartitionDrops = true // partitions drop segments instead of holding them
	c.Disk.Torn = true          // a power loss keeps a random subset of dirty sectors
	c.Disk.EIOProb = 0.001
	c.Disk.FsyncLat = 2 * time.Millisecond
	c.Kills = append(c.Kills, host.Kill{Node: 1, At: time.Second, RestartAt: 2 * time.Second, PowerLoss: true})
	c.Pauses = append(c.Pauses, host.Pause{Node: 0, At: 1500 * time.Millisecond, Dur: 400 * time.Millisecond})
	c.ClockSteps = append(c.ClockSteps, host.ClockStep{Node: 1, At: 3 * time.Second, Mono: time.Second, Real: -time.Hour})
	c.RandFaults = 2 // two more faults, drawn from the seed in [0.5 s, Stop/2)...
	c.FaultMix = host.FaultMix{Partition: 2, Kill: 1, Pause: 1} // ...with these weights
},
```

Other knobs you are likely to want, set the same way:

| knob | effect |
|---|---|
| `c.Net.ResetProb` | per-segment chance that the connection is reset (an RST to both ends) |
| `c.Net.Partitions` | explicit partitions: `host.Partition{From: time.Second, To: 2 * time.Second, Side: []int{0}}` cuts node 0 off from all others; `OneWay: true` cuts only traffic leaving `Side` |
| `c.Disk.LostFsyncProb` | per-fsync chance that an fsync returns success and persists nothing |
| `c.Disk.ENOSPCProb` | per-call chance of an injected `ENOSPC` on a write or fallocate that needs a new block, a mkdir, and a create or rename as the `-fs` profile lets a full disk fail them |
| `c.Disk.FsyncErr` | what a failed fsync does: `disk.FsyncErrPosix` (the default; the data stays dirty) or `disk.FsyncErrLinux` (a retry succeeds without the data), from `go.escoza.com/mangosim/disk` |
| `c.Disk.FileSyncCommitsJournal` | ext4-like: an fsync of a file also makes pending creates, renames and unlinks durable |
| `c.SlowDisks` | `host.SlowDisk{Node, At, Dur, Factor}` multiplies that node's fsync latency by `Factor` in `[At, At+Dur)` |
| `c.SlowIOs` | `host.SlowIO{Node, At, Dur, Factor}` does the same for reads, writes and metadata calls |
| `c.Servers` | as `Scenario.Servers`: the random faults pick only nodes `0..Servers-1` |

The rest of `host.Config`, `host.NetConfig` and `disk.Mode` have a doc comment on each field: `go doc host Config`, `go doc host NetConfig`, `go doc disk Mode`.

**Restarting node 0.** `Scenario.Kills` never picks node 0, but an explicit `host.Kill` may name any node. A `Kill` with `RestartAt` 0 leaves the node down for the rest of the run. For a store whose server is node 0:

```go
Tune: func(c *host.Config) {
	c.Disk.Torn = true
	// Power-cut the server at 3 s and start it again at 3.5 s.
	c.Kills = append(c.Kills, host.Kill{Node: 0, At: 3 * time.Second, RestartAt: 3500 * time.Millisecond, PowerLoss: true})
},
```

The trace then shows `n0.0 KILL (power loss)`, a `disk crash:` line, and the new incarnation's lines as `n0.1`. The coverage line counts this under `power loss`, not `kill`.

**The random mix.** `FaultMix` gives an `int` weight per kind: `Partition`, `OneWay`, `IsolateLeader`, `Kill`, `PowerLoss`, `PowerLossAll`, `Pause`, `ClockStep`, `SlowDisk`, `SlowIO`, and the lasting disk states `DiskFull`, `BadRange`, `FSReadonly`, `FSShutdown`. The zero value uses the default weights: `Partition` 3, `OneWay` 2, `IsolateLeader` 3, `Kill` 2, `PowerLoss` 3, `PowerLossAll` 1, `Pause` 2, `ClockStep` 2, the rest 0. Unlike `Scenario.Kills`, every kind picks its targets from `0..Servers-1` **node 0 included**. A mix `Partition` cuts a random minority of the servers off from every other node for 0.2 to 3 s; a mix `Kill` or `PowerLoss` always restarts its node after 0.1 to 2 s; `IsolateLeader` cuts off whichever node last printed a `LEADER` line, so it does nothing in a guest that never prints one. A `Tune` that sets `RandFaults` next to `Faults: true` adds the mix's faults to the default ones; it does not replace them.

**Aiming a power loss.** A power loss in an idle gap loses nothing: `sectors kept 0/0` on its `disk crash:` line means no write was unsynced at the crash. Aim the kills at moments the guest is mid-write and spread several across the workload. `c.Disk.FsyncLat` widens the window: at 0, the default, an fsync takes no virtual time, so a crash never catches one in flight; at 50 ms each fsync takes 25 to 75 ms and takes effect only at its end:

```go
Tune: func(c *host.Config) {
	c.Disk.Torn = true
	c.Disk.FsyncLat = 50 * time.Millisecond // each fsync holds 25-75 ms of virtual time
	// Cut power at 1 s, 3 s and 5 s: inside the workload, not in an idle gap.
	for _, at := range []time.Duration{time.Second, 3 * time.Second, 5 * time.Second} {
		c.Kills = append(c.Kills, host.Kill{Node: 0, At: at, RestartAt: at + 500*time.Millisecond, PowerLoss: true})
	}
},
```

Which writes survive a crash, and which sync calls make them durable (a new file also needs an fsync of its directory), is in [concepts](concepts.md#the-simulated-disk).

## Reading the results

Each seed ends in one of these ways; the summary counts violating, inconclusive and errored separately:

- **violating**: a check returned a message, a node crashed, or a guest printed `VIOLATION`. The seed gets `mangosim-out/<name>/fail/<seed>/` with the trace, `report.txt` and `faults.json`, and a `replay:` command. This seed is a failure to triage.
- **inconclusive**: no violation, but a check could not decide: a `mangosim.Event` line was malformed, or a key-value history was too large for the linearizability checker to settle in its time limit. It is **not clean** and it fails the run. Fix the event, or raise the limit ([KIT.md](../checker/KIT.md)). A scenario with no `mangosim.Event` lines never sees it.
- **errored**: no verdict. The host could not run the seed, the host panicked, or the seed hit `Scenario.Timeout` (its reason starts with `timeout:`; usually a guest spinning without yielding, see [troubleshooting](troubleshooting.md#a-run-hangs-or-times-out)). Never counted as clean. The reasons are in `mangosim-out/<name>/summary.jsonl`.
- **clean**: none of the above, reported as "no violation reported". Over N seeds that says no sampled run broke your checks, not that none can, and not even that the faults did anything. Detection of a bug class is shown only by a planted-bug canary on the same options: read the next section.

`mangosim test` exits 0 when every seed of every scenario is clean, and non-zero otherwise; an inconclusive seed fails it even when `go test` itself passed. A replay under `go test` that reproduces a failure also exits 1; read the message ("replay REPRODUCED the failure"). `mangosim replay <trace>` gives each outcome its own exit code: 0 reproduced and clean, 1 reproduced with violations (or inconclusive), 2 refused or could not run, 3 the run differs from the recording. A replay uses the environment of your shell, not of the recording: see [Switching between a fixed and a buggy variant](#switching-between-a-fixed-and-a-buggy-variant) for a test that reads an environment variable.

**Keeping the trace of a clean seed.** Only seeds that did not pass get a trace on disk. To read a clean one, add a check that always fails and run that seed alone:

```go
s.Check = append(s.Check, func(r *sim.Result) []string { return []string{"keep trace"} })
```

```sh
mangosim test . -run '^TestCounter$' -seeds 7:7
```

The seed is then reported as violating with `keep trace`, and `mangosim-out/<name>/fail/7/trace.txt` holds its trace. A check reads the finished run and changes nothing in it. Inside a check, `r.Trace` holds the same text, and `r.DiskCrashes` ([stable](compatibility.md#go-packages)) counts the disk crashes a seed ran: one per `disk crash:` line in `r.Trace`.

**`mangosim sweep` seeds.** `mangosim sweep` (the built-in Raft sweep, not `mangosim test`) bounds each seed's wall time with `-seed-timeout` (default 10m0s; `0` turns it off). A seed past it is recorded as errored with a reason that starts with `wall limit:` and listed in `shard.json` as `wall_limit_seeds`. The limit is checked between scheduler steps, so a guest that does not yield is not bounded by it; `-seed-timeout-preempt` also stops a spinning guest, making it about 1.5-1.9x slower (kv 1.52x, raft 1.87x), and its stops start with `timeout:`.

**The quickstart's run, step by step.** The [quickstart](quickstart.md) keeps only its commands and their output. What it said about them, for a checkout at `/home/you/mangosim`:

- *Install.* `mangosim` comes from a release binary, from `go install go.escoza.com/mangosim/cmd/mangosim@latest`, or from a checkout with `go install ./cmd/mangosim`, the line the quickstart runs. On a first run `go` prints `go: downloading ...` lines; otherwise there is no output. The binary lands in `$(go env GOBIN)`, or in `$(go env GOPATH)/bin` when `GOBIN` is not set, which is often not on your `PATH`. Put that directory first on `PATH` for this shell (and in your shell profile to keep it). The last line prints the installed binary's path, in one of the two directories above. It goes first, not last, so that an older `mangosim` already on `PATH` does not win: if `command -v mangosim` prints another path, that is what would run.
- *The example.* Node 0 is the server; nodes 1 and 2 are clients that charge an account and retry on timeout. The server keeps an idempotency-key store, so a retried charge must take effect only once. Every run injects one network partition and one kill and restart of a client, at times the seed picks. The first run is the service with the bug fixed, run once for each of 50 seeds. A seed decides network delays, which node runs next, and when the faults fire.
- *The planted bug.* It is off by default so that `go test ./...` stays green. `go test`'s own output comes first; the summary `mangosim` prints at the end is the part to read. 22 of the 50 seeds are violating: the check "no idempotency key is charged twice" failed. Each violating seed gets its own lines: what broke, a `replay:` command and a `view:` command. (The `httpretry-fixed` block is the run from step 2: the fixed test runs here too.) The seed list in the quickstart is trimmed: the real output lists more violating seeds (five in the run shown) before the `... and 17 more` line.
- *The replay.* Copy the `replay:` line of the first violating seed in your own output and run it. (That is seed 4 in the run shown; built by another Go, it is another seed.) The line starts with `cd` and uses absolute paths, so it works from any directory. `mangosim replay mangosim-out/httpretry-buggy/fail/4/trace.txt` runs the same replay. If you see "DIFFERS" or "refusing to replay" instead, the run did not reproduce: see [replay](concepts.md#replay).
- *The viewer.* `trace.html` is one self-contained file: no server, no network. It draws one lane per node, the TCP segments between them as rungs from lane to lane, and the faults, and a click on a mark takes you to its trace line. Its invariant boxes come from the built-in Raft checks, so for this trace they say "NOT CHECKED: no raft events in this trace".

In the run shown, seed 4 charged the key `c2-pay-1` twice. The server's log in its trace shows it:

```sh
grep -n "c2-pay-1" mangosim-out/httpretry-buggy/fail/4/trace.txt
```

```
80:0.461117268 n0.0  | EV effect id=c2-pay-1
81:0.463161012 n0.0  | EV effect id=c2-pay-1
98:0.532065605 n2.0  | EV ack id=c2-pay-1
174:1.422394030 n2.1  | EV ack id=c2-pay-1
```

The numbers on the left are **virtual time** in seconds; `n0.0` is node 0 in its first life. A few lines above them, the trace shows why:

```
0.000000000 sim   plan partition [0] 147.796637ms..426.973037ms
...
0.327828686 net   held SYN n2->n0 by partition until 426.973037ms
0.327828686 n2.0  dial n0:8080 conn=7 fd=6 syn@431.117268ms
0.431117268 net   conn=7 deliver 144B e5b9b431 to n0.0
...
0.433161012 net   conn=5 deliver 144B e5b9b431 to n0.0
```

A partition cut node 0, the server, off from 0.15 s to 0.43 s. Client 2 sent the payment, and the partition held its first copy; the client retried on a second connection. When the partition healed, two copies of the same 144-byte request (same hash `e5b9b431`) reached the server 2 ms apart, the retry first. The buggy handler looks the key up, releases the lock, and only then charges and records it, so both found no record and both charged.

**What is in `mangosim-out/`.** After the quickstart's two runs:

```
mangosim-out/httpretry-buggy/summary.jsonl         one record per seed
mangosim-out/httpretry-buggy/shard.json            totals, written last
mangosim-out/httpretry-buggy/fail/4/trace.txt      the trace, with a header that pins the build
mangosim-out/httpretry-buggy/fail/4/report.txt     the violations and the replay and view commands
mangosim-out/httpretry-buggy/fail/4/faults.json    the faults planned for this seed
mangosim-out/httpretry-fixed/                      the same files for the fixed test from step 2 (no fail/ directory: no seed failed)
mangosim-out/.gitignore                            the single line "*", so a git repository leaves the sweep out of git status (written when it is missing; a file that is there is kept)
```

Only failing seeds get a `fail/<seed>/` directory. A re-run of the same scenario replaces its directory.

## My sweep is clean: is that meaningful?

Not necessarily. "Clean" means no violation **in the runs the sweep exercised**, and a fault can be a no-op: a partition that holds nothing, a kill before the client has started. So the summary says, per scenario, in how many seeds each kind of fault **hit during the workload**. The counts are read off the trace, so the same seeds give the same numbers. They count fault hits, not outcomes: a buggy and a fixed variant of one service can print the same coverage line, and only the violating count differs.

The example is a leader (node 0) with two followers and a client, in `sim/testdata/replguest` of the checkout (a complete program you do not need to write). The client puts ten keys and prints `ACK <key>` when the leader answers; a follower prints `APPLIED <key>` when it gets a write. The planted bug: the leader forwards each write to the followers fire-and-forget and acknowledges at once. The test, `repl_test.go`, goes in the module of the first example:

```go
package mine

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/sim"
)

// Every acknowledged key must have reached both followers (nodes 1 and 2).
func ackedMeansReplicated(r *sim.Result) []string {
	applied := map[string]bool{}
	for _, l := range r.Lines("APPLIED ") {
		// l.Text is the whole line, prefix included: "APPLIED k3".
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

// Held partitions only: every forwarded write is late, never lost.
func TestReplicatedPartitionsOnly(t *testing.T) {
	s := replicated(false)
	s.Partitions = 1
	sim.Run(t, s)
}
```

With `Partitions: 1` the buggy service is clean on 100 seeds:

```sh
mangosim test . -run TestReplicatedPartitionsOnly -seeds 1:100 -j 2
```

```
  TestReplicatedPartitionsOnly 100 seeds 1:100  0 violating  0 inconclusive  0 errored  1.0s
    seeds where each fault hit during the workload (of 100): partition 100 (held traffic 100, dropped traffic 0), message lost 0, kill 0, power loss 0, disk error 0; fired only outside the workload, not counted: held traffic 1; workload window (first to last line a guest printed) starts 3ms..141ms, ends 1.611s..3.17s
    WARNING: clean, but only 0/100 seeds lost any message or crashed any node during the workload; the faults were mostly no-ops or fired outside it, so this sweep says little about message loss or crashes. Consider PartitionDrops (a partition otherwise only holds segments and delivers them after the heal) and Kills, or Faults: true for the default mix.
```

Exit code 0, and the warning is the point: the partition held traffic in every seed, but a held write is delivered at the heal, so it is merely late. How to read the line:

| count | what it tells you |
|---|---|
| `partition N` | seeds in which a partition held or dropped at least one segment during the workload; a partition that touched no traffic is not counted |
| `held traffic` / `dropped traffic` | seeds in which a partition delayed a segment / dropped one (`PartitionDrops`) |
| `message lost` | seeds in which a segment was lost for good: a `LossProb` loss, a `ResetProb` reset, or a dropped segment whose sender gave up resending it. A dropped segment is resent on TCP's backoff, as Linux does, so `dropped traffic 10, message lost 0` is normal ([concepts](concepts.md#the-simulated-network-simnet)) |
| `kill`, `power loss` | seeds in which a node was killed / lost power. A `Kill{PowerLoss: true}` counts under `power loss` only, whoever planned it |
| `disk error` | seeds with an EIO, an ENOSPC or a lost fsync |
| `pause`, `clock step`, `slow disk`, `slow io`, `disk full`, `bad range`, `fs read-only`, `fs shutdown` | shown only when non-zero |
| `fired only outside the workload, not counted` | kinds that fired, but only before the first or after the last line a guest printed |
| `workload window` | the range, over the seeds, of where the workload starts and ends |

The WARNING appears when no seed violated a check and fewer than half of the seeds lost a message or crashed a node during the workload, or when the workload window cannot be determined. If your bug is about messages that never arrive or state that is lost, `message lost` or `kill` should be close to the number of seeds; at 0 the sweep cannot have exercised it. Under plain `go test` the same line and warning are in the test log (`go test -v`).

**Fault windows.** A seed's workload window runs from the first line any guest printed to the last one (`EV` events count), and a fault counts only inside it. `Partitions` and `Kills` fire in the first 1.5 s or so, so a service whose clients start late (it waits 3 s for readiness, say) gets none of them during its workload: the line reads `kill 0 ... fired only outside the workload, not counted: kill 100`. Move the faults into the workload with `Faults: true`, a larger `c.Net.RandWindow` or `c.RandKillWindow`, or explicit `c.Kills`. Print a line when the workload starts and when it ends: a node that prints "started" at 0 s starts the window at 0 s, and a guest that prints nothing has no window, which the summary warns about.

A healthy coverage line still does not mean the faults were the right ones. Sweep more than one mix (held `Partitions` and `Kills`, and `Faults: true`) before you read a no-violation result as meaningful, and add a planted-bug canary on the same options: only a canary that the sweep finds shows that it can detect that kind of bug. The default mix, on the buggy and the fixed leader:

```go
// The buggy and the fixed leader under the default fault mix.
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

```sh
mangosim test . -run 'TestReplicated$' -seeds 1:100 -j 2
```

```
  TestReplicated-buggy     100 seeds 1:100  23 violating  0 inconclusive  0 errored  1.6s
    seeds where each fault hit during the workload (of 100): partition 59 (held traffic 58, dropped traffic 10), message lost 0, kill 82, power loss 0, disk error 0; fired only outside the workload, not counted: held traffic 2, dropped traffic 1, kill 43; workload window (first to last line a guest printed) starts 5ms..461ms, ends 1.623s..7.985s
    seed 7: k4 was acknowledged but never reached n1 (+2 more)
      replay: cd /home/you/mine && MANGOSIM_REPLAY=/home/you/mine/mangosim-out/TestReplicated-buggy/fail/7/trace.txt go test . -run '^TestReplicated$/^buggy$' -count=1
      view:   mangosim view mangosim-out/TestReplicated-buggy/fail/7/trace.txt
    ...
```

Exit code 1: 23 of 100 seeds expose the bug that held partitions never showed. The fixed leader (it forwards synchronously, with retry, and acknowledges after both followers answered) reports no violation under the same mix, and its coverage line says what that result covers: a partition touched traffic in 72 of 100 seeds and a node was killed in 93.

```sh
mangosim test . -run 'TestReplicated$/fixed' -seeds 1:100 -j 2
```

```
  TestReplicated-fixed     100 seeds 1:100  0 violating  0 inconclusive  0 errored  1.3s
    seeds where each fault hit during the workload (of 100): partition 72 (held traffic 71, dropped traffic 22), message lost 0, kill 93, power loss 0, disk error 0; fired only outside the workload, not counted: dropped traffic 1, kill 35; workload window (first to last line a guest printed) starts 9ms..463ms, ends 2.093s..7.986s
```

Three more ways to get a vacuous sweep:

- **A check that cannot fire.** Keep the buggy build as a test that must find something (`TestIdempotencyPlantedBugIsCaught` in `examples/httpretry`).
- **A check that cannot see the damage.** `APPLIED` lines stay in the trace after a follower restarts and loses its state, so the check above cannot catch a restart that forgets data. For state, print `FINAL <state>` from every node and use `sim.Converge`.
- **A crash with nothing to lose.** `power loss N` counts crashes, not crashes that lost anything. A disk sweep means something only if its traces show `disk crash: sectors kept K/D` with `D` > 0 (or `journal ops kept k/J` with `J` > 0 for renames and creates) and the check read the files back after the restart. Have the check return a violation when its observation phase read nothing, the way `sim.Converge` fails when a node never printed a `FINAL`.

## Switching between a fixed and a buggy variant

`mangosim test` passes the sweep settings to `go test`; it does not pass flags to the guest. Make the variant part of the scenario instead: a function from the variant to a `sim.Scenario` whose `Args` adds the guest's flag, run as one subtest per variant, as `TestReplicated` does above. Each subtest gets its own scenario name and output directory (`TestReplicated-buggy`, `TestReplicated-fixed`), and Go's `-run` selects one:

```sh
mangosim test . -run 'TestReplicated$/fixed' -seeds 1:100     # only the fixed variant
mangosim test . -run 'TestReplicated$/buggy' -seeds 1:100     # only the buggy one
```

The replay line keeps the same `-run` pattern, so a failing variant replays as itself.

For one switch over the whole run (a demo that must stay off in `go test ./...`, as `examples/httpretry` does with `MANGOSIM_DEMO_BUG=1`), read an environment variable in the test: `MYSVC_BUGGY=1 mangosim test .` reaches it (under `mangosim exec` your own variables do not, so use `MANGOSIM_DEMO_BUG` there: [the guest's environment](exec.md#the-guests-disk-and-environment)), and `Args` can add the flag when `os.Getenv("MYSVC_BUGGY") != ""`. Set it for the replay too, `MYSVC_BUGGY=1 mangosim replay <trace>`: the trace records the build and the seed, not your environment. Without it the replay runs the other variant and exits 3 (differs) when both variants share one `Scenario.Name`, or exits 2 ("no test of scenario ... ran") when the variable changes the name.

## Fixing a bug and keeping the seed

When you fix the code the guest changes, so old traces are refused (a different `guest_sha256`). Re-run the sweep to confirm the fix. To keep a regression test, keep the scenario and a seed range that failed before (`MANGOSIM_SEEDS=2:2`, or a loop in your test over the known-bad seeds with `sim.Sweep`), not the trace file.
