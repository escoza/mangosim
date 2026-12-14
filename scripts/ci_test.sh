#!/usr/bin/env bash
# Tests for scripts/ci.sh, the CI entry point, and .github/workflows/ci.yml, the workflow that
# runs it (bash only: no Go ever runs). The fake toolchain of scripts/fakego.sh answers what
# scripts/pingate.sh asks of `go`; a wrapper written here (mkfake) adds what ci.sh asks itself
# (env, list, test, install) and the mangosim that `go install` "builds". Every row first
# refuses to run unless `command -v go` resolves to the fake, and every call of the fake go and
# the fake mangosim is one line of a log the rows compare with. ci.sh always runs as the
# scripts/ci.sh of a fixture module root (mkroot) that holds the real go.mod, the real
# hashcheck-fastpath.sh, the real scripts/pingate.sh, the raft modfile it builds with and a stub
# lint.sh, so a mutated copy given as the argument is tested the same way. Rows:
#   table   --jobs prints the table (well-formed names, once each, no go needed); every name has
#           its job_<name> function and every job_ function its name; rc 2 and the usage line
#           for no argument, two, an unknown name and the near-misses of --jobs and of a job
#           name (a prefix, an extension, another case, a blank, two words), with nothing run
#   run     each job with every fake answering well: rc 0, `ci: <job> OK` last, and the exact
#           call log (lint runs lint.sh; test lists, splits and tests the rest in order;
#           test-host its one package, test-cmd-<k> the list and its shard; pin the gate's two builds; quickstart the
#           docs' commands in order with ci.sh's own GOPATH read, the eval in effect for the
#           last; portable-foreign with a relative artifact path from the module root (the
#           workflow's form) and from another directory, both replaying the copy in the job's
#           work dir)
#   fails   a failing command ends its job with `ci: <job> FAILED (rc N)` and nothing run after
#           it: lint.sh, go test in each test job, a wrong pin (HASH MISMATCH, never OK), and
#           each quickstart command in turn, a failed `mangosim env` among them (its rc is not
#           dropped by the eval); and the portable job's planted inputs: a manifest exit and a
#           bundle exit that differ from the replay's, an empty dir inside a go.mod or go.work
#           (including one reached through a symlink inside the module, which only the logical
#           path names), a `go env GOMOD` that names a module, a GOWORK other than off, a moved
#           out dir whose trace count is not the manifest's, a verdict on stderr only (a step-3
#           row's and the bundle's), an unanchored line, a wrong class, and no verdict line
#           for a step-3 exec row, the raft row or the bundle (the bundle's and each verdict
#           check's mutant killers); a missing row dir (the count still the manifest's) names
#           the row dir instead of dying silently in find under pipefail
#   hostchange  a replaying host that differs: the raft "despite the change ... the run violates
#           (exit 1)" line and the exec/bundle identical line with the unverifiable-host note
#           pass the portable and portable-foreign jobs; a near-miss (identical but no
#           violation, DIFFERS, INCONCLUSIVE, a differs exec line with the note) is refused
#   dirty   the portable and portable-foreign jobs in a git checkout: a clean tree runs, and an
#           untracked or modified file is refused before the record or install naming +dirty (the
#           build would stamp <rev>+dirty and replay would refuse the trace); outside a checkout
#           nothing is checked
#   toolchain  first in every job: a go that reports another version fails every job naming
#           both versions, after `go env GOVERSION` and nothing else. The go.mod line (absent,
#           doubled, a trailing blank or tab, CR, a comment, two words, a leading blank, a tab
#           separator, another case, the word extended, a directory, missing) and GOVERSION
#           (newer, older, a prefix, an extension, rc 1, no go on PATH, empty, a blank, two
#           lines, a trailing blank, CR) are each refused; the equal pair passes
#   pin     the read of the real hashcheck-fastpath.sh is printed once and equals the private
#           CI file's PIN_SEED/WANT_PIN when this checkout has one (SKIP in an exported tree);
#           the shape tables of scripts/shapes_test.sh for <seed> (num) and <hash> (hex) written
#           into the fixture: a reject row is refused by ci.sh before any build, an accept row
#           reaches the gate; the file's shapes (absent, a directory, empty, one line, doubled,
#           CR, a trailing blank, a comment, the word extended, another order); an empty read
#           is refused by ci.sh itself, never handed to the gate
#   shards  test-cmd-<k>, one shard per test-cmd-<k> name of --jobs: over listings of as many
#           tests as shards, 5 and 8 (a benchmark among them, and a test named TestBenchmarkX)
#           the shards' -run names are disjoint and their union is the sorted list minus
#           benchmarks and TestPortableCorpus (the portable job's: it needs the corpus and under
#           CI refuses to run without MANGOSIM_PORTABLE_OUT); a failed list, nothing listed, one test, one fewer than the shards (with
#           and without a benchmark), and each malformed line
#           (FAIL, a result line, a blank-led or two-word name, a lower-case name) fail the job
#           with no test run
#   list    the fail-closed package split of `test`: each go list failing or empty, host or
#           cmd/mangosim missing from ./..., nothing left, one package left, a blank line
#   quickstart  the docs' lines are in ci.sh verbatim, in the docs' order (read by
#           quickstart_docs_check of scripts/quickstart_docs_lib.sh, which lint.sh's quickstart-docs
#           section runs too, from
#           docs/quickstart.md 1-2 and the doccheck fences of docs/exec.md, whose eval line ci.sh
#           runs split in two); GOBIN set and unset; an older mangosim already on PATH does not
#           win, nor does it when `go env GOPATH` fails (the PATH line's export drops that rc);
#           an install that writes no binary stops the job at command -v
#   portable  the corpus record runs (scripts/portable.sh, stubbed here) and the compare go test
#           runs after it with MANGOSIM_PORTABLE_OUT, which the fake go records; a record that
#           fails stops the job before the compare; a compare whose log holds no
#           `--- PASS: TestPortableCorpus` fails the job (a renamed or skipped test must not pass
#           vacuously), and so does one whose log holds no `portable: compared N rows` with N the
#           fixture manifest's row count (a comparison that did not run). After the compare the
#           job installs mangosim, reports one failing row into a bundle, moves the out dir and
#           replays every trace-bearing row and the bundle from an empty dir outside any module
#           or workspace (the fake mangosim prints the row's verdict line and exits its code,
#           records $PWD and GOWORK/GOFLAGS, and fails a path that does not exist, so a
#           reordered mv fails the suite); a replay whose exit differs from the manifest's fails
#           the job, and so does an empty dir that has a go.mod or go.work in a parent of its
#           logical or physical path (a symlinked TMPDIR included), a `go env GOMOD` there
#           naming a module, a GOWORK naming anything but off, or a moved out dir whose
#           trace.txt count is not the manifest's trace-bearing row count. The manifest's
#           passing row is last, so the bundle's exit compare cannot read the loop's leftover.
#           portable-foreign, on an artifact another run recorded (mkforeign): the same record,
#           guest_sha256, count and replay checks, with a row for each refusal: a missing
#           artifact dir, no out dir, an empty out dir, no bundle, a foreign guest_sha256 that is
#           not this build's, an extra trace, no verdict line, and a bundle exit that differs
#   workflow  every matrix entry has exactly one job:, os: and minutes: (wf_entries, which prints
#           a ? for what is missing, repeated or malformed); the ubuntu-latest entries' jobs ==
#           `ci.sh --jobs` minus portable-foreign (its own job); every os is ubuntu-latest,
#           ubuntu-24.04-arm or macos-latest; there is no ubuntu-24.04-arm matrix entry (linux/arm64
#           is the separate portable-foreign job) and no macos-latest entry (macOS runs on CircleCI
#           for release tags only); no (job, os) pair twice; every uses: is one of five actions
#           (checkout, setup-go, upload-artifact, download-artifact, codecov) at a 40-hex SHA, in
#           the pinned multiset; every run: is one of three allowed lines; the if: lines are the
#           codecov upload's and the portable upload's; continue-on-error is the codecov upload's
#           alone; on, the permissions block, concurrency, the job name and runs-on (both read the
#           matrix's os) as written; the separate portable-foreign job needs ci, runs on
#           ubuntu-24.04-arm under 30 minutes, downloads and uploads the artifact through the
#           pinned actions, and its run: line does not swallow a failure; the toolchain step
#           prints go.mod's line, the version ci.sh accepts, and setup-go reads each job's id.
#           These rows read lines; internal/codecheck's TestCIWorkflow parses the file with a YAML
#           parser, as GitHub does, and checks the parsed tree (a file GitHub cannot parse runs
#           no job)
# Usage: ci_test.sh [ci.sh]   default: the ci.sh next to this file, so a mutated copy can be
#                             tested directly; CI_SH=<path> is the env form (not CI: CI runners set CI=true), WF=<path> the
#                             workflow's (default .github/workflows/ci.yml of this module)
set -u
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/.." && pwd)
. "$here/fakego.sh"
. "$here/shapes_test.sh"
. "$here/quickstart_docs_lib.sh" # quickstart_docs_check: the quickstart-docs row, and lint.sh's section
CI=${1:-${CI_SH:-$here/ci.sh}}
WF=${WF:-$root/.github/workflows/ci.yml}

arm_jobs="" # no ubuntu-24.04-arm matrix entry: linux/arm64 is the separate portable-foreign job (t_wf_foreign)
mac_jobs="" # the jobs the workflow's macos-latest entries must be, in order: none since 2026-12-09 (macOS runs on CircleCI for release tags, .circleci/config.yml)
separate_jobs="portable-foreign" # the ci.sh job with its own ci.yml job (needs: ci); not a matrix entry

pass=0
fail=0
TDIR= FBIN= FX= OUT= CALLS= TOOL= OTHER= OLDER=
export FAKE_GOPATH FAKE_GOVERSION CALLS

t() { # <name> <function>: fresh fakes and fixture, one test function, clean up
	local name=$1
	shift
	setup || { echo "ci_test: FAIL $name (setup failed)" >&2; fail=$((fail + 1)); return; }
	if "$@"; then
		echo "ci_test: PASS $name"
		pass=$((pass + 1))
	else
		echo "ci_test: FAIL $name" >&2
		fail=$((fail + 1))
	fi
	rm -rf "$TDIR"
}

setup() {
	TDIR=$(mktemp -d "${TMPDIR:-/tmp}/citest.XXXXXX") || { echo "  mktemp failed"; return 1; }
	TOOL=$(/usr/bin/sed -n 's/^toolchain //p' "$root/go.mod") || { echo "  cannot read go.mod"; return 1; }
	# the versions either side of the toolchain line's, and its prefix: never the line itself
	OTHER=${TOOL%.*}.$((${TOOL##*.} + 1))
	OLDER=${TOOL%.*}.$((${TOOL##*.} - 1))
	FAKE_GOVERSION=$TOOL
	FAKE_GOPATH=$TDIR/gopath
	CALLS=$TDIR/calls
	: >"$CALLS"
	FBIN=$TDIR/bin
	mkfake "$FBIN" "$TDIR/mangosim.src" || { echo "  mkfake failed"; return 1; }
	FX=$TDIR/mod
	mkroot "$FX" || { echo "  mkroot failed (is the ci.sh under test missing?)"; return 1; }
	# the fake go reads the corpus row count the portable job's compared line must match, and
	# the fake mangosim reads the raft row so its replay prints that row's verdict line
	MANIFEST=$FX/cmd/mangosim/testdata/portable/manifest.tsv
	export MANIFEST
	printf 'MANIFEST=%s\n' "$MANIFEST" >>"$FBIN/fake.env"
	fakego_is_on_path "$FBIN" || { echo "  the fake go is not the go on PATH; refusing (a real go must never run here)"; return 1; }
}

defpkgs() { # <dir>: the default answers of the fake `go list`: ./... (six packages of the
	# real module path; host and cmd/mangosim are second and third), ./host and ./cmd/mangosim
	local dir=$1
	printf '%s\n' \
		'go.escoza.com/mangosim' \
		'go.escoza.com/mangosim/cmd/mangosim' \
		'go.escoza.com/mangosim/host' \
		'go.escoza.com/mangosim/internal/codecheck' \
		'go.escoza.com/mangosim/kv' \
		'go.escoza.com/mangosim/sim' >"$dir/pkgs"
	echo 'go.escoza.com/mangosim/host' >"$dir/host.pkg"
	echo 'go.escoza.com/mangosim/cmd/mangosim' >"$dir/cmd.pkg"
	# `go test -list .` of cmd/mangosim: unsorted, with a benchmark, which no shard runs
	printf '%s\n' TestB TestA BenchmarkZ ExampleC FuzzD TestE TestF >"$dir/tests"
}

mkfake() { # <dir> <mangosim template>: this suite's fake toolchain. <dir>/go answers what ci.sh asks of `go` itself
	# (env, list, test, install) and hands the rest to the fake of scripts/fakego.sh at
	# <dir>/fakego/go (version, build: what scripts/pingate.sh asks). The <mangosim template>,
	# kept off PATH, is the command the fake install installs. The paths are in <dir>/fake.env;
	# FAKE_GOPATH and
	# FAKE_GOVERSION come from the environment; every call is one line of $CALLS.
	local dir=$1
	mkdir -p "$dir" || return 1
	mkfake_go "$dir/fakego" || return 1
	defpkgs "$dir" || return 1
	cat >"$dir/fake.env" <<ENV
FAKEGO=$dir/fakego/go
MG=$2
PKGS=$dir/pkgs
HOSTPKG=$dir/host.pkg
CMDPKG=$dir/cmd.pkg
TESTLIST=$dir/tests
ENV
	cat >"$dir/go" <<'FAKE'
#!/usr/bin/env bash
# the fake go of scripts/ci_test.sh
set -u
. "$(dirname "$0")/fake.env"
printf 'go %s\n' "$*" >>"${CALLS:?}"
case ${1:-} in
env)
	case ${2:-} in
	GOVERSION)
		[ -z "${FAKE_ENV_FAIL:-}" ] || { echo "fake go: go env failed as asked" >&2; exit "$FAKE_ENV_FAIL"; }
		if [ -n "${FAKE_GOVERSION_RAW+x}" ]; then printf '%s' "$FAKE_GOVERSION_RAW"; else echo "${FAKE_GOVERSION:?}"; fi ;;
	GOBIN) echo "${FAKE_GOBIN:-}" ;;
	GOMOD) # the portable job's decisive outside-a-module check: /dev/null from the
		# fixture's empty dir; FAKE_GOMOD plants a module's go.mod
		echo "${FAKE_GOMOD:-/dev/null}" ;;
	GOPATH)
		# FAKE_GOPATH_FAIL=<n>: the nth call and every later one fail
		if [ -n "${FAKE_GOPATH_FAIL:-}" ] && [ "$(/usr/bin/grep -c '^go env GOPATH$' "$CALLS")" -ge "$FAKE_GOPATH_FAIL" ]; then
			echo "fake go: go env GOPATH failed as asked" >&2
			exit 1
		fi
		echo "${FAKE_GOPATH:?}" ;;
	*) exit 3 ;;
	esac ;;
list)
	if [ "${FAKE_LIST_FAIL:-}" = all ] || [ "${FAKE_LIST_FAIL:-}" = "${2:-}" ]; then
		echo "fake go: go list ${2:-} failed as asked" >&2
		exit 1
	fi
	case ${2:-} in
	./...) cat "$PKGS" ;;
	./host) cat "$HOSTPKG" ;;
	./cmd/mangosim) cat "$CMDPKG" ;;
	*) exit 3 ;;
	esac ;;
install)
	[ "${FAKE_INSTALL_RC:-0}" -eq 0 ] || { echo "fake go: go install failed as asked" >&2; exit "$FAKE_INSTALL_RC"; }
	[ -z "${FAKE_INSTALL_SKIP:-}" ] || exit 0
	dest=${FAKE_GOBIN:-$FAKE_GOPATH/bin} # GOBIN is the binary's own directory
	mkdir -p "$dest" && cp "$MG" "$dest/mangosim" ;;
