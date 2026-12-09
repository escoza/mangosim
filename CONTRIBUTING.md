# Contributing to mangosim

Thank you for helping. This page says what to send, how to build and test a change, the rules a reviewer holds every change to, and what a pull request needs. Every path on it is relative to the repository root, the directory that holds `go.mod`.

## Philosophy

**Keep it simple.** Solve the problem in front of you, at the size it has, not the general case you expect next quarter. **Keep it boring.** The next reader should be able to guess how the code works before reading it: a plain loop, the standard library, the obvious name, the pattern the package already uses. When simple and boring collide with correctness, correctness wins, and the pull request says so. [docs/style.md](docs/style.md) is the full style guide.

## What to send

- **Bug reports.** mangosim crashed, refused a run, gave a wrong verdict, or a replay did not match. Use the bug report template: it asks for the release tag or commit, the Go version, the exact command, the seed and the output. A seed and the trace of the failing run are the most useful thing you can send, because the same seed replays the same run.
- **Fixes**, with a test that fails before the fix and passes after it.
- **New targets**: a new system to run under mangosim, or a new fault or checker. Open an issue first (see below).
- **Docs**: a page that is wrong, unclear or missing a step.

A bug that mangosim found in your own code or in another project belongs to that project, not here. A security problem in mangosim itself goes through [SECURITY.md](SECURITY.md), not a public issue.

## Before you start

Open an issue before you write anything large: a new target, a new fault kind, a new command or flag, or a change to what goes into a trace. Say what you want to test and where mangosim stops you today; the feature request template asks for that. A short discussion first saves you a rewrite. Small fixes and doc changes need no issue.

To find where a change goes, start with [docs/codemap.md](docs/codemap.md): it maps every package directory to its purpose and its spec, and marks every directory that is a module of its own. Read the package's `SPEC.md` or `README.md`, if it has one, before you change the package, and copy the pattern the package already uses (its option type, its table of kinds, its test helpers) rather than adding a new one.

## Build and test

There is no Makefile or justfile: building and testing is plain `go` plus `./lint.sh`.

