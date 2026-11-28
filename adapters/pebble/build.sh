#!/bin/bash
# Build the pebble guest for wasip1 through `mangosim build`, which applies the
# compat entries for github.com/cockroachdb/pebble/v2 v2.1.7 (vfs has no
# wasip1 default FS upstream; rawalloc) and prometheus/procfs v0.10.1
# (compat/X7.md). A plain `go build` for wasip1 does not apply them and fails.
#
#   ./build.sh [out.wasm]   -> pebble.wasm (default)
set -euo pipefail
cd "$(dirname "$0")"
out=${1:-pebble.wasm}
GO=${GO:-$(command -v go)}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
(cd ../.. && $GO build -o "$tmp/mangosim" ./cmd/mangosim)
"$tmp/mangosim" build -o "$out" ./guest
echo "built $out sha256 $(sha256sum "$out" | cut -c1-16)" >&2
