#!/bin/bash
# sweep_lib_test.sh: tests for the verdict reader in scripts/sweep_lib.sh (DRIVERREC_PY: driver_records,
# driver_rec_verdict; CLASSLIB_PY: mangosim_bad, chunk_classes) and for the bash half: the target table (the raft-x2 row)
# and sweep_build's plain and BUILDTAGS branches, through a fake `go` that only logs and writes files. No real build,
# no VM, no heavy. Run from mangosim/:  bash scripts/sweep_lib_test.sh        (LIB=path tests another copy, for mutants)
# Covers the judge hosts' records (refactor step 15 PR-3): every malformed out/summary.jsonl shape raises naming the
# chunk (fail closed), and an ok record without a positive client_ops is vacuous, never ok.
set -u
command -v python3 > /dev/null 2>&1 || { echo "sweep_lib_test.sh: missing prerequisite 'python3'" >&2; exit 2; }
for tool in mktemp realpath sed; do
  command -v "$tool" > /dev/null 2>&1 || { echo "sweep_lib_test.sh: missing prerequisite '$tool'" >&2; exit 2; }
done
LIB=$(realpath "${LIB:-$(dirname -- "$0")/sweep_lib.sh}")  # default: the copy next to this test, from any cwd
T=$(mktemp -d "${TMPDIR:-/tmp}/sweep-lib-test.XXXXXX") || exit 1
trap 'rm -rf "$T"' EXIT

pass() { echo "ok   $1"; }
fail() { echo "FAIL $1"; BFAIL=1; }
eq() { if [ "$2" = "$3" ]; then pass "$1"; else fail "$1 (got '$2', want '$3')"; fi; }
BFAIL=0

# ---- lib (bash): the target table. raft-x2 carries MODFILE=targets/raft/modfiles/raft-x2.mod (raft-boltdb/v2 and raft-wal are
# required there, not in raft-main.mod) and BUILDTAGS=mangosim_x2 (the -store flag of store_x2.go exists only in
# that build); everything else about the row is raft-main's. Every other target keeps BUILDTAGS empty, so its
# guest image cannot change (the plain build command is the one it always was).
tgt() { # tgt TARGET VAR: the value target() left in VAR
  bash -c '. "$1"; TARGET=$2; target; printf "%s\n" "${'"$2"'-}"' _ "$LIB" "$1" "$2"
}
eq "raft-x2: MODFILE (raft-boltdb/v2 and raft-wal are in raft-x2.mod, not raft-main.mod)" "$(tgt raft-x2 MODFILE)" "targets/raft/modfiles/raft-x2.mod"
eq "raft-x2: BUILDTAGS (store_x2.go defines -store only in the mangosim_x2 build)" "$(tgt raft-x2 BUILDTAGS)" "mangosim_x2"
eq "raft-x2: PKG" "$(tgt raft-x2 PKG)" "./raftguest"
eq "raft-x2: KIND" "$(tgt raft-x2 KIND)" "mangosim"
eq "raft-x2: WASMNAME (the default, as raft-main)" "$(tgt raft-x2 WASMNAME)" "guest.wasm"
eq "raft-x2: DEF_SLOTS (as raft-main)" "$(tgt raft-x2 DEF_SLOTS)" "2"
eq "raft-x2: DEF_CHUNK (as raft-main)" "$(tgt raft-x2 DEF_CHUNK)" "900"
# DEF_ROOT is $MANGOSIM_SWEEP_BASE/<dir>, and the base is ${TMPDIR:-/tmp} when it is unset or empty (no
# machine path in the library; sweep12h.sh sets its own base, sweep12h_test.sh test 23).
tgtenv() { # tgtenv TARGET VAR ENV...: the value target() left in VAR, under `env ENV...` (-u NAME unsets NAME)
  local tg=$1 v=$2; shift 2
  env "$@" bash -c '. "$1"; TARGET=$2; target; printf "%s\n" "${'"$v"'-}"' _ "$LIB" "$tg"
}
eq "raft-x2: DEF_ROOT is the base's sweep-raft-x2" "$(tgtenv raft-x2 DEF_ROOT MANGOSIM_SWEEP_BASE=/b/base)" "/b/base/sweep-raft-x2"
eq "raft-x2: DEF_ROOT, base unset: under TMPDIR" "$(tgtenv raft-x2 DEF_ROOT -u MANGOSIM_SWEEP_BASE TMPDIR=/t/tmpd)" "/t/tmpd/sweep-raft-x2"
eq "raft-x2: DEF_ROOT, base and TMPDIR unset: under /tmp" "$(tgtenv raft-x2 DEF_ROOT -u MANGOSIM_SWEEP_BASE -u TMPDIR)" "/tmp/sweep-raft-x2"
eq "raft-x2: DEF_ROOT, base empty: under TMPDIR, never /sweep-raft-x2" "$(tgtenv raft-x2 DEF_ROOT MANGOSIM_SWEEP_BASE= TMPDIR=/t/tmpd)" "/t/tmpd/sweep-raft-x2"
eq "raft-x2: DEF_ROOT, base and TMPDIR empty: under /tmp" "$(tgtenv raft-x2 DEF_ROOT MANGOSIM_SWEEP_BASE= TMPDIR=)" "/tmp/sweep-raft-x2"
eq "raft-x2: DEF_ROOT, the base set beside TMPDIR wins" "$(tgtenv raft-x2 DEF_ROOT MANGOSIM_SWEEP_BASE=/b/base TMPDIR=/t/tmpd)" "/b/base/sweep-raft-x2"
# Every target: its root under the base, by its own unchanged directory name (raft keeps sweep12h), both
# with the base set and with the TMPDIR default; and the table writes every DEF_ROOT in the one allowed
# form, DEF_ROOT=$sweep_base/<dir>, once per target (a new row with a literal path fails here).
n_roots=0
for tg in $(bash -c '. "$1"; echo "$SWEEP_TARGETS"' _ "$LIB"); do
  d=sweep-$tg; [ "$tg" = raft ] && d=sweep12h
  eq "$tg: DEF_ROOT under a set base" "$(tgtenv "$tg" DEF_ROOT MANGOSIM_SWEEP_BASE=/b/base TMPDIR=/t/tmpd)" "/b/base/$d"
  eq "$tg: DEF_ROOT under the TMPDIR default" "$(tgtenv "$tg" DEF_ROOT -u MANGOSIM_SWEEP_BASE TMPDIR=/t/tmpd)" "/t/tmpd/$d"
  n_roots=$((n_roots + 1))
done
eq "DEF_ROOT: one row per target, each DEF_ROOT=\$sweep_base/<dir>" \
  "$(grep -o 'DEF_ROOT=[^;]*' "$LIB" | grep -c '^DEF_ROOT=\$sweep_base/sweep[-a-z0-9]*$')|$(grep -o 'DEF_ROOT=[^;]*' "$LIB" | grep -vc '^DEF_ROOT=\$sweep_base/sweep[-a-z0-9]*$')" "$n_roots|0"
[ "$n_roots" -gt 0 ] || fail "DEF_ROOT: SWEEP_TARGETS is empty, nothing was checked"
eq "raft-x2: GUEST_ARGS (the raft-family default, as raft-main)" "$(tgt raft-x2 GUEST_ARGS)" "$(tgt raft-main GUEST_ARGS)"
# SWEEP_TARGETS (the pre-flight's list) carries raft-x2, in target()'s order, right after raft-main.
LIST=$(bash -c '. "$1"; echo "$SWEEP_TARGETS"' _ "$LIB")
eq "SWEEP_TARGETS: raft-x2 sits after raft-main" "${LIST#*raft-main }" "raft-x2 etcdraft etcdraft-full nats nats-clock1h nats-wq-control nats-wq-masked nats-eio-control nats-eio-masked nutsdb bbolt rosedb badger nsq pebble paxi memberlist"
# BUILDTAGS is set for raft-x2 alone: a tag on another row would silently change that target's guest (its
# modfile does not hold the x2 stores), and a BUILDTAGS left in the caller's environment must not leak either
# (the nats MASK lesson: the table, not the environment, picks the guest).
for tg in $LIST; do
  [ "$tg" = raft-x2 ] && continue
  eq "$tg: BUILDTAGS empty (the default guest)" "$(tgt "$tg" BUILDTAGS)" ""
done
eq "raft-main: a BUILDTAGS in the caller's environment does not leak into the target" \
  "$(BUILDTAGS=mangosim_x2 bash -c '. "$1"; TARGET=raft-main; target; printf "%s\n" "${BUILDTAGS-}"' _ "$LIB")" ""

# ---- lib (bash): default_target_name and check_target_args. TARGET=pebble is the registry target whose
# defaults carry `-target pebble`; raft's carry no -target, so its ARGS is free. The table is the round-1
# review's class table: all four spellings, the LAST -target winning (Go's behaviour; a first-wins mutant
# must fail rows 3-4), the -- terminator (Go stops reading flags there), the flag-eats-value guard (bash
# cannot tell a value-taking flag from a boolean one, so ANY -word without = directly before a -target
# spelling makes ARGS unreadable and refuses), the dangling -target with no value, and the empty value.
# Words the Go parser would stop at (`-torn true -target pebble`, a stray word) pass here on purpose: bash
# cannot copy that parser, and sweepCmd refuses the leftover words instead (TestSweepRefusesLeftoverArguments,
# cmd/mangosim). ARGS is left unquoted: the callers split it on whitespace too (read -r -a).
cta() { # cta TARGET ARGS: check_target_args' rc, its stderr in $T/cta.err
  local rc=0
  ( TARGET=$1 ARGS=$2; . "$LIB"; check_target_args $2 ) > /dev/null 2> "$T/cta.err" || rc=$?
  echo "$rc"
}
dtn() { bash -c '. "$1"; TARGET=$2; printf "%s\n" "$(default_target_name)"' _ "$LIB" "$1"; }
eq "default_target_name: pebble (the registry target)" "$(dtn pebble)" "pebble"
eq "default_target_name: raft carries no -target" "$(dtn raft)" ""
eq "default_target_name: badger (the raft runner's family target)" "$(dtn badger)" "badger"
eq "default_target_name: rosedb (the raft runner's family target)" "$(dtn rosedb)" "rosedb"
eq "default_target_name: an unknown target carries none (fail closed as no check)" "$(dtn nosuch)" ""
eq "default_target_name: a GUEST_ARGS in the caller's environment is not read" \
  "$(GUEST_ARGS='-target nats' bash -c '. "$1"; TARGET=raft; printf "%s\n" "$(default_target_name)"' _ "$LIB")" ""
for row in \
  'pebble|-target pebble -servers 1 --target raft|2' \
  'pebble|-target pebble -servers 1 --target=raft|2' \
  'pebble|-target raft -target pebble|0' \
  'pebble|-target pebble -target raft|2' \
  'pebble|--target pebble|0' \
  'pebble|--target=pebble|0' \
  'pebble|-target=pebble|0' \
  'pebble|-fs -target pebble|2' \
  'pebble|-fs -target=pebble|2' \
  'pebble|-eio 0.0002 -target pebble|0' \
  'pebble|-target pebble -- -target raft|0' \
  'pebble|-torn true -target pebble|0' \
  'pebble|-servers 1 stray -target pebble|0' \
  'pebble|-target|2' \
  'pebble|-target pebble -target|2' \
  'pebble|-target=|2' \
  'pebble|-servers 1 -faults 4 -eio 0.00005|2' \
  'raft|-liveness -fs xfs|0' \
  'raft|-target pebble|0' \
  'badger|-target badger -servers 1 -eio 0.0002|0' \
  'badger|-target=badger|0' \
  'badger|--target badger -restart-max 3|0' \
  'badger|-target badger -target raft|2' \
  'badger|-target rosedb -servers 1|2' \
  'badger|-servers 1 -faults 4 -eio 0.0002 -torn|2' \
  'rosedb|-target rosedb -fs ext4|0' \
  'rosedb|-servers 1 -faults 4 -eio 0.0002 -torn -tornprofile ordered -fs ext4|2' \
  'rosedb|-target badger|2' \
