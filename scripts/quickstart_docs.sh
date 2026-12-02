#!/usr/bin/env bash
# quickstart_docs.sh - the real-tree run of the quickstart-docs check, which lint.sh runs as its
# quickstart-docs section: the lines the quickstart job of scripts/ci.sh runs are the docs' own, in
# the order of the docs (every command of the sh fences of docs/quickstart.md sections 1 and 2, then
# the eval line and the first go test -exec line of the doccheck fences of docs/exec.md). The rule
# lives once, in scripts/quickstart_docs_lib.sh (sourced below), which scripts/ci_test.sh's
# quickstart-docs row runs too; that suite runs on main only, so a docs edit that dropped one of those
# fences used to pass every per-PR check and fail main after the merge. This script reads three files
# and runs no Go, so every PR's lint.sh fails first, naming the doc and the missing line.
# Rooted at the module root, the directory above this script's (lint.sh's own directory: the top of a
# checkout, of a dispatch copy and of the public export alike), so it runs from anywhere.
# Prints "quickstart-docs: OK (...)" and exits 0; prints the findings, then "quickstart-docs: FAILED",
# and exits 1; prints "quickstart-docs: ERROR ..." and exits 2 when the check itself cannot run (its
# library gone, or its exit neither 0 nor 1).
set -u
DIR=$(cd -- "$(dirname -- "$0")" && pwd) || { echo "quickstart-docs: ERROR cannot resolve my own directory" >&2; exit 2; }
. "$DIR/quickstart_docs_lib.sh" || { echo "quickstart-docs: ERROR cannot source $DIR/quickstart_docs_lib.sh" >&2; exit 2; }
root=$(cd -- "$DIR/.." && pwd) || { echo "quickstart-docs: ERROR cannot resolve the module root above $DIR" >&2; exit 2; }
qd_out=$(quickstart_docs_check "$root" scripts/ci.sh docs/quickstart.md docs/exec.md); qd_rc=$?
case $qd_rc in
0)
	echo "quickstart-docs: OK (the commands of docs/quickstart.md 1-2 and the eval and go test -exec lines of docs/exec.md's doccheck fences are lines of the quickstart job of scripts/ci.sh, in order)"
	;;
1)
	echo "quickstart-docs: FAILED the quickstart job of scripts/ci.sh and the docs have drifted apart; edit them together:"
	printf '%s\n' "$qd_out" | sed 's/^/    /'
	echo "quickstart-docs: FAILED"
	exit 1
	;;
*)
	echo "quickstart-docs: ERROR the check exited $qd_rc" >&2
	[ -z "$qd_out" ] || printf '%s\n' "$qd_out" | sed 's/^/    /' >&2
	exit 2
	;;
esac
