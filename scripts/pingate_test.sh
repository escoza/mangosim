#!/usr/bin/env bash
# Tests for scripts/pingate.sh (bash only: no Go is ever run; a fake toolchain from
# fakego.sh answers `go`, and every test first refuses to run unless `command -v go`
# resolves to the fake). Covers both modes -- the gate (compare against <want>) and
# --measure (print the hash repin.sh re-pins with) -- with main's pingate_test.sh
# coverage kept whole: right want rc 0 and raftsim ran twice; wrong want; a build
# that fails leaving its output behind (guest and raftsim) and a build that
# "succeeds" writing nothing (either binary or both); raftsim exit 0 (on run 1, on
# run 2) or 2; a missing header (run 1, run 2) or an empty body (also when the hash
# of the empty body IS the want); nondeterminism; bad arguments as one shape table
# (the shared scripts/shapes_test.sh rows for <seed> and <want>, plus the arg-count
# and --measure forms); and the temp dirs cleaned. The gate runs `mangosim raftsim`
# (step 16 PR-2b): the subcommand word is load-bearing -- a mangosim without the raftsim
# row (FAKE_RAFTSIM_NO_WORD) makes the gate fail closed, and the fake binary refuses a
# wordless invocation the way the real mangosim refuses an unknown command. Plus the
# PINGATE_HOST_GO knob (the
# ci.yml "Determinism gate, host built by Go 1.26" leg, via mkhost_go in fakego.sh):
# unset gives the old behaviour (no host-go line); a stub whose version matches the
# binary passes and prints the host/guest version line, with exactly one build (only
# cmd/mangosim, the raftsim command) recorded from the knob's toolchain; a mismatched version, a version
# line that cannot be parsed, a binary without build info, a missing path, a
# non-executable path and an empty value (= unset: deliberate) all fail closed.
# And the toolchain-switch shape (round 4): mkhost_go's <toolchainver> models a
# go1.26.x install whose module's `toolchain` line names a newer Go, which under the
# default auto reports and builds with the NEWER version -- with the caller env
# CI's (no GOTOOLCHAIN: `one` defaults it to auto) the gate must still land on
# go1.26.10, because it pins BOTH sides itself (GOTOOLCHAIN=local on the version
# query and on the build), so dropping local from either side dies here;
# PINGATE_HOST_WANT (the caller's stated version) must equal the built binary's
# buildinfo version exactly, must be refused malformed or without PINGATE_HOST_GO,
# and is the only check that catches host and binary agreeing on the wrong version;
# and the malformed-shape tables for both version lines (a foreign tool, a devel
# line, a token not at the line's start, two lines, a trailing space, CRLF, an empty
# line, a version prefix, a version with a suffix), each stopping at its own check. Usage:
#   pingate_test.sh [pingate.sh]   default: the pingate.sh next to this file, so a
#                                  mutant copy can be tested directly; SCRIPT=<path>
#                                  is the env form the mutants mode uses
#   pingate_test.sh mutants        plants one wrong version per failure path of
#                                  pingate.sh (and first-only/last-only variants of
#                                  every per-run check) and requires this suite to
#                                  fail on each (harness checklist items 14 and 16)
set -u
here=$(cd "$(dirname "$0")" && pwd)
. "$here/fakego.sh"
. "$here/shapes_test.sh"
SELF=$(realpath "$0" 2>/dev/null || printf '%s\n' "$0")

if [ "${1:-}" = mutants ]; then
  M=$(mktemp -d "${TMPDIR:-/tmp}/pingate-mut.XXXXXX") || exit 1
  trap 'rm -rf "$M"' EXIT
  src=$here/pingate.sh
  bad=0
  # name@sed expression, applied to pingate.sh (the plant must change the file or it
  # is a NOOP). One row per exit path, plus the first-only and last-only variants of
  # the per-run checks (the for-loop over runs 1 and 2) and the measure-only paths.
  ci=0 chunk=${MUT_CHUNK:-1/1} # k/n: only rows k, k+n, k+2n, ... (one slot per chunk)
  [[ $chunk =~ ^([1-9][0-9]*)/([1-9][0-9]*)$ ]] && [ "${BASH_REMATCH[1]}" -le "${BASH_REMATCH[2]}" ] || { echo "bad MUT_CHUNK '$chunk'"; exit 2; }
  ck=${BASH_REMATCH[1]} cn=${BASH_REMATCH[2]}
  while IFS='@' read -r name expr; do
    [ -n "$name" ] || continue
    ci=$((ci + 1))
    [ $(((ci - ck) % cn)) -eq 0 ] || continue
    sed "$expr" "$src" >"$M/p.sh" || { echo "SED-FAILED $name"; bad=1; continue; }
    if cmp -s "$src" "$M/p.sh"; then echo "MUTANT-NOOP $name"; bad=1; continue; fi
    if SCRIPT=$M/p.sh bash "$SELF" >"$M/log" 2>&1; then echo "SURVIVED $name"; bad=1; else echo "killed   $name"; fi
  done <<'MUT'
