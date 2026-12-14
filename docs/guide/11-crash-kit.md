<!-- doccheck: start=module -->
# Test a store with the crash kit

[Chapter 10](10-crash-recovery.md) had you write both halves of a crash test: the writes, and the check of what survived. The crash kit writes them for you. You, or your coding agent, write only the calls that open the store and reach its data, about 25 lines; the kit runs a seeded workload on the store, cuts the power at a disk operation the seed picks, reopens the store on what survived, and checks it against a model of every call the store acked. By the end of this chapter you will have run the kit on an example store, seen a planted bug fail on a named rule, and started a crash test in a package of your own with `mangosim init crash`. The kit (the package `mangosim/crashtest` and `mangosim init crash`) is experimental: every name in it may change in a 0.x release ([compatibility](../compatibility.md#go-packages)).

The outputs below are copied from recorded runs with Go 1.27.3, with the checkout shown as `/home/you/mangosim`. Times differ on your machine; the seeds and the operation numbers should not.

## What the kit checks

A workload is a seeded sequence of store calls. Every value it writes describes itself: a header that names the workload seed, the key or position and the version, a body filled from a seeded stream, and a CRC32. So the check can tell from the bytes alone the acked value from an older one, and both from torn or foreign bytes. The workload runs inside `crashtest.CrashRecover`, so under `mangosim exec` the power goes at one disk operation the seed picks ([chapter 10](10-crash-recovery.md#the-problem) has the disk model); then the kit opens the store again on what survived and reads everything back.

The check has four rules. A failure message starts with the rule's id, so a script, a report and an agent can match it:

| rule | key-value store | append-only log | queue |
|---|---|---|---|
| `opens-after-crash` | opening the store on the surviving bytes returns an error or panics | same | same |
| `prefix-consistency` | a key holds bytes the workload never wrote there, or the value of a call that had not started when the power went | the records read back are not records 1 to m, whole and in order, for some m, or go past the last append that started | the messages drained are not one in-order run with no hole and no duplicate, or go past the last push that started |
| `acked-survives` | the last acked call on a key was a put, and the key is absent or holds an older value | fewer records than the last acked append | an acked push that no started pop could have taken is missing |
| `no-resurrection` | the last acked call on a key was a delete, and the key holds an older value | not checked: the log shape has no remove | with `DurablePop`, a message whose pop was acked comes back |

The rules are checked in that order, and the first one broken fails the test, after every violation (at most 10, then a count) is logged. A call is acked when it returned nil or, when the store value sets `Sync`, when the next `Sync` after it returned nil. A run in which no call was acked fails with `crashtest: vacuous run` instead of passing, and so does a store that wrote nothing in the directory it was opened on. Under plain `go test` there is no crash, and the same check compares the reopened store with the model exactly.

## The three shapes

Pick the shape from what the store documents:

| shape | the store calls you wire | the test calls | `mangosim init crash` | example in this repository |
|---|---|---|---|---|
| key-value | `Put`, `Delete`, `Get`, `Close`, optional `Sync` | `crashtest.RunKV` with a `crashtest.KVWorkload` | `-shape kv` | `examples/crashkv` |
| append-only log | `Append`, `Records`, `Close`, optional `Sync` | `crashtest.RunLog` with a `crashtest.LogWorkload` | `-shape log` | `examples/crashlog` |
| queue | `Push`, `Pop`, `Close`, optional `Sync` | `crashtest.RunQueue` with a `crashtest.QueueWorkload` | none yet: write it by hand | `examples/crashqueue` |

A store none of the three can drive (batches, transactions) can still use the kit's model: `crashtest.NewKVModel` records the calls your own code makes inside `CrashRecover`, and `KVModel.Check` judges the reopened store with the same rules (`examples/crashkv/model_test.go`).

A workload's knobs are fields of its workload value, and zero means the default: `Ops` (200 calls), `MaxValue` (512 bytes) and `Seed` (under `mangosim exec`, drawn from the run's seed, so each seed runs another workload and a replay the same one; under plain `go test`, 1). `KVWorkload` also has `Keys` (16) and `Clients` (1 goroutine; each client owns its own keys, so set it above 1 only for a store documented as safe for concurrent use). `QueueWorkload.DurablePop` says the store promises that a pop is durable; without it, a popped message may come back after a crash (at-least-once delivery). The first line a workload logs repeats its settings, as in `crashtest: kv workload gen=1 seed=... ops=200 keys=16 clients=1 sync=call`.

## Try it on the example

`examples/crashkv` is a log-structured key-value store with planted bugs. Its test is a filled-in kit test:

```go
func TestCrashKV(t *testing.T) {
	bug, err := ParseBug(os.Getenv("MANGOSIM_DEMO_BUG"))
	if err != nil {
		t.Fatal(err)
	}
	chunk := knob.Choice("read-chunk", defaultChunk, 16<<10, 64<<10, 256<<10, 1<<20)
	crashtest.RunKV(t, crashtest.KVWorkload{MaxValue: 16 << 10, Open: func(dir string) (crashtest.KVStore, error) {
		s, err := Open(dir, bug, chunk)
		if err != nil {
			return crashtest.KVStore{}, err
		}
		return crashtest.KVStore{Put: s.Put, Delete: s.Delete, Get: s.Get, Close: s.Close}, nil
	}})
}
```

The store's calls are durable when they return, so `Sync` stays nil. `MaxValue` is 16 KiB so that values span pages, and the read chunk is a store option drawn per seed ([chapter 10](10-crash-recovery.md#try-the-stores-own-options)). Install `mangosim` as in [running your existing tests](02-run-existing-tests.md#try-it-on-the-example), then run the example's tests natively first, with the race detector:

```sh doccheck
go install ./cmd/mangosim
bin="$(go env GOBIN)"; export PATH="${bin:-$(go env GOPATH)/bin}:$PATH"
```

```sh doccheck
go test -race -count=1 ./examples/crashkv
```

```text
ok  	go.escoza.com/mangosim/examples/crashkv	3.108s
```

Exit code 0. No power is cut natively, so this run checks the glue and the store with no crash. Then point `go` at the simulator:

```sh doccheck
eval "$(mangosim env)"
```

`MANGOSIM_DEMO_BUG=nosync` selects a store whose `Put` returns before its fsync. Run it on 50 seeds:

<!-- doccheck: not run: the run exits 1 on the planted bug, as a tagged block may not -->
```sh
MANGOSIM_DEMO_BUG=nosync MANGOSIM_SEEDS=1:50 go test -count=1 -timeout 0 -exec "mangosim exec" ./examples/crashkv
```

```text
=== RUN   TestCrashKVModel
    kv_model_api.go:104: crashtest: acked-survives: key k000004: absent, want put version 4 (began after candidate 65, acked at 66); crash after candidate 67
    kv_model_api.go:104: crashtest: acked-survives: key k000005: holds the older value of put version 6 (began after candidate 53, acked at 54), want put version 8 (began after candidate 63, acked at 64); crash after candidate 67
    kv_model_api.go:104: crashtest: acked-survives: key k000006: absent, want put version 8 (began after candidate 66, acked at 67); crash after candidate 67
    rules.go:141: acked-survives: key k000004: absent, want put version 4 (began after candidate 65, acked at 66); crash after candidate 67 (seed=16442401177709009670)
--- FAIL: TestCrashKVModel (0.04s)
=== RUN   TestCrashKV
    kv.go:345: crashtest: kv workload gen=1 seed=5317317372947428216 ops=200 keys=16 clients=1 sync=call
    kv.go:468: crashtest: acked-survives: key k000000: holds the older value of put version 1 (began after candidate 57, acked at 58), want put version 2 (began after candidate 63, acked at 64); crash after candidate 67
    kv.go:468: crashtest: acked-survives: key k000001: absent, want put version 4 (began after candidate 66, acked at 67); crash after candidate 67
    kv.go:468: crashtest: acked-survives: key k000005: holds the older value of put version 3 (began after candidate 56, acked at 57), want put version 4 (began after candidate 62, acked at 63); crash after candidate 67
    kv.go:468: crashtest: acked-survives: key k000010: holds the older value of put version 3 (began after candidate 49, acked at 50), want put version 4 (began after candidate 64, acked at 65); crash after candidate 67
    rules.go:141: acked-survives: key k000000: holds the older value of put version 1 (began after candidate 57, acked at 58), want put version 2 (began after candidate 63, acked at 64); crash after candidate 67 (seed=5317317372947428216)
--- FAIL: TestCrashKV (0.05s)
mangosim exec: go.escoza.com/mangosim/examples/crashkv: 15 tests x seeds 1:50 (faults none + crash helper): 2 fault-fail, 13 stable-pass
mangosim exec: faults: 11 of 15 tests had no fault injected at any seed (their passes say nothing about faults)
mangosim exec:   fault-fail    TestCrashKVModel failing seeds [1 2 3 4 5 6 7 8 9 12 ... (37)]: 37 of 50 seeds fail only under faults: fails under faults (1 crash-point injected), passes with faults off at this seed
mangosim exec:     replay: mangosim replay /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/crashkv/TestCrashKVModel/1/trace.txt
mangosim exec:     view:   mangosim view /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/crashkv/TestCrashKVModel/1/trace.txt
mangosim exec:     seed 1 fault plan /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/crashkv/TestCrashKVModel/1/faults.json (1 crash-point; crash-point: power loss after disk op 67 of 158)
mangosim exec:   fault-fail    TestCrashKV failing seeds [1 2 3 5 6 7 8 9 10 11 ... (38)]: 38 of 50 seeds fail only under faults: fails under faults (1 crash-point injected), passes with faults off at this seed
mangosim exec:     replay: mangosim replay /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/crashkv/TestCrashKV/1/trace.txt
mangosim exec:     view:   mangosim view /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/crashkv/TestCrashKV/1/trace.txt
mangosim exec:     seed 1 fault plan /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/crashkv/TestCrashKV/1/faults.json (1 crash-point; crash-point: power loss after disk op 67 of 250)
mangosim exec: unsupported: 0
mangosim exec: report /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/crashkv/report.md
FAIL
FAIL	go.escoza.com/mangosim/examples/crashkv	14.541s
FAIL
```

Exit code 1. The two `plan replay:` lines of the summary are left out above. Two tests fail: `TestCrashKV` through `RunKV`, and `TestCrashKVModel`, which drives the same store through `KVModel`. Read `TestCrashKV`'s lines:

- `crashtest: kv workload gen=1 seed=5317317372947428216 ... sync=call` is the workload this seed ran. `gen=1` is the generator's version; `sync=call` says each call was taken as durable when it returned.
- Each `acked-survives` line is one violation: key `k000000` still holds the older value of put version 1 though its put version 2 was acked at candidate 64, and the power went after candidate 67. A candidate is a disk operation that could be the crash point; the `crash-point: power loss after disk op 67 of 250` in the fault plan is the same operation.
- The last line, from `rules.go`, is the one that fails the test. It starts with the rule id and ends with the workload seed. Each rule fails from its own line of `rules.go`, so `mangosim shrink -exec` keeps a failure on its rule.
- `fault-fail` is the verdict, as in chapter 10: the seed fails with the crash and passes without it.

The [replay](05-replay.md), [shrink](06-shrink.md) and keep-disk steps of [chapter 10](10-crash-recovery.md#replay-the-failing-seed) work the same on these traces. The store without the bug passes the same 50 seeds:

```sh doccheck
MANGOSIM_SEEDS=1:50 go test -count=1 -timeout 0 -exec "mangosim exec" ./examples/crashkv
```

```text
ok  	go.escoza.com/mangosim/examples/crashkv	10.072s
```

Exit code 0. Every acked put and delete was there after each of the 50 crash points.

## Start a crash test in your package

`mangosim init crash` writes the test into a package of yours. To see what it writes, run it on an empty module in a scratch directory:

```sh doccheck
d="$(mktemp -d)"
printf 'module example.com/mystore\n\ngo 1.26\n' > "$d/go.mod"
printf 'package mystore\n' > "$d/store.go"
mangosim init crash -shape kv -dir "$d"
```

```text
wrote /tmp/tmp.HAqsgq9abi/crash_test.go
wrote /tmp/tmp.HAqsgq9abi/AGENTS.md (section mangosim:crash)
next: fill in openCrashKV in that file, then run
  go test -race -count=1 -run '^TestCrashKV$' /tmp/tmp.HAqsgq9abi
  eval "$(mangosim env)"
  MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec "mangosim exec" -run '^TestCrashKV$' /tmp/tmp.HAqsgq9abi
```

Exit code 0. It wrote two files:

- `crash_test.go`, with `TestCrashKV` calling `crashtest.RunKV` and a function `openCrashKV` whose store calls are marked blanks (`TODO(mangosim)`). Until they are filled, the test fails and says so. `-shape log` writes `TestCrashLog` and `openCrashLog` instead. `init` never overwrites a `crash_test.go`.
- `AGENTS.md` at the module root, with a section between the markers `<!-- mangosim:crash begin -->` and `<!-- mangosim:crash end -->`. That section is the recipe below. A later run for another package of the module replaces the section and leaves every byte outside it as it was.

It then prints the two commands to run once the blanks are filled: the native run with the race detector, then the seeds under the simulator.

## The recipe

The recipe is what your coding agent follows to fill the blanks, and what you can follow yourself. `mangosim init crash` writes it into `AGENTS.md`; the text below is the same, byte for byte (the test `TestKitDocs` compares the two).

<!-- crash kit recipe: begin (cmd/mangosim/initdata/agents_crash.md) -->
## Crash tests (mangosim)

This is mangosim's crash-test recipe, for the coding agent that writes the
test. A crash test runs a seeded workload on the store, cuts the power at a
disk operation the seed picks, reopens the store on what survived, and checks
every acked call against a model. Work through the steps in order.

### 1. Pick the shape from the store's documented contract

Read what the store documents (its README, package doc and the doc comments of
its open and write calls), not its code, and pick the shape of those calls:

- **kv**: put, get and delete by key. `mangosim init crash -shape kv` writes a
  test that calls `crashtest.RunKV`.
- **log**: append records, read them all back in order. `-shape log` writes a
  test that calls `crashtest.RunLog`.
- **queue**: push at the tail, pop from the head. `init` has no queue template:
  write the test by hand: it calls `crashtest.RunQueue` with a
  `crashtest.QueueWorkload` whose `Open` returns a `crashtest.QueueStore`
  (`Push`, `Pop`, `Close`, optional `Sync`), as mangosim's
  `examples/crashqueue/store_test.go` does. `Pop` returns ok false and a nil
  error on an empty queue. Set `DurablePop: true` only when the docs promise a
  returned message is gone for good.
- **none of these** (batches, transactions, calls a workload cannot drive):
  drive the store yourself inside `crashtest.CrashRecover`, recording each call
  in `crashtest.NewKVModel` and checking with `KVModel.Check`, as mangosim's
  `examples/crashkv/model_test.go` does.

Run `mangosim init crash -shape kv|log -dir <package dir>` in the package that
can call the store. It never overwrites a `crash_test.go`.

### 2. Fill the blanks

Fill the marked blanks in each `crash_test.go` (every `TODO(mangosim)` line) and
delete the `todo` error:

- Open the store on the `dir` argument, never on a directory of your own: only
  that directory loses power.
- Wire each field to one store call and pass the bytes through unchanged. `Get`
  returns found false and a nil error for an absent key: map the store's
  not-found error to that, do not return it.
- Return every error as it is: no retry, no recover, no ignored error. Under
  the simulator an error ends the workload; natively it fails the test.
- `KVWorkload.Clients`: leave it 0 (one goroutine) unless the docs say the store
  is safe for concurrent use; then set 4.
- Keep the default `Ops` and `Keys`. Raise `MaxValue` when only larger records
  reach a code path (a segment roll, a page split).

### 3. Cite the durability promise and set Sync

In the comment above the open call, quote the sentence where the store
documents when a write survives a power loss, with its file or URL, and turn on
the option that sentence names. Then:

- Durable when the call returns: leave `Sync` nil.
- Durable only after a sync, flush or commit call: set `Sync` to that call.
- No documented promise: do not assume one. Set `Sync` to the documented flush
  call, or, with none, stop and report that the store promises nothing to test.

The workload's first log line says `sync=call` or `sync=Sync`: it must match
the sentence you cited.

### 4. Run the two commands

<!-- doccheck: not run: the recipe runs these in your own module; the example runs them above -->
```sh
go test -race -count=1 -run '^TestCrash' ./...
eval "$(mangosim env)"
MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec "mangosim exec" -run '^TestCrash' ./...
```

The first runs natively with the race detector and no crash, so the reopened
store must match the model exactly; it must pass before the second. The second
runs 200 seeds under the simulator, each with its own workload and crash point.

### 5. On a failure, decide what it is

A kit failure line starts with the rule the store broke, `opens-after-crash`,
`prefix-consistency`, `acked-survives` or `no-resurrection`, and ends with
`(seed=<n>)`. A `crashtest:` line with no rule (a store error, a nil field, a
`vacuous run`) is about the test, not the store.

- **Glue mistake**: the native run fails, a `crashtest:` line names a `TODO` or
  a nil field, the run is vacuous, or `Sync`, `Clients` or `DurablePop`
  disagree with what you cited. Fix the glue and run again.
- **Simulator limit**: the summary says `unsupported`, `inconclusive`, `timeout`
  or `watchdog`, or the failure needs a disk behaviour mangosim lists as a
  limit (`docs/guide/10-crash-recovery.md`, "What the helper does not do", and
  `docs/compatibility.md`). Report it as a limit, not as a store bug.
- **Suspected defect**: `fault-fail` or `flaky` with a rule id, the glue checked
  and the promise cited. Confirm it: `mangosim replay <trace>` (the summary's
  `replay:` line) prints `identical trace` and fails again; `mangosim shrink
  -exec <trace>` keeps the failure; `mangosim replay -keep-disk <new dir>
  <trace>` writes out the disk the crash left. Report the rule line, the seed,
  the cited sentence and the replay command.

Never weaken a check to make it pass: do not lower `Ops`, set `Sync` or
`DurablePop` against the docs, swallow an error or skip a seed.

### In CI

The two commands are one CI job's steps (mangosim's `docs/ci.md`). mangosim's
GitHub Action runs both: its `race` input (default `auto`) runs the native step
on the packages whose tests use the kit, and a `fault-fail` result fails the
job by default.

```text
- uses: <path to mangosim's action directory>
  with:
    packages: ./...
    seeds: 1:200
```
<!-- crash kit recipe: end -->

## What the kit does not do

- **Everything chapter 10's helper does not do.** No process restart, one power loss per `CrashRecover` call, one kind of disk, and only the workload's directory is cut ([what the helper does not do](10-crash-recovery.md#what-the-helper-does-not-do)).
- **One writer for a log or a queue.** The log has one appender, and the queue one pusher and one popper, because the model needs the order of the calls. A bug that needs two appenders at once is out of reach. A key-value workload with `Clients` above 1 runs one goroutine per client, each on its own keys.
- **No maintenance and no second crash.** The workloads run no compaction, merge or garbage collection of their own at chosen points, the log shape has no remove, and the power is lost once: a crash during recovery is not tested.
- **A plan names an operation by its number.** A fault plan's crash point is the n-th disk operation, and it names the same store call only if the workload is the same. The `gen=` of the first log line is the generator's version: a later mangosim with another version runs other calls at the same seed, so re-run the seeds rather than an old plan ([file formats](../compatibility.md#file-formats)).
- **A native run with several clients does not replay.** The goroutines interleave differently each time. Each client owns its keys, so a native failure is still real, but only a run under the simulator replays it.
- **No verdict beyond the seeds.** A pass means the store kept its promise at the crash points the seeds picked, under the durability promise `Sync` encodes. A store wired with `Sync` nil whose calls are not durable on return fails; one wired with a `Sync` it does not need passes for less than it promises.

Next: this is the last chapter. Reference: [crash and recover](../exec.md#crash-and-recover), [compatibility](../compatibility.md#go-packages), [run in GitHub Actions](../ci.md).
