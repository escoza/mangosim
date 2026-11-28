#!/usr/bin/env bash
# Fail-closed test of hashcheck.sh's and hashcheck-fastpath.sh's base-form probe
# (baseform, step 16 PR-2b): the base side of a hashcheck builds the old
# ./cmd/raftsim wrapper when the base tree has cmd/raftsim/main.go, runs
# "base-mangosim raftsim" when the tree instead carries the mangosim raftsim command
# (internal/raftcmd, the body PR-1 moved; the form step 16's PR-4 leaves
# behind), and a tree with NEITHER form fails closed -- no silent fallback to
# "new". It extracts baseform() verbatim from each script (HASHCHECK_UNDER_TEST
# / FASTPATH_UNDER_TEST name a mutated copy, as hashcheck-floortest.sh does)
# and checks:
#   - the judgment over synthetic base trees: the old wrapper alone, the new
#     command alone, both (old wins until PR-4: the same body either way),
#     neither (rc 1; the message names the caller's tag and both witnesses),
#     and a directory in place of cmd/raftsim/main.go (a file witness, not a
#     path witness: alone it is neither form, with the new form present it
#     stays "new");
#   - the wiring: the head side of each script runs "mangosim raftsim" and no
#     ./cmd/raftsim build or "$out/raftsim" use is left -- a text check, since
#     until PR-4 a leftover head build would still succeed;
#   - the base-side wiring, by behaviour: each script's base block runs with a
#     fake go and fake hosts that hash their own name into every sha, in both
#     base forms, and every base file must come from a base binary (base-mangosim,
#     "base-mangosim raftsim" in the new form, base-raftsim in the old), never a
#     head one; the fake go is checked to be the go on PATH first;
# then plants wrong versions in a copy of each script (an exact-once python3
# replace, so a pattern that no longer matches exactly once fails the test) and
# shows a case catching each: the probe inverted (the old tree answered "new"),
# the neither-form exit removed (it answers "old": fail-open), and the head
# side back on the old form (run and build), and the base side on a head
# binary or without the raftsim word (o1, o2 and their siblings). Light: bash,
# coreutils and python3 only, no Go (a fake go on PATH), no guests.
# Usage: ./hashcheck-basetest.sh
#        HASHCHECK_UNDER_TEST=<copy of hashcheck.sh> \
#        FASTPATH_UNDER_TEST=<copy of hashcheck-fastpath.sh> ./hashcheck-basetest.sh
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
hc=${HASHCHECK_UNDER_TEST:-$here/hashcheck.sh}
fp=${FASTPATH_UNDER_TEST:-$here/hashcheck-fastpath.sh}
t=$(mktemp -d)
trap 'rm -rf "$t"' EXIT
fail=

extract() { # file: baseform() verbatim
  sed -n '/^baseform() {/,/^}/p' "$1"
}
ok() { echo "PASS $1"; }
no() { echo "FAIL $1${2:+; err: $(head -1 "$t/err" 2>/dev/null)}"; fail=1; }

mkbase() { # form: a synthetic base tree in $t/base: old, new, both, dir, neither
  rm -rf "$t/base"; mkdir -p "$t/base"
  case $1 in
    old) mkdir -p "$t/base/cmd/raftsim"; : >"$t/base/cmd/raftsim/main.go" ;;
    new) mkdir -p "$t/base/internal/raftcmd"; : >"$t/base/internal/raftcmd/raftcmd.go" ;;
    both) mkdir -p "$t/base/cmd/raftsim" "$t/base/internal/raftcmd"
          : >"$t/base/cmd/raftsim/main.go"; : >"$t/base/internal/raftcmd/raftcmd.go" ;;
    dir) mkdir -p "$t/base/cmd/raftsim/main.go" ;;
    dir+new) mkdir -p "$t/base/cmd/raftsim/main.go" "$t/base/internal/raftcmd"; : >"$t/base/internal/raftcmd/raftcmd.go" ;;
    neither) ;;
  esac
}
run() { # file tag form: R = baseform's stdout, RERR = its stderr; returns its rc
  local f=$1 tag=$2 form=$3 rc=0
  mkbase "$form"
  R=$(eval "$(extract "$f")"; baseform "$t/base" "$tag" 2>"$t/err") || rc=$?
  RERR=$(cat "$t/err")
  return "$rc"
}

