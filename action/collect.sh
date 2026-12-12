#!/usr/bin/env bash
# Step "collect": gather this run's mangosim exec reports into one artefact
# directory, write REPRO.md, append report.md to the step summary and decide
# whether the exit policy fails the job.
#
# Inputs (env): RUN_MODROOT, RUN_RC (from the run step), INPUT_FAIL_ON,
# INPUT_FAULT_FAIL, RACE_MODE, RACE_STATUS, RACE_RC, RACE_PACKAGES (from the
# race step), RUNNER_TEMP, GITHUB_STEP_SUMMARY, GITHUB_OUTPUT.
# Artefact layout in $RUNNER_TEMP/mangosim-artifacts:
#   report.json   JSON array, one mangosim exec report per package
#   report.md     the packages' report.md files, concatenated
#   REPRO.md      each non-passing test's exact replay and view commands
#   test.log      the go test output
#   <package>/    that package's report dir without the wasm copy:
#                 report.json, report.md, <test>/<seed>/trace.txt (+faults.json)
# Outputs (to $GITHUB_OUTPUT): failed (true|false), reason, artifact-dir.
set -uo pipefail

command -v jq > /dev/null || { echo "mangosim action: jq is required (it is preinstalled on GitHub-hosted runners)" >&2; exit 2; }

tmp="${RUNNER_TEMP:?RUNNER_TEMP is not set}/mangosim-action"
stage="$RUNNER_TEMP/mangosim-artifacts"
modroot="${RUN_MODROOT:-}"
rc="${RUN_RC:-missing}" # a missing status (run step skipped or died) is a runner error
failon_in="${INPUT_FAIL_ON:-}"
faultfail_raw="${INPUT_FAULT_FAIL-true}"
rm -rf "$stage"
mkdir -p "$stage"
[ -f "$tmp/test.log" ] && cp "$tmp/test.log" "$stage/test.log"

# Input text is never echoed raw: san keeps printable ASCII only, so a value
# cannot add lines to GITHUB_OUTPUT, the summary or the log.
san() { printf '%s' "$1" | LC_ALL=C tr -c '[:print:]' '?'; }
faultfail_s="$(san "$faultfail_raw")"

# Native race step (the step before run): its status joins the verdict, the
# summary and REPRO.md. race.sh parses the race input once and writes the
# resolved mode; this script reads that output and never parses the input
# itself (R3).
# An empty mode means the step did not run or died: with no status either, that
# fails closed below. A missing status means the same.
race_in="$(san "${RACE_MODE:-}")"
race_status_raw="${RACE_STATUS:-}"
race_rc_raw="${RACE_RC:-}"
race_pkgs_raw="${RACE_PACKAGES:-}"
race_status_s="$(san "$race_status_raw")"
race_rc_s="$(san "$race_rc_raw")"
race_pkgs_s="$(san "$race_pkgs_raw")"

# race_section prints the native race step's section for REPRO.md and the
# summary: the status, the packages and, for a failing run, the command.
race_section() {
  echo "## Native race step"
  echo
  echo "status: ${race_status_s:-missing}"
  echo
  echo "packages: ${race_pkgs_s:-none}"
  if [ "$race_status_raw" = fail ]; then
    echo
    echo "Repeat with (run it in a shell where mangosim env was not evaluated):"
    echo
    echo "    go test -race -count=1 $race_pkgs_s"
  fi
}

# fault-fail input: "true" (default) or "false"; any other value (including an
# explicit empty string) fails closed.
faultfail_bad=""
case "$faultfail_raw" in
  true|false) faultfail="$faultfail_raw" ;;
  *)
    faultfail=""
    faultfail_bad="fault-fail must be true or false (got: ${faultfail_s:-<empty>})"
    ;;
esac

