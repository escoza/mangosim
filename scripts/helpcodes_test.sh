#!/usr/bin/env bash
# Tests for scripts/helpcodes.sh (bash only, no Go): fixtures under mktemp -d,
# the script under test copied into each fixture's scripts/ dir (so it always
# resolves its root like it does in the real tree, mutants included). Covers:
# each pattern with one positive and one near-miss negative (via --update: a
# positive leaves a count-1 row, a near-miss leaves none); the boundary trio
# (count above, equal to, below its baseline row); a new file with codes; a new
# file without codes; a stale baseline row (missing file, and a file that exists
# but is no longer scanned); SECURITY.md and CODE_OF_CONDUCT.md scanned, each on
# its own; the .github issue and PR templates scanned (each form on its own, one
# below a subdirectory, the PR template as a file and as a directory entry,
# several at once in sorted order, their rows together, a clean one) and nothing
# else there (workflows/, a top-level dependabot.yml or FUNDING.yml, other
# formats, a .md below PULL_REQUEST_TEMPLATE/, a same-named file elsewhere,
# ISSUE_TEMPLATE.md or a plain file ISSUE_TEMPLATE at the top level, a directory
# named like a template); a tree with none of these files passing with only the
# OK line; every
# malformed-baseline shape, each with its own
# message; the empty and the missing help golden dir; the exact OK line; the
# 20-match cap; each guard character of pattern 5 with its own negative row;
# leading zeros refused; a grep read error fails closed in check mode and
# in --update (baseline untouched); a NUL byte counted as text; and --update
# writing exactly the expected baseline (cmp) with the check then passing.
# `helpcodes_test.sh mutants` plants one wrong version
# per failure path of helpcodes.sh (the over comparison flipped both ways, the
# stale-below check removed, the stale-row check removed, the sort-order check
# removed, pattern 3 without \b, pattern 4 accepting 3 digits, pattern 5 without
# its leading guard, the README.md, SECURITY.md and CODE_OF_CONDUCT.md scans
# dropped, the file and dir guards dropped, the .github scan dropped, its
# -type f dropped, workflows/ or any path under .github/ let in, the
# ISSUE_TEMPLATE/ prefix matched without its slash, any format let in, the YAML
# forms dropped, the PR template file dropped or matched at any depth, the PR
# template directory dropped, made recursive or any format, the .github walk
# first-only and last-only) and
# requires this suite to fail on each. Usage:
#   helpcodes_test.sh [mutants]       default: test the script next to this file
#   SCRIPT=<path> helpcodes_test.sh    env form the mutants mode uses
set -u
here=$(cd "$(dirname "$0")" && pwd)
SCRIPT=${SCRIPT:-$here/helpcodes.sh}
SELF=$(realpath "$0" 2>/dev/null || printf '%s\n' "$0")

# --- mutants: one wrong version per failure path ------------------------------
if [ "${1:-}" = mutants ]; then
	M=$(mktemp -d "${TMPDIR:-/tmp}/helpcodes-mut.XXXXXX") || exit 1
	trap 'rm -rf "$M"' EXIT
	bad=0
	# name@sed expression, applied to helpcodes.sh (the plant must change the file
	# or it is a NOOP). One row per failure path.
	while IFS='@' read -r name expr; do
		[ -n "$name" ] || continue
		sed "$expr" "$SCRIPT" >"$M/h.sh" || { echo "SED-FAILED $name"; bad=1; continue; }
		if cmp -s "$SCRIPT" "$M/h.sh"; then echo "MUTANT-NOOP $name"; bad=1; continue; fi
		if SCRIPT=$M/h.sh bash "$SELF" >"$M/log" 2>&1; then echo "SURVIVED $name"; bad=1; else echo "KILLED $name"; fi
	done <<'MUT'
