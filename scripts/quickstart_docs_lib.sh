# quickstart_docs_lib.sh: the quickstart job's requirement of the docs, in one place. Sourced by
# scripts/quickstart_docs.sh (lint.sh's quickstart-docs section, the run on the real tree) and by
# scripts/ci_test.sh (its quickstart-docs row). The quickstart job of scripts/ci.sh runs the docs' own
# lines: every line of the sh fences of docs/quickstart.md sections 1 and 2 (the install, the PATH
# line and the example run), then the eval line of a doccheck fence of docs/exec.md, split in two so
# that a failed `mangosim env` fails the job, and the first go test -exec line of its doccheck fences.
# This check holds each of those lines to a whole line of the quickstart job, after the one before it.
# The job's lines are the body of its job_quickstart function, between the `job_quickstart() {` line
# and the `}` line that closes it: a line anywhere else in scripts/ci.sh is not one of them. So the
# docs' lines must be in the job's order, each after the one before it; what else the job runs, and
# how many times, is the job's own. It reads the three files and runs no Go: lint.sh runs it on every
# PR, where scripts/ci_test.sh (which held the rule first, and runs it still) runs on main only, after
# a docs edit that dropped a fence has merged. Its rows: the qd rows of lint_test.sh, the
# quickstart-docs table at its end, and its order property row.
#
# quickstart_docs_check ROOT CI_SH [QUICKSTART_MD EXEC_MD]: the three files under ROOT, named relative
#   to it as the findings name them (an absolute name is its own path); the defaults are the
#   repository's. Prints one line per finding, `<file>: <the piece the quickstart job needs and the
#   file does not hold>`. A file that is missing or is not a regular file, or a scripts/ci.sh with no
#   job_quickstart function body to read, is a finding of its own, and ends the check: nothing else
#   can be judged. A CR in a quoted line is shown as \r.
#   Exit 0: no finding. Exit 1: at least one.
#
# The three lines the job is held by, spelled once:
QD_EVAL='eval "$(mangosim env)"' # the docs' eval line, which the job splits in two
QD_SPLIT='env_out=$(mangosim env) || fail ' # the first half, as the job's line begins
QD_HALF='eval "$env_out"' # the second half
QD_EXEC="-exec 'mangosim exec'" # how the docs' go test line names the exec tool (double quotes pass too)

