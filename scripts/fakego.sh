#!/usr/bin/env bash
# fakego.sh: shared test scaffolding for repin_test.sh and pingate_test.sh. Not a test
# itself; sourced, never executed. mkfake_go <dir> writes <dir>/go, a fake toolchain
# that answers exactly what repin.sh and pingate.sh ask of `go` (version, env
# GOVERSION, build) and refuses everything else (exit 3), so a change in either script
# shows up as a hard failure instead of silently calling the real toolchain. The host
# binary it builds (-o .../mangosim: pingate.sh runs `mangosim raftsim`) writes a deterministic
# fake trace (header line + one body line naming the seed), exits 1, and its body sha256
# is fakego_hash <seed>. It requires the leading `raftsim` word: without it (or with
# FAKE_RAFTSIM_NO_WORD=1, a mangosim without the raftsim row) it prints an unknown-command
# line and exits 2. The fake is stricter than the real mangosim, which answers "unknown
# command" only for a non-flag first word (cmd/mangosim/main.go) and runs its default kv
# mode for a flag-first call such as `mangosim -wasm ... -seed ...`. Toggles, all
# env vars: FAKE_GOVERSION (default go1.27.3, what ci.yml pins), FAKE_ENVREC (builds
# append "GOMAXPROCS=<v> GOFLAGS=<v>" to it, so a test can prove what the caller
# exported), FAKE_BUILD_FAIL=guest|raftsim|both (the output IS written and the build
# still exits 1: only the caller's own build-rc check catches it), FAKE_BUILD_SKIP=
# guest|raftsim|both (rc 0, that output not written: a build that "succeeds" with
# nothing to run), FAKE_RAFTSIM_RC (raftsim exit, default 1), FAKE_RAFTSIM_RC2 (the
# exit of raftsim's 2nd and later runs), FAKE_RAFTSIM_NO_HEADER, FAKE_RAFTSIM_EMPTY
# (no header / empty body), FAKE_RAFTSIM_NO_HEADER2 (no header on the 2nd and later
# runs; RC2, NO_HEADER2 and BAD_HEADER2 need FAKE_RAFTSIM_COUNT: the run number
# comes from it), FAKE_RAFTSIM_BAD_HEADER / FAKE_RAFTSIM_BAD_HEADER2 (the first
# line is "bogus first line" instead of the header, body kept: only the header
# check itself catches this shape),
# FAKE_RAFTSIM_FLIP (a counter file: each run appends and increments it, so
# consecutive runs disagree -> NONDETERMINISM), FAKE_RAFTSIM_COUNT (a counter file:
# every invocation writes its number into it, so a test can assert how often raftsim
# ran), FAKE_NO_BUILDINFO=1 (the raftsim is built WITHOUT the "# builtby <version>"
# stamp the fake otherwise writes into it, the way a real build stamps the
# toolchain's version into the binary; `go version <file>` then answers
# "<file>: go version unknown linux/amd64", so a caller's version check fails closed).
# `go version <file>` (pingate.sh's PINGATE_HOST_GO check) answers with the version
# stamped into the file, not with FAKE_GOVERSION: the binary's version and the
# toolchain's are independent facts and the mismatch case needs both.
# FAKE_BINVER_RAW (set, possibly empty): `go version <file>` prints "<file>: <raw>"
# verbatim instead of the stamped-version shapes. The malformed binary-line rows of
# pingate_test.sh need a line the parser must refuse that still carries the right go
# token, so an unanchored version regex would accept it.
# The guest-toolchain model (scripts/d3gate.sh, PINGATE_GUEST_GO): a guest build
# (-o *.wasm) stamps "# builtby <version>" into the wasm, and the fake raftsim reads the
# stamp of its -wasm file (the real gate cannot read a wasm stamp; only the trace sees it): a guest built by any
# version but go1.27.3 adds " guest=<version>" to the body, so each leg has its own hash
# (fakego_hash <seed> [<guest version>]). A build with -modfile=<file> reads that file's
# `go` line: under GOTOOLCHAIN=local a line newer than the toolchain fails the build
# ("requires go >= ..."), as the real go does; under any other GOTOOLCHAIN the build
# switches to the line's version (the stamp carries it), the way auto fetches a newer Go.
# `go mod edit -go=<v> <file>` rewrites the file's go line (the lowering d3gate does;
# FAKE_MODEDIT_NOOP=1: leave the go line alone; FAKE_MODEDIT_DROP=1: then delete every go
# line; FAKE_MODEDIT_EXTRA=<v>: then append a second line "go <v>"; each exits 0, so only
# d3gate's go-line check sees the shape). FAKE_GUEST_FLIP=<counter file> on a guest
# build marks that guest: the raftsim running it appends a per-run counter to the body, so
# only that leg is nondeterministic. FAKE_GUEST_EPOCH=<counter file>: each guest build
# stamps the next number and the body carries it, so separate builds disagree while the
# two runs of one build agree (what d3gate.sh --measure's 5-way comparison must catch);
# with FAKE_GUEST_EPOCH_ONLY=<k> only the k-th build carries its number (one measurement
# alone differs).
# mkleg_go <dir> <version> [<VAR=value>...]: a leg toolchain (go/bin/go under <dir>) whose
# version (and the given toggles) are baked in, delegating to the main fake at $FAKE_GO.
# mkhost_go <dir> <version> [<toolchainver>]: a second toolchain for the PINGATE_HOST_GO
# tests (below).
# No real Go ever runs: every test must first check that `command -v go` resolves to
# the fake and refuse to run otherwise.

