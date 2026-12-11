#!/bin/bash
# sweep_lib.sh: what sweep12h.sh and sweep_preflight.sh share, sourced by both and never run on its own.
# Both must run the same guest the same way, so the target table, the build and the per-chunk command line
# live here once; sweep_preflight_test.sh records both scripts' argv with a fake mangosim and natsim and
# diffs them. sweep12h.sh copies this file into $BIN next to its own copy (the driver runs from there).
#
# target sets the per-target defaults from $TARGET: DEF_ROOT (under $MANGOSIM_SWEEP_BASE, default ${TMPDIR:-/tmp}) DEF_SLOTS DEF_CHUNK, MODFILE (go -modfile
# for the guest build), BUILDTAGS (go -tags for the guest build, empty = the default build), MASKBUILD (natsim only:
# build.sh's MASK, empty = the unmasked guest), PKG (guest package), KIND (mangosim = `mangosim sweep`, or a judge host of DRIVERS: natsim =
# paxisim = adapters/paxi/cmd/paxisim), WASMNAME, MAX_GB_DEF (default disk cap in GB, "" = 30), GUEST_ARGS (a bash array, one element per argv word: sweep_exec
# passes "${GUEST_ARGS[@]}" quoted, so no word-splitting happens between this table and the sweep binary),
# F0_KNOWN (a bash array of "SEED@CUT=VIOLATION": a real bug of the system under test that a judge host reports at
# -faults 0 on exactly that seed, stopped at exactly CUT (the seed line's cut=), with exactly the one VIOLATION line
# VIOLATION (its class, node, frame and exit time, verbatim) besides "vacuous run" ones; sweep_preflight.sh stage (b)
# counts such a seed as known, not bad, and names it on its line; one entry per seed. Empty for every target without one;
# a row with one reads it through f0_known below).
#
# `mangosim sweep -args` (and natsim -args) takes ONE string and splits it on whitespace itself
# (strings.Fields in raftguest/scenario and adapters/nats/scenario). So the guest flags go in a single
# element, `-args "-hardened -getput=false"`, and each guest flag inside it must be free of spaces.
# -fs ext4 is the default disk model of the raft family (raft, raft-main, etcdraft, etcdraft-full): the posix model is
# stricter than real Linux (grounding.md row D1: file fsync does not commit the directory entry), and the overnight
# etcdraft-full amnesia seeds 26973 and 83807 were that artifact. ARGS="-liveness" (no -fs) gives the old posix arm.
# The targets, in the order of `target` below; sweep_preflight.sh takes its list (the usage line and the
# unknown-target message) from here, and accepts a target exactly when `target` does. sweep_preflight_test.sh
# checks this list against the case labels of `target`.
SWEEP_TARGETS="raft raft-main raft-x2 etcdraft etcdraft-full nats nats-clock1h nats-wq-control nats-wq-masked nats-eio-control nats-eio-masked nutsdb bbolt rosedb badger nsq pebble paxi memberlist"

# DRIVERS: the KINDs that are an adapter's own judge host, built from $PKG/cmd/$KIND (natsim: adapters/nats). They
# share one contract (driver): -wasm W -seeds A:B -j J ARGS -out DIR; one "seed=N ..." block per seed, a
# TOTAL line, CLASS/WCLASS lines; DIR/summary.jsonl, one shard.Record line per seed (the scripts read only that,
# never the log's seed lines: CLASSLIB_PY's driver_records); exit 0 all clean, 1 a seed not clean, 2 usage or a
# write error. CLASSLIB_PY's DRIVERS and DRIVER_TARGET name the same kinds (sweep_preflight_test.sh checks both).
DRIVERS="natsim paxisim"
is_driver() { case " $DRIVERS " in *" $1 "*) return 0 ;; esac; return 1; }

# f0_known TARGET: set F0_KNOWN to TARGET's entries from sweep_known.sh beside this file, which holds the entries of
# targets whose finding is not public yet (the public export leaves it out). Without the file F0_KNOWN stays empty,
# which fails closed: sweep_preflight.sh stage (b) then counts the seed as bad, never as known.
f0_known() {
  local f
  f=$(dirname "${BASH_SOURCE[0]}")/sweep_known.sh
  [ -f "$f" ] || return 0
  # shellcheck source=sweep_known.sh
  . "$f" "$1"
}

