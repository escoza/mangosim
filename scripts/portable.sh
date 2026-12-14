#!/usr/bin/env bash
# portable.sh: record the portable-replay corpus (cmd/mangosim/testdata/portable/), or record
# one run of it for the compare test. The corpus is a manifest of rows plus the expected trace
# body of each failing row (a passing row writes no trace and commits no body file);
# `bash scripts/ci.sh portable` records every row by the user's path
# (`eval "$(mangosim env)"`, then `go test -exec "mangosim exec"`) and compares the fresh bodies
# with the committed ones (cmd/mangosim/portable_test.go).
#
# Usage (from anywhere; the script moves to the module root):
#   bash scripts/portable.sh record               re-record the committed bodies in place
#   bash scripts/portable.sh record --out DIR     record into DIR/<row>/ and write DIR/<row>/rc,
#                                                 plus the raft guest as DIR/raft.wasm, so the
#                                                 moved out dir replays on its own (the form
#                                                 `ci.sh portable` runs; the compare test reads
#                                                 DIR, MANGOSIM_PORTABLE_OUT)
#
# A row is one line of cmd/mangosim/testdata/portable/manifest.tsv, tab-separated:
#   row kind faults env package test seed want_exit want_class
# `kind` is `exec` (recorded by the user's path) or `raft` (recorded by `mangosim raftsim`; the
# raft pin seed, scripts/pingate.sh's). `faults` is the MANGOSIM_FAULTS profile, `env` a
# comma-separated list of extra K=V assignments (empty: none), and `want_exit`/`want_class` the
# mangosim exit and the (test, seed) class the row must have. A passing class writes no trace,
# so it has no committed body file; a failing row's body file is non-empty.
#
# Recording is a deliberate act: a PR that changes a body says why. This script writes bodies
# and checks each row's exit code; the class is checked by the compare test that `ci.sh
# portable` runs, so re-record and run the job together. It refuses, before any body is
# written, a missing or malformed manifest, and it fails closed if a row writes no trace where
# its class says one, or more than one.
#
# Exit: 0 every row recorded; 1 a row failed its exit check, wrote an unexpected number of
# traces, or a failing row's body came out empty; 2 usage error or a missing manifest. No Go runs on a
# machine this script was not asked to run on: it needs go, mangosim's module, and (for the
# raft row) the raft modfile.
set -u

corpus=cmd/mangosim/testdata/portable
out= # empty: re-record the committed bodies in place
case ${1:-} in
  record)
    shift
    case ${1:-} in
      '') ;;
      --out) [ $# -eq 2 ] && [ -n "$2" ] || { echo "usage: portable.sh record [--out DIR]" >&2; exit 2; }; out=$2 ;;
      *) echo "usage: portable.sh record [--out DIR]" >&2; exit 2 ;;
    esac ;;
  *) echo "usage: portable.sh record [--out DIR]" >&2; exit 2 ;;
esac

cd "$(dirname "$0")/.." || { echo "portable: cannot cd to the module root (the directory above scripts/)" >&2; exit 1; }
manifest=$corpus/manifest.tsv
[ -f "$manifest" ] || { echo "portable: no manifest at $manifest" >&2; exit 2; }