mkfake_go() { # <dir>: write <dir>/go, the fake toolchain
  local dir=$1
  mkdir -p "$dir"
  cat >"$dir/go" <<'FAKEGO'
#!/usr/bin/env bash
set -u
case ${1:-} in
  version)
    if [ -n "${2:-}" ]; then
      # `go version <binary>`: the toolchain that built it, from the stamp the fake's
      # build wrote into the file (FAKE_GOVERSION is the toolchain's own version, a
      # different fact). A file with no stamp answers "go version unknown" with rc 0,
      # as the real go does for a binary without build info. FAKE_BINVER_RAW (set,
      # possibly empty) replaces the whole answer after "<path>: " verbatim.
      [ -f "$2" ] || exit 3
      if [ -n "${FAKE_BINVER_RAW+x}" ]; then
        echo "$2: $FAKE_BINVER_RAW"
        exit 0
      fi
      builtby=$(/usr/bin/grep -m1 '^# builtby ' "$2" 2>/dev/null) || builtby=
      case ${builtby:-} in
        '# builtby 'go[0-9]*)
          # FAKE_VER_SHORT=1 prints the short shape "<path>: <version>" (go1.27.3 reading a
          # binary built by go1.26.10 prints that, vm job go126-ci126c); the default prints
          # the classic "<path>: go version <version> linux/amd64"
          if [ "${FAKE_VER_SHORT:-}" = 1 ]; then
            echo "$2: ${builtby#'# builtby '}"
          else
            echo "$2: go version ${builtby#'# builtby '} linux/amd64"
          fi ;;
        *) echo "$2: go version unknown linux/amd64" ;;
      esac
    else
      echo "go version ${FAKE_GOVERSION:-go1.27.3} linux/amd64"
    fi ;;
  env)
    [ "${2:-}" = GOVERSION ] || exit 3
    echo "${FAKE_GOVERSION:-go1.27.3}" ;;
  mod)
    # `go mod edit -go=<v> <file>`: rewrite the file's go line (nothing else is modelled)
    [ "${2:-}" = edit ] || exit 3
    case ${3:-} in -go=[0-9]*) ;; *) exit 3 ;; esac
    [ -f "${4:-}" ] && [ $# -eq 4 ] || exit 3
    [ "${FAKE_MODEDIT_NOOP:-}" = 1 ] || /usr/bin/sed -i -E "s/^go [0-9][^ ]*$/go ${3#-go=}/" "$4" || exit 1
    [ "${FAKE_MODEDIT_DROP:-}" != 1 ] || /usr/bin/sed -i '/^go /d' "$4" || exit 1
    [ -z "${FAKE_MODEDIT_EXTRA:-}" ] || printf 'go %s\n' "$FAKE_MODEDIT_EXTRA" >>"$4" || exit 1
    exit 0 ;;
  build)
    [ -n "${FAKE_ENVREC:-}" ] && printf 'GOMAXPROCS=%s GOFLAGS=%s\n' "${GOMAXPROCS:-}" "${GOFLAGS:-}" >>"$FAKE_ENVREC"
    out= modfile=
    while [ $# -gt 0 ]; do
      case $1 in
        -o) out=$2; shift 2 ;;
        -modfile=*) modfile=${1#-modfile=}; shift ;;
        *) shift ;;
      esac
    done
    [ -n "$out" ] || exit 3
    if [ -n "$modfile" ]; then
      # the go line decides: newer than this toolchain fails under local, switches otherwise
      need=$(/usr/bin/sed -n -E 's/^go ([0-9][^ ]*)$/\1/p' "$modfile" 2>/dev/null | head -n 1)
      [ -n "$need" ] || { echo "go: errors parsing $modfile" >&2; exit 1; }
      have=${FAKE_GOVERSION:-go1.27.3}
      have=${have#go}
      if [ "$need" != "$have" ] && [ "$(printf '%s\n%s\n' "$need" "$have" | sort -V | tail -n 1)" = "$need" ]; then
        if [ "${GOTOOLCHAIN:-}" = local ]; then
          echo "go: $modfile requires go >= $need (running go $have; GOTOOLCHAIN=local)" >&2
          exit 1
        fi
        FAKE_GOVERSION=go$need
      fi
    fi
    kind=
    case $out in
      # The host binary is mangosim (pingate.sh builds cmd/mangosim and runs `mangosim raftsim`); an
      # -o .../raftsim build (the old wrapper name) has no caller left and exits 3.
      *mangosim) kind=raftsim ;;
      *.wasm) kind=guest ;;
      *) exit 3 ;;
    esac
    case ${FAKE_BUILD_SKIP:-} in "$kind" | both) exit 0 ;; esac
    if [ "$kind" = raftsim ]; then
      # The shebang first, then the "# builtby" stamp (after it: a comment above the
      # shebang would stop the kernel from honoring the shebang), then the body.
      { printf '#!/usr/bin/env bash\n'
        [ "${FAKE_NO_BUILDINFO:-}" = 1 ] || printf '# builtby %s\n' "${FAKE_GOVERSION:-go1.27.3}"
        cat <<'RAFTSIM'
set -u
# The fake models mangosim, whose raftsim command lives behind the leading word: an invocation
# without it fails here (exit 2), stricter than the real mangosim (which runs its default kv mode
# for a flag-first call), so a caller that lost the word cannot pass silently. FAKE_RAFTSIM_NO_WORD=1 models a mangosim without the raftsim
# row at all: the word is not implemented, the same unknown-command shape and exit.
if [ -n "${FAKE_RAFTSIM_NO_WORD:-}" ] || [ "${1:-}" != raftsim ]; then
  echo "mangosim: unknown command \"${1:-}\"" >&2
  exit 2
fi
shift
seed= trace= wasm=
while [ $# -gt 0 ]; do
  case $1 in
    -wasm) wasm=$2; shift 2 ;;
    -seed) seed=$2; shift 2 ;;
    -trace) trace=$2; shift 2 ;;
    *) shift ;;
  esac
