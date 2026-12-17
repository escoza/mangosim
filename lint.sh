#!/usr/bin/env bash
# Fast lint gate: the three checks the `ci / mangosim` job runs first, plus a 1 MB limit on
# tracked files, the helpcodes ratchet and the trim18 guest-build-flag guard. Run it from
# anywhere: lint.sh. Runs every section; exits nonzero if any failed, and the final line
# names the sections that failed: lint: FAILED (gofmt, vet, ...). In the public export, which
# ships none of the three internal sections' scripts, those three are skipped and the final
# line says so: lint: OK (export tree: 3 internal sections not shipped).
set -u
cd "$(dirname "$0")"

fail=0
sections_failed=()
# record_fail <section>: mark the run failed and remember the section once, so the final
# line lists every failed section, in run order.
record_fail() {
	fail=1
	local s
	for s in ${sections_failed[@]+"${sections_failed[@]}"}; do
		[ "$s" = "$1" ] && return 0
	done
	sections_failed+=("$1")
}

echo "== gofmt -l (excluding _overlay and .mangosim module caches)"
# _overlay holds source fragments that are spliced into other packages, so they are
# not complete gofmt-able files. A .mangosim directory holds the mangosim env compat module
# cache (cmd/mangosim/env_compat.go), which is vendored third-party Go, not repo code.
# ./.mangosim is pruned always: also in the window before `mangosim env` writes its .gitignore.
# A .mangosim deeper in the tree (eval "$(mangosim env)" inside a nested module: examples/*,
# adapters/*, lab/* have their own go.mod) is pruned when its .gitignore is exactly the
# one-line `*` marker moduleCompatDir writes there (`*\n`, so a no-newline `*` or a blank
# second line stays in scope); any other .mangosim (no .gitignore, more lines, a wrong line)
# stays in scope, so the check fails closed. Everything else, testdata
# included, must be clean.
# gofmt comes from the toolchain that builds the module, so its rules match go vet's Go.
goroot=$(go env GOROOT) || { echo "FAIL gofmt: go env GOROOT failed"; exit 1; }
gofmt=$goroot/bin/gofmt
if [ ! -x "$gofmt" ]; then
	echo "FAIL gofmt: $gofmt not found"
	exit 1
fi
# The prune list: ./.mangosim unconditionally (also before its marker is written), then every
# other .mangosim whose .gitignore is exactly the one-line `*` marker. The marker test fails
# closed: a .mangosim without it is not a module cache and its .go files stay in scope.
mangosim_prunes=(./.mangosim)
while IFS= read -r gdir; do
	[ -f "$gdir/.gitignore" ] || continue
	[ "$(wc -l <"$gdir/.gitignore" 2>/dev/null)" -eq 1 ] || continue
	[ "$(cat "$gdir/.gitignore" 2>/dev/null)" = '*' ] || continue
	mangosim_prunes+=("$gdir")