You need Linux (amd64 or arm64) and Go 1.26 or newer (macOS is tested only on release tags, on CircleCI; see [platforms and Go versions](docs/compatibility.md#platforms-and-go-versions)). The module's `toolchain` line asks for Go 1.27.3, which `go` fetches by itself (`GOTOOLCHAIN=auto`) without changing your installed Go.

Build and install the command:

```sh
go install ./cmd/mangosim
```

Run the lint before every push. It runs gofmt, `go vet ./...`, the code checks in `internal/codecheck` (field comments among them, see below), a 1 MiB limit on tracked files, a check that no internal project code appears in the help text or the docs, an export closure check (every tracked path matches exactly one export allow or deny rule), and two text-scan guards: one that every guest `go build` line carries `-trimpath -buildvcs=false`, and one that no text file names the path of the deleted standalone raftsim wrapper (the `raftsim` directory that was under `cmd/`; `mangosim raftsim` is the live subcommand) or a raft modfile outside `targets/raft/modfiles/`, so a forgotten wrapper caller is a lint error before merge instead of a build break hours later. Each guard excuses exact entries in its own allowlist. Its last line is `lint: OK`, or `lint: FAILED (...)` naming the sections that failed:

```sh
./lint.sh
```

Then run the whole of every package you touched, not a `-run` subset, for example:

```sh
go test -timeout 25m ./host/
```

Some directories are Go modules of their own (most directories under `adapters/`; [docs/codemap.md](docs/codemap.md) marks every one), and `go test ./...` from the root does not reach them. Test such a module from its own directory:

```sh
cd adapters/<name> && go test ./...
```

The suite of `cmd/mangosim` is long. If you change the command, run the tests your change touches and the golden tests, and the maintainers run the rest:

```sh
go test ./cmd/mangosim/ -run '^(TestGoldenCLI|TestGoldenGitProblems)$'
```

New or changed tests must not depend on order or on load. Run them more than once, in a shuffled order, before you send them:

```sh
go test -shuffle on -count=3 -run '^TestYourNewTest$' ./<pkg>/
```

Continuous integration runs `bash scripts/ci.sh <job>` for each job that `bash scripts/ci.sh --jobs` lists (`lint`, `test`, `test-host`, `test-cmd-1`, `test-cmd-2`, `test-cmd-3`, `pin`, `quickstart`); run a job by hand with the same command. Each job first checks that the Go on `PATH` is the version of the `toolchain` line in `go.mod`.

How to write a mangosim test for a service, with the `sim` API, faults and checks, is in [docs/writing-tests.md](docs/writing-tests.md). mangosim's own packages are tested with ordinary `go test`, and most of them test the simulator the same way a user would.

## The rules a reviewer holds you to

The full list is in [docs/style.md](docs/style.md). The ones that matter most:

- **Every change comes with a test.** A fix has a test that fails without it. A check or a guard has a test for each way it can fail; the reviewer may plant a wrong version of your change (a dropped condition, a flipped comparison) to see that some test fails on it. New and changed tests pass in a shuffled order.
- **Determinism comes first.** The same seed must give the same run: inside the simulation, time, randomness and order come from the simulator only. Moving or adding a draw changes the trace of existing seeds; say so in the pull request.
- **Every struct field has a comment**: what it holds, its unit, and what the zero value means. The field-comment check in `internal/codecheck` (part of `./lint.sh`) fails on a new field without one.
- **Keep the shape.** Small functions and files, errors returned and wrapped with `%w`, standard library first. A new dependency needs a reason in the pull request.

## Determinism and golden files

mangosim compares much of its output with files under `testdata/`: the help text of the `mangosim` commands, its error messages, and its sweep, shrink and replay output. A test that compares with a golden file prints a diff when the output changes. If the change is intended, regenerate the file with the test's `-update` flag and commit the new file with your change, for example:

```sh
go test ./cmd/mangosim/ -run '^TestGoldenCLI$' -update
```

Read the diff before you commit it: the golden files keep trace hashes, so a diff there means your change moved a run. Most other packages with golden files take an `-update` flag too, and a few use a flag or an environment variable of their own; the flag's help text, or the comment near the top of the test file, names what it rewrites. The generated table in [docs/codemap.md](docs/codemap.md) is rewritten the same way, with `go test ./internal/codecheck/ -run TestCodemap -update-codemap`, when you add, move or remove a package.

If your change touches the host, the network or the disk model, say in the pull request whether the same seed still gives the same trace as before, and how you checked.

## The pull request

The pull request template asks for four things:

- **What changed**, in a short summary, with a link to the issue it closes, if any.
- **Why**: the problem it solves or the behaviour it adds.
- **How it was tested**: every command you ran, with its exit code and the end of its output. At least `./lint.sh` and `go test` of every package you touched, the whole package. If the change can affect a run's trace, whether the same seed still gives the same trace.
- **Docs touched**: the pages, READMEs or help text the change updates, or "none" and why.

Keep one change per pull request. A reviewer may ask for more tests or a smaller diff; push the fixes to the same branch, so the review history stays in one place.

## Licence and sign-off

mangosim is licensed under the Apache License 2.0. The full licence text is in [LICENSE](LICENSE). You keep the copyright in what you send: there is no copyright assignment. By sending a contribution you agree that it is licensed under the same licence.

Sign off every commit with the Developer Certificate of Origin, using `git commit -s`. The `Signed-off-by:` line says you wrote the change or have the right to send it under this licence. Only a human signs off. Questions about licensing go to team@escoza.com.

## AI-assisted contributions

AI-assisted contributions are welcome. The human who sends the change owns it: they have read and understood every line, they can answer the review, and they sign off the DCO. An AI co-author trailer (`Co-Authored-By:`) is allowed in the commit message. An AI tool never signs off. Tools that read repository instructions should start with [AGENTS.md](AGENTS.md).

## Code of conduct

Everyone who takes part in the project follows the [code of conduct](CODE_OF_CONDUCT.md).

## Security

Do not report a vulnerability in mangosim in a public issue. [SECURITY.md](SECURITY.md) says how to report it privately and what is in scope.

Parts of this guide are adapted from incus-compose's contributor docs.
