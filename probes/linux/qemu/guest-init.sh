#!/bin/bash
# /init of the probe guest (build-rootfs.sh copies it in). Runs one probe set, then
# powers off. Kernel command line: eprobe.fs=ext4|xfs eprobe.set=d2|d37|info.
#   d2   = disk/run.sh (rows D1,D2,P2; default variants)   -> out/d2/<fs>.json
#   d37  = disk/run-e1.sh (rows D3 and D7)                 -> out/d3/<fs>.json, out/d7/<fs>.json
#   b5   = disk/run.sh with the nutsdb_meta variant (B5 pilot)  -> out/b5/<fs>.json
#   l1   = disk/run.sh with the l1_commit, l1_wait, l1_ctl variants (litmus L1) -> out/l1/<fs>.json
#   b5torn = as b5 with TORN=1 (replay -torn: torn crash states too)    -> out/b5torn/<fs>.json
#   l1torn = as l1 with TORN=1                                           -> out/l1torn/<fs>.json
#   d9   = disk/run.sh with the trunc_* variants (row D9: truncate)       -> out/d9/<fs>.json
#   d10  = disk/run.sh with the spc_* variants (row D10: writes on a full fs) -> out/d10/<fs>.json
#   d17  = disk/run.sh with the clean_* variants and their controls (row D21: does a clean
#          file or dir fsync commit an unrelated name?) -> out/d17/<fs>.json
#   pe-<arm>[+<arm>...] = disk/run.sh with TORN=1 and the pe_* variants of those arms (the page-end
#          probe, disk/pageend; ROW=D3, the row it grounds) -> out/pe-<arms>/<fs>.json
#   tcpgap = net/tcpgap/run.sh (one-way-cut TCP probe; needs the NETCFG=1 kernel and NET=1 rootfs: KDIR=kernels-net ROOTFS=initramfs-net) -> out/tcpgap/summary.tsv
#   info = no probe (smoke.sh)
# Disks: /dev/vda is an empty scratch disk (formatted ext4 here; the loop images live on it).
# The console (ttyS0) gets the log; ttyS1 gets only the result, a base64 tar.gz of out/
# (without the raw dm-log-writes logs) between EPROBE-BEGIN and EPROBE-END lines.
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin HOME=/root
mount -t proc proc /proc
mount -t sysfs sysfs /sys
mount -t devtmpfs devtmpfs /dev 2>/dev/null
mkdir -p /dev/pts /dev/shm /run /tmp /scratch
mount -t tmpfs tmpfs /run
mount -t tmpfs tmpfs /tmp
# Debian's kernel (ROOTFS=initramfs-deb) has these as modules; the mangosim-e builds have them built
# in and no /lib/modules, so there is nothing to load.
if [ -d "/lib/modules/$(uname -r)" ]; then
	modprobe -a virtio_pci virtio_blk loop dm_mod dm_log_writes dm_flakey ext4 xfs || echo "EPROBE modprobe failed"
