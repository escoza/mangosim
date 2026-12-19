---
name: crash-test
description: Write a crash test for Go code that stores data (a key-value store, a log, a queue, a WAL), prove the test can see a lost write, and sort every failure into a store bug, a simulator limit or a mistake in the test. Use it when someone asks whether a Go store keeps its durability promise across a power loss, or asks for a crash test for one.
---

# Crash test for a Go store

You have the source of a Go library or service that keeps data on disk. Your job: write a crash test that **passes when the store keeps its documented durability promise and fails when it does not**, show that the test fails when the promise is broken on purpose, and report what it found. The tool is the released `mangosim` command (0.5.0 or later) and its docs; the docs' paths below are in https://github.com/escoza/mangosim.

Work in steps 0 to 6, in order. Each step writes one file under `crash/`, so a person or a later agent can check your work. Put `crash/` beside the store's source tree, never inside it; `SRC` below is the absolute path of that tree. A step that cannot run still gets its file: "not run, because ...".

## Rules for the whole task

- **Never change the code you were given.** Build every run from a fresh copy (`crash/run.sh`, step 3). `go get`, `go mod tidy` and `mangosim env` all write into the module, so they run in the copy too.
- **Never weaken a check to make it pass.** Do not lower `Ops`, set `Sync` or `DurablePop` against the docs, swallow an error, skip a seed or drop a failing test. If the store's promise is narrower than the kit's checks, narrow the workload to what is promised (step 2), and say so.
- **Test only what the store promises in writing.** A write the store has not acked, or acked without a promise of durability, may be lost or may survive; neither is a failure.
- Mark every fact OBSERVED (with a pointer: a command and its output, or a file and line) or INFERRED. A claim with neither is a guess; leave it out.
- A store bug is the user's to report, not yours. Write it up (step 5); do not open issues, comments or pull requests anywhere.

## Step 0: preflight (`crash/preflight.md`)

```sh
mkdir -p crash/runs
mangosim version
cp -a "$SRC" crash/copy && cd crash/copy
go get go.escoza.com/mangosim@latest
eval "$(mangosim env)"
mangosim check ./<store package>/...
```

- Check the store's own package (the one your test will import), not `./...`: unrelated packages of the module may not build for the simulator, and that does not matter here.
- Do not run `go mod tidy` yet: with no test that imports mangosim it removes mangosim again. Run it after step 2's test file is in the copy (`crash/run.sh` copies the test in first, then runs `go get` and `go mod tidy`).

- An old module (a `go` line below 1.21, or a `go.work`) can make `go get` or `mangosim env` fail on unused modules: in the copy, raise the `go` line, drop `go.work`, add `replace` lines for sibling modules, then `go mod tidy`. Note each change.
- `mangosim check` exits 0 when the tests build for the simulator. On 1, 2 or 3, read `docs/compatibility.md` ("When the build fails"). If the store itself cannot build for `wasip1`, stop: `VERDICT: OUT-OF-REACH` with the first error, verbatim.
- Libraries that need `mmap` or file locks may have a compatibility overlay that `mangosim env` applies; the env output says which.

## Step 1: the promise (`crash/promise.md`)

Find the sentence where the store documents when a write survives a power loss: its README, package doc, the doc comment of its open, write, sync or commit call. Read the docs, not the code: the code is what you are testing.

Write down:
- the sentence, verbatim, with its file or URL;
- which call it covers and the option it names (a sync mode, `Sync: true`, a `Commit`);
- when the write is durable: when the call returns, or only after a named sync, flush or commit call.

No such sentence: stop with `VERDICT: NO-PROMISE` and say what the docs do say. Do not assume a promise.

## Step 2: the test (`crash/test.md`)

Follow the crash kit's recipe, steps 1 to 3: `docs/guide/11-crash-kit.md`, "The recipe" (`mangosim init crash` writes the same text into `AGENTS.md`). It picks the shape (kv, log, queue, or your own calls with `crashtest.NewKVModel`), fills the blanks, and sets `Sync` from the sentence of step 1. Then add what the recipe leaves to you:

