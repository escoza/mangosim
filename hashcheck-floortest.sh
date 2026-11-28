#!/usr/bin/env bash
# Fail-closed test of hashcheck.sh's vacuity floor. It extracts floor=1,
# floored() and probecounts() verbatim from hashcheck.sh (HASHCHECK_UNDER_TEST
# names the file under test, so a mutated copy can be put through the whole
# test) and checks all three parts:
#   - the judgment, floored(), over synthetic counts files: a healthy lane and
#     a seed exactly at the floor pass; a seed just below the floor, a missing
#     seed, an extra seed, a duplicated seed at the same line count, a
#     malformed (empty), non-numeric, negative, exponent or tab-separated
#     count, a leading-zero seed and an empty file each fail closed, naming
#     the lane, the seed and the count (a seed with no count is a failure,
#     not a skip); many below-floor seeds are capped at exactly 5 named lines
#     plus a total line, a single bad seed prints no total line;
#   - the producer, probecounts(), driven by a stub mangosim binary that prints
#     canned first lines quoted verbatim from real runs: init-crash probes
#     fail the floor, healthy probes pass, a first line with no events= and a
#     probe that exits non-zero fail closed;
#   - the wiring: the lanes whose sweep calls the floor are exactly kv-j12,
#     sched-fifo and sched-rand, in that order, and no tracecounts floor is
#     left (the raft lanes are raftsim's own gate's, not this floor's).
# It then plants wrong versions in a copy (a python3 exact-once replace, so a
# pattern that no longer matches exactly once fails the test) and shows a case
# catching each: comparison inverted, floor 0, floor one lower, boundary <=,
# the seed-list check dropped or turned into a line count, -z/-n swap,
# last-seed-only, the named-seed cap, the total guard, events= parsed as
# lines=, the producer's fail-open, and each floor call deleted.
# Light: bash, coreutils and python3 only, no Go, no guests.
# Usage: ./hashcheck-floortest.sh   (or HASHCHECK_UNDER_TEST=<mutated copy> ...)
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
hc=${HASHCHECK_UNDER_TEST:-$here/hashcheck.sh}
t=$(mktemp -d)
trap 'rm -rf "$t"' EXIT
fail=

extract() { # file: the floor block verbatim (floor, floored, probecounts)
  sed -n '/^floor=[0-9]$/p;/^floored() {/,/^}/p;/^probecounts() {/,/^}/p' "$1"
}
eval "$(extract "$hc")"
out=$t/probe pcache=$t/pcache
mkdir -p "$out" "$pcache"

ok() { echo "PASS $1"; }
no() { echo "FAIL $1${2:+; first err line: $(head -1 "$t/err" 2>/dev/null)}"; fail=1; }

# --- The judgment: floored() over synthetic counts files. ---
try() { # name want-rc want-grep want-not-grep counts n
  local rc=0
  floored kv-j12 events "$5" "$6" 2>"$t/err" || rc=$?
  if [ "$rc" = "$2" ] && { [ -z "$3" ] || grep -qF -- "$3" "$t/err"; } &&
    { [ -z "$4" ] || ! grep -qF -- "$4" "$t/err"; }; then
    ok "$1"
  else
    no "$1 (rc=$rc, want $2)"
  fi
}
counts() { # n count: seeds 1..n all at count
  seq 1 "$1" | sed "s/.*/& $2/"
}
counts 300 117 >"$t/healthy"
try "healthy lane passes" 0 "" "" "$t/healthy" 300
sed 's/^3 .*/3 1/' "$t/healthy" >"$t/at-floor"
try "seed 3 at exactly the floor passes" 0 "" "" "$t/at-floor" 300
sed 's/^3 .*/3 0/' "$t/healthy" >"$t/just-below"
try "seed 3 just below the floor fails, named" 1 "kv-j12 seed 3 has 0 events (floor 1): the guest did not run; the check would be vacuous" "" "$t/just-below" 300
sed 's/^7 .*/7 0/' "$t/healthy" >"$t/one-zero"
try "seed below the floor fails, named" 1 "kv-j12 seed 7 has 0 events (floor 1): the guest did not run; the check would be vacuous" "seeds are below the floor" "$t/one-zero" 300
counts 300 0 >"$t/all-zero"
try "all seeds below the floor fail" 1 "" "" "$t/all-zero" 300
rc=0
floored kv-j12 events "$t/all-zero" 300 2>"$t/err" || rc=$?
named=$(grep -c 'has 0 events' "$t/err")
if [ "$rc" = 1 ] && [ "$named" = 5 ] && grep -qF 'kv-j12: 300 seeds are below the floor of 1 events' "$t/err"; then
  ok "many below-floor seeds: exactly 5 named plus a total"
