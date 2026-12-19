<!-- doccheck: start=scratch -->
# Test your service

By the end of this chapter you will have a test module in a new directory, a 30-seed sweep that finds a bug in a small service, and a command that replays one failing seed exactly. The service is a counter with a retry bug. This chapter uses `mangosim test`, the entry point for a service you write a scenario for (`sim.Run`). To run a `go test` suite you already have, see [the next chapter](02-run-existing-tests.md).

## The module

Install `mangosim` as in the [quick start](../quickstart.md#1-install): `go install ./cmd/mangosim` in a checkout, `go install go.escoza.com/mangosim/cmd/mangosim@latest`, or a binary from a [release](https://github.com/escoza/mangosim/releases). Your test module is an ordinary Go module that takes the library from the latest release:

```sh doccheck
mkdir mine && cd mine
```

<!-- doccheck: not run: go get downloads the published module from the network, and the two files below are not written here either -->
```sh
go mod init example.com/mine
go get go.escoza.com/mangosim@latest
```

After you have written the two files below, run `go mod tidy` once — after them, not before: until a file of the module imports a mangosim package, `go mod tidy` drops the requirement `go get` added. Without the tidy, `go test` stops with `missing go.sum entry for module providing package github.com/anishathalye/porcupine`.

To test against a local checkout instead, add `replace go.escoza.com/mangosim => /path/to/checkout` to `go.mod`: the right-hand side is the repository root, the directory that holds mangosim's `go.mod`.

## The service

Node 0 serves `/incr`. Node 1 is a client that sends 20 increments and retries each one until it is acknowledged. The bug: an increment is not idempotent, so a retry after a timeout counts twice.

The **guest** is the `main` package that runs one node. It reads its node id from a flag and gets its network from `simnet`. It prints `SEND`, `ACK` and `COUNT` lines for the check to read. Write `guest/main.go`:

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
		// retry until acknowledged
		for {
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

## The test

A test is an ordinary Go test that calls `sim.Run`. It names the guest, the number of nodes and the faults to throw, and lists the **checks** that must hold on every seed. Write `mine_test.go`:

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

The check is not "counted equals acknowledged". A request in flight when the client is killed may be applied and answered to nobody, so the server may count more than were acknowledged.

## Run it

`mangosim test` is `go test` plus a seed range and a summary. Run `go mod tidy` first.

<!-- doccheck: not run: needs the module this page shows as file contents, not commands; exits 1 by design -->
```sh
mangosim test . -seeds 1:30 -j 2
```

It exits 1 and ends with this summary (trimmed at `...`; your paths and times differ):

```text
mangosim: results in mangosim-out
  (violating: a check failed. inconclusive: no violation, but a check could not decide; never a pass, fails the run. errored: no verdict, e.g. a timeout)
  TestCounter              30 seeds 1:30  29 violating  0 inconclusive  0 errored  2.7s
    seeds where each fault hit during the workload (of 30): partition 30 (held traffic 30, dropped traffic 0), message lost 0, kill 30, power loss 0, disk error 0; workload window (first to last line a guest printed) starts 0s..0s, ends 3.214s..4.518s
    seed 1: server counted 30 increments; clients sent 24 and were acknowledged for 24 (want acks <= counts <= sends)
      replay: cd /home/you/mine && MANGOSIM_REPLAY=/home/you/mine/mangosim-out/TestCounter/fail/1/trace.txt go test . -run '^TestCounter$' -count=1
      view:   mangosim view mangosim-out/TestCounter/fail/1/trace.txt
...
```

Read it top down:

- **The counts.** 29 of the 30 seeds broke the check. Faults did not create this bug: [chapter 3](03-faults.md#dropping-partitions) shows it in 13 of 30 seeds with none. [Chapter 4](04-reading-results.md) tells violating, inconclusive and errored apart.
- **The coverage line.** It says how many seeds had each fault land while the client was working. Here a partition and a kill hit every seed. [Chapter 8](08-clean-sweeps.md) is about reading it.
- **One block per failing seed.** It has your check's message, a `replay:` command and a `view:` command.

## Replay one seed

The `replay:` command runs exactly that seed again under `go test`. `mangosim replay mangosim-out/TestCounter/fail/1/trace.txt` does the same and says whether the run was reproduced. `mangosim view` opens the trace as a timeline; its invariant panels are written for the built-in raft target and do not show your own checks today.

Each failing seed also gets its files in `mangosim-out/TestCounter/fail/<seed>/`. Today `mangosim shrink` and resuming or forking a run do not work on a `mangosim test` run; see [concepts](../concepts.md#shrink).

`mangosim-out/` appears in your module as untracked files. Add it to `.gitignore`.

## What a restart means for a check

A killed node comes back as a new **incarnation**: `main` runs again from the top with the same arguments, and only what the node wrote to its simulated disk survives. `Result.Lines(prefix)` returns the lines of every incarnation of every node in time order. Each line carries its node and incarnation, so a check can count per incarnation or keep only the last. [Chapter 3](03-faults.md) says how to aim kills.

## Porting your own service

On wasip1, Go's `net.Listen` and `net.Dial` never reach the simulator, so a guest takes its network from `simnet`, as above. Most servers and clients accept a listener and a dial function, so the change is small. For other cases, see the [porting table](../writing-tests.md#porting-a-service-the-dialer-and-listener-seam).

For common properties you need not parse lines. A guest calls `mangosim.Event` and the invariant kit checks at-most-once effects, convergence and more on every seed: [events and invariants](../writing-tests.md#emitting-events-and-invariants).

Next: [run a test suite you already have](02-run-existing-tests.md).

Reference: [scenario options](../writing-tests.md#scenario-options), [your first test](../writing-tests.md#your-first-test), [replaying a trace](../concepts.md#replay).
