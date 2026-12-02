#!/usr/bin/env bash
# Determinism check for the host fast paths (P3, fastpath): per-seed
# trace hashes must be cmp-equal across
#   base: the baseline tree's host running guests built from the baseline tree,
#   off:  this tree's host, guests built without the overlay,
#   on:   this tree's host, guests built with `mangosim build -std fastpath -o`
#         (only the fastpath set: the net and exec sets change guest traces by
#         design, since T2 routes loopback through simnet),
# for kv 1-300 (j=12), kv -mode cpu 1-100 (j=12), raft 1-200 (j=12) and raft
# 1-12 (j=1), and raft seed PIN_SEED must hash to WANT_PIN (CI's pin, from ci.yml's env). Usage: ./hashcheck-fastpath.sh [ref|dir]
# (default origin/main; a directory is a checkout of the baseline mangosim/,
# for machines without the git history). J=N sets the sweep workers.
#
# Layout-sensitive seeds. A guest's trace depends on its binary layout (mostly
# through GC timing), so two builds of the same source can differ on some seeds
# with no host change at all: on origin/main the plain guest and the
# `-std fastpath` guest already differ on raft seeds 61 and 90 of 1-200. A
# fixed range that happens to avoid those seeds passes by luck. So the script
# first runs both builds (off and on) of the BASE tree with the base host over
# the whole range, and calls a seed layout-sensitive when base-off != base-on.
# The base probe can't see layout changes this tree makes (the guest packages
# are part of it), so the head is probed too: this tree's off and on guests are
# built again with 64 bytes of live data added to both mains (a layout change
# and nothing else), and a seed is also sensitive when off != pad-off or
# on != pad-on. The excluded set is the union; it is printed and left out of
# every comparison below. On every other seed base, off and on must all be
# cmp-equal. No tolerance: any difference on a kept seed fails.
# Fail closed (exit 1) when: a base or head sweep is incomplete or malformed
# (a process failed, a seed is missing, a line is not "seed sha256"); more than
# MAX_EXCL_PCT=10 percent of a sweep's range is layout-sensitive (the base
# builds are too unstable for the comparison to mean anything); fewer than
# MIN_KEPT=60 seeds of a sweep remain (60 is the raft range this script
# checked before, so the check is never weaker than it was; the 10% rule alone
# does not bound this when KV_SEEDS/RAFT_SEEDS shrink the range); fewer than
# half of raft 1-12 remain for the j=1 comparison; or raft seed PIN_SEED, the pin, is
# itself layout-sensitive (the pin could not be held by every build).
# KV_SEEDS (300), CPU_SEEDS (100) and RAFT_SEEDS (200) set the ranges; tests
# shrink them.
#
# A pin above RAFT_SEEDS (#1723 moves it to 415; widening the raft sweeps to it
# would cost minutes per run) is replayed alone, `-sweep PIN:PIN -j 1`, by every
# build: base-off, base-on, off, on, pad-off and pad-on. Those six files stand in
# for the raft sweeps' pin line everywhere: the base two are cached with the
# base sweeps (the key names the pin), the pin is layout-sensitive when base-off
# != base-on, off != pad-off or on != pad-on (the in-range rule), and base-off,
# off and on must hash to WANT_PIN. A replay that exits non-zero, or a missing or
# malformed pin file (not exactly the line "PIN sha256"), fails closed (exit 1).
# The `pinf=pin` line below turns this on; repin.sh's check_seed_range accepts a
# seed above RAFT_SEEDS only while that exact line is in this script. A pin in
# 1-RAFT_SEEDS is read from the raft sweeps, as before.
#
# What each lane covers. The default kv sweep (-mode kv) exercises the crc32
# fast path (the kv guest's checksums) and never calls sha256. The cpu lane
# runs the kv guest with -mode cpu, whose body hashes 200 chained 1 MiB blocks
# with sha256 and logs the digest into the trace, so a wrong sha256 fast path
# changes every cpu seed. The raft sweeps cover both through the raft guest.
# The cpu lane uses the same layout-sensitive exclusion (base probe and padded
# head probe, union), MAX_EXCL_PCT and MIN_KEPT as the other lanes, and the
# script dies if the kv guest built with the overlay does not import
# mangosim.sha256_block (the cpu lane would then compare nothing).
#
# Base cache. The base sweeps (the base host over the base off/on guests) are
# cached in ${FASTPATH_CACHE:-$HOME/.cache/mangosim-hashcheck-fastpath}/<key>/
# with a manifest, like hashcheck.sh's baseline cache. The key is the content
# of the base tree (a hash of its files, so a ref and a directory checkout of
# the same tree share an entry), the Go toolchain and build env (hashcheck.sh's
# keyenv), the ranges, and this script. A hit skips the base builds and
# sweeps; an entry that is incomplete, malformed or fails its manifest is
# recomputed and replaced. FASTPATH_NOCACHE=1 ignores the cache. Entries are
# about 70 KB and never pruned.
set -euo pipefail
base=${1:-origin/main}
pin=${PIN_SEED:-415}
want1=${WANT_PIN:-52210d74b0e79a3e508b56b55424187c3738aa64d9df0db3ab97ec027debadea}
J=${J:-12}
nkv=${KV_SEEDS:-300}
nraft=${RAFT_SEEDS:-200}
ncpu=${CPU_SEEDS:-100}
MIN_KEPT=60
MAX_EXCL_PCT=10
for v in J nkv nraft ncpu pin; do
  case ${!v} in '' | *[!0-9]* | 0) echo "hashcheck-fastpath: $v=${!v} is not a positive integer" >&2; exit 2 ;; esac
