# Run report format

A report bundle written by `mangosim report` is a directory containing:

- `run.json`: the report document described on this page.
- `trace.txt`: the recorded trace, with host paths blanked from its header.
- `test.wasm`: the compiled test binary that reproduced the failure.
- `zoneinfo`: the time zone database, present only when the run mounted one.

`run.json` is the single data document both report renderers draw from: the server renderer (`mangosim serve` at `/`, or `index.html` from `mangosim serve -export`) and the browser renderer (`client.html` with `report.js`). `mangosim report` writes it as indented UTF-8 JSON with keys in struct order (`format` first) and no HTML escaping.

## Version and stability

The format name and version is `mangosim-report/1`. The report format is experimental and outside the 0.x stability promise in [compatibility.md](compatibility.md). It is versioned: `viewer.DecodeReport` checks `format` against its known format table and refuses any unknown format version or unknown field rather than guessing.

## Fields

The table below lists every JSON leaf path in `run.json`. Lists of objects are written with `[]`.

| Path | Type | Meaning |
|---|---|---|
| `format` | string | Format name and version (`mangosim-report/1`); an unknown value is refused. |
| `kind` | string | Run kind; `"exec"` (a `mangosim exec` run) is the only accepted value. |
| `repo` | string | Project repository URL without userinfo; shown as plain text, never as a link. |
| `commit` | string | Commit SHA the package directory was at when the run was recorded. |
| `dirty` | boolean | Whether the package directory had uncommitted changes (`false` means clean). |
| `pkg` | string | Package under test, module-relative (`"."` or `"./..."`), from the trace header. |
| `test` | string | Test name, from the trace header. |
| `seed` | string (uint64) | Run seed as a canonical decimal string, from the trace header. |
| `class` | string | Failure class produced by the reproduction. |
| `reason` | string | Failure text produced by the reproduction (free text; may span lines). |
| `output.head` | string | Run output, or its leading lines when cut above 1 MiB at write time (free text). |
| `output.tail` | string | Trailing lines of cut output; `""` when not cut (free text). |
| `output.omitted_lines` | string (int64) | Lines omitted between `output.head` and `output.tail`; `"0"` when not cut. |
| `tool.host` | string | Recording build identity (`host.HostVersion`), one version token. |
| `tool.module_version` | string | Recording mangosim module version from Go build info, as stamped (`"(devel)"` included). |
| `tool.install_version` | string | Release version for `go install` (`InstallVersion(tool.host)`, or `tool.module_version` from older writers); `""` for non-release builds. |
| `tool.go` | string | Go toolchain version the recording mangosim binary was built with (one token when `tool.install_version` is set). |
| `tool.os` | string | Recording machine's `runtime.GOOS` (`[a-z0-9]+`). |
| `tool.arch` | string | Recording machine's `runtime.GOARCH` (`[a-z0-9]+`). |
| `hashes.guest` | string | Lowercase 64-hex SHA-256 of `test.wasm` (the trace header's `guest_sha256`). |
| `hashes.mount` | string | Lowercase 64-hex SHA-256 of the mounted package directory (the trace header's `mount_sha256`). |
| `hashes.trace` | string | Lowercase 64-hex SHA-256 of the trace body (the trace header's `trace_sha256`, the run's identity). |
| `args[].key` | string | Argument key from the trace header, in recorded order (`args` is `[]` when empty). |
| `args[].value` | string | Argument value (`""` when the argument had no `=`). |
| `exec[].key` | string | `mangosim exec` parameter key from the trace header, sorted by key (`exec` is `[]` when empty). |
| `exec[].value` | string | `mangosim exec` parameter value, with host paths (`dir`, `wasm`, `zoneinfo_src`) blanked. |
| `env[].key` | string | Guest environment variable name from the trace header, in recorded order (`env` is `[]` when empty). |
| `env[].value` | string | Guest environment variable value. |
| `files[].name` | string | Bundle file name (every bundle file except `run.json`, in bundle table order). |
| `files[].sha256` | string | Lowercase 64-hex SHA-256 of that bundle file. |
| `files[].size` | string (int64) | Size of that bundle file in bytes, as a canonical decimal string. |
| `trace.bytes` | string (int64) | Total byte length of `trace.txt`. |
| `trace.lines` | string (int64) | Line count of `trace.txt` (a final line without a trailing newline counts). |
| `trace.head_bytes` | string (int64) | Leading bytes of `trace.txt` shown inline; equals `trace.bytes` when not cut. |
| `trace.tail_bytes` | string (int64) | Trailing bytes of `trace.txt` shown inline; `"0"` when not cut. |
| `trace.omitted_lines` | string (int64) | Lines omitted between the inline head and tail; `"0"` when not cut. |
| `analysis` | string (optional) | Plain-text analysis from `mangosim report -analysis FILE` (at most 64 KiB, valid UTF-8, at least one visible character, not `"0"`); omitted when absent. |

## Value rules

- **Scalars are strings or booleans.** Every scalar a page shows is a JSON string or a JSON boolean. All 64-bit integer fields (`seed`, `output.omitted_lines`, `files[].size`, and `trace.*`) use Go's `,string` encoding and must be canonical unsigned decimal strings (`"0"` or `[1-9][0-9]*`, with no sign, leading zero, or spaces), so browsers do not round integers above 2^53 and both renderers show identical digits.
- **Lists are ordered arrays of objects.** `args`, `exec`, `env`, and `files` are always JSON arrays, never objects or `null`, so browsers preserve element order. `args` and `env` hold `{key, value}` pairs in recorded order; `exec` holds `{key, value}` pairs sorted by key; `files` holds `{name, sha256, size}` rows for every bundle file except `run.json`, in bundle table order (`trace.txt`, `test.wasm`, and `zoneinfo` when present).
- **No timestamps and no host paths.** `run.json` contains no wall-clock timestamps. Host paths (`dir`, `wasm`, and `zoneinfo_src` in `exec`, plus the replay command in `trace.txt`'s header) are blanked when the bundle is written, so writing the same run from two different directories yields byte-identical bundle files.
- **Required fields and optional `analysis`.** Every field except `analysis` is required and non-null. `analysis` is omitted when no `-analysis` file was passed; when present, it must be valid UTF-8, at most 64 KiB, hold at least one visible character, and not be `"0"`.
- **Character safety.** The file must be valid UTF-8 with no lone UTF-16 surrogate escapes. Every key and string value must hold graphic characters only (no line breaks, tabs, terminal escapes, or format/bidi characters), except the four free-text fields (`reason`, `output.head`, `output.tail`, and `analysis`), which `mangosim replay` never prints and the report pages render as escaped text.
- **Stored trace cut.** `trace.head_bytes` and `trace.tail_bytes` are computed once at write time (up to 4 MiB inline and at most 2,000 lines at each end when cut). Readers verify the stored cut against `trace.txt` and never re-cut.

## Reading a bundle

`viewer.DecodeReport` is the single strict reader for `run.json`: it requires one UTF-8 JSON object with no lone surrogates, checks `format` against its format table (refusing unknown versions), decodes with `DisallowUnknownFields`, rejects missing, `null`, or case-variant fields (other than optional `analysis`), and enforces all value rules (canonical decimals, `kind == "exec"`, graphic characters, lowercase hex SHA-256 hashes, tool field shapes, and `analysis` limits). Before running a bundle, `mangosim replay <dir>` reads `run.json` through `viewer.DecodeReport`, checks that every file in the bundle table is a regular file within its size cap whose SHA-256 and size match `files`, verifies the trace header ties (`trace_sha256`, `guest_sha256`, `zoneinfo_sha256`, and every header field mirrored in `run.json`), and checks the stored `trace` cut against `trace.txt`.

## Example

    {
      "format": "mangosim-report/1",
      "kind": "exec",
      "repo": "https://example.com/kv.git",
      "commit": "4c8f61a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6",
      "dirty": false,
      "pkg": "./store",
      "test": "TestAppendOrder",
      "seed": "42",
      "class": "linearizability",
      "reason": "stale read of key a",
      "output": {
        "head": "--- FAIL: TestAppendOrder\nFAIL\n",
        "tail": "",
        "omitted_lines": "0"
      },
      "tool": {
        "host": "v0.1.0",
        "module_version": "v0.1.0",
        "install_version": "v0.1.0",
        "go": "go1.27.3",
        "os": "linux",
        "arch": "amd64"
      },
      "hashes": {
        "guest": "1111111111111111111111111111111111111111111111111111111111111111",
        "mount": "2222222222222222222222222222222222222222222222222222222222222222",
        "trace": "3333333333333333333333333333333333333333333333333333333333333333"
      },
      "args": [{"key": "-test.run", "value": "^TestAppendOrder$"}],
      "exec": [{"key": "faults", "value": "1"}],
      "env": [{"key": "MANGOSIM", "value": "1"}],
      "files": [
        {"name": "trace.txt", "sha256": "4444444444444444444444444444444444444444444444444444444444444444", "size": "149"},
        {"name": "test.wasm", "sha256": "5555555555555555555555555555555555555555555555555555555555555555", "size": "8"}
      ],
      "trace": {
        "bytes": "149",
        "lines": "4",
        "head_bytes": "149",
        "tail_bytes": "0",
        "omitted_lines": "0"
      }
    }
