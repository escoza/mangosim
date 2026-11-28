# targetstest: test entries in the targets registry (`targets/targetstest/`)

Status: spec (Code of Code section D). Read this before changing
`targets/targetstest/`; update it in the same PR as any behaviour change.

## Purpose

A test that needs a second registry entry (a stub target, to show a command
runs the target it was asked for) adds it here, never by assigning
`targets.All` itself: this package is the one owner of the global table in
tests (R7).

## Interface

- `With(t, extra...)`: appends `extra` to `targets.All` until `t` ends, then
  restores the table it found (`t.Cleanup`).

## Invariants

- `With` refuses (`t.Fatal`, table unchanged, no cleanup registered) a call
  while an earlier `With` is still in place, an empty `extra`, an entry with
  no `Name`, and a name already registered or given twice: a test entry never
  shadows a real target. `TestWith` pins each refusal and the restore.
- Production code never imports this package (it imports `testing`).

## Determinism and trace obligations

None: the package only swaps a table for a test; it runs nothing.

## Non-goals

- No parallel tests: the swap is process-global (R27 keeps `t.Parallel()`
  off).

## Covers

- `With`
