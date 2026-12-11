# Harness checklist

Outside contributors: see adding-a-target.md.

Every new or changed adapter harness/checker must satisfy these before its first sweep, and the PR body must tick each line with evidence.

1. **Unknown is not failed.** A client op whose reply is an error or a timeout after it was sent has an UNKNOWN outcome: the checker treats it as "maybe applied, at any later time" (kit `kv.info`, not `kv.fail`). Never retry an unknown op with the same op id (badger seeds 4/44).
2. **No transport-level resends.** Mutating ops are never HTTP GET. Go's client re-sends GETs on a broken keep-alive. Use POST and disable client retries, or use a custom transport like raftguest's.
3. **Unique operation ids.** Every op has a unique id. The checker rejects a trace where one id is applied twice and the client didn't send it twice.
4. **Acked must survive.** An op the client got an ack for must be visible after crash and recovery, unless the fault model says the ack was legally lost. If so, tag it, e.g. node-amnesia.
5. **Liveness rules need a reachable target.** "Stuck" is only flagged when the op went to a node that is up and connected to a quorum.
6. **Both-side tests.** The check package has unit tests with a trace that must pass and a trace that must fail, for each rule. A mutant that disables each rule fails a FAST test, not only slow scenario tests.
7. **Canary.** A `-bug` planted defect is caught at a stated rate; `-faults 0` gives 50/50 clean; ops>0 on every seed.
8. **Real-Linux behaviour.** Default disk model `-fs ext4` for disk targets. List any syscall or fs behaviour the target relies on that has not been compared with Linux (see docs/grounding.md); errno text comes from the stdoverlay set.
9. **Verify in the gate environment.** Final lint and tests run through the batch runner (a git-archive copy), and each claim names the commit sha it ran on.

10. **Excuses and judgments are narrow and come with a negative test**. Any rule that excuses a symptom, or judges it as something milder, must fit the fault to the symptom on all three of:
    - **place:** the goroutine that panicked, not any goroutine in the dump; the exact node and replica;
    - **time:** bounded on both sides, with the fault before the symptom and inside a stated window;
    - **site:** an exact frame or message, plus an exit code tied to the path that named the stop.

    Each excuse ships a test where a real failure of the same shape, with a fault elsewhere or at another time, is NOT excused. Fixtures come from real traces, edited.
11. **Harness code inside the guest stays out of the schedule**. Masks, observers and probes compiled into the guest, such as the known-bug masks or the memberlist state mirror, must not draw on the guest runtime's random stream or change its scheduling while they are idle or before they act. Many runtime operations draw. In go1.27.3 these include:
    - ranging over a map (`internal/runtime/maps/table.go:757-758`);
    - making or clearing a map (`maps/map.go:288,352,786`);
    - any `select` with two or more cases, ready or not (`runtime/select.go:191`);
    - a lock or wait that blocks (`runtime/sema.go:381`);
    - `math/rand`, `math/rand/v2`, `crypto/rand` and `hash/maphash`;
    - `os.CreateTemp` and `os.MkdirTemp`;
    - new goroutines and timers, which change the schedule.

    The list is not complete, so the guard is the test, not the list. An identity test (gate off, or no hit, gives a byte-identical trace up to the first hit) must run on the lanes and workloads that actually execute the code. A test whose workload never reaches the site proves nothing; `TestMaskNoHitIsIdentity` never ran the lane where its registry row's mask lives.
12. **A sweep target is judged by its adapter's own checker**. If an adapter has its own checker package (`adapters/<name>/check`), its sweep target uses a `KIND` host that calls it, or it is a registry target whose `Seed` calls it, such as `targets/memberlist` or `targets/pebble` (`mangosim sweep -target <name>`). It also needs a test that runs through that judge:
    - one recorded known-bug trace, which must come out a violation;
    - one faults-0 seed, which must come out clean.

    This applies to targets added from now on. The existing `KIND=mangosim` targets (raft, raft-main, raft-x2, etcdraft, etcdraft-full, nutsdb, bbolt, rosedb, badger) keep the sweep's built-in judge (pebble, memberlist and nsq are also `KIND=mangosim` in `scripts/sweep_lib.sh` but are judged through their registry target). Three of them (nutsdb, bbolt, badger) have their own check package, so whoever next changes one adds the known-bug-trace test through the sweep judge, or moves it to a `KIND` host if that test fails. The generic judge marked a known pebble bug inconclusive with 0 violations, and passed paxi's faults-0 crash. Item 7's 50/50 clean at faults 0 still holds. The only exception is a known failure listed by its exact signature (item 10: seed, cut, replica, frame), like paxi seed 36 in `scripts/sweep_lib.sh`.
