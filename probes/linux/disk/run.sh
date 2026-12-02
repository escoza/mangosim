#!/bin/bash
# Real-Linux disk probes for grounding rows D1, D2, P2, D3, D7 (docs/grounding.md).
#
#   [ROW=D3] run.sh <ext4|xfs> <outdir> [variants...]
#
# ROW is the fixture's row list (default D1,D2,P2, the default variants'). The
# append_nofsync variant (D3) is replayed at every flush too (replay -flushes).
# TORN=1 also replays, for the nutsdb_meta, l1_* and pe_* variants, every torn crash state of each
# mark (replay -torn: the writes in flight at the mark applied in any subset, built by cp +
# apply + loop mount); the plain states are unchanged.
#
# For each variant: fresh sparse image + mkfs, a copy as the pristine base,
# dm-log-writes over a loop device on the working image, mount, run ./d2 (which
# marks the log at 0,1,5,10,30,45 s), unmount, then ./replay builds the crash
# states per mark and mounts each. Needs root (sudo), loop, dm_log_writes and
# mkfs.<fs>. Everything created is torn down on exit (trap), even on failure.
# Output: <outdir>/<variant>.raw (PROBE lines) and <outdir>/<fs>.json (fixture).
# Every setting the timings depend on (probe.RequiredEnv) is read while the
# filesystem is mounted, per variant, into <outdir>/env.<variant>/; they must be
# identical across variants, and <outdir>/env/ is what the fixture records.
FS=${1:?fs}
OUT=$(realpath -m "${2:?outdir}") || exit 1
cd "$(dirname "$0")/../../.." || exit 1
shift 2
VARIANTS=${*:-newfile_fsync newfile_nofsync newfile_bothfsync newdir_fsync newdir_nofsync}
ROW=${ROW:-D1,D2,P2}
S=sudo
SZ_MB=512
W=$(mktemp -d "${OUT%/}.work.XXXXXX") || exit 1
mkdir -p "$OUT" && rm -rf "$OUT/env" || exit 1
LOOPD="" LOOPL="" DM=""

cleanup() {
	$S /bin/umount -l "$W/live" 2>/dev/null
	[ -n "$DM" ] && $S /sbin/dmsetup remove --retry "$DM" 2>/dev/null
	[ -n "$LOOPD" ] && $S /sbin/losetup -d "$LOOPD" 2>/dev/null
	[ -n "$LOOPL" ] && $S /sbin/losetup -d "$LOOPL" 2>/dev/null
	LOOPD="" LOOPL="" DM=""
}
trap 'cleanup; $S rm -rf "$W"' EXIT

go build -o "$W/d2" ./probes/linux/disk/d2 || exit 1
go build -o "$W/replay" ./probes/linux/disk/replay || exit 1
go build -o "$W/b5" ./probes/linux/disk/b5 || exit 1
go build -o "$W/l1" ./probes/linux/disk/l1 || exit 1
go build -o "$W/pageend" ./probes/linux/disk/pageend || exit 1