1. **Writes after the recovery.** `RunKV`, `RunLog` and `RunQueue` do this for you: after a read-back that passed, they write 3 new items through the recovered store value, sync, close, open again and check both sets (rule `writes-after-recovery`), which catches a torn last record left in the file and a recovery that leaves a counter or sequence number behind. Write a `crashtest.CrashRecover` test of your own (`docs/guide/10-crash-recovery.md`) only for what the kit does not do: a test driven with `NewKVModel` or your own calls; writes after the recovery of a kind the kit does not make (a delete, a batch, a transaction, the store's own write operations); and a second power cut after those writes. In it, write and ack a few keys, let the power go, then in the recover half open the store, check the acked keys, **write and ack new keys, close, open again, and check both sets.**
2. **Recovery in the same process.** There is no process restart: the recover half must open a fresh store value on the directory it is given and keep nothing in package globals (caches, singletons, open handles).
3. **Adapter gaps.** When the store's calls do not match a shape (no `Delete`, a `Get` that cannot tell absent from empty, no public pop), map them the way the store's own tests do, write the mapping down, or drive the store by hand with `NewKVModel`. Never invent a guarantee the store does not make.
4. **Only promised writes.** If only transactions are durable, drive transactions; if plain puts are not promised, do not let the workload ack them as durable.
5. Raise `MaxValue` or lower the store's segment, page or memtable size when only larger records reach a code path (a segment roll, a page split, a compaction).
6. **A maintenance call you must make yourself** (a documented `Compact`, `Checkpoint` or `Flush` the store does not run on its own): the kit's `Maintain` is for stores that compact on their own, so cover it with a `CrashRecover` test that acks writes, calls it, acks more, and lets the power go; then check every acked key.

Write `crash/test.md`: each test, the shape, the mapping, the cited sentence, and the workload's first log line (`sync=...`), which must match step 1.

## Step 3: run it (`crash/run.sh`, `crash/runs.md`)

Write `crash/run.sh <source dir> <first seed>:<last seed>`. It must:
- copy the source to a temporary directory and never touch the original;
- do the step 0 module fixes in the copy, add your test files, then run `go get go.escoza.com/mangosim@latest` and `go mod tidy`;
- run one `go test -count=1 -timeout 0 -exec "mangosim exec" -run '^TestCrash'` on the seed range, in the test's package;
- exit 0 when every seed passed, non-zero otherwise.

Then run, in this order, and record each command, exit code, time and the counts the summary prints:

```sh
env -u GOOS -u GOARCH -u GOFLAGS go test -count=1 -run '^TestCrash' ./...      # native, no crash: must pass first
bash crash/run.sh "$SRC" 1:200                                                  # default disk (ext4)
MANGOSIM_FS=posix bash crash/run.sh "$SRC" 1:200                                # a disk that tears unsynced appends
```

- The summary details only the first failing seed of each test. To group failures by cause, run a few failing seeds one at a time (`bash crash/run.sh "$SRC" 27:27`) and read each one's output, or read the per-seed records under `mangosim-out/`.
- **The posix run is not optional.** On the default `ext4` disk a short run drops an unsynced append whole, so a store that mishandles a torn last record passes every seed there. `posix` tears an append at any byte. A failure that appears only under `posix` still counts; say that it is posix-only.
- Before the 200-seed runs, check the time: run 5 seeds, multiply, and set `MANGOSIM_J` (guests at once) so a run fits your budget without running out of memory. Size `MANGOSIM_J` and `go build -p` from the CPUs you are allowed, not from `nproc`, which in a container shows the host's.

## Step 4: prove the test can see a broken promise (`crash/control.md`)

A test that passes is worth something only if it fails when the promise is broken. Make a second copy of the source and remove the one fsync that the cited promise depends on: the `Sync`, `fsync` or `Fdatasync` call on the path your test acks (the WAL append, the commit). Replace the call with a nil error; change nothing else. Record the diff.

Run the same commands on that copy. The expected result: failures that name a data rule (`acked-survives`, `no-resurrection`, `prefix-consistency`, `readable-after-crash`, `opens-after-crash`, `atomic-batch`, `writes-after-recovery`, or your own check that an acked key is back) on a good share of seeds, under at least one disk profile.

- **Caught:** record the counts per profile. The test is fit to judge the real store.
- **Not caught:** the test is too weak to say "kept". Strengthen it (step 2's points 1 and 5, more ops, `posix`) and run steps 3 and 4 again. If you still cannot catch it, the report says so and the verdict cannot be `KEPT`.
- A failure on this copy that is not about data (a build error, a timeout, a store that correctly reported an injected error) does not count as caught.

## Step 5: sort every failure on the real code (`crash/triage.md`)

For each kind of failure in step 3 (group by rule and test; look at several seeds of each, since one kind can hide two causes), decide exactly one:

- **Test mistake.** The test asks for more than the store promises, calls the wrong thing, changes the bytes, or swallows or invents an error. Fix it and run step 3 again. Do not report it.
- **Simulator limit.** mangosim did something a real Linux, disk or Go runtime does not. Check these first:
  - the summary says `unsupported`, `inconclusive`, `timeout` or `watchdog`, or the failure needs a behaviour listed in `docs/guide/10-crash-recovery.md` ("What the helper does not do") or `docs/compatibility.md`;
  - **the clock**: the store names files or IDs from `time.Now()` and two reads return the same value. The virtual clock does not move while the guest computes (from 0.6.0 each read steps it by 1ns, which still leaves two reads a few calls apart inside one microsecond), and under `mangosim exec` a disk call also takes virtual time (a write 8us, a metadata call 2us by default), so a name taken across a create or write usually no longer collides. For the frozen-clock run every release before the defaults recorded, turn the disk-call latencies off too and run the seed again with `MANGOSIM_WRITE_LAT=0 MANGOSIM_OP_LAT=0 MANGOSIM_CLOCK_CHARGE=20us`. If the failure goes away, it is the simulator. A smaller charge can still collide on a name at microsecond resolution;
  - the same test passes natively when you make the same state by hand (below) or shows the store doing the right thing.

  Report a limit as a limit, with the seed and the reason. Never as a store bug.
- **Store bug.** The store broke the sentence of step 1 under a fault that happens in production. Confirm it in this order, and keep each output:
  1. `mangosim replay <trace>` prints `identical trace` and fails again.
  2. `mangosim replay -keep-disk crash/keep-<seed> <trace>` writes out the disk the crash left (`crash-0001-n0` is what recovery was given).
  3. **Without mangosim**: copy that directory, and in a small plain Go program (or test, run with plain `go test`) open the store on it and do what the test did after recovery. Show the acked key missing, wrong, unreadable, or the open failing. When the state is simple (a file cut at a byte, a torn last record), you can also make it by hand with `os.Truncate` and show the same thing.
  4. Point at the store's line that does it: the missing fsync, the replay that stops at a torn record without truncating it, the rename with no fsync of the new file before it.

  If step 3 fails only under `posix`, say so: `posix` allows more than the file systems mangosim was measured against, so weigh the bug against what the store promises.

A store that fails natively, with no power cut, has a bug the native run already shows: report the native command.

## Step 6: report (`crash/report.md`, under 600 words)

```
VERDICT: KEPT | BROKEN | NO-PROMISE | OUT-OF-REACH | INCONCLUSIVE
PROMISE: "<sentence>" (<file>), durable when <the call returns | after X>
TEST: <tests, shape, mapping in one line each>
RUNS: native <pass/fail>; ext4 <n fail of N seeds>; posix <n fail of N seeds>
CONTROL: fsync removed at <file:line>; ext4 <n of N>, posix <n of N>, rules <...>
```

Then:
- `KEPT`: every seed passed on both profiles and the control was caught. Say what the test does not cover (no process restart, one power loss per run, only the store's directory, the calls you did not drive).
- `BROKEN`: one section per store bug: the rule line, the seed, the replay command, the plain-Go reproduction and its output, the store's line, ext4 or posix-only.
- `INCONCLUSIVE`: the control was not caught, or every failure was a simulator limit. Say which.
- Last: what in mangosim or its docs held you up, in a few lines. That is useful to the people who make the tool.
