#!/usr/bin/env bash
# install_test.sh [mutants]: install.sh's ref handling, offline. The origin is
# a local bare repository whose module is one file, cmd/mangosim/main.go, a
# marker naming its commit, and `go` is a stand-in first on PATH that copies
# that marker into GOBIN as mangosim: nothing is built or downloaded. With
# "mutants", plant one wrong version per guard of the ref block and require
# this suite to fail on each (KILLED). INSTALL_SH overrides the script under
# test (for a fail-first run against another tree's).
set -u
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
here=$(cd "$(dirname "$0")" && pwd)
script=${INSTALL_SH:-$here/install.sh}
tmpdir=${TMPDIR:-/tmp}
tmp=$(mktemp -d "${tmpdir%/}/mangosim-install-test.XXXXXX"); trap 'rm -rf "$tmp"' EXIT
origin="$tmp/origin.git"

if [ "${1-}" = mutants ]; then
  muts=(
    "no-fetch|s|^    if ! git fetch --depth=1 --no-tags --end-of-options origin \"\$ref\" >&2; then|    if false; then|"
    "fetch-inverted|s|^    if ! git fetch --depth=1|    if git fetch --depth=1|"
    "fetch-failure-ignored|s|^    if ! git fetch --depth=1 --no-tags --end-of-options origin \"\$ref\" >&2; then|    if false; git fetch --depth=1 --no-tags --end-of-options origin \"\$ref\" >/dev/null 2>\&1; then|"
    "fetch-by-name|s|^    at=FETCH_HEAD|    at=\"\$ref\"|"
    "not-fatal|s|^      exit 2|      true|"
    "no-depth-hint|s/: set fetch-depth: 0)/)/"
    "fetch-no-eoo|s|--no-tags --end-of-options origin|--no-tags origin|"
    "revparse-no-eoo|s|--verify -q --end-of-options|--verify -q|"
    "no-depth|s|git fetch --depth=1 --no-tags|git fetch --no-tags|"
    "no-peel|s|\"\$ref^{commit}\"|\"\$ref\"|"
    "always-fetch|s|^  if ! git rev-parse --verify -q --end-of-options|  if git rev-parse --verify -q --end-of-options|"
  )
  rc=0
  for m in "${muts[@]}"; do # portable-ok: muts literal above is non-empty
    name=${m%%|*}; mkdir -p "$tmp/mut"; sed -e "${m#*|}" "$here/install.sh" > "$tmp/mut/install.sh"
    if cmp -s "$here/install.sh" "$tmp/mut/install.sh"; then echo "mutant $name: NOT APPLIED"; rc=1; continue; fi
    out=$(INSTALL_SH="$tmp/mut/install.sh" bash "$0" 2>&1)
    if [ $? -ne 0 ]; then echo "mutant $name: KILLED ($(grep -m1 '^FAIL' <<<"$out"))"; else echo "mutant $name: SURVIVED"; rc=1; fi
  done
  exit $rc
fi

# Every row runs the stand-in go, never a real one: refuse unless it is first.
mkdir -p "$tmp/fakebin"
printf '#!/usr/bin/env bash\n# go install without go: mangosim is the marker of the tree it ran in.\n[ "$*" = "install ./cmd/mangosim" ] || exit 9\ncp cmd/mangosim/main.go "$GOBIN/mangosim"\n' > "$tmp/fakebin/go"
chmod +x "$tmp/fakebin/go"
PATH="$tmp/fakebin:$PATH"
if [ "$(command -v go)" != "$tmp/fakebin/go" ]; then echo "install_test.sh: the stand-in go is not the go on PATH; refusing to run"; exit 77; fi

# mkorigin: the bare repository $origin. Its default branch is one commit
# past the tag v1, and topic is a second branch. $1: the install.sh it holds.
mkorigin() {
  local seed="$tmp/seed"
  local c=(-C "$seed" -c user.name=t -c user.email=t@t)
  rm -rf "$seed" "$origin"; mkdir -p "$seed/cmd/mangosim" "$seed/action"
  cp "$1" "$seed/action/install.sh"
  git -c init.defaultBranch=main -C "$seed" init -q
  echo '// v1' > "$seed/cmd/mangosim/main.go"; git "${c[@]}" add -A; git "${c[@]}" commit -qm one; git "${c[@]}" tag v1 # portable-ok: c literal above is non-empty
  git "${c[@]}" checkout -qb topic; echo '// topic' > "$seed/cmd/mangosim/main.go"; git "${c[@]}" commit -qam topic # portable-ok: c literal above is non-empty
  git "${c[@]}" checkout -q main; echo '// two' > "$seed/cmd/mangosim/main.go"; git "${c[@]}" commit -qam two # portable-ok: c literal above is non-empty
  git clone -q --bare "$seed" "$origin"
}

