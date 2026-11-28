#!/bin/bash
# Build every kernel in kernels.txt (or the versions given) with build-kernel.sh.
#   build-all.sh <scratch> [version...]
set -euo pipefail
S=${1:?scratch}
shift
Q=$(cd "$(dirname "$0")" && pwd)
VS=${*:-$(awk '!/^#/ && NF {print $1}' "$Q/kernels.txt")}
for v in $VS; do
	echo "== build $v $(date +%T)" >&2
	bash "$Q/build-kernel.sh" "$v" "$S"
done
