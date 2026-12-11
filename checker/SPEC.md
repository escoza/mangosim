# checker: spec

Status: pilot spec (Code of Code section D, an experiment). Read this before
changing `checker`; update it in the same PR as any behaviour change.
The event reference of the invariant kit (formerly `KIT.md`) is the appendix.

## Purpose

Host-side, read-only analysis of a finished mangosim trace (`[]byte`): it turns
trace lines into verdicts (violations and warnings). It checks the hashicorp/raft
and etcd/raft guests (election safety, state machine safety, hash chain,
acknowledged-write loss, log matching, client-history linearizability), the
generic invariant kit over `EV` lines that any guest emits with `mangosim.Event`,
and the store rules for real stores (`STORE`/`STOREERR` lines). It must not run
or influence a simulation, read the wall clock to decide a verdict (except the
porcupine budget, see Invariants), or import `host`.

## Interface

- Raft checks: `Check(trace, servers)`, `CheckWith(trace, servers, kit)`
  return a `*Report` (`Violations`, `Warnings`, `Ops`, `History []Op`,
  `Leaders`, `Linearizable`, `Lin`, `Kit`, `Vacuous`, `Unreadable`, `HostBound`, ...). `Report.Lin` is a
  `LinResult`: keys checked, the `Illegal` keys and the `Unknown` keys. `Report.OK`, `Summary`, `Classes`,
  `Inconclusive`. A violation is a `Violation` value with unexported class
  and text fields, read with `Class()` and `Text()` (`String` is the text,
  `Texts` the texts of a list). Only `NewViolation` and `Violationsf` (or the
  zero value, whose class and text are "") make one, so its class is
  `Class(Text())`, fixed where the violation is made and never re-parsed;
  inside package checker `violationAt` and `(*parsed).viol` make one with
  its time, `At()` (see "Violation time").
  It encodes to JSON as `{"Class":…,"Text":…}` (no time) and decodes only when the
  class is `Class` of the text. `Violation` is an alias of the type in
  `checker/internal/violation`, the one package that touches the fields, so
  the compiler rejects a literal with elements, a field write or a
  conversion everywhere else, package checker included;
  `Class` is the single derivation (the text before its first `:`; "log
  matching" has two sub-classes), `ClassIs` matches a class, or its
  sub-class, against a wanted class, and `ClassMatches` is `ClassIs` on a
  violation's own class.
- Liveness (K5): `Report.Liveness` is a `*LivenessResult` (`At`, `Bound`,
  `Core`, `Client`, `TimeToProgress`, `Kind`, `Inconclusive`), nil for a
  trace without a `LIVENESS` phase line. Its violations are `liveness: ...`
  lines, class `liveness`; its inconclusive reasons are in
  `Report.Inconclusive`.
- Amnesia: `Report.Amnesia` lists the server boots that lost persisted
  state after a lost fsync and a crash that dropped it (invariant 19); the
  violations whose evidence names such a node after its boot carry the
  `node-amnesia` tag, and the summary counts `amnesia_tagged=N untagged=M`.
- Kit: `CheckKit(trace, KitConfig)` returns a `*KitReport`. `ParseEvents`
  yields `[]KitEvent`. One pure function per rule, each
  `func([]KitEvent) (violations, warnings []string)`: `AtMostOnce`,
  `AckHasEffect`, `LeaseExclusivity`, `Fencing`, `Convergence` (takes a
  `ConvergeConfig`), `KVLinearizable` (also returns the porcupine result and
  op count). `CheckKit` runs them through the `kitRules` table (see Rule
  registry) in that fixed order.
- Helpers: `Prune` (history rewriting for porcupine), `CmdHash` (FNV-1a of a
  put command, mirrors the guest), `TLANDJSON` (pulls `TLA {json}` lines for
  etcd/raft trace validation).
- Verdict: `Verdict` (`VerdictOK`, `VerdictInconclusive`,
  `VerdictHarnessError`, `VerdictBad`, in precedence order) and
  `Summarize(v, reasons, classes)`, the only producer of the verdict text
  that ends a seed line: `ok`, `INCONCLUSIVE: <reason>`,
  `HARNESS-ERROR: <reason>`, `N violation(s): <classes>`. It fails closed: a
  non-ok verdict without a reason keeps its prefix, an unknown value prints
  `UNKNOWN-VERDICT ...` (a bad seed to the sweep readers). Summarize does
  not pick the verdict: precedence is the caller's job, highest first,
  bad > harness-error > inconclusive > ok (any violation is bad); it prints
  the verdict it is given, so `VerdictOK` with warnings prints `ok`.
  `TestSummarizeForms`, `TestSummarizeMatchesRecordedLines`; the producers
  are listed in `verdict_test.go` (`TestJudgesUseSummarize`, with
  `summarizePending` for the ones not converted yet).
- Package knobs, both process-wide variables for tests: `NoPrune`,
  `LinTimeout`.
- Callers: `sim.Run`, `raftguest/scenario`, `viewer`, `mangosim raftsim` (cmd/mangosim),
  `lab/cmd/checkbench`, `adapters/nats/check`. Guests emit with `mangosim/event.go`.

## Invariants

Callers may rely on these. The test that enforces each is named.

1. A trace with no `EV` lines, no `STORE kind=` and no `STOREERR` lines gets
   no kit or store violations; in particular a refused append or a failed
   restart is not a store violation without the `STORE kind=` line.
   `TestNoEventsIsNoOp`, `TestClean`, `TestNoStoreKindLineNoStoreViolation`,
   `TestStoreAppendRefusedSilent`. The one exception is `guestFatalRulesWith`: a
   server's own `FATAL` or `panic:` line on its first incarnation (incarnation
   0), with no injected disk error (`disk.IsErrorTrace`: excluding a lost fsync,
   which returns OK and leaves the page cache intact before any crash) on that
   node before it, is a violation (`guest fatal: ...`) with or without a
   `STORE kind=` line, because a first-incarnation fatal or unrecovered panic
   with no disk error is a real guest/store failure and the run would otherwise
   pass as clean or with warnings only. When `Check` / `CheckWith` runs, an
   incarnation-0 `panic:` whose text is, in full, one of the raft invariant
   panics another node's amnesia can raise in a peer (`peerAmnesiaPanics`, a
   documented list per guest: etcd/raft's maybeAppend "entry N conflict with
   committed entry [committed(M)]" and commitTo "tocommit(N) is out of range
   [lastIndex(M)]. Was the raft log corrupted, truncated, or lost?";
   hashicorp/raft has none) and that comes at or after any server's amnesiac
   boot (`amnesia.tagAnyAfter`, every boot before it is named) carries the
   `[node-amnesia: ...]` tag, so it does not flip an amnesia-only seed to
   untagged. Every other panic text (a store-bug panic after another node's
   amnesia included), `FATAL` lines and pre-amnesia panics stay untagged.
   `TestGuestFatalFires`, `TestGuestFatalSilent`,
   `TestGuestFatalLostFsyncNoExemption`,
   `TestGuestFatalFirstIncarnationPanicMidRun`, `TestGuestFatalPanicBoundaries`,
   `TestGuestFatalRealTracePeerAmnesiaTagged`,
   `TestGuestFatalPeerAmnesiaBoundaries`, `TestGuestFatalPeerAmnesiaPanicText`,
   `TestGuestFatalPeerAmnesiaPanicTextSubstitution`,
   `TestGuestFatalPeerAmnesiaTwoBoots`,
   `TestGuestFatalRealTraceStoreBugPanicUntagged`; end to end,
   `scenario.TestX2StoreBugRefusalIsBad`. It runs in `Check` and `CheckWith`
   only, not in `CheckKit` (sim.Run, `mangosim test`): `KitConfig` has no server
   count yet (board follow-up).
2. A check that cannot decide is never a pass. Malformed or incomplete events
   and a porcupine timeout are warnings; `Report.Inconclusive` returns them,
   and `sim.Run` treats such a seed as inconclusive and fails it.
   `TestMalformedEventsAreWarnings`, `TestKVTimeoutIsInconclusive`,
   `TestParseMalformedAndNonEvents`.
3. Each kit rule is a pure function of the event list in trace order. Events
   at equal timestamps keep trace order, and each rule documents whether order
   matters (appendix). `TestAtMostOnce`, `TestAckHasEffect`,
   `TestLeaseExclusivity`, `TestFencing`, `TestConvergence`,
   `TestConvergenceMissingAndMixed`, `TestKVLinearizable`.
4. A request is the pair (scope, id), compared as a pair; no id choice makes
   two requests collide. `TestRequestKeysDoNotCollide`.
5. `Prune` never changes the linearizability verdict, and never applies rule 2
   to the value "". `TestPruneSameVerdict`, `TestPruneInitialValue`.
6. The raft client history and the kit's `kv.*` history agree on the same
   random histories. `TestKVPathsAgree`.
7. `CheckWith` runs the kit and merges its violations and warnings into the
   report. `TestCheckRunsKit`.
   `CheckKit` runs the rules in `kitRules` order, equal to calling the six
   functions one by one. `TestKitRulesTable`, `TestCheckKitMatchesDirectCalls`.
