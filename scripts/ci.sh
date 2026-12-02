#!/usr/bin/env bash
# ci.sh <job>: the one entry point of this module's continuous integration. The workflow
# (.github/workflows/ci.yml) runs `bash scripts/ci.sh <job>` once per job of its matrix, a
# contributor runs a job by hand with the same command, and a release rehearsal runs every job
# `ci.sh --jobs` prints. No command is typed twice, so the three cannot drift apart.
# Usage (from anywhere; the script moves to the module root, the directory above scripts/):
#   bash scripts/ci.sh <job>     run one job
#   bash scripts/ci.sh --jobs    print the job table, one name per line
# Exit: 0 the job passed; 1 it failed, and its last line is `ci: <job> FAILED (rc N)` after the
# output of the command that failed; 2 usage: no argument, more than one, or a name that is not
# in the table. The last line of a passed job is `ci: <job> OK`.
#
# First in every job: the Go that will run is the one go.mod's `toolchain` line names. `go env
# GOVERSION`, read in the module so that the line's own selection applies, must equal the line,
# and anything else fails the job naming both: the determinism pin holds for the guest that one
# toolchain builds. A go.mod without exactly one such line, with anything else on that line, or
# a `go` that does not answer, fails the same way, and nothing else runs.
#
# The job table is `jobs` below: one name there, one function job_<name> (`-` is `_`). The
# functions run in the module root after that check, and the first command that exits non-zero
# ends the job.
#   lint        ./lint.sh: gofmt, go vet, the code checks and the text guards.
#   test        go test -short over `go list ./...` minus host and cmd/mangosim. The list fails
#               closed: a failed go list, a host or cmd/mangosim package that is not in it, or
#               nothing left, fails the job before any test runs. It writes coverage.out (the
#               workflow uploads it to codecov), the only job that does.
#   test-host   go test ./host/ alone: its test binary peaks near 7 GB, so nothing shares the job.
#   test-cmd-1, test-cmd-2, test-cmd-3  go test ./cmd/mangosim/, the slowest package after host,
#               in three round-robin shards of its sorted top-level tests (`go test -list .`,
#               one -run regexp each): on 4 cores the whole package takes about 25 minutes of
#               test time, so each of three shards stays under half of go test's -timeout. The
#               listing fails closed: a failed list, a line that is neither a test name nor the
#               package's `ok` line, or fewer names than shards fails the job before any test.
#   pin         scripts/pingate.sh, the determinism gate, on the seed and the hash that
#               hashcheck-fastpath.sh names in its `pin=` and `want1=` defaults. The pin is
#               written there once and this script holds no copy: the two lines are read whole,
#               and a missing, doubled or malformed line fails the job before the gate runs.
#   quickstart  the new user's path, every line as the docs have it: docs/quickstart.md
#               sections 1 and 2 (install, the PATH line, the example run), then docs/exec.md's
#               `eval "$(mangosim env)"` (split in two, so that a failed `mangosim env` fails the
#               job) and the go test -exec line its doccheck fence runs on this repository
#               (./examples/flaky). After the PATH line, whose export drops a failed `go env
#               GOPATH`, the mangosim found on PATH must be the one go install wrote.
# Every go test names -timeout 25m and -count=1: a hung test ends in go test's own goroutine
# dump, under the job's time limit in the workflow, and a result cached from an earlier run on
# the same machine never stands in for the run.
set -euo pipefail

# The job table. scripts/ci_test.sh holds the workflow's matrix to it.
jobs=(lint test test-host test-cmd-1 test-cmd-2 test-cmd-3 pin quickstart)
cmd_shards=3 # test-cmd-<k> for k in 1..cmd_shards

fail() { # <check>: <message>: a refusal of this script; the verdict line comes from the trap
	echo "ci: $*" >&2
	exit 1
}

usage() {
	echo "usage: ci.sh <job> | ci.sh --jobs   (jobs: ${jobs[*]})" >&2
	exit 2
}

in_jobs() { # <name>: it is in the job table
	local j
	for j in "${jobs[@]}"; do [ "$j" = "$1" ] && return 0; done
	return 1
}

job=
finish() { # the last line of every job
	local rc=$?
	if [ -n "$job" ]; then
		if [ "$rc" -eq 0 ]; then echo "ci: $job OK"; else echo "ci: $job FAILED (rc $rc)"; fi
	fi
}
trap finish EXIT

toolchain() { # first in every job: the Go in use is the one go.mod's toolchain line names
	local want got
	want=$(sed -n 's/^toolchain //p' go.mod) || fail "toolchain: cannot read go.mod"
	case $want in
	'' | *[[:space:]]*)
		fail "toolchain: go.mod must hold one 'toolchain go<version>' line with nothing else on it (read: $(printf '%q' "$want"))"
		;;
	esac
	got=$(go env GOVERSION) || fail "toolchain: 'go env GOVERSION' failed with rc $?: is Go installed and on PATH?"
	[ "$got" = "$want" ] || fail "toolchain: 'go env GOVERSION' printed '$got'; go.mod's toolchain line asks '$want'"
}

job_lint() { ./lint.sh; }

