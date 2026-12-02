# Agent guide

For AI coding tools working in this repository. People should read [CONTRIBUTING.md](CONTRIBUTING.md) and [docs/style.md](docs/style.md) first; they are the rules.

## Which rules win

1. [CONTRIBUTING.md](CONTRIBUTING.md) and [docs/style.md](docs/style.md) win.
2. This file adds rules for agents. It never relaxes the two above.
3. `AGENTS.local.md` is your own, untracked file for personal notes. Never commit it.

## Legal

Only a human signs off the DCO. Never add a `Signed-off-by:` line and never run `git commit -s`: the human who sends the change signs it off, after reading it. A `Co-Authored-By:` trailer naming the tool is allowed. The person who sends the change owns every line of it.

## Commands

Plain `go`, no justfile or Makefile. Run them from the repository root.

```sh
go build ./...
go vet ./...
go test -timeout 25m ./<pkg>/
go test -shuffle on -count=3 -run '^TestYourNewTest$' ./<pkg>/
./lint.sh
```

Run `./lint.sh` before you say a change is done, and the whole of every package you touched, not only a `-run` subset. Some directories under `adapters/` are separate Go modules: test them from their own directory. The `cmd/mangosim` suite is long: give a run of it `-timeout 25m`, since the default 10m times out.

## Determinism traps

These are the ones an agent hits first.

- No `time.Now`, `time.Sleep`, `math/rand` or `crypto/rand` in code that runs inside the simulation. Use the simulator's clock and seeded streams.
- Do not range over a map where the order reaches a draw, the trace or the output. Sort the keys.
- Do not add, move or reorder a draw from a seeded stream, and do not reorder a table that a draw indexes. That changes the trace of every recorded seed.
- Do not add package-level mutable state, and do not register things in `init()`. Add a row to the package's table.
- Do not add an interface call, closure call or allocation to the hot path without a benchmark.
- If your change moves a trace hash, that is a finding to report, not noise to update away. Run `./hashcheck.sh` and say what moved and why.

## Golden files

Never run a test with `-update` just to make it pass. Run it, read the diff, and ask whether the change should have moved that output. Commit the regenerated file only if the answer is yes, and say why in the pull request.

## Working rules

- Never chain edit, test and restore in one shell call. Make the edit, run the test, and look at the result in separate steps, so a failure cannot be hidden by a restore that follows it.
- Copy the pattern the package already uses. Do not invent a new option type, test helper or table.
- Keep the change small. Do not refactor code you were not asked to touch.
- If you are cycling (the same fix, the same failure, a third try), stop and ask the person you work for.

Parts of this guide are adapted from incus-compose's contributor docs.
