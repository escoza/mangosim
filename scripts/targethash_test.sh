#!/bin/bash
# targethash_test.sh: tests for scripts/targethash.sh with a fake `mangosim` and
# the judge hosts (TARGETHASH_BIN, so nothing is built; no VM, no heavy).
# Run from mangosim/:  bash scripts/targethash_test.sh     (SCRIPT=path tests
# another copy, for mutants; the script and sweep_lib.sh are copied to a temp
# dir first, so the tree's scripts/targethash/ is never touched).
# Covers: record writes the file (header, sorted rows, the sweep's argv); check
# passes after record; a one-hex-digit hash change fails check on either side
# (the file or this tree); a verdict-word change fails; a missing file fails;
# # lines are ignored; unknown targets, non-base targets and broken runs fail
# closed (kv among them: hashcheck.sh proves it); bare check refuses a recorded
# file whose stem is no base target — a target that left SWEEP_TARGETS or became
# a variant (an extra file, a variant's file, a stem of two base targets and a
# space) — before any sweep, and a check with a target argument ignores such a
# file, while a bare record leaves the orphan alone and rewrites its files; a
# bare check on a hash dir with no *.txt fails "no hash file" with rc 1, never
# scanning the unexpanded pattern; the driver rows; rows that prove no trace (a sha not
# 64 hex, an errored seed) fail for both kinds; every rc guard; a build
# failure stops the loop; several targets with the failing one first or last;
# a classes-only and a whitespace-only change on either side; a good row whose
# class holds spaces records byte-for-byte and checks; a tab in any one
# separator slot fails (one row per slot); record without
# a full 40-hex main sha; an empty base-target list; a blank target argument
# (space, tab, newline, a mix) blames the arguments and runs no sweep; a blank
# argument next to a real target does the same; every refusal prints exactly
# one line; a target argument is a literal name: a glob pattern is refused as
# not a base target, never expanded to the cwd's matching files; record
# refuses a dirty git tree before any sweep (a modified tracked file, staged
# or not, also with TH_MAIN_SHA set; a dirty tracked .go outside scripts/ and
# a dirty file next to the hash dir; a staged add of a new file outside
# scripts/ or next to the hash dir, and an intent-to-add; in a git worktree
# checkout, where .git is a file, too; a git that cannot run — a fake git exiting 128 on diff, a
# broken git config — fails closed inside a checkout, naming the rc; the
# caller's repo-location environment is ignored: GIT_WORK_TREE at a clean
# copy, or GIT_DIR+GIT_WORK_TREE at another repo, cannot let a dirty checkout
# record, and main_sha names this checkout's HEAD; a record then a re-record
# in one checkout passes, the tracked hash dir being the one exempt path),
# only untracked files do not block it, and check in a dirty tree is
# unchanged; TH_PAR: check and record run up to TH_PAR targets at once with
# byte-identical stdout, stderr and rc (all equal, one rc 1, rc 2 first and
# last and mixed through a fake go that fails one target's build, a slow
# first target catching a finish-order printer, the drained children waited
# not orphaned, boundary TH_PAR at, under and over the target count, record
# too), and TH_PAR of 0, x and the empty value refused; the runner around
# them: TH_LAUNCH_FIRST moves its targets to the front of the launch order
# (the fake sweeps' start lines in the log) with a word that names no target
# of this run — unknown, a prefix of a name, a glob pattern, a repeat, a
# target outside the run — ignored, the peak concurrency equals the cap at
# TH_PAR 2 and 3 with more targets than slots (counted from the fake sweeps'
# markers under a lock, never timing), a slot freed by any finish is reused
# before the head of the print order finishes, the print order stays the
# argument order under a launch-first order and a shuffled finish, and a
# target killed by a signal (the fake driver kills its parent, the inner
# subshell; the outer records 128+sig in the runner's status file) is a
# non-zero that the runner names, not dropped — at the 129 boundary and with
# the kill landing outside the runner's wait, where bash drops the job (the
# kill is gated on the driver's copy-out window poll, so it lands inside the
# runner's cat of the earlier target's capture, and the oracles pin both
# "after the rc" and "during the copy-out" at the moment of the kill; the
# fixture finds the runner's PAROUT through its own slot file, the subshell's
# stdout, never a TMPDIR name pattern — mangosim-env.sh's TMPDIR export on the VM
# defeats any TMPDIR redirect, and the shared dir holds other runs' and stale
# PAROUTs — and it refuses at TH_PAR=1, where no PAROUT exists); an
# outer subshell that dies with no status file fails closed, named; a
# malformed status file (empty, two words, a non-number) fails closed, named;
# 200 rounds of a clean TH_PAR=5 check are rc 0 (the status write is atomic);
# the runner refuses a bash older than 5.1 before any target runs; and the
# script beside this test is executable (a copy that lost the bit fails rc 126
# on the direct run the target SPEC gates name).
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
T=$(mktemp -d "${TMPDIR:-/tmp}/targethash-test.XXXXXX") || exit 1
FAIL=0
trap 'rm -rf "$T"' EXIT

pass() { echo "ok   $1"; }
fail() { echo "FAIL $1"; FAIL=1; }
eq() { if [ "$2" = "$3" ]; then pass "$1"; else fail "$1 (got '$2', want '$3')"; fi; }
has() { # has NAME TEXT PATTERN: ok if TEXT matches the grep -E PATTERN
  if printf '%s\n' "$2" | grep -Eq -- "$3"; then pass "$1"; else fail "$1 (no match for '$3' in: $2)"; fi
}
lacks() { # lacks NAME TEXT PATTERN: ok if TEXT does not match the grep -E PATTERN
  if printf '%s\n' "$2" | grep -Eq -- "$3"; then fail "$1 (matched '$3')"; else pass "$1"; fi
}

# The script and its library in a temp dir: the recorded files it writes land
# under $T, never in the tree.
mkdir -p "$T/scripts" "$T/scripts/targethash"
cp "${SCRIPT:-$HERE/targethash.sh}" "$T/scripts/targethash.sh"
cp "$HERE/sweep_lib.sh" "$T/scripts/sweep_lib.sh"
SCRIPT=$T/scripts/targethash.sh

export FAKE_LOG=$T/fake.log
: > "$FAKE_LOG"

# mkbin DIR: the fake host binaries. The fake mangosim answers `sweep` and
# `hashes -verdict -seeds a:b` (with "i <sha(i)> ok -" rows; the sha of seed i
# is the sha256 of "targethash i", stable). FAKE_MODE picks the behaviour:
#   flip       hashes gives seed 2 a sha whose last hex digit moved (the tree moved)
#   badverdict hashes gives seed 3 the verdict word "OK!" (a malformed row)
#   missing    hashes prints one row fewer (a short set)
#   usage      sweep exits 2 (refused before any row)
#   rc3        sweep exits 3 (a broken run)
#   incon      sweep exits 2 and hashes gives seed 4 inconclusive (a result)
#   verdictrc  hashes prints every row but exits 2
#   gerrored   hashes prints seed 3 as errored (no sha), rc 0
#   emptysha   hashes gives seed 2 an empty sha, verdict ok
#   sha63      hashes gives seed 2 a 63-hex sha
#   cls        hashes gives seed 4 the class a-class (only the classes column moves)
#   trailws    hashes gives seed 5 a trailing space (only whitespace moves)
#   row        hashes writes seed 2's row as FAKE_ROW (@ = its good sha); the
#              fake driver below does the same
# and the fake driver (natsim):
#   dirty      seed 2 violates (rc 1, a result, still recorded)
#   errall     every seed errored ('N  errored -'), rc 1
#   okempty    every row 'N  ok -' (no sha), rc 0
#   drv2       every row good, rc 2 (usage: no result)
#   drv137     every row good, rc 137 (killed: no result)
#   norows     rc 0, writes no -hashes file
mkbin() {
  mkdir -p "$1"
  echo sha256:fake > "$1/image"
  for w in guest.wasm raft.wasm nutsdb.wasm bbolt.wasm rosedb.wasm badger.wasm nsq.wasm pebble.wasm paxi.wasm memberlist.wasm nats-v2.15.2.wasm; do : > "$1/$w"; done
  cat > "$1/mangosim" << 'EOF'
#!/bin/bash
# fake mangosim: sweep ... -seeds a:b ... -out D | hashes -verdict -seeds a:b D
echo "mangosim $*" >> "$FAKE_LOG"
if [ "$1" = sweep ]; then
  # FAKE_SLOWOUT/FAKE_SLOWSECS: the sweep whose -out is under FAKE_SLOWOUT
  # sleeps first (the TH_PAR rows need targets that finish out of order); the
  # done line after it lets a test tell a drained child from an orphan.
  [ -n "${FAKE_SLOWOUT:-}" ] && case $* in *"-out $FAKE_SLOWOUT"*) sleep "${FAKE_SLOWSECS:-0}";; esac
  # FAKE_BIGCAP_OUT/SLOT/BYTES: the sweep whose -out is under FAKE_BIGCAP_OUT
  # appends the filler to the runner's capture file for slot SLOT of THIS
  # run's PAROUT, so the runner's cat of that capture keeps it out of its wait
  # for tens of ms — the window a background job that dies by a signal is
  # dropped in, which the FAKE_KILLRC row needs. The PAROUT is found from this
  # process's parent — the target's subshell, whose stdout IS its slot capture,
  # /proc/$PPID/fd/1 — never by a name pattern over TMPDIR: targethash.sh
  # sources the box environment file, which on a cloud worker exports TMPDIR=/var/tmp over
  # the row's own TMPDIR redirect, and a glob there picks whichever PAROUT
  # sorts first — another concurrent run's, or a stale one left by a killed
  # runner (observed on the VM: dispatch thflake-repro, 2026-11-21, 8 of 20
  # four-copy rows rc 124 polling a Nov-20 corpse with no 0.rc; the filler
  # landed in that corpse's 0). A stdout that is no slot file (TH_PAR=1: no
  # subshell pair, no PAROUT) refuses (rc 3), never appends to a file that is
  # not this run's capture.
  if [ -n "${FAKE_BIGCAP_OUT:-}" ] && case $* in *" -out $FAKE_BIGCAP_OUT"*) true ;; *) false ;; esac; then
    cap=$(readlink "/proc/$PPID/fd/1")
    case $cap in */targethash-par.*/[0-9]*) ;; *)
      echo "fake: no slot file from the subshell ('$cap')" >&2; exit 3 ;; esac
    # the trailing newline keeps the runner's next output line (a FAIL) on a
    # line of its own, the way a real capture ends
    { head -c "${FAKE_BIGCAP_BYTES:-32000000}" /dev/zero | tr '\0' x; echo; } >> "${cap%/*}/$FAKE_BIGCAP_SLOT"
  fi
  [ "$FAKE_MODE" = usage ] && exit 2
  [ "$FAKE_MODE" = rc3 ] && exit 3
  [ "$FAKE_MODE" = incon ] && exit 2
  # FAKE_HOLDDIR: the sweep sleeps "$FAKE_HOLDDIR/<t>" seconds, <t> the target
  # its -out names (.../sweeproot/<t>/out) — per-target durations, so a row can
  # arrange which target holds a slot for how long; the launch-order rows
  # assert from the start lines' order, whose gaps are a hold, never a sleep
  # of the assertion.
  out=
  prev=
  for a in "$@"; do [ "$prev" = -out ] && out=$a; prev=$a; done
  t=${out%/out}; t=${t##*/}
  hold=0
  [ -n "${FAKE_HOLDDIR:-}" ] && [ -f "$FAKE_HOLDDIR/$t" ] && hold=$(cat "$FAKE_HOLDDIR/$t")
  case $hold in 0 | "") ;; *) sleep "$hold" ;; esac
  # FAKE_CONC: the sweep sleeps FAKE_CONC s, counting itself in "$FAKE_LOG.d"
  # (cnt under a lock, peak tracked) — a TH_PAR row asserts the runner's peak
  # concurrency from these markers, never from timing.
  if [ -n "${FAKE_CONC:-}" ]; then
    D=$FAKE_LOG.d
    thc() { ( flock 9
        c=$(cat "$D/cnt" 2> /dev/null || echo 0); c=$((c $1)); echo "$c" > "$D/cnt"
        p=$(cat "$D/peak" 2> /dev/null || echo 0); [ "$c" -gt "$p" ] && echo "$c" > "$D/peak"
      ) 9>> "$D/lock"; }
    thc +1
    sleep "$FAKE_CONC"
    thc -1
  fi
  # the done line only with the slow knob set (the TH_PAR orphan rows read
  # it); without it the log's line numbering stays what the rows above assert
  [ -n "${FAKE_SLOWOUT:-}" ] && echo "mangosim done $*" >> "$FAKE_LOG"
  exit 0
fi
shift  # hashes: -verdict -seeds a:b DIR
S=1:0
while [ $# -gt 0 ]; do case $1 in -seeds) S=$2 ;; esac; shift; done
a=${S%:*}; b=${S#*:}
for s in $(seq "$a" "$b"); do
  h=$(printf 'targethash %s' "$s" | sha256sum | cut -d' ' -f1)
  v=ok; cls=-; tail=
  if [ "$FAKE_MODE" = flip ] && [ "$s" = 2 ]; then h="${h%?}7"; fi
  if [ "$FAKE_MODE" = badverdict ] && [ "$s" = 3 ]; then v='OK!'; fi
  if [ "$FAKE_MODE" = missing ] && [ "$s" = "$b" ]; then continue; fi
  if [ "$FAKE_MODE" = incon ] && [ "$s" = 4 ]; then v=inconclusive; fi
  if [ "$FAKE_MODE" = gerrored ] && [ "$s" = 3 ]; then h=; v=errored; fi
  if [ "$FAKE_MODE" = emptysha ] && [ "$s" = 2 ]; then h=; fi
  if [ "$FAKE_MODE" = sha63 ] && [ "$s" = 2 ]; then h=${h%?}; fi
  if [ "$FAKE_MODE" = cls ] && [ "$s" = 4 ]; then cls=a-class; fi
  if [ "$FAKE_MODE" = trailws ] && [ "$s" = 5 ]; then tail=' '; fi
  if [ "$FAKE_MODE" = row ] && [ "$s" = 2 ]; then printf '%s\n' "${FAKE_ROW//@/$h}"; continue; fi
  echo "$s $h $v $cls$tail"
done
[ "$FAKE_MODE" = verdictrc ] && exit 2
exit 0
EOF
  # fake natsim (the driver contract): -wasm W -seeds a:b -j J args -hashes F -out D
  cat > "$1/natsim" << 'EOF'
#!/bin/bash
echo "natsim $*" >> "$FAKE_LOG"
# FAKE_KILLPPID: kill the parent — the target's inner subshell — with
# FAKE_KILLSIG (9): a target dying by signal, recorded as 128+sig by its
# outer subshell (natsim itself exits 0).
[ -n "${FAKE_KILLPPID:-}" ] && kill -"${FAKE_KILLSIG:-9}" "$PPID"
# FAKE_KILLRC=N: the driver kills its own parent — the target's inner
# subshell — with FAKE_KILLSIG (9) while the runner is busy printing the
# earlier target's capture, outside its wait, where bash drops a signal-killed
# job. Two polls stage and gate the kill (review 1083 r2: the rc poll alone
# could only show the kill landed after the target finished, never during the
# runner's copy-out of its capture — a poll that ends anywhere after the .rc
# would leave every verdict assertion standing, so the row's premise was
# unpinned; the copy-out is now pinned by the poll that fires the kill). The
# runner's PAROUT dir is found from this driver's own slot file — the inner
# subshell's stdout, /proc/$PPID/fd/1 — never by a name pattern over TMPDIR:
# targethash.sh sources ~/mangosim-env.sh, whose TMPDIR export on the VM
# overrides any TMPDIR the row sets, and a glob over the shared dir picks
# whichever PAROUT sorts first — another run's, or a stale corpse's with no
# 0.rc, and the poll never ends (observed on the VM: dispatch thflake-repro,
# 2026-11-21, 8 of 20 four-copy rows rc 124). At TH_PAR=1 the stdout is no
# slot file (no subshell pair, no PAROUT) and the driver refuses (rc 3)
# instead of polling forever.
if [ -n "${FAKE_KILLRC:-}" ]; then
  cap=$(readlink "/proc/$PPID/fd/1")
  case $cap in */targethash-par.*/[0-9]*) ;; *)
    echo "fake: no slot file from the inner subshell ('$cap')" >&2; exit 3 ;; esac
  # stage 1, the rc poll: the earlier target has finished, so its capture is
  # final (the sweep's filler append and the verdict line both precede the
  # .rc write). It only stages stage 2; the kill fires on the copy-out, never
  # on the rc. The .rcseen marker next to the log tells the row's slow reader
  # (the rowa block below) when to start draining: the reader's 2 s sleep is
  # counted from the rc, not from the launch, so the copy-out blocks for ~2 s
  # however long the fakes took to get here — and a driver that never gets
  # here leaves the runner blocked to the row's timeout, failing the row.
  until [ -f "${cap%/*}/$FAKE_KILLRC.rc" ]; do sleep 0.002; done
  : > "${FAKE_LOG}.rcseen"
  # stage 2, the copy-out poll (the kill's gate). The runner's copy-out of
  # the earlier target's capture is its cat of $PAROUT/<slot>: while it runs,
  # a child of the runner IS that cat — comm cat, the slot file its argument
  # — and nothing else is: the outer subshell that held the same file open as
  # its stdout from the launch to its exit also answers an fd-holder reading
  # (review 1124 r1 B1: that reading matched raft's own outer subshell,
  # alive past its .rc until its mv returns, the kill then landed inside the
  # runner's wait -n, and the poll's condition and the live= oracle below
  # read the same predicate, so both said yes). The row points the runner's
  # stdout at a pipe a slow reader drains (the rowa block below), so the
  # copy-out BLOCKS on the full pipe for the reader's whole sleep — a window
  # of seconds, not the tens of ms a file stdout gives, which no poll of a
  # fixture can hit reliably (measured on this class of box: a 100 MB
  # copy-out through tmpfs fits inside one 3 ms poll round). The driver kills
  # only after it has SEEN the cat, so the kill lands inside the copy-out by
  # construction. Bounded at 0.7 s of wall clock: the copy-out starts within
  # milliseconds of the rc (the runner wakes from its wait, scans and forks
  # the cat), and an outer subshell that lingers past its .rc (the planted
  # th-sleep shape) holds the runner in its wait for its whole linger — no
  # child of the runner is a cat before it — so a poll that has not seen the
  # cat by its bound reports poll=no and the kill lands outside the
  # copy-out, which the row's oracle lines name. bash 5's EPOCHREALTIME
  # gives the clock (µs); a value that does not parse falls back to 120 scan
  # rounds, fail closed.
  gp=$(ps -o ppid= -p "$PPID" 2> /dev/null | tr -d ' ')
  rn=$(ps -o ppid= -p "$gp" 2> /dev/null | tr -d ' ')
  win() { # true while the runner's copy-out cat of the earlier capture runs
    local p a
    for p in $(pgrep -P "$rn" 2> /dev/null); do
      [ "$(cat /proc/$p/comm 2> /dev/null)" = cat ] || continue
      a=$(tr '\0' '\n' < /proc/$p/cmdline 2> /dev/null | sed -n 2p)
      [ "$a" = "${cap%/*}/$FAKE_KILLRC" ] && return 0
    done
    return 1
  }
  case ${EPOCHREALTIME:-} in
    [0-9]*.[0-9]*) bd=${EPOCHREALTIME/./}; bd=$((bd + 700000)); n=0 ;;
    *) n=120 ;;
  esac
  inwin=no
  while :; do
    win && { inwin=yes; break; }
    if [ "$n" -gt 0 ]; then
      n=$((n - 1)); [ "$n" -eq 0 ] && break
    else
      t=${EPOCHREALTIME/./}; [ "$t" -ge "$bd" ] && break
    fi
    sleep 0.002
  done
  # the kill's timing oracles, read by the row: "kill after rc" re-tests the
  # rc at the moment of the kill (a poll that ends before raft's rc lands
  # the kill inside the runner's wait, where every verdict assertion of the
  # row still holds, and this line then reads "no"); "poll" is the poll's
  # own verdict and "live" re-tests the copy-out predicate then and there.
  # The oracle the row does not take from this block: FAKE_LOG.killed,
  # touched right before the kill, is what the row's reader waits for, and
  # the reader looks at the pipe itself — never at win — to check the
  # runner's stdout already held raft's bytes when the kill fired.
  if [ -f "${cap%/*}/$FAKE_KILLRC.rc" ]; then
    echo "kill after rc: yes" >> "$FAKE_LOG"
  else
    echo "kill after rc: no" >> "$FAKE_LOG"
  fi
  win && live=yes || live=no
  echo "kill during copy-out: poll=$inwin live=$live" >> "$FAKE_LOG"
  : > "${FAKE_LOG}.killed"
  kill -"${FAKE_KILLSIG:-9}" "$PPID"
