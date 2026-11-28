#!/bin/bash
# Build the memberlist guest for wasip1 through `mangosim build`, which applies the
# compat overlay for github.com/hashicorp/go-sockaddr (GetPrivateIP answered from
# the simulated interface). A plain `go build` for wasip1 does not apply it.
#
#   ./build.sh [out.wasm]   -> memberlist.wasm (default)
set -euo pipefail
cd "$(dirname "$0")"
out=${1:-memberlist.wasm}
GO=${GO:-$(command -v go)}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
(cd ../.. && $GO build -o "$tmp/mangosim" ./cmd/mangosim)
"$tmp/mangosim" build -o "$out" ./guest
echo "built $out sha256 $(sha256sum "$out" | cut -c1-16)" >&2
