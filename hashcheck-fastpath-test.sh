#!/usr/bin/env bash
# End-to-end scenarios for hashcheck-fastpath.sh (heavy: each runs the whole
# script, 5-10 minutes at 100 seeds per lane on a loaded 4-slot box; run them
# through the batch runner, one scenario per run). Usage:
#   ./hashcheck-fastpath-test.sh sha-mutant | layout-plant | cap
#
#   sha-mutant    the host's sha256 fast path returns a wrong digest (a
#                 deterministic mutant, h[0] ^= 1 after the compression) at the
#                 head only; the script must FAIL on "cpu base vs on differs".
#                 The kv lane (default -mode kv) never calls sha256, so only
#                 the cpu lane can see it.
#   layout-plant  a layout-only change at the head (an unused 200-byte var and
#                 an init in both mains; the script's own probe pads 64 bytes);
#                 the script must PASS.
#   cap           the same sha256 mutant but in the BASE tree: base-off and
#                 base-on then disagree on every cpu seed, all of them are
#                 "layout-sensitive", and the 10% cap must make the script die
#                 with "cpu: 100 of 100 seeds are layout-sensitive (more than
#                 10%)" before any comparison (rc 1). End to end, not through
#                 an extracted function.
# Each scenario works on temp copies of this mangosim/ tree (the clean tree is
# the baseline unless the scenario plants into it), with a private base cache
# ($FASTPATH_CACHE overrides, to share a cache between scenarios). Ranges are
# 100/100/100 (KV_SEEDS, CPU_SEEDS, RAFT_SEEDS); J sets the workers.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
scn=${1:-}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
case $scn in
sha-mutant | layout-plant | cap) ;;
*) echo "usage: $0 sha-mutant | layout-plant | cap" >&2; exit 2 ;;
esac
cp -a "$here" "$tmp/clean"
cp -a "$here" "$tmp/head"
planted=$tmp/head
base=$tmp/clean
mutate_sha() { # tree: a deterministic wrong sha256 in the host fast path
  sed -i 's/^\ts\.sha\.Block(&h, p)$/&\n\th[0] ^= 1/' "$1/host/fastpath.go"
  grep -q 'h\[0\] ^= 1' "$1/host/fastpath.go" || { echo "plant did not apply" >&2; exit 2; }
}
case $scn in
sha-mutant) mutate_sha "$planted" ;;
layout-plant)
  for m in guest raftguest; do
    printf '\nvar layoutPlant = [200]byte{7}\nvar layoutPlantSink int\n\nfunc init() { layoutPlantSink = int(layoutPlant[0]) }\n' >>"$planted/$m/main.go"
  done ;;
cap)
  mutate_sha "$tmp/clean"
  planted=$tmp/head
  base=$tmp/clean ;;
esac
# MUTATE_SCRIPT='<sed expr>' plants a mutant into the script under test (for
# the mutation check: the scenario's expectation must then fail).
if [ -n "${MUTATE_SCRIPT:-}" ]; then
  cp "$planted/hashcheck-fastpath.sh" "$tmp/orig.sh"
  sed -i "$MUTATE_SCRIPT" "$planted/hashcheck-fastpath.sh"
  ! cmp -s "$tmp/orig.sh" "$planted/hashcheck-fastpath.sh" || { echo "MUTATE_SCRIPT changed nothing" >&2; exit 2; }
fi
want=0
case $scn in layout-plant) want=0 ;; *) want=1 ;; esac
log=$tmp/log
set +e
env FASTPATH_CACHE="${FASTPATH_CACHE:-$tmp/cache}" KV_SEEDS=100 CPU_SEEDS=100 RAFT_SEEDS=100 J="${J:-4}" \
  "$planted/hashcheck-fastpath.sh" "$base" 2>&1 | tee "$log"
rc=${PIPESTATUS[0]}
set -e
fail() { echo "hashcheck-fastpath-test $scn: FAIL: $*" >&2; exit 1; }
[ "$rc" -eq "$want" ] || fail "script rc=$rc, want $want"
case $scn in
sha-mutant) grep -q 'hashcheck-fastpath: cpu base vs on differs' "$log" || fail "no 'cpu base vs on differs'" ;;
cap) grep -q 'hashcheck-fastpath: cpu: 100 of 100 seeds are layout-sensitive (more than 10%)' "$log" || fail "no cap message for cpu" ;;
layout-plant) grep -q 'hashcheck-fastpath: kv 1-100 ([^)]*), kv -mode cpu 1-100 ([^)]*), .* equal for base' "$log" || fail "no success line" ;;
esac
echo "hashcheck-fastpath-test $scn: PASS (script rc=$rc)"
