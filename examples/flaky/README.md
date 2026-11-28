# (g) flaky: a timer race that fails 1 in 50

`Fetch` starts a backend goroutine that answers after `rand.IntN(50)` ms and
waits for it with a 48.5 ms deadline. The backend is slower than the deadline
when it draws 49 ms, so about 1 call in 50 returns `ErrTimeout`.
`FetchWithin(100*time.Millisecond)` is the fixed call.

## Natively

```
cd examples/flaky
MANGOSIM_FLAKY_DEMO=1 go test -c -o /tmp/flaky.test .
MANGOSIM_FLAKY_DEMO=1 /tmp/flaky.test -test.run '^TestFetch$' -test.count=5000
```

Measured on the build box: 98 failures in 5000 runs (1.96%, about 1 in 51), 2 min
2 s. Without `MANGOSIM_FLAKY_DEMO=1` the test is skipped natively so the module's
`go test ./...` stays green; under `wasip1` it always runs.

## Under mangosim

```
eval "$(mangosim env)"
MANGOSIM_SEEDS=1:200 go test -count=1 -exec 'mangosim exec' -run '^TestFetch$' ./examples/flaky
```

Seeds 91, 106 and 131 of 1:200 fail, every time (the backend draws 49 ms
there). Replay the first:

```
MANGOSIM_SEEDS=91:91 go test -count=1 -exec 'mangosim exec' -run '^TestFetch$' ./examples/flaky
mangosim replay mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt
```

The trace shows the failure at virtual time 0.0485 s. Three runs of seed 91
give the same `trace_sha256` in the trace header, `082ac3a8...5c57a`.
`91:91` runs a single seed, so that run's report says `stable-fail`, not
`flaky`: the roll-up `flaky` needs at least one seed that passes and one that
fails, and one seed can only ever be one of them (see
[Classes](../../docs/exec.md#classes)).

## The fix

`TestFetchFixed` calls `FetchWithin(100*time.Millisecond)` 20 times. It passes
on seeds 1:200 under `mangosim exec` and natively (`-count=200`, no failures).
`TestAnswer` is a stable control.
