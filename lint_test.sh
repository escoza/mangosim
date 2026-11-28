#!/usr/bin/env bash
# Black-box test for lint.sh: every failed section is named in the final line
# (`lint: FAILED (<sections>)`). lint.sh runs against fake go/gofmt in per-row temp git
# repos, so no real Go runs. The harness refuses to start unless `command -v go` is the fake.
# Each fixture repo is laid out like the real one (lint.sh at <root>/mangosim/lint.sh), because the
# trim18 section runs scripts/trim18.sh, which roots itself through trim18_root at its own
# <root>/mangosim/scripts and refuses every other shape; the trim18 fixture files are the suite's
# "18 script:" pattern (scripts/sweep12h_test.sh): real trim18.sh and trim18_lib.sh copies, a
# sweep_lib.sh that only names the guest OS word (in scope, nothing to judge) and a comment-only
# allow file, so a green row means the copied script really ran green.
set -u
cd "$(dirname "$0")"
. "$PWD/scripts/trim18_lib.sh" # $W18 (the guest OS word, assembled) and the trim18_* functions
# M: the module directory of the checkout-shape fixtures (row(), r16-blind): a name of the suite's own,
# never the real checkout's, so a tool that spells the checkout directory instead of deriving it fails
# here. rowf() and the export-layout rows put the module at the fixture repo's root instead.
M=mod
old_mod=gos; old_mod=${old_mod}im2 # the pre-rename module name, built from parts so the rename keeps it
old_cmd=gos; old_cmd=${old_cmd}im # the pre-rename command word, the r18p-bad row's planted old name (parts, as old_mod)
W18A="GOOS=$W18"               # a guest build line's GOOS prefix, spelled the suite's rows' way
lint=${LINT_SH_UNDER_TEST:-$PWD/lint.sh}
work=$(mktemp -d) || exit 1
trap 'rm -rf "$work"' EXIT

# Fake go: only the three invocations lint.sh makes (never a build); anything else exits 9.
fake_bin=$work/bin
mkdir -p "$fake_bin" "$work/goroot/bin"
cat >"$fake_bin/go" <<'EOF'
#!/usr/bin/env bash
case "$1 $2" in
"env GOROOT") echo "${FAKE_GOROOT:?FAKE_GOROOT unset}"; exit 0 ;;
"vet ./...") if [ "${FAKE_VET_RC:-0}" -ne 0 ]; then echo "fake go vet: finding" >&2; exit "$FAKE_VET_RC"; fi; exit 0 ;;
esac
if [ "$1 $2" = "test -count=1" ]; then
	[ "$3 $4 $5" = '-skip ^TestDeadcode$ ./internal/codecheck/' ] && [ $# -eq 5 ] || { echo "fake go test: bad args: $*" >&2; exit 9; }
	[ "${FAKE_TEST_RC:-0}" -eq 0 ] && exit 0
	echo "fake go test: FAIL" >&2
	exit "$FAKE_TEST_RC"
fi
echo "fake go: unsupported invocation: $*" >&2
exit 9
EOF
# Fake gofmt -l (lint.sh runs $GOROOT/bin/gofmt; a hard link puts the same fake on PATH).
cat >"$work/goroot/bin/gofmt" <<'EOF'
#!/usr/bin/env bash
[ "${FAKE_FMT_BAD:-0}" = 1 ] || exit 0
for a in "$@"; do case $a in *.go) echo "$a";; esac; done
EOF
chmod +x "$fake_bin/go" "$work/goroot/bin/gofmt"
ln "$work/goroot/bin/gofmt" "$fake_bin/gofmt"
# Fake stat: passes through to the real one (captured before the PATH strip below), but
# fails for the one file FAKE_STAT_FAIL names, so lint.sh's stat-failure branch runs.
real_stat=$(command -v stat) || { echo "harness: no real stat on PATH"; exit 1; }
export REAL_STAT=$real_stat
cat >"$fake_bin/stat" <<'EOF'
#!/usr/bin/env bash
[ -n "${FAKE_STAT_FAIL:-}" ] || exec "${REAL_STAT:?REAL_STAT unset}" "$@"
for a in "$@"; do
	[ "$a" = "$FAKE_STAT_FAIL" ] && { echo "fake stat: $FAKE_STAT_FAIL: stat failed" >&2; exit 1; }
done
exec "${REAL_STAT:?REAL_STAT unset}" "$@"
EOF
chmod +x "$fake_bin/stat"

# Strip the real go from PATH: drop every dir that ships a go binary, except /usr/bin and
# /bin (their tools are needed; a go there is shadowed by the fake, which comes first).
orig_path=$PATH # the nested replay (lint-under-test) starts from this, not from the fake-first PATH
newpath=$fake_bin
oldIFS=$IFS
IFS=:
for d in $PATH; do
	[ -n "$d" ] || d=.
	[ "$d" = "$fake_bin" ] && continue
	if [ -x "$d/go" ] && [ "$d" != /usr/bin ] && [ "$d" != /bin ]; then continue; fi
	newpath=$newpath:$d
done
IFS=$oldIFS
PATH=$newpath
export PATH
[ "$(command -v go)" = "$fake_bin/go" ] || { echo "harness: real go first on PATH: $(command -v go)"; exit 1; }

failed=0
# row <name> <want_rc> <want last line, or -> <setup> [VAR=value]...: a temp git repo with
# the lint.sh copy and sample.go; <setup> stages the files the row wants, then lint.sh runs.
row() {
	local name=$1 want_rc=$2 want_last=$3 setup=$4 want_re=${ROW_RE:-} want_alt=${ROW_ALT:-}
	shift 4
	[ -z "${LINT_OK_ONLY:-}" ] || [ "$want_last" = 'lint: OK' ] || { ROW_RE=''; ROW_ALT=''; return 0; } # the nested replay runs the green rows only
	[ -z "${LINT_ROW_RE:-}" ] || [[ $name =~ $LINT_ROW_RE ]] || { ROW_RE=''; ROW_ALT=''; return 0; } # a mutant run's row subset
	ROW_RE= ROW_ALT= # one-shot: the grep the row's output must contain (the ERROR rows' exact rc and message); the next row starts clean
	local d=$work/$name rc last reason=""
	mkdir -p "$d"
	# Minimal helpcodes fixture, so the helpcodes section passes unless a row breaks
	# it on purpose: a clean help golden file and an empty (row-less) baseline. The
	# trim18 fixture is minimal the same way (top comment): the copied scripts/trim18.sh
	# runs green over it unless a row breaks it on purpose.
	mkdir -p "$d/$M/scripts" "$d/$M/cmd/mangosim/testdata/golden/help"
	cp "$lint" "$d/$M/lint.sh"
	cp "$PWD/scripts/helpcodes.sh" "$d/$M/scripts/helpcodes.sh"
	: >"$d/$M/scripts/helpcodes-baseline.txt"
	cp "$PWD/scripts/trim18.sh" "$PWD/scripts/trim18_lib.sh" "$d/$M/scripts/"
	cp "$PWD/scripts/raftsim16.sh" "$PWD/scripts/raftsim16_lib.sh" "$d/$M/scripts/"
	# The rename18 fixture: the classify scan and the post-rename lint over an internal tree (go.mod
	# names the old module $old_mod, so the post-rename lint prints "not armed"); the r18p rows arm it.
	cp "$PWD/scripts/rename18.sh" "$PWD/scripts/rename18_post.sh" "$d/$M/scripts/"
	printf '# comment\n' >"$d/$M/scripts/rename18_post-allow.tsv"
	printf 'module %s\n' "$old_mod" >"$d/$M/go.mod"
	printf '%s\n' "# builds the $W18 guest" >"$d/$M/scripts/sweep_lib.sh"
	printf '%s\n' '# comment' >"$d/$M/scripts/trim18-allow.tsv"
	# The raftsim16 fixture allow file: the witness row only, so the copied guard runs green unless
	# the row's setup breaks it on purpose.
	{
		printf '%s\n' '# comment'
		printf 'scripts/raftsim16.sh\t%s\n' "$R16WIT"
	} >"$d/$M/scripts/raftsim16-allow.tsv"
	# The export fixture: the copied closure test (with the export_fx_*.md READMEs its copy rows
	# plant), a catch-all allow rule and a comment-only deny file, so every staged path is
	# classified once and the section runs green unless the row breaks it on purpose (a row that
	# stages nothing leaves the catch-all stale).
	cp "$PWD/scripts/export_test.sh" "$PWD/scripts/export_lib.sh" "$PWD/scripts/export.sh" "$PWD"/scripts/export_fx_*.md "$d/$M/scripts/"
	printf '*\tfixture: every path\n' >"$d/$M/scripts/export-allow.txt"
	fx_gomod_scrub "$d/$M"
	printf '# comment\n' >"$d/$M/scripts/export-deny.txt"
	printf 'safe help text\n' >"$d/$M/cmd/mangosim/testdata/golden/help/a.txt"
	printf 'package main\n' >"$d/$M/sample.go"
	(cd "$d" && git init -q . && fx_exclude "$M/" && "$setup" "$d" && fx_rules "$d/$M" &&
		env FAKE_GOROOT="$work/goroot" MANGOSIM_SCRUB_WORDS="$d/nowords" "$@" bash "$M/lint.sh") >"$d/out" 2>&1
	rc=$?
	last=$(tail -n 1 "$d/out")
	[ "$rc" = "$want_rc" ] || reason="rc=$rc want $want_rc;"
	[ "$last" = "$want_last" ] || { [ -n "$want_alt" ] && [ "$last" = "$want_alt" ]; } || reason="$reason last='$last' want '$want_last';"
	if [ -n "$want_re" ] && ! grep -qF -- "$want_re" "$d/out"; then
		reason="${reason} no '$want_re' line;"
	fi
	if [ "$name" = clean ] && grep -q 'lint: FAILED' "$d/out"; then
		reason="${reason} FAILED in clean output;"
	fi
	# The stat-failure row must show the row actually reached that branch, not just failed.
	if [ "$name" = size-stat ] && ! grep -q 'FAIL size check: stat victim.bin' "$d/out"; then
		reason="${reason} no 'FAIL size check: stat victim.bin' line;"
	fi
	if [ -n "$reason" ]; then
		echo "FAIL $name: $reason"
		sed 's/^/    /' "$d/out"
		failed=1
	else
		echo "ok   $name"
	fi
}
stage_all() { git -C "$1" add -A; }                                        # lint.sh + sample.go
stage_none() { :; }                                                        # nothing tracked: the empty-list size branch
bigfile() { head -c 1048577 /dev/zero >"$1/$M/big.bin" && stage_all "$1"; }   # 1 MiB + 1 byte
bigfiles() { bigfile "$1" && head -c 1048577 /dev/zero >"$1/$M/big2.bin" && stage_all "$1"; }  # two over limit: size must be listed once (record_fail dedupes)
statfail() { printf 'v' >"$1/$M/victim.bin" && stage_all "$1"; }              # tiny tracked file; FAKE_STAT_FAIL names it for the fake stat
helpbad() { printf 'see #997\n' >"$1/$M/cmd/mangosim/testdata/golden/help/a.txt" && stage_all "$1"; }  # a code the empty baseline does not list
helpok() { printf 'see #997\n' >"$1/$M/cmd/mangosim/testdata/golden/help/a.txt" &&
	printf 'cmd/mangosim/testdata/golden/help/a.txt\t1\n' >"$1/$M/scripts/helpcodes-baseline.txt" && stage_all "$1"; }  # count equal to its baseline row
