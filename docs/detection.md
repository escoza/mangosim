# How often the crash kit catches a planted bug

[Chapter 11](guide/11-crash-kit.md) says what the crash kit checks. This page says how often it caught the bugs planted in its own examples, the two it catches rarely or never with these settings included, and how often it passed each example's correct store. The stores are the kit's three examples (`examples/crashkv`, `examples/crashlog`, `examples/crashqueue`), and the bugs are ours: the ones planted for the kit's own tests, selected by `MANGOSIM_DEMO_BUG`. Every count in the two tables comes from one run of every row and every control on seeds 1 to 200 under `mangosim exec`, with Go 1.27.3. Each count is read from the runs' reports, never assumed: the power was cut in the runs whose report injects the crash-point fault (`fault_kinds`), a bug counts as caught when its run failed and the failure's trace named a rule the row gives and no other, and a control counts as a failure when its run ended in any class but pass. The command that measured the two tables is `DETECTION_TABLE=write go test -count=1 -timeout 45m -run '^TestDetectionTable$' ./cmd/mangosim`, the `write` mode of `TestDetectionTable` in `cmd/mangosim`; by default that test only checks the page against the kit's row and control lists, and `DETECTION_TABLE=check` re-runs the measurement and fails on any count that differs.

## Planted bugs

One line per bug that the kit's own tests require it to catch; two more are [below the table](#two-bugs-that-are-not-in-the-table). "Power cut" is the runs of 200 whose report injects the crash-point fault. "Caught" is the failing runs of 200 whose trace named a rule in that row and no other. "Another rule" is the failing runs of 200 whose trace named a rule that is not in the row; it is 0 in every row, so no run broke a rule its row does not list.

<!-- detection: table 1 begin -->
| shape | test | the bug | `MANGOSIM_DEMO_BUG` | disk | rule | power cut of 200 | caught of 200 | another rule of 200 |
|---|---|---|---|---|---|---|---|---|
| key-value | TestCrashKV | Put returns before the value is fsynced | `nosync` | ext4 | `acked-survives` | 200 | 155 | 0 |
| key-value | TestCrashKV | Delete returns before the delete is fsynced | `delete-nosync` | ext4 | `no-resurrection` | 200 | 39 | 0 |
| key-value | TestCrashKV | Open accepts a torn last record and checks no checksum | `nocrc` | posix | `prefix-consistency` | 200 | 41 | 0 |
| key-value | TestCrashKV | Open refuses a torn last record instead of recovering | `strict-open` | posix | `opens-after-crash` | 200 | 41 | 0 |
| key-value | TestCrashKV | Open keeps a torn last record, so later writes are lost | `keep-torn-tail` | posix | `writes-after-recovery` | 200 | 41 | 0 |
| key-value | TestCrashKVBatch | a batch lands one write at a time, not all or none | `batch-split` | ext4 | `atomic-batch` | 200 | 116 | 0 |
| key-value | TestCrashKVModel | Put returns before the value is fsynced | `nosync` | ext4 | `acked-survives` | 200 | 138 | 0 |
| key-value | TestCrashKVModel | Delete returns before the delete is fsynced | `delete-nosync` | ext4 | `no-resurrection` | 200 | 53 | 0 |
| key-value | TestCrashKVModel | Open accepts a torn last record and checks no checksum | `nocrc` | posix | `prefix-consistency` | 200 | 59 | 0 |
| key-value | TestCrashKVModel | Open refuses a torn last record instead of recovering | `strict-open` | posix | `opens-after-crash` | 200 | 59 | 0 |
| key-value | TestCrashKVWrites | a bulk import returns before its one fsync | `import-no-sync` | ext4 | `acked-survives` `no-resurrection` | 200 | 72 | 0 |
| log | TestCrashLog | Sync returns nil without the fsync | `nosync` | ext4 | `acked-survives` | 200 | 69 | 0 |
| log | TestCrashLog | a roll does not fsync the old segment | `roll-early` | ext4 | `prefix-consistency` | 200 | 179 | 0 |
| log | TestCrashLog | Open accepts a record that is short or has a bad checksum | `nocrc` | posix | `prefix-consistency` | 200 | 97 | 0 |
| log | TestCrashLog | Open refuses a torn last record instead of recovering | `strict-open` | posix | `opens-after-crash` | 200 | 97 | 0 |
| log | TestCrashLog | Open keeps a torn last record, so later writes are lost | `keep-torn-tail` | posix | `writes-after-recovery` | 200 | 97 | 0 |
| queue | TestCrashQueue | Sync skips the data fsync | `nosync` | ext4 | `acked-survives` | 200 | 170 | 0 |
| queue | TestCrashQueue | Sync skips the fsync that records a pop | `pop-nosync` | ext4 | `no-resurrection` | 200 | 183 | 0 |
| queue | TestCrashQueue | Open accepts a short or bad-checksum record | `nocrc` | posix | `prefix-consistency` | 200 | 114 | 0 |
| queue | TestCrashQueue | Open refuses a torn or bad record instead of recovering | `strict-open` | posix | `opens-after-crash` | 200 | 114 | 0 |
| queue | TestCrashQueue | Open keeps a torn last record, so later writes are lost | `keep-torn-tail` | posix | `writes-after-recovery` | 200 | 114 | 0 |
| log | TestCrashLogMaintain | a rewrite is renamed into place without its fsync | `maintain-no-sync` | posix | `acked-survives` | 200 | 4 | 0 |
| log | TestCrashLogReopens | reopening drops the last whole record | `reopen-drops-last` | ext4 | `acked-survives` | 200 | 200 | 0 |
| queue | TestCrashQueueMaintain | a rewrite is renamed into place without its fsync | `maintain-no-sync` | posix | `acked-survives` | 200 | 25 | 0 |
| queue | TestCrashQueueReopens | reopening drops the last whole record | `reopen-drops-last` | ext4 | `prefix-consistency` `acked-survives` `no-resurrection` `writes-after-recovery` | 200 | 200 | 0 |
<!-- detection: table 1 end -->

