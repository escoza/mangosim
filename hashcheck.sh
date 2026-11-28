#!/usr/bin/env bash
# Determinism check for host changes: per-seed trace hashes of this tree must
# be cmp-equal to those of a baseline git ref. Usage: ./hashcheck.sh <ref>
# (the ref is required: there is no default, and a wrong base, such as the
# branch's own parent, makes the check vacuous). On the compute boxes run it as
# the batch runner hashcheck <name> <rev> <origin/main sha>. Guests are built once, from this
# tree, with -trimpath and run under both hosts. The baseline host predates
# -hashes, so it runs one process per seed and its hash is parsed from stdout.
# P=N caps the parallel baseline processes (default nproc). J=N sets the
# sweep workers (default 12). STD=1 builds the guests of each tree with
# that tree's `mangosim build -o` (its default -std overlay sets) instead.
# SCHED=N is the sched lane's seed count (default 20, 0 skips it): a kv guest
# built with the opt-in sched set, run in -schedmode fifo (Go's own run-queue
# order), must hash equal to the baseline's kv guest. Like is compared with
# like: the sched guest has the baseline guest's sets plus sched, so -std
# sched in plain mode and this tree's default -std plus sched with STD=1.
# (A sched guest with the syscall set against a plain baseline would differ
# in errno text, which the syscall set makes Linux's, on every run.)
#
# Vacuity floor: every sweep of this tree must clear a floor of 1 event per
# seed before the cmps. A guest that dies at init emits no events, and its
# near-empty trace hashes the same on both sides of a cmp, so an unfloored
# check passes on such a run (the STD=1 GOFIPS140 crash). The floor counts
# the seeds from existing output - single-run events= probes for the mangosim
# lanes (kv-j12, sched-fifo, sched-rand) - this tree only; the baseline is
# not floored and is guarded by valid() instead. The raft lanes need no
# floor of their own: raftsim's sweep exits 2 on any errored or vacuous
# seed, which set -euo pipefail turns into this script's failure at the
# mangosim raftsim line, before any cmp. See the floor block below the sweeps.
#
# Baseline cache. The baseline side (archive of ref, base host builds, the
# one-process-per-seed kv 1-300 and raft 1-60 sweeps) is the same for every
# tree checked against the same ref, so its two result files (base-kv and
# base-raft, "seed sha" lines) are cached in
# ${HASHCHECK_CACHE:-$HOME/.cache/mangosim-hashcheck}/<key>/ with a manifest.
# The key is the sha256 of every baseline input: the ref's full commit SHA,
# the mode (STD, SCHED, the seed counts), the toolchain and build env, this
# script's own sha256 and, without STD=1, the sha256 of the two guests built
# from this tree (the baseline host runs them). The toolchain and env part is
# `go version` plus the whole of `go env -json` (minus path-only and cache
# vars, see keyenv) plus GODEBUG, GOTOOLCHAIN and GOWORK from the
# environment, all evaluated in the extracted base module's directory with
# the env that builds the base host and guests. So a toolchain switch from
# the base go.mod is seen, and a new go env var is in the key until it is
# listed as excluded. Only the baseline's own outputs are stored, never this
# tree's results. A hit prints "hashcheck: base <sha12> from cache". A miss
# computes as before and publishes the entry atomically: a temp dir in the
# cache root, then a rename; a concurrent run that loses the rename drops
# its copy. A baseline with a missing seed or a malformed line is never
# cached. The newest 20 entries are kept (HASHCHECK_KEEP). A corrupt or
# mismatched entry is reported on stderr and replaced by the recomputed
# baseline. HASHCHECK_NOCACHE=1 recomputes and replaces the entry; if the
# recomputed baseline DIFFERS from an intact entry the run fails (exit 1) and
# the entry is left alone: either the cache was wrong or the baseline is
# nondeterministic, and earlier passes are suspect. An unwritable cache dir is
# reported on stderr and the run goes on uncached.
# HASHCHECK_KEYONLY=1 prints the cache key and exits before any run (with
# STD=1 it builds nothing); hashcheck-cachetest.sh uses it.
# On the build box the shared cache is a per-user directory under the cache root; it is
# build-box-local and nothing else reads it.
set -euo pipefail
if [ $# -ne 1 ] || [ -z "$1" ]; then
  echo "usage: hashcheck.sh <ref>   (the baseline ref is required, for example origin/main)" >&2
  exit 2
fi
ref=$1
here=$(cd "$(dirname "$0")" && pwd)
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
cd "$here"
top=$(git rev-parse --show-toplevel)
refsha=$(git -C "$top" rev-parse --verify --quiet "$ref^{commit}") || {
  echo "hashcheck: cannot resolve $ref to a commit" >&2
  exit 2
}
nkv=300 nraft=60
gb() { GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false "$@"; }

# baseextract REF OUT: extract REF's copy of this module (run from the module's directory in a git
# checkout) under OUT/basetree and print the module's root there. The module's path in the checkout is
# read from git (--show-prefix), never spelled: a subdirectory in a checkout that holds more than the
# module, empty when the module is the repo root (the export's layout). Kept identical to
# hashcheck-fastpath.sh's (hashcheck-basetest.sh extracts both and runs them in both layouts).
baseextract() {
  local rel top
  rel=$(git rev-parse --show-prefix) && top=$(git rev-parse --show-toplevel) || return 1
  mkdir "$2/basetree" || return 1
  git -C "$top" archive "$1" ${rel:+"$rel"} | tar -x -C "$2/basetree" || return 1
  printf '%s\n' "$2/basetree${rel:+/${rel%/}}"
}

# keyenv dir: key material for the toolchain and build env, as `go` sees it
# in dir. Everything `go env -json` prints is included except the vars below.
# Each is excluded because it holds only a path, a cache or telemetry setting,
# or per-run noise, and cannot change what a build produces:
#   GOCACHE GOMODCACHE GOPATH GOBIN GOTMPDIR  cache, scratch and install paths
#   GOENV GOTELEMETRY GOTELEMETRYDIR GOCACHEPROG  config path, telemetry, cache backend
#   GOMOD      path of go.mod (differs for every extraction)
#   GOTOOLDIR  derived from GOROOT, which stays in the key
#   GOGCCFLAGS embeds a random /tmp/go-build<N> dir; what it derives from
#              (CC, CGO_*, GOARCH, ...) stays in the key
# GODEBUG, GOTOOLCHAIN and GOWORK are added again from the process env: go
# env shows GOWORK as a path, and the raw values are what a child go sees.
# go env prints the arch-specific vars (GOAMD64, GOWASM, ...) only for the
# GOOS/GOARCH it is asked about, so the env is listed twice: once for the
# host (the base host build) and once for wasip1/wasm (the guest builds).
keyenv() {
  local d=$1 j v pfx
  for pfx in goenv goenvwasm; do
    if [ $pfx = goenv ]; then
      j=$(cd "$d" && go env -json) || return 1
    else
      j=$(cd "$d" && GOOS=wasip1 GOARCH=wasm go env -json) || return 1
    fi
    case $j in *'"GOVERSION"'*) ;; *)
      echo "hashcheck: go env -json gave no GOVERSION" >&2
      return 1
      ;;
    esac
    [ $pfx = goenv ] && { v=$(cd "$d" && go version) || return 1; echo "goversion $v"; }
    printf '%s\n' "$j" |
      grep -Ev '^[[:space:]]*"(GOCACHE|GOMODCACHE|GOPATH|GOBIN|GOTMPDIR|GOENV|GOTELEMETRY|GOTELEMETRYDIR|GOCACHEPROG|GOMOD|GOTOOLDIR|GOGCCFLAGS)":' |
      sed "s/^[[:space:]]*/$pfx /"
  done
  echo "env GODEBUG=${GODEBUG-<unset>}"
  echo "env GOTOOLCHAIN=${GOTOOLCHAIN-<unset>}"
  echo "env GOWORK=${GOWORK-<unset>}"
  env | grep '^MANGOSIM_' | sort | sed 's/^/env /' || true
}

