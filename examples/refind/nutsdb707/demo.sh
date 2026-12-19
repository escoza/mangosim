#!/usr/bin/env bash
# demo.sh is the one-command run for the nutsdb#707 example.
#
#	./demo.sh          run the bug build (fails with the lost write), then the
#	                   fixed build (passes); exit 0 only when both hold
#	./demo.sh bug      run only the bug build
#	./demo.sh fixed    run only the fixed build
#
# Each build runs in its own temporary copy of this directory, so no tracked
# file is ever changed; the copies (and any mangosim built for the run) are
# removed on exit. A bug arm that failed as expected is the one exception: its
# copy is moved to ${TMPDIR:-/tmp}/nutsdb707-bug.XXXXXX (the mangosim-out
# capture is inside it), so the `replay: cd ... && ...` line printed on stdout
# runs after the demo exits; on any other outcome nothing is kept. mangosim is
# taken from PATH when it is there, otherwise
# built from the checkout (go install ./cmd/mangosim from the module root,
# found by walking up from this script) into a temporary GOBIN. An install
# without GOBIN lands in $(go env GOPATH)/bin, which must be on PATH; this
# script sidesteps that by building into its own temp dir.
#
# See README.md for the manual steps this automates and for what the bug is.
set -eu

usage() {
	echo "usage: demo.sh [bug|fixed]" >&2
	exit 2
}

mode=${1:-both}
case $mode in
bug | fixed | both) ;;
*) usage ;;
esac

# Module root: walk up from this script's directory until cmd/mangosim is
# found (examples/refind/nutsdb707 in a release tree, gosim2/examples/... in a
# development checkout).
dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
root=$dir
while [ ! -d "$root/cmd/mangosim" ]; do
	parent=$(dirname -- "$root")
	if [ "$parent" = "$root" ]; then
		echo "demo.sh: no cmd/mangosim above $dir" >&2
		exit 1
	fi
	root=$parent
done

tmp=$(mktemp -d)
# keep: the bug arm's directory, made outside $tmp so its replay line still runs after the
# demo exits; removed too unless the bug arm ended as expected (kept=1).
keep= kept=0
trap 'rm -rf -- "$tmp"; [ "$kept" = 1 ] || [ -z "$keep" ] || rm -rf -- "$keep"' EXIT
trap 'exit 130' HUP INT TERM

mangosim=$(command -v mangosim || true)
if [ -z "$mangosim" ]; then
	echo "demo.sh: mangosim not on PATH; building it from $root" >&2
	(cd -- "$root" && GOBIN="$tmp/bin" go install ./cmd/mangosim)
	mangosim=$tmp/bin/mangosim
fi

# esc_repl escapes a path for the replacement side of a sed s|…|…| expression
# (backslash, & and the delimiter).
esc_repl=$(printf '%s' "$root" | sed -e 's/\\/\\\\/g' -e 's/&/\\&/g' -e 's/|/\\|/g')

# copy_example copies this example into $tmp/<name> and points the two
# relative replace lines of the copy's go.mod at the module root, so the copy
# builds on its own.
copy_example() {
	name=$1 dest=${2:-$tmp/$1}
	cp -R -- "$dir" "$dest"
	rm -rf -- "$dest/mangosim-out" "$dest/.mangosim"
	sed -i \
		-e "s|=> \.\./\.\./\.\.$|=> $esc_repl|" \
		-e "s|=> \.\./\.\./\.\./adapters/nutsdb/flockstub$|=> $esc_repl/adapters/nutsdb/flockstub|" \
		"$dest/go.mod"
}

# check_replace asserts that the copy's single active nutsdb replace line
# selects version $2; it fails closed when the toggle above missed its line.
check_replace() {
	got=$(sed -n 's|^replace github.com/nutsdb/nutsdb => github.com/nutsdb/nutsdb ||p' "$1/go.mod")
	if [ "$got" != "$2" ]; then
		echo "demo.sh: go.mod replace is '$got', want '$2'" >&2
		exit 1
	fi
}

# use_bug_build comments the v1.2.0 replace line and uncomments the bug
# build's line: the two lines the README says to swap by hand.
use_bug_build() {
	sed -i \
		-e 's|^replace github.com/nutsdb/nutsdb => github.com/nutsdb/nutsdb v1\.2\.0$|// &|' \
		-e 's|^// replace github.com/nutsdb/nutsdb => github.com/nutsdb/nutsdb v1\.1\.1-0\.20261003025722-a74d70d521f7$|replace github.com/nutsdb/nutsdb => github.com/nutsdb/nutsdb v1.1.1-0.20261003025722-a74d70d521f7|' \
		"$1/go.mod"
	check_replace "$1" v1.1.1-0.20261003025722-a74d70d521f7
}

