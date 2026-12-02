# nsq adapter

Target: nsqio/nsq, nsqd v1.3.0 (f580340fd5be61a94d0fef388458f027925c7fc0), go-nsq v1.1.0,
go-diskqueue v1.1.0. One nsqd node (n0, 10.0.0.1, tcp 4150, http 4151, data dir `/data`) and one
client node (n1, never faulted) running a producer and consumers (D1 spec below).

Build: `./build.sh` (`mangosim build ./guest`). nsq v1.3.0 builds with the default `syscall` std
overlay (it supplies `syscall.Flock`, see `cmd/mangosim/build.go`); there is no nsq-specific overlay,
patch or seam. Spike: job `nsq-spike`, "built nsq.wasm sha256 22dc95b869fc4f4c".

## Promises table (what the checker may and may not flag)

Source for the first four rows: https://nsq.io/overview/features_and_guarantees.html. Source for the
last two: https://nsq.io/components/nsqd.html.

| Promise | Verbatim quote | Checked how |
|---|---|---|
| Not durable by default | "messages are not durable (by default)" | Not checked: the guest runs `mem-queue-size 0`, the documented way out |
| Durable with `--mem-queue-size 0`, up to the OS and IO subsystem | "--mem-queue-size can be set to 0 to ensure that all incoming messages are persisted to disk. In this case, if a node failed, you are susceptible to a reduced failure surface (i.e. did the OS or underlying IO subsystem fail)." | Kit rule `ack-has-effect`: a PUB the server acknowledged must be delivered by the consume phase after every kill. `-bug membuf` plants the loss case. A loss (nsq-scope `ack-without-effect` only) is excused (`Report.Excused` with its reason, not a violation) only under the caveat, by six exact rules, all inside the window that starts strictly after the message's `pub.ok` and ends strictly before the consume decision line (`CLIENT dump drained|timeout|failed`; no decision line, no window, nothing excused): (1) the first server kill in the window is a power loss, an OS failure; rule 1 never looks past the first kill, because after a plain kill a lost channel `meta.dat` logs nothing, so the trace cannot tell a later power loss from a loss the plain kill alone caused; (2) the chain: a plain kill in the window, then the first power loss after it, of the same node, in the window while the message was still in the topic queue `t` (before the channel `t:ch` was created), with a `DISKQUEUE(t)` skip line of that node strictly between the plain kill and the node's next kill, that is, logged by the first restart after the plain kill (the restarted nsqd skipped to a new file because the metadata was behind the data: the kill cut the persist, then the power loss cut the file; a plain kill alone is an nsqd process crash, which the promise covers); further plain kills of that node after that restart keep the chain (go-diskqueue fsyncs only its write file, never the salvaged one), but a skip line logged only by a later restart does not count (the first restart reopened the message's file as its write file, and `writeOne` fsyncs it), while any other kill between them, an intervening power loss or another node's kill, ends it with no excuse; (3) a server nsqd logged `failed to retrieveMetaData ... input/output error` inside the window for the queue that held the message (`t:ch` metadata does not excuse a message still in `t`; go-diskqueue then starts that queue empty); (4) one loss per distinct, undelivered nsqd message id in a server `failed to put msg(<id>) ... input/output error` line, or `failed to put msg(<id>) ... no space left on device` line a host `disk: ENOSPC <op>` trace of the same node and incarnation precedes in the trace (a full disk is the IO subsystem refusing writes; the host traces the injected error before nsqd can log the drop, so a drop with no such line before it counts for nothing, fail closed), between `CLIENT dump start` and the decision; (5) a data-file read error: a server nsqd logged `reading at N of /data/<queue>.diskqueue.NNNNNN.dat ... input/output error` inside the window for the queue that held the message, with the host's `disk: EIO read` line of the same node and incarnation before it (its fault offset at or past the read position N and within one buffered record of it; one such line backs one read error), and the same node, incarnation and queue's `jump to next file` line after it — the read error and its jump are one event (go-diskqueue's `handleReadError` renames the file `.bad` and abandons it). A `positive depth at tail (K)` line binds to the line immediately before it of its node, incarnation and queue that is a read error or a zero-size read (rule 6), one depth line per such line, and never falls back to an earlier line when that one failed validation or is a zero-size read; K, the whole-queue depth nsqd logged when the reader reached the writer, is that event's own budget: an upper bound on the drop (it also counts written-but-never-acked records and depth an earlier power loss cut). Rule 5 excuses a loss only when the trace's own write-file lines (`writeOne() opened` and the restart skip lines) place the message in the file the event abandoned: for `t`, the file written at the message's pub.ok; for `t:ch`, one file written over the whole span from the later of the pub.ok and the channel's creation to the event. Files are compared by identity, not by name: go-diskqueue reuses an abandoned file's number when a power loss cuts its metadata sync, so a reopen of the same name is the same file only with no jump of it in between, and an event reads the latest file of its name that no jump abandoned before the read. Each event excuses at most K losses; a loss an earlier rule already excused spends none of them; with no depth line bound or a K that is not as nsqd prints it (a sign, a leading zero, or past the int range; such a line still binds its read, with no budget), a file the timeline cannot name, or a run of more than one server (its pub.ok lines name no server), nothing is excused (fail closed). (6) a data-file fsync failure and a power loss: a server nsqd logged `failed to sync - sync /data/t.diskqueue.NNNNNN.dat: input/output error` for the topic queue `t`, with the host's `disk: EIO fsync` line of the same node, incarnation and printed time before it (one such line backs one sync line), the node's first power loss after it, and a restarted nsqd of that node logged `reading at N of` that file `- invalid message read size (0)` and its `jump to next file` line after the power loss, while the message was still in `t` at the power loss (the channel created at or after it; the zero read itself may come later, because `t`'s reader first pumps the records before the hole into the channel, and that takes time), all inside the window, at most K losses per zero read, K from nsqd's `positive depth at tail (K)` line bound to that zero read (the same binding as rule 5; the failed syncs bound to one zero read share its K). The hole is Linux's fsync-error behaviour (grounding row D5, `disk.FsyncErrLinux`; real-Linux probe, ext4 and btrfs, 5 of 5): the failed writeback marks the dirty pages clean without writing them, go-diskqueue closes the file on the sync error and the next `writeOne` reopens it at its write position, and that write's fsync returns OK and persists the size with zeros over the dropped pages it did not rewrite; the page cache serves the bytes until the power loss drops it. Rule 6 excuses a message acked after the node's last power loss at or before the failed sync and before the power loss that followed it, whose record the trace does not show fsynced before the failed sync (with `sync-every 1` go-diskqueue fsyncs each write before it takes the next, so a publish written after it, a later op of its connection or one invoked at or after its pub.ok, acked strictly before the failed sync's time means its own fsync came first and succeeded), which the write-file lines place in that file (the file written at its pub.ok, the same file by identity at the failed sync and at the zero read); at most K of them per zero read, and with no depth line bound to the zero read nothing is excused (fail closed); the bound limits how many records a zero read excuses and does not keep any record out: a record `t`'s pump moved into the channel before the zero read and that was lost there later is still excused while the budget has room; a `t:ch` file, a meta file's error, a plain kill instead of the power loss, or a non-zero size excuses nothing. Nothing is excused while a harness-incomplete violation stands |
| At least once, while the node survives | "messages are delivered at least once" / "Closely related to above, this assumes that the given nsqd node does not fail." | Duplicates are counted, never a violation. A message acked but never delivered is `ack-without-effect` |
| No ordering | "messages received are un-ordered" | Not checked (no order assertion) |
| Fsync cadence | flag `-sync-every int`, "number of messages per diskqueue fsync (default 2500)" | The guest sets `sync-every 1`. go-diskqueue acknowledges a write before its fsync, so a power loss can still cut an acked message: rules (1) and (2) above |
| Fsync timeout | flag `-sync-timeout duration`, "duration of time per diskqueue fsync (default 2s)" | Not set by the guest; the default applies |

The checker asserts nothing else. In particular: no ordering, no exactly-once, and no guarantee
across an OS or IO subsystem failure (rules 1-5). A stricter checker would produce artifacts.

## D1 spec

`guest/main.go` (one binary, `-role server|client`):
- server: runs nsqd in process with `MemQueueSize 0`, `SyncEvery 1`, data dir `/data`, restarts under
  the host's kill/power plan. It starts as the stock binary does (`start`, after nsq v1.3.0
  `apps/nsqd/main.go` program.Init/Start): `nsqd.New`, `LoadMetadata`, `PersistMetadata`, then `Main`,
  each fatal on error, so a restarted nsqd has the topic and channel its `nsqd.dat` lists before any
  client connects. An injected EIO, or a full disk's ENOSPC, on that startup read or write is
  therefore a FATAL exit 1 (seed 1165 of the sweep row: `FATAL failed to persist metadata ...
  input/output error`; 1282 the same on the fsync; a full disk fails the same steps with `no space
  left on device`), and so is one on the first startup step, creating the data dir (seed 5851:
  `disk: EIO mkdir data`, then `FATAL mkdir /data: input/output error`, exit 1 before Main; a full
  disk fails a mkdir too: `disk: ENOSPC mkdir data`, then `FATAL mkdir /data: no space left on
  device`). That is nsqd's fail-stop on an IO subsystem failure, inside the promise's own exception,
  so the checker excuses that exit 1 (`Report.Excused`) only when, in that incarnation's own lines
  and in order, no `TCP: listening on` (Main) line comes first, the incarnation's last host disk
  error before the FATAL — any op the host traced an error for: `disk: EIO`, a pending-EIO fsync,
  `disk: ENOSPC`, or another errno, which matches neither FATAL arm — is of the FATAL's own errno
  (an EIO FATAL needs an EIO last, an ENOSPC FATAL an ENOSPC last), and then the incarnation's first
  FATAL is either `failed to (load|persist) metadata - <op> <path>: input/output error` or `... : no
  space left on device` with the path `nsqd.dat`, its tmp file, or a disk queue's `meta.dat`, or
  `mkdir /data: input/output error` or `mkdir /data: no space left on device` with that last error
  being the mkdir's own text, whole (`disk: EIO mkdir data` or `disk: ENOSPC mkdir data`;
  `mkdir data/t`, `mkdir data2` or trailing text do not count). Lines of another node or incarnation
  do not count; a FATAL after Main listened, on another path, or with no matching host error before
  it excuses nothing. Anything else stays a restart failure.
