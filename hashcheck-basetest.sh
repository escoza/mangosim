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
      # std=pin: the pin (5) is above nraft and replayed alone by the base block too
      if [ "$std" = pin ]; then echo 'pin=5 pinf=pin'; else echo 'pin=3 pinf=raft'; fi
      fns "$f" baseform valid gb die sweep pinrun validpin pinsok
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
      if [ "$std" = pin ]; then
        cmp -s "$o/head/base-$v-pin" <(want "$hostid" kv 5 | tail -1) ||
          { WERR="base-$v-pin is not from '$hostid' seed 5"; return 1; }
      elif [ -e "$o/head/base-$v-pin" ]; then
        WERR="base-$v-pin written for an in-range pin"; return 1
      fi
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
    "hashcheck-fastpath:$2:old:" "hashcheck-fastpath:$2:new:" "hashcheck-fastpath:$2:old:pin" "hashcheck-fastpath:$2:new:pin"
}
while IFS=: read -r kind f form std; do
  if wiring "$kind" "$f" "$form" "$std"; then
    ok "base wiring ($kind, $form form${std:+, ${std/1/STD=1}}): every base file from the base host"
  else
    no "base wiring ($kind, $form form${std:+, ${std/1/STD=1}}): $WERR"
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
wmut fp-pin-replay-is-head hashcheck-fastpath "$fp" '|| pinrun "$1" "$3" "$5"' '|| pinrun "$1" "$out/mangosim raftsim" "$5"'
wmut fp-pin-replay-no-word hashcheck-fastpath "$fp" '|| pinrun "$1" "$3" "$5"' '|| pinrun "$1" "$2" "$5"'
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

# --- The pin above RAFT_SEEDS (#1723): the whole hashcheck-fastpath.sh, end to end, on fakes. ---
# A fake go (build, env -json, version) and a fake mangosim / fastimports run the whole
# script over a synthetic head and base tree, with KV_SEEDS=CPU_SEEDS=RAFT_SEEDS=60.
# Every build hashes a seed the same (a table of sha256("lane|seed")), so a clean script
# passes; knobs on the fake raft host break the pin's replay (a `-sweep N:N` raftsim run)
# for the builds whose wasm matches a regexp (a wasm holds "go|fastpath <dir>/<pkg>"; the
# padded tree is <out>/padtree): FK_RC (exit FK_RC_CODE), FK_NOFILE (no -hashes file),
# FK_EXTRA (a 2nd line), FK_OTHER (seed+1's line instead), FK_SENS (a wrong sha for the
# pin), FK_RAW (the file holds exactly $FK_RAW_TEXT). Each row is one whole run; the mutants below must each fail some row.
fb=$t/fpbin
mkdir -p "$fb"
python3 - "$t/fptab" <<'PY'
import hashlib, sys
with open(sys.argv[1], "w") as f:
    for lane in ("kv", "cpu", "raft", "sens"):
        for s in range(1, 71):
            f.write("%s %d %s\n" % (lane, s, hashlib.sha256(("%s|%d" % (lane, s)).encode()).hexdigest()))
