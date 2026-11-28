#!/usr/bin/env bash
# Tests for scripts/helpcodes.sh (bash only, no Go): fixture trees under mktemp -d,
# the script under test copied into each fixture's scripts/ dir (so it always
# resolves its root like it does in the real tree, mutants included). Covers:
# each pattern with one positive and one near-miss negative (via --update: a
# positive leaves a count-1 row, a near-miss leaves none); the boundary trio
# (count above, equal to, below its baseline row); a new file with codes; a new
# file without codes; a stale baseline row (missing file, and a file that exists
# but is no longer scanned); every malformed-baseline shape, each with its own
# message; the empty and the missing help golden dir; the exact OK line; the
# 20-match cap; and --update writing exactly the expected baseline (cmp) with
# the check then passing. `helpcodes_test.sh mutants` plants one wrong version
# per failure path of helpcodes.sh (the over comparison flipped both ways, the
# stale-below check removed, the stale-row check removed, the sort-order check
# removed, pattern 3 without \b, pattern 4 accepting 3 digits, pattern 5 without
# its leading guard, the README.md scan dropped, the CONTRIBUTING.md scan
# dropped) and
# requires this suite to fail on each. Usage:
#   helpcodes_test.sh [mutants]        default: test the script next to this file
#   SCRIPT=<path> helpcodes_test.sh    env form the mutants mode uses
set -u
here=$(cd "$(dirname "$0")" && pwd)
SCRIPT=${SCRIPT:-$here/helpcodes.sh}
SELF=$(realpath "$0" 2>/dev/null || printf '%s\n' "$0")

# --- mutants: one wrong version per failure path -------------------------------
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

# mal_row <name> <bad baseline content, printf %b> <expected message token> <line>
mal_row() {
	local name=$1 d
	d=$(mkfix "mal-$1")
	printf '%b' "$2" >"$d/scripts/helpcodes-baseline.txt"
	want "mal-$1" 1 "$d" "helpcodes-baseline.txt: line $4: $3"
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

# --- a row whose file exists but is no longer scanned --------------------------
d=$(mkfix unscanned)
mkdir -p "$d/docs/sub"
printf '#997\n' >"$d/docs/sub/deep.md"
printf 'docs/sub/deep.md\t1\n' >"$d/scripts/helpcodes-baseline.txt"
want unscanned 1 "$d" 'baseline row for missing or unscanned file: docs/sub/deep\.md'

# --- malformed baseline shapes, each with its own message ----------------------
mal_row missing-tab  'a.txt 3'             'missing tab'                   1
mal_row two-tabs     'a\t3\t4.txt'         'two tabs'                      1
mal_row not-a-number 'x\tthree'            'count is not a number: three'  1
mal_row negative     'x\t-1'               'negative count'                1
mal_row zero         'x\t0'                'count 0'                       1
mal_row duplicate    "$help_rel/a.txt\t1\n$help_rel/a.txt\t2" 'duplicate path'      2
mal_row out-of-order "$help_rel/b.txt\t1\n$help_rel/a.txt\t1" 'out of order'        2
mal_row crlf         "$help_rel/a.txt\t1\r" 'CRLF'                          1
mal_row trailing-sp  "$help_rel/a.txt\t1 " 'trailing whitespace'           1
mal_row empty-line   "$help_rel/a.txt\t1\n\n" 'empty line'                 2
mal_row dotdot       '../help/a.txt\t1'    "path contains '\.\.'"          1
mal_row absolute     '/help/a.txt\t1'      'absolute path'                 1
mal_row comment-late "$help_rel/a.txt\t1\n# note" 'comment after data'     2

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
printf '%s\t1\ndocs/g.md\t2\n' "$help_rel/a.txt" >"$d/want-rows"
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
want update-cmp-check 0 "$d" '^helpcodes: OK \(2 files, 3 codes in baseline\)$'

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

if [ "$failed" = 0 ]; then
	echo "helpcodes_test: OK"
else
	echo "helpcodes_test: FAILED ($failed)"
	exit 1
fi
