#!/usr/bin/env bash
# raftsim16.sh - the real-repo run of the raftsim16 guard: no line in a text file under mangosim/,
# .claude/bin or .gitea names the deleted wrapper command or a raft modfile token whose text does not
# sit under targets/raft/modfiles/ (the patterns R16 and R16MOD of scripts/raftsim16_lib.sh, assembled
# there so no file of ours spells them), unless an exact entry of
# scripts/raftsim16-allow.tsv excuses it (an entry no failing line uses is stale and fails too).
# Refactor step 16's PR-4 deleted the wrapper command and moved the last root-level raft modfile
# references; the guard keeps them gone, so a forgotten caller is a test error instead of a build
# break hours later. The guard's scanner and its rule live in scripts/raftsim16_lib.sh (sourced
# below), shared with the raftsim16 rows of lint_test.sh, and lint.sh runs this script
# as its raftsim16 section, so the unit gate (ugate.sh and premerge.sh run lint.sh) catches a
# forgotten caller before merge. Rooted at this script's own repo parent through trim18_root (the
# resolver scripts/trim18_lib.sh shares with the trim18 guard, called with "$R16 lines" for its
# refusal line; a git toplevel only when it IS that parent; refused without
# scripts/sweep_lib.sh), and blind-checked: this script itself must be in scope, and the scan
# never judges a parent work tree.
# In the unit-gate tree shape (scripts/ at the tree's top, no mangosim/ parent, no .claude/bin) the
# tree itself is the root, scanned over `.`. Works in a checkout (git grep) and in a git archive
# export (grep -r; an export ships mangosim/ only, so .claude/bin, .gitea and their allow entries are
# never judged there).
# Prints "raftsim16: OK (<files> files, <n> allowed)" and exits 0; prints the bad or stale lines and
# "raftsim16: FAILED" and exits 1; prints "raftsim16: ERROR ..." and exits 2 on a tool error (a
# failed scan, or no root to scan). Run from anywhere.
set -u
# Blind-check witness: this comment names the deleted wrapper, cmd/raftsim, so the scan must list
# this file for the blind check below to see it; the matching row of raftsim16-allow.tsv excuses the
# line. Deleting or rewording it fails the guard closed (the blind check, or the stale row).
DIR=$(cd -- "$(dirname -- "$0")" && pwd) || { echo "raftsim16: ERROR cannot resolve my own directory" >&2; exit 2; }
. "$DIR/raftsim16_lib.sh" || { echo "raftsim16: ERROR cannot source $DIR/raftsim16_lib.sh" >&2; exit 2; }

REPO16=$(cd -- "$DIR/../.." && pwd) || { printf 'raftsim16: ERROR cannot resolve the repo parent %s/../..\n' "$DIR" >&2; exit 2; }
if ! root16=$(trim18_root "$REPO16" "$R16 lines"); then
  msg16=$root16 # the repo parent's refusal: what a double refusal reports (the caller rooted at REPO16)
  if ! root16=$(trim18_root "$DIR/.." "$R16 lines"); then
    printf 'raftsim16: ERROR %s\n' "$msg16"
    exit 2
  fi
fi
s16=$(raftsim16_scan "$root16" scripts/raftsim16-allow.tsv scripts/rename18-allow.tsv); rc16=$?
if [ "$rc16" -ne 0 ]; then
  printf 'raftsim16: ERROR the scan failed (rc %s):\n' "$rc16"
  grep '^error' <<< "$s16" | sed 's/^/    /'
  exit 2
fi
if ! grep -qx $'file\tscripts/raftsim16.sh' <<< "$s16"; then
  printf 'raftsim16: FAILED the scan went blind (scripts/raftsim16.sh itself was not in scope at %s)\n' "$root16"
  exit 1
fi
if grep -q -e '^bad' -e '^stale' <<< "$s16"; then
  echo "raftsim16: FAILED lines naming the deleted $R16 wrapper or a raft modfile token outside targets/raft/modfiles/ (switch the caller to mangosim raftsim / targets/raft/modfiles/, or an exact scripts/raftsim16-allow.tsv entry with a stated reason), or stale entries:"
  grep -e '^bad' -e '^stale' <<< "$s16" | sed 's/^/    /'
  echo "raftsim16: FAILED"
  exit 1
fi
printf 'raftsim16: OK (%s files, %s allowed)\n' "$(grep -c '^file' <<< "$s16")" "$(grep '^allowed' <<< "$s16" | cut -f2)"