# The manifest is the row table: fail closed on a shape this script would misread, before any
# run. Nine fields, a known kind, a decimal seed and exit, a class from exec's table (or
# `violation` for the raft row).
bad=$(awk -F'\t' '
	/^[[:space:]]*$/ || /^#/ { next }
	NF != 9 { printf "line %d: %d fields, want 9\n", NR, NF; next }
	$2 != "exec" && $2 != "raft" { printf "line %d: kind %s, want exec or raft\n", NR, $2 }
	$7 !~ /^[0-9]+$/ { printf "line %d: seed %s is not decimal\n", NR, $7 }
	$8 !~ /^[0-9]+$/ { printf "line %d: want_exit %s is not decimal\n", NR, $8 }
	$9 != "pass" && $9 != "fail" && $9 != "fault-fail" && $9 != "timeout" && $9 != "watchdog" &&
		$9 != "inconclusive" && $9 != "unsupported" && $9 != "internal" && $9 != "violation" {
		printf "line %d: want_class %s is not a class\n", NR, $9 }
' "$manifest")
[ -z "$bad" ] || { printf 'portable: %s\n' "$bad" >&2; exit 2; }

work=$(mktemp -d "${TMPDIR:-/tmp}/portable.XXXXXX") || { echo "portable: mktemp failed" >&2; exit 1; }
trap 'rm -rf "$work"' EXIT

# The host binary is built natively, before `mangosim env` sets GOOS=wasip1. The raft guest is
# built exactly as scripts/pingate.sh builds it (no stdlib overlay), so the corpus row is the
# pin seed's own run.
bin=$work/bin
mkdir -p "$bin" || exit 1
# -trimpath so the host binary's exe digest (HostVersion, when the job has no .git to stamp a
# vcs revision from) does not depend on the build directory: portable-foreign replays an
# artifact another job recorded, and the two jobs build in different directories. -buildvcs
# stays on, so a CI checkout stamps the commit.
go build -trimpath -o "$bin/mangosim" ./cmd/mangosim || { echo "portable: go build ./cmd/mangosim failed" >&2; exit 1; }
GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false \
	-modfile=targets/raft/modfiles/raft-4c8f61a.mod -o "$work/raft.wasm" ./raftguest ||
	{ echo "portable: the raft guest build failed" >&2; exit 1; }
# --out's directory is moved and replayed on its own (ci.sh portable step 3), so the raft
# guest goes beside the traces, where replay's findWasm looks, as the exec rows' wasm copies
# already do. The copy is the build's own bytes, so the replay's guest_sha256 check holds.
if [ -n "$out" ]; then
	mkdir -p "$out" || { echo "portable: cannot make $out" >&2; exit 1; }
	cp "$work/raft.wasm" "$out/raft.wasm" || { echo "portable: cannot copy the raft guest into $out" >&2; exit 1; }
fi
PATH=$bin:$PATH
env_out=$(mangosim env) || { echo "portable: mangosim env failed" >&2; exit 1; }
eval "$env_out"

rows=0
fail=0
# One row: <row> <kind> <faults> <env> <package> <test> <seed> <want_exit> <want_class>.
# Recorded trees go to $rowout; the body (when the class is not a pass) is written to
# <corpus>/<row>.trace unless --out was given.
record_row() {
	local row=$1 kind=$2 faults=$3 envs=$4 pkg=$5 test=$6 seed=$7 want_exit=$8 want_class=$9
	local rowout rc=0 trace= bodies= kv
	# --out keeps the recorded tree where the compare test reads it; re-recording keeps it in
	# the temp dir, since only the extracted body is committed.
	if [ -n "$out" ]; then rowout=$out/$row; else rowout=$work/$row; fi
	mkdir -p "$rowout" || { echo "portable: $row: cannot make $rowout" >&2; return 1; }
	case $kind in
	exec)
		# The user's path, one (test, seed) per row, in a subshell so no row's settings leak.
		(
			export MANGOSIM_OUT="$rowout" MANGOSIM_SEEDS="$seed:$seed" MANGOSIM_FAULTS="$faults" MANGOSIM_J=1
			if [ -n "$envs" ]; then
				IFS=,
				for kv in $envs; do export "$kv"; done
			fi
			go test -count=1 -timeout 0 -exec 'mangosim exec' -run "^$test\$" "$pkg"
		) || rc=$?
		;;
	raft)
		# The pin seed's run: the same command scripts/pingate.sh runs, one run.
		"$bin/mangosim" raftsim -wasm "$work/raft.wasm" -seed "$seed" -trace "$rowout/trace.txt" || rc=$?
		;;
	esac
	echo "$rc" >"$rowout/rc" || return 1
	# The exit check: mangosim's own exit is the manifest's want_exit for a raft row; a go test
	# run exits 0 exactly when the package passed (exit 0), so a failing row must exit non-zero.
	if [ "$kind" = raft ]; then
		[ "$rc" -eq "$want_exit" ] || { echo "portable: $row: raftsim exit $rc, want $want_exit" >&2; return 1; }
	else
		if [ "$want_exit" -eq 0 ] && [ "$rc" -ne 0 ]; then
			echo "portable: $row: go test exit $rc, want 0 (want_exit 0)" >&2; return 1
		fi
		if [ "$want_exit" -ne 0 ] && [ "$rc" -eq 0 ]; then
			echo "portable: $row: go test exit 0, want non-zero (want_exit $want_exit)" >&2; return 1
		fi
	fi
	# The trace: exactly one for a failing row, none for a pass. A pass writes no trace.
	traces=$(find "$rowout" -name trace.txt -type f 2>/dev/null | sort)
	if [ "$want_class" = pass ]; then
		[ -z "$traces" ] || { echo "portable: $row: a passing row wrote a trace: $traces" >&2; return 1; }
		bodies=
	else
		bodies=$(printf '%s\n' "$traces" | grep -c . || true)
		[ "$bodies" -eq 1 ] || { echo "portable: $row: $bodies traces, want exactly 1: $traces" >&2; return 1; }
		trace=$traces
	fi
	[ -n "$out" ] && { echo "portable: $row rc=$rc trace=${trace:-none}"; return 0; }
	# Re-record the committed body: everything after the trace's header line. A passing row
	# commits no body, so remove a stale one rather than truncating it to an empty file.
	if [ -z "$trace" ]; then
		rm -f "$corpus/$row.trace" || return 1
	else
		tail -n +2 "$trace" >"$corpus/$row.trace" || return 1
		[ -s "$corpus/$row.trace" ] || { echo "portable: $row: the extracted body is empty" >&2; return 1; }
	fi
	echo "portable: $row rc=$rc body=$corpus/$row.trace"
}

# One line at a time, split by cut: read's IFS treats a tab as whitespace, so it would drop an
# empty field (a row with no extra env) and shift every field after it.
while IFS= read -r line; do
	case $line in '' | '#'*) continue ;; esac
	row=$(printf '%s\n' "$line" | cut -f1)
	kind=$(printf '%s\n' "$line" | cut -f2)
	faults=$(printf '%s\n' "$line" | cut -f3)
	envs=$(printf '%s\n' "$line" | cut -f4)
	pkg=$(printf '%s\n' "$line" | cut -f5)
	test=$(printf '%s\n' "$line" | cut -f6)
	seed=$(printf '%s\n' "$line" | cut -f7)
	want_exit=$(printf '%s\n' "$line" | cut -f8)
	want_class=$(printf '%s\n' "$line" | cut -f9)
	rows=$((rows + 1))
	record_row "$row" "$kind" "$faults" "$envs" "$pkg" "$test" "$seed" "$want_exit" "$want_class" || fail=1
done <"$manifest"
[ "$rows" -gt 0 ] || { echo "portable: the manifest names no row" >&2; exit 2; }
[ "$fail" -eq 0 ] || { echo "portable: FAILED ($rows rows, one or more failed)" >&2; exit 1; }
if [ -n "$out" ]; then
	echo "portable: recorded $rows rows into $out"
else
	echo "portable: re-recorded $rows rows in $corpus"
fi