case $FS in
ext4) MKFS="mkfs.ext4 -q -F -E lazy_itable_init=0,lazy_journal_init=0" ;;
xfs) MKFS="mkfs.xfs -q -f" ;;
*) echo "unknown fs $FS" >&2; exit 1 ;;
esac
rc=0
for v in $VARIANTS; do
	echo "== $FS $v $(date +%T)" >&2
	rm -f "$W/base.img" "$W/work.img" "$W/log.img"
	truncate -s ${SZ_MB}M "$W/base.img" || { rc=1; break; }
	$S /sbin/$MKFS "$W/base.img" >&2 || { rc=1; break; }
	cp --sparse=always "$W/base.img" "$W/work.img" || { rc=1; break; }
	truncate -s 1G "$W/log.img"
	LOOPD=$($S /sbin/losetup -f --show "$W/work.img") || { rc=1; break; }
	LOOPL=$($S /sbin/losetup -f --show "$W/log.img") || { rc=1; break; }
	DM=lw$$
	SECT=$((SZ_MB * 2048))
	$S /sbin/dmsetup create "$DM" --table "0 $SECT log-writes $LOOPD $LOOPL" || { rc=1; break; }
	mkdir -p "$W/live"
	$S /bin/mount -t "$FS" "/dev/mapper/$DM" "$W/live" || { rc=1; break; }
	MOUNTLINE=$(grep " $W/live " /proc/mounts)
	[ -n "$MOUNTLINE" ] || { echo "mount of $W/live not in /proc/mounts" >&2; rc=1; break; }
	echo "$MOUNTLINE" | cut -d' ' -f4 >"$W/mountopts"
	E="$OUT/env.$v"
	rm -rf "$E"; mkdir -p "$E"
	DMDEV=$(basename "$(readlink -f "/dev/mapper/$DM")")
	echo "$MOUNTLINE" >"$E/proc_mounts"
	uname -v >"$E/uname_v"
	# Timer config (HZ, NO_HZ_*): a 30 s kernel timer is rounded to the timer wheel's granularity,
	# 2 s at HZ=250, so it decides which side of a mark the timer fires on.
	KCFG=$({ zcat /proc/config.gz 2>/dev/null || cat "/boot/config-$(uname -r)" "/lib/modules/$(uname -r)/config" 2>/dev/null; } | grep -E '^CONFIG_(HZ|NO_HZ_IDLE|NO_HZ_FULL)=')
	echo "$KCFG" | sed -n 's/^CONFIG_HZ=//p' | head -1 >"$E/kernel.hz"
	if echo "$KCFG" | grep -q "^CONFIG_NO_HZ_FULL=y"; then echo full; elif echo "$KCFG" | grep -q "^CONFIG_NO_HZ_IDLE=y"; then echo idle; elif [ -n "$KCFG" ]; then echo periodic; fi >"$E/kernel.no_hz"
	for k in dirty_expire_centisecs dirty_writeback_centisecs dirty_ratio dirty_background_ratio dirty_bytes dirty_background_bytes; do
		cat "/proc/sys/vm/$k" >"$E/vm.$k"
	done
	cat "/sys/block/$DMDEV/queue/write_cache" >"$E/write_cache.dm"
	cat "/sys/block/$DMDEV/queue/fua" >"$E/fua.dm"
	cat "/sys/block/$(basename "$LOOPD")/queue/write_cache" >"$E/write_cache.data_loop"
	cat "/sys/block/$(basename "$LOOPL")/queue/write_cache" >"$E/write_cache.log_loop"
	case $FS in
	ext4)
		cat "/proc/fs/ext4/$DMDEV/options" >"$E/ext4_options" || { rc=1; break; }
		$S /sbin/dumpe2fs -h "$W/base.img" 2>/dev/null | grep -Ev '^(Filesystem (UUID|created)|Last |Mount count|Lifetime writes|Directory Hash Seed|Journal (checksum|sequence)|Checksum)' >"$E/dumpe2fs_h"
		;;
	xfs)
		cat /proc/sys/fs/xfs/xfssyncd_centisecs >"$E/fs.xfs.xfssyncd_centisecs" || { rc=1; break; }
		$S xfs_info "$W/live" >"$E/xfs_info" || { rc=1; break; }
		;;
	esac
	sed -i "s|$W|<work>|g; s|/dev/mapper/$DM|/dev/mapper/<lw>|g" "$E/proc_mounts" "$E"/xfs_info 2>/dev/null
	if [ -d "$OUT/env" ]; then
		diff -r -x dumpe2fs_h "$OUT/env" "$E" >&2 || { echo "settings changed between variants" >&2; rc=1; break; }
	else
		cp -r "$E" "$OUT/env"
	fi
	PROBE=d2
	[ "$v" = nutsdb_meta ] && PROBE=b5 # the B5 pilot litmus
	case $v in l1_*) PROBE=l1 ;; pe_*) PROBE=pageend ;; esac # litmus L1; the page-end probe
	$S "$W/$PROBE" -dir "$W/live" -variant "$v" -markcmd "/sbin/dmsetup message $DM 0 mark %s" >"$OUT/$v.d2" || { rc=1; cat "$OUT/$v.d2" >&2; break; }
	$S /bin/umount "$W/live" || { rc=1; break; }
	# Drain the log writer so the super block's entry count is final, then copy the log.
	$S /sbin/dmsetup remove --retry "$DM" || { rc=1; break; }
	DM=""
	$S /sbin/losetup -d "$LOOPD"; LOOPD=""
	$S /sbin/losetup -d "$LOOPL"; LOOPL=""
	$S cp --sparse=always "$W/log.img" "$OUT/$v.log"
	RF=""
	case $v in append* | nutsdb_meta | l1_* | pe_*) RF=-flushes ;; esac
	if [ "${TORN:-}" = 1 ]; then case $v in nutsdb_meta | l1_* | pe_*) RF="$RF -torn" ;; esac; fi
	$S "$W/replay" run -log "$W/log.img" -base "$W/base.img" -work "$W/rw" -fs "$FS" -variant "$v" $RF >"$OUT/$v.replay" || { rc=1; cat "$OUT/$v.replay" >&2; break; }
	cat "$OUT/$v.d2" "$OUT/$v.replay" >"$OUT/$v.raw"
done
if [ $rc = 0 ]; then
	MKFSLINE="$MKFS <${SZ_MB}M image>"
	TOOLS="$(/sbin/mkfs.$FS -V 2>&1 | head -1); $($S /sbin/dmsetup --version 2>&1 | head -1 | tr -s ' ')"
	# shellcheck disable=SC2086
	"$W/replay" assemble -row "$ROW" -fs "$FS" -kernel "$(uname -r)" -mkfs "$MKFSLINE" -mount "$(cat "$W/mountopts")" -env "$OUT/env" -tool "$TOOLS" $(for v in $VARIANTS; do echo "$OUT/$v.raw"; done) >"$OUT/$FS.json" || rc=1
fi
exit $rc