# The trim18 rows pin lint.sh's trim18 section: a bare guest build line (rc 1 from the tool), a
# tool error (rc 2: the allow file gone) and the script itself gone (rc 127) all fail lint, and a
# flagged line stays green — so an edit that swallows the section's rc or skips it turns a row red.
trim18bad() { printf '%s\n' "$W18A GOARCH=wasm go build -o x.wasm ./x" >"$1/$M/scripts/one.sh" && stage_all "$1"; }
trim18err() { rm -- "$1/$M/scripts/trim18-allow.tsv" && stage_all "$1"; }  # a tool error: trim18.sh exits 2, lint fails the same way
trim18gone() { rm -- "$1/$M/scripts/trim18.sh" && stage_all "$1"; }        # the script missing: lint fails closed, never skips the section
trim18ok() { printf '%s\n' "$W18A GOARCH=wasm go build -trimpath -buildvcs=false -o x.wasm ./x" >"$1/$M/scripts/one.sh" && stage_all "$1"; }
# The flat variants write under the tree's own scripts/ (the unit-gate shape has no mangosim/ parent).
trim18badf() { printf '%s\n' "$W18A GOARCH=wasm go build -o x.wasm ./x" >"$1/scripts/one.sh" && stage_all "$1"; }
trim18errf() { rm -- "$1/scripts/trim18-allow.tsv" && stage_all "$1"; }
# The export rows pin lint.sh's export section: an unclassified path (rc 1 from the closure test), a
# tool error (rc 2: the deny file gone) and the script itself gone all fail lint, and a tree split
# cleanly between allow and deny rules stays green.
exportbad() { printf 'lint.sh\tthe one classified path\n' >"$1/$M/scripts/export-allow.txt" && stage_all "$1"; }
exporterr() { rm -- "$1/$M/scripts/export-deny.txt" && stage_all "$1"; }
exportgone() { rm -- "$1/$M/scripts/export_test.sh" && stage_all "$1"; }
exportok() { stage_all "$1" && fx_rules "$1/$M" sample.go; }
exportbadf() { printf 'lint.sh\tthe one classified path\n' >"$1/scripts/export-allow.txt" && stage_all "$1"; }
# The export self-test guard: a planted matcher mutant the real tree never shows (no stale rule
# exists there) must still fail lint through the copied self-tests; an export_test.sh whose main
# swallows a failed self-test ([ "$st" != 0 ] gone) would pass this row green. The mutant hides the
# stale verdict (every rule reports one hit), which only the stale self-test rows notice.
exportmut() { sed -i 's/hits\[r\] + 0/hits[r] + 1/' "$1/$M/scripts/export_lib.sh" && stage_all "$1"; }
# The rename18_post rows pin lint.sh's post-rename section: on an internal tree it is not armed and
# passes; armed (go.mod names another module), an old name left in scope fails, a tool error (the allow
# file gone) and the script itself gone fail too. The parser table is scripts/rename18_post_test.sh.
r18parm() { printf 'module go.escoza.com/mangosim\n' >"$1/$M/go.mod"; }
r18pbad() { r18parm "$1" && printf 'run %s now\n' "$old_cmd" >"$1/$M/doc.md" && stage_all "$1"; }
r18perr() { r18parm "$1" && rm -- "$1/$M/scripts/rename18_post-allow.tsv" && stage_all "$1"; }
r18pgone() { rm -- "$1/$M/scripts/rename18_post.sh" && stage_all "$1"; }
trim18okf() { printf '%s\n' "$W18A GOARCH=wasm go build -trimpath -buildvcs=false -o x.wasm ./x" >"$1/scripts/one.sh" && stage_all "$1"; }
# The export-shape rows (trim18_internal and trim18_xshape in scripts/trim18_lib.sh, the one rule
# lint.sh and both scans share): the public export ships none of $T18INTERNAL, so lint.sh skips its
# three internal sections there and names the skip in its final line, and the scans print an allow
# entry whose file the flat tree does not hold as unshipped, never stale. One or two of the three is
# neither shape: lint.sh runs the sections (the missing scripts fail them) and the flat scans fail rc 2.
# The private shape (all three) keeps every entry judged, so an entry for an absent file stays stale.
xint() { # xint MODROOT KEEP...: remove the internal scripts KEEP does not name
	local d=$1 s k keep
	shift
	for s in $T18INTERNAL; do
		keep=''
		for k in "$@"; do [ "$k" = "$s" ] && keep=1; done
		[ -n "$keep" ] || rm -f -- "$d/$s"
	done
}
xtree() { # xtree MODROOT: the export's file set (no internal script, none of the files denied with them),
          # and each guard's allow file gains an entry for a file the tree does not ship
	local d=$1
	xint "$d" &&
		rm -f -- "$d/scripts/export_lib.sh" "$d/scripts/export.sh" "$d/scripts/export-allow.txt" \
			"$d/scripts/export-deny.txt" "$d/scripts/rename18_post-allow.tsv" &&
		printf 'lab/gone.sh\tgo build -o x ./x\n' >>"$d/scripts/trim18-allow.tsv" &&
		printf 'lab/gone.sh\tgo build -o x ./%s\n' "$R16W" >>"$d/scripts/raftsim16-allow.tsv"
}
xtreef() { xtree "$1" && stage_all "$1"; }
xstalef() { # the export tree, plus a trim18 entry whose file IS shipped and that no line uses: still stale
	xtree "$1" && printf 'scripts/sweep_lib.sh\tgo build -o /nowhere ./x\n' >>"$1/scripts/trim18-allow.tsv" && stage_all "$1"
}
xr16stalef() { # the same for raftsim16
	xtree "$1" && printf 'scripts/sweep_lib.sh\tgo build -o /nowhere ./%s\n' "$R16W" >>"$1/scripts/raftsim16-allow.tsv" && stage_all "$1"
}
pstalef() { # the private flat tree (all three present): an entry for an absent file is stale
	printf 'lab/gone.sh\tgo build -o x ./x\n' >>"$1/scripts/trim18-allow.tsv" && stage_all "$1"
}
pr16stalef() { printf 'lab/gone.sh\tgo build -o x ./%s\n' "$R16W" >>"$1/scripts/raftsim16-allow.tsv" && stage_all "$1"; }
# One or two of the three, each of the three sides: the first-only and last-only counting mutants of
# trim18_internal read 0 on one of these and turn a broken copy into the export shape.
int1f() { xint "$1" scripts/export_test.sh && stage_all "$1"; }
int2f() { xint "$1" scripts/rename18.sh scripts/export_test.sh && stage_all "$1"; }
int2bf() { xint "$1" scripts/rename18.sh scripts/rename18_post.sh && stage_all "$1"; }
intdirf() { xtree "$1" && mkdir "$1/scripts/export_test.sh" && stage_all "$1"; } # a directory in a script's place counts as present
# A dangling link in a script's place counts as present too (the `|| [ -L ]` half of trim18_internal's test:
# -e alone follows the link and reads it as absent). All three: the count is 3, the private shape, so the
# export entry xtree adds stays stale and the sections run (and fail on the dead links); a mutant that
# reads 0 takes the export branch and lint says OK. One: the count is 3, not the partial 2.
dlink() { rm -f -- "$1/scripts/$2" && ln -s "$1/nowhere-$2" "$1/scripts/$2"; } # dlink MODROOT NAME: a dangling link
dl3f() { xtree "$1" && dlink "$1" rename18.sh && dlink "$1" rename18_post.sh && dlink "$1" export_test.sh && stage_all "$1"; }
dl1f() { dlink "$1" export_test.sh && stage_all "$1"; }
# Checkout shape (row): lint.sh's skip does not depend on the shape, the scans' does (the checkout shape
# is never the export, so an absent file's entry stays stale there).
ck0() { xint "$1/$M" && stage_all "$1"; }
ck1() { xint "$1/$M" scripts/export_test.sh && stage_all "$1"; }
ckstale() { xint "$1/$M" && printf 'lab/gone.sh\tgo build -o x ./x\n' >>"$1/$M/scripts/trim18-allow.tsv" && stage_all "$1"; }
libgone() { rm -- "$1/$M/scripts/trim18_lib.sh" && stage_all "$1"; } # the count cannot be read: the sections run
# The export's layout (rowf: the module at the clone's root): a package directory that shares the
# clone's own name (the copied libs read the module dir's name from where they sit, so here that is
# the row dir's name; the export's guest dir can share the clone's) keeps the flat shape, since the
# checkout shape needs that directory's scripts/sweep_lib.sh, not the bare directory.
samedirf() { mkdir -p "$1/${1##*/}" && printf 'package g\n' >"$1/${1##*/}/g.go" && stage_all "$1"; }
# An export clone is its own git toplevel under a parent that is no checkout: the parent is refused,
# the clone roots at itself, and git grep skips a gitignored file holding a bare guest build line (a
# parent taken as a checkout would grep -r the clone, ignored files included).
ignoredf() { printf 'build/\n' >"$1/.gitignore" && mkdir -p "$1/build" &&
	printf '%s\n' "$W18A GOARCH=wasm go build -o x.wasm ./x" >"$1/build/one.sh" && stage_all "$1"; }
