# fastpath: spec

Status: pilot spec (Code of Code section D, an experiment). Read this before
changing `fastpath`, `host/fastpath.go` or the `fastpath` set in
`stdoverlay`; update it in the same PR as any behaviour change. The
description of the overlay, the proofs and the measurements (formerly
`README.md`) are the appendix.

## Purpose

Run the guest's hot pure functions, SHA-256 block compression and CRC-32
(IEEE and Castagnoli), natively in the host instead of as wasm,
without changing any trace. Two halves: the guest half is an overlay of two
standard-library files (`Write`, which is `stdoverlay.Write` of the set
`stdoverlay.Fastpath`); the host half is `SHA256.Block` and `CRC32Update`,
which `host/fastpath.go` exports as `mangosim.sha256_block` and
`mangosim.crc32_update` (`fastpath.go:1-35`, `host/fastpath.go:1-25`).

## Interface

- `Write(Options, out) (Build, error)`: the overlay for the toolchain `go`
  selects in `Options.Dir` (`fastpath.go:76`). `Options.HostMin` changes the
  size threshold (default 64 bytes, `hostMinLine`) for measuring only.
  `Files`, `Deps`, `File`, `Build` alias the `stdoverlay` types.
- `(*SHA256).Block(h, p)`: compression over the whole 64-byte blocks of `p`
  from state `h`; a trailing partial block is ignored, as in upstream
  `blockGeneric` (`native.go:49`).
- `CRC32Update(poly, crc, p) (crc, ok)`: `ok` is false for any poly but
  `IEEE` or `Castagnoli` (`native.go:21`).
- Callers: `host.Sim.installFastpath` (`host/fastpath.go`), `mangosim build -o`
  and `mangosim bench` (`cmd/mangosim/bench.go:447`).

## Invariants

1. **Bit-identical results.** The host functions compute the fixed functions,
   whichever of SHA-NI, AVX2 or generic code the CPU gives. Tests:
   `TestSHA256Block`, `TestCRC32Update` here; `TestFastpathSameResults`
   (host) compares native, no-overlay, overlay and all-calls-to-host builds.
2. **Same trace with and without the overlay.** `TestFastpathSameTraces`
   (host, scenario) and `hashcheck-fastpath.sh`; see the appendix.
3. **Pinned upstream.** Both replaced files (`Files`) and two relied-on files
   (`Deps`) are pinned by sha256; any other toolchain is refused with the Go
   version and file named, and nothing is built. Tests:
   `TestWriteRefusesUnpinned`, `TestBuildFastpathRefusesUnpinnedGo` (cmd/mangosim).
4. **Output is stable.** `TestFastpathUnchanged` pins `Write`'s output to
   `testdata/write.golden`; `TestOverlayFiles` checks the files written.
5. **A shadow GOROOT builds the same bytes** under `-trimpath`
   (`TestShadowGorootSameBytes`, `TestWriteShadow`).
6. **A bad pointer or length from the guest never reads or writes outside its
   memory**: the host function panics, the node traces `error` and
   `exit 255`, the run continues (`TestFastpathBadPointer`, host).

## Determinism and trace obligations

The host functions read only their arguments and guest memory: no clock, no
randomness, no per-run state (the `SHA256` scratch is overwritten in full on
every call, `native.go:34-37`). They never yield and cost no virtual time, so
the schedule stream and the sim clock are untouched. The overlay allocates
nothing, so GC timing is unchanged. A change that makes a result depend on
anything but its arguments, or charges time, changes every trace of a
fastpath guest and must fail `hashcheck-fastpath.sh` and
`TestFastpathSameTraces`. `GOFIPS140=<snapshot>` builds ignore the sha256
overlay (slower, not different); see the appendix.

## Non-goals

- Not a general host-call mechanism and not a place for impure fast paths
  (time, randomness, I/O).
- Other candidates were measured and not built; the appendix records them.
- Does not patch any Go release it has not been checked against.

## Covers

- `Write`, `Options`, `Files`, `Deps`, `File`, `Build`
- `SHA256`, `SHA256.Block`, `CRC32Update`, `IEEE`, `Castagnoli`

## Appendix: reference and measurements (formerly README.md)

`mangosim build -o g.wasm ./pkg` builds a guest with a `go build -overlay` of
two standard-library files, so the hot pure functions run natively in the host:

| replaced file | what changes | host import |
|---|---|---|
| `crypto/internal/fips140/sha256/sha256block_noasm.go` | `block()` sends inputs of 64 bytes or more (every whole block) to the host; under that it stays `blockGeneric` | `mangosim.sha256_block(h, p, n)` |
| `hash/crc32/crc32_otherarch.go` | IEEE and Castagnoli report an "arch" implementation, which is the host's `hash/crc32` for inputs of 64 bytes or more, and the upstream slicing-by-8 below that | `mangosim.crc32_update(poly, crc, p, n)` |

Everything that uses these gets the fast path too: `crypto/sha256`, SHA-224,
`crypto/hmac` over SHA-256, `crc32.ChecksumIEEE`, `crc32.Checksum` with
`MakeTable(Castagnoli)` or `IEEETable`, `crc32.New` and `crc32.NewIEEE`. Other
tables, such as Koopman, are unchanged.

## Why it is guest-invisible

- The results are bit-identical. SHA-256 compression and CRC-32 are fixed
  functions, and the host gives the same bits with SHA-NI, AVX2 or generic
  code. `TestFastpathSameResults` (host) compares the native output of
  `testguest` with the output of three guest builds: no overlay, the overlay,
  and the overlay with every call sent to the host. It covers every size
  around the thresholds, unaligned starts, chunked streams, continued CRCs,
  marshaled SHA state, HMAC and 1 MiB inputs.
- The host functions read only their arguments and guest memory. They read
  no clock, no random source and no per-run host state (the `SHA256` scratch
  is overwritten in full on every call). They never yield, and they take no
  virtual time.
- The guest's allocations are unchanged. The overlay allocates nothing, and
  crc32 builds the same slicing-by-8 tables once, as upstream does. GC timing,
  and so the goroutine interleaving, stays the same.
