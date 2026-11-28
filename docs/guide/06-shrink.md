<!-- doccheck: start=module -->
# Shrinking a failing seed

By the end of this chapter you will know whether the failing seed you hold can be shrunk today, and how to get a smaller fault plan from it: a `faults.json` file with only the faults the failure needs, which you can run again. Shrinking works for the raft target and for `mangosim exec` runs that had faults injected and failed. It does not work for a `mangosim test` (`sim.Run`) trace. Shrinking is marked experimental in the reference.

The outputs below are copied from recorded runs, with the checkout shown as `/home/you/mangosim` and a scratch module as `/home/you/shrinkdemo`.

## A `mangosim test` trace is refused

Seed 2 of the buggy payment service from [reading the results](04-reading-results.md) is a `sim:` trace. Shrinking it fails at once:

<!-- doccheck: not run: needs the trace that the quickstart sweep writes; output copied from a recorded run -->
```sh
mangosim shrink -exec mangosim-out/httpretry-buggy/fail/2/trace.txt
```

```text
mangosim shrink: mangosim-out/httpretry-buggy/fail/2/trace.txt is not a mangosim exec trace (target "sim:httpretry-buggy"); mangosim shrink without -exec shrinks raft runs
```

Exit code 2. Naming the target instead does not help: `mangosim shrink -target httpretry` exits 2 with `unknown target "httpretry"` and lists the targets it knows. There is no shrinker for a `sim.Run` scenario today.

## Shrink an exec run that failed under faults