else
  no "many below-floor seeds: exactly 5 named plus a total (rc=$rc, named=$named)"
fi
head -299 "$t/healthy" >"$t/missing"
try "missing seed fails closed" 1 "no count for exactly seeds 1-300" "" "$t/missing" 300
cp "$t/healthy" "$t/extra"
echo "301 117" >>"$t/extra"
try "extra seed fails closed" 1 "no count for exactly seeds 1-300" "" "$t/extra" 300
sed 's/^7 /8 /' "$t/healthy" >"$t/dup" # seed 8 twice, seed 7 gone: still 300 lines
try "duplicated seed fails closed (same line count)" 1 "no count for exactly seeds 1-300" "" "$t/dup" 300
sed 's/^7 .*/7 /' "$t/healthy" >"$t/malformed"
try "malformed (empty) count fails closed as 0" 1 "kv-j12 seed 7 has 0 events" "" "$t/malformed" 300
sed 's/^3 .*/3 abc/' "$t/healthy" >"$t/nonnumeric"
try "non-numeric count fails closed as 0" 1 "kv-j12 seed 3 has 0 events" "" "$t/nonnumeric" 300
sed 's/^3 .*/3 -5/' "$t/healthy" >"$t/negative"
try "negative count fails closed" 1 "kv-j12 seed 3 has -5 events" "" "$t/negative" 300
sed 's/^3 .*/3 1e-3/' "$t/healthy" >"$t/exponent"
try "exponent count fails closed" 1 "kv-j12 seed 3 has 0.001 events" "" "$t/exponent" 300
sed 's/^3 .*/03 117/' "$t/healthy" >"$t/leadingzero"
try "leading-zero seed fails closed" 1 "no count for exactly seeds 1-300" "" "$t/leadingzero" 300
printf '1 117\n2 117\n3\t117\n' >"$t/tab"
try "tab-separated count fails closed" 1 "no count for exactly seeds 1-3" "" "$t/tab" 3
: >"$t/empty"
try "empty counts file fails closed" 1 "no count for exactly seeds 1-300" "" "$t/empty" 300

# --- The producer: probecounts() driven by stub mangosim binaries. Each stub
# prints one canned first line per -seed; the lines are quoted verbatim from
# real runs (2026-11-16, this tree on the spot VM: `mangosim -wasm guest.wasm
# -seed 3 | head -1`, the healthy plain guest and the same guest with
# `func init() { os.Exit(0) }` planted before main), with the seed number
# replaced per probe - only seed= and events= are parsed, the trace_sha256
# stays seed 3's. ---
mkstub() { # file printf-format: a stub mangosim printing one line per -seed N
  {
    echo '#!/usr/bin/env bash'
    echo 's=0'
    echo 'while [ $# -gt 0 ]; do case $1 in -seed) s=$2; shift 2 ;; *) shift ;; esac; done'
    printf 'printf %s "$s"\n' "'$2'"
  } >"$1"
  chmod +x "$1"
}
mkstub "$t/stub-healthy" \
  'seed=%s trace_sha256=82b17bba85c54a016c1d28d9a64da377de9a418ce5b0044f4d1833c359d66721 lines=170 steps=143 events=119 virt=8s wall=5.235s compile=5.169s diverged=true\n'
mkstub "$t/stub-crash" \
  'seed=%s trace_sha256=650487efba589263050e8e16554e0446bfc38aad5f802c90fafc3b8d3199c89c lines=7 steps=3 events=0 virt=0s wall=4.513s compile=4.479s diverged=true\n'
mkstub "$t/stub-noevents" \
  'seed=%s trace_sha256=82b17bba85c54a016c1d28d9a64da377de9a418ce5b0044f4d1833c359d66721\n'
