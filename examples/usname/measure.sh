#!/usr/bin/env bash
# measure.sh runs this package natively and under `mangosim exec` on a seed
# range, once with the defaults (the exec disk-call latencies, 2us each) and
# once with each clock or latency setting alone — alone means the other
# latencies are 0, since MANGOSIM_WRITE_LAT and MANGOSIM_OP_LAT default on —
# and prints one line per (setting, test): the roll-up over the seeds, the
# failing seeds, the wall time of the test's runs (the sum over its seeds,
# from report.json) and the virtual clock at the run's end. From gosim2/,
# with the host built:
#
#   go build -o /tmp/mangosim ./cmd/mangosim
#   examples/usname/measure.sh /tmp/mangosim "$PWD/mangosim-out/usname" [seeds]
#
# The second argument is the MANGOSIM_OUT root of the exec runs: absolute, and
# under a mangosim-out directory, as `mangosim exec` requires. The native run
# comes first. The go test output of each setting is kept at <out>/<setting>.log
# and its reports under <out>/<setting>/.
set -eu

M=$1
out=$2
seeds=${3:-1:20}

case $out in /*) ;; *) echo "measure.sh: <out> must be absolute: $out" >&2; exit 2 ;; esac
mkdir -p "$out"
export PATH="$(cd "$(dirname "$M")" && pwd):$PATH"
eval "$(mangosim env)"
pkg=./examples/usname

# report <setting>: one line per test of the setting's report.json.
report() {
	python3 - "$out/$1/go.escoza.com/mangosim/examples/usname/report.json" "$1" <<'EOF'
import json, sys
rep = json.load(open(sys.argv[1]))
for t in rep["tests"]:
    wall = sum(s["wall_ns"] for s in t["seeds"]) / 1e9
    failing = ",".join(str(s) for s in t.get("failing_seeds", [])) or "-"
    virt = max(s["virtual_ns"] for s in t["seeds"]) / 1e6
    first = next((s for s in t["seeds"] if s["class"] not in ("pass",)), None)
    why = (first.get("reason") or "")[:70] if first else ""
    print(f"{sys.argv[2]:>34}  {t['name']:<22} {t['rollup']:<12} failing [{failing}]  runs {wall:.2f}s  virtual end {virt:.3f}ms  {why}")
EOF
}

echo "native: env -u GOOS -u GOARCH -u GOFLAGS go test -count=1 -run '^TestUsNames' $pkg"
env -u GOOS -u GOARCH -u GOFLAGS go test -count=1 -run '^TestUsNames' "$pkg" | tee "$out/native.log"

# latoff are the two exec defaults, off: every row but the defaults runs on
# top of them, so one setting is alone.
latoff=(MANGOSIM_WRITE_LAT=0 MANGOSIM_OP_LAT=0)
for setting in "defaults|" "nolat|MANGOSIM_WRITE_LAT=0 MANGOSIM_OP_LAT=0" \
	"step50|MANGOSIM_CLOCK_STEP=50ns" "step500|MANGOSIM_CLOCK_STEP=500ns" "step1us|MANGOSIM_CLOCK_STEP=1us" \
	"charge1us|MANGOSIM_CLOCK_CHARGE=1us" "charge20us|MANGOSIM_CLOCK_CHARGE=20us" \
	"wlat1us|MANGOSIM_WRITE_LAT=1us" "wlat2us|MANGOSIM_WRITE_LAT=2us" "wlat10us|MANGOSIM_WRITE_LAT=10us" \
	"oplat1us|MANGOSIM_OP_LAT=1us" "oplat2us|MANGOSIM_OP_LAT=2us" "oplat10us|MANGOSIM_OP_LAT=10us"; do
	label=${setting%%|*}
	assign=${setting#*|}
	if [ -n "$assign" ]; then
		echo "== $label: MANGOSIM_SEEDS=$seeds ${latoff[*]} $assign go test -count=1 -exec 'mangosim exec' -run '^TestUsNames' $pkg"
	else
		echo "== $label: MANGOSIM_SEEDS=$seeds go test -count=1 -exec 'mangosim exec' -run '^TestUsNames' $pkg"
	fi
	start=$(date +%s.%N)
	rc=0
	if [ -n "$assign" ]; then
		env ${latoff[@]+"${latoff[@]}"} $assign MANGOSIM_SEEDS="$seeds" MANGOSIM_OUT="$out/$label" \
			go test -count=1 -exec 'mangosim exec' -run '^TestUsNames' "$pkg" >"$out/$label.log" 2>&1 || rc=$?
	else
		env MANGOSIM_SEEDS="$seeds" MANGOSIM_OUT="$out/$label" \
			go test -count=1 -exec 'mangosim exec' -run '^TestUsNames' "$pkg" >"$out/$label.log" 2>&1 || rc=$?
	fi
	end=$(date +%s.%N)
	grep -E '^(ok|FAIL|---)' "$out/$label.log" | tail -n 3
	echo "go test rc=$rc wall $(echo "$end $start" | awk '{printf "%.2f", $1-$2}')s"
	report "$label"
	# the collisions: how many runs (test, seed) first met a taken name at file k, per write size
	sed -nE 's/.*file ([0-9]+): create .*; ([0-9]+)-byte writes\).*/file \1 \2-byte/p' "$out/$label.log" | sort | uniq -c | sort -rn | sed 's/^/     collisions: /'
done
