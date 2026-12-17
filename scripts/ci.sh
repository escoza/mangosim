#!/usr/bin/env bash
# ci.sh <job>: the one entry point of this module's continuous integration. The workflow
# (.github/workflows/ci.yml) runs `bash scripts/ci.sh <job>` once per job of its matrix, a
# contributor runs a job by hand with the same command, and a release rehearsal runs every job
# `ci.sh --jobs` prints. No command is typed twice, so the three cannot drift apart.
# Usage (from anywhere; the script moves to the module root, the directory above scripts/):
#   bash scripts/ci.sh <job>            run one job
#   bash scripts/ci.sh portable-foreign <dir>  replay an out dir and bundle another run recorded
#   bash scripts/ci.sh --jobs           print the job table, one name per line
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
#   lint        ./lint.sh: gofmt, go vet, the code checks, the text guards and the docs site's link check.
#   test        go test -short over `go list ./...` minus host and cmd/mangosim. The list fails
#               closed: a failed go list, a host or cmd/mangosim package that is not in it, or
#               nothing left, fails the job before any test runs. It writes coverage.out (the
#               workflow uploads it to codecov), the only job that does.
#   test-host   go test ./host/ alone: its test binary peaks near 7 GB, so nothing shares the job.
#   test-cmd-1 ... test-cmd-6  go test ./cmd/mangosim/, the slowest package after host,
#               in six round-robin shards of its sorted top-level tests (`go test -list .`,
#               one -run regexp each): on 4 cores the whole package takes about 25 minutes of
#               test time, so each of six shards stays under half of go test's -timeout. The
#               listing fails closed: a failed list, a line that is neither a test name nor the
#               package's `ok` line, or fewer names than shards fails the job before any test.
#               TestPortableCorpus is not sharded: it is job_portable's (it needs the recorded
#               corpus, and under CI it refuses to run without MANGOSIM_PORTABLE_OUT).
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
#   portable    the portable-replay corpus (cmd/mangosim/testdata/portable/): scripts/portable.sh
#               record records every row by the user's path into a fresh directory, and
#               TestPortableCorpus compares each fresh trace body, exit and class with the
#               committed ones. The PASS line is required, so a renamed or skipped test fails the
#               job instead of passing vacuously, and the test's `portable: compared N rows` line
#               must name the manifest's row count, so a comparison that did not run (an unset
#               or dropped MANGOSIM_PORTABLE_OUT) fails it too. Then the job replays the corpus
#               from an empty directory outside any Go module or workspace (plan steps 3-4): the
#               recorded out dir is moved, every row that wrote a trace is replayed with
#               `mangosim replay` (`-dir` naming its package), and one row is turned into a
#               report bundle, moved and replayed. Each replay must print its whole verdict line
#               on stdout (the identical-trace line, with the class the manifest records; a
#               fault-fail record's single run prints its own failure class, fail, timeout or
#               watchdog, never the roll-up) and exit with the manifest's code. The count of replayed rows and the moved out
#               dir's trace.txt files must each be the manifest's trace-bearing row count, so a
#               skipped loop or an unseen trace fails instead of passing vacuously. The replays
#               run with GOWORK=off and GOFLAGS unset, and the empty dir is refused if a go.mod
#               or go.work is in a parent of either its logical or its physical path, if
#               `go env GOMOD` there names a module, or if GOWORK names anything but off. The
#               environment and manifest refusals run before the record, install, report and
#               move, so a bad environment fails in seconds (R22). A git checkout with a dirty
#               tree (an untracked artifact, a modified file) is refused before any build: the
#               build would stamp <rev>+dirty, and replay would refuse the trace it recorded.
#   portable-foreign  <dir> replays the out dir and report bundle a *different* run recorded, from
#               an empty directory outside any module (the same checks as portable steps 3-4, so
#               it reuses portable_check_env and the replay helpers). It records this machine's
#               own corpus first and requires every foreign trace's header guest_sha256 to equal
#               this build's for the same row: a guest another machine built is only replayed when
#               it is byte-identical to the one this machine builds. <dir> is the artifact the
#               ubuntu-latest portable job uploads: <dir>/out (the recorded out dir) and
#               <dir>/bundle (the report bundle). <dir> may be relative: it is resolved against
#               the caller's cwd at the edge (R3), before the script cds to the module root, and
#               the artifact is copied into the job's work dir outside any module before any
#               replay. A missing or empty artifact, a guest_sha256 mismatch, a trace count that
#               is not the manifest's trace-bearing row count, or a replay that prints no
#               identical-trace line with the manifest's exit code fails it. A git checkout with
#               a dirty tree (the downloaded artifact used to sit in the workspace) is refused
#               before any build, because the build would stamp <rev>+dirty and replay would
#               refuse every foreign trace.
# Every go test names -timeout 25m and -count=1: a hung test ends in go test's own goroutine
# dump, under the job's time limit in the workflow, and a result cached from an earlier run on
# the same machine never stands in for the run.
set -euo pipefail