# The .mangosim module-cache rows (cmd/mangosim/env_compat.go's moduleCompatDir): a .mangosim directory
# whose .gitignore is exactly the one line `*` is the mangosim env compat cache (third-party Go,
# out of the gofmt scan), at any depth; ./.mangosim is pruned even in the window before that
# marker is written. Any other .mangosim (no .gitignore, more lines, a wrong line, a near name)
# stays in scope, so its bad.go is named by the gofmt step (fail closed). The ok rows drop
# sample.go, so FAKE_FMT_BAD=1 flags nothing unless the cache's bad.go really is scanned.
# gs_nonl and gs_blank sit on each side of the marker's wc -eq 1: only `*\n`, the exact bytes
# moduleCompatDir writes, prunes.
mangosimcache() { # mangosimcache DIR GITIGNORE-CONTENT: sub/.mangosim with bad.go; 'none' = no .gitignore, 'dir' = .gitignore is a directory
	local d=$1 gi=$2
	mkdir -p "$d/$M/sub/.mangosim"
	case $gi in
	none) : ;;
	dir) mkdir "$d/$M/sub/.mangosim/.gitignore" ;;
	*) printf '%s' "$gi" >"$d/$M/sub/.mangosim/.gitignore" ;;
	esac
	printf 'package main\n' >"$d/$M/sub/.mangosim/bad.go"
	rm -- "$d/$M/sample.go"
	stage_all "$d"
}
gs_ok() { mangosimcache "$1" $'*\n'; }        # the exact marker: pruned, at any depth
gs_nonl() { mangosimcache "$1" '*'; }         # the marker without its trailing newline: wc 0, not the `*\n` moduleCompatDir writes
gs_blank() { mangosimcache "$1" $'*\n\n'; }   # the marker plus a blank second line: wc 2, not the marker
gs_none() { mangosimcache "$1" none; }        # no .gitignore: the write window's other side
gs_2line() { mangosimcache "$1" $'*\ncompat-*/\n'; }  # the marker plus a second line: not the marker
gs_tws() { mangosimcache "$1" $'* \n'; }      # one line, trailing space: not the marker
gs_comm() { mangosimcache "$1" $'* # comment\n'; }    # one line, a trailing comment: not the marker
gs_crlf() { mangosimcache "$1" $'*\r\n'; }    # CRLF: the line is `*\r`, not `*`
gs_two() { mangosimcache "$1" $'* *\n'; }     # two words on the line: not the marker
gs_empty() { mangosimcache "$1" ''; }         # an empty .gitignore: no marker line at all
gs_gdir() { mangosimcache "$1" dir; }         # .gitignore is a directory, not a file
gs_root() { local d=$1                     # the root ./.mangosim is pruned with no marker at all (the write window)
	mkdir -p "$d/$M/.mangosim"
	printf 'package main\n' >"$d/$M/.mangosim/bad.go"
	rm -- "$d/$M/sample.go"
	stage_all "$d"; }
gs_x() { local d=$1                        # a near name with the exact marker inside: x.mangosim is not .mangosim
	mkdir -p "$d/$M/sub/x.mangosim"
	printf '%s\n' '*' >"$d/$M/sub/x.mangosim/.gitignore"
	printf 'package main\n' >"$d/$M/sub/x.mangosim/bad.go"
	stage_all "$d"; }
gs_xpre() { local d=$1                     # the near name's other side: .mangosimx is not .mangosim
	mkdir -p "$d/$M/sub/.mangosimx"
	printf '%s\n' '*' >"$d/$M/sub/.mangosimx/.gitignore"
	printf 'package main\n' >"$d/$M/sub/.mangosimx/bad.go"
	stage_all "$d"; }

# The raftsim16 rows pin lint.sh's raftsim16 section. R16W is the deleted wrapper's repo path,
# assembled (never spelled: this file is in the guard's scope), like trim18_lib.sh's W18.
R16W='cmd/raft''sim'
# The blind-check witness line of the copied raftsim16.sh: every fixture's allow file must excuse
# it, or the guard fails there before the row's own fixture can be judged.
R16WIT=$(grep -m1 'Blind-check witness' "$PWD/scripts/raftsim16.sh")
# fx_gomod_scrub DIR: what the rename18 and export sections need beside the scripts (DIR is the
# fixture's mangosim root): the go.mod row rename18's listing requires, and the E6a scrub stage's
# real rule file (export_test's self-test reads the rules beside the script it runs) and the real
# baseline cut to the rows of the files the fixture holds byte for byte (the fixture's copies of the
# real files then match their rows, and no row is stale). The private-words file is pointed at an
# absent path by the callers (MANGOSIM_SCRUB_WORDS), so the stage never reads the runner's own words file.
# fx_exclude PREFIX: the real export-deny.txt denies scripts/export*, scripts/scrub-* and scripts/rename18*, so the real
# scrub never scans them (they quote secret-shaped strings on purpose and carry no baseline row). The
# fixture's catch-all allow rule would scan them, so the rule files, the scrub files and rename18.sh
# stay untracked in the fixture. PREFIX is the scripts/ parent in the repo. export_test.sh and
# export_lib.sh must stay tracked (export_test.sh is the closure test's blind-check witness), so
# fx_rules denies them instead.
fx_exclude() {
	printf '%s\n' "$1scripts/export-*" "$1scripts/scrub-*" "$1scripts/rename18*" >>.git/info/exclude
}
# fx_rules DIR [PATH...]: replace the fixture's catch-all allow rule (DIR is the export root) by one
# allow rule per tracked path, and deny the two export test scripts and the first PATH (a row names at
# most one): a glob can't take a path out of the catch-all (a path in both files is an error), and a
# deny rule for an untracked path would be stale. A row that wrote its own rules, and has no PATH, is left alone.
fx_rules() {
	local dir=$1 f a l n=0
	shift
	# a row may remove a file after the baseline was cut: its baseline row would be stale
	while IFS= read -r l; do
		case $l in '#'*) ;; *) git -C "$dir" ls-files --error-unmatch -- "${l%%$'\t'*}" >/dev/null 2>&1 || continue ;; esac
		printf '%s\n' "$l"
	done <"$dir/scripts/scrub-baseline.tsv" >"$dir/scripts/scrub-baseline.new"
	mv "$dir/scripts/scrub-baseline.new" "$dir/scripts/scrub-baseline.tsv"
	# a row that removed a rule file is judged on that: writing the rules back would undo the row
	[ -f "$dir/scripts/export-allow.txt" ] && [ -f "$dir/scripts/export-deny.txt" ] || return 0
	a=$(cat "$dir/scripts/export-allow.txt")
	[ "$a" = "$(printf '*\tfixture: every path')" ] || [ "$#" -gt 0 ] || return 0
	: >"$dir/scripts/export-allow.new"
	: >"$dir/scripts/export-deny.new"
	while IFS= read -r f; do
		case $f in
		scripts/export_test.sh | scripts/export_lib.sh | scripts/export_fx_*.md) printf '%s\tfixture: quotes secret-shaped strings or findings wording\n' "$f" >>"$dir/scripts/export-deny.new"; n=1 ;;
		*)
			if [ "$f" = "${1:-}" ]; then
				printf '%s\tdenied on purpose\n' "$f" >>"$dir/scripts/export-deny.new"; n=1
			else
				printf '%s\tfixture\n' "$f" >>"$dir/scripts/export-allow.new"
			fi
			;;
		esac
	done < <(cd "$dir" && git ls-files)
	[ "$n" = 1 ] || printf '# comment\n' >"$dir/scripts/export-deny.new"
	mv "$dir/scripts/export-allow.new" "$dir/scripts/export-allow.txt"
	mv "$dir/scripts/export-deny.new" "$dir/scripts/export-deny.txt"
}
fx_gomod_scrub() {
	local l p src
	printf 'module %s\n\ngo 1.22\n' "$old_mod" >"$1/go.mod"
	cp "$PWD/scripts/scrub-patterns.txt" "$1/scripts/scrub-patterns.txt"
	while IFS= read -r l; do
		p=${l%%$'\t'*}
		src=$PWD/$p
		[ "$p" = lint.sh ] && src=$lint # the fixture's lint.sh is a copy of $lint, not of the checkout's
		case $l in '#'*) ;; *) cmp -s "$1/$p" "$src" || continue ;; esac
		printf '%s\n' "$l"
	done <"$PWD/scripts/scrub-baseline.tsv" >"$1/scripts/scrub-baseline.tsv"
}
r16allow() { # r16allow DIR [more entries...]: the fixture's allow file: the witness row, plus extras
	local d=$1; shift
	{
		printf '%s\n' '# fixture allow file'
		printf 'scripts/raftsim16.sh\t%s\n' "$R16WIT"
		for e in "$@"; do printf '%s\n' "$e"; done
	} >"$d/$M/scripts/raftsim16-allow.tsv"
}
r16sh() { printf '%s\n' "go build -o x ./$R16W" >"$1/$M/scripts/one.sh" && r16allow "$1" && stage_all "$1"; }
r16go() { printf 'package main\n\n// a stale caller: see %s\n' "$R16W" >"$1/$M/one.go" && r16allow "$1" && stage_all "$1"; }
r16gitea() { mkdir -p "$1/.gitea/workflows" &&
	printf '%s\n' "- run: go build -o g ./$R16W" >"$1/.gitea/workflows/ci.yml" && r16allow "$1" && stage_all "$1"; }