target() {
  # Every DEF_ROOT is $MANGOSIM_SWEEP_BASE/<the target's own directory>; unset or empty, the base is
  # ${TMPDIR:-/tmp}. A driver that keeps its sweeps somewhere else sets the base before it calls target.
  local sweep_base=${MANGOSIM_SWEEP_BASE:-${TMPDIR:-/tmp}}
  MODFILE=""; BUILDTAGS=""; MASKBUILD=""; KIND=mangosim; WASMNAME=guest.wasm; GUEST_ARGS=(-liveness -fs ext4); MAX_GB_DEF=""; F0_KNOWN=()
  case $TARGET in
    raft)      DEF_ROOT=$sweep_base/sweep12h; DEF_SLOTS=5; DEF_CHUNK=2000; MODFILE=targets/raft/modfiles/raft-4c8f61a.mod; PKG=./raftguest; WASMNAME=raft.wasm ;;
    raft-main) DEF_ROOT=$sweep_base/sweep-raft-main; DEF_SLOTS=2; DEF_CHUNK=900; MODFILE=targets/raft/modfiles/raft-main.mod; PKG=./raftguest ;;
    # raft-x2: the same raftguest as raft-main behind the mangosim_x2 build tag, so the guest's -store flag exists
    # (store_x2.go is the only file that defines it; server_x2.go/server.go are the R5-exception fork). The tag
    # needs raft-boltdb/v2 and raft-wal, which raft-main.mod does not require:
    # MODFILE=targets/raft/modfiles/raft-x2.mod. Arms by
    # ARGS: -args -store=bolt (raft-boltdb/v2 on bbolt) or -args -store=wal (raft-wal); the default -store=file
    # arm is raft-main's, so it is not a target of its own.
    raft-x2)   DEF_ROOT=$sweep_base/sweep-raft-x2; DEF_SLOTS=2; DEF_CHUNK=900; MODFILE=targets/raft/modfiles/raft-x2.mod; PKG=./raftguest; BUILDTAGS=mangosim_x2 ;;
    etcdraft)  DEF_ROOT=$sweep_base/sweep-etcdraft; DEF_SLOTS=2; DEF_CHUNK=8000; PKG=./adapters/etcdraft ;;
    # etcdraft-full: every fault and guest-mode flag the etcd guest + scenario really have, together (no TransferLeader or conf-change
    # flag exists; see the PR body). -mix lists every kind (ParseMix starts from zero, so omitted kinds are off).
    etcdraft-full) DEF_ROOT=$sweep_base/sweep-etcdraft-full; DEF_SLOTS=2; DEF_CHUNK=4000; PKG=./adapters/etcdraft
               # -args carries the guest's own flags: -hardened (PreVote + CheckQuorum) and -getput=false, because the guest's
               # -getput defaults to true and GET puts give false linearizability violations under -drop/-partdrop
               # (raftguest/workload/workload.go). One element, space-separated, each flag space-free.
               GUEST_ARGS=(-liveness -faults 8 -mix partition=3,oneway=2,leader=3,kill=2,power=3,powerall=1,pause=2,clock=2,slowdisk=2,diskfull=1,badrange=1,fsro=1,fsshutdown=1 -eio 0.0002 -enospc 0.0002 -lostfsync 0.0002 -fsyncerr linux -drop 0.0005 -partdrop -fs ext4 -args "-hardened -getput=false") ;;
    nats)      DEF_ROOT=$sweep_base/sweep-nats; DEF_SLOTS=1; DEF_CHUNK=900; KIND=natsim; PKG=./adapters/nats
               GUEST_ARGS=(-faults 4 -partdrop -eio 0.0002 -fs ext4) ;;
    # nats-clock1h: the nats target plus -clockmax 1h (the host's full clock draw; ~5x slower per seed, so a smaller chunk).
    nats-clock1h) DEF_ROOT=$sweep_base/sweep-nats-clock1h; DEF_SLOTS=1; DEF_CHUNK=200; KIND=natsim; PKG=./adapters/nats
               GUEST_ARGS=(-faults 4 -partdrop -eio 0.0002 -clockmax 1h -fs ext4) ;;
    # nats-wq-control / nats-wq-masked: the README "Known-bug masks" A/B pair (PR #402). Both run the stall+wq lane
    # (-faults 4 -sync always -eio 0.0002 -partdrop, -args "-wl stepdown,wq <mask token>") on the SAME masked build
    # (MASK=stall,nb1fix: nats-v2.15.2-masked.wasm), so the two arms are one binary. nats-wq-masked turns both masks on with
    # mask=stall,nb1fix. nats-wq-control carries the README's no-op token of the same length (mask=____________, 12 = len
    # stall,nb1fix): the gates are off, the argv length is equal (it moves NATS traces), so a class only one arm reports
    # follows the masks. The unmasked default guest is no control (its schedule diverges, seed 41 with no mask on).
    # The tokens are the only difference between the rows (sweep12h_test.sh checks that structurally, the armsof test). natsim refuses a
    # masked guest without a token and a token on an unmasked one (scenario.CheckMasks). MASKBUILD names the masks the
    # token turns on (not "all"), so a third mask would not be built in without a token for it.
    nats-wq-control) DEF_ROOT=$sweep_base/sweep-nats-wq-control; DEF_SLOTS=1; DEF_CHUNK=900; KIND=natsim; PKG=./adapters/nats; MASKBUILD=stall,nb1fix
               GUEST_ARGS=(-faults 4 -sync always -eio 0.0002 -partdrop -args "-wl stepdown,wq mask=____________") ;;
    nats-wq-masked) DEF_ROOT=$sweep_base/sweep-nats-wq-masked; DEF_SLOTS=1; DEF_CHUNK=900; KIND=natsim; PKG=./adapters/nats; MASKBUILD=stall,nb1fix
               GUEST_ARGS=(-faults 4 -sync always -eio 0.0002 -partdrop -args "-wl stepdown,wq mask=stall,nb1fix") ;;
    # nats-eio-control / nats-eio-masked: the same A/B pair as nats-wq-* above, on the disk-error-only lane
    # (-faults 0 -sync always -eio 0.00002, no -partdrop), one masked build for both arms (MASKBUILD=stall,nb1fix)
    # and the same no-op/masked token pair. These are targets rather than ARGS=... arms of nats because ARGS is
    # split on whitespace (read -r -a in sweep_preflight.sh), so it cannot carry an -args value with spaces.
    nats-eio-control) DEF_ROOT=$sweep_base/sweep-nats-eio-control; DEF_SLOTS=1; DEF_CHUNK=900; KIND=natsim; PKG=./adapters/nats; MASKBUILD=stall,nb1fix
               GUEST_ARGS=(-faults 0 -sync always -eio 0.00002 -args "-wl stepdown,wq mask=____________") ;;
    nats-eio-masked) DEF_ROOT=$sweep_base/sweep-nats-eio-masked; DEF_SLOTS=1; DEF_CHUNK=900; KIND=natsim; PKG=./adapters/nats; MASKBUILD=stall,nb1fix
               GUEST_ARGS=(-faults 0 -sync always -eio 0.00002 -args "-wl stepdown,wq mask=stall,nb1fix") ;;
    nutsdb)    DEF_ROOT=$sweep_base/sweep-nutsdb; DEF_SLOTS=1; DEF_CHUNK=4000; PKG=./adapters/nutsdb; WASMNAME=nutsdb.wasm
               MAX_GB_DEF=20
               # -restart-on-exit -restart-max 3: as bbolt and badger below (the same unread-fail-stop class, acked
               # restart-failed-open): a start that fails on an injected disk error after the guest's own retries is
               # retried, so the store is read back and judged; the kit keeps the restart-failed warning either way,
               # as the bbolt comment says.
               GUEST_ARGS=(-servers 1 -faults 4 -mix kill=3,power=3,slowdisk=1,clock=1 -eio 0.0002 -torn -tornprofile ordered -restart-on-exit -restart-max 3) ;;
    # bbolt: built through adapters/bbolt/build.sh (sweep_build). -fs ext4 is the real-filesystem crash profile (file
    # fsync commits the new name, as bbolt's own init fdatasync does on ext4 and XFS; the guest is unmodified bbolt).
    # Under the posix disk model bbolt never fsyncs my.db's directory entry, so about half the seeds lose every acked
    # put (posix-strict, untriaged; adapters/bbolt/README.md). Other arms by ARGS=...: xfs with -fs xfs, raw posix
    # without -fs, posix-strict with -args -syncdir (the guest fsyncs /data and / after every open at start).
    bbolt)     DEF_ROOT=$sweep_base/sweep-bbolt; DEF_SLOTS=1; DEF_CHUNK=2000; PKG=./adapters/bbolt; WASMNAME=bbolt.wasm
               MAX_GB_DEF=20
               # -restart-on-exit -restart-max 3: a start that fails on an injected disk error is retried, as systemd
               # Restart=on-failure would, so the store is read back and judged (a lost write the read-back finds is a
               # violation; unlike pebble's own check, the kit keeps the restart-failed warning on a clean read-back too,
               # so the seed stays inconclusive unless it violates); -restart-max counts every self-exit of the server
               # over the run, not only failed starts.
               GUEST_ARGS=(-servers 1 -faults 4 -mix kill=3,power=3,slowdisk=1,clock=1 -eio 0.0002 -torn -tornprofile ordered -fs ext4 -restart-on-exit -restart-max 3) ;;
    # rosedb: built through adapters/rosedb/build.sh (sweep_build; stock wasip1, rosedb is unpatched). -fs ext4 as bbolt:
    # rosedb and its wal never fsync a directory, so posix-strict loses every acked put of a new segment (adapters/rosedb/README.md).
    rosedb)    DEF_ROOT=$sweep_base/sweep-rosedb; DEF_SLOTS=1; DEF_CHUNK=2000; PKG=./adapters/rosedb; WASMNAME=rosedb.wasm
               MAX_GB_DEF=20
               # A registry target (targets/raft Families: `mangosim sweep -target rosedb`, the raft runner under its own
               # name), so -target leads the args: default_target_name and check_target_args refuse an ARGS that drops or
               # changes it (without it the sweep names and judges the run as the default raft target).
               GUEST_ARGS=(-target rosedb -servers 1 -faults 4 -mix kill=3,power=3,slowdisk=1,clock=1 -eio 0.0002 -torn -tornprofile ordered -fs ext4) ;;
    # badger: built through adapters/badger/build.sh (sweep_build): `mangosim build` applies the ristretto/v2 compat entry
    # (mmap), which a plain go build does not (ENOSYS at open). -fs ext4: the real-Linux crash profile (posix is stricter
    # than ext4 and xfs for un-dir-fsynced entries; 18/50 posix seeds died on that alone, see adapters/badger/README.md).
    badger)    DEF_ROOT=$sweep_base/sweep-badger; DEF_SLOTS=1; DEF_CHUNK=1000; PKG=./adapters/badger; WASMNAME=badger.wasm
               MAX_GB_DEF=20
               # -restart-on-exit -restart-max 3: as bbolt above (the same unread-fail-stop class, acked
               # restart-failed-open): the failed start is retried, so the store is read back and judged; the kit
               # keeps the restart-failed warning either way, as the bbolt comment says.
               # A registry target (targets/raft Families: `mangosim sweep -target badger`, the raft runner under its own
               # name), so -target leads the args: default_target_name and check_target_args refuse an ARGS that drops or
               # changes it (without it the sweep names and judges the run as the default raft target).
               GUEST_ARGS=(-target badger -servers 1 -faults 4 -mix kill=3,power=3,slowdisk=1,clock=1 -eio 0.0002 -torn -tornprofile ordered -fs ext4 -restart-on-exit -restart-max 3) ;;
    # nsq: adapters/nsq (nsqd v1.3.0, mem-queue-size 0 so every accepted PUB is on the diskqueue, sync-every 1; one server and a
    # never-faulted client). The registry target targets/nsq (`mangosim sweep -target nsq`) judges each seed with the nsq checker
    # (targets/nsq/check). Built by adapters/nsq/build.sh (`mangosim build`). -fs ext4: the real-Linux crash
    # profile, as for badger and bbolt (nsqd's diskqueue renames its metadata file without a directory fsync).
    # -stop 47s: the consume window (dump 12 s + the guest's 30 s dumpWindow) + 5 s margin, so the client's decision lands in the
    # trace (nsqadapter.StopFloor; also the target's own default stop, pinned against this row by targets/nsq's TestDefaultsAreSweepRow
    # and adapters/nsq's TestDefaultStopCoversDumpWindow).
    nsq)       DEF_ROOT=$sweep_base/sweep-nsq; DEF_SLOTS=1; DEF_CHUNK=1000; KIND=mangosim; PKG=./adapters/nsq; WASMNAME=nsq.wasm
               MAX_GB_DEF=20
               GUEST_ARGS=(-target nsq -servers 1 -faults 4 -mix kill=3,power=3,slowdisk=1,clock=1 -eio 0.0002 -torn -tornprofile ordered -fs ext4 -stop 47s) ;;
    # pebble: `mangosim sweep -target pebble` (targets/pebble) judges each seed with the pebble checker (targets/pebble/check):
    # the generic checker.Check lacks its fail-stop window, open-teardown-panic and read-back rule, so it called the
    # Findings-1 trace (testdata seed 32) inconclusive and read-back fail-stops inconclusive (review 779). The guest is
    # built by adapters/pebble/build.sh (`mangosim build` applies the compat entries a plain wasip1 build lacks). The args
    # are the target's defaults plus -eio 0.00005, the adapter's target arm (README "Sweep target"): a quarter of bbolt's, as
    # pebble fsyncs every write and fail-stops on an injected EIO; -fsyncerr linux, -fs ext4, the real-Linux profile.
    # DEF_CHUNK 1700: ~41 min at the 0.69 seeds/s (sweep config, -j 4) of sweep_preflight.sh pebble on the VM, 2 of 2 runs
    # (measured under the pebblesim driver this target replaced).
    pebble)    DEF_ROOT=$sweep_base/sweep-pebble; DEF_SLOTS=1; DEF_CHUNK=1700; KIND=mangosim; PKG=./adapters/pebble; WASMNAME=pebble.wasm
               MAX_GB_DEF=20
               # -restart-on-exit -restart-max 3: a start that fails on an injected disk error is retried, as systemd
               # Restart=on-failure would, so the store is read back and judged instead of inconclusive; -restart-max
               # counts every self-exit of the server over the run, not only failed starts.
               GUEST_ARGS=(-target pebble -servers 1 -faults 4 -mix kill=3,power=3,slowdisk=1,clock=1 -eio 0.00005 -torn -tornprofile ordered -fsyncerr linux -fs ext4 -restart-on-exit -restart-max 3) ;;
    # paxi: adapters/paxi/cmd/paxisim judges each seed with the paxi checker through the adapter's RunCut (stop-at-panic,
    # and the re-run of a run stopped at the wall bound; adapters/paxi/README.md "Crashed runs"), which `mangosim sweep`
    # lacks. The args are paxisim's defaults: the adapter's faulted arm and -spinyield 500ms (a crashed replica's peers
    # spin on the dead connection). F0_KNOWN: the known faults-0 violation, pinned by its exact VIOLATION line and
    # its cut=, read from sweep_known.sh (f0_known); the sweep still reports it. The pins move with host, guest or
    # toolchain changes: refresh them per adapters/paxi/README.md "Refreshing the known entry". DEF_CHUNK 3500: ~36 min at the 1.60 seeds/s
    # (sweep config, -j 4) of sweep_preflight.sh paxi on the VM (r428-pf-paxi).
    paxi)      DEF_ROOT=$sweep_base/sweep-paxi; DEF_SLOTS=1; DEF_CHUNK=3500; KIND=paxisim; PKG=./adapters/paxi; WASMNAME=paxi.wasm
               MAX_GB_DEF=8
               F0_KNOWN=(); f0_known paxi
               GUEST_ARGS=(-servers 3 -faults 4 -mix partition=3,oneway=2,pause=2,clock=1 -spinyield 500ms) ;;
    # memberlist: the registry target targets/memberlist (mangosim sweep -target memberlist) judges each seed with its checker
    # (no disk, so no -fs; ~5 s per seed, hence a smaller chunk). The guest flags are the target's defaults (also its sweep mix).
    memberlist) DEF_ROOT=$sweep_base/sweep-memberlist; DEF_SLOTS=1; DEF_CHUNK=300; KIND=mangosim; PKG=./adapters/memberlist; WASMNAME=memberlist.wasm
               GUEST_ARGS=(-target memberlist -servers 5 -faults 4 -mix partition=3,oneway=2,kill=2,pause=2,clock=2 -stop 60s) ;;
    *) echo "unknown TARGET '$TARGET' (${SWEEP_TARGETS// / | })" >&2; exit 2 ;;
  esac
}

