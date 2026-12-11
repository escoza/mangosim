#!/usr/bin/env bash
# Ratchet against internal project codes in user-facing text: the help goldens
# (cmd/mangosim/testdata/golden/help/), README.md, CONTRIBUTING.md, SECURITY.md,
# CODE_OF_CONDUCT.md, the .github issue and PR templates and docs/*.md must not
# gain PR or issue numbers (#997), plan or review codes (X1, Q5, D16, F13a),
# decision numbers or paths into the private ops tree (ops/, research/, .claude/).
#
# Usage: helpcodes.sh [--update] [DIR]
#   DIR is the mangosim tree to scan; default is the tree this script lives in
#   (scripts/../). Baseline: scripts/helpcodes-baseline.txt, one row per
#   scanned file with a nonzero count, `<path relative to mangosim><TAB><count>`,
#   sorted by path (C locale); `#` comment lines only at the top. Regenerate it
#   with --update. Check mode (default) fails when a file's count rises above
#   its baseline row, when a count drops below one (stale baseline: lower it),
#   when an unlisted file has codes, or when a baseline row names a file that no
#   longer exists or is no longer scanned. The baseline parser fails closed on
#   malformed rows. Exit 0 prints one `helpcodes: OK (...)` line.
set -u
export LC_ALL=C
here=$(cd "$(dirname "$0")" && pwd)

mode=check
root=""
for arg in "$@"; do
	case $arg in
	--update) mode=update ;;
	-h | --help)
		sed -n '2,13p' "$0" | sed 's/^# \{0,1\}//'
		exit 0
		;;
	-*)
		echo "helpcodes: unknown option: $arg (usage: helpcodes.sh [--update] [DIR])" >&2
		exit 2
		;;
	*)
		[ -z "$root" ] || {
			echo "helpcodes: exactly one DIR argument allowed (got: '$root' and '$arg')" >&2
			exit 2
		}
		root=$arg
		;;
	esac
done
[ -n "$root" ] || root=$(cd "$here/.." && pwd)
root=$(cd "$root" && pwd) || {
	echo "helpcodes: DIR does not exist: $root" >&2
	exit 1
}
baseline=$root/scripts/helpcodes-baseline.txt

# The patterns, extended regex, one count per match. Do not add patterns here
# without a spec row: every match feeds the baseline ratchet.
patterns=(
	'#[0-9]{3,4}\b'
	'\bPR[- ]?[0-9]+'
	'\b[A-Z][0-9]{1,2}[a-z]?\b'
	'\b[Dd]ecisions? [0-9]{4}\b'
	# Pattern 5's guard accepts any `/` before the name. That alone covers a
	# `../` run into the private tree (`../ops/…`, `../../research/…`: the `/`
	# right before the name) and URL paths (`https://…/ops/…`); a letter, digit,
	# `_`, `-` or `.` right before the name still excludes it (`my-ops/`,
	# `devops/`, `.ops/`).
	'(^|[^A-Za-z0-9_.-])(ops|research)/'
	'\.claude/'
)

helpdir=$root/cmd/mangosim/testdata/golden/help
helprel=cmd/mangosim/testdata/golden/help/

