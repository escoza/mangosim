#!/bin/bash
# Build the E-campaign nutsdb guest for wasip1 (nutsdb is unpatched: the seam is the disk).
#
#   ./build.sh [out.wasm]   -> nutsdb.wasm (default)
set -euo pipefail
cd "$(dirname "$0")"
GO=${GO:-$(command -v go)}
out=${1:-nutsdb.wasm}
GOOS=wasip1 GOARCH=wasm $GO build -trimpath -buildvcs=false -o "$out" ./guest
echo "built $out sha256 $(sha256sum "$out" | cut -c1-16)" >&2