# default_target_name: the target name TARGET's own default guest args carry as `-target <name>` or
# `-target=<name>` (pebble, badger and rosedb: the registry targets swept as `mangosim sweep -target <name>`), or nothing when they
# carry no -target (raft and the rest: a guest run without -target is judged and named by the default raft
# target, whatever TARGET the root runs). check_target_args and the drivers' written-directory checks both
# read the table through this, so they cannot drift. Needs TARGET set; the table is re-read in a subshell, so
# the caller's effective GUEST_ARGS are not touched.
default_target_name() {
  local -a dflt
  local i name=""
  mapfile -t dflt < <( ( target; printf '%s\n' ${GUEST_ARGS[@]+"${GUEST_ARGS[@]}"} ) 2>/dev/null )
  for ((i = 0; i < ${#dflt[@]}; i++)); do
    case ${dflt[$i]} in
      -target)   name=${dflt[$((i + 1))]:-} ;;
      -target=*) name=${dflt[$i]#-target=} ;;
    esac
  done
  printf '%s\n' "$name"
}

# check_target_args ARGS...: refuse (exit 2) when the effective guest args drop or change a -target flag the
# target's own default args carry (pebble, badger, rosedb: GUEST_ARGS starts `-target <name>`). ARGS (sweep12h.sh,
# sweep_preflight.sh) replaces the default guest args wholesale, so an ARGS without the flag runs the guest
# under `mangosim sweep`'s default raft checker: every record says target raft with ops=0 and the run is vacuous,
# with no error (a real 1000-seed TARGET=pebble run on 9e5dc88e did exactly that). Fail closed, never add the
# flag silently: the refusal names TARGET, the flag and ARGS, and it fires before any build or seed. A
# target whose defaults carry no -target (raft and the rest) passes unchanged. Needs TARGET set; the defaults
# are re-read in a subshell (default_target_name), so the caller's effective GUEST_ARGS are not touched.
#
# This is the cheap EARLY refusal, not the authority: bash can never copy Go's flag parser exactly, so the
# real parser and the real output decide — `mangosim sweep` refuses leftover words after the flags
# (cmd/mangosim/sweep.go), sweep12h.sh fails a registry chunk whose sweep wrote another target's directory, and
# sweep_preflight.sh refuses a record whose "target" is not the expected one. What bash does read, it reads
# like Go where it can: all four spellings count (-target pebble, -target=pebble, --target pebble,
# --target=pebble; Go's flag package reads one dash and two alike), the LAST one wins as in Go, and parsing
# stops at a bare -- (Go's terminator). One rule is deliberately stricter than Go: a flag word directly
# before a -target spelling is not trusted, because Go lets a non-boolean flag eat the -target as its value
# (`-fs -target pebble` reads fs="-target" and never sees the flag), and bash cannot tell those flags from
# boolean ones — so ANY word there that starts with - and has no = (a -flag=v carries its value inside the
# word) makes ARGS unreadable and the check refuses.
check_target_args() {
  local a name eff="" want="" prev="" bad=""
  name=$(default_target_name)
  [ -n "$name" ] || return 0  # the target's defaults carry no -target flag: ARGS is free to hold anything
  for a in "$@"; do
    if [ -n "$want" ]; then eff=$a; want=""; prev=$a; continue; fi  # the value of the -target word just before
    case $a in
      --) break ;;  # Go's flag terminator: nothing after it is a flag
      -target|--target|-target=*|--target=*)
        case $prev in
          -*[=]*) ;;  # -flag=v: its value is inside the word, so the next word is free
          -*) bad=$prev ;;  # may be a value-taking flag about to eat this -target; bash cannot tell, refuse
        esac
        case $a in
          *=*) eff=${a#*-target=} ;;
          *) want=x ;;  # the value is the next word
        esac ;;
    esac
    prev=$a
  done
  [ -z "$bad" ] || { echo "check_target_args: TARGET=$TARGET must keep '-target $name' in its guest args: ARGS='${ARGS-}' is unreadable, the word '$bad' before a -target may take it as its value (-fs -target pebble: Go reads fs=-target); give that flag its value with =, or drop the -target" >&2; exit 2; }
  [ -z "$want" ] || { echo "check_target_args: TARGET=$TARGET must keep '-target $name' in its guest args: ARGS='${ARGS-}' ends in -target with no value" >&2; exit 2; }
  [ -n "$eff" ] || { echo "check_target_args: TARGET=$TARGET must keep '-target $name' in its guest args: the target's default args carry it, and without it the guest runs under the default raft checker (every seed vacuous, ops=0, no error); ARGS='${ARGS-}' carries no -target flag" >&2; exit 2; }
  [ "$eff" = "$name" ] || { echo "check_target_args: TARGET=$TARGET must keep '-target $name' in its guest args: the target's defaults carry it; ARGS='${ARGS-}' names target '$eff' instead" >&2; exit 2; }
}