fi
arg() { tr ' ' '\n' </proc/cmdline | sed -n "s/^eprobe\.$1=//p"; }
FS=$(arg fs)
SET=$(arg set)
off() { sync; /bin/busybox poweroff -f; echo o >/proc/sysrq-trigger; sleep 60; }
# udevd, as on the VM: dmsetup synchronises with it, and its rules make /dev/mapper/<name> a
# symlink to ../dm-N, which run.sh resolves to find the device's sysfs and /proc/fs/ext4 entries.
/lib/systemd/systemd-udevd --daemon
udevadm trigger --action=add
udevadm settle
echo "EPROBE start fs=$FS set=$SET kernel=$(uname -r) uptime=$(cut -d' ' -f1 /proc/uptime) clocksource=$(cat /sys/devices/system/clocksource/clocksource0/current_clocksource)"
# run.sh does not check every read of the settings it records; an empty one fails the boot here.
envcheck() {
	local bad=0 d f
	for d in "$@"; do
		for f in "$d"/env/*; do [ -s "$f" ] || { echo "EPROBE empty setting $f"; bad=1; }; done
	done
	return $bad
}
mkfs.ext4 -q -F /dev/vda && mount /dev/vda /scratch || { echo "EPROBE no scratch disk"; off; }
O=/scratch/out
mkdir -p "$O"
cd /eprobe/mod || off
rc=2
case $SET in
d2) bash probes/linux/disk/run.sh "$FS" "$O/d2" && envcheck "$O/d2"; rc=$? ;;
d37) bash probes/linux/disk/run-e1.sh "$FS" "$O" && envcheck "$O/d3" "$O/d7"; rc=$? ;;
b5) bash probes/linux/disk/run.sh "$FS" "$O/b5" nutsdb_meta && envcheck "$O/b5"; rc=$? ;;
l1) bash probes/linux/disk/run.sh "$FS" "$O/l1" l1_commit l1_wait l1_ctl && envcheck "$O/l1"; rc=$? ;;
b5torn) TORN=1 bash probes/linux/disk/run.sh "$FS" "$O/b5torn" nutsdb_meta && envcheck "$O/b5torn"; rc=$? ;;
d9) ROW=D9 bash probes/linux/disk/run.sh "$FS" "$O/d9" trunc_down_part trunc_down_block trunc_down_fsync trunc_up_full && envcheck "$O/d9"; rc=$? ;;
d10) ROW=D10 bash probes/linux/disk/run.sh "$FS" "$O/d10" spc_overwrite spc_overwrite_multi spc_extend spc_create spc_hole spc_zerolen spc_tail spc_unaligned spc_empty spc_mkdir spc_rename_over spc_rename_new spc_rename_full spc_link spc_unlink && envcheck "$O/d10"; rc=$? ;;
d17) ROW=D21 bash probes/linux/disk/run.sh "$FS" "$O/d17" clean_file_fsync_rename clean_dir_fsync_create dirty_file_fsync_rename nofsync_rename dirty_dir_fsync_create && envcheck "$O/d17"; rc=$? ;;
l1torn) TORN=1 bash probes/linux/disk/run.sh "$FS" "$O/l1torn" l1_commit l1_wait l1_ctl && envcheck "$O/l1torn"; rc=$? ;;
pe-*)
	PEV=$(/eprobe/bin/pageend -list -arms "$(echo "${SET#pe-}" | tr + ,)") || PEV=""
	# shellcheck disable=SC2086
	[ -n "$PEV" ] && ROW=D3 TORN=1 bash probes/linux/disk/run.sh "$FS" "$O/$SET" $PEV && envcheck "$O/$SET"
	rc=$?
	;;
tcpgap) sh probes/linux/net/tcpgap/run.sh "$O/tcpgap" "${REPS:-5}"; rc=$? ;;
info) rc=0 ;;
*) echo "EPROBE unknown set '$SET'" ;;
esac
{
	echo "kernel=$(uname -r)"
	echo "uname_v=$(uname -v)"
	echo "clocksource=$(cat /sys/devices/system/clocksource/clocksource0/current_clocksource)"
	echo "guest_uptime_end=$(cut -d' ' -f1 /proc/uptime)"
	echo "rc=$rc"
	{ zcat /proc/config.gz 2>/dev/null || cat "/boot/config-$(uname -r)"; } | grep -E '^CONFIG_(DM_LOG_WRITES|DM_FLAKEY|EXT4_FS|XFS_FS|BLK_DEV_LOOP|HZ|NO_HZ_IDLE|NO_HZ_FULL)='
	dpkg-query -W -f '${Package} ${Version}\n' e2fsprogs xfsprogs dmsetup util-linux udev
	ls -l /dev/mapper/
} >"$O/guest.txt"
echo "EPROBE done rc=$rc uptime=$(cut -d' ' -f1 /proc/uptime)"
{
	echo EPROBE-BEGIN
	tar -C "$O" --exclude='*.log' --exclude='*.work.*' -czf - . | base64 -w 76
	echo EPROBE-END
} >/dev/ttyS1
off