A row that names more than one rule counts a run as caught when it broke any of them: which ones a crash breaks depends on what the store held when the power went.

Two things the columns don't show. The rows on `posix` need that disk: on the default one, `ext4`, TestCrashKV's `nocrc` and `strict-open` were caught in 0 of 200 runs, because a run this short ends before `ext4` writes an unsynced append back, and `maintain-no-sync` loses nothing there ([why](guide/11-crash-kit.md#what-the-kit-does-not-do)); `keep-torn-tail` needs the same torn last record, and is caught by `writes-after-recovery`, the step after a read-back that passed. And `reopen-drops-last` loses its record at a clean reopen, so it fails without a power cut too.

### Two bugs that are not in the table

| test | the bug | `MANGOSIM_DEMO_BUG` | settings | caught of 200 |
|---|---|---|---|---|
| TestCrashKVClients | a write is acked up to the last appended record, not the last synced one | `group-ack` | the table's, on either disk | 0 |
| TestCrashKVClients | the same | `group-ack` | goroutine order drawn by the seed | 34 |
| TestCrashKV | Open treats a record that crosses a read chunk as torn | `chunk-split` | the table's, ext4 | 27 |
| TestCrashKV | the same | `chunk-split` | the table's, posix | 28 |

`group-ack` shows only when one goroutine runs between two steps of another. Go's own order under mangosim did that on none of these seeds, so the kit passed the broken store every time. It takes the `sched` set, which lets the seed pick the goroutine: `eval "$(mangosim env -std fastpath,net,exec,syscall,sched)"` and `MANGOSIM_SCHED=random` ([schedule exploration](concepts.md#schedule-exploration)). The correct store of that test passed 200 of 200 runs with every one of these settings. If your store acks writes from another goroutine than the one that syncs, run the seeds that way too.

`chunk-split` needs no power cut: it fails on some seeds at a plain reopen. Drawing the read chunk per seed finds it more often ([options drawn per seed](guide/10-crash-recovery.md#try-the-stores-own-options)). These lines were counted once, with the first command [below](#run-it-yourself) and the test, bug and settings of the line; `TestDetectionTable` doesn't check them.

## Correct stores

One line per example test of the table above, with no bug planted: the same workloads and the same seeds, on both disk models. The counts are the runs of 200 where the power was cut and the runs of 200 that ended in any class but pass; the second is 0 in every line.

<!-- detection: table 2 begin -->
| test | power cut ext4 of 200 | failures ext4 of 200 | power cut posix of 200 | failures posix of 200 |
|---|---|---|---|---|
| TestCrashKV | 200 | 0 | 200 | 0 |
| TestCrashKVBatch | 200 | 0 | 200 | 0 |
| TestCrashKVModel | 200 | 0 | 200 | 0 |
| TestCrashKVWrites | 200 | 0 | 200 | 0 |
| TestCrashLog | 200 | 0 | 200 | 0 |
| TestCrashQueue | 200 | 0 | 200 | 0 |
| TestCrashLogMaintain | 200 | 0 | 200 | 0 |
| TestCrashLogReopens | 200 | 0 | 200 | 0 |
| TestCrashQueueMaintain | 200 | 0 | 200 | 0 |
| TestCrashQueueReopens | 200 | 0 | 200 | 0 |
<!-- detection: table 2 end -->

## What this doesn't say

The bugs are ours and simple: a missing fsync, a record read too loosely, an open that refuses a tear, an open that keeps a tear and writes behind it, a batch that lands write by write, a reopen that drops a record. A bug of another kind, or one that shows only at a moment seeds 1 to 200 never reach, is caught less often or never; `group-ack` above is one.

A pass is not a proof. 200 passing runs say the store kept its promise at those 200 crash points, not at every one ([what the kit does not do](guide/11-crash-kit.md#what-the-kit-does-not-do)).

The disk models are models. `ext4` follows a measured writeback timing and `posix` tears every unsynced append at any instant; neither is a drive ([experimental settings](exec.md#experimental-settings)).

## Run it yourself

Each command reproduces counts of one line of the tables, on the same 200 seeds. Run it in a shell where `eval "$(mangosim env)"` has run ([try it on the example](guide/11-crash-kit.md#try-it-on-the-example)). A row whose disk model says posix adds `MANGOSIM_FS=posix` to its command.

The planted `nosync` bug of the key-value example; it exits 1, and its counts are the first row's:

<!-- doccheck: not run: the command exits 1 on the planted bug, and it runs 200 seeds of simulator time -->
```sh
MANGOSIM_DEMO_BUG=nosync MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec "mangosim exec" -run '^TestCrashKV$' ./examples/crashkv
```

The same example's correct store; it exits 0, and its counts are the `ext4` half of the first line of the correct stores (`MANGOSIM_FS=posix` in front gives the other half):

<!-- doccheck: not run: the command runs 200 seeds of simulator time -->
```sh
MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec "mangosim exec" -run '^TestCrashKV$' ./examples/crashkv
```