# seed_timeout_flags PREEMPT ARGS...: the per-seed wall limit flags both sweep scripts add by default, in
# SEED_TIMEOUT_FLAGS (empty = add nothing), or exit 2 on a malformed knob before any build. Both call this
# one: sweep12h.sh passes PREEMPT=0 (never), sweep_preflight.sh ${SWEEP_SEED_PREEMPT:-1}. SWEEP_SEED_TIMEOUT
# (default 2m) becomes `mangosim sweep`'s -seed-timeout: checked only at scheduler steps otherwise, a guest
# that spins without yielding is not bounded by it (a pebble preflight seed ran 25 min on 2026-11-19); the
# preflight also passes -seed-timeout-preempt (~2.6x the run time, trace hashes unchanged). Only KIND=mangosim
# gets the flag (a judge host refuses it); a caller's -seed-timeout in the effective args (any of the four
# spellings) wins, and an empty SWEEP_SEED_TIMEOUT or 0 adds nothing (main's behaviour). Not a Go duration:
# exit 2 naming the variable (stricter than Go's parser: no bare number, no leading-dot value); so is a
# PREEMPT that is not 0 or 1.
seed_timeout_flags() {
  SEED_TIMEOUT_FLAGS=()
  local preempt=$1 t a
  shift
  case $preempt in 0 | 1) ;; *) echo "seed_timeout_flags: SWEEP_SEED_PREEMPT must be 0 or 1, got '$preempt'" >&2; exit 2 ;; esac
  t=${SWEEP_SEED_TIMEOUT-2m}  # no :-: an empty value is "off", not the default
  [ -n "$t" ] && [ "$t" != 0 ] || return 0
  if ! [[ $t =~ ^-?[0-9]+(\.[0-9]+)?(ns|us|ms|s|m|h)([0-9]+(\.[0-9]+)?(ns|us|ms|s|m|h))*$ ]]; then
    echo "seed_timeout_flags: SWEEP_SEED_TIMEOUT is not a Go duration, got '$t' (want one like 2m or 90s; empty or 0 adds nothing)" >&2
    exit 2
  fi
  [ "$KIND" = mangosim ] || return 0
  for a in "$@"; do
    case $a in -seed-timeout | --seed-timeout | -seed-timeout=* | --seed-timeout=*) return 0 ;; esac
  done
  SEED_TIMEOUT_FLAGS=(-seed-timeout "$t")
  [ "$preempt" = 1 ] && SEED_TIMEOUT_FLAGS+=(-seed-timeout-preempt)
  return 0
}

# sweep_build SRC BINDIR WASM: build the guest to WASM and the host binary (mangosim, and for a KIND of DRIVERS that
# judge host) into BINDIR, from the mangosim checkout SRC. Needs KIND MODFILE PKG from target.
sweep_build() {
  local src=$1 bindir=$2 wasm=$3
  mkdir -p "$bindir" || return 1
  rm -f "$wasm"  # so the check below proves THIS build wrote $wasm, not a stale one
  ( cd "$src" || exit 1
    if [ "$KIND" = natsim ]; then
      # MASK is set either way, so a MASK left in the caller's environment cannot change which guest a target gets;
      # MASKBUILD (the target's) picks build.sh's MASK, and with it the artifact name (-masked when masks are built in).
      ( cd adapters/nats && MASK=${MASKBUILD:-none} ./build.sh && go build -o "$bindir/natsim" ./cmd/natsim ) || exit 1
      cp "adapters/nats/nats-v2.15.2${MASKBUILD:+-masked}.wasm" "$wasm" || exit 1
    elif is_driver "$KIND"; then
      # paxisim: the adapter's build.sh (it takes the output path) and its cmd/$KIND.
      ( cd "$PKG" && bash ./build.sh "$wasm" && go build -o "$bindir/$KIND" "./cmd/$KIND" ) || exit 1
    elif [ -f "$PKG/build.sh" ]; then
      # An adapter with its own build.sh (bbolt: `mangosim build`, which applies the compat overlays a plain wasip1
      # go build does not; nutsdb). build.sh takes the output path; WASM must be absolute.
      ( cd "$PKG" && bash ./build.sh "$wasm" ) || exit 1
    elif [ -f "$PKG/go.mod" ]; then
      # An adapter that is its own module and has no build.sh: the same flags, output to the root.
      # Every guest build is path-independent (-trimpath -buildvcs=false): the wasm, hence the image and
      # every trace_sha256, is a function of the source tree and toolchain, not of the build dir (xmach 2026-11-12).
      ( cd "$PKG" && GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false -o "$wasm" ./guest ) || exit 1
    elif [ -n "$BUILDTAGS" ]; then
      # A tagged guest build (raft-x2): the compat overlay of the target's modfile (a plain build lacks the
      # wasip1 patches; see compat/mkoverlay), then the flags gw() of lab/scripts/pilot-a2/run.sh uses, so the
      # wasm does not depend on the overlay dir (-guest) or the checkout path (-trimpath).
      local ovflags
      ovflags=$(go run ./compat/mkoverlay -guest -modfile "$MODFILE" -o "$bindir/overlay") || exit 1
      # shellcheck disable=SC2086  # ovflags is go's own printed flag list, split on words
      GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false $ovflags -tags "$BUILDTAGS" -o "$wasm" "$PKG" || exit 1
    else
      GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false ${MODFILE:+-modfile=$MODFILE} -o "$wasm" "$PKG" || exit 1
    fi
    go build -o "$bindir/mangosim" ./cmd/mangosim || exit 1 )
  [ $? -eq 0 ] || return 1
  [ -s "$wasm" ] || { echo "sweep_build: the $TARGET build did not write $wasm" >&2; return 1; }
}

# sweep_exec BINDIR WASM SEEDS J OUT LOG GUEST_ARGS...: the command line of one chunk (SEEDS is a range
# A:B), output to LOG. Needs KIND. The image is read from BINDIR/image. Returns the command's rc.
sweep_exec() {
  local bindir=$1 wasm=$2 seeds=$3 j=$4 out=$5 log=$6
  shift 6
  if is_driver "$KIND"; then
    GOMAXPROCS=$j "$bindir/$KIND" -wasm "$wasm" -seeds "$seeds" -j "$j" "$@" -out "$out" > "$log" 2>&1
  else
    GOMAXPROCS=$j "$bindir/mangosim" sweep -shard "$(cat "$bindir/image")" -wasm "$wasm" \
      -seeds "$seeds" -j "$j" "$@" -out "$out" > "$log" 2>&1
  fi
}