test)
	if [ "${2:-}" = -list ]; then
		[ "${FAKE_TESTLIST_RC:-0}" -eq 0 ] || { echo "fake go: go test -list failed as asked" >&2; exit "$FAKE_TESTLIST_RC"; }
		cat "$TESTLIST"
		printf 'ok  \tgo.escoza.com/mangosim/cmd/mangosim\t0.010s\n'
		exit 0
	fi
	[ -z "${FAKE_MANGOSIM_ENV:-}" ] || printf 'go test: mangosim env in effect (%s)\n' "$FAKE_MANGOSIM_ENV" >>"$CALLS"
	[ "${FAKE_TEST_RC:-0}" -eq 0 ] || { echo "fake go: go test failed as asked" >&2; exit "$FAKE_TEST_RC"; }
	# ci.sh's portable job requires the compare test's PASS line and the row count it compared;
	# FAKE_PORTABLE_NO_PASS models a go test that ran but printed no PASS line (a renamed or
	# skipped test), FAKE_PORTABLE_NO_COMPARED one that printed no compared line, and
	# FAKE_PORTABLE_SHORT one that compared one row fewer than the manifest holds. The
	# variable is recorded in the call log, so a ci.sh that drops it is caught even here.
	if [[ "$*" == *TestPortableCorpus* ]]; then
		printf 'go test: MANGOSIM_PORTABLE_OUT=%s\n' "${MANGOSIM_PORTABLE_OUT:-}" >>"$CALLS"
		if [ -n "${MANGOSIM_PORTABLE_OUT:-}" ] && [ -z "${FAKE_PORTABLE_NO_COMPARED:-}" ]; then
			echo "    portable_test.go:1: portable: compared $(awk -F'\t' 'NF > 0 && $1 !~ /^#/ { n++ } END { print n+0 - ("'"${FAKE_PORTABLE_SHORT:-}"'" != "") }' "$MANIFEST") rows"
		fi
		[ -n "${FAKE_PORTABLE_NO_PASS:-}" ] || echo "--- PASS: TestPortableCorpus (0.00s)"
	fi ;;
*) exec "$FAKEGO" "$@" ;;
esac
FAKE
	cat >"$2" <<'FAKE'
#!/usr/bin/env bash
# the mangosim that the fake install installs (scripts/ci_test.sh); written off PATH, so that
# nothing but the installed copy is ever found on it
set -u
printf 'mangosim %s\n' "$*" >>"${CALLS:?}"
case ${1:-} in
test)
	[ "${FAKE_MANGOSIM_RC:-0}" -eq 0 ] || { echo "fake mangosim: test failed as asked" >&2; exit "$FAKE_MANGOSIM_RC"; } ;;
env) # the export line, then the asked rc: a failed env that still printed is the case under test
	echo 'export FAKE_MANGOSIM_ENV=1'
	exit "${FAKE_MANGOSIM_ENV_RC:-0}" ;;