# The job table. scripts/ci_test.sh holds the workflow's matrix to it.
jobs=(lint test test-host test-cmd-1 test-cmd-2 test-cmd-3 test-cmd-4 test-cmd-5 test-cmd-6 pin quickstart portable portable-foreign)
cmd_shards=6 # test-cmd-<k> for k in 1..cmd_shards
foreign=     # portable-foreign's artifact dir, the one argument a job may take

fail() { # <check>: <message>: a refusal of this script; the verdict line comes from the trap
	echo "ci: $*" >&2
	exit 1
}

usage() {
	echo "usage: ci.sh <job> | ci.sh --jobs   (jobs: ${jobs[*]}) or ci.sh portable-foreign <dir>" >&2
	exit 2
}

in_jobs() { # <name>: it is in the job table
	local j
	for j in "${jobs[@]}"; do [ "$j" = "$1" ] && return 0; done
	return 1
}

portable_class_re() { # <manifest class>: the class alternatives replay's verdict line must name
	# A fault-fail record is a single failing run under faults (exec_faults.go attribute): replay
	# prints that run's own failure class, never the roll-up, so it is one of the classes that
	# exits 1. Every other class replay prints is the class itself.
	case $1 in
	fault-fail) printf '%s' 'fail|timeout|watchdog' ;;
	fail | timeout | watchdog | internal | unsupported | inconclusive) printf '%s' "$1" ;;
	*) return 1 ;;
	esac
}

# The two raft replay verdicts this job accepts, verbatim from cmd/mangosim's reportReplay: the
# same-host form, and the host-changed form (prepareRaft warned on stderr and reportReplay said
# the trace held despite the change; the violations are this mangosim's checks, which the
# recording never compared). Both say the trace is identical and the run violates with exit 1; a
# DIFFERS line, an INCONCLUSIVE line and a "no violations" line match neither.
raft_same_re='^  replay: trace identical to .*, and the run violates, as recorded \(exit 1: the failure is reproduced\)$'
raft_changed_re='^  replay: trace identical to .* despite the change \(host changed from .* to .*\): it did not affect this trace \(trace identical \(the system did the same thing\); violations above come from this mangosim'"'"'s checks and were not compared with the recording\); the run violates \(exit 1\)$'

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
	# Benchmarks do not run in CI, and TestPortableCorpus is job_portable's: it needs
	# MANGOSIM_PORTABLE_OUT (under CI it refuses to run without it) and a shard has no corpus.
	names=$(grep -vE '^(ok[[:space:]]|Benchmark)' <<<"$out" | grep -vx 'TestPortableCorpus' | LC_ALL=C sort) || true
	bad=$(grep -vxE '(Test|Example|Fuzz)[A-Za-z0-9_]*' <<<"$names" || true)
	[ -z "$bad" ] || fail "test-cmd-$k: 'go test -list .' printed a line that is no test name: $(head -n 1 <<<"$bad")"
	[ "$(grep -c . <<<"$names")" -ge "$cmd_shards" ] || fail "test-cmd-$k: 'go test -list .' named fewer tests than the $cmd_shards shards"
	re=$(awk -v k="$k" -v n="$cmd_shards" '(NR - 1) % n == k - 1' <<<"$names" | paste -sd '|')
	go test -timeout 25m -count=1 -run "^($re)\$" ./cmd/mangosim/
}