# registry_targets_json: the targets/ registry's names as `mangosim targets -json` prints them, validated, for
# SWEEP_REGISTRY_JSON. SWEEP_MANGOSIM names the binary (sweep12h.sh sets it to the $BIN/mangosim the run itself
# built or resumed with), so the classlib below reads the registry of the mangosim that wrote the records, not
# a copy of the list kept here (a target that joins the registry is in the binary's answer already). Fails
# closed — one line on stderr, rc 2 — on a nonzero rc, a non-array, an empty array, an element that is not
# an object or has no non-empty string name: never an empty list, which would silently demote every
# registry record to the summary parse. Also refuses (same way) a name with no sweep row in SWEEP_TARGETS
# above: a target that joins the registry without a row is drift, loud, here (the D8 guard; a row without a
# registry target stays fine — most rows are guests the default target judges). Prints the JSON as one line
# (extra element fields kept: mangosim's shape is additive).
registry_targets_json() {
  local out rc
  [ -n "${SWEEP_MANGOSIM:-}" ] || { echo "registry_targets_json: SWEEP_MANGOSIM is not set (the mangosim whose targets -json to read)" >&2; return 2; }
  out=$("$SWEEP_MANGOSIM" targets -json 2>&1); rc=$?
  [ "$rc" -eq 0 ] || { echo "registry_targets_json: '$SWEEP_MANGOSIM targets -json' exited $rc: $(printf '%s' "$out" | head -c 200 | tr '\n' ' ')" >&2; return 2; }
  [ -n "$out" ] || { echo "registry_targets_json: '$SWEEP_MANGOSIM targets -json' printed no JSON" >&2; return 2; }
  printf '%s\n' "$out" | SWEEP_TARGETS="$SWEEP_TARGETS" python3 -I -c '
import json, os, sys
def bad(msg):
    sys.exit("registry_targets_json: %s" % msg)
try:
    arr = json.load(sys.stdin)
except ValueError as e:
    bad("the JSON does not load: %s" % e)
if not isinstance(arr, list):
    bad("not a JSON array: %r" % (arr,))
if not arr:
    bad("the array is empty")
names = []
for el in arr:
    if not isinstance(el, dict):
        bad("an element is not an object: %r" % (el,))
    n = el.get("name")
    if not isinstance(n, str) or not n:
        bad("an element has no non-empty string name: %r" % (el,))
    names.append(n)
rows = os.environ.get("SWEEP_TARGETS", "").split()
missed = [n for n in names if n not in rows]
if missed:
    bad("%s is in the registry but has no sweep row (SWEEP_TARGETS): a target that joins the registry needs one" % ", ".join(missed))
# the set the classlib reads is the names minus the default target (raft, DEFAULT_TARGET in the python
# half): only the default in the answer is an empty set, refused here too — the same silent demotion the
# empty-array check above refuses, one subtraction later.
if not [n for n in names if n != "raft"]:
    bad("the registry is the default target (raft) alone: the set after keeping it out would be empty (every registry record would read through the summary parse)")
print(json.dumps(arr))
' || return 2
}

# DRIVERREC_PY: the record readers, python, the part of CLASSLIB_PY (below, which starts with it) that
# sweep_preflight.sh's analyse() runs on its own (python3 -I with SWEEP_DRIVERREC=$DRIVERREC_PY): it needs
# SWEEP_DRIVERS, not the registry. driver_records reads the judge hosts' chunks (driver.Main's
# out/summary.jsonl); mangosim_records the mangosim shards' (shard.Run's summary.jsonl), whose PR-4 fields it
# requires (fail closed: a record without them is from a shard written before refactor step 15 PR-4).
IFS= read -r -d '' DRIVERREC_PY <<'DRIVERREC_EOF' || true  # read -d '' returns 1 at the end of input
import json, os

# The judge-host KINDs (the shell DRIVERS above, read from SWEEP_DRIVERS so the list lives once: the driver
# exports it for every classlib invocation; sweep_preflight_test.sh checks the two agree): their chunks are
# read from the one records file driver.Main writes (driver_records below), not from the mangosim shard layout.
# A missing or empty value raises, never an empty tuple — an empty tuple would read a judge host's chunk from
# shard summary.jsonl files that do not exist.
_drivers = os.environ["SWEEP_DRIVERS"].split()
if not _drivers:
    raise ValueError("SWEEP_DRIVERS is empty (the shell DRIVERS list, sweep_lib.sh)")
DRIVERS = tuple(_drivers)

# DRIVER_TARGET: the record target (driver.Target.Name) each judge host writes. A kind it lacks raises in
# driver_records (fail closed); sweep_lib_test.sh checks its keys are the shell DRIVERS.
DRIVER_TARGET = {"natsim": "nats", "paxisim": "paxi"}

def check_record(rec, where):
    """The type and consistency rules of one judge-host record, fail closed (driver_records checks every
    record before any verdict is read; the review-#1105 probe records each raise). A record writer that
    drifts — OK set beside Classes or Known, a violations count that is not an int — raised nothing
    before #1105 and its seed counted clean in --report, --ab, the preflight and chunk_classes (no class,
    so the saturation stop never saw it); an error beside a violation count or classes raised nothing
    until the errored-consistency check below (the record writes an errored run as Seed, Target and
    Error alone, driver.go, so the writer never puts them together). Every field is checked when the
    record carries it (json null counts as carried and raises); a record without ok never reads clean
    either — driver_rec_verdict's fallthrough makes it bad — so a writer that drops OK fails closed at
    the verdict layer. Raises ValueError naming the field; where names the record's place
    (driver_records: the records file's path:line)."""
    if "ok" in rec:
        ok = rec["ok"]
        if type(ok) is not bool:
            raise ValueError("%s: ok %r is not a bool" % (where, ok))
    else:
        ok = False
    if "violations" in rec:
        nv = rec["violations"]
        if type(nv) is not int or nv < 0:
            raise ValueError("%s: violations %r is not a non-negative int (a bool is not an int)" % (where, nv))
    if "client_ops" in rec:
        nc = rec["client_ops"]
        if type(nc) is not int or nc < 0:
            raise ValueError("%s: client_ops %r is not a non-negative int (a bool is not an int)" % (where, nc))
    for f in ("classes", "inconclusive", "known"):
        if f in rec and (not isinstance(rec[f], list) or any(not isinstance(c, str) or not c for c in rec[f])):
            raise ValueError("%s: %s %r is not a list of non-empty strings" % (where, f, rec[f]))
    if "error" in rec and not isinstance(rec["error"], str):
        raise ValueError("%s: error %r is not a string" % (where, rec["error"]))
    if ok:  # a clean seed: no class, no known rows, no warning, no error, no violation count
        for f in ("classes", "known", "inconclusive"):
            if rec.get(f):
                raise ValueError("%s: ok with %s %r" % (where, f, rec[f]))
        if rec.get("error"):
            raise ValueError("%s: ok with error %r" % (where, rec["error"]))
        if rec.get("violations"):
            raise ValueError("%s: ok with violations %r" % (where, rec["violations"]))
    if rec.get("error"):  # an errored seed carries no violation count and no classes: the record (driver.go)
        # writes Seed, Target and Error alone for an errored run (it returns before tallying), so a count
        # or class beside an error is a writer drift, never a judged violation an errored seed smuggled in
        if rec.get("violations", 0) > 0:
            raise ValueError("%s: error with violations %r" % (where, rec["violations"]))
        if rec.get("classes"):
            raise ValueError("%s: error with classes %r" % (where, rec["classes"]))
    if rec.get("classes"):  # classes need the count beside them (probe 4: classes, no count)
        nv2 = rec.get("violations")
        if type(nv2) is not int or nv2 <= 0:
            raise ValueError("%s: classes %r with violations %r (classes need violations > 0)" % (where, rec["classes"], nv2))
    # not the reverse: violations > 0 without classes is the driver's unclassified crash record
    # (driver.record: Violations = max(len(Classes), 1); classes is omitempty), which must keep reading
    # bad, unrecognised — never raise (mkarm's N^ seed, sweep12h_test.sh section 14 B5/B7).

