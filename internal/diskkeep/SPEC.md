# diskkeep: spec

Read this before changing `internal/diskkeep`; update it in the same PR as
any behaviour change. The plan behind it is the repository's keep-disk plan
of 2026-12-01, which the public export does not ship; this file says what
the package does and promises.

## Purpose

Write a replayed run's kept disk trees into a host directory the user names,
so a report can rest on the bytes a checker reads, not on mangosim's word.
The package turns `Tree` walks into a host directory tree under an `*os.Root`
with the name checks, the size bound and a manifest. It imports no package
of this module but `disk` (the `Tree` alias, below), and it must not read the
host, the trace or the clock, or change a run: it only writes under DIR.

## Layout

```text
DIR/MANIFEST.json
DIR/crash-0001-n2/<the guest's tree>   first power loss of the run, node 2 (durable view)
DIR/fail-n0/<the guest's tree>         exec replays: the disk at the first error-mark line (cache view)
DIR/hidden-n0/<the guest's tree>       exec replays: the disk at the first hidden-mark line, if any (cache view)
DIR/end-n0/... DIR/end-n1/...          every node at the end of the run (cache view)
```

The crash ordinal counts power losses over the whole run, in trace order.
Guest names live only below a capture directory, so none can collide with
`MANIFEST.json` or another capture.

## Interface

- `Request`: a parsed setting, built only by `Parse(dir, maxMB, origin)`;
  `nil` is off. `Check` applies the DIR rules before any run; `Open(RunInfo)`
  creates DIR and returns a `*Sink`, once per request; `Used` reports whether
  `Open` succeeded (a nil request is used). `Origin` (the setting's name as
  typed) and `Dir` (the absolute DIR) are for a caller's own messages; both are
  `""` for a nil request. A caller whose replay runs in a child process (a
  `sim:` trace's `go test`) does not `Open`: it `Check`s, calls `Delegate`
  (which marks the request used), hands the child `Dir` and `MaxMiB`, and
  after the child calls `ReadSummary(RunInfo, traceSHA256)`, which refuses a
  missing or malformed `MANIFEST.json`, an unknown format, and one of another
  target, seed or trace hash.
- `Sink`: `PowerLoss`, `End` and `ErrorLine` take captures; `Close(traceSHA256,
  reproduced) (Summary, error)` ends the tree. The first failure is sticky.
- `Tree`: `Walk(fn func(path []string, dir bool, data []byte) error) error`;
  `*disk.FS` implements it. `data` aliases the page cache; the sink writes
  before it returns and keeps nothing of it. `Tree` is an alias of
  `disk.Tree`: a method's parameter types match by identity, so a `*Sink`
  satisfies the host's `host.DiskSink` (which names `disk.Tree`) and the
  host's tap adapts it without importing this package.
- Triggers of `ErrorLine`: `ErrorMark` (`fail-n<node>`), `HiddenMark`
  (`hidden-n<node>`). Each fires at most once per run; a second call with the
  same trigger is a sticky error.

## Manifest

`MANIFEST.json`, `"format": 1`, written last and only when no capture failed
and the replay reproduced the recorded trace. Deterministic bytes: no wall
time, no host path. Fields:

| Field | Where | Value |
|---|---|---|
| `format` | top | `1` |
| `target`, `seed` | top | `RunInfo` |
| `trace_sha256` | top | sha256 of the replayed trace body |
| `bound_bytes` | top | the size bound |
| `captures[]` | top | one per capture directory, in the order taken |
| `dir` | capture | the directory's name |
| `point` | capture | `power-loss`, `error-line` or `end` |
| `view` | capture | `durable` (just after a power loss: cache equals durable) or `cache` (what the guest would read next) |
| `node`, `node_name`, `virt_ns` | capture | the node, its name and the virtual time |
| `line`, `trigger` | capture | error-line captures only: the stdout line number and `error-mark` or `hidden-mark` |
| `files[]` | capture | per regular file: `path` (components joined by `/`), `size`, `sha256` |

Kept: names, kind (a directory is made, a file is written), size and bytes.
A hole is written as its zero bytes at the modelled size (the model stores
every file dense). A sector in a bad range is written with its stored bytes,
though the guest reads EIO on it after a crash when it is not cached.
Not kept: mode bits, times, ownership, sparseness, inode numbers, hard links
and symbolic links (the model has none of them).

## Invariants

- Never writes outside DIR. DIR is reached only through an `*os.Root` on its
  parent and opened as an `*os.Root`; a path that leaves DIR through a
  symbolic link is refused.
- Never overwrites or merges. DIR is absent or empty, or `Check` refuses it;
  every entry is made with `Mkdir` or an `O_EXCL` open, so a planted file, a
  case-fold collision or a symbolic link in place of an entry is an error,
  never followed or replaced. Nothing is truncated, renamed or deleted.
- No manifest unless complete and reproduced. The first failure is sticky,
  later captures create nothing, and `Close` returns the error; `Close` with
  `reproduced` false writes no manifest either.
- Every entry is charged before it is created: `entryCost` (4096 bytes) for
  a directory, capture directories included, `entryCost + len(data)` for a
  file, the manifest at `Close`. The entry that would cross the bound is not
  created at all; the error names the bound, the capture and the quoted path.
- Deterministic bytes. Two sinks with the same captures and run write
  byte-identical trees and manifests.
- Names: a component that is empty, `.`, `..`, holds `/` or NUL, is over 255
  bytes or is not valid UTF-8 is refused, and nothing of that entry is
  written; an entry whose absolute host path would be over the host's
  `PATH_MAX` less the NUL (`maxPathLen`: 4095 on Linux, 1023 on macOS and the
  BSDs, chosen by build tag) is refused too. The cap counts DIR
  symlink-resolved when that is longer than DIR as given, because the kernel
  counts a link's target; a DIR that cannot be resolved is refused at `Open`. Control characters and every other byte legal on Linux are
  written verbatim.

## Determinism and trace obligations

None: the package draws from no stream, reads no clock and writes no trace
row. Its input is the walks the host hands it.

## Non-goals

- A name that is legal on the guest but not on the host (non-UTF-8, 256
  bytes) gets no tree: refused, never escaped (an escape scheme is a later
  manifest format).
- A case-folding or normalising host (macOS, some CI volumes) refuses trees
  a Linux host accepts; the refusal names the path.
- No lock: one sink serves one run's goroutine. Two runs naming one DIR are
  settled by the exclusive creates: all but one stop with an error.
- An intermediate symbolic link planted inside DIR during a run that stays
  inside DIR is followed by `*os.Root`; the writer never makes one, and the
  manifest would not describe the result, so the tree fails its reader.

## Covers

`Request`, `Parse`, `Check`, `Open`, `Used`, `Origin`, `Dir`, `MaxMiB`,
`Delegate`, `ReadSummary`, `countCaptures`, `RunInfo`, `Tree`, `Sink`,
`PowerLoss`, `End`, `ErrorLine`, `ErrorMark`, `HiddenMark`, `Close`,
`Summary`, `checkName`, `charge`, `writeTree`, `entryCost`.