job_test_cmd_1() { test_cmd_shard 1; }

job_test_cmd_2() { test_cmd_shard 2; }

job_test_cmd_3() { test_cmd_shard 3; }

job_test_cmd_4() { test_cmd_shard 4; }

job_test_cmd_5() { test_cmd_shard 5; }

job_test_cmd_6() { test_cmd_shard 6; }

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

# job_portable's helpers. Every refusal that needs only the environment or the manifest runs
# first (portable_check_env, portable_manifest), before the record, go install, report and move
# (R22); the record, the row replays and the bundle replay are one function each.

portable_check_tree() { # <job>: a build in a git checkout with a dirty tree stamps <rev>+dirty
	# Go records vcs.modified=true when `git status --porcelain` shows anything, and replay refuses
	# a trace whose recording host differs from the replaying host. So a checkout with an untracked
	# file (the artifact used to be downloaded into the workspace) or a modified one would record
	# one revision and replay it under another. Outside a git checkout (an export copy, a dispatch
	# job dir) there is no revision to stamp, so nothing is checked. A `git status` that fails in a
	# checkout fails the job: a build that cannot prove its tree is clean must not record.
	local job=$1 inside out
	inside=$(git -C "$PWD" rev-parse --is-inside-work-tree 2>/dev/null) || return 0
	[ "$inside" = true ] || return 0
	out=$(git -C "$PWD" status --porcelain 2>/dev/null) ||
		fail "$job: 'git status --porcelain' failed in the checkout"
	[ -z "$out" ] ||
		fail "$job: the working tree is not clean ($(head -n 1 <<<"$out")); the build would stamp <rev>+dirty and replay would refuse the recorded trace"
}

portable_check_env() { # <work>: GOWORK is off, and <work>/empty is outside any Go module or
	# workspace. Go resolves modules from the logical $PWD (os.Getwd returns $PWD when it names
	# the same directory), so a symlinked TMPDIR makes the physical path miss the module: both
	# the logical and the physical path are walked, and `go env GOMOD` from the directory is the
	# decisive check (the null device or nothing means Go finds no module).
	local work=$1 d flag gomod
	case ${GOWORK:-} in
	'' | off) ;;
	*) fail "portable: GOWORK is '$GOWORK'; the replay runs with GOWORK=off, so set it to off or unset it" ;;
	esac
	[ -d "$work/empty" ] || mkdir -p "$work/empty" || fail "portable: cannot make $work/empty"
	for flag in -L -P; do
		d=$(cd "$work/empty" && pwd "$flag") || fail "portable: cannot enter $work/empty"
		while :; do
			if [ -e "$d/go.mod" ]; then
				fail "portable: $work/empty is inside a Go module (found $d/go.mod); the replay must run outside any module"
			fi
			if [ -e "$d/go.work" ]; then
				fail "portable: $work/empty is inside a Go workspace (found $d/go.work); the replay must run outside any workspace"
			fi
			if [ "$d" = / ]; then break; fi
			d=$(dirname "$d")
		done
	done
	gomod=$(cd "$work/empty" && { unset GOFLAGS; GOWORK=off go env GOMOD; }) ||
		fail "portable: 'go env GOMOD' from $work/empty failed with rc $?"
	case $gomod in
	'' | /dev/null) ;;
	*) fail "portable: from $work/empty 'go env GOMOD' printed '$gomod', not the null device; the replay would run inside a module" ;;
	esac
}

portable_manifest() { # <manifest>: sets rows, replayable and the bundle row (the caller's locals)
	local manifest=$1
	rows=$(awk -F'\t' 'NF > 0 && $1 !~ /^#/ { n++ } END { print n+0 }' "$manifest") ||
		fail "portable: cannot read the manifest"
	[ "$rows" -gt 0 ] || fail "portable: the manifest names no row"
	replayable=$(awk -F'\t' 'NF > 0 && $1 !~ /^#/ && $9 != "pass" { n++ } END { print n+0 }' "$manifest") ||
		fail "portable: cannot read the manifest"
	[ "$replayable" -gt 0 ] || fail "portable: the manifest names no row to replay"
	bundle=$(awk -F'\t' 'NF > 0 && $1 !~ /^#/ && $2 == "exec" && $8 != 0 && $9 != "pass" { print $1 "\t" $5 "\t" $8 "\t" $9; exit }' "$manifest") ||
		fail "portable: cannot read the manifest"
	[ -n "$bundle" ] || fail "portable: the manifest names no failing exec row to report"
	brow=$(printf '%s\n' "$bundle" | cut -f1)
	bpkg=$(printf '%s\n' "$bundle" | cut -f2)
	bwant=$(printf '%s\n' "$bundle" | cut -f3)
	bclass=$(printf '%s\n' "$bundle" | cut -f4)
}