8. Raft safety checks: election safety `TestElectionSafety`; log matching
   `TestLogMatchingAppend`, `TestDumpLogMatching`; state machine safety and
   acknowledged-write loss `TestStateMachineSafetyAndAckedLost`,
   `TestAckedWriteLostFromCommittedPrefix`, and its silence on a stale entry
   of an older term past a node's commit index
   `TestAckedWriteStaleUncommittedEntry`, `TestAckedWriteStaleOlderTermEntry`.
   Past a node's commit index, an entry at the acked index that differs from
   the acked one and has the ack's term or a later one is still flagged
   `TestAckedWriteOverwrittenPastCommit`: the acked entry is committed, so by
   Leader Completeness every leader of a later term holds it there, and a term
   has one leader, so no correct run has such an entry. The ack's term is the
   term of the APPLY at that index, when that APPLY is the acked command.
   Without one, it is the highest term at which the acked command was seen at
   that index in an APPEND line or a dump's LOG
   `TestAckedWriteNoApplyOverwritten`, `TestAckedWriteNoApplyStaleOlderTermEntry`,
   `TestAckedWriteNoApplyRetriedAtLaterTerm`. If the acked command was never
   seen there, every differing dump entry at that index is flagged ("was never
   logged"): an acked entry is durable on a quorum, so a correct run shows it
   in some APPEND line or dump. An acked write with no APPLY at its index on
   any node is flagged ("acked write never applied")
   `TestAckedWriteOlderTermOverwriteEverywhere`, and silent once applied
   `TestAckedWriteAppliedClean`, `TestAckedWriteAppliedNotNeverApplied`,
   `TestAckedWriteAppliedOtherNotNeverApplied`: both SUTs reply ok only after
   their FSM printed APPLY at that index (raftguest through the hashicorp/raft
   Apply future, answered by the FSM goroutine after `fsm.Apply`; the etcdraft
   adapter through `notify`, called after its APPLY line). This catches an
   older-term entry that overwrites the acked index everywhere before the
   dump, which the stale-entry rule above leaves silent; hash chain
   `TestChainDivergence`; stale read and indeterminate write
   `TestStaleRead`, `TestInfoWriteMayApply`; committed entry lost (the final
   log at an applied, committed index differs in type, term or hash from
   the command that was applied, in every readable dump block, an earlier
   one included: invariant 22; an APPLY is printed for a command entry
   only, so an entry of another type there, a noop or a configuration,
   always differs) `TestCommittedEntryLost`,
   `TestCommittedEntryLostNoopOverwrite`.
   **Acked write lost everywhere** (`checkAckedEverywhere`): an
   acknowledged put whose index no readable final dump accounts for, when at
   least a quorum (`servers/2 + 1`) of readable final dumps exists, is a
   violation of its own class (not a form of "acked write lost":
   `TestClass`), one per op, naming each readable dump. A dump is readable
   for the op when it is the node's latest block (not bad), finished, whole
   (`dumpCovers`) and later than the ack: a dump older than the ack is not
   final evidence and counts as missing. A dump accounts for the index when
   it holds an entry there that is not a stale entry "acked write lost"
   excuses (any other entry's content is "acked write lost"'s job, which
   flags it) or the node's snapshot covers it: a snapshot the node applied
   to (`snap > 0`, `snap <= applied`) at or above the index (`accounts`).
   The excused stale entry (another entry than the acked command, past the
   node's commit, of a term below the ack's: `staleExcused`) is legal
   because it is not the write, so it does not hold the write
   `TestAckedEverywhereStaleEntryNoAccount`,
   `TestAckedWriteOlderTermOverwriteEverywhere`. The
   excuses, and why each is legitimate: a snapshot cover (the entry is in
   the snapshot; whether its content is right is for other rules); a
   trailing-log truncation alone (`first > idx`, `snap < idx`) is no
   excuse; fewer than a quorum of readable dumps (nodes down at the end):
   not judged. Why a quorum is enough: an ack means the entry was stored on
   a majority, any two majorities share a node, and a correct node removes a
   committed entry only by compaction up to its snapshot index, which then
   covers it; the guests have no membership change. So the rule fires only
   on a durability bug (a store that acks before its fsync, or loses it),
   a fault beyond the storage contract on a quorum (`-lostfsync`, tagged
   `[node-amnesia]` when the honest nodes' dumps are under a quorum: the
   refs are the honest dumps when they are a quorum on their own), or a
   disk-model defect. Fail closed (invariant 22): the rule reads the absence
   of an entry, so with the log table tainted and a quorum readable it is
   `Unreadable` ("... not decided: no final log holds it", once per run); a
   latest block that is bad, unfinished or incomplete is already in
   `Unreadable`; under a quorum the op is not judged, and a node without a
   block or with one older than the ack is a warning once per run ("N acked
   writes not judged for total loss: only K/M final logs"), not
   inconclusive, because two nodes down at the end with a lagging third is a
   correct run; with no finished, whole block at all (`held == 0`) the rule
   adds nothing (the 0/M warning, or `NoEvidence`); every block older than
   the ack is held and none readable, and takes the warning as `only 0/M
   final logs`, so the rule is never silent on a run whose final dumps all
   predate the ack. The ops are `checkAckedWrites`'s, past its
   op, index and every-index gates, so a refused line on either side of the
   join stays the gates' "not decided" and adds no line here.
   `TestAckedEverywhere` (the state matrix: the M1 shape, one and two dumps,
   a dump that holds the index, snapshot covers at `snap = applied` and
   `idx = snap`, `snap > applied`, truncation, unfinished and incomplete
   blocks, a dump older than, at and just after the ack, every dump older
   than the ack (the warning names 0 final logs), no dump and no finished
   block, a failed
   put), `TestAckedEverywhereQuorum` (5 and 4 servers at `q-1`, `q`, `q+1`),
   `TestAckedEverywhereTaintedLog`, `TestAckedEverywhereAmnesiaTag`,
   `TestAckedEverywhereGated`, `TestAckedEverywhereWarnOnce`,
   `TestAccountsBounds` (every comparison of `accounts` at its bounds);
   silent on every pinned trace `TestRealTraceNoAckedEverywhere`.
   Leader completeness is its own class, "leader completeness": a
   violation when the first APPEND at (index, term) has the index applied,
   `term > B` and another entry than the APPLY there (another log type, or
   another command hash): "leader completeness: index 66 applied as
   (t2,ccc91951) by n1.0, then stored as (t3,1/811c9dc5) by n2.1"; refs,
   the APPLY and the APPEND. `B` is `parsed.applyBound[idx]`, the highest
   term of the APPEND lines the trace shows before the index's first APPLY
   (`parsed.maxAppendTerm`, a running maximum; a refused APPEND does not
   raise it). Why `term > B` is sound: let tc be the term whose leader
   first committed the index; committing needs an entry of term tc stored
   on a majority, and a store prints APPEND inside StoreLogs, so an APPEND
   of term tc precedes every APPLY of the index and `B >= tc`; Leader
   Completeness (every leader of a term above tc holds the index's
   committed entry) then forbids any entry `(index, t')` with `t' > tc`,
   on any node and after any restart. The spec's form, `t' > t` with t the
   APPLY's term, is false on a legal run (Figure 8 of the raft paper plus a
   stale leader that replicates its uncommitted `(i, t3)` after `(i, t2)`
   was applied), so it is not the rule. `term > B` also means the APPEND
   comes after the APPLY (every APPEND before it has a term `<= B`), so
   the pass compares no times. The rule is keyed by index, not by node or
   incarnation: the first APPLY of an index fixes its bound, a restarted
   node's second APPLY of the same entry never moves it, and a restarted
   node prints no APPEND for the entries it recovers. The rule is a pass
   after the parse (`checkLeaderCompleteness`, after "acked write lost
   everywhere"), not in-line in `parseEntry` like state machine safety,
   because the higher-term APPEND can precede the APPLY it contradicts
   (then `t' <= B`: legal) and because in-line it would become the first
   class of traces whose first class is fixed (invariant 23). An entry at a
   higher term with the same type and hash is not flagged (sound and wider
   without the hash condition: a follow-up). An index that was never
   applied is not judged (a final log's entry there is "committed entry
   lost"'s). Fail closed (invariant 22): with the log table tainted a
   refused APPEND may be the line that raises `B`, a refused APPLY naming
   the index may be the first APPLY that fixes it, and a refused line
   naming no index may be either; a would-be violation is then
   `Unreadable` ("leader completeness at index N not decided: ...", once
   per run), never silent and never a violation. Order: the keys of
   `appends` sorted by (index, term), so one index's violations come in
   term order and three nodes storing one entry give one violation.
   `TestLeaderCompleteness` (L1 the M2-nx-linux-10 lines; L1b another
   command at a higher term; L2 Figure 8 with a stale leader, five nodes;
   L3 the higher-term APPEND before the APPLY, the maximum against the
   last APPEND; L4 the same entry at a higher term; L5 the bound is the
   first APPLY's; L9 and L9b the order by term and by index; L10 never
   applied), `TestLeaderCompletenessNotDecided` (L6, L6b, L6c one line for
   two would-be violations, L7, L7b, L7c a refused APPLY at another index,
   L7d nothing to decide), `TestLeaderCompletenessAmnesiaTag` (L8, L8b);
   the pinned counts `TestRealTraceAmnesiaTagged` (etcdraft-s26973,
   -s36690, -s83807 grow by the rule's violations).
9. Store rules fire only without an injected disk error on the node
   (`disk.IsErrorTrace`: EIO, ENOSPC, EROFS, or pending-errseq fsync EIO) or a
   lost fsync (`disk: fsync ino=N LOST`) followed by a power loss (`disk crash:`)
   on that node, and are silent otherwise: `TestStoreAppendRefusedFires`,
   `TestStoreAppendRefusedSilent`, `TestStoreRecoveryFires`,
   `TestStoreRecoverySilent`; EROFS (fs-readonly) exempts a node too
   `TestStoreRecoveryEROFSExempt`; a fault line alone, an error on another node
   or one after the failure does not `TestStoreRecoveryNotExempt`. A lost fsync
   without a subsequent power loss on that node returns OK and leaves the page
   cache intact, so it does not exempt a plain-kill restart
   (`TestStoreRecoveryLostFsyncNoPowerLoss`, `TestStoreRecoveryLostFsyncControl`,
   `TestStoreRecoveryLostFsyncWithPowerLossExempt`,
   `TestStoreRecoveryLostFsyncCrashBoundaries`). Real disk errors keep
   exempting the node across later incarnations because an EIO/ENOSPC can leave
   latent on-disk damage that an intermediate restart never reads at `Open`
   (`TestStoreRecoveryEIOTwoIncarnationsBackExempt`).
10. `Class` splits "log matching" into stored-entry and final-log classes.
    `TestClass`.
11. `TLANDJSON` returns the `TLA {` message lines of a trace, one per line with
    the marker stripped, in trace order, and nothing for a trace without
    them. `TestTLANDJSON` (the e2e test in `adapters/etcdraft/e2e` uses it
    end to end).
12. Linearizability is checked per key (`checkLin`): each key's sub-history
    on its own, all keys concurrently under one `LinTimeout`. The KV model is a
    set of independent registers and linearizability is local (Herlihy and
    Wing 1990, Theorem 1), so this keeps every violation among the ops of one
    key and adds none. The verdict is per key: Illegal if any key is Illegal,
    else Unknown if any key is Unknown, else Ok. An Unknown key is neutral:
    never a pass and never a violation; it is a warning naming the keys
    (`linearizability check timed out on U/K keys: ...`), an `Inconclusive`
    reason, and `lin_unknown=U/K` in `Summary` (absent when every key was
    decided, so decided verdict lines are unchanged). It never hides an
    Illegal key. `TestLinDifferential` (after `Prune`, against a brute-force
    search of the whole unpartitioned history and against porcupine's own
    whole-history and partitioned checks, on 6000 generated histories with
    corrupted known-bad ones), `TestLinPartitionCatchesWithinKey`,
    `TestLinCombine`, `TestLinUnknownIsNeutral`, `TestLinUnknownKitIsNeutral`,
    `TestLinRealTimeoutKeepsIllegal`.
13. Liveness is judged only when recovery was possible (the VOPR rule). The
    verdict needs exactly one `LIVENESS core=.. client=.. at .. bound ..` phase
    line, a core that is a quorum of the servers and holds the client, a
    trace that reaches the window's end, and a client that was still asking:
    it invoked a put in the window and did not print `CLIENT DONE`
    before its end. The window is `[start, start+Bound]` with `start = At`,
    or the time of the host's `LIVENESS clear at .. (core links clear)` line
    (`host.LivenessClearLine`) when the trace has one: the sim keeps its
    schedule across the heal, so a core segment held to the old heal or a
    `-partdrop` resend still due lands after `At` however healthy the core
    is, and the bound is counted only once every core-to-core direction has
    no partition-imposed arrival floor. At most one clear line, a well-formed
    time not before `At`, else an inconclusive reason — the line's presence
    is its count, never its parsed time, so a clear at `0s` or `At-1ns` is a
    line before the phase and inconclusive, not an absent line; damage before
    the window is still measured from `At` (`coreDamage`), since what wedges
    the core is the run's own injection whenever it landed. Lines between
    `At` and the clear are the partition's own tail: no ack, inv, LEADER or
    follower-state line there counts inside the window (an APPLY there is
    before the window, so it is baseline, exactly as one before `At`).
    A client stopped early (`-client-stop`, a shrunk
    plan, a plan's own stop) acks nothing however healthy the core is, so
    "no ack" then proves nothing. Nor does a client whose puts in the window
    all went to servers outside the core (the server is the last field of
    `H inv`), since those are paused or cut off for good and time out
    whatever the core does (seed 80479); that excuses "client stuck" and
    "leader without commit" (a leader elected before `At` has nothing new
    to commit without the puts), but not "no core leader": electing a leader
    needs no client. A put line without a server there, or with one out of
    range, counts as sent to the core, so a malformed line keeps the verdict.
    `TestLivenessPutsOutsideCore`, and on the real trace of seed 80479
    `TestRealTraceLivenessPutsOutsideCore` (inconclusive as recorded; still
    "client stuck" with one of its timed-out puts sent to n1 instead). The
    clear line: `TestLivenessClearShiftsWindow` (the shifted window, the
    duplicate, malformed, pre-At, zero and past-the-end clear lines, damage
    between `At` and the clear), `TestLivenessClearLinesBeforeStart` (each
    line kind moved into `[At, clear)`), `TestLivenessClearOldTrace` (traces
    recorded before the line keep their verdicts), the host-side
    `host.TestLivenessClearLineReadByChecker` (the emitted line shifts the
    window), and on the two recorded regression traces
    `TestRealTraceLivenessClear7798` (held chain: client-done inconclusive
    with the line, the pre-clear `leader without commit ... index 157`
    without it) and `TestRealTraceLivenessClear200621` (`-partdrop` chain:
    trace-ends-before-the-bound inconclusive, `leader without commit ...
    index 46` without it).
    Limits: a put sent to the core just before the bound is enough, as any
    put was before. The core is fixed by the phase line and the guests do
    not reconfigure, so a server in range but outside the core is
    "outside"; that needs revisiting once membership changes exist. The
    older idle-client gate (no put at all in the window) still excuses "no
    core leader" too. Any other input (no such line is the one
    exception: no verdict, no reason) is an inconclusive reason, never a
    violation and never a pass: `TestLivenessInconclusive` (minority core,
    client outside, malformed bound, zero bound, bad or duplicate or empty
    core, two phase lines, trace ending early, nothing after the phase),
    `TestLivenessClientIdle` (no put after `At`, puts only before `At` or
    only after the bound, gets only, `CLIENT DONE` before the bound; and
    the boundary: `CLIENT DONE` at the bound or an active client that never
    finishes is still a violation), `TestLivenessAbsentIsNoOp`. The check
    runs in the checker, not in a caller, so it covers shrink, nightly and
    plans carrying their own `-client-stop`. The default run is judged
    (not inconclusive) only because the scenario stops the client at
    `At+Bound` and it prints `CLIENT DONE` after the bound; the margin is
    small (seed 1 prints it 17 ms after), so a guest that prints it earlier
    would turn every run inconclusive, which the sweep summary would show.
    Limit, not an inconclusive: damage done before `At` (a lost fsync, a
    power loss, a disk fault that corrupted the store) and a core node that
    crash-loops on store open are not told apart from a liveness bug. The
    healed core stays wedged, which is the #32 signature (a software bug
    that outlives a healed fault), so the verdict is kept. VOPR's
    `cluster_recoverable()` would withhold it. The violation is tagged
    instead: when a core node had an injected disk fault (any
    `disk.IsFaultTrace` line) or a fail-stop (a `panic:` or `FATAL` line of
    the guest) before `At`, the message ends with
    `[core-damaged-before-at: n0 disk: EIO fsync ino=4 at 13.448s, fail-stop
    at 3.286s; ...]` (first of each kind per core node, node order) and
    `LivenessResult.Damaged` lists the same. The tag is a hint for the
    reader, not a verdict: no tag means the core was undamaged before `At`.
    The `store recovery` and `guest fatal` rules go silent after an injected
    real disk error (`disk.IsErrorTrace`, or a lost fsync realized by a power
    loss for `store recovery`), whereas the liveness damage tag uses
    `disk.IsFaultTrace` (including a lost fsync without a power loss), so a
    lost-fsync-only run can carry both `core-damaged-before-at` and `store
    recovery` or `guest fatal`.
    `TestLivenessCoreDamaged` (tagged: fault, fail-stop, both; untagged:
    clean core, fault after `At`, fault on a node outside the core, a
    non-fault `disk:` line).
14. Progress is a put of the client acknowledged in `[At, At+Bound]` at a log
    index above everything any node applied before `At`. Gets, `info`
    outcomes, acks before `At`, acks of old indices and applies by nodes
    outside the core are not progress; an ack exactly at the bound is in
    time. `TestLivenessClean`, `TestLivenessAckAtBoundIsInTime`,
    `TestLivenessLateAck`, `TestLivenessAckThatIsNotProgress`.
15. A missing progress is one violation naming the observable state at the
    bound, tested in this order: no core leader (no core node was leader at
    any time in the window; a leader is a LEADER line not followed by that
    incarnation entering follower or candidate state, storing an APPEND at a
    higher term — etcdraft discards its logger and prints no follower-state
    line — or ending via a host kill/exit line or a newer incarnation's
    `spawn` or guest line at or before `start`, while a deferred kill leaves
    the process alive until it finishes and a kill/exit strictly after
    `start` still leaves the leader counted at `start`; a stable leader with
    no new LEADER line in the window counts; `TestLivenessStaleLeader`,
    `TestLivenessDeadLeaderCountsAtStart`, `TestLivenessDeadLeaderControl`,
    `TestLivenessHostDeathAndBoundaries`), leader without commit (no core
    node applied past the baseline), client stuck (the core applied new
    entries, the client got no ack). Divergence from VOPR: a core with no
    primary at all is a violation, not inconclusive, because the core is
    healed and a quorum can elect. `TestLivenessNoCoreLeader`,
    `TestLivenessLeaderWithoutCommit`, `TestLivenessClientStuck`.
    `TimeToProgress` is measured to the end of the trace, not capped at the
    bound; `TestLivenessLateAck` pins 7 s.
16. The kit `progress` rule is off for the zero config. With `Kind` or `Min`
    set it needs at least `Min` (default 1) events of `Kind` (default `ack`)
    at or after `After`, else `liveness: no progress` (class `liveness`), also
    for a trace with no events. `TestProgress`.
17. `ConvergeConfig.Only` restricts the comparison to the listed replicas;
    state from others is ignored, a listed replica that never reported at or
    after `After` is a violation. `TestConvergeOnly`.
18. A run that exercised no workload is never a pass. `Report.Vacuous`
    (`vacuousReasons`, `vacuous.go`) holds a reason when the clients
    completed no op of any kind (`Report.ClientOps == 0`), and one per node
    that exited `UsageExit` (2: a flag the guest does not define, or a
    startup panic) at or before the first op's invocation — unless an
    injected disk error (`disk.IsErrorTrace`: a fault whose error the call
    actually saw — every `disk.FaultTraceFormats` entry but a lost fsync,
    which reports success to the guest and so cannot cause a boot panic)
    hit that same incarnation at or before the
    exit: a store that fails its first write panics at boot, a fail-stop
    the run stays judged for, not a usage error. A fault on another node or
    incarnation (either direction), a fault after the exit, a lost fsync,
    or a fault or exit whose time does
    not parse does not exempt (fail-closed, as an unparseable exit time
    does). `ClientOps`
    counts raft client history ops with an outcome (`H ok|fail|info`) plus
    `KitReport.ClientOps` (`kitClientOps`): kit kv ops (a well-formed first
    `kv.inv` of its id with a `kv.ok|fail|info`) and acks outside scope
    `harness` (`HarnessScope`, a harness's own signal). Server-side kinds
    (`effect`, `state`, `lease.*`, `fence.accept`), guest kinds and boot
    lines are not ops. A kit guest (nutsdb) has `ops=0` and its ops in the
    summary's `kit_ops=N`; `scripts/sweep12h.sh` takes either.
    `TestVacuousFamilies` (real raft, etcdraft and nutsdb traces in
    `testdata/vacuous`), `TestVacuousKitKinds`, `TestVacuousKitNotOps`,
    `TestVacuousKitFirstOp`. The reasons are also in `Warnings` and `Inconclusive`; they
    are not violations. Only host `exit` lines count (no ` | `), so guest
    output cannot fake one, and only host `disk:` error lines exempt
    (`disk.IsErrorTrace`: no lost fsync); an
    exit 2 after the first op (a panic under a
    fault), exit 137 (a kill) and exit 1 do not. Callers: `mangosim sweep`
    records a vacuous seed without violations as errored, `raftsim` counts it
    `vacuous=` and exits 2. `TestVacuousNoOps`, `TestVacuousAllUsageExit`,
    `TestVacuousUsageExitBeforeFirstOp`, `TestVacuousSilent`,
    `TestVacuousExitAfterDiskFault`; on a real recorded boot fail-stop,
    `TestRealTraceBoltBootFailStopIsJudged`; end to end,
    `adapters/etcdraft/e2e` `TestRejectedFlagIsVacuous`.
19. Node amnesia is tagged, not dropped (`amnesia.go`). A server
    incarnation 1 or later boots empty (its first `APPEND` at index 1 comes
    with no `RECOVER` before it in that incarnation) although an earlier
    incarnation of the node printed `APPLY` or `RECOVER` (both guests apply
    only entries their store reported durable), and the cause is a fault
    beyond the storage contract: a lost fsync on that node (`disk: fsync
    ino=N LOST`, `-lostfsync`, `disk.TagLostFsync`), then that node's next
    `disk crash:` line showing lost state (`files 0`, or fewer journal ops
    kept than there were), both before the boot. The crash cause is cleared
    as soon as the node recovers (`RECOVER`, or a raftguest `STORE` with
    `last > 0`), applies (`APPLY`), or appends (`APPEND` at any index,
    consuming the cause on index 1 as well), so a stale crash cause never
    tags a later empty boot after a clean recovery and a plain kill (which
    keeps the page cache and writes no `disk crash:` line). `Report.Amnesia` describes
    each such boot. An honest disk error (EIO, ENOSPC, EROFS, a
    pending-errseq fsync EIO) is never the cause: it is legal on Linux and
    the target or its store must handle it (seed 36690: an EIO on a
    directory fsync, then a store that did not re-sync it, fixed by PR #342).
    A raft safety or client-history violation is tagged `[node-amnesia: n0.1
    at 9.731s]` only when its evidence names the amnesiac node at or after
    its boot: one of the two lines of an election, log matching, state
    machine or chain conflict; the conflicting `APPLY` or the ack's server
    of an acked write lost; a final dump of a log check. Linearizability and
    acked write never applied name no node and are never tagged; nor are a
    violation between other nodes (except an incarnation-0 `panic:` in
    `guestFatalRulesWith` whose text is one of `peerAmnesiaPanics` and that
    comes at or after any server's amnesiac boot, which carries the tag
    because peer amnesia can trigger those raft invariant panics, such as
    "conflict with committed entry", on a never-restarted node; any other
    panic text, `FATAL` lines and pre-amnesia panics stay untagged (Invariant
    1 above names the tests)), one whose evidence on that node
    predates the boot, the store, `FATAL` guest-fatal, liveness and kit
    violations, an empty boot with no earlier persisted state (an incarnation
    whose predecessor never applied) and an empty boot without that cause. The class and the
    count are unchanged. The summary adds `amnesia_tagged=N untagged=M`
    over every violation when there was an amnesiac boot.
    `TestAmnesiaClasses`, `TestAmnesiaNeedsEarlierPersistedState`,
    `TestAmnesiaUninvolvedViolationsUntagged` (review 605: violations on n0
    and n1 before n2 boots empty, after an EIO or a lost fsync, untagged),
    `TestAmnesiaTagNeedsInvolvement`, `TestAmnesiaAbsentStaysUntagged`,
    `TestAmnesiaIgnoresDeadIncarnation` (a dead incarnation's line after
    its successor started is ignored), `TestAmnesiaLivenessUntagged`,
    `TestAmnesiaStaleCauseAfterCleanRecovery`, `TestAmnesiaStaleCauseControl`,
    `TestAmnesiaCauseClearedBoundaries`; real
    traces `TestRealTraceAmnesiaTagged` (26973: 103 of 208 tagged; 83807:
    140 of 275; 36690: no amnesia, none tagged) and
    `TestRealTraceWithoutFaultIsUntagged` (83807 without its lost fsync: the
    same 275 violations, none tagged). Limits: a node that recovers part of
    its state (a lost tail) is not detected; the rule is strict on purpose,
    so a violation the amnesia caused through another node (in 83807 n0.1's
    second vote let n2.1 win term 3, but the trace has no vote lines) stays
    untagged and keeps its seed a candidate. `scripts/sweep12h.sh --report`
    counts a seed apart (amnesia-only) only when `untagged=0`.
20. A kit-only trace (`Report.KitOnly`: no raft line, at least one kit
    event) has its own summary, `ops=N kit_events=E kit_ops=K` plus the
    shared amnesia and `VIOLATIONS=` parts, and none of the raft-only
    warnings ("only N/M servers dumped their logs", "no acknowledged writes
    (no progress)", and so no `NoEvidence`, item 22): they describe raft
    counters a kit guest does not have.
    `ops=` stays so `sweep12h.sh` and `sweep_preflight.sh` read it. A trace
    with any raft line and an empty trace keep the raft form byte for byte.
    `TestSummaryKitOnlyVsRaft`; the nutsdb corpus summaries
    (`testdata/corpus/nutsdb`) are recorded in the kit-only form.
21. A harness ack whose id starts `restart-failed-` (`RestartFailedPrefix`;
    the bbolt, badger and nutsdb guests emit it before they exit 1 on an
    injected EIO at start) is one `inconclusive` warning in `AckHasEffect`,
    not an `ack-without-effect` violation, and a `dump-failed` harness ack
    in the same run is excused with it (in either order in the file): the
    store was never read back. The ack covers the incarnation that emitted
    it (`RestartFailedIncarnations`): the `dump-failed` excuse holds while
    that incarnation is the last non-cutoff incarnation of its node
    (`lastNonCutoffIncarnations`), because any other later incarnation (the
    host respawns a dead node) is judged on its own. A trailing incarnation
    is a mid-retry cutoff (`legs.isRetryCutoff`) only when the trace shows
    its whole startup as one unbroken retry chain, so a startup that hung is
    never read as cut off: it has a `spawn` line, never printed
    `serverUpLine`, never printed `| FATAL ` or `| FAILSTOP `, never emitted
    an `EV` line, exited only with status `137` at the trace's end (StopAt)
    or at a `hostKill` line, each gap of the chain `spawn`, every `| RETRY `
    line, `exit 137` is at most `retryCutoffWindow` (1 s), every `| RETRY `
    line has a host injected disk error (`disk.IsErrorTrace`) at or within
    `restartDiskWindow` (300 ms) before it (at or after `spawn`, strictly
    after the previous `| RETRY `), and with no `| RETRY ` line such an
    error lies at or within `restartDiskWindow` before the exit
    (`TestRetryCutoffLegMatrix` flips each leg alone). Every
    other unmatched ack, including an acked put and a `restart-failed-` id
    in another scope, stays a violation. Under `CheckKit` only a
    `restart-failed-` ack the trace backs (`restartBacked`) is excused: an
    incarnation that printed `serverUpLine` (except pebble's deliberate
    `| FAILSTOP `) or had any unbacked exit of a status other than `0` or
    `137` (or more than one `exit 1`) is never backed; a backed `exit 1` needs
    a `| FATAL ` or `| FAILSTOP ` line at the exact exit instant and an
    injected disk error (`disk.IsErrorTrace`) of the same incarnation at or
    within `restartDiskWindow` (300 ms, covering post-EIO cleanup syscalls
    such as nutsdb's `Truncate` rollback under `-oplat` or `slow-io`) before
    the exit, at or after `spawn` and strictly after any prior `| RETRY `
    line. A disk error strictly before the exit's instant backs it only when
    the exit's instant has a `| FAILSTOP ` line or a `| FATAL ` line whose
    text names an injected errno (`carriesInjectedErrno`; `legs.errnoAt`); a
    disk error at the exit's instant backs any FATAL. So a failure for another
    reason inside the window (the guest got past the injected error and then
    failed on its own) is not excused (`TestBackingWindowNeedsErrnoText`).
    Each ack is judged on its own backing: an unbacked ack of an id is
    one `ack-without-effect` violation even when a backed ack of the same id
    comes before or after it (the warning and the violation dedupe
    separately, per (scope, id)). The backing records the errno of the
    injected errors backing the exit (`EIO`, `ENOSPC`, `EROFS`; a
    pending-EIO fsync is `EIO`; two different ones are `+`-joined,
    `EIO+ENOSPC`); it changes no verdict yet (`TestRestartBackedErrno`).
    `TestAckHasEffectRestartFailed`, `TestAckHasEffectRestartFailedLaterIncarnation`,
    `TestRestartFailedSameIDEachAckOnItsBacking`, `TestRestartBackedRollbackWindow`,
    `TestRestartBackedRejectsServedAndExtraExits`, `TestRestartFailedSupervisedCutoff`;
    `adapters/bbolt` `TestStartupEIO*`, which force the EIO on seeds 288 and
    4287 with `-faultpick`.
    A run with no `restart-failed-` ack at all whose final dump never ran while
    no write was acked (`dumpNeverRanUnacked`: a `dump-failed` harness ack and
    no acked write in the events) is one `inconclusive` warning naming the
    `dump-failed` ack, and its `dump-failed` and `no-acked-put` harness acks
    are excused: with no acked write, no acked write can be missing. Any acked
    write keeps both as `ack-without-effect`; `ackedWrites` counts as a write
    every ack outside the harness scope, every `kv.ok` but a get's, and every
    other `<kind>.ok` (nsq's `pub.ok`), so a kind it does not know counts. A
    run with a `restart-failed-` ack (backed or not, on the last incarnation
    or not) keeps the verdict of the rule above. So does a run with an exit
    line of a status other than 0 and 137 that the trace does not back
    (`unbackedExit`): backed is `restartBacked`'s meaning (`legs.backedAt`: an
    `exit 1`, a FATAL or FAILSTOP line at the exit's instant, and an injected
    disk error of the same incarnation at the exit's instant, or within
    `restartDiskWindow` before it when the FATAL names an injected errno or is
    a FAILSTOP, the rule above; `TestBackingWindowNeedsErrnoText` checks both
    readers agree), and an exit line that does not parse
    as `<time> n<node>.<inc> exit <digits>` counts as unbacked. Such a server
    stopped on its own, and the adapter's restart failure judges it. And the
    excuse needs every server shown down (`serverNotDown`): the servers are
    nodes 0 to the `dump-failed` ack's node - 1 (the raftguest client's id is
    the number of servers) plus every other node on a trace line, and each
    has to be down at the `dump-failed` ack's instant. Down is an `exit 1`
    that `legs.backedAt` backs at its instant, or an `exit 137` with a host
    kill line (`KILL`, `KILL (power loss)` or a `trace.KillAfter` line:
    `KILL (after fsync)`, `KILL (after disk op)`) of that incarnation at its
    instant, and that exit has to come strictly before the ack's instant
    (the trace times compared as numbers, `traceTime`): an exit at the
    ack's own instant keeps the violations, because the client had not
    seen it when its dump failed (fail closed), and so does an exit after
    the ack (a server that hung through the dump and stopped later). Which
    exit counts depends on whether the server node prints a ready line
    (`serverUpLine`, `| SERVER up `, the line nutsdb, rosedb, badger,
    bbolt and pebble print once the store is open and they listen) on any
    line of the trace. A node with one is judged at the ack's instant: its
    state is that of its latest incarnation that printed the ready line at
    or before the ack (up; a ready line at the ack's instant is up, fail
    closed) or exited strictly before it. An incarnation with no ready line
    by the ack (only spawned, or still in its open: pebble's
    `| SERVER errtext`, `| SERVER open begin` and `| SERVER open done` are
    not ready lines) does not replace an earlier incarnation's exit, and
    nothing after the ack counts, so a server stopped before the ack that
    restarts after it, or restarts and has not printed its ready line by
    the ack, is down. A node with no ready line on any line cannot be told
    spawned from up, and fails closed to its last incarnation on any trace
    line: down only when that incarnation's last exit line is down as
    above, so a restart that serves, before or after the ack, keeps the
    violations. nsq's guest prints no ready line (its post-`nsqd.Main`
    line, `| SERVER stopped ...`, is printed once the listeners are
    closed), so every nsq trace takes that fallback. A server with no
    state by the ack (no trace line, a first
    incarnation still in its open), one up at the ack (a hang), an
    `exit 0`, a 137 with no host kill (a guest's own 137, the host's stop)
    and any other status keep the violations. `AckHasEffect`, with no
    trace, never excuses.
    `TestDumpFailedNoAckIsInconclusive` (nutsdb seed 454042's lines),
    `TestDumpFailedWithAckStaysViolation`, `TestDumpFailedGuardIsTheDumpFailedAck`,
    `TestDumpFailedRestartFailedKeepsItsVerdict`, `TestDumpFailedNoAckWithAdapterViolation`,
    `TestDumpFailedBackedExitIsInconclusive`, `TestDumpFailedUnbackedExitStaysViolation`,
    `TestDumpFailedUnparsableExitStaysViolation`, `TestDumpFailedAckHasEffectWithoutTrace`,
    `TestDumpFailedNeedsEveryServerDown`, `TestDumpFailedStateAtTheAck`,
    `TestDumpFailedNsqNoReadyLine`;
    `adapters/badger/recovery` `TestScenarioNotExcused` (three unbacked exits
    stay violations with no warning).
22. The raft-history parse fails closed (`Report.Unreadable`, also in
    `Warnings` and `Inconclusive`; never a violation by itself), with one
    rule: **a trace line or dump block the parse cannot fully account for
    makes the run inconclusive, naming the line.** Each client `H` line is
    one `Fprintf` to the guest's unbuffered stdout (the workload `emit`),
    so a guest kill lands between whole lines: a malformed `H` line is not
    a cut but a format the checker does not know (a guest change or an
    edited trace). Every shape is covered by one field-count rule per line
    type (`lineShapes`: an exact count, or a minimum before a free-text
    tail for `H fail`, `H info` and `FSM`) and one key layout per guest
    DUMP (`dumpLayouts`: etcd/raft's 6 keys, hashicorp's 7 with `state=`),
    and every number parses base 10 (`uparse`, `iparse`: no sign, `0x`,
    `_` or overflow). Refused besides: an invocation of a duplicate id, an
    unknown kind or a server name that is not `n<N>`, a completion (ok,
    fail or info) of an unknown or already-completed id, an unknown verb, a
    put acknowledged at index 0 (the acked-write checks gate on
    `Index > 0`, and both guests reply `ok <index>` with the applied index,
    1 or more; etcd/raft adds a `-` field, dropped before the count; a get
    may legally ack with 0, but its index and value fields must be there),
    a server line whose hash is not lowercase hex, and a LOG or FSM line
    outside a dump block. The op keeps its place in the history and the
    counts (an unread invocation stays out); what changes is that the run
    can no longer pass as clean while a check read nothing.
    **Refusal is inconclusive, never a violation.** A refused line marks
    one of three derived tables as incomplete (`taint` in `parse.go`): the
    client history (any `H` line, and every table for a line that
    `trace.Parse` refuses, whatever it holds: a line that is neither a host
    line nor a guest line by the grammar below; #513 review round 8 B1,
    `1.200000000x`, `x.200000000` and `1200000000` were read as another
    time and made a history non-linearizable; round 9 B1, a `CLIENT DONE`
    or `raft:` line with such a prefix was dropped unrefused and made or
    hid a liveness violation; round 10 B1, `n3.0 x | CLIENT DONE` was read
    as a host line and made or hid liveness and safety violations), the
    apply table (`APPLY`), or
    the log table (`APPEND`, `LEADER`, `CHAIN`, `LOG`, `FSM`, a `DUMP`
    whose block is malformed). A check that reports a violation from the
    *absence* of a fact (an acked write with no apply, no log entry or no
    higher term; a non-linearizable history; a client with no
    acknowledged put; no leader; no commit) first consults the tables it
    reads, and reports an `Unreadable` "... not decided" reason naming
    the first refused line instead when one is incomplete: the
    acked-write leg reads the apply table, its dump leg the apply and log
    tables (the guard comes before the term case, so a refused
    higher-term line cannot lower the ack's term; both legs run only for
    an op the op and index gates below passed, so their apply-table guard
    is a trace-wide backstop), linearizability the history, and liveness all
    three.
    A check that joins a client op to raft facts (acked write never
    applied / lost, acked dump) decides per op, and the op is undecided
    when a refused line may stand on either side of the join: an op named
    by any refused client line (an `H` line of the client node whose op id
    parses: the op gate), and an op acked at an index that a refused
    `APPLY` names (a line `trace.Parse` accepted, with the `APPLY` field
    count and an index field that parses: the index gate — a line
    `trace.Parse` refuses never reaches the index gate, it fills `anyIdx`
    below), or
    at any index once a refused line names no index: one `trace.Parse`
    refuses, whatever it holds (the line's own text is not read at all,
    so no property of that text can narrow the gate; #513 review round 12
    B1 bred two surviving narrowings of a second string test of the line,
    and round 13 removed the test), or a refused `APPLY` that breaks the
    field count (a field
    deleted, inserted or merged puts its index at no known field: #513
    review round 6 B1, `APPLY 53 <hash>` and `APPLY 9 5 3 <hash>` brought
    another `APPLY 5` forward) or whose index field does not parse. The
    first refused line per index, and the first for every index, is
    the one the reason names. The apply table
    keeps the first `APPLY` per index, so without the index gate the next
    `APPLY` at a refused one's index would stand in for it (#513 review
    round 5 B1: etcdraft-s83807's `APPLY 37` with a malformed node prefix
    made n0.0's later `APPLY 37` the one an ack was compared with). A
    refused `APPEND`, `CHAIN`, `LEADER` or `LOG` line gates no index: the
    acked-write legs read the log table only under its guard, and a
    refused `LOG` line makes its dump block bad, which no check reads
    (gating on them hid real "acked write never applied" violations in
    `TestRefusalSiteReachesItsCheck` and `TestBadDumpHidesNeverLogged`).
    A check between two raft lines
    (election safety, state machine safety and chain, log matching,
    committed entry lost) reads no refused line, but it reads the first
    parsed line per index or term, so refusing one of two conflicting
    lines can report the conflict with the next line instead; both lines
    of that conflict are in the trace.
    The op gate (`opTaint` in `parse.go`, read first in
    `checkAckedWrites`) holds every `H` refusal after the op id parses:
    a refused line may be the op's own, and an accepted line the one
    that took its slot (review 1030 P1: an invocation moved onto id 2
    makes the real `H inv 2` a refused duplicate, and `H ok 2 6` joins
    the moved put). A refused line with no parsable id frees no slot:
    for an accepted line to take another op's (id, role), two accepted
    lines must claim it, and the second is refused as a duplicate naming
    the id. The index gate (`idxTaint` and `anyIdx` in `parse.go`, read
    second in `checkAckedWrites`) is filled by `taintIndex` at every
    `APPLY` refusal site whose prefix parsed, and every line `trace.Parse`
    refuses fills `anyIdx` itself, whatever it holds
    (`TestOneByteEditOfJoinLineGatesEveryJoin`: every one-byte edit of
    every line the join reads). Consequently, on a trace none of whose lines is refused,
    refusing any single line never adds a violation but a conflict
    between two raft lines of the trace
    (`TestRefusingAnyLineNeverTurnsCleanIntoBad`: a clean trace stays
    clean; `TestRefusingALineNeverAddsAViolation`: on a trace with
    violations, a new one is only a raft-line conflict the tables'
    first-wins order brought forward), and moving one client line onto
    another op's id, before or after that op's line of the same role,
    adds no violation beyond deleting either line
    (`TestMoveEditsNeverFabricate`, no conflict allowance).
    `TestRefusalNamingAnOpGatesIt`, `TestRefusedRaftLineGatesItsIndex`,
    `TestRefusedApplyLeavesPastCommitEntryUndecided`. `TestRefusalSiteReachesItsCheck` holds one control
    and one refused line per refusal site; `TestBadDumpHidesNeverLogged`,
    `TestRefusedAppendDoesNotLowerAckTerm`, `TestRefusedAckIsNotClientStuck`,
    `TestRefusalKeepsConflictViolations`.
    `TestEveryMalformedLineIsRefused` is the parse's class as a property:
    every line format the guests print, each edit (a field too many or too
    few, a cut, an empty field, a non-decimal or overflowing number, a
    renamed or empty DUMP key) refused and never a violation, the unedited
    trace clean; `TestRefusedInvocationIsNoLinViolation`,
    `TestRefusedServerLineIsNoAbsenceViolation`.
    `trace.Parse` (`trace`, the parser lifted out of
    `checker/route.go`) decides from the exact shape `host/sim.go`
    tracef prints, `"%d.%09d %-5s "` and then the format:
    - **Host line:** the time parses (`trace.ParseTime`); then exactly one
      space; then the who field exactly as `%-5s` gives it (a name, then
      pad spaces to width 5; no pad when the name is 5 or longer); then
      exactly one space; then a first word from the closed set of host
      first words. That set is the first word of every `tracef` format
      string in `host/*.go` (a `disk.X` format read from its
      `disk/trace.go` constant; the guest writer's `"| %s"` left out); a
      format whose first word holds a verb (`conn=%d`) contributes its
      literal part, matched as a prefix ending at the verb's position
      (`trace.HostWords`, `trace.HostPrefixes`, pinned to the
      source by trace's `TestHostWordsMatchTracefFormats`). The one host word of 1 or 2
      bytes, `FS`, is reachable by a one-byte insert, so a line whose
      first word is a host word of 1 or 2 bytes and that also holds a
      ` | ` is refused.
    - **Guest line:** the time, then one space, then the who as `%-5s`
      (a `trace.ParseWho` name `n<N>.<inc>`), then ` | `, then the message,
      exactly as the guest writer prints it (`host/sim.go` `writeOut`
      and `flushOut`, `tracef(n.name, "| %s", ...)`).
    - **Everything else whose time and who parse is refused**
      (Unreadable, run inconclusive): a ` | ` that is not at the exact
      position, padding of the wrong width, a third field that is not a
      host word, with or without a ` | ` anywhere.
    - A line whose time does not parse is refused when it holds a ` | `;
      otherwise it is an untimed line, read by the host readers as
      before (each matches only its own exact form).

    A refused line with no ` | ` taints every index (no message to find
    an `APPLY` in). Every other pass that splits lines itself skips a
    refused line: liveness (its role pass, which also taints on the first
    skipped line itself, and its damage tags), `storeRules` and
    `guestFatalRulesWith` (`TestMalformedPrefixGuestLineIsRefused`,
    `TestLivenessSkipTaints`, `TestRefusedGuestLineFeedsNoPass`,
    `TestLinePrefixGrammar`, `TestClassifyGrammar`, which moved to the
    `trace` package with the parser). `TestOneByteEditIsRefusedOrSame`
    is the router's property: every one-byte insert, replace and delete
    at every position through a guest line's separator or a host line's
    first word, on every line of the synthetic, liveness, `panic:`,
    `FATAL`, `FS` and `DISK` bases, is refused or leaves the line's kind,
    time and who as they were (with the verdict unchanged when the message
    is too); `TestPaddingEditIsRefused` and
    `TestPaddingEditOfRaftLineIsRefused` keep round 10's padding probes.
    The two
    property tests above also run on four liveness traces (`CLIENT DONE`
    before the bound, a step-down before At, a restart before At, no
    core leader with puts only to n2) with every line edited, guest lines
    of any msg included: no single-line edit turns an inconclusive
    liveness into a violation, and an edit that is not refused hides no
    violation its deletion keeps.
    A dump block whose DUMP or LOG fields do not parse is *bad*: it is
    named in `Unreadable`, its facts are read by no check (`checked`), and
    its refusal taints the log table, so a garbled number can neither turn
    a violation off (e.g. `commit=6x` once silenced the committed-entry
    check) nor fabricate one (`LOG 6 2x` once read term 0 and raised a
    false "committed entry lost"; a refused LOG line once hid the acked
    entry from "never logged", review 1019). What each check reads:
    final-log matching, the coverage check and the "only N/M servers
    dumped" count read only the latest dump per node, and a bad latest
    block makes the node count as not dumped for these final-log checks
    (an older block is no stand-in for its final log); committed-entry-lost
    is checked on every readable block, like the logged-term table and the
    acked-write dump leg (`TestBadLatestDumpKeepsCommittedLost`,
    `TestBadLatestDumpCountsAsNoDump`). Two shape reasons on the latest block per node, both
    distinct from a bad block:
    - *unfinished*: no `FSM` line ended the block. The guest writes the
      DUMP line, one LOG line per stored entry and the FSM terminator as
      separate writes, but the block is atomic in virtual time (the host
      fires events — a kill among them — only between guest steps, and a
      step ends only when the guest parks in `poll_oneoff`, which these
      straight-line writes never do), so a healthy guest never leaves an
      unfinished block: the shape means a trace the guest did not write
      this way. The checker still fails closed on it rather than read the
      prefix as the whole log.
    - *incomplete*: the block finished, but its LOG lines are not a log the
      checks can read, by `dumpCovers`'s rule: an index above the snapshot
      is missing, an index outside the announced `first..last` range, or an
      impossible range (`last < first`, or entries with `first=0 last=0`).
      An index in `first..snap` may be missing: hashicorp/raft on a
      non-monotonic log store keeps the node's old suffix below a snapshot
      it installed (`compactLogs` deletes only up to
      `min(snap, last-TrailingLogs)`) and appends from `snap+1`, so the
      store holds `first..k`, a gap `k+1..snap`, then `snap+1..last`, and
      the snapshot covers the gap. The snapshot is trusted only up to the
      node's `applied`: both guests keep `snap <= applied` (hashicorp/raft
      snapshots at the applied index; etcdraft sets `applied = snap` on
      restore and `snapIdx` at an applied idx), so with `snap > applied`
      no index is covered and every index in `first..last` must be held,
      as with `snap=0`; a full log needs no cover and stays readable.
      `snap=0` is no snapshot: every index in `first..last` must be
      held. With `snap >= last` every index may be missing (a node that
      restored a snapshot and got nothing after it holds only its old
      suffix, all under the snapshot). A hole above the snapshot in a
      finished block is a real store state, not a cut: `store.Entries`
      skips nil slots (raftguest/store) and `x2store.Entries` skips
      indices whose `GetLog` errors (an injected EIO), so the checker does
      not guess and the run is inconclusive on that store. An empty log
      announces `first=0 last=0` with no LOG line, and after a snapshot the
      range starts at the trailing logs' first index.
    `TestPutAckWithoutParsableIndexIsInconclusive`,
    `TestUnaccountableClientLineIsInconclusive`,
    `TestUnparsableServerLineIsInconclusive`,
    `TestGarbledDumpNumberIsNotAViolation`, `TestBadDumpIsReadByNoCheck`,
    `TestUnfinishedDumpIsInconclusive`, `TestIncompleteDumpIsInconclusive`,
    `TestDumpCovers`, `TestSnapshotHoleDumpIsClean`,
    `TestSnapAboveAppliedDumpIsInconclusive`.
    The pre-existing warning "only N/M servers dumped their logs" (a node
    that never dumped at all) stays a warning, not an `Inconclusive`
    reason, for 1 <= N < M: the nodes that did dump, plus every APPLY and
    APPEND line, still decide the run, and the summary carries it; an
    *announced but unreadable, unfinished or incomplete* block is
    different, because the checks would read it as a complete log.
    Two runs leave the raft checks nothing to judge, and so are
    inconclusive, never a pass (`Report.NoEvidence`, also in `Warnings`
    and `Inconclusive`; hunt 11-26: such a seed was recorded ok):
    - *0/M dumped after a request* ("only 0/M servers dumped their logs"
      and the client printed a `DUMPREQ` line, raftguest/workload): the
      client asked every server for its final log and none came, so
      final-log matching, coverage and committed-entry-lost judge
      nothing. A run that stopped before the dump time (`-stop` under the
      guest's `-dump`, 19s by default; the golden sweep and the 6s raftsim
      tests) has no `DUMPREQ` line: no node was asked, the history checks
      still decide it, and 0/M stays the warning.
    - *no acknowledged op* (`OKWrites == 0` and `OKReads == 0`,
      `NoAckedOp`: "no acknowledged writes or reads (no progress): no
      check had an op to judge"): every client op failed or timed out, so
      no history check had an op to judge. Acknowledged reads without an
      acknowledged write keep the plain warning "no acknowledged writes
      (no progress)": the reads of the initial state are still judged by
      linearizability.
    Both apply only to a run that is not vacuous (a vacuous run's
    `Vacuous` already says why; `NoEvidence` is then nil) and not
    kit-only (item 20). Only the client's own `DUMPREQ` line is the
    request: a server's `DUMPREQ` line, the client's other lines (`CLIENT
    DONE`, `CLIENT EXIT`) and a prefix, extension or other case of the word
    are not. `TestNoEvidenceMatrix` (26 of the 36 cells of writes {0,1,2} x
    reads {0,1,2} x dumps {0..3}/3 with a `DUMPREQ`: every w=0 r=0 cell and
    every d=0 cell; plus 8 rows without one: 0/3, 1/3 and 3/3),
    `TestDumpRequestIsOnlyTheClientsDumpreq`,
    `TestNoEvidenceNotForVacuousOrKitOnly`,
    `TestNoProgressNoDumpIsInconclusive`, and the sweep record
    `targets/raft` `TestNoProgressNoDumpSeedIsNotOK`.
23. The raft violation order is fixed: kit rules in `kitRules` order, then
    the history checks in op order, then final-log matching over node
    pairs in sorted node order (as before), then "committed entry lost" in
    sorted node order, within a node from its latest readable block back
    to its first, and within a block in sorted index order, each (index,
    entry) once per node, each block judged by its own commit: `lostIn`
    reads one block and the apply table only, so no other block's commit
    or entries can enter its judgment), then "acked write lost everywhere"
    in op order, its dumps in sorted node order, then "leader
    completeness" over the keys of `appends` sorted by (index, term). Two `Check`
    calls on the same trace print the same `Violations` list and the same
    `Summary`. `TestViolationOrderSorted`,
    `TestBadLatestDumpKeepsCommittedLost`,
    `TestCommittedLostReadsEachBlocksCommit`,
    `TestCommittedLostMatchesPerBlockReference` (random nodes, blocks,
    commits and entries against a reference that judges each block alone).
24. A run a host bound ended is never a pass. `Report.HostBound` lists why a
    host bound, not the system under test, ended a guest (`memory cap: nX.Y`,
    `shard.MemCapReasons` of `host.Result.MemCapHit`). `Check` never sets
    it: the code that builds the report from a run does (`raftguest/scenario`). `Inconclusive()` lists it last, after the porcupine, kit,
    liveness, `Unreadable` and `Vacuous` reasons, so a report with no
    HostBound lists exactly what it did before, and every reader that
    judges by `Inconclusive()` (nightly, replay, raftcmd, relax) sees the
    cap. Like a vacuous run, it is not a violation. `TestInconclusiveHostBound`.
25. `store unreadable` (`storeUnreadable`, `storeunreadable.go`) names the
    store's own open error behind a failed dump. `CheckKit` prints it right
    after the `dump-failed` `ack-without-effect` violation of `AckHasEffect`
    and nowhere else, one line per server node in node order, so it never
    stands alone, never replaces or excuses a violation, and never changes a
    verdict; a run that does not print that violation (an effect for it, the
    restart-failed or the unacked excuse of invariant 21) prints none.
    `AckHasEffect` has no trace and never prints it. Guest line contract
    (R15): a kit guest that cannot open its store prints `| FATAL open
    <dir>: <err>` and exits 1 at that instant (restart form), or prints
    `| DUMPERR open <dir>: <err>` when the dump's reopen fails with the
    server up (dump form); `DUMPERR close: ...` and `DUMPERR read journal:
    ...` are not open failures. A server node (any node but the
    `dump-failed` ack's) has a record in force at the ack when the latest of
    its incarnations with an exit line strictly before the ack or a
    `serverUpLine` at or before it (its own last such line in trace order)
    is an `exit 1` strictly before the ack, with a `| FATAL open ` line of
    that incarnation at the exit's instant and no `serverUpLine` of it at or
    before that instant; or, failing that, when the latest incarnation with a
    line strictly before the ack has as its last `| DUMPERR ` line before the
    ack a `| DUMPERR open ` one. The incarnation read there is the state
    `serverNotDown` reads for a node with a `serverUpLine` on some line of
    the trace, and not for a node with none (a guest that prints no ready
    line, as nsq's): `serverNotDown` falls back there to the last
    incarnation on any line, at any time, but `storeUnreadable` has no such
    fallback and reads the latest incarnation that exited strictly before
    the ack. So a later incarnation only spawned or hung before the ack, or
    exiting at or after it, leaves the earlier one's record in force (the
    line is printed, though `serverNotDown` reads the node as up there), and
    a later one with an exit line strictly before the ack is the one read,
    whatever its status. Ties fail closed: a record at the ack's instant is
    not in force. The record is
    printed only when it is the store's own error: its text names no
    injected errno's message (`injectedErrnoTexts`: input/output error, I/O
    error, no space left on device, read-only file system, any case), the
    host injected no disk error (`disk.IsErrorTrace`, a pending-errseq fsync
    EIO included) into that incarnation at its instant, and that
    incarnation sent no `restart-failed-` ack, backed or not. Lines
    `trace.Parse` refuses (invariant 22) are skipped. The line ends with the
    last `disk.IsErrorTrace` line of the node, any incarnation, strictly
    before the record (its `diskErrno` and time), or `no disk error injected
    on nN before it`, as `store append refused` does. Text:
    `store unreadable: n0.3 could not open its store at 9.140000000
    (restart): open /data: store table 1 is missing (the last
    injected disk error on n0 before it was EIO at 6.290000000)`.
    `TestStoreUnreadableRestart`, `TestStoreUnreadableDumpReopen`,
    `TestStoreUnreadableMatrix`, `TestStoreUnreadableHistory`,
    `TestStoreUnreadableNeverAlone`, `TestStoreUnreadableNoReadyLine`; the
    pebble and nsq checks drop or move it with the `dump-failed` line
    (`TestHarnessAckExplainedStoreUnreadable`,
    `TestUndecidedMovesOnlyConsumeClasses`).
26. Fsync EIO clause (`fsyncEIOMark`, `fsynceio.go`). Under
    `KitConfig.FsyncErr` = `disk.FsyncErrLinux` (the run's `-fsyncerr`,
    which `raftguest/scenario`, `viewer` (from the header's `disk` key) and
    the badger adapter pass), an `ack-without-effect` of an ack outside the
    harness scope ends with `, after an fsync EIO on nN.I at Ts path=P`: the
    latest host fsync EIO line that names its file (`disk: EIO fsync ino=N
    path=P` or `disk: fsync ino=N EIO (pending errseq) path=P`, `P` one
    canonical `trace.FormatPath` token ending the line) on a node other than
    the acking one, strictly before the ack, where the ack is the first
    `kv.ok` of the ack's id on the acking node when that is earlier than the
    ack event (a guest that releases its kit acks at the dump), else the ack
    event, and whose node has no line of a later incarnation at or before
    the ack (a restart in between replays the store). With no such line,
    and always under posix (the zero value) or any other mode, nothing is
    appended (fail closed: a knownbug row that needs the clause does not
    match). The clause changes no class and no verdict; it names a file, and
    which files explain a loss is a knownbug row's choice (`badger-wal-hole`
    pins badger's `.mem` WAL). Lines `trace.Parse` refuses are skipped.
    `TestFsyncEIOMark*` in `fsynceio_test.go`.

## Violation time

`Violation.At()` is the virtual time of the trace line that completes the
violation, or `-1` when the violation is untimed. It is not printed and not
encoded: the JSON form is `{"Class":…,"Text":…}` as before, so no record,
golden or trace byte depends on it, and a decoded violation is untimed. The
zero value, `NewViolation`, `Violationsf` and `NewAt` with a negative time are
untimed. No reader of `At()` exists yet; the contract a reader must keep (G3
wires `knownbug.Match`'s consequence and `PreFault` rules to it) is that an
untimed violation matches no rule that needs a time, so untimed is the
fail-closed side.

Inside package checker every violation goes through `violationAt(at, ...)` or
`(*parsed).viol(at, ...)`, and each site states `at`: the line's time, or the
named constant `noTime` when the class has no single instant (an end-of-run
verdict) or is not timed yet. `TestViolationSitesDeclareTime` type-checks
the package (`go/types`) and judges each name by the object it denotes, never by its spelling. It fails
when a non-test file of the package other than `violation.go` refers to
`NewViolation`, `Violationsf`, or any package-level name of the `violation`
package other than `Class`; when it refers to `violationAt` other than as
the direct callee of a call, or to `(*parsed).viol` other than as the
method of a method call (no parenthesised call, function, method or method
expression value, alias or argument); when it declares or refers to any
other method named `viol` (an interface's, a type constraint's or another
type's: a call through an interface or constraint dispatches to
`(*parsed).viol` without referring to it); or when a site's `at` is the
identifier `noTime` but not the package constant (a parameter, `:=` or `var`
of that name gives the site a time, and its class must then be timed). A
site whose format names no class (a `%` before the first `:`, or a format
that is not a constant string) takes its class from an argument the scan
does not read: when its `at` is the package constant `noTime` it is allowed
anywhere, and otherwise it is a forwarder, and the only forwarder allowed
is `(*parsed).viol`'s one `violationAt(at, "%s%s", ...)` in parse.go, whose
`at` is `viol`'s own parameter. The `at` of a timed class's site is
compared with the table below by the text of its expression. A line time
that does not parse gives `noTime`, never 0.

The timed classes and the line each one's time is (append-only: a class moves
from `noTime` to timed only in a PR that names the known-bug row needing it;
`TestViolationTimesGolden` pins each row):

| Class | `At()` is the time of |
|---|---|
| `ack-without-effect` | the `ack` event of the violation (`e.At`) |
| `lease exclusivity` | the later of the two holders' grants: the start of the overlap of the first reported pair of that holder pair (trace order), not necessarily the earliest overlap |
| `log matching (stored entries)` | the second `APPEND` line that stored the conflicting entry |
| `store recovery` | the host `exit N` line of the restarted incarnation |
| `guest fatal` | the incarnation-0 `FATAL` or `panic:` line |
| `store unreadable` | the failed open (the `exit 1` of the restart form, the `DUMPERR` of the dump form) |

Every other class is `noTime`: `at-most-once`, `fencing`, `convergence`,
`liveness` (kit and K5), `kv linearizability`, `store append refused`,
`election safety`, `state machine chain`, `state machine safety`,
`acked write never applied`, `acked write lost`, `acked write lost
everywhere`, `linearizability`, `log matching (final logs)`, `committed entry
lost`, `leader completeness`. Violations made outside package checker
(adapters, `sim`) are untimed; an adapter's judge passes its own times.

## Rule registry

The kit's rules are the table `var kitRules = []kitRule{...}` in `rules.go`
(Code of Code A2, A3). An entry is `{Name, Doc, Check}`; `Check` has the
signature `func(evs []KitEvent, cfg KitConfig, r *KitReport) (violations,
warnings []string)`, which is the pure rule function plus the config and the
report for the rule-specific fields (`kv-linearizable` sets `Linearizable` and
`KVOps`). `CheckKit` loops over the table, so **the table order is the order
of violations and warnings in `KitReport`**. The table is append-only: a new
rule goes last, never in the middle. The order is not a simulation trace
contract (the checker draws no random numbers and writes nothing to the
trace); it is a verdict-text contract.

Adding a rule is one file `rule_<name>.go` (the check function and its test)
plus one line in `kitRules`, plus its name in `## Covers`.
`TestKitRulesTable` fails unless names are unique and non-empty, every entry
has a Doc and a Check, the order is the golden one and every name is in
Covers and vice versa. `TestCheckKitMatchesDirectCalls` pins that the loop
gives exactly what calling the rule functions in order gives.

Rule names: `at-most-once`, `ack-has-effect`, `lease-exclusivity`, `fencing`,
`convergence`, `kv-linearizable`, `progress`. They do not appear in violation text (the
text keeps its historical prefixes, for example `at-most-once:` and
`kv linearizability:`).

## Determinism and trace obligations

- The checker draws from no seeded stream, writes nothing to the trace, and
  does not affect `hashcheck.sh` (that compares trace bytes; no lane runs the
  checker). It is not a trace contract: no table order here feeds the
  simulation (A3 does not apply).
- A verdict is a function of the trace bytes only, with two exceptions.
  1. Porcupine runs under a wall-clock budget (`LinTimeout`, `KitConfig.LinTimeout`,
     20 s default, per key; the keys run concurrently). A key it cannot
     decide in time yields Unknown, which
     is a warning (inconclusive), so replaying the same seed can differ
     between a fast and a slow machine only between "decided" and
     "inconclusive", never between clean and violating.
     `Report.CheckTime` is wall time and is not a verdict input.
  2. Order of violation lines. Kit rules sort what they iterate (`sort.Strings`
     in `LeaseExclusivity` and `Convergence`) and the raft final-log checks
     sort nodes and indices ("committed entry lost" included, invariant 23).
     `TestViolationOrderSorted` pins the full list.
- The virtual time in violation text comes from the trace, not the host clock.
- The liveness verdict reads the trace in order and iterates only sorted
  data (`TestLivenessDeterministic`); it needs the `LIVENESS` line the host
  writes with `-liveness` (K5) and adds no trace line.

## Non-goals

- No online checking during the run; no repair or shrinking (that is `shrink`).
- No exported registry or interface for rules: `kitRules` is unexported and
  closed to other packages. The raft checks inside `CheckWith` and the store
  rules (`storeRules`) are not in the table; a table for them waits for a
  second consumer (B1).
- The kit is not a durable-ack check: `ack` is set-based over the whole run
  (see appendix, "At-most-once effects").
- No parsing of guests other than the documented line formats.

## Covers

- `Check`, `CheckWith`, `Report`, `Op`, `Dump`
- `Bucket` (the sweep report's row label of one violation, from the same tags countTags counts; the shard record's buckets field)
- `Violation`, `NewViolation`, `Violationsf`, `Texts` (the methods Class, Text, At, String and the JSON pair, and the constructor NewAt, are declared in checker/internal/violation, not here)
- `Class`, `ClassIs`, `ClassMatches`, `CmdHash`, `Prune`, `TLANDJSON`
- `NoPrune`, `LinTimeout`, `LinResult`
- `NoAckedOp` (the warning and `Report.NoEvidence` reason of a run with no acknowledged op, invariant 22)
- `LivenessResult`, `checkLiveness`, `hostDead`, `parsePhase`, `nodeNum`, `fieldAt`
- `amnesia`, `newAmnesia`, `amnesiaTag`, `amnesiaEvent`, `ref`, `whoRef`, `nodeRef`, `crashDropped`, `tagFor`
- `KitConfig`, `ConvergeConfig`, `ProgressConfig`, `KitEvent`, `KitReport`
- `ParseEvents`, `CheckKit`
- Class list: `KitClass`, `KitClasses` (every class CheckKit prints, the
  text before the first colon of a violation or warning line; an adapter's
  class table builds on it; a test keeps it equal to the literals of kit.go)
- `AtMostOnce`, `AckHasEffect`, `LeaseExclusivity`, `Fencing`, `Convergence`,
  `KVLinearizable`, `Progress`
- Rule registry: `kitRule`, `kitRules` and its entries `at-most-once`,
  `ack-has-effect`, `lease-exclusivity`, `fencing`, `convergence`,
  `kv-linearizable`, `progress`
- `kvLinearizable`, `storeRules`, `guestFatalRulesWith`, `kvModel`, `dumpCovers`
- `checkAckedEverywhere`, `accounts`, `anyAccounts`, `ackTerm`, `staleExcused` (shared with checkAckedDumps), `finalDumps`, `dumpRefs`, `dumpText` (the rule "acked write lost everywhere", invariant 8)
- `checkLeaderCompleteness`, `lNotDecided` (the rule "leader completeness", invariant 8)
- `vacuousReasons`, `diskFaultFirst`, `UsageExit`, `VacuousNoOps`, `HarnessScope`, `kitClientOps`, `RestartFailedPrefix`, `RestartFailedIncarnations`, `lastNonCutoffIncarnations`, `restartDiskWindow`, `retryCutoffWindow`
- `storeUnreadable`, `unreadRecord`, `carriesInjectedErrno`, `injectedErrnoTexts`, `openFatal`, `openDumpErr`, `dumpErrLine` (the class "store unreadable", invariant 25)
- `dumpNeverRanUnacked`, `dumpFailedAck`, `dumpExcuseBlocker`, `serverNotDown`, `traceTime`, `hostKill`, `ackedWrites`, `noAckedPutID`, `unbackedExit`, `isExitLine`, `startupLegs`, `legs`
- `Verdict`, `VerdictOK`, `VerdictInconclusive`, `VerdictHarnessError`, `VerdictBad`, `Summarize`

---

## Appendix: the invariant kit (event reference)

Moved here from `KIT.md` unchanged except for heading levels.

### The invariant kit

Generic checkers for services that are not consensus protocols. The guest says
what happened with `mangosim.Event`; the kit turns those facts into verdicts. You
write no checker.

```go
import "go.escoza.com/mangosim/mangosim"

mangosim.Event("effect", "id", key) // the charge happened
```

The call writes one line to stdout. The host adds the node, the incarnation and
the virtual time, so the trace shows

```
0.250000000 n0.0  | EV effect id=c1-pay-0
```

`checker.CheckKit` parses the `EV` lines. It also runs inside `checker.Check`
(so `mangosim view` and `raftsim` see it) and on every seed of `sim.Run` /
`mangosim test` (`Scenario.Kit` tunes it). A trace without `EV` lines is checked
exactly as before.

#### Event format

`EV <kind> name=value name="value with spaces" ...`

- `mangosim.Event(kind, name1, value1, name2, value2, ...)`: values go through
  `fmt.Sprint` (a `time.Duration` prints as `150ms`), and are quoted when they
  hold spaces, quotes or are empty. Names and kinds cannot contain spaces or `=`.
- Time is the line's virtual timestamp. Events at the same timestamp are in
  trace order, and the checkers below say where that order matters (mostly it
  does not).
- A malformed line (a field without `=`, an unterminated quote, a kind
  missing) and an event that lacks a field its checker needs (`effect` without
  `id`, `lease.*` without `lease`, ...) are skipped and reported as a
  **warning**. See "Inconclusive results" below: a warning is never a pass.
- `mangosim.Event` is also the intended hook for coverage counters (Q2); the line
  format is the contract.

Kinds in this kit are reserved: `effect`, `ack`, `lease.acquire`,
`lease.release`, `fence.accept`, `state`, `kv.inv`, `kv.ok`, `kv.fail`,
`kv.info`. Use any other kind for your own facts; the kit ignores them.

#### Inconclusive results

A check that cannot decide is not a pass. The kit reports two things:
violations (an invariant is broken) and warnings (it could not check
something: a malformed or incomplete event, an unreadable ttl or token, a kv
history porcupine ran out of time on). A seed with violations is *violating*. A
seed with warnings and no violation is **inconclusive**: `sim.Run` lists it
separately from violating, errored and clean seeds, with the reasons and a
replay command; it fails the test; `mangosim test` counts it
(`N inconclusive` in the scenario line, one `seed S INCONCLUSIVE ...` block
each) and exits non-zero; `mangosim view` shows `INCONCLUSIVE` and the warnings.
Fix the event (or raise `KitConfig.LinTimeout`, default 20 s of wall time) and
re-run. Replaying a seed repeats the same verdict, except that a porcupine
timeout depends on the speed of the machine.

#### At-most-once effects

*Each request's side effect happens at most once, however often the client
retries, restarts or is partitioned.*

Emit `effect` where the side effect is applied (just after the database write,
the charge, the send), with the request or idempotency key:

```go
mangosim.Event("effect", "id", key)                    // one effect per key
mangosim.Event("effect", "id", key, "scope", "email")  // one effect per (scope, key)
```

Violation: `at-most-once: effect "c1-pay-0" applied 2 times (n0.0@250ms, n0.1@900ms)`
(with a scope: `effect "a" (scope "email") applied 2 times`). It counts across
the whole run, across restarts and across nodes, and equal timestamps still
count as two. The request is the pair (scope, id), compared as a pair: no
choice of ids can make two different requests collide. An effect without an
`id` is a warning.

Companion check, *every acknowledged request has a recorded side effect*: emit
`ack` where the client learns the request succeeded.

```go
mangosim.Event("ack", "id", key)   // optionally "scope", as above
```

Violation: `ack-without-effect: "k" acknowledged by n1.0@1.2s but no effect was
ever recorded`.

When the unmatched ack is the harness `dump-failed` and a server could not open
its store with the store's own error (`| FATAL open <dir>: <err>` and `exit 1`,
or `| DUMPERR open <dir>: <err>`), a `store unreadable: ...` line follows it,
naming that error (invariant 25).

This is weaker than "no acknowledged write is lost", and the difference
matters:

- It is set-based over the whole run: it does not check that the effect came
  *before* the ack (an `effect` traced after its `ack`, even later, satisfies
  it).
- It cannot see an effect that was recorded and then lost, for example applied
  in memory, acknowledged, and rolled back by a crash before it was durable.
  The event `effect` means "it happened", not "it is still there".

To catch lost durable writes, state what survives: have replicas (or a
recovered node) emit `state` events and use the convergence check, or put the
operations in the kv history. A "durable-ack" check, which would require the
effect to be in the replicas' final state, is not part of the kit yet.

#### Lease and lock exclusivity

*No two holders of the same lease overlap in virtual time.*

Emit from the authority that grants and releases the lease (the lock service,
or the elected leader), not from the holder's belief:

```go
mangosim.Event("lease.acquire", "lease", name, "holder", id, "ttl", 150*time.Millisecond)
mangosim.Event("lease.release", "lease", name, "holder", id)
```

- A hold is the half-open interval `[acquire, end)`. It ends at the first of
  the ttl running out, a `lease.release` by that holder, or that holder
  acquiring again (a renewal, which starts a new interval: the same holder
  never overlaps itself).
- Half-open means a lease that expires exactly when another holder acquires
  does not overlap. One nanosecond earlier it does. A release and an acquire at
  the same timestamp do not overlap, whichever comes first in the trace. Two
  acquires at the same timestamp with the lease still held do.
- No `ttl` means held until released. A holder that dies without a release and
  without a ttl keeps the lease forever, and the next grant is a violation, so
  give leases a ttl or emit the release when the session dies.
- `holder` defaults to `n<node>`. `lease.release` of a lease the holder does not
  hold is ignored.
- `ttl` must be a Go duration **with a unit** (`150ms`, `2s`; `time.Duration`
  values print that way). A bare integer (`150`) is ambiguous and is rejected,
  as are a negative or unparseable ttl and an empty one: the acquire is skipped
  and a warning is reported, so the seed is inconclusive. It is never read as
  "held forever" or as nanoseconds. `ttl=0` is a hold of no length.

Violation: `lease exclusivity: lease "L" held by a (n1.0, from 10ms until 110ms)
and by b (n2.0, from 50ms until 150ms): overlap [50ms, 110ms)`. Reported once
per pair of holders per lease.

##### Fencing tokens

Leases cannot stop a paused holder from writing after its lease expired; a
fencing token makes the *resource* refuse it. Add a monotonic `token` to the
grant, and emit `fence.accept` where the protected resource accepts a write:

```go
mangosim.Event("lease.acquire", "lease", name, "holder", id, "ttl", ttl, "token", tok)
mangosim.Event("fence.accept", "res", "disk-1", "token", tok)   // "res" defaults to "lease"
```

Violations:

- `fencing: resource "disk-1" accepted stale token 1 (n0.0@6ms) after token 2
  (n0.0@5ms)`: a write with a lower token than one already accepted. Equal
  tokens are fine.
- `fencing: lease "L" granted token 3 to b ... after token 3 to a`: tokens must
  not decrease per lease and must strictly increase when the lease changes
  hands. A holder renewing may keep its token.

A `lease.acquire` without a token is not part of the fencing scheme. A token
that is not an unsigned integer, or a `fence.accept` without `res` (or
`lease`) or without a token, is a warning. Fencing is independent of the
exclusivity check: a service that relies on fencing can still be checked for
exclusivity of the *grants*, and the stale write is what the fencing check
catches.

#### Eventual convergence

*After faults stop and the system has had time to repair, replicas agree.*

Each replica reports what it holds, as often as it likes (at the end, after
every apply, on a timer):

```go
mangosim.Event("state", "replica", id, "key", k, "value", v)  // one key
mangosim.Event("state", "replica", id, "value", digest)       // a whole-store digest
```

The last report per `(replica, key)` at or after the quiescence time is the
replica's final value; all replicas must agree. Reports are compared in two
groups, so a service can use both styles without false alarms:

- **keyed** reports (`key` given): among the replicas that sent any keyed
  report, for every key anyone reported. **A key a replica did not report is
  the empty value `""`**, the same as a key it reported as `""`: a deleted key
  reported as `""` agrees with a replica that omits it (as in the kv model, a
  read of an unwritten key is `""`). A replica that does not know a key the
  others hold a value for diverges.
- **digest** reports (no `key`): among the replicas that sent a digest.

A replica that only sent digests is not compared on keys, and one that only
sent keys is not compared on digests; one that sent both is in both. Set the
quiescence time in the scenario, as the end of the last fault plus the
protocol's repair window:

```go
sim.Scenario{
    Kit: &checker.KitConfig{Converge: checker.ConvergeConfig{
        After:    4 * time.Second, // faults end by 2.5s, repair takes ~1s
        Replicas: 3,               // all three must report after that
    }},
}
```

- Reports before `After` are ignored (replicas legitimately differ during
  faults). A report exactly at `After` counts. The default `After` of 0 compares
  the last report of every replica.
- A replica that did not report after `After` is not compared, unless
  `Replicas` says how many must; fewer is a violation
  (`convergence: only 2 of 3 replicas reported state at or after 4s`), also
  when nobody reported at all. Set `Replicas` whenever you instrument state, or a
  dropped event hides a divergence.
- A report is the replica's complete value for that key. A replica that
  reported other keys but not this one holds `""` for it (that is how a lost
  write shows up).
- The default `After` of 0 compares every replica's last report, including a
  replica that was killed near the end and never restarted. Set `After` (and
  `Replicas`) for scenarios with kills.
- No state events and no `Replicas`: nothing to compare, clean. Replicas that
  all report the empty value agree.

`ConvergeConfig.Only` (names as in the `replica` field, or `n<node>` when
absent) restricts the comparison to those replicas, for example the healed
core of a liveness phase; a listed replica with no report at or after `After`
is a violation (`convergence: replica n7 reported no state at or after 0s`).

Violation: `convergence: replicas disagree on key "k" after 4s: r0="1" r1="2"`
(digests: `... disagree on state after 4s: ...`).

For the simplest case, a guest that prints `FINAL <state>` lines and
`sim.Converge` (the host compares the last line per node) still works.

#### Progress

*After the core is healed, the service keeps acknowledging work.*

```go
Kit: &checker.KitConfig{Progress: checker.ProgressConfig{
    After: 14 * time.Second, // the liveness phase's At
    Min:   1,                // events of Kind (default "ack") at or after After
}}
```

Off for the zero config (a set `After` alone does not turn it on). Counts to
the end of the trace, with no upper window. Violation:
`liveness: no progress: 0 "ack" events at or after 14s, want at least 1`
(class `liveness`).

#### KV linearizability

*A generic key-value history is linearizable* (porcupine, checked per key as
in invariant 12, and `checker.Prune` for indeterminate writes, the same model and time budget as
the raft history).

```go
mangosim.Event("kv.inv", "id", op, "op", "put", "key", k, "val", v)   // call
mangosim.Event("kv.inv", "id", op, "op", "get", "key", k)
mangosim.Event("kv.ok", "id", op)                                      // put returned
mangosim.Event("kv.ok", "id", op, "val", v)                            // get returned v; no val = key missing
mangosim.Event("kv.fail", "id", op)    // definitely did not happen (rejected)
mangosim.Event("kv.info", "id", op)    // outcome unknown (timeout)
```

- `id` is unique per operation in the run. The process is the node that
  emitted the invocation.
- A put with no completion, or `kv.info`, may take effect at any later time.
  A get with no completion or `kv.info` is dropped. `kv.fail` operations are
  dropped.
- Calls and returns with the same timestamp are concurrent (porcupine orders
  calls before returns at equal times), so a read that returns at the instant a
  write is invoked can see either value. A read invoked strictly after a put
  returned must see it.
- A read of a key never written returns `""` (omit `val`), the model's initial
  value.

Violation: `kv linearizability: history of 6 ops is not linearizable on
I/K keys (k ...)`, naming up to the first 5 Illegal keys (sorted) of the K
distinct keys. If
porcupine does not decide within `KitConfig.LinTimeout` (default 20 s) the
result is a warning, `kv linearizability: inconclusive, porcupine did not
decide U/K keys (...) ...`, and the seed is
inconclusive, not clean. `checker.NoPrune` disables the pruning for
differential testing. `Check`'s own raft history builds its operations
separately; `TestKVPathsAgree` runs random histories through both and requires
the same verdict.

#### Using the kit

- From a scenario: nothing to do. `sim.Run` and `mangosim test` run the kit on
  every seed and fail the seed on a violation with the usual replay command;
  `Scenario.Kit` sets the convergence window. See
  `examples/httpretry` (at-most-once and ack-without-effect).
- From a trace: `checker.CheckKit(trace, cfg)` returns a `*KitReport`
  (violations, warnings, event counts); `checker.Check` and `checker.CheckWith`
  include it in `Report.Violations`, `Report.Warnings` and `Report.Kit`.
- Each checker is also an exported pure function over `[]KitEvent`
  (`AtMostOnce`, `AckHasEffect`, `LeaseExclusivity`, `Fencing`, `Convergence`,
  `KVLinearizable`), for tests of your own.