done
[ -n "$trace" ] || exit 3
n=1
if [ -n "${FAKE_RAFTSIM_COUNT:-}" ]; then
  n=$(( $(cat "$FAKE_RAFTSIM_COUNT" 2>/dev/null || echo 0) + 1 ))
  echo "$n" >"$FAKE_RAFTSIM_COUNT"
fi
rc=${FAKE_RAFTSIM_RC:-1}
if [ -n "${FAKE_RAFTSIM_RC2:-}" ] && [ "$n" -ge 2 ]; then rc=$FAKE_RAFTSIM_RC2; fi
hdr="# mangosim-trace-header fake"
if [ -n "${FAKE_RAFTSIM_NO_HEADER:-}" ] || { [ -n "${FAKE_RAFTSIM_NO_HEADER2:-}" ] && [ "$n" -ge 2 ]; }; then hdr=; fi
if [ -n "${FAKE_RAFTSIM_BAD_HEADER:-}" ] || { [ -n "${FAKE_RAFTSIM_BAD_HEADER2:-}" ] && [ "$n" -ge 2 ]; }; then hdr="bogus first line"; fi
{
  [ -n "$hdr" ] && echo "$hdr"
  if [ -z "${FAKE_RAFTSIM_EMPTY:-}" ]; then
    # the guest's compiler shapes the trace: a guest stamped by another Go than go1.27.3
    # names it in the body (fakego_hash <seed> <version>)
    gv=$(/usr/bin/sed -n 's/^# builtby //p' "$wasm" 2>/dev/null | head -n 1)
    if [ -n "$gv" ] && [ "$gv" != go1.27.3 ]; then
      printf 'body seed=%s guest=%s constant\n' "$seed" "$gv"
    else
      printf 'body seed=%s constant\n' "$seed"
    fi
  fi
  ep=$(/usr/bin/sed -n 's/^# epoch //p' "$wasm" 2>/dev/null | head -n 1)
  [ -z "$ep" ] || echo "epoch $ep"
  flip=${FAKE_RAFTSIM_FLIP:-}
  [ -n "$flip" ] || flip=$(/usr/bin/sed -n 's/^# flip //p' "$wasm" 2>/dev/null | head -n 1)
  if [ -n "$flip" ]; then
    m=$(cat "$flip" 2>/dev/null || echo 0)
    m=$((m + 1))
    echo "$m" >"$flip"
    echo "flip run $m"
  fi
} >"$trace"
echo "fake raftsim: wrote $trace (seed $seed)"
exit "$rc"
RAFTSIM
      } >"$out"
      chmod +x "$out"
    else
      { printf 'fake wasm\n'
        printf '# builtby %s\n' "${FAKE_GOVERSION:-go1.27.3}"
        [ -z "${FAKE_GUEST_FLIP:-}" ] || printf '# flip %s\n' "$FAKE_GUEST_FLIP"
        if [ -n "${FAKE_GUEST_EPOCH:-}" ]; then
          e=$(( $(cat "$FAKE_GUEST_EPOCH" 2>/dev/null || echo 0) + 1 ))
          echo "$e" >"$FAKE_GUEST_EPOCH"
          [ -n "${FAKE_GUEST_EPOCH_ONLY:-}" ] && [ "$e" != "$FAKE_GUEST_EPOCH_ONLY" ] || printf '# epoch %s\n' "$e"
        fi
      } >"$out"
    fi
    case ${FAKE_BUILD_FAIL:-} in "$kind" | both)
      echo "fake go: build failed ($kind) as asked" >&2
      exit 1 ;;
    esac ;;
  *)
    exit 3 ;;