PY
cat >"$t/fpfake" <<'FK'
#!/usr/bin/env bash
# fake mangosim (and fastimports, by name)
if [ "${0##*/}" = fastimports ]; then case $(cat "$1") in fastpath*) echo mangosim.sha256_block ;; esac; exit 0; fi
if [ "${1:-}" = build ]; then
  o= pkg=; shift
  while [ $# -gt 0 ]; do case $1 in -o) o=$2; shift ;; -std | -modfile) shift ;; -*) ;; *) pkg=$1 ;; esac; shift; done
  [ -d "$PWD/${pkg#./}" ] || { echo "fake mangosim build: no $pkg in $PWD" >&2; exit 1; }
  echo "fastpath $PWD/${pkg#./}" >"$o"; exit 0
fi
lane=kv
[ "${1:-}" = raftsim ] && { lane=raft; shift; }
w= r= hs=
while [ $# -gt 0 ]; do case $1 in -wasm) w=$2; shift ;; -mode) lane=$2; shift ;; -sweep) r=$2; shift ;; -hashes) hs=$2; shift ;; -j) shift ;; esac; shift; done
case $r in *:*) a=${r%%:*} b=${r##*:} ;; *) a=1 b=$r ;; esac
wc=$(cat "$w")
m() { [ -n "${!1:-}" ] && [ "$lane" = raft ] && [ "$a" = "$b" ] && [[ $wc =~ ${!1} ]]; }
hl() { awk -v l="$1" -v s="$2" '$1==l && $2==s {print $2, $3}' "$FK_TAB"; }
if m FK_NOFILE; then :
elif m FK_RAW; then printf '%s' "$FK_RAW_TEXT" >"$hs"
elif m FK_OTHER; then hl "$lane" $((a + 1)) >"$hs"
elif m FK_SENS; then hl sens "$a" >"$hs"
elif m FK_EXTRA; then { hl "$lane" "$a"; hl "$lane" $((a + 1)); } >"$hs"
else awk -v l="$lane" -v a="$a" -v b="$b" '$1==l && $2+0>=a && $2+0<=b {print $2, $3}' "$FK_TAB" >"$hs"
fi
echo "sweep $a:$b runs=$((b - a + 1))"
m FK_RC && exit "$FK_RC_CODE"
exit 0
FK
cat >"$fb/go" <<FG
#!/usr/bin/env bash
# fake go for the whole-script rows: build, env -json, version; anything else fails
case \${1:-} in
  version) echo "go version go1.27.3 fake/amd64"; exit 0 ;;
  env) echo '{ "GOVERSION": "go1.27.3", "GOOS": "'"\${GOOS:-linux}"'" }'; exit 0 ;;
  build) ;;
  *) echo "fake go: refusing \$*" >&2; exit 1 ;;
esac
shift; o= pkg=
while [ \$# -gt 0 ]; do case \$1 in -o) o=\$2; shift ;; -*) ;; *) pkg=\$1 ;; esac; shift; done
[ -n "\$o" ] && [ -d "\$PWD/\${pkg#./}" ] || { echo "fake go: no -o or no \$pkg in \$PWD" >&2; exit 1; }
case \$pkg in
  ./cmd/mangosim | ./lab/cmd/fastimports) cp "$t/fpfake" "\$o" ;;
  *) echo "go \$PWD/\${pkg#./}" >"\$o" ;;
esac
chmod +x "\$o"
FG
chmod +x "$t/fpfake" "$fb/go"
if [ "$(PATH=$fb:$PATH command -v go)" != "$fb/go" ]; then
  echo "FAIL the whole-script fake go is not the go on PATH; refusing to run the pin rows"
  echo "hashcheck-basetest: FAIL"
  exit 1
fi
fptree() { # dir: a synthetic module tree (new base form: internal/raftcmd)
  mkdir -p "$1/guest" "$1/raftguest" "$1/cmd/mangosim" "$1/lab/cmd/fastimports" "$1/targets/raft/modfiles" "$1/internal/raftcmd"
  echo 'package main' >"$1/guest/main.go"; echo 'package main' >"$1/raftguest/main.go"
  : >"$1/targets/raft/modfiles/raft-4c8f61a.mod"; : >"$1/internal/raftcmd/raftcmd.go"
}
rm -rf "$t/fph" "$t/fpb"; fptree "$t/fph"; fptree "$t/fpb"
cp "$hc" "$t/fph/hashcheck.sh" # keyenv is read from the hashcheck.sh next to the script
fph() { awk -v s="$1" '$1=="raft" && $2==s {print $3}' "$t/fptab"; }
FPOUT=
fprun() { # script pin want env...: a copy of script as the head's hashcheck-fastpath.sh; rc, FPOUT
  local f=$1 p=$2 w=$3 rc=0
  shift 3
  cp "$f" "$t/fph/hashcheck-fastpath.sh"
  FPOUT=$(cd "$t" && env PATH="$fb:$PATH" FK_TAB="$t/fptab" FASTPATH_CACHE="${FPCACHE:-$t/fpcache-none}" \
    KV_SEEDS=60 CPU_SEEDS=60 RAFT_SEEDS=60 J=2 PIN_SEED="$p" WANT_PIN="$w" "$@" \
    bash "$t/fph/hashcheck-fastpath.sh" "$t/fpb" 2>&1) || rc=$?
  return "$rc"
}
PINERR=
pinrow() { # script want-rc pattern pin want env...: one uncached whole-script run; rc 0 when it holds
  local f=$1 wrc=$2 pat=$3 p=$4 w=$5 rc=0
  shift 5
  fprun "$f" "$p" "$w" FASTPATH_NOCACHE=1 "$@" || rc=$?
  PINERR="rc $rc: $(printf '%s\n' "$FPOUT" | grep 'hashcheck-fastpath' | tail -1)"
  [ "$rc" = "$wrc" ] && printf '%s\n' "$FPOUT" | grep -Eq -- "$pat"
}
WOFF="^go $t/fpb/raftguest\$" WON="^fastpath .*/fph/raftguest\$" WPADON="^fastpath .*/padtree/raftguest\$"
P64=$(fph 64) P50=$(fph 50) P60=$(fph 60) P65=$(fph 65) P63=$(fph 63) P59=$(fph 59) P61=$(fph 61)
# the wasm of each of the six builds the pin is replayed on, by tag
declare -A TAGW=([base-off]="$WOFF" [base-on]="^fastpath $t/fpb/raftguest\$" [off]="^go .*/fph/raftguest\$"
  [on]="$WON" [pad-off]="^go .*/padtree/raftguest\$" [pad-on]="$WPADON")
