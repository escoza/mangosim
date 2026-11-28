#!/bin/bash
# Build the E-campaign rosedb guest for wasip1 (rosedb is unpatched: the seam is the disk).
#
#   ./build.sh [out.wasm]   -> rosedb.wasm (default)
set -euo pipefail
cd "$(dirname "$0")"
GO=${GO:-$(command -v go)}
out=${1:-rosedb.wasm}
GOOS=wasip1 GOARCH=wasm $GO build -trimpath -buildvcs=false -o "$out" ./guest
echo "built $out sha256 $(sha256sum "$out" | cut -c1-16)" >&2
