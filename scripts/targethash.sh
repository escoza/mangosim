#!/bin/bash
# targethash.sh: record and check the per-target hash files, one file per base
# target under scripts/targethash/<target>.txt: for every target, N fixed
# seeds, one 'seed trace_sha256 verdict classes' line per seed (sorted by
# seed), after a '# target=... seeds=1:N main=<sha> go=<version>' header.
#
#   bash scripts/targethash.sh record [TARGET...]   (re)write the files of TARGETs
#   bash scripts/targethash.sh check   [TARGET...]  compare this tree to the files
#
# Why: hashcheck.sh proves only kv and raft; the refactoring steps after step 0
# need a proof for every target, and a
# per-target file recorded on main is that proof: `check` reruns the seeds the
# file names, through this tree's guests and hosts, and fails on any byte that
# moved (trace hash, verdict or classes). Those steps run `check <target>` as
# their gate.
#
# When a pin moves: a pin is a function of the guest module's data layout too,
# not only of the code the change touched. A plant that adds nothing but a
# 64 KiB array and its init to package mangosim (one new file,
# gosim2/mangosim/zz_layout_probe.go: `var layoutProbe = [1 << 16]byte{1}` and
# `func init() { layoutProbe[len(layoutProbe)-1]++ }`; no host call, no draw)
# moved nsq on 30 of its 30 pinned seeds and nats on 3 of 20 (seeds 2, 4, 9),
# while bbolt (0 of 30) and badger (0 of 30) did not move (job thl-plant; the
# main control thl-main passed all four). A 1 MiB plant moved the same seeds
# of the same targets (job thl-plant1m), so the moved-seed set does not change
# with the plant's size.
# The first differing line of nsq seed 1 is class 3: every event before it is
# equal, and the same 1092B /stats?format=json response, at the same virtual
# time, has another payload hash; nats seed 2's first differing line is the
# same class (a 183B server message, other bytes, same events before). The
# verdict stays ok and only the trace hash moves. The cause is measured: the
# goroutine scheduling order inside the guest changes with the binary's
# layout, and the trace records the events in that order. Taking the memory
# stats and client lists out of the /stats request
# (adapters/nsq/guest/main.go getStats) shrank, but did not remove, the
# effect: the same plant moves nsq on 25 of 30 seeds with the change and on
# 30 of 30 without it (jobs nsqc1-plant2, nsqc1-plantbase2, default GOGC).
# One binary and seed still give one trace — the order is a function of the
# layout, not of the wall clock — so the plant-on-both-sides procedure below
# stays.
# So a pin that moves under the plant says nothing about your change: add the
# plant to main and run `check <target>` on both before blaming it. Re-record
# only what a change really moves, with the record form in Env below:
#   env TH_MAIN_SHA=<full main sha> bash scripts/targethash.sh record <target>
# in a dispatch copy.
#
# A base target is a target of sweep_lib.sh minus its variants (VARIANTS below).
# Not every variant shares its base target's guest and judge: etcdraft-full and
# nats-clock1h do (no build field differs, only GUEST_ARGS); raft-main
# (MODFILE=targets/raft/modfiles/raft-main.mod), raft-x2 (MODFILE=targets/raft/modfiles/raft-x2.mod and BUILDTAGS=mangosim_x2)
# and the masked nats arms nats-wq-control, nats-wq-masked, nats-eio-control
# and nats-eio-masked (MASKBUILD=stall,nb1fix) each build a different guest
# (the judge host stays the base's: sweep_build builds it without those fields).
# kv is not one: `mangosim
# sweep` runs only the raft scenario, and hashcheck.sh proves the ./guest kv
# workload (300 seeds, through the legacy `mangosim -sweep`). A target that gains a
# row in SWEEP_TARGETS without a file fails check by design: record it first.
# The converse holds too: a bare check (no target argument) refuses a file whose stem is
# no base target (its target left SWEEP_TARGETS or became a variant: recorded but compared
# by nothing, it would read as covered) before any sweep; a named check checks only what it names.
#
# Per target: build by sweep_lib.sh's own sweep_build (the same build the sweep
# and the pre-flight use), then one sweep of seeds 1:N at -j J into a work dir
# under ROOT, by sweep_lib.sh's sweep_exec. KIND=mangosim targets run `mangosim sweep` and read their rows back
# with `mangosim hashes -verdict` (shard.Verdicts); a judge host (KIND of DRIVERS)
# writes its rows itself through -hashes. record writes the file (with the
# sweep's wall time on stderr); check compares the file's non-# lines
# byte-for-byte with this tree's rows and prints the first 10 differing lines.
#
# Exit: 0 all targets equal (record: all files written); 1 any diff, a target
# without a file, or a run that could not produce a full row set (a host rc
# that is no result, a missing, malformed or errored row); 2 usage, an unknown
# target, an empty base-target list, a recorded file that is no base target's
# (bare check), target arguments that name no target, a
# main sha that is not a full 40-hex commit sha (record), a dirty git tree
# (record; only scripts/targethash/, the files record rewrites, is
# exempt), or a build failure, which stops the loop at once (fails closed).
#
# Env: J (6) sweep workers, TH_PAR (1) targets that record and check run at
# once — up to TH_PAR `one` calls, each in its own subshell pair, the output
# captured per target and printed in argument order, so the bytes match a
# serial run for the same results, and a rc 2 exits 2 where the serial loop
# would (nothing after the first rc-2 target prints; the already-running ones
# are drained first); a target whose inner subshell dies from a signal is a
# non-zero recorded by its outer subshell, and the runner names the target in
# the target's place (one returns only 0, 1 and 2, so its own output cannot).
# A verdict is read from the target's recorded status file, never from the
# wait: a background job that dies from a signal while the runner is not
# blocked in wait is dropped by bash, and a wait-based verdict loses it. A
# slot frees when any target finishes (wait -n as the wake-up only; bash >=
# 5.1 — the VM's 5.2.15, where the gate runs; TH_PAR>1 refuses an older bash),
# not when the head of the print order does, and TH_LAUNCH_FIRST names the
# targets that launch first (the rest keep argument order, which is also the
# print order): warm on the VM (2026-11-20, J=6) a full check at TH_PAR=1
# took 452 s, 238 s of them badger's sweep; at TH_PAR=3 with slots freed only
# at the head of the print order, badger (7th of 11) ran alone for about
# 190 s at the end and the check took 323-342 s; with the slot freed on any
# finish and TH_LAUNCH_FIRST=badger TH_PAR=3 it took 231 s and 259 s (PR #969
# jobs rv969r3-th, thfix2-par3), against 240 s without launch-first.
# An unknown TH_LAUNCH_FIRST word — one that names no target of this run, a
# prefix of a target name, a glob pattern, a repeat — is ignored, never
# matched loosely. TARGETHASH_ROOT ($TMPDIR/targethash) work dir,
# TARGETHASH_BIN=DIR (tests only: DIR/mangosim, DIR/<KIND>, DIR/image and
# DIR/<wasm> instead of building), TH_FAKE_BASH_VERSION (tests only: X.Y the
# bash-version guard sees instead of BASH_VERSINFO, so the suite can row an
# old bash; a value that is not a dotted pair of numbers is the oldest bash),
# TH_MAIN_SHA (the header's main= instead of
# git HEAD; required where the tree has no git, as in a batch-runner copy;
# record checks it is a full 40-hex sha before any sweep, and refuses to run
# without one) and TH_GOVER (tests only: go= instead of
# `go version`).
# In a git checkout record also refuses a dirty tree before any sweep:
# uncommitted changes to tracked files (staged or not, with TH_MAIN_SHA set
# too, and byte for byte: a change git config or attributes normalize away
# still counts) would give hashes whose header names a main whose code did
# not produce them. scripts/targethash/ alone is exempt (record's own
# output, tracked on main, so a re-record in the same checkout still works);
# untracked files do not count. A sparse checkout refuses (files missing).
# A full record or check of all 11 targets took about 5 min of one heavy slot
# at J=6 (the build box, 2026-11-14; badger 2 min of it); warm on a cloud worker
# (2026-11-20, J=6, a shared GOCACHE, foreground batch-runner jobs
# thpar-par1/par3/par4): TH_PAR=1 took 452 s, TH_PAR=3 324 s, TH_PAR=4
# 300 s, all 11 PASS. A batch-runner job runs
# in the copy's mangosim/ and has no git, so a check job runs
#   bash scripts/targethash.sh check raft, and a record job (copy at a main sha) runs
#   env TH_MAIN_SHA=<full main sha> bash scripts/targethash.sh record
# Code of code: a driver script like sweep_preflight.sh (H1 hash unaffected).
set -u
set -o pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
SRC=$(cd "$HERE/.." && pwd)
# TOP: the git checkout this module sits in, and MPX the module's path prefix in TOP's tree, read from
# the layout, never spelled: the module's own directory when it holds .git (the export's layout, the
# module at the repo root; MPX empty), else its parent when that holds .git (a checkout with the module
# in a subdirectory, as in this repo; MPX that directory's name and a slash), else none (a bare copy
# has no git: TOP empty, and record's dirty-tree guard has no tree to judge).
if [ -e "$SRC/.git" ]; then
  TOP=$SRC MPX=''