# Cache key material: one "name value" line per baseline input. The base
# module is extracted first because the env is evaluated in its dir.
basedir=$(baseextract "$refsha" "$out") # the base module's root in the extraction
{
  echo "ref $refsha"
  echo "std ${STD:-}"
  echo "sched ${SCHED:-20}"
  echo "seeds kv=$nkv raft=$nraft"
  keyenv "$basedir"
  echo "script $(sha256sum "$here/hashcheck.sh" | cut -d' ' -f1)"
} >"$out/key"
if [ "${STD:-}" != 1 ]; then
  # The baseline host runs the guests built from this tree.
  gb -o "$out/guest.wasm" ./guest
  gb -modfile=targets/raft/modfiles/raft-4c8f61a.mod -o "$out/raft.wasm" ./raftguest
  {
    echo "guest $(sha256sum "$out/guest.wasm" | cut -d' ' -f1)"
    echo "raftguest $(sha256sum "$out/raft.wasm" | cut -d' ' -f1)"
  } >>"$out/key"
fi
key=$(sha256sum "$out/key" | cut -d' ' -f1)
if [ "${HASHCHECK_KEYONLY:-}" = 1 ]; then
  echo "hashcheck: cache key $key"
  exit 0
fi
cache=${HASHCHECK_CACHE:-$HOME/.cache/mangosim-hashcheck}
entry=$cache/$key