def driver_records(d, kind):
    """The records of one judge-host chunk dir d: d/out/summary.jsonl, one shard.Record JSON line per seed, as
    driver.Main writes them (refactor step 15 PR-3). Fails closed, raising with the chunk's path, on: no file (a
    chunk from before PR-3, or a run that never started: read its `classes` file instead, root_classes does),
    a directory in its place, an empty file, a last line without its newline (truncated), a blank line, a line
    with leading or trailing whitespace (CRLF included: Go writes neither), a line that is not one JSON object
    (a `# comment`, two objects), a record whose target is not this kind's (DRIVER_TARGET: an unknown target, or
    a prefix or extension of the right one), a seed that is not a non-negative int, a seed twice, or a
    record whose fields are mistyped or contradict each other (check_record: ok not a bool, a violations
    or client_ops count that is not a non-negative int, classes/inconclusive/known that are not lists of
    non-empty strings, an error that is not a string, OK beside any of them, an error beside a violation
    count or classes (the driver writes an errored run as Seed, Target and Error alone), or classes without
    the count beside them — one-directional: violations > 0 without classes is the driver's unclassified
    crash record and keeps reading bad, unrecognised). Extra
    fields are read past (shard.Record is additive; the known fields decide)."""
    if kind not in DRIVER_TARGET:
        raise ValueError("%s: judge host %r has no record target (DRIVER_TARGET, sweep_lib.sh)" % (d, kind))
    p = os.path.join(d, "out", "summary.jsonl")
    if not os.path.exists(p):
        raise ValueError("%s: judge-host chunk with neither a classes file nor out/summary.jsonl (written by the driver since refactor step 15 PR-3; the log is not read)" % d)
    if not os.path.isfile(p):
        raise ValueError("%s: not a file" % p)
    data = open(p, "rb").read().decode("utf-8", "replace")
    if not data:
        raise ValueError("%s: empty (a finished chunk has a record per seed)" % p)
    if not data.endswith("\n"):
        raise ValueError("%s: the last line has no newline (truncated)" % p)
    want, recs, seen = DRIVER_TARGET[kind], [], set()
    for i, ln in enumerate(data[:-1].split("\n"), 1):
        if not ln or ln != ln.strip():
            raise ValueError("%s:%d: a blank line or one with surrounding whitespace: %r" % (p, i, ln[:80]))
        try:
            rec = json.loads(ln)
        except ValueError as e:
            raise ValueError("%s:%d: not one JSON record (%s): %r" % (p, i, e, ln[:80]))
        if not isinstance(rec, dict):
            raise ValueError("%s:%d: not a JSON object: %r" % (p, i, ln[:80]))
        if rec.get("target") != want:
            raise ValueError("%s:%d: target %r, not %r (the %s judge host's)" % (p, i, rec.get("target"), want, kind))
        seed = rec.get("seed")
        if type(seed) is not int or seed < 0:
            raise ValueError("%s:%d: seed %r is not a non-negative integer" % (p, i, seed))
        if seed in seen:
            raise ValueError("%s:%d: seed %d twice" % (p, i, seed))
        seen.add(seed)
        check_record(rec, "%s:%d" % (p, i))
        recs.append(rec)
    return recs

# The report row labels a bad mangosim record's buckets field may carry (shard.Record.Buckets,
# checker.Bucket): a liveness class's subclass, with " [damaged]" for a core wedged by its own
# fault; any other class "-" or "[amnesia]" (a violation tagged node-amnesia). An allowlist: any
# other label raises.
LIVE_KINDS = ("no core leader", "leader without commit", "client stuck", "no progress", "other liveness")
BUCKET_LABELS = {"liveness": frozenset(k + d for k in LIVE_KINDS for d in ("", " [damaged]"))}
SAFETY_LABELS = frozenset(("-", "[amnesia]"))

def mangosim_records(p, buckets=False):
    """The records of one mangosim shard summary.jsonl file (shard.Record, one JSON line per seed), fail
    closed, raising with the file's path:line, on the line shapes driver_records refuses (no file, a
    directory in its place, an empty file, a truncated last line, a blank or whitespace-padded line, a
    line that is not one JSON object, a seed that is not a non-negative int, a seed twice), on a mistyped
    field (ok not a bool, a violations/client_ops count that is not a non-negative int, classes or
    inconclusive or known or harness_error that is not a list of non-empty strings, an error or target
    that is not a string), and on the PR-4 field rules (refactor step 15 PR-4: the readers read the
    record's fields, never the summary string):
      amnesia_tagged, amnesia_untagged (non-negative ints) and liveness_damaged (a bool) on every
      record: the shard always writes them (no omitempty), so a record without them is from a shard
      written before PR-4, whose readers are gone;
      a clean record (ok true, no violations) carries client_ops > 0 — the ops guard, the value
      checker.Report.ClientOps holds (a run the target judged vacuous is an errored record, never
      clean, so an ok record with no workload is a writer this reader does not know);
      a bad record (violations > 0) carries its classes (the shard writes them for every target);
      a record's buckets (class -> report row labels, per violation) cover exactly its classes, each
      a non-empty list of distinct labels from BUCKET_LABELS/SAFETY_LABELS, and agree with the tag
      counts (an "[amnesia]" label iff amnesia_tagged > 0; for a checker that tags, a label other
      than "[amnesia]" iff amnesia_untagged > 0; a " [damaged]" label iff liveness_damaged); a clean
      record carries none; with buckets=True (the report, the one reader that files rows by them) a
      bad record without buckets raises too;
      a record that is not ok, has no violations, no inconclusive and no harness_error is a writer
      this reader does not know: raised, never read as bad.
    Extra fields are read past (shard.Record is additive; the known fields decide)."""
    if not os.path.exists(p):
        raise ValueError("%s: no summary.jsonl (a shard that never ran, or a root from before the shard wrote one)" % p)
    if not os.path.isfile(p):
        raise ValueError("%s: not a file" % p)
    data = open(p, "rb").read().decode("utf-8", "replace")
    if not data:
        raise ValueError("%s: empty (a finished chunk has a record per seed)" % p)
    if not data.endswith("\n"):
        raise ValueError("%s: the last line has no newline (truncated)" % p)
    recs, seen = [], set()
    for i, ln in enumerate(data[:-1].split("\n"), 1):
        if not ln or ln != ln.strip():
            raise ValueError("%s:%d: a blank line or one with surrounding whitespace: %r" % (p, i, ln[:80]))
        try:
            rec = json.loads(ln)
        except ValueError as e:
            raise ValueError("%s:%d: not one JSON record (%s): %r" % (p, i, e, ln[:80]))
        if not isinstance(rec, dict):
            raise ValueError("%s:%d: not a JSON object: %r" % (p, i, ln[:80]))
        seed = rec.get("seed")
        if type(seed) is not int or seed < 0:
            raise ValueError("%s:%d: seed %r is not a non-negative integer" % (p, i, seed))
        if seed in seen:
            raise ValueError("%s:%d: seed %d twice" % (p, i, seed))
        seen.add(seed)
        w = "%s:%d" % (p, i)
        if "ok" in rec and type(rec["ok"]) is not bool:
            raise ValueError("%s: ok %r is not a bool" % (w, rec["ok"]))
        for f in ("violations", "client_ops"):
            if f in rec and (type(rec[f]) is not int or rec[f] < 0):
                raise ValueError("%s: %s %r is not a non-negative int (a bool is not an int)" % (w, f, rec[f]))
        for f in ("classes", "inconclusive", "known", "harness_error"):
            if f in rec and (not isinstance(rec[f], list) or any(not isinstance(c, str) or not c for c in rec[f])):
                raise ValueError("%s: %s %r is not a list of non-empty strings" % (w, f, rec[f]))
        for f in ("error", "target"):
            if f in rec and not isinstance(rec[f], str):
                raise ValueError("%s: %s %r is not a string" % (w, f, rec[f]))
        # The PR-4 fields, on every record (the shard writes them, no omitempty): a record without
        # them is from a shard written before refactor step 15 PR-4, whose readers are gone.
        for f in ("amnesia_tagged", "amnesia_untagged"):
            if f not in rec or type(rec[f]) is not int or rec[f] < 0:
                raise ValueError("%s: %s %r is not a non-negative int (absent: a record written before refactor step 15 PR-4, whose readers are gone)" % (w, f, rec.get(f)))
        if type(rec.get("liveness_damaged")) is not bool:
            raise ValueError("%s: liveness_damaged %r is not a bool (absent: a record written before refactor step 15 PR-4, whose readers are gone)" % (w, rec.get("liveness_damaged")))
        ok = rec.get("ok", False)
        nviol = rec.get("violations", 0)
        if ok:
            for f in ("classes", "known", "inconclusive", "buckets"):
                if rec.get(f):
                    raise ValueError("%s: ok with %s %r" % (w, f, rec[f]))
            if rec.get("error"):
                raise ValueError("%s: ok with error %r" % (w, rec["error"]))
            if nviol:
                raise ValueError("%s: ok with violations %r" % (w, nviol))
            # The ops guard: a clean record's client_ops. Absent (omitempty at 0) is a root written
            # before PR-4; present at 0 is no workload, which a writer that marks the record ok
            # contradicts (a vacuous run is an errored record).
            if "client_ops" not in rec:
                raise ValueError("%s: seed %d: clean record without client_ops (a record written before refactor step 15 PR-4, whose readers are gone)" % (w, seed))
            if rec["client_ops"] <= 0:
                raise ValueError("%s: seed %d: clean record with client_ops=%d (no workload ran)" % (w, seed, rec["client_ops"]))
        if nviol > 0 and (not isinstance(rec.get("classes"), list) or not rec["classes"]):
            raise ValueError("%s: violations %d without a classes list (the shard writes one for every target; absent: a record written before refactor step 15 PR-4, whose readers are gone)" % (w, nviol))
        if "buckets" in rec:
            b = rec["buckets"]
            if not isinstance(b, dict) or not b:
                raise ValueError("%s: buckets %r is not a non-empty object of class -> labels" % (w, b))
            if set(b) != set(rec.get("classes") or []):
                raise ValueError("%s: buckets classes %r are not the record's classes %r" % (w, sorted(b), rec.get("classes")))
            for k in sorted(b):
                ls, allowed = b[k], BUCKET_LABELS.get(k, SAFETY_LABELS)
                if not isinstance(ls, list) or not ls or len(set(map(repr, ls))) != len(ls) or any(type(l) is not str or l not in allowed for l in ls):
                    raise ValueError("%s: buckets[%r] %r is not a non-empty list of distinct labels from %s" % (w, k, ls, sorted(allowed)))
            labels = [l for k in sorted(b) for l in b[k]]
            if ("[amnesia]" in labels) != (rec["amnesia_tagged"] > 0):
                raise ValueError("%s: buckets %r disagree with amnesia_tagged=%d (an [amnesia] label iff a tagged violation)" % (w, b, rec["amnesia_tagged"]))
            if rec["amnesia_tagged"] + rec["amnesia_untagged"] > 0 and any(l != "[amnesia]" for l in labels) != (rec["amnesia_untagged"] > 0):
                raise ValueError("%s: buckets %r disagree with amnesia_untagged=%d (a label other than [amnesia] iff an untagged violation)" % (w, b, rec["amnesia_untagged"]))
            if any(l.endswith(" [damaged]") for l in labels) != rec["liveness_damaged"]:
                raise ValueError("%s: buckets %r disagree with liveness_damaged=%r (a [damaged] label iff a damaged liveness violation)" % (w, b, rec["liveness_damaged"]))
        elif buckets and nviol > 0:
            raise ValueError("%s: violations %d without buckets (a record written before refactor step 15 PR-4's per-class buckets, whose report reader is gone)" % (w, nviol))
        if not ok and nviol == 0 and not rec.get("inconclusive") and not rec.get("harness_error") and not rec.get("error"):
            raise ValueError("%s: not ok with no violations, no inconclusive and no error (a writer this reader does not know)" % w)
        recs.append(rec)
    return recs