elif [ -e "$SRC/../.git" ]; then
  TOP=$(cd "$SRC/.." && pwd) MPX=${SRC##*/}/
else
  TOP='' MPX=''
fi
J=${J:-6}
ROOT=${TARGETHASH_ROOT:-${TMPDIR:-/tmp}/targethash}

# shellcheck disable=SC1091
[ -f "$HOME/mangosim-env.sh" ] && . "$HOME/mangosim-env.sh"

case $J in *[!0-9]* | "") echo "targethash: J must be a number" >&2; exit 2 ;; esac
[ "$J" -ge 1 ] || { echo "targethash: J must be at least 1" >&2; exit 2; }
# TH_PAR: how many targets record and check run at once; 1 is the serial
# behaviour of before. An unset TH_PAR is 1, but an empty one is refused, not
# folded into the default (J's ${J:-6} folds an empty J into 6; the TH_PAR
# rows hold an empty value and expect the refusal).
TH_PAR=${TH_PAR-1}
case $TH_PAR in *[!0-9]* | "") echo "targethash: TH_PAR must be a number" >&2; exit 2 ;; esac
[ "$TH_PAR" -ge 1 ] || { echo "targethash: TH_PAR must be at least 1" >&2; exit 2; }

# The shared library of the sweep scripts: the target table (target sets
# MODFILE KIND WASMNAME GUEST_ARGS PKG), the build (sweep_build) and the chunk
# command line (sweep_exec). Fail closed if any of the three is missing.
LIB=$HERE/sweep_lib.sh
# shellcheck source=sweep_lib.sh
[ -f "$LIB" ] && . "$LIB" || { echo "targethash: cannot read $LIB" >&2; exit 2; }
for fn in target sweep_build sweep_exec is_driver; do
  declare -F "$fn" > /dev/null || { echo "targethash: cannot read $fn() from $LIB" >&2; exit 2; }