over-ge@s,-gt "\$m",-ge "\$m",
over-lt@s,-gt "\$m",-lt "\$m",
stale-below@s,\[ "\$c" -lt "\$m" \],false,
stale-row@s,if \[ ! -f "\$root/\$p" \] || \[ -z "\${scanned\[\$p\]:-}" \]; then,if false; then,
sort-order@s,\[\[ "\$path" > "\$prev" \]\],false,
pat3-no-boundary@s,\[a-z\]?\\b,[a-z]?,
pat5-no-guard@s,(^|[^)]*)(ops,(ops,
pat4-3or4@s|\[0-9\][{]4[}]|[0-9]{3,4}|
drop-readme@s,\[ -f "\$root/README.md" \] && files+=(README.md),:,
drop-contributing@s,\[ -f "\$root/CONTRIBUTING.md" \] && files+=(CONTRIBUTING.md),:,
drop-security@s,\[ -f "\$root/SECURITY.md" \] && files+=(SECURITY.md),:,
drop-conduct@s,\[ -f "\$root/CODE_OF_CONDUCT.md" \] && files+=(CODE_OF_CONDUCT.md),:,
no-file-guard@s,\[ -f "\$root/SECURITY.md" \] && files+=(SECURITY.md),files+=(SECURITY.md),
drop-github@s,if \[ -d "\$root/\.github" \]; then,if false; then,
no-dir-guard@s,if \[ -d "\$root/\.github" \]; then,if true; then,
github-no-type-f@s,-type f \\( \\( -path,\\( \\( -path,
github-issue-template-prefix@s,-path '\./ISSUE_TEMPLATE/\*',-path './ISSUE_TEMPLATE*',
github-workflows-in@s,\\( -path '\./ISSUE_TEMPLATE/\*' \\$,\\( \\( -path './ISSUE_TEMPLATE/*' -o -path './workflows/*' \\) \\,
github-any-yml@s,-path '\./ISSUE_TEMPLATE/\*',-path './*',
github-any-format@s,\\( -name '\*\.md' -o -name '\*\.yml' -o -name '\*\.yaml' \\),,
github-md-only@s, -o -name '\*\.yml' -o -name '\*\.yaml',,
github-no-yaml@s, -o -name '\*\.yaml',,
drop-pr-template@s,-path '\./PULL_REQUEST_TEMPLATE\.md' -o ,,
pr-template-anywhere@s,-path '\./PULL_REQUEST_TEMPLATE\.md',-name 'PULL_REQUEST_TEMPLATE.md',
drop-pr-dir@s,-path '\./PULL_REQUEST_TEMPLATE/\*\.md' ! -path '\./PULL_REQUEST_TEMPLATE/\*/\*',-false,
github-pr-dir-recursive@s, ! -path '\./PULL_REQUEST_TEMPLATE/\*/\*',,
github-pr-dir-any-format@s,-path '\./PULL_REQUEST_TEMPLATE/\*\.md' ,-path './PULL_REQUEST_TEMPLATE/*' ,
github-first-only@s,\\) -printf '%P\\0' | sort -z,\\) -printf '%P\\0' | sort -z | head -z -n 1,
github-last-only@s,\\) -printf '%P\\0' | sort -z,\\) -printf '%P\\0' | sort -z | tail -z -n 1,
MUT
	rm -rf "$M"
	[ "$bad" = 0 ] || { echo "helpcodes_test: MUTANTS FAILED"; exit 1; }
	exit 0
fi

FIX=$(mktemp -d) || exit 1
trap 'rm -rf "$FIX"' EXIT
help_rel=cmd/mangosim/testdata/golden/help

failed=0
# mkfix <name>: fixture tree with the script under test in scripts/ and a clean
# help golden file (a.txt). Prints the dir.
mkfix() {
	local d=$FIX/$1
	mkdir -p "$d/scripts" "$d/$help_rel" "$d/docs"
	cp "$SCRIPT" "$d/scripts/helpcodes.sh"
	printf 'safe help text\n' >"$d/$help_rel/a.txt"
	: >"$d/scripts/helpcodes-baseline.txt"
	printf '%s\n' "$d"
}

# want <name> <want_rc> <dir> [grep...]: run the script in <dir>, require rc and
# every grep to hit the output (patterns are ERE, checked with grep -Eq).
want() {
	local name=$1 want_rc=$2 d=$3
	shift 3
	local out rc tok ok=1
	out=$(cd "$d" && bash scripts/helpcodes.sh 2>&1)
	rc=$?
	[ "$rc" = "$want_rc" ] || { echo "FAIL $name: rc=$rc want $want_rc"; ok=0; }
	for tok in "$@"; do
		printf '%s\n' "$out" | grep -Eq "$tok" || { echo "FAIL $name: output lacks /$tok/:"; printf '%s\n' "$out" | sed 's/^/    /'; ok=0; }
	done
	if [ "$ok" = 1 ]; then echo "ok   $name"; else failed=$((failed + 1)); fi
}

# want_exact <name> <want_rc> <dir> <whole output>: as want, for a case whose whole
# output must be exactly <whole output> (rc and stdout with stderr together): a file
# or dir the scan must skip may not leave an error line next to the OK line, and
# the OK line's file count says what joined the scan.
want_exact() {
	local name=$1 want_rc=$2 d=$3 want_out=$4 out rc
	out=$(cd "$d" && bash scripts/helpcodes.sh 2>&1)
	rc=$?
	if [ "$rc" = "$want_rc" ] && [ "$out" = "$want_out" ]; then
		echo "ok   $name"
	else
		echo "FAIL $name: rc=$rc want $want_rc; output, then the wanted output:"
		printf '%s\n' "$out" | sed 's/^/    /'
		printf '%s\n' "$want_out" | sed 's/^/    /'
		failed=$((failed + 1))
	fi
}

# pat_row <name> <1|0 present> <content>: help file c.txt with <content>;
# --update must leave (1) or must not leave (0) a count-1 row for c.txt.
pat_row() {
	local name=$1 present=$2 d
	d=$(mkfix "pat-$1")
	printf '%s\n' "$3" >"$d/$help_rel/c.txt"
	if (cd "$d" && bash scripts/helpcodes.sh --update) >"$d/out" 2>&1; then :; else
		echo "FAIL $name: --update rc!=0"; sed 's/^/    /' "$d/out"; failed=$((failed + 1)); return
	fi
	local want_re='^cmd/mangosim/testdata/golden/help/c\.txt	1$'
	if [ "$present" = 1 ]; then
		if grep -q "$want_re" "$d/scripts/helpcodes-baseline.txt"; then echo "ok   $name"; else
			echo "FAIL $name: baseline lacks count-1 row for c.txt:"; sed 's/^/    /' "$d/scripts/helpcodes-baseline.txt"; failed=$((failed + 1))
		fi
	else
		if grep -q 'help/c.txt' "$d/scripts/helpcodes-baseline.txt"; then
			echo "FAIL $name: baseline has a row for the near-miss file:"; sed 's/^/    /' "$d/scripts/helpcodes-baseline.txt"; failed=$((failed + 1))
		else
			echo "ok   $name"
		fi
	fi
}

# mal_row <name> <content, printf %b> <whole msg> <line>: whole parse_err line.
mal_row() {
	local name=$1 d
	d=$(mkfix "mal-$1")
	printf '%b' "$2" >"$d/scripts/helpcodes-baseline.txt"
	want_exact "mal-$1" 1 "$d" \
		"helpcodes: scripts/helpcodes-baseline.txt: line $4: $3"
}

# --- pattern positives and near-miss negatives -------------------------------
pat_row p1-yes        1 '#997'
pat_row p1-no         0 '#12\n#12345'
pat_row p2-yes        1 'PR 123'
pat_row p2-no         0 'PRs 12'
pat_row p3-yes        1 'code X1 here'
pat_row p3-no         0 'X123 and x1'
pat_row p4-yes        1 'decision 2024'
pat_row p4-no         0 'decisions 20241'
pat_row p4-no-3digit  0 'decision 202'
pat_row p5-yes-mid    1 'see ops/plan.md'
pat_row p5-yes-start  1 'research/x'
pat_row p5-yes-rel    1 'see [the plan](../ops/x.md)'
pat_row p5-yes-rel2   1 'see [it](../../research/y.md)'
pat_row p5-yes-url    1 'docs at https://example.org/ops/z'
pat_row p5-no         0 'my-ops/ and devops/'
# One row per character the guard class excludes: dropping any of them from
# [^A-Za-z0-9_.-] makes that near-miss match, and the row shows it.
pat_row p5-no-dot     0 '.ops/x'
pat_row p5-no-us      0 'my_ops/x'
pat_row p5-no-digit   0 'v2ops/x'
pat_row p5-no-dash    0 'my-ops/x'
pat_row p5-no-letter  0 'devops/x'
pat_row p5-yes-slash-only 1 'a/ops/x'
pat_row p5b-yes       1 'see .claude/f'
pat_row p5b-no        0 'claude/x'

# --- boundary trio: count above, equal to, below the baseline row ------------
d=$(mkfix over)
printf '#997 X1 PR 12\n' >"$d/$help_rel/a.txt"
printf '%s\t2\n' "$help_rel/a.txt" >"$d/scripts/helpcodes-baseline.txt"
want over 1 "$d" 'a\.txt: 3 codes, baseline 2; new internal codes:' 'a\.txt:1: #997' 'a\.txt:1: X1' 'a\.txt:1: PR 12'

d=$(mkfix equal)
printf '#997 X1 PR 12\n' >"$d/$help_rel/a.txt"
printf '%s\t3\n' "$help_rel/a.txt" >"$d/scripts/helpcodes-baseline.txt"
want equal 0 "$d" '^helpcodes: OK \(1 files, 3 codes in baseline\)$'

d=$(mkfix below)
printf '#997 X1\n' >"$d/$help_rel/a.txt"
printf '%s\t4\n' "$help_rel/a.txt" >"$d/scripts/helpcodes-baseline.txt"
want below 1 "$d" 'a\.txt: 2 codes, baseline 4 is stale: lower it with scripts/helpcodes.sh --update'

# --- a file not in the baseline ------------------------------------------------
d=$(mkfix newfile)
printf '#997\n' >"$d/$help_rel/b.txt"
want newfile 1 "$d" 'b\.txt: 1 codes, not in baseline'

d=$(mkfix newfile-zero)
: >"$d/$help_rel/b.txt"
want newfile-zero 0 "$d" '^helpcodes: OK'

# --- stale row: baseline names a file that no longer exists --------------------
d=$(mkfix stale-row)
printf '%s\t2\n' "$help_rel/gone.txt" >"$d/scripts/helpcodes-baseline.txt"
want stale-row 1 "$d" 'baseline row for missing or unscanned file: .*gone\.txt'

# --- README.md must be scanned (dropping it from the scan leaves a stale row) --
d=$(mkfix readme)
printf '#997\n' >"$d/README.md"
printf 'README.md\t1\n' >"$d/scripts/helpcodes-baseline.txt"
want readme 0 "$d" '^helpcodes: OK \(2 files, 1 codes in baseline\)$'

# --- CONTRIBUTING.md must be scanned too: a new code there fails, its row passes --
d=$(mkfix contributing-new)
printf '#997\n' >"$d/CONTRIBUTING.md"
want contributing-new 1 "$d" '^helpcodes: CONTRIBUTING\.md: 1 codes, not in baseline'
d=$(mkfix contributing)
printf '#997\n' >"$d/CONTRIBUTING.md"
printf 'CONTRIBUTING.md\t1\n' >"$d/scripts/helpcodes-baseline.txt"
want contributing 0 "$d" '^helpcodes: OK \(2 files, 1 codes in baseline\)$'

# --- SECURITY.md and CODE_OF_CONDUCT.md are scanned: a new code in either fails, its
# row passes, each on its own (the mutants drop each scan in turn) ------------------
d=$(mkfix security-new)
printf '#997\n' >"$d/SECURITY.md"
want security-new 1 "$d" '^helpcodes: SECURITY\.md: 1 codes, not in baseline'
d=$(mkfix security)
printf '#997\n' >"$d/SECURITY.md"
printf 'SECURITY.md\t1\n' >"$d/scripts/helpcodes-baseline.txt"
want security 0 "$d" '^helpcodes: OK \(2 files, 1 codes in baseline\)$'

d=$(mkfix conduct-new)
printf '#997\n' >"$d/CODE_OF_CONDUCT.md"
want conduct-new 1 "$d" '^helpcodes: CODE_OF_CONDUCT\.md: 1 codes, not in baseline'
d=$(mkfix conduct)
printf '#997\n' >"$d/CODE_OF_CONDUCT.md"
printf 'CODE_OF_CONDUCT.md\t1\n' >"$d/scripts/helpcodes-baseline.txt"
want conduct 0 "$d" '^helpcodes: OK \(2 files, 1 codes in baseline\)$'

# --- a tree with none of them passes and prints only the OK line: the file and dir
# guards keep the scan from reading what is not there --------------------------------
d=$(mkfix absent)
want_exact absent 0 "$d" 'helpcodes: OK (1 files, 0 codes in baseline)'

# --- the .github templates are scanned, each form on its own: an issue template under
# ISSUE_TEMPLATE/, config.yml, a YAML issue form (also one below a subdirectory, the walk
# under ISSUE_TEMPLATE/ is recursive), the pull request template as the file
# PULL_REQUEST_TEMPLATE.md and as an entry of PULL_REQUEST_TEMPLATE/ --------------------
gh=.github
d=$(mkfix github-issue)
mkdir -p "$d/$gh/ISSUE_TEMPLATE"
printf 'see #997\n' >"$d/$gh/ISSUE_TEMPLATE/bug_report.md"
want github-issue 1 "$d" '^helpcodes: \.github/ISSUE_TEMPLATE/bug_report\.md: 1 codes, not in baseline'
d=$(mkfix github-config)
mkdir -p "$d/$gh/ISSUE_TEMPLATE"
printf 'about: see #997\n' >"$d/$gh/ISSUE_TEMPLATE/config.yml"
want github-config 1 "$d" '^helpcodes: \.github/ISSUE_TEMPLATE/config\.yml: 1 codes, not in baseline'
d=$(mkfix github-form-yaml)
mkdir -p "$d/$gh/ISSUE_TEMPLATE"
printf 'about: see #997\n' >"$d/$gh/ISSUE_TEMPLATE/form.yaml"
want github-form-yaml 1 "$d" '^helpcodes: \.github/ISSUE_TEMPLATE/form\.yaml: 1 codes, not in baseline'
d=$(mkfix github-form-nested)
mkdir -p "$d/$gh/ISSUE_TEMPLATE/sub"
printf 'about: see #997\n' >"$d/$gh/ISSUE_TEMPLATE/sub/form.yml"
want github-form-nested 1 "$d" '^helpcodes: \.github/ISSUE_TEMPLATE/sub/form\.yml: 1 codes, not in baseline'
d=$(mkfix github-pr)
mkdir -p "$d/$gh"
printf 'see #997\n' >"$d/$gh/PULL_REQUEST_TEMPLATE.md"
want github-pr 1 "$d" '^helpcodes: \.github/PULL_REQUEST_TEMPLATE\.md: 1 codes, not in baseline'
d=$(mkfix github-pr-dir)
mkdir -p "$d/$gh/PULL_REQUEST_TEMPLATE"
printf 'see #997\n' >"$d/$gh/PULL_REQUEST_TEMPLATE/x.md"
want github-pr-dir 1 "$d" '^helpcodes: \.github/PULL_REQUEST_TEMPLATE/x\.md: 1 codes, not in baseline'

# --- several templates with codes: every one is reported (a walk that keeps only the
# first or only the last misses the others), in sorted order, and their three rows pass
# together ---------------------------------------------------------------------------
d=$(mkfix github-several)
mkdir -p "$d/$gh/ISSUE_TEMPLATE" "$d/$gh/PULL_REQUEST_TEMPLATE"
printf 'see #997\n' >"$d/$gh/ISSUE_TEMPLATE/config.yaml"
printf 'see #997\n' >"$d/$gh/ISSUE_TEMPLATE/feature_request.md"
printf 'see #997\n' >"$d/$gh/PULL_REQUEST_TEMPLATE/02.md"
u=': 1 codes, not in baseline; run scripts/helpcodes.sh --update'
want_exact github-several 1 "$d" "helpcodes: $gh/ISSUE_TEMPLATE/config.yaml$u
helpcodes: $gh/ISSUE_TEMPLATE/feature_request.md$u
helpcodes: $gh/PULL_REQUEST_TEMPLATE/02.md$u
helpcodes: FAILED"
printf '%s\t1\n' "$gh/ISSUE_TEMPLATE/config.yaml" "$gh/ISSUE_TEMPLATE/feature_request.md" \
	"$gh/PULL_REQUEST_TEMPLATE/02.md" >"$d/scripts/helpcodes-baseline.txt"
want github-several-rows 0 "$d" '^helpcodes: OK \(4 files, 3 codes in baseline\)$'

# --- a clean template joins the scan (the OK line counts it) and passes --------------
d=$(mkfix github-clean)
mkdir -p "$d/$gh/ISSUE_TEMPLATE"
printf '## What happened\n' >"$d/$gh/ISSUE_TEMPLATE/bug_report.md"
want_exact github-clean 0 "$d" 'helpcodes: OK (2 files, 0 codes in baseline)'

# --- what stays out: only the templates are scanned. None of this joins the scan (the
# OK line still counts 1 file), a code in it is not reported, and it leaves no error
# line. workflows/ is CI configuration; a top-level dependabot.yml or FUNDING.yml is
# repository settings; other formats are not templates; a .md below
# PULL_REQUEST_TEMPLATE/ and a PULL_REQUEST_TEMPLATE.md elsewhere are not shown to a
# writer; ISSUE_TEMPLATE.md at the top level is not the forms directory; and a regular
# file named ISSUE_TEMPLATE is not one either. --------------------------------------------
d=$(mkfix github-workflows-out)
mkdir -p "$d/$gh/workflows"
printf 'see #997\n' >"$d/$gh/workflows/ci.yml"
want_exact github-workflows-out 0 "$d" 'helpcodes: OK (1 files, 0 codes in baseline)'
d=$(mkfix github-dependabot-out)
mkdir -p "$d/$gh"
printf 'see #997\n' >"$d/$gh/dependabot.yml"
printf 'see #997\n' >"$d/$gh/FUNDING.yml"
want_exact github-dependabot-out 0 "$d" 'helpcodes: OK (1 files, 0 codes in baseline)'
d=$(mkfix github-other-format-out)
mkdir -p "$d/$gh/ISSUE_TEMPLATE"
printf 'see #997\n' >"$d/$gh/ISSUE_TEMPLATE/notes.txt"
want_exact github-other-format-out 0 "$d" 'helpcodes: OK (1 files, 0 codes in baseline)'
d=$(mkfix github-pr-dir-other-format-out)
mkdir -p "$d/$gh/PULL_REQUEST_TEMPLATE"
printf 'see #997\n' >"$d/$gh/PULL_REQUEST_TEMPLATE/notes.txt"
want_exact github-pr-dir-other-format-out 0 "$d" 'helpcodes: OK (1 files, 0 codes in baseline)'
d=$(mkfix github-pr-dir-deep-out)
mkdir -p "$d/$gh/PULL_REQUEST_TEMPLATE/sub"
printf 'see #997\n' >"$d/$gh/PULL_REQUEST_TEMPLATE/sub/x.md"
want_exact github-pr-dir-deep-out 0 "$d" 'helpcodes: OK (1 files, 0 codes in baseline)'
d=$(mkfix github-pr-template-nested-out)
mkdir -p "$d/$gh/notes"
printf 'see #997\n' >"$d/$gh/notes/PULL_REQUEST_TEMPLATE.md"
want_exact github-pr-template-nested-out 0 "$d" 'helpcodes: OK (1 files, 0 codes in baseline)'
d=$(mkfix github-issue-template-md-out)
mkdir -p "$d/$gh"
printf 'see #997\n' >"$d/$gh/ISSUE_TEMPLATE.md"
want_exact github-issue-template-md-out 0 "$d" 'helpcodes: OK (1 files, 0 codes in baseline)'
d=$(mkfix github-issue-template-file)
mkdir -p "$d/$gh"
printf 'see #997\n' >"$d/$gh/ISSUE_TEMPLATE"
want_exact github-issue-template-file 0 "$d" 'helpcodes: OK (1 files, 0 codes in baseline)'

# --- a directory named like a template, ISSUE_TEMPLATE/x.md/ holding a clean .md (which is
# itself a scanned regular file under ISSUE_TEMPLATE/), is not read as a file: the OK line
# counts 2 files and nothing else is printed. Without -type f the walk lists the directory
# too, grep says "Is a directory" next to the OK line and the count says 3 files. ------
d=$(mkfix github-named-dir)
mkdir -p "$d/$gh/ISSUE_TEMPLATE/x.md"
printf 'clean\n' >"$d/$gh/ISSUE_TEMPLATE/x.md/clean.md"
want_exact github-named-dir 0 "$d" 'helpcodes: OK (2 files, 0 codes in baseline)'

# --- a row whose file exists but is no longer scanned --------------------------
d=$(mkfix unscanned)
mkdir -p "$d/docs/sub"
printf '#997\n' >"$d/docs/sub/deep.md"
printf 'docs/sub/deep.md\t1\n' >"$d/scripts/helpcodes-baseline.txt"
want unscanned 1 "$d" 'baseline row for missing or unscanned file: docs/sub/deep\.md'

# --- malformed baseline shapes, each with its whole parse_err line ------------
mal_row missing-tab  'a.txt 3' 'missing tab (row is <path><TAB><count>)' 1
mal_row two-tabs     'a\t3\t4.txt' 'two tabs' 1
mal_row not-a-number 'x\tthree' 'count is not a number: three' 1
mal_row negative     'x\t-1' 'negative count' 1
mal_row zero         'x\t0' 'count 0 (a zero row must be deleted)' 1
mal_row leading-zero-00  "$help_rel/a.txt\t00" 'count has a leading zero: 00' 1
mal_row leading-zero-007 "$help_rel/a.txt\t007" 'count has a leading zero: 007' 1
mal_row leading-zero-08  "$help_rel/a.txt\t08" 'count has a leading zero: 08' 1

# --- a multi-digit count without a leading zero still parses (control): ten
# codes against row 10 pass, so the leading-zero refusal did not eat plain 10 --
d=$(mkfix count-ten)
{
	i=1
	while [ $i -le 10 ]; do printf 'see #997\n'; i=$((i + 1)); done
} >"$d/$help_rel/a.txt"
printf '%s\t10\n' "$help_rel/a.txt" >"$d/scripts/helpcodes-baseline.txt"
want count-ten 0 "$d" '^helpcodes: OK \(1 files, 10 codes in baseline\)$'
mal_row duplicate    "$help_rel/a.txt\t1\n$help_rel/a.txt\t2" "duplicate path: $help_rel/a.txt" 2
mal_row out-of-order "$help_rel/b.txt\t1\n$help_rel/a.txt\t1" "out of order: $help_rel/a.txt after $help_rel/b.txt" 2
mal_row crlf         "$help_rel/a.txt\t1\r" 'CRLF line ending' 1
mal_row trailing-sp  "$help_rel/a.txt\t1 " 'trailing whitespace' 1
mal_row empty-line   "$help_rel/a.txt\t1\n\n" 'empty line' 2
mal_row dotdot       '../help/a.txt\t1' "path contains '..' component: ../help/a.txt" 1
mal_row absolute     '/help/a.txt\t1' 'absolute path' 1
mal_row comment-late "$help_rel/a.txt\t1\n# note" 'comment after data rows' 2

# --- missing and empty help golden dir -----------------------------------------
d=$(mkfix helpdir-empty)
rm -f "$d/$help_rel/a.txt"
want helpdir-empty 1 "$d" 'help golden dir has no files'

d=$(mkfix helpdir-missing)
rm -rf "$d/$help_rel"
want helpdir-missing 1 "$d" 'help golden dir not found'

# --- --update writes exactly the expected baseline, then the check passes ------
d=$(mkfix update-cmp)
printf 'see #997\n' >"$d/$help_rel/a.txt"
printf 'X1 and ops/x\n' >"$d/docs/g.md"
printf 'PR 12\n' >"$d/SECURITY.md"
mkdir -p "$d/.github"
printf 'see #997\n' >"$d/.github/PULL_REQUEST_TEMPLATE.md"
printf '.github/PULL_REQUEST_TEMPLATE.md\t1\nSECURITY.md\t1\n%s\t1\ndocs/g.md\t2\n' "$help_rel/a.txt" >"$d/want-rows"
{
	echo "# Baseline for scripts/helpcodes.sh: internal-code counts in user-facing text."
	echo "# Generated by scripts/helpcodes.sh --update; do not edit. Check mode fails when"
	echo "# a count rises above its row; lower a real count, then re-run --update."
	cat "$d/want-rows"
} >"$d/want-file"
(cd "$d" && bash scripts/helpcodes.sh --update) >"$d/out" 2>&1
if [ $? -ne 0 ]; then echo "FAIL update-cmp: --update rc!=0"; sed 's/^/    /' "$d/out"; failed=$((failed + 1)); fi
if cmp -s "$d/want-file" "$d/scripts/helpcodes-baseline.txt"; then echo "ok   update-cmp-baseline"; else
	echo "FAIL update-cmp-baseline: baseline differs:"; diff "$d/want-file" "$d/scripts/helpcodes-baseline.txt" | sed 's/^/    /'; failed=$((failed + 1))
fi
want update-cmp-check 0 "$d" '^helpcodes: OK \(4 files, 5 codes in baseline\)$'

# --- an over row lists at most 20 matches --------------------------------------
d=$(mkfix cap)
{
	i=1
	while [ $i -le 25 ]; do printf 'see #997\n'; i=$((i + 1)); done
} >"$d/$help_rel/a.txt"
printf '%s\t24\n' "$help_rel/a.txt" >"$d/scripts/helpcodes-baseline.txt"
out=$(cd "$d" && bash scripts/helpcodes.sh 2>&1)
rc=$?
if [ "$rc" = 1 ] &&
	[ "$(printf '%s\n' "$out" | grep -c 'a\.txt:[0-9]*:')" = 20 ] &&
	printf '%s\n' "$out" | grep -q '(5 more matches not shown)'; then
	echo "ok   cap-20"
else
	echo "FAIL cap-20: rc=$rc or match cap wrong:"; printf '%s\n' "$out" | sed 's/^/    /'; failed=$((failed + 1))
fi

# --- a NUL byte must not switch grep to binary mode: -a keeps the count equal
# to the number of matches. ugrep without -a counts 0, so `binary` tells 0 from
# 1 on ugrep; GNU grep without -a prints one "Binary file matches" line (empty
# stdout counts as 1), so `binary-two` tells GNU's 1 from 2. -------------------
d=$(mkfix binary)
printf '#123\0x\n' >"$d/$help_rel/a.txt"
printf '%s\t1\n' "$help_rel/a.txt" >"$d/scripts/helpcodes-baseline.txt"
want binary 0 "$d" '^helpcodes: OK \(1 files, 1 codes in baseline\)$'

d=$(mkfix binary-two)
printf '#123\0#456\n' >"$d/$help_rel/a.txt"
printf '%s\t2\n' "$help_rel/a.txt" >"$d/scripts/helpcodes-baseline.txt"
want binary-two 0 "$d" '^helpcodes: OK \(1 files, 2 codes in baseline\)$'

# --- a grep failure fails closed: rc 2 is a read error, not zero codes. PATH
# shim: `grep` exits 2 (with a message) when one argument is the help file the
# script reads (HC_GREP_FAIL), whatever the flags; else the real grep. --------
realgrep=$(command -v grep)
shim=$FIX/shim
mkdir -p "$shim"
{
	printf '#!/usr/bin/env bash\n'
	printf '# grep-err-second: fires only on its file, never the first one.\n'
	printf 'for a in "$@"; do\n'
	printf '\t[ -n "${HC_GREP_FAIL:-}" ] && [ "$a" = "$HC_GREP_FAIL" ] && { echo "grep: simulated read error" >&2; exit 2; }\n'
	printf 'done\n'
	printf 'exec %q "$@"\n' "$realgrep"
} >"$shim/grep"
chmod +x "$shim/grep"

# Check mode: rc 1 and the whole output (shim line plus failed-file line).
d=$(mkfix grep-err-check)
want="grep: simulated read error
helpcodes: grep failed (rc 2): $d/$help_rel/a.txt"
out=$(cd "$d" && PATH=$shim:$PATH HC_GREP_FAIL=$d/$help_rel/a.txt \
	bash scripts/helpcodes.sh 2>&1)
rc=$?
if [ "$rc" = 1 ] && [ "$out" = "$want" ]; then
	echo "ok   grep-err-check"
else
	echo "FAIL grep-err-check: rc=$rc want 1, or output differs:"
	printf '%s\n' "$out" | sed 's/^/    /'
	failed=$((failed + 1))
fi

# --update: rc 1, the whole output, baseline byte-identical (cmp), no .tmp.
d=$(mkfix grep-err-update)
printf 'see #997\n' >"$d/$help_rel/a.txt"
printf '%s\t1\n' "$help_rel/a.txt" >"$d/scripts/helpcodes-baseline.txt"
cp "$d/scripts/helpcodes-baseline.txt" "$d/before"
want="grep: simulated read error
helpcodes: grep failed (rc 2): $d/$help_rel/a.txt"
out=$(cd "$d" && PATH=$shim:$PATH HC_GREP_FAIL=$d/$help_rel/a.txt \
	bash scripts/helpcodes.sh --update 2>&1)
rc=$?
ok=1
[ "$rc" = 1 ] || { echo "FAIL grep-err-update: rc=$rc want 1"; ok=0; }
cmp -s "$d/before" "$d/scripts/helpcodes-baseline.txt" ||
	{ echo "FAIL grep-err-update: baseline changed"; ok=0; }
[ -e "$d/scripts/helpcodes-baseline.txt.tmp" ] &&
	{ echo "FAIL grep-err-update: .tmp left behind"; ok=0; }
[ "$out" = "$want" ] || { echo "FAIL grep-err-update: output differs"; ok=0; }
if [ "$ok" = 1 ]; then
	echo "ok   grep-err-update"
else
	printf '%s\n' "$out" | sed 's/^/    /'
	failed=$((failed + 1))
fi

# A split flag list (-a -n -E -o) reaches the same read error: the shim keys on
# the file it reads. Rewrite only count_codes; the sed must hit one line.
d=$(mkfix grep-err-flags)
sed '/out=\$(grep -anEo/s/-anEo/-a -n -E -o/' "$SCRIPT" \
	>"$d/scripts/helpcodes.sh"
if [ "$(grep -c -- '-a -n -E -o' "$d/scripts/helpcodes.sh")" = 1 ]; then
	want="grep: simulated read error
helpcodes: grep failed (rc 2): $d/$help_rel/a.txt"
	out=$(cd "$d" && PATH=$shim:$PATH HC_GREP_FAIL=$d/$help_rel/a.txt \
		bash scripts/helpcodes.sh 2>&1)
	rc=$?
	if [ "$rc" = 1 ] && [ "$out" = "$want" ]; then
		echo "ok   grep-err-flags"
	else
		echo "FAIL grep-err-flags: rc=$rc want 1, or output differs:"
		printf '%s\n' "$out" | sed 's/^/    /'
		failed=$((failed + 1))
	fi
else
	echo "FAIL grep-err-flags: sed did not rewrite exactly one line"
	failed=$((failed + 1))
fi

# The shim fires only on its file: README.md sorts first, so the second row
# fails a.txt after a clean README.md; a shim that failed every grep would
# name README.md and this row would fail.
d=$(mkfix grep-err-second)
printf 'safe readme\n' >"$d/README.md"
want="grep: simulated read error
helpcodes: grep failed (rc 2): $d/$help_rel/a.txt"
out=$(cd "$d" && PATH=$shim:$PATH HC_GREP_FAIL=$d/$help_rel/a.txt \
	bash scripts/helpcodes.sh 2>&1)
rc=$?
if [ "$rc" = 1 ] && [ "$out" = "$want" ]; then
	echo "ok   grep-err-second"
else
	echo "FAIL grep-err-second: rc=$rc want 1, or output differs:"
	printf '%s\n' "$out" | sed 's/^/    /'
	failed=$((failed + 1))
fi

if [ "$failed" = 0 ]; then
	echo "helpcodes_test: OK"
else
	echo "helpcodes_test: FAILED ($failed)"
	exit 1
fi