esac
FAKEGO
  chmod +x "$dir/go"
}

fakego_hash() { # <seed> [<guest version>]: the body sha256 the fake raftsim writes for this
  # seed, with a guest built by that version (default go1.27.3, the CI pin's toolchain)
  if [ -n "${2:-}" ] && [ "$2" != go1.27.3 ]; then
    printf 'body seed=%s guest=%s constant\n' "$1" "$2" | sha256sum | cut -d' ' -f1
  else
    printf 'body seed=%s constant\n' "$1" | sha256sum | cut -d' ' -f1
  fi
}

mkleg_go() { # <dir> <version> [<VAR=value>...]: <dir>/go/bin/go, a leg toolchain for
  # d3gate_test.sh whose version (and toggles) are baked in (never read from the caller's
  # FAKE_GOVERSION) and which delegates every command to the main fake at $FAKE_GO; plus the
  # go/src/runtime/runtime.go file a real tarball carries. Tar <dir> to get a fake tarball.
  local dir=$1 ver=$2
  shift 2
  local extra="$*"
  mkdir -p "$dir/go/bin" "$dir/go/src/runtime"
  printf 'package runtime\n' >"$dir/go/src/runtime/runtime.go"
  cat >"$dir/go/bin/go" <<FAKELEG
#!/usr/bin/env bash
$extra FAKE_GOVERSION=$ver exec "\${FAKE_GO:?FAKE_GO must name the main fake go}" "\$@"
FAKELEG
  chmod +x "$dir/go/bin/go"
}