replay) # the portable job's replay: the manifest row's verdict line, then its exit
	# The path it is given (a trace file or a bundle directory) must exist, so a
	# reordered mv in ci.sh fails here instead of replaying a stale path; -dir must be a
	# directory. FAKE_REPLAY_NO_VERDICT=<exec|raft|bundle|all> prints no verdict line;
	# FAKE_REPLAY_STDERR sends a step-3 verdict to stderr only, FAKE_BUNDLE_STDERR the
	# bundle's; FAKE_REPLAY_UNANCHORED prints a line that holds the words but is not
	# replay's verdict; FAKE_REPLAY_WRONG_CLASS prints another class. FAKE_BUNDLE_RC
	# overrides the bundle replay's exit. FAKE_REPLAY_HOSTCHANGE=<raft|exec|bundle> prints the
	# host-changed form of that row's verdict (the real strings from cmd/mangosim's
	# reportReplay and host.ReplayHostIdentical/ReplayChecksNote/ReplayHostUnverifiableNote);
	# FAKE_REPLAY_NEARMISS=<raft-clean|raft-differs|raft-inconclusive|exec-differs> prints a
	# line that looks like it but is not an identical violating trace.
	last= dir= prev= isbundle=
	for a in "$@"; do
		[ "$prev" = -dir ] && dir=$a
		prev=$a
		last=$a
	done
	[ -e "$last" ] || { echo "fake mangosim: replay path does not exist: $last" >&2; exit 2; }
	[ -z "$dir" ] || [ -d "$dir" ] || { echo "fake mangosim: replay -dir is not a directory: $dir" >&2; exit 2; }
	# Where and under what environment the replay ran: the job must cd to the empty
	# dir, and set GOWORK=off with GOFLAGS unset.
	printf 'mangosim replay env pwd=%s GOWORK=%s GOFLAGS=%s\n' "$PWD" "${GOWORK-unset}" "${GOFLAGS-unset}" >>"${CALLS:?}"
	row= kind= class= rc=1
	if [ -d "$last" ]; then
		isbundle=1
		row=$(cat "$last/.fakerow" 2>/dev/null || true)
		rc=${FAKE_BUNDLE_RC:-1}
	fi
	if [ -z "$row" ]; then
		if [ -n "${MANIFEST:-}" ] && [ -f "$MANIFEST" ]; then
			# cut, not read: a tab is IFS whitespace, so read would drop the
			# manifest's empty env field and shift every field after it
			while IFS= read -r ln; do
				case $ln in '' | '#'*) continue ;; esac
				r=$(printf '%s\n' "$ln" | cut -f1)
				case $last in */"$r"/*) row=$r; kind=$(printf '%s\n' "$ln" | cut -f2); class=$(printf '%s\n' "$ln" | cut -f9) ;; esac
			done <"$MANIFEST"
		fi
	else
		kind=$(awk -F'\t' -v r="$row" 'NF > 0 && $1 !~ /^#/ && $1 == r { print $2; exit }' "$MANIFEST")
		class=$(awk -F'\t' -v r="$row" 'NF > 0 && $1 !~ /^#/ && $1 == r { print $9; exit }' "$MANIFEST")
	fi
	[ -n "$row" ] || { echo "fake mangosim: replay path names no manifest row: $last" >&2; exit 2; }
	nov=${FAKE_REPLAY_NO_VERDICT:-}
	if [ "$nov" = all ] ||
		{ [ -n "$isbundle" ] && [ "$nov" = bundle ]; } ||
		{ [ -z "$isbundle" ] && [ "$nov" = "$kind" ]; }; then
		exit "$rc"
	fi
	wrong=
	[ -z "${FAKE_REPLAY_WRONG_CLASS:-}" ] || wrong=1
	[ -n "$isbundle" ] && { [ -z "${FAKE_BUNDLE_WRONG_CLASS:-}" ] || wrong=1; }
	hc=${FAKE_REPLAY_HOSTCHANGE:-}
	nm=${FAKE_REPLAY_NEARMISS:-}
	if [ "$kind" = raft ]; then
		line="  replay: trace identical to $last, and the run violates, as recorded (exit 1: the failure is reproduced)"
		[ -z "$wrong" ] || line="  replay: trace identical to $last, no violations"
		[ "$hc" != raft ] || line="  replay: trace identical to $last despite the change (host changed from exe:652ec5bcfcb3 to probe-other-host): it did not affect this trace (trace identical (the system did the same thing); violations above come from this mangosim's checks and were not compared with the recording); the run violates (exit 1)"
		case $nm in
		raft-clean) line="  replay: trace identical to $last despite the change (host changed from exe:652ec5bcfcb3 to probe-other-host): it did not affect this trace (trace identical (the system did the same thing); violations above come from this mangosim's checks and were not compared with the recording), no violations" ;;
		raft-differs) line="  replay: trace DIFFERS from $last, and host changed from exe:652ec5bcfcb3 to probe-other-host, so this may be a mangosim behaviour change, not your bug. NOT REPRODUCED: anything reported above is from this run, not the recorded one. Replay with the mangosim that wrote the trace (same commit) to tell the two apart." ;;
		raft-inconclusive) line="  replay: trace identical to $last despite the change (host changed from exe:652ec5bcfcb3 to probe-other-host): it did not affect this trace (trace identical (the system did the same thing); violations above come from this mangosim's checks and were not compared with the recording), and the run is INCONCLUSIVE: a check could not decide, so this is not a pass (exit 1)" ;;
		esac
	else
		[ -z "$wrong" ] || class=pass
		line=$(printf 'mangosim replay: exec:%s seed 1: identical trace %064d; class %s' "$row" 0 "$class")
		[ -z "${FAKE_REPLAY_UNANCHORED:-}" ] || line="note: an identical trace was seen, but this is not the verdict"
		if [ "$hc" = exec ] || { [ -n "$isbundle" ] && [ "$hc" = bundle ]; }; then
			# an unverifiable host: the identical line carries the note, and the warning goes to stderr
			line="$line; the mangosim that recorded the trace could not be identified"
			printf 'warning: cannot verify that this mangosim matches the one that wrote %s (host: trace has exe:652ec5bcfcb3, this build has probe-other-host). Replaying anyway; the result says whether the trace still matches. Pass -strict-host to refuse instead.\n' "$last" >&2
		fi
		[ "$nm" != exec-differs ] ||
			line=$(printf 'mangosim replay: exec:%s seed 1: trace differs (got %064d, want %064d); class %s; the mangosim that recorded the trace could not be identified' "$row" 0 0 "$class")
	fi
	if [ -n "${FAKE_REPLAY_STDERR:-}" ] || { [ -n "$isbundle" ] && [ -n "${FAKE_BUNDLE_STDERR:-}" ]; }; then
		printf '%s\n' "$line" >&2
	else
		printf '%s\n' "$line"
	fi
	exit "$rc" ;;
report) # `report -o DIR TRACE`: make DIR, as the real writer does, so the job can move it;
	# the trace it is given must exist, so a reordered mv fails here
	out= last= prev=
	for a in "$@"; do
		[ "$prev" = -o ] && out=$a
		prev=$a
		last=$a
	done
	[ -n "$out" ] || { echo 'fake mangosim: report with no -o' >&2; exit 2; }
	[ -f "$last" ] || { echo "fake mangosim: report trace does not exist: $last" >&2; exit 2; }
	row=
	if [ -n "${MANIFEST:-}" ] && [ -f "$MANIFEST" ]; then
		while IFS= read -r ln; do
			case $ln in '' | '#'*) continue ;; esac
			r=$(printf '%s\n' "$ln" | cut -f1)
			case $last in */"$r"/*) row=$r ;; esac
		done <"$MANIFEST"
	fi
	mkdir -p "$out" || exit 2
	[ -z "$row" ] || printf '%s\n' "$row" >"$out/.fakerow"
	echo "mangosim report: wrote $out" ;;
*) exit 3 ;;
esac
FAKE
	chmod +x "$dir/go" "$2"
}

mkroot() { # <dir>: the fixture module root: the ci.sh under test beside the real pingate.sh and
	# the raft modfile it builds with, the real go.mod and hashcheck-fastpath.sh, a stub lint.sh
	local d=$1
	mkdir -p "$d/scripts" "$d/targets/raft/modfiles" "$d/cmd/mangosim/testdata/portable" "$d/examples/flaky" || return 1
	cp "$CI" "$d/scripts/ci.sh" && cp "$here/pingate.sh" "$d/scripts/" || return 1 # CI= may name a copy under another name
	cp "$root/targets/raft/modfiles/raft-4c8f61a.mod" "$d/targets/raft/modfiles/" || return 1
	cp "$root/go.mod" "$root/hashcheck-fastpath.sh" "$d/" || return 1
	cat >"$d/lint.sh" <<STUB
#!/usr/bin/env bash
echo "stub lint.sh ran" >>"$d/lint.ran"
exit "\${STUB_LINT_RC:-0}"
STUB
	# the corpus recorder the portable and portable-foreign jobs call: the real one builds and
	# runs the corpus, so the fixture only proves the jobs call it (its own run is theirs). It
	# writes one trace.txt per non-pass row, with the header line the foreign job's guest_sha256
	# check reads; STUB_PORTABLE_GUEST overrides the guest it records (the mismatch plant).
	cat >"$d/scripts/portable.sh" <<STUB
#!/usr/bin/env bash
echo "stub portable.sh ran: \$*" >>"$d/portable.ran"
if [ -n "\${STUB_PORTABLE_RC:-}" ]; then exit "\$STUB_PORTABLE_RC"; fi
out=
if [ "\${1:-}" = record ] && [ "\${2:-}" = --out ]; then out=\${3:-}; fi
[ -n "\$out" ] || exit 0
guest=\${STUB_PORTABLE_GUEST:-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa}
while IFS= read -r ln; do
	case \$ln in '' | '#'*) continue ;; esac
	# cut, not read: a tab is IFS whitespace, so read would drop the manifest's empty
	# env field and shift want_class, giving a passing row a trace
	row=\$(printf '%s\n' "\$ln" | cut -f1)
	[ "\$(printf '%s\n' "\$ln" | cut -f9)" = pass ] && continue
	# STUB_PORTABLE_SKIP_ROW: write no trace for that row, so a row dir is missing while the
	# trace count (with STUB_PORTABLE_EXTRA_TRACE) still matches the manifest's
	[ "\$row" != "\${STUB_PORTABLE_SKIP_ROW:-}" ] || continue
	mkdir -p "\$out/\$row" && printf '# mangosim-trace-header {"guest_sha256":"%s"}\n' "\$guest" >"\$out/\$row/trace.txt" || exit 1
done <"$d/cmd/mangosim/testdata/portable/manifest.tsv"
# STUB_PORTABLE_EXTRA_TRACE: one trace.txt no manifest row names, so the job's moved-out-dir
# trace count is not the manifest's trace-bearing row count
[ -z "\${STUB_PORTABLE_EXTRA_TRACE:-}" ] || { mkdir -p "\$out/extra" && : >"\$out/extra/trace.txt"; } || exit 1
STUB
	# the corpus manifest the portable job counts; the fake go prints the same count, so a job
	# that requires the wrong number fails. A passing row is last, so the bundle's exit compare
	# cannot read the replay loop's leftover want_exit (0) instead of the bundle row's (1).
	printf '# the fixture corpus\na\texec\tnone\t\t./examples/flaky\tTestFetch\t91\t1\tfail\nb\traft\tnone\t\traftguest\t-\t415\t1\tviolation\nc\texec\tnone\t\t./examples/flaky\tTestFixed\t7\t0\tpass\n' \
		>"$d/cmd/mangosim/testdata/portable/manifest.tsv" || return 1
	chmod +x "$d/lint.sh" "$d/scripts/portable.sh"
}

mkforeign() { # <dir>: a foreign artifact as another run's portable job wrote it: out/ (the
	# recorded out dir, with one header-bearing trace per non-pass row) and bundle/ (the report
	# bundle the fake mangosim's bundle replay reads). STUB_PORTABLE_GUEST in the caller's
	# environment sets the guest the foreign traces record, for the mismatch plant.
	local d=$1
	mkdir -p "$d" || return 1
	bash "$FX/scripts/portable.sh" record --out "$d/out" || return 1
	mkdir -p "$d/bundle" || return 1
	printf 'a\n' >"$d/bundle/.fakerow" || return 1
}

cir() { # [VAR=val...] -- [ci.sh arguments...]: one run of the fixture's scripts/ci.sh; sets OUT
	# to everything it printed; returns THAT run's rc
	local -a envs=()
	while [ $# -gt 0 ] && [ "$1" != -- ]; do envs+=("$1"); shift; done
	shift
	local rc=0
	# bash by its absolute path, so a row may hand ci.sh a PATH that holds no go (nor bash).
	# The GitHub identity is blanked: the portable job's bundle identity would otherwise differ
	# between a developer's shell and the fixture's expected calls.
	OUT=$(env PATH="$FBIN:$PATH" TMPDIR="$TDIR" GITHUB_SHA= GITHUB_SERVER_URL= GITHUB_REPOSITORY= ${envs[@]+"${envs[@]}"} "$BASH" "$FX/scripts/ci.sh" "$@" 2>&1) || rc=$?
	return "$rc"
}

no() { echo "  $*"; return 1; } # one failure reason
has() { printf '%s\n' "${OUT//$'\r'/}" | /usr/bin/grep -q -- "$1"; } # a CR in the output is not matched
lastis() { [ "$(printf '%s\n' "$OUT" | tail -n 1)" = "$1" ]; }
calls() { cat "$CALLS"; } # one line per call of the fake go and the fake mangosim
built() { /usr/bin/grep -c '^go build ' "$CALLS" || true; } # the gate's builds

setpin() { # <seed> <hash>: a pin file of exactly the two default lines (a value may hold a
	# newline or a CR: that is the shape under test)
	hc "pin=\${PIN_SEED:-$1}" "want1=\${WANT_PIN:-$2}"
}

hc() { # <lines...>: the fixture's pin file, raw; no line: an empty file
	if [ $# -eq 0 ]; then : >"$FX/hashcheck-fastpath.sh"; else printf '%s\n' "$@" >"$FX/hashcheck-fastpath.sh"; fi
}

fhash() { fakego_hash "$1" "$FAKE_GOVERSION"; } # the fake gate's hash for a seed, with this run's Go

settool() { # <the toolchain line, or empty to remove it>: rewrite the fixture's go.mod
	local t=$1
	T="$t" awk '!/^toolchain / { print; next } ENVIRON["T"] != "" { print ENVIRON["T"] }' "$FX/go.mod" >"$FX/go.mod.new" && mv "$FX/go.mod.new" "$FX/go.mod"
}

fresh() { # the fixture as setup made it: module root, the fake go's default answers, no call yet
	rm -rf "$FX" "$FAKE_GOPATH"
	: >"$CALLS"
	mkroot "$FX" && defpkgs "$FBIN"
}

private_ci() { # the private CI file of the checkout this module is part of, or nothing: it keeps
	# the other copy of the pin and is not shipped. Its directory carries our forge's name, a
	# word the export scrub rejects in a shipped file, so the path is located by shape, never
	# spelled: a workflows/ci.yml under a dot-directory beside this module's root, other than
	# .github. rc 0 and the path; 1 when there is none (an exported tree); 2 when there are two.
	local f n=0 found=
	for f in "$root"/../.*/workflows/ci.yml; do
		[ -f "$f" ] || continue
		case $f in */.github/*) continue ;; esac
		n=$((n + 1))
		found=$f
	done
	[ "$n" -ne 0 ] || return 1
	[ "$n" -eq 1 ] || { echo "  $n workflow files sit beside this module; the row cannot tell which holds the pin ($found)"; return 2; }
	printf '%s\n' "$found"
}

wf_ok() { [ -f "$WF" ] || { no "no workflow at $WF"; return 1; }; }

# ------------------------------------------------------------------ table and usage
t_table() { # --jobs: the table, well-formed, once each, with no go on PATH; and one function per name
	local rc=0 out n
	local -a names=()
	out=$(env PATH=/nonexistent "$BASH" "$FX/scripts/ci.sh" --jobs 2>&1) || rc=$?
	[ "$rc" -eq 0 ] && [ -n "$out" ] || { no "ci.sh --jobs with no go on PATH: rc=$rc, out: $out"; return 1; }
	mapfile -t names <<<"$out"
	for n in "${names[@]}"; do
		[[ "$n" =~ ^[a-z][a-z0-9-]*$ ]] || { no "job name '$n' is not [a-z][a-z0-9-]*"; return 1; }
		[ "$(printf '%s\n' "${names[@]}" | /usr/bin/grep -cxF -- "$n")" -eq 1 ] || { no "job '$n' is in the table twice"; return 1; }
		/usr/bin/grep -q "^job_${n//-/_}() " "$CI" || { no "job '$n' is in the table but ci.sh defines no job_${n//-/_} function"; return 1; }
	done
	[ "$(/usr/bin/grep -c '^job_[a-z0-9_]*() ' "$CI")" -eq "${#names[@]}" ] ||
		{ no "ci.sh defines $(/usr/bin/grep -c '^job_[a-z0-9_]*() ' "$CI") job_ functions for ${#names[@]} table names"; return 1; }
	# --jobs is not a job: no toolchain check, so no call
	out=$(env PATH="$FBIN:$PATH" "$BASH" "$FX/scripts/ci.sh" --jobs 2>&1) || rc=$?
	[ "$rc" -eq 0 ] && [ ! -s "$CALLS" ] || { no "--jobs called go: $(calls | tr '\n' '|')"; return 1; }
}

t_usage() { # rc 2, the usage line naming the jobs, and nothing run
	local rc bad=0
	usage_case() { # <label> [args...]
		local label=$1
		shift
		rc=0
		cir -- "$@" || rc=$?
		{ [ "$rc" -eq 2 ] && has "^usage: ci.sh <job> \\| ci.sh --jobs   (jobs: .*lint.*test.*test-host.*test-cmd.*pin.*quickstart.*portable)" && [ ! -s "$CALLS" ]; } ||
			{ echo "  '$label': rc=$rc, want 2 with the usage line and nothing run; out: $OUT"; bad=1; }
	}
	usage_case no-argument
	usage_case jobs-with-argument --jobs extra
	usage_case job-with-argument lint extra
	usage_case two-jobs lint pin
	usage_case unknown nope
	usage_case help --help
	usage_case short-help -h
	usage_case jobs-prefix --job
	usage_case jobs-extension --jobsx
	usage_case jobs-leading-dash ---jobs
	usage_case jobs-equals --jobs=
	usage_case jobs-leading-blank ' --jobs'
	usage_case jobs-other-case --Jobs
	usage_case name-prefix test-hos
	usage_case name-extension test-hosts
	usage_case name-other-separator test_host
	usage_case name-other-case Lint
	usage_case name-trailing-blank 'lint '
	usage_case name-leading-blank ' lint'
	usage_case two-words-in-one 'pin lint'
	usage_case two-lines-in-one $'pin\nlint'
	usage_case empty ''
	return "$bad"
}

# ------------------------------------------------------------------ every job, all fakes well
t_run() { # each job: rc 0, `ci: <job> OK` last, and exactly the calls the job is made of
	local j rc bad=0 want='' got='' p=go.escoza.com/mangosim h=$(fhash 7) # a table name with no job function reaches no case branch
	local -a names=() args=()
	mapfile -t names < <(bash "$FX/scripts/ci.sh" --jobs)
	for j in "${names[@]}"; do
		fresh
		case $j in pin) setpin 7 "$h" ;; esac
		args=("$j")
		case $j in
		portable-foreign)
			# the artifact another run recorded; the job takes its directory as the one argument
			foreign=$TDIR/foreign
			mkforeign "$foreign" || { echo "  portable-foreign: cannot make the foreign artifact"; bad=1; continue; }
			args=("$j" "$foreign") ;;
		esac
		rc=0
		cir -- "${args[@]}" || rc=$?
		case $j in
		lint) want=$'go env GOVERSION' ;;
		test) want=$'go env GOVERSION\ngo list ./...\ngo list ./host\ngo list ./cmd/mangosim\ngo test -short -timeout 25m -count=1 -coverprofile=coverage.out '"$p $p/internal/codecheck $p/kv $p/sim" ;;
		test-host) want=$'go env GOVERSION\ngo test -timeout 25m -count=1 ./host/' ;;
		test-cmd-1) want=$'go env GOVERSION\ngo test -list . ./cmd/mangosim/\ngo test -timeout 25m -count=1 -run ^(ExampleC)$ ./cmd/mangosim/' ;;
		test-cmd-2) want=$'go env GOVERSION\ngo test -list . ./cmd/mangosim/\ngo test -timeout 25m -count=1 -run ^(FuzzD)$ ./cmd/mangosim/' ;;
		test-cmd-3) want=$'go env GOVERSION\ngo test -list . ./cmd/mangosim/\ngo test -timeout 25m -count=1 -run ^(TestA)$ ./cmd/mangosim/' ;;
		test-cmd-4) want=$'go env GOVERSION\ngo test -list . ./cmd/mangosim/\ngo test -timeout 25m -count=1 -run ^(TestB)$ ./cmd/mangosim/' ;;
		test-cmd-5) want=$'go env GOVERSION\ngo test -list . ./cmd/mangosim/\ngo test -timeout 25m -count=1 -run ^(TestE)$ ./cmd/mangosim/' ;;
		test-cmd-6) want=$'go env GOVERSION\ngo test -list . ./cmd/mangosim/\ngo test -timeout 25m -count=1 -run ^(TestF)$ ./cmd/mangosim/' ;;
		pin) want=$'go env GOVERSION\ngo build -trimpath -buildvcs=false -modfile=targets/raft/modfiles/raft-4c8f61a.mod -o <w>/guest.wasm ./raftguest\ngo build -o <w>/mangosim ./cmd/mangosim' ;;
		quickstart) want=$'go env GOVERSION\ngo install ./cmd/mangosim\ngo env GOPATH\ngo env GOBIN\ngo env GOPATH\nmangosim test ./examples/httpretry -seeds 1:50 -j 2\nmangosim env\ngo test -count=1 -timeout 0 -exec mangosim exec ./examples/flaky\ngo test: mangosim env in effect (1)' ;;
		portable) want=$(printf '%s\n' \
			'go env GOVERSION' \
			'go env GOMOD' \
			'go test -timeout 25m -count=1 -run ^TestPortableCorpus$ -v ./cmd/mangosim/' \
			'go test: MANGOSIM_PORTABLE_OUT=<out>/recorded' \
			'go env GOPATH' \
			'go env GOBIN' \
			'go install -trimpath ./cmd/mangosim' \
			"mangosim report -repo https://example.invalid/mangosim -commit 0000000000000000000000000000000000000000 -o <out>/bundle-src <out>/recorded/a/trace.txt" \
			"mangosim replay -dir $FX/examples/flaky <out>/moved/recorded/a/trace.txt" \
			'mangosim replay env pwd=<out>/empty GOWORK=off GOFLAGS=unset' \
			'mangosim replay <out>/moved/recorded/b/trace.txt' \
			'mangosim replay env pwd=<out>/empty GOWORK=off GOFLAGS=unset' \
			"mangosim replay -dir $FX/examples/flaky <out>/bundle-moved/bundle" \
			'mangosim replay env pwd=<out>/empty GOWORK=off GOFLAGS=unset') ;;
		portable-foreign) want=$(printf '%s\n' \
			'go env GOVERSION' \
			'go env GOMOD' \
			'go test -timeout 25m -count=1 -run ^TestPortableCorpus$ -v ./cmd/mangosim/' \
			'go test: MANGOSIM_PORTABLE_OUT=<out>/own' \
			'go env GOPATH' \
			'go env GOBIN' \
			'go install -trimpath ./cmd/mangosim' \
			"mangosim replay -dir $FX/examples/flaky <out>/artifact/out/a/trace.txt" \
			'mangosim replay env pwd=<out>/empty GOWORK=off GOFLAGS=unset' \
			"mangosim replay <out>/artifact/out/b/trace.txt" \
			'mangosim replay env pwd=<out>/empty GOWORK=off GOFLAGS=unset' \
			"mangosim replay -dir $FX/examples/flaky <out>/artifact/bundle" \
			'mangosim replay env pwd=<out>/empty GOWORK=off GOFLAGS=unset') ;;
		esac
		# the gate's and the corpus's temp dirs are random: name them <w>/ and <out> in the log
		got=$(calls | /usr/bin/sed -e "s|$TDIR/pingate\.[A-Za-z0-9]*/|<w>/|g" -e "s|$TDIR/portable-foreign\.[A-Za-z0-9]*|<out>|g" -e "s|$TDIR/portable\.[A-Za-z0-9]*|<out>|g")
		{ [ "$rc" -eq 0 ] && lastis "ci: $j OK" && [ "$got" = "$want" ]; } ||
			{ echo "  job $j: rc=$rc, want 0 and last line 'ci: $j OK'; calls want |$(printf '%s' "$want" | tr '\n' '|')| got |$(printf '%s' "$got" | tr '\n' '|')|; out: $OUT"; bad=1; }
		case $j in
		lint) /usr/bin/grep -qx 'stub lint.sh ran' "$FX/lint.ran" || { echo "  lint: lint.sh did not run"; bad=1; } ;;
		pin)
			has "^ci: pin: seed 7, want $h (read from hashcheck-fastpath.sh)$" && has '^determinism gate OK$' &&
				has "^run 2 body sha256: $h$" || { echo "  pin: the read line, the OK line or run 2 is missing: $OUT"; bad=1; } ;;
		quickstart)
			/usr/bin/grep -qxF "$FAKE_GOPATH/bin/mangosim" <<<"$OUT" || { echo "  quickstart: command -v did not print the installed binary: $OUT"; bad=1; } ;;
		portable)
			case $(cat "$FX/portable.ran" 2>/dev/null) in
			"stub portable.sh ran: record --out $TDIR/portable."*) ;;
			*) echo "  portable: scripts/portable.sh was not called with record --out: $(cat "$FX/portable.ran" 2>/dev/null)"; bad=1 ;;
			esac
			# every replay ran in the empty dir, under GOWORK=off and GOFLAGS unset
			local elsewhere
			elsewhere=$(printf '%s\n' "$got" | /usr/bin/grep '^mangosim replay env ' |
				/usr/bin/grep -vx 'mangosim replay env pwd=<out>/empty GOWORK=off GOFLAGS=unset' || true)
			[ -z "$elsewhere" ] || { echo "  portable: a replay ran elsewhere or under another environment: $elsewhere"; bad=1; } ;;
		portable-foreign)
			/usr/bin/grep -q "^stub portable.sh ran: record --out $TDIR/portable-foreign\." "$FX/portable.ran" 2>/dev/null ||
				{ echo "  portable-foreign: scripts/portable.sh was not called with record --out: $(cat "$FX/portable.ran" 2>/dev/null)"; bad=1; }
			# every replay ran in the empty dir, under GOWORK=off and GOFLAGS unset
			local elsewhere
			elsewhere=$(printf '%s\n' "$got" | /usr/bin/grep '^mangosim replay env ' |
				/usr/bin/grep -vx 'mangosim replay env pwd=<out>/empty GOWORK=off GOFLAGS=unset' || true)
			[ -z "$elsewhere" ] || { echo "  portable-foreign: a replay ran elsewhere or under another environment: $elsewhere"; bad=1; } ;;
		esac
	done
	# portable-foreign with a RELATIVE artifact path, called from another directory, the way the
	# workflow calls it: <dir> is resolved against the caller's cwd at the edge (ci.sh then cds
	# to the module root, so an unresolved string would name the wrong tree there), and the
	# artifact is copied into the job's work dir before any replay.
	fresh
	mkdir -p "$TDIR/rel-cwd" && mkforeign "$TDIR/rel-cwd/foreign" ||
		{ echo "  portable-foreign relative: cannot make the artifact"; bad=1; }
	local relrc=0 oldpwd=$PWD
	cd "$TDIR/rel-cwd" || { echo "  portable-foreign relative: cannot enter $TDIR/rel-cwd"; bad=1; }
	cir -- portable-foreign foreign || relrc=$?
	cd "$oldpwd" || { echo "  portable-foreign relative: cannot return to $oldpwd"; bad=1; }
	{ [ "$relrc" -eq 0 ] && lastis 'ci: portable-foreign OK'; } ||
		{ echo "  portable-foreign with a relative path from another directory: rc=$relrc, want 0 and 'ci: portable-foreign OK'; out: $OUT"; bad=1; }
	# a relative artifact path from the module root, where ci.sh cds: the old workflow form and
	# still a hand run's. The artifact is copied into the job's work dir before any replay, so
	# the replay does not read from inside the module (job_portable moves its out dir for the
	# same reason).
	fresh
	mkforeign "$FX/portable-artifact" ||
		{ echo "  portable-foreign workflow form: cannot make the artifact"; bad=1; }
	local wfrc=0
	cd "$FX" || { echo "  portable-foreign workflow form: cannot enter $FX"; bad=1; }
	cir -- portable-foreign portable-artifact || wfrc=$?
	cd "$oldpwd" || { echo "  portable-foreign workflow form: cannot return to $oldpwd"; bad=1; }
	{ [ "$wfrc" -eq 0 ] && lastis 'ci: portable-foreign OK'; } ||
		{ echo "  portable-foreign with the workflow's relative path: rc=$wfrc, want 0 and 'ci: portable-foreign OK'; out: $OUT"; bad=1; }
	return "$bad"
}