done

# A base target: a sweep_lib target that is not a variant of another. The
# variants that share their base's guest and judge (etcdraft-full, nats-clock1h:
# only GUEST_ARGS differ) say nothing new when recorded again. For the variants
# that build a different guest (raft-main: MODFILE=targets/raft/modfiles/raft-main.mod; raft-x2:
# MODFILE=targets/raft/modfiles/raft-x2.mod and BUILDTAGS=mangosim_x2; nats-wq-control, nats-wq-masked,
# nats-eio-control, nats-eio-masked: MASKBUILD=stall,nb1fix) that reason no
# longer holds — a record of one would prove its own guest — yet none is
# recorded here, so no hash file proves those guests today. A new row in
# SWEEP_TARGETS that is no variant becomes a base target, and check fails until
# `record` writes its file.
VARIANTS=" raft-main raft-x2 etcdraft-full nats-clock1h nats-wq-control nats-wq-masked nats-eio-control nats-eio-masked "
BASE_TARGETS=""
for t in $SWEEP_TARGETS; do
  case $VARIANTS in *" $t "*) ;; *) BASE_TARGETS="$BASE_TARGETS $t" ;; esac
done

# nseeds TARGET: the seed count of a target's file (the plan's initial table;
# the header of each file names what it holds). nats is smaller: natsim's
# default timeout is 5 min per seed.
nseeds() {
  case $1 in
    raft) echo 60 ;;
    nats) echo 20 ;;
    *) echo 30 ;;
  esac
}

# nwords S: how many words the target split below makes of S (default IFS,
# globbing off while splitting). Runs in the caller's command substitution,
# so its set -f never escapes the subshell.
nwords() {
  local w n=0
  set -f
  # shellcheck disable=SC2086  # the split is the point; globbing is off above
  for w in $1; do n=$((n + 1)); done
  set +f
  echo "$n"
}

# set_target TARGET: the sweep_lib row of TARGET. Fails closed on an unknown
# or empty name.
set_target() {
  { [ -n "$1" ] && ( TARGET=$1; target ) > /dev/null 2>&1; } || return 1
  # shellcheck disable=SC2034  # TARGET is read by target()
  TARGET=$1; target
}

# build DIR: the guest and the host binary, by sweep_build. Sets BINDIR WASM.
build() {
  BINDIR=$1/bin; WASM=$BINDIR/$WASMNAME
  if [ -n "${TARGETHASH_BIN:-}" ]; then BINDIR=$TARGETHASH_BIN; WASM=$BINDIR/$WASMNAME; return 0; fi
  sweep_build "$SRC" "$BINDIR" "$WASM" > "$1/build.log" 2>&1 || return 1
  echo "sha256:$(sha256sum "$WASM" | cut -d' ' -f1)" > "$BINDIR/image"
}

