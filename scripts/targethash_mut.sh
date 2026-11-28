#!/bin/bash
# targethash_mut.sh [REGEX] (artifact registry R0): plant each wrong version of the TH_PAR runner's
# guards in a copy of scripts/; each must fail at least one test of targethash_test.sh.
# Run from mangosim/:  bash scripts/targethash_mut.sh [REGEX]. One line per mutant: KILLED (and the first
# test that failed), HUNG (the suite hit the 15-min cap: rc 124 and no result, never a kill) or
# SURVIVED. 4 at a time; a mutant's suite run is capped at 15 min (the runner rows' own timeout bounds
# a spinning mutant). rc 1 if any survived or hung, or if the unmutated control did not survive.
# Killing rows (one per guard):
#   M1-rc-137-dropped        a signal-killed target: rc (and raft, etcdraft checked)
#   M2-cap-le-overlaunch     TH_PAR 2 of 3 targets: the peak is the cap / TH_PAR 3 of 4
#   M3-head-of-line-wait     slot freed by any finish: nutsdb starts before the head raft is done
#   M4-launch-first-ignored  launch-first moves the named target first: nutsdb starts before etcdraft
#   M5-print-at-finish-order TH_PAR 3 all equal: the bytes of TH_PAR 1 (and the shuffled-finish row)
#   M6-killed-target-unnamed a signal-killed target: the runner names nats
#   M7-lost-status-guard-off a target whose outer subshell died with no status file: rc 2, named,
#                            bounded (FAKE_KILLGP; without the guard the runner spins on wait -n 127)
#   M8-no-earlier-launch     after an rc 2 the targets before it still launch (TH_LAUNCH_FIRST=nutsdb
#                            rc 2: without the loop etcdraft never launches and the runner spins)
#   M9-launch-after-rc2      nothing after the rc-2 target launches (the same row: M2=$nt launches
#                            bbolt, its sweep line shows in the log)
#   M12-rc2-launch-gate-off  the rc-2 known-now update (stop2/M2) dropped: every unlaunched target
#                            launches and runs after the rc 2 (the same row: bbolt in the log)
#   M10-sig-boundary-130     SIGHUP (129) is named killed by signal 1 (the boundary -ge 129)
#   M11-rc-read-as-0         a missing .rc is not a verdict of 0 (the same FAKE_KILLGP row: rc 2)
#   M13-rc-write-direct      the status written straight into .rc (open, then echo): the scan can read
#                            it empty; status race: 200 rounds of TH_PAR 5 all rc 0
#   M14-rc-number-guard-off  a malformed .rc taken as a verdict: malformed status '', '1 2', 'x': rc 2, named
set -u
B=${TMPDIR:-/tmp}/thmut.$$; mkdir -p "$B"; trap 'rm -rf "$B"' EXIT
ONLY=${1:-.}
one() { # one NAME OLD NEW
  local M=$B/$1/tree r f
  mkdir -p "$M"; cp -r scripts "$M/scripts"
  python3 -I - "$M/scripts/targethash.sh" "$2" "$3" <<'PY' || { echo "BADMUT $1 (text not found or not unique)" > "$B/$1.res"; return; }
import sys
p, old, new = sys.argv[1:4]; s = open(p).read()
if old and s.count(old) != 1: sys.exit(1)
open(p, "w").write(s.replace(old, new, 1) if old else s)
PY
  SCRIPT=$M/scripts/targethash.sh timeout 900 bash scripts/targethash_test.sh > "$M/log" 2>&1
  r=$?
  if [ "$r" -eq 124 ]; then
    echo "HUNG     $1 (the suite hit the 15-min cap, no result)" > "$B/$1.res"
    return
  fi
  f=""
  [ "$r" -eq 0 ] || f="targethash_test(rc $r, $(grep -c '^FAIL' "$M/log") FAIL, first: $(grep -m1 '^FAIL' "$M/log" | cut -c6-100))"
  if [ -n "$f" ]; then echo "KILLED   $1: $f"; else echo "SURVIVED $1"; fi > "$B/$1.res"
}
names=()
mut() {
  [[ $1 =~ $ONLY ]] || return 0
  names+=("$1")
  while [ "$(jobs -rp | wc -l)" -ge 4 ]; do wait -n; done
  one "$@" &
}
mut M0-control-unmutated '' ''
mut M1-rc-137-dropped '    [ "${RC[np]}" -eq 0 ] || rc=1' '    [ "${RC[np]}" -ne 1 ] || rc=1'
mut M2-cap-le-overlaunch 'while [ "$run" -lt "$TH_PAR" ]' 'while [ "$run" -le "$TH_PAR" ]'
mut M3-head-of-line-wait '  wait -n; wrc=$?' '  wait; wrc=$?'
mut M4-launch-first-ignored 'TH_LAUNCH_FIRST=${TH_LAUNCH_FIRST-}' 'TH_LAUNCH_FIRST='
mut M5-print-at-finish-order '    run=$((run - 1))' '    run=$((run - 1)); cat "$PAROUT/$k"'
mut M6-killed-target-unnamed '    if [ "${RC[np]}" -ge 129 ]; then' '    if [ "${RC[np]}" -ge 10000 ]; then'
mut M7-lost-status-guard-off 'if [ "$wrc" -eq 127 ]; then' 'if false; then'
mut M8-no-earlier-launch 'for ((j = 0; j < M2; j++)); do [ -z "${PIDS[j]:-}" ] && { i=$j; break; }; done' 'for ((j = 0; j < 0; j++)); do [ -z "${PIDS[j]:-}" ] && { i=$j; break; }; done'
mut M9-launch-after-rc2 '    [ "$k" -lt "$M2" ] && M2=$k' '    [ "$k" -lt "$M2" ] && M2=$nt'
mut M12-rc2-launch-gate-off '    if [ "${RC[k]}" -eq 2 ]; then' '    if [ "${RC[k]}" -eq 999 ]; then'
mut M10-sig-boundary-130 '    if [ "${RC[np]}" -ge 129 ]; then' '    if [ "${RC[np]}" -ge 130 ]; then'
mut M11-rc-read-as-0 '    [ -f "$PAROUT/$k.rc" ] || continue' '    [ -f "$PAROUT/$k.rc" ] || { RC[k]=0; continue; }'
mut M13-rc-write-direct 'echo $? > "$PAROUT/$i.rc.t" && mv -f "$PAROUT/$i.rc.t" "$PAROUT/$i.rc"' 'echo $? > "$PAROUT/$i.rc"'
mut M14-rc-number-guard-off "    case \${RC[k]} in '' | *[!0-9]*)" '    case ${RC[k]} in NEVERMATCH)'
wait
surv=0
for n in "${names[@]}"; do
  cat "$B/$n.res"
  if [ "$n" = M0-control-unmutated ]; then grep -q '^SURVIVED' "$B/$n.res" || surv=1; else grep -q '^KILLED' "$B/$n.res" || surv=1; fi
done
exit $surv