t_hostchange() { # a replaying host that differs prints a different verdict line: the raft
	# "despite the change ... the run violates (exit 1)" form and the exec/bundle identical line
	# with the unverifiable-host note are accepted; a near-miss (identical but no violation,
	# DIFFERS, INCONCLUSIVE, or a differs exec line with the note) is still refused
	local rc bad=0
	fresh
	rc=0
	cir FAKE_REPLAY_HOSTCHANGE=raft -- portable || rc=$?
	{ [ "$rc" -eq 0 ] && lastis 'ci: portable OK'; } ||
		{ echo "  portable with the host-changed raft verdict: rc=$rc, want 0; out: $OUT"; bad=1; }
	fresh
	rc=0
	cir FAKE_REPLAY_HOSTCHANGE=exec -- portable || rc=$?
	{ [ "$rc" -eq 0 ] && lastis 'ci: portable OK'; } ||
		{ echo "  portable with the host-changed exec verdict: rc=$rc, want 0; out: $OUT"; bad=1; }
	fresh
	rc=0
	cir FAKE_REPLAY_HOSTCHANGE=bundle -- portable || rc=$?
	{ [ "$rc" -eq 0 ] && lastis 'ci: portable OK'; } ||
		{ echo "  portable with the host-changed bundle verdict: rc=$rc, want 0; out: $OUT"; bad=1; }
	# the same through portable-foreign, which is the job the artifact comes from
	fresh
	mkforeign "$TDIR/hostchange-foreign" || { echo "  portable-foreign host-changed: cannot make the artifact"; bad=1; }
	rc=0
	cir FAKE_REPLAY_HOSTCHANGE=raft -- portable-foreign "$TDIR/hostchange-foreign" || rc=$?
	{ [ "$rc" -eq 0 ] && lastis 'ci: portable-foreign OK'; } ||
		{ echo "  portable-foreign with the host-changed raft verdict: rc=$rc, want 0; out: $OUT"; bad=1; }
	# near-misses: each must still fail the row that checks it
	nm_case() { # <label> <env> <row message>
		fresh
		rc=0
		cir "$2" -- portable || rc=$?
		{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && has "$3" && ! has '^ci: portable OK$'; } ||
			{ echo "  portable with $1: rc=$rc, want 1 naming the row; out: $OUT"; bad=1; }
	}
	nm_case 'a host-changed raft line with no violation' FAKE_REPLAY_NEARMISS=raft-clean 'row b: replay printed no identical-trace verdict line on stdout'
	nm_case 'a host-changed raft DIFFERS line' FAKE_REPLAY_NEARMISS=raft-differs 'row b: replay printed no identical-trace verdict line on stdout'
	nm_case 'a host-changed raft INCONCLUSIVE line' FAKE_REPLAY_NEARMISS=raft-inconclusive 'row b: replay printed no identical-trace verdict line on stdout'
	nm_case 'a host-changed exec DIFFERS line' FAKE_REPLAY_NEARMISS=exec-differs 'row a: replay printed no identical-trace verdict line on stdout'
	return "$bad"
}

t_dirty() { # a git checkout with anything untracked or modified refuses the portable and
	# portable-foreign jobs before the record or install (the build would stamp <rev>+dirty, and
	# replay would refuse the trace); a clean checkout runs both, and outside a checkout (the
	# fixture's usual state, an export copy or a dispatch job dir) nothing is checked
	local bad=0 rc
	fresh
	git -C "$FX" init -q &&
		git -C "$FX" add -A &&
		git -C "$FX" -c user.email=ci@example.invalid -c user.name=ci -c commit.gpgsign=false commit -qm fixture ||
		{ no "cannot make the fixture a git checkout"; return 1; }
	: >"$CALLS"
	rc=0
	cir -- portable || rc=$?
	{ [ "$rc" -eq 0 ] && lastis 'ci: portable OK'; } ||
		{ echo "  portable in a clean git checkout: rc=$rc, want 0; out: $OUT"; bad=1; }
	rm -f "$FX/portable.ran"
	printf 'x\n' >"$FX/untracked"
	: >"$CALLS"
	rc=0
	cir -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' &&
		has '^ci: portable: the working tree is not clean' && has '+dirty' &&
		! /usr/bin/grep -q '^go install' "$CALLS" && [ "$(/usr/bin/grep -c '^go test ' "$CALLS" || true)" -eq 0 ] &&
		! has '^ci: portable OK$'; } ||
		{ echo "  portable in a git checkout with an untracked file: rc=$rc, want 1 naming +dirty and no build; out: $OUT"; bad=1; }
	rm -f "$FX/untracked"
	printf '\n# dirty\n' >>"$FX/lint.sh"
	: >"$CALLS"
	rc=0
	cir -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && has '^ci: portable: the working tree is not clean' && ! has '^ci: portable OK$'; } ||
		{ echo "  portable in a git checkout with a modified file: rc=$rc, want 1 naming the dirty tree; out: $OUT"; bad=1; }
	git -C "$FX" checkout -- lint.sh
	# a `git status` that fails in a checkout is a refusal too: a build that cannot prove its tree
	# is clean must not record
	cat >"$FBIN/git" <<'GIT'
#!/usr/bin/env bash
case $* in
*rev-parse*) echo true; exit 0 ;;
*status*) echo "fake git: status failed" >&2; exit 1 ;;
esac
exit 3
GIT
	chmod +x "$FBIN/git"
	: >"$CALLS"
	rc=0
	cir -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' &&
		has "ci: portable: 'git status --porcelain' failed in the checkout" &&
		[ "$(/usr/bin/grep -c '^go test ' "$CALLS" || true)" -eq 0 ] && ! has '^ci: portable OK$'; } ||
		{ echo "  portable with a failing git status: rc=$rc, want 1 naming the failed status and no build; out: $OUT"; bad=1; }
	rm -f "$FBIN/git"
	# the foreign job refuses the same way, before its record: the artifact is outside the
	# checkout (as ci.yml now downloads it), so only the untracked file dirties the tree
	mkforeign "$TDIR/clean-foreign" || { echo "  dirty: cannot make the foreign artifact"; bad=1; }
	rm -f "$FX/portable.ran"
	: >"$CALLS"
	rc=0
	cir -- portable-foreign "$TDIR/clean-foreign" || rc=$?
	{ [ "$rc" -eq 0 ] && lastis 'ci: portable-foreign OK'; } ||
		{ echo "  portable-foreign in a clean git checkout: rc=$rc, want 0; out: $OUT"; bad=1; }
	rm -f "$FX/portable.ran"
	printf 'x\n' >"$FX/untracked"
	: >"$CALLS"
	rc=0
	cir -- portable-foreign "$TDIR/clean-foreign" || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable-foreign FAILED (rc 1)' &&
		has '^ci: portable-foreign: the working tree is not clean' && has '+dirty' &&
		[ "$(/usr/bin/grep -c '^go test ' "$CALLS" || true)" -eq 0 ] && ! has '^ci: portable-foreign OK$'; } ||
		{ echo "  portable-foreign in a git checkout with an untracked file: rc=$rc, want 1 naming +dirty and no record; out: $OUT"; bad=1; }
	# outside a git checkout there is no revision to stamp, so a dirty-looking tree is not refused
	rm -rf "$FX/.git"
	: >"$CALLS"
	rc=0
	cir -- portable || rc=$?
	{ [ "$rc" -eq 0 ] && lastis 'ci: portable OK'; } ||
		{ echo "  portable outside a git checkout: rc=$rc, want 0; out: $OUT"; bad=1; }
	return "$bad"
}