done
[ "$nraft" -ge 12 ] || { echo "hashcheck-fastpath: RAFT_SEEDS=$nraft is below 12 (the j=1 range)" >&2; exit 2; }
pinf=raft # the lane the pin's hash is read from: the raft sweeps, or (pin) its own replay
[ "$pin" -le "$nraft" ] || pinf=pin # pin-replay: a PIN_SEED above RAFT_SEEDS is replayed alone (repin.sh checks this line)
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
here=$(cd "$(dirname "$0")" && pwd)
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
cd "$here"
if [ -d "$base" ]; then
  basedir=$(cd "$base" && pwd)
else
  basedir=$(baseextract "$base" "$out") || { echo "hashcheck-fastpath: cannot extract $base" >&2; exit 1; }
fi
gb() { GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false "$@"; }
die() { echo "hashcheck-fastpath: $*" >&2; exit 1; }

baseform() { # dir tag: print "old" when the tree's base host is the cmd/raftsim wrapper,
             # "new" when it is mangosim raftsim; a tree with NEITHER fails closed (rc 1).
             # The witnesses are files, probed in the base tree itself: cmd/raftsim/main.go
             # is the old wrapper (gone at step 16's PR-4), internal/raftcmd/raftcmd.go is
             # the body PR-1 moved there and cmd/mangosim's raftsim row calls, so its presence
             # is what "mangosim raftsim" needs. Until PR-4 both exist and old wins (the same
             # body either way). No silent fallback: neither witness is an error, not "new".
             # Kept identical to hashcheck.sh's (hashcheck-basetest.sh extracts both).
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
validpin() { # file: exactly one line, the pin's "seed sha256"
  [ -f "$1" ] && [ "$(wc -l <"$1")" = 1 ] && grep -Eqx "$pin [0-9a-f]{64}" "$1"
}
pinsok() { # tag...: every tag's pin replay file is valid (true when the pin is in range)
  local v
  [ "$pinf" = pin ] || return 0
  for v in "$@"; do validpin "$out/$v-pin" || return 1; done
}
# keyenv is hashcheck.sh's, extracted verbatim (as hashcheck-cachetest.sh does)
eval "$(sed -n '/^keyenv() {/,/^}/p' "$here/hashcheck.sh")"
BASEFILES="base-off-kv base-on-kv base-off-cpu base-on-cpu base-off-raft base-on-raft"
[ "$pinf" = raft ] || BASEFILES="$BASEFILES base-off-pin base-on-pin"

treehash() { (cd "$1" && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum | cut -d' ' -f1); }
{
  echo "tree $(treehash "$basedir")"
  echo "seeds kv=$nkv cpu=$ncpu raft=$nraft"
  [ "$pinf" = raft ] || echo "pin replay $pin"
  keyenv "$basedir"
  echo "script $(sha256sum "$here/hashcheck-fastpath.sh" | cut -d' ' -f1)"
} >"$out/key"
key=$(sha256sum "$out/key" | cut -d' ' -f1)
cache=${FASTPATH_CACHE:-$HOME/.cache/mangosim-hashcheck-fastpath}
entry=$cache/$key

load() { # dir: copy a complete, intact entry into $out
  local f
  for f in $BASEFILES manifest; do cp "$1/$f" "$out/cached-$f" 2>/dev/null || return 1; done
  cmp -s <(sed '/^---$/,$d' "$out/cached-manifest") "$out/key" || return 1
  [ "$(sed -n '/^---$/,$p' "$out/cached-manifest" | sed 1d)" = \
    "$(cd "$out" && for f in $BASEFILES; do sha256sum "cached-$f" | sed "s/cached-$f\$/$f/"; done)" ] || return 1
  valid "$out/cached-base-off-kv" "$nkv" && valid "$out/cached-base-on-kv" "$nkv" &&
    valid "$out/cached-base-off-cpu" "$ncpu" && valid "$out/cached-base-on-cpu" "$ncpu" &&
    valid "$out/cached-base-off-raft" "$nraft" && valid "$out/cached-base-on-raft" "$nraft" &&
    { [ "$pinf" = raft ] || { validpin "$out/cached-base-off-pin" && validpin "$out/cached-base-on-pin"; }; }
}
publish() {
  local tmp
  if ! { mkdir -p "$cache" 2>/dev/null && tmp=$(mktemp -d "$cache/.tmp.XXXXXX" 2>/dev/null); }; then
    echo "hashcheck-fastpath: cache dir $cache is not writable; base not cached" >&2
    return 0
  fi
  (cd "$out" && cp $BASEFILES "$tmp/")
  { cat "$out/key"; echo ---; (cd "$tmp" && sha256sum $BASEFILES); } >"$tmp/manifest"
  [ ! -d "$entry" ] || rm -rf "$entry" # a corrupt entry being replaced
  mv -T "$tmp" "$entry" 2>/dev/null || rm -rf "$tmp" # a concurrent run won
}

go build -o "$out/mangosim" ./cmd/mangosim
go build -o "$out/fastimports" ./lab/cmd/fastimports
gb -o "$out/kv-off.wasm" ./guest
gb -modfile=targets/raft/modfiles/raft-4c8f61a.mod -o "$out/raft-off.wasm" ./raftguest
"$out/mangosim" build -std fastpath -o "$out/kv-on.wasm" ./guest
"$out/mangosim" build -std fastpath -o "$out/raft-on.wasm" -modfile=targets/raft/modfiles/raft-4c8f61a.mod ./raftguest
for v in on off; do
  # the import section, not a byte grep (which also matches strings in the guest)
  "$out/fastimports" "$out/kv-$v.wasm" | grep -qx mangosim.sha256_block && echo "kv-$v.wasm imports mangosim.sha256_block" || echo "kv-$v.wasm: no fast-path imports"
done
# the cpu lane tests sha256 only if the overlay build really routes it to the host
"$out/fastimports" "$out/kv-on.wasm" | grep -qx mangosim.sha256_block || die "kv-on.wasm does not import mangosim.sha256_block; the cpu lane would not test the sha256 fast path"
sweep() { # tag mangosim raftsim kvwasm raftwasm; the raftsim argument may carry the
          # raftsim word ("$out/mangosim raftsim") and is split on purpose (unquoted:
          # the out dir is a mktemp path, no spaces), like hashcheck.sh's base()
  "$2" -wasm "$4" -sweep "$nkv" -j "$J" -hashes "$out/$1-kv" >/dev/null || true
  "$2" -wasm "$4" -mode cpu -sweep "$ncpu" -j "$J" -hashes "$out/$1-cpu" >/dev/null || true
  $3 -wasm "$5" -sweep "1:$nraft" -j "$J" -hashes "$out/$1-raft" | grep -v '^BAD\|replay:' || true
  [ "$pinf" = raft ] || pinrun "$1" "$3" "$5"
}
pinrun() { # tag raftsim raftwasm: the pin above RAFT_SEEDS, alone at j=1 ($2 split as sweep's $3);
           # a replay that exits non-zero (2: errored or vacuous) dies, never a skip
  local rc=0
  $2 -wasm "$3" -sweep "$pin:$pin" -j 1 -hashes "$out/$1-pin" >"$out/log-$1-pin" 2>&1 || rc=$?
  [ "$rc" = 0 ] || { tail -5 "$out/log-$1-pin" >&2; die "raft pin $pin ($1): the replay exited $rc"; }
  echo "hashcheck-fastpath: raft pin $pin ($1) replayed alone (above raft 1-$nraft)"
}
sweep1() { # tag raftsim raftwasm: raft 1-12 at j=1 ($2 may carry the raftsim word, as sweep's $3)
  $2 -wasm "$3" -sweep 1:12 -j 1 -hashes "$out/$1-raft-j1" | grep -v '^BAD\|replay:' || true
}

hit=
if [ "${FASTPATH_NOCACHE:-}" != 1 ]; then
  if load "$entry"; then
    hit=1
    for f in $BASEFILES; do mv "$out/cached-$f" "$out/$f"; done
    touch "$entry" 2>/dev/null || true
    echo "hashcheck-fastpath: base from cache ($entry)"
  elif [ -d "$entry" ]; then
    echo "hashcheck-fastpath: cache entry $entry is corrupt or does not match its key; recomputing and replacing it" >&2
  fi
fi
if [ -z "$hit" ]; then
  form=$(baseform "$basedir" hashcheck-fastpath) || exit 1
  # The base modfile lives at targets/raft/modfiles/ since step 16's PR-3,
  # and every base this script can run against is at or after it (the
  # root-level fallback went with step 16's PR-4). A base without the
  # modfile fails the base build: a missing pin is an error, never a skip.
  bmod=targets/raft/modfiles/raft-4c8f61a.mod
  (cd "$basedir" && go build -o "$out/base-mangosim" ./cmd/mangosim &&
    gb -o "$out/kv-base-off.wasm" ./guest && gb -modfile="$bmod" -o "$out/raft-base-off.wasm" ./raftguest &&
    "$out/base-mangosim" build -std fastpath -o "$out/kv-base-on.wasm" ./guest &&
    "$out/base-mangosim" build -std fastpath -o "$out/raft-base-on.wasm" -modfile="$bmod" ./raftguest) ||
    die "base build failed"
  if [ "$form" = old ]; then
    (cd "$basedir" && go build -o "$out/base-raftsim" ./cmd/raftsim) || die "base build failed (cmd/raftsim)"
    basehost=$out/base-raftsim
  else
    basehost="$out/base-mangosim raftsim" # split by sweep (see sweep's comment)
  fi
  echo "hashcheck-fastpath: base form $form (base raft host: ${basehost##*/})"
  # the layout probe: the base host over both base builds, the whole range
  sweep base-off "$out/base-mangosim" "$basehost" "$out/kv-base-off.wasm" "$out/raft-base-off.wasm"
  sweep base-on "$out/base-mangosim" "$basehost" "$out/kv-base-on.wasm" "$out/raft-base-on.wasm"
  valid "$out/base-off-kv" "$nkv" && valid "$out/base-on-kv" "$nkv" &&
    valid "$out/base-off-cpu" "$ncpu" && valid "$out/base-on-cpu" "$ncpu" &&
    valid "$out/base-off-raft" "$nraft" && valid "$out/base-on-raft" "$nraft" ||
    die "a base sweep failed or is incomplete (kv 1-$nkv, cpu 1-$ncpu, raft 1-$nraft); not cached"
  pinsok base-off base-on || die "a base pin replay (raft $pin) is missing or malformed; not cached"
  [ "${FASTPATH_NOCACHE:-}" = 1 ] || publish
fi

sweep off "$out/mangosim" "$out/mangosim raftsim" "$out/kv-off.wasm" "$out/raft-off.wasm"
sweep on "$out/mangosim" "$out/mangosim raftsim" "$out/kv-on.wasm" "$out/raft-on.wasm"
sweep1 off "$out/mangosim raftsim" "$out/raft-off.wasm"
sweep1 on "$out/mangosim raftsim" "$out/raft-on.wasm"
# The head layout probe: this tree's guests again with 64 bytes of live data
# added to both mains (no behaviour change, only the layout moves). A change to
# the guest packages moves the sensitive set, so the base probe alone can't
# find the seeds that are fragile at the head layout.
cp -a "$here" "$out/padtree"
for m in guest raftguest; do
  printf '\nvar layoutPad = [64]byte{1, 2, 3}\nvar layoutSink int\n\nfunc init() { layoutSink = int(layoutPad[2]) }\n' >>"$out/padtree/$m/main.go"
done
(cd "$out/padtree" && gb -o "$out/kv-pad-off.wasm" ./guest && gb -modfile=targets/raft/modfiles/raft-4c8f61a.mod -o "$out/raft-pad-off.wasm" ./raftguest &&
  "$out/mangosim" build -std fastpath -o "$out/kv-pad-on.wasm" ./guest &&
  "$out/mangosim" build -std fastpath -o "$out/raft-pad-on.wasm" -modfile=targets/raft/modfiles/raft-4c8f61a.mod ./raftguest) ||
  die "head layout-probe build failed"
sweep pad-off "$out/mangosim" "$out/mangosim raftsim" "$out/kv-pad-off.wasm" "$out/raft-pad-off.wasm"
sweep pad-on "$out/mangosim" "$out/mangosim raftsim" "$out/kv-pad-on.wasm" "$out/raft-pad-on.wasm"
for v in off on pad-off pad-on; do
  valid "$out/$v-kv" "$nkv" && valid "$out/$v-cpu" "$ncpu" && valid "$out/$v-raft" "$nraft" || die "a head sweep ($v) failed or is incomplete"
done
for v in off on; do
  valid "$out/$v-raft-j1" 12 || die "a head sweep ($v, j=1) failed or is incomplete"
done
pinsok base-off base-on off on pad-off pad-on || die "a pin replay (raft $pin) is missing or malformed"
(cd "$out" && wc -l -- base-*-kv base-*-cpu base-*-raft off-* on-* pad-*)

# Layout-sensitive seeds: where the base's off and on builds disagree, or the
# head's off (on) build disagrees with its padded twin.
diffseeds() { awk 'NR==FNR {a[$1]=$2; next} a[$1] != $2 {print $1}' "$1" "$2"; }
lanes="kv cpu raft"
[ "$pinf" = raft ] || lanes="$lanes pin" # the pin's own files, by the same rule
for r in $lanes; do
  { diffseeds "$out/base-off-$r" "$out/base-on-$r"
    diffseeds "$out/off-$r" "$out/pad-off-$r"
    diffseeds "$out/on-$r" "$out/pad-on-$r"; } | sort -un >"$out/sens-$r"
done
check_excl() { # name n file
  local e k
  e=$(wc -l <"$3")
  k=$(($2 - e))
  echo "hashcheck-fastpath: $1 1-$2: $e layout-sensitive seeds excluded [$(tr '\n' ' ' <"$3")], $k compared"
  [ $((e * 100)) -le $(($2 * MAX_EXCL_PCT)) ] || die "$1: $e of $2 seeds are layout-sensitive (more than $MAX_EXCL_PCT%); the comparison would mean nothing"
  [ "$k" -ge "$MIN_KEPT" ] || die "$1: only $k seeds left to compare (need $MIN_KEPT)"
}
check_excl kv "$nkv" "$out/sens-kv"
check_excl cpu "$ncpu" "$out/sens-cpu"
check_excl raft "$nraft" "$out/sens-raft"
if grep -qx "$pin" "$out/sens-$pinf"; then
  die "raft seed $pin (the pin) is layout-sensitive: two builds of the same source hash differently"
fi
kept() { # file excl: the lines of file whose seed is not in excl
  # FILENAME == ARGV[1], not NR==FNR: with an empty excl file NR==FNR holds for
  # the second file too, every line would be swallowed as an exclusion, and the
  # comparison would be empty and vacuously equal.
  awk 'FILENAME == ARGV[1] {ex[$1]; next} !($1 in ex)' "$2" "$1"
}
k12=$(kept <(head -12 "$out/base-off-raft") "$out/sens-raft" | wc -l)
echo "hashcheck-fastpath: raft 1-12 (j=1): $k12 compared"
[ "$k12" -ge 6 ] || die "raft 1-12 (j=1): only $k12 seeds left to compare (need 6)"

neq() { # name a b: cmp-equal, or die with the first differing lines
  cmp -s "$2" "$3" || { diff "$2" "$3" | head -5 >&2 || true; die "$1 differs"; }
}
for v in off on; do
  neq "kv base vs $v" <(kept "$out/base-off-kv" "$out/sens-kv") <(kept "$out/$v-kv" "$out/sens-kv")
  neq "cpu base vs $v" <(kept "$out/base-off-cpu" "$out/sens-cpu") <(kept "$out/$v-cpu" "$out/sens-cpu")
  neq "raft base vs $v" <(kept "$out/base-off-raft" "$out/sens-raft") <(kept "$out/$v-raft" "$out/sens-raft")
  neq "raft j=1 base vs $v" <(kept <(head -12 "$out/base-off-raft") "$out/sens-raft") <(kept "$out/$v-raft-j1" "$out/sens-raft")
done
pinnote=
[ "$pinf" = raft ] || pinnote=" (replayed alone: above raft 1-$nraft)"
for v in base-off off on; do
  got=$(awk -v p="$pin" '$1==p {print $2}' "$out/$v-$pinf")
  [ "$got" = "$want1" ] || die "raft seed $pin ($v): $got, want $want1"
done
echo "kv digest $(sha256sum <"$out/on-kv" | cut -c1-16), cpu digest $(sha256sum <"$out/on-cpu" | cut -c1-16), raft digest $(sha256sum <"$out/on-raft" | cut -c1-16)"
echo "hashcheck-fastpath: kv 1-$nkv (j=$J), kv -mode cpu 1-$ncpu (j=$J), raft 1-$nraft (j=$J), raft 1-12 (j=1) equal for base ($base), overlay off and overlay on, except the layout-sensitive seeds above; raft seed $pin = ${want1:0:16}${pinnote:-}"