r16eq() { printf '%s\n' 'go build -modfile=raft-x.mod -o g ./x' >"$1/$M/scripts/one.sh" && r16allow "$1" && stage_all "$1"; }
r16sp() { printf '%s\n' 'go build -modfile raft-x.mod -o g ./x' >"$1/$M/scripts/one.sh" && r16allow "$1" && stage_all "$1"; }
r16path() { printf '%s\n' "go build -modfile=$M/raft-main.sum -o g ./x" >"$1/$M/scripts/one.sh" && r16allow "$1" && stage_all "$1"; }
# The widened token's rows: three names the narrow [a-z0-9]+ token read none of — a shell templating,
# a glob star, an upper-case hash — planted bare (no modfiles prefix before the token: flagged), and
# the green control: a token of the same shapes at its allowed location. The planted tokens are
# assembled with the split right after the dash (the token class excludes the quote, so the spelled
# halves never join into the full pattern this file is in the scope of).
R16T='raft-''${h}.mod'
R16G='raft-''*.sum'
R16U='raft-''ABC.mod'
r16tpl() { printf '%s\n' "bmod=$R16T" >"$1/$M/scripts/one.sh" && stage_all "$1"; }
r16glob() { printf '%s\n' "go build -modfile=$R16G ./x" >"$1/$M/scripts/one.sh" && stage_all "$1"; }
r16upper() { printf '%s\n' "go build -modfile=$R16U ./x" >"$1/$M/scripts/one.sh" && stage_all "$1"; }
r16okmod() { printf '%s\n' 'go build -modfile=targets/raft/modfiles/raft-abc.mod ./x' >"$1/$M/scripts/one.sh" && stage_all "$1"; }
r16ok() { # a failing line its own allow row excuses: the guard stays green
	local d=$1 line='go build -o x ./'"$R16W"
	printf '%s\n' "$line" >"$d/$M/scripts/one.sh" &&
		r16allow "$d" "scripts/one.sh	$line" && stage_all "$d"
}
r16stale() { # an allow row whose line is no longer in the file: stale, the guard fails
	local d=$1
	r16allow "$d" "scripts/one.sh	go build -o x ./no-such-place" &&
		printf '%s\n' 'go build -o x ./x' >"$d/$M/scripts/one.sh" && stage_all "$d"
}
r16err() { rm -- "$1/$M/scripts/raftsim16-allow.tsv" && stage_all "$1"; }  # a tool error: rc 2, lint fails the same way
r16gone() { rm -- "$1/$M/scripts/raftsim16.sh" && stage_all "$1"; }        # the script missing: lint fails closed, never skips the section
# Malformed allow-file shapes, each failing closed (the malformed-input table of the standing rules):
# a line with no TAB (the guard's malformed-allow-line error, rc 2), a CRLF file (every text gains a
# trailing \r, so every entry un-matches its line and goes stale), and a two-TAB line (an entry whose
# text no line can carry: stale).
r16notab() { printf 'scripts/one.sh go build -o x ./x\n' >"$1/$M/scripts/raftsim16-allow.tsv" && stage_all "$1"; }
r16crlf() { printf 'scripts/raftsim16.sh\t%s\r\n' "$R16WIT" >"$1/$M/scripts/raftsim16-allow.tsv" && stage_all "$1"; }
r16twotab() { printf 'scripts/raftsim16.sh\t%s\textra\n' "$R16WIT" >"$1/$M/scripts/raftsim16-allow.tsv" && stage_all "$1"; }
# R16M is an old raft modfile name, assembled (never spelled: this file is in the guard's scope), so
# the B1 probe rows below can plant every shape the review lists without this file's own lines
# needing allow entries.
R16M='raft-4c8f''61a.mod'
# The B1 probe rows: one row per shape, each planting a file under a scanned root whose one line
# names the modfile token with something other than the targets/raft/modfiles/ prefix before it — a
# quote, ./, a variable, a Go argument, an env assignment, the long --modfile= form, a tab
# separator — and each expecting FAILED. A matcher keyed on the flag spelling (the old R16EQ/R16SP)
# misses every row here; the token-with-prefix rule catches them all.
r16dq() { printf '%s\n' "go build -modfile=\"$R16M\" ./x" >"$1/$M/scripts/one.sh" && stage_all "$1"; }
r16sq() { printf '%s\n' "go build -modfile='$R16M' ./x" >"$1/$M/scripts/one.sh" && stage_all "$1"; }
r16dot() { printf '%s\n' "go build -modfile=./$R16M ./x" >"$1/$M/scripts/one.sh" && stage_all "$1"; }
r16pwd() { printf '%s\n' "go build -modfile=\$PWD/$R16M ./x" >"$1/$M/scripts/one.sh" && stage_all "$1"; }
r16spq() { printf '%s\n' "go build -modfile \"$R16M\" ./x" >"$1/$M/scripts/one.sh" && stage_all "$1"; }
r16env() { printf '%s\n' "bmod=$R16M" >"$1/$M/scripts/one.sh" && stage_all "$1"; }
r16envgo() { printf '%s\n' "RAFT_MODFILE=$R16M go test ./x" >"$1/$M/scripts/one.sh" && stage_all "$1"; }
r16goarg() { printf 'package main\n\n// var _ = exec.Command("go", "build", "-modfile", "%s", "./x")\n' "$R16M" >"$1/$M/one.go" && stage_all "$1"; }
r16goconcat() { printf 'package main\n\nvar _ = "-modfile=" + "%s"\n' "$R16M" >"$1/$M/one.go" && stage_all "$1"; }
r16dd() { printf '%s\n' "go build --modfile=$R16M ./x" >"$1/$M/scripts/one.sh" && stage_all "$1"; }
r16tab() { printf 'go build -modfile\t%s ./x\n' "$R16M" >"$1/$M/scripts/one.sh" && stage_all "$1"; }
r16good() { # the same shapes with the modfiles prefix before the token: the guard stays green, and a
            # matcher that dropped the prefix test (the class-prefix mutant) fails here
	local d=$1
	{
		printf '%s\n' "go build -modfile=targets/raft/modfiles/$R16M ./x"
		printf '%s\n' "go build -modfile targets/raft/modfiles/$R16M ./x"
		printf '%s\n' "bmod=targets/raft/modfiles/$R16M"
		printf '%s\n' "RAFT_MODFILE=targets/raft/modfiles/$R16M go test ./x"
		printf '%s\n' "go build -modfile=./targets/raft/modfiles/$R16M ./x"
		printf '%s\n' "targets/raft/modfiles/$R16M"
		printf '%s\n' "// var _ = exec.Command(\"go\", \"build\", \"-modfile\", \"targets/raft/modfiles/$R16M\", \"./x\")"
		# the same decoys with the token properly prefixed right after them: a rule that excused a
		# token anywhere after a prefix mention (the end anchor dropped) or flagged the decoy itself
		# would turn one of these two red
		printf '%s\n' "ls targets/raft/modfiles/ && go build -modfile=targets/raft/modfiles/$R16M ./x"
		printf '%s\n' "ls targets/raft/modfiles/x && go build -modfile=targets/raft/modfiles/$R16M ./x"
	} >"$d/$M/scripts/one.sh" && stage_all "$d"
}
r16claude() { # a caller under .claude/bin: the third scan root, pinned by its own row (a root dropped
              # from the scan is otherwise unguarded by any row)
	mkdir -p "$1/.claude/bin" && printf '%s\n' "go build -o g ./$R16W" >"$1/.claude/bin/gate.sh" && r16allow "$1" && stage_all "$1"
}
# The allow entry must equal the whole failing line, path and text: three rows plant an entry that is
# a strict prefix, a strict suffix and an inner fragment of the failing line; each leaves the line
# unexcused and the entry unused, so each expects FAILED (the any/prefix matcher mutant dies on the
# prefix row, where the mutated match would excuse the line and go green).
r16pre() { local d=$1
	printf '%s\n' "go build -o x ./$R16W" >"$d/$M/scripts/one.sh" &&
		r16allow "$d" "scripts/one.sh	go build -o x ./${R16W%sim}" && stage_all "$d"; }