use_fixed_build() {
	check_replace "$1" v1.2.0
}

# run_build runs the test in dir in one subshell and tees the output to
# $tmp/<name>.log: go mod tidy first, then mangosim env, then the run. tidy
# must come first (README: after mangosim env, GOFLAGS carries the -modfile
# and -overlay of the previous module state and tidy fails). The subshell
# clears the caller's GOFLAGS (mangosim env keeps the caller's own GOFLAGS
# first, cmd/mangosim env.go), so the arms stay clean even in a shell that
# has already run the manual steps' eval; the three steps are chained with
# && so the first failed step ends the arm (set -e is off inside a command
# run under ||).
run_build() {
	name=$1
	(
		unset GOFLAGS
		cd -- "$2" || exit 1
		go mod tidy &&
			eval "$("$mangosim" env)" &&
			MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec "$mangosim exec" .
	) >"$tmp/$name.log" 2>&1
}

# run_arm <name> runs one build; the log goes to stderr (run_arm's stdout is
# the command substitution that reads the "rc=<N>" echo, which drops every
# other line), so a failing arm shows its output before the script exits; the
# exit status is echoed on stdout as "rc=<N>" for that substitution.
run_arm() {
	name=$1 dest=${2:-$tmp/$1}
	echo "=== $name build: go mod tidy && mangosim env && MANGOSIM_SEEDS=1:200 go test -exec 'mangosim exec' ===" >&2
	rc=0
	run_build "$name" "$dest" || rc=$?
	cat "$tmp/$name.log" >&2
	echo "rc=$rc"
}

if [ "$mode" = bug ] || [ "$mode" = both ]; then
	# The run records its package directory and replay refuses a moved one, so the
	# bug arm runs where it is kept: $keep/nutsdb707, outside $tmp.
	keep=$(mktemp -d "${TMPDIR:-/tmp}/nutsdb707-bug.XXXXXX")
	bugdir=$keep/nutsdb707
	copy_example bug "$bugdir"
	use_bug_build "$bugdir"
	rc=$(run_arm bug "$bugdir" | sed -n 's/^rc=//p')
	rc=${rc:-1}
	if [ "$rc" -eq 0 ] || ! grep -q 'lost after recovery' "$tmp/bug.log"; then
		echo "bug build: expected a failure naming the lost write, got rc=$rc" >&2
		exit 1
	fi
	echo "bug build: FAIL, as expected (nutsdb v1.1.1-0.20261003025722-a74d70d521f7)"
	grep -m1 'lost after recovery' "$tmp/bug.log" | sed 's/^[[:space:]]*//'
	raw_replay=$(grep -m1 'mangosim replay' "$tmp/bug.log") || {
		echo "bug build: the log has no 'mangosim replay' line; keeping nothing" >&2
		exit 1
	}
	printf '%s\n' "$raw_replay" | sed 's/^[[:space:]]*//'
	replay=${raw_replay##*replay: }
	case $replay in
	"mangosim replay "?*) ;;
	*)
		echo "demo.sh: unexpected replay line: $raw_replay" >&2
		exit 1
		;;
	esac
	# The command the run printed names the trace under $bugdir, which outlives
	# the demo. A mangosim this demo built lives under $tmp and goes with it:
	# keep a copy beside the package directory (not in it: the run's mount covers
	# that directory) and name it in the command, so the line runs in a shell
	# with no mangosim on PATH.
	if [ "$mangosim" = "$tmp/bin/mangosim" ]; then
		mkdir -p -- "$keep/bin" && cp -- "$mangosim" "$keep/bin/mangosim"
		replay="$keep/bin/mangosim ${replay#mangosim }"
	fi
	case $replay in
	*"$tmp"*)
		echo "demo.sh: replay command names the removed $tmp: $replay" >&2
		exit 1
		;;
	esac
	kept=1
	echo "replay: cd $bugdir && $replay"
fi

if [ "$mode" = fixed ] || [ "$mode" = both ]; then
	copy_example fixed
	use_fixed_build "$tmp/fixed"
	rc=$(run_arm fixed | sed -n 's/^rc=//p')
	rc=${rc:-1}
	if [ "$rc" -ne 0 ]; then
		echo "fixed build: expected a pass, got rc=$rc" >&2
		exit 1
	fi
	echo "fixed build: PASS"
fi