portable_record() { # <out> <log> <rows>: record the corpus by the user's path, then compare it;
	# prints the test's `portable: compared N rows` line
	local out=$1 log=$2 rows=$3 compared
	# The record runs in its own process, so its `eval "$(mangosim env)"` (wasip1) does not
	# reach the native go test below.
	bash scripts/portable.sh record --out "$out" || fail "portable: scripts/portable.sh record failed"
	MANGOSIM_PORTABLE_OUT="$out" go test -timeout 25m -count=1 -run '^TestPortableCorpus$' -v ./cmd/mangosim/ >"$log" 2>&1 || {
		cat "$log" >&2
		fail "portable: the corpus comparison failed"
	}
	# Fail closed on a renamed or skipped test: `go test -run` exits 0 when nothing matches.
	grep -q '^--- PASS: TestPortableCorpus' "$log" || {
		cat "$log" >&2
		fail "portable: TestPortableCorpus did not run (no PASS line)"
	}
	# Fail closed on a comparison that did not run: the test logs the rows it compared, and the
	# manifest's own row count is the number this job requires. A changed body or a missing row
	# makes the test fail; a variable that never reached it leaves the line absent.
	compared=$(grep -m1 "portable: compared $rows rows\$" "$log") || {
		cat "$log" >&2
		fail "portable: the corpus comparison did not run (no 'portable: compared $rows rows' line)"
	}
	echo "$compared"
}

portable_replay_rows() { # <out> <bin> <root> <manifest> <replayable> <empty> <errf>: replay every
	# trace-bearing row from <empty>; prints the replayed count
	local out=$1 bin=$2 root=$3 manifest=$4 replayable=$5 empty=$6 errf=$7
	local replayed=0 line row kind pkg want_exit want_class trace text rc clsre re ntraces
	cd "$empty" || fail "portable: cannot cd to $empty"
	while IFS= read -r line; do
		case $line in '' | '#'*) continue ;; esac
		row=$(printf '%s\n' "$line" | cut -f1)
		kind=$(printf '%s\n' "$line" | cut -f2)
		pkg=$(printf '%s\n' "$line" | cut -f5)
		want_exit=$(printf '%s\n' "$line" | cut -f8)
		want_class=$(printf '%s\n' "$line" | cut -f9)
		if [ "$want_class" = pass ]; then continue; fi # a passing row writes no trace to replay
		trace=$(find "$out/$row" -name trace.txt -type f 2>/dev/null | sort) ||
			fail "portable: row $row: cannot list $out/$row (no such row dir in the out dir?)"
		ntraces=$(printf '%s\n' "$trace" | grep -c . || true)
		[ "$ntraces" -eq 1 ] || fail "portable: row $row: $ntraces traces, want exactly 1"
		rc=0
		case $kind in
		exec)
			text=$(unset GOFLAGS; GOWORK=off "$bin/mangosim" replay -dir "$root/${pkg#./}" "$trace" 2>"$errf") || rc=$?
			# The whole verdict line, on stdout only: replay prints it there (stderr holds
			# refusals and warnings), and its class is the one the manifest records (or, for
			# a fault-fail record, the single run's failure class that roll-up stands for).
			clsre=$(portable_class_re "$want_class") ||
				fail "portable: row $row: class $want_class has no verdict line this job checks"
			re="^mangosim replay: .* seed [0-9]+: identical trace [0-9a-f]{64}; class (${clsre})( \\(.*\\))?(; .*)?\$"
			;;
		raft)
			text=$(unset GOFLAGS; GOWORK=off "$bin/mangosim" replay "$trace" 2>"$errf") || rc=$?
			[ "$want_class" = violation ] ||
				fail "portable: row $row: raft replay with class $want_class has no verdict line this job checks (want violation)"
			# both forms end "the run violates (exit 1)", so the manifest's exit must be 1
			[ "$want_exit" -eq 1 ] ||
				fail "portable: row $row: raft replay with exit $want_exit has no verdict line this job checks (want 1)"
			re="$raft_same_re|$raft_changed_re"
			;;
		*) fail "portable: row $row: kind $kind cannot be replayed" ;;
		esac
		printf '%s\n' "$text" | grep -Eq -- "$re" ||
			fail "portable: row $row: replay printed no identical-trace verdict line on stdout (exit $rc): $(printf '%s' "$text" | head -n 3) $(cat "$errf")"
		[ "$rc" -eq "$want_exit" ] || fail "portable: row $row: replay exit $rc, want $want_exit"
		replayed=$((replayed + 1))
	done <"$manifest"
	[ "$replayed" -eq "$replayable" ] ||
		fail "portable: replayed $replayed rows, want $replayable (the manifest's trace-bearing rows)"
	echo "portable: replayed $replayed rows from an empty dir"
}