t_fails() { # a failing command ends its job: the verdict line, and nothing run after it
	local rc bad=0 j zeros
	zeros=$(printf '0%.0s' $(seq 64))
	# lint.sh exits 3
	rc=0
	cir STUB_LINT_RC=3 -- lint || rc=$?
	{ [ "$rc" -eq 3 ] && lastis 'ci: lint FAILED (rc 3)' && [ "$(calls)" = 'go env GOVERSION' ]; } ||
		{ echo "  lint with lint.sh rc 3: rc=$rc, want 3 and the FAILED line; out: $OUT"; bad=1; }
	# go test exits 1 in each test job
	for j in test test-host test-cmd-1 test-cmd-2 test-cmd-3 test-cmd-4 test-cmd-5 test-cmd-6; do
		fresh
		rc=0
		cir FAKE_TEST_RC=1 -- "$j" || rc=$?
		{ [ "$rc" -eq 1 ] && lastis "ci: $j FAILED (rc 1)" && ! has "^ci: $j OK$" && [ "$(/usr/bin/grep -v '^go test -list ' "$CALLS" | /usr/bin/grep -c '^go test ' || true)" -eq 1 ]; } ||
			{ echo "  $j with go test rc 1: rc=$rc, want 1, FAILED last and one go test; out: $OUT"; bad=1; }
	done
	# pin: the gate's verdict is the job's, for a wrong hash and for a raftsim that exits 0
	fresh
	setpin 7 "$zeros"
	rc=0
	cir -- pin || rc=$?
	{ [ "$rc" -eq 1 ] && has 'HASH MISMATCH: seed 7 got '"$(fhash 7)"', want '"$zeros" && lastis 'ci: pin FAILED (rc 1)' && ! has 'ci: pin OK'; } ||
		{ echo "  pin with a wrong hash: rc=$rc, want 1 with HASH MISMATCH and FAILED last; out: $OUT"; bad=1; }
	rc=0
	cir FAKE_RAFTSIM_RC=0 -- pin || rc=$?
	{ [ "$rc" -eq 1 ] && has 'raftsim exit 0, want exactly 1' && lastis 'ci: pin FAILED (rc 1)' && ! has 'ci: pin OK'; } ||
		{ echo "  pin with a raftsim that exits 0: rc=$rc, want 1; out: $OUT"; bad=1; }
	# quickstart: each command in turn, nothing after the one that failed
	qs_fail() { # <label> <calls before the failing one> <env>...: the job stops at the next call
		local label=$1 before=$2
		shift 2
		fresh
		rc=0
		cir "$@" -- quickstart || rc=$?
		{ [ "$rc" -ne 0 ] && lastis "ci: quickstart FAILED (rc $rc)" && ! has 'ci: quickstart OK' && [ "$(calls | /usr/bin/grep -v '^go test: mangosim env' | wc -l)" -eq "$before" ]; } ||
			{ echo "  quickstart, $label: rc=$rc with $(calls | wc -l) calls, want a failure after call $before and nothing more; calls: $(calls | tr '\n' '|'); out: $OUT"; bad=1; }
	}
	qs_fail install-rc1 2 FAKE_INSTALL_RC=1
	qs_fail gopath-rc1 3 FAKE_GOPATH_FAIL=1
	has "^ci: quickstart: 'go env GOPATH' failed with rc 1$" || { echo "  quickstart, a failed go env GOPATH is not named: $OUT"; bad=1; }
	qs_fail install-writes-no-binary 5 FAKE_INSTALL_SKIP=1
	qs_fail mangosim-test-rc1 6 FAKE_MANGOSIM_RC=1
	qs_fail mangosim-env-rc1 7 FAKE_MANGOSIM_ENV_RC=1
	has "^ci: quickstart: 'mangosim env' failed with rc 1$" || { echo "  quickstart, a failed mangosim env is not named: $OUT"; bad=1; }
	qs_fail go-test-rc1 8 FAKE_TEST_RC=1
	# portable: a failed record stops the job before the compare runs
	fresh
	rc=0
	cir STUB_PORTABLE_RC=1 -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && ! has '^ci: portable OK$' && [ "$(calls | /usr/bin/grep -c '^go test ' || true)" -eq 0 ]; } ||
		{ echo "  portable with a failed record: rc=$rc, want 1, FAILED last and no compare; calls: $(calls | tr '\n' '|'); out: $OUT"; bad=1; }
	# portable: a compare that printed no PASS line (a renamed or skipped test) fails the job
	fresh
	rc=0
	cir FAKE_PORTABLE_NO_PASS=1 -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && has 'TestPortableCorpus did not run' && ! has '^ci: portable OK$'; } ||
		{ echo "  portable with no PASS line: rc=$rc, want 1 naming the missing PASS line; out: $OUT"; bad=1; }
	# portable: a compare that compared no row (no compared line) fails the job
	fresh
	rc=0
	cir FAKE_PORTABLE_NO_COMPARED=1 -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && has 'the corpus comparison did not run' && ! has '^ci: portable OK$'; } ||
		{ echo "  portable with no compared line: rc=$rc, want 1 naming the missing comparison; out: $OUT"; bad=1; }
	# portable: a compare that covered fewer rows than the manifest holds fails the job
	fresh
	rc=0
	cir FAKE_PORTABLE_SHORT=1 -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && has 'the corpus comparison did not run' && ! has '^ci: portable OK$'; } ||
		{ echo "  portable with a short compare: rc=$rc, want 1 naming the missing comparison; out: $OUT"; bad=1; }
	# portable: a replay whose exit is not the manifest's fails the job (the exit compare; a
	# job that dropped it would pass, so this row is the mutant's killer). The raft row keeps
	# its exit 1 (its verdict line says "exit 1", so a raft row with another exit is refused
	# before the replay); the exec row c carries the wrong exit.
	fresh
	printf 'a\texec\tnone\t\t./examples/flaky\tTestFetch\t91\t1\tfail\nb\traft\tnone\t\traftguest\t-\t415\t1\tviolation\nc\texec\tnone\t\t./examples/flaky\tTestFetch\t92\t0\tfail\n' \
		>"$FX/cmd/mangosim/testdata/portable/manifest.tsv" || { echo "  portable: cannot plant the manifest"; bad=1; }
	rc=0
	cir -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && has 'portable: row c: replay exit 1, want 0' && ! has '^ci: portable OK$'; } ||
		{ echo "  portable with a wrong manifest exit: rc=$rc, want 1 naming row c's exit; out: $OUT"; bad=1; }
	# portable: a raft row whose exit is not 1 is refused before the replay (both accepted
	# verdict forms say "the run violates (exit 1)")
	fresh
	printf 'a\texec\tnone\t\t./examples/flaky\tTestFetch\t91\t1\tfail\nb\traft\tnone\t\traftguest\t-\t415\t0\tviolation\n' \
		>"$FX/cmd/mangosim/testdata/portable/manifest.tsv" || { echo "  portable: cannot plant the manifest"; bad=1; }
	rc=0
	cir -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && has 'portable: row b: raft replay with exit 0 has no verdict line this job checks' && ! has '^ci: portable OK$'; } ||
		{ echo "  portable with a raft row whose exit is 0: rc=$rc, want 1 naming the row and the exit; out: $OUT"; bad=1; }
	# portable: an empty directory inside a Go module is refused before any replay
	fresh
	mkdir -p "$FX/tmp" || { echo "  portable: cannot make $FX/tmp"; bad=1; }
	rc=0
	cir TMPDIR="$FX/tmp" -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && has "is inside a Go module (found $FX/go.mod)" &&
		[ "$(calls | /usr/bin/grep -c '^mangosim replay ' || true)" -eq 0 ] && ! has '^ci: portable OK$'; } ||
		{ echo "  portable with the empty dir inside a module: rc=$rc, want 1 naming $FX/go.mod and no replay; out: $OUT"; bad=1; }
	# portable: an empty directory inside a Go workspace is refused before any replay
	fresh
	mkdir -p "$TDIR/ws/tmp" || { echo "  portable: cannot make $TDIR/ws/tmp"; bad=1; }
	printf 'go 1.27\n\nuse .\n' >"$TDIR/ws/go.work" || { echo "  portable: cannot plant go.work"; bad=1; }
	rc=0
	cir TMPDIR="$TDIR/ws/tmp" -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && has "is inside a Go workspace (found $TDIR/ws/go.work)" &&
		[ "$(calls | /usr/bin/grep -c '^mangosim replay ' || true)" -eq 0 ] && ! has '^ci: portable OK$'; } ||
		{ echo "  portable with the empty dir inside a workspace: rc=$rc, want 1 naming $TDIR/ws/go.work and no replay; out: $OUT"; bad=1; }
	# portable: a TMPDIR reached through a symlink placed inside the module is refused: Go
	# resolves modules from the logical $PWD, so a physical-only walk would miss $FX/go.mod
	fresh
	mkdir -p "$TDIR/outside" && ln -s "$TDIR/outside" "$FX/tmplink" || { echo "  portable: cannot plant the symlinked TMPDIR"; bad=1; }
	rc=0
	cir TMPDIR="$FX/tmplink" -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && has "is inside a Go module (found $FX/go.mod)" &&
		[ "$(calls | /usr/bin/grep -c '^mangosim replay ' || true)" -eq 0 ] && ! has '^ci: portable OK$'; } ||
		{ echo "  portable with a symlinked TMPDIR inside a module: rc=$rc, want 1 naming $FX/go.mod and no replay; out: $OUT"; bad=1; }
	# portable: Go's own module lookup from the empty dir is the decisive check: a GOMOD other
	# than the null device means the replay would run inside a module
	fresh
	rc=0
	cir FAKE_GOMOD="$FX/go.mod" -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && has "go env GOMOD' printed '$FX/go.mod'" &&
		[ "$(calls | /usr/bin/grep -c '^mangosim replay ' || true)" -eq 0 ] && ! has '^ci: portable OK$'; } ||
		{ echo "  portable with a go env GOMOD inside a module: rc=$rc, want 1 naming GOMOD and no replay; out: $OUT"; bad=1; }
	# portable: GOWORK naming anything but off or nothing is refused before any replay
	fresh
	rc=0
	cir GOWORK="$TDIR/elsewhere.work" -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && has "GOWORK is '$TDIR/elsewhere.work'" &&
		[ "$(calls | /usr/bin/grep -c '^mangosim replay ' || true)" -eq 0 ] && ! has '^ci: portable OK$'; } ||
		{ echo "  portable with GOWORK set: rc=$rc, want 1 naming GOWORK and no replay; out: $OUT"; bad=1; }
	# portable: GOWORK=off is the accepted value (the positive control)
	fresh
	rc=0
	cir GOWORK=off -- portable || rc=$?
	{ [ "$rc" -eq 0 ] && lastis 'ci: portable OK'; } ||
		{ echo "  portable with GOWORK=off: rc=$rc, want 0; out: $OUT"; bad=1; }
	# portable: the moved out dir's trace.txt count must be the manifest's trace-bearing row
	# count (a trace the replay loop never sees must not pass)
	fresh
	rc=0
	cir STUB_PORTABLE_EXTRA_TRACE=1 -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && has 'trace.txt files, want 2' && ! has '^ci: portable OK$'; } ||
		{ echo "  portable with an extra trace: rc=$rc, want 1 naming the count; out: $OUT"; bad=1; }
	# portable: a step-3 replay whose verdict line is on stderr only fails (the check reads
	# stdout, never merged stderr)
	fresh
	rc=0
	cir FAKE_REPLAY_STDERR=1 -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && has 'replay printed no identical-trace verdict line on stdout' && ! has '^ci: portable OK$'; } ||
		{ echo "  portable with the verdict on stderr only: rc=$rc, want 1; out: $OUT"; bad=1; }
	# portable: a bundle replay whose verdict line is on stderr only fails (the bundle's
	# stdout-only check; merging stderr into stdout would pass it)
	fresh
	rc=0
	cir FAKE_BUNDLE_STDERR=1 -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && has "bundle replay printed no 'class fail' identical-trace verdict line on stdout" && ! has '^ci: portable OK$'; } ||
		{ echo "  portable with the bundle verdict on stderr only: rc=$rc, want 1; out: $OUT"; bad=1; }
	# portable: a line that merely holds the words but is not replay's verdict fails
	fresh
	rc=0
	cir FAKE_REPLAY_UNANCHORED=1 -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && has 'replay printed no identical-trace verdict line on stdout' && ! has '^ci: portable OK$'; } ||
		{ echo "  portable with an unanchored identical-trace line: rc=$rc, want 1; out: $OUT"; bad=1; }
	# portable: a verdict whose class is not the manifest's fails
	fresh
	rc=0
	cir FAKE_REPLAY_WRONG_CLASS=1 -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && has 'replay printed no identical-trace verdict line on stdout' && ! has '^ci: portable OK$'; } ||
		{ echo "  portable with the wrong class: rc=$rc, want 1; out: $OUT"; bad=1; }
	# portable: a bundle verdict whose class is not the manifest's fails
	fresh
	rc=0
	cir FAKE_BUNDLE_WRONG_CLASS=1 -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && has "bundle replay printed no 'class fail' identical-trace verdict line on stdout" && ! has '^ci: portable OK$'; } ||
		{ echo "  portable with the wrong bundle class: rc=$rc, want 1; out: $OUT"; bad=1; }
	# portable: no verdict line for a step-3 exec row (the exec check)
	fresh
	rc=0
	cir FAKE_REPLAY_NO_VERDICT=exec -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && has 'row a: replay printed no identical-trace verdict line on stdout' && ! has '^ci: portable OK$'; } ||
		{ echo "  portable with no exec verdict: rc=$rc, want 1 naming row a; out: $OUT"; bad=1; }
	# portable: no verdict line for the raft row (the raft check)
	fresh
	rc=0
	cir FAKE_REPLAY_NO_VERDICT=raft -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && has 'row b: replay printed no identical-trace verdict line on stdout' && ! has '^ci: portable OK$'; } ||
		{ echo "  portable with no raft verdict: rc=$rc, want 1 naming row b; out: $OUT"; bad=1; }
	# portable: no verdict line for the bundle (the bundle's check)
	fresh
	rc=0
	cir FAKE_REPLAY_NO_VERDICT=bundle -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && has 'bundle replay printed no .*identical-trace verdict line on stdout' && ! has '^ci: portable OK$'; } ||
		{ echo "  portable with no bundle verdict: rc=$rc, want 1 naming the bundle; out: $OUT"; bad=1; }
	# portable: a bundle replay whose exit is not the manifest's fails (the bundle's exit
	# compare; a job that dropped it would pass, so this row is the mutant's killer)
	fresh
	rc=0
	cir FAKE_BUNDLE_RC=0 -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && has 'portable: bundle replay exit 0, want 1' && ! has '^ci: portable OK$'; } ||
		{ echo "  portable with a wrong bundle exit: rc=$rc, want 1 naming the bundle exit; out: $OUT"; bad=1; }
	# portable-foreign: a missing artifact directory fails before any record
	fresh
	rc=0
	cir -- portable-foreign "$TDIR/no-such-artifact" || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable-foreign FAILED (rc 1)' && has "the artifact directory '$TDIR/no-such-artifact' does not exist" &&
		[ "$(calls | /usr/bin/grep -c '^go test ' || true)" -eq 0 ] && ! has '^ci: portable-foreign OK$'; } ||
		{ echo "  portable-foreign with no artifact: rc=$rc, want 1 naming the missing dir and no go test; out: $OUT"; bad=1; }
	# portable-foreign: an artifact with no out dir is refused
	fresh
	mkdir -p "$TDIR/empty-artifact" || { echo "  portable-foreign: cannot make the empty artifact"; bad=1; }
	rc=0
	cir -- portable-foreign "$TDIR/empty-artifact" || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable-foreign FAILED (rc 1)' && has "holds no out dir at $TDIR/empty-artifact/out" && ! has '^ci: portable-foreign OK$'; } ||
		{ echo "  portable-foreign with no out dir: rc=$rc, want 1 naming the missing out dir; out: $OUT"; bad=1; }
	# portable-foreign: an empty out dir is refused by the trace count (before any record)
	fresh
	mkdir -p "$TDIR/empty-out/out" "$TDIR/empty-out/bundle" || { echo "  portable-foreign: cannot make the empty out"; bad=1; }
	rc=0
	cir -- portable-foreign "$TDIR/empty-out" || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable-foreign FAILED (rc 1)' && has 'the foreign out dir holds 0 trace.txt files, want 2' &&
		[ "$(calls | /usr/bin/grep -c '^go test ' || true)" -eq 0 ] && ! has '^ci: portable-foreign OK$'; } ||
		{ echo "  portable-foreign with an empty out dir: rc=$rc, want 1 naming the count; out: $OUT"; bad=1; }
	# portable-foreign: an artifact with no bundle is refused
	fresh
	mkforeign "$TDIR/no-bundle" && rm -rf "$TDIR/no-bundle/bundle" || { echo "  portable-foreign: cannot make the bundle-less artifact"; bad=1; }
	rc=0
	cir -- portable-foreign "$TDIR/no-bundle" || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable-foreign FAILED (rc 1)' && has "holds no bundle at $TDIR/no-bundle/bundle" && ! has '^ci: portable-foreign OK$'; } ||
		{ echo "  portable-foreign with no bundle: rc=$rc, want 1 naming the missing bundle; out: $OUT"; bad=1; }
	# portable-foreign: a foreign guest_sha256 that is not this build's fails (the sha check's
	# mutant killer: a job that dropped it would replay the wrong guest)
	fresh
	STUB_PORTABLE_GUEST=$(printf 'b%.0s' $(seq 64)) mkforeign "$TDIR/other-guest" || { echo "  portable-foreign: cannot make the other-guest artifact"; bad=1; }
	rc=0
	cir -- portable-foreign "$TDIR/other-guest" || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable-foreign FAILED (rc 1)' && has "is not this build's" &&
		[ "$(calls | /usr/bin/grep -c '^mangosim replay ' || true)" -eq 0 ] && ! has '^ci: portable-foreign OK$'; } ||
		{ echo "  portable-foreign with a foreign guest: rc=$rc, want 1 naming the mismatch and no replay; out: $OUT"; bad=1; }
	# portable-foreign: a trace count that is not the manifest's fails (an extra trace; the count
	# check's mutant killer)
	fresh
	mkforeign "$TDIR/extra-foreign" && mkdir -p "$TDIR/extra-foreign/out/extra" && : >"$TDIR/extra-foreign/out/extra/trace.txt" ||
		{ echo "  portable-foreign: cannot make the extra-trace artifact"; bad=1; }
	rc=0
	cir -- portable-foreign "$TDIR/extra-foreign" || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable-foreign FAILED (rc 1)' && has 'the foreign out dir holds 3 trace.txt files, want 2' && ! has '^ci: portable-foreign OK$'; } ||
		{ echo "  portable-foreign with an extra trace: rc=$rc, want 1 naming the count; out: $OUT"; bad=1; }
	# portable-foreign: a replay that prints no identical-trace verdict fails
	fresh
	mkforeign "$TDIR/no-verdict" || { echo "  portable-foreign: cannot make the no-verdict artifact"; bad=1; }
	rc=0
	cir FAKE_REPLAY_NO_VERDICT=exec -- portable-foreign "$TDIR/no-verdict" || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable-foreign FAILED (rc 1)' && has 'row a: replay printed no identical-trace verdict line on stdout' && ! has '^ci: portable-foreign OK$'; } ||
		{ echo "  portable-foreign with no verdict: rc=$rc, want 1 naming row a; out: $OUT"; bad=1; }
	# portable-foreign: a replay exit that is not the manifest's fails (the bundle's exit compare)
	fresh
	mkforeign "$TDIR/wrong-exit" || { echo "  portable-foreign: cannot make the wrong-exit artifact"; bad=1; }
	rc=0
	cir FAKE_BUNDLE_RC=0 -- portable-foreign "$TDIR/wrong-exit" || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable-foreign FAILED (rc 1)' && has 'portable: bundle replay exit 0, want 1' && ! has '^ci: portable-foreign OK$'; } ||
		{ echo "  portable-foreign with a wrong bundle exit: rc=$rc, want 1 naming the bundle exit; out: $OUT"; bad=1; }
	# portable: a missing row dir (the trace count still the manifest's, an extra trace standing
	# in for the skipped row) names the row dir instead of dying silently in find under pipefail
	fresh
	rc=0
	cir STUB_PORTABLE_SKIP_ROW=b STUB_PORTABLE_EXTRA_TRACE=1 -- portable || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable FAILED (rc 1)' && has 'portable: row b: cannot list' && ! has '^ci: portable OK$'; } ||
		{ echo "  portable with a missing row dir: rc=$rc, want 1 naming row b's dir; out: $OUT"; bad=1; }
	# portable-foreign: the same, in the foreign guests check
	fresh
	mkforeign "$TDIR/missing-row" && rm -rf "$TDIR/missing-row/out/b" && mkdir -p "$TDIR/missing-row/out/extra" &&
		: >"$TDIR/missing-row/out/extra/trace.txt" ||
		{ echo "  portable-foreign missing row: cannot make the artifact"; bad=1; }
	rc=0
	cir -- portable-foreign "$TDIR/missing-row" || rc=$?
	{ [ "$rc" -eq 1 ] && lastis 'ci: portable-foreign FAILED (rc 1)' && has 'row b: cannot list the foreign out dir .*/artifact/out/b' &&
		! has '^ci: portable-foreign OK$'; } ||
		{ echo "  portable-foreign with a missing row dir: rc=$rc, want 1 naming row b's dir; out: $OUT"; bad=1; }
	return "$bad"
}

# ------------------------------------------------------------------ the toolchain check
t_toolchain_jobs() { # every job: a go that reports another version fails it after one call
	local j rc bad=0 h=$(fhash 7)
	local -a names=()
	mapfile -t names < <(bash "$FX/scripts/ci.sh" --jobs)
	for j in "${names[@]}"; do
		fresh
		case $j in pin) setpin 7 "$h" ;; esac
		rc=0
		cir FAKE_GOVERSION="$OTHER" -- "$j" || rc=$?
		{
			[ "$rc" -eq 1 ] &&
			has "ci: toolchain: 'go env GOVERSION' printed '$OTHER'; go.mod's toolchain line asks '$TOOL'" &&
			lastis "ci: $j FAILED (rc 1)" &&
			[ "$(calls)" = 'go env GOVERSION' ] &&
			[ ! -e "$FX/lint.ran" ] && [ ! -e "$FAKE_GOPATH" ]
		} || { echo "  job $j under $OTHER: rc=$rc, want 1 naming both versions after one call; calls: $(calls | tr '\n' '|'); out: $OUT"; bad=1; }
	done
	return "$bad"
}