- client: publish phase (3 clients, `-client-start` 2s to `-client-stop` 11s), then the consume phase
  at `-dump` 12s (`nsqadapter.DumpAt`) with `dumpWindow` 30s (`nsqadapter.DumpWindow`; the run's stop
  must be at least `nsqadapter.StopFloor`, which is also `targets/nsq`'s default `-stop`), opened by
  `CLIENT dump start`. The consumer asks for a 1 s
  msg timeout, so a message delivered on a connection that broke is requeued, not held in flight for
  nsqd's 60 s default. The consume phase reconnects after an nsqd restart (StartTime change) and keeps
  draining; it ends "drained" when every acked message was received or three connected, empty polls in
  a row show the rest is lost (`drain`, guest/main_test.go), "stuck" when the backlog (topic depth,
  channel depth, in-flight, deferred — `stats.backlog`) holds the same non-zero value for
  `stuckWindow` (2.2 s = 2 × (1 s msg timeout + nsqd's 100 ms queue scan), longer than any live
  server's requeue path) with nothing new received and no connection change in between
  (`CLIENT dump stuck depth=N missing=M`), and "timeout" otherwise. The watch is pinned as a state
  machine, every state × event cell driven against an independent model of the poll history
  (TestDrainStuckStateMachine), and the connection bookkeeping that marks a reconnect inside one
  tick (the generation, `connGen`) has its own table (TestConnGen), and the redial decision that
  feeds it (`connStep`, behind a `consumer` seam: the `Stats` read and `ConnectToNSQD`) has its own
  table over a fake consumer (TestConnStep).
- kit events: `pub.inv/pub.ok`, one `ack scope=nsq` per acked publish released at the drain, one
  `effect scope=nsq` per distinct message delivered. `ack scope=harness id=dump-undecided` is open from
  the client start and closed by an effect once the consume phase decides; `dump-failed` marks a
  consume that gave up. One `recv nid=<nsqd id> id=<body>` per distinct nsqd message id. Duplicates are counted in the end line (`CLIENT DONE puts acked recv dups other`).

`check/check.go`: `Check(trace, Config{Servers})` wraps `checker.CheckKit` and adds the harness
classes below. Everything it reads is a line the guest or the host prints.

| Input class | Outcome | Test (check/check_test.go) |
|---|---|---|
| fault-free and kill-only real runs | ok | TestRealRunsPass |
| acked publish never delivered | ack-without-effect | TestMembufLossIsAckWithoutEffect |
| empty trace, no client end line, zero acked | vacuous run | TestInputClasses (empty, ops=0), TestEndLineWithZeroAcks |
| consume gave up (dump-failed) | inconclusive (`consume undecided`) | TestInputClasses (dump-failed), TestUndecidedConsumeIsInconclusive (fixture seed 1098), TestUndecidedIsInconclusive (seed 932 on the current guest and disk model; 2640 before the disk's early writeback) |
| consume decided stuck (`CLIENT dump stuck depth=N missing=M`): a live, connected server whose backlog (topic depth, channel depth, in-flight, deferred) held the same non-zero for the stuck window with nothing new received | inconclusive (`consume stuck`) | TestStuckDumpIsItsOwnInconclusiveClass, TestStuckSeedDecidesStuck (seed 1510 on the current guest and disk model; 1977 before the disk's early writeback) |
| a stuck line that is malformed, out of its place (not from the client node — exactly `n == servers`, the start line's node checked the same way — before `CLIENT dump start`, after the client's end), with counts the guest cannot print (depth 0, missing 0, one missing more than acked), or together with another dump outcome (drained, timeout, failed); any one bad stuck line fails closed wherever it sits among the others | inconclusive, fail closed | TestStuckLineFailsClosed, TestStuckWhyPermutations, TestStuckLineAcceptsThePrintableBounds |
| run stopped before the drain | vacuous run (errored), the undecided classes as warnings | TestInputClasses (cut) |
| end line, no dump outcome (malformed) | harness-incomplete | TestUndecidedConsumeIsInconclusive |
| client counters differ from the trace | harness-incomplete | TestInputClasses (fewer acks) |
| drained but acks released differ from acked | harness-incomplete | TestInputClasses (held ack) |
| acks counted from the trace when the end line is missing | one vacuity, no mismatch | TestCutAtEndLineCountsAcksFromTrace |
| received body never published | phantom-delivery | TestInputClasses (phantom) |
| received body never published, but a torn record (the nsqd id and body end in one run of zeros with no zero before it, the body is as long as an id first invoked before the power loss and its kept bytes are a prefix of that id) delivered after a server power loss whose restart logged the topic queue's skip line, with the record in the file's tail past the skip's write position (its length plus the records of every publish acked before the loss that is a later op of its connection or was invoked at or after its own pub.ok on another connection fit in that tail), with an nsqd id that the lost incarnation can have assigned (refused: not 16 hex digits, equal to an intact delivery's id, no intact delivery acked after the loss, a guid ms field not below that of every intact delivery acked after the loss, a publish invoked before the last ok at that least ms and not acked before the loss that is not such a delivery, the torn publish itself included, or a step of the server's clock at or after the loss), before the decision; one server only; every phantom has its own power loss and the client's `other` count equals the phantom recv events (seed 10808: `c0` plus 3 zeros). Only the phantom-delivery violation moves: a restart failure or an unexcused loss next to it stays | excused, listed in `Report.Excused` | TestTornPhantomIsExcused, TestTornPhantomIsBound, TestTornRecordShapes, TestInTail, TestInTailOnTheRecord, TestOldID, TestOldIDOnTheRecord, TestTornByIsLossBound, TestTornExcuseMovesOnlyThePhantom; the latency premise: TestNetFloorUnderTheChecker, and through target.Check TestCheckExcusesTheTornPhantomUnderTheRunsNet (seed 10808 under the sweep row's parsed options: excused under the run's Net, not under the zero Net nor through target.Check with -partdrop added) |
| the same with a byte after the zeros, zeros inside the kept bytes, a body longer or shorter than every id it continues, an id of that length first invoked at or after the loss (or only inside another line), a record longer than the file's tail past the write position or followed by more acked records than that tail holds (`c1-1` plus a zero: c1-10..c1-19 were acked seconds before the loss), two servers, no power loss or another node's, no skip line, a skip of another queue, node or incarnation, at or outside the ends of the loss-to-recv span, a recv at or after the decision, `other` above the phantom recv count, a second phantom that is not torn (before or after) or has no power loss of its own | phantom-delivery | TestTornPhantomIsBound, TestTornRecordShapes, TestInTail, TestTornByIsLossBound, TestPubInvAtIsAnchored |
| server exit not 0 or 137 | restart failure | TestInputClasses |
| server exit 1 on an injected EIO in its startup metadata step, before Main (seeds 1165, 1282) | excused, listed in `Report.Excused` | TestStartupMetaEIOIsExcused |
| server exit 1 on an injected EIO on the data dir's mkdir, before Main (seed 5851); only that exit moves, another exit or a phantom next to it stays | excused, listed in `Report.Excused` | TestStartupMkdirEIOIsExcused, TestStartupExcuseMovesOnlyItsExit |
| the same with no EIO, ENOSPC, a LOST fsync, the EIO on another node or incarnation or after the FATAL, after Main listened, a data file, another step or FATAL, not EIO, a parse error, a path outside `/data`, or exit 2 | restart failure | TestStartupMetaEIOIsPlaceTimeAndSiteBound, TestStartupMetaEIOIsPerIncarnation |
| the mkdir form with the EIO on another path (`mkdir data/t`, `mkdir data2`, trailing text), node or incarnation, another EIO after it, after the FATAL or Main, another dir, not EIO, another FATAL, or exit 2 | restart failure | TestStartupMkdirEIOIsBound |
| client exit not 0 or 137 | client crash | TestInputClasses |
| redeliveries, exit 137 | ok | TestInputClasses |
| real violation next to a vacuous run | both reported | TestRealViolationSurvivesVacuity |
| acked loss, server put drop with `input/output error` in the consume window (seed 1020) | excused, listed in `Report.Excused` | TestPutDropLossIsExcused |
| put-drop line before any publish, on the client, after the decision, of a delivered id, without window lines, not EIO | not excused | TestPutDropExcuseIsPlaceAndTimeBound |
| the same put-drop id twice | excuses one | TestPutDropExcuseCountsDistinctIDs |
| put drop next to a harness-scope loss, a duplicate effect, or a harness-incomplete run | not excused | TestPutDropDoesNotExcuseHarness |
| loss whose first server kill after its ack is a power loss (seed 1009) | excused; not for a plain kill first, a power loss before the ack or on the client, or no pub.ok | TestPowerLossExcuse |
| power loss after the consume decision, or no decision line | not excused | TestPowerLossIsWindowBound, TestWindowNeedsTheDecisionFlag |
| metadata read EIO after the ack (seed 1023: 318 acked, all lost, all excused) | excused; not on the client, before the acks, or not EIO | TestMetaEIOExcuse |
| metadata EIO after the decision, or on `t:ch` for a message still in `t` | not excused | TestMetaEIOIsTimeAndSiteBound |
| plain kill, skip line, power loss, all in the window, same node, message in `t` (seed 1104) | excused by the bounded chain | TestKillWindowLossIsExcusedByTheBoundedChain |
| the same chain with more plain kills of the node between the first kill and the power loss, with or without a restart, the power loss live or dead-process (seed 1104 edited) | excused by the bounded chain; not without the skip line, with the channel created before the power loss, or with another kill between (an intervening power loss, another node's kill) | TestChainSurvivesInterveningPlainKill, TestCaveatsChainEdges |
| plain kill, power loss, restart, skip line, power loss of one node (seed 1023, the 128 messages acked before the plain kill) | not the chain's: the skip line belongs to the restart after the intervening power loss | TestChainEndsAtAnInterveningPowerLoss |
| a plain kill and restart of the node before the window's power loss (seed 1009 edited; the shape of the held nsq channel-meta class) | not excused: rule 1 takes only the first kill | TestRule1StaysOrderedAfterPlainKill |
| the chain without the power loss, with another node, a skip line outside the two kills or on another node or queue, or no decision | not excused | TestKillWindowChainNeedsOneNodeAndADecision |
| nsqd stalled (guid time moved backwards), run did not finish | inconclusive warning; vacuity, harness-incomplete and the undecided ack are dropped, real violations stay | TestClockStallIsInconclusive, TestStallKeepsReleasedLoss |
| client end line with nothing acked, at least one server exit excused as a startup EIO (above), and every server incarnation with any trace line (its `spawn` counts) before the `CLIENT DONE` line is such an excused exit (seed 17387: n0.0's `disk: EIO mkdir data` at 0 s, n0.1 spawned after the end line; sweep sw-nsq-eio10x-1114; or two such exits) | inconclusive (`startup failed on an injected EIO`, one warning naming every excuse in exit order); only the vacuity line and the guest's unmatched `no-acked-put` harness ack are dropped: a phantom, a client crash, an unexcused restart failure, every `harness-incomplete`, every other harness ack without an effect and every nsq-scope loss stay | TestSeed17387Plan, TestStartupEIOVacuousIsInconclusive, TestStartupEIOVacuousControls, TestStartupEIOVacuousTwoExcused, TestStartupFailedKeepsEveryOtherViolation, TestStartupFailedDropSet |
| the same with a server incarnation before the end line that is not an excused startup exit (spawned and hung or killed, or listening; also before an excused one), no injected EIO, no excused exit at all, or an ack in the trace or at the end line; a vacuous run whose restarts served (seed 5851 edited to zero acks) | vacuous run (violation) | TestStartupEIOVacuousControls, TestVacuousRunWithServersUpStaysViolating, TestStartupMkdirEIOIsExcused |
| acked loss, nsqd read error on the queue's data file of an injected EIO: the host's `disk: EIO read` of the same node and incarnation, then `reading at N of /data/<queue>.diskqueue.NNNNNN.dat ... input/output error`, `jump to next file`, `positive depth at tail (K)`, inside the lost message's window, and the write-file lines place the message in the abandoned file (seeds 100617, 101756, 102848, 3894, 3994; sweeps sw-nsq-ext4ab-1112 and sweep-nsq-1111) | excused, listed in `Report.Excused`, at most K per event; a loss rules 1-3 already excused spends none of K | TestReadEIOExcuse, TestReadEIO3994ChannelQueue, TestReadEIO3894Fixture, TestReadEIOExcusedFromAbandonedFile |
| the same without the host EIO read line (or with it on another incarnation, after the error, already backing another read error, or naming a fault the read cannot have touched), without the jump or the depth line, with either before the read error, with a depth line whose adjacent error line failed validation or already holds one (also a K of 0 or one that does not parse), with a K that does not parse (a sign, a leading zero, past the int range), on another queue, with a jump of another queue, on a file that is not the queue's own, on the run's client node, in a run of more than one server, or at or outside the window's ends; a depth line embedded in a longer line, or an event line the shape only prefixes | not excused | TestReadEIOIsBound, TestReadEIOCompanions, TestReadEIOCompanionPerturbation, TestReadEIO3894DepthAndEIOBinding, TestReadErrsBindsDepthToAdjacentLine, TestDepthKMalformed, TestReadEIOServerCountFailsClosed, TestReadEIOAnchors |
| acked loss, a failed fsync of the topic's data file on an injected EIO: the host's `disk: EIO fsync` of the same node, incarnation and time, then `failed to sync - sync /data/t.diskqueue.NNNNNN.dat: input/output error`, the node's next power loss, and a restarted nsqd's `reading at N of` that file `- invalid message read size (0)` with its `jump to next file` and a `positive depth at tail (K)` line bound to that zero read, the message acked into that file before the power loss and after any earlier one, still in `t` at the power loss (the channel created at or after it, before or after the zero read), with no publish written after it acked before the failed sync (seeds 15629, 16303, 16788, 17085; sweep sw-nsq-eio10x-1114) | excused, listed in `Report.Excused`, at most K per zero read | TestCaveatsSyncLostEdges, TestCaveatsSyncLostBudget, TestZeroReadAfterFsyncEIOAndPowerLoss, TestSeedFsyncEIOPlans, TestSyncLossesKillOrder |
| the same with a plain kill for the power loss, acked at or after the power loss or at or before an earlier one (the latest earlier one, whatever the kill lines' order), a later op of its connection or a publish invoked at or after its pub.ok acked before the failed sync, the zero read before the power loss or with a non-zero size, another file, queue (`t:ch`) or node, the sync or EIO line missing, on another incarnation or time, one EIO line backing two sync lines, without the jump, after the decision, the channel created before the power loss, losses past the zero read's K, no depth line bound to it, a K that does not parse, or a second depth line after one that bound K 0 or a K that does not parse, on the client node, or a file whose name was reused; an EIO, failed-sync or zero-read line embedded in a longer line or with text after its end | not excused | TestCaveatsSyncLostEdges, TestCaveatsSyncLostBudget, TestZeroReadAfterFsyncEIOAndPowerLoss, TestSyncLossesBinding, TestSyncLossesKillOrder, TestFsyncEIOAnchors |
| a loss acked into a later file than the abandoned one (after a restart's skip), into a fresh file that reuses the abandoned file's name after a power loss, or into the channel queue with a `t:ch` skip between the later of pub.ok and creation and the event; losses past the event's K; a second event with no depth line of its own | not excused: the excess stays | TestReadEIO3894NoLaterFileExcuse, TestReadEIOFileNameReuse, TestReadEIO3994ChannelSpanEnd, TestReviewProbeSlack, TestReviewProbeSharedK, TestWriteFileTimeline, TestWriteFileIdentity |

Fixtures are nineteen real recorded runs (`testdata/*.trace.gz`, `NSQ_RECORD=<dir> go test -run
TestRecordFixtures`): faultfree (seed 1), kill-clean (seed 1, kill-only), membuf-kill (seed 1, `-bug
membuf`), and six sweep-row runs: eio-putdrop (1020), power-loss (1009), meta-eio (1023),
kill-window-loss (1104), consume-undecided (1098) and clock-stall (1092). meta-persist-eio (1165),
meta-sync-eio (1282), torn-phantom (10808: a power loss's torn record, whose file size ran past the
kept pages over zeros, delivered as a phantom; recorded on the page-grain torn crash; the current
disk model's late-writeback phase draw moved this seed, so a re-record needs another one) and mkdir-eio
(5851: the data dir's mkdir on an injected EIO) are sweep-row runs on the current guest
(stock startup), and startup-eio-vacuous is seed 17387's recorded plan (`testdata/seed17387.plan.json`,
sweep sw-nsq-eio10x-1114: the data dir's mkdir on an injected EIO, and no other server incarnation
before the client's end line); the other nine predate it. The three read-EIO fixtures (100617, 101756, 102848)
are fail traces of the sweep sw-nsq-ext4ab-1112 copied as recorded (an injected `disk: EIO read` on
the topic's data file; `chunks/*/out/fail/<seed>/trace.txt.gz`), not re-recorded runs; the fourth
(read-eio-3994, the channel queue `t:ch`'s data file, K=405) is one of sweep-nsq-1111.

### Seed 1104 (excused by the bounded chain)

The guest runs `MemQueueSize 0` and `SyncEvery 1`, the documented settings for a durable queue
(https://nsq.io/components/nsqd.html, flag `-mem-queue-size int`, "number of messages to keep in
memory (per topic/channel) (default 10000)"; flag `-sync-every int`, "number of messages per
diskqueue fsync (default 2500)"). In seed 1104 the lost message's `pub.ok` comes before a plain kill
of nsqd at 8.288 s; the restarted nsqd logs `9.412880965 n0.1 | nsqd WARNING: DISKQUEUE(t)
/data/t.diskqueue.000000.dat metadata writePos 9525 < file size of 9560, skipping to new file`; a
power loss of the same node follows at 11.389 s, before the channel is created (12.3009 s) and
before the decision (14.4805 s). The loss sits behind a power loss, so the caveat covers it: it is
excused by the bounded chain (rule 2), not by the plain kill alone.

## Scenario tests (main_test.go)

TestFaultFreeClean, TestDeterministic (seed 1 twice, same trace), TestCanaryMembuf (8 seeds, kill-only;
unbugged must be clean, membuf caught on at least 2), TestCanaryRate50 (`NSQ_CANARY=1`),
TestConsumeDecidesAfterKill (seeds 1002, 1012, 1019, 1023, 1025: the consume phase decides after a kill; fails on the guest before the redial fix; 1014 and 1084: fails on the guest before the 1 s msg timeout), TestUndecidedIsInconclusive (seed 932), TestLoadedRestarts (its trace walk), TestRecordFixtures (`NSQ_RECORD=<dir>`). guest/main_test.go: TestStatsEmpty, TestDrainDecision, TestDrainStep, TestStartLoadsAndPersistsMetadata, TestStartFailsOnBadMetadata (native nsqd).

## Sweep

`scripts/sweep_lib.sh` target `nsq` (default `-fs ext4` arm like badger, `-servers 1`), `KIND=mangosim`:
`mangosim sweep -target nsq` judges each seed through the registry target `targets/nsq` with its
checker `targets/nsq/check`, so the sweep's verdicts are this checker's
(clean, inconclusive, violating, errored; excused losses print as `EXCUSED` lines).

## Harness checklist, items 10-15

Evidence per item is in the PR body.