portable_replay_bundle() { # <bin> <root> <bundle> <brow> <bpkg> <bwant> <bclass> <errf>: replay
	# the moved report bundle from the caller's cwd (the empty dir); prints its OK line
	local bin=$1 root=$2 bundle=$3 brow=$4 bpkg=$5 bwant=$6 bclass=$7 errf=$8
	local text rc=0 clsre re
	text=$(unset GOFLAGS; GOWORK=off "$bin/mangosim" replay -dir "$root/${bpkg#./}" "$bundle" 2>"$errf") || rc=$?
	clsre=$(portable_class_re "$bclass") ||
		fail "portable: bundle row $brow: class $bclass has no verdict line this job checks"
	re="^mangosim replay: .* seed [0-9]+: identical trace [0-9a-f]{64}; class (${clsre})( \\(.*\\))?(; .*)?\$"
	printf '%s\n' "$text" | grep -Eq -- "$re" ||
		fail "portable: bundle replay printed no 'class $bclass' identical-trace verdict line on stdout (exit $rc): $(printf '%s' "$text" | head -n 3) $(cat "$errf")"
	[ "$rc" -eq "$bwant" ] || fail "portable: bundle replay exit $rc, want $bwant"
	echo "portable: bundle replay OK"
}

job_portable() {
	local root work out log manifest rows replayable movedtraces moved
	local gp bin brow bpkg btrace bwant bclass bundlesrc bundlemoved bundle
	local repo commit errf artifact
	root=$PWD
	# Before the record (scripts/portable.sh builds) and the install below: both must stamp the
	# same clean revision the replay will compare against.
	portable_check_tree portable
	# Set by the workflow's ubuntu-latest portable entry: keep the recorded out dir and the report
	# bundle there for actions/upload-artifact. Unset (a hand run, every other job): a temp dir,
	# removed at the end.
	artifact=${MANGOSIM_PORTABLE_ARTIFACT:-}
	manifest=$root/cmd/mangosim/testdata/portable/manifest.tsv
	work=$(mktemp -d "${TMPDIR:-/tmp}/portable.XXXXXX") || fail "portable: mktemp failed"
	out=$work/recorded
	log=$work/compare.log
	errf=$work/replay.err
	# R22: every refusal that needs only the environment or the manifest runs here, before the
	# record, go install, report and move: a misconfigured TMPDIR, workspace or manifest fails
	# in seconds instead of after the corpus's minutes.
	portable_check_env "$work"
	portable_manifest "$manifest"
	mkdir -p "$out" || fail "portable: cannot make $out"
	portable_record "$out" "$log" "$rows"

	# The mangosim that replays, installed the way the quickstart doc installs it. The record
	# above used portable.sh's own build; replay compares the recorded guest and host, not the
	# binary that runs it.
	gp=$(go env GOPATH) || fail "portable: 'go env GOPATH' failed with rc $?"
	bin=$(go env GOBIN); [ -n "$bin" ] || bin=$gp/bin
	# -trimpath matches scripts/portable.sh's build, so the replaying binary's exe digest is
	# the recording binary's (HostVersion, when no vcs revision is stamped); a CI checkout
	# stamps the same revision in both.
	go install -trimpath ./cmd/mangosim || fail "portable: 'go install ./cmd/mangosim' failed"
	[ -x "$bin/mangosim" ] || fail "portable: go install wrote no $bin/mangosim"

	# Step 4's bundle is made while the recorded out dir (and the test binary copy the trace
	# names) is still in place: `mangosim report` reads the recorded wasm path, which the move
	# below invalidates. portable_manifest picked the manifest's first failing exec row. The
	# bundle is replayed, never published, so a shipped tree without .git gives it a placeholder
	# identity; a GitHub run passes the real one. `mangosim report` needs both, and it takes
	# them before git.
	repo= commit=${GITHUB_SHA:-}
	if [ -n "${GITHUB_SERVER_URL:-}" ] && [ -n "${GITHUB_REPOSITORY:-}" ]; then
		repo=$GITHUB_SERVER_URL/$GITHUB_REPOSITORY
	fi
	[ -n "$repo" ] || repo=https://example.invalid/mangosim
	[ -n "$commit" ] || commit=0000000000000000000000000000000000000000
	# The out layout is <row>/<import path>/<test>/<seed>/trace.txt (mangosim exec separates
	# packages by import path), so find the row's one trace the way scripts/portable.sh does.
	btrace=$(find "$out/$brow" -name trace.txt -type f 2>/dev/null | sort) ||
		fail "portable: row $brow: cannot list $out/$brow (no such row dir in the out dir?)"
	local ntraces
	ntraces=$(printf '%s\n' "$btrace" | grep -c . || true)
	[ "$ntraces" -eq 1 ] || fail "portable: row $brow: $ntraces traces, want exactly 1"
	bundlesrc=$work/bundle-src
	"$bin/mangosim" report -repo "$repo" -commit "$commit" -o "$bundlesrc" "$btrace" ||
		fail "portable: mangosim report failed (no bundle to replay)"

	# Step 3: move the recorded out dir, then replay every trace from the fresh empty directory
	# portable_check_env validated. A replay that fell back to the working directory, the
	# checkout, or an inherited workspace would pass without -dir, so the directory and GOWORK
	# were checked first (R22), and the replays themselves run with GOWORK=off and GOFLAGS
	# unset, so the job's environment cannot reach them. The moved dir's trace files must be
	# exactly the manifest's trace-bearing rows, so a trace the loop never sees (or a second one
	# for a row) fails here, before any replay.
	mkdir -p "$work/moved" || fail "portable: cannot make $work/moved"
	mv "$out" "$work/moved/recorded" || fail "portable: cannot move the recorded out dir"
	out=$work/moved/recorded
	moved=$(find "$out" -name trace.txt -type f 2>/dev/null) ||
		fail "portable: cannot list the moved out dir $out"
	movedtraces=$(printf '%s\n' "$moved" | grep -c . || true)
	[ "$movedtraces" -eq "$replayable" ] ||
		fail "portable: the moved out dir holds $movedtraces trace.txt files, want $replayable (the manifest's trace-bearing rows)"
	portable_replay_rows "$out" "$bin" "$root" "$manifest" "$replayable" "$work/empty" "$errf"

	# Step 4: move the bundle and replay it from the same empty directory.
	mkdir -p "$work/bundle-moved" || fail "portable: cannot make $work/bundle-moved"
	mv "$bundlesrc" "$work/bundle-moved/bundle" || fail "portable: cannot move the report bundle"
	bundlemoved=$work/bundle-moved/bundle
	portable_replay_bundle "$bin" "$root" "$bundlemoved" "$brow" "$bpkg" "$bwant" "$bclass" "$errf"
	cd "$root" || fail "portable: cannot return to $root"
	if [ -n "$artifact" ]; then
		# The foreign job replays exactly what this job replayed: the moved out dir (traces and
		# the guest wasm copies beside them) and the moved bundle.
		mkdir -p "$artifact" || fail "portable: cannot make the artifact dir $artifact"
		rm -rf "$artifact/out" "$artifact/bundle" || fail "portable: cannot clear the artifact dir $artifact"
		cp -R "$out" "$artifact/out" || fail "portable: cannot copy the recorded out dir into $artifact"
		cp -R "$bundlemoved" "$artifact/bundle" || fail "portable: cannot copy the report bundle into $artifact"
		rm -rf "$work"
		echo "portable: wrote the foreign artifact to $artifact"
	else
		rm -rf "$work"
	fi
}