t_toolchain_shapes() { # the go.mod line and GOVERSION: each malformed or unequal read is refused
	# with its own message; the equal pair passes
	local rc bad=0 line="toolchain $TOOL"
	refused() { # <label> <message>: the last cir run was rc 1, printed the message, ended in the
		# FAILED verdict, called nothing but `go env GOVERSION` and did not run lint.sh
		{ [ "$rc" -eq 1 ] && has "$2" && lastis 'ci: lint FAILED (rc 1)' && [ -z "$(calls | /usr/bin/grep -v '^go env GOVERSION$')" ] && [ ! -e "$FX/lint.ran" ]; } ||
			{ echo "  $1: rc=$rc, want 1 with '$2', no call but go env GOVERSION and no lint run; calls: $(calls | tr '\n' '|'); out: $OUT"; bad=1; }
	}
	run() { # <label> <message> [VAR=val...]: lint with the env
		local label=$1 msg=$2
		shift 2
		rc=0
		cir "$@" -- lint || rc=$?
		refused "$label" "$msg"
	}
	mod_case() { # <label> <toolchain line> <message>
		fresh
		settool "$2"
		run "$1" "$3"
	}
	ver_case() { # <label> <message> [VAR=val...]
		fresh
		local label=$1 msg=$2
		shift 2
		run "$label" "$msg" "$@"
	}
	local mal="toolchain: go.mod must hold one 'toolchain go<version>' line with nothing else on it"
	local mis="toolchain: 'go env GOVERSION' printed '"
	mod_case line-absent '' "$mal"
	mod_case line-doubled "$line"$'\n'"toolchain $OTHER" "$mal"
	mod_case line-trailing-blank "$line " "$mal"
	mod_case line-trailing-tab "$line"$'\t' "$mal"
	mod_case line-cr "$line"$'\r' "$mal"
	mod_case line-comment "$line // pinned" "$mal"
	mod_case line-hash-comment "$line # pinned" "$mal"
	mod_case line-two-words "toolchain $TOOL $OTHER" "$mal"
	mod_case line-leading-blank " $line" "$mal"
	mod_case line-tab-separator "toolchain	$TOOL" "$mal"
	mod_case line-other-case "Toolchain $TOOL" "$mal"
	mod_case line-word-extended "toolchains $TOOL" "$mal"
	mod_case line-word-cut "toolch $TOOL" "$mal"
	fresh
	: >"$FX/go.mod" # an empty go.mod: the read is empty
	run file-empty "$mal"
	fresh
	rm "$FX/go.mod"
	run file-missing 'toolchain: cannot read go.mod'
	fresh
	rm "$FX/go.mod" && mkdir "$FX/go.mod"
	run file-is-a-directory 'toolchain: cannot read go.mod'
	# GOVERSION: the go.mod line is right, the go is not
	ver_case go-newer "$mis$OTHER'; go.mod's toolchain line asks '$TOOL'" FAKE_GOVERSION="$OTHER"
	ver_case go-older "$mis$OLDER'; go.mod's toolchain line asks '$TOOL'" FAKE_GOVERSION="$OLDER"
	ver_case go-prefix "${mis}${TOOL%.*}'; go.mod's toolchain line asks '$TOOL'" FAKE_GOVERSION="${TOOL%.*}"
	ver_case go-extension "$mis${TOOL}rc1'; go.mod's toolchain line asks '$TOOL'" FAKE_GOVERSION="${TOOL}rc1"
	ver_case go-longer "$mis${TOOL%.*}.$((${TOOL##*.}0))'; go.mod's toolchain line asks '$TOOL'" FAKE_GOVERSION="${TOOL%.*}.$((${TOOL##*.}0))"
	ver_case go-empty "$mis'; go.mod's toolchain line asks '$TOOL'" 'FAKE_GOVERSION_RAW='
	ver_case go-blank "$mis '; go.mod's toolchain line asks '$TOOL'" 'FAKE_GOVERSION_RAW= '
	ver_case go-trailing-blank "$mis$TOOL '; go.mod's toolchain line asks '$TOOL'" "FAKE_GOVERSION_RAW=$TOOL "
	# (a CR byte in the output would be refused for its own sake: the message cannot show it)
	ver_case go-cr "$mis$TOOL'; go.mod's toolchain line asks '$TOOL'" "FAKE_GOVERSION_RAW=$TOOL"$'\r'
	ver_case go-rc1 "toolchain: 'go env GOVERSION' failed with rc 1" FAKE_ENV_FAIL=1
	ver_case go-rc2 "toolchain: 'go env GOVERSION' failed with rc 2" FAKE_ENV_FAIL=2
	# no go at all: a PATH with only the tools ci.sh needs before its first call of go
	fresh
	mkdir "$TDIR/nogo"
	ln -s "$(command -v sed)" "$(command -v dirname)" "$TDIR/nogo/"
	rc=0
	cir "PATH=$TDIR/nogo" -- lint || rc=$?
	refused no-go-on-path "toolchain: 'go env GOVERSION' failed with rc 127"
	# two lines: the second is the next line of the message
	fresh
	rc=0
	cir "FAKE_GOVERSION_RAW=$TOOL"$'\n'"$OTHER" -- lint || rc=$?
	{ [ "$rc" -eq 1 ] && has "^ci: toolchain: 'go env GOVERSION' printed '$TOOL$" && has "^$OTHER'; go.mod's toolchain line asks '$TOOL'$" && [ "$(calls)" = 'go env GOVERSION' ]; } ||
		{ echo "  go-two-lines: rc=$rc, want 1 naming both lines; out: $OUT"; bad=1; }
	# the other side of the comparison: go.mod names another version
	fresh
	settool "toolchain $OTHER"
	run line-other-version "$mis$TOOL'; go.mod's toolchain line asks '$OTHER'"
	# the boundary: equal passes, and a blank line elsewhere in go.mod changes nothing
	fresh
	rc=0
	cir -- lint || rc=$?
	{ [ "$rc" -eq 0 ] && lastis 'ci: lint OK' && /usr/bin/grep -qx 'stub lint.sh ran' "$FX/lint.ran"; } || { echo "  equal versions were refused: rc=$rc; out: $OUT"; bad=1; }
	fresh
	settool $'\n'"$line"$'\n'
	rc=0
	cir -- lint || rc=$?
	{ [ "$rc" -eq 0 ] && lastis 'ci: lint OK'; } || { echo "  an empty line around the toolchain line was refused: rc=$rc; out: $OUT"; bad=1; }
	# a toolchain bump in go.mod is followed by the check: the fake reports the fixture's line
	fresh
	settool "toolchain $OTHER"
	rc=0
	cir FAKE_GOVERSION="$OTHER" -- lint || rc=$?
	{ [ "$rc" -eq 0 ] && lastis 'ci: lint OK'; } || { echo "  the fixture's own line ($OTHER) was refused: rc=$rc; out: $OUT"; bad=1; }
	return "$bad"
}