def driver_rec_verdict(rec):
    """(seed, verdict, detail) of one judge-host record (driver_records). --report, --ab and the preflight all read a
    seed through this, so they agree seed by seed. Every caller passes a record driver_records already vetted
    (check_record raised on the mistyped or contradicting ones before any verdict was read), so the branches
    below also hold the fail-closed shapes for a direct caller that skipped that gate:
      "errored"       detail = the error text (a run error); the error wins over ok (an ok true beside an error
                      raises in check_record, and a direct caller that passes one anyway reads it errored);
      "vacuous"       detail = why: an error that starts "vacuous:" (driver.guardOps: the target's count was 0, or the
                      target judged the run errored), or an ok record whose client_ops is missing, not an int or <= 0
                      (fails closed: a record writer that dropped the count, or of before Target.Ops). No workload
                      ran, so it is errored too, never clean;
      "ok"            detail = None; ok must be exactly True (a truthy ok of another type raises in check_record
                      beside the other mistyped fields; a direct caller that passes one reads bad, never ok);
      "inconclusive"  detail = the warning classes (no violation; a check could not decide);
      "bad"           detail = (fault kinds key, [violation classes], recognised). A record that is none of the above
                      (ok false, no violations, no inconclusive: a writer this reader does not know) is bad with
                      ["unclassified"] and recognised False: never dropped. So is a bad record with a violations
                      count but no classes: the count check is one-directional (2af850d5, #1105 round 1; the
                      driver's crash record is Violations = max(len(Classes), 1) with classes omitempty), so it
                      reaches this branch and reads bad, ["unclassified"], never raises."""
    seed, err = rec["seed"], rec.get("error")
    if err:
        return seed, ("vacuous" if str(err).startswith("vacuous:") else "errored"), str(err)
    nviol = rec.get("violations", 0)
    if not nviol and rec.get("inconclusive"):
        return seed, "inconclusive", list(rec["inconclusive"])
    if rec.get("ok") is True and not nviol:
        n = rec.get("client_ops")
        if type(n) is not int or n <= 0:
            return seed, "vacuous", "vacuous: %s record ok with %s (no workload ran)" % (
                rec.get("target"), "no client_ops" if n is None else "client_ops=%r" % (n,))
        return seed, "ok", None
    fk = "+".join(sorted(rec.get("faults") or [])) or "none"
    cls = rec.get("classes")
    if isinstance(cls, list) and cls and all(isinstance(c, str) and c for c in cls):
        return seed, "bad", (fk, list(cls), True)
    return seed, "bad", (fk, ["unclassified"], False)

DRIVERREC_EOF

# CLASSLIB_PY: the failure-class reader, python. The driver runs it as: python3 -I -c "$CLASSLIB_PY"$'\nmain()' chunk|saturation ...
# and --report exec()s it from the environment.
IFS= read -r -d '' CLASSLIB_PY <<'CLASSLIB_EOF' || true  # read -d '' returns 1 at the end of input; the lib must source with rc 0
# CLASSLIB_PY: the failure classes of a chunk and of a root. The driver runs it for a chunk's `classes` file and the
# saturation stop (python3 -I -c "$CLASSLIB_PY"$'\nmain()' chunk|saturation ...) and --report exec()s it, so all
# three read a record the same way. A class is the violation kind (the text before the first colon). Every reader
# fails closed: a line or record it cannot read raises, and the caller treats that as an error, never as "no class".
import glob, json, os, re, sys

def mangosim_bad(rec):
    """A summary.jsonl row that is a violation: not errored, not inconclusive-only or harness-error-only (shard.Record
    harness_error, a judged run the harness spoiled), not clean (as --report counts it). A violation wins over both."""
    if rec.get("error"):
        return False
    nviol = rec.get("violations", 0)
    if nviol == 0 and (rec.get("inconclusive") or rec.get("harness_error")):
        return False
    return not (rec.get("ok", True) and not nviol)

