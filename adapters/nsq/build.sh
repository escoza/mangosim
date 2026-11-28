#!/bin/bash
# Build the nsq guest for wasip1 with `mangosim build` (the default std overlays
# include the syscall set that supplies Flock, which nsqd's data-dir lock
# needs; a plain `go build` guest has no syscall.Flock under wasip1).
#
#   ./build.sh [out.wasm]   -> nsq.wasm (default)
set -euo pipefail
cd "$(dirname "$0")"
out=${1:-nsq.wasm}
GO=${GO:-$(command -v go)}
BIN=$(mktemp -d)
trap 'rm -rf "$BIN"' EXIT
( cd ../.. && "$GO" build -o "$BIN/mangosim" ./cmd/mangosim )
"$BIN/mangosim" build -o "$out" ./guest
echo "built $out sha256 $(sha256sum "$out" | cut -c1-16)" >&2