# scan_files: set files[] to every scanned path, relative to $root, sorted
# (C locale): every file under the help golden dir, plus README.md,
# CONTRIBUTING.md, SECURITY.md, CODE_OF_CONDUCT.md, the .github issue and PR
# templates (the allow-list at the .github walk) and docs/*.md (non-recursive).
# Fails closed when the help dir is missing or empty.
files=()
scan_files() {
	if [ ! -d "$helpdir" ]; then
		echo "helpcodes: help golden dir not found: ${helprel%/} (pass the module tree as DIR)" >&2
		exit 1
	fi
	local p
	while IFS= read -r -d '' p; do files+=("$helprel$p"); done < <(
		cd "$helpdir" && find . -type f -printf '%P\0' | sort -z
	)
	if [ "${#files[@]}" -eq 0 ]; then
		echo "helpcodes: help golden dir has no files: ${helprel%/}" >&2
		exit 1
	fi
	[ -f "$root/README.md" ] && files+=(README.md)
	[ -f "$root/CONTRIBUTING.md" ] && files+=(CONTRIBUTING.md)
	[ -f "$root/SECURITY.md" ] && files+=(SECURITY.md)
	[ -f "$root/CODE_OF_CONDUCT.md" ] && files+=(CODE_OF_CONDUCT.md)
	# The .github allow-list, nothing else under it: every .md, .yml or .yaml file
	# under ISSUE_TEMPLATE/ (the issue forms and their config.yml), and the pull
	# request template, PULL_REQUEST_TEMPLATE.md or a .md file directly inside
	# PULL_REQUEST_TEMPLATE/ (find's * spans slashes, hence the second -path).
	# That is the text the issue and pull request forms show a writer. workflows/
	# is CI configuration, and a later dependabot.yml or FUNDING.yml would be
	# repository settings: neither is user text, and neither is scanned.
	if [ -d "$root/.github" ]; then
		while IFS= read -r -d '' p; do files+=(".github/$p"); done < <(
			cd "$root/.github" && find . -type f \( \( -path './ISSUE_TEMPLATE/*' \
				\( -name '*.md' -o -name '*.yml' -o -name '*.yaml' \) \) -o \
				-path './PULL_REQUEST_TEMPLATE.md' -o \
				\( -path './PULL_REQUEST_TEMPLATE/*.md' ! -path './PULL_REQUEST_TEMPLATE/*/*' \) \
			\) -printf '%P\0' | sort -z
		)
	fi
	if [ -d "$root/docs" ]; then
		for p in "$root"/docs/*.md; do
			[ -f "$p" ] && files+=("docs/${p##*/}")
		done
	fi
	local sorted=()
	while IFS= read -r -d '' p; do sorted+=("$p"); done < <(
		printf '%s\0' "${files[@]}" | sort -z
	)
	files=("${sorted[@]}")
}

# count_codes <abs path>: print how many matches all patterns find (one per match).
# Keep grep's rc: 1 is no match (zero codes), but any other rc (2 is a read
# error) must not read as zero codes, or check mode would pass a file it could
# not read and --update would silently drop its row. -a scans a file with a NUL
# byte as text instead of switching grep to binary mode.
count_codes() {
	local out rc
	out=$(grep -anEo "${patterns[@]/#/-e}" -- "$1")
	rc=$?
	case $rc in
	0) printf '%s\n' "$out" | wc -l ;;
	1) printf '0\n' ;;
	*)
		echo "helpcodes: grep failed (rc $rc): $1" >&2
		return 1
		;;
	esac
}

# list_codes <abs path>: the matches, one per line, `<line>:<match>`. -a as above.
list_codes() {
	grep -anEo "${patterns[@]/#/-e}" -- "$1"
}

scan_files

if [ "$mode" = update ]; then
	tmp=$baseline.tmp
	rows=0
	codes=0
	{
		echo "# Baseline for scripts/helpcodes.sh: internal-code counts in user-facing text."
		echo "# Generated by scripts/helpcodes.sh --update; do not edit. Check mode fails when"
		echo "# a count rises above its row; lower a real count, then re-run --update."
		for f in "${files[@]}"; do
			c=$(count_codes "$root/$f") || {
				rm -f "$tmp"
				exit 1
			}
			if [ "$c" -ne 0 ]; then
				printf '%s\t%s\n' "$f" "$c"
				rows=$((rows + 1))
				codes=$((codes + c))
			fi
		done
	} >"$tmp" && mv "$tmp" "$baseline"
	echo "helpcodes: wrote scripts/helpcodes-baseline.txt ($rows rows, $codes codes)"
	exit 0
fi

# --- check mode: parse the baseline, failing closed on malformed rows --------
declare -A bcount=()
bpaths=()
parse_err() { # <line number> <what>
	echo "helpcodes: scripts/helpcodes-baseline.txt: line $1: $2" >&2
	exit 1
}
if [ ! -f "$baseline" ]; then
	echo "helpcodes: baseline not found: scripts/helpcodes-baseline.txt (run scripts/helpcodes.sh --update)" >&2
	exit 1
