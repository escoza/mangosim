#!/bin/bash
# All disk probe sets (d2 = D1,D2,P2; d37 = D3,D7) on ext4 and xfs for one or more kernels,
# REPS times each (default 5: the timed marks near a kernel period are racy, so a fixture is the
# set of states seen over the repeats, not one run), PAR guests at a time (default 2; each is 2
# TCG vCPUs). Repeat r of every cell runs before repeat r+1 of any.
#
#   run-kernel.sh <scratch> <outdir> <version>... [-- sets...]
#
# Builds the rootfs first (build-rootfs.sh), then boot.sh per (repeat, version, fs, set) into
# <outdir>/<version>/r<repeat>/<fs>-<set>/. Fixture files: <outdir>/<version>/r<N>/<fs>-d2/d2/<fs>.json,
# <fs>-d37/d3/<fs>.json and <fs>-d37/d7/<fs>.json (collect.sh renames them for testdata/).
# Sets b5, l1, b5torn and l1torn write <fs>-<set>/<set>/<fs>.json; the torn sets replay torn crash
# states too (disk/run.sh TORN=1), for the conformance table (disk/conform_test.go).
# Set d9 (row D9, the trunc_* variants of disk/d2) writes <fs>-d9/d9/<fs>.json.
# Set d10 (row D10, the spc_* variants of disk/d2) writes <fs>-d10/d10/<fs>.json.
# Set d17 (row D21, the clean_* variants of disk/d2) writes <fs>-d17/d17/<fs>.json.
# Version deb-6.1 is Debian 12's kernel binary (build-rootfs.sh DEBKERNEL=1, rootfs initramfs-deb).
# Exits non-zero if any boot failed; every boot's line is in <outdir>/summary.txt.
set -uo pipefail
S=${1:?scratch}
OUT=$(realpath -m "${2:?outdir}")
shift 2
VS=()
while [ $# -gt 0 ] && [ "$1" != -- ]; do VS+=("$1"); shift; done
[ "${1:-}" = -- ] && shift
SETS=("$@")
[ ${#SETS[@]} -gt 0 ] || SETS=(d2 d37)
Q=$(cd "$(dirname "$0")" && pwd)
P=${PAR:-2}
R=${REPS:-5}
bash "$Q/build-rootfs.sh" "$S" || exit 1
case " ${VS[*]} " in *" deb-6.1 "*) DEBKERNEL=1 bash "$Q/build-rootfs.sh" "$S" || exit 1 ;; esac
mkdir -p "$OUT"
: >"$OUT/summary.txt"
jobs_=()
for r in $(seq 1 "$R"); do for v in "${VS[@]}"; do for set in "${SETS[@]}"; do for fs in ext4 xfs; do jobs_+=("$r $v $fs $set"); done; done; done; done
run1() {
	local rep=$1 v=$2 fs=$3 set=$4 d=$OUT/$2/r$1/$3-$4 rootfs=initramfs rc
	[ "$v" = deb-6.1 ] && rootfs=initramfs-deb
	rm -rf "$d"
	if ROOTFS=$rootfs bash "$Q/boot.sh" "$v" "$fs" "$set" "$S" "$d" >"$OUT/$v-r$rep-$fs-$set.boot" 2>&1; then rc=0; else rc=$?; fi
	echo "$(date +%T) $v r$rep $fs $set rc=$rc $(grep -h host_wall_s "$d/host.txt" 2>/dev/null) $(grep -h guest_uptime_end "$d/guest.txt" 2>/dev/null)" >>"$OUT/summary.txt"
	return $rc
}
for j in "${jobs_[@]}"; do
	# shellcheck disable=SC2086
	run1 $j &
	while [ "$(jobs -rp | wc -l)" -ge "$P" ]; do wait -n; done
done
wait
cat "$OUT/summary.txt"
! grep -qv ' rc=0 ' "$OUT/summary.txt"