# rows N OUT ROWS LOG: this tree's four-column rows of seeds 1:N, into ROWS
# (the sweep itself goes to OUT, its log to LOG), both through sweep_lib.sh's
# sweep_exec, the sweep's own chunk command line. A mangosim target reads the
# rows back with `mangosim hashes -verdict` (which refuses an errored seed); a
# judge host writes ROWS itself through -hashes. rc 0 = a full row set;
# otherwise WHY says what is wrong. Every row must be 'seed sha verdict
# classes' (host/SPEC-trace.md) with a 64-hex sha and no errored verdict, for
# both kinds: an errored seed proves nothing (a failed run has no trace, a
# vacuous one checked nothing), and its row does not carry the error, so a
# different error after a change would pass. The classes column
# is the rest of the line (a class may hold a space: paxi's "guest crash").
ROW_RE='^[0-9]+ [0-9a-f]{64} (ok|violating|inconclusive) [^ ].*$'
rows() {
  local n=$1 out=$2 rf=$3 log=$4 rc errs
  WHY=""
  rm -rf "$out" "$rf"; mkdir -p "$out"
  if [ "$KIND" = mangosim ]; then
    sweep_exec "$BINDIR" "$WASM" "1:$n" "$J" "$out" "$log" ${GUEST_ARGS[@]+"${GUEST_ARGS[@]}"}
    rc=$?
    # rc 2 also covers an inconclusive seed (a result, recorded as a verdict
    # row); hashes -verdict below refuses the errored kind.
    [ "$rc" -eq 0 ] || [ "$rc" -eq 2 ] || { WHY="mangosim sweep rc=$rc"; return 1; }
    "$BINDIR/mangosim" hashes -verdict -seeds "1:$n" "$out" > "$rf" 2>> "$log" ||
      { WHY="mangosim hashes -verdict rc=$?"; return 1; }
  else
    sweep_exec "$BINDIR" "$WASM" "1:$n" "$J" "$out" "$log" ${GUEST_ARGS[@]+"${GUEST_ARGS[@]}"} -hashes "$rf"
    rc=$?
    # rc 1: a seed is not clean, a result; any other rc (2 usage, a crash) is not
    [ "$rc" -eq 0 ] || [ "$rc" -eq 1 ] || { WHY="$KIND rc=$rc"; return 1; }
  fi
  [ -f "$rf" ] || { WHY="no rows file"; return 1; }
  # a full row set: exactly seeds 1..n, in order, none errored, each well formed
  [ "$(awk '{print $1}' "$rf" | tr '\n' ' ')" = "$(seq 1 "$n" | tr '\n' ' ')" ] ||
    { WHY="the rows are not seeds 1..$n in order"; return 1; }
  errs=$(awk '$2 == "errored" || $3 == "errored" {printf " %s", $1}' "$rf")
  [ -z "$errs" ] || { WHY="errored seed(s):$errs"; return 1; }
  if grep -Eqv "$ROW_RE" "$rf"; then
    WHY="a malformed row: $(grep -Ev "$ROW_RE" "$rf" | head -1)"
    return 1
  fi
  return 0
}

# gitat: git for THIS tree, with the caller's repo-location environment
# ignored, cleared per call: GIT_DIR, GIT_WORK_TREE, GIT_INDEX_FILE,
# GIT_COMMON_DIR, GIT_OBJECT_DIRECTORY and GIT_ALTERNATE_OBJECT_DIRECTORIES
# inherited from the caller (a git hook, an outer repo wrapping the run) would
# make the diff or rev-parse read a different, possibly clean, tree or repo,
# and a dirty checkout would pass. Config variables are not repo locations and
# stay inherited, so a broken config still fails closed at the call site; a
# config (or attributes) value cannot hide a change either, because the
# guard's byte check (treebytes) hashes the files with --no-filters, which no
# config or attribute reaches.
gitat() {
  env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE -u GIT_COMMON_DIR -u GIT_OBJECT_DIRECTORY -u GIT_ALTERNATE_OBJECT_DIRECTORIES git "$@"
}

# treebytes ROOT: rc 0 iff every path of ROOT's git HEAD tree outside
# scripts/targethash/ (record's own output) holds, in ROOT's worktree,
# exactly HEAD's bytes. git diff compares cleaned content (core.autocrlf, or a
# text, eol or filter attribute from a tracked .gitattributes or
# core.attributesFile, can map edited bytes back to HEAD's blob, and
# assume-unchanged or skip-worktree hide a file from it), while the build
# reads the bytes. So each regular file's `hash-object --no-filters` oid (no
# config or attribute reaches it) must equal its blob oid in `ls-tree -r
# HEAD`, and each symlink (mode 120000) must still be a symlink whose readlink
# bytes hash to its blob. Anything else is rc 1: ls-tree or hash-object
# failing, a missing or unreadable path (a sparse checkout's skipped files
# too), a regular file turned symlink, a gitlink or any other mode, or a path
# that --stdin-paths cannot carry (a newline, a leading '"' or a trailing CR,
# which it strips, so the CR-less twin would be hashed): fail closed.
treebytes() {
  local root=$1 rec meta path mode oid t got
  local -a recs files=() oids=()
  mapfile -d '' recs < <(gitat -C "$root" ls-tree -r -z --full-tree HEAD 2> /dev/null; printf 'rc=%s\0' "$?")
  [ "${#recs[@]}" -ge 1 ] && [ "${recs[-1]}" = rc=0 ] || return 1
  unset 'recs[-1]'
  for rec in "${recs[@]}"; do
    meta=${rec%%$'\t'*} path=${rec#*$'\t'}
    [ "$meta" != "$rec" ] && [ -n "$path" ] || return 1
    case $path in "${MPX}scripts/targethash/"*) continue ;; esac
    mode=${meta%% *} oid=${meta##* }
    case $mode in
      100644 | 100755)
        [[ $path == *$'\n'* || $path == '"'* || $path == *$'\r' ]] && return 1
        [ -L "$root/$path" ] && return 1
        files+=("$path") oids+=("$oid")
        ;;
      120000)
        [ -L "$root/$path" ] || return 1
        t=$(readlink -- "$root/$path" && printf x) || return 1
        got=$(printf '%s' "${t%$'\n'x}" | gitat -C "$root" hash-object --no-filters --stdin 2> /dev/null) || return 1
        [ "$got" = "$oid" ] || return 1
        ;;
      *) return 1 ;;
    esac
  done
  [ "${#files[@]}" -ge 1 ] || return 0
  got=$(printf '%s\n' "${files[@]}" | gitat -C "$root" hash-object --no-filters --stdin-paths 2> /dev/null) || return 1
  [ "$got" = "$(printf '%s\n' "${oids[@]}")" ]
}