quickstart_docs_file() { # <root> <name>: the name's path under the root (an absolute name is its own path)
	case $2 in
	/*) printf '%s\n' "$2" ;;
	*) printf '%s/%s\n' "$1" "$2" ;;
	esac
}

quickstart_docs_read() { # <path>: the file's lines; rc 1 when it is missing or is not a regular file
	[ -f "$1" ] && cat -- "$1"
}

quickstart_docs_show() { printf '%s' "${1//$'\r'/\\r}"; } # a quoted line as a finding shows it

quickstart_docs_job() { # <lines>: the body of the job_quickstart function of <lines> (ci.sh without its
	# indentation): the lines after its `job_quickstart() {` line, up to the `}` line that closes it.
	# rc 1, printing nothing, when there is no such line, or more than one, or no `}` line after it.
	awk '
		$0 == "job_quickstart() {" { if (seen) twice = 1; seen = 1; injob = 1; next }
		injob && $0 == "}" { injob = 0; next }
		injob { print }
		END { exit ((seen && !twice && !injob) ? 0 : 1) }' <<<"$1"
}

quickstart_docs_first_after() { # <prev>: the first line number read (grep -n's, one per line) that is
	# greater than <prev>; nothing when there is none
	awk -v p="$1" '$1 > p' | head -n 1
	return 0
}

quickstart_docs_after() { # <job> <line> <prev>: the number of the first line of <job> (the body of the
	# job_quickstart function) that is <line> whole and comes after line <prev> of it; nothing when
	# there is no such line there. A second copy of <line> in the body is no finding: the first copy
	# after <prev> is taken.
	/usr/bin/grep -nxF -- "$2" <<<"$1" | cut -d: -f1 | quickstart_docs_first_after "$3"
	return 0
}

quickstart_docs_check() {
	local root=$1 ci=${2:?the ci.sh under test} qmd=${3:-docs/quickstart.md} emd=${4:-docs/exec.md}
	local bad=0 n=0 prev=0 at first cmd job out lines f p
	for f in "$ci" "$qmd" "$emd"; do
		p=$(quickstart_docs_file "$root" "$f")
		if ! quickstart_docs_read "$p" >/dev/null; then
			printf '%s: the file is missing or is not a regular file (the quickstart job runs the lines of these docs: the three files are read together)\n' "$f"
			bad=1
		fi
	done
	[ "$bad" -eq 0 ] || return 1
	# the quickstart job's lines without their indentation (they sit indented in their function)
	lines=$(quickstart_docs_read "$(quickstart_docs_file "$root" "$ci")" | /usr/bin/sed 's/^[[:space:]]*//')
	if ! job=$(quickstart_docs_job "$lines"); then
		printf '%s: the quickstart job has no body to read (exactly one job_quickstart() { line, closed by a } line of its own: the lines between them are the ones the docs are held to)\n' "$ci"
		return 1
	fi
	# docs/quickstart.md: the lines of the sh fences between the headings of sections 1 and 3. awk's
	# output is read as it comes: $(...) would drop the empty lines at its end, and an empty line after
	# the last command is a finding like any other.
	while IFS= read -r cmd; do
		n=$((n + 1))
		if [ -z "$cmd" ]; then
			printf '%s: command %s is an empty line (each line of the sh fences of sections 1 and 2 is a command the quickstart job runs)\n' "$qmd" "$n"
			bad=1
			continue
		fi
		at=$(quickstart_docs_after "$job" "$cmd" "$prev")
		if [ -n "$at" ]; then
			prev=$at
		else
			printf '%s: command %s, %s, is not a line of the quickstart job in %s after its line for the command before it (sections 1 and 2: each command is a line of the job, in the order of the docs)\n' \
				"$qmd" "$n" "$(quickstart_docs_show "$cmd")" "$ci"
			bad=1
		fi
	done < <(awk '
		/^## 1\. / { insec = 1 }
		/^## 3\. / { insec = 0 }
		/^```sh/ { insh = 1; next }
		/^```/ { insh = 0; next }
		insec && insh { print }' "$(quickstart_docs_file "$root" "$qmd")")
	if [ "$n" -lt 2 ]; then
		printf '%s: sections 1 and 2 hold %s commands in their sh fences; the quickstart job needs at least 2 (a heading or a fence changed?)\n' "$qmd" "$n"
		bad=1
	fi
	# docs/exec.md: the lines of its doccheck fences, the ones the docs run on this repository
	out=$(awk '/^```sh doccheck$/ { insh = 1; next } /^```/ { insh = 0; next } insh { print }' "$(quickstart_docs_file "$root" "$emd")")
	first=$(/usr/bin/grep -m1 '^eval ' <<<"$out")
	case $first in
	"$QD_EVAL") ;;
	'')
		printf '%s: no doccheck fence holds an eval line (the quickstart job runs %s from one, split in two: restore the fence)\n' "$emd" "$QD_EVAL"
		bad=1
		;;
	*)
		printf '%s: the first eval line of its doccheck fences is %s, not %s, the line the quickstart job splits in two\n' "$emd" "$(quickstart_docs_show "$first")" "$QD_EVAL"
		bad=1
		;;
	esac
	# the job's side of the eval: its first half after the lines of the quickstart.md commands, then
	# its second half after that. Every search is the first line of the job's body after the one found
	# before it (quickstart_docs_first_after); the first half is known by how the job's line begins.
	at=$(/usr/bin/grep -nF "$QD_SPLIT" <<<"$job" | /usr/bin/grep -E '^[0-9]+:env_out=' | cut -d: -f1 | quickstart_docs_first_after "$prev")
	if [ -n "$at" ]; then
		prev=$at
	else
		printf '%s: the quickstart job has no %sline after its lines for the commands of %s (the eval line of the docs is split in two here)\n' "$ci" "$QD_SPLIT" "$qmd"
		bad=1
	fi
	at=$(quickstart_docs_after "$job" "$QD_HALF" "$prev")
	if [ -n "$at" ]; then
		prev=$at
	else
		printf '%s: the quickstart job has no %s line after its env_out line\n' "$ci" "$QD_HALF"
		bad=1
	fi
	first=$(/usr/bin/grep -m1 -E "^go test .*-exec ['\"]mangosim exec['\"]" <<<"$out")
	if [ -z "$first" ]; then
		printf '%s: no doccheck fence holds a go test line with %s (the quickstart job runs it on this repository)\n' "$emd" "$QD_EXEC"
		bad=1
	elif [ -z "$(quickstart_docs_after "$job" "$first" "$prev")" ]; then
		printf '%s: the go test -exec line, %s, is not a line of the quickstart job in %s after its %s line\n' "$emd" "$(quickstart_docs_show "$first")" "$ci" "$QD_HALF"
		bad=1
	fi
	[ "$bad" -eq 0 ]
}
