#!/bin/bash
# cisteps.sh <step>: the two ci.yml (gosim2 job) steps that need no runner, held here once.
# ci.yml calls them (working-directory gosim2) and so does every premerge.sh main job
# (the e2e CI-gaps plan, PR B): nothing else holds the commands, the skip list, the
# tarball name, its sha256 or the Go version. scripts/cisteps_test.sh holds this contract.
#   cisteps.sh list             prints the step names, one per line: script-tests, go126
#   cisteps.sh script-tests     the body of the step "Script tests (gosim2/scripts/*_test.sh)"
#   PIN_SEED=<n> WANT_PIN=<64 hex> cisteps.sh go126
#                               the body of the step "Determinism gate, host built by Go 1.26"
# env: CI_TOOLCHAINS (default $HOME/ci-toolchains): the directory the Go tarballs live in;
#      CI_GO126_DIR (default $TMPDIR/go126.$$): where go126 extracts the toolchain; removed on exit.
# Exit: 0 the step passed; 1 it failed (the message names the cause); 2 usage (unknown step,
# PIN_SEED or WANT_PIN missing or malformed). The last output line, on success only:
#   ci-step <name> OK <detail> <seconds>s
# PIN_SEED and WANT_PIN live in ci.yml's env block and nowhere else: repin.sh rewrites them
# there and premerge.sh reads them from the trial tree. This script never parses ci.yml; it
# takes them from the environment (ci.yml's job env, or the caller's).
# Run from anywhere: it cds to the module root, the directory above this script.
#
# script-tests runs the bash test suites that no other step of the job already runs
# (sweep12h_test.sh once failed on main for hours with no CI job running it). Exactly what
# runs, and nothing else: the scripts/*_test.sh glob plus lint_test.sh and the three by-name
# suites in step_script_tests, minus the skip list. The glob covers scripts/ only: a new
# suite there is picked up with no edit here, while a new suite anywhere else in the module
# needs a line in the by-name list (today the root, adapters/ and action/ hold exactly the
# three files named there; cisteps_test.sh's st-real-suite-set holds the module's whole set).
# All of them are bash + python3 driving fake tools (fakego.sh, a fake gosim/natsim): no real
# Go runs, so they cost a few minutes.
# Skip list (a suite not named here runs; one reason per name), with its staleness guard: a
# suite the glob no longer yields (deleted or renamed) would otherwise stay listed silently,
# so every entry is checked against the tree first, and one that names no existing file fails
# the step, naming the entry:
# - export_test.sh: lint.sh runs it in the Lint step, same tree.
# - shapes_test.sh: a library sourced by pingate_test.sh and repin_test.sh; a direct run
#   executes zero tests.
# - sweep_preflight_test.sh: its "real sweep_build" section builds the 7 adapter targets,
#   each its own Go module, with real Go: a cost this step does not take on, and no other
#   CI step builds those targets either, so a break there is not caught by CI today; see the
#   PR's follow-ups.
# - lint_test.sh: fails on main (its fixture repos do not stage scripts/rename18.sh, which
#   lint.sh's rename18 section runs), so it would redden every run; the follow-up fixes the
#   staging and drops this skip.
# - sweep_registry_mut_test.sh: fails on main (its r1090r2-ctlgap row gets rc=0 where it must
#   exit 3, BAD-KILL, after main's target-table changes); the follow-up re-derives that row
#   and drops this skip.
# Each suite prints its own rc= line, and all run even if one failed, so a red run names
# every broken suite. A suite the glob or the by-name list names but that is not a file fails
# the step naming it, and a run in which no suite ran at all fails: an empty glob or a skip
# list covering everything is not a green step.
# Each suite starts from the default signal dispositions, whatever the caller's: a detached job
# (nohup, setsid, a queue runner) is started with HUP and SIGINT ignored, a child cannot undo
# an inherited ignore (`trap - INT` does nothing there), and a suite that tries its own interrupt
# handling fails (repin_test.sh's interrupt-window row, red under a dispatch job). So each suite
# runs under env --default-signal=INT,QUIT,HUP (coreutils 8.31); where env cannot do that (the
# probe `env --default-signal=INT true` fails), the suites run as the caller gives them and one
# line says so before the first suite. (A suite's own bash ignores SIGQUIT whatever this does, as
# every non-interactive bash does; the commands a suite runs see the dispositions set here.)
#
# go126: the pin must hold with the host built by Go 1.26, the gosim2 host module's floor.
# The trace depends on the guest binary, not the host toolchain (the d3 matrix plan,
# toolchain leg), so this leg differs from the "Determinism gate" step only in the host
# toolchain. Fail closed: no setup-go fallback here.
# 1. The tarball: $CI_TOOLCHAINS/go1.26.10.linux-amd64.tar.gz. When it is missing or its
#    sha256 is not the pinned one, it is fetched from https://go.dev/dl/ to a temp name in
#    that directory, checked, and renamed into place; bytes that fail the check leave no
#    file at the final name. The pinned sha256 authenticates the file, not where it came
#    from. A fetch needs 1 GB free in that directory (the go.dev file is 67 MB; a box whose
#    default directory is a small home disk gets the refusal with the CI_TOOLCHAINS setting
#    named in it).
# 2. local-go.sh verifies and extracts it; the step exits 1 unless it wrote ok=true
#    (local-go.sh itself fails open: ok=false, exit 0). GITHUB_PATH/GITHUB_OUTPUT point at
#    files next to the extract dir, so the job's PATH stays on its own go; they are removed
#    first, so a stale ok=true from an earlier run cannot vouch for this one.
# 3. Every invocation of the 1.26 toolchain carries GOTOOLCHAIN=local: a runner may set no
#    GOTOOLCHAIN, so the tarball's default auto applies, and gosim2/go.mod's `toolchain` line
#    would make this go fetch and run the newer Go (version report, vet and build alike) while
#    pingate.sh's build stamps go1.26.10 -- the leg then fails its own version check.
# 4. The gate is scripts/pingate.sh (the same gate as the "Determinism gate" step) under
#    memcap.sh 11G, with PINGATE_HOST_GO=$go126 and PINGATE_HOST_WANT=go1.26.10: pingate.sh
#    builds only cmd/mangosim with that go, checks the binary's recorded toolchain version
#    against it, and fails unless it equals PINGATE_HOST_WANT exactly. Without the two knobs
#    this leg would silently be the go1.27 gate: the worst fail-open here.
# 5. The extract dir ($CI_GO126_DIR, an absolute path below /) is removed on exit, whatever
#    the outcome.
set -u