# main_sha: the recording main's full commit sha, TH_MAIN_SHA or else this
# tree's git HEAD (as gitat: the caller's GIT_DIR cannot redirect it to
# another repo's HEAD). main= in a file's header is the proof of which main it
# was recorded on, so record checks it once, before any sweep (R22): empty (no
# git, as in a batch-runner copy) or anything but 40 lowercase hex fails.
# Before this, record refuses a dirty git tree (the guard at main_sha's call
# site): the sha must name the code that produced the hashes.
main_sha() {
  local s
  s=${TH_MAIN_SHA:-$(gitat -C "${TOP:-$SRC}" rev-parse --verify --quiet HEAD 2> /dev/null)}
  [ -n "$s" ] || { echo "targethash: no main sha (this tree has no git, as in a batch-runner copy); set TH_MAIN_SHA to the full sha" >&2; return 1; }
  [[ $s =~ ^[0-9a-f]{40}$ ]] || { echo "targethash: main sha '$s' is not a full 40-hex commit sha; set TH_MAIN_SHA to the full sha" >&2; return 1; }
  echo "$s"
}

# header TARGET N: the file's '#'-comment header line (MAINSHA from main_sha).
header() {
  local gover
  gover=${TH_GOVER:-$(go version 2> /dev/null | awk '{print $3}' || echo unknown)}
  echo "# target=$1 seeds=1:$2 main=$MAINSHA go=$gover"
}

# one MODE TARGET: record or check one target; prints its line, returns 0 pass,
# 1 diff/missing/failed run, 2 unknown target or build failure.
one() {
  local mode=$1 tgt=$2 n d rf rc wantfile
  set_target "$tgt" || { echo "FAIL $tgt: unknown target (base targets:$BASE_TARGETS)" >&2; return 2; }
  n=$(nseeds "$tgt")
  d=$ROOT/$tgt; rm -rf "$d"; mkdir -p "$d" || return 2
  build "$d" || { echo "FAIL $tgt: build failed, see $d/build.log"; return 2; }
  rf=$d/rows
  if [ "$mode" = record ]; then
    { TIMEFORMAT="$tgt: %3R s"; time rows "$n" "$d/out" "$rf" "$d/log"; } 2> "$d/time.log"
    rc=$?
    cat "$d/time.log" >&2
    [ "$rc" -eq 0 ] || { echo "FAIL $tgt: the sweep gave no full row set ($WHY), see $d/log"; return 1; }
    # a temp file and mv: an interrupted record never leaves a half-written file
    { header "$tgt" "$n"; cat "$rf"; } > "$HERE/targethash/$tgt.txt.tmp" &&
      mv "$HERE/targethash/$tgt.txt.tmp" "$HERE/targethash/$tgt.txt" || return 2
    echo "recorded $tgt: $n seeds -> targethash/$tgt.txt"
    return 0
  fi
  wantfile=$HERE/targethash/$tgt.txt
  if [ ! -f "$wantfile" ]; then
    echo "FAIL $tgt: no hash file ($wantfile); run: scripts/targethash.sh record $tgt"
    return 1
  fi
  rows "$n" "$d/out" "$rf" "$d/log" || { echo "FAIL $tgt: the sweep gave no full row set ($WHY), see $d/log"; return 1; }
  # check ignores # lines (the header) and compares the rest byte-for-byte
  if ! diff <(grep -v '^#' "$wantfile") "$rf" > "$d/diff" 2>&1; then
    echo "FAIL $tgt: this tree differs from targethash/$tgt.txt (first 10 lines):"
    head -10 "$d/diff" | sed 's/^/  /'
    return 1
  fi
  echo "PASS $tgt: equal to targethash/$tgt.txt ($(wc -l < "$rf") seeds)"
  return 0
}

