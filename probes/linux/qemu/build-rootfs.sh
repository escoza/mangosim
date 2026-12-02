#!/bin/bash
# Build the probe guest's initramfs (the whole root filesystem; the guest needs no disk driver
# to boot, only virtio-blk for its scratch disk).
#
#   build-rootfs.sh <scratch>        (run as root from mangosim/, needs debootstrap and go)
#
# Userspace is Debian 12 (bookworm) minbase plus e2fsprogs, xfsprogs, dmsetup, udev, busybox-static:
# the same distribution as the spot VM the 6.1 fixtures came from, so between kernels only the
# kernel changes (mke2fs 1.47.0, dmsetup 1.02.185 and xfsprogs 6.1 on both). The base is cached in
# <scratch>/rootfs/base (delete it to refresh); the probe binaries (d2, replay; CGO_ENABLED=0) and
# disk/*.sh are rebuilt from this tree every time.
# NET=1 adds iproute2, the tcpgap probe and probes/linux/net/*/*.sh, as base-net and initramfs-net.
# Output: <scratch>/rootfs/initramfs.cpio.gz (or initramfs-deb) and <scratch>/rootfs/packages-<base>.txt.
set -euo pipefail
S=$(realpath -m "${1:?scratch}")
Q=$(cd "$(dirname "$0")" && pwd)
G=$(cd "$Q/../../.." && pwd) # mangosim/
R=$S/rootfs
mkdir -p "$R"
# udev: guest-init.sh starts udevd so dmsetup's rules make /dev/mapper/<name> -> ../dm-N.
PKGS=e2fsprogs,xfsprogs,dmsetup,udev,busybox-static
# DEBKERNEL=1: also Debian 12's own cloud kernel and its modules (the spot VM's kernel binary), as
# rootfs initramfs-deb.cpio.gz and kernel <scratch>/kernels/deb-6.1; guest-init.sh modprobes.
B=base IMG=initramfs
if [ "${NET:-0}" = 1 ]; then PKGS=$PKGS,iproute2 B=base-net IMG=initramfs-net; fi
if [ "${DEBKERNEL:-0}" = 1 ]; then PKGS=$PKGS,linux-image-cloud-amd64,kmod B=base-deb IMG=initramfs-deb; fi
if [ "$(cat "$R/$B/.done" 2>/dev/null)" != "$PKGS" ]; then
	rm -rf "$R/$B"
	debootstrap --variant=minbase --include=$PKGS \
		bookworm "$R/$B" http://deb.debian.org/debian >"$R/debootstrap-$B.log" 2>&1 ||
		{ tail -20 "$R/debootstrap-$B.log" >&2; exit 1; }
	chroot "$R/$B" dpkg-query -W -f '${Package} ${Version}\n' >"$R/packages-$B.txt"
	echo "$PKGS" >"$R/$B/.done"
fi
T=$R/stage
rm -rf "$T"
cp -a "$R/$B" "$T"
rm -rf "$T"/usr/share/{doc,man,info,locale} "$T"/var/cache/apt/* "$T"/var/lib/apt/lists/* "$T/.done"
mkdir -p "$T/eprobe/bin" "$T/eprobe/mod/probes/linux/disk" "$T/usr/local/bin"
(cd "$G" && CGO_ENABLED=0 go build -trimpath -o "$T/eprobe/bin/d2" ./probes/linux/disk/d2)
(cd "$G" && CGO_ENABLED=0 go build -trimpath -o "$T/eprobe/bin/b5" ./probes/linux/disk/b5)
(cd "$G" && CGO_ENABLED=0 go build -trimpath -o "$T/eprobe/bin/l1" ./probes/linux/disk/l1)
(cd "$G" && CGO_ENABLED=0 go build -trimpath -o "$T/eprobe/bin/pageend" ./probes/linux/disk/pageend)
(cd "$G" && CGO_ENABLED=0 go build -trimpath -o "$T/eprobe/bin/replay" ./probes/linux/disk/replay)
cp "$G"/probes/linux/disk/*.sh "$T/eprobe/mod/probes/linux/disk/"
if [ "${NET:-0}" = 1 ]; then
	(cd "$G" && CGO_ENABLED=0 go build -trimpath -o "$T/eprobe/bin/tcpgap" ./probes/linux/net/tcpgap)
	mkdir -p "$T/eprobe/mod/probes/linux/net/tcpgap"
	cp "$G"/probes/linux/net/tcpgap/*.sh "$T/eprobe/mod/probes/linux/net/tcpgap/"
fi
install -m 755 "$Q/guest-init.sh" "$T/init"
# run.sh runs `sudo X` (the guest is root already) and `go build -o OUT ./probes/linux/disk/NAME`
# (the guest has no Go: copy the prebuilt binary instead).
printf '#!/bin/sh\nexec "$@"\n' >"$T/usr/local/bin/sudo"
cat >"$T/usr/local/bin/go" <<'EOF'
#!/bin/sh
[ "$1" = build ] && [ "$2" = -o ] && [ $# = 4 ] || { echo "guest go shim: only 'go build -o OUT ./pkg'" >&2; exit 2; }
exec cp "/eprobe/bin/$(basename "$4")" "$3"
EOF
chmod 755 "$T/usr/local/bin/sudo" "$T/usr/local/bin/go"
(cd "$T" && find . -print0 | cpio --null -o -H newc --quiet | gzip -1) >"$R/$IMG.cpio.gz.part"
mv "$R/$IMG.cpio.gz.part" "$R/$IMG.cpio.gz"
if [ "${DEBKERNEL:-0}" = 1 ]; then
	mkdir -p "$S/kernels/deb-6.1"
	cp "$T"/boot/vmlinuz-* "$S/kernels/deb-6.1/bzImage"
	basename "$T"/boot/vmlinuz-* >"$S/kernels/deb-6.1/release"
fi
rm -rf "$T"
echo "build-rootfs: $R/initramfs.cpio.gz $(du -h "$R/$IMG.cpio.gz" | cut -f1)" >&2
