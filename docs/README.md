# Docs

Start with the quick start. The guide teaches one task per page; the reference has the exact answer for every command, setting and message.

## Quick start

- [quickstart.md](quickstart.md): install `mangosim`, let it find a planted bug, replay the failing run and view its trace.

## Guide

Eleven chapters, read in order:

1. [Test your service](guide/01-test-your-service.md)
2. [Run your existing tests under the simulator](guide/02-run-existing-tests.md)
3. [Faults](guide/03-faults.md)
4. [Reading the results](guide/04-reading-results.md)
5. [Replaying a failing seed](guide/05-replay.md)
6. [Shrinking a failing seed](guide/06-shrink.md)
7. [Viewing a trace](guide/07-view.md)
8. [Clean sweeps](guide/08-clean-sweeps.md)
9. [What mangosim cannot tell you](guide/09-limits.md)
10. [Test that your store survives a power loss](guide/10-crash-recovery.md)
11. [Test a store with the crash kit](guide/11-crash-kit.md)

[demo.md](demo.md) is a terminal demo: a bug found and replayed, a flaky test caught, a replay on a second machine.

## Reference

- [writing-tests.md](writing-tests.md): the `sim` Go API, from an empty directory to a failing seed.
- [exec.md](exec.md): `mangosim exec`, which runs an existing `go test` suite once per seed, and its report.
- [ci.md](ci.md): the same `go test -exec 'mangosim exec'` in GitHub Actions: a workflow file to copy, the settings that matter in CI, and how to replay a failure from the artifact.
- [cli.md](cli.md): every `mangosim` command, with its usage and flags.
- [report-format.md](report-format.md): the run report bundle's run.json format, field by field.
- [concepts.md](concepts.md): what a seed decides and what it does not; replay, shrink, faults, the scheduler and the limits.
- [compatibility.md](compatibility.md): what runs under mangosim, what does not, and what stays stable in 0.x.
- [troubleshooting.md](troubleshooting.md): each message you may see and its fix.
- [grounding.md](grounding.md): each fault the simulator injects, set against what Linux does, with the evidence.
- [detection.md](detection.md): how often the crash kit caught the bugs planted in its examples, and how often the examples' correct stores passed, counted over seeds 1 to 200.

## Contributing

- [../CONTRIBUTING.md](../CONTRIBUTING.md): build mangosim, run its tests and send a change.
- [style.md](style.md): the style guide.
- [adding-a-target.md](adding-a-target.md): add a target, step by step.
- [codemap.md](codemap.md): what each package does.
- [../AGENTS.md](../AGENTS.md): rules for AI coding tools working in the repository.

The tables below list every page, who reads it and whether it ships as the user docs. "Exported" pages ship; "internal" pages stay in the tree for the people working on mangosim; "undecided" pages wait for a release decision.

Fenced shell examples in the five user pages (`README.md`, `quickstart.md`, `exec.md`, `writing-tests.md`, `demo.md`) are fenced `sh doccheck` when the test in `internal/doccheck` runs them, or plain `sh` with a row in that test's allow-list when they are deliberately not run; a bare fence is a recorded output or a file listing.

## Pages in docs/

| page | reader | purpose | export |
|---|---|---|---|
| [quickstart.md](quickstart.md) | user | install, find a planted bug, replay the failing run and open the trace, in a few minutes with warm caches | exported |
| [concepts.md](concepts.md) | user | what is deterministic and what is not; seeds, traces, build-pinned replay; virtual time; simnet and the disk fault model; the scheduler; platform limits | exported |
| [writing-tests.md](writing-tests.md) | user | the `sim` Go API: guests, scenario options, faults, checks, reading results, the dialer and listener seam | exported |
| [exec.md](exec.md) | user | `go test -exec 'mangosim exec'`: run an existing test suite once per seed, read the report and the classes | exported |
| [ci.md](ci.md) | user | run `go test -exec 'mangosim exec'` in GitHub Actions: a workflow file to copy, which packages to start with, the settings that matter in CI, reading a failure and replaying its artifact, and the cost of seeds | exported |
| [demo.md](demo.md) | user | a terminal demo in three acts: a bug in an HTTP service found and replayed, a flaky test shown by its failing seeds and replayed, and the failing run replayed on a second machine | exported |
| [troubleshooting.md](troubleshooting.md) | user | messages and fixes: wasip1 build failures, refused replays, slow first compile, hangs, non-determinism | exported |
| [compatibility.md](compatibility.md) | user | what runs under mangosim and what does not, by failure class; how a build failure looks, how to tell a mangosim limit from a real compile error, the `mangosim exec` exit codes | exported |
| [cli.md](cli.md) | user | one section per `mangosim` command: its usage and every flag | exported |
| [report-format.md](report-format.md) | user | the run report bundle's `run.json` format, field by field | exported |
| [grounding.md](grounding.md) | user, contributor | reference: each fault model the sim injects against what Linux does, with the evidence | exported |
| [detection.md](detection.md) | user, contributor | counts of the crash kit's catches on the examples' planted bugs and of the correct stores' passes, over seeds 1 to 200, with the commands that reproduce a line | exported |
| [codemap.md](codemap.md) | contributor | map of every Go package directory to its purpose and spec, and of every module root | exported |
| [style.md](style.md) | contributor | the style guide: determinism, shape and size, naming, comments, errors, tests, dependencies | exported |
| [adding-a-target.md](adding-a-target.md) | contributor | add a target to the registry step by step: guest, checker, registry entry, fault kinds, first run, tests; and the checklist every new or changed guest or checker satisfies before its first sweep | exported |
| [harness-checklist.md](harness-checklist.md) | contributor | the internal checklist behind the pre-sweep rules of adding-a-target.md, kept for links from internal tooling | exported (the user-facing version is adding-a-target.md) |
| [reproducing-695.md](reproducing-695.md) | user, contributor | walk-through of hashicorp/raft #695 on seed 415: build the guest, run the seed, read the trace | exported |

## Files outside docs/ that a user meets

| file | reader | purpose | export |
|---|---|---|---|
| [../README.md](../README.md) | user | the GitHub front page: what it is, the install and a first run, and links into the hosted docs | exported |
| [../examples/README.md](../examples/README.md) | user | the example gallery: seven small services, each with one planted bug and the fixed version beside it | exported |
| [../CONTRIBUTING.md](../CONTRIBUTING.md) | contributor | how to build and test a change, the rules a reviewer holds it to, golden files, the pull request, licence, conduct and security | exported |
| [../AGENTS.md](../AGENTS.md) | contributor | rules for AI coding tools working in the repository: commands, determinism traps, golden files | exported |
| package `README.md` and `SPEC*.md` files (`adapters/*/README.md`, `host/SPEC.md`, ...) | contributor | per-package design, findings and specs | exported, except those of the few packages the export leaves out |