; do
  IFS='|' read -r ct ca cw <<< "$row"
  eq "check_target_args TARGET=$ct ARGS='$ca': rc" "$(cta "$ct" "$ca")" "$cw"
done
has_cta() { # has_cta NAME PATTERN: the last cta row's stderr matches
  if grep -qF -- "$2" "$T/cta.err"; then pass "$1"; else fail "$1 (no '$2' in: $(head -c 200 "$T/cta.err"))"; fi
}
cta pebble '-target pebble -servers 1 --target raft' > /dev/null
has_cta "refusal names the wrong target (last wins)" "names target 'raft' instead"
cta pebble '-fs -target pebble' > /dev/null
has_cta "unreadable refusal names the flag word and why" "the word '-fs' before a -target may take it as its value"
cta pebble '-target pebble -target' > /dev/null
has_cta "dangling -target refusal names it" "ends in -target with no value"
cta pebble '-servers 1 -faults 4' > /dev/null
has_cta "missing-flag refusal names TARGET, the flag and ARGS" "ARGS='-servers 1 -faults 4' carries no -target flag"

# ---- lib (bash): seed_timeout_flags, the default per-seed wall limit both sweep scripts add to `mangosim sweep`
# (never to a judge host, which refuses the flag with a usage error). stf TARGET PREEMPT [VAR=val] ARGS...:
# target() then seed_timeout_flags PREEMPT on the explicit args; echoes "rc|flags", stderr in $T/stf.err
# (VAR=val words go to the environment, the rest are the effective guest args).
stf() {
  local tgt=$1 preempt=$2 out a; shift 2
  local ev=() av=()
  for a in "$@"; do case $a in [A-Za-z_]*=*) ev+=("$a") ;; *) av+=("$a") ;; esac; done
  out=$(env ${ev[@]+"${ev[@]}"} TARGET=$tgt bash -c '. "$1"; target; seed_timeout_flags "$2" ${@:3}; printf "%s\n" "${SEED_TIMEOUT_FLAGS[*]-}"' \
    _ "$LIB" "$preempt" ${av[@]+"${av[@]}"} 2> "$T/stf.err")
  echo "$?|$out"
}
stferr() { if grep -qF -- "$2" "$T/stf.err"; then pass "$1"; else fail "$1 (no '$2' in: $(head -c 200 "$T/stf.err"))"; fi; }
eq "seed_timeout_flags: raft (mangosim) gets the default 2m, no preempt" "$(stf raft 0)" "0|-seed-timeout 2m"
eq "seed_timeout_flags: preempt 1 adds the preempt flag" "$(stf raft 1)" "0|-seed-timeout 2m -seed-timeout-preempt"
for row in '-seed-timeout 30s' '-seed-timeout=30s' '--seed-timeout 30s' '--seed-timeout=30s'; do
  eq "seed_timeout_flags: the caller's '$row' wins" "$(stf raft 0 $row)" "0|"
done
eq "seed_timeout_flags: SWEEP_SEED_TIMEOUT=5m is honoured" "$(stf raft 0 SWEEP_SEED_TIMEOUT=5m)" "0|-seed-timeout 5m"
for v in "" 0; do
  eq "seed_timeout_flags: SWEEP_SEED_TIMEOUT='$v' adds nothing" "$(stf raft 1 SWEEP_SEED_TIMEOUT=$v)" "0|"
done
for bad in abc 2; do
  eq "seed_timeout_flags: SWEEP_SEED_TIMEOUT='$bad' is no Go duration: exits 2" "$(stf raft 0 SWEEP_SEED_TIMEOUT=$bad)" "2|"
done
eq "seed_timeout_flags: a natsim target is refused on a malformed knob too" "$(stf nats 0 SWEEP_SEED_TIMEOUT=abc)" "2|"
eq "seed_timeout_flags: a PREEMPT that is not 0 or 1 exits 2" "$(stf raft abc)" "2|"
# The table: KIND decides (mangosim only), and with SWEEP_SEED_TIMEOUT= every target's flags are empty — the
# argv the sweep binary sees is byte-identical to the one before the flag existed.
for tg in $LIST; do
  kind=$(tgt "$tg" KIND)
  want="-seed-timeout 2m -seed-timeout-preempt"; [ "$kind" = mangosim ] || want=""
  eq "seed_timeout_flags table: $tg (KIND=$kind) default" "$(stf "$tg" 1)" "0|$want"
  eq "seed_timeout_flags table: $tg with SWEEP_SEED_TIMEOUT= adds nothing (main's argv)" "$(stf "$tg" 0 SWEEP_SEED_TIMEOUT=)" "0|"
done

# ---- lib (bash): registry_targets_json, the classlib's registry list from `mangosim targets -json` (SWEEP_MANGOSIM:
# the mangosim the run itself uses). The fake mangosim answers only that command, with the real registry's shape
# (targets.All: memberlist, nsq, pebble, raft); FAKE_TJ (printf %b) is the raw answer to print, FAKE_TJ_RC its
# rc (a failing fake says why on stderr). The table: every malformed shape is refused, rc 2 with a one-line
# reason naming it — never accepted as an empty list, which would silently read every registry record through
# the summary parse. A well-formed name the old hand-listed tuple lacked is ACCEPTED (the JSON is the source),
# but a name with no sweep row (SWEEP_TARGETS) is refused: that is the registry-vs-table drift guard.
mkdir -p "$T/rgbin" "$T/rgdir"
cat > "$T/rgbin/mangosim" << 'GOEOF'
#!/bin/bash
# fake mangosim, `targets -json` only (registry_targets_json reads no other command of it)
if [ "$1" = targets ]; then
  if [ "${FAKE_TJ_RC:-0}" != 0 ]; then echo "boom (FAKE_TJ_RC=$FAKE_TJ_RC)" >&2; exit "$FAKE_TJ_RC"; fi
  if [ -n "${FAKE_TJ:-}" ]; then printf '%b' "$FAKE_TJ"; else printf '[{"name": "badger", "family": "raft"}, {"name": "memberlist"}, {"name": "nsq"}, {"name": "pebble"}, {"name": "raft"}, {"name": "rosedb", "family": "raft"}]\n'; fi
  exit 0
fi
echo "fake mangosim: not a sweep: $*" >&2
exit 3
GOEOF
chmod +x "$T/rgbin/mangosim"
[ -x "$T/rgbin/mangosim" ] || { echo "sweep_lib_test.sh: the fake mangosim is not executable" >&2; exit 2; }
pass "the fake mangosim for targets -json is in place and executable"
# rtj NAME WANT_RC WANT [FAKE_TJ] [FAKE_TJ_RC]: one registry_targets_json row against the fake. WANT is the
# whole stdout (rc 0) or a fixed substring of the one-line reason (rc 2); SWEEP_TARGETS comes from the lib.
rtj() {
  local n=$1 wrc=$2 want=$3 tj=${4:-} tjrc=${5:-0} out rc
  out=$(FAKE_TJ="$tj" FAKE_TJ_RC="$tjrc" SWEEP_MANGOSIM="$T/rgbin/mangosim" bash -c '. "$1"; registry_targets_json' _ "$LIB" 2> "$T/rtj.err")
  rc=$?
  if [ "$rc" = "$wrc" ] && { [ "$rc" = 0 ] && [ "$out" = "$want" ] || grep -qF -- "$want" "$T/rtj.err"; }; then
    pass "$n"
  else
    fail "$n (rc=$rc want $wrc; out='${out:0:90}'; err='$(head -c 160 "$T/rtj.err" | tr '\n' ' ')')"
  fi
}
# accepted answers (rc 0): the real shape, printed back as one normalised JSON line
rtj "registry_targets_json: the real shape (targets.All) rc 0" 0 '[{"name": "badger", "family": "raft"}, {"name": "memberlist"}, {"name": "nsq"}, {"name": "pebble"}, {"name": "raft"}, {"name": "rosedb", "family": "raft"}]'
rtj "registry_targets_json: an unknown but well-formed name is accepted (the JSON is the source, not the old tuple: badger has a sweep row)" 0 '[{"name": "badger"}]' '[{"name":"badger"}]'
rtj "registry_targets_json: an extra element field is kept (mangosim's shape is additive)" 0 '[{"name": "pebble", "x": 1}]' '[{"name":"pebble","x":1}]'
rtj "registry_targets_json: CRLF is accepted (json.load reads it as whitespace; the re-print drops it)" 0 '[{"name": "pebble"}]' '[{"name":"pebble"}]\r\n'
rtj "registry_targets_json: surrounding whitespace is accepted" 0 '[{"name": "pebble"}]' ' [{"name":"pebble"}] '
# refused answers (rc 2, one line naming the shape): mangosim itself, then every malformed output
rtj "registry_targets_json: mangosim exits 1: rc 2, the rc and its stderr named" 2 "exited 1: boom (FAKE_TJ_RC=1)" "" 1
rtj "registry_targets_json: empty output: rc 2" 2 "printed no JSON" '\n'
rtj "registry_targets_json: whitespace-only output: rc 2" 2 "the JSON does not load" ' '
rtj "registry_targets_json: truncated JSON: rc 2" 2 "the JSON does not load" '[{"name":"peb'
rtj "registry_targets_json: a prefix of the JSON: rc 2" 2 "the JSON does not load" '[{"na'
rtj "registry_targets_json: two words (not JSON): rc 2" 2 "the JSON does not load" 'pebble nsq'
rtj "registry_targets_json: a trailing # comment: rc 2" 2 "the JSON does not load" '[{"name":"pebble"}] # the list'
rtj "registry_targets_json: a JSON object, not an array: rc 2" 2 "not a JSON array" '{"name":"pebble"}'
rtj "registry_targets_json: the empty array: rc 2 (never an empty list)" 2 "the array is empty" '[]'
rtj "registry_targets_json: an element that is not an object: rc 2" 2 "an element is not an object" '["pebble"]'
rtj "registry_targets_json: an element without name: rc 2" 2 "has no non-empty string name" '[{"nam":"pebble"}]'
rtj "registry_targets_json: name an empty string: rc 2" 2 "has no non-empty string name" '[{"name":""}]'
rtj "registry_targets_json: name a number: rc 2" 2 "has no non-empty string name" '[{"name":3}]'
# the drift guard (every registry name must have a sweep row): a name in SWEEP_TARGETS passes (rows above),
# a name without one is refused naming it — a prefix of a row name, a two-word name, or a bare outsider
rtj "registry_targets_json: a name with no sweep row: rc 2, named (the drift guard)" 2 "nosuchrow is in the registry but has no sweep row" '[{"name":"memberlist"},{"name":"nosuchrow"}]'
rtj "registry_targets_json: a prefix of a row name is not a row: rc 2" 2 "pebbl is in the registry but has no sweep row" '[{"name":"pebbl"}]'
rtj "registry_targets_json: a two-word name is no row: rc 2" 2 "pebble nsq is in the registry but has no sweep row" '[{"name":"pebble nsq"}]'
# the guard walks every name, not only the last (or the first): the unrowed name first and in the middle of
# a multi-name array is refused too, and two unrowed names are both named in the one refusal
rtj "registry_targets_json: a name with no sweep row first of three: rc 2, named (the guard is not last-only)" 2 "nosuchrow is in the registry but has no sweep row" '[{"name":"nosuchrow"},{"name":"memberlist"},{"name":"nsq"}]'
rtj "registry_targets_json: a name with no sweep row in the middle: rc 2, named" 2 "nosuchrow is in the registry but has no sweep row" '[{"name":"memberlist"},{"name":"nosuchrow"},{"name":"nsq"}]'
rtj "registry_targets_json: two names with no sweep row: rc 2, both named" 2 "nosuchrowa, nosuchrowb is in the registry but has no sweep row" '[{"name":"nosuchrowa"},{"name":"nosuchrowb"}]'
# the set is the names minus the default target (raft): only the default in the answer is an empty set,
# refused the same way (never silently demote every registry record to the summary parse); any non-default
# name passes, alone or next to raft — the {0, 1, 2} non-default names boundary, with and without raft
rtj "registry_targets_json: only the default target (raft): rc 2 (the set after keeping it out would be empty)" 2 "the set after keeping it out would be empty" '[{"name":"raft"}]'
rtj "registry_targets_json: one non-default name, no raft: rc 0" 0 '[{"name": "pebble"}]' '[{"name":"pebble"}]'
rtj "registry_targets_json: the default target plus one non-default name: rc 0 (a set of one)" 0 '[{"name": "raft"}, {"name": "pebble"}]' '[{"name":"raft"},{"name":"pebble"}]'
rtj "registry_targets_json: two non-default names: rc 0" 0 '[{"name": "pebble"}, {"name": "nsq"}]' '[{"name":"pebble"},{"name":"nsq"}]'
# SWEEP_MANGOSIM itself: unset, or not an executable file (a directory), both fail closed
out=$(bash -c '. "$1"; registry_targets_json' _ "$LIB" 2> "$T/rtj.err"); rc=$?
eq "registry_targets_json: no SWEEP_MANGOSIM: rc 2" "$rc" 2
checkrtj() { if grep -qF -- "$2" "$T/rtj.err"; then pass "$1"; else fail "$1 (no '$2' in: $(head -c 160 "$T/rtj.err"))"; fi; }
checkrtj "registry_targets_json: no SWEEP_MANGOSIM: the reason names it" "SWEEP_MANGOSIM is not set"
out=$(SWEEP_MANGOSIM="$T/rgdir" bash -c '. "$1"; registry_targets_json' _ "$LIB" 2> "$T/rtj.err"); rc=$?
eq "registry_targets_json: SWEEP_MANGOSIM a directory: rc 2" "$rc" 2
checkrtj "registry_targets_json: SWEEP_MANGOSIM a directory: the reason names the rc" "exited 126"