# --- The judgment: both scripts must agree on every tree. ---
for pair in "old:old:0" "new:new:0" "both:old:0" "neither::1" "dir::1" "dir+new:new:0"; do
  form=${pair%%:*}; rest=${pair#*:}; wantout=${rest%%:*}; wantrc=${rest##*:}
  for sf in "hashcheck:$hc" "hashcheck-fastpath:$fp"; do
    tag=${sf%%:*}; f=${sf##*:}
    rcf=0
    run "$f" "$tag" "$form" || rcf=$?
    if [ "$rcf" = "$wantrc" ] && [ "$R" = "$wantout" ] && { [ "$wantrc" = 0 ] || [ -z "$wantout" ]; }; then
      ok "$tag: $form tree -> '$wantout' (rc $wantrc)"
    else
      no "$tag: $form tree -> '$R' (rc $rcf), want '$wantout' (rc $wantrc)"
    fi
  done
done
run "$hc" hashcheck neither || :
grep -qF 'hashcheck: base tree has neither cmd/raftsim/main.go nor internal/raftcmd/raftcmd.go' "$t/err" &&
  ok "neither-form message names the tag and both witnesses" ||
  no "neither-form message names the tag and both witnesses (got: $RERR)"

# --- The wiring: the head side is on the new form. ---
hc_head() { grep -c '^\s*"\$out/mangosim" raftsim -wasm' "$hc"; }
if [ "$(hc_head)" = 2 ] && ! grep -q '"\$out/raftsim"' "$hc" && ! grep -q 'go build -o "\$out/raftsim" ./cmd/raftsim' "$hc"; then
  ok "hashcheck.sh: head runs mangosim raftsim twice, no old-form build or use left"
else
  no "hashcheck.sh: head runs mangosim raftsim twice, no old-form build or use left (head lines: $(hc_head))"
fi
if grep -q 'sweep off "\$out/mangosim" "\$out/mangosim raftsim"' "$fp" &&
   ! grep -q '"\$out/raftsim"' "$fp" && ! grep -q 'go build -o "\$out/raftsim" ./cmd/raftsim' "$fp"; then
  ok "hashcheck-fastpath.sh: head sweeps run mangosim raftsim, no old-form build or use left"
else
  no "hashcheck-fastpath.sh: head sweeps run mangosim raftsim, no old-form build or use left"
fi

# --- The base-side wiring, by behaviour: every base-side host run uses a BASE binary. ---
# The base block of each script (its `if [ -z "$hit" ]; then` ... `fi`, extracted
# verbatim with the functions it calls) runs against a synthetic base tree, with a
# fake `go` first on PATH whose builds of ./cmd/mangosim and ./cmd/raftsim write a fake
# host. The fake host hashes its own name (plus the raftsim word and -mode) into
# every seed's sha and logs each call, so a base file written by a head binary
# ($out/mangosim, "$out/mangosim raftsim", $out/raftsim: mutants o1/o2 below) or by the
# base mangosim without the raftsim word has the wrong shas, and the log names the
# binary. Both base forms (old: cmd/raftsim in the base tree; new: only
# internal/raftcmd) and, for hashcheck.sh, both guest sides (STD unset, STD=1).
mkdir -p "$t/bin"
cat >"$t/fakehost" <<'FH'
#!/usr/bin/env bash
id=${0##*/}
if [ "${1:-}" = raftsim ]; then id="$id raftsim"; shift; fi
echo "$id $*" >>"$FAKE_LOG"
mode=kv seed= range= hashes= o=
while [ $# -gt 0 ]; do
  case $1 in
    -mode) mode=$2; shift ;;
    -seed) seed=$2; shift ;;
    -sweep) range=$2; shift ;;
    -hashes) hashes=$2; shift ;;
    -o) o=$2; shift ;;
  esac
  shift