# ------------------------------------------------------------------ the pin
t_pin_read() { # the read of the real hashcheck-fastpath.sh: printed once, well-formed, and equal
	# to the private CI file's PIN_SEED/WANT_PIN when this checkout has one
	local rc=0 line seed want n priv r gseed gwant
	cir -- pin || rc=$? # the fake gate then fails on the real hash; this row reads only the line
	n=$(printf '%s\n' "$OUT" | /usr/bin/grep -c '^ci: pin: seed [0-9][0-9]*, want [0-9a-f]\{64\} (read from hashcheck-fastpath.sh)$')
	[ "$n" -eq 1 ] || { no "ci.sh pin printed $n well-formed read lines (rc $rc); out: $OUT"; return 1; }
	line=$(printf '%s\n' "$OUT" | /usr/bin/grep '^ci: pin: seed ')
	seed=${line#ci: pin: seed }
	seed=${seed%%,*}
	want=${line#*, want }
	want=${want%% *}
	priv=$(private_ci); r=$?
	if [ "$r" -eq 1 ]; then
		echo "  SKIP: no private CI file beside this module (an exported tree has none); the read alone is checked: seed $seed, want $want"
		return 0
	fi
	[ "$r" -eq 0 ] || return 1
	gseed=$(/usr/bin/sed -n 's/^ *PIN_SEED: *"\{0,1\}\([0-9][0-9]*\)"\{0,1\} *$/\1/p' "$priv")
	gwant=$(/usr/bin/sed -n 's/^ *WANT_PIN: *\([0-9a-f]\{64\}\) *$/\1/p' "$priv")
	[ -n "$gseed" ] && [ -n "$gwant" ] && [ "$(printf '%s\n%s\n' "$gseed" "$gwant" | wc -l)" -eq 2 ] ||
		{ no "cannot read one PIN_SEED line and one WANT_PIN line from $priv (got $(printf %q "$gseed") and $(printf %q "$gwant"))"; return 1; }
	[ "$seed" = "$gseed" ] && [ "$want" = "$gwant" ] ||
		{ no "the pin ci.sh reads (seed $seed, want $want) differs from $priv (PIN_SEED $gseed, WANT_PIN $gwant)"; return 1; }
}

t_pin_empty() { # an empty read is refused by ci.sh itself: the gate is not started, so the job
	# does not fail on pingate.sh's usage check instead of on this one
	local rc=0 bad=0
	empty_case() { # <label> <the refusal expected>
		cir -- pin || rc=$?
		{
			[ "$rc" -eq 1 ] &&
			has "$2" &&
			lastis 'ci: pin FAILED (rc 1)' &&
			[ "$(calls)" = 'go env GOVERSION' ] &&
			! has 'usage:' &&
			! has 'ci: pin OK'
		} || { no "$1: rc=$rc, want 1 with ci.sh's own refusal, no build, no usage line, FAILED last; out: $OUT"; bad=1; }
	}
	local seedline="ci: pin: hashcheck-fastpath.sh holds no single 'pin=" hashline="ci: pin: hashcheck-fastpath.sh holds no single 'want1="
	fresh
	hc "# both default lines are gone"
	empty_case no-lines "$seedline"
	fresh
	hc 'pin=${PIN_SEED:-}' 'want1=${WANT_PIN:-}'
	empty_case both-empty "$seedline"
	fresh
	hc 'pin=${PIN_SEED:-}' "want1=\${WANT_PIN:-$(fhash 7)}"
	empty_case seed-empty "$seedline"
	fresh
	hc 'pin=${PIN_SEED:-7}' 'want1=${WANT_PIN:-}'
	empty_case hash-empty "$hashline"
	return "$bad"
}

t_pin_file() { # the pin file's shapes: refused by ci.sh before any build, except a whole pair
	local rc bad=0 h pin want
	h=$(fhash 7)
	pin='pin=${PIN_SEED:-7}'
	want="want1=\${WANT_PIN:-$h}"
	file_case() { # <label> <message> [lines of the pin file...]
		local label=$1 msg=$2
		shift 2
		[ $# -eq 0 ] || hc "$@" # no line: the fixture keeps the file absent, empty or a directory
		rc=0
		cir -- pin || rc=$?
		{ [ "$rc" -eq 1 ] && has "$msg" && [ "$(calls)" = 'go env GOVERSION' ] && ! has 'usage:' && ! has 'ci: pin OK'; } ||
			{ echo "  $label: rc=$rc, want 1 with '$msg' and no build; out: $OUT"; bad=1; }
	}
	local gone='ci: pin: cannot read hashcheck-fastpath.sh' mal="ci: pin: hashcheck-fastpath.sh holds no single"
	fresh; rm "$FX/hashcheck-fastpath.sh"; file_case file-absent "$gone"
	fresh; rm "$FX/hashcheck-fastpath.sh" && mkdir "$FX/hashcheck-fastpath.sh"; file_case file-is-a-directory "$gone"
	fresh; hc; file_case file-empty "$mal"
	fresh; file_case only-pin "$mal" "$pin"
	fresh; file_case only-hash "$mal" "$want"
	fresh; file_case pin-doubled-same "$mal" "$pin" "$pin"
	fresh; file_case pin-doubled-different "$mal" 'pin=${PIN_SEED:-8}' "$pin"
	fresh; file_case hash-doubled-same "$mal" "$want" "$want"
	fresh; file_case hash-doubled-different "$mal" "want1=\${WANT_PIN:-$(printf '0%.0s' $(seq 64))}" "$want"
	fresh; file_case pin-cr "$mal" "$pin"$'\r' "$want"
	fresh; file_case hash-cr "$mal" "$pin" "$want"$'\r'
	fresh; file_case pin-trailing-blank "$mal" "$pin " "$want"
	fresh; file_case hash-trailing-blank "$mal" "$pin" "$want "
	fresh; file_case pin-trailing-tab "$mal" "$pin"$'\t' "$want"
	fresh; file_case pin-trailing-comment "$mal" "$pin # the pin" "$want"
	fresh; file_case hash-trailing-comment "$mal" "$pin" "$want // the hash"
	fresh; file_case pin-leading-blank "$mal" " $pin" "$want"
	fresh; file_case pin-word-extended "$mal" 'pin2=${PIN_SEED:-7}' "$want"
	fresh; file_case pin-word-prefixed "$mal" "x$pin" "$want"
	fresh; file_case pin-other-case "$mal" 'PIN=${PIN_SEED:-7}' "$want"
	fresh; file_case pin-colon-cut "$mal" 'pin=${PIN_SEED-7}' "$want"
	fresh; file_case pin-digit-after-brace "$mal" 'pin=${PIN_SEED:-7}8' "$want" # a read that was not whole would take 78
	fresh; file_case hash-digit-after-brace "$mal" "$pin" "want1=\${WANT_PIN:-$h}c"
	fresh; file_case hash-word-cut "$mal" "$pin" "want=\${WANT_PIN:-$h}"
	fresh; file_case hash-word-extended "$mal" "$pin" "want11=\${WANT_PIN:-$h}"
	fresh; file_case two-words-on-one-line "$mal" "$pin $pin" "$want"
	fresh; file_case commented-out-only "$mal" "# $pin" "# $want"
	# whole lines anywhere in the file, in either order, beside comments and blank lines: read
	fresh
	hc "# a comment" "" "$want" "" "$pin" "# $pin"
	rc=0
	cir -- pin || rc=$?
	{ [ "$rc" -eq 0 ] && lastis 'ci: pin OK' && has "^ci: pin: seed 7, want $h (read from hashcheck-fastpath.sh)$"; } ||
		{ echo "  a whole pair in another order, beside comments and blank lines: rc=$rc, want 0; out: $OUT"; bad=1; }
	return "$bad"
}

t_pin_shapes() { # the <seed> and <hash> validators over the shared shape tables of
	# scripts/shapes_test.sh, each value written into the fixture's pin file: a reject row is
	# refused by ci.sh before any build; an accept row reaches the gate with exactly that value
	# (the gate then passes a seed's own hash and fails any other with HASH MISMATCH)
	local i bad=0 s=109 h
	local -a aL=() aS=() aH=()
	pin_case() { # <label> <accept|reject> <seed> <hash>
		local label=$1 exp=$2 s=$3 w=$4 rc=0
		fresh
		setpin "$s" "$w"
		cir -- pin || rc=$?
		if [ "$exp" = reject ]; then
			{ [ "$rc" -eq 1 ] && has '^ci: pin: hashcheck-fastpath.sh holds no single' && [ "$(calls)" = 'go env GOVERSION' ] && ! has 'usage:' && ! has 'ci: pin OK'; } ||
				{ echo "  $label: seed $(printf %q "$s"), hash $(printf %q "$w"): rc=$rc, want 1 with ci.sh's own refusal and no build; out: $OUT"; bad=1; }
		else
			h=$(fhash "$s")
			{ has "^ci: pin: seed $s, want $w (read from hashcheck-fastpath.sh)$" && [ "$(built)" -eq 2 ] && has "^run 1 body sha256: $h$"; } ||
				{ echo "  $label: seed $(printf %q "$s"), hash $(printf %q "$w") did not reach the gate as read; out: $OUT"; bad=1; }
		fi
	}
	h=$(fhash "$s")
	shapes_rows num "$s" || { no "the shared seed shape table is vacuous"; return 1; }
	for i in "${!SHAPES_L[@]}"; do
		[ "${SHAPES_L[$i]}" = exact ] && continue
		pin_case "seed-${SHAPES_L[$i]}" reject "${SHAPES_V[$i]}" "$h"
	done
	shapes_rows hex "$h" || { no "the shared hash shape table is vacuous"; return 1; }
	for i in "${!SHAPES_L[@]}"; do
		[ "${SHAPES_L[$i]}" = exact ] && continue
		pin_case "hash-${SHAPES_L[$i]}" reject "$s" "${SHAPES_V[$i]}"
	done
	# the alphabet and length properties; each driver's rows are read before the next call
	# overwrites the shared arrays, and the accept rows run last
	shapes_alphabet_rows "$s" 0123456789 0123456789 || { no "the seed alphabet table is vacuous"; return 1; }
	for i in "${!SHAPES_L[@]}"; do
		if [ "${SHAPES_E[$i]}" = accept ]; then aL+=("seed-${SHAPES_L[$i]}"); aS+=("${SHAPES_V[$i]}"); aH+=("$h")
		else pin_case "seed-prop-${SHAPES_L[$i]}" reject "${SHAPES_V[$i]}" "$h"; fi
	done
	shapes_length_rows "$s" 1 - reject || { no "the seed length table is vacuous"; return 1; }
	for i in "${!SHAPES_L[@]}"; do
		if [ "${SHAPES_E[$i]}" = accept ]; then aL+=("seed-prop-${SHAPES_L[$i]}"); aS+=("${SHAPES_V[$i]}"); aH+=("$h")
		else pin_case "seed-prop-${SHAPES_L[$i]}" reject "${SHAPES_V[$i]}" "$h"; fi
	done
	shapes_alphabet_rows "$h" 0123456789abcdef 0123456789abcdef || { no "the hash alphabet table is vacuous"; return 1; }
	for i in "${!SHAPES_L[@]}"; do
		if [ "${SHAPES_E[$i]}" = accept ]; then aL+=("hash-prop-${SHAPES_L[$i]}"); aS+=("$s"); aH+=("${SHAPES_V[$i]}")
		else pin_case "hash-prop-${SHAPES_L[$i]}" reject "$s" "${SHAPES_V[$i]}"; fi
	done
	shapes_length_rows "$h" 64 64 reject || { no "the hash length table is vacuous"; return 1; }
	for i in "${!SHAPES_L[@]}"; do
		if [ "${SHAPES_E[$i]}" = accept ]; then aL+=("hash-prop-${SHAPES_L[$i]}"); aS+=("$s"); aH+=("${SHAPES_V[$i]}")
		else pin_case "hash-prop-${SHAPES_L[$i]}" reject "$s" "${SHAPES_V[$i]}"; fi
	done
	[ "${#aL[@]}" -ge 4 ] || { no "only ${#aL[@]} accept rows: the property drivers are vacuous"; return 1; }
	for i in "${!aL[@]}"; do pin_case "${aL[$i]}" accept "${aS[$i]}" "${aH[$i]}"; done
	return "$bad"
}

# ------------------------------------------------------------------ the package list of `test`
t_list() { # the fail-closed split of `test`: nothing is tested on a listing that does not hold the
	# two packages and something besides them; the split is by import path, whole-line
	local rc bad=0 p=go.escoza.com/mangosim
	list_case() { # <label> <calls of go before the refusal> <message> [VAR=val...]
		local label=$1 before=$2 msg=$3
		shift 3
		rc=0
		cir "$@" -- test || rc=$?
		{
			[ "$rc" -eq 1 ] && has "$msg" && lastis 'ci: test FAILED (rc 1)' && ! has 'ci: test OK' &&
			[ "$(/usr/bin/grep -c '^go test ' "$CALLS" || true)" -eq 0 ] && [ "$(/usr/bin/grep -c '^go ' "$CALLS" || true)" -eq "$before" ]
		} || { echo "  $label: rc=$rc, want 1 with '$msg' and no go test; calls: $(calls | tr '\n' '|'); out: $OUT"; bad=1; }
	}
	list_ok() { # <label> <the packages go test must get, as one line>
		rc=0
		cir -- test || rc=$?
		{ [ "$rc" -eq 0 ] && lastis 'ci: test OK' && [ "$(/usr/bin/grep '^go test ' "$CALLS")" = "go test -short -timeout 25m -count=1 -coverprofile=coverage.out $2" ]; } ||
			{ echo "  $1: rc=$rc, go test got '$(/usr/bin/grep '^go test ' "$CALLS")', want '$2'; out: $OUT"; bad=1; }
	}
	fresh; list_case list-all-fails 2 "ci: test: 'go list ./...' failed" FAKE_LIST_FAIL=./...
	fresh; list_case list-host-fails 3 "ci: test: 'go list ./host' failed" FAKE_LIST_FAIL=./host
	fresh; list_case list-cmd-fails 4 "ci: test: 'go list ./cmd/mangosim' failed" FAKE_LIST_FAIL=./cmd/mangosim
	fresh; : >"$FBIN/pkgs"; list_case list-empty 4 "ci: test: '$p/host' (go list ./host) is not in go list ./... (moved?"
	fresh; : >"$FBIN/host.pkg"; list_case host-list-empty 4 "ci: test: '' (go list ./host) is not in go list ./... (moved?"
	fresh; : >"$FBIN/cmd.pkg"; list_case cmd-list-empty 4 "ci: test: '' (go list ./cmd/mangosim) is not in go list ./... (moved?"
	fresh; printf '%s\n' "$p" "$p/cmd/mangosim" "$p/kv" >"$FBIN/pkgs"; list_case host-moved 4 "ci: test: '$p/host' (go list ./host) is not in go list ./... (moved?"
	fresh; printf '%s\n' "$p" "$p/host" "$p/kv" >"$FBIN/pkgs"; list_case cmd-moved 4 "ci: test: '$p/cmd/mangosim' (go list ./cmd/mangosim) is not in go list ./... (moved?"
	fresh; printf '%s\n' "$p/cmd/mangosim" "$p/host" >"$FBIN/pkgs"; list_case nothing-left 4 'ci: test: go list ./... holds nothing besides'
	fresh; printf '%s\n' "$p/kv" "$p/host" "$p/cmd/mangosim" >"$FBIN/pkgs"; list_ok one-left "$p/kv"
	fresh; printf '%s\n' "$p/cmd/mangosim" "$p" "$p/host" >"$FBIN/pkgs"; list_ok one-left-first "$p"
	fresh; printf '%s\n' "$p" "" "$p/cmd/mangosim" "$p/kv" "$p/host" >"$FBIN/pkgs"; list_ok blank-line-dropped "$p $p/kv"
	fresh; printf '%s\n' "$p/host/sub" "$p/host" "$p/cmd/mangosimx" "$p/cmd/mangosim" "$p/kv" >"$FBIN/pkgs"
	list_ok look-alikes-kept "$p/host/sub $p/cmd/mangosimx $p/kv"
	return "$bad"
}

# ------------------------------------------------------------------ test-cmd shards
shard_run() { # <k>: the names shard k's go test -run asked for, one per line (empty if none ran)
	/usr/bin/sed -n 's/^go test -timeout 25m -count=1 -run ^(\(.*\))\$ \.\/cmd\/mangosim\/$/\1/p' "$CALLS" | tr '|' '\n'
}

t_shards() { # the shards cover the list once, and a listing that is not one fails closed
	local bad=0 rc k n list got want
	# the shard count is the table's: one test-cmd-<k> job per shard
	n=$(bash "$FX/scripts/ci.sh" --jobs | /usr/bin/grep -c '^test-cmd-[1-9][0-9]*$')
	[ "$n" -ge 2 ] || { no "ci.sh --jobs names $n test-cmd-<k> jobs, want 2 or more"; return 1; }
	# as many tests as shards (in reverse order), then more; TestBenchmarkX is a test, whatever
	# its name holds
	local -a lists=("$(printf 'Test%s\n' $(seq "$n" -1 1))" $'TestB\nTestA\nBenchmarkZ\nExampleC\nFuzzD\nTestE\nTestF'
		$'Test7\nTest1\nBenchmarkA\nTest3\nTestBenchmarkX\nTest5\nTest2\nTest6\nTest4')
	for list in "${lists[@]}"; do
		got=
		for k in $(seq "$n"); do
			fresh
			printf '%s\n' "$list" >"$FBIN/tests"
			rc=0
			cir -- "test-cmd-$k" || rc=$?
			[ "$rc" -eq 0 ] && [ -n "$(shard_run)" ] || { echo "  shard $k of |$(tr '\n' ' ' <<<"$list")|: rc=$rc or nothing run; out: $OUT"; bad=1; }
			got+=$(shard_run)$'\n'
		done
		want=$(/usr/bin/grep -v '^Benchmark' <<<"$list" | LC_ALL=C sort)
		[ "$(/usr/bin/grep . <<<"$got" | LC_ALL=C sort)" = "$want" ] ||
			{ echo "  shards of |$(tr '\n' ' ' <<<"$list")| ran |$(tr '\n' ' ' <<<"$got")|, want each of |$(tr '\n' ' ' <<<"$want")| once"; bad=1; }
	done
	# the corpus compare is the portable job's: a shard must not run it (it needs the recorded
	# corpus, and under CI it refuses to run without MANGOSIM_PORTABLE_OUT)
	local corpus_list
	corpus_list=$(printf 'Test%s\n' $(seq "$n"))$'\nTestPortableCorpus'
	got=
	for k in $(seq "$n"); do
		fresh
		printf '%s\n' "$corpus_list" >"$FBIN/tests"
		rc=0
		cir -- "test-cmd-$k" || rc=$?
		[ "$rc" -eq 0 ] || { echo "  shard $k with TestPortableCorpus listed: rc=$rc; out: $OUT"; bad=1; }
		got+=$(shard_run)$'\n'
	done
	[ "$(/usr/bin/grep -c '^TestPortableCorpus$' <<<"$got" || true)" -eq 0 ] ||
		{ echo "  a shard ran TestPortableCorpus, which is the portable job's"; bad=1; }
	want=$(printf 'Test%s\n' $(seq "$n") | LC_ALL=C sort)
	[ "$(/usr/bin/grep . <<<"$got" | LC_ALL=C sort)" = "$want" ] ||
		{ echo "  shards with TestPortableCorpus listed ran |$(tr '\n' ' ' <<<"$got")|, want |$(tr '\n' ' ' <<<"$want")|"; bad=1; }
	shard_fails() { # <label> <listing or -> [env...]: every shard fails with no test run
		local label=$1 l=$2
		shift 2
		for k in $(seq "$n"); do
			fresh
			[ "$l" = - ] || printf '%s\n' "$l" >"$FBIN/tests"
			rc=0
			cir "$@" -- "test-cmd-$k" || rc=$?
			{ [ "$rc" -eq 1 ] && lastis "ci: test-cmd-$k FAILED (rc 1)" && has "^ci: test-cmd-$k: " && [ -z "$(shard_run)" ]; } ||
				{ echo "  shard $k, $label: rc=$rc, want 1 with the refusal and no test run; out: $OUT"; bad=1; }
		done
	}
	shard_fails list-rc1 - FAKE_TESTLIST_RC=1
	has "^ci: test-cmd-$n: 'go test -list \. \./cmd/mangosim/' failed$" || { echo "  a failed go test -list is not named: $OUT"; bad=1; }
	shard_fails nothing-listed ''
	shard_fails one-test 'TestA'
	shard_fails one-test-and-a-benchmark $'TestA\nBenchmarkB'
	shard_fails one-fewer-than-shards "$(printf 'Test%s\n' $(seq $((n - 1))))"
	shard_fails one-fewer-and-a-benchmark "$(printf 'Test%s\n' $(seq $((n - 1))))"$'\nBenchmarkB'
	shard_fails fail-line $'TestA\nTestB\nFAIL'
	shard_fails result-line $'TestA\nTestB\n--- FAIL: TestB (0.00s)'
	shard_fails blank-led-name $'TestA\n TestB'
	shard_fails two-word-name $'TestA\nTestB x'
	shard_fails lower-case-name $'TestA\ntestB'
	shard_fails no-test-files $'TestA\nTestB\n?   \tgo.escoza.com/mangosim/cmd/mangosim\t[no test files]'
	return "$bad"
}

# ------------------------------------------------------------------ quickstart
t_quickstart_docs() { # the job's lines are the docs' own: every command of docs/quickstart.md
	# sections 1 and 2, docs/exec.md's eval line (split) and the first go test -exec line of its
	# doccheck fences, each a line of the ci.sh under test, in that order. The rule is
	# quickstart_docs_check of scripts/quickstart_docs_lib.sh, the one lint.sh runs as its
	# quickstart-docs section on every PR (this checkout's docs, the real ci.sh); the table of its
	# findings is at the end of lint_test.sh
	local out rc=0
	out=$(quickstart_docs_check "$root" "$CI") || rc=$?
	[ "$rc" -eq 0 ] || { printf '  quickstart-docs: rc %s\n' "$rc"; printf '%s\n' "$out" | sed 's/^/    /'; return 1; }
	return 0
}

t_quickstart_paths() { # the PATH line and command -v as the docs have them: GOBIN set or unset,
	# and an older mangosim already on PATH does not win
	local rc bad=0 decoy=$TDIR/decoy
	# GOBIN set: the binary lands there
	fresh
	rc=0
	cir "FAKE_GOBIN=$TDIR/gobin" -- quickstart || rc=$?
	{ [ "$rc" -eq 0 ] && /usr/bin/grep -qxF "$TDIR/gobin/mangosim" <<<"$OUT" && [ -x "$TDIR/gobin/mangosim" ]; } || { echo "  GOBIN set: rc=$rc; out: $OUT"; bad=1; }
	# GOBIN unset: $(go env GOPATH)/bin
	fresh
	rc=0
	cir -- quickstart || rc=$?
	{ [ "$rc" -eq 0 ] && /usr/bin/grep -qxF "$FAKE_GOPATH/bin/mangosim" <<<"$OUT"; } || { echo "  GOBIN unset: rc=$rc; out: $OUT"; bad=1; }
	# an older mangosim first on PATH: the installed one is found and run, the older never
	fresh
	mkdir "$decoy"
	printf '#!/usr/bin/env bash\necho decoy >>"%s/decoy.ran"\nexit 0\n' "$decoy" >"$decoy/mangosim"
	chmod +x "$decoy/mangosim"
	rc=0
	cir "PATH=$decoy:$FBIN:$PATH" -- quickstart || rc=$?
	{
		[ "$rc" -eq 0 ] &&
		/usr/bin/grep -qxF "$FAKE_GOPATH/bin/mangosim" <<<"$OUT" &&
		! /usr/bin/grep -qxF "$decoy/mangosim" <<<"$OUT" &&
		[ ! -e "$decoy/decoy.ran" ] &&
		/usr/bin/grep -qxF 'mangosim test ./examples/httpretry -seeds 1:50 -j 2' "$CALLS"
	} || { echo "  an older mangosim first on PATH: rc=$rc; out: $OUT"; bad=1; }
	# the same, and the PATH line's go env GOPATH fails (ci.sh's own read before it did not): the
	# export drops that rc and command -v finds the older one, so the job must stop at its own
	# check, before the older mangosim runs (and before any go call: /bin is first on PATH now)
	fresh
	rm -f "$decoy/decoy.ran"
	rc=0
	cir "PATH=$decoy:$FBIN:$PATH" FAKE_GOPATH_FAIL=2 -- quickstart || rc=$?
	{
		[ "$rc" -eq 1 ] && lastis 'ci: quickstart FAILED (rc 1)' &&
		has "^ci: quickstart: the mangosim on PATH is '[^']*/decoy/mangosim', not the one go install wrote ($FAKE_GOPATH/bin/mangosim)$" &&
		[ "$(calls | tail -n 1)" = 'go env GOPATH' ] &&
		[ ! -e "$decoy/decoy.ran" ] && ! /usr/bin/grep -q '^mangosim ' "$CALLS"
	} || { echo "  go env GOPATH fails, an older mangosim first on PATH: rc=$rc; out: $OUT"; bad=1; }
	return "$bad"
}

# ------------------------------------------------------------------ the workflow
wf_runs() { /usr/bin/sed -n 's/^ *run: *//p' "$WF"; }
# wf_entries prints one line per matrix entry, `<job> <os> <minutes>`, in file order. It fails
# closed: a key that is missing, repeated or not exactly `key: value` in an entry prints a ? in
# its place, which every row that reads a field rejects. An entry ends at the next entry or at
# the first line indented four columns or fewer (steps:), so a stray os: elsewhere is not read.
wf_entries() {
	awk '
		function flush() { if (inent) print job (njob == 1 && jobok ? "" : "?job"), (nos == 1 && osok ? os : "?os"), (nmin == 1 && minok ? min : "?minutes") }
		/^ *[^ ]/ { match($0, /^ */); if (RLENGTH <= 4) { flush(); inent = 0 } }
		/^ *- job: / { flush(); inent = 1; njob = 1; nos = nmin = 0; jobok = (NF == 3); osok = minok = 1; job = $3; os = min = ""; next }
		inent && /^ *job: / { njob++; next }
		inent && /^ *os: / { nos++; os = $2; if (NF != 2) osok = 0; next }
		inent && /^ *minutes: / { nmin++; min = $2; if (NF != 2) minok = 0; next }
		END { flush() }' "$WF"
}
# wf_stray prints every line of the matrix: block that is not one of the forms wf_entries reads
# (include:, `- job: X`, `os: X`, `minutes: X`, plus a repeated `job: X` that it counts), at its
# indentation, and a count when matrix: or include: is not there exactly once. wf_entries starts
# an entry only at `- job:`, so a key-first entry, a flow entry or an os: list directly under
# matrix: (each a real extra job on GitHub) would pass unseen; refusing every other line fails
# closed on all of them. Blank and comment lines are skipped.
wf_stray() {
	awk '
		/^ *$/ || /^ *#/ { next }
		/^      matrix:$/ { nm++; inm = 1; next }
		{ match($0, /^ */) }
		RLENGTH <= 4 { inm = 0 }
		inm && /^        include:$/ { ninc++; next }
		inm && !(/^          - job: [^ ]+$/ || /^            (job|os|minutes): [^ ]+$/) { print "line " NR ": " $0 }
		END { if (nm != 1 || ninc != 1) print "matrix: lines " nm + 0 ", include: lines " ninc + 0 ", want one each" }' "$WF"
}
wf_jobs() { wf_entries | awk '$2 == "ubuntu-latest" { print $1 }'; } # the ubuntu-latest entries' jobs

t_wf_matrix() { # the matrix is the job table: the same names, in the same order, once each; and
	# exactly one step runs the job
	local got want
	wf_ok || return 1
	# portable-foreign is not a matrix entry: it is the separate job t_wf_foreign checks, and it
	# needs the portable entry's artifact.
	want=$(bash "$FX/scripts/ci.sh" --jobs | /usr/bin/grep -vx -- "$separate_jobs")
	[ -n "$want" ] || { no "ci.sh --jobs printed nothing"; return 1; }
	got=$(wf_jobs)
	[ "$got" = "$want" ] ||
		{ echo "  the workflow's ubuntu-latest entries differ from \`ci.sh --jobs\` (< the table, > the matrix):"; diff <(printf '%s\n' "$want") <(printf '%s\n' "$got") | /usr/bin/sed 's/^/    /'; return 1; }
	# the block holds nothing but the lines wf_entries reads
	got=$(wf_stray)
	[ -z "$got" ] || { echo "  the matrix holds lines this script does not read, so an entry could hide in them:"; printf '%s\n' "$got" | /usr/bin/sed 's/^/    /'; return 1; }
	# every os is one of the three runners, so no entry sits outside the checks below
	got=$(wf_entries | awk '$2 != "ubuntu-latest" && $2 != "ubuntu-24.04-arm" && $2 != "macos-latest" { print "  entry " $0 ": os is not ubuntu-latest, ubuntu-24.04-arm or macos-latest" }')
	[ -z "$got" ] || { printf '%s\n' "$got"; return 1; }
	got=$(wf_entries | awk '$2 == "ubuntu-24.04-arm" { printf "%s%s", sep, $1; sep = " " }')
	[ "$got" = "$arm_jobs" ] ||
		{ echo "  the ubuntu-24.04-arm entries are '$got', want exactly '$arm_jobs'"; return 1; }
	got=$(wf_entries | awk '$2 == "macos-latest" { printf "%s%s", sep, $1; sep = " " }')
	[ "$got" = "$mac_jobs" ] ||
		{ echo "  the macos-latest entries are '$got', want exactly '$mac_jobs'"; return 1; }
	got=$(wf_entries | awk '{ print $1, $2 }' | sort | uniq -d)
	[ -z "$got" ] || { echo "  a (job, os) pair appears twice: $(printf '%s' "$got" | tr '\n' '|')"; return 1; }
	[ "$(/usr/bin/grep -c '^ *run: bash scripts/ci.sh \${{ matrix.job }}$' "$WF")" -eq 1 ] ||
		{ no "the workflow runs the job in $(/usr/bin/grep -c '^ *run: bash scripts/ci.sh \${{ matrix.job }}$' "$WF") steps, want exactly one: bash scripts/ci.sh \${{ matrix.job }}"; return 1; }
}

t_wf_lines() { # what the workflow may run or use: every run: is one of the three pinned lines (a
	# command typed here as well as in ci.sh would drift), every uses: is one of five actions at a
	# 40-hex SHA (the two artifact actions among them), and the only if:/continue-on-error are the
	# codecov upload's and the portable upload's
	local u bad=0 want
	local -a allowed=() runs=() seen=()
	wf_ok || return 1
	mapfile -t allowed <<'WF'
bash scripts/ci.sh ${{ matrix.job }}
echo "version=$(sed -n 's/^toolchain go//p' go.mod)" >> "$GITHUB_OUTPUT"
echo "version=$(sed -n 's/^toolchain go//p' go.mod)" >> "$GITHUB_OUTPUT"
bash scripts/ci.sh portable-foreign ${{ runner.temp }}/portable-artifact
WF
	mapfile -t runs < <(wf_runs | LC_ALL=C sort)
	[ "$(printf '%s\n' "${runs[@]-}")" = "$(printf '%s\n' "${allowed[@]}" | LC_ALL=C sort)" ] ||
		{ echo "  the workflow's run: lines are not the pinned set:"; diff <(printf '%s\n' "${allowed[@]}" | LC_ALL=C sort) <(printf '%s\n' "${runs[@]-}") | /usr/bin/sed 's/^/    /'; bad=1; }
	# every uses: is a known action at a 40-hex SHA, and the multiset is exactly the pinned one
	while IFS= read -r u; do
		[ -n "$u" ] || continue
		u=${u%% #*} # the version comment after the SHA
		[[ "$u" =~ ^(actions/(checkout|setup-go|upload-artifact|download-artifact)|codecov/codecov-action)@[0-9a-f]{40}$ ]] ||
			{ echo "  uses: '$u' is not actions/checkout, actions/setup-go, actions/upload-artifact, actions/download-artifact or codecov/codecov-action at a 40-hex SHA"; bad=1; }
		seen+=("${u%%@*}")
	done < <(/usr/bin/sed -n -e 's/^ *- *uses: *//p' "$WF")
	want=$(printf '%s\n' actions/checkout actions/checkout actions/setup-go actions/setup-go actions/upload-artifact actions/download-artifact codecov/codecov-action | LC_ALL=C sort)
	[ "$(printf '%s\n' "${seen[@]-}" | LC_ALL=C sort)" = "$want" ] ||
		{ echo "  the workflow's actions are not checkout twice, setup-go twice, upload-artifact once, download-artifact once and codecov once: $(printf '%s\n' "${seen[@]-}" | LC_ALL=C sort | tr '\n' ' ')"; bad=1; }
	# the if: lines are exactly the codecov upload's (ubuntu-latest test) and the portable upload's
	# (ubuntu-latest portable); continue-on-error is the codecov upload's alone.
	[ "$(/usr/bin/grep -Ec '^ *(- +)?if:' "$WF")" -eq 2 ] &&
		[ "$(/usr/bin/grep -cxF "        if: matrix.job == 'test' && matrix.os == 'ubuntu-latest'" "$WF")" -eq 1 ] &&
		[ "$(/usr/bin/grep -cxF "        if: matrix.job == 'portable' && matrix.os == 'ubuntu-latest'" "$WF")" -eq 1 ] ||
		{ echo "  the workflow's if: lines are not exactly the codecov and portable uploads': $(/usr/bin/grep -E '^ *(- +)?if:' "$WF" | tr '\n' '|')"; bad=1; }
	[ "$(/usr/bin/grep -c 'continue-on-error:' "$WF")" -eq 1 ] && [ "$(/usr/bin/grep -cxF '        continue-on-error: true' "$WF")" -eq 1 ] ||
		{ echo "  continue-on-error is not exactly the codecov upload's one true line: $(/usr/bin/grep -n 'continue-on-error' "$WF" | tr '\n' '|')"; bad=1; }
	return "$bad"
}

t_wf_shape() { # on, permissions and concurrency as written; one time limit per matrix job; a red
	# job does not cancel the others
	local conc perms bad=0 n
	wf_ok || return 1
	/usr/bin/grep -qxF 'on: [push, pull_request]' "$WF" || { echo "  no 'on: [push, pull_request]' line"; bad=1; }
	perms=$(awk '/^permissions:$/ { n++; inp = 1; next } inp && /^[^ ]/ { inp = 0 } inp { print } END { if (n != 1) print "permissions: blocks " n }' "$WF")
	[ "$perms" = '  contents: read' ] && [ "$(/usr/bin/grep -c 'permissions:' "$WF")" -eq 1 ] ||
		{ echo "  permissions: is not one block of exactly '  contents: read': $(printf '%s' "$perms" | tr '\n' '|')"; bad=1; }
	# the matrix job's runs-on reads the matrix (a fixed label would run every entry on that label
	# and report them green); the separate portable-foreign job names its one runner
	/usr/bin/grep -qxF '    runs-on: ${{ matrix.os }}' "$WF" && /usr/bin/grep -qxF '    runs-on: ubuntu-24.04-arm' "$WF" &&
		[ "$(/usr/bin/grep -c 'runs-on:' "$WF")" -eq 2 ] ||
		{ echo "  the jobs' runs-on lines are not \${{ matrix.os }} and ubuntu-24.04-arm, once each"; bad=1; }
	# the job's display name tells the two runners' jobs of one name apart
	[ "$(/usr/bin/grep -cxF '    name: ${{ matrix.job }} (${{ matrix.os }})' "$WF")" -eq 1 ] && [ "$(/usr/bin/grep -c '^    name:' "$WF")" -eq 1 ] ||
		{ echo "  the job has no single name: \${{ matrix.job }} (\${{ matrix.os }}) line"; bad=1; }
	conc=$(awk '/^concurrency:/ { inp = 1; next } inp && /^[^ ]/ { exit } inp { print }' "$WF")
	{ /usr/bin/grep -qx '  cancel-in-progress: true' <<<"$conc" && /usr/bin/grep -qx '  group: .*' <<<"$conc"; } ||
		{ echo "  concurrency does not cancel the run it supersedes: $(printf '%s' "$conc" | tr '\n' '|')"; bad=1; }
	/usr/bin/grep -qx '      fail-fast: false' "$WF" || { echo "  the matrix has no fail-fast: false"; bad=1; }
	/usr/bin/grep -qx '    timeout-minutes: ${{ matrix.minutes }}' "$WF" && /usr/bin/grep -qx '    timeout-minutes: 30' "$WF" ||
		{ echo "  the jobs' timeout-minutes are not the matrix's and the foreign job's 30"; bad=1; }
	[ -n "$(wf_jobs)" ] || { echo "  the matrix names no job"; bad=1; }
	# every entry: one job, one os, one minutes, the limit a positive whole number
	n=$(wf_entries | awk 'NF != 3 || $0 ~ /\?/ || $3 !~ /^[1-9][0-9]*$/ { print "entry <" $0 ">" }')
	[ -z "$n" ] || { echo "  the matrix's entries lack a job, an os or a time limit, or repeat one: $n"; bad=1; }
	return "$bad"
}

t_wf_foreign() { # the separate portable-foreign job: after every ci entry (needs: ci), on
	# linux/arm64, under one time limit, it downloads the portable entry's artifact and replays it;
	# the artifact actions are pinned, and no run: line ignores a failure (`|| true`)
	local bad=0 runs
	wf_ok || return 1
	[ "$(/usr/bin/grep -cxF '  portable-foreign:' "$WF")" -eq 1 ] ||
		{ no "the workflow has no single portable-foreign job"; bad=1; }
	[ "$(/usr/bin/grep -cxF '    needs: ci' "$WF")" -eq 1 ] ||
		{ no "the portable-foreign job does not name needs: ci"; bad=1; }
	[ "$(/usr/bin/grep -cxF '    runs-on: ubuntu-24.04-arm' "$WF")" -eq 1 ] ||
		{ no "the portable-foreign job does not run on ubuntu-24.04-arm"; bad=1; }
	[ "$(/usr/bin/grep -cxF '    timeout-minutes: 30' "$WF")" -eq 1 ] ||
		{ no "the portable-foreign job has no single 30-minute time limit"; bad=1; }
	[ "$(/usr/bin/grep -cE '^ *- *uses: *actions/download-artifact@[0-9a-f]{40}( #.*)?$' "$WF")" -eq 1 ] ||
		{ no "the portable-foreign job does not download the artifact with actions/download-artifact at a 40-hex SHA once"; bad=1; }
	[ "$(/usr/bin/grep -cE '^ *- *uses: *actions/upload-artifact@[0-9a-f]{40}( #.*)?$' "$WF")" -eq 1 ] ||
		{ no "the workflow does not upload the artifact with actions/upload-artifact at a 40-hex SHA once"; bad=1; }
	[ "$(/usr/bin/grep -cxF '        run: bash scripts/ci.sh portable-foreign ${{ runner.temp }}/portable-artifact' "$WF")" -eq 1 ] ||
		{ no "the workflow does not run bash scripts/ci.sh portable-foreign \${{ runner.temp }}/portable-artifact once"; bad=1; }
	runs=$(wf_runs | /usr/bin/grep -F '|| true' || true)
	[ -z "$runs" ] || { echo "  a run: line ignores its failure with || true: $runs"; bad=1; }
	return "$bad"
}

t_wf_toolchain_step() { # the step that picks the Go to install reads go.mod's toolchain line, and
	# prints the version as setup-go takes it (1.27.3, not go1.27.3: setup-go finds no 'go1.27.3'),
	# whose Go ci.sh's own check then accepts
	local step rc=0 out v id
	wf_ok || return 1
	# one step per job (ci and portable-foreign), both the same line, so sort -u leaves one
	step=$(wf_runs | /usr/bin/grep -F 'GITHUB_OUTPUT' | LC_ALL=C sort -u)
	{ [ "$(printf '%s\n' "$step" | wc -l)" -eq 1 ] && [ "$(wf_runs | /usr/bin/grep -cF 'GITHUB_OUTPUT')" -eq 2 ]; } ||
		{ no "$(wf_runs | /usr/bin/grep -cF 'GITHUB_OUTPUT') steps write \$GITHUB_OUTPUT in $(printf '%s\n' "$step" | wc -l) shapes, want two identical (one per job)"; return 1; }
	out=$TDIR/github_output
	(cd "$FX" && GITHUB_OUTPUT="$out" bash -c "$step") >"$TDIR/step.out" 2>&1 || rc=$?
	v=$(/usr/bin/sed -n 's/^version=//p' "$out" 2>/dev/null)
	{ [ "$rc" -eq 0 ] && [ -n "$v" ] && [ "$(wc -l <"$out")" -eq 1 ] && [ "$v" = "${TOOL#go}" ] && [[ "$v" =~ ^[0-9] ]]; } ||
		{ no "the toolchain step wrote '$(cat "$out" 2>/dev/null)' (rc $rc), want one line: version=${TOOL#go}; stderr: $(cat "$TDIR/step.out")"; return 1; }
	rc=0
	cir FAKE_GOVERSION="go$v" -- lint || rc=$?
	{ [ "$rc" -eq 0 ] && lastis 'ci: lint OK'; } || { no "ci.sh refuses the version the workflow installs ($v): $OUT"; return 1; }
	# setup-go installs that step's output: each job's one id is the one its go-version reads
	id=$(/usr/bin/sed -n 's/^ *id: *//p' "$WF" | LC_ALL=C sort -u)
	{ [ "$(printf '%s\n' "$id" | wc -l)" -eq 1 ] && [[ "$id" =~ ^[a-z][a-z0-9_-]*$ ]] &&
		[ "$(/usr/bin/grep -cxF "          go-version: \${{ steps.$id.outputs.version }}" "$WF")" -eq 2 ]; } ||
		{ no "setup-go's go-version does not read each job's toolchain step output (ids: $(printf '%s' "$id" | tr '\n' '|'))"; return 1; }
}

t_wf_reader() { # the rows above, run on a planted copy of the workflow: five shapes of an extra
	# macos-latest job that GitHub runs and that wf_entries alone does not see (a key-first entry,
	# a flow entry, the same with a trailing # comment, os: [..] directly under matrix:, and a
	# key-first entry under `matrix: # x`, which sets no matrix: line) each fail wf-matrix or
	# wf-shape; the unplanted copy is the positive control
	local shape w rc bad=0
	wf_ok || return 1
	w=$TDIR/wf-planted.yml
	for shape in control key-first flow flow-comment matrix-os matrix-comment; do
		awk -v shape="$shape" '
			shape == "matrix-os" && /^        include:$/ { print "        os: [macos-latest]" }
			shape == "flow" && /^    steps:$/ { print "          - {job: lint, os: macos-latest, minutes: 3}" }
			shape == "flow-comment" && /^    steps:$/ { print "          - {job: lint, os: macos-latest} # x" }
			shape == "matrix-comment" && /^      matrix:$/ { print "      matrix: # x"; next }
			{ print }
			(shape == "key-first" || shape == "matrix-comment") && /^        include:$/ { print "          - os: macos-latest"; print "            job: lint"; print "            minutes: 3" }' "$WF" >"$w"
		rc=0
		(WF=$w; t_wf_matrix && t_wf_shape) >"$TDIR/wf-planted.out" 2>&1 || rc=$?
		if [ "$shape" = control ]; then
			[ "$rc" -eq 0 ] || { echo "  positive control: the unplanted copy fails: $(cat "$TDIR/wf-planted.out")"; bad=1; }
		else
			[ "$rc" -ne 0 ] || { echo "  $shape planted and wf-matrix and wf-shape passed"; bad=1; }
		fi
	done
	return "$bad"
}

[ -f "$CI" ] || { echo "ci_test: no ci.sh at $CI" >&2; exit 2; }
for row in table usage run hostchange dirty fails toolchain-jobs toolchain-shapes pin-read pin-empty pin-file pin-shapes shards list \
	quickstart-docs quickstart-paths wf-matrix wf-lines wf-shape wf-foreign wf-reader wf-toolchain-step; do
	t "$row" "t_${row//-/_}"
done
echo "ci_test: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