usage-argc@/usage: pingate.sh/s/exit 2/:/
usage-seed@/bad seed/s/exit 2/:/
usage-want@/bad want/s/exit 2/:/
measure-noseed-exit0@s/^  --measure) mode=measure; seed=${2:-} ;;$/  --measure) mode=measure; seed=${2:-109} ;;/;s/^\[ $# -eq 2 \] || { echo "usage/[ "$#" -eq 2 ] || [ "$#" -eq 1 ] || { echo "usage/
build-guest@/build failed (guest)/s/exit 1/:/
build-raftsim@/build failed (raftsim)/s/exit 1/:/
binary-missing@/binary missing/s/exit 1/:/
rc-any@/raftsim exit/s/exit 1/:/
rc-first-only@s/\[ "$rc" -ne "$wantrc" \]/[ "$i" = 1 ] \&\& [ "$rc" -ne "$wantrc" ]/
rc-last-only@s/\[ "$rc" -ne "$wantrc" \]/[ "$i" = 2 ] \&\& [ "$rc" -ne "$wantrc" ]/
wantrc-ignored@s/\[ "$rc" -ne "$wantrc" \]/[ "$rc" -ne 1 ]/
wantrc-shape-off@s/(want 0 or 1)"; exit 2/(want 0 or 1)"; :/
wantrc-default-0@s/^wantrc=\${PINGATE_WANT_RC:-1}$/wantrc=${PINGATE_WANT_RC:-0}/
header-any@/missing trace header/s/exit 1/:/
header-first-only@s/\[\[ "$first" == /[[ "$i" = 2 || "$first" == /
header-last-only@s/\[\[ "$first" == /[[ "$i" = 1 || "$first" == /
empty-body@/empty trace body/s/exit 1/:/
nondeterminism@/NONDETERMINISM/s/exit 1/:/
mismatch@/HASH MISMATCH/s/exit 1/:/
host-norun@s/go version failed)"; exit 1/go version failed)"; :/
host-verline@s/cannot read the version from '\$hostline'"; exit 1/cannot read the version from '\$hostline'"; :/
host-binver@s/cannot read the raftsim binary's version from '\$binline'"; exit 1/cannot read the raftsim binary's version from '\$binline'"; :/
host-short-regex@s/\^(go\[0-9\]\[^ \]\*)/go version (go[0-9][^ ]*)/
host-ver-wrongsrc@s/= "\$hosttok" \] ||/= "$(go env GOVERSION)" \] ||/
host-vercheck-off@s/\[ "\$binver" = "\$hosttok" \]/false/
host-mismatch-exit0@s/want \$hosttok"; exit 1/want \$hosttok"; exit 0/
host-verquery-local-off@s/GOTOOLCHAIN=local "\$hostgo" version/"\$hostgo" version/
host-want-off@s/\[ "\$binver" = "\$hostwant" \]/[ "$binver" = "$binver" ]/
host-want-prefix@s/\[ "\$binver" = "\$hostwant" \]/[[ "$binver" == "$hostwant"* ]]/
host-want-extension@s/\[ "\$binver" = "\$hostwant" \]/[[ "$hostwant" == "$binver"* ]]/
host-want-shape-off@s/go<version> token)"; exit 2/go<version> token)"; :/
host-want-nohostgo-off@s/PINGATE_HOST_WANT needs PINGATE_HOST_GO"; exit 2/PINGATE_HOST_WANT needs PINGATE_HOST_GO"; :/
hostline-anchor-off@s/\^go\\ version\\ (go\[0-9\]\[^ \]\*)( \[^ \]\.\*)?\$/(go[0-9][^ ]*)/
hostline-cntrl-off@s/hostline" == \*\[\[:cntrl:\]\]\*/hostline" == nevermatch/
binrest-anchor-off@s/\^(go\[0-9\]\[^ \]\*)/(go[0-9][^ ]*)/
binline-cntrl-off@s/binline" == \*\[\[:cntrl:\]\]\*/binline" == nevermatch/
host-knob-default-build@s/GOTOOLCHAIN=local "\$hostgo" build/go build/
host-knob-guest@s|^  GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false|  "$hostgo" GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false|
guest-modfile-usage@s/PINGATE_GUEST_MODFILE needs PINGATE_GUEST_GO"; exit 2/PINGATE_GUEST_MODFILE needs PINGATE_GUEST_GO"; :/
guest-modfile-notfile@s/is not a file"; exit 1/is not a file"; :/
guest-modfile-dir-ok@s/\[ -f "\$guestmod" \]/[ -e "$guestmod" ]/
guest-go-missing@s/'\$guestgo' is missing or not executable"; exit 1/'\$guestgo' is missing or not executable"; :/
guest-go-dir-ok@s/\[ -f "\$guestgo" \] \&\& //
guest-local-off@s/GOTOOLCHAIN=local "\$guestgo" build/"$guestgo" build/
guest-built-by-default@s/GOTOOLCHAIN=local "\$guestgo" build/go build/
guest-modfile-ignored@s/-modfile="\${guestmod:-/-modfile="${nosuchvar:-/
guest-check-off@s/^if \[ -n "\$guestgo" \]; then$/if false; then/
guest-env-fails@s/go env GOVERSION failed)"; exit 1/go env GOVERSION failed)"; :/
guest-env-local-off@s/guesttok=\$(GOTOOLCHAIN=local "\$guestgo" env/guesttok=$("$guestgo" env/
guest-verparse-off@s/cannot read the version from \$(printf '%q' "\$guesttok")"; exit 1/cannot read the version from $(printf '%q' "$guesttok")"; :/
guest-verparse-unanchored@s/\^go\[0-9\]\[^\[:space:\]\[:cntrl:\]\]\*\$/go[0-9]/
guest-hostline-default@s/guest go: \${guesttok:-\$(go env GOVERSION)}/guest go: $(go env GOVERSION)/
tmp-not-cleaned@s/^trap 'rm -rf "$w"' EXIT$/:/
final-exit@s/^exit 0$/exit 1/
MUT
  [ "$bad" = 0 ] && echo "all mutants killed"
  exit "$bad"
fi

PG=${1:-${SCRIPT:-$here/pingate.sh}}
seed=109
want=$(fakego_hash "$seed")
h2=$(fakego_hash 77)
zeros=$(printf '0%.0s' $(seq 64))
empty=$(printf '' | sha256sum | cut -d' ' -f1)

pass=0
fail=0
t() { # name cmd...: fresh fake toolchain, run one test function, clean up
  local name=$1
  shift
  setup || { echo "pingate_test: FAIL $name (fake go not on PATH)" >&2; fail=$((fail + 1)); return; }
  if "$@"; then
    echo "pingate_test: PASS $name"
    pass=$((pass + 1))
  else
    echo "pingate_test: FAIL $name" >&2
    fail=$((fail + 1))
  fi
  rm -rf "$FBIN" "$TDIR"
}

# Every test shares the fake bin dir (FBIN) and the temp dir pingate itself uses
# (TDIR), recreated per test.
setup() {
  FBIN=$(mktemp -d)
  TDIR=$(mktemp -d)
  mkfake_go "$FBIN"
  fakego_is_on_path "$FBIN" || { echo "  the fake go is not the go on PATH; refusing (a real go must never run here)"; return 1; }
  FLIP=$FBIN/flip
  CNT=$FBIN/count
  ENVREC=$FBIN/envrec
}

one() { # envs... -- args...: run ONE pingate case; sets OUT; returns THAT case's own
  # rc (never a stale rc from an earlier case). GOTOOLCHAIN defaults to auto (what a runner
  # with no GOTOOLCHAIN in the environment gives, and what the VM's mangosim-env.sh does NOT:
  # it exports local): the fake host toolchain's switching model keys on GOTOOLCHAIN, so an
  # ambient value must not silently flip a case between the two behaviours.
  local -a envs=()
  local gotlc=auto
  while [ $# -gt 0 ] && [ "$1" != -- ]; do
    case $1 in GOTOOLCHAIN=*) gotlc=explicit ;; esac
    envs+=("$1")
    shift
  done
  shift
  [ "$gotlc" = explicit ] || envs+=(GOTOOLCHAIN=auto)
  local rc=0
  OUT=$(env PATH="$FBIN:$PATH" TMPDIR="$TDIR" "${envs[@]}" bash "$PG" "$@" 2>&1) || rc=$?
  return "$rc"
}

gatefail() { # pattern: the last `one` must have failed with rc 1 and this message
  [ "$1" -eq 1 ] || { echo "  rc=$1, want 1; out: $OUT"; return 1; }
  printf '%s\n' "$OUT" | /usr/bin/grep -q "$2" || { echo "  no '$2' in: $OUT"; return 1; }
  printf '%s\n' "$OUT" | /usr/bin/grep -q 'determinism gate OK' && { echo "  printed OK despite failing: $OUT"; return 1; }
  return 0
}

gatelast() { # the script must have stopped AT this check: the message is its LAST output
  # line (an exit removed by a mutant keeps running and prints more after the message)
  [ "$(printf '%s\n' "$OUT" | tail -n 1)" = "$1" ] ||
    { echo "  did not stop at this check; last line: $(printf '%s\n' "$OUT" | tail -n 1)"; return 1; }
}

gatelast_p() { # gatelast with a pattern (the message carries a path a test cannot predict)
  printf '%s\n' "$OUT" | tail -n 1 | /usr/bin/grep -q "$1" ||
    { echo "  did not stop at this check; last line: $(printf '%s\n' "$OUT" | tail -n 1)"; return 1; }
}

# ------------------------------------------------------------------ gate: good
t_gate_ok() {
  local rc=0
  one FAKE_RAFTSIM_COUNT=$CNT -- "$seed" "$want" || rc=$?
  [ "$rc" -eq 0 ] || { echo "  rc=$rc, want 0; out: $OUT"; return 1; }
  printf '%s\n' "$OUT" | /usr/bin/grep -q '^determinism gate OK$' || { echo "  no OK line: $OUT"; return 1; }
  printf '%s\n' "$OUT" | /usr/bin/grep -q "^run 1 body sha256: $want$" || { echo "  no run-1 hash line: $OUT"; return 1; }
  printf '%s\n' "$OUT" | /usr/bin/grep -q "^run 2 body sha256: $want$" || { echo "  no run-2 hash line: $OUT"; return 1; }
  [ "$(cat "$CNT" 2>/dev/null || echo 0)" = 2 ] ||
    { echo "  raftsim ran $(cat "$CNT" 2>/dev/null || echo 0) times, want 2 (the gate must not stop after one run)"; return 1; }
}

# --------------------------------------------------------- gate: wrong answers
t_gate_mismatch() {
  local rc=0
  one -- "$seed" "$zeros" || rc=$?
  gatefail "$rc" "HASH MISMATCH: seed $seed got $want, want $zeros"
}

t_gate_rc0_run1() { # run 2 must stay clean (rc exactly 1), or a last-only check hides
  local rc=0
  one FAKE_RAFTSIM_RC=0 FAKE_RAFTSIM_RC2=1 FAKE_RAFTSIM_COUNT=$CNT -- "$seed" "$want" || rc=$?
  gatefail "$rc" 'raftsim exit 0, want exactly 1'
}

t_gate_rc0_run2() {
  local rc=0
  one FAKE_RAFTSIM_RC2=0 FAKE_RAFTSIM_COUNT=$CNT -- "$seed" "$want" || rc=$?
  gatefail "$rc" 'raftsim exit 0, want exactly 1'
}

t_gate_rc2() { # a crash is as wrong as a clean run
  local rc=0
  one FAKE_RAFTSIM_RC=2 -- "$seed" "$want" || rc=$?
  gatefail "$rc" 'raftsim exit 2, want exactly 1'
}

t_gate_no_header_run1() {
  local rc=0
  one FAKE_RAFTSIM_NO_HEADER=1 -- "$seed" "$want" || rc=$?
  gatefail "$rc" 'missing trace header'
}

t_gate_no_header_run2() {
  local rc=0
  one FAKE_RAFTSIM_NO_HEADER2=1 FAKE_RAFTSIM_COUNT=$CNT -- "$seed" "$want" || rc=$?
  gatefail "$rc" 'missing trace header'
}

t_gate_bad_header_run1() { # the first line is bogus, the body is kept: only the
  # header check itself catches this shape (an absent header is masked by the
  # empty-body check, which hashes nothing after the missing line)
  local rc=0
  one FAKE_RAFTSIM_BAD_HEADER=1 -- "$seed" "$want" || rc=$?
  gatefail "$rc" 'missing trace header'
}

t_gate_bad_header_run2() {
  local rc=0
  one FAKE_RAFTSIM_BAD_HEADER2=1 FAKE_RAFTSIM_COUNT=$CNT -- "$seed" "$want" || rc=$?
  gatefail "$rc" 'missing trace header'
}

t_gate_empty_body() {
  local rc=0
  one FAKE_RAFTSIM_EMPTY=1 -- "$seed" "$want" || rc=$?
  gatefail "$rc" 'empty trace body'
}

t_gate_empty_body_hash_is_want() {
  # an empty body whose sha256 IS the want must still fail: emptiness is checked,
  # not only the hash comparison
  local rc=0
  one FAKE_RAFTSIM_EMPTY=1 -- "$seed" "$empty" || rc=$?
  gatefail "$rc" 'empty trace body'
}

t_gate_nondet() {
  local rc=0
  one FAKE_RAFTSIM_FLIP=$FLIP -- "$seed" "$want" || rc=$?
  gatefail "$rc" 'NONDETERMINISM'
}

t_gate_no_word() { # a mangosim without the raftsim row (the fake's NO_WORD model): the subcommand
  # word is not implemented, the binary answers the real mangosim's unknown-command shape and
  # exits 2, and the gate must fail closed (rc 2 is as wrong as a clean run)
  local rc=0
  one FAKE_RAFTSIM_NO_WORD=1 FAKE_RAFTSIM_COUNT=$CNT -- "$seed" "$want" || rc=$?
  gatefail "$rc" 'raftsim exit 2, want exactly 1'
}

t_fake_no_word_refused() { # the fake host binary itself: an invocation WITHOUT the leading
  # raftsim word is refused the way the real mangosim refuses an unknown command (exit 2), so a
  # future pingate regression that drops the word cannot pass through the fake silently
  local out rc=0
  "$FBIN/go" build -o "$TDIR/mangosim" ./cmd/mangosim || { echo "  the fake build failed"; return 1; }
  [ -x "$TDIR/mangosim" ] || { echo "  no fake binary built"; return 1; }
  out=$("$TDIR/mangosim" -seed 1 -trace "$TDIR/t.txt" 2>&1) && rc=0 || rc=$?
  [ "$rc" -eq 2 ] || { echo "  wordless invocation rc=$rc, want 2; out: $out"; return 1; }
  printf '%s\n' "$out" | /usr/bin/grep -q 'mangosim: unknown command' ||
    { echo "  no unknown-command line: $out"; return 1; }
  if [ -e "$TDIR/t.txt" ]; then echo "  the wordless invocation wrote a trace"; return 1; fi
}

# ------------------------------------------------------------- gate: the build
t_gate_build_guest_fails() { # the output IS written; only the build rc catches it
  local rc=0
  one FAKE_BUILD_FAIL=guest -- "$seed" "$want" || rc=$?
  gatefail "$rc" 'build failed (guest)'
}

t_gate_build_raftsim_fails() {
  local rc=0
  one FAKE_BUILD_FAIL=raftsim -- "$seed" "$want" || rc=$?
  gatefail "$rc" 'build failed (raftsim)'
}

t_gate_build_nothing() { # rc 0, neither binary written
  local rc=0
  one FAKE_BUILD_SKIP=both -- "$seed" "$want" || rc=$?
  gatefail "$rc" 'binary missing after build'
}

t_gate_build_no_guest() { # rc 0, only the guest missing (raftsim runs fine without it)
  local rc=0
  one FAKE_BUILD_SKIP=guest -- "$seed" "$want" || rc=$?
  gatefail "$rc" 'binary missing after build'
}

t_gate_build_no_raftsim() {
  local rc=0
  one FAKE_BUILD_SKIP=raftsim -- "$seed" "$want" || rc=$?
  gatefail "$rc" 'binary missing after build'
}

# ------------------------------------------------------------------- measure
t_measure_ok() {
  local rc=0
  one FAKE_RAFTSIM_COUNT=$CNT -- --measure "$seed" || rc=$?
  [ "$rc" -eq 0 ] || { echo "  rc=$rc, want 0; out: $OUT"; return 1; }
  printf '%s\n' "$OUT" | /usr/bin/grep -qx "MEASURED $want" || { echo "  no MEASURED line: $OUT"; return 1; }
  printf '%s\n' "$OUT" | /usr/bin/grep -q 'determinism gate OK' && { echo "  measure mode printed the gate OK line: $OUT"; return 1; }
  [ "$(cat "$CNT" 2>/dev/null || echo 0)" = 2 ] ||
    { echo "  raftsim ran $(cat "$CNT" 2>/dev/null || echo 0) times, want 2"; return 1; }
}

t_measure_checks() { # measure mode runs every gate check too
  local rc=0 bad=0
  one FAKE_RAFTSIM_RC=0 -- --measure "$seed" || rc=$?
  gatefail "$rc" 'want exactly 1' || { echo "  rc=0 raftsim accepted"; bad=1; }
  rc=0
  one FAKE_RAFTSIM_RC=2 -- --measure "$seed" || rc=$?
  gatefail "$rc" 'raftsim exit 2, want exactly 1' || { echo "  rc=2 raftsim accepted"; bad=1; }
  rc=0
  one FAKE_RAFTSIM_NO_HEADER=1 -- --measure "$seed" || rc=$?
  gatefail "$rc" 'missing trace header' || { echo "  headerless trace accepted"; bad=1; }
  rc=0
  one FAKE_RAFTSIM_EMPTY=1 -- --measure "$seed" || rc=$?
  gatefail "$rc" 'empty trace body' || { echo "  empty body accepted"; bad=1; }
  rc=0
  one FAKE_RAFTSIM_FLIP=$FLIP -- --measure "$seed" || rc=$?
  gatefail "$rc" 'NONDETERMINISM' || { echo "  nondeterminism accepted"; bad=1; }
  [ "$bad" -eq 0 ]
}

t_measure_other_seed() { # the hash belongs to the seed asked for
  local rc=0
  one -- --measure 77 || rc=$?
  [ "$rc" -eq 0 ] || { echo "  rc=$rc, want 0; out: $OUT"; return 1; }
  printf '%s\n' "$OUT" | /usr/bin/grep -qx "MEASURED $h2" || { echo "  measured the wrong seed: $OUT"; return 1; }
}

# ---------------------------------------------- PINGATE_HOST_GO (the 1.26 host leg)
# The stub (mkhost_go, fakego.sh) prints a version baked in at write time and delegates
# its builds to the main fake at $FAKE_GO, which stamps the version it built with into
# the binary; the stub's builds are recorded in $FAKE_HOSTREC, one line each.

t_host_unset_unchanged() { # knob unset: the old behaviour -- gate ok, and no host-go line
  local rc=0
  one FAKE_RAFTSIM_COUNT=$CNT -- "$seed" "$want" || rc=$?
  [ "$rc" -eq 0 ] || { echo "  rc=$rc, want 0; out: $OUT"; return 1; }
  printf '%s\n' "$OUT" | /usr/bin/grep -q '^determinism gate OK$' || { echo "  no OK line: $OUT"; return 1; }
  if printf '%s\n' "$OUT" | /usr/bin/grep -q 'host go:'; then echo "  host-go line printed with the knob unset: $OUT"; return 1; fi
}

t_host_ok() { # knob set: exactly one build comes from the knob's toolchain and it is cmd/mangosim
  # (the raftsim command); the version line names host and guest; the binary's version matches
  # the knob's -> rc 0
  local rc=0 n
  mkhost_go "$FBIN/hostgo" go1.27.3 || return 1 # matches the main fake's FAKE_GOVERSION default
  one PINGATE_HOST_GO="$FBIN/hostgo/go" FAKE_GO=$FBIN/go FAKE_HOSTREC=$FBIN/hostrec FAKE_RAFTSIM_COUNT=$CNT -- "$seed" "$want" || rc=$?
  [ "$rc" -eq 0 ] || { echo "  rc=$rc, want 0; out: $OUT"; return 1; }
  printf '%s\n' "$OUT" | /usr/bin/grep -qx 'pingate host go: go1.27.3, guest go: go1.27.3' ||
    { echo "  no host/guest version line: $OUT"; return 1; }
  n=$(wc -l <"$FBIN/hostrec" 2>/dev/null || echo 0)
  [ "$n" -eq 1 ] || { echo "  the knob's toolchain built $n targets, want 1 (only cmd/mangosim); hostrec: $(cat "$FBIN/hostrec" 2>/dev/null)"; return 1; }
  printf '%s\n' "$(cat "$FBIN/hostrec" 2>/dev/null)" | /usr/bin/grep -q 'cmd/mangosim' ||
    { echo "  the knob's toolchain did not build cmd/mangosim: $(cat "$FBIN/hostrec")"; return 1; }
}

t_host_short_binline() { # the binary line in the short shape "<path>: go1.26.10" (what a go1.27.3
  # `go version` prints for a go1.26.10-built binary, vm job go126-ci126c): parsed, rc 0
  local rc=0
  mkhost_go "$FBIN/hostgo" go1.27.3 || return 1
  one PINGATE_HOST_GO="$FBIN/hostgo/go" FAKE_GO=$FBIN/go FAKE_VER_SHORT=1 -- "$seed" "$want" || rc=$?
  [ "$rc" -eq 0 ] || { echo "  rc=$rc, want 0; out: $OUT"; return 1; }
  printf '%s\n' "$OUT" | /usr/bin/grep -qx 'pingate host go: go1.27.3, guest go: go1.27.3' ||
    { echo "  no host/guest version line: $OUT"; return 1; }
}

t_host_version_mismatch() { # the knob's version disagrees with the binary (stub claims go1.26.10,
  # the binary carries go1.27.3): exit 1, fail closed
  local rc=0
  mkhost_go "$FBIN/hostgo" go1.26.10 || return 1
  one PINGATE_HOST_GO="$FBIN/hostgo/go" FAKE_GO=$FBIN/go -- "$seed" "$want" || rc=$?
  gatefail "$rc" 'raftsim was built by go1.27.3, want go1.26.10'
}

t_host_bad_version_line() { # a knob whose `go version` prints garbage (malformed shape) but which
  # still builds (delegates to the main fake): the unparseable version line must exit 1, not pass
  local rc=0
  printf '#!/usr/bin/env bash\nset -u\ncase ${1:-} in\n  version) echo "garbage output" ;;\n  build) exec "${FAKE_GO:?FAKE_GO not set}" "$@" ;;\n  *) exit 3 ;;\nesac\n' >"$FBIN/badgo"
  chmod +x "$FBIN/badgo"
  one PINGATE_HOST_GO="$FBIN/badgo" FAKE_GO=$FBIN/go -- "$seed" "$want" || rc=$?
  gatefail "$rc" "cannot read the version from 'garbage output'" && gatelast "PINGATE_HOST_GO: cannot read the version from 'garbage output'"
}

t_host_version_fails() { # an executable knob that exits nonzero on `version`: exit 1, fail closed
  local rc=0
  printf '#!/usr/bin/env bash\nset -u\ncase ${1:-} in\n  version) exit 2 ;;\n  build) exec "${FAKE_GO:?FAKE_GO not set}" "$@" ;;\n  *) exit 3 ;;\nesac\n' >"$FBIN/rc2go"
  chmod +x "$FBIN/rc2go"
  one PINGATE_HOST_GO="$FBIN/rc2go" FAKE_GO=$FBIN/go -- "$seed" "$want" || rc=$?
  gatefail "$rc" "PINGATE_HOST_GO: '$FBIN/rc2go' does not run" &&
    gatelast "PINGATE_HOST_GO: '$FBIN/rc2go' does not run (go version failed)"
}

t_host_no_buildinfo() { # a binary with no build info (real go answers "go version unknown"):
  # the unparseable binary version must exit 1, not pass
  local rc=0
  mkhost_go "$FBIN/hostgo" go1.27.3 || return 1
  one PINGATE_HOST_GO="$FBIN/hostgo/go" FAKE_GO=$FBIN/go FAKE_NO_BUILDINFO=1 -- "$seed" "$want" || rc=$?
  gatefail "$rc" "cannot read the raftsim binary's version" && gatelast_p "cannot read the raftsim binary's version"
}

t_host_missing() { # the knob names a path that does not exist: the -x precheck fails closed
  local rc=0
  one PINGATE_HOST_GO="$TDIR/absent/go" FAKE_RAFTSIM_COUNT=$CNT -- "$seed" "$want" || rc=$?
  gatefail "$rc" "PINGATE_HOST_GO: '$TDIR/absent/go' is missing or not executable"
}

t_host_not_executable() { # the knob names a file that exists but is not executable
  local rc=0
  : >"$FBIN/notgo"
  one PINGATE_HOST_GO="$FBIN/notgo" FAKE_RAFTSIM_COUNT=$CNT -- "$seed" "$want" || rc=$?
  gatefail "$rc" "PINGATE_HOST_GO: '$FBIN/notgo' is missing or not executable"
}

t_host_empty_is_unset() { # an EMPTY value counts as unset (deliberate: see pingate.sh's header):
  # the gate behaves exactly as without the knob, in particular it never tries to run ""
  local rc=0
  one PINGATE_HOST_GO= FAKE_RAFTSIM_COUNT=$CNT -- "$seed" "$want" || rc=$?
  [ "$rc" -eq 0 ] || { echo "  rc=$rc, want 0; out: $OUT"; return 1; }
  if printf '%s\n' "$OUT" | /usr/bin/grep -q 'host go:'; then echo "  empty knob produced a host-go line: $OUT"; return 1; fi
}

# ---- the Go 1.26 leg's environment (B1/B2): a go1.26.x toolchain whose module's
# ---- `toolchain` line names a newer Go switches to it under the default auto; only
# ---- GOTOOLCHAIN=local keeps it at its own version. The stub models the switch
# ---- (mkhost_go's <toolchainver>), the caller env is CI's (no GOTOOLCHAIN: `one`
# ---- defaults it to auto), and pingate.sh must pin BOTH sides itself.

t_host_switch_ok() { # CI's env (auto), switching stub go1.26.10/go1.27.3, no WANT: pingate's own
  # GOTOOLCHAIN=local on the version query AND the build keeps host and binary at go1.26.10;
  # dropping local from either side makes the stub report or stamp go1.27.3 and the gate fail
  local rc=0
  mkhost_go "$FBIN/hostgo" go1.26.10 go1.27.3 || return 1
  one PINGATE_HOST_GO="$FBIN/hostgo/go" FAKE_GO=$FBIN/go FAKE_HOSTREC=$FBIN/hostrec FAKE_RAFTSIM_COUNT=$CNT -- "$seed" "$want" || rc=$?
  [ "$rc" -eq 0 ] || { echo "  rc=$rc, want 0; out: $OUT"; return 1; }
  printf '%s\n' "$OUT" | /usr/bin/grep -qx 'pingate host go: go1.26.10, guest go: go1.27.3' ||
    { echo "  no go1.26.10 host line (a side switched toolchains?): $OUT"; return 1; }
}

t_host_want_ok() { # the same, plus PINGATE_HOST_WANT naming the tarball's version: passes only
  # when the built binary's buildinfo version equals it exactly
  local rc=0
  mkhost_go "$FBIN/hostgo" go1.26.10 go1.27.3 || return 1
  one PINGATE_HOST_GO="$FBIN/hostgo/go" PINGATE_HOST_WANT=go1.26.10 FAKE_GO=$FBIN/go -- "$seed" "$want" || rc=$?
  [ "$rc" -eq 0 ] || { echo "  rc=$rc, want 0; out: $OUT"; return 1; }
  printf '%s\n' "$OUT" | /usr/bin/grep -qx 'pingate host go: go1.26.10, guest go: go1.27.3' ||
    { echo "  no go1.26.10 host line: $OUT"; return 1; }
}

t_host_want_mismatch() { # host and binary AGREE on go1.27.3 (the stub has no toolchain line, so
  # nothing switches) but PINGATE_HOST_WANT names go1.26.10: only the WANT check can catch this
  local rc=0
  mkhost_go "$FBIN/hostgo" go1.27.3 || return 1
  one PINGATE_HOST_GO="$FBIN/hostgo/go" PINGATE_HOST_WANT=go1.26.10 FAKE_GO=$FBIN/go -- "$seed" "$want" || rc=$?
  gatefail "$rc" 'raftsim was built by go1.27.3, want PINGATE_HOST_WANT go1.26.10'
}

t_host_want_prefix() { # WANT a strict prefix or a strict extension of the built version
  # (go1.26 / go1.26.100 vs a go1.26.10 binary): the compare is exact, so both fail closed
  local rc w bad=0
  mkhost_go "$FBIN/hostgo" go1.26.10 go1.27.3 || return 1
  for w in go1.26 go1.26.100; do
    rc=0
    one PINGATE_HOST_GO="$FBIN/hostgo/go" PINGATE_HOST_WANT="$w" FAKE_GO=$FBIN/go -- "$seed" "$want" || rc=$?
    gatefail "$rc" "raftsim was built by go1.26.10, want PINGATE_HOST_WANT $w" || { echo "  (WANT $w)"; bad=1; }
  done
  return "$bad"
}

t_host_want_no_hostgo() { # PINGATE_HOST_WANT without PINGATE_HOST_GO: usage error, fail closed
  local rc=0
  one PINGATE_HOST_WANT=go1.26.10 FAKE_RAFTSIM_COUNT=$CNT -- "$seed" "$want" || rc=$?
  { [ "$rc" -eq 2 ] && printf '%s\n' "$OUT" | /usr/bin/grep -q 'usage: PINGATE_HOST_WANT needs PINGATE_HOST_GO'; } ||
    { echo "  rc=$rc, want 2 with the needs-PINGATE_HOST_GO usage; out: $OUT"; return 1; }
}

t_host_want_bad_shapes() { # malformed PINGATE_HOST_WANT values exit 2 before any build: not a
  # go-token ('1.26.10', 'gotip', bare 'go'), a trailing space, or a CR (the [^[:space:]] class
  # refuses control characters a plain [^ ] would accept)
  local rc bad=0 w
  for w in '1.26.10' gotip go 'go1.26.10 ' $'go1.26.10\r' 'go1.26.10 x'; do
    mkhost_go "$FBIN/hostgo" go1.27.3 || return 1
    rc=0
    one PINGATE_HOST_GO="$FBIN/hostgo/go" PINGATE_HOST_WANT="$w" FAKE_GO=$FBIN/go -- "$seed" "$want" || rc=$?
    { [ "$rc" -eq 2 ] && printf '%s\n' "$OUT" | /usr/bin/grep -q "bad PINGATE_HOST_WANT '$w'"; } ||
      { echo "  want-shape '$w': rc=$rc, want 2 with 'bad PINGATE_HOST_WANT'; out: $OUT"; bad=1; }
  done
  [ "$bad" -eq 0 ]
}

t_host_verline_shapes() { # malformed `$hostgo version` outputs (FAKE_HOST_VER_RAW): every shape
  # must fail closed. The go-token-carrying rows set PINGATE_HOST_WANT=go1.26.10 and build with
  # the stub's own go1.26.10, so a token a LOOSER regex would extract agrees with everything
  # else -- only the anchored regex itself stops the line (the 'xgo' row kills the anchor
  # mutant; the two-line row kills the control-character guard, the regex alone accepts it).
  local rc bad=0
  local -a raws=() pats=() lasts=()
  raws+=('gotip version devel go1.27-x'); pats+=("cannot read the version from 'gotip version devel go1.27-x'"); lasts+=('yes')
  raws+=('xgo version go1.26.10'); pats+=("cannot read the version from 'xgo version go1.26.10'"); lasts+=('yes')
  # the two multi-line rows: the echoed message itself spans lines, so the "stopped
  # here" proof is not the last line but that the gate never got past this check
  raws+=($'go version go1.26.10 linux/amd64\nextra line'); pats+=('control character'); lasts+=('no')
  raws+=($'go version go1.26.10\r'); pats+=('control character'); lasts+=('yes')
  raws+=('go version go1.26.10 '); pats+=("cannot read the version from 'go version go1.26.10 '"); lasts+=('yes')
  raws+=(''); pats+=("cannot read the version from ''"); lasts+=('yes')
  raws+=('go version go1.26'); pats+=('raftsim was built by go1.26.10, want go1.26$'); lasts+=('yes')
  raws+=('go version go1.26.10x'); pats+=('raftsim was built by go1.26.10, want go1.26.10x$'); lasts+=('yes')
  local i ok
  for i in "${!raws[@]}"; do
    mkhost_go "$FBIN/hostgo" go1.26.10 go1.27.3 || return 1
    rc=0
    one PINGATE_HOST_GO="$FBIN/hostgo/go" PINGATE_HOST_WANT=go1.26.10 FAKE_GO=$FBIN/go \
      FAKE_HOST_VER_RAW="${raws[$i]}" -- "$seed" "$want" || rc=$?
    ok=1
    [ "$rc" -eq 1 ] || ok=0
    printf '%s\n' "$OUT" | /usr/bin/grep -q -- "${pats[$i]}" || ok=0
    [ "${lasts[$i]}" = no ] || gatelast_p "${pats[$i]}" || ok=0
    if printf '%s\n' "$OUT" | /usr/bin/grep -q 'run 1 body sha256'; then
      echo "  verline row $i: the gate kept running after the bad version line"
      ok=0
    fi
    [ "$ok" -eq 1 ] ||
      { echo "  verline row $i (${raws[$i]@Q}): rc=$rc, want 1 stopping at '${pats[$i]}'; out: $OUT"; bad=1; }
  done
  [ "$bad" -eq 0 ]
}

t_host_binline_shapes() { # malformed `go version <raftsim>` outputs (FAKE_BINVER_RAW): every
  # shape must fail closed. The go-token-carrying rows keep host=WANT=go1.26.10, so a token a
  # LOOSER regex would extract agrees with everything else -- only the anchored regex stops the
  # line (the 'built by' row kills the anchor mutant; the two-line row kills the cntrl guard).
  local rc bad=0
  local -a raws=() pats=() lasts=()
  raws+=('built by go1.26.10'); pats+=("cannot read the raftsim binary's version from '.*: built by go1.26.10'"); lasts+=('yes')
  raws+=('go1.26.10 '); pats+=("cannot read the raftsim binary's version from '.*: go1.26.10 '"); lasts+=('yes')
  raws+=($'go1.26.10\r'); pats+=('control character in '); lasts+=('yes')
  # the multi-line row: the echoed message itself spans lines (see t_host_verline_shapes)
  raws+=($'go1.26.10\nsecond line'); pats+=('control character in '); lasts+=('no')
  raws+=(''); pats+=("cannot read the raftsim binary's version from '.*: '"); lasts+=('yes')
  raws+=('go1.26'); pats+=('raftsim was built by go1.26, want go1.26.10$'); lasts+=('yes')
  raws+=('go1.26.10x'); pats+=('raftsim was built by go1.26.10x, want go1.26.10$'); lasts+=('yes')
  local i ok
  for i in "${!raws[@]}"; do
    mkhost_go "$FBIN/hostgo" go1.26.10 go1.27.3 || return 1
    rc=0
    one PINGATE_HOST_GO="$FBIN/hostgo/go" PINGATE_HOST_WANT=go1.26.10 FAKE_GO=$FBIN/go \
      FAKE_BINVER_RAW="${raws[$i]}" -- "$seed" "$want" || rc=$?
    ok=1
    [ "$rc" -eq 1 ] || ok=0
    printf '%s\n' "$OUT" | /usr/bin/grep -q -- "${pats[$i]}" || ok=0
    [ "${lasts[$i]}" = no ] || gatelast_p "${pats[$i]}" || ok=0
    if printf '%s\n' "$OUT" | /usr/bin/grep -q 'run 1 body sha256'; then
      echo "  binline row $i: the gate kept running after the bad version line"
      ok=0
    fi
    [ "$ok" -eq 1 ] ||
      { echo "  binline row $i (${raws[$i]@Q}): rc=$rc, want 1 stopping at '${pats[$i]}'; out: $OUT"; bad=1; }
  done
  [ "$bad" -eq 0 ]
}

# ------------------------------------------------------------ usage: shapes
t_usage_shapes() { # bad arguments: the arg-count and mode shapes, then every
  # value shape from the ONE shared shape table (scripts/shapes_test.sh, sourced
  # above) for the <seed> and <want> validators, and the alphabet/length
  # property rows from the same file (reviews r3-r5: a widened class must fail
  # here too, and the probes cannot be silently dropped -- the old conditional
  # uppercase row vanished whenever the want's middle byte was a digit). Every
  # reject row must exit 2 in its own right (rc read per case, never a stale
  # one), with pingate's usage message and the validator's own line, and build
  # nothing; every accept row must get PAST the validator into the gate (a seed
  # with its own fake hash passes the gate, rc 0; a want the fake raftsim
  # cannot produce fails only at HASH MISMATCH, rc 1 -- never rc 2, never 'bad
  # want').
  local rc bad=0 i w
  usage_case() { # label message-pattern args...: the label is not an argument
    local label=$1 pat=$2
    shift 2
    rc=0
    one FAKE_ENVREC=$ENVREC -- "$@" || rc=$?
    { [ "$rc" -eq 2 ] && printf '%s\n' "$OUT" | /usr/bin/grep -q '^usage' &&
      printf '%s\n' "$OUT" | /usr/bin/grep -q -- "$pat"; } ||
      { echo "  case '$label' rc=$rc, want 2 with 'usage' and '$pat'; out: $OUT"; bad=1; }
  }
  usage_case no-args 'usage: pingate.sh'
  usage_case missing-want 'usage: pingate.sh' "$seed"
  usage_case three-args 'usage: pingate.sh' "$seed" "$want" extra
  usage_case measure-no-seed 'usage: pingate.sh' --measure
  usage_case measure-with-want 'usage: pingate.sh' --measure "$seed" "$want"
  shapes_rows num "$seed" || { echo "  the shared seed shape table is vacuous"; return 1; }
  for i in "${!SHAPES_L[@]}"; do
    [ "${SHAPES_L[$i]}" = exact ] && continue
    usage_case "seed-${SHAPES_L[$i]}" 'bad seed' "${SHAPES_V[$i]}" "$want"
  done
  shapes_rows hex "$want" || { echo "  the shared want shape table is vacuous"; return 1; }
  for i in "${!SHAPES_L[@]}"; do
    [ "${SHAPES_L[$i]}" = exact ] && continue
    usage_case "want-${SHAPES_L[$i]}" 'bad want' "$seed" "${SHAPES_V[$i]}"
  done
  # the alphabet + length property rows: reject side first (guarded: a reject
  # must not build), then the accept side. Each driver's rows are consumed
  # before the next call overwrites the shared arrays.
  local -a saccL=() saccV=() waccL=() waccV=()
  shapes_alphabet_rows "$seed" 0123456789 0123456789 ||
    { echo "  the seed alphabet table is vacuous"; return 1; }
  for i in "${!SHAPES_L[@]}"; do
    if [ "${SHAPES_E[$i]}" = accept ]; then saccL+=("${SHAPES_L[$i]}"); saccV+=("${SHAPES_V[$i]}")
    else usage_case "seed-prop-${SHAPES_L[$i]}" 'bad seed' "${SHAPES_V[$i]}" "$want"; fi
  done
  shapes_length_rows "$seed" 1 - reject || { echo "  the seed length table is vacuous"; return 1; }
  for i in "${!SHAPES_L[@]}"; do
    if [ "${SHAPES_E[$i]}" = accept ]; then saccL+=("length-${SHAPES_L[$i]}"); saccV+=("${SHAPES_V[$i]}")
    else usage_case "seed-prop-length-${SHAPES_L[$i]}" 'bad seed' "${SHAPES_V[$i]}" "$want"; fi
  done
  shapes_alphabet_rows "$want" 0123456789abcdef 0123456789abcdef ||
    { echo "  the want alphabet table is vacuous"; return 1; }
  for i in "${!SHAPES_L[@]}"; do
    if [ "${SHAPES_E[$i]}" = accept ]; then waccL+=("${SHAPES_L[$i]}"); waccV+=("${SHAPES_V[$i]}")
    else usage_case "want-prop-${SHAPES_L[$i]}" 'bad want' "$seed" "${SHAPES_V[$i]}"; fi
  done
  shapes_length_rows "$want" 64 64 reject || { echo "  the want length table is vacuous"; return 1; }
  for i in "${!SHAPES_L[@]}"; do
    if [ "${SHAPES_E[$i]}" = accept ]; then waccL+=("length-${SHAPES_L[$i]}"); waccV+=("${SHAPES_V[$i]}")
    else usage_case "want-prop-length-${SHAPES_L[$i]}" 'bad want' "$seed" "${SHAPES_V[$i]}"; fi
  done
  [ -e "$ENVREC" ] && { echo "  a build ran during a usage reject case"; bad=1; }
  for i in "${!saccL[@]}"; do
    w=$(fakego_hash "${saccV[$i]}")
    rc=0
    one -- "${saccV[$i]}" "$w" || rc=$?
    [ "$rc" -eq 0 ] || { echo "  seed accept row ${saccL[$i]}: rc=$rc, want 0 (the validator must let it through and the gate must pass); out: $OUT"; bad=1; }
  done
  for i in "${!waccL[@]}"; do
    rc=0
    one -- "$seed" "${waccV[$i]}" || rc=$?
    # accepted by the validator, so never rc 2 / 'bad want'. The gate itself
    # then compares: rc 1 with HASH MISMATCH (a want the fake cannot produce),
    # or rc 0 when the row's value IS the fake's hash for the seed (the
    # minlen row of a fixed-length class equals the valid want)
    local ok=0
    if [ "$rc" -eq 1 ] && printf '%s\n' "$OUT" | /usr/bin/grep -q 'HASH MISMATCH'; then ok=1
    elif [ "$rc" -eq 0 ] && printf '%s\n' "$OUT" | /usr/bin/grep -q 'determinism gate OK'; then ok=1; fi
    [ "$ok" -eq 1 ] || { echo "  want accept row ${waccL[$i]}: rc=$rc, want 1+MISMATCH or 0+OK (the validator must let it through); out: $OUT"; bad=1; }
    printf '%s\n' "$OUT" | /usr/bin/grep -q 'bad want' && { echo "  want accept row ${waccL[$i]}: refused by the validator"; bad=1; }
  done
  [ "$bad" -eq 0 ]
}

t_want_exact_ok() { # the exact-valid want shape is accepted (the table's good row)
  local rc=0
  one -- "$seed" "$want" || rc=$?
  [ "$rc" -eq 0 ] || { echo "  rc=$rc, want 0; out: $OUT"; return 1; }
}

# ------------------------------------------------------------ temp dirs cleaned
t_tmp_cleaned() {
  local rc=0 n
  one -- "$seed" "$want" || rc=$?
  [ "$rc" -eq 0 ] || { echo "  gate not ok: $OUT"; return 1; }
  rc=0
  one -- --measure "$seed" || rc=$?
  [ "$rc" -eq 0 ] || { echo "  measure not ok: $OUT"; return 1; }
  n=$(ls -A "$TDIR" | /usr/bin/grep -c '^pingate\.')
  [ "$n" -eq 0 ] || { echo "  $n temp dir(s) left behind"; return 1; }
}

# ------------------------------------------- PINGATE_GUEST_GO / PINGATE_GUEST_MODFILE (D3 legs)
# A leg toolchain (mkleg_go: version baked in, delegating to the main fake) and a modfile copy
# lowered the way scripts/d3gate.sh lowers it. The fake guest build honours the modfile's go
# line (newer than the toolchain fails under GOTOOLCHAIN=local, switches otherwise) and stamps
# the guest; the fake raftsim folds a non-go1.27.3 stamp into the body (fakego_hash <s> <v>).
legmod() { # <dir> <go-line version>: a modfile copy (plus its .sum) with that go line
  mkdir -p "$1"
  sed -E "s/^go [0-9][^ ]*$/go $2/" "$here/../targets/raft/modfiles/raft-4c8f61a.mod" >"$1/raft.mod"
  cp "$here/../targets/raft/modfiles/raft-4c8f61a.sum" "$1/raft.sum"
}

t_wantrc_0_ok() { # PINGATE_WANT_RC=0 (a d3 leg whose guest never reaches #695): rc 0 passes
  local rc=0
  one PINGATE_WANT_RC=0 FAKE_RAFTSIM_RC=0 FAKE_RAFTSIM_COUNT=$CNT -- "$seed" "$want" || rc=$?
  [ "$rc" -eq 0 ] || { echo "  rc=$rc, want 0; out: $OUT"; return 1; }
  [ "$(cat "$CNT" 2>/dev/null || echo 0)" = 2 ] || { echo "  raftsim did not run twice"; return 1; }
}

t_wantrc_0_got_1() { # ... and then rc 1 (on run 2 only: a first-only check would miss it) fails
  local rc=0
  one PINGATE_WANT_RC=0 FAKE_RAFTSIM_RC=0 FAKE_RAFTSIM_RC2=1 FAKE_RAFTSIM_COUNT=$CNT -- "$seed" "$want" || rc=$?
  gatefail "$rc" 'raftsim exit 1, want exactly 0' && gatelast 'raftsim exit 1, want exactly 0'
}

t_wantrc_shapes() { # anything but 0 or 1 is a usage error before any build
  local v rc
  for v in 2 01 10 '1 ' ' 1' x -1 "$(printf '1\r')" '1 # c' '0 1'; do
    rc=0
    one PINGATE_WANT_RC="$v" FAKE_ENVREC=$ENVREC -- "$seed" "$want" || rc=$?
    [ "$rc" -eq 2 ] || { echo "  PINGATE_WANT_RC=$(printf '%q' "$v"): rc=$rc, want 2; out: $OUT"; return 1; }
    [ ! -s "$ENVREC" ] || { echo "  a build ran for PINGATE_WANT_RC=$(printf '%q' "$v")"; return 1; }
  done
}

t_guest_ok() { # leg go1.24.13 with a lowered modfile: the leg's own hash, the guest line, rc 0
  local rc=0
  mkleg_go "$FBIN/leg" go1.24.13 && legmod "$FBIN/m" 1.24.13 || return 1
  one PINGATE_GUEST_GO="$FBIN/leg/go/bin/go" PINGATE_GUEST_MODFILE="$FBIN/m/raft.mod" FAKE_GO=$FBIN/go FAKE_RAFTSIM_COUNT=$CNT -- "$seed" "$(fakego_hash "$seed" go1.24.13)" || rc=$?
  [ "$rc" -eq 0 ] || { echo "  rc=$rc, want 0; out: $OUT"; return 1; }
  printf '%s\n' "$OUT" | /usr/bin/grep -qx "pingate guest go: go1.24.13, modfile: $FBIN/m/raft.mod" ||
    { echo "  no guest version line: $OUT"; return 1; }
  [ "$(cat "$CNT" 2>/dev/null || echo 0)" = 2 ] || { echo "  raftsim did not run twice"; return 1; }
}

t_guest_hash_is_per_leg() { # the same leg against the go1.27.3 want: the guest compiler moved
  # the trace, so the default pin must not pass a go1.24 guest
  local rc=0
  mkleg_go "$FBIN/leg" go1.24.13 && legmod "$FBIN/m" 1.24.13 || return 1
  one PINGATE_GUEST_GO="$FBIN/leg/go/bin/go" PINGATE_GUEST_MODFILE="$FBIN/m/raft.mod" FAKE_GO=$FBIN/go -- "$seed" "$want" || rc=$?
  gatefail "$rc" "HASH MISMATCH: seed $seed got $(fakego_hash "$seed" go1.24.13), want $want"
}

t_guest_modfile_too_new() { # leg go1.24.13 on the unlowered modfile (go 1.27.3): GOTOOLCHAIN=local
  # makes the guest build fail instead of switching to go1.27.3 (caller env: auto)
  local rc=0
  mkleg_go "$FBIN/leg" go1.24.13 || return 1
  one PINGATE_GUEST_GO="$FBIN/leg/go/bin/go" FAKE_GO=$FBIN/go FAKE_RAFTSIM_COUNT=$CNT -- "$seed" "$(fakego_hash "$seed" go1.24.13)" || rc=$?
  gatefail "$rc" 'build failed (guest)' && gatelast 'build failed (guest)' &&
    printf '%s\n' "$OUT" | /usr/bin/grep -q 'requires go >= 1.27.3 (running go 1.24.13; GOTOOLCHAIN=local)' ||
    { echo "  the guest build did not run under GOTOOLCHAIN=local with the default modfile: $OUT"; return 1; }
}

t_guest_modfile_used() { # a modfile lowered BELOW the leg (1.23) builds; the stock modfile would not:
  # proves the knob's file, not the default, reached the build
  local rc=0
  mkleg_go "$FBIN/leg" go1.24.13 && legmod "$FBIN/m" 1.23 || return 1
  one PINGATE_GUEST_GO="$FBIN/leg/go/bin/go" PINGATE_GUEST_MODFILE="$FBIN/m/raft.mod" FAKE_GO=$FBIN/go -- "$seed" "$(fakego_hash "$seed" go1.24.13)" || rc=$?
  [ "$rc" -eq 0 ] || { echo "  rc=$rc, want 0; out: $OUT"; return 1; }
}

t_guest_modfile_needs_go() { # PINGATE_GUEST_MODFILE alone: usage, exit 2, before any build
  local rc=0
  legmod "$FBIN/m" 1.24.13 || return 1
  one PINGATE_GUEST_MODFILE="$FBIN/m/raft.mod" FAKE_RAFTSIM_COUNT=$CNT -- "$seed" "$want" || rc=$?
  [ "$rc" -eq 2 ] || { echo "  rc=$rc, want 2; out: $OUT"; return 1; }
  gatelast 'usage: PINGATE_GUEST_MODFILE needs PINGATE_GUEST_GO'
}

t_guest_modfile_shapes() { # a missing modfile and a directory: exit 1 before any build
  local rc p
  mkleg_go "$FBIN/leg" go1.24.13 && mkdir -p "$FBIN/adir" || return 1
  for p in "$FBIN/absent.mod" "$FBIN/adir"; do
    rc=0
    one PINGATE_GUEST_GO="$FBIN/leg/go/bin/go" PINGATE_GUEST_MODFILE="$p" FAKE_GO=$FBIN/go -- "$seed" "$want" || rc=$?
    gatefail "$rc" "PINGATE_GUEST_MODFILE: '$p' is not a file" && gatelast "PINGATE_GUEST_MODFILE: '$p' is not a file" || return 1
  done
}

t_guest_go_shapes() { # a missing path, a non-executable file and a directory: exit 1, no build
  local rc p
  mkdir -p "$FBIN/gdir" && printf '#!/bin/sh\n' >"$FBIN/noexec" || return 1
  for p in "$FBIN/absent/go" "$FBIN/noexec" "$FBIN/gdir"; do
    rc=0
    one PINGATE_GUEST_GO="$p" FAKE_ENVREC=$ENVREC -- "$seed" "$want" || rc=$?
    gatefail "$rc" "PINGATE_GUEST_GO: '$p' is missing or not executable" &&
      gatelast "PINGATE_GUEST_GO: '$p' is missing or not executable" || return 1
    [ ! -s "$ENVREC" ] || { echo "  a build ran before the check ($p)"; return 1; }
  done
}

mkguest_stub() { # <dir> <env answer> <build version> [<env rc>]: a guest toolchain whose
  # `env GOVERSION` and build stamp are separate facts (the mismatch and parse rows)
  mkdir -p "$1"
  cat >"$1/go" <<STUB
#!/usr/bin/env bash
case \${1:-} in
  env) printf '%s\n' "$2"; exit ${4:-0} ;;
  build) FAKE_GOVERSION=$3 exec "\$FAKE_GO" "\$@" ;;
  *) exit 3 ;;
esac
STUB
  chmod +x "$1/go"
}



t_guest_env_shapes() { # `env GOVERSION` fails, or answers a malformed token: exit 1 at that check
  local rc ans
  legmod "$FBIN/m" 1.24.13 || return 1
  mkguest_stub "$FBIN/f" go1.24.13 go1.24.13 1 || return 1
  rc=0
  one PINGATE_GUEST_GO="$FBIN/f/go" PINGATE_GUEST_MODFILE="$FBIN/m/raft.mod" FAKE_GO=$FBIN/go -- "$seed" "$want" || rc=$?
  gatefail "$rc" "PINGATE_GUEST_GO: '$FBIN/f/go' does not run" && gatelast_p 'does not run (go env GOVERSION failed)' || return 1
  for ans in 'go1.24.13 ' 'devel go1.24.13' '1.24.13' 'go' 'gox1' "$(printf 'go1.24.13\r')" "$(printf 'go1.24.13\ngo1.24.13')" ''; do
    rm -rf "$FBIN/b"
    mkguest_stub "$FBIN/b" "$ans" go1.24.13 || return 1
    rc=0
    one PINGATE_GUEST_GO="$FBIN/b/go" PINGATE_GUEST_MODFILE="$FBIN/m/raft.mod" FAKE_GO=$FBIN/go -- "$seed" "$(fakego_hash "$seed" go1.24.13)" || rc=$?
    gatefail "$rc" 'PINGATE_GUEST_GO: cannot read the version from' && gatelast_p 'PINGATE_GUEST_GO: cannot read the version from' ||
      { echo "  answer shape: $(printf '%q' "$ans")"; return 1; }
  done
}

t_guest_with_host() { # both knobs: the host line names the guest leg's version
  local rc=0
  mkhost_go "$FBIN/hostgo" go1.27.3 && mkleg_go "$FBIN/leg" go1.24.13 && legmod "$FBIN/m" 1.24.13 || return 1
  one PINGATE_HOST_GO="$FBIN/hostgo/go" PINGATE_GUEST_GO="$FBIN/leg/go/bin/go" PINGATE_GUEST_MODFILE="$FBIN/m/raft.mod" FAKE_GO=$FBIN/go -- "$seed" "$(fakego_hash "$seed" go1.24.13)" || rc=$?
  [ "$rc" -eq 0 ] || { echo "  rc=$rc, want 0; out: $OUT"; return 1; }
  printf '%s\n' "$OUT" | /usr/bin/grep -qx 'pingate host go: go1.27.3, guest go: go1.24.13' ||
    { echo "  the host line does not name the guest leg: $OUT"; return 1; }
}

t gate-ok t_gate_ok
t gate-mismatch t_gate_mismatch
t gate-rc0-run1 t_gate_rc0_run1
t gate-rc0-run2 t_gate_rc0_run2
t gate-rc2 t_gate_rc2
t gate-no-header-run1 t_gate_no_header_run1
t gate-no-header-run2 t_gate_no_header_run2
t gate-bad-header-run1 t_gate_bad_header_run1
t gate-bad-header-run2 t_gate_bad_header_run2
t gate-empty-body t_gate_empty_body
t gate-empty-body-hash-is-want t_gate_empty_body_hash_is_want
t gate-nondet t_gate_nondet
t gate-no-word t_gate_no_word
t fake-no-word-refused t_fake_no_word_refused
t gate-build-guest-fails t_gate_build_guest_fails
t gate-build-raftsim-fails t_gate_build_raftsim_fails
t gate-build-nothing t_gate_build_nothing
t gate-build-no-guest t_gate_build_no_guest
t gate-build-no-raftsim t_gate_build_no_raftsim
t measure-ok t_measure_ok
t measure-checks t_measure_checks
t measure-other-seed t_measure_other_seed
t host-unset-unchanged t_host_unset_unchanged
t host-ok t_host_ok
t host-short-binline t_host_short_binline
t host-version-mismatch t_host_version_mismatch
t host-bad-version-line t_host_bad_version_line
t host-version-fails t_host_version_fails
t host-no-buildinfo t_host_no_buildinfo
t host-missing t_host_missing
t host-not-executable t_host_not_executable
t host-empty-is-unset t_host_empty_is_unset
t host-switch-ok t_host_switch_ok
t host-want-ok t_host_want_ok
t host-want-mismatch t_host_want_mismatch
t host-want-prefix t_host_want_prefix
t host-want-no-hostgo t_host_want_no_hostgo
t host-want-bad-shapes t_host_want_bad_shapes
t host-verline-shapes t_host_verline_shapes
t host-binline-shapes t_host_binline_shapes
t usage-shapes t_usage_shapes
t want-exact-ok t_want_exact_ok
t tmp-cleaned t_tmp_cleaned
t wantrc-0-ok t_wantrc_0_ok
t wantrc-0-got-1 t_wantrc_0_got_1
t wantrc-shapes t_wantrc_shapes
t guest-ok t_guest_ok
t guest-hash-is-per-leg t_guest_hash_is_per_leg
t guest-modfile-too-new t_guest_modfile_too_new
t guest-modfile-used t_guest_modfile_used
t guest-modfile-needs-go t_guest_modfile_needs_go
t guest-modfile-shapes t_guest_modfile_shapes
t guest-go-shapes t_guest_go_shapes
t guest-env-shapes t_guest_env_shapes
t guest-with-host t_guest_with_host

echo "pingate_test: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