printf '%s\n' '#!/usr/bin/env bash' \
  'echo "stub mangosim: simulated crash before any output" >&2' \
  'exit 1' >"$t/stub-fail"
chmod +x "$t/stub-fail"
probe() { # name want-rc want-grep stub n
  local rc=0
  probecounts kv-j12 "$5" "$4" "$t/none.wasm" "" 2>"$t/err" || rc=$?
  if [ "$rc" = "$2" ] && { [ -z "$3" ] || grep -qF -- "$3" "$t/err"; }; then
    ok "$1"
  else
    no "$1 (rc=$rc, want $2)"
  fi
}
probe "producer: init-crash probes fail the floor" 1 "kv-j12 seed 1 has 0 events (floor 1): the guest did not run; the check would be vacuous" "$t/stub-crash" 3
probe "producer: healthy probes pass" 0 "" "$t/stub-healthy" 3
probe "producer: first line with no events= fails closed" 1 "no count for exactly seeds 1-3" "$t/stub-noevents" 3
probe "producer: probe that exits non-zero fails closed" 1 "no count for exactly seeds 1-3" "$t/stub-fail" 3

# --- The wiring: which lanes' sweeps call the floor. ---
wired_lanes() { sed -nE 's/^[[:space:]]*probecounts ([a-z0-9-]+) .*/\1/p' "$1"; }
want_lanes=$(printf 'kv-j12\nsched-fifo\nsched-rand')
if [ "$(wired_lanes "$hc")" = "$want_lanes" ]; then
  ok "wiring: the floor is called for kv-j12, sched-fifo, sched-rand, in order"
else
  no "wiring: lanes with a floor call are [$(wired_lanes "$hc" | tr '\n' ' ')], want kv-j12 sched-fifo sched-rand"
fi
if grep -q tracecounts "$hc"; then
  no "wiring: a tracecounts floor is left; the raft lanes are raftsim's own gate's"
else
  ok "wiring: no tracecounts floor (raft lanes are raftsim's own gate's)"
fi

# --- Mutants: each wrong version, planted in a copy of the script under test
# with an exact-once python3 replace, must change some case's outcome. ---
cat >"$t/plant.py" <<'PY'
import sys
src, dst, old, new = sys.argv[1:5]
s = open(src).read()
n = s.count(old)
assert n == 1, "plant found %d occurrences (want exactly 1): %r" % (n, old)
open(dst, "w").write(s.replace(old, new, 1))
PY
plant() { # old new -> $t/mut.sh; a pattern that is not unique fails the test
  rm -f "$t/mut.sh"
  if python3 "$t/plant.py" "$hc" "$t/mut.sh" "$1" "$2" 2>"$t/perr"; then return 0; fi
  echo "FAIL mutant cannot be planted: $(head -1 "$t/perr")"
  fail=1
  return 1
}
pristine() { eval "$(extract "$hc")"; }
mutj() { # desc old new counts n want-rc: floored's judgment flips
  plant "$2" "$3" || return 0
  eval "$(extract "$t/mut.sh")"
  local rc=0
  floored kv-j12 events "$4" "$5" 2>"$t/err" || rc=$?
  pristine
  if [ "$rc" != "$6" ]; then ok "mutant caught: $1"; else no "mutant survives: $1"; fi
}
mutp() { # desc old new stub n want-rc: probecounts's outcome flips
  plant "$2" "$3" || return 0
  eval "$(extract "$t/mut.sh")"
  local rc=0
  probecounts kv-j12 "$5" "$4" "$t/none.wasm" "" 2>"$t/err" || rc=$?
  pristine
  if [ "$rc" != "$6" ]; then ok "mutant caught: $1"; else no "mutant survives: $1"; fi
}
mutw() { # desc old new: the wired lane list changes
  plant "$2" "$3" || return 0
  if [ "$(wired_lanes "$t/mut.sh")" != "$want_lanes" ]; then
    ok "mutant caught: $1"
  else
    no "mutant survives: $1"
  fi
}
mutj "comparison inverted (< -> >) rejects the healthy lane" \
  '$2 + 0 < f {print' '$2 + 0 > f {print' "$t/healthy" 300 0
mutj "comparison inverted (< -> >) accepts an all-zero lane" \
  '$2 + 0 < f {print' '$2 + 0 > f {print' "$t/all-zero" 300 1
