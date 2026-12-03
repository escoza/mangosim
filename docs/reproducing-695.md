# Reproducing hashicorp/raft #695

hashicorp/raft issue 695 is a safety bug in which a leader that has just learned of a higher term, through a heartbeat handled on another goroutine, still has its leader loop running and goes on stamping new log entries with the **new** term. Two nodes then store different entries under the same (index, term), which Raft's Log Matching property forbids.

mangosim finds it on seed 415 of the raft harness's default fault mix, against hashicorp/raft commit `4c8f61a`. The harness is `raftguest` (an unmodified hashicorp/raft with a file-backed store on the simulated disk, a TCP transport on simnet, and an HTTP client), and the checks are in `checker/`.

All commands were run on Linux/amd64 with Go 1.27.3, from a checkout with stream layout 3 in which an fsync costs 1 ms of virtual time under ext4 and xfs (the 0.2.0 default; before that change an fsync took no virtual time and this page used seed 64). Sections 1 to 4 take well under a minute in total: each simulated run took 6.9 to 7.0 s. The shrink (under "Other seeds and versions") takes about 2 minutes. Outputs are trimmed (the `disk` and `coverage` lines and the `time` output are left out, and `...` stands for the summary line's list of violations). Run them from the module root (the directory that holds `go.mod`).

## 1. Build

```
GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false -modfile=targets/raft/modfiles/raft-4c8f61a.mod -o raft-4c8f61a.wasm ./raftguest
go build -o bin/mangosim ./cmd/mangosim
```

Each exits 0 with no output. The binary goes to `bin/mangosim` because `mangosim/` is a source directory in the module, so `-o mangosim` would name that directory instead of a file. The `-modfile` pins hashicorp/raft to `4c8f61a` (`v1.7.4-0.20260519195656-4c8f61ac9255`); the default `go.mod` pins v1.8.0, which is not covered by this page (not re-run, see "Other seeds and versions"). Use `go build`, not `go run`, so that the binary's git revision lands in the trace header.

The guest's sha256 (`sha256sum raft-4c8f61a.wasm`) was `d01727aa7d9ab20855a85d274560fbc26c1df4591e163d8db710096ca4054442`, and it is the `guest_sha256` in the trace header. A second identical build gave the same hash.

## 2. Run the seed

```
./bin/mangosim raftsim -wasm raft-4c8f61a.wasm -seed 415 -trace t.txt
```

Exit code 1 (violations found), after about 7 s:

```
seed=415 trace_sha256=52210d74b0e79a3e508b56b55424187c3738aa64d9df0db3ab97ec027debadea lines=8372 steps=6317 virt=20s wall=6.938s check=0s
  ops=525 ok_w=213 ok_r=202 info=29 fail=81 terms=5 max_index=422 dumps=3 lin=Ok VIOLATIONS=2: ...
  VIOLATION log matching: entry (index 274, term 6) stored as type/hash 0/ff97a20b by n2.1 and 0/9ea199dc by n1.1
  VIOLATION log matching: entry (index 275, term 6) stored as type/hash 0/025f3ed2 by n2.1 and 0/2948179a by n1.1
```

The trace hash is the body of the trace without the header line, and it should be exactly `52210d74...adea`. Check:

```
tail -n +2 t.txt | sha256sum
```

```
52210d74b0e79a3e508b56b55424187c3738aa64d9df0db3ab97ec027debadea  -
```

(exit 0). If the hash differs, your Go version or your checkout differs from the one used here; compare the header, which names the guest hash, the host revision and the Go version. A second run of the same command wrote a trace with the same body.

Layout check. A plain build (`GOOS=wasip1 GOARCH=wasm go build -modfile=targets/raft/modfiles/raft-4c8f61a.mod -o wasmplain.wasm ./raftguest`, a different binary whose hash depends on the checkout path) gives the same body hash `52210d74...adea` and exit code 1, so this seed does not depend on the guest's binary layout.

The linearizability check is `Ok`. There are two violations, both for term 6: node 2 (restarted once, so `n2.1`) stored entries 274 and 275 under term 6, and node 1 (`n1.1`) stored different entries at the same index and term.

The client sends `/put` as a POST. `-getput` restores the earlier GET client:

```
./bin/mangosim raftsim -wasm raft-4c8f61a.wasm -seed 415 -args -getput -trace tg.txt
```

At this commit seed 415 `-getput` does not reach #695: exit code 0, `lin=Ok`, no violation reported:

```
seed=415 trace_sha256=e9d4f3157dc2f7e8353ef0eedce3d5f5ceeb1642a0b26adb5ba9501e2be0b2a0 lines=8341 steps=6478 virt=20s wall=6.979s check=0s
  ops=557 ok_w=191 ok_r=213 info=29 fail=124 terms=4 max_index=410 dumps=3 lin=Ok
```

The rest of this page uses the default POST run. The other `-getput` seeds were not re-run for this page.

## 3. Replay it

```
./bin/mangosim replay -wasm raft-4c8f61a.wasm t.txt
```

Exit code 1, about 7 s:

```
seed=415 trace_sha256=52210d74b0e79a3e508b56b55424187c3738aa64d9df0db3ab97ec027debadea lines=8372 steps=6317 virt=20s wall=6.949s
  ops=525 ok_w=213 ok_r=202 info=29 fail=81 terms=5 max_index=422 dumps=3 lin=Ok VIOLATIONS=2: ...
  VIOLATION log matching: entry (index 274, term 6) stored as type/hash 0/ff97a20b by n2.1 and 0/9ea199dc by n1.1
  VIOLATION log matching: entry (index 275, term 6) stored as type/hash 0/025f3ed2 by n2.1 and 0/2948179a by n1.1
  replay: trace identical to t.txt, and the run violates, as recorded (exit 1: the failure is reproduced)
  relax-check: n/a
```

The trace was written and replayed by the same `bin/mangosim`, so there is no host-change warning. Replaying with a differently built `mangosim` prints a `warning: this mangosim differs from the one that wrote t.txt` line first and says whether the trace was still identical.

The seed and options come from the header, and the replay refuses (exit 2) if the guest differs; a different host or Go toolchain only warns, and the output says whether the trace was still identical (`-strict-host` refuses instead). Exit 1 is the success case here: the trace was reproduced byte for byte and the run still has the violation. A refusal (it names the differing field) or a replay that could not run exits 2; `mangosim replay -h` lists the other exit codes, and this page recorded only exit 1. (`mangosim raftsim -replay t.txt` also exits 1 when the run still has violations.) The `relax-check` line says whether the violation survives under the beyond-real disk models; in this run it printed `n/a`. A replay whose run injected disk faults also lists them after the verdict (up to 20, then `disk faults: N more`), each with the `-faultpick` that suppresses it, as `mangosim raftsim` does; this run injected none, so the transcript above shows none.

A trace recorded by mangosim 0.1.x is refused (exit 2) with a message that names the release that recorded it: since 0.2.0 the fault plan and the message delays draw from separate random streams, so a seed gives a different run than it did in 0.1.x.

## 4. Open it

```
./bin/mangosim view t.txt
```

```
wrote t.html (831606 bytes, 8372 trace lines)
```

Exit code 0. The viewer runs the same checkers on the trace and boxes the lines of each violation, so the violations should appear as log matching hits for indexes 274 and 275 of term 6, with node lanes, the paused interval of node 2, and the leader flags. Click a box to jump to its trace lines. I did not render the page in a browser; see `viewer/SPEC.md` for what it shows and for the screenshot checked in for an earlier, GET-based trace.

## What the trace shows

Line numbers are from the `t.txt` above (the header is line 1). Times are virtual seconds. A node's name carries its incarnation: `n2.1` is node 2 after its first restart.

1. **Plan** (lines 2-7): the six faults drawn for this seed:

```text
0.000000000 sim   plan pause n2 at 11.231378003s for 2.03774417s
0.000000000 sim   plan kill n2 at 5.896748008s restart 6.642016738s
0.000000000 sim   plan isolate-leader oneway=false 4.860324444s..8.020885045s
0.000000000 sim   plan isolate-leader oneway=false 6.592184439s..7.860920717s
0.000000000 sim   plan power-loss n1 at 11.909479778s restart 12.069578018s
0.000000000 sim   plan power-loss n0 at 3.731733102s restart 4.812565927s
```

2. **Leaders** (grep `LEADER`): node 0 is leader of term 2 from 0.45 s; node 1 wins term 3 at 4.37 s; node 2 wins term 4 at 5.64 s, is killed at 5.90 s, and after its restart wins term 5 at 8.07 s; node 1, restarted after its power loss, wins term 6 at 12.92 s.

```text
0.451226573 n0.0  | LEADER 2
4.368070747 n1.0  | LEADER 3
5.635641689 n2.0  | LEADER 4
8.069766672 n2.1  | LEADER 5
12.923581795 n1.1  | LEADER 6
```

3. **The pause**: node 2, the term-5 leader, stores entry 272 (line 5097) and is then not scheduled from 11.23 s to 13.27 s (line 5099: `11.231378003 n2.1  PAUSE until 13.269122173s`). Inside that window node 1 loses power (line 5132), restarts, becomes leader of term 6 at 12.92 s and stores its own entry 273 for term 6 (line 5210: `12.924581795 n1.1  | APPEND 273 6 1 811c9dc5`); node 0 copies it (line 5221).

4. **Resume**: at 13.269122173 node 2 wakes with a backlog of accepted connections and handles them in one scheduling round (lines 5338-5343, trimmed):

```text
13.269122173 n2.1  | raft: [WARN]  raft: rejecting pre-vote request since we have a leader: from=n0:7000 leader=n2:7000 leader-id=n2
13.270122173 n2.1  | APPEND 273 5 0 a7a863cc
13.272122173 n2.1  | APPEND 274 6 0 ff97a20b
13.272122173 n2.1  | APPEND 275 6 0 025f3ed2
13.272122173 n2.1  | raft: [INFO]  raft: entering follower state: follower="Node at n2:7000 [Follower]" leader-address=n1:7000 leader-id=n1
```

The `APPEND <index> <term> <type> <hash>` lines are what each node stored. Node 2 still thinks it is leader when it rejects the pre-vote, and it stores entry 273 with its own term 5. Its term then becomes 6, the term it learned from node 1, while its leader loop is still running, and that loop stores entries 274 and 275 **with term 6** before node 2 steps down.

5. **The other copies**: node 1, the real term-6 leader, appends its own 274 and 275 25 to 34 ms later, with different content (node 0 stores the same ones as node 1):

```text
13.296745107 n1.1  | APPEND 274 6 0 9ea199dc
13.306488495 n1.1  | APPEND 275 6 0 2948179a
```

Each of (274, 6) and (275, 6) has now been stored as two different entries, one by node 2 and one by node 1. Those are the Log Matching violations the checker reports.

6. **Cleanup**: in this run node 2 does clear the suffix. At 13.272 s, as a follower, it logs `clearing log suffix: from=273 to=275` (line 5347) and then takes node 1's entries 273 to 275 (lines 5350, 5396 and 5417). It applies node 1's 274 and 275 (lines 5427 and 5442), as node 1 and node 0 do, so the state machines do not diverge in this run: the violation is Log Matching only.

Why this window is reachable on single-threaded wasip1: the heartbeat handler that bumps the term runs on the transport goroutine while the leader loop is parked, nothing wakes the leader loop, and the next thing it receives can be a client request. The simulator reaches it through message timing and a process pause, with no change to the Go runtime.

## Other seeds and versions

Re-run for this page, same build (the seed 109 and shrink numbers below are from this run):

- How often: of seeds 1 to 1200 of the default sweep, 415, 421, 422, 1086 and 1183 show the Log Matching violation (exit 1), and none of seeds 1 to 200 does. Before an fsync cost virtual time, 4 of seeds 1 to 400 did (64, 193, 296 and 342). The bug is rarer under the cost, not gone.
- Seed 109, the seed CI pinned for its determinism gate before WP4, is clean: `./bin/mangosim raftsim -wasm raft-4c8f61a.wasm -seed 109 -trace t109.txt` exits 0, `lines=9845 steps=7550`, body hash `6abf5b2a953a00a4dfadc2d4edf2e5b53475b3b29b7063ce12c66b9895fb0fca`, `lin=Ok`, and `./bin/mangosim replay -wasm raft-4c8f61a.wasm t109.txt` exits 0.
- `./bin/mangosim shrink -wasm raft-4c8f61a.wasm -seed 415 -o shrunk.json` (exit 0, about 2 minutes, 41 runs) keeps all 6 faults: dropping any one of them loses the violation. It halves the window of node 1's power loss three times (node 1 restarts after 20 ms instead of 160 ms) and stops the client at 13.6 s, keeping the violation `log matching: entry (index 274, term 6) stored as type/hash 0/ff97a20b by n2.1 and 0/025f3ed2 by n1.1` (and one for 275). It drops no fault and merges none, so its output has no "not a subset" line. `./bin/mangosim raftsim -wasm raft-4c8f61a.wasm -plan shrunk.json` exits 1 with those two violations.
- The checked-in `plans/695-seed1.json` was shrunk from seed 1 by mangosim 0.1.x. A plan's faults are written out, not drawn, but its seed still draws the message delays, so the plan carries seed 4, the lowest of 1-200 on which its two faults show the class under the fsync cost: `./bin/mangosim raftsim -wasm raft-4c8f61a.wasm -plan plans/695-seed1.json` prints `warning: fault plan version 1 (mangosim 0.1.x): its faults apply as written with this release's message delays, so the run is not the 0.1.x one; to replay this run, replay a record of it (faults.json, the trace header), not this file` and exits 1 with `log matching: entry (index 71, term 4) stored as type/hash 0/a9971dd1 by n1.0 and 0/0b8e056b by n2.0`.

Not re-run for this page (each a one-command replay): the other violating seeds of the default sweep, the other `-getput` seeds, hashicorp/raft v1.8.0 (`raft.wasm`, built without `-modfile`) and main at `a5b4692` (`targets/raft/modfiles/raft-main.mod`), and the `-args -precheck` variant (the HTTP handler checks `r.State()` before `Apply`). Treat those rows as unchecked at this commit.

## Limits

- Seed 415 shows the Log Matching violation the issue describes, but not the state-machine divergence: the stale leader cleared its suffix before it applied the entries. Seed 64, before the fsync cost, showed both, because there the stale leader never cleared it.
- The reproduction depends on the build. A different Go version, a different guest, or any change to the harness or the host gives a different seed-to-trace mapping, and the bug may then appear on other seeds, or none in a small sweep. This page has needed a refresh after host changes before (the 1 ms fsync cost moved it from seed 64 to seed 415); the hashes above are valid only for the build described at the top.
