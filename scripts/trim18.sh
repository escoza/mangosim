#!/usr/bin/env bash
# trim18.sh - the real-repo run of the trim18 guard: every go build line in a non-.md, non-.go file
# under mangosim/ or .claude/bin that names the guest OS word carries -trimpath -buildvcs=false for each
# build, unless an exact entry of scripts/trim18-allow.tsv excuses it (an entry no failing line uses is
# stale and fails too). The guard's scanner and its rule live in scripts/trim18_lib.sh (sourced below),
# shared with test 18 of scripts/sweep12h_test.sh, whose "18 guard" block runs THIS script — and so does
# the trim18 section of lint.sh, so the unit gate (ugate.sh and premerge.sh run lint.sh) catches
# a guest build line without the flags before merge, not main's scheduled CI hours later. Rooted at this
# script's own repo parent through trim18_root (a git toplevel only when it IS that parent; refused
# without scripts/sweep_lib.sh), and blind-checked: sweep_lib.sh itself must be in scope, and the
# scan never judges a parent work tree. When the repo parent refuses AND this script's own parent holds
# scripts/sweep_lib.sh at its top — the unit-gate tree shape (#1078 round 3: ugate.sh rsyncs the mangosim
# directory itself, scripts/ at the top, no mangosim/ parent, no .claude/bin) — the tree itself is the
# root, scanned over `.`; that root is never a parent of DIR/.., so the enclosing tree stays out of
# scope. Works in a checkout (git grep) and in a git archive export (grep -r; an export ships mangosim/
# only, so .claude/bin files and entries are never judged there).
# Prints "trim18: OK (<files> files, <n> allowed)" and exits 0; prints the bad or stale lines and
# "trim18: FAILED" and exits 1; prints "trim18: ERROR ..." and exits 2 on a tool error (a failed scan,
# or no root to scan). Run from anywhere.
set -u
DIR=$(cd -- "$(dirname -- "$0")" && pwd) || { echo "trim18: ERROR cannot resolve my own directory" >&2; exit 2; }
. "$DIR/trim18_lib.sh" || { echo "trim18: ERROR cannot source $DIR/trim18_lib.sh" >&2; exit 2; }

REPO18=$(cd -- "$DIR/../.." && pwd) || { printf 'trim18: ERROR cannot resolve the repo parent %s/../..\n' "$DIR" >&2; exit 2; }
if ! root18=$(trim18_root "$REPO18"); then
  msg18=$root18 # the repo parent's refusal: what a double refusal reports (the caller rooted at REPO18)
  if ! root18=$(trim18_root "$DIR/.."); then
    printf 'trim18: ERROR %s\n' "$msg18"
    exit 2
  fi
fi
s18=$(trim18_scan "$root18" scripts/trim18-allow.tsv); rc18=$?
if [ "$rc18" -ne 0 ]; then
  printf 'trim18: ERROR the scan failed (rc %s):\n' "$rc18"
  grep '^error' <<< "$s18" | sed 's/^/    /'
  exit 2
fi
if ! grep -qx $'file\tscripts/sweep_lib.sh' <<< "$s18"; then
  printf 'trim18: FAILED the scan went blind (scripts/sweep_lib.sh itself was not in scope at %s)\n' "$root18"
  exit 1
fi
if grep -q -e '^bad' -e '^stale' <<< "$s18"; then
  echo "trim18: FAILED go build lines without -trimpath -buildvcs=false for each build, in files naming the guest OS (add the flags, or an exact scripts/trim18-allow.tsv entry with a stated reason), or stale entries:"
  grep -e '^bad' -e '^stale' <<< "$s18" | sed 's/^/    /'
  echo "trim18: FAILED"
  exit 1
fi
printf 'trim18: OK (%s files, %s allowed)\n' "$(grep -c '^file' <<< "$s18")" "$(grep '^allowed' <<< "$s18" | cut -f2)"