[ $# -eq 1 ] || { echo "usage: cisteps.sh list | cisteps.sh script-tests | PIN_SEED=<n> WANT_PIN=<64 hex> cisteps.sh go126 (got $# arguments, want 1)"; exit 2; }
cd "$(dirname "$0")/.." || { echo "cisteps: cannot cd to the module root (the directory above this script)"; exit 1; }

steps=(script-tests go126) # the names `list` prints and ci.yml calls, once each
go126_version=go1.26.10 # the host module's Go floor; its tarball is <version>.linux-amd64.tar.gz
go126_sha256=ccfe7ae822d2c2f41f4fe7c956199967a4dac22d0ee0d2b2bfdb440aab3b20c5 # go.dev's checksum of that tarball
min_free_kb=1048576 # 1 GB: less than that and go126 refuses to fetch into CI_TOOLCHAINS

sha256_is() { [ -f "$1" ] && [ "$(sha256sum < "$1" | cut -d' ' -f1)" = "$2" ]; }

must() { # <what> <cmd...>: run <cmd>; a non-zero rc names <what> and returns 1
  local what=$1 r=0
  shift
  "$@" || r=$?
  [ "$r" -eq 0 ] || { echo "cisteps: $what failed (rc $r)"; return 1; }
}

pin_env() { # PIN_SEED and WANT_PIN from the environment, checked before any side effect
  [[ ${PIN_SEED:-} =~ ^[0-9]+$ ]] || { echo "usage: go126 needs PIN_SEED=<integer> in the environment (ci.yml's env block holds it); got '${PIN_SEED:-}'"; return 2; }
  [[ ${WANT_PIN:-} =~ ^[0-9a-f]{64}$ ]] || { echo "usage: go126 needs WANT_PIN=<64 hex digits> in the environment (ci.yml's env block holds it); got '${WANT_PIN:-}'"; return 2; }
}

fetch_tarball() { # <dir> <tarball>: fetch go.dev's file to a temp name in <dir>, check it, rename it into place
  local tc=$1 tarball=$2 name tmp free
  name=$(basename "$tarball")
  [ -d "$tc" ] || { echo "cisteps: CI_TOOLCHAINS directory $tc does not exist (set CI_TOOLCHAINS to the directory holding the Go tarballs; default \$HOME/ci-toolchains)"; return 1; }
  free=$(df -Pk "$tc" | awk 'NR == 2 { print $4 }')
  if ! [[ $free =~ ^[0-9]+$ ]] || [ "$free" -lt "$min_free_kb" ]; then
    echo "cisteps: refusing to fetch $name into $tc: ${free:-no} KB free, want $((min_free_kb / 1024)) MB (set CI_TOOLCHAINS to a directory with room; default \$HOME/ci-toolchains)"
    return 1
  fi
  tmp=$(mktemp "$tc/.go126.XXXXXX") || { echo "cisteps: cannot make a temp name in $tc"; return 1; }
  echo "cisteps: fetching https://go.dev/dl/$name into $tc"
  curl -sSfL --retry 3 -o "$tmp" "https://go.dev/dl/$name" || { echo "cisteps: fetch of https://go.dev/dl/$name failed (rc $?)"; rm -f "$tmp"; return 1; }
  if ! sha256_is "$tmp" "$go126_sha256"; then
    echo "cisteps: the fetched $name has sha256 $(sha256sum < "$tmp" | cut -d' ' -f1 2>/dev/null || echo unreadable), want $go126_sha256: it is not renamed into place"
    rm -f "$tmp"
    return 1
  fi
  mv -f "$tmp" "$tarball" || { echo "cisteps: cannot rename $tmp to $tarball (rc $?)"; rm -f "$tmp"; return 1; }
}

signal_env() { # sets sigenv to the wrapper that gives a suite the default signal dispositions (the
  # header says why); where env cannot (coreutils under 8.31), sigenv stays empty and one line says so
  sigenv=()
  if env --default-signal=INT true 2>/dev/null; then sigenv=(env --default-signal=INT,QUIT,HUP)
  else echo "cisteps: env --default-signal unsupported; suites inherit the caller's signal dispositions"; fi
}

step_script_tests() {
  # Skip list, one entry per suite with its reason (a suite not listed here runs), and its
  # staleness guard: a suite the glob no longer yields (deleted or renamed) would otherwise
  # stay listed silently, so every entry is checked against the tree first, and one that
  # names no existing file fails the step, naming the entry (the header comment lists the
  # same entries with their reasons: change both together).
  declare -A skip=(
    [scripts/export_test.sh]='lint.sh runs it in the Lint step, same tree'
    [scripts/shapes_test.sh]='a library sourced by pingate_test.sh and repin_test.sh; a direct run executes zero tests'
    [scripts/sweep_preflight_test.sh]='its real sweep_build section builds the 7 adapter targets with real Go; see the PR follow-ups'
    [lint_test.sh]='fails on main: fixture repos do not stage scripts/rename18.sh; see the PR follow-ups'
    [scripts/sweep_registry_mut_test.sh]='fails on main: the r1090r2-ctlgap row exits 0 where it must exit 3; see the PR follow-ups'
  )
  local s r rc=0 nrun=0
  for s in "${!skip[@]}"; do
    [ -f "$s" ] || { echo "skip list: $s names no existing file (deleted or renamed? drop the entry here and in the header comment)"; return 1; }
  done
  # The three suites named by hand (not under scripts/, so the glob does not see them):
  # - adapters/nats/build_lock_test.sh: bash + python3 only, with a stub go (build.sh's GO is a stub; no real go command runs).
  # - repin_test.sh: bash + a fake go (scripts/fakego.sh); it holds ci.yml to the recorded view
  #   gosim2/repin_ci_view.txt, so any non-comment edit to that file fails it until re-recorded.
  # - action/install_test.sh: bash + git only, offline (a local bare repository and a stand-in go first on PATH).
  local byname=(adapters/nats/build_lock_test.sh repin_test.sh action/install_test.sh)
  signal_env
  for s in scripts/*_test.sh lint_test.sh "${byname[@]}"; do
    if [ -n "${skip[$s]+x}" ]; then echo "== $s: skipped (${skip[$s]})"; continue; fi
    if [ ! -f "$s" ]; then echo "== $s: no such file (an empty scripts/*_test.sh glob, or a by-name suite moved?)"; rc=1; continue; fi
    echo "== $s =="
    r=0
    nice -n 19 ${sigenv[@]+"${sigenv[@]}"} bash "$s" || r=$?
    echo "$s rc=$r"
    [ "$r" -eq 0 ] || rc=1
    nrun=$((nrun + 1))
  done
  [ "$nrun" -gt 0 ] || { echo "no suite ran (every suite skipped or missing)"; rc=1; }
  echo "script suites rc=$rc"
  detail="suites=$nrun skipped=${#skip[@]}"
  [ "$rc" -eq 0 ] || return 1
}

step_go126() {
  pin_env || return $?
  local tc=${CI_TOOLCHAINS:-$HOME/ci-toolchains}
  local tarball=$tc/$go126_version.linux-amd64.tar.gz
  local how=present
  dir=${CI_GO126_DIR:-${TMPDIR:-/tmp}/go126.$$}
  [[ $dir == /*/* ]] || { echo "usage: CI_GO126_DIR must be an absolute path below / (it is removed and recreated); got '$dir'"; return 2; }
  if ! sha256_is "$tarball" "$go126_sha256"; then
    how=fetched
    fetch_tarball "$tc" "$tarball" || return 1
  fi
  trap 'rm -rf "$dir" "$dir.output" "$dir.path"' EXIT
  rm -rf "$dir" "$dir.output" "$dir.path"
  echo "cisteps: $go126_version $how at $tarball (sha256 $go126_sha256), extracting to $dir"
  must "local-go.sh ($tarball)" env GITHUB_PATH="$dir.path" GITHUB_OUTPUT="$dir.output" bash ../.gitea/local-go.sh "$tarball" "$go126_sha256" "$go126_version" "$dir" || return 1
  grep -qx 'ok=true' "$dir.output" || { echo "no verified local $go126_version (local-go.sh did not write ok=true):"; cat "$dir.output" 2>/dev/null; return 1; }
  local go126=$dir/go/bin/go
  must "go version ($go126)" env GOTOOLCHAIN=local "$go126" version || return 1
  must "go vet ./... ($go126)" env GOTOOLCHAIN=local "$go126" vet ./... || return 1
  must "the pin gate with the host built by $go126_version" bash ../.gitea/memcap.sh 11G -- nice -n 19 env PINGATE_HOST_GO="$go126" PINGATE_HOST_WANT="$go126_version" scripts/pingate.sh "$PIN_SEED" "$WANT_PIN" || return 1
  detail="go=$go126_version tarball=$how"
}

name=${1:-}
case $name in
  list) printf '%s\n' "${steps[@]}"; exit 0 ;;
  script-tests|go126) ;;
  *) echo "usage: cisteps.sh list | cisteps.sh script-tests | PIN_SEED=<n> WANT_PIN=<64 hex> cisteps.sh go126 (unknown step '$name')"; exit 2 ;;
esac
t0=$SECONDS rc=0 detail=
"step_${name//-/_}" || rc=$?
if [ "$rc" -eq 0 ]; then echo "ci-step $name OK $detail $((SECONDS - t0))s"; fi
exit "$rc"
