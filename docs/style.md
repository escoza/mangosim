# Style guide

How code in this repository is written. Read it before your first change. [CONTRIBUTING.md](../CONTRIBUTING.md) says how to send a change; this page says what the code should look like. A rule that names a check is enforced by `./lint.sh`.

## Philosophy

**Keep it simple.** Solve the problem in front of you, at the size it has. Not the general case, not the one you expect next quarter.

**Keep it boring.** The next reader should be able to guess how the code works before reading it. Prefer a plain loop to a clever pipeline, the standard library to a dependency, the obvious name to the precise one, and the pattern this repository already uses three times to a better one it uses nowhere. Copy the pattern the package already has (option type, table of kinds, test helper) instead of adding a new one.

When simple and boring collide with correctness, correctness wins. Say so in the pull request instead of quietly building the clever thing.

## Determinism comes first

The same seed must give the same run, and every recorded trace depends on it.

- Code that runs inside the simulation takes time, randomness and order from the simulator only. No wall clock, no unseeded randomness, no map iteration order that feeds a draw or the trace, and no package-level state that one run leaves behind for the next.
- Order and count of draws from each seeded stream are part of every recorded trace. Adding a draw, moving one, or reordering a table that a draw indexes changes the trace of existing seeds. A table that a draw indexes is append-only.
- A new fault kind, checker rule, target or mode is one entry in the package's registry table, with its test. Registries are table literals, not `init()` functions, because `init()` order depends on file names and is invisible in review.
- Do not keep mutable process-wide state behind a public function. If you must, the name says so (`Use...`, `Set...`) and the comment says it is process-wide. Pass `getenv`, `stdout` and `stderr` in rather than reading `os.*` in logic. A few older entry points still read the environment directly (for example `host.StrictHost`); do not copy them.
- A new option that changes a run must reach the run identity, the replay command and the report header. Carry it in one small typed value that every function takes, so a caller cannot forget it. Parse text options once, at the edge.
- An option that changes nothing by default must leave earlier traces byte-identical, and its comment says so. If your change moves a trace, say it in the pull request and show how you checked, with `./hashcheck.sh`.
- Do not add an interface call, closure call or allocation to the hot path (the scheduler loop, the host functions the guest calls, the per-event trace write, the random draw, `fastpath/`) without a benchmark in the pull request that shows no loss.

## Shape and size

- A function fits on two screens. `internal/codecheck` (`TestSize`, run by `./lint.sh`) fails on a function over 150 lines or a file over 1,500 lines unless `size_baseline.txt` lists it with a reason.
- One struct, one domain. A type that holds two unrelated concerns is a design error, and "too many fields" is how it shows up.
- One owner per piece of data. Pass a function the values it reads, not the object they came from. Build clients and resources at the caller, where ownership and closing are clear.
- An interface belongs at a package boundary and where there is more than one implementation or a test double. A new cross-package dependency in a signature or a field is on an interface or a plain data struct, not on a concrete type with behaviour. `TestConcreteDeps` keeps the list of exceptions from growing.
- Export only what other packages need.
- Build tags are for platforms, not for two variants of the same program. `TestBuildTags` in `raftguest` guards its one exception.
- Files under `_overlay/` are not ordinary Go and follow no rule here. Change one only together with its pin, hash and test.

## Naming

Prefer short Go names to long Java names: `Valid()`, not `IsValidInstance()`; `mu`, not `wellKnownMu`. Do not repeat in a name what the scope already says. Name a type for what it is: `Backuper`, not `BackupManager`. Suffixes such as `-Manager` and `-Helper` carry no information.

Where the unit matters, the name carries it: a virtual duration is a `time.Duration` or an `int64` with `Ns` in the name, never a bare `int`.

A helper is a jump the reader has to hold in mind. Extract a function when the reader never has to open it. A helper with one caller earns its place only when its name tells the reader something the inline code would not; otherwise inline it. Splitting a long function to stay under the size limit is fine when each piece has a name worth reading. Stop extracting when the code gets harder to follow.

## Comments

- **Every struct field has a comment**: what it holds, its unit, and what the zero value means. A fragment is enough: `// virtual ns; 0 = off`. Numbers name their unit, durations say virtual or wall time, pointers and slices say what nil means, booleans say what false does. `TestFieldComments` in `internal/codecheck` fails on a new field without one; only `_overlay/`, `testdata/` and generated files are exempt.
- Every package has a short `// Package x ...` comment that says what it is for. `TestCodemap` fails on a new package without one.
- A doc comment on an exported name leads with one sentence that says what it does. Further lines are for what the caller cannot infer from the signature: a trap, a unit, an ordering rule.
- Delete comments that restate the code. Never explain previous behaviour; that is what `git log` is for. Comments are not safeguards: an API is safe for concurrent use because of how it is built, not because a comment says so.

## Errors

- Return errors, do not print them. A library warning goes to a writer the caller passes in. A few older paths still write to `os.Stderr` directly; do not copy them.
- Wrap with `%w` and a prefix that names the operation: `fmt.Errorf("opening trace %s: %w", path, err)`. Combine the errors of a batch with `errors.Join`.
- Panic only on a programmer error at an API boundary.
- Check input in one place, before any side effect. Do not re-check in the body.
- The one-line form `if err := f(); err != nil {` is fine, and preferred, when `err` is used only by that `if`. When the value is used after the `if`, declare it on its own line:

```go
if err := os.Remove(path); err != nil {
	return fmt.Errorf("removing %s: %w", path, err)
}

n, err := w.Write(b)
if err != nil {
	return fmt.Errorf("writing trace: %w", err)
}
total += n
```

## Tests

- Every change comes with a test. A fix has a test that fails without it. A new option is tested set and unset. A check or a guard has a test for each way it can fail.
- A test does not depend on order or on load. Use virtual time, or a generous bound. Run new tests with `-shuffle on` and `-count=3` before you send them.
- One helper per fixture, with `t.Helper()`, as `runBuild` and `runEnv` do.
- Golden output lives under `testdata/` and is regenerated with the test's update flag (usually `-update`). Read the diff before you commit it.
- Use interfaces and small fakes for the pluggable parts of the code, such as targets and nets.

## Dependencies

Standard library first. A new module in `go.mod` needs a reason in the pull request: what it does that about fifty lines of your own would not. Prefer a small interface to `any`.

Run `./lint.sh` before every push: among other steps, it runs `gofmt`, `go vet ./...` and `internal/codecheck`.

Parts of this guide are adapted from incus-compose's contributor docs.