portable_guest() { # <trace>: the guest_sha256 of the trace's header line, or nothing
	local line
	line=$(sed -n '1s/^# mangosim-trace-header //p' "$1") || return 1
	printf '%s\n' "$line" | sed -n 's/.*"guest_sha256":"\([0-9a-f]\{64\}\)".*/\1/p'
}

portable_foreign_guests() { # <foreign out> <own out> <manifest> <replayable>: every trace-bearing
	# row's foreign guest_sha256 is the one this build recorded for the same row. A guest another
	# machine built is only replayed when it is byte-identical to this machine's.
	local foreign=$1 own=$2 manifest=$3 replayable=$4
	local line row ftrace otrace fg og nf no n=0
	while IFS= read -r line; do
		case $line in '' | '#'*) continue ;; esac
		[ "$(printf '%s\n' "$line" | cut -f9)" = pass ] && continue
		row=$(printf '%s\n' "$line" | cut -f1)
		ftrace=$(find "$foreign/$row" -name trace.txt -type f 2>/dev/null | sort) ||
			fail "portable-foreign: row $row: cannot list the foreign out dir $foreign/$row"
		nf=$(printf '%s\n' "$ftrace" | grep -c . || true)
		[ "$nf" -eq 1 ] || fail "portable-foreign: row $row: the foreign out dir holds $nf traces, want exactly 1"
		otrace=$(find "$own/$row" -name trace.txt -type f 2>/dev/null | sort) ||
			fail "portable-foreign: row $row: cannot list this build's out dir $own/$row"
		no=$(printf '%s\n' "$otrace" | grep -c . || true)
		[ "$no" -eq 1 ] || fail "portable-foreign: row $row: this build recorded $no traces, want exactly 1"
		fg=$(portable_guest "$ftrace") || fail "portable-foreign: row $row: cannot read the foreign trace header"
		og=$(portable_guest "$otrace") || fail "portable-foreign: row $row: cannot read this build's trace header"
		[ -n "$fg" ] || fail "portable-foreign: row $row: the foreign trace header names no guest_sha256"
		[ -n "$og" ] || fail "portable-foreign: row $row: this build's trace header names no guest_sha256"
		[ "$fg" = "$og" ] || fail "portable-foreign: row $row: the foreign guest_sha256 $fg is not this build's $og"
		n=$((n + 1))
	done <"$manifest"
	[ "$n" -eq "$replayable" ] ||
		fail "portable-foreign: checked $n guests, want $replayable (the manifest's trace-bearing rows)"
	echo "portable-foreign: $n guests match this build's"
}