r16suf() { local d=$1
	printf '%s\n' "go build -o x ./$R16W" >"$d/$M/scripts/one.sh" &&
		r16allow "$d" "scripts/one.sh	./$R16W" && stage_all "$d"; }
r16frag() { local d=$1
	printf '%s\n' "go build -o x ./$R16W" >"$d/$M/scripts/one.sh" &&
		r16allow "$d" "scripts/one.sh	build -o" && stage_all "$d"; }
r16tws() { # a failing line with trailing whitespace whose allow entry carries the stripped text: the
           # guard stays green, so a check that stopped stripping trailing whitespace (its entries
           # are stripped) un-matches the entry and dies here
	local d=$1
	printf '%s\n' "go build -o x ./$R16W   " >"$d/$M/scripts/one.sh" &&
		r16allow "$d" "scripts/one.sh	go build -o x ./$R16W" && stage_all "$d"
}
r16shallow() { # a file whose name the old unanchored *allow.tsv exclusion also caught (shallow.tsv
               # ends in allow.tsv): under the anchored *-allow.tsv exclusion it stays in scope and
               # its bad line is judged, so the row expects FAILED
	printf '%s\n' "bmod=$R16M" >"$1/$M/scripts/shallow.tsv" && stage_all "$1"
}
r16xmod() { # the prefix anchor's word-character boundary: a longer name ending in the same prefix
            # (xtargets/raft/modfiles/) does NOT excuse the token — the anchor fails closed
	printf '%s\n' "xtargets/raft/modfiles/$R16M" >"$1/$M/scripts/one.sh" && stage_all "$1"
}
# The prefix guard's other boundary rows, both anchors at once (the review's R2-B1 product): the end
# anchor (the prefix must end exactly where the token starts) and the start anchor's underscore side
# (the character opening the prefix must be outside [A-Za-z0-9_]). r16xmod above is the start
# anchor's `x` side; the non-word and line-start sides are r16good's green shapes.
r16endpre() { # the modfiles dir named earlier in the line does not excuse a token that does not
              # follow it immediately: a mutant dropping the rule's end anchor passes this line
	printf '%s\n' "ls targets/raft/modfiles/ && go build -modfile=$R16M ./x" >"$1/$M/scripts/one.sh" && stage_all "$1"
}
r16endglue() { # the prefix glued to the token through a word character is not the prefix before the
               # token: the text before the token ends in `x`, not in the prefix
	printf '%s\n' "targets/raft/modfiles/x$R16M" >"$1/$M/scripts/one.sh" && stage_all "$1"
}
r16us() { # an underscore opening the prefix does not excuse the token: a mutant widening the start
          # anchor's class to [^A-Za-z0-9] passes this line
	printf '%s\n' "cp _targets/raft/modfiles/$R16M ." >"$1/$M/scripts/one.sh" && stage_all "$1"
}
r16allowfile() { # an allow entry whose path is itself an allow file: an allow file is never in scope,
                 # so the entry can never excuse anything — an error (rc 2), never a silent no-op
	local d=$1
	r16allow "$d" && printf 'scripts/trim18-allow.tsv\tgo build -o x ./x\n' >>"$d/$M/scripts/raftsim16-allow.tsv" &&
		stage_all "$d"
}
# Round 1 (review 2723): the wide class admits every separator but the slash, so one leftmost-longest
# match spans several tokens of one word, and the loop now judges every raft- start on its own
# prefix. R16S1/R16S2/R16S3 are short modfile/sum names, assembled like R16M above (never spelled:
# this file is in the guard's scope). Three flagged rows, one per separator: the first token sits at
# its allowed location, the second follows the separator inside the first's match span with no
# modfiles prefix of its own, so the line must fail — a scan that resumed past the whole span (the
# round-0 loop) judged only the first token and excused all three.
R16S1='raft-''a.mod'
R16S2='raft-''b.mod'
R16S3='raft-''b.sum'
r16semi() { printf '%s\n' "a=targets/raft/modfiles/$R16S1;$R16S2" >"$1/$M/scripts/one.sh" && stage_all "$1"; }
r16comma() { printf '%s\n' "x=targets/raft/modfiles/$R16S1,$R16S3" >"$1/$M/scripts/one.sh" && stage_all "$1"; }
r16colon() { printf '%s\n' "targets/raft/modfiles/$R16S1:$R16S2" >"$1/$M/scripts/one.sh" && stage_all "$1"; }
# The slash rows of the same review: a raft-a/ directory leg then ../../ back before the token — the
# token's own prefix ends in ../../, not the modfiles dir, so the line fails. The green boundaries
# sit beside it: a raft-2023/ directory leg (a slash ends any token body, so the leg is not a token)
# before a properly prefixed token stays clean — a class that dropped the slash's exclusion (the
# noslash mutant) reads the leg plus the prefixed token as one span starting at the unexcused
# raft-2023 and fails that row — and two tokens of one line, each with its own prefix, both stay
# excused, so the scan keeps judging past an excused match.
r16dotdot() { printf '%s\n' "targets/raft/modfiles/raft-a/../../$R16S2" >"$1/$M/scripts/one.sh" && stage_all "$1"; }
r16dirok() { printf '%s\n' "old=raft-2023/;new=targets/raft/modfiles/$R16S2" >"$1/$M/scripts/one.sh" && stage_all "$1"; }
r16two() { printf '%s\n' "cp targets/raft/modfiles/$R16S1 targets/raft/modfiles/$R16S2" >"$1/$M/scripts/one.sh" && stage_all "$1"; }

# rowf <name> <want_rc> <want last line, or -> <setup> [VAR=value]...: the same run in the unit-gate
# tree shape (.claude/bin/ugate.sh rsyncs the mangosim directory itself into the tree): lint.sh at the
# tree's top, scripts/ beside it, no mangosim/ parent and no .claude/bin. The trim18 section must judge
# that shape, not skip it (round-3 gate review, BLOCKING 1), so a bare guest build line still fails
# lint here and a clean tree stays green. The lint output goes OUTSIDE the tree: the flat trim18 scan
# covers `.` and must never judge its own run's output.
rowf() {
	local name=$1 want_rc=$2 want_last=$3 setup=$4
	shift 4
	[ -z "${LINT_OK_ONLY:-}" ] || [ "$want_last" = 'lint: OK' ] || return 0
	[ -z "${LINT_ROW_RE:-}" ] || [[ $name =~ $LINT_ROW_RE ]] || return 0
	local d=$work/$name rc last reason="" fout=$work/fout-$name
	mkdir -p "$d"
	mkdir -p "$d/scripts" "$d/cmd/mangosim/testdata/golden/help"
	cp "$lint" "$d/lint.sh"
	cp "$PWD/scripts/helpcodes.sh" "$d/scripts/helpcodes.sh"
	: >"$d/scripts/helpcodes-baseline.txt"
	cp "$PWD/scripts/trim18.sh" "$PWD/scripts/trim18_lib.sh" "$d/scripts/"
	cp "$PWD/scripts/raftsim16.sh" "$PWD/scripts/raftsim16_lib.sh" "$d/scripts/"
	cp "$PWD/scripts/rename18.sh" "$PWD/scripts/rename18_post.sh" "$d/scripts/"
	printf '# comment\n' >"$d/scripts/rename18_post-allow.tsv"
	printf 'module %s\n' "$old_mod" >"$d/go.mod"
	printf '%s\n' "# builds the $W18 guest" >"$d/scripts/sweep_lib.sh"
	printf '%s\n' '# comment' >"$d/scripts/trim18-allow.tsv"
	{
		printf '%s\n' '# comment'
		printf 'scripts/raftsim16.sh\t%s\n' "$R16WIT"
	} >"$d/scripts/raftsim16-allow.tsv"
	fx_gomod_scrub "$d"
	cp "$PWD/scripts/export_test.sh" "$PWD/scripts/export_lib.sh" "$PWD/scripts/export.sh" "$PWD"/scripts/export_fx_*.md "$d/scripts/"
	printf '*\tfixture: every path\n' >"$d/scripts/export-allow.txt"
	printf '# comment\n' >"$d/scripts/export-deny.txt"
	printf 'safe help text\n' >"$d/cmd/mangosim/testdata/golden/help/a.txt"
	printf 'package main\n' >"$d/sample.go"
	(cd "$d" && git init -q . && fx_exclude "" && "$setup" "$d" && fx_rules "$d" &&
		env FAKE_GOROOT="$work/goroot" MANGOSIM_SCRUB_WORDS="$work/nowords-$name" "$@" bash lint.sh) >"$fout" 2>&1
	rc=$?
	last=$(tail -n 1 "$fout")
	[ "$rc" = "$want_rc" ] || reason="rc=$rc want $want_rc;"
	[ "$last" = "$want_last" ] || reason="$reason last='$last' want '$want_last';"
	if [ -n "$reason" ]; then
		echo "FAIL $name: $reason"
		sed 's/^/    /' "$fout"
		failed=1
	else
		echo "ok   $name"
	fi
}

