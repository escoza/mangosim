# (e) cachemutex: a check-then-act race that needs goroutine yields

`Cache.GetOrLoad` returns the cached value of a key and loads it from a
backing store on a miss. The invariant: however many goroutines ask at once,
the store is read once per key and every caller gets the same value.

The planted bug looks the key up under the lock, unlocks, loads, locks again
and stores. Two callers that both miss both load, get different values (the
store counts its reads), and the later store overwrites the earlier one. The
fix (`Cache.Fixed`) holds the lock across the load.

## Why it needs `-yield`

Go, and mangosim's default scheduler, runs a goroutine until it blocks. The
window between unlock and relock holds no blocking call, so a second goroutine
never runs inside it, on any seed. The seeded run-order set (`-std ...,sched`)
only reorders goroutines when they block, so it does not help either. The
`yield` overlay (`-std ...,yield`, flag `-yield N`) adds a seeded
`runtime.Gosched` at each `Lock`, `Unlock`, channel operation and `time.Now`;
that opens the window.

## Run it

Node 0 runs 4 goroutines calling `GetOrLoad` over three keys; node 1 runs the
same calls one after another and is the oracle. Each prints its final cache
state as `FINAL ...`, and the sweep flags a seed whose two nodes end in
different states (`diverged`). A caller that sees two values for one key also
prints `VIOLATION`.

`diverged` also covers a node that printed no `FINAL` (a crash under `-yield`),
which is not this bug. The bug's signature (`signature()` in `cache_test.go`,
the one definition) is: both nodes print `FINAL`, node 1 ends in
`loads=3 a=1 b=1 c=1` and prints no `VIOLATION`, node 0 ends with `loads>3` and
prints `VIOLATION` lines. All 109 diverged seeds at `-yield 10` were re-run
singly against this definition and each has the signature, so "finds" counts
real hits; the test applies it to `bugSeed` and 8 seeds spread over the sweep's
list.

```
cd mangosim
go build -o /tmp/mangosim ./cmd/mangosim
/tmp/mangosim build -o /tmp/plain.wasm -std fastpath,net,exec,syscall       ./examples/cachemutex/guest
/tmp/mangosim build -o /tmp/yield.wasm -std fastpath,net,exec,syscall,yield ./examples/cachemutex/guest

/tmp/mangosim -wasm /tmp/plain.wasm -mode raw -nodes 2 -stop 3s -args "-id {id}" -sweep 200 -j 2
/tmp/mangosim -wasm /tmp/yield.wasm -mode raw -nodes 2 -stop 3s -args "-id {id}" -sweep 200 -j 2 -yield 10
/tmp/mangosim -wasm /tmp/yield.wasm -mode raw -nodes 2 -stop 3s -args "-id {id}" -sweep 200 -j 2 -yield 10 -fixed
```

Seeds 1..200, measured on a shared box (loaded, `-j 2`, sweep wall clock about 1 s):

| Build | `-yield` | Buggy build finds | Fixed build finds |
|---|---|---|---|
| default scheduler | none | 0 of 200 | 0 of 200 |
| `sched` | none | 0 of 200 | 0 of 200 |
| `yield` | 1 | 20 of 200 | 0 of 200 |
| `yield` | 5 | 70 of 200 | 0 of 200 |
| `yield` | 10 | 109 of 200 | 0 of 200 |
| `yield` | 30 | 184 of 200 | 0 of 200 |

Seed 1 at `-yield 10` reproduces it by itself and does not diverge without
`-yield`:

```
/tmp/mangosim -wasm /tmp/yield.wasm -mode raw -nodes 2 -stop 3s -args "-id {id}" -seed 1 -yield 10 -trace t.txt
```

The trace shows `VIOLATION node 0: key a returned 3 and 1` and the finals
`loads=7 a=2 b=3 c=1` (node 0) against `loads=3 a=1 b=1 c=1` (node 1).
Replays of a seed give the same `trace_sha256`.

## Tests

```
go test ./examples/cachemutex                                  # builds the CLI and two guests, about 25 s
MANGOSIM_DEMO_BUG=1 go test ./examples/cachemutex -run DemoBug    # the bug as a failing test, lists the seeds
```

`-yield` is a flag of the default `mangosim -wasm` mode, so this example uses
that path rather than `mangosim test` (`sim.Scenario` has no yield option yet).
