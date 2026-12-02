#!/usr/bin/env bash
# cisteps_test.sh [cisteps.sh]: tests for scripts/cisteps.sh, bash only. No Go runs, nothing
# is downloaded, and the real local-go.sh, memcap.sh and pingate.sh are never called: every
# row runs a copy of the script in a scratch module tree whose ../.gitea/ holds stubs that
# record their call (local-go.sh, memcap.sh, pingate.sh), and whose PATH holds a fake curl,
# df and go (checked to be the ones `command -v` finds before a row runs; a real one must
# never run here). The go126 rows plant a fake tarball's sha256 in place of the real pin (the
# real one is go.dev's, so no fixture can carry it); the substitution is anchored on the real
# constant, so a script whose constant changed alone is judged against the fake tarball and
# fails: that is its kill. GOTOOLCHAIN is forced to auto in every row (what a runner that
# sets none gives, and not the `local` a box may export), so a dropped GOTOOLCHAIN=local shows.
# Rows (the plan's list "B, cisteps.sh" and the ci-split-test.sh rows that moved here with the
# step body):
#   script-tests: a passing, a failing and a skipped suite gives rc 1, names the failing one
#     and still runs the suites after it; all pass gives rc 0 with the receipt as the last
#     line; a suite that exits 0, 1, 2 or 127, or dies by a signal: 0 passes with the receipt,
#     each other is rc 1 with no receipt and the suite's own rc= line; a skip entry naming no
#     file (missing, a directory) fails before any suite runs; an empty glob fails naming the
#     pattern; every suite skipped fails (no suite ran), one suite running passes; the three
#     by-name suites run, in order, after the glob, and one failing is named while the others
#     run; the skip names equal a list pinned here; the real module's *_test.sh set (a no-op
#     stub per name) is exactly what runs or is skipped, and the skipped ones are exactly the
#     skip list; a caller that ignores HUP, INT and QUIT (a detached job) does not hand that
#     on: a stub suite reading /proc/self/status sees none of the three ignored; an env
#     without --default-signal (a fake on PATH) prints the one line saying so, once, and the
#     stub then sees all three ignored.
#   go126: tarball present and good (no fetch), missing (fetch good), fetch fails, fetched
#     bytes with a wrong sha256 leave no file at the final name and no temp file, present but
#     wrong (replaced by a good fetch, left as found by a bad one), free space at 1 GB exactly,
#     one KB under and over, unknown (df fails or prints no number) and a missing CI_TOOLCHAINS
#     directory; ok=false, no output line, a stale ok=true from an earlier run, local-go.sh's
#     own rc; every must() call (local-go.sh, go version, go vet, the pin gate) at rc 0, 1, 2,
#     127 and a death by SIGTERM; version and vet failures; pingate failure; the output line's
#     malformed shapes;
#     PIN_SEED or WANT_PIN unset or malformed (a shape table) exits 2 before any side effect;
#     CI_GO126_DIR shapes; the extract dir is removed.
#   structure: list prints exactly the two names; ci.yml calls each once, in the two steps
#     with their names byte for byte and working-directory gosim2, keeps PIN_SEED and
#     WANT_PIN in its env block, and holds nothing of the moved bodies; usage shapes; run
#     from anywhere. These rows read the real .gitea/workflows/ci.yml next to the module (a
#     job that ships only gosim2/ recreates it, as repin.sh's header shows) and fail naming
#     the missing file; the mutants mode refuses to run without it (every mutant would be
#     "killed" by that one row).
#   cisteps_test.sh mutants   plants one wrong version per failure path (the MUT table below)
#     in a scratch copy and requires this suite to fail on each, printing the killing rows
#     (harness checklist items 14 and 16). MUT_CHUNK=k/n runs rows k, k+n, ... (one per slot).
#   cisteps_test.sh [cisteps.sh]   default: the cisteps.sh next to this file; SCRIPT=<path>
#     is the env form the mutants mode uses.
set -u
here=$(cd "$(dirname "$0")" && pwd)
SELF=$(realpath "$0" 2>/dev/null || printf '%s\n' "$0")
STEPS=${1:-${SCRIPT:-$here/cisteps.sh}}
ciyml=$here/../../.gitea/workflows/ci.yml
REAL_SHA256=ccfe7ae822d2c2f41f4fe7c956199967a4dac22d0ee0d2b2bfdb440aab3b20c5 # the pin cisteps.sh holds; d3-pins.tsv and d3gate_test.sh read it too
REAL_VERSION=go1.26.10
TARNAME=$REAL_VERSION.linux-amd64.tar.gz
LIST_WANT=$'script-tests\ngo126'
SKIP_PINNED=$'lint_test.sh\nscripts/export_test.sh\nscripts/shapes_test.sh\nscripts/sweep_preflight_test.sh\nscripts/sweep_registry_mut_test.sh'
WANT=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef # any 64 hex digits: the stub gate takes any. Never a real pin (repin_test.sh pin-locations: a file holding the pin must be in repin.sh's spot table)
GOOD='PK fake go1.26.10 tarball: cisteps_test'
BAD='not the tarball'
BAD2='also not the tarball'
GH=$(printf '%s' "$GOOD" | sha256sum | cut -d' ' -f1)
BH=$(printf '%s' "$BAD" | sha256sum | cut -d' ' -f1)
ZERO64=0000000000000000000000000000000000000000000000000000000000000000

if [ "${1:-}" = mutants ]; then
  [ -f "$ciyml" ] || { echo "mutants: no ci.yml at $ciyml (recreate it, as repin.sh's header shows: without it every mutant is killed by s-ci-yml)"; exit 2; }
  M=$(mktemp -d "${TMPDIR:-/tmp}/cisteps-mut.XXXXXX") || exit 1
  trap 'rm -rf "$M"' EXIT
  src=$here/cisteps.sh
  bad=0 ci=0 chunk=${MUT_CHUNK:-1/1} # k/n: only rows k, k+n, k+2n, ... (one slot per chunk)
  [[ $chunk =~ ^([1-9][0-9]*)/([1-9][0-9]*)$ ]] && [ "${BASH_REMATCH[1]}" -le "${BASH_REMATCH[2]}" ] || { echo "bad MUT_CHUNK '$chunk'"; exit 2; }
  ck=${BASH_REMATCH[1]} cn=${BASH_REMATCH[2]}
  # name@sed expression, applied to cisteps.sh (the plant must change the file or it is a
  # NOOP); one row per failure path, plus the boundaries (first/last by-name suite, the
  # free-space limit under and over, the regexes unanchored). A row named r- is a plant the
  # review of this script made (review 3857), kept so each stays killed.
  while IFS='@' read -r name expr; do
    [ -n "$name" ] || continue
    ci=$((ci + 1))
    [ $(((ci - ck) % cn)) -eq 0 ] || continue
    sed "$expr" "$src" >"$M/p.sh" || { echo "SED-FAILED $name"; bad=1; continue; }
    if cmp -s "$src" "$M/p.sh"; then echo "MUTANT-NOOP $name"; bad=1; continue; fi
    bash -n "$M/p.sh" 2>/dev/null || { echo "MUTANT-BROKEN $name (the plant does not parse: a kill by every row would prove nothing)"; bad=1; continue; }
    if SCRIPT=$M/p.sh bash "$SELF" </dev/null >"$M/log" 2>&1; then
      echo "SURVIVED $name"; bad=1
    else
      echo "KILLED $name: $(grep -o 'cisteps_test: FAIL [^ ]*' "$M/log" | sed 's/cisteps_test: FAIL //' | LC_ALL=C sort -u | tr '\n' ' ')"
    fi
  done <<'MUT'
