#!/bin/bash
# pingate.sh <seed> <want>: the determinism pin gate, standalone (the same gate as the ci.yml step
# "Determinism gate"; the plan document, PR A0). Builds the raft 4c8f61a guest
# and cmd/mangosim, runs <seed> twice through `mangosim raftsim` and passes only if both trace-body
# sha256 equal <want>.
# pingate.sh --measure <seed>: the same builds, runs and checks, but no <want>: on success prints
# "MEASURED <sha256>" (the trace-body hash both runs agreed on) and exits 0. repin.sh
# measures through this mode, so the re-pin helper and the gate cannot drift apart.
# Exit: 0 gate passed (or measured); 1 gate failed (the message names the cause; a build failure or
# a missing binary fails closed); 2 usage error. raftsim must exit exactly 1: the pin seed
# reproduces the hashicorp/raft #695 violations by design, and 0 is as wrong as a crash.
# The guest is built with -trimpath -buildvcs=false, as the sweeps build it; measured
# 2026-11-12 on go1.27.3: seed 109's pin is unchanged.
# PINGATE_HOST_GO=<path-to-go>: build only cmd/mangosim (the raftsim command) with that toolchain
# (GOTOOLCHAIN=local); the guest is still built by the default go. The gate then checks that the
# built binary really came from that toolchain, with both sides of the comparison queried under
# GOTOOLCHAIN=local: under the default auto, a go1.26.x toolchain whose module names a newer
# `toolchain` line reports and builds with THAT newer version (ci.yml's Go 1.26 leg failed exactly
# this way), so an unpinned side proves nothing. `go version <mangosim>` (the toolchain that built
# the binary) must equal the local toolchain's own version (`$PINGATE_HOST_GO version`); a
# mismatch, an unrunnable binary or an unparseable version line exits 1) and the gate prints one
# line naming the host and guest Go versions. Unset (or empty: deliberate) = today's behaviour,
# byte-identical. The ci.yml step "Determinism gate, host built by Go 1.26" sets it to a
# go1.26.10 host: the trace depends on the guest binary, not the host toolchain
# (the plan document).
# PINGATE_HOST_WANT=<version>: the version the caller states the host build must stamp (ci.yml:
# the tarball's sha256 already fixes go1.26.10). Requires PINGATE_HOST_GO; a malformed value, or
# the knob without PINGATE_HOST_GO, exits 2; when set, the gate fails unless the built binary's
# buildinfo version equals it exactly, so a toolchain switch on either side cannot pass unnoticed.
# PINGATE_GUEST_GO=<path-to-go> and PINGATE_GUEST_MODFILE=<file>: the guest-toolchain knobs
# (the D3 legs, scripts/d3gate.sh). PINGATE_GUEST_GO builds only
# the guest, under GOTOOLCHAIN=local: a go line newer than that Go fails the build instead of
# fetching another toolchain, so the guest comes from that Go or not at all (a wasm binary
# carries no build info `go version` can read, so there is no stamp check as for the host).
# Its `env GOVERSION` (under GOTOOLCHAIN=local) must be a go<version> token and is printed;
# a toolchain that does not answer, or answers something else, exits 1.
# PINGATE_GUEST_MODFILE replaces targets/raft/modfiles/raft-4c8f61a.mod for that build (go
# reads <name>.sum next to it) and requires PINGATE_GUEST_GO (exit 2 otherwise). Both unset
# (or empty: deliberate) = today's guest build, byte-identical. A missing or non-executable
# PINGATE_GUEST_GO, or a PINGATE_GUEST_MODFILE that is not a file, exits 1 before any build.
# PINGATE_WANT_RC=0|1: the raftsim exit the gate requires (default 1, the CI pin). A guest from
# another compiler runs another schedule, and the go1.25 D3 leg's guest never reaches the #695
# violation (d3-pins.tsv's rc column); any other value exits 2.
# Run from anywhere; it builds in mangosim/ (the directory above this script).
set -u
mode=gate
want=
case ${1:-} in
  --measure) mode=measure; seed=${2:-} ;;
  *) seed=${1:-}; want=${2:-} ;;