done
h() { printf '%s|%s|%s' "$id" "$mode" "$1" | sha256sum | cut -c1-64; }
if [ -n "$o" ]; then : >"$o"; exit 0; fi # mangosim build -o
if [ -n "$seed" ]; then echo "seed=$seed trace_sha256=$(h "$seed") events=9"; exit 0; fi
[ -n "$range" ] && [ -n "$hashes" ] || { echo "fakehost: no -seed, -sweep/-hashes or -o" >&2; exit 2; }
case $range in *:*) a=${range%%:*} b=${range##*:} ;; *) a=1 b=$range ;; esac
for s in $(seq "$a" "$b"); do echo "$s $(h "$s")"; done >"$hashes"
FH
cat >"$t/bin/go" <<FG
#!/usr/bin/env bash
# fake go: only "build". ./cmd/mangosim and ./cmd/raftsim write the fake host (and fail,
# as the real build would, when the package is not in the tree); any other package
# writes an empty file (a guest). Anything else fails closed.
[ "\${1:-}" = build ] || { echo "fake go: refusing \$*" >&2; exit 1; }
o= pkg=
while [ \$# -gt 0 ]; do case \$1 in -o) o=\$2; shift ;; *) pkg=\$1 ;; esac; shift; done
[ -n "\$o" ] || { echo "fake go: build without -o" >&2; exit 1; }
case \$pkg in
  ./cmd/mangosim | ./cmd/raftsim)
    [ -d "\$PWD/\${pkg#./}" ] || { echo "fake go: no \$pkg in \$PWD" >&2; exit 1; }
    cp "$t/fakehost" "\$o" && chmod +x "\$o" ;;
  *) : >"\$o" ;;
esac
FG
chmod +x "$t/fakehost" "$t/bin/go"
if [ "$(PATH=$t/bin:$PATH command -v go)" != "$t/bin/go" ]; then
  echo "FAIL the fake go is not the go on PATH; refusing to run the base-wiring check"
  echo "hashcheck-basetest: FAIL"
  exit 1