fi
tab=$'\t'
linebuf=''
linenum=0
seen_data=0
prev=''
while IFS= read -r linebuf || [ -n "$linebuf" ]; do
	linenum=$((linenum + 1))
	case $linebuf in
	'') parse_err "$linenum" "empty line" ;;
	esac
	case $linebuf in
	*$'\r') parse_err "$linenum" "CRLF line ending" ;;
	esac
	case $linebuf in
	\#*)
		[ "$seen_data" -eq 0 ] || parse_err "$linenum" "comment after data rows"
		continue
		;;
	esac
	case $linebuf in
	*[[:space:]]) parse_err "$linenum" "trailing whitespace" ;;
	esac
	notab=${linebuf//"$tab"/}
	ntab=$(( ${#linebuf} - ${#notab} ))
	case $ntab in
	0) parse_err "$linenum" "missing tab (row is <path><TAB><count>)" ;;
	1) : ;;
	*) parse_err "$linenum" "two tabs" ;;
	esac
	path=${linebuf%%"$tab"*}
	count=${linebuf##*"$tab"}
	case $path in
	'') parse_err "$linenum" "empty path" ;;
	/*) parse_err "$linenum" "absolute path" ;;
	.. | ../* | */.. | */../*) parse_err "$linenum" "path contains '..' component: $path" ;;
	esac
	case $count in
	'') parse_err "$linenum" "empty count" ;;
	-*) parse_err "$linenum" "negative count" ;;
	*[!0-9]*) parse_err "$linenum" "count is not a number: $count" ;;
	0) parse_err "$linenum" "count 0 (a zero row must be deleted)" ;;
	0*) parse_err "$linenum" "count has a leading zero: $count" ;;
	esac
	[ -z "${bcount[$path]+x}" ] || parse_err "$linenum" "duplicate path: $path"
	[ -z "$prev" ] || [[ "$path" > "$prev" ]] || parse_err "$linenum" "out of order: $path after $prev"
	bcount[$path]=$count
	bpaths+=("$path")
	prev=$path
	seen_data=1
done <"$baseline"

# A baseline row must name a file that exists and is still scanned.
declare -A scanned=()
for f in "${files[@]}"; do scanned[$f]=1; done
total=0
for p in ${bpaths[@]+"${bpaths[@]}"}; do
	if [ ! -f "$root/$p" ] || [ -z "${scanned[$p]:-}" ]; then
		echo "helpcodes: baseline row for missing or unscanned file: $p (re-run scripts/helpcodes.sh --update)" >&2
		exit 1
	fi
	total=$((total + bcount[$p]))
done

# --- compare each scanned file against its row -------------------------------
bad=0
for f in "${files[@]}"; do
	c=$(count_codes "$root/$f") || exit 1
	if [ -n "${bcount[$f]+x}" ]; then
		m=${bcount[$f]}
		if [ "$c" -gt "$m" ]; then
			echo "helpcodes: $f: $c codes, baseline $m; new internal codes:"
			matches=$(list_codes "$root/$f")
			n=$(printf '%s\n' "$matches" | wc -l)
			printf '%s\n' "$matches" | head -n 20 | while IFS= read -r mt; do
				echo "  $f:${mt%%:*}: ${mt#*:}"
			done
			[ "$n" -le 20 ] || echo "  ... ($((n - 20)) more matches not shown)"
			bad=1
		elif [ "$c" -lt "$m" ]; then
			echo "helpcodes: $f: $c codes, baseline $m is stale: lower it with scripts/helpcodes.sh --update"
			bad=1
		fi
	elif [ "$c" -ne 0 ]; then
		echo "helpcodes: $f: $c codes, not in baseline; run scripts/helpcodes.sh --update"
		bad=1
	fi
done

if [ "$bad" -ne 0 ]; then
	echo "helpcodes: FAILED"
	exit 1
fi
echo "helpcodes: OK (${#files[@]} files, $total codes in baseline)"
