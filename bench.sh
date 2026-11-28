#!/usr/bin/env bash
# Slowdown: native Go (3 OS processes on loopback) vs the same code as
# wasip1 under the deterministic host. Usage: ./bench.sh [requests]
set -euo pipefail
GO=${GO:-go}
N=${1:-2000}
here=$(cd "$(dirname "$0")" && pwd)
out=$(mktemp -d)
trap 'kill $(jobs -p) 2>/dev/null || true; rm -rf "$out"' EXIT
cd "$here"
GOOS=wasip1 GOARCH=wasm $GO build -trimpath -buildvcs=false -o "$out/guest.wasm" ./guest
$GO build -o "$out/guest-native" ./guest
$GO build -o "$out/mangosim" ./cmd/mangosim
$GO version

echo "== CPU (sha256 200x1MiB, 2M map ops, 50k json.Marshal), single node"
"$out/guest-native" -mode cpu | sed "s/^/native: /"
GOMAXPROCS=1 "$out/guest-native" -mode cpu | sed "s/^/native GOMAXPROCS=1: /"
"$out/mangosim" -wasm "$out/guest.wasm" -mode cpu -wallclock -trace "$out/cpu.txt" | sed 's/^/sim: /'
grep -h "CPU" "$out/cpu.txt" | sed 's/^/sim (wallclock-leak, wazero): /'

echo "== HTTP: n1 does $N sequential GETs to n0 (keep-alive)"
"$out/guest-native" -id 0 -mode bench >/dev/null &
"$out/guest-native" -id 2 -mode bench >/dev/null &
sleep 0.5
"$out/guest-native" -id 1 -mode bench -bench "$N" -exit | sed 's/^/native: /'
GOMAXPROCS=1 "$out/guest-native" -id 1 -mode bench -bench "$N" -exit | sed 's/^/native GOMAXPROCS=1 client: /'
kill $(jobs -p) 2>/dev/null || true
for n in 0 "$N"; do
  "$out/mangosim" -wasm "$out/guest.wasm" -mode bench -bench "$n" -stop 1000s -args "-exit" | sed "s/^/sim bench=$n: /"
done