job_portable_foreign() {
	local root work out own log manifest rows replayable errf bundle_dir brow bpkg bwant bclass
	local gp bin ntraces artifact
	root=$PWD
	# Before the record (scripts/portable.sh builds) and the install below: a dirty checkout would
	# build a host the recording did not, and replay would refuse every foreign trace.
	portable_check_tree portable-foreign
	manifest=$root/cmd/mangosim/testdata/portable/manifest.tsv
	artifact=$foreign
	[ -n "$artifact" ] ||
		fail "portable-foreign: no artifact directory given (usage: ci.sh portable-foreign <dir>)"
	out=$artifact/out
	bundle_dir=$artifact/bundle
	[ -d "$out" ] || fail "portable-foreign: the artifact holds no out dir at $out"
	[ -d "$bundle_dir" ] || fail "portable-foreign: the artifact holds no bundle at $bundle_dir"
	work=$(mktemp -d "${TMPDIR:-/tmp}/portable-foreign.XXXXXX") || fail "portable-foreign: mktemp failed"
	own=$work/own
	log=$work/compare.log
	errf=$work/replay.err
	# R22: the environment, the manifest and the artifact are checked before the record and
	# install. The artifact is downloaded outside the checkout (ci.yml puts it under
	# ${{ runner.temp }}/portable-artifact, so the tree stays clean and the build is not stamped
	# +dirty), and the replays run from an empty dir outside any module: copy it into $work first,
	# so neither the replays nor the trace checks read from inside the module (job_portable moves
	# its out dir for the same reason). The foreign out dir must hold exactly the manifest's
	# trace-bearing rows, so a missing, empty or partial artifact fails before any run.
	portable_check_env "$work"
	portable_manifest "$manifest"
	mkdir -p "$work/artifact" || fail "portable-foreign: cannot make $work/artifact"
	cp -R "$out" "$work/artifact/out" || fail "portable-foreign: cannot copy the out dir into $work"
	cp -R "$bundle_dir" "$work/artifact/bundle" || fail "portable-foreign: cannot copy the bundle into $work"
	artifact=$work/artifact
	out=$artifact/out
	bundle_dir=$artifact/bundle
	local found
	found=$(find "$out" -name trace.txt -type f 2>/dev/null) ||
		fail "portable-foreign: cannot list the out dir $out"
	ntraces=$(printf '%s\n' "$found" | grep -c . || true)
	[ "$ntraces" -eq "$replayable" ] ||
		fail "portable-foreign: the foreign out dir holds $ntraces trace.txt files, want $replayable (the manifest's trace-bearing rows)"
	mkdir -p "$own" || fail "portable-foreign: cannot make $own"
	portable_record "$own" "$log" "$rows"

	# The mangosim that replays, installed the way job_portable installs it.
	gp=$(go env GOPATH) || fail "portable-foreign: 'go env GOPATH' failed with rc $?"
	bin=$(go env GOBIN); [ -n "$bin" ] || bin=$gp/bin
	# -trimpath matches scripts/portable.sh's build, so the foreign artifact's exe digest is
	# this job's (HostVersion, when no vcs revision is stamped); a CI checkout stamps the
	# same revision in both.
	go install -trimpath ./cmd/mangosim || fail "portable-foreign: 'go install ./cmd/mangosim' failed"
	[ -x "$bin/mangosim" ] || fail "portable-foreign: go install wrote no $bin/mangosim"

	portable_foreign_guests "$out" "$own" "$manifest" "$replayable"
	portable_replay_rows "$out" "$bin" "$root" "$manifest" "$replayable" "$work/empty" "$errf"
	portable_replay_bundle "$bin" "$root" "$bundle_dir" "$brow" "$bpkg" "$bwant" "$bclass" "$errf"
	cd "$root" || fail "portable-foreign: cannot return to $root"
	rm -rf "$work"
}

