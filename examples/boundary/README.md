# boundary: a stable-fail that is not a broken test

A test that compares times at an exact boundary can pass natively and fail on
every seed under `go test -exec 'mangosim exec'` when the clock it reads reads
the same twice. `MANGOSIM_CLOCK_STEP` (exec's default, 1ns per clock read) is
the fix: one read is later than the one before, and at the default every test
of this package passes in both places. With the step off
(`MANGOSIM_CLOCK_STEP=0`, which is what every trace recorded before the
default was recorded at) the clock reads the same twice while the guest
computes, and every comparison that no disk call separates fails on every
seed: the sleep, two-readings and two-spans forms.
`TestMtimeAfterRewrite` needs the disk frozen with the step
(`MANGOSIM_WRITE_LAT=0 MANGOSIM_OP_LAT=0`, which the last run below sets): a
rewrite is a write, and exec's default write latency (8us) moves the clock
across it, so with only the step off the second mtime is later and that test
passes. That is the `stable-fail` caveat of
[docs/troubleshooting.md](../../docs/troubleshooting.md):
a `stable-fail` does not always mean a broken test. `TestSleepOvershoots` is
the sleep-deadline form (a strict "the sleep overshot") and
`TestSleepDeadlineMet` its fixed inclusive form; `TestReadsAdvance`,
`TestMtimeAfterRewrite` and `TestEqualSpans` are the two-readings,
rewritten-file-mtime and two-spans forms. Run the lines below in one shell, in
this order: the native run first, then the `eval` line that switches the shell
to building for the simulator (`mangosim env`, see
[docs/exec.md](../../docs/exec.md)), then the mangosim runs:

```
go test -run '^TestSleep' ./examples/boundary
eval "$(mangosim env)"
MANGOSIM_SEEDS=1:5 go test -count=1 -exec 'mangosim exec' -run '^TestSleep' ./examples/boundary
MANGOSIM_SEEDS=1:5 go test -count=1 -exec 'mangosim exec' ./examples/boundary
MANGOSIM_CLOCK_STEP=0 MANGOSIM_WRITE_LAT=0 MANGOSIM_OP_LAT=0 MANGOSIM_SEEDS=1:5 go test -count=1 -exec 'mangosim exec' ./examples/boundary
```

The first command passes (`ok 	go.escoza.com/mangosim/examples/boundary	0.204s`
in the run behind these docs) and the next two pass too, on every seed: at the
default one read is later than the last, as natively. The last exits 1 with
`4 stable-fail, 1 stable-pass` — the four strict comparisons fail on every
seed (the spans read `0s vs 0s`, the shape of nats-server's twice-slower span
guard; the two mtimes are equal, the frozen disk spending nothing on the
rewrite; the reads do not move the clock), the
inclusive `TestSleepDeadlineMet` still passes, and the summary prints a native
command per failing test. One seed of the whole package costs about 0.23s of
guest wall time under exec, 0.2s of it the mtime test's million clock reads
(mean wall_ns 203ms over seeds 1:5, against 23ms for the span fixture and
under 3ms for the rest). It lives in its own package (not in
[flaky](../flaky), the `mangosim exec` fixture `cmd/mangosim` and `action`
tests run against, whose every test must keep its historic verdict) and has no
planted bug; like [clientview](../clientview) it is a docs companion.