job_test() {
	local pkgs host cmd rest
	pkgs=$(go list ./...) || fail "test: 'go list ./...' failed"
	host=$(go list ./host) || fail "test: 'go list ./host' failed"
	cmd=$(go list ./cmd/mangosim) || fail "test: 'go list ./cmd/mangosim' failed"
	grep -qxF "$host" <<<"$pkgs" || fail "test: '$host' (go list ./host) is not in go list ./... (moved? update this job and test-host)"
	grep -qxF "$cmd" <<<"$pkgs" || fail "test: '$cmd' (go list ./cmd/mangosim) is not in go list ./... (moved? update this job and test-cmd)"
	rest=$(grep -vxF -e "$host" -e "$cmd" <<<"$pkgs" || true)
	[ -n "$rest" ] || fail "test: go list ./... holds nothing besides $host and $cmd"
	# shellcheck disable=SC2086 # one package path per word, which is the form go test takes
	go test -short -timeout 25m -count=1 -coverprofile=coverage.out $rest
}

job_test_host() { go test -timeout 25m -count=1 ./host/; }

test_cmd_shard() { # <k>: the kth of cmd_shards round-robin shards of cmd/mangosim's sorted tests
	local k=$1 out names bad re
	out=$(go test -list . ./cmd/mangosim/) || fail "test-cmd-$k: 'go test -list . ./cmd/mangosim/' failed"
	names=$(grep -vE '^(ok[[:space:]]|Benchmark)' <<<"$out" | LC_ALL=C sort) || true # benchmarks do not run in CI
	bad=$(grep -vxE '(Test|Example|Fuzz)[A-Za-z0-9_]*' <<<"$names" || true)
	[ -z "$bad" ] || fail "test-cmd-$k: 'go test -list .' printed a line that is no test name: $(head -n 1 <<<"$bad")"
	[ "$(grep -c . <<<"$names")" -ge "$cmd_shards" ] || fail "test-cmd-$k: 'go test -list .' named fewer tests than the $cmd_shards shards"
	re=$(awk -v k="$k" -v n="$cmd_shards" '(NR - 1) % n == k - 1' <<<"$names" | paste -sd '|')
	go test -timeout 25m -count=1 -run "^($re)\$" ./cmd/mangosim/
}

job_test_cmd_1() { test_cmd_shard 1; }

job_test_cmd_2() { test_cmd_shard 2; }

job_test_cmd_3() { test_cmd_shard 3; }

job_pin() {
	local f=hashcheck-fastpath.sh seed hash
	# Whole lines, so a comment, a blank or a second such line is not a read.
	seed=$(sed -n 's/^pin=${PIN_SEED:-\([0-9][0-9]*\)}$/\1/p' "$f") || fail "pin: cannot read $f"
	hash=$(sed -n 's/^want1=${WANT_PIN:-\([0-9a-f]\{64\}\)}$/\1/p' "$f") || fail "pin: cannot read $f"
	[[ "$seed" =~ ^[0-9]+$ ]] || fail "pin: $f holds no single 'pin=\${PIN_SEED:-<digits>}' line (read: $(printf '%q' "$seed"))"
	[[ "$hash" =~ ^[0-9a-f]{64}$ ]] || fail "pin: $f holds no single 'want1=\${WANT_PIN:-<64 hex digits>}' line (read: $(printf '%q' "$hash"))"
	echo "ci: pin: seed $seed, want $hash (read from $f)"
	bash scripts/pingate.sh "$seed" "$hash"
}

job_quickstart() {
	# The docs' own lines, held to the docs by quickstart_docs_check of scripts/quickstart_docs_lib.sh
	# (lint.sh's quickstart-docs section and the quickstart-docs row of scripts/ci_test.sh), which
	# reads exactly the lines between this function's { and its }, with a check after each line whose
	# failure the shell drops.
	go install ./cmd/mangosim
	# The PATH line's export drops the rc of a failed `go env GOPATH` (and puts /bin first, where
	# another go may sit): read it here first, and the mangosim found must be the one installed.
	gp=$(go env GOPATH) || fail "quickstart: 'go env GOPATH' failed with rc $?"
	bin="$(go env GOBIN)"; export PATH="${bin:-$(go env GOPATH)/bin}:$PATH"
	command -v mangosim
	[ "$(command -v mangosim)" = "${bin:-$gp/bin}/mangosim" ] ||
		fail "quickstart: the mangosim on PATH is '$(command -v mangosim)', not the one go install wrote (${bin:-$gp/bin}/mangosim)"
	mangosim test ./examples/httpretry -seeds 1:50 -j 2
	# docs/exec.md's `eval "$(mangosim env)"`, split so that a failed `mangosim env` fails the job
	env_out=$(mangosim env) || fail "quickstart: 'mangosim env' failed with rc $?"
	eval "$env_out"
	go test -count=1 -timeout 0 -exec 'mangosim exec' ./examples/flaky
}

# The dispatch: arguments once, at the edge, then the table lookup, then the check every job shares.
[ $# -eq 1 ] || usage
[ "$1" != --jobs ] || { printf '%s\n' "${jobs[@]}"; exit 0; }
in_jobs "$1" || usage
fn=job_${1//-/_}
declare -F "$fn" >/dev/null || fail "$1: in the job table, but scripts/ci.sh defines no $fn function"
job=$1
cd "$(dirname "$0")/.." || fail "cannot cd to the module root (the directory above scripts/)"
toolchain
"$fn"