row gofmt      1 'lint: FAILED (gofmt)'      stage_all FAKE_FMT_BAD=1
# The .mangosim module-cache rows (helpers above): the marker'd cache is pruned at any depth, the
# root cache even without the marker (the write window), and every other .mangosim shape fails
# closed with its bad.go named. FAKE_FMT_BAD=1 flags every .go the scan passes to gofmt, so an
# ok row here is only green when the prune really kept bad.go out of the scan.
row fmt-mangosim-nested 0 'lint: OK'             gs_ok    FAKE_FMT_BAD=1
row fmt-mangosim-root   0 'lint: OK'             gs_root  FAKE_FMT_BAD=1
ROW_RE='sub/.mangosim/bad.go' row fmt-mangosim-nomark 1 'lint: FAILED (gofmt)' gs_none FAKE_FMT_BAD=1
ROW_RE='sub/.mangosim/bad.go' row fmt-mangosim-2line 1 'lint: FAILED (gofmt)' gs_2line FAKE_FMT_BAD=1
# The wc -eq 1 boundary on the marker check: both neighbours keep bad.go in scope, so a
# mutant on either side (-ge 1 prunes the blank line, -le 1 prunes the no-newline `*`) is
# killed by the row it wrongly prunes.
ROW_RE='sub/.mangosim/bad.go' row fmt-mangosim-nonl 1 'lint: FAILED (gofmt)' gs_nonl FAKE_FMT_BAD=1
ROW_RE='sub/.mangosim/bad.go' row fmt-mangosim-blank 1 'lint: FAILED (gofmt)' gs_blank FAKE_FMT_BAD=1
ROW_ALT='lint: FAILED (gofmt, rename18)' ROW_RE='sub/x.mangosim/bad.go' row fmt-mangosim-x 1 'lint: FAILED (gofmt)' gs_x FAKE_FMT_BAD=1
ROW_ALT='lint: FAILED (gofmt, rename18)' ROW_RE='sub/.mangosimx/bad.go' row fmt-mangosim-xpre 1 'lint: FAILED (gofmt)' gs_xpre FAKE_FMT_BAD=1
ROW_RE='sub/.mangosim/bad.go' row fmt-mangosim-tws 1 'lint: FAILED (gofmt)' gs_tws FAKE_FMT_BAD=1
ROW_RE='sub/.mangosim/bad.go' row fmt-mangosim-comm 1 'lint: FAILED (gofmt)' gs_comm FAKE_FMT_BAD=1
ROW_RE='sub/.mangosim/bad.go' row fmt-mangosim-crlf 1 'lint: FAILED (gofmt)' gs_crlf FAKE_FMT_BAD=1
ROW_RE='sub/.mangosim/bad.go' row fmt-mangosim-two 1 'lint: FAILED (gofmt)' gs_two FAKE_FMT_BAD=1
ROW_RE='sub/.mangosim/bad.go' row fmt-mangosim-empty 1 'lint: FAILED (gofmt)' gs_empty FAKE_FMT_BAD=1
ROW_RE='sub/.mangosim/bad.go' row fmt-mangosim-gdir 1 'lint: FAILED (gofmt)' gs_gdir FAKE_FMT_BAD=1
row vet        1 'lint: FAILED (vet)'        stage_all FAKE_VET_RC=1
row codecheck  1 'lint: FAILED (codecheck)'  stage_all FAKE_TEST_RC=1
row size       1 'lint: FAILED (size)'       bigfile
row size-empty 1 'lint: FAILED (size, export)' stage_none
row size-two   1 'lint: FAILED (size)'       bigfiles
row size-stat  1 'lint: FAILED (size)'       statfail FAKE_STAT_FAIL=victim.bin
row two        1 'lint: FAILED (gofmt, vet)' stage_all FAKE_FMT_BAD=1 FAKE_VET_RC=1
row helpcodes  1 'lint: FAILED (helpcodes)'  helpbad
row helpcodes-ok 0 'lint: OK'                helpok
row trim18     1 'lint: FAILED (trim18)'     trim18bad
row trim18-err 1 'lint: FAILED (trim18)'     trim18err
row trim18-miss 1 'lint: FAILED (trim18)'    trim18gone
row trim18-ok  0 'lint: OK'                  trim18ok
row export     1 'lint: FAILED (export)'     exportbad
row export-err 1 'lint: FAILED (export)'     exporterr
row export-miss 1 'lint: FAILED (export)'    exportgone
row export-ok  0 'lint: OK'                  exportok
row export-mut 1 'lint: FAILED (export)'     exportmut
ROW_RE="rename18_post: not armed (module $old_mod)" row r18p-unarmed 0 'lint: OK' stage_all
ROW_RE="$(printf 'bad\tdoc.md:1: word: run %s now' "$old_cmd")" row r18p-bad 1 'lint: FAILED (rename18_post)' r18pbad
ROW_RE='rename18_post: ERROR' row r18p-err 1 'lint: FAILED (rename18_post)' r18perr
row r18p-miss  1 'lint: FAILED (rename18_post)' r18pgone
# The unit-gate tree shape (ugate.sh rsyncs the mangosim dir itself): trim18 judges it, never skips it.
rowf flat-clean      0 'lint: OK'              stage_all
rowf flat-trim18     1 'lint: FAILED (trim18)' trim18badf
rowf flat-trim18-err 1 'lint: FAILED (trim18)' trim18errf
rowf flat-trim18-ok  0 'lint: OK'              trim18okf
rowf flat-export     1 'lint: FAILED (export)' exportbadf
rowf flat-samename   0 'lint: OK'              samedirf
rowf flat-ignored    0 'lint: OK'              ignoredf
# One planted caller per form (the guard must judge each shape), the allow row, the stale row, the
# tool error and the missing script: the same fail-closed shape the trim18 rows pin.
XT='export tree: 3 internal sections not shipped'
rowf flat-export-tree   0 "lint: OK ($XT)"                  xtreef
rowf flat-export-vet    1 "lint: FAILED (vet; $XT)"         xtreef FAKE_VET_RC=1
rowf flat-export-stale  1 "lint: FAILED (trim18; $XT)"      xstalef
rowf flat-export-r16stale 1 "lint: FAILED (raftsim16; $XT)" xr16stalef
rowf flat-private-stale 1 'lint: FAILED (trim18)'           pstalef
rowf flat-private-r16stale 1 'lint: FAILED (raftsim16)'     pr16stalef
rowf flat-internal-1    1 'lint: FAILED (trim18, raftsim16, rename18, rename18_post)' int1f
rowf flat-internal-2    1 'lint: FAILED (trim18, raftsim16, rename18_post)' int2f
rowf flat-internal-2b   1 'lint: FAILED (trim18, raftsim16, export)' int2bf
rowf flat-internal-dir  1 'lint: FAILED (trim18, raftsim16, rename18, rename18_post, export)' intdirf
rowf flat-internal-dl3  1 'lint: FAILED (trim18, raftsim16, rename18, rename18_post, export)' dl3f
rowf flat-internal-dl1  1 'lint: FAILED (export)' dl1f
ROW_RE='== rename18_post: no old name left' row internal-3 0 'lint: OK' stage_all
ROW_RE='== rename18, rename18_post, export: skipped' row internal-0 0 "lint: OK ($XT)" ck0
row internal-1  1 'lint: FAILED (rename18, rename18_post)' ck1
row internal-ck-stale 1 "lint: FAILED (trim18; $XT)" ckstale
ROW_RE='== export: every tracked path' row internal-libgone 1 'lint: FAILED (trim18, raftsim16)' libgone
row r16-sh      1 'lint: FAILED (raftsim16)' r16sh
row r16-go      1 'lint: FAILED (raftsim16)' r16go
row r16-gitea   1 'lint: FAILED (raftsim16)' r16gitea
row r16-claude  1 'lint: FAILED (raftsim16)' r16claude
row r16-eqmod   1 'lint: FAILED (raftsim16)' r16eq
row r16-spmod   1 'lint: FAILED (raftsim16)' r16sp
row r16-path    1 'lint: FAILED (raftsim16)' r16path
# The widened token's shapes: a shell templating, a glob star and an upper-case hash, each planted
# bare, and the green control at the allowed location (the prefix anchor's good side for these names).
row r16-tpl     1 'lint: FAILED (raftsim16)' r16tpl
row r16-glob    1 'lint: FAILED (raftsim16)' r16glob
row r16-upper   1 'lint: FAILED (raftsim16)' r16upper
row r16-okmod   0 'lint: OK'                 r16okmod
# The B1 probe shapes: the modfile token under every spelling the review plants, one row each.
row r16-dq      1 'lint: FAILED (raftsim16)' r16dq
row r16-sq      1 'lint: FAILED (raftsim16)' r16sq
row r16-dot     1 'lint: FAILED (raftsim16)' r16dot
row r16-pwd     1 'lint: FAILED (raftsim16)' r16pwd
row r16-spq     1 'lint: FAILED (raftsim16)' r16spq
row r16-env     1 'lint: FAILED (raftsim16)' r16env
row r16-envgo   1 'lint: FAILED (raftsim16)' r16envgo
row r16-goarg   1 'lint: FAILED (raftsim16)' r16goarg
row r16-goconcat 1 'lint: FAILED (raftsim16)' r16goconcat
row r16-dd      1 'lint: FAILED (raftsim16)' r16dd
row r16-tab     1 'lint: FAILED (raftsim16)' r16tab
# The same shapes with the modfiles prefix before the token: green (the prefix test's good side).
row r16-good    0 'lint: OK'                 r16good
row r16-ok      0 'lint: OK'                 r16ok
row r16-stale   1 'lint: FAILED (raftsim16)' r16stale
# The allow matcher is exact: a strict prefix, a strict suffix and an inner fragment of the failing
# line each leave the line unexcused and the entry unused.
row r16-pre     1 'lint: FAILED (raftsim16)' r16pre
row r16-suf     1 'lint: FAILED (raftsim16)' r16suf
row r16-frag    1 'lint: FAILED (raftsim16)' r16frag
# The check strips the line's trailing whitespace before matching (its allow entries are stripped).
row r16-tws     0 'lint: OK'                 r16tws
# A file named shallow.tsv ends in allow.tsv: the anchored *-allow.tsv exclusion leaves it in scope.
row r16-shallow 1 'lint: FAILED (raftsim16)' r16shallow
# The prefix anchor's word-character boundary: xtargets/raft/modfiles/ does not excuse the token.
row r16-xmod    1 'lint: FAILED (raftsim16)' r16xmod
# The prefix guard's two anchors together (the review's R2-B1): a decoy prefix earlier in the line or
# glued to the token through a word character fails the end anchor, and an underscore opening the
# prefix fails the start anchor's class — each expects FAILED, with the green counterparts in r16-good.
row r16-endpre  1 'lint: FAILED (raftsim16)' r16endpre
row r16-endglue 1 'lint: FAILED (raftsim16)' r16endglue
row r16-us      1 'lint: FAILED (raftsim16)' r16us
# Round 1 (review 2723): one row per separator — the second token swallowed into the first match's
# span — plus the ../-laden slash leg (flagged) and its green boundaries (a raft- directory leg
# before a prefixed token; two prefixed tokens of one line).
row r16-semi   1 'lint: FAILED (raftsim16)' r16semi
row r16-comma  1 'lint: FAILED (raftsim16)' r16comma
row r16-colon  1 'lint: FAILED (raftsim16)' r16colon
row r16-dotdot 1 'lint: FAILED (raftsim16)' r16dotdot
row r16-dirok  0 'lint: OK'                 r16dirok
row r16-two    0 'lint: OK'                 r16two
row r16-err     1 'lint: FAILED (raftsim16)' r16err
row r16-miss    1 'lint: FAILED (raftsim16)' r16gone
# The ERROR rows: the missing allow file, a malformed allow line and an allow entry naming an allow
# file are tool errors — the guard's exact ERROR line and rc 2 are pinned, not just lint's FAILED.
ROW_RE='raftsim16: ERROR the scan failed (rc 2)' row r16-notab 1 'lint: FAILED (raftsim16)' r16notab
ROW_RE='raftsim16: ERROR the scan failed (rc 2)' row r16-allowfile 1 'lint: FAILED (raftsim16)' r16allowfile
ROW_RE='raftsim16: ERROR the scan failed (rc 2)' row r16-err 1 'lint: FAILED (raftsim16)' r16err
row r16-crlf    1 'lint: FAILED (raftsim16)' r16crlf
row r16-twotab  1 'lint: FAILED (raftsim16)' r16twotab
row clean      0 'lint: OK'                  stage_all