TAGS="base-off base-on off on pad-off pad-on"
tagerr() { # tag: the refusal for a bad pin file of tag (the base's are checked before the cache)
  case $1 in base-*) echo 'a base pin replay \(raft 64\) is missing or malformed; not cached$' ;;
    *) echo 'a pin replay \(raft 64\) is missing or malformed$' ;; esac
}
replays() { printf '%s\n' "$FPOUT" | grep -c 'replayed alone (above raft 1-60)$'; }
F=
frow() { # name why: report a failing row; with PINSTOP=1 the first one ends pinrows
  echo "FAILROW $1: $2"; F=1
}
pinrows() { # script: every row; prints "FAILROW <name>: <why>" per failing row (none: all hold)
  local f=$1 n c=$t/fpc rc e g pu
  F=
  st() { [ -n "$F" ] && [ "${PINSTOP:-}" = 1 ]; }
  pinrow "$f" 0 'raft seed 50 = [0-9a-f]{16}$' 50 "$P50" && [ "$(replays)" = 0 ] || frow in-range "$PINERR replays=$(replays)"; st && return
  # the boundary: RAFT_SEEDS-1 and RAFT_SEEDS are read from the raft sweeps, RAFT_SEEDS+1 is replayed alone
  pinrow "$f" 0 'raft seed 59 = [0-9a-f]{16}$' 59 "$P59" && [ "$(replays)" = 0 ] || frow in-range-below "$PINERR replays=$(replays)"; st && return
  pinrow "$f" 0 'raft seed 60 = [0-9a-f]{16}$' 60 "$P60" && [ "$(replays)" = 0 ] || frow in-range-edge "$PINERR replays=$(replays)"; st && return
  pinrow "$f" 0 'raft seed 61 = [0-9a-f]{16} \(replayed alone: above raft 1-60\)$' 61 "$P61" && [ "$(replays)" = 6 ] || frow above-edge "$PINERR replays=$(replays)"; st && return
  pinrow "$f" 0 'raft seed 64 = [0-9a-f]{16} \(replayed alone: above raft 1-60\)$' 64 "$P64" && [ "$(replays)" = 6 ] || frow above "$PINERR replays=$(replays)"; st && return
  pinrow "$f" 1 "raft seed 64 \(base-off\): $P64, want $P65" 64 "$P65" || frow above-clean "$PINERR"; st && return
  pinrow "$f" 1 'raft pin 64 \(base-off\): the replay exited 2' 64 "$P64" FK_RC=. FK_RC_CODE=2 || frow above-errors "$PINERR"; st && return
  # every exit code but 0 dies: 1 (a failure), 3 (any other), on all builds and on one build
  for e in 1 3; do
    pinrow "$f" 1 "raft pin 64 \\(base-off\\): the replay exited $e" 64 "$P64" FK_RC=. FK_RC_CODE=$e || frow "above-exit-$e" "$PINERR"; st && return
    pinrow "$f" 1 "raft pin 64 \\(pad-on\\): the replay exited $e" 64 "$P64" FK_RC="$WPADON" FK_RC_CODE=$e || frow "above-exit-$e-pad-on" "$PINERR"; st && return
  done
  # each of the six tags' pin file missing in turn
  for g in $TAGS; do
    pinrow "$f" 1 "$(tagerr "$g")" 64 "$P64" FK_NOFILE="${TAGW[$g]}" || frow "nofile-$g" "$PINERR"; st && return
  done
  # a seed only a substring match would accept, on the tags whose hash is not compared to WANT_PIN
  for g in base-on pad-off pad-on; do
    for e in "164 $P64" "640 $P64"; do
      pinrow "$f" 1 "$(tagerr "$g")" 64 "$P64" FK_RAW="${TAGW[$g]}" FK_RAW_TEXT="$e"$'\n' || frow "superseed-$g '${e%% *}'" "$PINERR"; st && return
    done
  done
  # a hash with one hex letter upper-case: a real sha256 line is lower-case, so the
  # class must be [0-9a-f] and refuse it (a widened [0-9a-fA-F] would accept it)
  pu=$(printf '%s' "$P64" | sed 's/[a-f]/\U&/')
  # the parser's malformed inputs, on pad-off: each file is refused
  for e in '' $'\n' "6 $P64"$'\n' "64 ${P64}junk"$'\n' "64 ${P64}0"$'\n' "64 ${P64:0:63}"$'\n' "64 $P64 "$'\n' \
    "64 $P64"$'\r\n' " 64 $P64"$'\n' "64 $P64 x"$'\n' "64"$'\n' "$P64 64"$'\n' "64  $P64"$'\n' "64 $pu"$'\n' "64 $P64"; do
    n=${e//$P64/HASH}; n=${n//${P64:0:63}/HASH63}; n=${n//$pu/HASH-UPPER} # the row's name: the text, the pin's hash spelled HASH
    pinrow "$f" 1 "$(tagerr pad-off)" 64 "$P64" FK_RAW="${TAGW[pad-off]}" FK_RAW_TEXT="$e" || frow "malformed-pad-off $(printf '%q' "$n")" "$PINERR"; st && return
  done
  # the same knob with a well-formed line passes (the malformed rows fail on the text, not the knob)
  pinrow "$f" 0 'raft seed 64 = [0-9a-f]{16} \(replayed alone' 64 "$P64" FK_RAW="${TAGW[pad-off]}" FK_RAW_TEXT="64 $P64"$'\n' || frow raw-control "$PINERR"; st && return
  # the upper-case row is not vacuous: the same text with the letter back to lower-case passes
  pinrow "$f" 0 'raft seed 64 = [0-9a-f]{16} \(replayed alone' 64 "$P64" FK_RAW="${TAGW[pad-off]}" FK_RAW_TEXT="64 ${pu,,}"$'\n' || frow raw-control-upper-lower "$PINERR"; st && return
  pinrow "$f" 1 'a pin replay \(raft 64\) is missing or malformed$' 64 "$P64" FK_EXTRA="$WON" || frow extra-line "$PINERR"; st && return
  pinrow "$f" 1 'a pin replay \(raft 64\) is missing or malformed$' 64 "$P64" FK_OTHER="$WON" || frow other-seed "$PINERR"; st && return
  for n in "^fastpath $t/fpb/raftguest\$" "^go .*/padtree/raftguest\$" "$WPADON"; do
    pinrow "$f" 1 'raft seed 64 \(the pin\) is layout-sensitive' 64 "$P64" FK_SENS="$n" || frow "sens $n" "$PINERR"; st && return
  done
  # the cache: a hit carries the pin files, a pin change is a new key, a forged pin file is refused
  rm -rf "$c"; mkdir -p "$c"
  rc=0; FPCACHE=$c fprun "$f" 64 "$P64" || rc=$?
  [ "$rc" = 0 ] || frow cache-fill "rc $rc $(printf '%s\n' "$FPOUT" | tail -1)"; st && return
  rc=0; FPCACHE=$c fprun "$f" 64 "$P64" || rc=$?
  [ "$rc" = 0 ] && printf '%s\n' "$FPOUT" | grep -q 'base from cache' || frow cache-hit "rc $rc $(printf '%s\n' "$FPOUT" | grep hashcheck-fastpath | tail -1)"; st && return
  rc=0; FPCACHE=$c fprun "$f" 63 "$P63" || rc=$?
  [ "$rc" = 0 ] && ! printf '%s\n' "$FPOUT" | grep -q 'corrupt\|base from cache' || frow cache-new-pin "rc $rc $(printf '%s\n' "$FPOUT" | grep hashcheck-fastpath | head -2)"; st && return
  # forge the pin-64 entry: one base pin file gets a 2nd line and the manifest is re-signed
  for g in base-off-pin base-on-pin; do
    e=$(grep -l '^pin replay 64$' "$c"/*/manifest 2>/dev/null | head -1); e=${e%/manifest}
    if [ -z "$e" ] || [ ! -f "$e/$g" ]; then frow "cache-forged $g" "no cache entry for pin 64 holding $g"; st && return; continue; fi
    echo "65 $P65" >>"$e/$g"
    { sed '/^---$/,$d' "$e/manifest"; echo ---
      (cd "$e" && sha256sum $(sed -n '/^---$/,$p' manifest | sed 1d | awk '{print $2}')); } >"$t/m2" && mv "$t/m2" "$e/manifest"
    rc=0; FPCACHE=$c fprun "$f" 64 "$P64" || rc=$?
    [ "$rc" = 0 ] && printf '%s\n' "$FPOUT" | grep -q 'is corrupt or does not match its key; recomputing' ||
      frow "cache-forged $g" "rc $rc $(printf '%s\n' "$FPOUT" | grep hashcheck-fastpath | head -2)"; st && return
  done
}
pinout=$(pinrows "$fp")
if [ -z "$pinout" ]; then ok "pin rows (in range, above RAFT_SEEDS, clean, errored, missing, malformed, layout-sensitive, cache): all hold"
else printf '%s\n' "$pinout" | sed 's/^/FAIL /'; fail=1; fi
# the replay code removed (the pinrun call, or the pin-replay line): the above-range pin fails closed
for rmline in '  [ "$pinf" = raft ] || pinrun "$1" "$3" "$5"' '[ "$pin" -le "$nraft" ] || pinf=pin # pin-replay: a PIN_SEED above RAFT_SEEDS is replayed alone (repin.sh checks this line)'; do
  plant "$fp" "$rmline"$'\n' '' || continue
  if pinrow "$t/mut.sh" 1 'is missing or malformed|raft seed 64 \(base-off\): , want' 64 "$P64"; then
    ok "replay removed ('${rmline:0:44}...'): the above-range pin fails closed ($PINERR)"
  else no "replay removed ('${rmline:0:44}...'): $PINERR"; fi
done
# mutants: each planted copy must fail some row (PINSTOP: the first failing row is enough)
pmut() { # name old new
  local o
  plant "$fp" "$2" "$3" || return 0
  o=$(PINSTOP=1 pinrows "$t/mut.sh")
  if [ -n "$o" ]; then ok "mutant caught ($1): $(printf '%s\n' "$o" | head -1 | cut -c1-200)"
  else no "mutant survives ($1): every pin row holds on the copy"; fi
}
pmut pin-always-replayed '[ "$pin" -le "$nraft" ] || pinf=pin #' 'pinf=pin #'
pmut pin-range-lt '[ "$pin" -le "$nraft" ] || pinf=pin #' '[ "$pin" -lt "$nraft" ] || pinf=pin #'
pmut basefiles-no-pin '[ "$pinf" = raft ] || BASEFILES="$BASEFILES base-off-pin base-on-pin"' ':'
pmut key-no-pin '  [ "$pinf" = raft ] || echo "pin replay $pin"' '  :'
pmut load-no-pincheck '    { [ "$pinf" = raft ] || { validpin "$out/cached-base-off-pin" && validpin "$out/cached-base-on-pin"; }; }' '    :'
pmut load-pincheck-first-only '{ validpin "$out/cached-base-off-pin" && validpin "$out/cached-base-on-pin"; }' '{ validpin "$out/cached-base-off-pin"; }'
pmut load-pincheck-last-only '{ validpin "$out/cached-base-off-pin" && validpin "$out/cached-base-on-pin"; }' '{ validpin "$out/cached-base-on-pin"; }'
pmut replay-rc-ignored '  [ "$rc" = 0 ] || { tail -5' '  true || { tail -5'
pmut replay-range-wide '-sweep "$pin:$pin" -j 1' '-sweep "1:$pin" -j 1'
pmut replay-call-dropped '  [ "$pinf" = raft ] || pinrun "$1" "$3" "$5"' '  :'
pmut base-pinsok-dropped '  pinsok base-off base-on || die' '  true || die'
pmut head-pinsok-dropped 'pinsok base-off base-on off on pad-off pad-on || die' 'true || die'
pmut pinsok-first-only '  for v in "$@"; do validpin' '  for v in "$1"; do validpin'
pmut pinsok-last-only '  for v in "$@"; do validpin' '  for v in "${@: -1}"; do validpin'
pmut pinsok-in-range-guard-off '  [ "$pinf" = pin ] || return 0' '  return 0'
pmut validpin-count-off '[ -f "$1" ] && [ "$(wc -l <"$1")" = 1 ] && grep' '[ -f "$1" ] && grep'
pmut validpin-any-seed 'grep -Eqx "$pin [0-9a-f]{64}"' 'grep -Eqx "[0-9]+ [0-9a-f]{64}"'
pmut sens-no-pin-lane '[ "$pinf" = raft ] || lanes="$lanes pin"' ':'
pmut sens-reads-raft 'grep -qx "$pin" "$out/sens-$pinf"' 'grep -qx "$pin" "$out/sens-raft"'
pmut hash-reads-raft '"$out/$v-$pinf")' '"$out/$v-raft")'
# fix round 1 (review 3890): the boundary, malformed-input, exit-code and per-element classes
pmut pin-range-plus1 '[ "$pin" -le "$nraft" ] || pinf=pin #' '[ "$pin" -le "$((nraft + 1))" ] || pinf=pin #'
pmut pin-range-minus1 '[ "$pin" -le "$nraft" ] || pinf=pin #' '[ "$pin" -le "$((nraft - 1))" ] || pinf=pin #'
pmut validpin-no-x 'grep -Eqx "$pin [0-9a-f]{64}"' 'grep -Eq "$pin [0-9a-f]{64}"'
pmut validpin-hash-any-length 'grep -Eqx "$pin [0-9a-f]{64}"' 'grep -Eqx "$pin [0-9a-f]+"'
pmut validpin-hash-upper 'grep -Eqx "$pin [0-9a-f]{64}"' 'grep -Eqx "$pin [0-9a-fA-F]{64}"'
pmut validpin-seed-suffix 'grep -Eqx "$pin [0-9a-f]{64}"' 'grep -Eqx "[0-9]*$pin [0-9a-f]{64}"'
pmut validpin-tail-any 'grep -Eqx "$pin [0-9a-f]{64}"' 'grep -Eqx "$pin [0-9a-f]{64}.*"'
pmut validpin-count-le1 '[ "$(wc -l <"$1")" = 1 ]' '[ "$(wc -l <"$1")" -le 1 ]'
pmut replay-rc-not2 '  [ "$rc" = 0 ] || { tail -5' '  [ "$rc" != 2 ] || { tail -5'
pmut replay-rc-lt2 '  [ "$rc" = 0 ] || { tail -5' '  [ "$rc" -lt 2 ] || { tail -5'
pmut replay-rc-not1 '  [ "$rc" = 0 ] || { tail -5' '  [ "$rc" != 1 ] || { tail -5'
for g in off on pad-off pad-on; do # base-off and base-on: the base pinsok checks them (equivalent)
  pmut "head-pinsok-no-$g" 'pinsok base-off base-on off on pad-off pad-on || die' "pinsok $(echo " $TAGS " | sed "s/ $g / /; s/^ //; s/ \$//") || die"
done

if [ -n "$fail" ]; then echo "hashcheck-basetest: FAIL"; exit 1; fi
echo "hashcheck-basetest: all PASS"