# ---- lib (bash): sweep_build's plain and BUILDTAGS branches, through a fake `go` that logs every invocation
# and has the side effects a real one would (mkoverlay's flags on stdout for `run`, the -o file of a `build`).
# The fake must be the go the lib finds: asserted first, so a broken PATH prepend can never run a real go build.
mkdir -p "$T/fakego" "$T/src"   # $T/src: an empty checkout; ./raftguest has no build.sh or go.mod, so both
                                 # targets take the plain/ BUILDTAGS branches of sweep_build
cat > "$T/fakego/go" << 'GOEOF'
#!/bin/bash
# fake go: one log line per invocation (the GOOS/GOARCH of the call, then the argv), then the side effect.
echo "GOOS=${GOOS-unset} GOARCH=${GOARCH-unset} go $*" >> "$GO_LOG"
case $1 in
  run)   o=; while [ $# -gt 0 ]; do case $1 in -o) o=$2 ;; esac; shift; done
         echo "-modfile=$o/mangosim.mod -overlay=$o/overlay.json" ;;
  build) o=; while [ $# -gt 0 ]; do case $1 in -o) o=$2 ;; esac; shift; done
         [ -n "$o" ] && echo fake > "$o" ;;
esac
exit 0
GOEOF
chmod +x "$T/fakego/go"
GO_LOG=$T/go.log
# Assembled at run time, as sweep12h_test.sh's W18A: this file never names the guest OS literally, so
# sweep12h_test.sh's test 18 (which scopes by that word anywhere in a file) leaves its fixtures alone.
W18A='GOOS=wa'"sip1"
# The fake must be the executable go the lib finds: asserted fatally (retro 2026-11-07 06: a test that
# fakes a tool refuses to run unless the fake is the one `command -v` finds — and this bash's command -v
# reports a NON-executable match, so the executable bit is asserted separately), BEFORE any build_of/
# build_vars below, so a broken PATH prepend (fake missing or not executable) can never fall through to a
# real `go build`.
fakego=$(PATH="$T/fakego:$PATH" command -v go) || fakego=
if [ ! -e "$T/fakego/go" ]; then
  why="the fake is missing"
elif [ ! -x "$T/fakego/go" ]; then
  why="the fake is not executable (command -v still reports '${fakego:-none}')"
elif [ "$fakego" != "$T/fakego/go" ]; then
  why="command -v finds '${fakego:-none}' instead"
else
  why=
fi
if [ -n "$why" ]; then
  fail "the fake go is the executable go on PATH ($why)"
  echo "sweep_lib_test.sh: the fake go is not the executable go on PATH ($why); stopping before any sweep_build call" >&2
  exit 2
fi
pass "the fake go is the executable go on PATH (the suite exits 2 before any build when it is not)"

# build_of TARGET DIR: sweep_build of TARGET into DIR (under the fake go); echoes its rc, the log in $GO_LOG.
build_of() {
  rm -rf "$2"; mkdir -p "$2"; : > "$GO_LOG"
  PATH="$T/fakego:$PATH" GO_LOG="$GO_LOG" bash -c '. "$1"; TARGET=$2; target; sweep_build "$3" "$4" "$4/$WASMNAME"' \
    _ "$LIB" "$1" "$T/src" "$2" > "$T/build.out" 2>&1
  echo $?
}

# The plain branch carries -trimpath -buildvcs=false like every other branch (the plan document:
# path-independent wasm, so the same tree and toolchain give the same image and traces on every box); the command
# is otherwise the pre-raft-x2 one: no -tags, no overlay step, MODFILE threaded.
rc=$(build_of raft-main "$T/bm")
eq "raft-main: sweep_build rc (fake go)" "$rc" 0
eq "raft-main: guest build command (path-independent)" "$(sed -n 1p "$GO_LOG")" \
  "${W18A} GOARCH=wasm go build -trimpath -buildvcs=false -modfile=targets/raft/modfiles/raft-main.mod -o $T/bm/guest.wasm ./raftguest"
eq "raft-main: host build command unchanged" "$(sed -n 2p "$GO_LOG")" \
  "GOOS=unset GOARCH=unset go build -o $T/bm/mangosim ./cmd/mangosim"
eq "raft-main: no third go invocation (no overlay)" "$(wc -l < "$GO_LOG")" 2
rc=$(build_of raft "$T/br")
eq "raft: sweep_build rc (fake go)" "$rc" 0
eq "raft: guest build command (path-independent)" "$(sed -n 1p "$GO_LOG")" \
  "${W18A} GOARCH=wasm go build -trimpath -buildvcs=false -modfile=targets/raft/modfiles/raft-4c8f61a.mod -o $T/br/raft.wasm ./raftguest"

# The BUILDTAGS branch builds as pilot-a2's gw() does: the compat overlay of the target's modfile into a dir
# under BINDIR, then the overlay flags plus -trimpath -buildvcs=false -tags mangosim_x2 on the guest build.
rc=$(build_of raft-x2 "$T/bx")
eq "raft-x2: sweep_build rc (fake go)" "$rc" 0
eq "raft-x2: the overlay is made from the target's modfile into a dir under BINDIR" "$(sed -n 1p "$GO_LOG")" \
  "GOOS=unset GOARCH=unset go run ./compat/mkoverlay -guest -modfile targets/raft/modfiles/raft-x2.mod -o $T/bx/overlay"
eq "raft-x2: guest build = overlay flags + -trimpath -buildvcs=false -tags mangosim_x2" "$(sed -n 2p "$GO_LOG")" \
  "${W18A} GOARCH=wasm go build -trimpath -buildvcs=false -modfile=$T/bx/overlay/mangosim.mod -overlay=$T/bx/overlay/overlay.json -tags mangosim_x2 -o $T/bx/guest.wasm ./raftguest"
eq "raft-x2: host build command unchanged" "$(sed -n 3p "$GO_LOG")" \
  "GOOS=unset GOARCH=unset go build -o $T/bx/mangosim ./cmd/mangosim"
check_file() { if [ -s "$2" ]; then pass "$1"; else fail "$1 ($2 is empty or missing)"; fi; }
check_file "raft-x2: the guest wasm was written (not a stale one)" "$T/bx/guest.wasm"
check_file "raft-x2: the host binary was written" "$T/bx/mangosim"

# The remaining sweep_build branches (moved from sweep12h_test.sh's test 17 in #640 round 1: one fake-go
# harness per library). etcdraft is a plain-package target with no MODFILE — the branch that built untrimmed
# before the plan document; myadapter (own go.mod, no build.sh) and myadapter2 (build.sh
# owns the wasm; sweep_build runs no guest go build there) have no table row, so build_vars drives them with
# the table vars overridden. The rc checked is sweep_build's own (build_of echoes it before anything else
# runs), and the fake-is-the-go-on-PATH assertion above covers every case here.
mkdir -p "$T/src/adapters/etcdraft" "$T/src/myadapter/guest" "$T/src/myadapter2"
: > "$T/src/myadapter/go.mod"
cat > "$T/src/myadapter2/build.sh" << 'BSEOF'
#!/bin/bash
echo "build.sh $*" >> "$GO_LOG"
echo fake > "$1"
BSEOF
chmod +x "$T/src/myadapter2/build.sh"
build_vars() { # build_vars TARGET VARS DIR: build_of with VARS evaluated after target() (the branches no
               # table row reaches); echoes sweep_build's rc, the go log in $GO_LOG
  rm -rf "$3"; : > "$GO_LOG"
  PATH="$T/fakego:$PATH" GO_LOG="$GO_LOG" bash -c '. "$1"; TARGET=$2; target; eval "$3"; sweep_build "$4" "$5" "$5/$WASMNAME"' \
    _ "$LIB" "$1" "$2" "$T/src" "$3" > "$T/build.out" 2>&1
  echo $?
}
# (a) plain package, MODFILE unset (etcdraft's shape): flags, then -o, then PKG, nothing else
rc=$(build_of etcdraft "$T/be")
eq "etcdraft: sweep_build rc (fake go)" "$rc" 0
eq "etcdraft: guest argv, exactly (the branch that built untrimmed before the trimpath plan)" "$(sed -n 1p "$GO_LOG")" \
  "${W18A} GOARCH=wasm go build -trimpath -buildvcs=false -o $T/be/guest.wasm ./adapters/etcdraft"
eq "etcdraft: host argv, exactly (neither flag)" "$(sed -n 2p "$GO_LOG")" \
  "GOOS=unset GOARCH=unset go build -o $T/be/mangosim ./cmd/mangosim"
eq "etcdraft: two go invocations, no overlay step" "$(wc -l < "$GO_LOG")" 2
# (b) an adapter that is its own module (go.mod, no build.sh): built from inside PKG, ./guest
rc=$(build_vars etcdraft 'PKG=./myadapter' "$T/bg")
eq "own go.mod: sweep_build rc (fake go)" "$rc" 0
eq "own go.mod: guest argv, exactly" "$(sed -n 1p "$GO_LOG")" \
  "${W18A} GOARCH=wasm go build -trimpath -buildvcs=false -o $T/bg/guest.wasm ./guest"
eq "own go.mod: the host build follows, plain" "$(sed -n 2p "$GO_LOG")" \
  "GOOS=unset GOARCH=unset go build -o $T/bg/mangosim ./cmd/mangosim"
# (c) an adapter with its own build.sh: sweep_build runs no guest go build itself (build.sh owns the wasm)
rc=$(build_vars etcdraft 'PKG=./myadapter2' "$T/bd")
eq "build.sh: sweep_build rc (fake go)" "$rc" 0
eq "build.sh: no direct guest go build (build.sh's own line, then the host build only)" "$(wc -l < "$GO_LOG")" 2
eq "build.sh: build.sh gets the output path" "$(sed -n 1p "$GO_LOG")" "build.sh $T/bd/guest.wasm"
eq "build.sh: the only go call is the host build" "$(sed -n 2p "$GO_LOG")" \
  "GOOS=unset GOARCH=unset go build -o $T/bd/mangosim ./cmd/mangosim"

# The judge-host records (driver.Main's out/summary.jsonl, refactor step 15 PR-3): the python cases below write
# their own chunks under DRVT, one per malformed shape, and read them through driver_records.
mkdir -p "$T/drv"
export DRVT=$T/drv

# 6. (#884 r1 item 1, widened to the registry targets) the oracle: for every mangosim target without a registry
# target of its own (raft and its family: records target raft), the head's reader and main's reader
# (scripts/testdata/sweep-classlib-main.py, a verbatim copy of origin/main's CLASSLIB_PY heredoc; regenerate with
#   git show origin/main:scripts/sweep_lib.sh | awk '/read -r -d .. CLASSLIB_PY <<.CLASSLIB_EOF./{f=1;next} /^CLASSLIB_EOF$/{f=0} f' > scripts/testdata/sweep-classlib-main.py
# ) give byte-identical classes on the same records — violating and inconclusive ones alike. Since refactor step 15
# PR-4 the head reads every bad record's classes field, and main's reader is the old summary parse it replaces: the
# agree-rows are the existing fixtures (the field lists what the summary lists), and the divergent fixture (6c,
# CHUNK_RAFTDIV) is where the field wins — its classes field omits a kind the summary lists, and only the field may
# decide. The records carry the PR-4 fields (the tag fields on every record, client_ops on a clean one, classes on a
# bad one), which mangosim_records requires; the raft record's inconclusive reason is free text, which a leaked "~" arm
# would turn into a class. The pebble chunk (6b) holds the registry-target side of the boundary.
mkdir -p "$T/chunkraft/out/raft/img/sh" "$T/chunkpeb/out/pebble/img/sh" "$T/chunkml/out/memberlist/img/sh" "$T/chunkraftdiv/out/raft/img/sh"
{
  echo '{"seed":7,"target":"raft","ok":false,"violations":2,"classes":["log matching","election safety"],"amnesia_tagged":0,"amnesia_untagged":2,"liveness_damaged":false,"summary":"steps=120 ops=80 terms=3 VIOLATIONS=2: log matching: entry 5 differs | election safety: term 3 voted twice"}'
  echo '{"seed":8,"target":"raft","ok":false,"violations":0,"inconclusive":["the trace ended at 1m0s before the partition healed: reachability unknown"],"amnesia_tagged":0,"amnesia_untagged":0,"liveness_damaged":false,"summary":"ops=9 INCONCLUSIVE"}'
  echo '{"seed":9,"target":"raft","ok":true,"violations":0,"client_ops":40,"amnesia_tagged":0,"amnesia_untagged":0,"liveness_damaged":false,"summary":"ops=40 ok_w=2"}'
} > "$T/chunkraft/out/raft/img/sh/summary.jsonl"
{
  echo '{"seed":4,"target":"pebble","ok":false,"violations":1,"classes":["store recovery","unlisted-class"],"amnesia_tagged":0,"amnesia_untagged":1,"liveness_damaged":false,"summary":"ops=51 kit_ops=51 VIOLATIONS=1: store recovery: wal replay lost committed data"}'
  echo '{"seed":5,"target":"pebble","ok":false,"violations":0,"inconclusive":["restart-failed: the guest exited on ENOSPC before the check could re-read the store"],"amnesia_tagged":0,"amnesia_untagged":0,"liveness_damaged":false,"summary":"ops=12 kit_ops=12 INCONCLUSIVE"}'
} > "$T/chunkpeb/out/pebble/img/sh/summary.jsonl"
# 7. memberlist records read from their own fields: the classes field (the summary's "N violation(s): c, c" has no
# VIOLATIONS= list) and the warning classes as ~ classes. A bad record without the field is not readable at all any
# more (mangosim_records raises on it): the "unparsed" fallback is gone with the summary parse.
{
  echo '{"seed":1,"target":"memberlist","ok":true,"violations":0,"client_ops":35,"amnesia_tagged":0,"amnesia_untagged":0,"liveness_damaged":false,"summary":"ops=35 joins=5/109 events=30 end=1m0s: ok"}'
  echo '{"seed":2,"target":"memberlist","ok":false,"violations":7,"classes":["false-death","convergence"],"amnesia_tagged":0,"amnesia_untagged":7,"liveness_damaged":false,"summary":"ops=56 joins=8/109 events=48 end=1m0s: 7 violation(s): false-death, convergence"}'
  echo '{"seed":3,"target":"memberlist","ok":false,"violations":0,"inconclusive":["unknown-fault"],"amnesia_tagged":0,"amnesia_untagged":0,"liveness_damaged":false,"summary":"ops=42 joins=8/109 events=34 end=1m0s: INCONCLUSIVE: unknown-fault: the trace plans a fault this checker does not model, so reachability is unknown: x"}'
} > "$T/chunkml/out/memberlist/img/sh/summary.jsonl"
# 8. nsq records (targets/nsq, refactor step 6-b), in the shard.Record shape targets/nsq's Outcome writes: the summary
# is the nsqsim seed line's middle ("<counters> [known=<ids>] end=<t>: <verdict>"). nsq joined the registry, so its
# records read as every registry target's (the arm above), not through an nsq-specific path: seed 2's classes field,
# seed 3's warning as a ~ class, and seed 4 — known, which the nsqsim judge host printed as a KNOWN line, never CLASS
# — keeps its classes field's class (the field is authoritative; the registry reader has no known special case); seed
# 6 errored adds nothing.
mkdir -p "$T/chunknsq/out/nsq/img/sh"
NSQC='ops=200 puts=200 acked=200 (in trace 200) recv=200 dups=0 effects=200 drained=true done=true'
{
  echo '{"seed":1,"target":"nsq","ok":true,"violations":0,"client_ops":200,"amnesia_tagged":0,"amnesia_untagged":0,"liveness_damaged":false,"summary":"'"$NSQC"' end=41.5s: ok"}'
  echo '{"seed":2,"target":"nsq","ok":false,"violations":2,"classes":["ack-without-effect","duplicate-effect"],"amnesia_tagged":0,"amnesia_untagged":2,"liveness_damaged":false,"summary":"'"$NSQC"' end=41.5s: 3 violation(s): ack-without-effect, duplicate-effect"}'
  echo '{"seed":3,"target":"nsq","ok":false,"violations":0,"inconclusive":["nsqd stalled"],"amnesia_tagged":0,"amnesia_untagged":0,"liveness_damaged":false,"summary":"'"$NSQC"' end=41.5s: INCONCLUSIVE: nsqd stalled: topic message-id generation failed"}'
  echo '{"seed":4,"target":"nsq","ok":false,"violations":1,"classes":["ack-without-effect"],"known":["nsq-row"],"amnesia_tagged":0,"amnesia_untagged":1,"liveness_damaged":false,"summary":"'"$NSQC"' known=nsq-row end=41.5s: 1 violation(s): ack-without-effect"}'
  echo '{"seed":6,"target":"nsq","ok":false,"error":"vacuous: ops=0 puts=0 acked=0 (in trace 0) recv=0 dups=0 effects=0 drained=false done=false: 1 violation(s): vacuous run","amnesia_tagged":0,"amnesia_untagged":0,"liveness_damaged":false}'
} > "$T/chunknsq/out/nsq/img/sh/summary.jsonl"
# 6c. the divergent fixture: the field wins over the summary parse, visibly. The same violating seed as chunkraft's,
# with its classes field missing the election-safety kind its summary lists.
{
  echo '{"seed":11,"target":"raft","ok":false,"violations":2,"classes":["log matching"],"amnesia_tagged":0,"amnesia_untagged":2,"liveness_damaged":false,"summary":"steps=120 ops=80 terms=3 VIOLATIONS=2: log matching: entry 5 differs | election safety: term 3 voted twice"}'
} > "$T/chunkraftdiv/out/raft/img/sh/summary.jsonl"
export CLASSLIB_MAIN="$(dirname "$(realpath "$0")")/testdata/sweep-classlib-main.py"  # the repo's fixture, never a mutant's copy
export CHUNK_RAFT="$T/chunkraft" CHUNK_PEB="$T/chunkpeb" CHUNK_ML="$T/chunkml" CHUNK_NSQ="$T/chunknsq" CHUNK_RAFTDIV="$T/chunkraftdiv"

# The python cases run with the library's CLASSLIB_PY (sourced from LIB) in front of them; one "ok   NAME" or
# "FAIL NAME" line each, rc 1 on any FAIL. The env is what sweep12h.sh exports for every invocation: the
# registry list as `mangosim targets -json` prints it (the real shape — raft INCLUDED, so the raft-chunk oracle
# below pins that the reader's set keeps the default target out) and the shell's one driver list.
REGJSON='[{"name": "badger", "family": "raft"}, {"name": "memberlist"}, {"name": "nsq"}, {"name": "pebble"}, {"name": "raft"}, {"name": "rosedb", "family": "raft"}]'
bash -c '. "$1" || exit 2; printf "%s\n" "$CLASSLIB_PY"; cat "$2"' _ "$LIB" /dev/stdin > "$T/t.py" << 'PY'
import os
FAILS = []
def eq(name, got, want):
    if got == want:
        print("ok   " + name)
    else:
        print("FAIL %s (got %r, want %r)" % (name, got, want)); FAILS.append(name)
E = os.environ

# 0. the classlib's own lists come from the environment (one list each, no python copy): DRIVERS from
# SWEEP_DRIVERS, REGISTRY_TARGETS from SWEEP_REGISTRY_JSON — whose JSON holds raft, the default target,
# while the set must not (every guest run without -target writes target raft and keeps the summary parse;
# the raft-chunk oracle 6 below reads the same fixtures through that exclusion).
eq("DRIVERS: the shell list through SWEEP_DRIVERS", DRIVERS, ("natsim", "paxisim"))
eq("DRIVER_TARGET: one record target per shell DRIVERS kind", sorted(DRIVER_TARGET), sorted(DRIVERS))
eq("REGISTRY_TARGETS: the JSON's names, the default target (raft) kept out", sorted(REGISTRY_TARGETS), ["badger", "memberlist", "nsq", "pebble", "rosedb"])
eq("FAMILIES: the -json \"family\" pairs, {family entry: its runner}", FAMILIES, {"badger": "raft", "rosedb": "raft"})
eq("judged_by: a family entry reads as its runner's, every other name as itself", [judged_by(n) for n in ("badger", "rosedb", "raft", "pebble", "nosuch")], ["raft", "raft", "raft", "pebble", "nosuch"])

import json
def chunk(name, data):
    # a judge-host chunk dir under DRVT whose out/summary.jsonl holds data (bytes; None: no file, "DIR": a directory)
    d = os.path.join(E["DRVT"], name)
    os.makedirs(os.path.join(d, "out"))
    p = os.path.join(d, "out", "summary.jsonl")
    if data == "DIR":
        os.mkdir(p)
    elif data is not None:
        open(p, "wb").write(data)
    return d
def raises(name, d, kind, want):
    try:
        driver_records(d, kind)
        eq(name, "no raise", "raise containing %r" % want)
    except ValueError as e:
        eq(name, (want in str(e), d in str(e)), (True, True))
def eqtry(name, f, want):
    # an eq row over driver_records, wrapped: a mutant that makes the reader raise on an accepting row
    # must FAIL that row and let the rest of the section run, never abort it with 0 FAIL lines (any
    # exception, not only ValueError: a bent reader can also die on its own subscripting)
    try:
        got = f()
    except Exception as e:
        print("FAIL %s (raised %r)" % (name, e)); FAILS.append(name)
    else:
        eq(name, got, want)
OKR = '{"seed":1,"target":"nats","ok":true,"virt_end":"20s","client_ops":210}'
# 1. the malformed table: each shape is a fail-closed raise naming the chunk (never read as fewer or no records).
raises("missing records (log-only chunk, or never started): raise naming the chunk", chunk("none", None), "natsim", "neither a classes file nor out/summary.jsonl")
raises("directory in the file's place", chunk("dir", "DIR"), "natsim", "not a file")
raises("empty summary.jsonl", chunk("empty", b""), "natsim", "empty")
raises("truncated last line (no newline)", chunk("trunc", (OKR + "\n" + OKR[:30]).encode()), "natsim", "truncated")
raises("CRLF line end", chunk("crlf", (OKR + "\r\n").encode()), "natsim", "surrounding whitespace")
raises("trailing space", chunk("tsp", (OKR + " \n").encode()), "natsim", "surrounding whitespace")
raises("trailing # comment", chunk("cmt", (OKR + " # note\n").encode()), "natsim", "not one JSON record")
raises("# comment glued on", chunk("cmt2", (OKR + "#note\n").encode()), "natsim", "not one JSON record")
raises("empty line", chunk("blank", (OKR + "\n\n").encode()), "natsim", "blank line")
raises("two words (two records on one line)", chunk("two", (OKR + OKR + "\n").encode()), "natsim", "not one JSON record")
raises("not an object", chunk("arr", b"[1]\n"), "natsim", "not a JSON object")
raises("unknown target", chunk("unk", (OKR.replace('"nats"', '"raft"') + "\n").encode()), "natsim", "target 'raft'")
raises("prefix of the target", chunk("pre", (OKR.replace('"nats"', '"nat"') + "\n").encode()), "natsim", "target 'nat'")
raises("extension of the target", chunk("ext", (OKR.replace('"nats"', '"natsx"') + "\n").encode()), "natsim", "target 'natsx'")
raises("the other judge host's target", chunk("oth", (OKR + "\n").encode()), "paxisim", "target 'nats'")
raises("no target", chunk("notg", b'{"seed":1,"ok":true}\n'), "natsim", "target None")
raises("seed a string", chunk("sstr", (OKR.replace('"seed":1', '"seed":"1"') + "\n").encode()), "natsim", "seed '1'")
raises("seed negative", chunk("sneg", (OKR.replace('"seed":1', '"seed":-1') + "\n").encode()), "natsim", "seed -1")
raises("a judge host without a record target", chunk("nokind", (OKR + "\n").encode()), "xyzsim", "no record target")
raises("seed twice", chunk("dup", (OKR + "\n" + OKR + "\n").encode()), "natsim", "seed 1 twice")
# 1b. the record fields (check_record, #1105 round 1): a mistyped or a contradicting value raises, naming the
# field and the line (the review's five probe records each raise: the ok-with rows are probes 1 and 2, the
# violations mistypes are probe 3, the classes-without-count row is probe 4 and the inconclusive mistype is
# probe 5). The crash shape (violations > 0, no classes) is not among them: it is the driver's unclassified
# record and must keep reading bad, unrecognised — the check is one-directional. Each list field's
# non-string-element row carries a truthy element, so a mutant that drops the isinstance half and keeps
# the emptiness half dies too. An error beside a violation count or classes raises (driver.go's record
# writes an errored run as Seed, Target and Error alone, before tallying); error with violations 0 and
# classes [] keeps reading errored, and an empty-string error is no error (falsy: the crash shape beside
# it reads bad, unrecognised). The errored rows carry ok false; the three ok-absent rows (errv1nook,
# errclsnook, errbothnook — review #1152's shape, a record whose writer dropped ok entirely) pin that
# the guard must not require an ok field beside the error (Z14 plants `and "ok" in rec` and dies on them).
raises("ok a string", chunk("okstr", (OKR.replace('"ok":true', '"ok":"yes"') + "\n").encode()), "natsim", "ok 'yes' is not a bool")
raises("ok an int", chunk("okint", (OKR.replace('"ok":true', '"ok":1') + "\n").encode()), "natsim", "ok 1 is not a bool")
raises("ok null", chunk("oknull", (OKR.replace('"ok":true', '"ok":null') + "\n").encode()), "natsim", "ok None is not a bool")
raises("ok true with classes (probe 1)", chunk("okcls", (OKR[:-1] + ',"classes":["lost ack"]}\n').encode()), "natsim", "ok with classes")
raises("ok true with known (probe 2)", chunk("okknown", (OKR[:-1] + ',"known":["x"]}\n').encode()), "natsim", "ok with known")
raises("ok true with inconclusive", chunk("okinc", (OKR[:-1] + ',"inconclusive":["w"]}\n').encode()), "natsim", "ok with inconclusive")
raises("ok true with error", chunk("okerr", (OKR[:-1] + ',"error":"boom"}\n').encode()), "natsim", "ok with error")
raises("ok true with violations", chunk("okviol", (OKR[:-1] + ',"violations":1}\n').encode()), "natsim", "ok with violations")
raises("violations a string (probe 3)", chunk("vstr", (OKR[:-1] + ',"violations":""}\n').encode()), "natsim", "violations '' is not a non-negative int")
raises("violations a bool (probe 3)", chunk("vbool", (OKR[:-1] + ',"violations":true}\n').encode()), "natsim", "violations True is not a non-negative int")
raises("violations a list (probe 3)", chunk("vlist", (OKR[:-1] + ',"violations":[]}\n').encode()), "natsim", "violations [] is not a non-negative int")
raises("violations null (probe 3)", chunk("vnull", (OKR[:-1] + ',"violations":null}\n').encode()), "natsim", "violations None is not a non-negative int")
raises("violations negative", chunk("vneg", ('{"seed":1,"target":"nats","ok":false,"violations":-1}\n').encode()), "natsim", "violations -1 is not a non-negative int")
raises("classes without violations (probe 4)", chunk("clsnov", ('{"seed":1,"target":"nats","ok":false,"inconclusive":["x"],"classes":["lost ack"]}\n').encode()), "natsim", "with violations None (classes need violations > 0)")
raises("classes with violations 0 (the boundary's raising side)", chunk("clszero", ('{"seed":1,"target":"nats","ok":false,"violations":0,"classes":["lost ack"]}\n').encode()), "natsim", "with violations 0 (classes need violations > 0)")
raises("classes a string", chunk("clsstr", ('{"seed":1,"target":"nats","ok":false,"violations":1,"classes":"lost ack"}\n').encode()), "natsim", "classes 'lost ack' is not a list of non-empty strings")
raises("classes with an empty string", chunk("clsempty", ('{"seed":1,"target":"nats","ok":false,"violations":1,"classes":[""]}\n').encode()), "natsim", "classes [''] is not a list of non-empty strings")
raises("classes with an int element", chunk("clsint", ('{"seed":1,"target":"nats","ok":false,"violations":1,"classes":[5]}\n').encode()), "natsim", "classes [5] is not a list of non-empty strings")
raises("classes null", chunk("clsnull", (OKR[:-1] + ',"classes":null}\n').encode()), "natsim", "classes None is not a list of non-empty strings")
raises("inconclusive a string (probe 5)", chunk("incstr", ('{"seed":1,"target":"nats","ok":false,"inconclusive":"abc"}\n').encode()), "natsim", "inconclusive 'abc' is not a list of non-empty strings")
raises("inconclusive with an empty string", chunk("incempty", ('{"seed":1,"target":"nats","ok":false,"inconclusive":["a", ""]}\n').encode()), "natsim", "inconclusive ['a', ''] is not a list of non-empty strings")
raises("inconclusive with a bool element", chunk("incbool", ('{"seed":1,"target":"nats","ok":false,"inconclusive":[true]}\n').encode()), "natsim", "inconclusive [True] is not a list of non-empty strings")
raises("inconclusive null", chunk("incnull", (OKR[:-1] + ',"inconclusive":null}\n').encode()), "natsim", "inconclusive None is not a list of non-empty strings")
raises("known a string", chunk("knstr", ('{"seed":1,"target":"nats","ok":false,"known":"x"}\n').encode()), "natsim", "known 'x' is not a list of non-empty strings")
raises("known with an object element", chunk("knobj", ('{"seed":1,"target":"nats","ok":false,"known":[{"row":1}]}\n').encode()), "natsim", "known [{'row': 1}] is not a list of non-empty strings")
raises("known null", chunk("knnull", (OKR[:-1] + ',"known":null}\n').encode()), "natsim", "known None is not a list of non-empty strings")
raises("error an int", chunk("errint", ('{"seed":1,"target":"nats","ok":false,"error":5}\n').encode()), "natsim", "error 5 is not a string")
raises("error null", chunk("errnull", (OKR[:-1] + ',"error":null}\n').encode()), "natsim", "error None is not a string")
raises("error with violations 1 (a count beside the error)", chunk("errv1", ('{"seed":1,"target":"nats","ok":false,"error":"boom","violations":1}\n').encode()), "natsim", "error with violations 1")
raises("error with classes (the classes side alone, violations 0)", chunk("errcls", ('{"seed":1,"target":"nats","ok":false,"error":"boom","violations":0,"classes":["a"]}\n').encode()), "natsim", "error with classes ['a']")
raises("error with violations 1 and classes (both sides; the count is named first)", chunk("errboth", ('{"seed":1,"target":"nats","ok":false,"error":"boom","violations":1,"classes":["a"]}\n').encode()), "natsim", "error with violations 1")
raises("error with violations 1, ok absent (the same shape with no ok field: still refused)", chunk("errv1nook", ('{"seed":1,"target":"nats","error":"boom","violations":1,"classes":[]}\n').encode()), "natsim", "error with violations 1")
raises("error with classes, ok absent (the classes side alone, no ok field: still refused)", chunk("errclsnook", ('{"seed":1,"target":"nats","error":"boom","violations":0,"classes":["a"]}\n').encode()), "natsim", "error with classes ['a']")
raises("error with violations 1 and classes, ok absent (both sides, no ok field; the count is named first)", chunk("errbothnook", ('{"seed":1,"target":"nats","error":"boom","violations":1,"classes":["a"]}\n').encode()), "natsim", "error with violations 1")
raises("client_ops a string", chunk("costr", (OKR[:-1] + ',"client_ops":"5"}\n').encode()), "natsim", "client_ops '5' is not a non-negative int")
raises("client_ops a bool", chunk("cobool", (OKR[:-1] + ',"client_ops":true}\n').encode()), "natsim", "client_ops True is not a non-negative int")
raises("client_ops negative", chunk("coneg", (OKR.replace('"client_ops":210', '"client_ops":-1') + "\n").encode()), "natsim", "client_ops -1 is not a non-negative int")
raises("client_ops null", chunk("conull", (OKR.replace('"client_ops":210', '"client_ops":null') + "\n").encode()), "natsim", "client_ops None is not a non-negative int")
# the field shapes the driver writes read as before: violations beside classes, violations 0 on an ok record,
# and the driver's unclassified crash record (violations > 0, no classes — mkarm's N^ shape, B5/B7) reads
# bad, unrecognised, never raises: the classes-need-violations check is one-directional.
eqtry("violations 2 with two classes: reads", lambda: driver_records(chunk("v2cls", ('{"seed":1,"target":"nats","ok":false,"violations":2,"classes":["a","b"]}\n').encode()), "natsim")[0]["violations"], 2)
eqtry("ok with violations 0: reads", lambda: driver_records(chunk("okv0", (OKR[:-1] + ',"violations":0}\n').encode()), "natsim")[0]["ok"], True)
eqtry("violations 1 without classes (the crash shape): reads as bad, unrecognised",
      lambda: driver_rec_verdict(driver_records(chunk("vnocls", ('{"seed":1,"target":"nats","ok":false,"violations":1}\n').encode()), "natsim")[0])[1:],
      ("bad", ("none", ["unclassified"], False)))
eqtry("error with violations 0 and classes [] (the accepting boundary): reads errored",
      lambda: driver_rec_verdict(driver_records(chunk("errv0", ('{"seed":1,"target":"nats","ok":false,"error":"boom","violations":0,"classes":[]}\n').encode()), "natsim")[0]),
      (1, "errored", "boom"))
eqtry("an empty-string error with violations 1 (a falsy error is no error): reads bad, unrecognised",
      lambda: driver_rec_verdict(driver_records(chunk("errempty", ('{"seed":1,"target":"nats","ok":false,"error":"","violations":1}\n').encode()), "natsim")[0])[1:],
      ("bad", ("none", ["unclassified"], False)))
# an extra field is read past (shard.Record is additive), the records intact
eqtry("extra field: accepted", lambda: driver_records(chunk("extra", (OKR[:-1] + ',"new_field":[1]}\n').encode()), "natsim")[0]["client_ops"], 210)
eqtry("two good lines: two records", lambda: len(driver_records(chunk("good", (OKR + "\n" + OKR.replace('"seed":1', '"seed":2') + "\n").encode()), "natsim")), 2)

# 2. driver_rec_verdict, one row per verdict; the empty-workload guard (sweep12h_test.sh section 8's intent) is on the
# record: an ok record with client_ops 0, missing or not an int is vacuous, never ok. Every record a caller gets
# through driver_records is check_record-vetted first (section 1b), so the last two rows hold the verdict order for
# a direct caller that skipped that gate: ok must be exactly True, and an error wins over ok.
R = lambda **kw: dict({"seed": 4, "target": "nats"}, **kw)
eq("ok with client_ops", driver_rec_verdict(R(ok=True, client_ops=210)), (4, "ok", None))
eq("ok with client_ops=0: vacuous", driver_rec_verdict(R(ok=True, client_ops=0))[1], "vacuous")
eq("ok without client_ops: vacuous", driver_rec_verdict(R(ok=True))[1:], ("vacuous", "vacuous: nats record ok with no client_ops (no workload ran)"))
eq("ok with client_ops a string: vacuous", driver_rec_verdict(R(ok=True, client_ops="5"))[1], "vacuous")
eq("ok with client_ops negative: vacuous", driver_rec_verdict(R(ok=True, client_ops=-1))[1], "vacuous")
eq("the driver's guard error: vacuous", driver_rec_verdict(R(error="vacuous: nats judged the run errored (client_ops=0)"))[1], "vacuous")
eq("ok with client_ops=1 (the boundary's ok side): ok", driver_rec_verdict(R(ok=True, client_ops=1))[1], "ok")
eq("an error that starts 'vacuous' without its colon: errored", driver_rec_verdict(R(error="vacuously long run: wasm trap"))[1], "errored")
eq("a run error: errored", driver_rec_verdict(R(error="wasm trap: out of bounds")), (4, "errored", "wasm trap: out of bounds"))
eq("inconclusive", driver_rec_verdict(R(inconclusive=["consumer lag"], client_ops=9)), (4, "inconclusive", ["consumer lag"]))
eq("violation with classes", driver_rec_verdict(R(violations=1, classes=["lost-ack"], faults=["kill", "clock-step"])),
   (4, "bad", ("clock-step+kill", ["lost-ack"], True)))
eq("violation without classes: unclassified", driver_rec_verdict(R(violations=1))[1:], ("bad", ("none", ["unclassified"], False)))
eq("ok true with a violation: bad", driver_rec_verdict(R(ok=True, violations=1, classes=["x"], client_ops=3))[1], "bad")
eq("not ok, no reason (an unknown writer): bad, never dropped", driver_rec_verdict(R(ok=False))[1:], ("bad", ("none", ["unclassified"], False)))
eq("known-warn: bad with its warning", driver_rec_verdict(R(ok=False, violations=1, classes=["c"], known=["k"], inconclusive=["w"]))[1], "bad")
eq("ok truthy but not True (a direct caller past check_record): bad, never ok", driver_rec_verdict(R(ok="yes", client_ops=5))[1], "bad")
eq("an error beside ok true (a direct caller past check_record): errored wins", driver_rec_verdict(R(ok=True, error="boom"))[1], "errored")

# 3. a judge-host chunk from its records: the violating seed's class, the warning as a ~ class; a known seed, an ok, a
# vacuous and an errored seed add none.
recs = [R(seed=1, ok=True, client_ops=5), R(seed=2, ok=False, violations=1, classes=["lost-ack"]), R(seed=3, ok=False, inconclusive=["consumer lag"], client_ops=2),
        R(seed=5, ok=False, violations=1, classes=["dup"], known=["row"]), R(seed=6, ok=True, client_ops=0), R(seed=7, ok=False, error="boom")]
eq("chunk_classes: from the records", chunk_classes(chunk("cc", "".join(json.dumps(r) + "\n" for r in recs).encode()), "natsim"),
   {"lost-ack": [1, 2], "~consumer lag": [1, 3]})
# a known-warn seed's warning class is a ~ class too (the same line's other arm: a bad seed with inconclusive;
# killed Y7): seed 8 is known-warn (violations beside classes, known rows, an inconclusive reason). Its classes
# are not added — the known rows explain them, as a known seed's are — only its ~ warning class is.
recs.append(R(seed=8, ok=False, violations=1, classes=["kw"], known=["row"], inconclusive=["lag2"]))
eq("chunk_classes: a known-warn seed keeps its ~ warning class (its classes stay known-explained)",
   chunk_classes(chunk("cckw", "".join(json.dumps(r) + "\n" for r in recs).encode()), "natsim"),
   {"lost-ack": [1, 2], "~consumer lag": [1, 3], "~lag2": [1, 8]})
try:
    chunk_classes(chunk("ccnone", None), "natsim"); eq("chunk_classes: a chunk without records raises", "no raise", "raise")
except ValueError:
    eq("chunk_classes: a chunk without records raises", "raise", "raise")

# 5. mangosim records (shard.Record harness_error): not bad unless it has a violation; inconclusive and clean as before.
eq("mangosim_bad: harness_error only", mangosim_bad({"ok": False, "violations": 0, "harness_error": ["restart-failed"]}), False)
eq("mangosim_bad: harness_error with a violation", mangosim_bad({"ok": False, "violations": 1, "harness_error": ["x"]}), True)
eq("mangosim_bad: not ok, no reason (fails closed)", mangosim_bad({"ok": False, "violations": 0}), True)
eq("mangosim_bad: inconclusive only", mangosim_bad({"ok": False, "violations": 0, "inconclusive": ["x"]}), False)
eq("mangosim_bad: clean", mangosim_bad({"ok": True, "violations": 0}), False)
eq("mangosim_bad: errored", mangosim_bad({"ok": False, "error": "guest exited 2"}), False)

# 5b. mangosim_records: the mangosim shards' summary.jsonl reader (shard.Run's records), fail closed — refactor
# step 15 PR-4's reader. One row per malformed line shape (the standing table), per mistyped field and per
# PR-4 field rule; every raise names the file (and line, where one exists). The good shapes at the end carry
# the PR-4 fields; a record without them is from a shard written before PR-4.
GR = {"seed": 3, "target": "raft", "ok": True, "violations": 0, "client_ops": 40,
      "amnesia_tagged": 0, "amnesia_untagged": 0, "liveness_damaged": False, "summary": "ops=40 ok_w=2"}
def gchunk(name, data):
    # a summary.jsonl path under DRVT holding data (bytes; None: no file, "DIR": a directory in its place)
    p = os.path.join(E["DRVT"], "g-" + name + ".jsonl")
    if data == "DIR":
        os.mkdir(p)
    elif data is not None:
        open(p, "wb").write(data)
    return p
def graise(name, p, want):
    try:
        mangosim_records(p)
        eq(name, "no raise", "raise containing %r" % want)
    except ValueError as e:
        eq(name, (want in str(e), p in str(e)), (True, True))
graise("no summary.jsonl (a shard that never ran)", gchunk("none", None), "no summary.jsonl")
graise("directory in the file's place", gchunk("dir", "DIR"), "not a file")
graise("empty summary.jsonl", gchunk("empty", b""), "empty")
graise("truncated last line (no newline)", gchunk("trunc", (json.dumps(GR) + "\n" + json.dumps(GR)[:30]).encode()), "truncated")
graise("CRLF line end", gchunk("crlf", (json.dumps(GR) + "\r\n").encode()), "surrounding whitespace")
graise("trailing space", gchunk("tsp", (json.dumps(GR) + " \n").encode()), "surrounding whitespace")
graise("trailing # comment", gchunk("cmt", (json.dumps(GR) + " # note\n").encode()), "not one JSON record")
graise("empty line", gchunk("blank", (json.dumps(GR) + "\n\n").encode()), "blank line")
graise("two words (two records on one line)", gchunk("two", (json.dumps(GR) + json.dumps(GR) + "\n").encode()), "not one JSON record")
graise("not an object", gchunk("arr", b"[1]\n"), "not a JSON object")
graise("seed a string", gchunk("sstr", (json.dumps(dict(GR, seed="3")) + "\n").encode()), "not a non-negative integer")
graise("seed negative", gchunk("sneg", (json.dumps(dict(GR, seed=-1)) + "\n").encode()), "seed -1")
graise("seed twice", gchunk("dup", (json.dumps(GR) + "\n" + json.dumps(GR) + "\n").encode()), "seed 3 twice")
graise("ok a string", gchunk("okstr", (json.dumps(dict(GR, ok="yes")) + "\n").encode()), "is not a bool")
graise("violations a string", gchunk("vstr", (json.dumps(dict(GR, violations="1")) + "\n").encode()), "not a non-negative int")
graise("client_ops a string", gchunk("costr", (json.dumps(dict(GR, client_ops="5")) + "\n").encode()), "not a non-negative int")
graise("error an int", gchunk("errint", (json.dumps(dict(GR, error=5)) + "\n").encode()), "is not a string")
# the PR-4 field rules: the tag fields on every record (absent: pre-PR-4), the ops guard on a clean record
# (the boundary: -1 type-refused, 0 and absent refused, >0 ok), classes beside a violation count
graise("amnesia_tagged absent (a pre-PR-4 record)", gchunk("notag", (json.dumps({k: v for k, v in GR.items() if k != "amnesia_tagged"}) + "\n").encode()),
       "absent: a record written before refactor step 15 PR-4")
graise("amnesia_untagged a string", gchunk("tagstr", (json.dumps(dict(GR, amnesia_untagged="1")) + "\n").encode()),
       "absent: a record written before refactor step 15 PR-4")
graise("liveness_damaged a string", gchunk("ldstr", (json.dumps(dict(GR, liveness_damaged="no")) + "\n").encode()),
       "is not a bool (absent: a record written before refactor step 15 PR-4")
graise("clean record without client_ops", gchunk("nocops", (json.dumps({k: v for k, v in GR.items() if k != "client_ops"}) + "\n").encode()),
       "clean record without client_ops")
graise("clean record with client_ops=0 (the boundary's refused side)", gchunk("cops0", (json.dumps(dict(GR, client_ops=0)) + "\n").encode()),
       "clean record with client_ops=0 (no workload ran)")
graise("clean record with client_ops=-1 (the boundary's type-refused side)", gchunk("copsneg", (json.dumps(dict(GR, client_ops=-1)) + "\n").encode()),
       "not a non-negative int")
graise("ok with classes", gchunk("okcls", (json.dumps(dict(GR, classes=["log matching"])) + "\n").encode()), "ok with classes")
GV = dict(GR, ok=False, violations=1, classes=["log matching"])
del GV["classes"]
graise("violations 1 without a classes list", gchunk("nocls", (json.dumps(GV) + "\n").encode()), "without a classes list")
graise("classes a string", gchunk("clsstr", (json.dumps(dict(GR, ok=False, violations=1, classes="log matching")) + "\n").encode()),
       "is not a list of non-empty strings")
graise("classes an empty list", gchunk("clsempty", (json.dumps(dict(GR, ok=False, violations=1, classes=[])) + "\n").encode()),
       "without a classes list")
graise("not ok, no reason (an unknown writer)", gchunk("noreason", ('{"seed":3,"target":"raft","ok":false,"violations":0,"amnesia_tagged":0,"amnesia_untagged":0,"liveness_damaged":false}\n').encode()),
       "a writer this reader does not know")
# the buckets field (review 1175 B1/B2: the report's rows, per violation class): one row per rule and
# per malformed shape. GB: a mixed seed (a tagged state machine safety, an untagged election safety);
# LB: a damaged no core leader beside an undamaged client stuck.
GB = dict(GR, ok=False, violations=2, classes=["election safety", "state machine safety"],
          buckets={"election safety": ["-"], "state machine safety": ["[amnesia]"]}, amnesia_tagged=1, amnesia_untagged=1)
LB = dict(GR, ok=False, violations=2, classes=["liveness"], buckets={"liveness": ["client stuck", "no core leader [damaged]"]},
          amnesia_tagged=0, amnesia_untagged=2, liveness_damaged=True)
def gline(name, rec):
    return gchunk(name, (json.dumps(rec) + "\n").encode())
def graiseb(name, p, want):
    try:
        mangosim_records(p, buckets=True)
        eq(name, "no raise", "raise containing %r" % want)
    except ValueError as e:
        eq(name, (want in str(e), p in str(e)), (True, True))
NOTOBJ, NOTCLS, NOTLAB = "is not a non-empty object", "are not the record's classes", "is not a non-empty list of distinct labels"
graise("buckets a list", gline("bklist", dict(GB, buckets=[["election safety", "-"]])), NOTOBJ)
graise("buckets empty", gline("bkempty", dict(GB, buckets={})), NOTOBJ)
graise("buckets miss a class", gline("bkmiss", dict(GB, buckets={"election safety": ["-"]})), NOTCLS)
graise("buckets with a class the record lacks", gline("bkextra", dict(GB, buckets=dict(GB["buckets"], linearizability=["-"]))), NOTCLS)
graise("buckets on a record without classes", gline("bknocls", dict(GR, ok=False, violations=0, inconclusive=["x"], buckets={"x": ["-"]})), NOTCLS)
graise("a label outside the allowlist", gline("bklab", dict(GB, buckets=dict(GB["buckets"], **{"election safety": ["liveness"]}))), NOTLAB)
graise("an empty label list", gline("bkel", dict(GB, buckets=dict(GB["buckets"], **{"election safety": []}))), NOTLAB)
graise("a label twice", gline("bkdup", dict(GB, buckets=dict(GB["buckets"], **{"election safety": ["-", "-"]}))), NOTLAB)
graise("labels a string", gline("bkstr", dict(GB, buckets=dict(GB["buckets"], **{"election safety": "-"}))), NOTLAB)
graise("a label not a string", gline("bkint", dict(GB, buckets=dict(GB["buckets"], **{"election safety": [1]}))), NOTLAB)
graise("a liveness subclass on a safety class", gline("bksafl", dict(GB, buckets=dict(GB["buckets"], **{"election safety": ["client stuck"]}))), NOTLAB)
graise("a safety label on liveness", gline("bklive", dict(LB, buckets={"liveness": ["-", "no core leader [damaged]"]})), NOTLAB)
graise("a liveness label with an unknown suffix", gline("bksuf", dict(LB, buckets={"liveness": ["client stuck", "no core leader [amnesia]"]})), NOTLAB)
graise("an [amnesia] label without a tagged violation", gline("bkam0", dict(GB, amnesia_tagged=0, amnesia_untagged=2)), "disagree with amnesia_tagged")
graise("a tagged violation without an [amnesia] label", gline("bkam1", dict(GB, buckets={"election safety": ["-"], "state machine safety": ["-"]})), "disagree with amnesia_tagged")
graise("an untagged violation without its label", gline("bkun1", dict(GB, buckets={"election safety": ["[amnesia]"], "state machine safety": ["[amnesia]"]})), "disagree with amnesia_untagged")
graise("an untagged label with every violation tagged", gline("bkun0", dict(GB, amnesia_tagged=2, amnesia_untagged=0)), "disagree with amnesia_untagged")
graise("a [damaged] label on an undamaged record", gline("bkdm0", dict(LB, liveness_damaged=False)), "disagree with liveness_damaged")
graise("a damaged record without a [damaged] label", gline("bkdm1", dict(LB, buckets={"liveness": ["client stuck", "no core leader"]})), "disagree with liveness_damaged")
graise("ok with buckets", gline("bkok", dict(GR, buckets={"x": ["-"]})), "ok with buckets")
# review 1175 survivors Q5/Q8: an ok record with an error is refused; a record without ok is never read as ok
graise("ok with an error", gline("okerr", dict(GR, error="guest exited 2")), "ok with error")
graise("no ok field: not ok (no violations, no reason: an unknown writer)", gline("nook", {k: v for k, v in GR.items() if k != "ok"}), "a writer this reader does not know")
# violations=1: the boundary of the report reader's nviol > 0 guard
graiseb("the report's reader: a bad record without buckets", gline("bknone", {k: v for k, v in dict(GB, violations=1).items() if k != "buckets"}), "violations 1 without buckets")
eq("the report's reader: a mixed record reads", mangosim_records(gline("bkgood", GB), buckets=True)[0]["buckets"], GB["buckets"])
eq("the report's reader: a damaged-and-undamaged liveness record reads", mangosim_records(gline("bkgoodl", LB), buckets=True)[0]["buckets"], LB["buckets"])
eq("a registry record (a checker that does not tag: counts 0/0) with - labels reads",
   mangosim_records(gline("bkreg", dict(GR, target="memberlist", ok=False, violations=2, classes=["false-death"], buckets={"false-death": ["-"]})), buckets=True)[0]["seed"], 3)
eq("every allowlisted liveness label reads", [len(mangosim_records(gline("bkall%d" % i, dict(LB, buckets={"liveness": [lab]}, liveness_damaged=lab.endswith(" [damaged]"))), buckets=True))
   for i, lab in enumerate(sorted(BUCKET_LABELS["liveness"]))], [1] * 10)
eq("the other readers: a bad record without buckets still reads", len(mangosim_records(gline("bknone2", {k: v for k, v in GB.items() if k != "buckets"}))), 1)
# the good shapes: the boundary's ok side (client_ops=1), an amnesia-only record (tagged == violations,
# untagged 0) with its classes, an errored record, an extra field read past, two good lines
eq("clean record with client_ops=1 (the boundary's ok side): reads",
   mangosim_records(gchunk("cops1", (json.dumps(dict(GR, client_ops=1)) + "\n").encode()))[0]["client_ops"], 1)
eq("amnesia-only record (tagged == violations, untagged 0): reads",
   [(r["amnesia_tagged"], r["amnesia_untagged"]) for r in mangosim_records(gchunk("amonly",
     (json.dumps(dict(GR, ok=False, violations=2, classes=["node-amnesia"], amnesia_tagged=2, amnesia_untagged=0)) + "\n").encode()))],
   [(2, 0)])
eq("errored record: reads",
   mangosim_records(gchunk("gerr", ('{"seed":4,"target":"raft","ok":false,"error":"guest exited 2","amnesia_tagged":0,"amnesia_untagged":0,"liveness_damaged":false}\n').encode()))[0]["seed"], 4)
eq("extra field: accepted", mangosim_records(gchunk("extra", (json.dumps(dict(GR, new_field=[1])) + "\n").encode()))[0]["client_ops"], 40)
eq("two good lines: two records", len(mangosim_records(gchunk("gtwo", (json.dumps(GR) + "\n" + json.dumps(dict(GR, seed=4)) + "\n").encode()))), 2)

# 6. the r1 oracle: main's reader (the testdata fixture, origin/main's CLASSLIB_PY verbatim) and this lib give
# byte-identical classes for the same raft-shaped records (the family without a registry target), so no
# non-registry target gained or lost a class (a violating seed, a free-text inconclusive one, a clean one).
# Since PR-4 the head reads the classes field; on the existing fixtures the field lists what the summary
# lists, so the two readers still agree (the divergent case is 6c, where the field wins).
ns_main = {"__name__": "classlib_main"}
exec(compile(open(E["CLASSLIB_MAIN"]).read(), E["CLASSLIB_MAIN"], "exec"), ns_main)
want = {"log matching": [1, 7], "election safety": [1, 7]}
eq("oracle: main's reader reads the raft chunk from the summary parse", ns_main["chunk_classes"](E["CHUNK_RAFT"], "mangosim"), want)
got_head = chunk_classes(E["CHUNK_RAFT"], "mangosim")
eq("oracle: the head's reader is byte-identical to main's on raft records (no registry target of their own)", got_head, ns_main["chunk_classes"](E["CHUNK_RAFT"], "mangosim"))
eq("oracle: and equals the summary parse exactly (no ~ class, no class from the classes field)", got_head, want)

# 6c. the divergent fixture: the classes field wins over the summary parse, visibly. The head reads the field
# (["log matching"]); main's reader parses the summary's VIOLATIONS= list and finds two kinds. A reader that
# fell back to the summary parse (the mutant) fails the first row.
eq("6c: the head reads the classes field, not the summary list", chunk_classes(E["CHUNK_RAFTDIV"], "mangosim"),
   {"log matching": [1, 11]})
eq("6c: main's summary parse differs on the same record (the field is the delta)", ns_main["chunk_classes"](E["CHUNK_RAFTDIV"], "mangosim"),
   {"log matching": [1, 11], "election safety": [1, 11]})

# 6b. a registry target's records read their own fields, and the boundary the oracle guards shows from the
# other side: main's reader (memberlist-only) still reads the pebble chunk from the summary parse alone, so
# the head's classes over it are exactly that plus the classes field's names and the ~ warning class — the
# delta this reader's registry arm made, no more.
want_main = {"store recovery": [1, 4]}
eq("6b: main's reader reads the pebble chunk from the summary parse (its memberlist-only arm)", ns_main["chunk_classes"](E["CHUNK_PEB"], "mangosim"), want_main)
eq("pebble: classes from the record, warnings as ~ classes", chunk_classes(E["CHUNK_PEB"], "mangosim"),
   {"store recovery": [1, 4], "unlisted-class": [1, 4], "~restart-failed: the guest exited on ENOSPC before the check could re-read the store": [1, 5]})

# 7. memberlist records: the classes field and ~ warning classes (as the mlsim reader's CLASS/WCLASS lines did).
# A bad record without the field raises now (mangosim_records), so there is no "unparsed" bucket to pin.
eq("memberlist: classes from the record, warnings as ~ classes",
   chunk_classes(E["CHUNK_ML"], "mangosim"),
   {"false-death": [1, 2], "convergence": [1, 2], "~unknown-fault": [1, 3]})
eq("oracle: the head's reader is byte-identical to main's on memberlist records", chunk_classes(E["CHUNK_ML"], "mangosim"),
   ns_main["chunk_classes"](E["CHUNK_ML"], "mangosim"))

# 8. the registry reading on nsq records: the classes field (a known seed's too — seeds 2 and 4 share the bucket)
# and warnings as ~ classes; a bad record without the field raises, as in 7.
eq("nsq: registry reading — classes field (a known seed's too), ~ warnings",
   chunk_classes(E["CHUNK_NSQ"], "mangosim"),
   {"ack-without-effect": [2, 2], "duplicate-effect": [1, 2], "~nsqd stalled": [1, 3]})

# 9. a raft runner's family entry (badger, rosedb: registry names whose -json element says "family": "raft")
# names its records with its own name, but the run is the raft run's, so chunk_classes reads them as the raft
# chunk's: a violating seed keeps its classes field's kinds and an inconclusive seed's reason — a sentence the
# raft checker wrote — adds no ~ class. The fixtures are the raft chunk's records under the family's name. A
# reader that routes by the record's own name (M46: the names alone in REGISTRY_TARGETS) adds the sentence as a
# "~the trace ended ..." class and fails both rows.
def fam_chunk(name):
    d = os.path.join(E["DRVT"], "fam-" + name)
    os.makedirs(os.path.join(d, "out", name, "img", "sh"))
    lines = open(os.path.join(E["CHUNK_RAFT"], "out", "raft", "img", "sh", "summary.jsonl")).read()
    open(os.path.join(d, "out", name, "img", "sh", "summary.jsonl"), "w").write(lines.replace('"target":"raft"', '"target":"%s"' % name))
    return d
FAM = {}
for name in ("badger", "rosedb"):
    FAM[name] = fam_chunk(name)
    eq("9 %s: a family record reads as the raft run's (the classes kept, the sentence reason no ~ class)" % name,
       chunk_classes(FAM[name], "mangosim"), want)
    eq("9 %s: byte-identical to the raft chunk's classes" % name, chunk_classes(FAM[name], "mangosim"), chunk_classes(E["CHUNK_RAFT"], "mangosim"))
# the routing is by the -json "family" field, never by a name the reader knows: 9b below runs the classlib
# again under other registry values.
sys.exit(1 if FAILS else 0)
PY
SWEEP_REGISTRY_JSON="$REGJSON" SWEEP_DRIVERS="natsim paxisim" python3 -I "$T/t.py"
rc=$?
[ "$rc" -eq 0 ] || { echo "the classlib cases failed (rc=$rc)"; }

# The classlib fails closed on its own env, at import, in every entry point's shape (chunk, saturation,
# --report and --ab all exec the same module-level reads): a missing SWEEP_REGISTRY_JSON or SWEEP_DRIVERS, an
# empty one, or a value that is not the validated JSON — each raises naming the variable, never reads on as
# an empty set (which would read every registry record through the summary parse, silently).
bash -c '. "$1" || exit 2; printf "%s\n" "$CLASSLIB_PY"' _ "$LIB" > "$T/classlib.py"  # DRIVERREC_PY + the classlib
clenv() { # clenv NAME WANT_MSG [VAR=VAL...]: import the classlib under env -i with exactly VAR set (a var
          # not named is unset; VAR= sets it empty); asserts a raise whose text holds WANT_MSG
  local n=$1 want=$2 out rc
  shift 2
  out=$(env -i "$@" PATH="$PATH" python3 -I "$T/classlib.py" 2>&1); rc=$?
  if [ "$rc" -ne 0 ] && printf '%s\n' "$out" | grep -qF -- "$want"; then
    pass "$n"
  else
    fail "$n (rc=$rc; last line: $(printf '%s\n' "$out" | tail -1 | head -c 140))"
  fi
}
clenv "classlib: no SWEEP_REGISTRY_JSON raises (a missing env value is never an empty set)" "SWEEP_REGISTRY_JSON is not set" \
  SWEEP_DRIVERS=natsim
clenv "classlib: a malformed SWEEP_REGISTRY_JSON raises" "SWEEP_REGISTRY_JSON is not JSON" \
  SWEEP_REGISTRY_JSON='[{"name":' SWEEP_DRIVERS=natsim
clenv "classlib: an empty-array SWEEP_REGISTRY_JSON raises" "SWEEP_REGISTRY_JSON is not a non-empty JSON array" \
  SWEEP_REGISTRY_JSON='[]' SWEEP_DRIVERS=natsim
clenv "classlib: an invalid element raises" "SWEEP_REGISTRY_JSON holds an element" \
  SWEEP_REGISTRY_JSON='[{"name":""}]' SWEEP_DRIVERS=natsim
clenv "classlib: a SWEEP_REGISTRY_JSON of the default target alone raises (the set after keeping it out would be empty)" "the registry set would be empty" \
  SWEEP_REGISTRY_JSON='[{"name":"raft"}]' SWEEP_DRIVERS=natsim
clenv "classlib: no SWEEP_DRIVERS raises" "SWEEP_DRIVERS" \
  SWEEP_REGISTRY_JSON="$REGJSON"
clenv "classlib: an empty SWEEP_DRIVERS raises (never an empty tuple)" "SWEEP_DRIVERS is empty" \
  SWEEP_REGISTRY_JSON="$REGJSON" SWEEP_DRIVERS=
# the env is the mechanism, not a coincidence: a SWEEP_DRIVERS value no hard-coded python tuple could match
# comes through verbatim.
clpy() { # clpy VALUE: the classlib's DRIVERS with SWEEP_DRIVERS=VALUE
  SWEEP_REGISTRY_JSON="$REGJSON" SWEEP_DRIVERS="$1" python3 -I - "$T/classlib.py" << 'PY'
import sys
exec(compile(open(sys.argv[1]).read(), sys.argv[1], "exec"))
print(" ".join(DRIVERS))
PY
}
eq "classlib: DRIVERS is SWEEP_DRIVERS verbatim (a value a hard-coded tuple cannot match)" "$(clpy 'natsim xyzsim')" "natsim xyzsim"
# the registry set's boundary on the python half, as the rtj rows above hold it on the shell half: a
# registry of one non-default name is accepted, with or without the default target (raft) in the JSON —
# only the default alone is refused (the clenv row above). Each row prints sorted(REGISTRY_TARGETS), so
# a mutant that refuses a set of one (len < 2, the round-2 review's P2) or one that keeps raft in dies.
clreg() { # clreg JSON: the classlib's REGISTRY_TARGETS under SWEEP_REGISTRY_JSON=JSON
  SWEEP_REGISTRY_JSON="$1" SWEEP_DRIVERS=natsim python3 -I - "$T/classlib.py" << 'PY'
import sys
exec(compile(open(sys.argv[1]).read(), sys.argv[1], "exec"))
print(sorted(REGISTRY_TARGETS))
PY
}
eq "classlib: one non-default name, no raft: REGISTRY_TARGETS is {pebble}" \
  "$(clreg '[{"name":"pebble"}]')" "['pebble']"
eq "classlib: the default target plus one non-default name: a set of one (raft kept out)" \
  "$(clreg '[{"name":"raft"},{"name":"pebble"}]')" "['pebble']"
eq "classlib: two non-default names: {nsq, pebble}" \
  "$(clreg '[{"name":"pebble"},{"name":"nsq"}]')" "['nsq', 'pebble']"
# 9b (section 9's rows, through a second run of the classlib under other registry values): the routing is by
# the -json "family" field, never by a name the reader knows. The badger-named chunk (section 9's: the raft
# records under "target":"badger") under the real shape (family raft) reads as the raft chunk's; under a
# registry that lists badger WITHOUT "family" (a package target of that name) it reads as a registry target's
# — the sentence reason a ~ class, the names-only reading M46 gives every family — and a made-up family of
# memberlist ("mlkit") reads as memberlist's, its warning a ~ class there. A reader that routes by a list of
# names it knows fails the middle row (badger would still read as raft's).
clchunk() { # clchunk JSON CHUNK: the classlib's sorted chunk_classes(CHUNK, "mangosim") under SWEEP_REGISTRY_JSON=JSON
  SWEEP_REGISTRY_JSON="$1" SWEEP_DRIVERS=natsim python3 -I - "$T/classlib.py" "$2" << 'PY'
import sys
exec(compile(open(sys.argv[1]).read(), sys.argv[1], "exec"))
print(sorted(chunk_classes(sys.argv[2], "mangosim")))
PY
}
SENT='~the trace ended at 1m0s before the partition healed: reachability unknown'
eq "9b badger under the real shape (family raft): the raft chunk's classes, no ~ class" \
  "$(clchunk "$REGJSON" "$T/drv/fam-badger")" "['election safety', 'log matching']"
eq "9b badger listed without family (a package target of that name): read by its own name, the sentence reason a ~ class" \
  "$(clchunk '[{"name":"badger"},{"name":"memberlist"},{"name":"raft"}]' "$T/drv/fam-badger")" "['election safety', 'log matching', '$SENT']"
mkdir -p "$T/drv/fam-mlkit/out/mlkit/img/sh"
sed 's/"target":"memberlist"/"target":"mlkit"/' "$T/chunkml/out/memberlist/img/sh/summary.jsonl" > "$T/drv/fam-mlkit/out/mlkit/img/sh/summary.jsonl"
eq "9b a family of memberlist (a made-up entry mlkit): reads as memberlist's, its warning a ~ class" \
  "$(clchunk '[{"name":"memberlist"},{"name":"mlkit","family":"memberlist"},{"name":"raft"}]' "$T/drv/fam-mlkit")" "['convergence', 'false-death', '~unknown-fault']"
clenv "classlib: an element whose family is not a string raises (fail closed, as a bad name does)" "family is not a string" \
  SWEEP_REGISTRY_JSON='[{"name":"pebble","family":3}]' SWEEP_DRIVERS=natsim
# the registry mutant runner's own guard: a REGEX that selects no row fails closed (rc 2, naming the empty
# selection), never the rc 0 a vacuous subset run would read as "everything killed" — the body's s15p2-m43
# evidence went vacuous exactly that way. Selecting no row runs no suite, so this row is cheap.
# The export leaves the mutant runner out, so an exported tree (where git does not track the runner)
# skips these two rows; a private tree that tracks the runner but lacks the file fails them.
if [ -f scripts/sweep_registry_mut.sh ] || git ls-files --error-unmatch scripts/sweep_registry_mut.sh > /dev/null 2>&1; then
  bash scripts/sweep_registry_mut.sh 'ZZZ-selects-no-row' > "$T/regmut.out" 2> "$T/regmut.err"; rmrc=$?
  eq "sweep_registry_mut.sh: a REGEX that selects no row: rc 2 (never a vacuous rc 0)" "$rmrc" 2
  eq "sweep_registry_mut.sh: the refusal names the empty selection" "$(grep -cF 'selected no row' "$T/regmut.err")" 1
else
  echo "SKIP sweep_registry_mut.sh rows: an exported tree has no mutant runner"
fi
[ "$rc" -eq 0 ] && [ "$BFAIL" -eq 0 ] && echo "ALL PASS" || echo "SOME FAILED"
[ "$rc" -eq 0 ] && [ "$BFAIL" -eq 0 ] && exit 0 || exit 1