fi
want() { # id mode n: the fake host's "seed sha" lines for seeds 1..n
  local s
  for s in $(seq 1 "$3"); do echo "$s $(printf '%s|%s|%s' "$1" "$2" "$s" | sha256sum | cut -c1-64)"; done
}
fns() { # file name...: each named function verbatim (one line, or up to the first ^})
  local f=$1 n
  shift
  for n in "$@"; do sed -n "/^$n() {.*}\$/p;/^$n() {\$/,/^}/p;/^$n() { #/,/^}/p" "$f"; done
}
block() { # file: the base block, `if [ -z "$hit" ]; then` to its closing fi
  sed -n '/^if \[ -z "\$hit" \]; then$/,/^fi$/p' "$1"
}
WERR=
wiring() { # kind(hashcheck|hashcheck-fastpath) file form(old|new) std: rc 0 when every base file is the base host's
  local kind=$1 f=$2 form=$3 std=$4 o=$t/w rc=0 hostid line v b
  rm -rf "$o"
  mkdir -p "$o/head" "$o/base/cmd/mangosim" "$o/base/internal/raftcmd"
  : >"$o/base/internal/raftcmd/raftcmd.go"
  if [ "$form" = old ]; then mkdir -p "$o/base/cmd/raftsim"; : >"$o/base/cmd/raftsim/main.go"; fi
  for b in mangosim raftsim; do cp "$t/fakehost" "$o/head/$b"; done # the head binaries a mutant could name
  : >"$o/log"
  {
    echo 'set -euo pipefail'
    if [ "$kind" = hashcheck ]; then
      printf 'out=%q nkv=5 nraft=4 hit= replace= refsha=%040d key=k entry=%q P=2\n' "$o/head" 0 "$o/none"
      printf 'basedir=%q\n' "$o/base"
      if [ "$std" = 1 ]; then echo 'STD=1'; else echo 'unset STD'; fi
      echo 'unset HASHCHECK_NOCACHE'
      fns "$f" baseform valid gb
    else
      printf 'out=%q basedir=%q nkv=5 ncpu=3 nraft=4 J=2 hit= FASTPATH_NOCACHE=1\n' "$o/head" "$o/base"
      fns "$f" baseform valid gb die sweep
    fi
    echo 'publish() { :; }; prune() { :; }; load() { return 1; }'
    block "$f"
  } >"$o/run.sh"
  (cd "$o" && PATH=$t/bin:$PATH FAKE_LOG=$o/log bash "$o/run.sh" >"$o/out" 2>&1) || rc=$?
  WERR=
  if [ "$rc" != 0 ]; then WERR="base block rc $rc: $(tail -1 "$o/out")"; return 1; fi
  if [ "$form" = old ]; then hostid=base-raftsim; else hostid="base-mangosim raftsim"; fi
  chkf() { # file id mode n
    cmp -s "$o/head/$1" <(want "$2" "$3" "$4") && return 0
    WERR="$1 is not from '$2' -mode $3 (host calls: $(cut -d' ' -f1 "$o/log" | sort | uniq -c | tr -s ' \n' ' '))"
    return 1
  }
  if [ "$kind" = hashcheck ]; then
    chkf base-kv base-mangosim kv 5 && chkf base-raft "$hostid" kv 4 || return 1
  else
    for v in off on; do
      chkf "base-$v-kv" base-mangosim kv 5 && chkf "base-$v-cpu" base-mangosim cpu 3 &&
        chkf "base-$v-raft" "$hostid" kv 4 || return 1
    done
  fi
  [ -s "$o/log" ] || { WERR="the base block ran no host"; return 1; }
  while read -r line; do # allowlist: every host call of the base block was a base binary
    case $line in
      "base-mangosim "*) ;;
      "base-raftsim "*) [ "$form" = old ] || { WERR="the new form ran base-raftsim"; return 1; } ;;
      *) WERR="a base-side call ran a head binary: $line"; return 1 ;;
    esac
  done <"$o/log"
  # last, so a wrong host is reported by its data above, not by this line
  grep -qxF "$kind: base form $form (base raft host: $hostid)" "$o/out" ||
    { WERR="no '$kind: base form $form (base raft host: $hostid)' line"; return 1; }
}
wcases() { # hcfile fpfile: one "kind:file:form:std" per case
  printf '%s\n' "hashcheck:$1:old:" "hashcheck:$1:new:" "hashcheck:$1:old:1" "hashcheck:$1:new:1" \
    "hashcheck-fastpath:$2:old:" "hashcheck-fastpath:$2:new:"
}
while IFS=: read -r kind f form std; do
  if wiring "$kind" "$f" "$form" "$std"; then
    ok "base wiring ($kind, $form form${std:+, STD=1}): every base file from the base host"
  else
    no "base wiring ($kind, $form form${std:+, STD=1}): $WERR"
  fi
done < <(wcases "$hc" "$fp")

# --- Mutants: each wrong version, planted in a copy, must change some case's
# --- outcome (an exact-once replace; a pattern that is not unique fails here). ---
cat >"$t/plant.py" <<'PY'
import sys
src, dst, old, new = sys.argv[1:5]
s = open(src).read()
n = s.count(old)
assert n == 1, "plant found %d occurrences (want exactly 1): %r" % (n, old)
open(dst, "w").write(s.replace(old, new, 1))
PY
plant() { # script old new -> $t/mut.sh
  rm -f "$t/mut.sh"
  if python3 "$t/plant.py" "$1" "$t/mut.sh" "$2" "$3" 2>"$t/perr"; then return 0; fi
  echo "FAIL mutant cannot be planted: $(head -1 "$t/perr")"
  fail=1
  return 1
}
mutrun() { # tag form want-rc want-out: baseform from the planted copy must differ
  local tag=$1 form=$2 wantrc=$3 wantout=$4 rcf=0
  run "$t/mut.sh" "$tag" "$form" || rcf=$?
  if [ "$rcf" != "$wantrc" ] || [ "$R" != "$wantout" ]; then
    ok "mutant caught ($tag): $form tree -> '$R' (rc $rcf), want '$wantout' (rc $wantrc)"
  else
    no "mutant survives ($tag): $form tree -> '$R' (rc $rcf) as the unmutated script"
  fi
}