go build -o "$out/mangosim" ./cmd/mangosim
if [ "${STD:-}" = 1 ]; then
  # STD=1: each tree builds its own guests with `mangosim build -o` and its
  # default -std (X8: the default gained the syscall set), so the check
  # covers the default standard-library overlay, not only the host.
  "$out/mangosim" build -o "$out/guest.wasm" ./guest
  "$out/mangosim" build -o "$out/raft.wasm" -modfile=targets/raft/modfiles/raft-4c8f61a.mod ./raftguest
fi

baseform() { # dir tag: print "old" when the tree's base host is the cmd/raftsim wrapper,
             # "new" when it is mangosim raftsim; a tree with NEITHER fails closed (rc 1).
             # The witnesses are files, probed in the base tree itself: cmd/raftsim/main.go
             # is the old wrapper (gone at step 16's PR-4), internal/raftcmd/raftcmd.go is
             # the body PR-1 moved there and cmd/mangosim's raftsim row calls, so its presence
             # is what "mangosim raftsim" needs. Until PR-4 both exist and old wins (the same
             # body either way). No silent fallback: neither witness is an error, not "new".
  if [ -f "$1/cmd/raftsim/main.go" ]; then
    echo old
  elif [ -f "$1/internal/raftcmd/raftcmd.go" ]; then
    echo new
  else
    echo "$2: base tree has neither cmd/raftsim/main.go nor internal/raftcmd/raftcmd.go (the mangosim raftsim command); no base host" >&2
    return 1
  fi
}
valid() { # file n: exactly seeds 1..n in order, each with a 64-hex sha
  [ -s "$1" ] || return 1
  [ "$(cut -d' ' -f1 "$1" | tr '\n' ' ')" = "$(seq 1 "$2" | tr '\n' ' ')" ] || return 1
  ! grep -Eqv '^[0-9]+ [0-9a-f]{64}$' "$1"
}
load() { # dir: copy a complete, intact entry into $out/cached-*
  [ -f "$1/manifest" ] || return 1
  cp "$1/base-kv" "$out/cached-kv" 2>/dev/null || return 1
  cp "$1/base-raft" "$out/cached-raft" 2>/dev/null || return 1
  cp "$1/manifest" "$out/cached-manifest" 2>/dev/null || return 1
  # The key material must match line for line (no hash collision trust).
  cmp -s <(sed '/^---$/,$d' "$out/cached-manifest") "$out/key" || return 1
  [ "$(sed -n '/^---$/,$p' "$out/cached-manifest" | sed 1d)" = \
    "$(cd "$out" && sha256sum cached-kv cached-raft | sed 's/cached-kv$/base-kv/; s/cached-raft$/base-raft/')" ] || return 1
  valid "$out/cached-kv" $nkv && valid "$out/cached-raft" $nraft
}
publish() { # replace: store $out/base-{kv,raft} as $entry; replace=1 swaps an existing entry
  local replace=$1 tmp old
  if ! { mkdir -p "$cache" 2>/dev/null && tmp=$(mktemp -d "$cache/.tmp.XXXXXX" 2>/dev/null); }; then
    echo "hashcheck: cache dir $cache is not writable; baseline not cached" >&2
    return 0
  fi
  cp "$out/base-kv" "$out/base-raft" "$tmp/"
  { cat "$out/key"; echo ---; (cd "$tmp" && sha256sum base-kv base-raft); } >"$tmp/manifest"
  if [ "$replace" = 1 ] && [ -d "$entry" ]; then
    # Move the old entry aside first (rename is atomic for readers). A stale
    # .old.$$ (pid reuse after a kill) is cleared so it cannot block this.
    old=$cache/.old.$$
    rm -rf "$old"
    mv -T "$entry" "$old" 2>/dev/null || echo "hashcheck: could not move $entry aside" >&2
    rm -rf "$old"
  fi
  # mv -T onto an existing non-empty entry fails: a concurrent run won.
  if ! mv -T "$tmp" "$entry" 2>/dev/null; then
    rm -rf "$tmp"
    [ "$replace" != 1 ] || [ ! -d "$entry" ] || echo "hashcheck: could not replace $entry" >&2
  fi
}
prune() { # keep the newest ${HASHCHECK_KEEP:-20} entries; drop temp dirs of killed runs after an hour
  find "$cache" -mindepth 1 -maxdepth 1 -name '.*' -mmin +60 -exec rm -rf {} + 2>/dev/null || true
  find "$cache" -mindepth 1 -maxdepth 1 -type d ! -name '.*' -printf '%T@ %p\0' 2>/dev/null |
    sort -z -rn | tail -z -n +$((${HASHCHECK_KEEP:-20} + 1)) | cut -z -d' ' -f2- |
    xargs -0 -r rm -rf || true
}
hit= replace=
if [ "${HASHCHECK_NOCACHE:-}" != 1 ]; then
  if load "$entry"; then
    hit=1
    mv "$out/cached-kv" "$out/base-kv"
    mv "$out/cached-raft" "$out/base-raft"
    touch "$entry" 2>/dev/null || true # newest-first pruning order
    echo "hashcheck: base ${refsha:0:12} from cache ($entry)"
  elif [ -d "$entry" ]; then
    echo "hashcheck: cache entry $entry is corrupt or does not match its key; recomputing and replacing it" >&2
    replace=1
  fi
