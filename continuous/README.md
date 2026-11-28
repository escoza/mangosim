# Continuous runner, v0 (N1)

`mangosim nightly -config continuous/<target>.yaml` is one night of the continuous run (plan 3.9) for one target. Run it from `mangosim/`:

```
go build -o mangosim ./cmd/mangosim      # use go build, not go run: the host version lands in every trace header
./mangosim nightly -config continuous/hashicorp-raft.yaml -j 6
```

It needs `git` and `go` on `PATH`, and network access to the upstream repo (github.com) and to the Go module proxy. It never talks to the forge, files nothing upstream, and publishes nothing: the dashboard is a local file.

## What a night does

1. **Fetch and build.** Clones or fetches `upstream.repo`, checks out `upstream.ref` (a full sha pins the run; a branch tracks upstream), and builds the guest for wasip1 against that checkout: `build.base_modfile` with `upstream.module` replaced by the checkout (`go build -trimpath -buildvcs=false -mod=mod -modfile=<run>/build.mod`). The guest sha is recorded. A build failure is an alarm; the count of consecutive failures is kept in `state.json`. `-wasm prebuilt.wasm` skips this step (tests, dry runs).
2. **Controls and regression plans**, as one shard of the shard runner (W1) whose "seeds" are case indexes. Controls: the planted `nosync` calibration must fire (`fired`), the same run without the bug must stay clean (`clean`). Regression plans are D2 fault plans with an expected outcome: `still present` (a `violates` plan that still shows the expected class), `gone` (it ran clean: fixed upstream, or the plan stopped being valid), `changed` (another class), `quarantined` (inconclusive or errored). A failed control freezes the target: the seed budget is skipped, no hit is filed, and the freeze lasts until `mangosim nightly -unfreeze`.
3. **Seed budget**: `seeds.budget` fresh seeds, continuing after the last night's range (`state.json`), in shards of `seeds.shard_size` through `shard.Run`. No shard starts after 80% of `window`; the rest is for replays and shrinking.
4. **Quarantine.** A seed whose check could not decide (porcupine `Unknown`, invariant-kit warnings), that exceeded `seed_timeout`, that the `watchdog` stopped (when armed: one scheduler step held its thread's CPU for the window without yielding, D4), or errored, is listed under "Quarantine" with its kind (`inconclusive`, `timeout`, `watchdog`, `error`) and counted as neither clean nor a hit.
5. **Hits.** Failing seeds are grouped by signature. The lowest seed of each group is replayed twice with `mangosim replay`'s code; only if both replays reproduce the written trace (so they agree on the trace hash) is it a **hit**. Otherwise the night raises a determinism break (P0), not a hit. The group's other seeds are listed with the hit and not replayed.
6. **Dedupe by signature.** The signature is the violation class (`checker.Class`) plus a normalized location: the violation text with indexes, terms, node ids, hashes and counts replaced by placeholders. A known class is attached to its existing entry in `classes.json` (a new night, commit and seed on it); only a new signature is a new class. At most `max_new_classes` (3) new classes enter the verification queue per night; the rest are stored `deferred` and promoted, in order, when they are hit again on a night with a free slot. Every replayed hit is shrunk once per violation class it shows (`mangosim shrink -class`, up to `shrink_budget` runs each, sequential, until the window ends): the first class into `hits/seed-N/shrunk.json` (log `shrink.log`), the k-th into `shrunk.k.json` (`shrink.k.log`). Each class is signed with the fault kinds of its own minimal plan, so it gets the same signature as when it shows alone; a class whose shrink fails or is cut off by the window is signed with the seed plan's kinds and keeps the minimal plan it had.
7. **Dashboard.** `<run>/dashboard.html` and `<out>/<target>/index.html`: commit and build status, controls, regression plans, seeds and throughput, hits, quarantine, classes, history. One file, no scripts, no network.

## Output

```
continuous/out/<target>/
  classes.json        the class database (edit "status" by hand: verified, disclosed, fixed, false-alarm)
  state.json          next seed, consecutive build failures, freeze
  index.html          latest dashboard with the history of runs
  src/  cache/        upstream checkout, wazero compile cache
  <run-id>/
    run.json  dashboard.html  raft.wasm  build.mod  build.sum
    shards/<shard key>/...      shard.Run output: summary.jsonl, shard.json, fail/<seed>/{trace.txt,faults.json,violations.txt}
    hits/<sig>/                 trace.txt faults.json violations.txt hit.json [shrunk.json shrink.log]
```

`mangosim replay continuous/out/<target>/<run-id>/hits/<sig>/trace.txt` replays a hit (the guest is found in the run directory) with the same `mangosim` binary that ran the night; the host version in the header refuses any other (D1).

## Exit codes

0: the night ran and nothing needs a human (hits are results, not alarms). 1: it ran and raised an alarm: build failure, failed control (frozen), a regression plan whose outcome changed, a determinism break, an unfinished seed budget. 2: it could not run.

## Config

See `hashicorp-raft.yaml`, which documents every key. Harness-side changes (guest, checker, fault mix, invariants) must bump `harness_version`: the class database is then archived to `classes.h<old>.json` (or `classes.h<old>.<n>.json` when that name is taken: an archive is never overwritten), since hits across harness versions are not compared. The new version starts from its own archive `classes.h<new>.json` when there is one (a revert, or bump-revert-bump, keeps every database and its human-set statuses), else empty. An unreadable `classes.json` or archive stops the night (exit 2), and the error names the file to fix or move aside.

## Scheduling

`schedule/` holds a systemd service and timer and a cron line. They are examples: nothing installs them. The nightly is meant for a box with a few cores to itself (the benchmark box, 6); `-j` defaults to `min(NumCPU, 6)`.

## Not in v0

Per-target budget re-weighting, the "regression since `abc123`" check against the previous tested commit, the verification-queue halving rule, the 7-build-failure pause, the 20% false-alarm review, the deep sweep and cloud shards are N2/N3 or W3. Only the hashicorp/raft harness exists as a target.
