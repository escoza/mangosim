# Reproducing hashicorp/raft #695

hashicorp/raft issue 695 is a safety bug in which a leader that has just learned of a higher term, through a heartbeat handled on another goroutine, still has its leader loop running and goes on stamping new log entries with the **new** term. Two nodes then store different entries under the same (index, term), which Raft's Log Matching property forbids.

mangosim finds it on seed 1 of the raft harness's default fault mix, against hashicorp/raft commit `4c8f61a`. The harness is `raftguest` (an unmodified hashicorp/raft with a file-backed store on the simulated disk, a TCP transport on simnet, and an HTTP client), and the checks are in `checker/`.

All commands were run from a clean checkout at commit `4f913b710b22c7aaa559238c5f6c1f7110182795` on Linux/amd64 with Go 1.27.3. Sections 1 to 4 take well under a minute in total: each simulated run took 7 to 9 s (7.1 to 7.3 s on an idle machine). The shrink (under "Other seeds and versions") takes longer. Outputs are trimmed (the `disk` and `coverage` lines and the `time` output are left out). Run them from the module root (the directory that holds `go.mod`).

## 1. Build

```
GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false -modfile=targets/raft/modfiles/raft-4c8f61a.mod -o raft-4c8f61a.wasm ./raftguest
go build -o bin/mangosim ./cmd/mangosim
```

Each exits 0 with no output. The binary goes to `bin/mangosim` because `mangosim/` is a source directory in the module, so `-o mangosim` would name that directory instead of a file. The `-modfile` pins hashicorp/raft to `4c8f61a` (`v1.7.4-0.20260519195656-4c8f61ac9255`); the default `go.mod` pins v1.8.0, which is not covered by this page (not re-run, see "Other seeds and versions"). Use `go build`, not `go run`, so that the binary's git revision lands in the trace header.

The guest's sha256 (`sha256sum raft-4c8f61a.wasm`) was `c6ee2c6c244c210660dff4fa45e5269e4798b0f23d19dca074a6d2dfb7b76917`, and it is the `guest_sha256` in the trace header. A second identical build gave the same hash.

## 2. Run the seed

```
./bin/mangosim raftsim -wasm raft-4c8f61a.wasm -seed 1 -trace t.txt
```

Exit code 1 (violations found), after about 7 s:

```
seed=1 trace_sha256=5093a7a68f6b3c1aa8521904a618e569c3fd6523578f6043b7a82a8828eb77df lines=7829 steps=5327 virt=20s wall=7.298s check=0s
  ops=429 ok_w=209 ok_r=202 info=4 fail=14 terms=3 max_index=417 dumps=3 lin=Ok VIOLATIONS=1: log matching: entry (index 69, term 4) stored as type/hash 0/1b9e8d0c by n2.0 and 0/a1780ecf by n0.0
  VIOLATION log matching: entry (index 69, term 4) stored as type/hash 0/1b9e8d0c by n2.0 and 0/a1780ecf by n0.0
```

The trace hash is the body of the trace without the header line, and it should be exactly `5093a7a6...b77df`. Check:

```
tail -n +2 t.txt | sha256sum
```

```
5093a7a68f6b3c1aa8521904a618e569c3fd6523578f6043b7a82a8828eb77df  -
```

(exit 0). If the hash differs, your Go version or your checkout differs from the one used here; compare the header, which names the guest hash, the host revision and the Go version.

Layout check. This seed used to depend on the guest's binary layout. At this commit it does not: a plain build (`GOOS=wasip1 GOARCH=wasm go build -modfile=targets/raft/modfiles/raft-4c8f61a.mod -o wasmplain.wasm ./raftguest`, a different binary whose hash depends on the checkout path) and a second `-trimpath` build both give the same body hash `5093a7a6...b77df`, exit 1, with the same violation.

The linearizability check is `Ok`; only the Log Matching check fires. There is one violation, for term 4: node 2 stored an entry at index 69 that node 0 has a different entry for.

The client sends `/put` as a POST. `-getput` restores the earlier GET client:

```
./bin/mangosim raftsim -wasm raft-4c8f61a.wasm -seed 1 -args -getput -trace tg.txt
```

At this commit seed 1 `-getput` does not reach #695: exit code 0, `lin=Ok`, no violation reported:

```
seed=1 trace_sha256=6f7e66482799cddb7898fd8fb04d81211c9e06754aacc21fcb6935aa7043db79 lines=8050 steps=5432 virt=20s wall=7.077s check=1ms
  ops=430 ok_w=210 ok_r=202 info=5 fail=13 terms=3 max_index=419 dumps=3 lin=Ok
```

The rest of this page uses the default POST run. The `-getput` seeds recorded earlier (142, 144) were not re-run for this page.

## 3. Replay it

```
./bin/mangosim replay -wasm raft-4c8f61a.wasm t.txt
```

Exit code 1, about 7 s:

```
seed=1 trace_sha256=5093a7a68f6b3c1aa8521904a618e569c3fd6523578f6043b7a82a8828eb77df lines=7829 steps=5327 virt=20s wall=7.309s
  ops=429 ok_w=209 ok_r=202 info=4 fail=14 terms=3 max_index=417 dumps=3 lin=Ok VIOLATIONS=1: log matching: entry (index 69, term 4) stored as type/hash 0/1b9e8d0c by n2.0 and 0/a1780ecf by n0.0
  VIOLATION log matching: entry (index 69, term 4) stored as type/hash 0/1b9e8d0c by n2.0 and 0/a1780ecf by n0.0
  replay: trace identical to t.txt, and the run violates, as recorded (exit 1: the failure is reproduced)
  relax-check: n/a
```

The trace was written and replayed by the same `bin/mangosim`, so there is no host-change warning. Replaying with a differently built `mangosim` prints a `warning: this mangosim differs from the one that wrote t.txt` line first and says whether the trace was still identical.

The seed and options come from the header, and the replay refuses (exit 2) if the guest differs; a different host or Go toolchain only warns, and the output says whether the trace was still identical (`-strict-host` refuses instead). Exit 1 is the success case here: the trace was reproduced byte for byte and the run still has the violation. A refusal (it names the differing field) or a replay that could not run exits 2; `mangosim replay -h` lists the other exit codes, and this page recorded only exit 1. (`raftsim -replay t.txt` also exits 1 when the run still has violations.) The `relax-check` line says whether the violation survives under the beyond-real disk models; in this run it printed `n/a`. A replay whose run injected disk faults also lists them after the verdict (up to 20, then `disk faults: N more`), each with the `-faultpick` that suppresses it, as `raftsim` does; this run injected none, so the transcript above shows none.

## 4. Open it

```
./bin/mangosim view t.txt
```

```
wrote t.html (779252 bytes, 7829 trace lines)
```

Exit code 0. The viewer runs the same checkers on the trace and boxes the lines of each violation, so the violation should appear as one log matching hit for index 69 of term 4, with node lanes, the paused interval of node 2, and the leader flags. Click a box to jump to its trace lines. I did not render the page in a browser; see `viewer/SPEC.md` for what it shows and for the screenshot checked in for the earlier, GET-based trace.

## What the trace shows

Line numbers are from the `t.txt` above (the header is line 1). Times are virtual seconds.

1. **Plan** (lines 2-7): the faults drawn for this seed include a pause of node 2 and leader isolations:

```text
0.000000000 sim   plan pause n2 at 6.359703324s for 1.574901511s
0.000000000 sim   plan isolate-leader oneway=false 2.237850983s..5.321603171s
```

2. **Leaders** (grep `LEADER`): node 0 is leader of term 2 from 0.46 s; node 2 wins term 3 at 3.20 s; node 0 wins term 4 at 7.26 s.

```text
0.461955178 n0.0  | LEADER 2
3.199988631 n2.0  | LEADER 3
7.255602215 n0.0  | LEADER 4
```

3. **The pause**: node 2, still the term-3 leader as far as it knows, is not scheduled from 6.36 s to 7.93 s (line 1771: `6.359703324 n2.0  PAUSE until 7.934604835s`). Node 0 becomes leader of term 4 at 7.26 s, inside that window.

4. **Resume**: at 7.934604835 node 2 wakes with a backlog of accepted connections and everything in one scheduling round (lines 1930-1934):

