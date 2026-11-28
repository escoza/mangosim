#!/bin/sh
# The Linux cells of the one-way-cut TCP probe, run inside the QEMU guest (guest-init.sh set
# tcpgap) or on any Linux host as root with iproute2.
#
#   run.sh <outdir> [reps]
#
# Two netns joined by a veth pair: A (netns a, 192.0.2.1, vA) receives, B (netns b, 192.0.2.2, vB)
# streams. vA's egress is a tc netem qdisc (delay 1ms, loss 0%) that tcpgap -role ctl sets to
# loss 100% for 2 s after a 2 s warm-up, cutting A->B (A's ACKs) while B->A stays open. For each
# rate (0 = unpaced, 4194304 B/s = paced) there are reps cut runs and reps baseline runs (the same
# execs at loss 0%). Per run: <outdir>/<rate>-<mode>-r<N>/{recv,send,ctl}.txt; the summary is
# <outdir>/summary.tsv. Sockets keep the kernel defaults (no socket options).
set -u
O=${1:?outdir}
REPS=${2:-5}
B=${TCPGAP:-/eprobe/bin/tcpgap}
mkdir -p "$O"
ip netns add a && ip netns add b || exit 1
ip link add vA type veth peer name vB || exit 1
ip link set vA netns a && ip link set vB netns b || exit 1
ip -n a addr add 192.0.2.1/24 dev vA && ip -n b addr add 192.0.2.2/24 dev vB || exit 1
for x in "a lo" "b lo" "a vA" "b vB"; do ip -n "${x% *}" link set "${x#* }" up || exit 1; done
ip netns exec a tc qdisc add dev vA root netem delay 1ms loss 0% || exit 1
rc=0
for rate in 0 4194304; do
	for r in $(seq 1 "$REPS"); do
		for mode in cut base; do
			d=$O/$rate-$mode-r$r
			mkdir -p "$d"
			nc=
			[ $mode = base ] && nc=-nocut
			ip netns exec a "$B" -role recv -addr 192.0.2.1:9000 -dir "$d" -dur 6s &
			sleep 1
			ip netns exec b "$B" -role send -addr 192.0.2.1:9000 -dir "$d" -dur 6s -rate $rate &
			"$B" -role ctl -ns a -dev vA -dir "$d" $nc || rc=1
			wait
			echo "run $rate $mode r$r done $(date +%T)"
		done
	done
done
"$B" -role sum $(for d in "$O"/*/; do printf -- '-dir %s ' "${d%/}"; done) >"$O/summary.tsv" || rc=1
cat "$O/summary.tsv"
exit $rc
