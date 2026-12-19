<!-- doccheck: start=module -->
# Shrinking a failing seed

By the end of this chapter you will know whether the failing seed you hold can be shrunk today, and how to get a smaller fault plan from it: a `faults.json` file with only the faults the failure needs, which you can run again. Shrinking works for the raft target, for `mangosim exec` runs that had faults injected and failed, and for a failing `mangosim test` (`sim.Run`) seed with `mangosim shrink -sim`. Shrinking is marked experimental in the reference.

The outputs below are copied from recorded runs, with the checkout shown as `/home/you/mangosim` and a scratch module as `/home/you/shrinkdemo`.

## A `mangosim test` trace takes `-sim`, not `-exec`

A failing seed of a `mangosim test` run prints a `shrink:` line under its replay line: `mangosim shrink -sim <trace.txt>`. It reruns the test with smaller fault plans (`MANGOSIM_PLAN`) and keeps the faults the failure needs; `-o` names the plan file, `-class`, `-budget` and `-merge` work as for `-exec`, and the summary ends with a replay line for the shrunk plan. A trace with no test command (a `sim.Sweep` run) is refused with exit 2. Faults a test lists itself (a `Tune` list) are counted as not shrunk.

Giving the same trace to `-exec` is refused:

<!-- doccheck: not run: needs the trace that the quickstart sweep writes; output copied from a recorded run -->
```sh
mangosim shrink -exec mangosim-out/httpretry-buggy/fail/6/trace.txt
```

```text
mangosim shrink: mangosim-out/httpretry-buggy/fail/6/trace.txt is not a mangosim exec trace (target "sim:httpretry-buggy"); mangosim shrink without -exec shrinks raft runs, and mangosim shrink -sim shrinks sim.Run traces
```

Exit code 2. Naming the target instead does not help: `mangosim shrink -target httpretry` exits 2 with `unknown target "httpretry"` and lists the targets it knows. Use `mangosim shrink -sim` for a `sim.Run` trace.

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
mangosim exec: faults: each seed drew its own fault rate, runs per rate: 12 at 1, 13 at 0.3, 15 at 0.1 (MANGOSIM_FAULT_RATE sets one rate for all)
mangosim exec:   fault-fail    TestKeepsData failing seeds [3 8 18 33 35 40]: 6 of 40 seeds fail only under faults: fails under faults (1 disk-eio injected), passes with faults off at this seed
```

Exit code 1. The output's `shrink:` line names the command for one failing seed, and any failing seed's trace works the same way. Each of these six runs had a single fault, which leaves nothing to remove. Raise the rate to get runs with several:

<!-- doccheck: not run: needs the scratch module above; output copied from a recorded run -->
```sh
MANGOSIM_FAULTS=disk MANGOSIM_FAULT_RATE=10 MANGOSIM_SEEDS=1:40 go test -count=1 -exec 'mangosim exec' ./store
```

Now 34 of the 40 seeds fail, and seed 13 had six faults injected. Shrink its trace:

<!-- doccheck: not run: needs the trace written by the run above -->
```sh
mangosim shrink -exec mangosim-out/exec/example.com/shrinkdemo/store/TestKeepsData/13/trace.txt -o shrunk.json
```

```text
run  1  original                                     faults=6 classes=[fail (data_test.go:26)]; keeping "fail (data_test.go:26)"
run  2  drop faults [0 1 2]                          KEPT     faults=3 classes=[fail (data_test.go:26)]
run  3  drop faults [3]                              KEPT     faults=2 classes=[fail (data_test.go:26)]
run  4  drop faults [4]                              KEPT     faults=1 classes=[fail (data_test.go:26)]
run  5  drop faults [5]                              rejected faults=0 classes=[pass]
fault plan: seed 13, 1 fault(s), options MANGOSIM_FAULTS=disk MANGOSIM_FAULT_RATE=10 MANGOSIM_FS=posix
  note: shrunk from mangosim-out/exec/example.com/shrinkdemo/store/TestKeepsData/13/trace.txt: 1 of 6 faults, 5 runs
  0s             disk-eio       n0 disk op #24