```text
7.934604835 n2.0  | APPEND 67 3 0 178a7e8a
7.934604835 n2.0  | APPEND 68 3 0 a37811f5
7.934604835 n2.0  | raft: [WARN]  raft: rejecting pre-vote request since we have a leader: from=n1:7000 leader=n2:7000 leader-id=n2
7.934604835 n2.0  | APPEND 69 4 0 1b9e8d0c
7.934604835 n2.0  | raft: [INFO]  raft: entering follower state: follower="Node at n2:7000 [Follower]" leader-address=n0:7000 leader-id=n0
```

The `APPEND <index> <term> <type> <hash>` lines are what each node stored. Node 2 stores entries 67 and 68 with term 3 and still thinks it is leader when it rejects the pre-vote. It then stores entry 69 **with term 4**, the term it learned from node 0, before it steps down.

5. **The other copy**: 49 ms later node 0, the real term-4 leader, appends its own entry 69 for term 4, with different content (node 1 stores the same one at 7.986912264):

```text
7.983660579 n0.0  | APPEND 69 4 0 a1780ecf
```

One (index, term) = (69, 4) now has two entries, hash `1b9e8d0c` on node 2 and `a1780ecf` on node 0. That is the violation the checker reports.

6. **Cleanup**: node 2 immediately clears its log suffix (line 1937: `clearing log suffix: from=67 to=69`) and later stores node 0's entry 69 (`7.993172561 n2.0  | APPEND 69 4 0 a1780ecf`), so this seed is a Log Matching violation, not a divergence of the final state machines. The checker looks at every stored entry, not just the final logs, which is why it sees it. Whether the same window can produce a state-machine divergence on other seeds is not shown by the sweeps so far.

Why this window is reachable on single-threaded wasip1: the heartbeat handler that bumps the term runs on the transport goroutine while the leader loop is parked, nothing wakes the leader loop, and the next thing it receives can be a client request. The simulator reaches it through message timing and a process pause, with no change to the Go runtime.

## Other seeds and versions

Re-run for this page, same build and commit (the seed 109 and shrink numbers below are from this run):

- Seed 109, the seed CI pinned for its determinism gate until WP4 moved the pin to seed 1 under the ext4+linux default (seed 109's trace is the same under both models): `./bin/mangosim raftsim -wasm raft-4c8f61a.wasm -seed 109 -trace t109.txt` exits 1, `lines=7771 steps=5192`, body hash `110018e56cc4ac912ac00116e95883d57797c6db04446915a743b9e58981b62f` (the pre-WP4 `WANT_PIN`), two violations: `log matching: entry (index 47, term 3) stored as type/hash 0/189e8853 by n2.0 and 0/ff99e0a2 by n0.0` and `log matching: entry (index 48, term 3) stored as type/hash 0/148a79d1 by n2.0 and 0/0e63cee4 by n0.0`. `./bin/mangosim replay` of it exits 1 with an identical trace.
- `./bin/mangosim shrink -wasm raft-4c8f61a.wasm -seed 1 -o shrunk.json` (exit 0, about 70 s, 26 runs) shrinks the 6 faults to 2 (an isolate-leader window and the pause of node 2), keeping the violation `log matching: entry (index 61, term 4) stored as type/hash 4/811c9dc5 by n0.0 and 0/b18f3ab5 by n2.0`, and `shrunk.json` is byte for byte the checked-in `plans/695-seed1.json`. Its args name the disk model the run used (`-fsyncerr linux -fs ext4`, the default since WP4); the plan file was shrunk under the earlier posix default and is otherwise unchanged, and it shows the violation under both models. The shrunk plan is not a subset of the original run, as its output says.

Not re-run for this page (each a one-command replay): seeds 142, 263 and 285 of the default sweep (seeds 1 to 301), the `-getput` seeds 142 and 144, hashicorp/raft v1.8.0 (`raft.wasm`, built without `-modfile`) and main at `a5b4692` (`targets/raft/modfiles/raft-main.mod`), and the `-args -precheck` variant (the HTTP handler checks `r.State()` before `Apply`). Treat those rows as unchecked at this commit.

## Limits

- This reproduces a Log Matching violation. The full state-machine divergence that the issue describes was not seen in any sweep so far.
- The reproduction depends on the build. A different Go version, a different guest, or any change to the harness or the host gives a different seed-to-trace mapping, and the bug may then appear on other seeds, or none in a small sweep. This page has needed a refresh after host changes before; the hashes above are valid only for the commit named at the top.