mutj "floor lowered to 0 accepts an all-zero lane" \
  'floor=1' 'floor=0' "$t/all-zero" 300 1
mutj "floor one lower (< f - 1) accepts an all-zero lane" \
  '$2 + 0 < f {print' '$2 + 0 < f - 1 {print' "$t/all-zero" 300 1
mutj "boundary (< -> <=) rejects a seed at the floor" \
  '$2 + 0 < f {print' '$2 + 0 <= f {print' "$t/at-floor" 300 0
mutj "seed-list check dropped accepts a missing seed" \
  $'    echo "hashcheck: $lane: no count for exactly seeds 1-$n; the floor cannot be checked (fail closed)" >&2\n    return 1' \
  $'    echo "hashcheck: $lane: no count for exactly seeds 1-$n; the floor cannot be checked (fail closed)" >&2\n    :' \
  "$t/missing" 300 1
mutj "seed-list check as a line count accepts a duplicated seed" \
  $'  if [ "$(cut -d\' \' -f1 "$f" | tr \'\\n\' \' \')" != "$(seq 1 "$n" | tr \'\\n\' \' \')" ]; then' \
  $'  if [ "$(wc -l <"$f")" != "$n" ]; then' \
  "$t/dup" 300 1
mutj "-z/-n swap accepts an all-zero lane" \
  '[ -z "$bad" ] && return 0' '[ -n "$bad" ] && return 0' "$t/all-zero" 300 1
mutj "last-seed-only accepts an early bad seed" \
  $'bad=$(awk -v f="$floor" \'$2 + 0 < f {print $1, $2 + 0}\' "$f")' \
  $'bad=$(tail -1 "$f" | awk -v f="$floor" \'$2 + 0 < f {print $1, $2 + 0}\')' \
  "$t/one-zero" 300 1
plant '| head -5 | while' '| head -1 | while' # named-seed cap
if [ -f "$t/mut.sh" ]; then
  eval "$(extract "$t/mut.sh")"
  rc=0
  floored kv-j12 events "$t/all-zero" 300 2>"$t/err" || rc=$?
  named=$(grep -c 'has 0 events' "$t/err")
  pristine
  if [ "$rc" = 1 ] && [ "$named" = 5 ]; then
    no "mutant survives: named-seed cap head -5 -> head -1 (still 5 named)"
  else
    ok "mutant caught: named-seed cap head -5 -> head -1"
  fi
fi
plant 'wc -l)" -le 5 ] ||' 'wc -l)" -le 0 ] ||' # total guard
if [ -f "$t/mut.sh" ]; then
  eval "$(extract "$t/mut.sh")"
  rc=0
  floored kv-j12 events "$t/one-zero" 300 2>"$t/err" || rc=$?
  pristine
  if [ "$rc" = 1 ] && ! grep -q 'seeds are below the floor' "$t/err"; then
    no "mutant survives: total guard -le 5 -> -le 0 (single bad seed prints no total)"
  else
    ok "mutant caught: total guard -le 5 -> -le 0"
  fi
fi
mutp "events= parsed as lines= passes the init crash" \
  ' .*events=([0-9]+) ' ' .*lines=([0-9]+) ' "$t/stub-crash" 3 1
mutp "producer fail-open (|| :; return 0) passes the init crash" \
  'sort -n >"$out/counts-$lane" || :' 'sort -n >"$out/counts-$lane" || :; return 0' "$t/stub-crash" 3 1
mutw "floor call deleted: kv-j12" \
  $'probecounts kv-j12 "$nkv" "$out/mangosim" "$out/guest.wasm" "" || exit 1\n' ''
mutw "floor call deleted: sched-fifo" \
  $'probecounts sched-fifo "$ns" "$out/mangosim" "$out/sched.wasm" "-schedmode fifo" || exit 1\n' ''
mutw "floor call deleted: sched-rand" \
  $'probecounts sched-rand "$ns" "$out/mangosim" "$out/sched.wasm" "" || exit 1\n' ''

pristine
if [ -n "$fail" ]; then echo "hashcheck-floortest: FAIL"; exit 1; fi
echo "hashcheck-floortest: all PASS"