# A different lint.sh under test (LINT_SH_UNDER_TEST, how a lint.sh mutant is judged) must leave every
# green row green: the fixtures derive their wants from the file they copy ($lint), so a comment-only
# copy changes nothing. The suite runs itself on such a copy with the green rows only (LINT_OK_ONLY:
# the nested run skips the red rows and exits right after them) and needs every one of them ok.
# LINT_ROW_RE (a mutant run's row subset: only the rows whose name matches run, then the lib rows) skips
# the comment-only replay below, which replays every green row.
if [ -n "${LINT_ROW_RE:-}" ] && [ -z "${LINT_OK_ONLY:-}" ]; then
	echo "(LINT_ROW_RE set: the comment-only replay is skipped)"
elif [ -z "${LINT_OK_ONLY:-}" ]; then
	{ cat "$lint"; printf '%s\n' '# comment-only difference'; } >"$work/lint-comment.sh"
	okrows=$(grep -cE "^(ROW_RE=.* )?rowf? +[^ ]+ +0 'lint: OK' " "$PWD/lint_test.sh") # a ROW_RE= prefix keeps a row green
	# 1800 s: the green-row replay took 550 s on main and 820 s with the section scrub rows (VM, 11-27).
	o=$(env -u REAL_STAT PATH="$orig_path" LINT_SH_UNDER_TEST="$work/lint-comment.sh" LINT_OK_ONLY=1 timeout 1800 bash "$PWD/lint_test.sh" 2>&1); rc=$?
	nok=$(grep -c '^ok ' <<< "$o")
	if [ "$rc" = 0 ] && [ "$(tail -n 1 <<< "$o")" = "ALL PASS" ] && [ "$okrows" -gt 0 ] && [ "$nok" = "$okrows" ]; then
		echo "ok   lint-under-test"
	else
		echo "FAIL lint-under-test: a comment-only lint.sh must keep all $okrows green rows green (rc=$rc ok=$nok)"
		sed 's/^/    /' <<< "$o"
		failed=1
	fi
else
	if [ "$failed" = 0 ]; then echo "ALL PASS"; else echo "FAILED"; exit 1; fi
	exit 0
fi


# The lib's own unit-gate-shape rows (trim18_root and trim18_scan on a mangosim-only tree, sourced
# above): the tree roots at itself and the scan reaches its own files only -- including when it sits
# inside a foreign checkout, whose committed bad line never turns up. These rows kill the round-3
# mutants (today's refusal; a skipped flat scan; a scan reaching the enclosing tree) without a full
# sweep12h run; the same fixtures are pinned in scripts/sweep12h_test.sh test 18.
libfail=0
libchk() { # libchk NAME GOT WANT
	if [ "$2" = "$3" ]; then echo "ok   lib: $1"; else
		echo "FAIL lib: $1: got '$2' want '$3'"; libfail=1; failed=1
	fi
}
d=$work/lib-flat; mkdir -p "$d/scripts"
printf '%s\n' "# builds the $W18 guest" >"$d/scripts/sweep_lib.sh"
printf '%s\n' "# builds the $W18 guest" "$W18A GOARCH=wasm go build -o x.wasm ./x" >"$d/scripts/one.sh"
printf '%s\n' '# comment' >"$d/scripts/allow.tsv"
libchk "flat root: a module-only tree is its own root" "$(trim18_root "$d")" "$d"
s=$(trim18_scan "$d" scripts/allow.tsv)
libchk "flat scan: the bare build is reported under its module-root-relative path" \
	"$(grep '^bad' <<< "$s" | cut -f2 | cut -d' ' -f1)" "scripts/one.sh:2:"
o=$work/lib-outer; mkdir -p "$o/tool"
printf '%s\n' "# builds the $W18 guest" 'go build -o outer.wasm ./outer' >"$o/build.sh"
printf '%s\n' 'copy/scripts/one.sh' >"$o/.gitignore"
git -C "$o" init -q && git -C "$o" add -A &&
	git -C "$o" -c user.name=t -c user.email=t@test commit -q -m outer
c=$o/copy; mkdir -p "$c/scripts"
printf '%s\n' "# builds the $W18 guest" >"$c/scripts/sweep_lib.sh"
printf '%s\n' "# builds the $W18 guest" 'go build -o n.wasm ./n' >"$c/scripts/one.sh"
printf '%s\n' '# comment' >"$c/scripts/allow.tsv"
libchk "flat root: a module-only tree inside a foreign checkout is still its own root" \
	"$(trim18_root "$c")" "$c"
