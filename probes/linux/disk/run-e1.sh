#!/bin/bash
# E1 wrapper: the D3 and D7 probes on one filesystem, one fixture per row.
#   run-e1.sh <ext4|xfs> <outdir>
# Output: <outdir>/d3/<fs>.json and <outdir>/d7/<fs>.json. Exits with the first failing rc.
FS=${1:?fs}
OUT=${2:?outdir}
D=$(dirname "$0")
mkdir -p "$OUT" || exit 1
ROW=D3 bash "$D/run.sh" "$FS" "$OUT/d3" append_nofsync || exit $?
ROW=D7 bash "$D/run.sh" "$FS" "$OUT/d7" renameover_nofsync
exit $?
