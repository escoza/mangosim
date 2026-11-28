# Adding a target

A target is a Go system (a library or a server) that mangosim runs as a wasip1 guest under the simulator, with a
workload that drives it, a fault plan that hurts it, and a checker that judges the trace of each seed. This page
takes you from an empty directory to a target that `mangosim sweep -target <name>` runs, with the tests it needs
before its first sweep. The worked example is `memberlist`, the smallest target that is registered with the sweep.

Two directory layouts exist, and a registered target uses both:

- `adapters/<t>/` holds the guest: the system's driver program (`guest/`), its own `go.mod` that pulls the
  system in, a `build.sh`, and a `README.md` that says what the guest does and what the checker promises.
- `targets/<t>/` holds the registry entry and the judge: `target.go` (the `sim.Target`, the per-seed runner and
  the verdict mapping), `check/` (the checker over the trace), `SPEC.md` and the tests.

Older adapters keep their judge inside `adapters/<t>/` and run their own sweep host. Do not copy that layout for a
new target; the registry path below is the one the `mangosim` commands know.

You need Go, the repository checked out, and a way to install `mangosim` (`go install ./cmd/mangosim` at the repository root, which puts it in `$(go env GOBIN)`, or in
`$(go env GOPATH)/bin` when that is empty; the commands below call `mangosim`, so that directory must be on your `PATH`).
Do not use `go build -o mangosim ./cmd/mangosim` here: `mangosim` is a package directory, so the binary lands inside it.
Read [concepts.md](concepts.md) first: it says what the simulator makes deterministic and what it does not, and a
target that leans on something outside that list gives you traces that do not replay.

## 1. The guest

Create `adapters/<t>/guest/main.go`, a `main` package that runs one node of your system. The simulator starts one
instance of the guest per node, each with its own address, disk and clock, and passes every instance the same
scenario flags (`guestArgs` in `sim/writers.go`):

