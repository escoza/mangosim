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
