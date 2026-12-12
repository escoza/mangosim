#!/usr/bin/env bash
# Step "run": eval "$(mangosim env)", then go test -exec "mangosim exec" over the
# packages. The exit status of go test is recorded (output "rc"), not
# returned: the artefacts must be collected and uploaded whatever happened, and
# the exit policy is applied in a later step (enforce.sh).
#
# Inputs (env): INPUT_PACKAGES (default ./...), INPUT_SEEDS (MANGOSIM_SEEDS),
# INPUT_SCHEDMODE (MANGOSIM_SCHED), INPUT_STD (mangosim env -std),
# INPUT_FAULTS (MANGOSIM_FAULTS), INPUT_WORKING_DIRECTORY (default .).
# Outputs (to $GITHUB_OUTPUT): rc, modroot, log.
set -uo pipefail

wd="${INPUT_WORKING_DIRECTORY:-.}"
packages="${INPUT_PACKAGES:-./...}"
tmp="${RUNNER_TEMP:?RUNNER_TEMP is not set}/mangosim-action"
rm -rf "$tmp"
mkdir -p "$tmp"
cd "$wd" || exit 2

std="${INPUT_STD:-}"
sched="${INPUT_SCHEDMODE:-}"
# A goroutine order other than the default needs the test binary built with
# the sched overlay set (mangosim exec refuses it otherwise); add it.
if [ -n "$sched" ]; then
  case ",$std," in
    *,sched,*) ;;
    ,,) std="fastpath,net,exec,syscall,sched" ;;
    *) std="$std,sched" ;;
  esac
fi

envargs=()
[ -n "$std" ] && envargs+=(-std "$std")
if ! envlines="$(mangosim env ${envargs[@]+"${envargs[@]}"} 2> "$tmp/env.err")"; then
  [ -f "$tmp/env.err" ] && cat "$tmp/env.err" >&2
  echo "rc=2" >> "${GITHUB_OUTPUT:?}"
  exit 0
fi
eval "$envlines"

[ -n "${INPUT_SEEDS:-}" ] && export MANGOSIM_SEEDS="$INPUT_SEEDS"
[ -n "$sched" ] && export MANGOSIM_SCHED="$sched"
[ -n "${INPUT_FAULTS:-}" ] && export MANGOSIM_FAULTS="$INPUT_FAULTS"

# Reports newer than this marker are this run's (a cached mangosim-out may hold
# older ones).
touch "$tmp/start"
modroot="$(dirname "$(go env GOMOD)")"
echo "mangosim action: go test -exec 'mangosim exec' $packages (seeds ${MANGOSIM_SEEDS:-default}, sched ${MANGOSIM_SCHED:-default}, std ${std:-default}, faults ${MANGOSIM_FAULTS:-default})"
# shellcheck disable=SC2086 # packages is a list of patterns
go test -count=1 -exec "mangosim exec" $packages 2>&1 | tee "$tmp/test.log"
rc="${PIPESTATUS[0]}"
{
  echo "rc=$rc"
  echo "modroot=$modroot"
  echo "log=$tmp/test.log"
} >> "${GITHUB_OUTPUT:?}"
exit 0
