#!/bin/bash
# Copy run-kernel.sh's fixtures into testdata/<version>/r<N>/ under the VM fixtures' names, and
# print each boot's guest-vs-host clock line (guest uptime at the end vs host wall seconds of the
# boot) and the guest's kernel timer config.
#   collect.sh <run-kernel outdir> [testdata dir, default ../testdata]
set -euo pipefail
O=${1:?outdir}
TD=${2:-$(cd "$(dirname "$0")/.." && pwd)/testdata}
for vd in "$O"/*/; do
	v=$(basename "$vd")
	for rd in "$vd"r*/; do
		r=$(basename "$rd")
		for fs in ext4 xfs; do
			for pair in d2/d2 d37/d3 d37/d7 d9/d9 d10/d10 d17/d17 b5torn/b5torn l1torn/l1torn; do
				set_=${pair%/*} row=${pair#*/}
				src=$rd/$fs-$set_/$row/$fs.json
				[ -f "$src" ] || { echo "collect: missing $src" >&2; continue; }
				mkdir -p "$TD/$v/$r"
				cp "$src" "$TD/$v/$r/$row-$fs.json"
			done
			for set_ in d2 d37; do
				g=$rd/$fs-$set_/guest.txt h=$rd/$fs-$set_/host.txt
				[ -f "$g" ] && [ -f "$h" ] || continue
				echo "$v $r $fs $set_ $(grep -h -e '^clocksource=' -e '^guest_uptime_end=' -e '^CONFIG_HZ=' -e '^CONFIG_NO_HZ_FULL=' "$g" | tr '\n' ' ')$(grep -h '^host_wall_s=' "$h")"
			done
		done
	done
done