# The dispatch: arguments once, at the edge, then the table lookup, then the check every job shares.
# portable-foreign takes the foreign artifact dir as a second argument; every other job takes none.
[ $# -ge 1 ] || usage
[ "$1" != --jobs ] || { [ $# -eq 1 ] || usage; printf '%s\n' "${jobs[@]}"; exit 0; }
in_jobs "$1" || usage
case $# in
1) ;;
2) [ "$1" = portable-foreign ] || usage; foreign=$2 ;;
*) usage ;;
esac
fn=job_${1//-/_}
declare -F "$fn" >/dev/null || fail "$1: in the job table, but scripts/ci.sh defines no $fn function"
job=$1
# R3: portable-foreign's one argument is a path, parsed at the edge before the cd below, so a
# relative one means the caller's cwd. The job resolves it here (the replays run after a cd to
# an empty dir, where a relative path would name nothing).
if [ -n "$foreign" ]; then
	[ -d "$foreign" ] || fail "portable-foreign: the artifact directory '$foreign' does not exist"
	foreign=$(cd "$foreign" && pwd -P) || fail "portable-foreign: cannot resolve the artifact directory '$foreign'"
fi
cd "$(dirname "$0")/.." || fail "cannot cd to the module root (the directory above scripts/)"
toolchain
"$fn"