elif [ -d "$entry" ]; then
  replace=1
fi

if [ -z "$hit" ]; then
  form=$(baseform "$basedir" hashcheck) || exit 1
  (cd "$basedir" && go build -o "$out/base-mangosim" ./cmd/mangosim)
  if [ "$form" = old ]; then
    (cd "$basedir" && go build -o "$out/base-raftsim" ./cmd/raftsim)
    basehost=$out/base-raftsim
  else
    basehost="$out/base-mangosim raftsim" # split by base()'s sh -c
  fi
  echo "hashcheck: base form $form (base raft host: ${basehost##*/})"
  base() { # bin wasm n -> "seed sha" lines; bin may carry the raftsim word
    seq 1 "$3" | xargs -P "${P:-$(nproc)}" -I{} sh -c "$1 -wasm $2 -seed {} | head -1" |
      sed -E 's/^seed=([0-9]+) trace_sha256=([0-9a-f]+).*/\1 \2/' | sort -n
  }
  bkv=$out/guest.wasm braft=$out/raft.wasm
  if [ "${STD:-}" = 1 ]; then
    # The base modfile lives at targets/raft/modfiles/ since step 16's PR-3,
    # and every base this script can run against is at or after it (the
    # root-level fallback went with step 16's PR-4). A base without the
    # modfile fails the base build: a missing pin is an error, never a skip.
    bmod=targets/raft/modfiles/raft-4c8f61a.mod
    (cd "$basedir" && "$out/base-mangosim" build -o "$out/base-guest.wasm" ./guest &&
      "$out/base-mangosim" build -o "$out/base-raft.wasm" -modfile="$bmod" ./raftguest)
    bkv=$out/base-guest.wasm braft=$out/base-raft.wasm
  fi
  base "$out/base-mangosim" "$bkv" $nkv >"$out/base-kv"
  base "$basehost" "$braft" $nraft >"$out/base-raft"
  echo "hashcheck: base ${refsha:0:12} computed (cache key ${key:0:12})"
  if [ "${HASHCHECK_NOCACHE:-}" = 1 ] && [ -d "$entry" ]; then
    if ! load "$entry"; then
      echo "hashcheck: cache entry $entry is corrupt or does not match its key; replacing it" >&2
    elif cmp -s "$out/cached-kv" "$out/base-kv" && cmp -s "$out/cached-raft" "$out/base-raft"; then
      echo "hashcheck: recomputed base equals the cached entry"
    else
      echo "hashcheck: recomputed base DIFFERS from the intact cached entry $entry; the cache was wrong or the baseline is nondeterministic. Entry left in place (remove it to reset)." >&2
      exit 1
    fi
  fi
  # Publish only a well-formed baseline: a failed base process leaves a
  # malformed line or a missing seed, and must not be cached.
  if valid "$out/base-kv" $nkv && valid "$out/base-raft" $nraft; then
    publish "$replace"
    prune
  else
    echo "hashcheck: baseline is malformed (a base process failed); not cached" >&2
  fi