- Proof on traces: `hashcheck-fastpath.sh` (run on the build box,
  J=8) has kv 1-300, raft 1-60 (j=8) and raft 1-12 (j=1) `cmp`-equal for
  three setups: origin/main's host with its own guests, this host without the
  overlay, and this host with it. Raft seed 1 was `e1deb213…`, then CI's pin (WANT_SEED1 then), in
  all three (measured before #218 moved the guest). Since the arrival-time partition check, seed 1 is
  layout-sensitive under the strict disk model, so the pin moved to seed 109; since WP4 made ext4+linux
  the default, the pin is raft seed 415 (`PIN_SEED`, `WANT_PIN` `52210d74…` in ci.yml), which
  hashcheck-fastpath.sh checks in every build. `TestFastpathSameTraces` (host: kv, scenario: raft, with at least
  one host call per run) and `TestBuildFastpath` (cmd/mangosim) are the go test
  versions, which do not need CI.

## The GOMODCACHE caveat

The overlay mechanics described here (pins, the overlay JSON, the shadow
GOROOT) live in `stdoverlay`, which this package's `Write` calls with
the set `stdoverlay.Fastpath`; the two replacement sources are under
`stdoverlay/_overlay/fastpath/`. `TestFastpathUnchanged` pins `Write`'s output
to the bytes it produced before that move (`testdata/write.golden`).

The go command refuses an overlay of any file beneath GOMODCACHE, and a
toolchain that `GOTOOLCHAIN=auto` fetched lives there (a shared box does this; the benchmark box
and the build box have a GOROOT outside it). For such a toolchain `Write` builds
a shadow GOROOT under its output directory. The shadow is symlinks, except
for the real directories on the path to the two files. It runs that
toolchain's `go` with `GOROOT=<shadow> GOTOOLCHAIN=local`. With `-trimpath`,
the shadow GOROOT without the overlay builds the same bytes as the real one
(`TestShadowGorootSameBytes`).

`GOFIPS140=<snapshot>` builds take sha256 from the frozen FIPS module, not
GOROOT/src. The sha256 overlay then does not apply (it builds and is just
slower), and crc32 still applies. `mangosim build -o` reads the imports of the
wasm it built and reports only the paths that took effect (with a snapshot:
"with the host fast paths (crc32); sha256 not applied (GOFIPS140=v1.0.0)";
`TestBuildFastpathGOFIPS140Message`).

A Go release that edits any pinned upstream file is refused, with an error
naming the Go version and the file, and nothing is built
(`TestWriteRefusesUnpinned`, `TestBuildFastpathRefusesUnpinnedGo`). Four files
are pinned by sha256: the two replaced ones (`Files`), which are byte-identical
in go1.24.4, go1.27.0 and go1.27.3, and two that the overlay relies on without
replacing (`Deps`): `crypto/internal/fips140/sha256/sha256.go` (the host reads
and writes `Digest.h` as eight little-endian words through `unsafe.Pointer`, so
a change of its type would still compile) and `hash/crc32/crc32.go` (the
`archInit*`/`archUpdate*` hooks and the table names). Each of these has two
accepted hashes: go1.24.4, and go1.27.0 = go1.27.3. To support another Go
version, check both contracts by hand and add its hashes.

A guest that passes a pointer or length outside its linear memory (a bug in
mangosim or a corrupt guest) does not make the host read or write anything out of
range: the host function panics, wazero returns that as the guest's error, and
the node traces `error ...` and `exit 255` while the run continues
(`TestFastpathBadPointer`).

## Measurements

All numbers are from the benchmark box (i5-8500T, which has no SHA-NI, so native
sha256 is AVX2 at about 370 MB/s), measured with `~/bin/bench`: load under 1
at the start, `taskset -c 0-3`, go1.27.3, wazero 1.12. Each figure is the
best of 5 interleaved rounds. The artifacts were built on the build box with
`fastbench/artifacts.sh`.

### Per call, by input size (`fastbench off=tg-off on=tg-on all=tg-all native=tg-native`, load 0.93 → 1.40)

ns/op, and speedup of the default overlay (on) over no overlay (off):

| op | bytes | off | on | all (hostMin 1) | native | off/on |
|---|---|---|---|---|---|---|
| crc32c | 16 | 147 | 156 | 185 | 11 | 0.94x |
| crc32c | 32 | 183 | 186 | 191 | 12 | 0.98x |
| crc32c | 64 | 254 | 191 | 186 | 13 | 1.33x |
| crc32c | 256 | 653 | 205 | 198 | 27 | 3.18x |
| crc32c | 4096 | 8,839 | 348 | 342 | 172 | 25.4x |
| crc32c | 1 MiB | 2,163,973 | 45,089 | 45,217 | 45,858 | 48.0x |
| crc32ieee | 16 | 173 | 180 | 225 | 22 | 0.96x |
| crc32ieee | 32 | 206 | 212 | 235 | 30 | 0.97x |
| crc32ieee | 64 | 281 | 220 | 218 | 21 | 1.28x |
| crc32ieee | 1 MiB | 2,160,958 | 58,687 | 59,700 | 60,321 | 36.8x |
| sha256 | 16 | 2,966 | 2,117 | 2,131 | 274 | 1.40x |
| sha256 | 64 | 5,029 | 2,493 | 2,526 | 439 | 2.02x |
| sha256 | 1024 | 35,549 | 5,026 | 5,165 | 3,048 | 7.07x |
| sha256 | 1 MiB | 32,800,318 | 2,791,437 | 2,789,971 | 2,830,199 | 11.75x |

The full table is in the PR. **Host-call overhead** (callguest `hostcall`, a
`mangosim.crc32_update` call with 0 bytes) is **120 ns** per call. A native Go
call costs 3 ns. Every SHA-256 call hashes at least one 64-byte block, which
costs about 2.9 µs in the guest, so the host wins at every size and the
threshold is "any whole block". For CRC-32 the crossover is between 32 and
64 bytes: the host is 2-6% slower at 16-32 bytes and 1.3x faster at 64. The
threshold of 64 bytes is the first measured size at which the host wins.

### The CPU-bound bench row (`mangosim bench -only cpu`, kv guest, 200 MiB sha256)

Interleaved off/on/off/on, load 0.87-1.42:

| | native | sim, no overlay | sim, overlay | slowdown off → on |
|---|---|---|---|---|
| sha256 200 MiB | 569-580 ms | 6.62 s | 571 ms | 11.5x → **1.0x** (11.6x faster) |
| map 2M ops | 44-45 ms | 249 ms | 243 ms | unchanged (5.5x) |
| json 50k Marshal | 108-111 ms | 2.76 s | 2.68 s | unchanged (~25x) |

On a CPU with SHA-NI (the build box, a Ryzen 8845HS) native sha256 is about 4x
faster again, and so is the host path, so the off → on gain is larger there
(an earlier run measured the slowdown at 34.5x). Not re-measured on the build box: it is
not a quiet box.

### Raft and kv seeds/s

Measured on the benchmark box through the benchmark runner (load 0.89-1.10 at each start,
`taskset -c 0-3`, go1.27.3), j=1, interleaved off/on/off/on. The guests were
built on the build box with `fastbench/artifacts.sh` and run as
`mangosim bench -only raft,kv -j 1 -kv-seeds 150 -raft-seeds 12 -kv-wasm kv-$v.wasm -raft-wasm raft-$v.wasm`
(`off` is the plain build, `on` the `mangosim build` overlay; the header's
"imports in kv guest / raft guest" line shows false/false for off and
true/true for on). Seeds/s:

| round | raft off | raft on | kv off | kv on |
|---|---|---|---|---|
| 1 | 0.67 | 0.68 | 11.05 | 11.02 |
| 2 | 0.68 | 0.68 | 11.06 | 10.95 |

The raft guest makes about 100 crc32 host calls per run (store records of 64
bytes or more, about 25 KiB in total), and kv makes none outside `-mode cpu`.
A seeds/s change was therefore not expected, and the measurement shows none:
raft 0.67-0.68 off and 0.68 on, kv 11.05-11.06 off and 10.95-11.02 on (the
kv difference of up to 1% is inside the load noise of this box). The fast
path is for guests that hash or checksum bulk data, and it does not speed up
or slow down these two scenarios.

## Other candidates (measured, not implemented)

callguest, the same setup (load 0.87 → 1.74). ns/op, guest without the
overlay vs native:

| candidate | guest | native | slowdown | host fast path? |
|---|---|---|---|---|
| `crypto/hmac` + sha256, 1 KiB | 48,907 (13,874 with the overlay) | 3,997 | 12.2x → 3.5x | **already covered**: HMAC calls sha256's block. 1.4x at 16 B, 3.5x at 1 KiB, 11.8x at 1 MiB |
| `hash/fnv` 32a, 64 B | 228 | 55 | 4.1x | no. It runs about 1.6 ns/byte slower than native, so a 120 ns call pays only above about 80 bytes, and FNV inputs are usually short keys. Gain under 2.3x even at 1 MiB |
| `hash/fnv` 32a, 1 MiB | 2.92 ms | 1.28 ms | 2.3x | (see above) |
| `encoding/json` Marshal, small map | 48,576 | 2,309 | 21x | no, as a pure function. Marshal walks guest Go values by reflection, and the host cannot read Go's type layout. Only byte-to-byte helpers (`Valid`, `Compact`, `Indent`, `HTMLEscape`) could move, and the profile shows none of them |
| go-msgpack encode, raft AppendEntries (4 × 100 B) | 43,303 | 2,754 | 15.7x | no, as a host import, for the same reason as JSON: reflection over guest objects. Per-call work is 43-81 µs against 120 ns of call overhead, so the overhead is not the obstacle. The lever is guest-side: generated (codecgen) or hand-written encoders for raft's RPC types. The bytes would be identical, so it is worth a P-item if msgpack stays at about 14% of raft guest CPU |
| go-msgpack decode, same | 80,770 | 4,769 | 17x | (see above) |
| `copy` (memmove), 1 KiB / 1 MiB | 50 ns / 50.7 µs | 17 ns / 65.4 µs | 2.9x / 0.8x | no. The Go wasm runtime's memmove and memclr are already single `memory.copy` and `memory.fill` instructions, which wazero compiles to native bulk operations. Large copies are at native speed, and small ones are call overhead that a 120 ns host call would make worse |
| `clear` (memclr), 1 KiB / 1 MiB | 93 ns / 33.7 µs | 12 ns / 24.5 µs | 7.8x / 1.4x | (see above) |

The fnv1a32 row is 1.2x faster in the overlay build, although the overlay
does not touch fnv. This is code layout (a different wasm), and it shows how
large the layout noise is in these microbenchmarks.