mkhost_go() { # <dir> <version> [<toolchainver>]: a second toolchain for pingate.sh's
  # PINGATE_HOST_GO tests. Its version facts are baked in here -- never read from the
  # environment, so they can disagree with the main fake's FAKE_GOVERSION and a mismatch is
  # testable. With no <toolchainver>, `version` always prints <version> (the model the older
  # tests pin: a toolchain with no newer `toolchain` line, so GOTOOLCHAIN never switches it).
  # With <toolchainver>, the stub models a go1.26.x install whose module's `toolchain` line
  # names a newer Go -- the ci.yml Go 1.26 leg's situation: under GOTOOLCHAIN=local it reports
  # and builds with its own <version>; under anything else (auto, unset -- what CI's runner and
  # the VM's default give) it reports and builds with <toolchainver>, the version the toolchain
  # line selects. Its `build` appends its argv to FAKE_HOSTREC (one line per build: a test
  # counts the lines to catch the guest built by the knob, or the raftsim not built by it) and
  # then delegates to the main fake at $FAKE_GO with FAKE_GOVERSION set to the version it built
  # with, so the "# builtby" stamp in the built raftsim follows the switch exactly as a real
  # toolchain's would. FAKE_HOST_VER_RAW (set, possibly empty): `version` prints it verbatim
  # instead of the modelled line (the malformed host-version rows: a line the parser must
  # refuse that still carries the right go token, so an unanchored regex would accept it).
  # Anything else exits 3.
  local dir=$1 ver=$2 tcver=${3:-}
  mkdir -p "$dir"
  cat >"$dir/go" <<FAKEHOST
#!/usr/bin/env bash
set -u
pickver() { # the version this invocation reports or builds with: the modelled switch
  if [ -n "$tcver" ] && [ "\${GOTOOLCHAIN:-}" != local ]; then echo "$tcver"; else echo "$ver"; fi
}
case \${1:-} in
  version)
    if [ -n "\${FAKE_HOST_VER_RAW+x}" ]; then printf '%s\n' "\$FAKE_HOST_VER_RAW"; exit 0; fi
    echo "go version \$(pickver) linux/amd64" ;;
  build)
    [ -n "\${FAKE_HOSTREC:-}" ] && printf '%s\n' "\$*" >>"\$FAKE_HOSTREC"
    if [ -n "$tcver" ]; then
      # the switch model: the binary is stamped with the version that built it
      FAKE_GOVERSION="\$(pickver)" exec "\${FAKE_GO:?FAKE_GO must name the main fake go}" "\$@"
    fi
    # no toolchain line modelled: delegate plainly, so the binary carries the main
    # fake's own version and "the knob's version does not match the binary" stays
    # exactly the mismatch case
    exec "\${FAKE_GO:?FAKE_GO must name the main fake go}" "\$@" ;;
  *)
    exit 3 ;;
esac
FAKEHOST
  chmod +x "$dir/go"
}

fakego_is_on_path() { # <bindir>: true only if command -v go finds <bindir>/go (else a
  # real go would run; the caller must refuse to test)
  local dir=$1
  [ -x "$dir/go" ] || return 1
  PATH="$dir:$PATH" command -v go 2>/dev/null | grep -qxF "$dir/go"
}
