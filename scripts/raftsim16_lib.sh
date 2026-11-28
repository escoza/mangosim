# raftsim16_lib.sh - the raftsim16 guard's scanner, sourced (never run) by scripts/raftsim16.sh and
# by the copies of both that lint_test.sh's raftsim16 rows and blind row run: the deleted
# wrapper's path and the modfile token (assembled so no file of ours
# spells them — the same trick as trim18_lib.sh's W18: the scanner, its test rows and this comment must
# never match the guard's own patterns), and the scan around them. The root resolver and the
# allow-entry matcher are trim18_lib.sh's (this file sources it and calls trim18_root and
# trim18_entry): the two scans agree on every axis of those two — the same never-a-parent root rule,
# the same exact path-and-text entry match — so one copy carries both guards' rows (sweep12h_test.sh's
# "18 root:" and "18 script:" rows pin the resolver, trim18's rows the matcher, for both guards). What
# the guards still disagree on — the scope test (a fixed line substring here versus a word the file
# must name there), the file filter (all text files, .md and .go included, versus non-.md non-.go),
# and the per-line rule (a token with its prefix judged versus trim18's build-segment splitting) — is
# why this is not a parameterisation of trim18_lib.sh. scripts/raftsim16.sh is the real-repo run, and
# the raftsim16 section of lint.sh runs that, so the unit gate catches a forgotten wrapper
# caller or a raft modfile token outside targets/raft/modfiles/ before merge.
# Prints "raftsim16: OK (<files> files, <n> allowed)" and exits 0; prints the bad or stale lines and
# "raftsim16: FAILED" and exits 1; prints "raftsim16: ERROR ..." and exits 2 on a tool error. Run
# from anywhere.
. "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/trim18_lib.sh" # trim18_root and trim18_entry, shared with the trim18 guard
R16='cmd/raft''sim'                       # the deleted wrapper's repo path
R16MOD='raft-[^/[:space:]'\''"]*[.](mod|sum)'
                                          # a raft modfile or sum token: read wide enough for
                                          # the templated, globbed and upper-case names a
                                          # [a-z0-9]+ span missed (a shell $h, a glob star, a
                                          # mixed-case hash), with the quotes outside the class
                                          # so a split spelling — a quote inside the token's
                                          # span, as the assembled halves of this lib and of
                                          # lint_test.sh are — never matches: no file of ours
                                          # spells the full pattern. raftsim16_check excuses an
                                          # occurrence only when the text before it ends with
                                          # the targets/raft/modfiles/ prefix (anchored), so
                                          # the token is flagged under a flag, a quote, ./, a
                                          # variable, a Go argument or an env assignment
                                          # alike; the start anchor's non-word class admits a
                                          # slash, so an absolute foreign path ending in
                                          # targets/raft/modfiles/<token> (another checkout's
                                          # tree) is excused too — that line is not this
                                          # repo's caller to fix. The class admits every
                                          # separator but the slash, so one leftmost-longest
                                          # match can swallow several tokens of one word (two
                                          # modfile names joined by a separator read as one
                                          # span); the check's loop below judges every raft-
                                          # start on its own prefix, never the first span only