[ $# -ge 1 ] || { echo "usage: $0 record|check [TARGET...]   (base targets:$BASE_TARGETS)" >&2; exit 2; }
MODE=$1; shift
case $MODE in record | check) ;; *) echo "targethash: unknown mode '$MODE' (record|check)" >&2; exit 2 ;; esac
# The named targets, or every base target when the caller named none. Each
# argument is tested on its own, before the join: "$*" folds a blank argument
# into its neighbours (check raft '' would silently become check raft), so an
# argument that names no word is refused here, next to real targets included.
TGS=$BASE_TARGETS
if [ $# -gt 0 ]; then
  for a in "$@"; do
    [ "$(nwords "$a")" -ge 1 ] ||
      { echo "targethash: the target arguments name no target" >&2; exit 2; }
  done
  TGS="$*"
fi
# One split feeds everything below: the guard and both target loops iterate
# this result ("$@"), never $TGS again. A re-split would be a second, different
# split (globbing back on), so a target argument stays a literal name: 'n*'
# from a cwd holding matching files names the target n* — refused below as not
# a base target — never those files' names. And a list that names no word (an
# empty or all-variant SWEEP_TARGETS) fails closed, not checks nothing.
# Whether the caller named no target argument, remembered before the split
# below replaces $#: the orphan-file scan of check is that case only.
NOARG=0
[ $# -eq 0 ] && NOARG=1
set -f
# shellcheck disable=SC2086  # the split is the point; globbing is off above
set -- $TGS
set +f
[ $# -ge 1 ] ||
  { echo "targethash: no base target (SWEEP_TARGETS in $LIB names none that is not a variant)" >&2; exit 2; }
for t in "$@"; do
  case " $BASE_TARGETS " in *" $t "*) ;;
    *) echo "FAIL $t: not a base target (base targets:$BASE_TARGETS)" >&2; exit 2 ;;
  esac
done
# A recorded file whose stem is no base target: its target left SWEEP_TARGETS
# (or became a variant), so nothing compares the file again, while a bare
# check still prints PASS for the rest — a stale record that reads as
# covered. Bare check only (a named check checks what it names; record
# rewrites the files it names and never deletes), and before any sweep. A
# stem that is empty or holds whitespace is refused before the membership
# match, which takes 'raft etcdraft' for one word (the two are neighbours in
# SWEEP_TARGETS). No *.txt here at all is not this check's business: the
# pattern stays literal and the -f guard skips it (a target without a file
# keeps failing "record it first" in one, below).
if [ "$MODE" = check ] && [ "$NOARG" -eq 1 ]; then
  for hf in "$HERE/targethash/"*.txt; do
    [ -f "$hf" ] || continue
    stem=${hf##*/}; stem=${stem%.txt}
    case $stem in "" | *[[:space:]]*) refuse=1 ;; *) refuse=0 ;; esac
    case " $BASE_TARGETS " in *" $stem "*) ;; *) refuse=1 ;; esac
    [ "$refuse" -eq 1 ] || continue
    echo "FAIL $stem: targethash/$stem.txt is recorded, but $stem is not a base target (base targets:$BASE_TARGETS): delete the file, or restore its row in SWEEP_TARGETS" >&2
    exit 2
  done
fi
MAINSHA=""
# A dirty tree would record hashes whose header main= names a main whose code
# did not produce them, so record refuses it before any sweep (R22), also with
# TH_MAIN_SHA set (the header would lie all the same). A checkout is known
# from the tree ([ -e .git ]; in a git worktree checkout .git is a file), not
# from git succeeding: a tree without .git (a batch-runner copy) skips this
# check and keeps needing TH_MAIN_SHA. The diff runs as gitat, so the caller's
# repo-location environment (GIT_DIR, GIT_WORK_TREE, GIT_INDEX_FILE,
# GIT_COMMON_DIR, GIT_OBJECT_DIRECTORY, GIT_ALTERNATE_OBJECT_DIRECTORIES) is
# ignored and cannot point it at another, clean tree or repo — a hook or an
# outer repo exporting GIT_WORK_TREE at a clean copy still reads this
# checkout — while inside a checkout a git that cannot run (a broken config)
# reaches the diff and its error rc refuses below. Two checks, both outside
# scripts/targethash/ (record's own output, tracked on main: a
# re-record in the same checkout must not refuse; the diff's pathspec is
# relative to its root, $TOP). The diff compares HEAD with the
# worktree over the index's paths too, so it catches a staged add, an
# intent-to-add or a staged delete, and the worktree's cleaned content; it is
# blind to a change that a clean conversion (autocrlf, a text, eol or filter
# attribute) maps back to HEAD's blob, so treebytes then requires the
# worktree's raw bytes to equal HEAD's for every tracked path. Untracked
# files do not count (neither check reads them). Any diff rc but 0 — dirty
# (1) or a git error (anything else) — refuses, and so does any treebytes
# failure (a mismatch, a missing file or a git error): fail closed.
if [ "$MODE" = record ] && [ -n "$TOP" ]; then
  gitat -C "$TOP" diff --quiet HEAD -- . ":(exclude)${MPX}scripts/targethash/" 2> /dev/null
  drc=$?
  extra=""
  [ "$drc" -ne 0 ] && [ "$drc" -ne 1 ] && extra=" (git diff rc=$drc)"
  if [ "$drc" -ne 0 ] || ! treebytes "$TOP"; then
    echo "targethash: refusing to record from a dirty tree (uncommitted changes to tracked files); commit or stash them first$extra" >&2
    exit 2
  fi
