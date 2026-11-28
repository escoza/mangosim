#!/usr/bin/env bash
# Builds everything the P3 measurements run, into DIR (default ./p3art), so
# they can be built on one machine and timed on another (SPEC.md):
#   mangosim, fastbench, guest-native        host tools and the native kv guest
#   kv-{off,on}.wasm, raft-{off,on}.wasm  the bench guests without/with the overlay
#   tg-{off,on,all}.wasm, tg-native       fastpath/testguest (all: every call to the host)
#   cg-{off,on}.wasm, cg-native           fastpath/fastbench/callguest
set -euo pipefail
cd "$(dirname "$0")/../.."
d=$(mkdir -p "${1:-p3art}" && cd "${1:-p3art}" && pwd)
gb() { GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false "$@"; }
go build -o "$d/mangosim" ./cmd/mangosim
go build -o "$d/fastbench" ./fastpath/fastbench
go build -trimpath -buildvcs=false -o "$d/guest-native" ./guest
go build -trimpath -buildvcs=false -o "$d/tg-native" ./fastpath/testguest
go build -trimpath -buildvcs=false -o "$d/cg-native" ./fastpath/fastbench/callguest
gb -o "$d/kv-off.wasm" ./guest
gb -modfile=targets/raft/modfiles/raft-4c8f61a.mod -o "$d/raft-off.wasm" ./raftguest
gb -o "$d/tg-off.wasm" ./fastpath/testguest
gb -o "$d/cg-off.wasm" ./fastpath/fastbench/callguest
"$d/mangosim" build -o "$d/kv-on.wasm" ./guest
"$d/mangosim" build -o "$d/raft-on.wasm" -modfile=targets/raft/modfiles/raft-4c8f61a.mod ./raftguest
"$d/mangosim" build -o "$d/tg-on.wasm" ./fastpath/testguest
"$d/mangosim" build -o "$d/cg-on.wasm" ./fastpath/fastbench/callguest
# every call to the host: the overlay with hostMin = 1
"$d/mangosim" build -overlay "$d/ov1" | tee "$d/ov1.txt"
sed -i 's/^const hostMin = 64$/const hostMin = 1/' "$d"/ov1/files/hash/crc32/crc32_otherarch.go "$d"/ov1/files/crypto/internal/fips140/sha256/sha256block_noasm.go
grep -q 'const hostMin = 1$' "$d"/ov1/files/hash/crc32/crc32_otherarch.go
env $(sed -E 's/ GOOS=wasip1.*//; /^GOOS=/d' "$d/ov1.txt") GOOS=wasip1 GOARCH=wasm \
  "$(sed -E 's/.*GOARCH=wasm ([^ ]+) build.*/\1/' "$d/ov1.txt")" build -trimpath -buildvcs=false -overlay="$d/ov1/overlay.json" -o "$d/tg-all.wasm" ./fastpath/testguest
ls -l "$d"