# REGISTRY_TARGETS: the targets/ registry names a summary.jsonl record carries in its target field when the
# sweep ran `mangosim sweep -target <name>` (memberlist, pebble, nsq — refactor step 6-b ported nsq). Since
# refactor step 15 PR-4 every bad record reads its classes from the record's classes field (mangosim_records
# raises on one without them); the set routes the checker a class buckets under, nothing else: a registry
# target's records bucket under their own target (its checker's classes are not CHECKER's — memberlist has
# its own "convergence", #884), except the guest and host classes, which pass through; the default target's
# (the raft family's) records bucket under CHECKER's checker for the class, "other" for one it does not name.
# The list is not kept here: it is `mangosim targets -json`'s answer — the registry of the mangosim binary the run
# itself uses ($BIN/mangosim: sweep_build builds it, a resume requires it, so the $BIN copy this library runs
# from is never without it) — read once per invocation by registry_targets_json() in the bash half, validated
# there, and passed as SWEEP_REGISTRY_JSON; a missing or malformed value raises here too, never an empty set:
# an empty set would bucket every registry-target record's classes under CHECKER's names as if the raft
# family had written them. The default target alone is kept out of the set: every guest run without -target —
# the raft family and its ports — writes its records under that name.
# A registry name is not always a checker of its own: the raft runner's family entries (badger, rosedb —
# targets/raft.Families) are registry names, so `mangosim sweep -target badger` names its records "badger",
# but the run is the raft run's (the same scenario, flags and checks), and the raft checkers judge it. Each
# -json element says so: "family" is the registry name of the entry whose runner it shares (sim.Target.Family;
# absent on a package target). FAMILIES holds those pairs and judged_by() routes a record: a family's record
# reads as its runner's, so badger's inconclusive reasons (the raft checker's sentences) add no ~ class and
# its violations bucket under CHECKER's checker for the class (sweep12h.sh's report), never under "badger".
def _env_entries(var):
    """[(name, family)] of a SWEEP_REGISTRY_JSON-shaped value from the environment, fail closed: family is the
    element's "family" (a string; "" when the key is absent)."""
    try:
        arr = json.loads(os.environ[var])
    except KeyError:
        raise ValueError("%s is not set (registry_targets_json()'s answer, `mangosim targets -json`; no chunk can be read without it)" % var)
    except ValueError as e:
        raise ValueError("%s is not JSON: %s" % (var, e))
    if not isinstance(arr, list) or not arr:
        raise ValueError("%s is not a non-empty JSON array" % var)
    entries = []
    for el in arr:
        if not isinstance(el, dict) or not isinstance(el.get("name"), str) or not el["name"]:
            raise ValueError("%s holds an element that is not an object with a non-empty string name: %r" % (var, el))
        fam = el.get("family", "")
        if not isinstance(fam, str):
            raise ValueError("%s holds an element whose family is not a string: %r" % (var, el))
        entries.append((el["name"], fam))
    return entries

DEFAULT_TARGET = "raft"  # `mangosim sweep`'s -target default (cmd/mangosim/sweep.go): the record name of every guest run without -target
REGISTRY_TARGETS = frozenset(n for n, _ in _env_entries("SWEEP_REGISTRY_JSON")) - {DEFAULT_TARGET}
if not REGISTRY_TARGETS:
    # fail closed here too (registry_targets_json() checks the same at the shell edge): only the default
    # target in the answer is an empty set, and an empty set silently demotes every registry record to the
    # summary parse.
    raise ValueError("SWEEP_REGISTRY_JSON holds only the default target (%s): the registry set would be empty (every registry record would read through the summary parse)" % DEFAULT_TARGET)
FAMILIES = {n: f for n, f in _env_entries("SWEEP_REGISTRY_JSON") if f}  # {family entry: its runner}, the -json "family" pairs

def judged_by(name):
    """The registry target whose checker classes a record of target `name` reads: a family entry's runner
    (badger and rosedb: raft), else the entry itself."""
    return FAMILIES.get(name, name)

def chunk_classes(d, kind):
    """{class: [seeds, first seed]} of one chunk dir. A warning class (natsim WCLASS) is "~<class>"."""
    cl = {}
    def add(name, n, first):
        c = cl.setdefault(name, [0, first])
        c[0] += n
        c[1] = min(c[1], first)
    if kind in DRIVERS:
        # the records (driver_records, fail closed): a hard class per violating seed that no knownbug row explains
        # (a known seed's classes are its KNOWN rows', as the CLASS lines were), and "~<class>" per warning class of
        # an inconclusive or known-warn seed (the WCLASS lines). An errored or vacuous seed is no class.
        for rec in driver_records(d, kind):
            seed, v, det = driver_rec_verdict(rec)
            for k in set(rec.get("inconclusive") or []) if v in ("inconclusive", "bad") else ():
                add("~" + k, 1, seed)
            if v == "bad" and not rec.get("known"):
                for k in set(det[1]):
                    add(k, 1, seed)
        return cl
    for sj in sorted(glob.glob(os.path.join(d, "out", "*", "*", "*", "summary.jsonl"))):
        # the records, fail closed (mangosim_records: a record the reader cannot read raises, and the class
        # table is unavailable — never a silent drop)
        for rec in mangosim_records(sj):
            if re.match(r"(wall limit|timeout):", rec.get("error") or ""):
                # a seed a wall-time bound stopped (mangosim sweep -seed-timeout; shard.WallStopPrefixes): errored, no
                # bug class, but a warning class, so a chunk of runaway seeds shows in classes={...}.
                # The match is anchored at the start of the error and requires the colon (re.match, not
                # re.search), exactly like shard.WallStopped's prefix test; sweep12h_test.sh 11a3n/11a5 pin
                # the near misses and that this alternation is the Go list.
                add("~wall limit", 1, rec["seed"])
                continue
            if not mangosim_bad(rec):
                # a warning class is ~, as the memberlist judge host's WCLASS line was: a warning is no
                # bug class (saturation skips a ~ class), but the report names it. Only a registry
                # target's inconclusive holds the judge's warning classes; the default target's
                # inconclusive reasons are sentences, never classes, and add none. The target is read
                # through judged_by(): a family's record (target "badger") is the default target's run.
                if judged_by(rec.get("target")) in REGISTRY_TARGETS:
                    for k in rec.get("inconclusive") or []:
                        add("~" + k, 1, rec["seed"])
                continue
            # every bad record reads its classes field (mangosim_records raises on one without it):
            # a known seed keeps its classes too — the field is authoritative, and this reader has
            # no known special case (the nsqsim judge host's KNOWN line was one).
            for k in set(rec["classes"]):
                add(k, 1, rec["seed"])
    return cl

def read_classes(path):
    cl = {}
    for ln in open(path):
        f = ln.rstrip("\n").split("\t")
        if len(f) != 3:
            raise ValueError("%s: bad line %r" % (path, ln[:80]))
        cl[f[0]] = [int(f[1]), int(f[2])]
    return cl

def root_classes(root, kind):
    """(table, spans) of the finished chunks: table {class: [seeds, first seed]}, spans [(a, b)] seed ranges.
    A chunk's `classes` file is used when there is one; a root from before it existed is read from the records."""
    table, spans = {}, []
    # numeric chunk order (text order puts chunks/10 before chunks/2); a non-numeric dir name raises
    for done in sorted(glob.glob(os.path.join(root, "chunks", "*", "DONE")), key=lambda p: int(os.path.basename(os.path.dirname(p)))):
        d = os.path.dirname(done)
        m = re.search(r"seeds=(\d+):(\d+)", open(done).read())
        if not m:
            raise ValueError("%s: no seeds=A:B" % done)
        spans.append((int(m.group(1)), int(m.group(2))))
        p = os.path.join(d, "classes")
        for name, (n, f) in (read_classes(p) if os.path.exists(p) else chunk_classes(d, kind)).items():
            c = table.setdefault(name, [0, f])
            c[0] += n
            c[1] = min(c[1], f)
    return table, spans

def saturation(root, kind, limit):
    """The stop message when `limit` finished seeds lie above the seed where the newest hard class first appeared (and
    a hard class exists), else "". Warning classes ("~...", natsim WCLASS: inconclusive seeds) are named in the
    message but neither start nor reset the count, as mangosim inconclusive seeds are never classes. Order-independent,
    so chunks that finish out of order give the same answer."""
    if limit <= 0:
        return ""
    table, spans = root_classes(root, kind)
    hard = [f for c, (_, f) in table.items() if not c.startswith("~")]
    if not hard:
        return ""
    newest = max(hard)
    after = sum(max(0, b - max(a - 1, newest)) for a, b in spans)
    if after < limit:
        return ""
    names = ", ".join("%s@%d" % (c, table[c][1]) for c in sorted(table, key=lambda c: (table[c][1], c)))
    return "saturated: no new class in %d seeds (classes: %s)" % (after, names)

def main():
    a = sys.argv[1:]
    if len(a) == 3 and a[0] == "chunk":  # chunk KIND DIR: the classes file, class<TAB>seeds<TAB>first seed
        for name, (n, f) in sorted(chunk_classes(a[2], a[1]).items()):
            print("%s\t%d\t%d" % (name.replace("\t", " ").replace("\n", " "), n, f))
    elif len(a) == 4 and a[0] == "saturation":  # saturation ROOT KIND LIMIT
        msg = saturation(a[1], a[2], int(a[3]))
        if msg:
            print(msg)
    else:
        sys.exit("classlib: usage: chunk KIND DIR | saturation ROOT KIND LIMIT")
CLASSLIB_EOF
CLASSLIB_PY=$DRIVERREC_PY$'\n'$CLASSLIB_PY  # the record reader first: chunk_classes reads judge-host chunks through it
