#!/bin/bash
# Fetch, verify and build one kernel.org kernel for the QEMU disk probes.
#
#   build-kernel.sh <version> <scratch>
#
# <version> must be listed in kernels.txt (pinned sha256). The tarball is fetched from
# cdn.kernel.org into <scratch>/dl/, checked against the pinned sha256 AND the line for it in
# kernel.org's sha256sums.asc (both must agree), unpacked to <scratch>/src/linux-<version>, and
# built from x86_64 defconfig plus config.fragment (merge_config.sh, olddefconfig; every CONFIG_X=v
# line of the fragment must survive, checked). Output: <scratch>/kernels/<version>/{bzImage,config,
# release,fragment.sha256}. Idempotent: a finished build of the same config.fragment is not
# rebuilt; a build of another fragment is. JOBS (default 12) is make -j.
# NETCFG=1 also merges config-net.fragment (veth, netns, netem) and writes <scratch>/kernels-net/<version>/.
set -euo pipefail
V=${1:?version}
S=$(realpath -m "${2:?scratch}")
Q=$(cd "$(dirname "$0")" && pwd)
J=${JOBS:-12}
OUT=$S/kernels/$V
FRAGS=("$Q/config.fragment")
if [ "${NETCFG:-0}" = 1 ]; then OUT=$S/kernels-net/$V FRAGS+=("$Q/config-net.fragment"); fi
FRAG=$(cat "${FRAGS[@]}" | sha256sum | cut -d' ' -f1)
if [ -s "$OUT/bzImage" ] && [ "$(cat "$OUT/fragment.sha256" 2>/dev/null)" = "$FRAG" ]; then
	echo "build-kernel: $V already built in $OUT" >&2
	exit 0
fi
rm -f "$OUT/bzImage" "$OUT/fragment.sha256"
PIN=$(awk -v v="$V" '$1 == v {print $2}' "$Q/kernels.txt")
[ -n "$PIN" ] || { echo "build-kernel: $V not in kernels.txt" >&2; exit 2; }
MAJ=${V%%.*}
TB=linux-$V.tar.xz
mkdir -p "$S/dl" "$S/src" "$OUT"
cd "$S/dl"
if [ ! -s "$TB" ]; then
	curl -sSfL -o "$TB.part" "https://cdn.kernel.org/pub/linux/kernel/v$MAJ.x/$TB"
	mv "$TB.part" "$TB"
fi
curl -sSfL -o "sha256sums-v$MAJ.asc" "https://cdn.kernel.org/pub/linux/kernel/v$MAJ.x/sha256sums.asc"
ORG=$(awk -v f="$TB" '$2 == f {print $1}' "sha256sums-v$MAJ.asc")
GOT=$(sha256sum "$TB" | cut -d' ' -f1)
echo "build-kernel: $TB sha256 got=$GOT pinned=$PIN kernel.org=$ORG" >&2
[ "$GOT" = "$PIN" ] && [ "$GOT" = "$ORG" ] || { echo "build-kernel: sha256 mismatch, refusing" >&2; exit 1; }
SRC=$S/src/linux-$V
if [ ! -f "$SRC/Makefile" ]; then
	rm -rf "$SRC"
	tar -C "$S/src" -xJf "$TB"
fi
cd "$SRC"
make -s ARCH=x86_64 defconfig
scripts/kconfig/merge_config.sh -m .config "${FRAGS[@]}" >/dev/null
make -s ARCH=x86_64 olddefconfig
bad=0
while read -r line; do
	case $line in CONFIG_*=*) grep -qx "$line" .config || { echo "build-kernel: $line lost after olddefconfig" >&2; bad=1; } ;; esac
done < <(cat "${FRAGS[@]}")
[ $bad = 0 ] || exit 1
make -s ARCH=x86_64 -j"$J" bzImage
cp arch/x86/boot/bzImage "$OUT/bzImage.part"
cp .config "$OUT/config"
make -s ARCH=x86_64 kernelrelease >"$OUT/release"
mv "$OUT/bzImage.part" "$OUT/bzImage"
echo "$FRAG" >"$OUT/fragment.sha256"
echo "build-kernel: $V -> $OUT ($(cat "$OUT/release"))" >&2