esac
[ $# -eq 2 ] || { echo "usage: pingate.sh <seed> <want-sha256> | pingate.sh --measure <seed>"; exit 2; }
[[ "$seed" =~ ^[0-9]+$ ]] || { echo "usage: bad seed '$seed'"; exit 2; }
if [ "$mode" = gate ]; then
  [[ "$want" =~ ^[0-9a-f]{64}$ ]] || { echo "usage: bad want '$want' (want 64 hex digits)"; exit 2; }
fi
cd "$(dirname "$0")/.." || { echo "cannot cd to the module root"; exit 1; }
w=$(mktemp -d "${TMPDIR:-/tmp}/pingate.XXXXXX") || { echo "cannot make temp dir"; exit 1; }
trap 'rm -rf "$w"' EXIT
hostgo=${PINGATE_HOST_GO:-} # an empty value counts as unset: deliberate, see the header comment
if [ -n "$hostgo" ]; then
  # Fail closed before any build: a path that is missing or not executable would otherwise
  # surface only as a build failure, with no hint that PINGATE_HOST_GO is the cause.
  [ -x "$hostgo" ] || { echo "PINGATE_HOST_GO: '$hostgo' is missing or not executable"; exit 1; }
fi
hostwant=${PINGATE_HOST_WANT:-}
if [ -n "$hostwant" ]; then
  # Fail closed on a malformed expected version, and refuse it without PINGATE_HOST_GO (there
  # is no binary version to compare it against).
  [ -n "$hostgo" ] || { echo "usage: PINGATE_HOST_WANT needs PINGATE_HOST_GO"; exit 2; }
  [[ "$hostwant" =~ ^go[0-9][^[:space:]]*$ ]] || { echo "usage: bad PINGATE_HOST_WANT '$hostwant' (want a go<version> token)"; exit 2; }
fi
wantrc=${PINGATE_WANT_RC:-1}
[[ "$wantrc" =~ ^[01]$ ]] || { echo "usage: bad PINGATE_WANT_RC '$wantrc' (want 0 or 1)"; exit 2; }
guestgo=${PINGATE_GUEST_GO:-} guestmod=${PINGATE_GUEST_MODFILE:-} guesttok= # empty = unset, as for the host knob
if [ -n "$guestmod" ]; then
  [ -n "$guestgo" ] || { echo "usage: PINGATE_GUEST_MODFILE needs PINGATE_GUEST_GO"; exit 2; }
  [ -f "$guestmod" ] || { echo "PINGATE_GUEST_MODFILE: '$guestmod' is not a file"; exit 1; }
fi
if [ -n "$guestgo" ]; then
  [ -f "$guestgo" ] && [ -x "$guestgo" ] || { echo "PINGATE_GUEST_GO: '$guestgo' is missing or not executable"; exit 1; }
  guesttok=$(GOTOOLCHAIN=local "$guestgo" env GOVERSION) || { echo "PINGATE_GUEST_GO: '$guestgo' does not run (go env GOVERSION failed)"; exit 1; }
  [[ "$guesttok" =~ ^go[0-9][^[:space:][:cntrl:]]*$ ]] || { echo "PINGATE_GUEST_GO: cannot read the version from $(printf '%q' "$guesttok")"; exit 1; }
  echo "pingate guest go: $guesttok, modfile: ${guestmod:-targets/raft/modfiles/raft-4c8f61a.mod}"
  # Guest-toolchain leg: only the guest is built by the knob's toolchain, under GOTOOLCHAIN=local.
  GOOS=wasip1 GOARCH=wasm GOTOOLCHAIN=local "$guestgo" build -trimpath -buildvcs=false -modfile="${guestmod:-targets/raft/modfiles/raft-4c8f61a.mod}" -o "$w/guest.wasm" ./raftguest || { echo "build failed (guest)"; exit 1; }
else
  GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false -modfile=targets/raft/modfiles/raft-4c8f61a.mod -o "$w/guest.wasm" ./raftguest || { echo "build failed (guest)"; exit 1; }
fi
if [ -n "$hostgo" ]; then
  # Host-toolchain leg: only cmd/mangosim (the raftsim command's binary) is built by the knob's
  # toolchain, under GOTOOLCHAIN=local (so the module's toolchain line cannot make it fetch
  # another Go); the guest above is still built by the default go. The trace depends on the
  # guest binary, not the host toolchain, so the pin must hold under either.
  GOTOOLCHAIN=local "$hostgo" build -o "$w/mangosim" ./cmd/mangosim || { echo "build failed (raftsim)"; exit 1; }
else
  go build -o "$w/mangosim" ./cmd/mangosim || { echo "build failed (raftsim)"; exit 1; }
fi
[ -s "$w/guest.wasm" ] && [ -x "$w/mangosim" ] || { echo "binary missing after build"; exit 1; }
if [ -n "$hostgo" ]; then
  # The gate must prove the raftsim binary really came from the knob's toolchain. Both sides of
  # the comparison are queried under GOTOOLCHAIN=local: under the default auto a go1.26.x
  # toolchain whose module names a newer `toolchain` line reports and builds with that newer
  # version, so an unpinned side proves nothing (the ci.yml leg failed exactly this way:
  # `$hostgo version` printed go1.27.3 while the build stamped go1.26.10). `go version
  # <raftsim>` names the toolchain that built the binary; it must equal the local toolchain's
  # own version and, when PINGATE_HOST_WANT is set, that exact version too. Fail closed: a
  # mismatch, an unrunnable "$hostgo", a control character (a second line, a CR) in the output,
  # or a version line that cannot be parsed exits 1.
  hostline=$(GOTOOLCHAIN=local "$hostgo" version) || { echo "PINGATE_HOST_GO: '$hostgo' does not run (go version failed)"; exit 1; }
  [[ "$hostline" == *[[:cntrl:]]* ]] && { echo "PINGATE_HOST_GO: control character in '$hostgo' version output: '$hostline'"; exit 1; }
  # Anchored both ways: the line must start "go version ", the version token must be a
  # go<digits...> word, and what follows (the os/arch) must start with a non-space, so a
  # trailing space or a bare line tail cannot carry a token through.
  [[ "$hostline" =~ ^go\ version\ (go[0-9][^ ]*)( [^ ].*)?$ ]] || { echo "PINGATE_HOST_GO: cannot read the version from '$hostline'"; exit 1; }
  hosttok=${BASH_REMATCH[1]}
  binline=$(go version "$w/mangosim") || { echo "PINGATE_HOST_GO: 'go version' on the raftsim binary failed"; exit 1; }
  [[ "$binline" == *[[:cntrl:]]* ]] && { echo "PINGATE_HOST_GO: control character in 'go version' output: '$binline'"; exit 1; }
  # The binary line has two shapes (go1.27.3 reading a binary built by go1.26.10 prints the
  # short form, vm job go126-ci126c): "<path>: go version go1.26.10 linux/amd64" and
  # "<path>: go1.26.10". Take the text after the path's colon, drop the classic prefix if
  # present, and read the version token from the start of what is left, anchored: a token not
  # at the start (garbage before it) must not parse, and what follows must be a space and a
  # non-space (the os/arch), so a trailing space or a second line cannot carry a token through.
  binrest=${binline#*: }
  binrest=${binrest#go version }
  [[ "$binrest" =~ ^(go[0-9][^ ]*)( [^ ].*)?$ ]] || { echo "PINGATE_HOST_GO: cannot read the raftsim binary's version from '$binline'"; exit 1; }
  binver=${BASH_REMATCH[1]}
  [ "$binver" = "$hosttok" ] || { echo "PINGATE_HOST_GO: raftsim was built by $binver, want $hosttok"; exit 1; }
  if [ -n "$hostwant" ]; then
    [ "$binver" = "$hostwant" ] || { echo "PINGATE_HOST_GO: raftsim was built by $binver, want PINGATE_HOST_WANT $hostwant"; exit 1; }
  fi
  echo "pingate host go: $hosttok, guest go: ${guesttok:-$(go env GOVERSION)}"
fi
h=()
for i in 1 2; do
  rc=0
  "$w/mangosim" raftsim -wasm "$w/guest.wasm" -seed "$seed" -trace "$w/t$i.txt" > "$w/out$i.txt" 2>&1 || rc=$?
  tail -n 3 "$w/out$i.txt"
  if [ "$rc" -ne "$wantrc" ]; then echo "raftsim exit $rc, want exactly $wantrc$([ "$wantrc" = 1 ] && echo ' (#695 violations)')"; exit 1; fi
  first=
  IFS= read -r first < "$w/t$i.txt"
  [[ "$first" == "# mangosim-trace-header "* ]] || { echo "missing trace header"; exit 1; }
  tail -n +2 "$w/t$i.txt" > "$w/body$i"
  [ -s "$w/body$i" ] || { echo "empty trace body"; exit 1; }
  h[i]=$(sha256sum < "$w/body$i" | cut -d' ' -f1)
  echo "run $i body sha256: ${h[i]}"
done
[ "${h[1]}" = "${h[2]}" ] || { echo "NONDETERMINISM: same seed gave different traces: ${h[1]} vs ${h[2]}"; exit 1; }
if [ "$mode" = measure ]; then
  echo "MEASURED ${h[1]}"
  exit 0
fi
[ "${h[1]}" = "$want" ] || { echo "HASH MISMATCH: seed $seed got ${h[1]}, want $want"; exit 1; }
echo "determinism gate OK"
exit 0