fi
if [ "$MODE" = record ]; then MAINSHA=$(main_sha) || exit 2; fi
mkdir -p "$HERE/targethash" || exit 2
rc=0
if [ "$TH_PAR" -eq 1 ]; then
  for t in "$@"; do
    one "$MODE" "$t"
    orc=$?
    [ "$orc" -eq 2 ] && exit 2
    [ "$orc" -eq 0 ] || rc=1
  done
  exit $rc
fi
# TH_PAR above 1: up to TH_PAR targets at once. Each target runs in its own
# subshell pair (one sets globals through set_target; each target already gets
# its own work dir $ROOT/$tgt, so nothing is shared between concurrent
# targets): the inner subshell runs one, the outer records the inner's status
# in $PAROUT/$i.rc — a signal death included, as 128+sig — while the target's
# stdout and stderr are captured to $PAROUT/$i and printed, in argument order,
# once every earlier one is printed — the bytes a serial run prints for the
# same results. The verdict comes from the .rc file, never from the wait:
# bash drops a background job that dies from a signal while the runner is not
# blocked in wait (in a cat, a fork or the print loop) — "Killed" on the
# runner's stderr, no status — so a verdict read from the wait loses the
# target (wait -n later reports nothing for it). The outer subshell survives
# the inner's death and records it; only an outer that itself dies without
# recording loses its verdict, and that is an internal error: the runner
# fails closed with rc 2 and names the target. wait -n is only the wake-up:
# it reaps whichever job finished first, and the scan after it reads every
# new .rc — a slot frees when any target finishes, not when the head of the
# print order does, and a late-in-order target's completion launches the next
# one while the head still runs (the timings in the Env block above). The
# wait needs bash >= 5.1 (the VM's 5.2.15, where the gate runs); an older
# bash refuses before any target runs, and TH_FAKE_BASH_VERSION (tests only)
# is the version the check sees, failing closed on a value that parses to
# nothing.
bv=${TH_FAKE_BASH_VERSION:-"${BASH_VERSINFO[0]}.${BASH_VERSINFO[1]}"}
bv0=${bv%%.*}
case $bv in *.*) bv1=${bv#*.}; bv1=${bv1%%.*} ;; *) bv1=0 ;; esac
case $bv0 in '' | *[!0-9]*) bv0=0 ;; esac
case $bv1 in '' | *[!0-9]*) bv1=0 ;; esac
if [ "$bv0" -lt 5 ] || { [ "$bv0" -eq 5 ] && [ "$bv1" -lt 1 ]; }; then
  echo "targethash: TH_PAR>1 needs bash >= 5.1 (have $bv0.$bv1)" >&2
  exit 2
