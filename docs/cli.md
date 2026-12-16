# The mangosim command line

`mangosim` is one binary with a subcommand for each job. `mangosim help` lists the stable subcommands; `mangosim help -all` adds the experimental ones and the flags of the no-command mode. This page lists every subcommand in the order `mangosim help -all` prints them, with what it does and what its flags mean. Each command's own `-h` text is the final word on a flag; this page repeats the short form. `-h` exits 0 at the top level (`mangosim -h`, `mangosim --help` and `mangosim help`); a subcommand's `-h` prints its usage on stderr and exits 2, except `exec`, `raftsim`, `targets` and `version`, which exit 0 (`exec` prints its help on stdout).

For the common work you need only four commands: `mangosim test` or `go test -exec 'mangosim exec'` to run tests, `mangosim replay` to replay a failing run, `mangosim view` to look at its trace, and `mangosim build` when a guest will not compile. The rest drive the built-in raft target and the continuous run.

Run with no command, `mangosim` runs the 3-node kv spike guest under the host: `mangosim -wasm guest.wasm -seed 7 -trace t.txt` runs once and writes the trace, and `mangosim -wasm guest.wasm -sweep 200 [-fixed]` runs seeds 1 to 200 and reports divergences. It exits 0 when it ran (a divergence is reported, not judged) and 2 when it could not run or a host bound, the `-mem` cap, ended a guest of the one run; a `-sweep` whose seeds the cap ended still exits 0 and lists them as inconclusive on stderr (`memory cap: seeds=K [..]`), as `mangosim raftsim -sweep` does. That mode has no section here.

## mangosim test

Runs the `sim.Run` tests of your packages as a seed sweep: each test runs once per seed in the range, and the output is a summary, the fault coverage and a replay command for each failing seed. Reports and traces go under `-out`. The module's own `mangosim-out` (the default) gets a `.gitignore` of the single line `*` when it has none, so it stays out of `git status`; a directory you name with `-out` is left alone. [writing-tests.md](writing-tests.md) says how to write such a test.

```text
usage: mangosim test [packages] [-seeds a:b] [-j N] [-out DIR] [-cache DIR] [-run RE] [-timeout D] [-v] [-allow-udp]   (packages default ./...)
```

Flags:

- `-allow-udp`: experimental: run guests whose own code calls UDP APIs (net.ListenUDP and friends reach no other node: total packet loss; simnet.ListenPacket is the simulated UDP)
- `-cache string`: persistent wazero compile cache dir (default `<user cache dir>`/mangosim/wazero; "off" for none)
- `-j int`: parallel runs (default min(NCPU, 4))
- `-out string`: output directory (default "mangosim-out")
- `-run string`: only tests matching this regexp (go test -run)
- `-seeds string`: seed range a:b (inclusive) (default "1:100")
- `-timeout string`: go test -timeout (0 = none; a big sweep outlives go test's 10m default) (default "0")
- `-v`: verbose: pass `-v` to go test, so passing tests are listed too.

## mangosim exec

Runs a wasip1 `go test` binary under the deterministic host: each test runs in its own guest instance once per seed, with virtual time and seeded scheduling. `go test` calls it as its `-exec` program. It prints the test output in the layout `go test -v` prints, and the test2json frames only under `go test -json`. [exec.md](exec.md) is the full reference: every setting, the output, the classes, the exit codes and the guarantees.

```text
usage: mangosim exec <test.wasm> [-test.* flags]

GOOS=wasip1 GOARCH=wasm go test -exec 'mangosim exec' ./...
```

Exit codes: see [exec.md](exec.md#exit-codes).

Go flags: `mangosim exec` has none of its own. It passes `-test.*` flags to the test binary.

Environment variables: every option is one, since `go test` passes no arguments of its own. The stable ones are in [the settings table](exec.md#the-settings-you-will-use), the experimental ones in [experimental settings](exec.md#experimental-settings), and the full text of each in `mangosim exec -h`.

## mangosim env

Prints the shell lines that make the stock `go` command build with mangosim's standard-library overlays. Use it as `eval "$(mangosim env)" && go test -timeout 0 -exec 'mangosim exec' ./...`. In a `go.work` workspace, when the module builds the same without the workspace, `mangosim env` sets the `go.work` aside by exporting `GOWORK=off` (and notes this on stderr) so compat overlays apply; otherwise it applies no compat overlay and says why on stderr.

```text
usage: mangosim env [-std fastpath,net,exec,syscall,cleanup] [-dir D] [-compat all|none] [-modfile F]   (then: eval "$(mangosim env)" && go test -timeout 0 -exec 'mangosim exec' ./...)
```

The sets are `fastpath` (sha256 and crc32 on the host), `net` (net.Listen and net.Dial TCP through the simulated network), `exec` (os/exec runs child guests), `syscall` (syscall.Flock and the Unix names wasip1 lacks), `cleanup` (the testing package's t.TempDir RemoveAll holds the faults off) and `sched` (seeded goroutine run order; not in the default). `none` means no overlay.

Flags:

- `-compat string`: experimental: module compat overlay: all (every patched module of the build list) or none (default "all")
- `-dir string`: write the overlay here (default: `<user cache dir>`/mangosim/std-`<key>`, the key covering the toolchain and the sets)
- `-modfile string`: experimental: base modfile of the compat overlay (default: GOFLAGS' -modfile, else go.mod)
- `-std string`: standard-library overlay sets (comma-separated; none for no overlay) (default "fastpath,net,exec,syscall,cleanup")

## mangosim replay

Replays a failing trace byte for byte, for a raft trace or a `sim.Run` trace, and checks that the run did the same thing. With `-from` it resumes a raft trace from a mid-run state, and with `-branch` it forks that state under new seeds. Exit codes 0 to 3 are in [troubleshooting.md](troubleshooting.md#a-replay-is-refused).

Given a report bundle directory (written by `mangosim report`), it replays the bundle's own trace, test binary and time zone database. It refuses the bundle (exit 2) when a file is not a regular file (a link, a FIFO, a device or a directory), is over its cap (`run.json` 16 MiB, `trace.txt` and `test.wasm` 1 GiB, `zoneinfo` 256 MiB), or has a sha256 other than the one the trace header records (`trace_sha256` for the body of `trace.txt`, `guest_sha256` for `test.wasm`, `zoneinfo_sha256` for `zoneinfo`). A bundle or trace inside the package directory it replays from is refused (exit 2, `it is inside the package directory`): `mangosim exec` copies that directory onto the simulated disk, so the bundle's own files change the mount. Move it outside, or under a `mangosim-out` directory.

An exec trace or bundle finds its package directory in the recorded location, then at the recorded module-relative path in the module around the working directory and the one around the trace file; `-dir DIR` names it instead, alone, and it is accepted only when its mount hashes to the trace's. With `-dir`, a replay works from any working directory.

When no test binary has an exec trace's `guest_sha256` — the out directory's copy and the recorded path are both gone — the replay, `mangosim shrink -exec` and `mangosim report` build the binary again instead of refusing: they run `go test -count=1 -vet=off -exec '<mangosim> exec-copy' .` in each package directory above that exists, under the environment `mangosim env` leaves in force there (or, with none, what `mangosim env` computes by default (with the `sched` set, or without the compat overlays, when the trace records that)), and take the bytes only when their sha256 is the trace's `guest_sha256`. A match prints one line on stderr (`rebuilt the test binary from <dir>: its sha256 matches the trace`) and the command then goes on exactly as with the saved binary; every build that does not match, or fails, is one entry of the refusal's tried list (exit 2, [troubleshooting](troubleshooting.md#a-replay-is-refused)), and a rebuilt binary whose sha256 differs names what to check: the trace's commit, the Go version, the `-std` list of `mangosim env`, a recording made from a `go test -c` binary, and the build flags — a recording made with `-tags` or other flags rebuilds to the same bytes only with those flags in `GOFLAGS`, as `eval "$(mangosim env)"` keeps them. `-no-build` turns the rebuild off and refuses as before it existed.

```text
usage: mangosim replay [-wasm raft.wasm] [-dir DIR] [-no-build] [-cache DIR] [-no-relax-check] [-strict-host] [-keep-disk DIR [-keep-disk-max-mb N]] <trace>
       mangosim replay [-wasm raft.wasm] -from <trace> -at D [-sched] [-stop D]
       mangosim replay [-wasm raft.wasm] -from <trace> -at D -branch A:B -out DIR [-rate]
       mangosim replay [-strict-host] [-dir DIR] [-keep-disk DIR [-keep-disk-max-mb N]] <bundle-dir>   (experimental: a report bundle; without -dir, from a checkout of its commit)
```

Flags:

- `-wasm FILE`: the guest module (default: `raft.wasm` near the trace, in the working directory, or `/raft.wasm`).
- `-dir DIR`: experimental: the package directory to mount, for a `mangosim exec` trace or a report bundle (default: the recorded directory, then the module around the working directory or the trace). Given, it is the only candidate, and a directory whose mount sha256 differs from the trace's is refused (exit 2).
- `-cache DIR`: persistent wazero compilation cache directory.
- `-no-build`: experimental: do not rebuild the test binary of an exec trace when no candidate has the trace's `guest_sha256` (refuse as before the rebuild existed).
- `-no-relax-check`: experimental: do not replay a violating raft trace with the realistic torn rule (`-tornprofile ordered` in place of `posix`) to tag it survives, strict-only or n/a.
- `-strict-host`: refuse a trace or report bundle written by a different or unverifiable host build or Go toolchain (exit 2), instead of replaying with a warning. For `mangosim exec` traces and report bundles, a different release or Go toolchain is always refused; `-strict-host` also refuses an unverifiable host (`exe:...` binary digest or `unknown`).
- `-keep-disk DIR`: experimental: write the replayed seed's surviving files to `DIR` (it must not exist, or be empty): one directory per power loss and one at the end of the run, and `MANIFEST.json` last. It takes a raft trace, a `mangosim exec` trace, a report bundle or a `sim.Run` trace. A `sim.Run` trace replays in its `go test` run, which writes the tree (its `sim` package reads `MANGOSIM_KEEP_DISK`); when that run reports an identical replay but wrote no `MANIFEST.json` of this trace, as a module whose `sim` package predates the setting does, the replay exits 2. It refuses a fork trace, `-from` and `-branch` (a resumed or forked run is not the seed's own). Exit 2 when the tree could not be written, whatever the replay's code was.
- `-keep-disk-max-mb N`: experimental: with `-keep-disk`: the most MiB the tree may take (default 1024). A tree over it is an error, exit 2, and has no `MANIFEST.json`.
- `-from FILE`: experimental: resume the raft trace FILE from a mid-run state: run its seed to `-at`, snapshot, and check that the resumed run reproduces the rest of the trace.
- `-at DURATION`: experimental: with `-from`, the branch point in virtual time: the first scheduler point at or after it with every node booted and none in an fsync or spin wait. A wait moves the point (noted once on stderr); a move of more than 1 s is refused (exit 2) naming the point to ask for instead.
- `-sched`: experimental: with `-from`, trace scheduler steps in the resumed part only.
- `-stop DURATION`: experimental: with `-from`, stop the resumed part at this virtual time.
- `-branch A:B`: experimental: with `-from`, fork the seeds A to B from the branch point, each re-seeded, and write each as a fork trace in `-out`. Forks are not seeds.
- `-out DIR`: experimental: with `-from -branch`, the directory for the fork traces.
- `-rate`: experimental: with `-from -branch`, print the snapshot cost and the fork rate.

## mangosim view

Renders a trace as one self-contained HTML file.

```text
usage: mangosim view [-o out.html] trace.txt
```

Flags:

- `-o FILE`: the output file (default: the trace path with `.html`).

If a `faults.json` sits beside the trace (a sweep writes one for each failing seed), the page also shows the violations the run recorded, each as a hit marked `run` next to the viewer's own, and the faults before each hit. A `faults.json` that is not a run record, or whose seed differs from the trace header's, is an error (exit 1, no page). A fault plan under that name is shown as a plan and never as a verdict.

## mangosim build

Builds a package (default `./...`) for `GOOS=wasip1 GOARCH=wasm`, the guest target. When the build fails it lists every failing package with its class and a fix. Exit codes 0 to 2 are in [troubleshooting.md](troubleshooting.md#the-guest-does-not-build-for-wasip1).

```text
usage: mangosim build [-v] [-o out.wasm [-std fastpath,net,exec,syscall,cleanup|none] [-fastpath=false]] [-modfile f] [-tags t] [-compat=false] [packages]  (default ./...)
       mangosim build -overlay DIR
```

Flags:

- `-v`: add the raw `go build` output at the end.
- `-o FILE`: build the guest and write it to FILE.
- `-std SETS`: with `-o`, the standard-library overlay sets, comma-separated (see `mangosim env`; `none` for no overlay).
- `-fastpath`: experimental: with `-o`, `-fastpath=false` is the same as dropping `fastpath` from `-std`.
- `-modfile FILE`: experimental: the same as `go build -modfile`.
- `-tags TAGS`: the same as `go build -tags`.
- `-compat`: experimental: `-compat=false` does not apply the dependency overlays of the compat module to the build.
- `-overlay DIR`: experimental: write the fast-path overlay to DIR, print how to use it, and exit.

## mangosim check (experimental)

The build pre-flight. Builds the test binaries of the packages (default `./...`) for `GOOS=wasip1 GOARCH=wasm` with the environment `mangosim env` prints for the directory, so a `go test -exec 'mangosim exec'` in the same shell reuses the build. Only when that fails does it build them natively as well. Exit 0 builds, 1 every failure is a compile error that fails natively too at the same file:line and message, a go vet finding or a pattern not found, 3 a mangosim limit (no native error with its message at its file:line), even beside a 1, 2 mangosim could not tell; 2 wins over 3; the cases are in [compatibility.md](compatibility.md#when-the-build-fails).

```text
usage: mangosim check [-v] [-x] [-tags t] [-modfile f] [packages]  (default ./...)
```

Flags:

- `-v`: also print the grouped diagnosis and the raw output of both builds.
- `-x`: print the environment (as `mangosim env` prints it) and the go commands on stderr before running them.
- `-tags TAGS`: the build tags of both builds, comma-separated (the same as `go test -tags`).
- `-modfile FILE`: the `go.mod` of both builds (the same as `go test -modfile`), and the base of the compat overlay.

## mangosim report (experimental)

Replays one failing `mangosim exec` trace and, when the failure reproduces, writes a report bundle: a directory with the run's document (`run.json`), the trace with its host paths blanked, the test binary and, when the run mounted one, its time zone database. The test binary must be built with `-trimpath` (under `eval "$(mangosim env)"`). When the recorded test binary is gone, the report takes a rebuilt one instead (the replay's rebuild, whose sha256 must be the trace's `guest_sha256`); `-no-build` refuses as before the rebuild existed. The repository URL and commit come from git in the package directory. Exit 0 wrote the bundle, 2 refused, 3 the run passes now (the failure did not reproduce), else the replay's code; only exit 0 writes a bundle. A trailing slash on `-o` is ignored. An `-o` inside the package directory (outside its `mangosim-out` directories, symlinks resolved) is refused with exit 2 before anything is written: `mangosim exec` copies that directory onto the simulated disk, so the bundle would change the mount and its replay would be refused.

With `-by-class` there is no replay and nothing is written: the command reads the report a `mangosim exec` run wrote instead — `report.json`, or the exec out directory holding it — and prints that run's failures by class and reason ([the summary](exec.md#report--by-class)): one block per seed class of every test that is not `stable-pass`, the class with the most seeds first, each with its first 10 seeds and a replay command. Exit 0 read and printed the report, 2 otherwise; it takes no `-o`, `-repo`, `-commit` or `-analysis`.

```text
usage: mangosim report [-o DIR] [-repo URL] [-commit SHA] [-analysis FILE] TRACE
       mangosim report -by-class REPORT
```

Flags:

- `-o string`: bundle directory to create (default: `report` beside the trace); must not exist or be empty
- `-repo string`: repository URL of the project (default: `git remote get-url origin` in the package directory)
- `-commit string`: 40-hex commit of the project (default: `git rev-parse HEAD` in the package directory)
- `-no-build`: experimental: do not rebuild the test binary when the recorded one is gone (refuse as before the rebuild existed)
- `-analysis string`: file holding an AI-drafted analysis, shown as plain text in the report (at most 64 KiB); it becomes the page's last section, under a fixed label. The file must hold a visible character and be valid UTF-8; the flag given with no file is refused. At most 64 KiB and one byte of the file are read, so a file over the limit (or one with no end, such as `/dev/zero`) is refused without being read whole
- `-by-class`: print the recorded exec run's failures by class and reason, one block per class, largest first, and write nothing; the argument is `report.json`, or the exec out directory holding it

## mangosim serve (experimental)

Serves a report bundle (written by `mangosim report`) on a loopback address: the report page, complete without JavaScript, at `/`; the page the browser draws at `/client.html`; and the bundle's files. It prints the address; Ctrl-C stops it. Only a loopback IP is accepted as `-addr` (exit 2 otherwise), and a request whose `Host` is not the listen address is refused. `-export OUT` writes the same answers as files instead: a static site that is still a bundle. The bundle is checked first (its files' hashes, the document against the trace header, the format); a refused bundle is exit 2 before listening or writing. A file replaced or edited after the server starts is refused at answer time (500, or exit 2 for `-export`) instead of served. Exit 0 served or wrote it, 2 refused.

```text
usage: mangosim serve [-addr HOST:PORT] DIR
       mangosim serve -export OUT DIR
```

Flags:

- `-addr string`: loopback address to listen on (127.0.0.1 or ::1; port 0 picks one) (default `127.0.0.1:0`)
- `-export string`: write what the server would answer, one file per path, into this new directory instead of serving; must not exist or be empty

## mangosim shrink (experimental)

Shrinks a failing raft seed, or a fault plan given with `-plan`, to a minimal fault plan that still fails with the same class. The result is written with `-o`. When `-budget` runs out before every step has run, the summary line ends with `(budget reached: may not be minimal; raise -budget)` and the plan is the smallest found so far.

```text
usage: mangosim shrink [-seed N] [-class C] [-budget N] [-o shrunk.json] [raft options]
       mangosim shrink -plan faults.json [-class C] [-budget N] [-o shrunk.json] [raft options]
       mangosim shrink -exec <trace.txt> [-budget N] [-o shrunk.json] [-wasm test.wasm] [-dir DIR] [-no-build] [-q] [-merge]
       mangosim shrink -sim <trace.txt> [-class C] [-budget N] [-o shrunk.json] [-q] [-merge]
```

Flags:

- `-args string`: extra guest args
- `-budget int`: max runs, the original and the final replay check included (default 50)
- `-bug string`: planted guest bugs: nosync,nostablesync,nodirsync,leaseread
- `-cache string`: persistent wazero compilation cache dir
- `-class string`: violation class to keep, e.g. "log matching" (default: the first class of the original run)
- `-clockcharge duration`: mean virtual time charged to a node per clock read, e.g. 1us (guest time moves during compute; 0 = off)
- `-clockphase value`: realtime clock start: none (2026-01-01T00:00:00Z in every run) or seed (plus a per-seed phase in [0, 180 days); the monotonic clock is unchanged (default none)
- `-drop float`: per-segment probability of a hard network drop (the connection resets after the RTO)
- `-eio float`: per-op probability of an injected disk EIO
- `-enospc float`: per-op probability of an injected disk ENOSPC (a write or fallocate that needs a new block, a mkdir, and a create or rename as the -fs profile lets a full disk fail them)
- `-ext4`: file fsync also commits directory ops
- `-faultpick value`: replace the outcome of one disk op, `n<node>:<op>=ok|eio|enospc` (repeatable): `ok` suppresses the injected error that the run's "disk fault" listing names, `eio` or `enospc` forces one.
- `-faults int`: random faults per run (default 6)
- `-fs value`: filesystem crash profile: `posix`, `ext4` or `xfs` (default `ext4`). `posix` is strict POSIX, stricter than Linux: a new name needs a directory fsync, and data and names that are not fsynced are never committed. `ext4` and `xfs` model when those filesystems commit names and data (kernels 6.1, 6.18 and 7.2, measured). The full timing rules are in the command's `-h` text.
- `-fsyncerr value`: failed-fsync model: posix (a retry can persist), linux (fsyncgate: the failed writeback is dropped, a retry returns OK and persists the size with zeros over it); btrfs is an alias of linux (default linux)
- `-fsynclat duration`: mean fsync latency in virtual time, e.g. 2ms, drawn per fsync. With no value (0), an fsync under `-fs ext4` or `xfs` takes a fixed 1 ms with no draw, and under `-fs posix` no time; a value replaces that cost, it is not added to it
- `-getput`: the client sends puts as GET: net/http retries a GET after a connection reset, which gives false linearizability violations under `-drop` and `-partdrop`.
- `-gogc string`: guest GOGC: 100, 400, 800, off (default: none set, an empty guest environ; any non-empty environ, even 100, can change raft traces)
- `-keepalive duration`: with -netpower silent: the TCP keepalive that notices a dead peer, e.g. 40s (0 = Go's default, 150 s; -1 = never)
- `-liveness`: liveness phase: at -liveness-at heal a quorum core (plus the client), make every non-core fault permanent, and require the core to make progress within -liveness-bound
- `-liveness-at duration`: with -liveness, virtual time of the phase (0 = 14s)
- `-liveness-bound duration`: with -liveness, virtual time the core has to make progress (0 = 6s)
- `-lostfsync float`: probability an fsync is silently lost
- `-mem int`: cap each guest's linear memory, MiB (0 = wazero default 4 GiB)
- `-merge`: when no single fault can go, try merging two same-kind faults and retiming the others (the result is then marked derived: not a subset of the original run) (default true)
- `-mix string`: fault weights, e.g. partition=3,oneway=2,leader=3,kill=2,power=3,powerall=1,pause=2,clock=2; also slowdisk, diskfull, badrange, fsro, fsshutdown, slowio, crossfile (default all but those)
- `-netclose value`: socket close model: `posix` or `linux` (default `posix`). `posix` resets every connection when a process is killed or exits; `linux` closes the sockets as close(2) does: FIN, or RST where received data is unread.
- `-netpower value`: what a power loss does to the network: `reset` (default: peers see the connections reset or closed at once) or `silent` (the host sends nothing, so reads block until their deadline or the keepalive; needs `-stop` past those timers).
- `-o string`: write the minimal plan here (default "shrunk.json")
- `-oplat duration`: mean metadata-call latency in virtual time, e.g. 2ms (open, stat, readdir, truncate, rename, unlink, mkdir; 0 = off)
- `-partdrop`: partitions drop segments (resent on Linux's RTO backoff) instead of holding them
- `-plan string`: start from this fault plan instead of -seed (its seed and options apply; a flag given here overrides the same flag in the plan's args, and a repeatable -faultpick adds to the plan's picks (the same op picked twice is an error))
- `-q`: do not log every run
- `-read string`: log | barrier | mix (default "mix")
- `-readlat duration`: mean disk-read latency in virtual time, e.g. 2ms (fd_read, fd_pread; 0 = off)
- `-restart-delay duration`: with -restart-on-exit, virtual time from the exit to the restart (0 = 500ms)
- `-restart-interval duration`: with `-restart-on-exit`, the window of virtual time in which `-restart-max` restarts are counted (0 = the whole run).
- `-restart-max int`: with -restart-on-exit, restarts per server over the run, or per -restart-interval window when it is set (0 = 1)
- `-restart-on-exit`: supervisor restart: a server whose guest exits by itself with a failure code (not 0, not 137) restarts `-restart-delay` later, at most `-restart-max` times per server, as systemd Restart=on-failure would.
- `-schedmode string`: run-queue order of a guest built with the `sched` set: `random` (default), `fifo` (Go's own order), `pct:<d>` (PCT with d change points, 0..16) or `pct:<d>/<h>` (the same, change points spread over the first h picks, 1 <= h < 1048576). `-sched` is the trace-steps flag, not this one.
- `-seed uint`: failing seed to shrink (its seeded faults are the starting plan) (default 1)
- `-servers int`: raft servers (3 or 5) (default 3)
- `-spinyield duration`: virtual time a node blocks after every 1024 host calls without a real block, e.g. 50ms (a syscall spin cannot freeze time; 0 = off, max 1s)
- `-stop duration`: virtual run length (default 20s)
- `-swarm`: draw this seed's configuration (fault rates, mix, fault count, servers, clients) from the seed; the drawn flags are written to the trace header and the plan, so a replay needs no -swarm
- `-swarm-modes string`: with -swarm, also draw these opt-in modes: fsyncerr, tornprofile, persistent, sched (comma-separated)
- `-synreturn`: handshakes need the return path: a SYN whose SYN-ACK (or a closed port's RST) would cross a cut is lost and retried on Linux's SYN schedule, so a one-way cut delays the connect to the first retransmit after the heal. Off by default: only the SYN's own direction is checked, and every earlier trace is kept.
- `-target string`: target to run: badger, memberlist, nsq, pebble, raft, rosedb (default "raft")
- `-torn`: torn writes on power loss (default true)
- `-tornprofile value`: torn-crash rule, needs `-torn`: `posix`, `ordered`, `writeback` or `ordered512` (default `posix`). `ordered` models ext4 data=ordered, XFS and btrfs: appends persist as an in-order prefix, and an overwrite tears per 4 KiB page under `-fs ext4` and `-fs xfs`, per 512-byte sector under `-fs posix`. `writeback` models ext4 data=writeback: lost appended sectors hold garbage. `ordered512` is `ordered` on a disk whose 512-byte sectors are atomic but not its 4 KiB pages: an overwrite tears per 512-byte sector.
- `-unrandomise`: first reset each swarm knob that differs from the default (modes, rates, `-servers`, `-mix`, and `-faults` once no fault is left), keeping the resets that keep the failure class (default true).
- `-wasm string`: guest module (default "raft.wasm")
- `-writelat duration`: mean disk-write latency in virtual time, e.g. 2ms (fd_write, fd_pwrite; 0 = off)
- `-yield value`: experimental: percent chance, 0-100, that a guest built with the `yield` overlay set calls runtime.Gosched at each channel op, select, mutex lock or unlock and time.Now (0 = off).

With `-exec` the command shrinks the fault plan of a failing `mangosim exec` trace instead of a raft seed: it reruns the trace's test binary with smaller plans and keeps the faults the failure needs ([guide](guide/06-shrink.md#shrink-an-exec-run-that-failed-under-faults)).

```text
usage: mangosim shrink -exec <trace.txt> [-budget N] [-o shrunk.json] [-wasm test.wasm] [-dir DIR] [-no-build] [-q] [-merge]
```

With `-sim` the command shrinks the fault plan of a failing `mangosim test` (`sim.Run`) trace the same way, through the test command in the trace header (`mangosim test` prints it as the `shrink:` line):

```text
usage: mangosim shrink -sim <trace.txt> [-class C] [-budget N] [-o shrunk.json] [-q] [-merge]
```

Flags:

- `-budget int`: max runs, the original and the final replay check included (default 50)
- `-dir string`: experimental: with `-exec`, the package directory to mount (default: the recorded directory, then the module around the working directory or the trace); given, it is the only candidate, accepted only when its mount sha256 is the trace's
- `-merge`: when no single fault can go, try merging two same-kind timed faults (op faults never merge; a merge marks the plan derived) (default true)
- `-no-build`: experimental: with `-exec`, do not rebuild the test binary when no candidate has the trace's `guest_sha256` (refuse as before the rebuild existed)
- `-o string`: write the minimal plan here (default shrunk.json next to the trace)
- `-q`: do not log every run
- `-wasm string`: the test binary (default: the header's copy)

## mangosim sweep (experimental)

Runs one shard of a target: a seed range on one guest image, the way the continuous run does. `-shard` (an image digest, `sha256:` and 64 hex digits), `-seeds` and `-out` are required. The target defaults to raft.

```text
usage: mangosim sweep --shard <image-digest> --seeds a:b --out <dir|gs://bucket/prefix> [-wasm raft.wasm] [-j N] [-cache DIR] [raft options]
```

Flags:

- `-args string`: extra guest args
- `-bug string`: planted guest bugs: nosync,nostablesync,nodirsync,leaseread
- `-cache string`: persistent wazero compilation cache dir
- `-clockcharge duration`: mean virtual time charged to a node per clock read, e.g. 1us (guest time moves during compute; 0 = off)
- `-clockphase value`: realtime clock start: none (2026-01-01T00:00:00Z in every run) or seed (plus a per-seed phase in [0, 180 days); the monotonic clock is unchanged (default none)
- `-drop float`: per-segment probability of a hard network drop (the connection resets after the RTO)
- `-eio float`: per-op probability of an injected disk EIO
- `-enospc float`: per-op probability of an injected disk ENOSPC (a write or fallocate that needs a new block, a mkdir, and a create or rename as the -fs profile lets a full disk fail them)
- `-ext4`: file fsync also commits directory ops
- `-fast`: fast instantiation (the slow path is the reference) (default true)
- `-faultpick value`: replace the outcome of one disk op, `n<node>:<op>=ok|eio|enospc` (repeatable): `ok` suppresses the injected error that the run's "disk fault" listing names, `eio` or `enospc` forces one.
- `-faults int`: random faults per run (default 6)
- `-fs value`: filesystem crash profile: `posix`, `ext4` or `xfs` (default `ext4`). `posix` is strict POSIX, stricter than Linux: a new name needs a directory fsync, and data and names that are not fsynced are never committed. `ext4` and `xfs` model when those filesystems commit names and data (kernels 6.1, 6.18 and 7.2, measured). The full timing rules are in the command's `-h` text.
- `-fsyncerr value`: failed-fsync model: posix (a retry can persist), linux (fsyncgate: the failed writeback is dropped, a retry returns OK and persists the size with zeros over it); btrfs is an alias of linux (default linux)
- `-fsynclat duration`: mean fsync latency in virtual time, e.g. 2ms, drawn per fsync. With no value (0), an fsync under `-fs ext4` or `xfs` takes a fixed 1 ms with no draw, and under `-fs posix` no time; a value replaces that cost, it is not added to it
- `-getput`: the client sends puts as GET: net/http retries a GET after a connection reset, which gives false linearizability violations under `-drop` and `-partdrop`.
- `-gogc string`: guest GOGC: 100, 400, 800, off (default: none set, an empty guest environ; any non-empty environ, even 100, can change raft traces)
- `-j int`: parallel runs (default NCPU)
- `-keepalive duration`: with -netpower silent: the TCP keepalive that notices a dead peer, e.g. 40s (0 = Go's default, 150 s; -1 = never)
- `-liveness`: liveness phase: at -liveness-at heal a quorum core (plus the client), make every non-core fault permanent, and require the core to make progress within -liveness-bound
- `-liveness-at duration`: with -liveness, virtual time of the phase (0 = 14s)
- `-liveness-bound duration`: with -liveness, virtual time the core has to make progress (0 = 6s)
- `-lostfsync float`: probability an fsync is silently lost
- `-mem int`: cap each guest's linear memory, MiB (0 = wazero default 4 GiB)
- `-mix string`: fault weights, e.g. partition=3,oneway=2,leader=3,kill=2,power=3,powerall=1,pause=2,clock=2; also slowdisk, diskfull, badrange, fsro, fsshutdown, slowio, crossfile (default all but those)
- `-netclose value`: socket close model: `posix` or `linux` (default `posix`). `posix` resets every connection when a process is killed or exits; `linux` closes the sockets as close(2) does: FIN, or RST where received data is unread.
- `-netpower value`: what a power loss does to the network: `reset` (default: peers see the connections reset or closed at once) or `silent` (the host sends nothing, so reads block until their deadline or the keepalive; needs `-stop` past those timers).
- `-no-relax-check`: do not replay each violating seed with the realistic torn rule (-tornprofile ordered in place of posix) to tag it survives, strict-only (likely model artefact; confirm with a causal A/B) or n/a
- `-oplat duration`: mean metadata-call latency in virtual time, e.g. 2ms (open, stat, readdir, truncate, rename, unlink, mkdir; 0 = off)
- `-out string`: result destination: a directory, or gs://bucket/prefix
- `-partdrop`: partitions drop segments (resent on Linux's RTO backoff) instead of holding them
- `-read string`: log | barrier | mix (default "mix")
- `-readlat duration`: mean disk-read latency in virtual time, e.g. 2ms (fd_read, fd_pread; 0 = off)
- `-restart-delay duration`: with -restart-on-exit, virtual time from the exit to the restart (0 = 500ms)
- `-restart-interval duration`: with `-restart-on-exit`, the window of virtual time in which `-restart-max` restarts are counted (0 = the whole run).
- `-restart-max int`: with -restart-on-exit, restarts per server over the run, or per -restart-interval window when it is set (0 = 1)
- `-restart-on-exit`: supervisor restart: a server whose guest exits by itself with a failure code (not 0, not 137) restarts `-restart-delay` later, at most `-restart-max` times per server, as systemd Restart=on-failure would.
- `-schedmode string`: run-queue order of a guest built with the `sched` set: `random` (default), `fifo` (Go's own order), `pct:<d>` (PCT with d change points, 0..16) or `pct:<d>/<h>` (the same, change points spread over the first h picks, 1 <= h < 1048576). `-sched` is the trace-steps flag, not this one.
- `-seed-timeout duration`: wall time one seed may run before it is stopped and recorded as an errored seed ("wall limit:"); checked at scheduler steps, so a guest that does not yield is not bounded by it (see -seed-timeout-preempt); 0 = no limit (default 10m0s)
- `-seed-timeout-preempt`: enforce -seed-timeout with termination checks compiled into the guest: also stops a guest spinning without yielding, at about 1.5-1.9x the guest's run time
- `-seeds string`: seed range a:b (inclusive)
- `-servers int`: raft servers (3 or 5) (default 3)
- `-shard string`: image digest this shard runs under (sha256:...); stamped on every record
- `-spinyield duration`: virtual time a node blocks after every 1024 host calls without a real block, e.g. 50ms (a syscall spin cannot freeze time; 0 = off, max 1s)
- `-stop duration`: virtual run length (default 20s)
- `-swarm`: draw this seed's configuration (fault rates, mix, fault count, servers, clients) from the seed; the drawn flags are written to the trace header and the plan, so a replay needs no -swarm
- `-swarm-modes string`: with -swarm, also draw these opt-in modes: fsyncerr, tornprofile, persistent, sched (comma-separated)
- `-synreturn`: handshakes need the return path: a SYN whose SYN-ACK (or a closed port's RST) would cross a cut is lost and retried on Linux's SYN schedule, so a one-way cut delays the connect to the first retransmit after the heal. Off by default: only the SYN's own direction is checked, and every earlier trace is kept.
- `-target string`: target to run: badger, memberlist, nsq, pebble, raft, rosedb (default "raft")
- `-torn`: torn writes on power loss (default true)
- `-tornprofile value`: torn-crash rule, needs `-torn`: `posix`, `ordered`, `writeback` or `ordered512` (default `posix`). `ordered` models ext4 data=ordered, XFS and btrfs: appends persist as an in-order prefix, and an overwrite tears per 4 KiB page under `-fs ext4` and `-fs xfs`, per 512-byte sector under `-fs posix`. `writeback` models ext4 data=writeback: lost appended sectors hold garbage. `ordered512` is `ordered` on a disk whose 512-byte sectors are atomic but not its 4 KiB pages: an overwrite tears per 512-byte sector.
- `-wasm string`: guest module (default "raft.wasm")
- `-writelat duration`: mean disk-write latency in virtual time, e.g. 2ms (fd_write, fd_pwrite; 0 = off)
- `-yield value`: experimental: percent chance, 0-100, that a guest built with the `yield` overlay set calls runtime.Gosched at each channel op, select, mutex lock or unlock and time.Now (0 = off).

## mangosim raftsim (experimental)

Runs one raft seed (`-seed`), a seed sweep (`-sweep a:b`) or a replay (`-replay`) of the built-in raft target, and checks each run.

```text
usage: mangosim raftsim [-wasm raft.wasm] [-seed N] [-trace FILE] [-prof] [raft options]
       mangosim raftsim [-wasm raft.wasm] -sweep a:b [-j N] [-stop-first] [-hashes FILE] [-traces DIR]
       mangosim raftsim [-wasm raft.wasm] -replay FILE [-strict-host]
```

Flags:

- `-args string`: extra guest args
- `-base uint`: seed of the shared prefix with -branch
- `-branch duration`: run -base until this virtual time, then re-seed with each seed (needs -fast, the default; 0 = right after boot) (default -1ns)
- `-bug string`: planted guest bugs: nosync,nostablesync,nodirsync,leaseread
- `-cache string`: persistent wazero compilation cache dir
- `-clockcharge duration`: mean virtual time charged to a node per clock read, e.g. 1us (guest time moves during compute; 0 = off)
- `-clockphase value`: realtime clock start: none (2026-01-01T00:00:00Z in every run) or seed (plus a per-seed phase in [0, 180 days); the monotonic clock is unchanged (default none)
- `-cpuprofile string`: write a host pprof CPU profile here
- `-drop float`: per-segment probability of a hard network drop (the connection resets after the RTO)
- `-dropfaults`: run the seed's fault plan with its timed faults removed and its generator kept: the control for "does this failure need a timed fault" (-faults 0 is not: it also changes every message delay); the per-op faults (-eio, -enospc, -lostfsync, -drop, -faultpick) stay as set, because zeroing one stops its random draws and so changes the run: zero them by hand for a fault-free run, a different run; with -plan, empty that plan's faults; with -faultsout, write the emptied plan
- `-eio float`: per-op probability of an injected disk EIO
- `-enospc float`: per-op probability of an injected disk ENOSPC (a write or fallocate that needs a new block, a mkdir, and a create or rename as the -fs profile lets a full disk fail them)
- `-ext4`: file fsync also commits directory ops
- `-fast`: fast instantiation: stripped data segments, cached memory image, pooled runtimes (-fast=false for the slow reference path) (default true)
- `-faultpick value`: replace the outcome of one disk op, `n<node>:<op>=ok|eio|enospc` (repeatable): `ok` suppresses the injected error that the run's "disk fault" listing names, `eio` or `enospc` forces one.
- `-faults int`: random faults per run (default 6)
- `-faultsout string`: write the run's fault plan (faults.json) here before it runs
- `-fork`: with -branch in a sweep: run the prefix once and fork every seed from a snapshot
- `-fs value`: filesystem crash profile: `posix`, `ext4` or `xfs` (default `ext4`). `posix` is strict POSIX, stricter than Linux: a new name needs a directory fsync, and data and names that are not fsynced are never committed. `ext4` and `xfs` model when those filesystems commit names and data (kernels 6.1, 6.18 and 7.2, measured). The full timing rules are in the command's `-h` text.
- `-fsyncerr value`: failed-fsync model: posix (a retry can persist), linux (fsyncgate: the failed writeback is dropped, a retry returns OK and persists the size with zeros over it); btrfs is an alias of linux (default linux)
- `-fsynclat duration`: mean fsync latency in virtual time, e.g. 2ms, drawn per fsync. With no value (0), an fsync under `-fs ext4` or `xfs` takes a fixed 1 ms with no draw, and under `-fs posix` no time; a value replaces that cost, it is not added to it
- `-getput`: the client sends puts as GET: net/http retries a GET after a connection reset, which gives false linearizability violations under `-drop` and `-partdrop`.
- `-gogc string`: guest GOGC: 100, 400, 800, off (default: none set, an empty guest environ; any non-empty environ, even 100, can change raft traces)
- `-guestprof duration`: sample guest wasm stacks every PERIOD (e.g. 1ms) and print a top-20 table; slows the guest several times
- `-hashes string`: sweep: write 'seed trace_sha256' lines (sorted by seed) here
- `-j int`: parallel runs in a sweep (default 4)
- `-keepalive duration`: with -netpower silent: the TCP keepalive that notices a dead peer, e.g. 40s (0 = Go's default, 150 s; -1 = never)
- `-liveness`: liveness phase: at -liveness-at heal a quorum core (plus the client), make every non-core fault permanent, and require the core to make progress within -liveness-bound
- `-liveness-at duration`: with -liveness, virtual time of the phase (0 = 14s)
- `-liveness-bound duration`: with -liveness, virtual time the core has to make progress (0 = 6s)
- `-lostfsync float`: probability an fsync is silently lost
- `-mem int`: cap each guest's linear memory, MiB (0 = wazero default 4 GiB)
- `-mix string`: fault weights, e.g. partition=3,oneway=2,leader=3,kill=2,power=3,powerall=1,pause=2,clock=2; also slowdisk, diskfull, badrange, fsro, fsshutdown, slowio, crossfile (default all but those)
- `-ndjson string`: write the merged etcd/raft with_tla NDJSON trace of a single run here
- `-netclose value`: socket close model: `posix` or `linux` (default `posix`). `posix` resets every connection when a process is killed or exits; `linux` closes the sockets as close(2) does: FIN, or RST where received data is unread.
- `-netpower value`: what a power loss does to the network: `reset` (default: peers see the connections reset or closed at once) or `silent` (the host sends nothing, so reads block until their deadline or the keepalive; needs `-stop` past those timers).
- `-oplat duration`: mean metadata-call latency in virtual time, e.g. 2ms (open, stat, readdir, truncate, rename, unlink, mkdir; 0 = off)
- `-partdrop`: partitions drop segments (resent on Linux's RTO backoff) instead of holding them
- `-plan string`: run this fault plan (faults.json) instead of the seed's random faults; its seed and options apply; a flag given here overrides the same flag in the plan's args, and a repeatable -faultpick adds to the plan's picks (the same op picked twice is an error)
- `-prof`: print a wall-time breakdown by category
- `-read string`: log | barrier | mix (default "mix")
- `-readlat duration`: mean disk-read latency in virtual time, e.g. 2ms (fd_read, fd_pread; 0 = off)
- `-replay string`: replay a trace file written by -trace (args come from its header); exit 2 if the guest differs; a different host or Go toolchain only warns, and the result says whether the trace still matched (see -strict-host)
- `-restart-delay duration`: with -restart-on-exit, virtual time from the exit to the restart (0 = 500ms)
- `-restart-interval duration`: with `-restart-on-exit`, the window of virtual time in which `-restart-max` restarts are counted (0 = the whole run).
- `-restart-max int`: with -restart-on-exit, restarts per server over the run, or per -restart-interval window when it is set (0 = 1)
- `-restart-on-exit`: supervisor restart: a server whose guest exits by itself with a failure code (not 0, not 137) restarts `-restart-delay` later, at most `-restart-max` times per server, as systemd Restart=on-failure would.
- `-sched`: trace scheduler steps
- `-schedmode string`: run-queue order of a guest built with the `sched` set: `random` (default), `fifo` (Go's own order), `pct:<d>` (PCT with d change points, 0..16) or `pct:<d>/<h>` (the same, change points spread over the first h picks, 1 <= h < 1048576). `-sched` is the trace-steps flag, not this one.
- `-seed uint`: seed for a single run (default 1)
- `-servers int`: raft servers (3 or 5) (default 3)
- `-spinyield duration`: virtual time a node blocks after every 1024 host calls without a real block, e.g. 50ms (a syscall spin cannot freeze time; 0 = off, max 1s)
- `-stop duration`: virtual run length (default 20s)
- `-stop-first`: stop the sweep at the first violation
- `-strict-host`: with -replay: exit 2 if the host or Go toolchain differs from the one that wrote the trace, instead of replaying with a warning
- `-swarm`: draw this seed's configuration (fault rates, mix, fault count, servers, clients) from the seed; the drawn flags are written to the trace header and the plan, so a replay needs no -swarm
- `-swarm-modes string`: with -swarm, also draw these opt-in modes: fsyncerr, tornprofile, persistent, sched (comma-separated)
- `-sweep string`: seed range a:b (inclusive)
- `-synreturn`: handshakes need the return path: a SYN whose SYN-ACK (or a closed port's RST) would cross a cut is lost and retried on Linux's SYN schedule, so a one-way cut delays the connect to the first retransmit after the heal. Off by default: only the SYN's own direction is checked, and every earlier trace is kept.
- `-torn`: torn writes on power loss (default true)
- `-tornprofile value`: torn-crash rule, needs `-torn`: `posix`, `ordered`, `writeback` or `ordered512` (default `posix`). `ordered` models ext4 data=ordered, XFS and btrfs: appends persist as an in-order prefix, and an overwrite tears per 4 KiB page under `-fs ext4` and `-fs xfs`, per 512-byte sector under `-fs posix`. `writeback` models ext4 data=writeback: lost appended sectors hold garbage. `ordered512` is `ordered` on a disk whose 512-byte sectors are atomic but not its 4 KiB pages: an overwrite tears per 512-byte sector.
- `-trace string`: write the trace of a single run here
- `-traces string`: sweep: write each seed's trace to DIR/`<seed>`.txt
- `-wasm string`: guest module (default "raft.wasm")
- `-writelat duration`: mean disk-write latency in virtual time, e.g. 2ms (fd_write, fd_pwrite; 0 = off)
- `-yield value`: experimental: percent chance, 0-100, that a guest built with the `yield` overlay set calls runtime.Gosched at each channel op, select, mutex lock or unlock and time.Now (0 = off).

## mangosim nightly (experimental)

Runs one night of the continuous run, from a target config: `-config continuous/<target>.yaml`.

```text
usage: mangosim nightly -config continuous/<target>.yaml [-j N] [-wasm prebuilt.wasm] [-seeds a:b] [-window D] [-unfreeze]
```

Flags:

- `-cache string`: wazero compile cache dir (default `<out>`/`<target>`/cache)
- `-config string`: target config (continuous/`<target>`.yaml)
- `-j int`: parallel runs (default min(NCPU, 6))
- `-out string`: output root (default `<root>`/continuous/out)
- `-ref string`: override upstream.ref (a sha, branch or tag)
- `-root string`: the mangosim module root (config paths are relative to it) (default ".")
- `-run-id string`: run id (default: UTC timestamp)
- `-seeds string`: override the night's seed range a:b (state.json is not advanced)
- `-unfreeze`: clear a freeze left by a failed control (the controls run again tonight)
- `-wasm string`: use this prebuilt guest instead of fetching and building (dry runs, tests)
- `-window duration`: override the config's window

## mangosim guide (experimental)

Runs a coverage-guided search over raft fault plans, or a random sweep at equal cost (`-mode random`).

```text
usage: mangosim guide -out DIR [-mode guided|random] [-runs N] [-cpu D] [-wasm raft.wasm] [-j N] [raft options]; mangosim guide -replay DIR [-only i,j]; mangosim guide -resume DIR -out DIR2
```

Flags:

- `-args string`: extra guest args
- `-batch int`: runs per batch (part of the search: the log does not depend on -j) (default 24)
- `-bug string`: planted guest bugs: nosync,nostablesync,nodirsync,leaseread
- `-cache string`: persistent wazero compilation cache dir
- `-clockcharge duration`: mean virtual time charged to a node per clock read, e.g. 1us (guest time moves during compute; 0 = off)
- `-clockphase value`: realtime clock start: none (2026-01-01T00:00:00Z in every run) or seed (plus a per-seed phase in [0, 180 days); the monotonic clock is unchanged (default none)
- `-cpu duration`: stop at the first batch boundary after this much process CPU (user+sys), e.g. 3h; the equal-cost budget
- `-drop float`: per-segment probability of a hard network drop (the connection resets after the RTO)
- `-eio float`: per-op probability of an injected disk EIO
- `-enospc float`: per-op probability of an injected disk ENOSPC (a write or fallocate that needs a new block, a mkdir, and a create or rename as the -fs profile lets a full disk fail them)
- `-ext4`: file fsync also commits directory ops
- `-faultpick value`: replace the outcome of one disk op, `n<node>:<op>=ok|eio|enospc` (repeatable): `ok` suppresses the injected error that the run's "disk fault" listing names, `eio` or `enospc` forces one.
- `-faults int`: random faults per run (default 6)
- `-first uint`: first fresh seed (default 1)
- `-fs value`: filesystem crash profile: `posix`, `ext4` or `xfs` (default `ext4`). `posix` is strict POSIX, stricter than Linux: a new name needs a directory fsync, and data and names that are not fsynced are never committed. `ext4` and `xfs` model when those filesystems commit names and data (kernels 6.1, 6.18 and 7.2, measured). The full timing rules are in the command's `-h` text.
- `-fsyncerr value`: failed-fsync model: posix (a retry can persist), linux (fsyncgate: the failed writeback is dropped, a retry returns OK and persists the size with zeros over it); btrfs is an alias of linux (default linux)
- `-fsynclat duration`: mean fsync latency in virtual time, e.g. 2ms, drawn per fsync. With no value (0), an fsync under `-fs ext4` or `xfs` takes a fixed 1 ms with no draw, and under `-fs posix` no time; a value replaces that cost, it is not added to it
- `-getput`: the client sends puts as GET: net/http retries a GET after a connection reset, which gives false linearizability violations under `-drop` and `-partdrop`.
- `-gogc string`: guest GOGC: 100, 400, 800, off (default: none set, an empty guest environ; any non-empty environ, even 100, can change raft traces)
- `-guide-seed uint`: seed of the search's own choices (default 1)
- `-j int`: parallel runs (default NCPU)
- `-keepalive duration`: with -netpower silent: the TCP keepalive that notices a dead peer, e.g. 40s (0 = Go's default, 150 s; -1 = never)
- `-liveness`: liveness phase: at -liveness-at heal a quorum core (plus the client), make every non-core fault permanent, and require the core to make progress within -liveness-bound
- `-liveness-at duration`: with -liveness, virtual time of the phase (0 = 14s)
- `-liveness-bound duration`: with -liveness, virtual time the core has to make progress (0 = 6s)
- `-lostfsync float`: probability an fsync is silently lost
- `-max-faults int`: most faults a mutant gets by adding (default 10)
- `-mem int`: cap each guest's linear memory, MiB (0 = wazero default 4 GiB)
- `-mix string`: fault weights, e.g. partition=3,oneway=2,leader=3,kill=2,power=3,powerall=1,pause=2,clock=2; also slowdisk, diskfull, badrange, fsro, fsshutdown, slowio, crossfile (default all but those)
- `-mode string`: guided (mutate plans that reached new coverage) or random (fresh seeds only: a sweep) (default "guided")
- `-netclose value`: socket close model: `posix` or `linux` (default `posix`). `posix` resets every connection when a process is killed or exits; `linux` closes the sockets as close(2) does: FIN, or RST where received data is unread.
- `-netpower value`: what a power loss does to the network: `reset` (default: peers see the connections reset or closed at once) or `silent` (the host sends nothing, so reads block until their deadline or the keepalive; needs `-stop` past those timers).
- `-only string`: with -replay: run indices to re-run, comma-separated (default all)
- `-oplat duration`: mean metadata-call latency in virtual time, e.g. 2ms (open, stat, readdir, truncate, rename, unlink, mkdir; 0 = off)
- `-out string`: output dir: guide.json, log.jsonl, summary.json, fail/`<run>`/faults.json
- `-partdrop`: partitions drop segments (resent on Linux's RTO backoff) instead of holding them
- `-pfresh int`: percent of fresh seeds among a guided batch after warmup (default 20)
- `-read string`: log | barrier | mix (default "mix")
- `-readlat duration`: mean disk-read latency in virtual time, e.g. 2ms (fd_read, fd_pread; 0 = off)
- `-replay string`: re-run the runs of this -out dir from their recorded choices and compare trace hashes (exit 1 on a mismatch)
- `-restart-delay duration`: with -restart-on-exit, virtual time from the exit to the restart (0 = 500ms)
- `-restart-interval duration`: with `-restart-on-exit`, the window of virtual time in which `-restart-max` restarts are counted (0 = the whole run).
- `-restart-max int`: with -restart-on-exit, restarts per server over the run, or per -restart-interval window when it is set (0 = 1)
- `-restart-on-exit`: supervisor restart: a server whose guest exits by itself with a failure code (not 0, not 137) restarts `-restart-delay` later, at most `-restart-max` times per server, as systemd Restart=on-failure would.
- `-resume string`: continue the search in this earlier -out dir (its guide.json and log.jsonl); writes the whole log to -out
- `-runs int`: stop after this many runs
- `-schedmode string`: run-queue order of a guest built with the `sched` set: `random` (default), `fifo` (Go's own order), `pct:<d>` (PCT with d change points, 0..16) or `pct:<d>/<h>` (the same, change points spread over the first h picks, 1 <= h < 1048576). `-sched` is the trace-steps flag, not this one.
- `-servers int`: raft servers (3 or 5) (default 3)
- `-spinyield duration`: virtual time a node blocks after every 1024 host calls without a real block, e.g. 50ms (a syscall spin cannot freeze time; 0 = off, max 1s)
- `-stop duration`: virtual run length (default 20s)
- `-swarm`: draw this seed's configuration (fault rates, mix, fault count, servers, clients) from the seed; the drawn flags are written to the trace header and the plan, so a replay needs no -swarm
- `-swarm-modes string`: with -swarm, also draw these opt-in modes: fsyncerr, tornprofile, persistent, sched (comma-separated)
- `-synreturn`: handshakes need the return path: a SYN whose SYN-ACK (or a closed port's RST) would cross a cut is lost and retried on Linux's SYN schedule, so a one-way cut delays the connect to the first retransmit after the heal. Off by default: only the SYN's own direction is checked, and every earlier trace is kept.
- `-target string`: target to run: badger, memberlist, nsq, pebble, raft, rosedb (default "raft")
- `-torn`: torn writes on power loss (default true)
- `-tornprofile value`: torn-crash rule, needs `-torn`: `posix`, `ordered`, `writeback` or `ordered512` (default `posix`). `ordered` models ext4 data=ordered, XFS and btrfs: appends persist as an in-order prefix, and an overwrite tears per 4 KiB page under `-fs ext4` and `-fs xfs`, per 512-byte sector under `-fs posix`. `writeback` models ext4 data=writeback: lost appended sectors hold garbage. `ordered512` is `ordered` on a disk whose 512-byte sectors are atomic but not its 4 KiB pages: an overwrite tears per 512-byte sector.
- `-warmup int`: fresh runs before the first mutant (0 = -batch)
- `-wasm string`: guest module (default "raft.wasm")
- `-writelat duration`: mean disk-write latency in virtual time, e.g. 2ms (fd_write, fd_pwrite; 0 = off)
- `-yield value`: experimental: percent chance, 0-100, that a guest built with the `yield` overlay set calls runtime.Gosched at each channel op, select, mutex lock or unlock and time.Now (0 = off).

## mangosim hashes (experimental)

Merges the shard result directories into sorted `seed trace_sha256` lines. With `-verdict` it prints the four-column form that `targethash.sh` uses.

```text
usage: mangosim hashes [-seeds a:b] [-verdict] <result-dir>...
```

Flags:

- `-seeds string`: expected overall seed range a:b
- `-verdict`: print 'seed trace_sha256 verdict classes' lines (the targethash.sh format) instead

## mangosim knownbug (experimental)

Prints the known-bug registry: with `-masks TARGET` the mask names of that target's known rows, one per line, or with `-json` the whole registry as JSON.

```text
usage: mangosim knownbug [-masks TARGET | -json]
```

Flags:

- `-json`: print the registry as JSON
- `-masks string`: print the mask names of the known rows of this target, one per line

## mangosim init (experimental)

Writes a crash test into `<dir>/crash_test.go`, with the store calls left as marked blanks to fill in. The package name is read from the directory's non-test `.go` files; an existing `crash_test.go` is never overwritten. It also adds or replaces the `mangosim:crash` section of the module root's `AGENTS.md`. A marker line inside a fenced code block (opened by three or more backticks or tildes after leading spaces, closed by the same character repeated at least as many times, with no tab, at most three more leading spaces than its opener, and nothing else but trailing spaces) is plain text; a file that ends inside an unclosed fence is refused with exit 2, naming the line of the opening fence. A read-only `AGENTS.md` (no owner write bit), or one with more than one hard link on a Unix host, is refused with exit 2 and left unchanged. The new bytes are synced to disk before the rename, and the directory is synced after it.

```text
usage: mangosim init crash [-shape kv|log] [-dir <package dir>]
```

Flags:

- `-dir string`: package directory to write crash_test.go into (default ".")
- `-shape string`: crash-test shape to write (kv, log)

## mangosim targets (experimental)

Prints the target registry: one name per line, or JSON with `-json`.

```text
usage: mangosim targets [-json]
```

Flags:

- `-json`: print the registry as JSON

## mangosim bench (experimental)

Runs scenario benchmarks: slowdown against native, and a guest profile.

```text
usage: mangosim bench [-only raft,kv,net,cpu] [-j N] [-raft-seeds N] [-kv-seeds N] [-src DIR] [-cache DIR] [-prof] [-guestprof 1ms]
```

Flags:

- `-cache string`: persistent wazero compilation cache dir
- `-fastpath`: build the wasm guests with the host fast paths (fastpath: sha256, crc32)
- `-gogc string`: guest GOGC for every row (100, 400, 800, off); default: none set (an empty guest environ; any non-empty environ, even 100, can change raft traces)
- `-gogc-list string`: comma list of GOGC settings (unset,100,400,800,off): j=1 raft and kv sweeps per setting, interleaved; compares trace hashes
- `-gogc-reps int`: rounds of -gogc-list, interleaved A/B/A/B (default 2)
- `-guestprof duration`: also sample guest stacks every PERIOD (e.g. 1ms) over -prof-seeds raft seeds and print the top-20 table
- `-guestprof-dump string`: with -guestprof, also write every guest function's est and raw share, calls, category and family to FILE (tab-separated)
- `-hashes string`: write per-seed trace hashes of the widest raft and kv rows to PREFIX-raft and PREFIX-kv
- `-http int`: requests in the net-bound workload (default 2000)
- `-j int`: workers for the parallel rows (default NCPU)
- `-kv-seeds int`: kv seeds at j=1 (the j>1 row runs 25x as many per worker) (default 30)
- `-kv-wasm string`: prebuilt kv guest (default: build ./guest for wasip1)
- `-mem int`: cap each guest's linear memory, MiB (0 = wazero default 4 GiB)
- `-native string`: prebuilt native kv guest (default: build ./guest)
- `-only string`: scenarios: raft, kv (seed sweeps), net, cpu (vs native) (default "raft,kv,net,cpu")
- `-prof`: also print the wall-time breakdown (extra pass over -prof-seeds seeds)
- `-prof-seeds int`: seeds in the -prof and -guestprof passes (default 3)
- `-raft-seeds int`: raft seeds at j=1 (the j>1 row runs 5x as many per worker) (default 12)
- `-raft-wasm string`: prebuilt raft guest (default: build ./raftguest with -modfile targets/raft/modfiles/raft-4c8f61a.mod)
- `-reps int`: repetitions for the native-vs-sim rows (best taken) (default 3)
- `-schedmode string`: run-queue order for every row: `fifo`, `random`, `pct:<d>` or `pct:<d>/<h>` (default: each guest's own order). An explicit mode needs a guest built with the `sched` set, so pass one with `-raft-wasm` or `-kv-wasm`. On the stock bench build, which has none, `fifo`, `pct:<d>` or `pct:<d>/<h>` is an error for the raft rows (`random` is accepted), and the kv rows print a note and run their own order.
- `-src string`: the mangosim module directory (guests are built from here) (default ".")
- `-wakes`: also print poll_oneoff and wakeup statistics for raft, kv and the net-bound run (extra pass over -prof-seeds seeds)

## mangosim version

Prints one line naming the build, `mangosim <module version> <build revision> <go version> <GOOS>/<GOARCH>`. The build revision is the version linked into `host.BuildRev` when the build set one (`-ldflags "-X go.escoza.com/mangosim/host.BuildRev=<version>"`: how `scripts/release_build.sh` and the Dockerfile build, so a release binary prints `mangosim (devel) v0.1.1 go1.27.3 linux/amd64`), whole, as in every trace header's `host` field; else the first 12 characters of the VCS revision, `+dirty` when the tree was modified. A fact the binary does not carry prints as a word and is no error: `(devel)` for the module version (a build from a checkout before Go 1.24, or `-buildvcs=false`), `unknown` for the build revision (`go run`, a test binary, `-buildvcs=false` without a linked version; a release installed with `go install go.escoza.com/mangosim/cmd/mangosim@v0.1.2` prints `mangosim v0.1.2 unknown go1.27.3 linux/amd64`) or the Go version. `mangosim -version` (or `--version`) prints the same line. It takes no flags: exit 0, also on `-h`; 2 for a flag or an argument.

```text
usage: mangosim version  (no arguments; mangosim -version prints the same line)
```