# t NAME WANT_RC WANT_FROM WANT_MARKER DEPTH REF [AFTER_CLONE]: clone $origin
# with DEPTH (--depth 1 is the shape actions/checkout leaves: one commit, no
# tags), run AFTER_CLONE in the clone, then install.sh there with REF. A row
# that wants rc 0 must end with "installed ... from WANT_FROM [at REF]", have
# built WANT_MARKER (a commit's marker) and left the checkout as it was. A
# row that wants another rc must exit with it, name fetch-depth: 0 and build
# nothing. COUNT, if set, is the commit count fetched (rev-list --count
# FETCH_HEAD) and NOTOUT a text a failing row's output must not hold.
t() {
  local name=$1 want=$2 from=$3 marker=$4 depth=$5 ref=$6 after=${7-} out rc bad=""
  local c="$tmp/c-$name" rt="$tmp/rt-$name" want_line
  rm -rf "$rt"; mkdir -p "$rt"
  git clone -q $depth "file://$origin" "$c" 2>/dev/null
  if [ ! -d "$c/.git" ]; then echo "FAIL $name: clone of $origin failed"; fails=$((fails+1)); return; fi
  [ -z "$after" ] || git -C "$c" $after
  out=$(cd "$c" && RUNNER_TEMP="$rt" GITHUB_PATH="$rt/path" GITHUB_ACTION_PATH="$c/action" INPUT_MANGOSIM_REF="$ref" bash "$c/action/install.sh" 2>&1); rc=$?
  if [ "$want" = 0 ]; then
    [ "$from" != WT ] || from="$rt/mangosim-src/"
    want_line="mangosim action: installed $rt/mangosim-bin/mangosim from $from${ref:+ at $ref}"
    [ $rc -eq 0 ] || bad="rc $rc, want 0"
    [ "${out##*$'\n'}" = "$want_line" ] || bad="$bad last line: ${out##*$'\n'}"
    grep -qxF -- "// $marker" "$rt/mangosim-bin/mangosim" 2>/dev/null || bad="$bad built: $(head -c 40 "$rt/mangosim-bin/mangosim" 2>/dev/null)"
    [ "$(tail -1 "$rt/path")" = "$rt/mangosim-bin" ] || bad="$bad GITHUB_PATH: $(cat "$rt/path")"
    [ "$(cat "$c/cmd/mangosim/main.go")" = "// two" ] || bad="$bad checkout touched"
    [ -z "${COUNT-}" ] || [ "$(git -C "$c" rev-list --count FETCH_HEAD)" = "$COUNT" ] || bad="$bad depth: $(git -C "$c" rev-list --count FETCH_HEAD), want $COUNT"
  else
    [ $rc -eq "$want" ] || bad="rc $rc, want $want"
    grep -qF "fetch-depth: 0" <<<"$out" || bad="$bad no fetch-depth: 0"
    [ -z "${NOTOUT-}" ] || ! grep -qF -- "$NOTOUT" <<<"$out" || bad="$bad output has: $NOTOUT"
    [ ! -e "$rt/mangosim-bin/mangosim" ] && [ ! -d "$rt/mangosim-src" ] || bad="$bad built or added a worktree anyway"
  fi
  if [ -n "$bad" ]; then echo "FAIL $name: $bad"; echo "$out" | tail -3; fails=$((fails+1)); else echo "ok $name"; fi
}

mkorigin "$script"
fails=0
t no-ref            0 "$tmp/c-no-ref" two   "--depth 1" ""
t full-tag          0 WT                   v1    ""        v1
t full-origin-gone  0 WT                   v1    ""        v1 "remote set-url origin $tmp/gone"
t shallow-tag       0 WT                   v1    "--depth 1" v1
COUNT=1 t shallow-branch 0 WT                topic "--depth 1" topic
t shallow-typo      2 ""                   ""    "--depth 1" v1x
t shallow-option    2 ""                   ""    "--depth 1" -v1
t shallow-opt-q     2 ""                   ""    "--depth 1" -q
t shallow-opt-prune 2 ""                   ""    "--depth 1" --prune
NOTOUT='unknown mode' t opt-revparse 2 ""  ""    "--depth 1" --abbrev-ref=strict
t full-tree         2 ""                   ""    ""        "v1^{tree}"
echo "install_test.sh: $fails row(s) failed"
[ $fails -eq 0 ]
