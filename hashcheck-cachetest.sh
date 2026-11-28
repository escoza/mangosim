#!/usr/bin/env bash
# Fail-closed test of hashcheck.sh's baseline cache. It extracts valid(),
# load(), keyenv(), publish() and prune() verbatim from hashcheck.sh and
# checks: only an intact entry is accepted (every tampered or incomplete one
# is rejected, which makes hashcheck recompute); the cache key changes with
# every env var that can change the baseline (GOFIPS140, GODEBUG, ...) and
# not with cache paths; publish replaces, keeps, or refuses an entry as
# asked, even past a stale .old.$$; unwritable caches are reported; prune
# keeps the newest entries, with spaces in the path.
# Light: no sweep, no guest build (HASHCHECK_KEYONLY=1 STD=1 builds nothing).
# Usage: ./hashcheck-cachetest.sh
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
t=$(mktemp -d)
trap 'rm -rf "$t"' EXIT
eval "$(sed -n '/^valid() {/,/^}/p;/^load() {/,/^}/p;/^keyenv() {/,/^}/p;/^publish() {/,/^}/p;/^prune() {/,/^}/p' "$here/hashcheck.sh")"
nkv=300 nraft=60 out=$t/out
mkdir -p "$out" "$t/src"
printf 'ref %040d\nstd \nsched 20\n' 0 >"$out/key"
for i in $(seq 1 $nkv); do printf '%d %064x\n' "$i" "$i"; done >"$t/src/base-kv"
for i in $(seq 1 $nraft); do printf '%d %064x\n' "$i" "$((i + 7))"; done >"$t/src/base-raft"
remanifest() { (cd "$1" && { cat "$out/key"; echo ---; sha256sum base-kv base-raft; } >manifest); }
remanifest "$t/src"
mk() { rm -rf "$t/e"; cp -a "$t/src" "$t/e"; }
fail=
try() {
  local r=reject
  load "$t/e" && r=accept
  if [ "$r" = "$2" ]; then echo "PASS $1: $r"; else echo "FAIL $1: $r (want $2)"; fail=1; fi
}
mk; try intact accept
mk; sed -i '1s/1$/2/' "$t/e/base-kv"; try "changed hash, stale manifest" reject
mk; sed -i '1s/1$/2/' "$t/e/base-kv"; sed -i '2s/2$/1/' "$t/e/base-kv"; remanifest "$t/e"; try "changed hashes, consistent manifest (forged: out of scope)" accept
mk; sed -i "${nkv}d" "$t/e/base-kv"; remanifest "$t/e"; try "missing seed, consistent manifest" reject
mk; sed -i '3{h;d};4G' "$t/e/base-kv"; remanifest "$t/e"; try "seeds out of order, consistent manifest" reject
mk; sed -i '5s/ .*/ zz/' "$t/e/base-raft"; remanifest "$t/e"; try "malformed line, consistent manifest" reject
mk; echo "61 $(printf '%064x' 1)" >>"$t/e/base-raft"; remanifest "$t/e"; try "extra seed, consistent manifest" reject
mk; sed -i 's/^sched 20$/sched 0/' "$t/e/manifest"; try "key material mismatch" reject
mk; sed -i '/^---$/,$d' "$t/e/manifest"; try "manifest without checksums" reject
mk; rm "$t/e/manifest"; try "no manifest" reject
mk; rm "$t/e/base-raft"; try "missing base-raft" reject
mk; : >"$t/e/base-kv"; remanifest "$t/e"; try "empty base-kv" reject
rm -rf "$t/e"; try "no entry" reject

# --- Cache key: env that changes the baseline must change the key. ---
ev() { eval "$1"; }
chk() { # name want(0|1) cmd...: assert exit status
  local n=$1 want=$2 rc=0
  shift 2
  "$@" || rc=$?
  if [ "$rc" = "$want" ]; then echo "PASS $n"; else echo "FAIL $n (rc=$rc, want $want)"; fail=1; fi
}
mkdir -p "$t/mod" "$t/tmp"
printf 'module m\n\ngo 1.21\n' >"$t/mod/go.mod"
k() { keyenv "$t/mod" | sha256sum | cut -d' ' -f1; }
k0=$(k)
# ke ENVARG...: the key under `env ENVARG...`. A row's baseline is ke -u NAME (the toggled variable unset), so a
# caller's own NAME (GOTOOLCHAIN=local on the VM, GOAMD64=v3, ...) can neither hide a change nor fake one.
ke() { env "$@" bash -c "$(declare -f keyenv); keyenv '$t/mod'" | sha256sum | cut -d' ' -f1; }
chk "keyenv is stable" 0 test "$(k)" = "$k0"
chk "keyenv has go version" 0 ev 'keyenv "$t/mod" | grep "^goversion go version" >/dev/null'
chk "keyenv has GOFIPS140" 0 ev 'keyenv "$t/mod" | grep "^goenv \"GOFIPS140\"" >/dev/null'
chk "keyenv has the wasm GOWASM" 0 ev 'keyenv "$t/mod" | grep "^goenvwasm \"GOWASM\"" >/dev/null'
# Each row is NAME V1 V2. The key must differ between NAME unset and NAME=V1 (the variable is read) and
# between V1 and V2 (its value is read, not only whether it is set). keyenv must succeed under both values,
# so a value go env refuses cannot fake a difference.
# The workspace file lives in a sibling folder: in $t it would sit in a parent of $t/mod, and go env would then
# read every later key in workspace mode, unlike the baselines and unlike production.
mkdir -p "$t/w" && printf 'go 1.21\n\nuse ../mod\n' >"$t/w/go.work"
while read -r name v1 v2; do
  for v in "$v1" "$v2"; do
    chk "keyenv runs with $name=$v" 0 env "$name=$v" bash -c "$(declare -f keyenv); keyenv '$t/mod' >/dev/null"
  done
  chk "key changes with $name=$v1" 0 test "$(ke "$name=$v1")" != "$(ke -u "$name")"
  chk "key tells $name=$v1 from $name=$v2" 0 test "$(ke "$name=$v1")" != "$(ke "$name=$v2")"