s=$(trim18_scan "$c" scripts/allow.tsv)
libchk "flat scan nested: the copy's own bad line is reported" "$(grep -c '^bad' <<< "$s")" "1"
libchk "flat scan nested: only the copy is in scope, never the enclosing checkout" \
	"$(grep '^file' <<< "$s" | cut -f2 | sort | tr '\n' ' ')" \
	"scripts/one.sh scripts/sweep_lib.sh "

# The git-less twin of r16-shallow (the review's R2-B2): the unit gate and every dispatch job scan a
# tree with no .git, where the listing is grep -r and the exclusion is the lib's own --exclude, not
# git's pathspec. The anchored *-allow.tsv exclusion keeps a shallow.tsv holding a modfile token in
# scope there too, so the unanchored *allow.tsv (which swallows shallow.tsv) fails this row: the
# copied guard must print FAILED on the same tree shape the gate itself runs in.
d=$work/r16-flat; mkdir -p "$d/scripts"
cp "$PWD/scripts/raftsim16.sh" "$PWD/scripts/raftsim16_lib.sh" "$PWD/scripts/trim18_lib.sh" "$d/scripts/"
: >"$d/scripts/sweep_lib.sh"
{ printf '%s\n' '# comment'
	printf 'scripts/raftsim16.sh\t%s\n' "$R16WIT"
} >"$d/scripts/raftsim16-allow.tsv"
printf '%s\n' "bmod=$R16M" >"$d/scripts/shallow.tsv"
o=$(bash "$d/scripts/raftsim16.sh" 2>&1); rc=$?
libchk "r16-flat: the git-less scan keeps a shallow.tsv holding a modfile token in scope, rc 1" \
	"$(tail -n 1 <<< "$o") rc=$rc" "raftsim16: FAILED rc=1"
libchk "r16-flat: the flagged line is the shallow.tsv token line, under its module-root-relative path" \
	"$(grep -F "shallow.tsv:1: bmod=$R16M" <<< "$o")" \
	"$(printf '    bad\tscripts/shallow.tsv:1: bmod=%s' "$R16M")"

# The raftsim16 blind-scan row (the twin of sweep12h_test.sh's "18 script: a root whose only file
# never names the word is a blind scan, rc 1"): a tree whose every file is token-free lists nothing,
# and the copied raftsim16.sh must fail closed on it, not print OK. The copied script carries the
# witness comment naming the wrapper (R16WIT) — the listing's only hook into it; stripping that line
# leaves nothing for the listing to find, so the scan goes blind and the guard reports it, rc 1.
d=$work/r16-blind; mkdir -p "$d/$M/scripts"
grep -v 'Blind-check witness' "$PWD/scripts/raftsim16.sh" >"$d/$M/scripts/raftsim16.sh"
cp "$PWD/scripts/raftsim16_lib.sh" "$PWD/scripts/trim18_lib.sh" "$d/$M/scripts/"
: >"$d/$M/scripts/sweep_lib.sh"
printf '%s\n' '# comment' >"$d/$M/scripts/raftsim16-allow.tsv"
o=$(bash "$d/$M/scripts/raftsim16.sh" 2>&1); rc=$?
libchk "r16-blind: a root whose every file is token-free is a blind scan, rc 1" "$o rc=$rc" \
	"raftsim16: FAILED the scan went blind (scripts/raftsim16.sh itself was not in scope at $d) rc=1"

# The post-rename lint's own table (every class, the allow-list shapes, the arming boundary).
# trim18_xshape, the scans' export flag, at each count (0 to 3) and in the checkout shape (an empty FLAT).
xsr() { local o rc; o=$(trim18_xshape "$1" "$2"); rc=$?; printf '%s rc=%s' "${o%%$'\t'*}" "$rc"; }
d=$work/xshape; mkdir -p "$d/scripts"
libchk "xshape: flat, none of the three: the export shape" "$(xsr 1 "$d")" "1 rc=0"
libchk "xshape: the checkout shape is never the export" "$(xsr '' "$d")" " rc=0"
: >"$d/scripts/rename18.sh"
libchk "xshape: flat, one of the three: an error record, rc 2" "$(xsr 1 "$d")" "error rc=2"
: >"$d/scripts/rename18_post.sh"
libchk "xshape: flat, two of the three: an error record, rc 2" "$(xsr 1 "$d")" "error rc=2"
: >"$d/scripts/export_test.sh"
libchk "xshape: flat, all three: the private shape" "$(xsr 1 "$d")" " rc=0"
libchk "internal: count of all three" "$(trim18_internal "$d")" "3"
rm -f -- "$d/scripts/rename18.sh" "$d/scripts/rename18_post.sh" "$d/scripts/export_test.sh"
mkdir "$d/scripts/export_test.sh"
libchk "internal: a directory in a script's place counts" "$(trim18_internal "$d")" "1"
rmdir "$d/scripts/export_test.sh"
ln -s "$d/nowhere" "$d/scripts/export_test.sh"
libchk "internal: one dangling link in a script's place counts" "$(trim18_internal "$d")" "1"
ln -s "$d/nowhere" "$d/scripts/rename18.sh"
ln -s "$d/nowhere" "$d/scripts/rename18_post.sh"
libchk "internal: three dangling links count 3 (the private shape, never the export's 0)" "$(trim18_internal "$d")" "3"
libchk "xshape: flat, three dangling links: the private shape" "$(xsr 1 "$d")" " rc=0"
rm -f -- "$d/scripts/rename18.sh" "$d/scripts/rename18_post.sh" "$d/scripts/export_test.sh"
# Both scans on a flat tree, in the export shape and then the private one: an entry for a file the tree
# does not hold is unshipped in the first and stale in the second; an entry for a file it holds (and a
# dangling link, which the tree does hold) is stale in both.
d=$work/xscan; mkdir -p "$d/scripts"
printf '%s\n' "# builds the $W18 guest" >"$d/scripts/sweep_lib.sh"
ln -s nowhere "$d/scripts/dangle.sh"
printf '%s\n' '# comment' $'lab/gone.sh\tgo build -o x ./x' $'scripts/sweep_lib.sh\tgo build -o /nowhere ./x' \
	$'scripts/dangle.sh\tgo build -o x ./x' >"$d/scripts/allow.tsv"
xscan() { # xscan GUARD: "unshipped=<paths> stale=<paths> rc=<n>" of GUARD's scan over $d
	local o rc
	o=$("${1}_scan" "$d" scripts/allow.tsv); rc=$?
	printf 'unshipped=%s stale=%s rc=%s' "$(grep '^unshipped' <<<"$o" | cut -f2 | tr '\n' ' ')" \
		"$(grep '^stale' <<<"$o" | cut -f2 | tr '\n' ' ')" "$rc"
}
. "$PWD/scripts/raftsim16_lib.sh"
for g in trim18 raftsim16; do
	libchk "$g scan export shape: the absent file's entry is unshipped, the shipped file's and the link's stale" \
		"$(xscan "$g")" "unshipped=lab/gone.sh  stale=scripts/sweep_lib.sh scripts/dangle.sh  rc=0"
done
: >"$d/scripts/rename18.sh"
for g in trim18 raftsim16; do
	libchk "$g scan partial shape: an error, rc 2" "$(xscan "$g")" "unshipped= stale= rc=2"
done
: >"$d/scripts/rename18_post.sh"; : >"$d/scripts/export_test.sh"
for g in trim18 raftsim16; do
	libchk "$g scan private shape: every unused entry is stale" "$(xscan "$g")" \
		"unshipped= stale=lab/gone.sh scripts/sweep_lib.sh scripts/dangle.sh  rc=0"
done
# The real tree: it holds all three (so the private tree never takes the export branch) and they are
# tracked and denied by the export lists (so the export, which copies the allowed paths only, holds none
# of them and never lands on a partial count).
libchk "internal: real tree holds all three" "$(trim18_internal "$PWD")" "3"
# A job tree copied without .git (the remote test boxes) has nothing to track against; the rows above
# and below hold there too.
if git -C "$PWD" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
	xr=$(git -C "$PWD" ls-files --error-unmatch -- $T18INTERNAL 2>&1 | tr '\n' ' ')
	libchk "internal: real tree tracks all three" "$xr" "$(printf '%s ' $T18INTERNAL)"
fi
printf '%s\n' $T18INTERNAL >"$work/xint-paths"
xr=$( . "$PWD/scripts/export_lib.sh" && export_classify "$work/xint-paths" "$PWD/scripts/export-allow.txt" "$PWD/scripts/export-deny.txt" |
	awk -F'\t' '$1 == "path" { printf "%s %s ", $2, $3 }')
libchk "internal: real tree's export lists deny all three" "$xr" "$(printf 'deny %s ' $T18INTERNAL)"

o=$(bash "$PWD/scripts/rename18_post_test.sh" 2>&1); rc=$?
libchk "rename18_post_test.sh: the post-rename lint table passes" "$(tail -n 1 <<< "$o" | cut -d' ' -f1-2) rc=$rc" "ALL PASS rc=0"
[ "$rc" = 0 ] || sed 's/^/    /' <<< "$o"

if [ "$failed" = 0 ]; then echo "ALL PASS"; else echo "FAILED"; exit 1; fi