`mangosim exec` injects faults only when `MANGOSIM_FAULTS` names a profile ([settings](../exec.md#the-settings-you-will-use)), and a fault needs a disk call or a TCP segment inside the test. The repository's examples have none under `mangosim exec`: they report `1 of 1 tests had no fault injected at any seed`, and shrinking them gives `0 -> 0 faults`. So this section uses a small test in a scratch module:

<!-- doccheck: not run: builds a scratch module outside the checkout; run by hand, output copied -->
```sh
mkdir -p /home/you/shrinkdemo/store && cd /home/you/shrinkdemo
go mod init example.com/shrinkdemo
```

Save this as `store/data_test.go`:

```go
package store

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// TestKeepsData drops the write errors, so an injected disk error
// shows up only as a file with the wrong contents.
func TestKeepsData(t *testing.T) {
	p := filepath.Join(t.TempDir(), "data")
	want := bytes.Repeat([]byte("mango"), 2000)
	for round := 0; round < 4; round++ {
		f, err := os.Create(p)
		if err != nil {
			t.Skip("create failed")
		}
		for off := 0; off < len(want); off += 1000 {
			f.Write(want[off : off+1000])
		}
		f.Close()
		got, _ := os.ReadFile(p)
		if !bytes.Equal(got, want) {
			t.Fatalf("read back %d bytes, want %d", len(got), len(want))
		}
	}
}
```

Run it with disk faults from the module root:

<!-- doccheck: not run: needs the scratch module above; output copied from a recorded run -->
```sh
eval "$(mangosim env)"
MANGOSIM_FAULTS=disk MANGOSIM_SEEDS=1:40 go test -count=1 -exec 'mangosim exec' ./store
```

```text
mangosim exec: example.com/shrinkdemo/store: 1 tests x seeds 1:40 (faults disk): 1 fault-fail
mangosim exec: faults: 0 of 1 tests had no fault injected at any seed (their passes say nothing about faults)
mangosim exec:   fault-fail    TestKeepsData failing seeds [3 8 16 17 18 20 22 30 31 33 ... (13)]: 13 of 40 seeds fail only under faults: fails under faults (1 disk-eio injected), passes with faults off at this seed
```

Exit code 1. The output's `shrink:` line names the command for one failing seed, and any failing seed's trace works the same way. Seed 17 had two faults injected. Shrink its trace:

<!-- doccheck: not run: needs the trace written by the run above -->
```sh
mangosim shrink -exec mangosim-out/exec/example.com/shrinkdemo/store/TestKeepsData/17/trace.txt -o shrunk.json
```

```text
mangosim shrink: exec:TestKeepsData: 2 -> 2 faults in 4 runs, keeps "fail (data_test.go:26, testing.go:1619)" (trace 0d528f2ab1d6)
mangosim shrink: replay: cd /home/you/shrinkdemo/store && MANGOSIM_PLAN=/home/you/shrinkdemo/shrunk.json MANGOSIM_TIMEOUT=1m0s MANGOSIM_VIRTUAL_LIMIT=1h0m0s MANGOSIM_WATCHDOG=0s mangosim exec /home/you/shrinkdemo/mangosim-out/exec/example.com/shrinkdemo/store/test-abf57d0dbcc9.wasm -test.paniconexit0 -test.timeout=10m0s -test.count=1 -test.v=true '-test.run=^TestKeepsData$'
```

Exit code 0. Both faults stayed: with either one alone the test failed as `fail (data_test.go:26)`, not the exact failure it started from.

To run the plan, copy the `replay:` line it printed. It fails again with exit code 1. A relative `MANGOSIM_PLAN=shrunk.json` with `go test` fails with `MANGOSIM_PLAN: open shrunk.json: no such file or directory`, because `go test` runs the test binary in the package directory. Give an absolute path instead: `MANGOSIM_PLAN=$PWD/shrunk.json go test -count=1 -exec 'mangosim exec' ./store`.

A shrink refuses a trace whose package directory changed since the run (`the package directory or the time zone database changed since the run`), so the test sits in its own `store` directory, away from `mangosim-out`.

An exec trace from a run with no fault plan has nothing to shrink. The flaky-test example runs with `MANGOSIM_FAULTS=none`:

<!-- doccheck: not run: refusal printed by a recorded run on the exec trace from exec.md -->
```sh
mangosim shrink -exec mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt
```

```text
mangosim shrink: mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt has no fault plan (it ran with MANGOSIM_FAULTS=none): nothing to shrink
```

Exit code 2. To shrink it, run the test again with a fault profile set, as above.

## Shrink a raft seed

The raft commands need the raft guest, `raft.wasm`, in the directory you run them from. Build it once from the module root, with the line from [resuming and forking a run](../concepts.md#resuming-and-forking-a-run), then shrink a seed (or a plan you already have, with `-plan`):

<!-- doccheck: not run: the shrink takes over a minute; output copied from a recorded run -->
```sh
GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false -modfile=targets/raft/modfiles/raft-4c8f61a.mod -o raft.wasm ./raftguest
mangosim shrink -target raft -seed 1 -o shrunk.json
```

The shrink prints one line per run, then a summary (the wall time varies):

```text
shrunk 6 -> 2 fault(s) in 26 runs (25 shrinking + 1 replay check), wall 1m14.262s, keeping "log matching (stored entries)"
NOT A SUBSET of the original run (merged or moved faults, or a reset knob that shapes the seeded draw: merge faults 5+4 (isolate-leader) into id 4 at 2.237850983s for 3.309272303s, fault 3 moved -150ms); -merge=false keeps to subsets
```

Exit code 0. Then run the shrunk plan:

<!-- doccheck: not run: needs raft.wasm and the shrunk.json written above -->
```sh
mangosim raftsim -plan shrunk.json
```

```text
  VIOLATION log matching: entry (index 61, term 4) stored as type/hash 4/811c9dc5 by n0.0 and 0/b18f3ab5 by n2.0
```

Exit code 1: the violation reproduced from the two faults. Other registered targets are refused with `has no mangosim shrink yet`.

## What shrinking does and what it may not do

Both shrinks remove faults, halve fault windows and run again after every step. Both may merge two faults of the same kind into one; the plan is then marked derived and is no longer a subset of the original (`NOT A SUBSET`), and `-merge=false` keeps to subsets. Both stop at `-budget` runs; running out ends the summary with `(budget reached: may not be minimal; raise -budget)`.

- **`mangosim exec` keeps the exact failure.** A step stays only if the run fails in the same place. There is no `-class` flag.
- **Raft keeps the class.** A step stays if the same class of violation occurs; `-class` picks it. Raft only: it also resets random knobs toward their defaults and shrinks the client workload.

The defaults and every flag are in [`mangosim shrink`](../cli.md#mangosim-shrink-experimental).

Next: [viewing a trace](07-view.md).

Reference: [shrink](../concepts.md#shrink), [`mangosim shrink`](../cli.md#mangosim-shrink-experimental), [`mangosim report`](../cli.md#mangosim-report-experimental).