fi
# FAKE_KILLGP: kill the grandparent — the target's outer subshell, the one
# that records the inner's status — before it can: no .rc file, the runner's
# fail-closed lost-status error.
[ -n "${FAKE_KILLGP:-}" ] && { gp=$(ps -o ppid= -p "$PPID" 2> /dev/null | tr -d ' '); [ -n "$gp" ] && kill -9 "$gp"; }
# FAKE_BADRC_ON=1: a malformed status file — FAKE_BADRC's bytes, renamed
# whole into this target's own .rc — then the grandparent (the outer subshell
# that would write the real one) killed: the runner must read the bytes as no
# verdict. The slot file is found from the outer subshell's stdout, which is
# $PAROUT/<slot>, never by a name pattern (another run's PAROUT can share the
# temp dir: observed on the VM with two suites at once).
if [ -n "${FAKE_BADRC_ON:-}" ]; then
  gp=$(ps -o ppid= -p "$PPID" 2> /dev/null | tr -d ' ')
  cap=$(readlink "/proc/$gp/fd/1")
  case $cap in */targethash-par.*/[0-9]*) ;; *) echo "fake: no slot file from the outer subshell ('$cap')" >&2; exit 3 ;; esac
  printf '%s' "${FAKE_BADRC-}" > "$cap.bad.t" && mv -f "$cap.bad.t" "$cap.rc"
  kill -9 "$gp"
fi
S=1:0; F=/dev/null
while [ $# -gt 0 ]; do case $1 in -seeds) S=$2 ;; -hashes) F=$2 ;; esac; shift; done
# FAKE_SLOWOUT/FAKE_SLOWSECS: sleep first (the TH_PAR rows need targets that
# finish out of order); only the target whose -out is under FAKE_SLOWOUT.
[ -n "${FAKE_SLOWOUT:-}" ] && case $* in *"-out $FAKE_SLOWOUT"*) sleep "${FAKE_SLOWSECS:-0}";; esac
a=${S%:*}; b=${S#*:}
rc=0
[ "$FAKE_MODE" = norows ] && exit 0
: > "$F"
for s in $(seq "$a" "$b"); do
  h=$(printf 'targethash %s' "$s" | sha256sum | cut -d' ' -f1)
  v=ok; cls=-
  if [ "$FAKE_MODE" = dirty ] && [ "$s" = 2 ]; then v='violating'; cls='lost-ack'; rc=1; fi
  if [ "$FAKE_MODE" = errall ]; then h=; v=errored; rc=1; fi
  if [ "$FAKE_MODE" = okempty ]; then h=; fi
  if [ "$FAKE_MODE" = row ] && [ "$s" = 2 ]; then printf '%s\n' "${FAKE_ROW//@/$h}" >> "$F"; continue; fi
  echo "$s $h $v $cls" >> "$F"
  echo "seed=$s trace_sha256=$h virt=1s faults= acked=1 attempts=1 fatal=0: $v"
done
echo "TOTAL seeds=$a:$b map[] kinds=map[] wall=1s (j=6) options=[]"
[ "$FAKE_MODE" = drv2 ] && exit 2
[ "$FAKE_MODE" = drv137 ] && exit 137
exit $rc
EOF
  chmod +x "$1/mangosim" "$1/natsim"
}
mkbin "$T/bin"

# TSHA: a well-formed main sha for the header (record wants 40 lowercase hex).
TSHA=0123456789abcdef0123456789abcdef01234567

# th MODE TARGET...: run the script on the fake binaries; sets OUT and RC.
th() {
  OUT=$(env FAKE_MODE="${FAKE_MODE:-good}" FAKE_ROW="${FAKE_ROW:-}" TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" \
    FAKE_SLOWOUT="${FAKE_SLOWOUT:-}" FAKE_SLOWSECS="${FAKE_SLOWSECS:-0}" \
    FAKE_CONC="${FAKE_CONC:-}" FAKE_KILLPPID="${FAKE_KILLPPID:-}" TH_LAUNCH_FIRST="${TH_LAUNCH_FIRST:-}" FAKE_HOLDDIR="${FAKE_HOLDDIR:-}" \
    FAKE_KILLSIG="${FAKE_KILLSIG:-}" FAKE_KILLGP="${FAKE_KILLGP:-}" FAKE_KILLRC="${FAKE_KILLRC:-}" FAKE_BIGCAP_OUT="${FAKE_BIGCAP_OUT:-}" \
    FAKE_BIGCAP_SLOT="${FAKE_BIGCAP_SLOT:-}" FAKE_BIGCAP_BYTES="${FAKE_BIGCAP_BYTES:-}" TH_FAKE_BASH_VERSION="${TH_FAKE_BASH_VERSION:-}" \
    TH_MAIN_SHA=$TSHA TH_GOVER=go9.9.9 TH_PAR="${THP-1}" J=2 timeout "${THTO:-120}" bash "$SCRIPT" "$@" 2>&1)
  RC=$?
}

shaof() { local s=$1; printf 'targethash %s' "$s" | sha256sum | cut -d' ' -f1; }

# ---- 0. the script beside this test is executable. The target SPEC gates name
# it as a bare command (./scripts/targethash.sh check <target>), and a copy
# that lost the bit fails rc 126 before any check runs. The row reads the
# script's own path, not the $T copy (whose mode follows this file's cp), so it
# also holds in a shipped copy, which is not a git checkout.
eq "scripts/targethash.sh beside this test is executable (a direct ./scripts/targethash.sh run of a copy without the bit fails rc 126; fix: git update-index --chmod=+x scripts/targethash.sh)" \
  "$([ -x "$HERE/targethash.sh" ] && echo y || echo n)" y

# ---- 1. record: the file, its header, its rows, the sweep's argv
th record raft
eq "record raft: rc" "$RC" 0
has "record raft: line" "$OUT" '^recorded raft: 60 seeds -> targethash/raft.txt$'
f=$T/scripts/targethash/raft.txt
eq "record raft: 61 lines (header + 60)" "$(wc -l < "$f")" 61
eq "record raft: header" "$(sed -n 1p "$f")" "# target=raft seeds=1:60 main=$TSHA go=go9.9.9"
eq "record raft: row 1" "$(sed -n 2p "$f")" "1 $(shaof 1) ok -"
eq "record raft: row 60 (sorted)" "$(sed -n 61p "$f")" "60 $(shaof 60) ok -"
has "record raft: sweep argv" "$(sed -n 1p "$FAKE_LOG")" '^mangosim sweep -shard sha256:fake -wasm [^ ]*raft\.wasm -seeds 1:60 -j 2 -liveness -fs ext4 -out '
has "record raft: hashes -verdict argv" "$(sed -n 2p "$FAKE_LOG")" '^mangosim hashes -verdict -seeds 1:60 '

# ---- 2. check passes on the same tree, and # lines are ignored
th check raft
eq "check raft: rc" "$RC" 0
has "check raft: PASS line" "$OUT" '^PASS raft: equal to targethash/raft\.txt \(60 seeds\)$'
printf '# a note line\n' >> "$f"
th check raft
eq "check raft ignores # lines: rc" "$RC" 0

# ---- 3. a one-hex-digit change fails, in the file and in this tree
sed -i "2s/^1 $(shaof 1) /1 $(shaof 1)x /" "$f"
th check raft
eq "file hash changed: rc" "$RC" 1
has "file hash changed: FAIL" "$OUT" '^FAIL raft: this tree differs'
has "file hash changed: the diff line" "$OUT" '^  < 1 '
sed -i "2s/^1 [0-9a-f]*x /1 $(shaof 1) /" "$f"  # restore
th check raft
eq "restored: rc" "$RC" 0
FAKE_MODE=flip th check raft
eq "tree hash moved: rc" "$RC" 1
has "tree hash moved: FAIL" "$OUT" '^FAIL raft: this tree differs'

# ---- 4. a verdict-word change fails (not only the hash column)
sed -i '3s/ ok / OK! /' "$f"
th check raft
eq "file verdict changed: rc" "$RC" 1
sed -i '3s/ OK! / ok /' "$f"
FAKE_MODE=badverdict th check raft
eq "malformed verdict row: rc" "$RC" 1
has "malformed verdict row: names the run" "$OUT" '^FAIL raft: the sweep gave no full row set'

# ---- 5. a missing file, a short set
rm -f "$f"
th check raft
eq "missing file: rc" "$RC" 1
has "missing file: FAIL" "$OUT" '^FAIL raft: no hash file'
FAKE_MODE=missing th record raft
eq "short set: record rc" "$RC" 1

# ---- 6. fail closed: unknown mode, unknown target, a non-base target, a broken run
th play raft
eq "unknown mode: rc" "$RC" 2
th check bogus
eq "unknown target: rc" "$RC" 2
th record raft-main
eq "variant is not a base target: rc" "$RC" 2
has "variant message" "$OUT" 'not a base target'
FAKE_MODE=rc3 th record etcdraft
eq "sweep rc 3: record rc" "$RC" 1
OUT=$(bash "$SCRIPT" 2>&1); RC=$?
eq "no args: rc" "$RC" 2

# ---- 7. kv is no target here (`mangosim sweep` runs only the raft scenario;
# hashcheck.sh proves kv): record and check refuse it, and no file is written
th record kv
eq "record kv: rc" "$RC" 2
has "record kv: reason" "$OUT" '^FAIL kv: not a base target'
eq "record kv: no file" "$(ls "$T/scripts/targethash/kv.txt" 2> /dev/null | wc -l)" 0
th check kv
eq "check kv: rc" "$RC" 2

# ---- 8. the driver row: -hashes before -out, rc 1 is a result, rows recorded
: > "$FAKE_LOG"; th record nats
eq "record nats: rc" "$RC" 0
has "nats: driver argv" "$(sed -n 1p "$FAKE_LOG")" '^natsim -wasm [^ ]*guest\.wasm -seeds 1:20 -j 2 -faults 4 -partdrop -eio 0\.0002 -fs ext4 -hashes [^ ]* -out '
eq "nats: 20 seeds" "$(grep -c '^[0-9]' "$T/scripts/targethash/nats.txt")" 20
th check nats
eq "check nats: rc" "$RC" 0
FAKE_MODE=dirty th check nats
eq "a violating seed moved: rc" "$RC" 1

# ---- 9. the base-target list: every sweep_lib target minus the variants
LIST=$(bash -c '. "$1"
VARIANTS=" raft-main raft-x2 etcdraft-full nats-clock1h nats-wq-control nats-wq-masked nats-eio-control nats-eio-masked "
BASE=""
for t in $SWEEP_TARGETS; do case $VARIANTS in *" $t "*) ;; *) BASE="$BASE $t" ;; esac; done
echo "$BASE"' _ "$HERE/sweep_lib.sh")
OUT=$(bash "$SCRIPT" 2>&1)
GOT=$(sed -n 's/^usage: .*base targets:\(.*\))$/\1/p' <<<"$OUT")
eq "the base-target list" "$(echo $GOT)" "$(echo $LIST)"
for tg in $LIST; do has "base list names $tg" " $GOT " " $tg "; done

# ---- 9b. a recorded file whose stem is no base target: bare check (no target
# argument) refuses it before any sweep — its target left SWEEP_TARGETS or
# became a variant, so nothing compares the file again, while check still
# prints PASS for the rest and the stale record reads as covered. A check with
# a target argument checks only what it names (the file is ignored), and
# record never deletes a file. The refusal is one line, the shape of the
# not-a-base-target refusal above; the stub sweep not running is pinned
# through the empty log.
printf 'stale\n' > "$T/scripts/targethash/gone.txt" # an orphan; the body is never read
: > "$FAKE_LOG"
th check
eq "bare check with recorded gone.txt: rc" "$RC" 2
eq "bare check with recorded gone.txt: exactly one line" "$OUT" \
  "FAIL gone: targethash/gone.txt is recorded, but gone is not a base target (base targets:$LIST): delete the file, or restore its row in SWEEP_TARGETS"
eq "bare check with recorded gone.txt: no sweep ran" "$(wc -c < "$FAKE_LOG")" 0
rm -f "$T/scripts/targethash/gone.txt"
# a variant's file is the same refusal (raft-main is in SWEEP_TARGETS, not a
# base target): comparing with SWEEP_TARGETS instead of BASE_TARGETS takes it
: > "$T/scripts/targethash/raft-main.txt"
: > "$FAKE_LOG"
th check
eq "bare check with recorded raft-main.txt: rc" "$RC" 2
eq "bare check with recorded raft-main.txt: exactly one line" "$OUT" \
  "FAIL raft-main: targethash/raft-main.txt is recorded, but raft-main is not a base target (base targets:$LIST): delete the file, or restore its row in SWEEP_TARGETS"
eq "bare check with recorded raft-main.txt: no sweep ran" "$(wc -c < "$FAKE_LOG")" 0
rm -f "$T/scripts/targethash/raft-main.txt"
# a stem of two base targets and a space is refused before the membership
# match, which takes 'raft etcdraft' for one word (the two are neighbours in
# SWEEP_TARGETS, so the " $t " match accepts it)
printf 'stale\n' > "$T/scripts/targethash/raft etcdraft.txt"
: > "$FAKE_LOG"
th check
eq "bare check with recorded 'raft etcdraft.txt': rc" "$RC" 2
eq "bare check with recorded 'raft etcdraft.txt': exactly one line" "$OUT" \
  "FAIL raft etcdraft: targethash/raft etcdraft.txt is recorded, but raft etcdraft is not a base target (base targets:$LIST): delete the file, or restore its row in SWEEP_TARGETS"
