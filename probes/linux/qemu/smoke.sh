#!/bin/bash
# Plumbing check: build the rootfs, boot <version> with the info set (no probe), show what came back.
#   smoke.sh <scratch> <version>
set -euo pipefail
S=${1:?scratch}
V=${2:?version}
Q=$(cd "$(dirname "$0")" && pwd)
bash "$Q/build-rootfs.sh" "$S"
O=$S/smoke/$V
rm -rf "$O"
TMO=15m bash "$Q/boot.sh" "$V" ext4 info "$S" "$O"
cat "$O/guest.txt" "$O/host.txt"
