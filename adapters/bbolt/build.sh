#!/bin/bash
# Build the bbolt guest for wasip1 through `mangosim build`, which applies the
# compat overlay for go.etcd.io/bbolt (mmap and flock on the host mapping
# registry). A plain `go build` for wasip1 does not apply it and fails.
#
#   ./build.sh [out.wasm]   -> bbolt.wasm (default)
set -euo pipefail
cd "$(dirname "$0")"
out=${1:-bbolt.wasm}
GO=${GO:-$(command -v go)}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
(cd ../.. && $GO build -o "$tmp/mangosim" ./cmd/mangosim)
"$tmp/mangosim" build -o "$out" ./guest
echo "built $out sha256 $(sha256sum "$out" | cut -c1-16)" >&2
