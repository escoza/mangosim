#!/bin/bash
# Run arms of the pebble adapter through TestArm, one after the other:
#
#   bash adapters/pebble/arms.sh J ARM:A:B [ARM:A:B ...]
#
# Prints every SEED line to arms-<ARM>.log in the current directory and the
# ARM total line to stdout. Exits with the first nonzero go test status.
set -u
cd "$(dirname "$0")" || exit 2
j=$1
shift
rc=0
for spec in "$@"; do
  IFS=: read -r name a b <<< "$spec"
  PEBBLE_ARM=$name PEBBLE_SEEDS=$a:$b PEBBLE_J=$j go test -count=1 -timeout 30m -run '^TestArm$' -v . > "arms-$name-$a-$b.log" 2>&1
  r=$?
  grep '^ARM ' "arms-$name-$a-$b.log" || tail -5 "arms-$name-$a-$b.log"
  [ "$rc" -eq 0 ] && rc=$r
done
exit "$rc"