# Exit policy:
# - When fail-on is empty, the default is stable-fail,flaky, plus fault-fail
#   unless fault-fail is false.
# - When fail-on is non-empty, it is parsed as a comma list of per-test rollups
#   (flaky-under-sim is flaky; "internal" is accepted in the list but fails the
#   job whether or not it is listed, see "always" below; a token with whitespace
#   inside is not a rollup name and ends up in bad; an explicit policy that is
#   empty after parsing is a configuration error and fails closed).
#   - With fault-fail: true, fault-fail is added if not already listed.
#   - With fault-fail: false, listing fault-fail in fail-on fails closed with a
#     message naming both inputs.
bad=""
empty_explicit=false
ff_conflict=false
if [ -z "$failon_in" ]; then
  if [ "$faultfail" = false ]; then
    policy='["stable-fail","flaky"]'
  else
    policy='["stable-fail","flaky","fault-fail"]'
  fi
else
  policy="$(jq -cn --arg s "$failon_in" '$s | split(",") | map(gsub("^\\s+|\\s+$"; "") | select(. != "") | if . == "flaky-under-sim" then "flaky" else . end)')" || policy='[]'
  bad="$(jq -r '[.[] | select(IN("stable-fail","flaky","fault-fail","timeout","watchdog","inconclusive","unsupported","internal") | not)] | join(", ")' <<< "$policy")" || bad="unparseable fail-on"
  npolicy="$(jq 'length' <<< "$policy" 2> /dev/null || echo 0)"
  if [ "$npolicy" = 0 ]; then
    empty_explicit=true
  else
    has_ff="$(jq 'index("fault-fail") != null' <<< "$policy" 2> /dev/null || echo err)"
    if [ "$has_ff" = err ]; then
      bad="${bad:+$bad, }unparseable fail-on"
    elif [ "$faultfail" = true ] && [ "$has_ff" != true ]; then
      policy="$(jq -c '. + ["fault-fail"]' <<< "$policy")" || bad="${bad:+$bad, }unparseable fail-on"
    elif [ "$faultfail" = false ] && [ "$has_ff" = true ]; then
      ff_conflict=true
    fi
  fi
fi
policy_s="$(san "$(jq -r 'join(",")' <<< "$policy" 2> /dev/null || printf '%s' "$failon_in")")"

execroot="$modroot/mangosim-out/exec"
reports=()
if [ -n "$modroot" ] && [ -d "$execroot" ]; then
  while IFS= read -r f; do reports+=("$f"); done < <(find "$execroot" -name report.json -newer "$tmp/start" | sort)
fi

for f in ${reports[@]+"${reports[@]}"}; do
  d="$(dirname "$f")"
  rel="${d#"$execroot"/}"
  mkdir -p "$stage/$rel"
  tar -C "$d" --exclude='*.wasm' -cf - . | tar -C "$stage/$rel" -xf -
done

if [ "${#reports[@]}" -gt 0 ]; then
  jq -s '.' "${reports[@]}" > "$stage/report.json" # portable-ok: guarded by #reports[@] > 0
  for f in "${reports[@]}"; do cat "$(dirname "$f")/report.md"; echo; done > "$stage/report.md" # portable-ok: guarded by #reports[@] > 0
else
  echo '[]' > "$stage/report.json"
  echo "mangosim exec wrote no report (go test exit $rc); see test.log." > "$stage/report.md"
fi

