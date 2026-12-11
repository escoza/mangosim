#!/usr/bin/env bash
# Step "race": run go test -race natively, before eval "$(mangosim env)" (which
# sets GOOS=wasip1) can reach a build, on the packages whose tests import the
# crash kit. The race detector then sees a normal native build. The exit status
# of go test is recorded in the outputs, not returned: collect.sh decides the
# verdict, so this script always exits 0.
#
# Inputs (env): INPUT_RACE (auto|kit|all|off; unset means auto, an explicit
# empty value or any other word is an error), INPUT_PACKAGES (default ./...),
# INPUT_WORKING_DIRECTORY (default .), RUNNER_TEMP, GITHUB_OUTPUT.
# Outputs (to $GITHUB_OUTPUT): mode (the resolved input: off|auto|kit|all, or
# error), status (off|none|norace|pass|fail|error), rc (the go test status,
# empty when it did not run), packages (the selected import paths, space
# separated) and log (the run's output path, empty when it did not run). mode is
# written so collect.sh reads the resolved value instead of parsing INPUT_RACE
# a second time.
set -uo pipefail

kit='go.escoza.com/mangosim/mangosim/crashtest'
# Parse the input once. An unset INPUT_RACE is the default auto; an explicit
# empty value fails closed like any other unknown word (fault-fail does the
# same in collect.sh).
race_raw="${INPUT_RACE-auto}"
case "$race_raw" in
  off|auto|kit|all) mode="$race_raw" ;;
  *) mode=error ;;
esac
packages="${INPUT_PACKAGES:-./...}"
wd="${INPUT_WORKING_DIRECTORY:-.}"
tmp="${RUNNER_TEMP:?RUNNER_TEMP is not set}/mangosim-action-race"
rm -rf "$tmp"
mkdir -p "$tmp"

# Input text is never echoed raw: san keeps printable ASCII only, so a value
# cannot add lines to GITHUB_OUTPUT.
san() { printf '%s' "$1" | LC_ALL=C tr -c '[:print:]' '?'; }

status=""
rc=""
sel=""
log=""

# emit writes the outputs (always all five), logs a one-line summary and
# exits 0: the verdict is collect.sh's.
emit() {
  {
    echo "mode=$mode"
    echo "status=$status"
    echo "rc=$rc"
    echo "packages=$(san "$sel")"
    echo "log=$log"
  } >> "${GITHUB_OUTPUT:?}"
  echo "mangosim action: race step: mode=$mode status=$status${rc:+ rc=$rc}${sel:+ packages=$(san "$sel")}"
  exit 0
}

case "$mode" in
  off)
    status=off
    emit
    ;;
  error)
    status=error
    got="$(san "${INPUT_RACE-}")"
    echo "mangosim action: race step: INPUT_RACE must be auto, kit, all or off (got: ${got:-<empty>})" >&2
    emit
    ;;
esac

cd "$wd" 2> /dev/null || { status=error; emit; }

if [ "$mode" = all ]; then
  sel="$packages"
else
  # Field 1 is the package; the rest are its test imports. Keep the package
  # only when one of the later fields is exactly the kit's import path: a
  # substring, a child package or the kit's own package (field 1) never counts.
  # shellcheck disable=SC2086 # packages is a list of patterns
  if ! listout="$(env -u GOOS -u GOARCH go list -f '{{.ImportPath}}{{range .TestImports}} {{.}}{{end}}{{range .XTestImports}} {{.}}{{end}}' $packages 2> "$tmp/list.err")"; then
    status=error
    emit
  fi
  sel="$(printf '%s\n' "$listout" | awk -v kit="$kit" '{
    for (i = 2; i <= NF; i++) {
      if ($i == kit) { print $1; break }
    }
  }' | paste -sd ' ' -)"
  if [ -z "$sel" ]; then
    status=none
    echo "mangosim action: race step: no package's tests import the crash kit"
    emit
  fi
fi

# Probe: can this runner build with the race detector at all? It needs cgo and
# a C compiler. A three-line main package with its own module keeps the probe
# off the module under test, and it must not inherit that module's Go env: a
# job-level GOWORK or GOFLAGS that names files in the workspace makes the probe
# fail here and would report "cannot build" on a runner that can, skipping the
# real run under auto. GOWORK=off and no GOFLAGS keep the probe self-contained.
probe="$tmp/probe"
mkdir -p "$probe"
printf 'module raceprobe\n\ngo 1.21\n' > "$probe/go.mod"
printf 'package main\n\nfunc main() {}\n' > "$probe/main.go"
if ! ( cd "$probe" && env -u GOOS -u GOARCH -u GOFLAGS GOWORK=off go build -race -trimpath -buildvcs=false -o /dev/null . 2> "$tmp/probe.err" ); then
  status=norace
  if [ "$mode" = auto ]; then
    echo "::warning::mangosim action: go test -race cannot build on this runner (it needs cgo and a C compiler); the native race step was skipped"
  fi
  emit
fi

log="$tmp/race.log"
echo "mangosim action: race step: go test -race -count=1 $sel"
# shellcheck disable=SC2086 # sel is a list of import paths
env -u GOOS -u GOARCH go test -race -count=1 $sel 2>&1 | tee "$log"
rc="${PIPESTATUS[0]}"
if [ "$rc" = 0 ]; then status=pass; else status=fail; fi
emit
