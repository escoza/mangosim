## Crash tests (mangosim)

Fill the marked blanks in each `crash_test.go` to wire the store's open and
durable-write calls, then run the tests natively and under the simulator:

```sh
go test -race -count=1 -run '^TestCrash' ./...
eval "$(mangosim env)"
MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec "mangosim exec" -run '^TestCrash' ./...
```

Never weaken a check to make it pass. When a seed fails, inspect it with the
replay and shrink steps in the crash-recovery guide (`docs/guide/10-crash-recovery.md`).
