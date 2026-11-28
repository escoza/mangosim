# boundary: a stable-fail that is not a broken test

`TestSleepOvershoots` passes natively, where `time.Sleep(d)` returns a little
after its deadline, and fails on every seed under
`go test -exec 'mangosim exec'`, where the virtual clock is exactly on the
deadline when the sleep returns, so `time.Now().After(start.Add(d))` is
false. It is the worked example for the `stable-fail` caveat in
[docs/troubleshooting.md](../../docs/troubleshooting.md): `stable-fail` does not always mean a
broken test. `TestSleepDeadlineMet` is the fixed form, the inclusive
comparison, and passes natively and under mangosim. Run the three lines below in
one shell, in this order: the native run first, then the `eval` line that
switches the shell to building for the simulator (`mangosim env`, see
[docs/exec.md](../../docs/exec.md)), then the mangosim run:

```
go test -run '^TestSleep' ./examples/boundary
eval "$(mangosim env)"
MANGOSIM_SEEDS=1:5 go test -count=1 -exec 'mangosim exec' -run '^TestSleep' ./examples/boundary
```

The first command passes (`ok  examples/boundary 0.204s` in the run
behind these docs); the last exits 1: the failure on every seed is the point.
It lives in its own package (not in [flaky](../flaky), the `mangosim exec`
fixture `cmd/mangosim` and `action` tests run against, whose every test must
keep its historic verdict) and has no planted bug; like
[clientview](../clientview) it is a docs companion.