mangosim shrink: exec:TestKeepsData: 6 -> 1 faults in 6 runs, keeps "fail (data_test.go:26)" (trace 8b76fe620c29)
mangosim shrink: replay: cd /home/you/shrinkdemo/store && MANGOSIM_PLAN=/home/you/shrinkdemo/shrunk.json MANGOSIM_TIMEOUT=1m0s MANGOSIM_VIRTUAL_LIMIT=1h0m0s MANGOSIM_WATCHDOG=0s MANGOSIM_FS=posix ZONEINFO=/usr/local/go/lib/time/zoneinfo.zip mangosim exec /home/you/shrinkdemo/mangosim-out/exec/example.com/shrinkdemo/store/test-486acf3ab969.wasm -test.paniconexit0 -test.timeout=10m0s -test.count=1 -test.v=true '-test.run=^TestKeepsData$'
```

Exit code 0. One failed write is enough: the other five faults had nothing to do with the failure.

To run the plan, copy the `replay:` line it printed. It fails again with exit code 1. A relative `MANGOSIM_PLAN=shrunk.json` with `go test` fails with `MANGOSIM_PLAN: open shrunk.json: no such file or directory`, because `go test` runs the test binary in the package directory. Give an absolute path instead: `MANGOSIM_PLAN=$PWD/shrunk.json go test -count=1 -exec 'mangosim exec' ./store`.

A shrink refuses a trace whose package directory changed since the run (`the package directory or the time zone database changed since the run, or the simulator's own snapshot files did`), so the test sits in its own `store` directory, away from `mangosim-out`.

An exec trace from a run with no fault plan has nothing to shrink. The flaky-test example runs with `MANGOSIM_FAULTS=none`:

<!-- doccheck: not run: refusal printed by a recorded run on the exec trace from exec.md -->
```sh
mangosim shrink -exec mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt
```

```text
mangosim shrink: mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt has no fault plan (it ran with MANGOSIM_FAULTS=none and the crash helper injected no crash-point: no faults.json beside it): nothing to shrink
```

Exit code 2. To shrink it, run the test again with a fault profile set, as above.

## Shrink a raft seed

The raft commands need the raft guest, `raft.wasm`, in the directory you run them from. Build it once from the module root, with the line from [resuming and forking a run](../concepts.md#resuming-and-forking-a-run), then shrink a seed (or a plan you already have, with `-plan`):

<!-- doccheck: not run: the shrink takes about two minutes; output copied from a recorded run -->
```sh
GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false -modfile=targets/raft/modfiles/raft-4c8f61a.mod -o raft.wasm ./raftguest
mangosim shrink -target raft -seed 415 -o shrunk.json
```

The shrink prints one line per run, then a summary (the wall time varies):

```text
shrunk 6 -> 6 fault(s) in 40 runs (39 shrinking + 1 replay check), wall 58.156s, keeping "log matching (stored entries)"
```

Exit code 0. Every fault of seed 415 stayed: dropping any one of them lost the violation. The shrink still halved one power-loss window (three times) and cut the workload to one client, so the plan is smaller than the seed even though the fault count is not. Then run the shrunk plan:

<!-- doccheck: not run: needs raft.wasm and the shrunk.json written above -->
```sh
mangosim raftsim -plan shrunk.json
```

```text
  VIOLATION log matching: entry (index 100, term 6) stored as type/hash 0/cdd8256e by n2.1 and 4/811c9dc5 by n1.1
```

Exit code 1: the violation reproduced from the shrunk plan. Other registered targets are refused with `has no mangosim shrink yet`.

## What shrinking does and what it may not do

Both shrinks remove faults, halve fault windows and run again after every step. Both may merge two faults of the same kind into one; the plan is then marked derived and is no longer a subset of the original (`NOT A SUBSET`), and `-merge=false` keeps to subsets. Both stop at `-budget` runs; running out ends the summary with `(budget reached: may not be minimal; raise -budget)`.

- **`mangosim exec` keeps the exact failure.** A step stays only if the run fails in the same place. There is no `-class` flag.
- **Raft keeps the class.** A step stays if the same class of violation occurs; `-class` picks it. Raft also resets random knobs toward their defaults and shrinks the client workload; `mangosim shrink -exec` resets the `MANGOSIM_KNOBS` pins its plan carries (`-unrandomise`, on by default).

The defaults and every flag are in [`mangosim shrink`](../cli.md#mangosim-shrink-experimental).

Next: [viewing a trace](07-view.md).

Reference: [shrink](../concepts.md#shrink), [`mangosim shrink`](../cli.md#mangosim-shrink-experimental), [`mangosim report`](../cli.md#mangosim-report-experimental).