# REPRO.md: per non-passing test, the replay and view commands mangosim exec
# printed, and the same with the trace path inside this artefact. Run them from
# a checkout of the same commit, after eval "$(mangosim env)" in the working
# directory.
{
  echo "# Reproducing the failures"
  echo
  echo 'Check out the same commit, install mangosim, then in the same directory run `eval "$(mangosim env)"` and the command below. Replays are exact: the same seed gives the same trace.'
  echo
  n=0
  for f in ${reports[@]+"${reports[@]}"}; do
    d="$(dirname "$f")"
    rel="${d#"$execroot"/}"
    jq -r --arg old "$d/" --arg new "<artifact>/$rel/" '
      def fix: if . == null or . == "" then empty else (split($old) | join($new)) end;
      def q: if test("^[A-Za-z0-9_./=:,+@^-]+$") then . else @sh end;
      . as $r | $r.tests[] | select(.rollup != "stable-pass") |
      (.replay // "") as $rep |
      ([.seeds[] | select(.replay == $rep) | .trace][0] // "") as $tr |
      "## \($r.package): \(.name) (\(.rollup)\(if .tag then ", " + .tag else "" end))\n" +
      (if (.failing_seeds // []) | length > 0 then "\nfailing seeds: \(.failing_seeds | map(tostring) | join(" "))\n" else "" end) +
      (if (.reason // "") != "" then "\nreason: \(.reason)\n" else "" end) +
      (if (.replay // "") != "" then "\nreplay:\n\n    \(.replay)\n" else "" end) +
      (if (.replay // "") != "" and ((.replay | split($old) | length) > 1) then "\nreplay from the downloaded artefact:\n\n    \(.replay | fix)\n" else "" end) +
      (if $tr != "" then "\nview:\n\n    mangosim view \($tr | q)\n" else "" end) +
      (if $tr != "" and (($tr | split($old) | length) > 1) then "\nview from the downloaded artefact:\n\n    mangosim view \($tr | fix | q)\n" else "" end) +
      ([.seeds[] | select((.plan_replay // "") != "") | "\nseed \(.seed) plan replay:\n\n    \(.plan_replay)\n"] | join(""))
    ' "$f"
  done > "$tmp/repro.body"
  if [ -s "$tmp/repro.body" ]; then cat "$tmp/repro.body"; else echo "No test failed, flaked, timed out or was left without a verdict."; fi
  echo
  race_section
} > "$stage/REPRO.md"

# Verdict.
hits="$(jq -rs --argjson p "$policy" '[.[] | .package as $pk | .tests[] | select(.rollup as $r | $p | index($r)) | "\($pk): \(.name) \(.rollup)"] | join("; ")' "${reports[@]:-/dev/null}" 2> /dev/null)" || hits="a report could not be read"
# Always fatal, whatever fail-on says: a test with rollup "internal" (mangosim
# itself failed), and a test whose rollup this script does not know (a newer
# mangosim than this action; fail closed and name it).
always="$(jq -rs '[.[] | .package as $pk | .tests[] | select(.rollup as $r | ["stable-pass","stable-fail","flaky","fault-fail","timeout","watchdog","inconclusive","unsupported"] | index($r) | not) | "\($pk): \(.name) \(if .rollup == "internal" then "internal (a failure of mangosim, not of the test)" else "unknown rollup " + (.rollup | tostring) end)"] | join("; ")' "${reports[@]:-/dev/null}" 2> /dev/null)" || always="a report could not be read"
# Runner errors are fatal per package, whatever the other packages did: every
# "FAIL <pkg>" line of test.log needs a report from this run for that package
# with a non-passing test. A FAIL without one is a crash, a build or setup
# failure, or a TestMain exit. A non-zero go test status with no FAIL line at
# all (go test itself died, or the status is missing) is fatal too.
failpkgs=()
if [ -f "$tmp/test.log" ]; then
  while IFS= read -r p; do failpkgs+=("$p"); done < <(sed -nE 's/^FAIL[[:space:]]+([^[:space:]]+).*/\1/p' "$tmp/test.log" | sort -u)
fi
unreported=""
for p in ${failpkgs[@]+"${failpkgs[@]}"}; do
  has="$(jq -s --arg p "$p" 'any(.[]; .package == $p and any(.tests[]; .rollup != "stable-pass"))' "${reports[@]:-/dev/null}" 2> /dev/null || echo false)"
  [ "$has" = true ] || unreported="${unreported:+$unreported, }$p"
done

failed=false
reasons=()
if [ -n "$faultfail_bad" ]; then
  failed=true
  reasons+=("$faultfail_bad")
fi
if [ "$ff_conflict" = true ]; then
  failed=true
  reasons+=("conflicting inputs: fault-fail is false, but fail-on lists fault-fail (remove fault-fail from fail-on or set fault-fail: true)")
fi
if [ -n "$bad" ]; then
  failed=true
  reasons+=("fail-on names unknown rollup(s): $bad")
elif [ "$empty_explicit" = true ]; then
  failed=true
  reasons+=("fail-on is empty after parsing (give at least one rollup, e.g. stable-fail,flaky)")
fi
if [ -n "$hits" ]; then
  failed=true
  reasons+=("exit policy ($policy_s): $hits")
fi
if [ -n "$always" ]; then
  failed=true
  reasons+=("always fatal: $always")
fi
if [ -n "$unreported" ]; then
  failed=true
  reasons+=("runner error: package(s) failed without a failing test in this run's report: $unreported; see test.log")
elif [ "$rc" != 0 ] && [ "${#failpkgs[@]}" = 0 ]; then
  failed=true
  reasons+=("go test exit status $rc with no failing package in test.log (runner or build error); see test.log")
fi
if [ -f "$tmp/test.log" ] && grep -Eq '\[(build|setup) failed\]' "$tmp/test.log"; then
  failed=true
  reasons+=("a package failed to build or set up; see test.log")
fi
# Native race step: its verdict fails the job whatever fail-on and fault-fail
# say, and its reason comes last, after the existing ones. A status outside the
# outputs table, or no status at all, means the step did not run, died or
# refused its input (fail closed). norace fails only under kit and all: under
# auto the step skips with a warning on a runner that cannot build -race.
race_reason=""
if [ "$race_in" = off ]; then
  case "$race_status_raw" in
    ""|off) ;;
    *) race_reason="native race step ran although race is off" ;;
  esac
else
  case "$race_status_raw" in
    pass|none|off) ;; # ran (off is not a state this step writes for a non-off input)
    fail) race_reason="native race step: go test -race exit ${race_rc_s}" ;;
    norace)
      case "$race_in" in
        kit|all) race_reason="native race step: go test -race cannot build on this runner" ;;
      esac
      ;;
    *) race_reason="native race step gave no result" ;;
  esac
fi
if [ -n "$race_reason" ]; then
  failed=true
  reasons+=("$race_reason")
fi
reason=""
for r in ${reasons[@]+"${reasons[@]}"}; do reason="${reason:+$reason | }$(san "$r")"; done

{
  echo "## mangosim exec"
  echo
  if [ "$failed" = true ]; then echo "**Failed:** $reason"; else echo "**Passed** the exit policy ($policy_s)."; fi
  if [ "$faultfail" = false ] && [ "$ff_conflict" != true ]; then
    echo
    echo "Note: \`fault-fail: false\` is set; \`fault-fail\` results did not fail the job."
  fi
  echo
  cat "$stage/report.md"
  if [ "$failed" = true ] && [ "${#reports[@]}" -gt 0 ]; then
    echo
    echo "Replay commands are in REPRO.md in the uploaded artefact."
  fi
  echo
  race_section
} > "$tmp/summary.md"
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then cat "$tmp/summary.md" >> "$GITHUB_STEP_SUMMARY"; fi
cp "$tmp/summary.md" "$stage/summary.md"

# Outputs: values go in the heredoc form with a random delimiter and are
# sanitized; failed is last and comes from the computed verdict only.
delim="MANGOSIM_EOF_$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')"
{
  echo "reason<<$delim"
  echo "$reason"
  echo "$delim"
  echo "artifact-dir=$stage"
  if [ "$failed" = true ]; then echo "failed=true"; else echo "failed=false"; fi
} >> "${GITHUB_OUTPUT:?}"
echo "mangosim action: ${#reports[@]} report(s), failed=$failed${reason:+ ($reason)}"
exit 0