13. **Checker state logic is tested over line orders and incarnations from round 1**. When a checker keeps state across trace lines (acks, leaves, restarts, incarnations), a PR that adds or changes such state ships two kinds of test in its first review round:
    - a test generated over the line orders that the trace can really produce for each fixture, either all permutations of the lines that are concurrent or a bounded random set from a fixed seed, with a stated verdict for each order;
    - fixtures for the incarnations around a restart: before, at and after the restart, including a reused id.

    Each fixture also gets one mutant, a rule disabled or a comparison flipped, that the generated test kills. Paste the run. Hand-written fixtures alone follow the author's own model of the order, and that model is what the reviews kept finding wrong.

14. **Glue code and trust decisions get a mutant per line in round 1**. A PR plants one mutant on every changed line that only `main()`, a worker pool, a tally or summary printer, or a trust or excuse decision reaches, and runs the package's whole test suite against each. It pastes the table of mutants and rcs in its first review round. A survivor either gets a test, or moves into a function with a unit test, or is listed with the reason it cannot change any output (for example, speed only). A survivor that changes no verdict (no run's pass or fail, exit code or checker result moves) may instead go under the review's `## Follow-ups` with its file:line and mutant. A mutant that only breaks the build does not count: plant a variant that compiles.
15. **Tests never hard-code the size of a registry or table**. A test that checks a registry, table or list compares against the registry itself, such as `knownbug.Load()`, and finds rows by ID, so adding a row cannot break it. The specific rows a test cares about are still asserted by ID.
16. **Every walk over a list gets a first-only and a last-only mutant in round 1**. For every loop, `grep`, `head`, `tail` or `jq` filter over a list of paths, packages, modules, rows or seeds that a decision rests on, the PR plants one mutant that keeps only the first element and one that keeps only the last, and adds a fixture whose deciding element sits in the middle of the list (after a non-deciding element in sort order). Both mutants go in the item 14 table.
17. **An excuse defers a judgment; it never drops it**. A fault, stepdown, latch or clock window *overlaps* a judged event when it starts before the event's current deadline and ends after the event itself (an open-ended window ends at the trace end). An overlapping window moves the deadline to the window's end plus the rule's bound, the same bound the rule applies without faults. Repeat the push while another window overlaps the new deadline, until the deadline stops changing, so chained windows (a stepdown followed by a kill) are handled. Then judge the event against the first healthy witness after the final deadline. Only when no healthy witness exists before the trace ends is it inconclusive, and the output counts inconclusive events apart from clean ones. A rule with no time bound (for example "every acked write is readable at the end") has no deadline to push; there an overlapping window makes the event inconclusive only if the window is still open at the judging witness. Round 1 needs a property test for every excuse kind, over single windows that end before, at and after the deadline, open-ended windows, and two chained windows. The item 14 table gets these mutants: one that makes each window open-ended, one that returns early in place of moving the deadline, and one that pushes the deadline only once. Like item 16, this binds every walk over the excuse windows. A label that claims impossibility ("unreachable", "never") needs the same proof as the claim: name what the enumeration leaves out, or use a "not seen" label.
18. **"Traces unchanged" needs hashes**. A PR, commit or comment that says a change leaves traces, seeds or pinned repros unchanged gives the sha256 of the trace before and after, for at least one default-workload run and one run of each workload mode it names. A guest code change moves `-wl` traces chaotically, even when the new code never runs (round 8: three variant guests each moved them differently), so after any guest change, every pinned `-wl` seed is re-selected or re-checked.