done <<EOF
GOFIPS140 v1.0.0 latest
GODEBUG panicnil=1 panicnil=0
GOTOOLCHAIN local path
GOFLAGS -mod=mod -mod=readonly
GOEXPERIMENT arenas fieldtrack
GOAMD64 v3 v2
GOWORK off $t/w/go.work
MANGOSIM_X 1 2
CGO_ENABLED 0 1
GOOS freebsd openbsd
GOWASM satconv,signext satconv
EOF
for kv in GOCACHE=$t/c GOBIN=$t/b GOTMPDIR=$t/tmp; do
  chk "key ignores ${kv%%=*} (path only)" 0 test "$(ke "$kv")" = "$(ke -u "${kv%%=*}")"
done
# End to end through hashcheck.sh itself (STD=1 key-only: builds nothing). It needs a git checkout (HEAD
# is the ref it resolves); a copy without .git, such as a batch-runner run, skips it loudly.
if git -C "$here" rev-parse --verify --quiet HEAD >/dev/null 2>&1; then
  hk() { env "$@" STD=1 HASHCHECK_KEYONLY=1 "$here/hashcheck.sh" HEAD 2>&1 | sed -n 's/^hashcheck: cache key //p'; }
  h0=$(hk A=1)
  chk "hashcheck.sh prints a key" 0 test "${#h0}" = 64
  chk "hashcheck.sh key is stable" 0 test "$(hk A=1)" = "$h0"
  # Each row: the baseline has the toggled variable unset (hk -u NAME), the toggled key has it set.
  chk "hashcheck.sh key changes with GOFIPS140" 0 test "$(hk GOFIPS140=v1.0.0)" != "$(hk -u GOFIPS140)"
  chk "hashcheck.sh key changes with GODEBUG" 0 test "$(hk GODEBUG=panicnil=1)" != "$(hk -u GODEBUG)"
  chk "hashcheck.sh key changes with GOWASM" 0 test "$(hk GOWASM=satconv,signext)" != "$(hk -u GOWASM)"
  chk "hashcheck.sh key tells GOFIPS140 values apart" 0 test "$(hk GOFIPS140=v1.0.0)" != "$(hk GOFIPS140=latest)"
  chk "hashcheck.sh key tells GODEBUG values apart" 0 test "$(hk GODEBUG=panicnil=1)" != "$(hk GODEBUG=panicnil=0)"
  chk "hashcheck.sh key tells GOWASM values apart" 0 test "$(hk GOWASM=satconv,signext)" != "$(hk GOWASM=satconv)"
  chk "hashcheck.sh key ignores GOCACHE" 0 test "$(hk GOCACHE=$t/c)" = "$(hk -u GOCACHE)"
else
  echo "SKIP hashcheck.sh end-to-end key checks: no git checkout at $here"
fi

# --- publish, replace, prune. ---
mkdir -p "$out"
cp "$t/src/base-kv" "$t/src/base-raft" "$out/"
cache="$t/my cache" key=k1
entry=$cache/$key
chk "publish new entry" 0 publish 0
chk "published entry loads" 0 load "$entry"
ls -A "$cache" | grep -q '^\.tmp' && { echo "FAIL temp dir left"; fail=1; }
cp "$out/base-kv" "$t/old-kv"
sed -i '1s/ .*/ '"$(printf '%064x' 99)"'/' "$out/base-kv" # a different (still valid) baseline
chk "publish replace=0 keeps the existing entry" 0 ev 'publish 0 && cmp -s "$t/old-kv" "$entry/base-kv"'
mkdir -p "$cache/.old.$$"; echo stale >"$cache/.old.$$/x" # stale move-aside dir from a dead pid
chk "publish replace=1 replaces past a stale .old.\$\$" 0 ev 'publish 1 && cmp -s "$out/base-kv" "$entry/base-kv" && [ ! -e "$cache/.old.$$" ]'
chk "replaced entry loads" 0 load "$entry"
cp "$t/src/base-kv" "$out/base-kv"
rm -rf "$cache"; printf x >"$t/file"
cache=$t/file/sub entry=$cache/k1
rc=0; publish 0 2>"$t/err" || rc=$?
chk "unwritable cache: publish returns 0" 0 test "$rc" = 0
chk "unwritable cache: warns on stderr" 0 grep -q 'not writable' "$t/err"
cache="$t/prune cache"
mkdir -p "$cache"
for i in 1 2 3 4 5 6; do mkdir "$cache/e $i"; touch -d "2020-01-0$i" "$cache/e $i"; done
mkdir "$cache/.tmp.young"
HASHCHECK_KEEP=3 prune
chk "prune keeps the newest 3 (space in path)" 0 ev '[ "$(ls -1 "$cache" | tr "\n" "|")" = "e 4|e 5|e 6|" ]'
chk "prune leaves young temp dirs" 0 test -d "$cache/.tmp.young"
HASHCHECK_KEEP=20 prune
chk "prune under the limit removes nothing" 0 ev '[ "$(ls -1 "$cache" | wc -l)" = 3 ]'
if [ -n "$fail" ]; then echo "hashcheck-cachetest: FAIL"; exit 1; fi
echo "hashcheck-cachetest: all PASS"