done < <(find . -path ./.mangosim -prune -o -name .mangosim -type d -print)
mangosim_expr=()
for gdir in "${mangosim_prunes[@]}"; do
	[ ${#mangosim_expr[@]} -gt 0 ] && mangosim_expr+=(-o)
	mangosim_expr+=(-path "$gdir")
done
unformatted=$(find . -name _overlay -prune -o \( "${mangosim_expr[@]}" \) -prune -o -name '*.go' -type f -print0 | xargs -0 "$gofmt" -l 2>&1)
if [ -n "$unformatted" ]; then
	echo "FAIL gofmt: these files are not gofmt-clean (fix with: gofmt -w <file>):"
	echo "$unformatted"
	record_fail gofmt
fi

echo "== go vet ./..."
if ! go vet ./...; then
	echo "FAIL go vet: fix the findings above"
	record_fail vet
fi

echo "== go test ./internal/codecheck/"
# TestDeadcode (about 90 s) is skipped here so lint stays light: the unit gate (ugate.sh) runs lint beside
# its units, sharing the box's CPU with them. The unit gate runs TestDeadcode itself, as its own always-on
# unit with -count=1 (a cached PASS would be stale: the test runs the deadcode tool over the whole tree, files
# go test's cache key cannot see), and so does the e2e run (premerge.sh's full gate on origin/main).
if ! go test -count=1 -skip '^TestDeadcode$' ./internal/codecheck/; then
	echo "FAIL codecheck: usually a struct field without a doc or line comment, or a darwin cross-vet finding; see the output above"
	record_fail codecheck
fi

echo "== tracked files over 1 MB (allowlist below)"
# Every tracked file under mangosim/ must be at most 1 MiB, unless it is listed here (path relative
# to mangosim/, one per line, with the reason). Large recordings and binaries belong outside git;
# an entry here is a decision, so say who made it. The list is empty on purpose.
big_allow=(
)
max_bytes=1048576
# In a git checkout, check the tracked files. The dispatch and premerge job dirs are `git archive`
# exports with no .git: every file there came from the commit, so check them all (minus build output).
if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
	tracked=$(git ls-files -z -- . | tr '\0' '\n')
else
	tracked=$(find . \( -name .build -o -name out -o -name _overlay \) -prune -o -type f -print | sed 's|^\./||')
fi
if [ -z "$tracked" ]; then
	echo "FAIL size check: no files to check (git ls-files and find returned nothing)"
	record_fail size # empty tracked list
else
	while IFS= read -r f; do
		[ -f "$f" ] || continue
		sz=$(stat -c %s -- "$f") || { echo "FAIL size check: stat $f"; record_fail size; continue; }
		if [ "$sz" -gt "$max_bytes" ]; then
			allowed=0
			for a in "${big_allow[@]}"; do [ "$a" = "$f" ] && allowed=1; done
			if [ "$allowed" -eq 0 ]; then
				echo "FAIL size: $f is $sz bytes (limit $max_bytes); keep it out of git or add it to big_allow in lint.sh with a reason"
				record_fail size # over the limit
			fi
		fi
	done <<<"$tracked"
fi

echo "== internal codes in help text and docs"
# scripts/helpcodes.sh ratchets internal project codes (PR numbers, plan codes,
# private ops/ paths) out of the help goldens and the docs: a count above the
# baseline row fails, a count below it means the baseline is stale.
if ! scripts/helpcodes.sh; then
	echo "FAIL helpcodes: see the findings above"
	record_fail helpcodes
fi

echo "== trim18: guest go build lines carry -trimpath -buildvcs=false"
# scripts/trim18.sh is the real-repo run of the guard test 18 of scripts/sweep12h_test.sh holds
# (every go build in a non-.md, non-.go file under mangosim/ or .claude/bin that names the guest OS
# word carries both flags, unless an exact scripts/trim18-allow.tsv entry excuses it; a stale entry
# fails too). Until now only main's scheduled CI ran it (via the sweep12h suite); running it here
# puts it in the unit gate, so a PR that adds such a line fails before merge instead of redding
# main hours later. In a dispatch export (mangosim/ only, no .git) it scans what shipped and skips
# .claude/bin allow entries, exactly like the suite there; rc 2 (a tool error) fails like a finding.
if ! scripts/trim18.sh; then
	echo "FAIL trim18: see the findings above"
	record_fail trim18
fi

echo "== raftsim16: no deleted-wrapper caller and no root-level raft modfile path"
# scripts/raftsim16.sh is the real-repo run of the guard the raftsim16 rows of lint_test.sh hold:
# no text file under mangosim/, .claude/bin or .gitea names the deleted raftsim wrapper command or an
# old root-level raft modfile (the R16 patterns of scripts/raftsim16_lib.sh, assembled there so no
# file of ours spells them), unless an exact scripts/raftsim16-allow.tsv entry excuses it; a stale
# entry fails too. A modfile token is excused when the text before it ends with the
# targets/raft/modfiles/ prefix, and that prefix's anchor accepts a slash, so an absolute foreign
# path ending in targets/raft/modfiles/<token> (another checkout's tree) is excused too.
# Refactor step 16's PR-4 deleted the wrapper (run `mangosim raftsim`) and the
# modfiles live at targets/raft/modfiles/; the guard keeps them gone, so a forgotten caller is a
# lint error instead of a build break hours later. In a dispatch export (mangosim/ only, no .git) it
# scans what shipped and skips .claude/bin and .gitea entries, exactly like trim18 there; rc 2 (a
# tool error) fails like a finding.
if ! scripts/raftsim16.sh; then
	echo "FAIL raftsim16: see the findings above"
	record_fail raftsim16
fi

echo "== quickstart-docs: the docs' command lines are the quickstart job's, in order"
# scripts/quickstart_docs.sh holds the docs to scripts/ci.sh: every command of the sh fences of
# docs/quickstart.md sections 1 and 2, and the eval line and the first go test -exec line of the
# doccheck fences of docs/exec.md, is a whole line of the quickstart job, after the one before it.
# The rule lives once, in scripts/quickstart_docs_lib.sh, which scripts/ci_test.sh's quickstart-docs
# row runs too. That suite runs on main only: a docs edit that dropped the eval fence passed every
# per-PR check and failed main after the merge. The check reads three files and runs no Go, so every
# PR's lint.sh fails first, naming the doc and the missing line. The three files ship in a dispatch
# copy and in the public export, so the section runs there unchanged; the script itself missing fails
# it too, like the two guards above.
if ! scripts/quickstart_docs.sh; then
	echo "FAIL quickstart-docs: see the findings above"
	record_fail quickstart-docs
fi

echo "== site-links: every docs link and anchor the site builds resolves"
# site/gen.py checks every relative link and heading anchor of the pages site/nav.tsv lists, with
# no --paths file, so it checks them against the filesystem under the root. A dead same-page anchor
# in a docs page passed every check and was found only when the site was built after the release
# tag; running the check here fails a broken link or anchor on the PR that wrote it. site/ ships in
# the public export, so the section runs there unchanged. A missing gen.py or python3 fails the
# section too, never skips it.
if [ ! -f site/gen.py ]; then
	echo "FAIL site-links: site/gen.py not found"
	record_fail site-links
elif ! command -v python3 >/dev/null 2>&1; then
	echo "FAIL site-links: python3 not found"
	record_fail site-links
else
	# A named template, so a test can fail this one mktemp and no other.
	site_out=$(mktemp -d "${TMPDIR:-/tmp}/site-links.XXXXXX") || { echo "FAIL site-links: mktemp failed"; record_fail site-links; site_out=; }
	if [ -n "$site_out" ]; then
		if ! python3 site/gen.py --root . --out "$site_out"; then
			echo "FAIL site-links: see the findings above"
			record_fail site-links
		fi
		rm -rf -- "$site_out"
	fi
fi

# The internal sections: rename18, rename18_post and export run scripts the public export does not
# ship. trim18_internal (scripts/trim18_lib.sh: the export-shape rule the trim18 and raftsim16 scans
# above share) counts them. All three present: the sections run. None: they are skipped with one line,
# and the final line names the skip. One or two: the sections run, and the missing scripts fail them.
# Any other read (the lib could not be sourced) runs them too, so only a positive count of 0 skips.
# The private tree cannot take the skip unnoticed: the private CI's script-tests step fails when
# scripts/export_test.sh is missing, and lint_test.sh's "internal: real tree" rows pin that the real
# tree tracks all three and that the export lists deny all three.
internal=unknown
if . scripts/trim18_lib.sh 2>/dev/null; then internal=$(trim18_internal .); fi
skipped=''
if [ "$internal" = 0 ]; then
	echo "== rename18, rename18_post, export: skipped (export tree: none of $T18INTERNAL is shipped)"
	skipped='export tree: 3 internal sections not shipped'
else
	echo "== rename18: every bare old-name literal is classified"
	# scripts/rename18.sh --check is the classify scan the release rename (step 18) refuses on: every
	# bare "mangosim" or "mangosim" Go string literal and every "mangosim/" module path in a Go string must be
	# in one of its tables (binary, modpath, mangosimdir, keep, ...), or the release-day rewrite would stop
	# on it half-done. Main moves and nothing ran the scan against the real tree until now, so a new
	# literal was found only on release day; running it here puts it in the unit gate, like trim18 and
	# raftsim16 above. In a dispatch export (mangosim/ only, no .git) the scan lists the files with find
	# instead of git ls-files, the same set in a checkout; rc 2 (an unclassified site) fails like a
	# finding.
	if ! scripts/rename18.sh --check; then
		echo "FAIL rename18: see the findings above"
		record_fail rename18
	fi

	echo "== rename18_post: no old name left once the tree is renamed"
	# scripts/rename18_post.sh is the post-rename lint (release item E3): armed only when go.mod's module
	# is not mangosim (the tree rename18.sh produced), it fails on the old module path as an import, a
	# string or an -X target, the old command directory, the bare old command word, the old env prefix
	# and the old magic words in the rename's own scope (the old names are spelled in the script only,
	# which the rename skips, so this comment reads the same before and after), outside the wasm ABI name the rename keeps and the exact entries of
	# scripts/rename18_post-allow.tsv; a stale entry fails too. The classify scan above proves the
	# rename's tables are complete; this proves the rewrite reached every caller. On the internal tree
	# it prints "not armed" and passes; rc 2 (a tool error, a missing go.mod) fails like a finding.
	if ! bash scripts/rename18_post.sh; then
		echo "FAIL rename18_post: see the findings above"
		record_fail rename18_post
	fi

	echo "== export: every tracked path matches exactly one export allow or deny rule"
	# scripts/export_test.sh is the export closure test (release prep E3): every tracked path under
	# mangosim/ matches exactly one rule of scripts/export-allow.txt or scripts/export-deny.txt, and no rule
	# is stale or malformed, so a new file nobody classified fails lint instead of shipping in (or
	# silently missing from) the public export, and the scrub stage passes. --tree checks the real tree
	# only: the script's fixture self-tests take minutes, so CI's script-tests step runs them
	# (scripts/cisteps.sh), not every lint. In a dispatch export (mangosim/ only, no .git) it lists every
	# file the tree's .gitignore files do not ignore; rc 2 (a tool error) and a missing script fail like a
	# finding.
	if ! bash scripts/export_test.sh --tree; then
		echo "FAIL export: see the findings above"
		record_fail export
	fi
fi

if [ "$fail" -ne 0 ]; then
	# ${sections_failed[*]} would join with a space; the list reads better comma-separated.
	printf -v failed_list '%s, ' "${sections_failed[@]}"
	echo "lint: FAILED (${failed_list%, }${skipped:+; $skipped})"
	exit 1
fi
echo "lint: OK${skipped:+ ($skipped)}"