fi
head -12 "$out/base-raft" >"$out/base-raft-12"

# Vacuity floor. A guest that dies at init emits no events; both sides of a
# cmp then describe the same near-empty traces and, without a floor, the
# check passes without the guest ever having run (the STD=1 GOFIPS140 crash:
# every guest at events=0). The sweeps' -hashes files carry no size, so the
# floor counts the seeds of this tree's runs from other existing output, per
# seed, before any cmp: one single-run probe per seed of the kv-j12 and the
# sched lanes, the same binary and flags the sweep runs, and the events=
# count of its first line. The probe's run is the sweep's run for that seed
# (same guest, flags and seed); that they agree is the determinism the cmps
# assert for every seed anyway. The probes share a -cache compile dir, so
# the guest compiles once, not per probe.
# The raft lanes are not floored: raftsim's own gate covers them. A raft
# seed whose guest produced nothing is vacuous or errored, and raftsim's
# sweep exits 2 when any seed is ("nerr := len(errored) + len(vacuous)" and
# the exit it guards, internal/raftcmd/raftcmd.go:428,438: "errored or vacuous
# seeds have no verdict: the sweep is not a pass"), which fails this script
# at the raftsim line, before any cmp - fail closed, without a per-seed
# counter here. (A raft floor could not read trace-line counts anyway: a
# raftsim -traces file holds trace lines, not events, and a guest dead at
# init still leaves host-written lines - the kv crash leaves 7 - so a
# line-count floor cannot fire on exactly that crash.)
# The floor is 1: a seed below it fails its lane with exit 1. Measured
# minimum on origin/main (e520c30e, 2026-11-16, single-run probes, min per
# seed): kv 1-300 117 events (166 trace lines), sched guest 1-20 119 events
# (170 lines); 1 is far below 1/10 of every floored lane's minimum, so it
# cannot fire unless a guest produced no events at all. Not overridable:
# every real run sits two orders of magnitude above 1, so there is nothing
# to tune, a raisable knob has no user, and a lowerable one would re-open
# the vacuous pass the floor closes. The baseline side is not floored;
# valid() and the cmps guard it as before. A seed with no count - a probe
# whose first line does not parse - is a failure, not a skip.
floor=1
pcache=$(mktemp -d "$out/probe-cache.XXXXXX")
floored() { # lane unit counts n: counts are "seed count"; exactly seeds 1..n, none below the floor
  local lane=$1 unit=$2 f=$3 n=$4 bad s
  if [ "$(cut -d' ' -f1 "$f" | tr '\n' ' ')" != "$(seq 1 "$n" | tr '\n' ' ')" ]; then
    echo "hashcheck: $lane: no count for exactly seeds 1-$n; the floor cannot be checked (fail closed)" >&2
    return 1
  fi
  # $2 + 0 forces the numeric compare: a non-numeric count ("3 abc") must
  # judge as 0 and fail the floor, not compare as a string and pass it.
  bad=$(awk -v f="$floor" '$2 + 0 < f {print $1, $2 + 0}' "$f")
  [ -z "$bad" ] && return 0
  printf '%s\n' "$bad" | head -5 | while IFS= read -r s; do
    echo "hashcheck: $lane seed ${s%% *} has ${s##* } $unit (floor $floor): the guest did not run; the check would be vacuous" >&2
  done
  [ "$(printf '%s\n' "$bad" | wc -l)" -le 5 ] ||
    echo "hashcheck: $lane: $(printf '%s\n' "$bad" | wc -l) seeds are below the floor of $floor $unit" >&2
  return 1
}
probecounts() { # lane n bin wasm flags: "seed events" counts, one probe per seed, the sweep's own run
  local lane=$1 n=$2 bin=$3 wasm=$4
  seq 1 "$n" | xargs -P "${P:-$(nproc)}" -I{} sh -c "$bin -wasm $wasm -cache $pcache ${5:-} -seed {} | head -1" |
    sed -nE 's/^seed=([0-9]+) .*events=([0-9]+) .*/\1 \2/p' | sort -n >"$out/counts-$lane" || :
  floored "$lane" events "$out/counts-$lane" "$n"
}

