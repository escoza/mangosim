<!-- doccheck: start=module -->
# Test a store with the crash kit

[Chapter 10](10-crash-recovery.md) had you write both halves of a crash test: the writes, and the check of what survived. The crash kit writes them for you. You, or your coding agent, write only the calls that open the store and reach its data, about 25 lines; the kit runs a seeded workload on the store, cuts the power at a disk operation the seed picks, reopens the store on what survived, and checks it against a model of every call the store acked. By the end of this chapter you will have run the kit on an example store, seen a planted bug fail on a named rule, and started a crash test in a package of your own with `mangosim init crash`. The kit (the package `go.escoza.com/mangosim/mangosim/crashtest` and `mangosim init crash`) is experimental: every name in it may change in a 0.x release ([compatibility](../compatibility.md#go-packages)). How often the kit caught the examples' planted bugs, and how often it passed the correct stores, is counted in [detection.md](../detection.md).

The outputs below are copied from recorded runs with Go 1.27.3, with the checkout shown as `/home/you/mangosim`. Times differ on your machine; the seeds and the operation numbers should not.

## What the kit checks

A workload is a seeded sequence of store calls. Every value it writes describes itself: a header that names the workload seed, the key or position and the version, a body filled from a seeded stream, and a CRC32. So the check can tell from the bytes alone the acked value from an older one, and both from torn or foreign bytes. The workload runs inside `crashtest.CrashRecover`, so under `mangosim exec` the power goes at one disk operation the seed picks ([chapter 10](10-crash-recovery.md#the-problem) has the disk model); then the kit opens the store again on what survived and reads everything back.

The check has seven rules. A failure message starts with the rule's id, so a script, a report and an agent can match it:

| rule | key-value store | append-only log | queue |
|---|---|---|---|
| `opens-after-crash` | opening the store on the surviving bytes returns an error or panics | same | same |
| `readable-after-crash` | reading a key the workload wrote back returns an error | reading the records back returns an error | draining the queue returns an error |
| `prefix-consistency` | a key holds bytes the workload never wrote there, or the value of a call that had not started when the power went | the records read back are not records 1 to m, whole and in order, for some m, or go past the last append that started | the messages drained are not one in-order run with no hole and no duplicate, or go past the last push that started |
| `acked-survives` | the last acked call on a key was a put, and the key is absent or holds an older value | fewer records than the last acked append | an acked push that no started pop could have taken is missing |
| `no-resurrection` | the last acked call on a key was a delete, and the key holds an older value | not checked: the log shape has no remove | with `DurablePop`, a message whose pop was acked comes back |
| `atomic-batch` | the store split a batch: one key of the batch holds the batch's write and another holds what it held before the batch | not checked: the log shape has no batch | not checked: the queue shape has no batch |
| `writes-after-recovery` | after the read-back passed, 3 puts on new keys, `Sync`, `Close` and a clean reopen: a call returns an error, a key read back changed, or a new key is absent or holds other bytes | after the read-back passed, 3 appends, `Sync`, `Close` and a clean reopen: a call returns an error, or the records are not the recovered ones followed by the 3 new ones | after the drain passed, 3 pushes, `Sync`, `Close` and a clean reopen: a call returns an error, or a drain does not return the 3 new messages in push order after (without `DurablePop`) a re-delivered tail of the drained run, with no gap, duplicate or foreign message |

The rules are checked in that order, and the first one broken fails the test, after every violation (at most 10, then a count) is logged; `atomic-batch` comes after the first five, so a run whose split batch also lost an acked write keeps its earlier verdict. `writes-after-recovery` runs only in a run that broke none of the others and is not vacuous: the kit writes 3 new items through the store value it recovered (so a stale position or a torn tail left in the file shows), syncs, closes, opens the store again with no crash, and checks the read. It is checked with and without a crash, since a store that loses a write at a clean reopen is wrong too, and it logs nothing when it passes. Under a fault profile, an error from one of these calls is logged and judges nothing. A call is acked when it returned nil or, when the store value sets `Sync`, when the next `Sync` after it returned nil. The whole of a `Batch` call's writes ack by the same event, and the batch rule judges a batch that was not acked or returned an error too: all of its writes or none is the contract even then. A run in which no call was acked fails with `crashtest: vacuous run` instead of passing, and so does a store that wrote nothing in the directory it was opened on. Under plain `go test` there is no crash, and the same check compares the reopened store with the model exactly.

`readable-after-crash` needs a crash. With no crash — a native run, or a seed whose crash point was not reached — the same read error keeps the plain `crashtest:` line with no rule, because there it is the glue or the store's ordinary behaviour, not a defect the power loss found. Under a fault profile (`MANGOSIM_FAULTS=disk`), a read after the crash can also fail because of an injected disk error, not a torn one. `mangosim exec` tells them apart by class: it runs the seed again with faults off, calls the seed `fault-fail` when that run passes, and tags the test `fault-surfaced` when the failure's every error block names an injected error (`I/O error`, `input/output error` for a disk error), which `MANGOSIM_FAULT_SURFACED_OK=1` excuses from the exit code ([faults](../exec.md#faults)).

## The three shapes

Pick the shape from what the store documents:

| shape | the store calls you wire | the test calls | `mangosim init crash` | example in this repository |
|---|---|---|---|---|
| key-value | `Put`, `Delete`, `Get`, `Close`, optional `Sync` and `Maintain`, optional `Batch`, optional `Writes` | `crashtest.RunKV` with a `crashtest.KVWorkload` | `-shape kv` | `examples/crashkv` |
| append-only log | `Append`, `Records`, `Close`, optional `Sync` and `Maintain` | `crashtest.RunLog` with a `crashtest.LogWorkload` | `-shape log` | `examples/crashlog` |
| queue | `Push`, `Pop`, `Close`, optional `Sync` and `Maintain` | `crashtest.RunQueue` with a `crashtest.QueueWorkload` | none yet: write it by hand | `examples/crashqueue` |

A store whose calls none of the three can drive can still use the kit's model: `crashtest.NewKVModel` records the calls your own code makes inside `CrashRecover`, and `KVModel.Check` judges the reopened store with the same rules (`examples/crashkv/model_test.go`).

A workload's knobs are fields of its workload value, and zero means the default: `Ops` (200 calls), `MaxValue` (512 bytes) and `Seed` (under `mangosim exec`, drawn from the run's seed, so each seed runs another workload and a replay the same one; under plain `go test`, 1). `KVWorkload` also has `Keys` (16) and `Clients` (1 goroutine; each client owns its own keys, so set it above 1 only for a store documented as safe for concurrent use). `QueueWorkload.DurablePop` says the store promises that a pop is durable; without it, a popped message may come back after a crash (at-least-once delivery). Every shape has the gap knobs of [maintenance and reopens](#maintenance-reopens-and-closing-under-reads): `Maintain` on the store value and `Reopens` on the workload, at most 64, the queue's only with `DurablePop`. A `KVStore` with `Batch` set has the workload turn about one write in three into a batch: the generated write first, then 1 to 7 more on other distinct keys of the client's, at least one batch per client — so a client that owns fewer than two keys is refused, and `Keys` must be raised. A `KVStore` with `Writes` set ([your own write operations](#your-own-write-operations)) turns about one write in three that no batch took into a call of one of them. The first line a workload logs repeats its settings, as in `crashtest: kv workload gen=1 seed=... ops=200 keys=16 clients=1 sync=call`; with `Batch` set it ends with `batch=atomic`, and with `Writes` set, after that, with `writes=import:12,ttl:7`, one count per write.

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
- `fault-fail` is the verdict, as in chapter 10: at least one seed fails with the crash and passes without it. When other seeds fail without the crash too, the same line counts them (`and 51 more fail with faults off too`): look at those first, because they need no power loss.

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
  go -C /tmp/tmp.HAqsgq9abi get go.escoza.com/mangosim@latest
  go test -race -count=1 -run '^TestCrashKV$' /tmp/tmp.HAqsgq9abi
  eval "$(mangosim env)"
  MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec "mangosim exec" -run '^TestCrashKV$' /tmp/tmp.HAqsgq9abi
```

Exit code 0. It wrote two files:

- `crash_test.go`, with `TestCrashKV` calling `crashtest.RunKV` and a function `openCrashKV` whose store calls are marked blanks (`TODO(mangosim)`). Until they are filled, the test fails and says so. `-shape log` writes `TestCrashLog` and `openCrashLog` instead. `init` never overwrites a `crash_test.go`.
- `AGENTS.md` at the module root, with a section between the markers `<!-- mangosim:crash begin -->` and `<!-- mangosim:crash end -->`. That section is the recipe below. A later run for another package of the module replaces the section and leaves every byte outside it as it was.

It then prints the two commands to run once the blanks are filled: the native run with the race detector, then the seeds under the simulator. Above them it prints what the module still needs, if anything:

- `go get go.escoza.com/mangosim@<version>`, when `go.mod` doesn't require mangosim yet. The version is your `mangosim`'s own release, or `latest` if you built it yourself. Run `go mod tidy` only after it: the `crash_test.go` `init` wrote is what imports the kit, and tidy drops the requirement while nothing in the module imports it.
- `go mod vendor`, when the module has a `vendor` directory without the kit in it. In a vendored workspace it is `go work vendor`.

When you run `init` from outside the module, as here, these lines carry `-C <dir>`, so they run in the right module. `init` never runs them and never edits `go.mod`.

## The recipe

The recipe is what your coding agent follows to fill the blanks, and what you can follow yourself. `mangosim init crash` writes it into `AGENTS.md`; the text below is the same, byte for byte (the test `TestKitDocs` compares the two).

<!-- crash kit recipe: begin (cmd/mangosim/initdata/agents_crash.md) -->
## Crash tests (mangosim)

For the coding agent that writes the test; work through the steps in order. A
crash test runs a seeded workload on the store, cuts the power at a disk
operation the seed picks, reopens the store on what survived, and checks every
acked call against a model. Paths under `docs/` and `examples/` are in
https://github.com/escoza/mangosim.

### 1. Pick the shape from the store's documented contract

Read what the store documents (its README, package doc and the doc comments of
its open and write calls), not its code, and pick the shape of those calls:

- **kv**: put, get and delete by key; a batch or transaction sets `KVStore.Batch`.
  `mangosim init crash -shape kv` calls `crashtest.RunKV`.
- **log**: append records, read them all back in order. `-shape log` writes a
  test that calls `crashtest.RunLog`.
- **queue**: push at the tail, pop from the head. `init` has no queue template: write the test by
  hand: it calls `crashtest.RunQueue` with a `crashtest.QueueWorkload` whose `Open` returns a
  `crashtest.QueueStore` (`Push`, `Pop`, `Close`, optional `Sync` and `Maintain`), as mangosim's
  `examples/crashqueue/store_test.go` does. `Pop` returns ok false and a nil error on an empty
  queue. Set `DurablePop: true` only when the docs promise a returned message is gone for good.
- **none of these** (calls a workload cannot drive): drive the store yourself
  inside `crashtest.CrashRecover`, recording each call in `crashtest.NewKVModel`
  and checking with `KVModel.Check` (`examples/crashkv/model_test.go`).

Run `mangosim init crash -shape kv|log -dir <package dir>` in the package that
can call the store. It never overwrites a `crash_test.go`.

### 2. Fill the blanks

Fill the marked blanks in each `crash_test.go` (every `TODO(mangosim)` line) and
delete the `todo` error:

- Open the store on the `dir` argument, never on a directory of your own: only
  that directory loses power.
- Wire each field to one store call and pass the bytes through unchanged. For an
  absent key `Get` returns found false and a nil error, and a delete succeeds:
  ignore the store's not-found error for that one delete, also inside a batch.
- Return every other error as it is: no recover, no ignored error, and no retry
  except, a few times, of an error the docs call "busy, try again". An error ends
  the workload and, unless a simulated fault can cause one, fails the test.
- `KVWorkload.Clients`: leave it 0 (one goroutine) unless the docs say the store
  is safe for concurrent use; then set 4.
- Keep the default `Ops` and `Keys`. Raise `MaxValue` when only larger records
  reach a code path (a segment roll, a page split).
- Your own environment variables do not reach the test; `MANGOSIM_DEMO_BUG` and `MANGOSIM_KNOBS` do.
- Off by default; set one only when the docs say the store compacts or checkpoints,
  on its own or when you call it (the store's `Maintain`: one pass; "nothing to do"
  is a nil error), survives a reopen mid-run (`Reopens`, at most 64; a queue needs
  `DurablePop`), serves reads while it closes (`CloseDuringReads`), writes batches
  atomically (`KVStore.Batch`), or has writes of its own (`KVStore.Writes`). With
  one on, set the store's segment, memtable or file size low, so rotation happens.

### 3. Cite the durability promise and set Sync

In the comment above the open call, quote the sentence where the store
documents when a write survives a power loss, with its file or URL, and turn on
the option that sentence names. Then:

- Durable when the call returns: leave `Sync` nil.
- Durable only after a sync, flush or commit call: set `Sync` to that call.
- No documented promise: do not assume one. Set `Sync` to the documented flush
  call, or, with none, stop and report that the store promises nothing to test.

The workload's first log line says `sync=call` or `sync=Sync` — and
`batch=atomic` when `KVStore.Batch` is set: it must match the sentence you cited.

### 4. Run the two commands

<!-- doccheck: not run: the recipe runs these in your own module; the example runs them above -->
```sh
env -u GOOS -u GOARCH -u GOFLAGS go test -race -count=1 -run '^TestCrash' ./...
eval "$(mangosim env)"
MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec "mangosim exec" -run '^TestCrash' ./...
```

The first runs natively with no crash (`-race` needs a C compiler), so the reopened store must
match the model exactly; it must pass before the second. (`env -u` is for a shell where the `eval`
has run. Use a new shell for another module, or with a `go.work`.) The second runs 200 seeds under
the simulator. Its clock is virtual: it moves when the guest blocks, and a disk write waits 8us and
a metadata call 2us of virtual time by default (`MANGOSIM_WRITE_LAT`, `MANGOSIM_OP_LAT`; `0` turns
them off). A kill inside a call's wait is deferred to its end, and a write caught mid-wait tears
under the torn-crash rules, as a real kill inside a write can.
When they pass, run it again with `MANGOSIM_FS=posix` in front: on the default disk (`ext4`) so
short a run can pass every seed with a batch written as several records with one sync, an open
that mishandles a torn record, or a file renamed over another without its fsync.

After a read-back that passed, the kit writes 3 new items, syncs, closes and
reopens (rule `writes-after-recovery`). It makes no delete, batch or write of
your own after the recovery, and no second power cut: cover those with a
`crashtest.CrashRecover` test whose second half writes and reopens
(`docs/guide/10-crash-recovery.md`), run the same way.

### 5. On a failure, decide what it is

A kit failure line starts with the rule the store broke, `opens-after-crash`, `readable-after-crash`,
`prefix-consistency`, `acked-survives`, `no-resurrection`, `atomic-batch` or `writes-after-recovery`, and ends with
`(seed=<n>)`. A `crashtest:` line with no rule names a nil field, a `vacuous run`, or a store call
that returned an error: look at what the native run says before you blame the test.

- **Glue mistake**: a field calls the wrong thing or changes the bytes, a
  `crashtest:` line names a `TODO` or a nil field, the run is vacuous, or `Sync`,
  `Clients` or `DurablePop` disagree with what you cited. Fix it and run again.
- **Simulator limit**: the summary says `unsupported`, `inconclusive`, `timeout` or `watchdog`,
  the failure needs a disk behaviour mangosim lists as a limit (`docs/guide/10-crash-recovery.md`,
  "What the helper does not do", and `docs/compatibility.md`), or the store or a library it uses
  opens or syncs files through a file built only for `wasip1`. Report a limit, not a store bug.
- **Suspected defect**, once the glue is checked and the promise cited: a rule id in the native run
  (the store loses data with no power cut; report the command that shows it), `fault-fail` or
  `flaky` with a rule id, or a store call's error that the native run does not show. Confirm the
  last two: `mangosim replay <trace>` prints `identical trace` and fails again; `mangosim shrink
  -exec <trace>` keeps the failure; `mangosim replay -keep-disk <new dir> <trace>` writes out the
  disk the crash left. Report the rule line, the seed, the cited sentence and the replay command.
  Say so when it fails only with `MANGOSIM_FS=posix`, which allows more than the file systems
  measured showed.

Never weaken a check to make it pass: do not lower `Ops`, set `Sync` or
`DurablePop` against the docs, swallow an error or skip a seed.
<!-- crash kit recipe: end -->

## Maintenance, reopens and closing under reads

The gap knobs run the store the way a real one runs. With all of them
unset, a run is the chapter's runs: the same operations, the same draws,
the same trace. `Maintain` on the store value, of every shape, runs one
maintenance pass — a compaction, a merge, a value-log garbage collection —
at seeded points, about once every 25 operations and at least twice a run;
its error ends the workload as a write's error does, and "nothing to do"
must be a nil error. A pass must not change what the store serves: for a
key-value store, what `Get` returns for the workload's keys; for a log,
what `Records` returns; for a queue, which messages it holds and in what
order.

`Maintain` is the field for the store's maintenance whatever starts it, not
only a pass the store runs by itself: a store whose compaction or checkpoint
happens only when you call it — a documented `Compact` or `Checkpoint`
method — wires that call here, and the kit runs it at the same seeded points
as the store's own pass, so the power can go in the middle of its writes.
A call you want at a moment of your own choosing, or one that writes after
the recovery, does not fit: put it in the write or recover half of a
[`CrashRecover`](10-crash-recovery.md) test of your own.

```go
crashtest.RunKV(t, crashtest.KVWorkload{MaxValue: 16 << 10, Open: func(dir string) (crashtest.KVStore, error) {
	db, err := mystore.Open(dir, mystore.Options{SyncWrites: true})
	if err != nil {
		return crashtest.KVStore{}, err
	}
	return crashtest.KVStore{
		Put: db.Put, Delete: db.Delete, Get: db.Get, Close: db.Close,
		Maintain: db.Compact, // the store compacts only when Compact is called
	}, nil
}})
```

`Reopens` on the workload (`KVWorkload.Reopens`, `LogWorkload.Reopens`,
`QueueWorkload.Reopens`; 0, at most 64) reopens the store cleanly at
seeded points: the store is Synced, closed, opened again on the same
directory — a key-value workload with `Clients` above 1 stops every client
between operations first. What is checked then is the shape's read. A
key-value store is read with `Get`, every key the workload used, and a log
is read with `Records`; both are checked exactly, no crash having
happened, so a clean reopen that loses an acked write is `acked-survives`
with `after clean reopen <n>` in the message. A queue cannot be read
without removing what it reads, so there the workload's own `Pop`s are the
check: while `Reopens` or `Maintain` is on, every `Pop` is judged at once
against the model — it returns the next message in push order, or "empty"
exactly when every pushed message was popped — and a wrong one is
`acked-survives` ("empty" with a message left), `no-resurrection` (a
message an earlier `Pop` took) or `prefix-consistency` (a later message,
or foreign bytes), with `after clean reopen <n>` in the message once a
reopen has run. Which rule a lost message breaks depends on what the
workload does next: a `Pop` that returns the message after the lost one
names `prefix-consistency` (a hole), and one that finds the queue empty
short of it names `acked-survives`. If the store gives back a message an
earlier `Pop` took, that is `no-resurrection`. A reopen that no `Pop`
follows — the operation list may hold none after the last point — the
recovery check covers: it drains the store and judges the drained run
against the same model.
`QueueWorkload.Reopens` above 0 needs `DurablePop`, and is refused without
it: without that promise the store may deliver a popped message again
after a reopen, and the pops' order check could not tell that from a bug.

`KVWorkload.CloseDuringReads` is key-value only, and is for a store that
documents that reads may run while it is closed: at every `Close` the
workload makes, two goroutines keep calling `Get` on keys the workload
used, from just before the call until a few calls after it returned. The
`Close` is held until both readers' first `Get` has returned, so a `Close`
never begins with no read issued on it; a read lands *inside* the `Close`
only when the `Close` yields to the guest's other goroutines at least
once — a `Close` that sleeps, or waits on a channel or a lock. A `Close`
whose only work is disk calls blocks the whole guest while it runs (wasm
is single-threaded), so under `mangosim exec` no read lands inside it: the
readers run before it and a few calls after it, and what they see is
checked all the same. A read may return any error; with no error it must
return what the model holds — another value, or "not found" for a key that
is there, is a violation — and a panic crashes the test.

```go
crashtest.RunLog(t, crashtest.LogWorkload{
	Open:    openCrashLog, MaxValue: 16 << 10,
	Reopens: 4, // four clean reopens at seeded points
})
```

These fields find nothing unless the store reaches the code they aim at. Three
things help it get there, and the fourth checks that it did:

- **Keep files small.** Set the store's segment, memtable or file size low, so
  that it rotates and compacts within the workload's 200 operations (`Ops` sets
  the count). Then a compaction that drops a value, a merge that brings a
  deleted key back, or a rename without an fsync can happen inside a run.
- **Use several clients when the bug needs a backlog.** Some code runs only when
  writes arrive faster than the store flushes them. If the store allows
  concurrent use, set `Clients` to 8 or 16, raise `Ops`, make memtables tiny,
  and run more seeds.
- **Wait where the store says wait.** Some stores refuse writes during
  maintenance with an error that means "nothing was written, try again". A store
  call's error fails the test, so on that error alone your `Put` and `Delete`
  should sleep a moment and call again. Set a limit on the tries, and return the
  error when you reach it. Return every other error at once.
- **Check that the test can fail.** In a copy of the store, remove one fsync from
  the compaction or rotation you want to cover, or go back to a commit before a
  bug there was fixed. Run the same seeds. If nothing fails, change the first
  two points before you trust a pass.

A crash during a reopen's `Close` or `Open` counts like any other.

A `crashtest:` line with no rule id is not automatically a glue mistake. Run the
test natively: if the line appears there too, look at the glue first. If it
names a store call's error and appears only under `mangosim exec` with no fault
injected, the store refused a call on a healthy disk: a suspected defect, not a
simulator artefact. When
a fault that can make a disk or network call return an error was injected, or
the run's configuration could have injected one, the kit doesn't judge the
error: it only ends the workload, and it is a suspected defect only if the
native run shows it too. Power cuts alone, also from a replayed fault plan,
inject no such error, so they count as a run without faults. [The recipe](#crash-tests-mangosim) has the whole list.

## Transactions and batches

A store that writes several keys as one unit — a `db.Update`-style
transaction, or a batch of puts and deletes — sets
`KVStore.Batch` on the value its `Open` returns. The workload then turns
about one write in three into a batch: the generated write first, then 1 to
7 more writes on other distinct keys of the same client (three puts to one
delete), and at least one batch of two or more keys per client. A batch is
one operation for the maintain and reopen points, and all its writes ack by
one event: a nil return, or, with `Sync` set, the next `Sync` that returns
nil.

```go
crashtest.RunKV(t, crashtest.KVWorkload{MaxValue: 16 << 10, Open: func(dir string) (crashtest.KVStore, error) {
	db, err := mystore.Open(dir, mystore.Options{SyncWrites: true})
	if err != nil {
		return crashtest.KVStore{}, err
	}
	return crashtest.KVStore{
		Put:    db.Put,
		Delete: db.Delete,
		Get:    db.Get,
		Close:  db.Close,
		// No Sync: with SyncWrites a write is durable when its call returns.
		Batch: func(ops []crashtest.KVOp) error {
			return db.Update(func(tx *mystore.Tx) error { // begin, write, commit inside the func
				for _, op := range ops {
					if op.Delete {
						if err := tx.Delete(op.Key); err != nil {
							return err
						}
						continue
					}
					if err := tx.Put(op.Key, op.Value); err != nil {
						return err
					}
				}
				return nil
			})
		},
	}, nil
}})
```

The contract the batch rule checks: after a power loss the store holds all
of the batch's writes or none — also for a batch that was not acked or
returned an error. When one key of a batch holds the batch's write and
another holds what it held before the batch, the run fails with
`atomic-batch`, naming the batch by its number in the client's order and one
key of each kind. No order is claimed between batches or between keys: a
store that keeps a later write and loses an earlier unacked batch breaks no
rule here. The writes of an acked batch are ordinary acked writes too, so a
store that loses one of them breaks `acked-survives` first, or
`no-resurrection` when the lost write is a delete. Set `Sync` only
when the store's writes are durable at a later sync call and not when they
return: it makes the kit wait for that call before it expects them. With no
`Batch` set, a run is what it was before.

A store whose transactions do not fit the `Batch` shape — nested calls,
cursors, retries — records its calls in `crashtest.NewKVModel` instead
([the model layer](#the-three-shapes)); the model layer has no way to record
a batch yet, so `KVModel.Check` judges single writes only.

## Your own write operations

A store writes through more calls than Put and Delete: a bulk import, a put
with an expiry far in the future, a delete of a range. Each such operation
is one `KVWrite` on the `KVStore.Writes` list, and the workload draws its
calls as it draws a batch: about one write in three that no batch took
becomes a call of one of them — the generated write first, then up to
`Keys`-1 more on other distinct keys of the same client, each of a kind the
write accepts (`PutsOnly` takes puts only, `DeletesOnly` deletes only) — and
every write runs at least once in a run when an operation it accepts is
free. The first log line ends with `writes=import:12,ttl:7`, one count per
write, and names a write that got none. A call is recorded as a batch is:
one before mark, one ack event, one op per key; the ops keep the write's
name, and every failure about one names it — `want put version 4 by
"import"`. An `Atomic` write is judged by `atomic-batch` as a batch is, and
each of its calls takes two keys or more; a write that is not atomic is
judged per key, never by that rule.

```go
crashtest.RunKV(t, crashtest.KVWorkload{MaxValue: 16 << 10, Open: func(dir string) (crashtest.KVStore, error) {
	db, err := mystore.Open(dir, mystore.Options{SyncWrites: true})
	if err != nil {
		return crashtest.KVStore{}, err
	}
	return crashtest.KVStore{
		Put:    db.Put,
		Delete: db.Delete,
		Get:    db.Get,
		Close:  db.Close,
		Writes: []crashtest.KVWrite{
			{
				Name: "import", Keys: 8, // a bulk write, not atomic
				Do: func(ops []crashtest.KVOp) error {
					ws := make([]mystore.Write, len(ops))
					for i, op := range ops {
						ws[i] = mystore.Write(op)
					}
					return db.Import(ws) // one sync at its end
				},
			},
			{
				Name: "put-expiring", PutsOnly: true, // one put, its expiry far past the run's end
				Do: func(ops []crashtest.KVOp) error {
					return db.PutExpiring(ops[0].Key, ops[0].Value, 365*24*time.Hour)
				},
			},
		},
	}, nil
}})
```

The contract `Do` answers to: the ops of one call touch distinct keys, a nil
error acks all of them as a Put's does, and after the call `Get` returns
what the ops say. An operation whose result depends on what the store held —
an increment, an append, a put-if-absent — does not fit: do the read inside
`Do` and write the value the op gives, or leave the operation out and drive
it through `crashtest.KVModel` instead. A reopen or the recovery refuses a
store whose `Writes` differ from the first Open's in number or in any field
but `Do`, or hold a nil `Do`. With no `Writes` set, a run is what it was before.

## What the kit does not do

- **Everything chapter 10's helper does not do.** No process restart, one power loss per `CrashRecover` call, one kind of disk, and only the workload's directory is cut ([what the helper does not do](10-crash-recovery.md#what-the-helper-does-not-do)).
- **One writer for a log or a queue.** The log has one appender, and the queue one pusher and one popper, because the model needs the order of the calls. A bug that needs two appenders at once is out of reach. A key-value workload with `Clients` above 1 runs one goroutine per client, each on its own keys.
- **Almost no torn writes on the default disk.** Under the default `ext4` profile a run this short ends before the disk writes anything back on its own, so a power loss usually drops an unsynced append whole; only a sync of another file can push part of it out. A batch written as several records with one fsync at its end passed 500 of 500 seeds there, and an open that accepts or chokes on a torn last record passed 200 of 200. A file renamed over another without an fsync of its own keeps its data there once the rename is durable, as on ext4, so a store that forgets that fsync can pass. `MANGOSIM_FS=posix` tears an unsynced append at any instant and caught them on 160 of 500 and 41 of 200, so run the seeds under it too ([the recipe](#crash-tests-mangosim)). It also allows more than the file systems mangosim was measured against showed ([experimental settings](../exec.md#experimental-settings)), so compare a failure found only there with what the store promises before you call it a bug.
- **Only 3 plain writes after the recovery.** `writes-after-recovery` makes 3 puts, appends or pushes and one clean reopen: no delete, batch, write of your own (`Writes`) or maintenance pass after the recovery, and no power cut after them. A test driven with `crashtest.NewKVModel` or with `CrashRecover` and your own calls gets no such step. To cover those, write and reopen in the recover half of a [`CrashRecover`](10-crash-recovery.md) test of your own, as `examples/crashkv/model_test.go` does.
- **Not what a library does on Linux when it has another file for `wasip1`.** mangosim builds your test for `GOOS=wasip1`, and a library may have another file for it than for Linux, one that opens without `O_DSYNC`, say, or skips a sync. A loss that comes from such a file does not happen on Linux. Before you report a library's bug, check the build tags of the files that open and sync its data.
- **No second crash.** A store can run a maintenance pass (`Maintain` on the store value) and clean reopens (`Reopens` on the workload) at seeded points [between the operations](#maintenance-reopens-and-closing-under-reads), but the log shape has no remove, and the power is lost once: a crash during recovery is not tested.
- **A plan names an operation by its number.** A fault plan's crash point is the n-th disk operation, and it names the same store call only if the workload is the same. The `gen=` of the first log line is the generator's version: a later mangosim with another version runs other calls at the same seed, so re-run the seeds rather than an old plan ([file formats](../compatibility.md#file-formats)).
- **A native run with several clients does not replay.** The goroutines interleave differently each time. Each client owns its keys, so a native failure is still real, but only a run under the simulator replays it.
- **No verdict beyond the seeds.** A pass means the store kept its promise at the crash points the seeds picked, under the durability promise `Sync` encodes. A store wired with `Sync` nil whose calls are not durable on return fails; one wired with a `Sync` it does not need passes for less than it promises.
- **No order between batches.** The batch rule judges each batch all-or-none, and nothing else: it does not claim that a batch landed before or after another, that a batch's keys landed together in the store's order, or that a store which keeps a later write and loses an earlier unacked batch broke a rule.
- **No operation whose result depends on what the store holds.** The ops of a `KVWrite` call are fixed writes, and after the call `Get` must hold them: an increment, an append or a put-if-absent does not fit. Do the read inside `Do` and write the value the op gives ([your own write operations](#your-own-write-operations)), or record the calls in `crashtest.NewKVModel` instead.

Next: this is the last chapter. Reference: [crash and recover](../exec.md#crash-and-recover), [compatibility](../compatibility.md#go-packages), [run in GitHub Actions](../ci.md).
