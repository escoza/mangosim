# pre-flip replay fixtures (WP4 PR0)

`execfsync.txt` and `execnone.txt` were recorded
on mangosim at `b2a99bc3` (the WP4 branch; the simulator code is main's) with
**no `-fs` / `-fsyncerr`**; `exec.txt` at `b7fac278` (re-recorded in round 2: its mount hash pins the
faults package directory, which gained the fsync-model probe) and
`nats.trace.gz` at `8e9458ba` (round 0, unchanged since). `raft.txt` and
`fork.txt` were last re-recorded in the streams PR 4 (stream layout 3: the per-operation network
coins draw from their own streams). Re-run through the commands below at layout 3 (job
streams4-c1-pf), both bodies are byte for byte unchanged (`trace_sha256` `2c1f0ea3…` and
`f41edc5e…`), seed 24 is still the first seed tried on which each half diverges alone (body lines
1233 and 1993, the same lines as below), branch 112 is still the first that DIFFERS under each
leaked half (`631c6cbe…` and `665c9223…`), and only the headers' `streams` (2 to 3) and `host`
fields changed. Before that, the streams PR 3 re-recorded them (stream layout 2: the fault plan draws from its own
streams, so seed 14's plan and its branch 114 changed). Same commands, same toolchain (go 1.27.3), the pin
stripped the same way. Seeds were tried in the order 24, 23, then 25 and up: seed 24 is the first on which
each half of the flip diverges alone, so `raft.txt` is seed 24; branch seeds 102..125 were tried in order
and 112 is the first whose fork replay DIFFERS under each half leaked alone, so `fork.txt` is branch 112.
The headers now carry `"version":2,"streams":3`. Both runs still acknowledge no op (`ok_w=0 ok_r=0`),
so their replays stay inconclusive. In the same PR the three exec fixtures' headers went from
`"streams":2` to `"streams":3` and nothing else, as the streams PR 3 bumped them to 2: the exec tests
re-pin the header to this tree's own build and drive the real re-run path, never a byte-identical body
replay (Notes below), and their bodies and `trace_sha256` are unchanged. The net-gaps DNS PR re-pinned
the three exec fixtures' `mount_sha256` the same way: the snapshot every `mangosim exec` mount now
carries an `/etc/nsswitch.conf` and an `/etc/hosts` that names the guest, so the recorded hashes no
longer matched what `loadExecRun` computes for the unchanged fixture directories; the bodies and every
other header field are unchanged. Before that, they were re-recorded in the codes-1128 PR (#1599), which rewords strings in the raft
guest's main package (the `-getput` flag's help text in `raftguest/main.go`, so the moved bytes
reach the wasm): the guest's `guest_sha256` moved from
`f4acf807…` to `a7495e33…` with no change in behaviour. Same commands, same toolchain (go 1.27.3),
the pin stripped the same way (from the fork's `args` too, which record `-fsyncerr posix -fs posix`);
both bodies are byte for byte unchanged, `trace_sha256` included (`raft.txt` `87d46c2d…`, `fork.txt`
`f1220b5a…`, old and new), and only the headers' `guest_sha256` and `host` fields changed; both
single-half divergences below still sit at body lines 25 and 3958. Before that, they
were re-recorded in the E6b export scrub, which edits only a comment in
`raftguest/storefault.go` (the raft guest's main package, so the moved bytes reach the wasm): the
guest's `guest_sha256` moved from `ace9d1a1…` (recorded by refactor step 18 P2, #1423) to
`f4acf807…` with no change in behaviour. Same commands, same toolchain, the pin stripped the same
way; both bodies are byte for byte unchanged, `trace_sha256` included (`raft.txt` `87d46c2d…`,
`fork.txt` `f1220b5a…`, old and new), and only the headers' `guest_sha256` and `host` fields
changed; both single-half divergences below still sit at body lines 25 and 3958. Before that, they
were re-recorded in refactor step 18 P1 (the server_x2 fork merged into
`raftguest/server.go`, the unused guest flags removed): the guest's `guest_sha256` moved from
`cdd07ca1…` to `54939650…`. Same commands, same toolchain, the pin stripped the same way; `fork.txt`'s
body is byte for byte unchanged, and `raft.txt`'s body differs only in 4 lines of a guest panic stack
(argument words and `server.go`/`main.go` line numbers), so its `trace_sha256` moved; both single-half
divergences below still sit at body lines 25 and 3958. In P1's unit-gate fix round they were
re-recorded once more (same commands, same toolchain, the pin stripped the same way): moving the file
store's options into `fileStoreOptions` in `raftguest/server.go` moved `guest_sha256` from
`5493965000a9…` to `3d2aab31b2e8…` with no change in behaviour. `fork.txt`'s body is byte for byte
identical; `raft.txt`'s body changed only in three guest panic-stack lines (body lines 3924, 3926 and
3927: the `NewRaft`/`runServer` argument words and `server.go:255` → `server.go:262`, code moved in
`raftguest/server.go`), so its `trace_sha256` moved from `a2b69197…` to `be2e9780…`; both single-half
divergences below still sit at body lines 25 and 3958. Before that, they were re-recorded in the
stable-set PR #1352: it adds doc
comments to `simnet/udp_wasip1.go`, which is linked into the raft guest, and
the moved line numbers moved the guest's `guest_sha256` from `1f2732ab…` to
`cdd07ca1…` with no change in behaviour. That re-record (same commands, same
toolchain, the pin stripped the same way) left both trace bodies byte for
byte identical, `trace_sha256` included; only the header's `guest_sha256`
and `host` fields changed. Before that, the `raftguest/store` fsync-error PR
(#1193) re-recorded them: its change to `raftguest/store/store.go` moved the
raft guest's `guest_sha256` to `1f2732ab…`, so the old fixtures matched no
build of the new tree (before that, the Go 1.26 go-line PR #975 round 5 re-recorded them for
`go.mod`'s `go 1.26.0` line, which changes the guest's buildinfo, and
the storeleak PR's round 2 for its `raftguest/store` compaction fix). On the
new store `-fsyncerr linux` alone no longer diverges on seed 2 or on its
branch 102, so the seed moved to 14 and the branch seed to 114 (below). They
were recorded with the strict
model pinned explicitly (`-fs posix -fsyncerr posix`, per Re-recording below
— the flip has landed, so the default no longer is strict), then the pin
stripped from the recorded `args` and the `disk` header field (the fork
writer now records both), keeping the pre-flip shape. All were recorded
under the strict model (`disk.FSPosix` + `disk.FsyncErrPosix`). They are the oracles
for the WP4 disk-model flip: every replay site must keep replaying them
**byte for byte** after the default changes, through the absent-model-means-
strict rule. The flip has two halves — the `-fs` filesystem profile and the
`-fsyncerr` failed-fsync model — and a leak of **either half alone** into a
pre-flip trace must fail a test at every replay site. The replay tests live
in `cmd/mangosim/replay_preflip_test.go` (raft, `-from`, fork, exec replay, the
armless exec run, exec shrink), `internal/raftcmd/preflip_test.go` (raftsim
-replay) and `adapters/nats/cmd/natsim/preflip_test.go` (the `-plan` replay
parse). All runs ran on the build box, `GOMAXPROCS` at box default, go
1.27.3, `GOOS=wasip1 GOARCH=wasm` builds with `-trimpath -buildvcs=false`
(so `guest_sha256` is checkout-independent; a different Go toolchain
re-records).

| fixture | size (B) | recorded by | covered replay sites |
|---|---|---|---|
| `raft.txt` | 415,974 | `raftsim -wasm raft.wasm -seed 24 -stop 12s -faults 10 -eio 0.25 -restart-on-exit -mix powerall=3,kill=3 -fs posix -fsyncerr posix -trace raft.txt` (the streams PR 3 re-record, the pin stripped from the header afterwards; seed 24 is the first of the seeds tried, 24 then 23 then 25 and up, on which **each half of the flip diverges alone**: appending `-fs ext4` alone changes the strict run's body line 1233, `3.849366731 n0.2  disk crash: sectors kept 0/0, journal ops kept 2/2, files 0` → the same line with ` profile=ordered fs=ext4` appended; appending `-fsyncerr linux` alone changes the crash line at body line 1993, `5.043380032 n0.4  disk crash: sectors kept 0/1, journal ops kept 0/0, files 1` → `sectors kept 0/0`: posix still counts the failed fsync's dirty sector at the power loss and linux's failed writeback dropped it) | `internal/raftcmd/raftcmd.go` (ParseTraceFile) and its trace-args parsing; `cmd/mangosim/replay.go:145` and `:282` (mangosim replay); `cmd/mangosim/replay_fork.go:53` (`-from` resume) |
| `fork.txt` | 414,666 | `mangosim replay -wasm raft.wasm -from raft.txt -at 2s -branch 112:112 -out forks` (writes `fork-24-2s-112.trace` as `fork.txt`, derived from the re-recorded `raft.txt` and stripped with it — the fork writer records the model in its `args` and a `disk` field; branch seeds 102..125 were tried in order: 102..111 DIFFER under `-fs ext4` alone but not under `-fsyncerr linux` alone, and 112 is the first that DIFFERS under each; replaying the fork with either half leaked into its header args DIFFERS: trace hash `631c6cbe…` under `-fs ext4` alone and `665c9223…` under `-fsyncerr linux` alone, against the recorded `f41edc5e…` — the fork re-seeds, so each branch seed has its own sensitivity) | the fork branch of `cmd/mangosim/replay.go:145` → `replayForkTrace` (`cmd/mangosim/replay_fork.go:347`) |
| `execfsync.txt` | 2,126 | in `cmd/mangosim/testdata/exec/faults`: `MANGOSIM_FAULTS=disk MANGOSIM_FAULT_RATE=8 MANGOSIM_SEEDS=1:12 GOOS=wasip1 GOARCH=wasm go test -exec '<abs>/mangosim exec' -run '^TestFsyncErrModel$' ./...`; seed **2**'s `trace.txt`. The guest test (`TestFsyncErrModel`, disk_test.go) retries fsyncs that fail by an injected EIO and then fsyncs the same file through a second descriptor: under `FsyncErrPosix` the second fsync fails only by its own draw (the recorded failure, after N failed fsyncs), under `FsyncErrLinux` it reports the pending writeback error (`EIO (pending errseq)` in the trace), so the fixture feels a leak of the failed-fsync half, and `Result.DiskModel` feels an FS-profile leak on the run's `host.Config.Disk` | `cmd/mangosim/exec_shrink.go:52` (`loadExecRun`) and the re-run `execRun.run` (`exec_shrink.go:126`) via `replayExec` (`exec_report.go:281`) and `shrinkExecCmd` |
| `execnone.txt` | 1,480 | in `cmd/mangosim/testdata/exec/classify`: `MANGOSIM_FAULTS=none MANGOSIM_SEEDS=1:1 GOOS=wasip1 GOARCH=wasm go test -exec '<abs>/mangosim exec' -run '^TestFail$' ./...`; seed **1**'s `trace.txt` (the deliberate failure: a none-profile run is always non-pass, so it is the one shape of armless trace `mangosim exec` records) | the armless branch of `execRun.run` (`faults == "none"`: no arm, the run's whole model is `host.Config.Disk`) |
| `exec.txt` | 1,896 | in `cmd/mangosim/testdata/exec/faults`: `MANGOSIM_FAULTS=disk MANGOSIM_SEEDS=1:6 GOOS=wasip1 GOARCH=wasm go test -exec '<abs>/mangosim exec' -run '^TestWriteFsyncRead$' ./...`; seed **3**'s `trace.txt` (a fault-fail under the header's own 1-fault plan) | `loadExecRun` via `shrinkExecCmd` (`exec_shrink.go:197`), for the shrink's own refusals and the header/plan load |
| `nats.trace.gz` | gz of the natsim body | in `adapters/nats`: `./build.sh` (nats-server v2.15.2 wasm), then `go build -o natsim ./cmd/natsim` and `natsim -wasm nats-v2.15.2.wasm -seeds 1:1 -stop 20s -trace nats-body.txt`; the file here is that **body** wrapped in a header by hand (natsim `-trace` writes the body only, like `writeTraces`; the header carries `guest_sha256` of the wasm, `seed 1` and the args `["-faults","4","-sync","always","-stop","20s"]`, exactly `scenario.OptionArgs`). The test builds the `host.Plan` (the recorded seed and args) the `-plan` path replays from | `adapters/nats/cmd/natsim` `-plan` arg seeding (`parseArgs`, main.go:75) — parse-only |

## What each half of the flip does to these fixtures

- **The `-fs` half (filesystem profile).** `raft.txt` diverges under
  `-fs ext4` alone (RAFT_FS_DIFF): the first changed body line (1233) is a
  power-loss crash line, which names the ext4 profile (`profile=ordered fs=ext4`). The exec re-runs feel it through
  `Result.DiskModel`: `host.Run` builds the disks from `host.Config.Disk`,
  and `disk.(*FS).SetMode` (disk/fault.go `SetMode`, the arm's window switch) copies
  the error/latency knobs and the failed-fsync model but **never `FS`**, so
  the FS profile of an exec run lives on the config alone — which is why the
  exec tests assert on the run's reported model, not on a re-derived arm.
- **The `-fsyncerr` half (failed-fsync model).** `raft.txt` diverges under
  `-fsyncerr linux` alone: the file store is poisoned by a failed fsync (it
  fail-stops by design, store.go: "written after a failed fsync could be
  made durable by a later fsync while the failed record's pages were
  dropped"), so no later fsync cleans the file — posix keeps the failed
  fsync's dirty sectors, linux's failWriteback drops them, and the next
  power loss of that node traces a different `disk crash: sectors kept`
  line (body line 1993). The same holds inside the fork's branch (branch
  seed 112). `execfsync.txt` feels it through the pending-errseq trace line
  (second descriptor, opened before the failure) and `nats.trace.gz` through
  the `-plan` parse (the recorded args carry no model flags, so the parse is
  strict only through the absent-means-strict seeding the flip adds).

## Re-recording (read fully before re-recording anything)

The fixtures are pre-flip oracles: they must record the **strict** model. At
today's main that is the default; **after PR2/PR3/PR5/PR6 (the flip), it no
longer is**, so a plain re-record would silently produce ext4+linux
fixtures that replay identically under any leak and guard nothing. After the
flip, re-record each trace with the strict model pinned explicitly and then
strip the pin from the recorded args, so the fixture keeps the pre-flip
shape (no `-fs`/`-fsyncerr` in its header, no `disk` header field):

- raft/fork: `raftsim ... -fs posix -fsyncerr posix -trace raft.txt` (the
  full command above plus the two flags), then rewrite the trace header's
  `args` without the two flags (`host.Header` JSON, one line; the recorded
  args already carry `-mix powerall=3,kill=3` and `-restart-on-exit`) and
  re-derive `fork.txt` from it the same way;
- execfsync/execnone/exec: prefix the recording with PR6's explicit strict
  selection (whatever env or flag it lands for `mangosim exec`) so the traces
  record posix+posix, and strip the selection from the recorded args;
- nats: `natsim ... -fs posix -fsyncerr posix -trace nats-body.txt`.

If a host change moves a trace and the strict pin cannot be expressed yet
(before PR6 lands its strict selection), **do not re-record**: fix the host
change's determinism instead. A re-recorded fixture must keep every test's
assertion unchanged (including `TestPreflipReplayExec`'s failed-fsync count
and `raft.txt`'s two single-half divergences — re-derive both quotes above).
A Go toolchain bump re-records all of them.

## Notes and departures from the plan

- `nats.txt` is `nats.trace.gz`: the existing convention for committed nats
  traces is gzip (`adapters/nats/testdata/*.trace.gz`), and the raw body is
  over 100 KB. The others stay plain `.txt`.
- The exec fixtures are **failing** runs on purpose: `mangosim exec` records a
  trace only for a non-pass (test, seed), and `execnone.txt` is a none-run
  at all only because `classify`'s `TestFail` fails without faults.
- The exec fixtures' recording `go test` binaries were built **without**
  `-trimpath` (only the side builds were), so their `guest_sha256` pins the
  recording box's absolute paths and **no checkout rebuilds them, on any
  box**: the exec tests therefore re-pin the header to this tree's own
  `-trimpath` build of the fixture's stdlib-only module and drive the real
  re-run path (`loadExecRun` + `execRun.run`), asserting the model, the
  failure mode and the shrink refusals — not a byte-identical body replay,
  which needs the recording's exact binary.
- `sim/sim.go` (`replayStatus`, the `MANGOSIM_REPLAY` site) has no fixture: a
  `sim:` trace is only written by a violating `sim.Run` sweep, and replaying
  one re-runs a whole scenario package through `go test`, so no committed
  fixture can drive it through an existing entry point without pinning an
  example package's guest bytes; its options come from the `sim.Scenario`
  struct, not from the header, so the flip cannot change it silently.
