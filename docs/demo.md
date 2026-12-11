# Demo: three bugs that hide, found and replayed

This is a short terminal demo in three acts. The first compile of each package is the slow part; the later steps take seconds each. Act 1 finds a bug in a small HTTP service from a seed and replays it. Act 2 takes an ordinary Go test that fails now and then, shows which seeds fail, and replays one byte for byte. Act 3 copies that failing run to a second machine and replays it there.

You need `mangosim` installed and on your `PATH`, as in the [quickstart](quickstart.md#1-install). Every command runs at the repository root of the checkout. The output below is copied from one run on Linux (amd64) with Go 1.27.3, trimmed with `...`, with the checkout's path shown as `/home/you/mangosim`. Your timings and paths will differ; the seeds and the trace hashes should not, as long as your host and guests are built by Go 1.27.x too (see [what a seed covers](concepts.md#what-a-seed-covers)); built by another Go, the same seeds give other failing seeds.

A command that finds a bug exits 1. The commands below that find one end in `|| test $? -eq 1`, so a pasted script carries on past the expected failure; any exit code other than 0 or 1 still fails the line.

## Act 1: a retry that charges twice

A retried request that is charged twice shows up only when a network cut and a timeout line up, which a normal test run almost never hits.

`examples/httpretry` is a payment service whose clients retry a charge on timeout. Each run cuts the network once and kills and restarts a client once, at times the seed picks. A switch turns on a planted bug; run 50 seeds with it on:

```sh doccheck
MANGOSIM_DEMO_BUG=1 mangosim test ./examples/httpretry -seeds 1:50 -j 2 || test $? -eq 1
```

```
...
  httpretry-buggy          50 seeds 1:50  22 violating  0 inconclusive  0 errored  2.5s
    ...
    seed 4: at-most-once: effect "c2-pay-1" applied 2 times (n0.0@461.117268ms, n0.0@463.161012ms)
      replay: cd /home/you/mangosim && MANGOSIM_REPLAY=/home/you/mangosim/mangosim-out/httpretry-buggy/fail/4/trace.txt go test ./examples/httpretry -run '^TestIdempotencyDemoBug$' -count=1
      view:   mangosim view mangosim-out/httpretry-buggy/fail/4/trace.txt
    ...
  httpretry-fixed          50 seeds 1:50  0 violating  0 inconclusive  0 errored  2.0s
```

22 of the 50 seeds charged a payment more than once; the fixed version of the service, run on the same seeds, reported no violation. That is no proof it is correct: the planted bug found on the same seeds is what shows the check can fire here, and for your own service only a planted-bug canary on the same options shows that. Seed 4 charged the payment `c2-pay-1` twice. The trace is plain text, one line per event; the server's two charges are in it:

```sh doccheck
grep -c "EV effect id=c2-pay-1" mangosim-out/httpretry-buggy/fail/4/trace.txt
```

```
2
```

Replay seed 4 from its trace:

```sh doccheck
mangosim replay mangosim-out/httpretry-buggy/fail/4/trace.txt || test $? -eq 1
```

```
mangosim: in /home/you/mangosim: MANGOSIM_REPLAY=/home/you/mangosim/mangosim-out/httpretry-buggy/fail/4/trace.txt go test ./examples/httpretry -run '^TestIdempotencyDemoBug$' -count=1
--- FAIL: TestIdempotencyDemoBug (0.67s)
    httpretry_test.go:141: mangosim: replay of seed 4 reproduces /home/you/mangosim/mangosim-out/httpretry-buggy/fail/4/trace.txt exactly (trace sha256 b6c9f7b42ca2238c307419934c36ff2582bbcadb96f472b66b1be49629c740e4, 212 lines)
    ...
FAIL
FAIL	go.escoza.com/mangosim/examples/httpretry	0.671s
FAIL
mangosim replay: identical-violating (exit 1)
```

The replay ran seed 4 again and got the same trace, byte for byte, and the same two charges. Why it happens (a partition, then two copies of one request arriving 2 ms apart) is walked through in the [quickstart](quickstart.md#3-find-the-bug).

## Act 2: a flaky test, pinned to a seed

A test that fails once in fifty runs gets re-run until it passes, and the bug it points at ships.

`examples/flaky` has an ordinary Go test, `TestFetch`, that races a timer against a backend. Run natively, 20 times in a row, three times over:

```sh doccheck
go test -c -o mangosim-out/flaky.test ./examples/flaky
for i in 1 2 3; do MANGOSIM_FLAKY_DEMO=1 mangosim-out/flaky.test -test.run '^TestFetch$' -test.count=20 2>&1 | tail -1 || true; done
```

```
PASS
PASS
PASS
```

The output varies from run to run, and `FAIL` lines are expected: this time all three batches passed, but a second run of the loop may print `FAIL` for one or two. Natively, whether it fails is luck (about 1 run in 50 fails), which is why the loop ignores the result. Now run the same test, unchanged, under mangosim, once for each of 200 seeds:

```sh doccheck
eval "$(mangosim env)"
MANGOSIM_SEEDS=1:200 go test -count=1 -exec 'mangosim exec' -run '^TestFetch$' ./examples/flaky || test $? -eq 1
```

```
...
mangosim exec: go.escoza.com/mangosim/examples/flaky: 1 tests x seeds 1:200 (faults none): 1 flaky
mangosim exec:   flaky         TestFetch failing seeds [91 106 131]: 3 of 200 seeds fail
mangosim exec:     replay: mangosim replay /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt
mangosim exec:     view:   mangosim view /home/you/mangosim/mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt
...
```

The same three seeds fail on every run: the failure is now a number you can hand to someone. `eval "$(mangosim env)"` set this shell up to build test binaries for the simulator; open a new shell to go back to native builds. Replay seed 91:

```sh doccheck
mangosim replay mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt || test $? -eq 1
```

```
mangosim replay: exec:TestFetch seed 91: identical trace 337e211766bd2d20fcf17e43a2fefa08b2ccf690791b555063c9eb3fea34e8af; class fail
```

"identical trace" means the re-run produced the recorded trace byte for byte; the hash is the trace's sha256. It fails again, which is the point.

## Act 3: the same failure on another machine

A bug report that says "fails on my machine" is only useful if the other person can watch it fail too.

The failing run is two files: the trace and the test binary `mangosim exec` kept beside it. Pack them:

```sh doccheck
tar czf mangosim-out/flaky-91.tgz -C mangosim-out/exec/go.escoza.com/mangosim/examples/flaky TestFetch/91/trace.txt $(cd mangosim-out/exec/go.escoza.com/mangosim/examples/flaky && ls test-*.wasm)
```

On the second machine, use a git checkout of the same commit, the same Go version, and a `mangosim` installed with `go install` from that checkout. Both machines must build `mangosim` from the same git commit with a clean tree: the trace header records the test binary's hash, the `mangosim` build (the git commit it was built from, plus `+dirty` if the tree had uncommitted or untracked files) and the Go version, and a copy built differently can give a different trace (see [what a seed covers](concepts.md#what-a-seed-covers)). A copy of the source without `.git`, or with a local change, gives a different build stamp. Copy `flaky-91.tgz` over, then at the repository root of that checkout unpack it and replay, passing the copied test binary with `-wasm`:

```sh doccheck
mkdir -p mangosim-out/from-a && tar xzf mangosim-out/flaky-91.tgz -C mangosim-out/from-a
mangosim replay -wasm mangosim-out/from-a/test-*.wasm mangosim-out/from-a/TestFetch/91/trace.txt || test $? -eq 1
```

```
mangosim replay: exec:TestFetch seed 91: identical trace 337e211766bd2d20fcf17e43a2fefa08b2ccf690791b555063c9eb3fea34e8af; class fail
```

The same hash as in act 2: the second machine ran the recorded seed and got the same trace, byte for byte. (When these docs are checked, this act runs on the same machine as act 2, from the copied files.)

## Next

- [quickstart.md](quickstart.md): the act 1 service, step by step, and the trace viewer.
- [exec.md](exec.md): `mangosim exec` in full, the act 2 tool.
- [concepts.md](concepts.md#replay): what a replay checks, and what makes it refuse.