R16PAT="$R16|$R16MOD"
raftsim16_check() { # raftsim16_check FILE: "LINENO<TAB>TEXT" for each line of FILE the guard's
                    # rule fails (TEXT with leading and trailing whitespace stripped); rc != 0
                    # on an awk error. The rule: a line fails when it names $R16, or names an R16MOD
                    # token whose preceding text does not end with the modfiles prefix — anchored at
                    # the line start or a non-word character, so a longer name ending in the same
                    # prefix does not excuse the token. Every token of the line is judged: after a
                    # match the scan resumes just past its raft- start, never past the match's end
                    # (RLENGTH), because the wide class admits separators and one leftmost-longest
                    # match can swallow several tokens of one word — resuming past the span would
                    # judge only the first token's prefix and excuse the rest (review 2723), while
                    # no token can start inside a raft- so the cut past it skips no start.
  awk -v tok="$R16MOD" -v r16="$R16" '
    {
      s = $0; rest = $0; bad = (index($0, r16) > 0)   # the wrapper path, any spelling of its line
      while (! bad && match(rest, tok)) {
        if (substr(rest, 1, RSTART - 1) !~ /(^|[^A-Za-z0-9_])targets\/raft\/modfiles\/$/) { bad = 1; break }
        rest = substr(rest, RSTART + 4) # past the raft- start of the match just judged (RSTART+4,
      }                                # never RLENGTH), so a later raft- the wide class swallowed
                                       # into this span gets its own match and its own prefix judged
      if (bad) { sub(/^[[:space:]]+/, "", s); sub(/[[:space:]]+$/, "", s); print NR "\t" s }
    }
  ' "$1"
}
raftsim16_scan() { # raftsim16_scan ROOT ALLOW: judge every text file under ROOT's mangosim,
                   # .claude/bin and .gitea (ALLOW, the allow file's module-root-relative path, is skipped: it
                   # quotes the lines it excuses). Prints "file<TAB>PATH" per file in scope,
                   # "bad<TAB>PATH:LINE: TEXT" per failing line no entry excuses, "stale<TAB>ENTRY"
                   # per unused entry, "allowed<TAB>N"; on a tool error "error<TAB>WHY" and rc 2.
                   # The listing is git grep when ROOT is itself a checkout's toplevel — a tree
                   # nested inside another work tree is never scanned as part of it — else grep -r
                   # over the same roots with the same exclusions, sorted (git's order), so a git
                   # archive export — the same tree with no .git, what every dispatch job runs from
                   # — scans the same files and a re-run there ends rc 0. Every *allow.tsv is out of
                   # scope, not only the scan's own allow file, for the same reason trim18_lib.sh
                   # gives: an allow file quotes the lines it excuses verbatim, and two guards
                   # flagging each other's quoting rows would add one round of new quoting rows per
                   # round, forever. A root that is not there
                   # is skipped by both branches (git grep's pathspec skips it too; an export ships
                   # mangosim/ only), and an allow entry under a skipped root is not judged stale: its
                   # file was never in scope. In the unit-gate tree shape (no mangosim/ dir, a
                   # mangosim-only tree whose top holds scripts/sweep_lib.sh) the single root is `.`
                   # — the tree's own files only. ALLOW, the printed paths and the entries are
                   # relative to the module root in both shapes (scripts/..., never the checkout
                   # directory's name; paths in the repo-level tool directories keep their repo paths),
                   # so one allow file matches in either; entries under .claude/bin and .gitea, which such a tree never
                   # ships, are staleness-skipped like in an export. Every *-allow.tsv is out of
                   # scope (anchored: a file like shallow.tsv, which the unanchored *allow.tsv also
                   # caught, stays in scope and is judged); an allow entry whose own path is an
                   # allow file is an error, rc 2 — an allow file is never in scope, so such an
                   # entry could never excuse anything, and a silent no-op would let it rot there
                   # unjudged.
  local root=$1 allow=$2 files f e out i rc=0 a=0 d skip top p flat='' base='' xshape=''
  local -a ents=() used=() roots=()
  local miss=''
  if [ ! -f "$root/$T18MOD/scripts/sweep_lib.sh" ] && [ -f "$root/scripts/sweep_lib.sh" ]; then
    flat=1 # the flat shape (the export's layout, the unit-gate tree): the module sits at the root itself
           # ($T18MOD and the marker test are trim18_lib.sh's, the same shape rule)
    roots+=('.')
    [ -d "$root/.claude/bin" ] || miss="$miss .claude/bin"
    [ -d "$root/.gitea" ] || miss="$miss .gitea"
  else
    base=$T18MOD/ # the checkout shape: module-root-relative paths hang off the module dir
    for d in "$T18MOD" .claude/bin .gitea; do
      if [ -d "$root/$d" ]; then roots+=("$d"); else miss="$miss $d"; fi
    done
  fi
  xshape=$(trim18_xshape "$flat" "$root") || { printf '%s\n' "$xshape"; return 2; } # trim18_lib.sh's export-shape rule
  if top=$(git -C "$root" rev-parse --show-toplevel 2>/dev/null) && [ "$top" -ef "$root" ]; then
    files=$(cd "$root" && git grep -l -I -E --untracked -e "$R16PAT" -- "${roots[@]}" ':!*-allow.tsv') || rc=$?
    [ "$rc" -le 1 ] || { printf 'error\tgit grep rc %s\n' "$rc"; return 2; }
  elif [ "${#roots[@]}" -gt 0 ]; then
    files=$(cd "$root" && grep -rlI -E -e "$R16PAT" --exclude='*-allow.tsv' -- "${roots[@]}") || rc=$?
    [ "$rc" -le 1 ] || { printf 'error\tgrep rc %s\n' "$rc"; return 2; }
    files=$(LC_ALL=C sort <<< "$files")
  else
    files=''
  fi
  allow=$base$allow # ALLOW is module-root-relative, like the entries
  [ -f "$root/$allow" ] || { printf 'error\tcannot read %s\n' "$allow"; return 2; }
  local af
  local -a afs=("$root/$allow")
  # An optional second allow file, named by the third argument: the rows of files an export leaves out sit in a file
  # that is denied with them, so a public tree has neither. Read when present; its rows are judged like the first's
  # (unused is stale), and with the file gone the files it excused fail the scan as bad lines.
  [ -n "${3:-}" ] && [ -f "$root/$base$3" ] && afs+=("$root/$base$3")
  for af in "${afs[@]}"; do
  while IFS= read -r e || [ -n "$e" ]; do
    case $e in
      '' | '#'*) ;;
      ?*$'\t'?*)
        case ${e%%$'\t'*} in
          *-allow.tsv) # an allow file is never in scope (the exclusion above), so such an entry can
                       # never excuse anything: an error, not a silent no-op
            printf 'error\tallow entry names an allow file: %s\n' "$e"; return 2 ;;
          *) ents+=("$e") ;;
        esac ;;
      *) printf 'error\tmalformed allow line: %s\n' "$e"; return 2 ;;
    esac
  done < "$af"
  done
  while IFS= read -r f; do
    [ -n "$f" ] || continue
    p=$f
    p=${p#./}; p=${p#"$T18MOD"/} # the module-root-relative spelling the allow entries match (the repo-level tool directories keep theirs)
    printf 'file\t%s\n' "$p"
    out=$(raftsim16_check "$root/$f") || { printf 'error\tawk failed on %s\n' "$f"; return 2; }
    while IFS=$'\t' read -r ln text; do
      [ -n "$ln" ] || continue
      if i=$(trim18_entry "$p" "$text" "${ents[@]}"); then used[i]=1; a=$((a + 1)); continue; fi
      printf 'bad\t%s:%s: %s\n' "$p" "$ln" "$text"
    done <<< "$out"
  done <<< "$files"
  for i in "${!ents[@]}"; do
    [ -n "${used[i]:-}" ] && continue
    f=${ents[i]%%$'\t'*}; skip=0
    e=$T18MOD; for d in "${roots[@]}" $miss; do case $f in "$d"/*) e=$d ;; esac; done # the root the entry's file hangs off: the tool directory it starts with, else the module
    for d in $miss; do [ "$d" = "$e" ] && skip=1; done
    # (no allow-file skip here: the parse above made an entry naming an allow file an error, so no
    # such entry survives to be judged stale)
    # The export shape, the same rule as trim18_scan's: an entry whose file the tree does not hold is
    # unshipped, never stale; a file the tree holds stays judged.
    if [ "$skip" -eq 0 ] && [ -n "$xshape" ] && [ ! -e "$root/$f" ] && [ ! -L "$root/$f" ]; then
      printf 'unshipped\t%s\n' "${ents[i]}"; continue
    fi
    [ "$skip" -eq 1 ] || printf 'stale\t%s\n' "${ents[i]}"
  done
  printf 'allowed\t%s\n' "$a"
}
# (the root resolver is trim18_root, sourced above: raftsim16 passes "$R16 lines" as WHAT, so the
# refusal line names its own subject, exactly as the copy it replaced did)
