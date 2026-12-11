# host: trace output formats (the `-hashes` files)

Status: partial spec (Code of Code R15, D2). It specifies the two `-hashes`
file formats only; the trace text itself is not yet specified (host/SPEC.md,
the code rules, S1). Update it in the same PR as any change to
either format.

## Purpose

A `-hashes` file is a run's per-seed trace hashes in a form a script diffs
byte for byte. `hashcheck.sh` reads the two-column form to prove a tree's
traces equal to a baseline; `scripts/targethash.sh` records and checks the
four-column form, one file per base target (`scripts/targethash/<target>.txt`).

The trace text's host lines are written through the kinds table: the
closed table of the formats is `trace.Kinds` (`trace/SPEC.md`), each host
`tracef` call's format is exactly one row's, and a changed format is a
baseline bump here as much as there. A literal format in `host/` is not
allowed: every host `tracef` call's format is a `Kinds` (or disk)
constant (`trace`'s `TestNoLiteral` refuses a literal). The three
silent-prober formats (`FmtConnProbeOpen`, `FmtConnProbeDiscard`,
`FmtConnProbeClose`) are emitted only in probed runs (`Arm.ProbeProb > 0`
or a `net-probe` plan event), so unprobed `-hashes` baselines are unchanged.
The two half-open formats (`FmtConnHalfOpen`, `FmtConnHalfOpenDiscard`,
`host/halfopen.go`) are emitted only in runs with a `net-halfopen` plan
event or `Arm.HalfOpenProb > 0`, and a cut writes the existing
`FmtConnTimeout` twice (its two timer chains), so every baseline without a
cut is unchanged (`TestHalfOpenOffIsByteIdentical`, hashcheck).

## Interface

- Two columns, `seed trace_sha256`, one line per seed, sorted by seed:
  `raftsim -hashes F`, `mangosim hashes` and `shard.Hashes`.
- Four columns, `seed trace_sha256 verdict classes`, one line per seed,
  sorted by seed, one space between columns: `mangosim hashes -verdict` and
  `-hashes F` of paxisim and natsim. All of them
  write it through `shard.HashRows` (`shard/hashrow.go`), the only writer.
  - `seed`: decimal.
  - `trace_sha256`: 64 lower-case hex digits; empty when the seed's run
    failed (no trace), so that row has two spaces after the seed. A run that
    finished but was judged errored (vacuous) keeps its trace's sha.
  - `verdict`: `ok`, `violating`, `inconclusive` or `errored`. A host's own
    names map through `shard.RowVerdict`: `clean` is `ok`, `known` and
    `known-warn` (every violation explained by a knownbug row) are
    `violating`.
  - `classes`: the seed's violation classes (`checker.Class`), sorted,
    distinct, comma-joined; `-` when there are none. A class may contain a
    space (paxi's `guest crash`), so a reader takes the rest of the line.
- `scripts/targethash/<target>.txt` is the four-column form after one
  `# target=<t> seeds=1:N main=<sha> go=<version>` header line.

## Invariants

- A file holds exactly one line per seed of its range, in seed order.
- Writing a `-hashes` file never changes a host's stdout or its traces
  (each judge host's `TestHashesFileMatchesStdout`).
- `scripts/targethash.sh` records and passes only rows whose sha is 64 hex
  and whose verdict is not `errored`: an errored seed proves nothing (a
  failed run has no trace; a vacuous one ran but checked nothing).

## Determinism and trace obligations

The file is a function of the traces and the judgements: the same tree,
guest and seeds give the same bytes. A change to either format, or to what
a column holds, is a baseline bump: the PR says so, and the recorded files
are re-recorded on main.

## Non-goals

- The trace text, the replay header and the viewer's reading of a trace.
- Error text: an errored row does not carry the error.

## Covers

- `shard.HashRow`, `shard.HashRows`, `shard.RowVerdict`, `shard.Verdicts`,
  `shard.Hashes`, `trace.Kinds`