fi
# TH_LAUNCH_FIRST (same block) moves its targets to the front of the
# launch order; LARR holds the launch order, the print order stays the
# argument order. A one rc of 2 exits 2 where the serial loop would: the
# first rc 2 in argument order prints and exits 2 after the targets before it
# print — and only those are still launched after the rc 2 is known (the
# serial bytes carry their output); nothing after it prints or launches, and
# the ones already running are drained before the exit, never orphaned.
# Otherwise rc is 1 for any non-zero, 0 when all are zero. A target whose
# inner subshell dies from a signal (the recorded status is 128+sig; one
# returns only 0, 1 and 2) is one of those non-zeros, and the runner names
# the target in its place: one prints its FAIL lines only when it returns, so
# the captured output of a killed target cannot.
TARR=("$@"); nt=${#TARR[@]}
# The launch order LARR: TH_LAUNCH_FIRST's targets first (each once, in the
# variable's order), then the rest in argument order. Globbing off for the
# split: a word is a literal target name, never a pattern ('n*' names no
# target and is ignored, like any word that is not a target of this run).
picked() { # picked I: is argument index I already in LARR
  local k
  for ((k = 0; k < ${#LARR[@]}; k++)); do [ "${LARR[k]}" = "$1" ] && return 0; done
  return 1
}
TH_LAUNCH_FIRST=${TH_LAUNCH_FIRST-}
declare -a LARR=()
set -f
for w in $TH_LAUNCH_FIRST; do
  for ((i = 0; i < nt; i++)); do
    [ "${TARR[i]}" = "$w" ] || continue
    picked "$i" || LARR+=("$i")
    break
  done
done
for ((i = 0; i < nt; i++)); do picked "$i" || LARR+=("$i"); done
set +f
PAROUT=$(mktemp -d "${TMPDIR:-/tmp}/targethash-par.XXXXXX") || exit 2
onpar() { rm -rf "$PAROUT"; }
trap onpar EXIT
trap 'onpar; trap - TERM INT HUP; kill -s TERM "$$"' TERM INT HUP
# The children stay in this script's process group (no setsid per target:
# ugate's trap kills the setsid group, and a per-target session would orphan
# its sweep).
declare -a PIDS=() RC=()
rc=0; np=0; run=0; li=0; stop2=0; M2=$nt
while :; do
  while [ "$run" -lt "$TH_PAR" ]; do
    if [ "$stop2" -eq 0 ]; then
      [ "$li" -lt "$nt" ] || break
      i=${LARR[li]}; li=$((li + 1))
    else
      # after an rc 2 is known: only the targets the serial loop would still
      # print — the ones before it, in argument order — may still launch
      i=$nt
      for ((j = 0; j < M2; j++)); do [ -z "${PIDS[j]:-}" ] && { i=$j; break; }; done
      [ "$i" -lt "$nt" ] || break
    fi
    # the outer subshell records the inner's status, a signal death included;
    # the runner reads the verdict from the .rc file, never from the wait. The
    # status is published whole: written to .rc.t, then renamed, so the scan
    # sees no .rc or one complete number, never the empty file a direct
    # redirect creates before its echo writes
    ( ( one "$MODE" "${TARR[i]}" ); echo $? > "$PAROUT/$i.rc.t" && mv -f "$PAROUT/$i.rc.t" "$PAROUT/$i.rc" ) > "$PAROUT/$i" 2>&1 &
    PIDS[i]=$!; run=$((run + 1))
  done
  [ "$np" -eq "$nt" ] && break
  # the wake-up only: whichever job wait -n reaped, the scan below reads every
  # verdict the .rc files now hold
  wait -n; wrc=$?
  for ((k = 0; k < nt; k++)); do
    [ -n "${PIDS[k]:-}" ] || continue
    [ -n "${RC[k]:-}" ] && continue
    [ -f "$PAROUT/$k.rc" ] || continue
    read -r 'RC[k]' < "$PAROUT/$k.rc"
    # the .rc file is this runner's own echo, renamed into place whole;
    # anything that is not one number (empty, two words, a stray byte) is not
    # a verdict: fail closed, naming the target
    case ${RC[k]} in '' | *[!0-9]*)
      echo "targethash: internal: target ${TARR[k]} left no status number ($PAROUT/$k.rc: '${RC[k]}')" >&2
      exit 2 ;;
    esac
    run=$((run - 1))
    # a one rc of 2 is known now, wherever the wake reported it: from here only
    # the targets the serial loop would still print — the ones before it, in
    # argument order — may still launch
    if [ "${RC[k]}" -eq 2 ]; then
      stop2=1
      [ "$k" -lt "$M2" ] && M2=$k
    fi
  done
  # print, in argument order, the run of done targets up to the first gap
  while [ "$np" -lt "$nt" ] && [ -n "${RC[np]:-}" ]; do
    if [ "${RC[np]}" -eq 2 ]; then
      cat "$PAROUT/$np"
      wait  # the running ones finish before the exit (never orphaned)
      exit 2
    fi
    # 129 is SIGHUP, the lowest signal death: below it (one's own 0, 1 and 2)
    # the target's captured output speaks, at it and above the target cannot
    if [ "${RC[np]}" -ge 129 ]; then
      echo "FAIL ${TARR[np]}: killed by signal $((RC[np] - 128)) (rc ${RC[np]})"
    else
      cat "$PAROUT/$np"
    fi
    [ "${RC[np]}" -eq 0 ] || rc=1
    np=$((np + 1))
  done
  # wait rc 127: no job left to wait for (with a job still running it waits,
  # and a subshell's own status is its echo's, never 127). A launched target
  # with no verdict then lost its outer subshell — it died without recording
  # the inner's status — so its verdict is gone: fail closed with rc 2,
  # naming it, after the targets before it in argument order printed.
  if [ "$wrc" -eq 127 ]; then
    for ((k = 0; k < nt; k++)); do
      [ -n "${PIDS[k]:-}" ] || continue
      [ -n "${RC[k]:-}" ] && continue
      echo "targethash: internal: target ${TARR[k]} finished with no status ($PAROUT/$k.rc missing)" >&2
    done
    exit 2
  fi
done
onpar; trap - EXIT
exit $rc
