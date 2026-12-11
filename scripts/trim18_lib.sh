# trim18_lib.sh - the trim18 guard's scanner, sourced (never run) by scripts/sweep12h_test.sh's test 18 and by
# scripts/trim18.sh: the guest OS word ($W18, assembled so no file of ours spells it) and the four
# functions around it. The suite's fixture rows (the t18 table, the scan and root fixtures) are the
# tests for these; scripts/trim18.sh is the same guard's real-repo run, and lint.sh runs that,
# so the unit gate catches a guest go build line without -trimpath -buildvcs=false before merge.
# Byte-moved from sweep12h_test.sh (the move is checked pure: the bodies compare equal to origin/main).
W18='wa''sip1'  # the guest OS word
# The module directory's own name, read from where this file sits (<module>/scripts/), never spelled: in
# the checkout shape the module is that subdirectory of the root; in the flat shape (the export's
# layout, the module at the repo root, and the unit-gate tree) no prefix is added or stripped at all.
T18MOD=$(basename -- "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)")
# The export-shape predicate, the one rule lint.sh (which sections run) and both scans (which stale
# entries are judged) share. $T18INTERNAL are the three scripts behind lint.sh's internal sections;
# scripts/export-deny.txt denies all three (scripts/rename18*, scripts/export*), so the private tree holds
# all three and the public export none. A tree holding one or two is neither shape (a broken copy), and
# every caller fails it. lint_test.sh's "internal: real tree" rows pin both halves on the real tree: it
# tracks all three (the private tree never takes the export branch) and the export lists deny all three
# (the export never lands on a partial count).
T18INTERNAL='scripts/rename18.sh scripts/rename18_post.sh scripts/export_test.sh'
trim18_internal() { # trim18_internal MODROOT: print how many of $T18INTERNAL MODROOT holds (0 to 3); any entry counts,
                     # a directory or a dangling link included, so a broken copy reads as partial, never as none
  local n=0 s
  for s in $T18INTERNAL; do { [ -e "$1/$s" ] || [ -L "$1/$s" ]; } && n=$((n + 1)); done
  printf '%s\n' "$n"
}
trim18_xshape() { # trim18_xshape FLAT ROOT: the scans' export flag. Prints 1 when FLAT is set and ROOT holds none
                  # of $T18INTERNAL (the export shape), nothing when FLAT is empty (the checkout shape is never
                  # the export) or ROOT holds all three; with one or two it prints an error record and rc 2.
  local n
  [ -n "$1" ] || return 0
  n=$(trim18_internal "$2")
  case $n in
    0) printf '1\n' ;;
    3) ;;
    *) printf 'error\tpartial export shape: %s of the 3 internal scripts (%s) under %s\n' "$n" "$T18INTERNAL" "$2"; return 2 ;;
  esac
}
trim18_check() { # trim18_check FILE: "LINENO<TAB>TEXT" for each failing logical line of FILE, when FILE
                 # is in scope (names $W18); rc != 0 on an awk error
  awk -v w="$W18" '
function nb(s,   n) {  # B; the next match starts at the trailing boundary of this one (the next go may need it)
  n = 0
  while (match(s, BRE)) { n++; s = substr(s, RSTART + RLENGTH - 1) }
  return n
}
function nf(s, re,   c) { c = s; return gsub(re, "", c) }
function judge(ln, text,   s, b, code, n, i, sg, cg, sum) {
  s = text; sub(/^[[:space:]]+/, "", s); sub(/[[:space:]]+$/, "", s)
  b = nb(s)
  if (b == 0) return
  code = s; if (s !~ /^(#|\/\/)/) sub(/[[:space:]]#.*$/, "", code)
  # Segments: a plain text split at ; & | (quotes not honoured: errs toward failing). code is a prefix
  # of s that ends before whitespace, so with m segments of code, cg[i] = sg[i] for i < m and cg[m] is a
  # prefix of sg[m]; a segment past m lies wholly in the trailing comment, cg[i] is empty for it, so it
  # has no T or V.
  n = split(s, sg, SEP); split(code, cg, SEP)
  sum = 0
  for (i = 1; i <= n; i++) {
    b = nb(sg[i]); sum += b
    if (b == 0) continue
    if (b <= nf(cg[i], TRE) && b <= nf(cg[i], VRE)) continue
    bad[++nbad] = ln "\t" s; return
  }
  if (sum < nb(s)) bad[++nbad] = ln "\t" s  # a build the split cut in two (go -C a;b build, ${GO:-a;b} build)
}
BEGIN {
  W = "A-Za-z0-9_.~${}/-"  # word and path characters: none of them may come right before a go word
  BRE = "(^|[^" W "])(go|[$]GO|[$][{]GO[^}]*[}]|[" W "]*/go)[\"\047]?([[:space:]]+-C[[:space:]]+[^[:space:]]+)?[[:space:]]+[\"\047]?build([^" W "]|$)"
  A = "(^|[[:space:]]|(^|[^A-Za-z0-9_])GOFLAGS=[\"\047]?)"  # a flag word start: the segment start,
                                                           # whitespace, or the opening of a GOFLAGS value
  TRE = A "-trimpath([^A-Za-z0-9_=-]|$)"
  VRE = A "-buildvcs=false([^A-Za-z0-9_]|$)"
  SEP = ";|&|[|]"  # command separators ; & && | ||; && and || split twice (an empty segment has no build),
                   # and so does the & of a redirection (2>&1, &>), which only errs toward failing
}
{
  if (index($0, w)) scope = 1
  if (joined == "") jno = NR
  if ($0 ~ /\\$/) { joined = joined substr($0, 1, length($0) - 1) " "; next }
  judge(jno, joined $0); joined = ""
}
END {
  if (joined != "") judge(jno, joined)
  if (scope) for (i = 1; i <= nbad; i++) print bad[i]
}' "$1"
}
trim18_entry() { # trim18_entry PATH TEXT ENTRY...: print the index of the ENTRY ("PATH<TAB>TEXT") that
                 # excuses TEXT in PATH: path and whole text equal, no fragment, prefix or suffix match
  local f=$1 c=$2 e i=0; shift 2
  for e in "$@"; do
    if [ "$f" = "${e%%$'\t'*}" ] && [ "$c" = "${e#*$'\t'}" ]; then echo "$i"; return 0; fi
    i=$((i + 1))
  done
  return 1
}
trim18_scan() { # trim18_scan ROOT ALLOW: judge every file in scope under ROOT (ALLOW, the allow file's module-root-relative
                # path, is skipped: it quotes the lines it excuses). Prints "file<TAB>PATH" per file in
                # scope, "bad<TAB>PATH:LINE: TEXT" per failing line no entry excuses, "stale<TAB>ENTRY" per
                # unused entry, "allowed<TAB>N"; on a tool error "error<TAB>WHY" and rc 2. The listing is
                # git grep when ROOT is itself a checkout's toplevel — the same never-a-parent rule as
                # trim18_root: a tree nested inside another work tree is never scanned as part of it,
                # so the enclosing repo's ignore rules never hide the nested tree's own files (git grep
                # there would honour its .gitignore; a toplevel ROOT does honour its own) — else grep -r
                # over the same roots with the same exclusions, sorted (git's order), so a
                # git archive export — the same tree with no .git, what every dispatch job runs from —
                # scans the same files and a re-run there ends rc 0, and so does one nested inside
                # another checkout (its own files, never the enclosing tree's). Every *allow.tsv is
                # out of scope, not only the scan's own allow file: an allow file quotes the lines
                # it excuses verbatim (build lines included), so a second guard's allow file that
                # quotes this guard's excused lines would otherwise drag each guard into flagging
                # the other's quoting rows, one round of new quoting rows per round, forever.
                # A root that is not there is skipped by both branches (git grep's pathspec skips it too;
                # an export ships mangosim/ only), and an allow entry under a skipped root is not judged
                # stale: its file was never in scope. In the unit-gate tree shape (no mangosim/ dir, a
                # mangosim-only tree whose top holds scripts/sweep_lib.sh) the single root is `.` — the
                # tree's own files only, so a tree nested inside another work tree is still never part
                # of what is scanned. ALLOW, the printed paths and the entries are relative to the
                # module root in both shapes (scripts/..., never the checkout directory's name; a
                # path in the repo-level tool directory keeps its repo path), so one allow file
                # matches in either; entries under .claude/bin, which such a tree never ships, are
                # staleness-skipped like in an export. A grep error (rc >= 2) on a root that is there
                # stays a hard error, like git grep's.
  local root=$1 allow=$2 files f e ln text out i rc=0 a=0 d skip top p flat='' base='' xshape=''
  local -a ents=() used=() roots=()
  local miss=''
  if [ ! -f "$root/$T18MOD/scripts/sweep_lib.sh" ] && [ -f "$root/scripts/sweep_lib.sh" ]; then
    flat=1 # the flat shape (the export's layout, the unit-gate tree): the module sits at the root itself;
           # the marker file, not a bare directory of the module's name (the export's guest package
           # directory can share it), decides the checkout shape
    roots+=('.')
    [ -d "$root/.claude/bin" ] || miss=' .claude/bin'
  else
    base=$T18MOD/ # the checkout shape: module-root-relative paths hang off the module dir
    for d in "$T18MOD" .claude/bin; do
      if [ -d "$root/$d" ]; then roots+=("$d"); else miss="$miss $d"; fi
    done
  fi
  xshape=$(trim18_xshape "$flat" "$root") || { printf '%s\n' "$xshape"; return 2; }
  if top=$(git -C "$root" rev-parse --show-toplevel 2>/dev/null) && [ "$top" -ef "$root" ]; then
    files=$(cd "$root" && git grep -l -I --untracked -F "$W18" -- "${roots[@]}" ':!*.md' ':!*.go' ':!*allow.tsv') || rc=$?
    [ "$rc" -le 1 ] || { printf 'error\tgit grep rc %s\n' "$rc"; return 2; }
  elif [ "${#roots[@]}" -gt 0 ]; then
    files=$(cd "$root" && grep -rlI -F --exclude='*.md' --exclude='*.go' --exclude='*allow.tsv' -- "$W18" "${roots[@]}") || rc=$?
    [ "$rc" -le 1 ] || { printf 'error\tgrep rc %s\n' "$rc"; return 2; }
    files=$(LC_ALL=C sort <<< "$files")
  else
    files=''
  fi
  allow=$base$allow # ALLOW is module-root-relative, like the entries
  [ -r "$root/$allow" ] || { printf 'error\tcannot read %s\n' "$allow"; return 2; }
  while IFS= read -r e || [ -n "$e" ]; do
    case $e in
      '' | '#'*) ;;
      ?*$'\t'?*) ents+=("$e") ;;
      *) printf 'error\tmalformed allow line: %s\n' "$e"; return 2 ;;
    esac
  done < "$root/$allow"
  while IFS= read -r f; do
    [ -n "$f" ] || continue
    p=$f
    p=${p#./}; p=${p#"$T18MOD"/} # the module-root-relative spelling the allow entries match (the repo-level tool directories keep theirs)
    printf 'file\t%s\n' "$p"
    out=$(trim18_check "$root/$f") || { printf 'error\tawk failed on %s\n' "$f"; return 2; }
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
    # The export shape (trim18_xshape): an entry whose file the tree does not hold names a file the export
    # denies, since the export copies every allowed path; it is printed as unshipped, never as stale. Its
    # file exists in the private tree, which judges it there. A file the tree holds stays judged.
    if [ "$skip" -eq 0 ] && [ -n "$xshape" ] && [ ! -e "$root/$f" ] && [ ! -L "$root/$f" ]; then
      printf 'unshipped\t%s\n' "${ents[i]}"; continue
    fi
    [ "$skip" -eq 1 ] || printf 'stale\t%s\n' "${ents[i]}"
  done
  printf 'allowed\t%s\n' "$a"
}
trim18_root() { # trim18_root DIR [WHAT]: print the root trim18_scan takes for the real repo at DIR (the suite's
                # repo parent): the git toplevel only when that toplevel IS DIR (a checkout laid out at
                # DIR), else DIR itself — never a parent. DIR is SWEEP_LIB's repo parent by construction,
                # so a toplevel other than DIR is always a foreign tree an export was nested inside (the
                # scratch shape: a tree under a repo), and handing the guard that enclosing tree let a
                # nested export judge the OUTER checkout and pass while its own files were never in scope
                # (#937 round 1, BLOCKING 1). WHAT (default "guest build lines") is what the refusal line
                # says cannot be checked: trim18 keeps its wording, and raftsim16_lib.sh — which shares
                # this resolver and this file's entry matcher instead of copying them — passes its own
                # subject. Refused — rc 1 and a refusal line on stdout — unless the
                # root holds scripts/sweep_lib.sh (the checkout or the export shape: mangosim's
                # contents under a mangosim/ dir), or — the unit-gate tree shape (#1078 round 3:
                # ugate.sh rsyncs the mangosim directory itself into <scratch>/ugate-tree-K, so
                # scripts/ sits at the tree's top with no mangosim/ parent and lint.sh, which the gate
                # runs exactly there, failed) — the root holds scripts/sweep_lib.sh at its own top, a
                # mangosim-only tree; it then roots at itself and the scan runs over `.`. Such a tree is
                # never scanned when it is a SUBDIRECTORY of a real checkout (a toplevel that itself
                # holds scripts/sweep_lib.sh): the checkout, .claude/bin included, is the thing
                # to scan, and a scope split to the subdir would pass while .claude/bin was never
                # judged. Never scan (nor pass on) a directory the checkout or export did not lay out.
  local root='' top='' mt='' ck='' what=${2:-guest build lines}
  root=$(git -C "$1" rev-parse --show-toplevel 2>/dev/null) || root=''
  if [ -n "$root" ] && [ "$root" -ef "$1" ]; then ck=1; else root=$(cd "$1" && pwd); fi
  # A module subdirectory that is its own git toplevel is a separate checkout nested in DIR (the
  # export's clone, the module at its repo root, under a parent that is not a checkout): never the
  # checkout shape, so the parent is refused and the caller roots at the module itself (flat).
  # The same holds for a DIR that is no checkout toplevel (ck empty: a plain directory) whose module
  # subdirectory holds none of $T18INTERNAL: that is the public export copied into it, not a clone
  # (`export.sh --copy <dir>/<name>`, release checklist step 4; 0.3.1's run took it for the checkout
  # shape, so every allow entry for a file the export denies failed as stale). The export ships flat:
  # rooted at the module, trim18_xshape prints those entries as unshipped. A checkout toplevel keeps
  # the checkout shape whatever the count (its git holds the module dir), and so does a git-less
  # private copy (a dispatch job tree), which holds all three.
  mt=$(git -C "$root/$T18MOD" rev-parse --show-toplevel 2>/dev/null) || mt=''
  if [ -f "$root/$T18MOD/scripts/sweep_lib.sh" ] && { [ -z "$mt" ] || ! [ "$mt" -ef "$root/$T18MOD" ]; } &&
    { [ -n "$ck" ] || [ "$(trim18_internal "$root/$T18MOD")" != 0 ]; }; then
    printf '%s\n' "$root"
    return 0
  fi
  top=$(git -C "$1" rev-parse --show-toplevel 2>/dev/null) || top=''
  if [ -f "$root/scripts/sweep_lib.sh" ] && { [ -z "$top" ] || [ ! -f "$top/$T18MOD/scripts/sweep_lib.sh" ]; }; then
    printf '%s\n' "$root" # the unit-gate tree shape: a mangosim-only tree roots at itself
    return 0
  fi
  printf 'no %s checkout at %s (its root %s holds no %s/scripts/sweep_lib.sh); cannot check the %s\n' "$T18MOD" "$1" "$root" "$T18MOD" "$what"
  return 1
}