st-suite-rc-dropped@s/bash "\$s" || r=\$?$/bash "$s" || true/
st-stop-at-first-failure@s/^    \[ "\$r" -eq 0 \] || rc=1$/    [ "$r" -eq 0 ] || { rc=1; break; }/
r-suite-rc1-excused@s/^    \[ "\$r" -eq 0 \] || rc=1$/    [ "$r" -lt 2 ] || rc=1/
r-suite-rc127-excused@s/^    \[ "\$r" -eq 0 \] || rc=1$/    [ "$r" -eq 0 ] || [ "$r" -eq 127 ] || rc=1/
r-suite-signal-excused@s/^    \[ "\$r" -eq 0 \] || rc=1$/    [ "$r" -eq 0 ] || [ "$r" -eq 143 ] || rc=1/
st-staleness-guard-removed@s/^    \[ -f "\$s" \] || { echo "skip list.*$/    :/
st-staleness-e-not-f@s/^    \[ -f "\$s" \] || { echo "skip list/    [ -e "$s" ] || { echo "skip list/
st-zero-suites-pass@s/^  \[ "\$nrun" -gt 0 \] || {/  false || {/
r-drop-one-suite-by-name@s|^    if \[ -n "\${skip\[\$s\]+x}" \]; then|    [ "$s" = scripts/d3gate_test.sh ] \&\& continue\n    if [ -n "${skip[$s]+x}" ]; then|
st-byname-build-lock-removed@s/^  local byname=(adapters\/nats\/build_lock_test\.sh repin_test\.sh action\/install_test\.sh)$/  local byname=(repin_test.sh action\/install_test.sh)/
st-byname-repin-removed@s/^  local byname=(adapters\/nats\/build_lock_test\.sh repin_test\.sh action\/install_test\.sh)$/  local byname=(adapters\/nats\/build_lock_test.sh action\/install_test.sh)/
st-byname-install-removed@s/^  local byname=(adapters\/nats\/build_lock_test\.sh repin_test\.sh action\/install_test\.sh)$/  local byname=(adapters\/nats\/build_lock_test.sh repin_test.sh)/
st-missing-suite-ignored@s/^    if \[ ! -f "\$s" \]; then echo "== \$s: no such file/    if false; then echo "== $s: no such file/
receipt-on-failure@s/^if \[ "\$rc" -eq 0 \]; then echo "ci-step/if true; then echo "ci-step/
st-skip-added-unpinned@s/^    \[scripts\/export_test\.sh\]=/    [scripts\/ci_test.sh]='added without the pinned list'\n    [scripts\/export_test.sh]=/
st-skip-lookup-flipped@s/if \[ -n "${skip\[\$s\]+x}" \]; then/if [ -z "${skip[$s]+x}" ]; then/
st-skip-lookup-all-skipped@s/${skip\[\$s\]+x}/${skip[$s]-x}/
st-rc-line-dropped@s/^  echo "script suites rc=\$rc"$/:/
st-rc-line-misspelled@s/script suites rc=/script suite rc=/
st-skip-keys-quoted@s/^    \[scripts\/export_test\.sh\]=/    ["scripts\/export_test.sh"]=/;s/^    \[scripts\/shapes_test\.sh\]=/    ["scripts\/shapes_test.sh"]=/;s/^    \[scripts\/sweep_preflight_test\.sh\]=/    ["scripts\/sweep_preflight_test.sh"]=/;s/^    \[lint_test\.sh\]=/    ["lint_test.sh"]=/;s/^    \[scripts\/sweep_registry_mut_test\.sh\]=/    ["scripts\/sweep_registry_mut_test.sh"]=/
st-default-signal-dropped@s|^  if env --default-signal=INT true 2>/dev/null; then sigenv=(env --default-signal=INT,QUIT,HUP)$|  if env --default-signal=INT true 2>/dev/null; then sigenv=()|
st-default-signal-no-int@s|^  if env --default-signal=INT true 2>/dev/null; then sigenv=(env --default-signal=INT,QUIT,HUP)$|  if env --default-signal=INT true 2>/dev/null; then sigenv=(env --default-signal=QUIT,HUP)|
st-unsupported-line-dropped@s|^  else echo "cisteps: env --default-signal unsupported;.*"; fi$|  else :; fi|
st-default-signal-probe-inverted@s|^  if env --default-signal=INT true 2>/dev/null; then sigenv=|  if ! env --default-signal=INT true 2>/dev/null; then sigenv=|
r-sig-quit-dropped@s|^  if env --default-signal=INT true 2>/dev/null; then sigenv=(env --default-signal=INT,QUIT,HUP)$|  if env --default-signal=INT true 2>/dev/null; then sigenv=(env --default-signal=INT,HUP)|
r-sig-hup-dropped@s|^  if env --default-signal=INT true 2>/dev/null; then sigenv=(env --default-signal=INT,QUIT,HUP)$|  if env --default-signal=INT true 2>/dev/null; then sigenv=(env --default-signal=INT,QUIT)|
list-third-step@s/^steps=(script-tests go126)/steps=(script-tests go126 pin)/
g-hostgo-not-passed@s/env PINGATE_HOST_GO="\$go126" PINGATE_HOST_WANT="\$go126_version" scripts\/pingate\.sh/env PINGATE_HOST_WANT="$go126_version" scripts\/pingate.sh/
g-hostwant-not-passed@s/env PINGATE_HOST_GO="\$go126" PINGATE_HOST_WANT="\$go126_version" scripts\/pingate\.sh/env PINGATE_HOST_GO="$go126" scripts\/pingate.sh/
g-version-toolchain-auto@s/must "go version (\$go126)" env GOTOOLCHAIN=local/must "go version ($go126)" env/
g-vet-toolchain-auto@s/must "go vet \.\/\.\.\. (\$go126)" env GOTOOLCHAIN=local/must "go vet .\/... ($go126)" env/
g-version-rc-ignored@s/^  must "go version (\$go126)" env GOTOOLCHAIN=local "\$go126" version || return 1$/env GOTOOLCHAIN=local "$go126" version || true/
g-vet-rc-ignored@s/^  must "go vet \.\/\.\.\. (\$go126)" env GOTOOLCHAIN=local "\$go126" vet \.\/\.\.\. || return 1$/env GOTOOLCHAIN=local "$go126" vet .\/... || true/
g-pingate-rc-ignored@s/^  must "the pin gate .*"\$WANT_PIN" || return 1$/bash ..\/.gitea\/memcap.sh 11G -- nice -n 19 env PINGATE_HOST_GO="$go126" PINGATE_HOST_WANT="$go126_version" scripts\/pingate.sh "$PIN_SEED" "$WANT_PIN" || true/
g-memcap-dropped@s/bash \.\.\/\.gitea\/memcap\.sh 11G -- nice -n 19 env/nice -n 19 env/
r-must-rc1-excused@s/^  \[ "\$r" -eq 0 \] || { echo "cisteps: \$what failed (rc \$r)"; return 1; }$/  [ "$r" -lt 2 ] || { echo "cisteps: $what failed (rc $r)"; return 1; }/
r-must-rc127-excused@s/^  \[ "\$r" -eq 0 \] || { echo "cisteps: \$what failed (rc \$r)"; return 1; }$/  [ "$r" -eq 0 ] || [ "$r" -eq 127 ] || { echo "cisteps: $what failed (rc $r)"; return 1; }/
r-must-signal-excused@s/^  \[ "\$r" -eq 0 \] || { echo "cisteps: \$what failed (rc \$r)"; return 1; }$/  [ "$r" -eq 0 ] || [ "$r" -eq 143 ] || { echo "cisteps: $what failed (rc $r)"; return 1; }/
g-localgo-rc-ignored@s/^  must "local-go\.sh .*"\$dir" || return 1$/env GITHUB_PATH="$dir.path" GITHUB_OUTPUT="$dir.output" bash ..\/.gitea\/local-go.sh "$tarball" "$go126_sha256" "$go126_version" "$dir" || true/
g-ok-check-removed@s/^  grep -qx .ok=true. "\$dir\.output" || {/  false || {/
g-stale-ok-kept@s/^  rm -rf "\$dir" "\$dir\.output" "\$dir\.path"$/  rm -rf "$dir"/
g-unverified-renamed@s/^  if ! sha256_is "\$tmp" "\$go126_sha256"; then/  if false; then/
g-sha-of-present-not-checked@s/^  if ! sha256_is "\$tarball" "\$go126_sha256"; then/  if ! [ -f "$tarball" ]; then/
g-bad-fetch-temp-kept@s/^    rm -f "\$tmp"$/    :/
g-failed-fetch-temp-kept@s/failed (rc \$?)"; rm -f "\$tmp"; return 1/failed (rc $?)"; return 1/
g-free-space-check-dropped@s/^  if ! \[\[ \$free =~ \^\[0-9\]+\$ \]\] || \[ "\$free" -lt "\$min_free_kb" \]; then/  if false; then/
g-min-free-lowered@s/^min_free_kb=1048576 /min_free_kb=1048575 /
g-min-free-raised@s/^min_free_kb=1048576 /min_free_kb=1048577 /
g-tc-dir-check-removed@s/^  \[ -d "\$tc" \] || { echo "cisteps: CI_TOOLCHAINS directory.*$/  :/
g-fetch-no-retry@s/curl -sSfL --retry 3 -o/curl -sSfL -o/
g-fetch-url-wrong@s|https://go\.dev/dl/\$name|https://go.dev/dl/wrong-$name|
g-sha256-changed@s/^go126_sha256=ccfe[0-9a-f]*/go126_sha256=0000000000000000000000000000000000000000000000000000000000000000/
g-version-changed@s/^go126_version=go1\.26\.10 /go126_version=go1.27.3 /
g-pinseed-check-removed@s/^  \[\[ ${PIN_SEED:-} =~ \^\[0-9\]+\$ \]\] || {/  [[ ${PIN_SEED:-} =~ .* ]] || {/
g-pinseed-unanchored@s/=~ \^\[0-9\]+\$ \]\] || { echo "usage: go126 needs PIN_SEED/=~ ^[0-9] ]] || { echo "usage: go126 needs PIN_SEED/
g-wantpin-check-removed@s/^  \[\[ ${WANT_PIN:-} =~ \^\[0-9a-f\]{64}\$ \]\] || {/  [[ ${WANT_PIN:-} =~ .* ]] || {/
g-wantpin-unanchored@s/=~ \^\[0-9a-f\]{64}\$ \]\]/=~ ^[0-9a-f]{63} ]]/
g-dir-guard-loosened@s/== \/[*]\/[*] \]\]/== \/* ]]/
g-extract-dir-kept@s/^  trap .*EXIT$/  :/
MUT
  [ "$bad" = 0 ] && echo "all mutants killed ($ci rows)"
  exit "$bad"
fi

pass=0
fail=0
bad=0
D= REC= X= OUT= rc=0

suite() { # <path under gosim2/> <rc>: a stub suite that prints its name and exits <rc>
  local p=$D/gosim2/$1
  mkdir -p "$(dirname "$p")"
  printf '#!/usr/bin/env bash\necho "stub %s"\nexit %s\n' "$1" "$2" >"$p"
}

mk() { # a fresh scratch module tree $D: a copy of the script under test (the real sha256 pin
  # replaced by the fake tarball's), stub ../.gitea/local-go.sh, ../.gitea/memcap.sh and
  # scripts/pingate.sh that record their call to $REC, the five skip-list files and the three
  # by-name suites as no-op stubs, a fake curl, df and go in $D/bin, and an empty $D/tc
  D=$(mktemp -d "${TMPDIR:-/tmp}/cisteps.XXXXXX") || return 1
  REC=$D/rec
  X=$D/x
  mkdir -p "$D/gosim2/scripts" "$D/gosim2/adapters/nats" "$D/gosim2/action" "$D/.gitea" "$D/bin" "$D/tc" "$D/tmp" "$D/home"
  sed "s/^go126_sha256=$REAL_SHA256/go126_sha256=$GH/" "$STEPS" >"$D/gosim2/scripts/cisteps.sh"
  cat >"$D/.gitea/local-go.sh" <<'EOF'
#!/usr/bin/env bash
# stub: records its arguments; makes <destdir>/go/bin/go (a fake answering version and vet,
# recording each call with its GOTOOLCHAIN); writes ok=$FAKE_LOCALGO_OK (default true) to
# GITHUB_OUTPUT (FAKE_LOCALGO_OK=none: writes nothing; FAKE_LOCALGO_RAW, possibly empty: writes
# exactly that line instead; FAKE_LOCALGO_OUTDIR: makes GITHUB_OUTPUT a directory); exits
# FAKE_LOCALGO_RC (default 0), or dies by SIGTERM first when FAKE_LOCALGO_SIG is set. Unlike the
# real one it never checks the tarball. Its go exits FAKE_VERSION_RC / FAKE_VET_RC (default 0), or
# dies by SIGTERM when FAKE_VERSION_SIG / FAKE_VET_SIG is set.
printf 'local-go %s\n' "$*" >>"$REC"
ver=$3 dest=$4
mkdir -p "$dest/go/bin"
cat >"$dest/go/bin/go" <<GO
#!/usr/bin/env bash
printf 'go %s GOTOOLCHAIN=%s\n' "\$*" "\${GOTOOLCHAIN:-unset}" >>"$REC"
case \${1:-} in version) echo "go version $ver linux/amd64"; sig=\${FAKE_VERSION_SIG:-}; r=\${FAKE_VERSION_RC:-0} ;; vet) echo "vet: \$*"; sig=\${FAKE_VET_SIG:-}; r=\${FAKE_VET_RC:-0} ;; *) exit 3 ;; esac
[ -z "\$sig" ] || kill -TERM "\$\$"
exit "\$r"
GO
chmod +x "$dest/go/bin/go"
if [ -n "${FAKE_LOCALGO_OUTDIR:-}" ]; then rm -rf "${GITHUB_OUTPUT:-/dev/null}"; mkdir -p "${GITHUB_OUTPUT:-/tmp/x}"; exit "${FAKE_LOCALGO_RC:-0}"; fi
okv=${FAKE_LOCALGO_OK-true} # unset: true; none: nothing
if [ -z "${FAKE_LOCALGO_RAW+x}" ]; then [ "$okv" != none ] && echo "ok=$okv" >>"${GITHUB_OUTPUT:-/dev/null}"
else printf '%s\n' "$FAKE_LOCALGO_RAW" >>"${GITHUB_OUTPUT:-/dev/null}"; fi
[ -z "${FAKE_LOCALGO_SIG:-}" ] || kill -TERM "$$"
exit "${FAKE_LOCALGO_RC:-0}"
EOF
  cat >"$D/.gitea/memcap.sh" <<'EOF'
#!/usr/bin/env bash
# stub: records its arguments, then runs the command after -- (the cap itself is not modelled)
printf 'memcap %s\n' "$*" >>"$REC"
[ "${1:-}" = 11G ] && [ "${2:-}" = -- ] || { echo "stub memcap: usage: memcap.sh <MemoryMax> -- <cmd>"; exit 2; }
shift 2
exec "$@"
EOF
  cat >"$D/gosim2/scripts/pingate.sh" <<'EOF'
#!/usr/bin/env bash
# stub: records its arguments and the two host knobs, exits FAKE_PINGATE_RC (default 0), or dies
# by SIGTERM when FAKE_PINGATE_SIG is set. It does NOT fail when a knob is missing: the real gate
# would then silently be the go1.27 gate, which is exactly what the rows catch through this record.
printf 'pingate %s HOST_GO=%s HOST_WANT=%s\n' "$*" "${PINGATE_HOST_GO:-unset}" "${PINGATE_HOST_WANT:-unset}" >>"$REC"
[ -z "${FAKE_PINGATE_SIG:-}" ] || kill -TERM "$$"
exit "${FAKE_PINGATE_RC:-0}"
EOF
  cat >"$D/bin/curl" <<'EOF'
#!/usr/bin/env bash
# fake curl: records its arguments; writes $FAKE_CURL_BODY to the -o file (unset: writes
# nothing); exits FAKE_CURL_RC (default 0). Nothing is downloaded.
printf 'curl %s\n' "$*" >>"$REC"
out=
while [ $# -gt 0 ]; do [ "${1:-}" = -o ] && out=$2; shift; done
[ -n "${FAKE_CURL_BODY:-}" ] && [ -n "$out" ] && printf '%s' "$FAKE_CURL_BODY" >"$out"
exit "${FAKE_CURL_RC:-0}"
EOF
  cat >"$D/bin/df" <<'EOF'
#!/usr/bin/env bash
# fake df: one filesystem line with $FAKE_DF_AVAIL KB available (unset: fails like df on a
# missing path; any other value is printed as given, so a non-number reaches the script)
[ -n "${FAKE_DF_AVAIL:-}" ] || { echo "df: cannot access: No such file or directory" >&2; exit 1; }
printf 'Filesystem 1024-blocks Used Available Capacity Mounted on\nfs 100 100 %s 1%% /\n' "$FAKE_DF_AVAIL"
EOF
  cat >"$D/bin/go" <<'EOF'
#!/usr/bin/env bash
# cisteps.sh never calls a go from PATH (pingate.sh is a stub here): a call means a bug
echo "fake go on PATH called with: $*" >&2
exit 3
EOF
  chmod +x "$D/bin/"* "$D/gosim2/scripts/pingate.sh" # pingate.sh is exec'd by the memcap stub, so it needs the bit
  local s
  for s in scripts/export_test.sh scripts/shapes_test.sh scripts/sweep_preflight_test.sh scripts/sweep_registry_mut_test.sh lint_test.sh adapters/nats/build_lock_test.sh repin_test.sh action/install_test.sh; do
    suite "$s" 0
  done
}

fakes_on_path() { # the fake curl, df and go are the ones command -v finds in a row; else refuse
  local t
  for t in curl df go; do
    [ "$(PATH="$D/bin:$PATH" command -v "$t" 2>/dev/null)" = "$D/bin/$t" ] || { echo "  the fake $t is not the $t on PATH; refusing (a real one must never run here)"; return 1; }
  done
}

run() { # envs... -- args...: run ONE case of the fixture's cisteps copy, PIN_SEED, WANT_PIN,
  # CI_TOOLCHAINS, CI_GO126_DIR and every FAKE_* unset unless a row passes them, GOTOOLCHAIN=auto,
  # LC_ALL=C (the glob's order); sets OUT and rc; returns THAT case's own rc. RUNPRE=(cmd...),
  # when a row sets it on its own line, runs first in the subshell that starts cisteps.sh (a row
  # makes that subshell ignore SIGINT, as the launcher of a detached job does); as a prefix of
  # the call it would arrive as the string "(trap  INT)", so that is refused
  [ -z "${RUNPRE+x}" ] || [ "${RUNPRE@a}" = a ] || { bad=1; echo "  RUNPRE is not an array (set it on its own line, never as a prefix of the run call); refusing"; return 99; }
  local -a envs=(PATH="$D/bin:$PATH" REC="$REC" CI_TOOLCHAINS="$D/tc" CI_GO126_DIR="$X" TMPDIR="$D/tmp" HOME="$D/home" GOTOOLCHAIN=auto LC_ALL=C)
  while [ $# -gt 0 ] && [ "$1" != -- ]; do envs+=("$1"); shift; done
  shift
  rc=0
  : >"$REC" # each case starts with no records, so nothing_ran reads this case's, not an earlier one's
  OUT=$(${RUNPRE[@]+"${RUNPRE[@]}"}; env -u PIN_SEED -u WANT_PIN -u CI_TOOLCHAINS -u CI_GO126_DIR -u FAKE_CURL_BODY -u FAKE_CURL_RC -u FAKE_DF_AVAIL -u FAKE_LOCALGO_OK -u FAKE_LOCALGO_RAW -u FAKE_LOCALGO_RC -u FAKE_LOCALGO_OUTDIR -u FAKE_LOCALGO_SIG -u FAKE_VERSION_RC -u FAKE_VERSION_SIG -u FAKE_VET_RC -u FAKE_VET_SIG -u FAKE_PINGATE_RC -u FAKE_PINGATE_SIG "${envs[@]}" bash "$D/gosim2/scripts/cisteps.sh" "$@" 2>&1) || rc=$?
  return "$rc"
}
g() { run PIN_SEED=64 WANT_PIN=$WANT "$@"; } # a go126 row with a well-formed pin
has() { printf '%s\n' "$OUT" | grep -qE -- "$1" || { bad=1; echo "  no '$1' in: $OUT"; return 1; }; }
hasf() { printf '%s\n' "$OUT" | grep -qF -- "$1" || { bad=1; echo "  no '$1' in: $OUT"; return 1; }; }
nohas() { ! printf '%s\n' "$OUT" | grep -qE -- "$1" || { bad=1; echo "  unexpected '$1' in: $OUT"; return 1; }; }
last() { [ "$(printf '%s\n' "$OUT" | tail -n 1)" = "$1" ] || { bad=1; echo "  last line is not '$1': $OUT"; return 1; }; }
lastr() { printf '%s\n' "$OUT" | tail -n 1 | grep -qE -- "$1" || { bad=1; echo "  last line does not match '$1': $OUT"; return 1; }; }
noreceipt() { ! printf '%s\n' "$OUT" | grep -q '^ci-step ' || { bad=1; echo "  a receipt was printed: $OUT"; return 1; }; }
rec() { grep -qxF -- "$1" "$REC" 2>/dev/null || { bad=1; echo "  no record '$1'; records: $(tr '\n' '|' <"$REC" 2>/dev/null)"; return 1; }; }
recr() { grep -qE -- "$1" "$REC" 2>/dev/null || { bad=1; echo "  no record matching '$1'; records: $(tr '\n' '|' <"$REC" 2>/dev/null)"; return 1; }; }
norec() { ! grep -qF -- "$1" "$REC" 2>/dev/null || { bad=1; echo "  unexpected record '$1': $(tr '\n' '|' <"$REC")"; return 1; }; }
sha_of() { sha256sum <"$1" | cut -d' ' -f1; }
tcfiles() { ls -A "$D/tc" 2>/dev/null | tr '\n' ' '; }
want_rc() { [ "$rc" -eq "$1" ] || { bad=1; echo "  rc=$rc, want $1; out: $OUT"; return 1; }; }
tar() { printf '%s' "$1" >"$D/tc/$TARNAME"; }

gate_records() { # every record a passing go126 row must hold, and the extract dir gone
  rec "local-go $D/tc/$TARNAME $GH $REAL_VERSION $X" || return 1
  rec "go version GOTOOLCHAIN=local" && rec "go vet ./... GOTOOLCHAIN=local" || return 1
  rec "memcap 11G -- nice -n 19 env PINGATE_HOST_GO=$X/go/bin/go PINGATE_HOST_WANT=$REAL_VERSION scripts/pingate.sh 64 $WANT" || return 1
  rec "pingate 64 $WANT HOST_GO=$X/go/bin/go HOST_WANT=$REAL_VERSION" || return 1
  [ ! -e "$X" ] && [ ! -e "$X.output" ] && [ ! -e "$X.path" ] || { echo "  the extract dir or its output files are left: $(ls -d "$X"* 2>/dev/null | tr '\n' ' ')"; return 1; }
}
nothing_ran() { [ ! -s "$REC" ] || { bad=1; echo "  something ran: $(tr '\n' '|' <"$REC")"; return 1; }; [ ! -e "$X" ] || { bad=1; echo "  extract dir made"; return 1; }; }
x_gone() { [ ! -e "$X" ] && [ ! -e "$X.output" ] && [ ! -e "$X.path" ] || { bad=1; echo "  the extract dir is left: $(ls -d "$X"* 2>/dev/null | tr '\n' ' ')"; return 1; }; }

# ---------------------------------------------------------------- script-tests
t_st_mixed() { # a passing, a failing and a skipped suite: rc 1, the failing one named, the suites after it still run
  suite scripts/a_test.sh 0; suite scripts/b_test.sh 3; suite scripts/z_test.sh 0
  run -- script-tests
  want_rc 1; noreceipt; last 'script suites rc=1'
  has '^== scripts/b_test\.sh ==$' && has '^scripts/b_test\.sh rc=3$' || return 1
  has '^scripts/z_test\.sh rc=0$' && has '^adapters/nats/build_lock_test\.sh rc=0$' && has '^repin_test\.sh rc=0$' && has '^action/install_test\.sh rc=0$' || { echo "  the suites after the failure did not run"; return 1; }
  [ "$(printf '%s\n' "$OUT" | grep -oE '^== [^ ]+' | sed -e 's/^== //' -e 's/:$//' | tr '\n' ' ')" = \
    'scripts/a_test.sh scripts/b_test.sh scripts/export_test.sh scripts/shapes_test.sh scripts/sweep_preflight_test.sh scripts/sweep_registry_mut_test.sh scripts/z_test.sh lint_test.sh adapters/nats/build_lock_test.sh repin_test.sh action/install_test.sh ' ] ||
    { echo "  the suites ran in another order or number: $OUT"; return 1; }
}
t_st_all_pass() { # rc 0, the receipt as the last line, every skip entry reported skipped, the three by-name suites run
  run -- script-tests
  want_rc 0; lastr "^ci-step script-tests OK suites=3 skipped=5 [0-9]+s$"
  has '^script suites rc=0$'
  local s
  for s in scripts/export_test.sh scripts/shapes_test.sh scripts/sweep_preflight_test.sh scripts/sweep_registry_mut_test.sh lint_test.sh; do
    has "^== $(printf '%s' "$s" | sed 's/\./\\./g'): skipped \(.+\)$" || return 1
  done
  has '^adapters/nats/build_lock_test\.sh rc=0$' && has '^repin_test\.sh rc=0$' && has '^action/install_test\.sh rc=0$'
}
t_st_stale_missing() { # a skip entry naming no file fails before any suite runs
  rm "$D/gosim2/scripts/shapes_test.sh"
  run -- script-tests
  want_rc 1; noreceipt
  has '^skip list: scripts/shapes_test\.sh names no existing file'
  nohas '^== ' && nohas '^script suites rc=' || { echo "  suites ran despite the stale entry"; return 1; }
}
t_st_stale_dir() { # a directory where a skip entry points is not a file (-f, not -e)
  rm "$D/gosim2/scripts/shapes_test.sh" && mkdir "$D/gosim2/scripts/shapes_test.sh"
  run -- script-tests
  want_rc 1; noreceipt
  has '^skip list: scripts/shapes_test\.sh names no existing file' && nohas '^== ' || { echo "  a directory passed the guard"; return 1; }
}
t_st_empty_glob() { # no scripts/*_test.sh at all (and an empty skip list, whose entries live there): the literal pattern is named, the step fails
  sed -i -E '/^    \[.*\]=.*$/d' "$D/gosim2/scripts/cisteps.sh"
  rm "$D"/gosim2/scripts/*_test.sh
  run -- script-tests
  want_rc 1; noreceipt; last 'script suites rc=1'
  has '^== scripts/\*_test\.sh: no such file' || { echo "  the empty glob is not named"; return 1; }
  has '^lint_test\.sh rc=0$' && has '^repin_test\.sh rc=0$' && has '^action/install_test\.sh rc=0$' || { echo "  the suites after the empty glob did not run"; return 1; }
}
t_st_zero_ran() { # every suite on the skip list: no suite ran is a failure, not a green step
  sed -i "s|^    \[lint_test.sh\]=|    [adapters/nats/build_lock_test.sh]='x'\n    [repin_test.sh]='x'\n    [action/install_test.sh]='x'\n    [lint_test.sh]=|" "$D/gosim2/scripts/cisteps.sh"
  grep -q '\[adapters/nats/build_lock_test.sh\]=' "$D/gosim2/scripts/cisteps.sh" || { echo "  the plant did not take"; return 1; }
  run -- script-tests
  want_rc 1; noreceipt; last 'script suites rc=1'
  has '^no suite ran' && nohas '^== .* ==$' || { echo "  zero suites ran and it was not named"; return 1; }
}
t_st_one_ran() { # one glob suite runs, the rest skipped or absent: a pass (the other side of the zero guard)
  suite scripts/only_test.sh 0
  sed -i -E '/^    \[.*\]=.*$/d' "$D/gosim2/scripts/cisteps.sh"
  rm "$D"/gosim2/scripts/{export,shapes,sweep_preflight,sweep_registry_mut}_test.sh
  run -- script-tests
  want_rc 0; lastr "^ci-step script-tests OK suites=5 skipped=0 [0-9]+s$"
}
t_st_byname_fail() { # a by-name suite failing is named and the others still run
  suite adapters/nats/build_lock_test.sh 2
  run -- script-tests
  want_rc 1; noreceipt
  has '^adapters/nats/build_lock_test\.sh rc=2$' && has '^repin_test\.sh rc=0$' && has '^action/install_test\.sh rc=0$' && last 'script suites rc=1'
}
t_st_skip_pinned() { # the skip names in the script equal the list pinned here, each with a reason
  local keys
  keys=$(grep -oE "^    \[(scripts/[a-z0-9_]+|lint_test)\.sh\]=" "$STEPS" | sed -e 's/^    \[//' -e 's/\]=$//' | LC_ALL=C sort)
  [ "$keys" = "$SKIP_PINNED" ] || { echo "  skip keys differ from the pinned list:"; diff <(printf '%s\n' "$SKIP_PINNED") <(printf '%s\n' "$keys") | sed 's/^/    /'; return 1; }
  [ "$(grep -cE "^    \[[^]]+\]='[^']+'$" "$STEPS")" -eq 5 ] || { echo "  not every skip entry carries a reason:"; grep -E '^    \[' "$STEPS" | sed 's/^/    /'; return 1; }
}
sigstub() { # a stub suite reporting HUP, INT and QUIT as a command it runs sees them: /proc/self/status
  # SigIgn is a hex mask; HUP is signal 1 (bit 0), INT 2 (bit 1), QUIT 3 (bit 2); a set bit means ignored.
  # Read by grep, a child process, not by the stub's own bash: a non-interactive bash ignores SIGQUIT in
  # its own process whatever it started with, and its commands run with the dispositions it started
  # with, which is what the wrapper sets (the suite's own SigIgn would show quit=1 on any box)
  cat >"$D/gosim2/scripts/sig_test.sh" <<'EOF'
#!/usr/bin/env bash
# stub: prints hup=, int=, quit= : 1 where a command of this suite sees the signal ignored, 0 where not
grep SigIgn /proc/self/status | while read -r k v; do
  echo "stub sig: hup=$(( (16#$v >> 0) & 1 )) int=$(( (16#$v >> 1) & 1 )) quit=$(( (16#$v >> 2) & 1 ))"
done
EOF
}
t_st_suite_exit() { # <n>: a glob suite that exits <n> (1 and 2: a failing suite; 127: a suite whose interpreter or command is missing): rc 1, no receipt, the suite's own rc= line, and the suites after it still run; 0 passes with the receipt
  local n=$1
  suite scripts/rc_test.sh "$n"
  run -- script-tests
  has "^scripts/rc_test\.sh rc=$n$" || return 1
  if [ "$n" -eq 0 ]; then
    want_rc 0; lastr "^ci-step script-tests OK suites=4 skipped=5 [0-9]+s$"
  else
    want_rc 1; noreceipt; last 'script suites rc=1'
  fi
  has '^repin_test\.sh rc=0$' && has '^action/install_test\.sh rc=0$' || { echo "  the suites after it did not run"; return 1; }
}
t_st_suite_signal() { # a suite that dies by a signal (SIGTERM here; bash reports it as 128+15) is a failure like any other non-zero rc
  cat >"$D/gosim2/scripts/rc_test.sh" <<'EOF'
#!/usr/bin/env bash
echo "stub scripts/rc_test.sh"
kill -TERM $$
EOF
  run -- script-tests
  want_rc 1; noreceipt; last 'script suites rc=1'
  has '^scripts/rc_test\.sh rc=143$' || { echo "  a suite killed by a signal is not a failure"; return 1; }
  has '^repin_test\.sh rc=0$' && has '^action/install_test\.sh rc=0$' || { echo "  the suites after it did not run"; return 1; }
}
t_st_real_set() { # the real module's *_test.sh set (names only: a no-op stub per name) against the script under test: every real suite runs or is on the skip list, nothing else runs, and the skipped ones are exactly the skip list's keys (the oracle ci-split-test.sh's scriptstep held, before the step body moved here)
  local root=$here/.. names keys s
  names=$(cd "$root" && find . -name '*_test.sh' -type f | sed 's|^\./||' | LC_ALL=C sort) || return 1
  [ -n "$names" ] && [ "$(printf '%s\n' "$names" | grep -c .)" -gt 1 ] || { echo "  no *_test.sh set under $root"; return 1; }
  keys=$(grep -oE '^    \[[^]]+_test\.sh\]=' "$STEPS" | sed -e 's/^    \[//' -e 's/\]=$//' | LC_ALL=C sort)
  [ -n "$keys" ] || { echo "  no skip-list entries in $STEPS"; return 1; }
  while IFS= read -r s; do suite "$s" 0; done <<<"$names"
  run -- script-tests
  want_rc 0; has '^script suites rc=0$'
  lastr "^ci-step script-tests OK suites=$(( $(printf '%s\n' "$names" | grep -c .) - $(printf '%s\n' "$keys" | grep -c .) )) skipped=$(printf '%s\n' "$keys" | grep -c .) [0-9]+s$"
  # Set equality without uniq over the real names: a skip key gets exactly one `skipped` line and
  # nothing else; every other name gets its `== s ==` header and its own `stub s` line; a duplicate
  # or a missing line is a difference (want, sorted, against got, sorted)
  while IFS= read -r s; do
    if grep -qxF -- "$s" <<<"$keys"; then echo "skipped $s"; else echo "hdr $s"; echo "stub $s"; fi
  done <<<"$names" | LC_ALL=C sort >"$D/want"
  printf '%s\n' "$OUT" >"$D/out"
  sed -n -e 's/^== \(.*\): skipped (.*$/skipped \1/p' -e 's/^== \(.*\) ==$/hdr \1/p' -e 's/^stub \(.*\)$/stub \1/p' "$D/out" | LC_ALL=C sort >"$D/got"
  cmp -s "$D/want" "$D/got" || { bad=1; echo "  the suites run and skipped differ from the real set and the skip list (want/got: $(diff "$D/want" "$D/got" | grep '^[<>]' | tr '\n' ' '))"; return 1; }
}
t_st_signal_default() { # a caller that ignores HUP, INT and QUIT (a detached job's launcher does) hands none of them on: the suite sees the default disposition of all three, and no line about env
  sigstub
  RUNPRE=(trap '' INT QUIT HUP); run -- script-tests; unset RUNPRE
  want_rc 0; lastr "^ci-step script-tests OK suites=4 skipped=5 [0-9]+s$"
  has '^stub sig: hup=0 int=0 quit=0$' || { echo "  the suite inherited one of the caller's ignored signals"; return 1; }
  has '^scripts/sig_test\.sh rc=0$' && nohas 'env --default-signal unsupported'
}
t_st_sigenv_unsupported() { # an env without --default-signal (a fake on PATH, as coreutils 8.30): the one line, exactly once, then the suites as the caller gives them (the line's claim, shown: all three still ignored)
  local realenv
  realenv=$(command -v env) || return 1
  cat >"$D/bin/env" <<EOF
#!/usr/bin/env bash
# fake env: refuses --default-signal as coreutils under 8.31 does (exit 125); anything else is the real env's
[ "\${1:-}" != "\${1#--default-signal}" ] && { echo "env: unrecognized option '\$1'" >&2; exit 125; }
exec "$realenv" "\$@"
EOF
  chmod +x "$D/bin/env"
  [ "$(PATH="$D/bin:$PATH" command -v env)" = "$D/bin/env" ] || { echo "  the fake env is not the env on PATH; refusing"; return 1; }
  sigstub
  RUNPRE=(trap '' INT QUIT HUP); run -- script-tests; unset RUNPRE
  want_rc 0; lastr "^ci-step script-tests OK suites=4 skipped=5 [0-9]+s$"
  [ "$(printf '%s\n' "$OUT" | grep -cxF "cisteps: env --default-signal unsupported; suites inherit the caller's signal dispositions")" -eq 1 ] || { echo "  the unsupported line is not printed exactly once: $OUT"; return 1; }
  has '^stub sig: hup=1 int=1 quit=1$' || { echo "  without the wrapper the suite should see the caller's ignored HUP, INT and QUIT"; return 1; }
  has '^repin_test\.sh rc=0$'
}

# ---------------------------------------------------------------- go126
t_g_present_good() { # tarball present and good: no fetch, every call recorded as ci.yml made it, the extract dir removed
  tar "$GOOD"
  g -- go126
  want_rc 0; lastr "^ci-step go126 OK go=$REAL_VERSION tarball=present [0-9]+s$"
  norec 'curl '
  gate_records
}
t_g_fetch_good() { # missing: fetched to a temp name, checked, renamed; nothing else left in the directory
  g FAKE_DF_AVAIL=10485760 FAKE_CURL_BODY="$GOOD" -- go126
  want_rc 0; lastr "^ci-step go126 OK go=$REAL_VERSION tarball=fetched [0-9]+s$"
  recr "^curl -sSfL --retry 3 -o $D/tc/\.go126\.[A-Za-z0-9]{6} https://go\.dev/dl/$TARNAME$" || return 1
  [ "$(sha_of "$D/tc/$TARNAME")" = "$GH" ] || { echo "  the final name does not hold the fetched bytes: $(tcfiles)"; return 1; }
  [ "$(tcfiles)" = "$TARNAME " ] || { echo "  other files left in the toolchain dir: $(tcfiles)"; return 1; }
  gate_records
}
t_g_fetch_fails() { # missing, curl fails: rc 1 naming the fetch, no file at the final name, no temp file, nothing else ran
  g FAKE_DF_AVAIL=10485760 FAKE_CURL_RC=22 -- go126
  want_rc 1; noreceipt
  has "^cisteps: fetch of https://go\\.dev/dl/$TARNAME failed \\(rc 22\\)"
  [ -z "$(tcfiles)" ] || { echo "  files left after a failed fetch: $(tcfiles)"; return 1; }
  norec 'local-go ' && norec 'pingate '; x_gone
}
t_g_fetch_bad_sha() { # fetched bytes with a wrong sha256: rc 1, no file at the final name, the temp removed, nothing else ran
  g FAKE_DF_AVAIL=10485760 FAKE_CURL_BODY="$BAD" -- go126
  want_rc 1; noreceipt
  has "the fetched $TARNAME has sha256 $BH, want $GH: it is not renamed into place"
  [ -z "$(tcfiles)" ] || { echo "  files left after a bad fetch: $(tcfiles)"; return 1; }
  norec 'local-go ' && norec 'pingate '
}
t_g_present_bad_fetch_good() { # present but wrong: fetched, and the good bytes replace it
  tar "$BAD"
  g FAKE_DF_AVAIL=10485760 FAKE_CURL_BODY="$GOOD" -- go126
  want_rc 0; lastr "^ci-step go126 OK go=$REAL_VERSION tarball=fetched [0-9]+s$"
  [ "$(sha_of "$D/tc/$TARNAME")" = "$GH" ] && [ "$(tcfiles)" = "$TARNAME " ] || { echo "  the wrong tarball was not replaced: $(tcfiles)"; return 1; }
  gate_records
}
t_g_present_bad_fetch_bad() { # present but wrong and the fetch is wrong too: rc 1, the file is left as found, no temp file
  tar "$BAD"
  g FAKE_DF_AVAIL=10485760 FAKE_CURL_BODY="$BAD2" -- go126
  want_rc 1; noreceipt
  [ "$(sha_of "$D/tc/$TARNAME")" = "$BH" ] && [ "$(tcfiles)" = "$TARNAME " ] || { echo "  the found file changed or a temp is left: $(tcfiles)"; return 1; }
  norec 'local-go '
}
t_g_free_exact() { # exactly 1 GB free (1048576 KB): the fetch proceeds
  g FAKE_DF_AVAIL=1048576 FAKE_CURL_BODY="$GOOD" -- go126
  want_rc 0; lastr 'tarball=fetched [0-9]+s$'; gate_records
}
t_g_free_under() { # one KB under 1 GB: refused by name, with the setting; nothing fetched or run
  g FAKE_DF_AVAIL=1048575 -- go126
  want_rc 1; noreceipt
  has "^cisteps: refusing to fetch $TARNAME into $D/tc: 1048575 KB free, want 1024 MB \\(set CI_TOOLCHAINS to a directory with room; default \\\$HOME/ci-toolchains\\)"
  norec 'curl ' && norec 'local-go ' && [ -z "$(tcfiles)" ] || { echo "  fetched despite the refusal"; return 1; }
}
t_g_free_over() { # one KB over 1 GB: proceeds
  g FAKE_DF_AVAIL=1048577 FAKE_CURL_BODY="$GOOD" -- go126
  want_rc 0; lastr 'tarball=fetched [0-9]+s$'; gate_records
}
t_g_free_unknown() { # df cannot measure (fails, or prints no number): refused, nothing fetched
  g -- go126
  want_rc 1; noreceipt
  has "^cisteps: refusing to fetch $TARNAME into $D/tc: no KB free, want 1024 MB"; norec 'curl '
  g FAKE_DF_AVAIL=abc -- go126
  want_rc 1; has ": abc KB free, want 1024 MB"; norec 'curl '
  g FAKE_DF_AVAIL=1e6 -- go126
  want_rc 1; has ": 1e6 KB free, want 1024 MB"; norec 'curl '
}
t_g_tc_missing() { # the CI_TOOLCHAINS directory itself is missing: refused by name, nothing fetched
  run PIN_SEED=64 WANT_PIN=$WANT CI_TOOLCHAINS=$D/nope -- go126
  want_rc 1; noreceipt
  has "^cisteps: CI_TOOLCHAINS directory $D/nope does not exist \\(set CI_TOOLCHAINS"
  norec 'curl ' && norec 'local-go '
}
t_g_ok_false() { # local-go.sh wrote ok=false: rc 1, the output shown, no go or gate ran
  tar "$GOOD"
  g FAKE_LOCALGO_OK=false -- go126
  want_rc 1; noreceipt
  has "^no verified local $REAL_VERSION \\(local-go\\.sh did not write ok=true\\):" && has '^ok=false$'
  norec 'go version' && norec 'pingate '; x_gone
}
t_g_ok_none() { # local-go.sh wrote nothing: rc 1
  tar "$GOOD"
  g FAKE_LOCALGO_OK=none -- go126
  want_rc 1; noreceipt; has 'did not write ok=true'; norec 'go version'
}
t_g_ok_shapes() { # the output line in every malformed shape is not ok=true: trailing space, CRLF, a trailing comment, a leading space, a prefix, an extension, upper case, two words, empty, a directory instead of the file
  local raw
  tar "$GOOD"
  for raw in 'ok=true ' $'ok=true\r' 'ok=true # x' ' ok=true' 'ok=tru' 'ok=truee' 'OK=TRUE' 'ok=true ok=true' ''; do
    g FAKE_LOCALGO_RAW="$raw" -- go126
    want_rc 1; has 'did not write ok=true' || { echo "  shape '$raw'"; return 1; }
    norec 'pingate ' || { echo "  shape '$raw' reached the gate"; return 1; }
  done
  g FAKE_LOCALGO_OUTDIR=1 -- go126
  want_rc 1; has 'did not write ok=true' || { echo "  a directory as the output file"; return 1; }
}
t_g_stale_ok() { # an ok=true left by an earlier run does not vouch for this one (local-go.sh writes nothing)
  tar "$GOOD"
  printf 'ok=true\n' >"$X.output"
  g FAKE_LOCALGO_OK=none -- go126
  want_rc 1; noreceipt; has 'did not write ok=true'; norec 'go version'
  [ ! -e "$X.output" ] || { echo "  the stale output file is left"; return 1; }
}
t_g_localgo_rc() { # local-go.sh itself exits non-zero (after ok=true): rc 1 naming it, nothing after
  tar "$GOOD"
  g FAKE_LOCALGO_RC=3 -- go126
  want_rc 1; noreceipt
  has "^cisteps: local-go\\.sh \\($D/tc/$TARNAME\\) failed \\(rc 3\\)$"
  norec 'go version' && norec 'pingate '
}
t_g_version_fails() { # the 1.26 go's version report fails: rc 1, vet and the gate not reached
  tar "$GOOD"
  g FAKE_VERSION_RC=1 -- go126
  want_rc 1; noreceipt
  has "^cisteps: go version \\($X/go/bin/go\\) failed \\(rc 1\\)$"
  norec 'go vet' && norec 'pingate '; x_gone
}
t_g_vet_fails() { # vet fails: rc 1, the gate not reached
  tar "$GOOD"
  g FAKE_VET_RC=2 -- go126
  want_rc 1; noreceipt
  has "^cisteps: go vet \\./\\.\\.\\. \\($X/go/bin/go\\) failed \\(rc 2\\)$"
  rec "go version GOTOOLCHAIN=local" && norec 'pingate '; x_gone
}
t_g_pingate_fails() { # the gate fails: rc 1, no receipt, the extract dir still removed
  tar "$GOOD"
  g FAKE_PINGATE_RC=1 -- go126
  want_rc 1; noreceipt
  has "^cisteps: the pin gate with the host built by $REAL_VERSION failed \\(rc 1\\)$"
  rec "go vet ./... GOTOOLCHAIN=local"; x_gone
}
t_g_must_rc() { # must()'s guard, every call it wraps (local-go.sh, go version, go vet, the pin gate) at rc 0, 1, 2, 127 and a death by SIGTERM: 0 goes on to the receipt; each other is rc 1, no receipt, must's own line naming the call and the rc, no call after it, and the extract dir still removed
  local call r rcv n sig what after
  for call in local-go version vet pingate; do
    case $call in
      local-go) what="local-go\\.sh \\($D/tc/$TARNAME\\)"; after='go version' ;;
      version) what="go version \\($X/go/bin/go\\)"; after='go vet' ;;
      vet) what="go vet \\.\\/\\.\\.\\. \\($X/go/bin/go\\)"; after='pingate ' ;;
      pingate) what="the pin gate with the host built by $REAL_VERSION"; after= ;;
    esac
    for r in 0 1 2 127 TERM; do
      tar "$GOOD"
      rcv=$r n=$r sig=
      [ "$r" != TERM ] || { rcv=0 n=143 sig=1; }
      case $call in
        local-go) g FAKE_LOCALGO_RC=$rcv FAKE_LOCALGO_SIG=$sig -- go126 ;;
        version) g FAKE_VERSION_RC=$rcv FAKE_VERSION_SIG=$sig -- go126 ;;
        vet) g FAKE_VET_RC=$rcv FAKE_VET_SIG=$sig -- go126 ;;
        pingate) g FAKE_PINGATE_RC=$rcv FAKE_PINGATE_SIG=$sig -- go126 ;;
      esac
      if [ "$r" = 0 ]; then
        want_rc 0; lastr "^ci-step go126 OK go=$REAL_VERSION tarball=present [0-9]+s$"; gate_records
      else
        want_rc 1; noreceipt
        has "^cisteps: $what failed \\(rc $n\\)$"
        [ -z "$after" ] || norec "$after"
        x_gone
      fi || { echo "  ($call at $r)"; return 1; }
    done
  done
}
t_g_usage_shapes() { # PIN_SEED and WANT_PIN unset or malformed: exit 2 with the usage line, before any side effect; the well-formed boundaries pass on
  local v
  for v in '' abc 12x -1 1.5 ' 1' '1 ' $'64\r' '6 4' 0x40 +64; do
    run PIN_SEED="$v" WANT_PIN=$WANT -- go126
    want_rc 2; hasf "usage: go126 needs PIN_SEED=<integer> in the environment (ci.yml's env block holds it); got '$v'"; noreceipt; nothing_ran
  done
  run WANT_PIN=$WANT -- go126
  want_rc 2; hasf "got ''"; nothing_ran
  run PIN_SEED=0 WANT_PIN=$WANT -- go126
  want_rc 1; has 'refusing to fetch'; norec 'curl ' # well-formed: past the check, to the (refused) fetch
  run PIN_SEED=64 -- go126
  want_rc 2; hasf "usage: go126 needs WANT_PIN=<64 hex digits> in the environment (ci.yml's env block holds it); got ''"; nothing_ran
  for v in "$(printf '0%.0s' $(seq 63))" "$(printf 'a%.0s' $(seq 65))" "$(printf 'A%.0s' $(seq 64))" "$(printf 'z%.0s' $(seq 64))" "0x$WANT" "${WANT:0:63} " "$WANT $WANT" "$WANT"$'\n' " $WANT" $'x'"${WANT:1}"; do
    run PIN_SEED=64 WANT_PIN="$v" -- go126
    want_rc 2; hasf "usage: go126 needs WANT_PIN=<64 hex digits> in the environment (ci.yml's env block holds it); got '$v'"; noreceipt; nothing_ran
  done
  run PIN_SEED=64 WANT_PIN=$ZERO64 -- go126
  want_rc 1; has 'refusing to fetch'; norec 'curl ' # all zeros is a well-formed shape
  run PIN_SEED=x WANT_PIN=y -- go126
  want_rc 2; has 'needs PIN_SEED'; nothing_ran # PIN_SEED is checked first
}
t_g_dir_shapes() { # CI_GO126_DIR: empty = unset (the default under TMPDIR, removed after); relative or one component: exit 2; a deep path: fine
  tar "$GOOD"
  run PIN_SEED=64 WANT_PIN=$WANT CI_GO126_DIR= -- go126
  want_rc 0; lastr 'tarball=present [0-9]+s$'
  [ -z "$(ls -A "$D/tmp")" ] || { echo "  the default extract dir is left: $(ls -A "$D/tmp")"; return 1; }
  recr "^local-go $D/tc/$TARNAME $GH $REAL_VERSION $D/tmp/go126\.[0-9]+$"
  for v in x ./x /cisteps-test-nonexistent-dir; do
    run PIN_SEED=64 WANT_PIN=$WANT CI_GO126_DIR="$v" -- go126
    want_rc 2; hasf "usage: CI_GO126_DIR must be an absolute path below / (it is removed and recreated); got '$v'"; nothing_ran
  done
  run PIN_SEED=64 WANT_PIN=$WANT CI_GO126_DIR="$D/x/deep/nested" -- go126
  want_rc 0; [ ! -e "$D/x/deep/nested" ] || { echo "  the nested extract dir is left"; return 1; }
}

# ---------------------------------------------------------------- structure
t_s_list() { # list prints exactly the two names
  local out
  rc=0; out=$(bash "$STEPS" list) || rc=$?
  want_rc 0
  [ "$out" = "$LIST_WANT" ] || { echo "  list printed '$out'"; return 1; }
}
t_s_run_anywhere() { # from /, by its path: the same list (no cd needed by the caller)
  local out
  rc=0; out=$(cd / && bash "$STEPS" list) || rc=$?
  [ "$out" = "$LIST_WANT" ] || { echo "  list from / printed '$out' (rc $rc)"; return 1; }
}
t_s_usage() { # argument shapes: exit 2 naming the step, nothing run
  run; want_rc 2; has '^usage: cisteps\.sh .*got 0 arguments, want 1\)$'; nothing_ran
  run -- list extra; want_rc 2; has 'got 2 arguments, want 1'; nothing_ran
  run -- pin; want_rc 2; has "unknown step 'pin'"; nothing_ran
  run -- ''; want_rc 2; has "unknown step ''"; nothing_ran
  run -- list; want_rc 0; [ "$OUT" = "$LIST_WANT" ] || { echo "  $OUT"; return 1; }; nothing_ran
}
step_header() { # <name>: the lines between the step's name line and its run: line
  awk -v n="      - name: $1" '$0 == n { on = 1; next } on && /^        run:/ { exit } on { print }' "$ciyml"
}
t_s_ci_yml() { # ci.yml calls each listed step exactly once, in its own step (name byte for byte, working-directory gosim2), nothing else; the pin stays in its env block; none of the moved text is left
  local n calls line
  [ -f "$ciyml" ] || { echo "  no ci.yml at $ciyml (a job that ships only gosim2/ must recreate it, as repin.sh's header shows)"; return 1; }
  calls=$(grep -v '^[[:space:]]*#' "$ciyml" | grep -E 'cisteps\.sh' | sed 's/^[[:space:]]*//')
  [ "$(printf '%s\n' "$calls" | grep -c .)" -eq 2 ] || { echo "  ci.yml holds $(printf '%s\n' "$calls" | grep -c .) non-comment cisteps.sh lines, want 2:"; printf '%s\n' "$calls" | sed 's/^/    /'; return 1; }
  grep -qxF 'bash scripts/cisteps.sh script-tests' <<<"$calls" || { echo "  no 'bash scripts/cisteps.sh script-tests' line"; return 1; }
  grep -qxF 'CI_GO126_DIR="$RUNNER_TEMP/go126" bash scripts/cisteps.sh go126' <<<"$calls" || { echo "  no 'CI_GO126_DIR=\"\$RUNNER_TEMP/go126\" bash scripts/cisteps.sh go126' line"; return 1; }
  for n in $(bash "$STEPS" list); do
    [ "$(printf '%s\n' "$calls" | grep -cE "cisteps\.sh $n\$")" -eq 1 ] || { echo "  step '$n' is not called exactly once"; return 1; }
  done
  while IFS= read -r line; do
    n=${line##*cisteps.sh }
    grep -qxF "$n" <<<"$(bash "$STEPS" list)" || { echo "  ci.yml calls a step \`list\` does not print: '$line'"; return 1; }
  done <<<"$calls"
  [ "$(step_header 'Script tests (gosim2/scripts/*_test.sh)' | grep -cxF '        working-directory: gosim2')" -eq 1 ] || { echo "  the Script tests step lost its name or working-directory"; return 1; }
  [ "$(step_header 'Determinism gate, host built by Go 1.26' | grep -cxF '        working-directory: gosim2')" -eq 1 ] || { echo "  the Go 1.26 step lost its name or working-directory"; return 1; }
  [ "$(grep -cE '^[[:space:]]*PIN_SEED: "[0-9]+"$' "$ciyml")" -eq 1 ] && [ "$(grep -cE '^[[:space:]]*WANT_PIN: [0-9a-f]{64}$' "$ciyml")" -eq 1 ] || { echo "  PIN_SEED or WANT_PIN is not once in ci.yml's env block"; return 1; }
  for n in 'declare -A skip' "$REAL_SHA256" "$TARNAME" "PINGATE_HOST_WANT=$REAL_VERSION" 'script suites rc=' 'local-go\.sh [^ ]*/ci-toolchains/go1\.26'; do
    grep -v '^[[:space:]]*#' "$ciyml" | grep -q -- "$n" && { echo "  ci.yml still holds the moved text '$n'"; return 1; }
  done
  grep -q -- "$REAL_SHA256" "$STEPS" && grep -qE "^go126_version=$REAL_VERSION " "$STEPS" || { echo "  cisteps.sh does not hold the tarball sha256 and version"; return 1; }
}

t() { # name fn...: a fresh fixture, one test function, cleaned up
  local name=$1
  shift
  mk && fakes_on_path || { echo "cisteps_test: FAIL $name (no fixture, or a fake tool is not on PATH)"; fail=$((fail + 1)); rm -rf "$D"; return; }
  bad=0 # every assertion helper sets it; a row fails on its rc or on this
  if "$@" && [ "$bad" -eq 0 ]; then echo "cisteps_test: PASS $name"; pass=$((pass + 1))
  else echo "cisteps_test: FAIL $name" >&2; fail=$((fail + 1)); fi
  rm -rf "$D"
}

t st-mixed t_st_mixed
t st-all-pass t_st_all_pass
t st-stale-missing t_st_stale_missing
t st-stale-dir t_st_stale_dir
t st-empty-glob t_st_empty_glob
t st-zero-ran t_st_zero_ran
t st-one-ran t_st_one_ran
t st-byname-fail t_st_byname_fail
t st-skip-pinned t_st_skip_pinned
t st-suite-rc0 t_st_suite_exit 0
t st-suite-rc1 t_st_suite_exit 1
t st-suite-rc2 t_st_suite_exit 2
t st-suite-rc127 t_st_suite_exit 127
t st-suite-signal t_st_suite_signal
t st-real-suite-set t_st_real_set
t st-signal-default t_st_signal_default
t st-sigenv-unsupported t_st_sigenv_unsupported
t g-present-good t_g_present_good
t g-fetch-good t_g_fetch_good
t g-fetch-fails t_g_fetch_fails
t g-fetch-bad-sha t_g_fetch_bad_sha
t g-present-bad-fetch-good t_g_present_bad_fetch_good
t g-present-bad-fetch-bad t_g_present_bad_fetch_bad
t g-free-exact t_g_free_exact
t g-free-under t_g_free_under
t g-free-over t_g_free_over
t g-free-unknown t_g_free_unknown
t g-tc-missing t_g_tc_missing
t g-ok-false t_g_ok_false
t g-ok-none t_g_ok_none
t g-ok-shapes t_g_ok_shapes
t g-stale-ok t_g_stale_ok
t g-localgo-rc t_g_localgo_rc
t g-version-fails t_g_version_fails
t g-vet-fails t_g_vet_fails
t g-pingate-fails t_g_pingate_fails
t g-must-rc t_g_must_rc
t g-usage-shapes t_g_usage_shapes
t g-dir-shapes t_g_dir_shapes
t s-list t_s_list
t s-run-anywhere t_s_run_anywhere
t s-usage t_s_usage
t s-ci-yml t_s_ci_yml

echo "cisteps_test: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