# (a) the probe inverted: the old tree answers "new", the new tree answers "old"
for sf in "hashcheck:$hc" "hashcheck-fastpath:$fp"; do
  tag=${sf%%:*}; f=${sf##*:}
  plant "$f" 'if [ -f "$1/cmd/raftsim/main.go" ]; then
    echo old
  elif [ -f "$1/internal/raftcmd/raftcmd.go" ]; then
    echo new' 'if [ -f "$1/cmd/raftsim/main.go" ]; then
    echo new
  elif [ -f "$1/internal/raftcmd/raftcmd.go" ]; then
    echo old' || continue
  mutrun "$tag" old 0 old
  mutrun "$tag" new 0 new
done

# (b) the neither-form exit removed: a tree with neither form fails open as "old"
for sf in "hashcheck:$hc" "hashcheck-fastpath:$fp"; do
  tag=${sf%%:*}; f=${sf##*:}
  plant "$f" '    echo "$2: base tree has neither cmd/raftsim/main.go nor internal/raftcmd/raftcmd.go (the mangosim raftsim command); no base host" >&2
    return 1' '    echo old' || continue
  mutrun "$tag" neither 1 ''
done

# (c) the head side back on the old form: the planted copy must fail the wiring check
if plant "$hc" '"$out/mangosim" raftsim -wasm "$out/raft.wasm" -sweep 1:12' '"$out/raftsim" -wasm "$out/raft.wasm" -sweep 1:12'; then
  if [ "$(grep -c '^\s*"\$out/mangosim" raftsim -wasm' "$t/mut.sh")" = 2 ] &&
     ! grep -q '"\$out/raftsim"' "$t/mut.sh"; then
    no "mutant survives (hashcheck head run): the wiring check still passes on the copy"
  else
    ok "mutant caught (hashcheck head run): the wiring check fails on the copy"
  fi
fi
if plant "$fp" 'sweep off "$out/mangosim" "$out/mangosim raftsim"' 'sweep off "$out/mangosim" "$out/raftsim"'; then
  if grep -q 'sweep off "\$out/mangosim" "\$out/mangosim raftsim"' "$t/mut.sh" &&
     ! grep -q '"\$out/raftsim"' "$t/mut.sh"; then
    no "mutant survives (fastpath head sweep): the wiring check still passes on the copy"
  else
    ok "mutant caught (fastpath head sweep): the wiring check fails on the copy"
  fi
fi

# (d) the base side runs a head binary, or the base mangosim without the raftsim word
# (the wiring class: o1 and o2 from review 1031-r1, then the siblings: the kv base
# line, the first and the last base sweep, the old-form host, the dropped word).
# Each planted copy must fail the behavioural wiring check in some case.
wmut() { # name kind script old new
  local name=$1 kind=$2 f=$3 hcf=$hc fpf=$fp c n=0
  plant "$f" "$4" "$5" || return 0
  if [ "$kind" = hashcheck ]; then hcf=$t/mut.sh; else fpf=$t/mut.sh; fi
  while IFS=: read -r k cf form std; do
    [ "$k" = "$kind" ] || continue
    wiring "$k" "$cf" "$form" "$std" || { n=$((n + 1)); c="$form${std:+ STD=1}: $WERR"; }
  done < <(wcases "$hcf" "$fpf")
  if [ "$n" -gt 0 ]; then
    ok "mutant caught ($name): $n case(s) fail, e.g. $c"
  else
    no "mutant survives ($name): every base-wiring case still passes on the copy"
  fi
}
wmut o1-hc-new-host-is-head hashcheck "$hc" 'basehost="$out/base-mangosim raftsim"' 'basehost="$out/mangosim raftsim"'
wmut o2-fp-new-host-is-head hashcheck-fastpath "$fp" 'basehost="$out/base-mangosim raftsim"' 'basehost="$out/mangosim raftsim"'
wmut hc-old-host-is-head hashcheck "$hc" 'basehost=$out/base-raftsim' 'basehost=$out/raftsim'
wmut fp-old-host-is-head hashcheck-fastpath "$fp" 'basehost=$out/base-raftsim' 'basehost=$out/raftsim'
wmut hc-kv-base-is-head hashcheck "$hc" 'base "$out/base-mangosim" "$bkv" $nkv' 'base "$out/mangosim" "$bkv" $nkv'
wmut fp-first-sweep-is-head hashcheck-fastpath "$fp" 'sweep base-off "$out/base-mangosim" "$basehost"' 'sweep base-off "$out/mangosim" "$basehost"'
wmut fp-last-sweep-is-head hashcheck-fastpath "$fp" 'sweep base-on "$out/base-mangosim" "$basehost"' 'sweep base-on "$out/mangosim" "$basehost"'
wmut hc-new-host-no-word hashcheck "$hc" 'basehost="$out/base-mangosim raftsim"' 'basehost="$out/base-mangosim"'
wmut fp-new-host-no-word hashcheck-fastpath "$fp" 'basehost="$out/base-mangosim raftsim"' 'basehost="$out/base-mangosim"'
wmut hc-raft-base-is-kv-host hashcheck "$hc" 'base "$basehost" "$braft" $nraft' 'base "$out/base-mangosim" "$braft" $nraft'

# baseextract (both scripts, kept identical): the base module is extracted from REF at the module's
# own path in the checkout, read from git, never spelled. Two fixture checkouts carry the same
# module: one in a subdirectory (this repo's layout; the root's top.txt must stay out) and one at the
# repo root (the export's layout);
# in each, each script's copy runs from the module's directory and must print a root holding REF's
# go.mod, not the worktree's. A copy that spells the subdirectory fails the export-layout rows.
xrepo() { # dir sub: a checkout at dir with the module at dir/sub (sub empty: the repo root); REF's
          # go.mod says "ref", the worktree's "work"
  local m=$1${2:+/$2}
  rm -rf "$1"; mkdir -p "$m/cmd/x"
  printf 'module ref\n' >"$m/go.mod"; : >"$m/cmd/x/main.go"; : >"$1/top.txt"
  git -C "$1" init -q && git -C "$1" add -A &&
    git -C "$1" -c user.name=t -c user.email=t@t commit -qm ref || return 1
  printf 'module work\n' >"$m/go.mod"
}
for lay in sub root; do
  sub=modsub; [ "$lay" = root ] && sub=
  xrepo "$t/xr-$lay" "$sub" || { no "baseextract $lay: fixture repo"; continue; }
  for f in "$hc" "$fp"; do
    tag=hashcheck; [ "$f" = "$fp" ] && tag=hashcheck-fastpath
    rm -rf "$t/xo"; mkdir -p "$t/xo"
    got=$( (fns "$f" baseextract >"$t/xfn.sh" && . "$t/xfn.sh" && cd "$t/xr-$lay${sub:+/$sub}" &&
      baseextract HEAD "$t/xo") 2>"$t/err"); rc=$?
    if [ "$rc" = 0 ] && [ "$(cat "$got/go.mod" 2>/dev/null)" = 'module ref' ] && [ -f "$got/cmd/x/main.go" ] &&
      { [ -z "$sub" ] || [ ! -e "$got/top.txt" ]; }; then
      ok "baseextract $tag $lay layout: REF's module at $(basename "$got")"
    else
      no "baseextract $tag $lay layout: rc=$rc root '$got'" err
    fi
  done
done

if [ -n "$fail" ]; then echo "hashcheck-basetest: FAIL"; exit 1; fi
echo "hashcheck-basetest: all PASS"
