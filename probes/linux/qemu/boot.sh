#!/bin/bash
# Boot one kernel under QEMU TCG (no KVM) as user nobody and run one probe set in it.
#
#   boot.sh <version> <ext4|xfs> <d2|d37> <scratch> <outdir>
#
# Needs <scratch>/${KDIR:-kernels}/<version>/bzImage (build-kernel.sh; KDIR=kernels-net for NETCFG=1 builds) and <scratch>/rootfs/initramfs.cpio.gz
# (build-rootfs.sh). The guest gets an empty 8 GiB sparse scratch disk, 2 vCPUs and 2 GiB. Its
# result (see guest-init.sh) is unpacked into <outdir>, plus host.txt: the host's wall-clock
# seconds for the whole boot next to the guest's uptime at the end (the guest's kernel timers run
# on its own clock; the two staying close shows TCG did not stretch guest time).
# Root only to chown the run directory; QEMU itself runs as nobody. MEM (MiB) and TMO override.
set -euo pipefail
V=${1:?version}
FS=${2:?fs}
SET=${3:?set}
S=$(realpath -m "${4:?scratch}")
OUT=$(realpath -m "${5:?outdir}")
K=$S/${KDIR:-kernels}/$V/bzImage
# ROOTFS=initramfs-deb with version deb-6.1 boots Debian 12's kernel (build-rootfs.sh DEBKERNEL=1).
I=$S/rootfs/${ROOTFS:-initramfs}.cpio.gz
[ -s "$K" ] && [ -s "$I" ] || { echo "boot: missing $K or $I" >&2; exit 2; }
mkdir -p "$S/runs" "$OUT"
RUN=$(mktemp -d "$S/runs/$V-$FS-$SET.XXXXXX")
trap 'cp "$RUN/console.log" "$OUT/console.log" 2>/dev/null; rm -rf "$RUN"' EXIT
truncate -s 8G "$RUN/scratch.img"
cp "$K" "$I" "$RUN/"
: >"$RUN/console.log"
: >"$RUN/data.log"
chown nobody:nogroup "$RUN"/*
# /root is 0700, so nobody cannot walk to $RUN: root opens the files and QEMU reopens them as
# /dev/fd/N (a /proc magic link checks only the file's own permissions, which nobody owns).
t0=$(date +%s.%N)
set +e
setpriv --reuid=nobody --regid=nogroup --clear-groups -- \
	timeout "${TMO:-3h}" qemu-system-x86_64 -accel tcg,thread=multi -cpu max -smp 2 -m "${MEM:-2048}" \
	-display none -monitor none -no-reboot \
	-kernel /dev/fd/3 -initrd /dev/fd/4 \
	-append "console=ttyS0 panic=1 eprobe.fs=$FS eprobe.set=$SET" \
	-drive "file=/dev/fd/5,format=raw,if=virtio,cache=unsafe" \
	-serial file:/dev/fd/6 -serial file:/dev/fd/7 \
	3<"$RUN/bzImage" 4<"$RUN/$(basename "$I")" 5<>"$RUN/scratch.img" 6>>"$RUN/console.log" 7>>"$RUN/data.log" \
	>"$RUN/qemu.out" 2>&1
qrc=$?
set -e
t1=$(date +%s.%N)
# The guest tty turns \n into \r\n.
tr -d '\r' <"$RUN/data.log" | sed -n '/^EPROBE-BEGIN$/,/^EPROBE-END$/p' | sed '1d;$d' | base64 -d | tar -xz -C "$OUT" ||
	{ echo "boot: no result from guest (qemu rc=$qrc); qemu and console tail:" >&2; cat "$RUN/qemu.out" >&2; tail -30 "$RUN/console.log" >&2; exit 1; }
{
	echo "qemu=$(qemu-system-x86_64 --version | head -1)"
	echo "qemu_rc=$qrc"
	echo "host_wall_s=$(echo "$t1 - $t0" | bc)"
	echo "host_kernel=$(uname -r)"
	echo "bzImage_sha256=$(sha256sum "$K" | cut -d' ' -f1)"
	echo "initramfs_sha256=$(sha256sum "$I" | cut -d' ' -f1)"
} >"$OUT/host.txt"
grc=$(sed -n 's/^rc=//p' "$OUT/guest.txt")
echo "boot: $V $FS $SET guest rc=$grc qemu rc=$qrc -> $OUT" >&2
[ "$grc" = 0 ]
