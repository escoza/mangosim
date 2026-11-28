#!/bin/bash
# Build the badger guest for wasip1 with `mangosim build`, which applies the
# ristretto/v2 compat entry (badger's z mmap goes to the host mapping registry);
# a plain `go build` guest cannot open a database (mmap returns ENOSYS).
#
#   ./build.sh [out.wasm]   -> badger.wasm (default)
set -euo pipefail
cd "$(dirname "$0")"
out=${1:-badger.wasm}
GO=${GO:-$(command -v go)}
BIN=$(mktemp -d)
trap 'rm -rf "$BIN"' EXIT
( cd ../.. && "$GO" build -o "$BIN/mangosim" ./cmd/mangosim )
"$BIN/mangosim" build -o "$out" ./guest
echo "built $out sha256 $(sha256sum "$out" | cut -c1-16)" >&2