"$out/mangosim" -wasm "$out/guest.wasm" -sweep $nkv -j "${J:-12}" -hashes "$out/kv-j12"
probecounts kv-j12 "$nkv" "$out/mangosim" "$out/guest.wasm" "" || exit 1
# No floor call after the raft sweeps: raftsim's own gate (exit 2 on any
# errored or vacuous seed, see the floor block above) fails this script here
# under set -euo pipefail, before the cmps.
"$out/mangosim" raftsim -wasm "$out/raft.wasm" -sweep 1:$nraft -j "${J:-12}" -hashes "$out/raft-j12" | grep -v '^BAD\|replay:'
"$out/mangosim" raftsim -wasm "$out/raft.wasm" -sweep 1:12 -j 1 -hashes "$out/raft-j1" | grep -v '^BAD\|replay:'
cmp "$out/base-kv" "$out/kv-j12"
cmp "$out/base-raft" "$out/raft-j12"
cmp "$out/base-raft-12" "$out/raft-j1"
echo "hashcheck: kv 1-$nkv (j=${J:-12}), raft 1-$nraft (j=${J:-12}), raft 1-12 (j=1) equal to $ref"

# Sched lane. The baseline host predates the sched set and cannot run a guest
# that imports it, so the guest is built here and the baseline contributes its
# plain-guest hashes: fifo keeps the head of Go's run queue, so the sched set
# must leave the trace untouched. The random-mode sweep is a determinism
# check only (it has no baseline): j=1 and j=J must agree.
ns=${SCHED:-20}
# The lane compares against the first $ns of the 300 baseline kv hashes.
if [ "$ns" -gt 300 ]; then
  echo "hashcheck: SCHED=$ns exceeds 300, the baseline kv sweep size (use 0-300)" >&2
  exit 2
fi
if [ "$ns" -gt 0 ]; then
  # The sched guest's sets: the baseline kv guest's sets plus sched. Plain
  # mode: the baseline guest is a plain go build, so sched alone. STD=1: it
  # is the default -std build (the main kv cmp above has already shown this
  # tree's default builds equal to the baseline's), so the default plus sched.
  schedstd=sched
  if [ "${STD:-}" = 1 ]; then
    def=$(sed -n 's/^const defaultStd = "\([a-z,]*\)"$/\1/p' cmd/mangosim/env.go)
    if [ -z "$def" ]; then
      echo "hashcheck: cannot read defaultStd from cmd/mangosim/env.go for the sched lane" >&2
      exit 2
    fi
    schedstd=$def,sched
  fi
  "$out/mangosim" build -o "$out/sched.wasm" -std "$schedstd" ./guest
  head -n "$ns" "$out/base-kv" >"$out/base-kv-sched"
  "$out/mangosim" -wasm "$out/sched.wasm" -schedmode fifo -sweep "$ns" -j "${J:-12}" -hashes "$out/sched-fifo"
  probecounts sched-fifo "$ns" "$out/mangosim" "$out/sched.wasm" "-schedmode fifo" || exit 1
  cmp "$out/base-kv-sched" "$out/sched-fifo"
  "$out/mangosim" -wasm "$out/sched.wasm" -sweep "$ns" -j 1 -hashes "$out/sched-rand-j1"
  # The two random-mode sweeps run the same guest, seeds and mode, so one
  # counts file describes both; that they agree is the cmp below.
  probecounts sched-rand "$ns" "$out/mangosim" "$out/sched.wasm" "" || exit 1
  "$out/mangosim" -wasm "$out/sched.wasm" -sweep "$ns" -j "${J:-12}" -hashes "$out/sched-rand-j"
  cmp "$out/sched-rand-j1" "$out/sched-rand-j"
  if cmp -s "$out/sched-rand-j1" "$out/sched-fifo"; then
    echo "hashcheck: sched random mode hashes equal fifo for kv 1-$ns: the lane does not exercise the hook" >&2
    exit 1
  fi
  echo "hashcheck: sched kv 1-$ns (-std $schedstd) fifo equal to $ref, random j=1 equal j=${J:-12}"
fi