- `-id <i>`: the node's id, 0 to n-1 for the servers and n for the client node;
- `-n <n>`: the number of servers;
- `-read <mode>`: the read mode, which a guest with no read path ignores;
- `-role client`, on node n only. Node n is the scenario's client node, and every guest must start on it even if it
  has nothing to do there (memberlist's idles);
- `-getput`, with no value, when the run sets `-getput`;
- `-bug <name>` when the run plants a defect, and `-client-stop` and `-dump` when the run has a liveness phase;
- the run's `-args` values, verbatim and last: this is how a target's own guest flags reach the guest (memberlist's
  checker reads its `-every` back out of them).

The guest reads these with the standard `flag` package (there is no guest-side `sim` API;
[writing-tests.md](writing-tests.md) describes the `sim` API that host-side tests use). It must accept every flag
above, also those it has no use for, or flag parsing fails and the node does not start. Memberlist's guest is
`adapters/memberlist/guest/main.go` (`parse` lists the flags it accepts and ignores); its network seam, which swaps
the system's sockets for simnet, is `guest/transport.go`.

Give the guest its own module, because the system under test pins its own dependencies:

```
adapters/<t>/go.mod
adapters/<t>/build.sh
```

`build.sh` runs `mangosim build -o <t>.wasm ./guest` (copy `adapters/memberlist/build.sh`). Build with `mangosim build`, not
a plain `GOOS=wasip1 go build`: it applies the overlay that gives the guest the simulated clock, network and disk. The
`mangosim build` flags are in `mangosim build -h`.

The guest prints one line per event the checker needs (a join, an operation and its reply, a state change) to its
log, and nothing else that varies between runs. Every line the checker reads is part of the trace and therefore of
the replay hash.

## 2. The checker

Create `targets/<t>/check/check.go` with a function `Check(trace []byte, cfg Config) *Report`. The report has three
parts, and the verdict mapping in step 3 reads exactly these:

- `Violations`: broken invariants. Each has a class, fixed where the violation is made, so one root cause is counted
  once.
- `Warnings`: the run could not be fully checked, for example it stopped early. A run with warnings is inconclusive.
- `Stats`: workload counters, which include the number of operations the run performed.

`Report.Summary()` is the one-line text a sweep prints for the seed. Memberlist's checker is
`targets/memberlist/check/check.go` (`Check`, `Report`, `Summary`). The checker must model every fault kind the
target's default mix can plan (step 4); a planned fault it does not know is a warning, and the seed is inconclusive.

## 3. The registry entry

Create `targets/<t>/target.go` with an exported `Target` of type `sim.Target` (`sim/target.go`):

| Field | What it is |
|---|---|
| `Name` | the registry name, the `-target` value, and the `target` field of every trace header |
| `Summary` | one line describing the target; `mangosim targets` prints names only (also with `-json`), so nothing the CLI prints shows it today |
| `Guest`, `Modfile`, `WASM` | the guest directory, its `go.mod` and the default wasm file name |
| `Flags` | registers the scenario flags (`sim.Register`) with this target's defaults and returns the options |
| `Seed` | builds the per-seed runner, a `shard.Target`, from a `sim.SeedSpec` |

The runner (`shard.Target`, `shard/runner.go`) has four methods: `Name`, `Options` (the run id, `sim.RunID`),
`Run(seed)` (runs one bounded scenario and judges it) and `Artifacts` (the files kept for a failing seed: `trace.txt`
with the replay header, and `faults.json` when faults ran). `Outcome`, the verdict mapping below, is not a method of
the interface: it is memberlist's own helper, which its `Run` calls, and your runner can shape it as it likes.
Memberlist's are `Target`, `flags`, `New`, `(*target).Run`, `(*target).Outcome` and `(*target).Artifacts` in
`targets/memberlist/target.go`.

`Outcome` maps a report to a result, and the mapping fails closed:

| Report | Result |
|---|---|
| a violation | bad; the trace is kept |
| no violations, and zero operations (or only a vacuous-run violation) | error `vacuous: ...`, never ok |
| warnings only | inconclusive |
| none of these | ok |

A bad seed is then judged against the known-bug registry (`knownbug.Judge`), which marks a seed whose every
violation is a recorded one. If the registry fails to load, every seed errors; it never runs unjudged.

Write `targets/<t>/SPEC.md` (purpose, interface, the verdict table, what the target does not cover) before the code
grows; `targets/memberlist/SPEC.md` is the model.

## 4. The fault kinds it opts into

A target opts into fault kinds through the default of the `-mix` flag, set in its `defaults` table (memberlist:
`partition=3,oneway=2,kill=2,pause=2,clock=2`). A kind you leave out is never drawn. Leave out the kinds your system
has no concept of: a system with no leader has no `leader` (the plan kind `isolate-leader`), and one with no disk
has no `power` (the plan kind `power-loss`). The mix keys are in `host/faultkinds.go`. For every
kind in the mix, the checker must know what the fault licenses (a node that was cut off may be declared dead; an
acknowledged write on a node that lost power may be lost only if the disk model says so). See
[grounding.md](grounding.md) for what each fault does against what Linux does, and set `-fs` to the disk profile your
system targets when it keeps data on disk.

## 5. Register it

The table is data, not code that runs at start-up. Add the entry to each of these:

| Where | What to add |
|---|---|
| `targets/targets.go`, `All` | one line, `<t>.Target`, in name order (and the import) |
| `knownbug/knownbug.go`, `Targets` | a row with the name, a one-line doc and the path of the file that calls `knownbug.Judge` |
| `artifactreg/artifactreg.go`, `Targets` | a row with the name, the target's directory and its check package |
| `scripts/sweep_lib.sh` | the name in `SWEEP_TARGETS` and a `case` row with its package, wasm name and slots. The other sweep scripts read `SWEEP_TARGETS` and need no entry of their own |
| `scripts/targethash/<t>.txt` | the recorded hashes: `bash scripts/targethash.sh record <t>` |
| `cmd/mangosim/testdata/golden/help/{sweep,guide,shrink}` | the three help goldens: `Names()` is printed into the `-target` usage text, so a new target changes all three. Regenerate with `go test ./cmd/mangosim -run TestGoldenCLI -update` and commit the diff |
| `docs/codemap.md` | one row for each new package directory |

`TestTargetsRegistered` (`targets/`) fails on a missing, duplicate or unsorted entry or on an entry with no
`knownbug.Targets` row. It does not see the sweep scripts, the goldens or `codemap.md`: the goldens fail
`TestGoldenCLI` and `TestTargetFlagDefaultRaft` (`cmd/mangosim`), and the rest only in review, so check each row of the
table yourself.

## 6. First run

Build the guest, check that the registry lists the target, and run a fault-free sweep of 50 seeds. Fault-free runs
must be clean on every seed, and every seed must have operations above zero:

```
bash adapters/<t>/build.sh
mangosim targets
OUT=$(mktemp -d)
mangosim sweep -target <t> -shard sha256:$(printf %064d 0) -seeds 1:50 -faults 0 -out $OUT/out0 -wasm adapters/<t>/<t>.wasm -j 4
```

`mangosim sweep` requires `-shard`, `-seeds` and `-out`. `-shard` is the image digest the run is stamped with, and must
read `sha256:` and 64 hex digits; the `printf` above makes a placeholder for a local run. The summary line contains
`runs=50 bad=0 [] errors=0 inconclusive=0` for a clean run, and the exit code is 0.

Then a faulted sweep with the target's own defaults (no `-faults` flag):

```
mangosim sweep -target <t> -shard sha256:$(printf %064d 0) -seeds 1:50 -out $OUT/out -wasm adapters/<t>/<t>.wasm -j 4
```

`mangosim sweep -h` lists every flag; the ones this page uses are `-target`, `-shard`, `-seeds`, `-out`, `-wasm`, `-j`,
`-faults`, `-mix`, `-fs`, `-bug`, `-getput` and `-args`. Results go under `<out>/<t>/<digest>/<shard>/`, here outside
the tree so that the export check does not see them; a failing seed leaves its `trace.txt` and `faults.json` there.
`mangosim replay` does not run a target's trace yet: it reads the header's `target` field and refuses any known target
other than the default one, naming it (exit 2), so that a trace is never judged with another target's checker. Replay,
shrink and guide run only the default target's scenario, until your target has a replay path of its own.

## 7. The tests it must have

Put these in `targets/<t>/` and `targets/<t>/check/`; the memberlist names show the shape of each.

| Test | What it proves | Memberlist |
|---|---|---|
| a trace that must pass and a trace that must fail, for every rule of the checker | the rule fires, and only on a real violation | `check/check_test.go` |
| a recorded known-bug trace, judged through the target | the sweep's judge flags it as a violation | `record_test.go`, `knownbug_test.go` |
| a fault-free seed run through the registry entry | it comes out clean, and ops are above zero | `TestRunFaultFreeClean` |
| a planted bug through `-bug` | the canary is caught at a stated rate | `TestRunCanaryCaught` |
| a vacuous run and an unknown `-bug` | they error or fail, never pass | `TestRunVacuousErrored`, `TestRunUnknownBugViolating` |
| the default mix | no kind the target opted out of is ever planned | `TestRunDefaultMixNoIsolateLeader` |
| the verdict table | every row of step 3 has a case | `TestOutcomeVerdicts` |
| the registry | name, header and flags agree with the table | `TestTargetsRegistered`, `TestArtifactsTargetHeader` |

Run the whole of what you touched:

```
go test ./targets/... ./knownbug/ ./artifactreg/
go test ./cmd/mangosim -run 'TestGoldenCLI|TestTargetFlag'
```

The second command is the one that fails when the help goldens of step 5 are not regenerated.

## Before the first sweep

These rules hold for every new or changed guest and checker. In your pull request, tick each one with the command
you ran and the commit it ran on.

1. **Unknown is not failed.** A client operation whose reply is an error or a timeout after it was sent has an
   unknown outcome: it may have been applied, at any later time. The checker treats it as unknown, never as failed,
   and the client never retries it with the same operation id.
2. **No transport-level resends.** A mutating operation is never an HTTP GET, because Go's client re-sends a GET on a
   broken keep-alive connection. Use POST and disable the client's retries, or use a custom transport.
3. **Unique operation ids.** Every operation has a unique id. The checker rejects a trace where one id is applied
   twice and the client did not send it twice.
4. **Acknowledged must survive.** An operation the client got an ack for must be visible after crash and recovery,
   unless the fault model says the ack was legally lost. In that case the checker tags it (for example,
   node amnesia) rather than dropping the rule.
5. **Liveness rules need a reachable target.** An operation is flagged as stuck only when it went to a node that was
   up and connected to a quorum.
6. **Both-side tests.** The check package has a trace that must pass and a trace that must fail for each rule. A
   mutant that disables each rule fails a fast unit test, not only a slow scenario test.
7. **A canary, and clean fault-free runs.** A planted `-bug` defect is caught at a stated rate. A `-faults 0` sweep
   gives 50/50 clean (`-seeds 1:50`), and every seed has operations above zero.
8. **Real-Linux behaviour.** Use `-fs ext4` as the disk model for a target that keeps data on disk. List every
   syscall or filesystem behaviour the target relies on that has not been compared with Linux
   ([grounding.md](grounding.md)). Error text comes from the standard-library overlay set, not from the host.
9. **Verify in a clean copy.** Run the final lint and tests on an archive of the commit, not on a working tree that
   holds local files, and name the commit each claim ran on.
10. **Excuses and judgments are narrow and come with a negative test.** A rule that excuses a symptom, or judges it
    as milder, must fit the fault to the symptom on all three of place, time and site:
    - place: the goroutine that panicked, not any goroutine in the dump; the exact node and replica;
    - time: bounded on both sides, with the fault before the symptom and inside a stated window;
    - site: an exact frame or message, plus an exit code tied to the path that named the stop.

    Each excuse ships a test where a real failure of the same shape, with a fault elsewhere or at another time,
    is not excused. Build the fixtures from real traces, edited.
11. **Harness code inside the guest stays out of the schedule.** Masks, observers and probes compiled into the guest
    must not draw on the guest runtime's random stream or change its scheduling while they are idle or before they
    act. Many runtime operations draw: ranging over a map, making or clearing a map, a `select` with two or more
    cases (ready or not), a lock or wait that blocks, `math/rand`, `math/rand/v2`, `crypto/rand`, `hash/maphash`, `os.CreateTemp`
    and `os.MkdirTemp`; new goroutines and timers change the schedule. The list is not complete, so the guard is the
    test: with the harness gate off, or before the first hit, the trace is byte-identical, on the workloads that
    actually run the code. A test whose workload never reaches the site proves nothing.
12. **A target is judged by its own checker.** A target that has its own check package is registered with a `Seed`
    that calls it (the `targets/<t>` layout above), and has a test through that judge: one recorded known-bug trace
    that must come out a violation, and one fault-free seed that must come out clean. The generic sweep judge knows
    the raft and key-value kit events, not your trace; it can mark a real bug inconclusive with no violations and pass
    a crash. The only exception is a known failure listed by its exact signature (item 10).
13. **Checker state logic is tested over line orders and incarnations.** When the checker keeps state across trace
    lines (acks, leaves, restarts, incarnations), the first review ships two kinds of test: one generated over the
    line orders the trace can really produce (all permutations of the concurrent lines, or a bounded random set from
    a fixed seed), with a stated verdict for each order; and fixtures for the incarnations around a restart, before,
    at and after it, including a reused id. Each fixture also has one mutant (a rule disabled or a comparison
    flipped) that the generated test kills. Hand-written fixtures alone follow the author's own model of the order,
    and that model is what reviews keep finding wrong.
14. **Glue code and trust decisions get a mutant per line.** Plant one mutant on every changed line that only
    `main()`, a worker pool, a tally or summary printer, or a trust or excuse decision reaches, and run the
    package's whole test suite against each. A survivor gets a test, or moves into a function with a unit test, or
    is listed with the reason it cannot change any output. List each mutant and the suite's exit code in a table in
    the pull request, in the first review round. A mutant that only breaks the build does not count: plant a variant
    that compiles.
15. **Tests never hard-code the size of a registry or table.** A test over a registry, table or list compares with
    the registry itself and finds rows by id, so adding a row cannot break it. The rows a test cares about are still
    asserted by id.
16. **Every walk over a list gets a first-only and a last-only mutant.** For every loop or filter over a list of
    paths, packages, rows or seeds that a decision rests on, plant one mutant that keeps only the first element and
    one that keeps only the last, and add a fixture whose deciding element sits in the middle, after a non-deciding
    one in sort order. Both mutants go in the item 14 table.
17. **An excuse defers a judgment; it never drops it.** A fault, stepdown, latch or clock window overlaps a judged
    event when it starts before the event's current deadline and ends after the event itself (an open-ended window
    ends at the trace end). An overlapping window moves the deadline to the window's end plus the rule's bound, the
    same bound the rule applies without faults. Repeat while another window overlaps the new deadline, so chained
    windows are handled, then judge the event against the first healthy witness after the final deadline. Only when
    no healthy witness exists before the trace ends is it inconclusive, and the output counts inconclusive events
    apart from clean ones. A rule with no time bound (every acked write is readable at the end) has no deadline to
    push: there an overlapping window makes the event inconclusive only if it is still open at the judging witness.
    Ship a property test for every excuse kind over single windows that end before, at and after the deadline,
    open-ended windows, and two chained windows, with these mutants: each window made open-ended, an early return in
    place of moving the deadline, and a deadline pushed only once. A label that claims impossibility ("unreachable",
    "never") needs the same proof as the claim: name what the enumeration leaves out, or use a "not seen" label.
18. **"Traces unchanged" needs hashes.** A pull request, commit or comment that says a change leaves traces, seeds
    or pinned repros unchanged gives the sha256 of the trace before and after, for at least one default-workload
    run and one run of each workload mode it names. A change to the guest moves traces chaotically even when the
    new code never runs, so after any guest change every pinned seed is re-selected or re-checked.

## Where to read next

- [concepts.md](concepts.md): what is deterministic and what is not, and the platform limits a target runs into.
- [grounding.md](grounding.md): each fault model against what Linux does, with the evidence.
- [writing-tests.md](writing-tests.md): the `sim` Go API, scenario options, faults and checks.
- `targets/SPEC.md` and `targets/memberlist/SPEC.md`: the registry's rules and a complete target spec.
