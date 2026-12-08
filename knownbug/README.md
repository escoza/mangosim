# knownbug

The registry of bugs a sweep has already found (`bugs.json`; in this repository's tree also
`bugs-held.json`, the rows of findings that are not public yet) and the matching of a
violating seed against it. The package doc comment says what the package is for; this
file holds the row format (R29 overflow; the plan document).

## Row format

One `Bug` per row of `bugs.json`. Field docs are on the Go types in `knownbug.go`.

- **Root.** A row's root is `Sig`: a violation of `Sig.Class` whose text matches
  `Sig.Detail` and, when `Sig.PreFault`, whose `Violation.At` is recorded and before
  `Run.FirstFault` (or recorded in a run with no faults). `PreFault` applies to the root
  only.
- **Consequences.** Follow-on violations of the same bug (a run that stops at a crash also
  prints `vacuous run`). Each has a class and a non-empty detail regexp. A consequence
  matches only its own class, only in a run where the same row's root matched with a
  recorded time, and only at or after the earliest matched root's `At`. It never matches
  alone and never for another row.
- **Candidate.** A seed is a candidate only when every violation is a root or a consequence
  of a matched row and no matched row is `ours`. Anything else is new (fail closed).
  `Judge` additionally refuses a divergent candidate (text outside `Canon`).
- A consequence's detail must pin a text that only this bug produces. A regexp that matches
  every text the checker can print under that class is not a pin (review 811 B1): it
  switches that checker off in every run with the root.

**Target and the raft family.** A row's `target` names the sweep family the bug belongs to
(`Targets`, `knownbug.go`). `mangosim sweep -target badger` and `-target rosedb` are the raft
runner under their own names (`targets/raft.Families`): the same scenario and the same checks
as `raft`, on the family's own guest, and the name the trace header, the shard directory and
the record carry. A bug of the badger guest is therefore a row under `badger`, never under
`raft`: a row excuses only seeds its own family's sweep judges. Until the raft path judges its
sweeps (PR G3), no row excuses a badger or rosedb seed.

The data is parsed once at the edge into a typed `Registry` (R3). Python and shell read the
same rows through `mangosim knownbug -json`. Per-adapter checks (the class exists in the
checker, the mask file exists, the repro args parse) are callbacks in `Checks`, because the
adapters are their own Go modules.
