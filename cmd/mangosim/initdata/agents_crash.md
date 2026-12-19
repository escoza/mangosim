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
