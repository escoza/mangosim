<!-- doccheck: start=module -->
# Test that your store survives a power loss

By the end of this chapter you will have run a test that cuts the power in the middle of a store's writes and checks what the store gives back after it starts again. You will have seen it fail on a store that forgets to fsync and pass on one that does not. You will have replayed the failing seed, shrunk it to the one crash point that matters, and kept the disk as the crash left it, so you can open the files yourself. Crash recovery under `mangosim exec` is experimental.

The outputs below are copied from recorded runs with Go 1.27.3, with the checkout shown as `/home/you/mangosim`. Times differ on your machine; the seeds and the operation numbers should not, nor the trace hashes under the same Go toolchain (the trace header records the Go version that built mangosim and the guest's sha256).

## The problem

A store says "done" when a write returns: a key-value store acks a `Put`, a queue acks a message, a database acks a commit. The caller then believes the data is safe. On a real disk it is safe only after the store has asked for it: a written file sits in the page cache until an fsync, and a new file's name is not durable until the directory is fsynced too. A power loss between the ack and the fsync loses data the store promised to keep. A test that kills the process does not find this, because the page cache survives a process kill, and a test that never loses power cannot find it either.

`crashtest.CrashRecover` is a helper for this test. You give it two functions. `write` runs your store on a fresh directory and records each key it acked. Then the simulator cuts the power at one disk operation that the seed picks, and replaces the directory with what the simulated disk would have kept. `recover` runs on that directory: it opens the store again and checks that every acked key is there. A test that leaves out a fsync fails on the seeds whose crash point falls in the gap.

The power loss is torn, the way an ext4 disk in its default data=ordered mode tears it on a disk whose writes are atomic at 4 KiB, and it is not all or nothing:

- A seeded prefix of the creates, renames and removes that nothing synced survives, together with every name logged before the last successful fsync of a file.
- A file that grew comes back at its old length, or with an in-order prefix of the 4 KiB pages it appended: the first page, the first two, and so on up to its whole length.
- A 4 KiB page that the store overwrote below the file's durable length comes back whole, with its old bytes or with its new ones, as on a disk whose writes are atomic at 4 KiB, so a write that overwrites inside one page is not cut in the middle. One page is the exception: the page that holds the old end of the file, when the old length is not a multiple of 4 KiB and the file also grew. There a 512-byte sector boundary beside the old end splits the page: the sectors from it up are decided with the append, the ones below it with the page. A write across that boundary can come back part new and part old.

So a store can find a file with fewer bytes than it wrote, or a name that is gone. The full rule, with the outcomes for truncates, is [crash and recover](../exec.md#crash-and-recover).

## The example

The example is `examples/crashstore` in a checkout of this repository: an append-only key store whose log is the file `log`. Install `mangosim` as in [running your existing tests](02-run-existing-tests.md#try-it-on-the-example), and point `go` at the simulator:

```sh doccheck
go install ./cmd/mangosim
bin="$(go env GOBIN)"; export PATH="${bin:-$(go env GOPATH)/bin}:$PATH"
```

```sh doccheck
eval "$(mangosim env)"
```

The test is `TestStoreSurvivesPowerLoss`:

```go
func TestStoreSurvivesPowerLoss(t *testing.T) {
	syncOnPut := os.Getenv("MANGOSIM_DEMO_BUG") == ""
	crashtest.CrashRecover(t,
		func(c *crashtest.Crash) { // write
			s, err := Open(c.Dir, syncOnPut)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			defer s.Close()
			for i := range 20 {
				k := fmt.Sprintf("key-%02d", i)
				if err := s.Put(k); err != nil {
					t.Fatalf("Put(%s): %v", k, err)
				}
				c.Ack(k)
			}
		},
		func(c *crashtest.Crash) { // recover: a fresh Store on what survived
			s, err := Open(c.Dir, syncOnPut)
			if err != nil {
				t.Fatalf("Open after the crash: %v", err)
			}
			defer s.Close()
			for _, k := range c.Acked() {
				if !s.Has(k) {
					t.Errorf("lost acked key %s (crashed: %v)", k, c.Crashed())
				}
			}
		})
}
```

Three things to copy into your own test:

- The store works in `c.Dir`, not in a directory of your own: only that directory is cut and replaced.
- `c.Ack(k)` goes after the write call returned, and only then. `c.Acked()` in `recover` holds the keys acked before the crash point, and nothing later.
- `recover` opens a fresh store. The process is not restarted ([what the helper does not do](#what-the-helper-does-not-do)), so keep no state of the store in a global.

`MANGOSIM_DEMO_BUG=1` selects the buggy store: `Put` returns as soon as the bytes are in the page cache, and `Open` does not fsync the directory after it creates the log. The fixed store does both.

## The buggy store fails

Run the test on 50 seeds, with the buggy store:

<!-- doccheck: not run: the run exits 1, as a tagged block may not; its output is copied from a recorded run -->
```sh
MANGOSIM_DEMO_BUG=1 MANGOSIM_SEEDS=1:50 go test -count=1 -timeout 0 -exec 'mangosim exec' ./examples/crashstore
```

```text
=== RUN   TestStoreSurvivesPowerLoss
    store_test.go:44: lost acked key key-00 (crashed: true)
    store_test.go:44: lost acked key key-01 (crashed: true)
    store_test.go:44: lost acked key key-02 (crashed: true)
    store_test.go:44: lost acked key key-03 (crashed: true)
    store_test.go:44: lost acked key key-04 (crashed: true)
    store_test.go:44: lost acked key key-05 (crashed: true)
--- FAIL: TestStoreSurvivesPowerLoss (0.00s)
mangosim exec: go.escoza.com/mangosim/examples/crashstore: 2 tests x seeds 1:50 (faults none + crash helper): 1 fault-fail, 1 stable-pass
mangosim exec: faults: 1 of 2 tests had no fault injected at any seed (their passes say nothing about faults)
mangosim exec:   fault-fail    TestStoreSurvivesPowerLoss failing seeds [2 3 5 8 11 12 13 14 16 18 ... (33)]: 33 of 50 seeds fail only under faults: fails under faults (1 crash-point injected), passes with faults off at this seed
mangosim exec:     replay: mangosim replay /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/crashstore/TestStoreSurvivesPowerLoss/2/trace.txt
mangosim exec:     view:   mangosim view /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/crashstore/TestStoreSurvivesPowerLoss/2/trace.txt
mangosim exec:     seed 2 fault plan /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/crashstore/TestStoreSurvivesPowerLoss/2/faults.json (1 crash-point; crash-point: power loss after disk op 7 of 21)
mangosim exec: unsupported: 0
mangosim exec: report /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/crashstore/report.md
FAIL
FAIL	go.escoza.com/mangosim/examples/crashstore
FAIL
```

Exit code 1. One line of the summary is left out above: `plan replay:`, a command that re-runs the seed's crash point under `MANGOSIM_PLAN` and no other ([replay](../exec.md#crash-and-recover)).

Read it from the bottom up:

- `fault-fail` is the verdict. The test failed with the crash and passed at the same seed with no crash, so what the test found is a store that loses data in a power loss, and not a test that fails by itself. A plain `fail` would mean the test fails without a crash too.
- `33 of 50 seeds` fail. The seed decides which disk operation the power goes at, and what the torn disk keeps of it; the other 17 seeds pass.
- `faults none + crash helper` says that no fault profile was on and the crash came from the helper alone. Under `mangosim exec`, the helper is on under every `MANGOSIM_FAULTS` profile (`none` included). A `MANGOSIM_PLAN` crashes only at its `crash-point` (if any), and a plan with a `disk-pick` event fails the test: the host refuses the scope (`ENOTSUP`). If `write` makes no disk-modifying call, no crash is injected. In the faults-off baseline re-run (no crash) and the listing run, crashes are off and no crash is injected.
- `power loss after disk op 7 of 21` names the crash point: of the 21 operations `write` made that change the disk and succeeded, the power went after the 7th.
- The test's own lines come first. Six keys had been acked when the power went (`key-00` to `key-05`), and none of them is in the store afterwards.

The other test of the package, `TestStoreReopens`, never calls the helper, so no fault is injected into it; that is the `faults:` line.

## The fixed store passes

Without `MANGOSIM_DEMO_BUG`, the same 50 seeds:

```sh doccheck
MANGOSIM_SEEDS=1:50 go test -count=1 -timeout 0 -exec 'mangosim exec' ./examples/crashstore
```

```text
ok  	go.escoza.com/mangosim/examples/crashstore	0.853s
```

Exit code 0. Each run cut the power at one operation its seed picked (seeds can pick the same one), and every acked key was there after each of them. That is a result about the crash points those 50 seeds picked: more seeds can cover more points.

## Replay the failing seed

The `replay:` line of the summary re-runs seed 2 and meets the same crash point:

<!-- doccheck: not run: reads the trace of the 50-seed run above -->
```sh
mangosim replay mangosim-out/exec/go.escoza.com/mangosim/examples/crashstore/TestStoreSurvivesPowerLoss/2/trace.txt
```

```text
mangosim replay: exec:TestStoreSurvivesPowerLoss seed 2: identical trace a77b27c0d5445af094ed13f64ebc005cf05334382d942d8499054b628e1010f1; class fail
```

Exit code 1, the right answer: the seed fails again, and "identical trace" says the re-run matched the recording event for event. `MANGOSIM_DEMO_BUG=1` is not needed: the trace header records it, so the replay runs the buggy store.

The trace says what the crash did to the directory:

<!-- doccheck: not run: reads the trace of the 50-seed run above -->
```sh
grep -nE 'crash scope|disk crash' mangosim-out/exec/go.escoza.com/mangosim/examples/crashstore/TestStoreSurvivesPowerLoss/2/trace.txt
```

```text
4:0.000000000 n0.0  crash scope: armed dir=/tmp/TestStoreSurvivesPowerLoss297565152/001/crash3618072660 mode=seeded
5:0.000000000 n0.0  crash scope: power loss after disk op 7 of 21
6:0.000000000 n0.0  disk crash: sectors kept 0/1, journal ops kept 1/1, files 5 profile=ordered
7:0.000000000 n0.0  crash scope: 1 files, 0 bytes survive in /tmp/TestStoreSurvivesPowerLoss297565152/001/crash3618072660
```

Exit code 0. Line 7 is the answer: `1 files, 0 bytes survive`. The store acked 6 keys, and the disk kept the log's name but none of its bytes. Line 6 shows the tear: `journal ops kept 1/1` means the one unsynced name operation, the create of the log, survived. No appended page did: the buggy `Put` never fsyncs, so the model may keep a prefix of the appended pages or none, and on this seed the file came back at its old length, here 0. So `recover` opened an empty log and every key was lost. Another seed drops the create too, since the buggy `Open` does not fsync the directory either, and then no file is left at all: on seed 3 the trace says `journal ops kept 0/1` and `0 files, 0 bytes survive`. 23 of the 33 failing seeds end that way; the other 10 keep the empty log, as seed 2 does.

## Shrink to the crash point

A run with a crash has one fault per `CrashRecover` call whose `write` changed the disk: the crash point of that scope. This test makes one call, so its plan holds one fault. `mangosim shrink -exec` takes the trace and checks that no part of the plan can be dropped:

<!-- doccheck: not run: reads the trace of the 50-seed run above -->
```sh
mangosim shrink -exec mangosim-out/exec/go.escoza.com/mangosim/examples/crashstore/TestStoreSurvivesPowerLoss/2/trace.txt
```

```text
run  1  original                                     faults=1 classes=[fail (store_test.go:44)]; keeping "fail (store_test.go:44)"
run  2  drop faults [0]                              rejected faults=0 classes=[pass]
fault plan: seed 2, 1 fault(s), options MANGOSIM_FAULTS=none
  note: shrunk from mangosim-out/exec/go.escoza.com/mangosim/examples/crashstore/TestStoreSurvivesPowerLoss/2/trace.txt: 1 of 1 faults, 2 runs
  0s             crash-point    n0 power loss after crash-scope disk op #7
mangosim shrink: exec:TestStoreSurvivesPowerLoss: 1 -> 1 faults in 3 runs, keeps "fail (store_test.go:44)" (trace b5f31d886d10)
```

Exit code 0. The `faults=0 ... [pass]` line is the proof the point is needed: with it dropped, the test passes. A `1 -> 1 faults` shrink is not an error here. Under `MANGOSIM_FAULTS=none` the failing plan holds the crash points alone, one per `CrashRecover` call, and shrinking confirms that this one-point plan is minimal; a test with several calls has several points, and shrink drops each one the failure does not need: the summary prints its `shrink:` line for such a plan. Under a fault profile such as `disk`, the plan holds the profile's faults beside the crash points, and shrinking drops the ones the failure does not need and keeps each crash point when it does ([crash and recover](../exec.md#crash-and-recover)). The last line of the real output, a `replay:` command that re-runs the shrunk plan, is left out above.

## Try the store's own options

A store's own options decide which code paths a run reaches: the read chunk it opens with, its buffer sizes, its thresholds. A test that opens the store with the defaults exercises one path and leaves the others untested, however many seeds it runs. `knob.Choice` and `knob.Int` give an option a value drawn from the seed, so each seed of a run opens the store with the value drawn for it. crashkv's test draws its read chunk (`examples/crashkv/store_test.go`):

```go
chunk := knob.Choice("read-chunk", defaultChunk, 16<<10, 64<<10, 256<<10, 1<<20)
```

`knob.Choice` returns one of the listed values, and `knob.Int(name, lo, hi, def)` draws any value from `lo` to `hi`; both return `def` while the draws are off.

The draws are off by default: with `MANGOSIM_KNOBS` unset or `off`, every option keeps its default and the trace is byte-identical to one recorded without the calls. `MANGOSIM_KNOBS=draw` draws every option per seed, and `MANGOSIM_KNOBS=read-chunk=16384` (or a comma list of names) pins values instead. With the simulator on `PATH` (the `eval` above), run crashkv's chunk-split bug on 50 seeds:

<!-- doccheck: not run: the run exits 1 on the planted bug, as a tagged block may not -->
```sh
MANGOSIM_DEMO_BUG=chunk-split MANGOSIM_KNOBS=draw MANGOSIM_SEEDS=1:50 go test -count=1 -timeout 0 -exec "mangosim exec" ./examples/crashkv
```

```text
=== RUN   TestCrashKV
EV knob name=read-chunk value=16384 from=draw
    kv.go:345: crashtest: kv workload gen=1 seed=17842740148102749163 ops=200 keys=16 clients=1 sync=call
    kv.go:468: crashtest: acked-survives: key k000001: absent, want put version 10 (began after candidate 312, acked at 314); crash after candidate 319
    kv.go:468: crashtest: acked-survives: key k000002: absent, want put version 6 (began after candidate 302, acked at 304); crash after candidate 319
    kv.go:468: crashtest: acked-survives: key k000003: absent, want put version 9 (began after candidate 270, acked at 272); crash after candidate 319
    kv.go:468: crashtest: acked-survives: key k000005: absent, want put version 6 (began after candidate 306, acked at 308); crash after candidate 319
    kv.go:468: crashtest: acked-survives: key k000006: absent, want put version 5 (began after candidate 304, acked at 306); crash after candidate 319
    kv.go:468: crashtest: acked-survives: key k000007: absent, want put version 7 (began after candidate 300, acked at 302); crash after candidate 319
    kv.go:468: crashtest: acked-survives: key k000008: absent, want put version 7 (began after candidate 298, acked at 300); crash after candidate 319
    kv.go:468: crashtest: acked-survives: key k000010: holds the older value of put version 1 (began after candidate 4, acked at 6), want put version 11 (began after candidate 292, acked at 294); crash after candidate 319
    kv.go:468: crashtest: acked-survives: key k000012: absent, want put version 11 (began after candidate 316, acked at 318); crash after candidate 319
    kv.go:468: crashtest: acked-survives: key k000014: absent, want put version 3 (began after candidate 280, acked at 282); crash after candidate 319
    kv.go:468: crashtest: and 1 more violations
    rules.go:141: acked-survives: key k000001: absent, want put version 10 (began after candidate 312, acked at 314); crash after candidate 319 (seed=17842740148102749163)
--- FAIL: TestCrashKV (0.00s)
mangosim exec: go.escoza.com/mangosim/examples/crashkv: 6 tests x seeds 1:50 (faults none + crash helper): 1 flaky, 5 stable-pass
mangosim exec: faults: 5 of 6 tests had no fault injected at any seed (their passes say nothing about faults)
mangosim exec:   flaky         TestCrashKV failing seeds [1 3 4 5 6 7 8 9 10 11 ... (39)]: 39 of 50 seeds fail
mangosim exec:     replay: mangosim replay /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/crashkv/TestCrashKV/1/trace.txt
mangosim exec:     view:   mangosim view /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/crashkv/TestCrashKV/1/trace.txt
mangosim exec:     knobs: read-chunk=16384
mangosim exec: unsupported: 0
mangosim exec: report /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/crashkv/report.md
FAIL
FAIL	go.escoza.com/mangosim/examples/crashkv	7.167s
FAIL
```

Exit code 1. The first line of the test's own output, `EV knob name=read-chunk value=16384 from=draw`, is the drawn value in the trace, and the summary prints the same value in its `knobs:` line under the failing seed's `replay:` and `view:` lines; `report.json` records every seed's `knobs` beside its class. These seeds are plain failures beside passes (`flaky`), not `fault-fail` seeds, so the summary prints no `plan replay:` line. The failing seed's `faults.json` still pins the values the run resolved, in its `args` (`MANGOSIM_KNOBS=read-chunk=16384`), so a run under that plan draws nothing instead of drawing again.

On a planted bug (crashkv's `chunk-split`), drawing the read chunk took the failing seeds from 128 to 724 per 1000.

## Keep the disk and look at it

`-keep-disk DIR` on the replay writes the files the run left to `DIR`. It must not exist, or be empty. The `fail-n0` capture, taken at the failing line, needs a test binary built with Go 1.27 or newer, and the run below used one; with an older Go you get the crash and end captures only ([`MANGOSIM_KEEP_DISK`](../exec.md#the-settings-you-will-use)).

<!-- doccheck: not run: reads the trace of the 50-seed run above, and writes a directory -->
```sh
mangosim replay -keep-disk keep1 mangosim-out/exec/go.escoza.com/mangosim/examples/crashstore/TestStoreSurvivesPowerLoss/2/trace.txt
```

```text
mangosim replay: exec:TestStoreSurvivesPowerLoss seed 2: identical trace a77b27c0d5445af094ed13f64ebc005cf05334382d942d8499054b628e1010f1; class fail
mangosim replay: -keep-disk: kept 3 captures (14 files, 1238712 bytes) in /home/you/mangosim/keep1
```

Exit code 1: the replay's own code, since the seed fails. There is one directory per capture:

- `crash-0001-n0` is the disk right after the power loss, as the disk model kept it. This is what `recover` was given.
- `fail-n0` was taken at the first failing line of the test (`store_test.go:44`), before `testing` cleaned up.
- `end-n0` is the end of the run.

`MANIFEST.json` comes last and lists every file of every capture with its size and sha256. To see the test's directory in each capture, look under `tmp/`:

<!-- doccheck: not run: reads the directory written above -->
```sh
find keep1 -path '*/tmp/*' | sort
```

```text
keep1/crash-0001-n0/tmp/TestStoreSurvivesPowerLoss297565152
keep1/crash-0001-n0/tmp/TestStoreSurvivesPowerLoss297565152/001
keep1/crash-0001-n0/tmp/TestStoreSurvivesPowerLoss297565152/001/crash3618072660
keep1/crash-0001-n0/tmp/TestStoreSurvivesPowerLoss297565152/001/crash3618072660/log
keep1/fail-n0/tmp/TestStoreSurvivesPowerLoss297565152
keep1/fail-n0/tmp/TestStoreSurvivesPowerLoss297565152/001
keep1/fail-n0/tmp/TestStoreSurvivesPowerLoss297565152/001/crash3618072660
keep1/fail-n0/tmp/TestStoreSurvivesPowerLoss297565152/001/crash3618072660/log
```

Exit code 0. This is the trace's line 7 on disk: both captures hold the directory `crash3618072660` (the `c.Dir` of the run) with one file, `log`, of 0 bytes: the log the crash left in `crash-0001-n0`, and the same file in `fail-n0`, where `recover` opened it and found no key. The same variable works through `go test` as `MANGOSIM_REPLAY=<trace> MANGOSIM_KEEP_DISK=<dir>`; use it for a test binary you built yourself.

## What the helper does not do

- **No restart.** `recover` runs in the process that ran `write`. A store that keeps state in a global, or a test that depends on the process starting again, sees the old state: open a fresh store in `recover`.
- **One power loss per `CrashRecover` call whose `write` changed the disk.** The seed picks one candidate for each such call, so a test with several calls that change the disk gets one power loss per call; a call whose `write` changed nothing on the disk gets no power loss. A second loss during `recover` is not tested, so a store that must survive one is not tested for it. Scopes do not overlap: a second `CrashRecover` while one is open (a parallel subtest, or a call inside `write`) fails the test with `crashtest: the host refused a crash scope on <dir>: another CrashRecover is running (EBUSY): calls do not overlap, so parallel subtests cannot each call it`.
- **Only operations that change the disk are candidates.** Writes, syncs, creates, renames, removes and `msync` that succeed while `write` runs. Reads and stats are not, and the crash is at an operation boundary: the tear described [above](#the-problem) comes from the disk model, not from a crash in the middle of a call.
- **One kind of disk.** The tear is the `ordered` rule of mangosim's built-in commands (`-tornprofile ordered`, the rule `-fs ext4` and `-fs xfs` give a torn crash): ext4 in its default data=ordered mode, on a disk whose writes are atomic at 4 KiB, as most NVMe drives are. It is not every file system or every disk. A 512e drive without power-loss protection can still tear inside any 4 KiB page and leave an overwritten page half old and half new; this helper builds that in one page only, the one that holds a file's old end ([above](#the-problem)), so a store that breaks on such a tear elsewhere passes here. For that disk the built-in commands have `-tornprofile ordered512`, the same rule with an overwrite torn per 512-byte sector; their other rules are `posix` (every dirty sector and the size on their own coins) and `writeback` (posix, but lost appended sectors hold garbage). `mangosim exec` has no flag for another rule ([the rule](../exec.md#crash-and-recover)). The simulator is also kinder than a disk with atomic 4 KiB writes in one way, and stricter in that one page. Kinder: on real storage, two separate writes into one 4 KiB page, with a writeback of the page between them, can come back from a power loss with the first new and the second old. The simulator builds that state only when its own timeline wrote the first one back before the crash; when both are still unwritten at the power loss, the page comes back with both or neither. A store that writes a record's header and its body in two calls into a preallocated file can pass here and still lose a torn record on a real disk. Stricter: in the page that holds the old end of a file that grew ([above](#the-problem)), where a disk with atomic 4 KiB writes writes the whole page back at once.
- **Only `c.Dir` is cut.** Files outside it are not touched. A store that writes outside `c.Dir` is not tested for them.
- **Under plain `go test` there is no crash.** The helper runs `write` and `recover` in order, with `c.Crashed()` false. The test must pass natively, as `TestStoreSurvivesPowerLoss` does.
- **No verdict on its own.** A pass means the store held on the crash points that the seeds picked. The check is whatever `recover` asserts: a `recover` that does not read the acked keys finds nothing.

Next: this is the last chapter. Reference: [crash and recover](../exec.md#crash-and-recover), [replay](../cli.md#mangosim-replay), [the settings you will use](../exec.md#the-settings-you-will-use), [compatibility](../compatibility.md#what-a-result-does-not-say).