rm -f "$T/scripts/targethash/raft etcdraft.txt"
# a check with a target argument ignores the extra file: the same rc and the
# same bytes as the run without it (nats, whose file this point of the fixture
# holds: section 5 removed raft.txt and the re-record comes later)
th check nats; O3OUT=$OUT; O3RC=$RC
printf 'stale\n' > "$T/scripts/targethash/gone.txt"
th check nats
eq "check nats with recorded gone.txt: rc (and without it)" "${O3RC}${RC}" "00"
eq "check nats with recorded gone.txt: the bytes of the run without it" "$OUT" "$O3OUT"
rm -f "$T/scripts/targethash/gone.txt"
# the unchanged set is as before: a file for every base target and no extra
# file, bare check passes and prints one PASS per base target. The set comes
# from a copy with SWEEP_TARGETS narrowed to the base targets this suite can
# record with its fakes (paxi's paxisim has no fake in mkbin), the section 15
# override, so record writes a file for each and the scan then finds nothing
# to refuse.
BS="raft etcdraft nats nutsdb bbolt"
E9=$T/bareset; rm -rf "$E9"; mkdir -p "$E9/scripts/targethash"
cp "$SCRIPT" "$E9/scripts/targethash.sh"
{ cat "$T/scripts/sweep_lib.sh"; printf 'SWEEP_TARGETS="%s"\n' "$BS"; } > "$E9/scripts/sweep_lib.sh"
OUT=$(env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" TH_MAIN_SHA=$TSHA \
  TH_GOVER=go9.9.9 J=2 timeout 120 bash "$E9/scripts/targethash.sh" record $BS 2>&1); RC=$?
eq "bare check setup: record the narrowed set: rc" "$RC" 0
OUT=$(env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" TH_MAIN_SHA=$TSHA \
  TH_GOVER=go9.9.9 J=2 timeout 120 bash "$E9/scripts/targethash.sh" check 2>&1); RC=$?
eq "bare check on the unchanged set: rc" "$RC" 0
eq "bare check on the unchanged set: one PASS per base target" \
  "$(printf '%s\n' "$OUT" | grep -c '^PASS ')" "$(echo $BS | wc -w)"

# A bare record never scans: the orphan stays in place and record rewrites its
# base targets' files (the refusal is the check arm's; a target that left
# SWEEP_TARGETS is re-recorded, not refused, and the stale file is the
# follow-up's to delete). The rewritten file is removed first, so its return
# shows the sweeps ran; the log pins that too.
rm -f "$E9/scripts/targethash/raft.txt"
: > "$FAKE_LOG"
printf 'stale\n' > "$E9/scripts/targethash/gone.txt"
OUT=$(env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" TH_MAIN_SHA=$TSHA \
  TH_GOVER=go9.9.9 J=2 timeout 120 bash "$E9/scripts/targethash.sh" record 2>&1); RC=$?
eq "bare record with recorded gone.txt: rc" "$RC" 0
eq "bare record with recorded gone.txt: the sweep ran" \
  "$([ -s "$FAKE_LOG" ] && echo ran || echo idle)" ran
eq "bare record with recorded gone.txt: every base file written" \
  "$([ -f "$E9/scripts/targethash/raft.txt" ] && echo yes || echo no)" yes
eq "bare record with recorded gone.txt: the orphan is untouched" \
  "$(cat "$E9/scripts/targethash/gone.txt")" stale
lacks "bare record with recorded gone.txt: no refusal" "$OUT" 'FAIL gone'
rm -f "$E9/scripts/targethash/gone.txt"

# A bare check on a hash dir with no *.txt at all: the pattern stays literal,
# is no file, and the scan skips it — each base target then fails "record it
# first" with rc 1, never a FAIL *: line and never the scan's rc 2. (The
# section 15 rows cannot stand in: they exit earlier, at the no-base-target
# refusal, before the scan.)
E8=$T/nofiles; rm -rf "$E8"; mkdir -p "$E8/scripts/targethash"
cp "$SCRIPT" "$E8/scripts/targethash.sh"
cp "$T/scripts/sweep_lib.sh" "$E8/scripts/sweep_lib.sh"
: > "$FAKE_LOG"
OUT=$(env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" TH_MAIN_SHA=$TSHA \
  TH_GOVER=go9.9.9 J=2 timeout 120 bash "$E8/scripts/targethash.sh" check 2>&1); RC=$?
eq "bare check on an empty hash dir: rc" "$RC" 1
has "bare check on an empty hash dir: no hash file" "$OUT" '^FAIL [a-z]+: no hash file \('
lacks "bare check on an empty hash dir: no scan of the unexpanded pattern" "$OUT" 'targethash/\*\.txt|^FAIL \*'
eq "bare check on an empty hash dir: no sweep ran" "$(wc -c < "$FAKE_LOG")" 0

# Fresh good files for the sections below.
th record raft; eq "re-record raft: rc" "$RC" 0
th record nats; eq "re-record nats: rc" "$RC" 0
f=$T/scripts/targethash/raft.txt; fn=$T/scripts/targethash/nats.txt
cp "$f" "$T/raft.good"; cp "$fn" "$T/nats.good"

# ---- 10. a row that proves no trace fails, for both kinds, in record and
# check, and a failed record leaves the file alone: the sha must be 64 hex,
# and an errored seed is refused (its row carries no trace and no error text).
for mode in emptysha sha63 gerrored; do
  for op in record check; do
    FAKE_MODE=$mode th $op raft
    eq "mangosim $mode: $op rc" "$RC" 1
    has "mangosim $mode: $op names why" "$OUT" '^FAIL raft: the sweep gave no full row set \((a malformed row: 2 |errored seed\(s\): 3\))'
  done
done
eq "mangosim: a failed record leaves the file" "$(cmp -s "$f" "$T/raft.good" && echo same)" same
for mode in errall okempty; do
  for op in record check; do
    FAKE_MODE=$mode th $op nats
    eq "driver $mode: $op rc" "$RC" 1
    has "driver $mode: $op names why" "$OUT" '^FAIL nats: the sweep gave no full row set \((a malformed row: 1  ok -|errored seed\(s\): 1 2 3 .* 20)\)'
  done
done
eq "driver: a failed record leaves the file" "$(cmp -s "$fn" "$T/nats.good" && echo same)" same

# ---- 10b. every malformed row shape fails, for both kinds, in record and
# check, with its reason (a table, so the next parser change meets every
# shape): FAKE_ROW is seed 2's row, @ its good sha. A vacuous seed's real row
# (a trace sha, verdict errored) is refused as errored, not as malformed.
UP=$(shaof 2 | tr a-f A-F)
TAB=$(printf '\t')
ROWS=(
  "65 hex|2 @0 ok -|malformed"
  "upper case|2 $UP ok -|malformed"
  "host verdict clean|2 @ clean -|malformed"
  "host verdict known|2 @ known -|malformed"
  "host verdict known-warn|2 @ known-warn -|malformed"
  "empty classes|2 @ ok |malformed"
  "tab seed-sha|2${TAB}@ ok -|malformed"
  "tab sha-verdict|2 @${TAB}ok -|malformed"
  "tab verdict-classes|2 @ ok${TAB}-|malformed"
  "missing column|2 @ ok|malformed"
  "vacuous errored|2 @ errored -|errored"
)
for r in "${ROWS[@]}"; do
  IFS='|' read -r name row why <<<"$r"
  case $why in
    malformed) want='a malformed row: 2[[:space:]]' ;;
    errored) want='errored seed\(s\): 2\)' ;;
  esac
  for kt in raft nats; do
    for op in record check; do
      FAKE_ROW=$row FAKE_MODE=row th $op $kt
      eq "row $name ($kt): $op rc" "$RC" 1
      has "row $name ($kt): $op names why" "$OUT" "^FAIL $kt: the sweep gave no full row set \($want"
    done
  done
done
eq "row table: raft file kept" "$(cmp -s "$f" "$T/raft.good" && echo same)" same
eq "row table: nats file kept" "$(cmp -s "$fn" "$T/nats.good" && echo same)" same

# ---- 10c. a good row whose class holds spaces (paxi's "guest crash"): record
# keeps the row byte-for-byte and a check with the same row passes, for both
# kinds; the good files come back afterwards.
H2=$(shaof 2)
CLSROWS=(
  "violating guest crash|2 @ violating guest crash"
  "inconclusive a b c|2 @ inconclusive a b c"
)
for r in "${CLSROWS[@]}"; do
  IFS='|' read -r name row <<<"$r"
  for kt in raft nats; do
    FAKE_ROW=$row FAKE_MODE=row th record $kt
    eq "spaced class $name ($kt): record rc" "$RC" 0
    eq "spaced class $name ($kt): row kept" "$(sed -n 3p "$T/scripts/targethash/$kt.txt")" "${row//@/$H2}"
    FAKE_ROW=$row FAKE_MODE=row th check $kt
    eq "spaced class $name ($kt): check rc" "$RC" 0
    has "spaced class $name ($kt): check PASS" "$OUT" "^PASS $kt: equal to targethash/$kt\.txt"
  done
done
cp "$T/raft.good" "$f"; cp "$T/nats.good" "$fn"
eq "spaced class: raft file restored" "$(cmp -s "$f" "$T/raft.good" && echo same)" same
eq "spaced class: nats file restored" "$(cmp -s "$fn" "$T/nats.good" && echo same)" same

# ---- 11. the rc guards: each exit that is no result fails, each that is a
# result passes.
for m in drv2:2 drv137:137; do
  FAKE_MODE=${m%:*} th check nats
  eq "driver rc ${m#*:}: check rc" "$RC" 1
  has "driver rc ${m#*:}: names it" "$OUT" "^FAIL nats: the sweep gave no full row set \(natsim rc=${m#*:}\)"
done
FAKE_MODE=norows th check nats
eq "driver wrote no rows: check rc" "$RC" 1
has "driver wrote no rows: names it" "$OUT" 'no rows file'
FAKE_MODE=verdictrc th check raft
eq "hashes -verdict rc 2: check rc" "$RC" 1
has "hashes -verdict rc 2: names it" "$OUT" 'mangosim hashes -verdict rc=2'
FAKE_MODE=rc3 th check raft
has "mangosim sweep rc 3: names it" "$OUT" 'mangosim sweep rc=3'
FAKE_MODE=incon th record raft
eq "mangosim sweep rc 2 with an inconclusive seed: record rc" "$RC" 0
eq "inconclusive row recorded" "$(sed -n 5p "$f")" "4 $(shaof 4) inconclusive -"
FAKE_MODE=incon th check raft
eq "inconclusive: check rc" "$RC" 0
cp "$T/raft.good" "$f"
# A build failure exits 2 at once: the targets after it never run. The build
# runs (no TARGETHASH_BIN) against a fake go that fails, first on PATH (the
# guard below refuses to run otherwise), and HOME is a temp dir so
# ~/mangosim-env.sh cannot put a real go in front of it.
FG=$T/fakego; mkdir -p "$FG" "$T/home"
printf '#!/bin/bash\necho "fakego $*" >> "$FAKE_LOG"\nexit 1\n' > "$FG/go"; chmod +x "$FG/go"
FPATH=$FG:$PATH
if [ "$(PATH=$FPATH command -v go)" != "$FG/go" ]; then
  fail "build failure: the fake go is not the go on PATH; refusing to run"
else
  : > "$FAKE_LOG"
  OUT=$(env -u TARGETHASH_BIN HOME="$T/home" PATH="$FPATH" FAKE_MODE=good TARGETHASH_ROOT="$T/sweeproot" \
    TH_MAIN_SHA=$TSHA TH_GOVER=go9.9.9 J=2 timeout 120 bash "$SCRIPT" check raft nats 2>&1)
  RC=$?
  eq "build failure: rc" "$RC" 2
  has "build failure: FAIL line" "$OUT" '^FAIL raft: build failed'
  has "build failure: the fake go ran" "$(cat "$FAKE_LOG")" '^fakego '
  eq "build failure: nats never ran" "$(grep -c -e '^natsim' -e '^fakego.*natsim' "$FAKE_LOG")" 0
fi

# ---- 12. several targets: one failing target fails the run whatever its
# place, and the loop still checks the others.
th check nats raft; eq "two good targets: rc" "$RC" 0
sed -i "2s/^1 $(shaof 1) /1 $(shaof 1 | tr 0-9a-f 1-9a-f0) /" "$f"
th check raft nats
eq "failing target first: rc" "$RC" 1
has "failing target first: raft FAIL" "$OUT" '^FAIL raft: this tree differs'
has "failing target first: nats still checked" "$OUT" '^PASS nats:'
th check nats raft
eq "failing target last: rc" "$RC" 1
has "failing target last: raft FAIL" "$OUT" '^FAIL raft: this tree differs'
cp "$T/raft.good" "$f"

# ---- 13. the classes column and whitespace are compared too, on either side
sed -i '5s/ ok -$/ ok a-class/' "$f"
th check raft; eq "file classes changed: rc" "$RC" 1
cp "$T/raft.good" "$f"
FAKE_MODE=cls th check raft; eq "tree classes changed: rc" "$RC" 1
sed -i '5s/ ok -$/ ok  -/' "$f"
th check raft; eq "file whitespace inside a row: rc" "$RC" 1
cp "$T/raft.good" "$f"
sed -i '6s/$/ /' "$f"
th check raft; eq "file trailing space: rc" "$RC" 1
cp "$T/raft.good" "$f"
FAKE_MODE=trailws th check raft; eq "tree trailing space: rc" "$RC" 1
th check raft; eq "restored raft: rc" "$RC" 0

# ---- 14. record refuses a file without a main sha (a tree with no git, as in
# a batch-runner copy, and no TH_MAIN_SHA) or with one that is not a full
# 40-hex sha: rc 2 before any sweep, no file left behind
f=$T/scripts/targethash/raft.txt; cp "$f" "$T/raft.keep"
: > "$FAKE_LOG"
OUT=$(env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" GIT_DIR=/nonexistent \
  TH_GOVER=go9.9.9 J=2 timeout 120 bash "$SCRIPT" record raft 2>&1); RC=$?
eq "record without a main sha: rc" "$RC" 2
has "record without a main sha: reason" "$OUT" "no main sha"
eq "record without a main sha: file unchanged" "$(cmp -s "$f" "$T/raft.keep"; echo $?)" 0
eq "record without a main sha: no temp file" "$(ls "$T/scripts/targethash/raft.txt.tmp" 2> /dev/null | wc -l)" 0
eq "record without a main sha: no sweep ran" "$(wc -c < "$FAKE_LOG")" 0
for bad in unknown c52e6798 "x y" 0123456789ABCDEF0123456789ABCDEF01234567 \
  0123456789abcdef0123456789abcdef012345678 0123456789abcdef0123456789abcdef0123456; do
  : > "$FAKE_LOG"
  OUT=$(env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" TH_MAIN_SHA="$bad" \
    TH_GOVER=go9.9.9 J=2 timeout 120 bash "$SCRIPT" record raft 2>&1); RC=$?
  eq "record with main sha '$bad': rc" "$RC" 2
  has "record with main sha '$bad': reason" "$OUT" "is not a full 40-hex commit sha"
  eq "record with main sha '$bad': file unchanged" "$(cmp -s "$f" "$T/raft.keep"; echo $?)" 0
  eq "record with main sha '$bad': no sweep ran" "$(wc -c < "$FAKE_LOG")" 0
done
# check needs no main sha (a batch-runner copy has no git)
OUT=$(env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" GIT_DIR=/nonexistent \
  TH_GOVER=go9.9.9 J=2 timeout 120 bash "$SCRIPT" check raft 2>&1); RC=$?
eq "check without a main sha: rc" "$RC" 0

# ---- 15. an empty base-target list fails closed: a SWEEP_TARGETS that is
# empty, or names only variants, must not give a check that checks nothing
for tl in "" "raft-main nats-eio-masked"; do
  E=$T/empty; rm -rf "$E"; mkdir -p "$E/scripts/targethash"
  cp "$SCRIPT" "$E/scripts/targethash.sh"
  { cat "$T/scripts/sweep_lib.sh"; printf 'SWEEP_TARGETS="%s"\n' "$tl"; } > "$E/scripts/sweep_lib.sh"
  for m in check record; do
    : > "$FAKE_LOG"
    OUT=$(env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" TH_MAIN_SHA=$TSHA \
      TH_GOVER=go9.9.9 J=2 timeout 120 bash "$E/scripts/targethash.sh" $m 2>&1); RC=$?
    eq "$m with SWEEP_TARGETS='$tl': rc" "$RC" 2
    has "$m with SWEEP_TARGETS='$tl': reason" "$OUT" "no base target"
    eq "$m with SWEEP_TARGETS='$tl': exactly one line" "$OUT" \
      "targethash: no base target (SWEEP_TARGETS in $E/scripts/sweep_lib.sh names none that is not a variant)"
    eq "$m with SWEEP_TARGETS='$tl': no sweep ran" "$(wc -c < "$FAKE_LOG")" 0
  done
done

# A blank caller argument is the same fail-closed, but the blame is the
# arguments, not SWEEP_TARGETS (the fixture's SWEEP_TARGETS is the normal one
# with base targets, so the argument is the only empty thing): every kind of
# whitespace default IFS splits on, one row per kind ($'\n', not $(printf
# '\n'): command substitution strips the trailing newline).
NL=$'\n'
for ab in "space| " "tab|$(printf '\t')" "newline|$NL" "mix| $(printf '\t')$NL"; do
  an=${ab%%|*}; av=${ab#*|}
  for m in check record; do
    : > "$FAKE_LOG"
    th $m "$av"
    eq "$m with a blank $an argument: rc" "$RC" 2
    eq "$m with a blank $an argument: exactly one line, the arguments message" "$OUT" \
      'targethash: the target arguments name no target'
    eq "$m with a blank $an argument: no sweep ran" "$(wc -c < "$FAKE_LOG")" 0
  done
done

# A blank argument is refused even next to a real target: the join with "$*"
# would fold it away (check raft '' would silently become check raft), so each
# argument is tested on its own, before the join. check " " raft, check raft ""
# and check raft $'\t' all exit 2 with the arguments message.
for ab in "space first| |raft" "empty after|raft|" "tab after|raft|$(printf '\t')"; do
  an=${ab%%|*}; rest=${ab#*|}; a1=${rest%%|*}; a2=${rest#*|}
  for m in check record; do
    : > "$FAKE_LOG"
    th $m "$a1" "$a2"
    eq "$m with a blank $an argument next to a real target: rc" "$RC" 2
    eq "$m with a blank $an argument next to a real target: message" "$OUT" \
      'targethash: the target arguments name no target'
    eq "$m with a blank $an argument next to a real target: no sweep ran" "$(wc -c < "$FAKE_LOG")" 0
  done
done

# A target argument is a literal name: the split that feeds the guard and both
# loops keeps globbing off, so a pattern argument names that literal target —
# which is not a base target: rc 2, no sweep — never the cwd's files whose
# names match. The rows run from a cwd holding one file per matching base
# target, so a globbing split would check those instead and pass (rc 0).
G=$T/glob; rm -rf "$G"; mkdir -p "$G"; : > "$G/raft"; : > "$G/nats"
for pat in 'n*' '*'; do
  : > "$FAKE_LOG"
  OUT=$(cd "$G" && env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" TH_MAIN_SHA=$TSHA \
    TH_GOVER=go9.9.9 J=2 timeout 120 bash "$SCRIPT" check "$pat" 2>&1); RC=$?
  eq "check '$pat' from a cwd holding matching files: rc" "$RC" 2
  eq "check '$pat' from a cwd holding matching files: message" "$OUT" \
    "FAIL $pat: not a base target (base targets:$LIST)"
  eq "check '$pat' from a cwd holding matching files: no sweep ran" "$(wc -c < "$FAKE_LOG")" 0
done

# ---- 16. record refuses a dirty git tree: main= in a header is the proof of
# which main produced the hashes, so uncommitted changes to tracked files
# (staged or not, and with TH_MAIN_SHA set too) exit 2 before any sweep and
# leave the file alone; the checkout is seen from the tree (.git — also in a
# git worktree checkout, where .git is a file and the same rows rerun), so a
# git that cannot run (a broken git config) fails closed naming the diff's rc
# instead of skipping the check; the caller's repo-location environment
# (GIT_DIR, GIT_WORK_TREE, GIT_INDEX_FILE, GIT_COMMON_DIR,
# GIT_OBJECT_DIRECTORY, GIT_ALTERNATE_OBJECT_DIRECTORIES) is ignored — a
# GIT_WORK_TREE at a clean copy, or GIT_DIR+GIT_WORK_TREE at another clean
# repo, cannot let a dirty checkout record, and main_sha names this
# checkout's HEAD, never the other repo's; scripts/targethash/ is the
# one exempt path (tracked on main and rewritten by record itself: a record
# then a re-record with a new TH_MAIN_SHA in the same checkout both pass),
# while a dirty tracked file outside scripts/ (host code) and a dirty file
# next to the exempt dir still refuse, and so does a staged add (or an
# intent-to-add) of a file HEAD lacks, which only the diff can see; a tree
# with only untracked files
# still records; changes git diff cannot see because it compares cleaned
# content (a CRLF edit under core.autocrlf or a tracked text=auto
# .gitattributes, a clean-filter through core.attributesFile, an
# assume-unchanged file, a symlink made a regular file under
# core.symlinks=false, two files swapping bytes, a hidden edit of the script
# itself, a HEAD path ending in CR) still refuse with the plain line, through
# the byte check, while a clean tree with a symlink records; check in a dirty tree is
# unchanged; a git diff error
# through a fake git first on PATH (it prints a fatal line, so git's own
# stderr must not leak into the refusal) fails closed naming the rc. A tree
# with no git keeps needing TH_MAIN_SHA (section 14). The fixture is a small
# git repo with the copy at $GM/scripts/, the same two levels under its
# root as in this repo's checkout (the module in a subdirectory; the script
# reads the layout, so the directory's name is neutral). Section 15b reruns
# the record guard with the module at the repo root, the export's layout.
GM=mod
GR=$T/gitrepo; rm -rf "$GR"
mkdir -p "$GR/$GM/scripts" "$GR/$GM/host"
cp "$SCRIPT" "$GR/$GM/scripts/targethash.sh"
cp "$T/scripts/sweep_lib.sh" "$GR/$GM/scripts/sweep_lib.sh"
printf 'package host\n' > "$GR/$GM/host/a.go"
printf 'package host\n' > "$GR/$GM/host/b.go"
ln -s a.go "$GR/$GM/host/link"
: > "$GR/$GM/scripts/x.txt"
GS=$GR/$GM/scripts/targethash.sh
GF=$GR/$GM/scripts/targethash
if git -C "$GR" init -q && git -C "$GR" add -A && git -C "$GR" -c user.name=t -c user.email=t@t commit -qm "targethash fixture"; then
  # thg MODE TARGET...: like th on the fixture's copy (GSX overrides the
  # script under test, for the worktree rows); THM (if set) exports TH_MAIN_SHA
  thg() {
    if [ -n "${THM:-}" ]; then
      OUT=$(env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" TH_MAIN_SHA="$THM" \
        TH_GOVER=go9.9.9 J=2 timeout 120 bash "${GSX:-$GS}" "$@" 2>&1)
    else
      OUT=$(env -u TH_MAIN_SHA FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" \
        TH_GOVER=go9.9.9 J=2 timeout 120 bash "${GSX:-$GS}" "$@" 2>&1)
    fi
    RC=$?
  }

  # (a) a clean repo records, and with no TH_MAIN_SHA the header names git HEAD
  GHEAD=$(git -C "$GR" rev-parse HEAD)
  thg record raft
  eq "clean repo: record rc" "$RC" 0
  has "clean repo: recorded" "$OUT" '^recorded raft: 60 seeds -> targethash/raft\.txt$'
  eq "clean repo: header names git HEAD" "$(sed -n 1p "$GF/raft.txt")" "# target=raft seeds=1:60 main=$GHEAD go=go9.9.9"
  THM=$TSHA thg record raft
  eq "clean repo with TH_MAIN_SHA: record rc" "$RC" 0
  eq "clean repo with TH_MAIN_SHA: header names it" "$(sed -n 1p "$GF/raft.txt")" "# target=raft seeds=1:60 main=$TSHA go=go9.9.9"

  # the fixture commits its hash file, as on main: targethash/*.txt is tracked
  git -C "$GR" add -A && git -C "$GR" -c user.name=t -c user.email=t@t commit -qm "hash file"

  # (j) record, then re-record in the same checkout with a new TH_MAIN_SHA:
  # the hash dir is the one exempt path, so both pass. The first record uses
  # a different sha than the committed file, so the re-record truly starts
  # from a tree dirty only by the hash file it is about to rewrite.
  TSHA2=89abcdef0123456789abcdef0123456789abcdef
  THM=$TSHA2 thg record raft
  eq "hash file tracked: record rc" "$RC" 0
  THM=$TSHA thg record raft
  eq "hash file tracked: re-record rc (dirty only by the hash file)" "$RC" 0
  has "hash file tracked: re-record recorded" "$OUT" '^recorded raft: 60 seeds -> targethash/raft\.txt$'
  eq "hash file tracked: re-record header names the new sha" "$(sed -n 1p "$GF/raft.txt")" \
    "# target=raft seeds=1:60 main=$TSHA go=go9.9.9"

  # (b) a modified tracked file, unstaged (targethash.sh, outside the exempt dir)
  git -C "$GR" reset -q --hard
  cp "$GF/raft.txt" "$T/graft.keep"
  echo "# dirty" >> "$GS"
  : > "$FAKE_LOG"
  thg record raft
  eq "dirty tree (unstaged): rc" "$RC" 2
  eq "dirty tree (unstaged): exactly one line" "$OUT" \
    'targethash: refusing to record from a dirty tree (uncommitted changes to tracked files); commit or stash them first'
  eq "dirty tree (unstaged): file unchanged" "$(cmp -s "$GF/raft.txt" "$T/graft.keep"; echo $?)" 0
  eq "dirty tree (unstaged): no temp file" "$(ls "$GF/raft.txt.tmp" 2> /dev/null | wc -l)" 0
  eq "dirty tree (unstaged): no sweep ran" "$(wc -c < "$FAKE_LOG")" 0

  # (c) the same change staged only
  git -C "$GR" add $GM/scripts/targethash.sh
  : > "$FAKE_LOG"
  thg record raft
  eq "dirty tree (staged only): rc" "$RC" 2
  eq "dirty tree (staged only): exactly one line" "$OUT" \
    'targethash: refusing to record from a dirty tree (uncommitted changes to tracked files); commit or stash them first'
  eq "dirty tree (staged only): file unchanged" "$(cmp -s "$GF/raft.txt" "$T/graft.keep"; echo $?)" 0
  eq "dirty tree (staged only): no sweep ran" "$(wc -c < "$FAKE_LOG")" 0

  # (d) only an untracked file: git diff ignores it, so record proceeds
  git -C "$GR" reset -q --hard
  : > "$GR/untracked"
  thg record raft
  eq "untracked file only: record rc" "$RC" 0
  has "untracked file only: recorded" "$OUT" '^recorded raft: 60 seeds -> targethash/raft\.txt$'

  # (e) dirty with TH_MAIN_SHA set to a valid sha: the header would lie all the same
  git -C "$GR" reset -q --hard
  echo "# dirty" >> "$GS"
  : > "$FAKE_LOG"
  THM=$TSHA thg record raft
  eq "dirty tree with TH_MAIN_SHA: rc" "$RC" 2
  eq "dirty tree with TH_MAIN_SHA: exactly one line" "$OUT" \
    'targethash: refusing to record from a dirty tree (uncommitted changes to tracked files); commit or stash them first'
  eq "dirty tree with TH_MAIN_SHA: no sweep ran" "$(wc -c < "$FAKE_LOG")" 0

  # (f) check in the same dirty tree is unchanged: it passes after a clean record
  thg check raft
  eq "dirty tree: check rc" "$RC" 0
  has "dirty tree: check PASS" "$OUT" '^PASS raft: equal to targethash/raft\.txt \(60 seeds\)$'

  # (h) a dirty tracked .go file outside scripts/ (the host code that moves
  # hashes): must refuse; only the hash dir is exempt
  git -C "$GR" reset -q --hard
  cp "$GF/raft.txt" "$T/gh.keep"
  echo "// dirty" >> "$GR/$GM/host/a.go"
  : > "$FAKE_LOG"
  thg record raft
  eq "dirty .go outside scripts/: rc" "$RC" 2
  eq "dirty .go outside scripts/: exactly one line" "$OUT" \
    'targethash: refusing to record from a dirty tree (uncommitted changes to tracked files); commit or stash them first'
  eq "dirty .go outside scripts/: file unchanged" "$(cmp -s "$GF/raft.txt" "$T/gh.keep"; echo $?)" 0
  eq "dirty .go outside scripts/: no sweep ran" "$(wc -c < "$FAKE_LOG")" 0

  # (i) a dirty tracked file next to the exempt dir (still scripts/,
  # not scripts/targethash/): must refuse
  git -C "$GR" reset -q --hard
  echo dirty >> "$GR/$GM/scripts/x.txt"
  : > "$FAKE_LOG"
  thg record raft
  eq "dirty file next to the hash dir: rc" "$RC" 2
  eq "dirty file next to the hash dir: exactly one line" "$OUT" \
    'targethash: refusing to record from a dirty tree (uncommitted changes to tracked files); commit or stash them first'
  eq "dirty file next to the hash dir: no sweep ran" "$(wc -c < "$FAKE_LOG")" 0

  # (k) a caller's GIT_DIR pointing elsewhere (as inside a git hook) must not
  # move the guard's diff off this checkout: it is ignored (cleared per call),
  # so the diff reads this dirty tree and refuses with the plain one line, no
  # rc suffix (git ran). A guard that inherited GIT_DIR would die with a
  # suffixed line here, and one that skipped the check when GIT_DIR is set
  # would record.
  git -C "$GR" reset -q --hard
  echo "# dirty" >> "$GS"
  : > "$FAKE_LOG"
  OUT=$(env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" TH_MAIN_SHA=$TSHA \
    GIT_DIR=/nonexistent TH_GOVER=go9.9.9 J=2 timeout 120 bash "$GS" record raft 2>&1); RC=$?
  eq "caller GIT_DIR elsewhere: record rc" "$RC" 2
  eq "caller GIT_DIR elsewhere: exactly one line, git ran (no rc suffix)" "$OUT" \
    'targethash: refusing to record from a dirty tree (uncommitted changes to tracked files); commit or stash them first'
  eq "caller GIT_DIR elsewhere: no sweep ran" "$(wc -c < "$FAKE_LOG")" 0

  # (l) the same with a broken git config (git dies before diffing)
  OUT=$(env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" TH_MAIN_SHA=$TSHA \
    GIT_CONFIG_PARAMETERS="'bad" TH_GOVER=go9.9.9 J=2 timeout 120 bash "$GS" record raft 2>&1); RC=$?
  eq "git broken (bad config): record rc" "$RC" 2
  eq "git broken (bad config): exactly one line" "$(printf '%s\n' "$OUT" | wc -l)" 1
  has "git broken (bad config): names the diff rc" "$OUT" \
    '^targethash: refusing to record from a dirty tree \(uncommitted changes to tracked files\); commit or stash them first \(git diff rc=[0-9]+\)$'
  eq "git broken (bad config): no sweep ran" "$(wc -c < "$FAKE_LOG")" 0

  # (g) a git error on diff fails closed naming the rc. The fake git prints a
  # fatal line to stderr before exiting 128 (git's own stderr must not leak
  # into the refusal: exactly one line), and must be the git command -v
  # finds, else the row refuses to run (a real git would make it pass
  # wrongly, and the real tool runs outside the test's control).
  git -C "$GR" reset -q --hard
  FGI=$T/fakegit; mkdir -p "$FGI"
  REALGIT=$(command -v git)
  cat > "$FGI/git" << EOF
#!/bin/bash
for a in "\$@"; do
  [ "\$a" = diff ] && { echo "fatal: fake git diff error (exit 128)" >&2; exit 128; }
done
exec "$REALGIT" "\$@"
EOF
  chmod +x "$FGI/git"
  if [ "$(PATH=$FGI:$PATH command -v git)" != "$FGI/git" ]; then
    fail "git diff rc 128: the fake git is not the git on PATH; refusing to run"
  else
    : > "$FAKE_LOG"
    OUT=$(env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" TH_MAIN_SHA=$TSHA \
      PATH="$FGI:$PATH" TH_GOVER=go9.9.9 J=2 timeout 120 bash "$GS" record raft 2>&1); RC=$?
    eq "git diff rc 128: record rc" "$RC" 2
    eq "git diff rc 128: exactly one line, naming the rc" "$OUT" \
      'targethash: refusing to record from a dirty tree (uncommitted changes to tracked files); commit or stash them first (git diff rc=128)'
    eq "git diff rc 128: no sweep ran" "$(wc -c < "$FAKE_LOG")" 0
  fi

  # (g2) the byte check's own git calls failing in a clean checkout (the diff
  # passes): ls-tree, the files' hash-object (--stdin-paths) or the
  # symlinks' hash-object (--stdin) exiting 128 refuses with the plain line,
  # never records. The fake fails only a call with the argument FAILON and
  # is checked to be the git on PATH, as in (g).
  FGB=$T/fakegit2; mkdir -p "$FGB"
  cat > "$FGB/git" << EOF
#!/bin/bash
for a in "\$@"; do
  [ "\$a" = "\$FAILON" ] && { echo "fatal: fake git \$a error (exit 128)" >&2; exit 128; }
done
exec "$REALGIT" "\$@"
EOF
  chmod +x "$FGB/git"
  if [ "$(PATH=$FGB:$PATH command -v git)" != "$FGB/git" ]; then
    fail "byte check git error: the fake git is not the git on PATH; refusing to run"
  else
    for sub in ls-tree --stdin-paths --stdin; do
      : > "$FAKE_LOG"
      OUT=$(env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" TH_MAIN_SHA=$TSHA \
        FAILON=$sub PATH="$FGB:$PATH" TH_GOVER=go9.9.9 J=2 timeout 120 bash "$GS" record raft 2>&1); RC=$?
      eq "clean tree, git $sub rc 128: record rc" "$RC" 2
      eq "clean tree, git $sub rc 128: exactly the plain line" "$OUT" \
        'targethash: refusing to record from a dirty tree (uncommitted changes to tracked files); commit or stash them first'
      eq "clean tree, git $sub rc 128: no sweep ran" "$(wc -c < "$FAKE_LOG")" 0
    done
  fi

  # ---- the caller's repo-location environment: the guard's diff and
  # main_sha's rev-parse run as gitat (the script clears GIT_DIR,
  # GIT_WORK_TREE, GIT_INDEX_FILE, GIT_COMMON_DIR, GIT_OBJECT_DIRECTORY and
  # GIT_ALTERNATE_OBJECT_DIRECTORIES per call), so a caller — a git hook, an
  # outer repo wrapping the run — cannot point them at another, clean tree or
  # repo and let a dirty checkout record. envred runs the rows against one
  # checkout: the plain fixture here, its worktree checkout below. OR is a
  # clean clone with one extra empty commit (a HEAD different from every
  # fixture HEAD, so a redirected rev-parse is caught by the header check);
  # EMR is an empty repo (its objects and common dir resolve nothing); BADIDX
  # is a corrupt index file.
  OR=$T/otherrepo; rm -rf "$OR"
  EMR=$T/emptyrepo; rm -rf "$EMR"
  BADIDX=$T/badidx; printf 'garbage' > "$BADIDX"
  if git clone -q "$GR" "$OR" 2>/dev/null &&
    git -C "$OR" -c user.name=t -c user.email=t@t commit -qm other --allow-empty &&
    git init -q "$EMR"; then
    # envred ROOT TAG: the repo-location rows on the checkout at ROOT. Every
    # refusal is pinned to the exact plain one line (git ran and the diff read
    # this dirty tree: no rc suffix), so a guard that inherits the exported
    # variable — and dies, or reads the clean copy — fails the row.
    envred() {
      local root=$1 tag=$2
      local gs=$root/$GM/scripts/targethash.sh
      local gtxt=$root/$GM/scripts/x.txt gfh=$root/$GM/scripts/targethash
      local ca=$T/ca-$tag
      local h
      h=$(git -C "$root" rev-parse HEAD)
      rm -rf "$ca"; mkdir -p "$ca"
      git -C "$root" archive HEAD | tar -x -C "$ca"
      [ -f "$ca/$GM/scripts/x.txt" ] || fail "$tag env fixture: the clean copy of HEAD is incomplete"
      # caller GIT_WORK_TREE at a clean archive of HEAD: the diff must read
      # this dirty checkout, with and without TH_MAIN_SHA (without it the
      # header would name the real HEAD while the build reads the dirty tree)
      git -C "$root" reset -q --hard
      echo dirty >> "$gtxt"
      : > "$FAKE_LOG"
      OUT=$(env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" TH_MAIN_SHA=$TSHA \
        GIT_WORK_TREE="$ca" TH_GOVER=go9.9.9 J=2 timeout 120 bash "$gs" record raft 2>&1); RC=$?
      eq "$tag caller GIT_WORK_TREE at a clean copy: record rc" "$RC" 2
      eq "$tag caller GIT_WORK_TREE at a clean copy: exactly one line" "$OUT" \
        'targethash: refusing to record from a dirty tree (uncommitted changes to tracked files); commit or stash them first'
      eq "$tag caller GIT_WORK_TREE at a clean copy: no sweep ran" "$(wc -c < "$FAKE_LOG")" 0
      : > "$FAKE_LOG"
      OUT=$(env -u TH_MAIN_SHA FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" \
        GIT_WORK_TREE="$ca" TH_GOVER=go9.9.9 J=2 timeout 120 bash "$gs" record raft 2>&1); RC=$?
      eq "$tag caller GIT_WORK_TREE at a clean copy, no TH_MAIN_SHA: record rc" "$RC" 2
      eq "$tag caller GIT_WORK_TREE at a clean copy, no TH_MAIN_SHA: exactly one line" "$OUT" \
        'targethash: refusing to record from a dirty tree (uncommitted changes to tracked files); commit or stash them first'
      eq "$tag caller GIT_WORK_TREE at a clean copy, no TH_MAIN_SHA: no sweep ran" "$(wc -c < "$FAKE_LOG")" 0
      # caller GIT_DIR+GIT_WORK_TREE at the other clean repo: same refusal
      OUT=$(env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" TH_MAIN_SHA=$TSHA \
        GIT_DIR="$OR/.git" GIT_WORK_TREE="$OR" TH_GOVER=go9.9.9 J=2 timeout 120 bash "$gs" record raft 2>&1); RC=$?
      eq "$tag caller GIT_DIR+GIT_WORK_TREE at another repo: record rc" "$RC" 2
      eq "$tag caller GIT_DIR+GIT_WORK_TREE at another repo: exactly one line" "$OUT" \
        'targethash: refusing to record from a dirty tree (uncommitted changes to tracked files); commit or stash them first'
      eq "$tag caller GIT_DIR+GIT_WORK_TREE at another repo: no sweep ran" "$(wc -c < "$FAKE_LOG")" 0
      # broken values for the remaining cleared variables: the cleared call
      # runs git here (plain refusal); an inherited value makes git die on
      # them (a suffixed line) or leak stderr — either fails the exact line
      for v in "GIT_INDEX_FILE=$BADIDX" "GIT_OBJECT_DIRECTORY=$EMR/.git/objects" \
        "GIT_COMMON_DIR=$EMR/.git" "GIT_ALTERNATE_OBJECT_DIRECTORIES=/no/such/dir"; do
        vn=${v%%=*}
        : > "$FAKE_LOG"
        OUT=$(env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" TH_MAIN_SHA=$TSHA \
          "$v" TH_GOVER=go9.9.9 J=2 timeout 120 bash "$gs" record raft 2>&1); RC=$?
        eq "$tag caller $vn broken: record rc" "$RC" 2
        eq "$tag caller $vn broken: exactly one line" "$OUT" \
          'targethash: refusing to record from a dirty tree (uncommitted changes to tracked files); commit or stash them first'
        eq "$tag caller $vn broken: no sweep ran" "$(wc -c < "$FAKE_LOG")" 0
      done
      # main_sha with no TH_MAIN_SHA under a caller GIT_DIR at the other
      # repo: the header names this checkout's own HEAD ($h), never the other
      # repo's (a different sha by construction: OR has one extra commit)
      git -C "$root" reset -q --hard
      : > "$FAKE_LOG"
      OUT=$(env -u TH_MAIN_SHA FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" \
        GIT_DIR="$OR/.git" TH_GOVER=go9.9.9 J=2 timeout 120 bash "$gs" record raft 2>&1); RC=$?
      eq "$tag main_sha under caller GIT_DIR at another repo: record rc" "$RC" 0
      has "$tag main_sha under caller GIT_DIR at another repo: recorded" "$OUT" \
        '^recorded raft: 60 seeds -> targethash/raft\.txt$'
      eq "$tag main_sha under caller GIT_DIR at another repo: header names this checkout's HEAD" \
        "$(sed -n 1p "$gfh/raft.txt")" "# target=raft seeds=1:60 main=$h go=go9.9.9"
    }
    # normrows ROOT TAG: changes git diff --quiet HEAD cannot see, since it
    # compares cleaned content, while the build reads the bytes. Each row first
    # shows the diff alone is blind to the change (rc 0 under the same env: so
    # the row tests the byte check, not the diff), then that record refuses
    # with rc 2, exactly the plain line, and runs no sweep: n1 a CRLF-only
    # edit with core.autocrlf=true from GIT_CONFIG_COUNT; n2 the same under a
    # tracked `* text=auto` .gitattributes and no config; n3 an edit hidden by
    # a clean filter (`git show HEAD:%f`) through core.attributesFile; n4 an
    # assume-unchanged file edited; n5 a symlink replaced by a regular file
    # holding its target, under core.symlinks=false; n6 an assume-unchanged
    # file replaced by a symlink to an identical copy (same bytes through the
    # link: only the symlink test catches it); n7 an assume-unchanged symlink
    # retargeted; n8 a gitlink (submodule) committed in HEAD, which the byte
    # check cannot vouch for; n9 an assume-unchanged file given the bytes of
    # another tracked file (so each oid must match its own path, not just
    # appear in HEAD; the fixture's b.go duplicates a.go for the converse);
    # n10 two assume-unchanged files exchanging bytes (a.go and x.txt; b.go
    # duplicates a.go, so a.go and b.go could not swap): the multiset of oids
    # is HEAD's, so only the per-path order catches it; n11 an assume-unchanged
    # edit of scripts/targethash.sh, which shares the exempt dir's
    # prefix but not its slash; n12 a HEAD path ending in CR, edited and
    # assume-unchanged, beside an untracked CR-less twin holding HEAD's bytes
    # (--stdin-paths strips the CR and would hash the twin).
    # Last, the restored tree (with its symlink) records.
    normrows() {
      local root=$1 tag=$2
      local gs=$root/$GM/scripts/targethash.sh ago=$root/$GM/host/a.go
      local attr=$T/hideattr-$tag
      local -a cfg
      # npre NAME ENV...: git diff alone, under ENV, sees no change (rc 0)
      npre() {
        local name=$1; shift
        env "$@" git -C "$root" diff --quiet HEAD -- . ":(exclude)$GM/scripts/targethash/" 2> /dev/null
        eq "$tag $name: git diff alone sees no change" "$?" 0
      }
      # nref NAME ENV...: record under ENV refuses: rc 2, the plain line, no sweep
      nref() {
        local name=$1; shift
        : > "$FAKE_LOG"
        OUT=$(env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" TH_MAIN_SHA=$TSHA \
          "$@" TH_GOVER=go9.9.9 J=2 timeout 120 bash "$gs" record raft 2>&1); RC=$?
        eq "$tag $name: record rc" "$RC" 2
        eq "$tag $name: exactly the plain line" "$OUT" \
          'targethash: refusing to record from a dirty tree (uncommitted changes to tracked files); commit or stash them first'
        eq "$tag $name: no sweep ran" "$(wc -c < "$FAKE_LOG")" 0
      }
      git -C "$root" reset -q --hard
      printf 'package host\r\n' > "$ago"
      cfg=(GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=core.autocrlf GIT_CONFIG_VALUE_0=true)
      npre "n1 CRLF edit, core.autocrlf=true" "${cfg[@]}"
      nref "n1 CRLF edit, core.autocrlf=true" "${cfg[@]}"

      git -C "$root" reset -q --hard
      printf '* text=auto\n' > "$root/.gitattributes"
      git -C "$root" add .gitattributes && git -C "$root" -c user.name=t -c user.email=t@t commit -qm attrs
      printf 'package host\r\n' > "$ago"
      npre "n2 CRLF edit, tracked text=auto"
      nref "n2 CRLF edit, tracked text=auto"
      git -C "$root" reset -q --hard HEAD~1
      rm -f "$ago"; git -C "$root" checkout -q -- $GM/host/a.go

      git -C "$root" reset -q --hard
      printf '* filter=hide\n' > "$attr"
      echo dirty >> "$root/$GM/scripts/x.txt"
      cfg=(GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=core.attributesFile "GIT_CONFIG_VALUE_0=$attr"
        GIT_CONFIG_KEY_1=filter.hide.clean "GIT_CONFIG_VALUE_1=git show HEAD:%f")
      npre "n3 clean filter hides an edit" "${cfg[@]}"
      nref "n3 clean filter hides an edit" "${cfg[@]}"

      git -C "$root" reset -q --hard
      git -C "$root" update-index --assume-unchanged $GM/host/a.go
      echo "// dirty" >> "$ago"
      npre "n4 assume-unchanged file edited"
      nref "n4 assume-unchanged file edited"
      git -C "$root" update-index --no-assume-unchanged $GM/host/a.go

      git -C "$root" reset -q --hard
      rm "$root/$GM/host/link"; printf 'a.go' > "$root/$GM/host/link"
      cfg=(GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=core.symlinks GIT_CONFIG_VALUE_0=false)
      npre "n5 symlink made a file, core.symlinks=false" "${cfg[@]}"
      nref "n5 symlink made a file, core.symlinks=false" "${cfg[@]}"

      git -C "$root" reset -q --hard
      git -C "$root" update-index --assume-unchanged $GM/host/a.go
      cp "$ago" "$root/acopy"; rm "$ago"; ln -s ../../acopy "$ago"
      npre "n6 assume-unchanged file made a symlink to an identical copy"
      nref "n6 assume-unchanged file made a symlink to an identical copy"
      git -C "$root" update-index --no-assume-unchanged $GM/host/a.go
      rm -f "$ago" "$root/acopy"; git -C "$root" checkout -q -- $GM/host/a.go

      git -C "$root" reset -q --hard
      git -C "$root" update-index --assume-unchanged $GM/host/link
      rm "$root/$GM/host/link"; ln -s ../scripts/x.txt "$root/$GM/host/link"
      npre "n7 assume-unchanged symlink retargeted"
      nref "n7 assume-unchanged symlink retargeted"
      git -C "$root" update-index --no-assume-unchanged $GM/host/link
      rm -f "$root/$GM/host/link"; git -C "$root" checkout -q -- $GM/host/link

      git -C "$root" reset -q --hard
      git -C "$root" update-index --add --cacheinfo "160000,$(git -C "$root" rev-parse HEAD),$GM/sub" &&
        git -C "$root" -c user.name=t -c user.email=t@t commit -qm gitlink
      mkdir -p "$root/$GM/sub"
      npre "n8 a gitlink (submodule) in HEAD"
      nref "n8 a gitlink (submodule) in HEAD"
      git -C "$root" reset -q --hard HEAD~1
      rmdir "$root/$GM/sub" 2> /dev/null

      git -C "$root" reset -q --hard
      git -C "$root" update-index --assume-unchanged $GM/scripts/x.txt
      cp "$ago" "$root/$GM/scripts/x.txt"
      npre "n9 assume-unchanged file given another tracked file's bytes"
      nref "n9 assume-unchanged file given another tracked file's bytes"
      git -C "$root" update-index --no-assume-unchanged $GM/scripts/x.txt

      git -C "$root" reset -q --hard
      git -C "$root" update-index --assume-unchanged $GM/host/a.go $GM/scripts/x.txt
      cp "$ago" "$T/swap-$tag"; cp "$root/$GM/scripts/x.txt" "$ago"; mv "$T/swap-$tag" "$root/$GM/scripts/x.txt"
      eq "$tag n10 precondition: the two files differ in HEAD" \
        "$([ "$(git -C "$root" rev-parse HEAD:$GM/host/a.go)" != "$(git -C "$root" rev-parse HEAD:$GM/scripts/x.txt)" ] && echo differ)" differ
      npre "n10 two assume-unchanged files swap bytes"
      nref "n10 two assume-unchanged files swap bytes"
      git -C "$root" update-index --no-assume-unchanged $GM/host/a.go $GM/scripts/x.txt

      git -C "$root" reset -q --hard
      git -C "$root" update-index --assume-unchanged $GM/scripts/targethash.sh
      echo "# dirty" >> "$gs"
      npre "n11 assume-unchanged edit of scripts/targethash.sh"
      nref "n11 assume-unchanged edit of scripts/targethash.sh"
      git -C "$root" update-index --no-assume-unchanged $GM/scripts/targethash.sh

      git -C "$root" reset -q --hard
      local crp=$GM/host/crfile$'\r'
      printf 'cr\n' > "$root/$crp"
      git -C "$root" add -- "$crp" && git -C "$root" -c user.name=t -c user.email=t@t commit -qm crpath
      git -C "$root" update-index --assume-unchanged -- "$crp"
      printf 'dirty\n' > "$root/$crp"; printf 'cr\n' > "$root/$GM/host/crfile"
      eq "$tag n12 precondition: HEAD holds the CR path" "$(git -C "$root" ls-tree -z --name-only HEAD -- "$crp" | tr -d '\0' | od -An -c | tr -s ' ')" \
        "$(printf '%s' "$crp" | od -An -c | tr -s ' ')"
      npre "n12 a HEAD path ending in CR, edited, beside its CR-less twin"
      nref "n12 a HEAD path ending in CR, edited, beside its CR-less twin"
      git -C "$root" update-index --no-assume-unchanged -- "$crp"
      git -C "$root" reset -q --hard HEAD~1
      rm -f "$root/$crp" "$root/$GM/host/crfile"

      git -C "$root" reset -q --hard
      eq "$tag restored tree: the symlink is back" "$(readlink "$root/$GM/host/link")" a.go
      : > "$FAKE_LOG"
      OUT=$(env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" TH_MAIN_SHA=$TSHA \
        TH_GOVER=go9.9.9 J=2 timeout 120 bash "$gs" record raft 2>&1); RC=$?
      eq "$tag restored tree: record rc" "$RC" 0
      has "$tag restored tree: recorded" "$OUT" '^recorded raft: 60 seeds -> targethash/raft\.txt$'
    }
    # stagedrows ROOT TAG: a file HEAD lacks, staged — a new .go outside
    # scripts/ (s1), a new script next to the exempt dir (s2), an
    # intent-to-add (s3): the byte check walks HEAD's paths only, so the diff
    # (HEAD against the worktree over the index's paths) is the one check
    # that sees it. Each refuses with rc 2, exactly the plain line and no
    # sweep.
    stagedrows() {
      local root=$1 tag=$2 row name f how
      local gs=$root/$GM/scripts/targethash.sh
      for row in "s1 staged add of a new .go outside scripts/|$GM/host/c.go|add" \
        "s2 staged add of a new file next to the hash dir|$GM/scripts/y.sh|add" \
        "s3 intent-to-add of a new .go outside scripts/|$GM/host/c.go|add -N"; do
        IFS='|' read -r name f how <<< "$row"
        git -C "$root" reset -q --hard
        printf 'package host\n' > "$root/$f"
        # shellcheck disable=SC2086 # $how is "add" or "add -N"
        git -C "$root" $how -- "$f"
        eq "$tag $name: precondition: HEAD lacks it, the index has it" \
          "$(git -C "$root" ls-tree --name-only HEAD -- "$f" | wc -l) $(git -C "$root" ls-files -- "$f" | wc -l)" "0 1"
        : > "$FAKE_LOG"
        OUT=$(env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" TH_MAIN_SHA=$TSHA \
          TH_GOVER=go9.9.9 J=2 timeout 120 bash "$gs" record raft 2>&1); RC=$?
        eq "$tag $name: record rc" "$RC" 2
        eq "$tag $name: exactly the plain line" "$OUT" \
          'targethash: refusing to record from a dirty tree (uncommitted changes to tracked files); commit or stash them first'
        eq "$tag $name: no sweep ran" "$(wc -c < "$FAKE_LOG")" 0
        git -C "$root" rm -q --cached -f -- "$f"
        rm -f "$root/$f"
      done
    }
    envred "$GR" plain-repo
    stagedrows "$GR" plain-repo
    normrows "$GR" plain-repo

    # ---- a git worktree checkout of the fixture: .git there is a file, not
    # a directory, so the checkout test must stay -e — under [ -d ] every
    # worktree checkout skips the guard and a dirty one records. Rows (b) and
    # (k) and the env rows (envred) rerun in it.
    WTR=$T/gwt; rm -rf "$WTR"
    if git -C "$GR" worktree add --detach "$WTR" >/dev/null 2>&1 && [ -f "$WTR/.git" ]; then
      GSW=$WTR/$GM/scripts/targethash.sh
      GFW=$WTR/$GM/scripts/targethash
      cp "$GFW/raft.txt" "$T/gwt.keep"
      echo "# dirty" >> "$GSW"
      : > "$FAKE_LOG"
      THM="" GSX=$GSW thg record raft
      eq "worktree (.git a file) dirty (unstaged): rc" "$RC" 2
      eq "worktree (.git a file) dirty (unstaged): exactly one line" "$OUT" \
        'targethash: refusing to record from a dirty tree (uncommitted changes to tracked files); commit or stash them first'
      eq "worktree (.git a file) dirty (unstaged): file unchanged" "$(cmp -s "$GFW/raft.txt" "$T/gwt.keep"; echo $?)" 0
      eq "worktree (.git a file) dirty (unstaged): no sweep ran" "$(wc -c < "$FAKE_LOG")" 0
      # (k) in the worktree: a caller GIT_DIR elsewhere is ignored here too —
      # the diff reads this dirty worktree and refuses with the plain line
      : > "$FAKE_LOG"
      OUT=$(env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" TH_MAIN_SHA=$TSHA \
        GIT_DIR=/nonexistent TH_GOVER=go9.9.9 J=2 timeout 120 bash "$GSW" record raft 2>&1); RC=$?
      eq "worktree caller GIT_DIR elsewhere: record rc" "$RC" 2
      eq "worktree caller GIT_DIR elsewhere: exactly one line, git ran (no rc suffix)" "$OUT" \
        'targethash: refusing to record from a dirty tree (uncommitted changes to tracked files); commit or stash them first'
      eq "worktree caller GIT_DIR elsewhere: no sweep ran" "$(wc -c < "$FAKE_LOG")" 0
      envred "$WTR" worktree
      stagedrows "$WTR" worktree
      normrows "$WTR" worktree
    else
      fail "git worktree fixture: cannot add a worktree checkout (.git a file); the worktree rows did not run"
    fi
  else
    fail "git env fixtures: cannot build the other/empty repos; the env rows did not run"
  fi
else
  fail "git fixture: cannot build the temp repo; the dirty-tree rows did not run"
fi

# ---- 15b. the record guard with the module at the repo root (the export's
# layout: .git sits in the module's own directory, no parent directory). The
# script reads the layout, so the same guard holds: a clean tree records and
# the header names that repo's HEAD; a re-record dirty only by the hash dir
# passes (the exempt path is scripts/targethash/, no prefix); a dirty tracked
# file (the script itself, or a file next to the hash dir) refuses with rc 2.
# A copy that spells the subdirectory, or looks for .git two levels up, fails
# these rows.
ER=$T/exprepo; rm -rf "$ER"
mkdir -p "$ER/scripts" "$ER/host"
cp "$SCRIPT" "$ER/scripts/targethash.sh"
cp "$T/scripts/sweep_lib.sh" "$ER/scripts/sweep_lib.sh"
printf 'package host\n' > "$ER/host/a.go"
: > "$ER/scripts/x.txt"
ES=$ER/scripts/targethash.sh EF=$ER/scripts/targethash
if git -C "$ER" init -q && git -C "$ER" add -A && git -C "$ER" -c user.name=t -c user.email=t@t commit -qm "export fixture"; then
  EHEAD=$(git -C "$ER" rev-parse HEAD)
  GSX=$ES thg record raft
  eq "export layout: clean record rc" "$RC" 0
  eq "export layout: header names the repo's HEAD" "$(sed -n 1p "$EF/raft.txt" 2> /dev/null)" \
    "# target=raft seeds=1:60 main=$EHEAD go=go9.9.9"
  git -C "$ER" add -A && git -C "$ER" -c user.name=t -c user.email=t@t commit -qm "hash file"
  # a first record leaves the tree dirty only by the hash file; the re-record must still pass
  GSX=$ES THM=$TSHA2 thg record raft
  eq "export layout: record over the committed hash file rc" "$RC" 0
  GSX=$ES THM=$TSHA thg record raft
  eq "export layout: re-record dirty only by the hash dir rc" "$RC" 0
  eq "export layout: re-record header names the new sha" "$(sed -n 1p "$EF/raft.txt" 2> /dev/null)" \
    "# target=raft seeds=1:60 main=$TSHA go=go9.9.9"
  git -C "$ER" reset -q --hard
  echo "# dirty" >> "$ES"
  : > "$FAKE_LOG"
  GSX=$ES thg record raft
  eq "export layout: dirty script refuses rc" "$RC" 2
  eq "export layout: dirty script: no sweep ran" "$(wc -c < "$FAKE_LOG")" 0
  git -C "$ER" reset -q --hard
  echo dirty >> "$ER/scripts/x.txt"
  GSX=$ES thg record raft
  eq "export layout: dirty file next to the hash dir refuses rc" "$RC" 2
  git -C "$ER" reset -q --hard
else
  fail "export-layout git fixture: cannot build the temp repo; the export-layout rows did not run"
fi

# ---- 17. TH_PAR: check and record run up to TH_PAR targets at once, each in
# its own subshell, its output captured per target and printed in argument
# order — so TH_PAR=3 prints the bytes TH_PAR=1 prints, on stdout, stderr and
# rc. Three base targets (raft, nats, etcdraft) and two failure kinds: a
# corrupted hash file (rc 1) and a build failure (rc 2, through a fake go on
# PATH that refuses only -o under .../raft/bin/ and "builds" the rest — the
# wasm a non-empty file, mangosim and natsim shims that exec the fakes;
# adapters/etcdraft gets a stub go.mod so its build runs in the temp copy).
# FAKE_SLOWOUT/FAKE_SLOWSECS make one target finish last or first, so a
# printer in finish order rather than argument order is caught by the bytes,
# and so the rc-2 drain (the already-running ones are waited before the exit,
# never orphaned) is observable through the fake's done line.
mkdir -p "$T/adapters/etcdraft" && printf 'module x\n\ngo 1.21\n' > "$T/adapters/etcdraft/go.mod"
FGO2=$T/fakego2; mkdir -p "$FGO2" "$T/home"
cat > "$FGO2/go" << 'EOF'
#!/bin/bash
out=
prev=
for a in "$@"; do
  [ "$prev" = -o ] && out=$a
  prev=$a
done
echo "fakego2 $*" >> "$FAKE_LOG"
[ -n "$out" ] || exit 0
# FAKE_GO_FAIL: the -out glob whose build fails (default raft's, the rc-2
# rows' failing target); TH_LAUNCH_FIRST's rc-2 row fails nutsdb's instead.
case $out in
  ${FAKE_GO_FAIL:-*/raft/bin/*}) echo "fake go build failed" >&2; exit 1 ;;
  */mangosim) printf '#!/bin/bash\nexec "$FAKE_MANGOSIM" "$@"\n' > "$out"; chmod +x "$out" ;;
  */natsim) printf '#!/bin/bash\nexec "$FAKE_NATSIM" "$@"\n' > "$out"; chmod +x "$out" ;;
  *) echo x > "$out" ;;
esac
exit 0
EOF
chmod +x "$FGO2/go"
FGOPATH=$FGO2:$PATH
[ "$(PATH=$FGOPATH command -v go)" = "$FGO2/go" ] ||
  fail "TH_PAR: the fake go is not the go on PATH; refusing to run"
thp() { THP=$1; shift; th "$@"; }
thsep() { # thsep PAR ARGS...: like th, but stdout and stderr captured apart
  local p=$1; shift
  OUT=$(env FAKE_MODE="${FAKE_MODE:-good}" FAKE_ROW="${FAKE_ROW:-}" TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" \
    FAKE_SLOWOUT="${FAKE_SLOWOUT:-}" FAKE_SLOWSECS="${FAKE_SLOWSECS:-0}" \
    FAKE_CONC="${FAKE_CONC:-}" FAKE_KILLPPID="${FAKE_KILLPPID:-}" TH_LAUNCH_FIRST="${TH_LAUNCH_FIRST:-}" FAKE_HOLDDIR="${FAKE_HOLDDIR:-}" \
    FAKE_KILLSIG="${FAKE_KILLSIG:-}" FAKE_KILLGP="${FAKE_KILLGP:-}" FAKE_KILLRC="${FAKE_KILLRC:-}" FAKE_BIGCAP_OUT="${FAKE_BIGCAP_OUT:-}" \
    FAKE_BIGCAP_SLOT="${FAKE_BIGCAP_SLOT:-}" FAKE_BIGCAP_BYTES="${FAKE_BIGCAP_BYTES:-}" TH_FAKE_BASH_VERSION="${TH_FAKE_BASH_VERSION:-}" \
    TH_MAIN_SHA=$TSHA TH_GOVER=go9.9.9 TH_PAR="$p" J=2 timeout "${THTO:-120}" bash "$SCRIPT" "$@" 2>"$T/thsep.err")
  RC=$?; ERR=$(cat "$T/thsep.err")
}
thgo() { # thgo PAR ARGS...: th without TARGETHASH_BIN (the builds run), the
  # fake go first on PATH; HOME a temp dir, so ~/mangosim-env.sh cannot put a
  # real go in front of it
  local p=$1; shift
  OUT=$(env FAKE_MODE="${FAKE_MODE:-good}" FAKE_ROW="${FAKE_ROW:-}" TARGETHASH_ROOT="$T/sweeproot" \
    HOME="$T/home" PATH="$FGOPATH:$PATH" FAKE_MANGOSIM="$T/bin/mangosim" FAKE_NATSIM="$T/bin/natsim" \
    FAKE_SLOWOUT="${FAKE_SLOWOUT:-}" FAKE_SLOWSECS="${FAKE_SLOWSECS:-0}" \
    FAKE_CONC="${FAKE_CONC:-}" FAKE_KILLPPID="${FAKE_KILLPPID:-}" TH_LAUNCH_FIRST="${TH_LAUNCH_FIRST:-}" FAKE_HOLDDIR="${FAKE_HOLDDIR:-}" \
    FAKE_KILLSIG="${FAKE_KILLSIG:-}" FAKE_KILLGP="${FAKE_KILLGP:-}" FAKE_KILLRC="${FAKE_KILLRC:-}" FAKE_BIGCAP_OUT="${FAKE_BIGCAP_OUT:-}" \
    FAKE_BIGCAP_SLOT="${FAKE_BIGCAP_SLOT:-}" FAKE_BIGCAP_BYTES="${FAKE_BIGCAP_BYTES:-}" TH_FAKE_BASH_VERSION="${TH_FAKE_BASH_VERSION:-}" \
    FAKE_GO_FAIL="${FAKE_GO_FAIL:-}" \
    TH_MAIN_SHA=$TSHA TH_GOVER=go9.9.9 TH_PAR="$p" J=2 timeout "${THTO:-120}" bash "$SCRIPT" "$@" 2>&1)
  RC=$?
}
# the third target this section uses (the sections above recorded raft and nats)
FAKE_MODE=good
th record etcdraft; eq "TH_PAR setup: record etcdraft rc" "$RC" 0
cp "$T/scripts/targethash/etcdraft.txt" "$T/etcdraft.good"
# all equal: the same bytes (merged, then stdout and stderr apart), rc 0
thp 1 check raft nats etcdraft; O1=$OUT; R1=$RC
thp 3 check raft nats etcdraft
eq "TH_PAR 3 all equal: rc (and TH_PAR 1's)" "$R1$RC" "00"
eq "TH_PAR 3 all equal: the bytes of TH_PAR 1" "$OUT" "$O1"
thsep 1 check raft nats etcdraft; O1=$OUT; E1=$ERR; R1=$RC
thsep 3 check raft nats etcdraft
eq "TH_PAR 3 all equal (streams apart): rc (and TH_PAR 1's)" "$R1$RC" "00"
eq "TH_PAR 3 all equal (streams apart): stdout" "$OUT" "$O1"
eq "TH_PAR 3 all equal (streams apart): stderr" "$ERR" "$E1"
# boundary rows: TH_PAR one less than, equal to and one more than the count
for p in 2 3 4; do
  thp "$p" check raft nats etcdraft
  eq "TH_PAR $p of 3 targets: rc" "$RC" 0
  eq "TH_PAR $p of 3 targets: the bytes of TH_PAR 1" "$OUT" "$O1"
done
# one target differs (rc 1): the same bytes and rc, the others still checked
sed -i "2s/^1 $(shaof 1) /1 $(shaof 1 | tr 0-9a-f 1-9a-f0) /" "$T/scripts/targethash/raft.txt"
thp 1 check raft nats etcdraft; O1=$OUT; R1=$RC
thp 3 check raft nats etcdraft
eq "TH_PAR 3 one target differs: rc (and TH_PAR 1's)" "$R1$RC" "11"
eq "TH_PAR 3 one target differs: the bytes of TH_PAR 1" "$OUT" "$O1"
has "TH_PAR 3 one target differs: raft FAIL" "$OUT" '^FAIL raft: this tree differs'
has "TH_PAR 3 one target differs: nats still checked" "$OUT" '^PASS nats:'
cp "$T/raft.good" "$T/scripts/targethash/raft.txt"
# finish order, not argument order: nats finishes 2 s last, etcdraft fails at
# once and is last in argument order — a printer in finish order prints
# etcdraft's FAIL before nats's PASS, TH_PAR 1 does not
sed -i "2s/^1 $(shaof 1) /1 $(shaof 1 | tr 0-9a-f 1-9a-f0) /" "$T/scripts/targethash/etcdraft.txt"
FAKE_SLOWOUT=$T/sweeproot/nats/out; FAKE_SLOWSECS=2
thp 1 check nats raft etcdraft; O1=$OUT; R1=$RC
thp 3 check nats raft etcdraft
eq "TH_PAR 3 a slow first target: rc (and TH_PAR 1's)" "$R1$RC" "11"
eq "TH_PAR 3 a slow first target: the bytes of TH_PAR 1" "$OUT" "$O1"
FAKE_SLOWOUT=; FAKE_SLOWSECS=0
cp "$T/etcdraft.good" "$T/scripts/targethash/etcdraft.txt"
# rc 2 first: raft's build fails at once, etcdraft passes but ends 3 s later.
# TH_PAR 3 prints TH_PAR 1's bytes (the serial loop exits 2 at raft, so
# etcdraft prints nothing), exits 2, and waits for the running one before the
# exit: the fake's done line is in the log when the script returns (no orphan
# sweep; the children share the script's process group, no setsid per target).
FAKE_SLOWOUT=$T/sweeproot/etcdraft/out; FAKE_SLOWSECS=3
thgo 1 check raft etcdraft; O1=$OUT; R1=$RC
: > "$FAKE_LOG"
thgo 3 check raft etcdraft
eq "TH_PAR 3 rc 2 first: rc (and TH_PAR 1's)" "$R1$RC" "22"
eq "TH_PAR 3 rc 2 first: the bytes of TH_PAR 1" "$OUT" "$O1"
has "TH_PAR 3 rc 2 first: raft's build failure" "$OUT" '^FAIL raft: build failed'
eq "TH_PAR 3 rc 2 first: no orphan sweep (the drained one is done)" \
  "$(grep -Ec '^mangosim done .* -out '"$T"'/sweeproot/etcdraft/out' "$FAKE_LOG")" 1
# rc 2 last: the passing slow target first, then the rc 2 one
thgo 1 check etcdraft raft; O1=$OUT; R1=$RC
: > "$FAKE_LOG"
thgo 3 check etcdraft raft
eq "TH_PAR 3 rc 2 last: rc (and TH_PAR 1's)" "$R1$RC" "22"
eq "TH_PAR 3 rc 2 last: the bytes of TH_PAR 1" "$OUT" "$O1"
has "TH_PAR 3 rc 2 last: etcdraft still checked" "$OUT" '^PASS etcdraft:'
has "TH_PAR 3 rc 2 last: raft's build failure" "$OUT" '^FAIL raft: build failed'
# a mix of 1 and 2: rc 2 wins
FAKE_MODE=flip
thgo 1 check etcdraft raft; O1=$OUT; R1=$RC
thgo 3 check etcdraft raft
eq "TH_PAR 3 a mix of 1 and 2: rc (and TH_PAR 1's)" "$R1$RC" "22"
eq "TH_PAR 3 a mix of 1 and 2: the bytes of TH_PAR 1" "$OUT" "$O1"
has "TH_PAR 3 a mix of 1 and 2: etcdraft's diff" "$OUT" '^FAIL etcdraft: this tree differs'
FAKE_MODE=good; FAKE_SLOWOUT=; FAKE_SLOWSECS=0
# record too: the same rc, the same bytes once the per-target wall-time lines
# are taken out (they differ from run to run; a record of a target prints its
# time line to stderr, and the parallel runner prints each target's captured
# stdout and stderr — one capture file, as ugate reads them, `> log 2>&1`) —
# and the same files
thp 1 record raft nats etcdraft
O1=$(printf '%s\n' "$OUT" | grep -Ev '^[a-z]+: [0-9.]+ s$'); R1=$RC
for t in raft nats etcdraft; do cp "$T/scripts/targethash/$t.txt" "$T/$t.g1"; done
thp 3 record raft nats etcdraft
eq "TH_PAR 3 record: rc (and TH_PAR 1's)" "$R1$RC" "00"
eq "TH_PAR 3 record: the bytes of TH_PAR 1 without the wall times" \
  "$(printf '%s\n' "$OUT" | grep -Ev '^[a-z]+: [0-9.]+ s$')" "$O1"
eq "TH_PAR 3 record: three recorded lines" \
  "$(printf '%s\n' "$OUT" | grep -c '^recorded ')" 3
for t in raft nats etcdraft; do
  eq "TH_PAR 3 record: $t.txt" "$(cmp -s "$T/scripts/targethash/$t.txt" "$T/$t.g1" && echo same)" same
done
# the knob is validated like J: 0 is under the floor, x and the empty value
# are not numbers — rc 2, exactly one line, no target ran
THP=0 th check raft
eq "TH_PAR 0: rc" "$RC" 2
eq "TH_PAR 0: exactly one line" "$OUT" 'targethash: TH_PAR must be at least 1'
THP=x th check raft
eq "TH_PAR x: rc" "$RC" 2
eq "TH_PAR x: exactly one line" "$OUT" 'targethash: TH_PAR must be a number'
THP='' th check raft
eq "TH_PAR empty: rc" "$RC" 2
eq "TH_PAR empty: exactly one line" "$OUT" 'targethash: TH_PAR must be a number'

# ---- 17b. the parallel path's bash version guard: the runner needs bash >=
# 5.1 (the wait -n semantics it leans on; the VM's 5.2.15). TH_FAKE_BASH_VERSION
# (tests only) is the version the check sees. The predicate is major > 5, or
# major = 5 and minor >= 1: rows on both sides of both boundaries (4.99 and 5.0
# refused; 5.1, 5.2 and 6.0 taken), a bare major (5 is 5.0, refused), a third
# component ignored (5.1.9 is 5.1), and a value that parses to nothing — a
# non-number, a word in it, a dangling dot, a leading space — is the oldest
# bash, refused, never accepted. An unset or empty value is the real bash.
THP=2
: > "$FAKE_LOG"
for v in 4.99 5.0 abc 5. 5.x ' 5.1'; do
  TH_FAKE_BASH_VERSION=$v th check raft
  eq "bash guard '$v': rc" "$RC" 2
  has "bash guard '$v': the line" "$OUT" '^targethash: TH_PAR>1 needs bash >= 5\.1 \(have '
  eq "bash guard '$v': no target ran" "$(wc -c < "$FAKE_LOG")" 0
done
TH_FAKE_BASH_VERSION=5.0 th check raft
eq "bash guard 5.0: exactly one line" "$OUT" 'targethash: TH_PAR>1 needs bash >= 5.1 (have 5.0)'
for v in 5.1 5.2 6.0 5.1.9 ''; do
  TH_FAKE_BASH_VERSION=$v th check raft
  eq "bash guard '$v' (taken): rc" "$RC" 0
done
TH_FAKE_BASH_VERSION=5 th check raft
eq "bash guard bare 5 (5.0): rc" "$RC" 2
TH_FAKE_BASH_VERSION=

# ---- 18. the runner around TH_PAR: the launch order (TH_LAUNCH_FIRST), the
# peak concurrency at the cap, the slot freed by any finish, a target killed
# by a signal (at and beyond the 129 boundary, and outside the wait), a target
# whose outer subshell dies with no status, and an rc 2 under a launch-first
# order. Section 17b leaves THP at 2, so the default comes back first.
THP=1
FAKE_MODE=good; FAKE_SLOWOUT=; FAKE_SLOWSECS=0; FAKE_CONC=; FAKE_KILLPPID=; TH_LAUNCH_FIRST=
# two more mangosim-kind targets, recorded like the sections above
th record nutsdb; eq "runner setup: record nutsdb rc" "$RC" 0
th record bbolt; eq "runner setup: record bbolt rc" "$RC" 0
# thstart: the first log line naming TARGET's sweep, its line number
thstart() { grep -n -e "-out $T/sweeproot/$1/out" "$FAKE_LOG" | head -1 | cut -d: -f1; }
# a target killed by a signal: the fake natsim kills its parent — the target's
# inner subshell — so the outer subshell records 137 in the .rc file. The rc is
# 1 — the mutant rc -ne 1 (rc 1 only for a one rc of exactly 1) drops the kill
# and exits 0 — and the runner names the target: one prints its FAIL lines only
# when it returns, so the captured output of a killed target cannot.
FAKE_KILLPPID=1
thp 3 check raft nats etcdraft
eq "a signal-killed target: rc (and raft, etcdraft checked)" "$RC" 1
has "a signal-killed target: the runner names nats" "$OUT" '^FAIL nats: killed by signal 9 \(rc 137\)'
has "a signal-killed target: raft still checked" "$OUT" '^PASS raft:'
has "a signal-killed target: etcdraft still checked" "$OUT" '^PASS etcdraft:'
FAKE_KILLPPID=
# the signal boundary (the predicate is recorded status >= 129): 129 (SIGHUP)
# and 143 (SIGTERM) are named killed by signal N; 128 itself is out of reach
# (one returns only 0, 1 and 2), so below the boundary a plain non-zero — a
# diff, rc 1 — speaks through its own capture, never as a signal death. 130
# (SIGINT) has no row: bash ignores SIGINT in the children of an asynchronous
# command when job control is off, and the runner's subshells are exactly
# that — the inner subshell survives kill -2 from its own child (measured on
# the VM's bash 5.2.15, scripts/sigprobe probe6: q.rc=0 for SIGINT, 143 for
# SIGTERM and 137 for SIGKILL), so a target can never be recorded as 130
# here. The boundary's rows are 129 (the equality, named), 143 (above, named)
# and the plain non-zero (below, not named): the -ge 130 mutant dies on the
# 129 row, the -ge 129 mutant on the diff row.
for ks in 1:129 15:143; do
  k=${ks%:*}; rcv=${ks#*:}
  FAKE_KILLPPID=1 FAKE_KILLSIG=$k thp 3 check raft nats etcdraft
  eq "signal $k (rc $rcv): rc" "$RC" 1
  has "signal $k (rc $rcv): named killed" "$OUT" "^FAIL nats: killed by signal $k \(rc $rcv\)"
  has "signal $k (rc $rcv): raft still checked" "$OUT" '^PASS raft:'
done
FAKE_KILLPPID=; FAKE_KILLSIG=
FAKE_MODE=flip
thp 3 check raft nats etcdraft
eq "a plain non-zero below 129: rc" "$RC" 1
lacks "a plain non-zero below 129: never named killed" "$OUT" 'killed by signal'
has "a plain non-zero below 129: raft's diff" "$OUT" '^FAIL raft: this tree differs'
FAKE_MODE=good
# the kill lands while the runner is not in its wait (the dropped-job shape
# the wait-based verdict of before lost), pinned to the runner's copy-out of
# raft's capture (review 1083 r2; the rc poll alone could only show the kill
# landed after raft finished). The runner's stdout is a pipe a slow reader
# drains 2 s after the driver's .rcseen marker (touched when the rc poll
# fires), so its copy-out cat of raft's capture — the first thing the runner
# prints — BLOCKS on the full pipe for the reader's whole sleep: the copy-out
# window is seconds long, not the tens of ms a file stdout gives, which no
# poll of a fixture can hit reliably (measured on this class of box: a 100 MB
# copy-out through tmpfs fits inside one 3 ms poll round). nats's
# driver kills its inner subshell only once its copy-out poll has SEEN the
# runner's cat of raft's capture running (the driver block above); the
# verdict comes from the .rc file, so the drop cannot lose it: FAIL nats with
# rc 137, rc 1, raft's PASS line intact, and no internal line. The fakes find
# the PAROUT through their own slot file (the subshell's stdout), never
# TMPDIR: the runner sources ~/mangosim-env.sh, whose TMPDIR export on the VM
# overrides the TMPDIR redirect below, and a TMPDIR name pattern then races
# every other PAROUT in the shared dir (this was the flake of 2026-11-21: 8
# of 20 four-copy rounds rc 124, the poll on a stale corpse with no 0.rc and
# the filler appended into that corpse). TMPDIR stays redirected anyway — a
# private PAROUT dir on a box where nothing rewrites TMPDIR — and the row is
# bounded at 60 s.
# slowread OUTBASE: the bounded slow reader of the copy-out rows (review
# 1124 r1 B2: the reader of before waited for the markers with no bound, and
# a driver that never gets there — its rc 3 refusal, a slot-discovery
# regression, an rc poll that never ends — hung the whole suite, because the
# row's `timeout 60` covers only the left side of the pipe and never reaches
# the reader). Each marker gets a deadline of its own; a miss fails the row
# by name (the reader is a pipeline subshell: it leaves OUTBASE.miss —
# rcseen or killed — for the row's own assertion below to fail on, because a
# fail() here would set FAIL only in the subshell) and the reader leaves, so
# the runner then hits its own timeout and the verdict assertions fail named
# as well — never a hang, never a CI step timeout that names no row.
# 400x50 ms = 20 s for the rc marker (the driver
# touches it the moment its rc poll fires, ~2 s before the kill at the
# latest), 300x50 ms = 15 s for the kill marker (it follows the rc marker by
# the copy-out poll's 0.7 s bound).
slowread() { # slowread OUTBASE: reads the runner's stdout into OUTBASE.out
  local i=0 b=$1 line pt t0 t1
  until [ -e "$FAKE_LOG.rcseen" ] || [ "$i" -ge 400 ]; do sleep 0.05; i=$((i + 1)); done
  if [ ! -e "$FAKE_LOG.rcseen" ]; then
    printf '%s' rcseen > "$b.miss"; : > "$b.gate"
    return
  fi
  i=0
  until [ -e "$FAKE_LOG.killed" ] || [ "$i" -ge 300 ]; do sleep 0.05; i=$((i + 1)); done
  if [ ! -e "$FAKE_LOG.killed" ]; then
    printf '%s' killed > "$b.miss"; : > "$b.gate"
    return
  fi
  # the copy-out oracle, independent of the driver's win(): the kill marker
  # is the kill time, and the runner's stdout already held raft's bytes then
  # — the blocked copy-out cat wrote the first line long before — so that
  # line is there to read now (read -t 0.2, no drain: one line only, the cat
  # stays blocked). A kill that landed before the copy-out (the planted
  # th-sleep shape) reads an empty pipe and leaves OUTBASE.nobytes for the
  # row to fail on. The probe answers for the moment it runs, and under load
  # it runs late (thsleep-1206, the race note at the th-sleep block), so in
  # that shape the plant holds the runner in its wait -n — no copy-out, no
  # byte into this pipe — until the gate below opens, after the probe.
  # The probe's own length, timed here for the row to bound (review 1925 r1):
  # since the gate, the -t is no longer what the th-sleep row passes on — a
  # probe of -t 5 reads the same empty pipe, 4.8 s later — so OUTBASE.probeus
  # holds the read's µs (bash 5's EPOCHREALTIME, read as the driver reads it;
  # no fork, so load adds no process start to the number). An end that does
  # not parse leaves no file, and the row fails on that (fail closed).
  # pt is read here, above the read, and t1 below it, and both must stay
  # there: the row bounds the µs on two sides (150000 to 1000000), so clock
  # reads grouped together measure about 25 µs and fail the row (review
  # 1931 r1).
  pt=${EPOCHREALTIME:-}
  if IFS= read -r -t 0.2 line; then
    printf '%s\n' "$line" > "$b.out"
  else
    : > "$b.out"; : > "$b.nobytes"
  fi
  case $pt in [0-9]*.[0-9]*) t0=${pt/./} ;; *) t0= ;; esac
  case ${EPOCHREALTIME:-} in [0-9]*.[0-9]*) t1=${EPOCHREALTIME/./} ;; *) t1= ;; esac
  [ -n "$t0" ] && [ -n "$t1" ] && printf '%s' "$((t1 - t0))" > "$b.probeus"
  # the gate: OUTBASE.gate, opened on every exit path of this reader (the
  # two marker misses above included, so a reader that leaves early never
  # holds a gated script to the row's timeout). Only the planted th-sleep
  # script reads it (TH_PLANT_GATE); the real script has no such wait.
  : > "$b.gate"
  sleep 2
  cat >> "$b.out"
}
mkdir -p "$T/tmpa"; : > "$FAKE_LOG"
rm -f "$FAKE_LOG.rcseen" "$FAKE_LOG.killed" "$T/rowa.nobytes" "$T/rowa.miss"
env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" \
  FAKE_KILLRC=0 FAKE_BIGCAP_OUT="$T/sweeproot/raft/out" FAKE_BIGCAP_SLOT=0 \
  FAKE_SLOWOUT= FAKE_SLOWSECS=0 FAKE_CONC= FAKE_KILLPPID= FAKE_KILLGP= FAKE_HOLDDIR= \
  FAKE_ROW= TH_LAUNCH_FIRST= TH_FAKE_BASH_VERSION= \
  TMPDIR="$T/tmpa" TH_MAIN_SHA=$TSHA TH_GOVER=go9.9.9 TH_PAR=2 J=2 \
  timeout 60 bash "$SCRIPT" check raft nats 2> "$T/rowa.err" |
  slowread "$T/rowa"
RC=${PIPESTATUS[0]}
missa=$(cat "$T/rowa.miss" 2>/dev/null) || missa=
case $missa in
  "") pass "kill outside the wait: both markers reached the reader" ;;
  rcseen) fail "kill outside the wait: rcseen never appeared (the driver is stuck before its rc poll; the row fails here rather than hang)" ;;
  killed) fail "kill outside the wait: the kill marker never appeared (the driver is stuck in its copy-out poll; the row fails here rather than hang)" ;;
  *) fail "kill outside the wait: unknown miss marker '$missa'" ;;
esac
eq "kill outside the wait: rc" "$RC" 1
grep -q '^FAIL nats: killed by signal 9 (rc 137)$' "$T/rowa.out" &&
  pass "kill outside the wait: nats named" ||
  fail "kill outside the wait: nats named"
grep -q '^PASS raft: equal to targethash/raft.txt (60 seeds)$' "$T/rowa.out" &&
  pass "kill outside the wait: raft checked" ||
  fail "kill outside the wait: raft checked"
# the filler reached THIS run's own capture: the capture is the 32 MB filler
# with the PASS line written over its first bytes (the append's O_APPEND file
# and the subshell's inherited stdout are different open descriptions, so the
# echo writes at offset 0), so the runner's stdout is the PASS line, the
# filler's remaining bytes, then nats's FAIL — 32000001 + 39 bytes, all of it
# through the slow reader into rowa.out. The discovery of before, a name
# pattern over TMPDIR, silently sent the filler to another run's PAROUT (or
# none) on the VM, and no assertion noticed (rowa.out was 51 bytes, the
# filler gone with the flake's rc 124)
eq "kill outside the wait: filler in raft's own capture (rowa.out bytes)" \
  "$(wc -c < "$T/rowa.out")" 32000040
# the other target's bytes intact and in place: raft's PASS still prints
# before nats's FAIL (the argument order), wherever the kill landed
rp=$(grep -n '^PASS raft:' "$T/rowa.out" | cut -d: -f1)
np=$(grep -n '^FAIL nats:' "$T/rowa.out" | cut -d: -f1)
if [ -n "$rp" ] && [ -n "$np" ] && [ "$rp" -lt "$np" ]; then
  pass "kill outside the wait: raft's PASS before nats's FAIL"
else
  fail "kill outside the wait: raft's PASS before nats's FAIL (got '$rp' vs '$np')"
fi
grep -q 'internal:' "$T/rowa.out" "$T/rowa.err" &&
  fail "kill outside the wait: no internal line" ||
  pass "kill outside the wait: no internal line"
# the kill's timing, pinned by the driver's oracles above (their re-test of
# both properties at the moment of the kill): the rc poll and the copy-out
# poll ran and the copy-out was live, so the kill landed after raft finished
# AND inside the print-loop cat the row is named for, not in the runner's
# wait — a poll that ends before raft's rc (the capture file, which exists
# the moment the subshell starts) lands the kill in the wait and every
# verdict assertion of the row still holds, and a copy-out poll that fires
# without the copy-out running (before the blocked cat, or after it is gone)
# kills outside it; only these lines tell the cases apart
has "kill outside the wait: kill after rc: yes" "$(cat "$FAKE_LOG")" '^kill after rc: yes$'
lacks "kill outside the wait: no kill after rc: no line" "$(cat "$FAKE_LOG")" '^kill after rc: no$'
has "kill outside the wait: kill during copy-out: poll and live" "$(cat "$FAKE_LOG")" \
  '^kill during copy-out: poll=yes live=yes$'
# the oracle that does not come from the driver's polls at all (review 1124
# r1 B1): the reader probed the pipe at the kill marker and raft's bytes
# were already in the runner's stdout — the copy-out had started and written
# them — so the kill landed after them, whatever win() says. A predicate
# that fires before the copy-out (the fd-holder reading of before, true of
# raft's own outer subshell while the runner still sits in its wait) leaves
# rowa.nobytes and this row fails.
if [ ! -e "$T/rowa.nobytes" ]; then
  pass "kill outside the wait: raft's bytes already in the runner's stdout at the kill"
else
  fail "kill outside the wait: raft's bytes already in the runner's stdout at the kill (the pipe was empty at the kill marker)"
fi
# review 1124 r1 B1: the th-sleep shape planted — the outer subshell alive
# past its .rc — against a sed'd copy of the script. The plant was the
# round-1 mutant's exact text (`; sleep 1` after the .rc mv inside the
# outer subshell); since thsleep-1206 it is a wait for the row's gate file
# (TH_PLANT_GATE), see the race below. The lingering subshell is a child of
# the runner that holds the slot file open as its stdout (what the fd-holder
# predicate of before read as the window) but is not the copy-out cat; while
# it lingers the runner has no child to reap and stays in its wait -n, so
# the copy-out cannot start and the poll spends its 0.7 s bound unseen: the
# kill lands outside the copy-out, and the row asserts the miss IS reported
# — poll=no live=no (both sampled before the kill, when no cat exists) and
# no yes/yes line — while every verdict assertion of rowa still holds on the
# same shape of output (only the timing rows tell the two worlds apart,
# which is why the mutant survived them all). The plant itself is checked
# both ways: it must apply to the script exactly once, and it must refuse
# (fail the row, never silently no-op) a copy whose launcher line does not
# match.
# the race (thsleep-1206: e2e 12051847 and premergetest-e2e-12060910-f899ce6e
# both failed 'th-sleep shape: the pipe was empty at the kill marker
# (rowb.nobytes missing: the oracle never fired)'). With `; sleep 1` the
# launcher line carried the sleep for BOTH targets' outer subshells. raft's
# ran from its .rc (t=0) to t=1.0; the kill fired at the driver's 0.7 s
# poll bound, and nats's outer subshell then wrote its .rc and slept on to
# t=1.7. The runner's wait -n returned only when raft's outer subshell
# exited, at t=1.0, and its copy-out cat wrote the first line a few ms
# after. The reader's probe began when its 50 ms poll noticed .killed
# (t=0.70-0.75 on an idle box) and its read -t 0.2 still returned a line
# if one arrived before t=0.90-0.95: a margin of 50-100 ms. Under load each
# step of the reader's side is late by a scheduling latency (the fork+exec
# of every sleep 0.05, the test, the read), and the driver's last poll
# round (win() forks pgrep, cat, tr and sed per child) ends after its
# bound, moving the kill marker later; a probe starting at t>=0.80 was
# still waiting at t=1.0, took the copy-out's first line, and wrote no
# .nobytes. The oracle asked "was the pipe empty at the kill?" and read the
# pipe up to 250 ms after it. Now the plant holds every outer subshell —
# so the runner, so the copy-out — until the reader's gate opens, after the
# probe, and the probe's answer holds whenever it runs.
thplant() { # thplant IN OUT: sed the th-sleep shape into IN; rc 0 only if it applied once
  sed 's|mv -f "$PAROUT/$i.rc.t" "$PAROUT/$i.rc" )|mv -f "$PAROUT/$i.rc.t" "$PAROUT/$i.rc"; until [ -e "${TH_PLANT_GATE:-}" ]; do sleep 0.05; done )|' \
    "$1" > "$2" || return 1
  # the sed must have applied: the marker line present exactly once AND the
  # file changed (an input that already carries the shape — a mutated
  # targethash.sh — would pass the grep count with a no-op sed)
  { [ "$(grep -Fc 'until [ -e "${TH_PLANT_GATE:-}" ]' "$2")" -eq 1 ] && ! cmp -s "$1" "$2"; } || return 1
  # targethash.sh resolves two things from its own directory: sweep_lib.sh
  # (sourced) and the targethash/ goldens (check's wantfiles). A copy without
  # them refuses before any target runs (rc 2 with no lib, rc 1 with no
  # goldens) and the row would report a stuck driver instead of the shape
  cp "$(dirname "$1")/sweep_lib.sh" "$(dirname "$2")/sweep_lib.sh" || return 1
  cp -r "$(dirname "$1")/targethash" "$(dirname "$2")/targethash" || return 1
}
if thplant "$SCRIPT" "$T/thsleep.sh"; then
  pass "th-sleep shape: the plant applies to the script"
else
  fail "th-sleep shape: the plant applies to the script (the sed matched nothing, or twice)"
fi
# the mangle: one extra space before the mv's target, so the plant's pattern
# ("$PAROUT/$i.rc" ) no longer matches the launcher — the plant must refuse
sed 's|mv -f "$PAROUT/$i.rc.t" "$PAROUT/$i.rc" )|mv -f "$PAROUT/$i.rc.t" "$PAROUT/$i.rc"  )|' \
  "$SCRIPT" > "$T/thmangled.sh"
if thplant "$T/thmangled.sh" "$T/thmangled2.sh"; then
  fail "th-sleep shape: the plant refuses a launcher line that does not match"
else
  pass "th-sleep shape: the plant refuses a launcher line that does not match"
fi
mkdir -p "$T/tmpb"; : > "$FAKE_LOG"
rm -f "$FAKE_LOG.rcseen" "$FAKE_LOG.killed" "$T/rowb.nobytes" "$T/rowb.miss" "$T/rowb.gate"
env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" \
  FAKE_KILLRC=0 FAKE_BIGCAP_OUT="$T/sweeproot/raft/out" FAKE_BIGCAP_SLOT=0 \
  FAKE_SLOWOUT= FAKE_SLOWSECS=0 FAKE_CONC= FAKE_KILLPPID= FAKE_KILLGP= FAKE_HOLDDIR= \
  FAKE_ROW= TH_LAUNCH_FIRST= TH_FAKE_BASH_VERSION= \
  TH_PLANT_GATE="$T/rowb.gate" \
  TMPDIR="$T/tmpb" TH_MAIN_SHA=$TSHA TH_GOVER=go9.9.9 TH_PAR=2 J=2 \
  timeout 60 bash "$T/thsleep.sh" check raft nats 2> "$T/rowb.err" |
  slowread "$T/rowb"
RC=${PIPESTATUS[0]}
missb=$(cat "$T/rowb.miss" 2>/dev/null) || missb=
case $missb in
  "") pass "th-sleep shape: both markers reached the reader" ;;
  rcseen) fail "th-sleep shape: rcseen never appeared (the driver is stuck before its rc poll; the row fails here rather than hang)" ;;
  killed) fail "th-sleep shape: the kill marker never appeared (the driver is stuck in its copy-out poll; the row fails here rather than hang)" ;;
  *) fail "th-sleep shape: unknown miss marker '$missb'" ;;
esac
eq "th-sleep shape: rc" "$RC" 1
grep -q '^FAIL nats: killed by signal 9 (rc 137)$' "$T/rowb.out" &&
  pass "th-sleep shape: nats named" ||
  fail "th-sleep shape: nats named"
grep -q '^PASS raft: equal to targethash/raft.txt (60 seeds)$' "$T/rowb.out" &&
  pass "th-sleep shape: raft checked" ||
  fail "th-sleep shape: raft checked"
eq "th-sleep shape: filler in raft's own capture (rowb.out bytes)" \
  "$(wc -c < "$T/rowb.out")" 32000040
has "th-sleep shape: the miss is reported (poll=no live=no)" "$(cat "$FAKE_LOG")" \
  '^kill during copy-out: poll=no live=no$'
lacks "th-sleep shape: no poll=yes live=yes line" "$(cat "$FAKE_LOG")" \
  '^kill during copy-out: poll=yes live=yes$'
has "th-sleep shape: kill after rc: yes" "$(cat "$FAKE_LOG")" '^kill after rc: yes$'
# review 1124 r2 item 3: the pipe oracle's positive control. In this shape
# the kill lands BEFORE the copy-out starts (the lingering subshell holds
# the runner in its wait), and the plant keeps it there until this reader's
# probe is over (the gate), so the probe at the kill marker reads an empty
# pipe on any load and rowb.nobytes must exist. rowa's [ ! -e rowa.nobytes ]
# vouches only for the good shape: an oracle that never fires (the probe's
# else branch, which writes the marker, dropped) kept every row of round 1
# green, rowa's included
if [ -e "$T/rowb.nobytes" ]; then
  pass "th-sleep shape: the pipe was empty at the kill marker (rowb.nobytes)"
else
  fail "th-sleep shape: the pipe was empty at the kill marker (rowb.nobytes missing: the oracle never fired)"
fi
# review 1925 r1: the probe is short. Since thsleep-1206 the pipe stays
# empty by construction (the gate), so this row no longer owes its pass to
# the probe's -t 0.2, and a probe of -t 5 went unnoticed: the same empty
# pipe, read 4.8 s later. The reader timed its own read (rowb.probeus, µs);
# over 1 s is a longer -t, not load: the read is 0.2 s, and the 5x margin
# covers the lateness load adds to a timed-out read and to the two clock
# reads around it. An unmeasured probe (no file, or not a decimal) fails the
# row too: a probe nobody timed is no evidence.
# review 1931 r1: two-sided, because a bound with no floor passes any number
# under it. A timed-out read -t 0.2 never returns before its 200 000 µs (load
# only adds lateness), so a measurement under the 150000 µs floor is not that
# read: a clock that is not around it (both reads below it, about 25 µs
# apart; or one read taken twice, 0 µs) or a shortened -t. The floor cannot
# flake under load. The pass needs both comparisons, so a [ that refuses its
# operand (rc 2) is no pass. A -t widened but still under about 1 s reads
# inside the window (Follow-ups).
pus=$(cat "$T/rowb.probeus" 2>/dev/null) || pus=
case $pus in
  ''|*[!0-9]*) fail "th-sleep shape: the probe stayed short (rowb.probeus missing or malformed: '$pus')" ;;
  *) if [ "$pus" -ge 150000 ] && [ "$pus" -le 1000000 ]; then
    pass "th-sleep shape: the probe stayed short (rowb.probeus $pus us, floor 150000, bound 1000000)"
  elif [ "$pus" -lt 150000 ]; then
    fail "th-sleep shape: the probe stayed short (the read took $pus us, under the 150000 us floor: the clock is not around the read)"
  else
    fail "th-sleep shape: the probe stayed short (the read took $pus us, over the 1000000 us bound: its -t is not 0.2)"
  fi ;;
esac
# the same fixture knobs at TH_PAR=1: no subshell pair, no PAROUT, so the
# fakes' slot-file discovery fails and both refuse (rc 3, the sweep's exit
# becomes FAIL raft: no full row set, the driver's exit FAIL nats: no full
# row set) instead of polling or appending by a name pattern — at TH_PAR=1
# the poll of before (a TMPDIR glob) could never end, and the runner would
# sit in its wait to the row's timeout. Bounded at 20 s: the glob of before
# fails this row here in seconds, on any box.
FAKE_KILLRC=0 FAKE_BIGCAP_OUT="$T/sweeproot/raft/out" FAKE_BIGCAP_SLOT=0; THTO=20
thp 1 check raft nats
THTO=
eq "kill outside the wait fixture at TH_PAR 1: rc" "$RC" 1
has "kill outside the wait fixture at TH_PAR 1: the sweep refused" "$OUT" \
  '^FAIL raft: the sweep gave no full row set \(mangosim sweep rc=3\), see '
has "kill outside the wait fixture at TH_PAR 1: the driver refused" "$OUT" \
  '^FAIL nats: the sweep gave no full row set \(natsim rc=3\), see '
FAKE_KILLRC= FAKE_BIGCAP_OUT= FAKE_BIGCAP_SLOT=
# a target whose outer subshell itself dies before recording: nats's driver
# kills its grandparent — the outer subshell, the one that writes the .rc file
# — so no status lands. The verdict is gone; the runner fails closed with rc 2
# and names the target, after the targets before it in argument order printed.
# Bounded at 60 s: a runner without the lost-status guard would spin here
# (wait -n returns 127 with the slot unrecorded, forever).
FAKE_KILLGP=1; THTO=60
thp 3 check raft nats etcdraft
THTO=
eq "a lost outer subshell: rc" "$RC" 2
has "a lost outer subshell: names nats" "$OUT" 'targethash: internal: target nats finished with no status'
has "a lost outer subshell: raft printed first" "$OUT" '^PASS raft:'
FAKE_KILLGP=
# after an rc 2, only the targets the serial loop would still print — the ones
# before it, in argument order — may still launch. nutsdb (launch first, its
# build rc 2 through FAKE_GO_FAIL) with TH_PAR=2 over raft etcdraft nutsdb
# bbolt, raft slow so the rc 2 is known while raft runs: etcdraft (before
# nutsdb) still launches and prints, bbolt (after it) never runs — TH_PAR=1's
# bytes and rc, and no bbolt line in the log. The mutants: no earlier-launch
# loop at all (etcdraft never launches, the runner spins on wait -n 127), and
# M2=$nt (bbolt launches after the rc 2, its sweep line in the log).
FAKE_GO_FAIL='*/nutsdb/bin/*'
FAKE_SLOWOUT=$T/sweeproot/raft/out; FAKE_SLOWSECS=1
thgo 1 check raft etcdraft nutsdb bbolt; O1=$OUT; R1=$RC
: > "$FAKE_LOG"
TH_LAUNCH_FIRST=nutsdb; THTO=60
thgo 2 check raft etcdraft nutsdb bbolt
THTO=
eq "rc 2 under launch-first: rc (and TH_PAR 1's)" "$R1$RC" "22"
eq "rc 2 under launch-first: the bytes of TH_PAR 1" "$OUT" "$O1"
eq "rc 2 under launch-first: no sweep for bbolt" "$(grep -c 'root/bbolt' "$FAKE_LOG")" 0
TH_LAUNCH_FIRST=
FAKE_GO_FAIL=
FAKE_SLOWOUT=; FAKE_SLOWSECS=0
# the cap is a cap: one more target than slots, every sweep sleeping FAKE_CONC
# and counting itself in "$FAKE_LOG.d" under a lock; the peak comes from the
# markers, never timing. The peak is TH_PAR — the mutant run -le TH_PAR
# launches one more at once and peaks above it. (The rows double as the
# boundary of the launch predicate: at the cap, not under, not over.)
conc() { # conc PAR TARGETS...: reset the markers, check at TH_PAR=PAR
  local p=$1; shift
  mkdir -p "$FAKE_LOG.d"; echo 0 > "$FAKE_LOG.d/cnt"; echo 0 > "$FAKE_LOG.d/peak"
  FAKE_CONC=0.3
  thp "$p" check "$@"
  FAKE_CONC=
}
conc 2 raft etcdraft nutsdb
eq "TH_PAR 2 of 3 targets: rc" "$RC" 0
eq "TH_PAR 2 of 3 targets: the peak is the cap" "$(cat "$FAKE_LOG.d/peak")" 2
conc 3 raft etcdraft nutsdb bbolt
eq "TH_PAR 3 of 4 targets: rc" "$RC" 0
eq "TH_PAR 3 of 4 targets: the peak is the cap" "$(cat "$FAKE_LOG.d/peak")" 3
# TH_LAUNCH_FIRST: the named targets launch first, the rest keep argument
# order. The first TH_PAR launches fork back-to-back and their start lines
# race, so a row asserts only what the slot sequence fixes: with TH_PAR=2 over
# four targets and per-target sweep holds (FAKE_HOLDDIR: nutsdb 0.2, raft 0.5,
# etcdraft 0.2, bbolt 0), the pair launched at once starts far before the pair
# a freed slot launches — which pair that is names the launch order. Every
# malformed value is ignored, never matched loosely: a word that is no target
# of this run (an unknown one, a prefix of a name, a glob pattern), a repeat,
# a valid target outside the run, spaces around and between the words; the
# run still checks every target (rc 0).
lfrow() { # lfrow DESC VALUE EARLY1 EARLY2 LATE1 LATE2: rc 0, and EARLY1's and
  # EARLY2's sweeps both started before LATE1's and LATE2's
  local desc=$1 v=$2 e l a b
  shift 2
  : > "$FAKE_LOG"
  TH_LAUNCH_FIRST=$v
  thp 2 check raft etcdraft nutsdb bbolt
  eq "$desc: rc (all four checked)" "$RC" 0
  for e in "$1" "$2"; do
    for l in "$3" "$4"; do
      a=$(thstart "$e"); b=$(thstart "$l")
      if [ -n "$a" ] && [ -n "$b" ] && [ "$a" -lt "$b" ]; then
        pass "$desc: $e starts before $l"
      else
        fail "$desc: $e starts before $l (got '$a' vs '$b')"
      fi
    done
  done
}
mkdir -p "$T/holds"
printf '0.2\n' > "$T/holds/nutsdb"; printf '0.5\n' > "$T/holds/raft"
printf '0.2\n' > "$T/holds/etcdraft"; printf '0\n' > "$T/holds/bbolt"
FAKE_HOLDDIR=$T/holds
lfrow "launch-first moves the named target first" "nutsdb" nutsdb raft etcdraft bbolt
lfrow "launch-first two names, in the variable's order" "nutsdb raft" nutsdb raft etcdraft bbolt
lfrow "launch-first spaces around and between words" " nutsdb  raft " nutsdb raft etcdraft bbolt
lfrow "launch-first repeat ignored" "nutsdb nutsdb" nutsdb raft etcdraft bbolt
lfrow "launch-first unknown word ignored" "nope nutsdb" nutsdb raft etcdraft bbolt
lfrow "launch-first prefix of a name ignored" "nutsd" raft etcdraft nutsdb bbolt
lfrow "launch-first glob word literal, ignored" "n* etcdraft" etcdraft raft nutsdb bbolt
lfrow "launch-first empty: argument order" "" raft etcdraft nutsdb bbolt
lfrow "launch-first target outside the run ignored" "nats nutsdb" nutsdb raft etcdraft bbolt
TH_LAUNCH_FIRST=; FAKE_HOLDDIR=
# the print order stays the argument order under a launch-first order and a
# shuffled finish: etcdraft (2nd, slow) finishes last, nutsdb launches first —
# a printer in finish order would print nutsdb's PASS before etcdraft's
FAKE_SLOWOUT=$T/sweeproot/etcdraft/out; FAKE_SLOWSECS=2
thp 1 check raft etcdraft nutsdb; O18=$OUT; R18=$RC
: > "$FAKE_LOG"
TH_LAUNCH_FIRST=nutsdb
thp 3 check raft etcdraft nutsdb
eq "launch-first, shuffled finish: rc (and TH_PAR 1's)" "$R18$RC" "00"
eq "launch-first, shuffled finish: the bytes of TH_PAR 1" "$OUT" "$O18"
FAKE_SLOWOUT=; FAKE_SLOWSECS=0; TH_LAUNCH_FIRST=
# a slot freed by a late-in-order target is reused before the head of the
# print order finishes: raft (the head) sleeps 2 s, etcdraft finishes at once
# and frees a slot, so nutsdb's sweep starts before raft's done line. The
# head-of-line wait (the dropped wait -n) launches nutsdb only after it.
FAKE_SLOWOUT=$T/sweeproot/raft/out; FAKE_SLOWSECS=2
: > "$FAKE_LOG"
thp 2 check raft etcdraft nutsdb
eq "slot freed by any finish: rc" "$RC" 0
nstart=$(thstart nutsdb); ndone=$(grep -n -e "^mangosim done .*-out $T/sweeproot/raft/out" "$FAKE_LOG" | head -1 | cut -d: -f1)
if [ -n "$nstart" ] && [ -n "$ndone" ] && [ "$nstart" -lt "$ndone" ]; then
  pass "slot freed by any finish: nutsdb starts before the head raft is done"
else
  fail "slot freed by any finish: nutsdb starts before the head raft is done (start '$nstart', done '$ndone')"
fi
FAKE_SLOWOUT=; FAKE_SLOWSECS=0

# a malformed status file is no verdict: empty, two words, a non-number in
# nats's status file, each renamed in whole by the fake with the outer
# subshell killed after, so the runner's number guard is the only thing between the
# bytes and a verdict. rc 2, naming nats. Bounded at 60 s.
mkdir -p "$T/tmpb"
for bad in '' '1 2' 'x'; do
  rm -rf "$T/tmpb"/targethash-par.*
  OUT=$(env FAKE_MODE=good TARGETHASH_BIN="$T/bin" TARGETHASH_ROOT="$T/sweeproot" \
    FAKE_BADRC_ON=1 FAKE_BADRC="$bad" FAKE_KILLRC= FAKE_BIGCAP_OUT= FAKE_BIGCAP_SLOT= \
    FAKE_SLOWOUT= FAKE_SLOWSECS=0 FAKE_CONC= FAKE_KILLPPID= FAKE_KILLGP= FAKE_HOLDDIR= \
    FAKE_ROW= TH_LAUNCH_FIRST= TH_FAKE_BASH_VERSION= \
    TMPDIR="$T/tmpb" TH_MAIN_SHA=$TSHA TH_GOVER=go9.9.9 TH_PAR=2 J=2 \
    timeout 60 bash "$SCRIPT" check raft nats 2>&1); RC=$?
  eq "malformed status '$bad': rc" "$RC" 2
  has "malformed status '$bad': names nats" "$OUT" "targethash: internal: target nats left no status number"
done
# repetition: the status write is atomic, so a clean five-target check at
# TH_PAR=5 is rc 0 in every round. Against a direct redirect (the empty
# file the scan can read between open and echo) the VM measured rc 2 in
# 8 of 300 rounds: 200 rounds miss it with probability under 1 %.
# the five targets are recorded here first, so the row does not lean on the
# state earlier rows left
thp 1 record raft etcdraft nutsdb bbolt nats; eq "status race setup: record rc" "$RC" 0
nrep=0; bad=
for r in $(seq 1 200); do
  thp 5 check raft etcdraft nutsdb bbolt nats
  [ "$RC" = 0 ] || { bad="round $r rc $RC: $(printf '%s' "$OUT" | grep -v '^PASS' | head -3 | tr '\n' ' ')"; break; }
  nrep=$((nrep + 1))
done
eq "status race: 200 rounds of TH_PAR 5 all rc 0 ($bad)" "$nrep" 200

if [ "$FAIL" = 0 ]; then echo "all ok"; else echo "FAILED"; fi
exit "$FAIL"
