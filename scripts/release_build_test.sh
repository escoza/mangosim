#!/usr/bin/env bash
# release_build_test.sh - tests for release_build.sh (release-prep item E7).
#
# Copies this tree into a throwaway git repo in mktemp -d, tags it there (one lightweight and one
# annotated tag, never pushed), and runs release_build.sh on it. Checks: the four binaries, the licence
# archive (LICENSE, NOTICE and every file of third_party/, fixed owner, mode and mtime) and
# SHA256SUMS and nothing else; every binary listed with a matching hash (sha256sum -c); each carries
# the tag as its version (the host.BuildRev link-time string, as the Dockerfile sets it) and the
# build flags -trimpath and CGO_ENABLED=0; a second run from another TMPDIR gives
# byte-identical sums; a build of a commit records the commit sha; and a table of malformed
# arguments (rc 2, a stderr message, nothing written); a failed build, a failing hasher, no hasher,
# a hasher with empty output, junk output or malformed lines (rc 1, empty OUTDIR, no "wrote" line);
# a caller's GOAMD64 and GOEXPERIMENT, a GOENV file setting GOEXPERIMENT and an exported GOFIPS140
# leave the sums unchanged; a go env value that differs from the pin is refused (rc 2), and so is a
# `go env` that fails for one of the pinned variables; REF as refs/tags/NAME and tags/NAME gives the
# version NAME, while a revision expression (NAME^0) is not a tag name and gives the sha; the monorepo
# layout (module in a subdirectory, $MD/) and the default -C give
# the same sums, and so do the default -C with the module at the repo root (the export's layout) and a
# git-less copy of the module directory, named $MD, run with -C at the monorepo. Needs go and git on PATH.
# Prints "release_build_test: OK" and exits 0, or "release_build_test: FAILED (N)" and exits 1.
# shellcheck disable=SC2012 # the listings are of names this script makes (plain ASCII); ls -A is the portable dotfile-inclusive listing
set -u

HERE=$(cd -- "$(dirname -- "$0")" && pwd)
RB=$HERE/release_build.sh
TREE=$(cd -- "$HERE/.." && pwd)
fails=0
scratch=$(mktemp -d "${TMPDIR:-/tmp}"/release_build_test.XXXXXX)
trap 'rm -rf "$scratch"' EXIT

ok() { printf 'ok: %s\n' "$1"; }
bad() {
    printf 'NOT OK: %s\n' "$1"
    fails=$((fails + 1))
}

# refuse DESC OUT cmd... : expect rc 2, a stderr message, and OUT (a path) not created.
refuse() {
    local desc=$1 out=$2
    shift 2
    local msg rc
    msg=$("$@" 2>&1 >/dev/null)
    rc=$?
    if [ "$rc" -eq 2 ] && [ -n "$msg" ]; then ok "$desc: rc=2, stderr message"; else bad "$desc: rc=$rc stderr='${msg:0:60}'"; fi
    if [ -e "$out" ]; then bad "$desc: $out was created"; fi
}

# ---- the fixture repo: this tree, committed and tagged ----------------------
F=$scratch/fix
mkdir -p "$F"
tar -C "$TREE" --exclude=./.mangosim --exclude=./.git -cf - . | tar -C "$F" -xf -
git -C "$F" init -q
git -C "$F" config user.email t@example.com
git -C "$F" config user.name t
git -C "$F" add -A
git -C "$F" commit -q -m fixture
T=v0.0.0-fixture
A=v0.0.1-fixture
git -C "$F" tag "$T"
git -C "$F" tag -a "$A" -m annotated
SHA=$(git -C "$F" rev-parse HEAD)
# a GOEXPERIMENT the toolchain accepts and that changes what it emits; set to the first of these it knows
ENVEXP=
for e in newinliner nogreenteagc; do
    if GOEXPERIMENT=$e go list std >/dev/null 2>&1; then ENVEXP=$e; break; fi
done
[ -n "$ENVEXP" ] || bad "no usable GOEXPERIMENT value for the environment row"

# ---- a build of the lightweight tag ------------------------------------------
O1=$scratch/out1
bash "$RB" -C "$F" "$T" "$O1" >"$scratch/run1.log" 2>&1
rc=$?
if [ "$rc" -eq 0 ]; then ok "build of $T: rc=0"; else bad "build of $T: rc=$rc"; sed 's/^/    /' "$scratch/run1.log" | tail -20; fi

# the listing and the expected list are both in C order, so the check does not depend on the locale
want=$(printf '%s\n' SHA256SUMS mangosim_darwin_amd64 mangosim_darwin_arm64 mangosim_licenses.tar.gz mangosim_linux_amd64 mangosim_linux_arm64)
got=$(LC_ALL=C ls -A "$O1" 2>/dev/null)
if [ "$got" = "$want" ]; then ok "outdir holds the four binaries, the licence archive and SHA256SUMS, nothing else"; else bad "outdir listing: $(echo "$got" | tr '\n' ' ')"; fi

if (cd "$O1" && { sha256sum -c SHA256SUMS >"$scratch/check.log" 2>&1 || shasum -a 256 -c SHA256SUMS >"$scratch/check.log" 2>&1; }); then
    ok "sha256sum -c SHA256SUMS passes"
else
    bad "sha256sum -c SHA256SUMS: $(tail -3 "$scratch/check.log")"
fi
n=$(grep -c . "$O1/SHA256SUMS" 2>/dev/null)
if [ "$n" = 5 ]; then ok "SHA256SUMS has five lines"; else bad "SHA256SUMS has $n lines"; fi
if grep -Eq "^[0-9a-f]{64}  mangosim_licenses.tar.gz\$" "$O1/SHA256SUMS"; then ok "the licence archive is listed in SHA256SUMS"; else bad "the licence archive is not listed in SHA256SUMS"; fi
# the licence archive: LICENSE, NOTICE and every file of third_party/, all under mangosim_licenses/, and
# the bytes of each are the tree's
LA=$scratch/lic_list
tar -tzf "$O1/mangosim_licenses.tar.gz" 2>/dev/null | LC_ALL=C sort >"$LA"
LW=$scratch/lic_want
(cd "$F" && { echo LICENSE; echo NOTICE; find third_party -type f; } | sed 's|^|mangosim_licenses/|' | LC_ALL=C sort >"$LW")
if [ -s "$LW" ] && cmp -s "$LA" "$LW"; then ok "the licence archive lists LICENSE, NOTICE and all $(grep -c third_party/ "$LW") files of third_party/"; else bad "the licence archive listing differs from the tree"; diff "$LA" "$LW" | head -8; fi
LX=$scratch/lic_x
mkdir "$LX"
tar -xzf "$O1/mangosim_licenses.tar.gz" -C "$LX" 2>/dev/null
if diff -r "$F/third_party" "$LX/mangosim_licenses/third_party" >/dev/null 2>&1 && cmp -s "$F/LICENSE" "$LX/mangosim_licenses/LICENSE"; then ok "the archived files equal the tree's"; else bad "the archived files differ from the tree's"; fi
if tar -tvzf "$O1/mangosim_licenses.tar.gz" 2>/dev/null | grep -vqE '^-rw-r--r-- 0/0 .* 1970-01-01 00:00 '; then bad "the archive has an entry with another owner, mode or mtime"; else ok "the archive has fixed owner, mode and mtime"; fi
for p in darwin_amd64 darwin_arm64 linux_amd64 linux_arm64; do
    f=$O1/mangosim_$p
    # one line per binary: "<64 hex>  <name>", the name bare (no directory)
    if grep -Eq "^[0-9a-f]{64}  mangosim_$p\$" "$O1/SHA256SUMS"; then ok "$p listed in SHA256SUMS"; else bad "$p not listed in SHA256SUMS"; fi
    if [ -s "$f" ] && [ -x "$f" ]; then ok "$p is a non-empty executable"; else bad "$p missing, empty or not executable"; fi
    # the version: the tag string is linked in, and the build info says how
    if grep -aqF "$T" "$f"; then ok "$p carries $T"; else bad "$p does not carry $T"; fi
    info=$(go version -m "$f" 2>&1)
    for w in "build	-trimpath=true" "build	CGO_ENABLED=0"; do
        if printf '%s\n' "$info" | grep -qF -- "$w"; then ok "$p build info: $w"; else bad "$p build info lacks: $w"; fi
    done
    # the OS and the architecture of the file are the ones in its name
    os=${p%_*}
    arch=${p#*_}
    if printf '%s\n' "$info" | grep -qE "build[[:space:]]GOOS=$os\$" && printf '%s\n' "$info" | grep -qE "build[[:space:]]GOARCH=$arch\$"; then ok "$p is GOOS=$os GOARCH=$arch"; else bad "$p GOOS/GOARCH do not match its name"; fi
done
# the native binary starts (rc is whatever its usage says; only a crash or a missing binary fails)
if [ "$(go env GOOS)_$(go env GOARCH)" = linux_amd64 ]; then
    "$O1/mangosim_linux_amd64" >/dev/null 2>&1 </dev/null
    rc=$?
    if [ "$rc" -lt 126 ]; then ok "the linux_amd64 binary runs (rc=$rc)"; else bad "the linux_amd64 binary did not run (rc=$rc)"; fi
fi

# ---- reproducible: a second run, another TMPDIR and cwd, same sums -----------
O2=$scratch/out2
mkdir -p "$scratch/tmp2" "$scratch/cwd2"
(cd "$scratch/cwd2" && TMPDIR=$scratch/tmp2 bash "$RB" -C "$F" "$T" "$O2" >"$scratch/run2.log" 2>&1)
rc=$?
if [ "$rc" -eq 0 ]; then ok "second build: rc=0"; else bad "second build: rc=$rc"; fi
if cmp -s "$O1/SHA256SUMS" "$O2/SHA256SUMS"; then ok "second run gives byte-identical SHA256SUMS"; else bad "second run's SHA256SUMS differs"; diff "$O1/SHA256SUMS" "$O2/SHA256SUMS" | head -8; fi

# ---- the caller's environment does not change the sums ------------------------------
# GOAMD64=v3 changes the amd64 code and a GOEXPERIMENT changes the toolchain's output; the script pins both.
OE=$scratch/outenv
GOAMD64=v3 GOEXPERIMENT=$ENVEXP bash "$RB" -C "$F" "$T" "$OE" >"$scratch/runenv.log" 2>&1
rc=$?
if [ "$rc" -eq 0 ]; then ok "build with GOAMD64=v3 GOEXPERIMENT=$ENVEXP exported: rc=0"; else bad "build with GOAMD64=v3 GOEXPERIMENT=$ENVEXP exported: rc=$rc"; sed 's/^/    /' "$scratch/runenv.log" | tail -5; fi
if cmp -s "$O1/SHA256SUMS" "$OE/SHA256SUMS"; then ok "exported GOAMD64 and GOEXPERIMENT leave the sums unchanged"; else bad "exported GOAMD64 and GOEXPERIMENT changed the sums"; diff "$O1/SHA256SUMS" "$OE/SHA256SUMS" | head -8; fi

# A `go env -w` file that sets GOEXPERIMENT: an exported empty GOEXPERIMENT does not override it (cmd/go
# reads empty as unset), so the script turns the file off (GOENV=off); the build gives the clean sums.
GE=$scratch/goenv
printf 'GOEXPERIMENT=%s\n' "$ENVEXP" >"$GE"
# control: the file is in effect for go itself when GOEXPERIMENT is exported empty
if [ "$(GOENV=$GE GOEXPERIMENT='' go env GOEXPERIMENT)" = "$ENVEXP" ]; then ok "control: the GOENV file sets GOEXPERIMENT=$ENVEXP"; else bad "control: the GOENV file does not set GOEXPERIMENT"; fi
OG=$scratch/outgoenv
GOENV=$GE bash "$RB" -C "$F" "$T" "$OG" >"$scratch/rungoenv.log" 2>&1
rc=$?
if [ "$rc" -eq 0 ] && cmp -s "$O1/SHA256SUMS" "$OG/SHA256SUMS"; then ok "a GOENV file with GOEXPERIMENT=$ENVEXP: rc=0, the clean sums"; else bad "a GOENV file with GOEXPERIMENT=$ENVEXP: rc=$rc or the sums differ"; sed 's/^/    /' "$scratch/rungoenv.log" | tail -5; fi
# An exported GOFIPS140 (the FIPS 140 module version) changes the binaries; the script pins it off.
OF=$scratch/outfips
GOFIPS140=v1.0.0 bash "$RB" -C "$F" "$T" "$OF" >"$scratch/runfips.log" 2>&1
rc=$?
if [ "$rc" -eq 0 ] && cmp -s "$O1/SHA256SUMS" "$OF/SHA256SUMS"; then ok "GOFIPS140=v1.0.0 exported: rc=0, the clean sums"; else bad "GOFIPS140=v1.0.0 exported: rc=$rc or the sums differ"; sed 's/^/    /' "$scratch/runfips.log" | tail -5; fi

# A go whose `go env` reports something other than the pin (here a wrapper; in life a newer cmd/go rule
# or a source of settings the script does not know): rc 2, a message naming the variable, nothing written.
WB=$scratch/wrapbin
mkdir -p "$WB"
# shellcheck disable=SC2016 # the wrapper's own $1, $2, $WRAP_VAR and $@ must stay literal
printf '#!/bin/sh\nif [ "$1" = env ] && [ "$2" = "$WRAP_VAR" ]; then echo wrapped; exit 0; fi\nexec %s "$@"\n' "$(command -v go)" >"$WB/go"
chmod +x "$WB/go"
if [ "$(PATH=$WB:$PATH command -v go)" = "$WB/go" ]; then
    for v in GOAMD64 GOARM64 GOEXPERIMENT GOFIPS140 GOTOOLCHAIN; do
        OW=$scratch/outwrap.$v
        msg=$(WRAP_VAR=$v PATH=$WB:$PATH bash "$RB" -C "$F" "$T" "$OW" 2>&1 >/dev/null)
        rc=$?
        if [ "$rc" -eq 2 ] && printf '%s\n' "$msg" | grep -qF "go env $v reports 'wrapped'"; then ok "go env reports $v=wrapped: rc=2, names $v"; else bad "go env reports $v=wrapped: rc=$rc stderr='${msg:0:80}'"; fi
        if [ -e "$OW" ]; then bad "go env reports $v=wrapped: $OW was created"; fi
    done
else
    bad "the wrapper go is not the one on PATH"
fi

# A go whose `go env` fails for one pinned variable (GOEXPERIMENT's pin is empty, so a dropped `|| die`
# would leave g empty and pass the pin check silently): rc 2, die's whole line, nothing written.
GB=$scratch/gowrapfail
mkdir -p "$GB"
# shellcheck disable=SC2016 # the wrapper's own $1, $2 and $WRAP_FAIL must stay literal
printf '#!/bin/sh\nif [ "$1" = env ] && [ "$2" = "$WRAP_FAIL" ]; then exit 1; fi\nexec %s "$@"\n' "$(command -v go)" >"$GB/go"
chmod +x "$GB/go"
if [ "$(PATH=$GB:$PATH command -v go)" = "$GB/go" ]; then
    for v in GOEXPERIMENT GOAMD64; do
        OF2=$scratch/outfail.$v
        msg=$(WRAP_FAIL=$v PATH=$GB:$PATH bash "$RB" -C "$F" "$T" "$OF2" 2>&1 >/dev/null)
        rc=$?
        if [ "$rc" -eq 2 ] && printf '%s\n' "$msg" | grep -qxF "release_build: go env $v failed"; then
            ok "go env $v fails: rc=2, the die line"
        else
            bad "go env $v fails: rc=$rc stderr='${msg:0:80}'"
        fi
        if printf '%s\n' "$msg" | grep -q 'wrote'; then bad "go env $v fails: reported 'wrote'"; else ok "go env $v fails: no 'wrote' line"; fi
        if [ -e "$OF2" ] && [ -n "$(ls -A "$OF2" 2>/dev/null)" ]; then bad "go env $v fails: left files in OUTDIR: $(ls -A "$OF2" | tr '\n' ' ')"; else ok "go env $v fails: OUTDIR is absent or empty"; fi
    done
else
    bad "the failing-env wrapper go is not the one on PATH"
fi

# ---- a tag as refs/tags/NAME or tags/NAME gives the version NAME ---------------------
for form in "refs/tags/$T" "tags/$T"; do
    OR=$scratch/outref.$(printf '%s' "$form" | tr / _)
    bash "$RB" -C "$F" "$form" "$OR" >"$scratch/runref.log" 2>&1
    rc=$?
    if [ "$rc" -eq 0 ] && grep -aqF "$T" "$OR/mangosim_linux_amd64" && ! grep -aqF "$SHA" "$OR/mangosim_linux_amd64"; then ok "REF $form: the version is $T, not the sha"; else bad "REF $form: rc=$rc, version is not $T"; fi
    if cmp -s "$O1/SHA256SUMS" "$OR/SHA256SUMS"; then ok "REF $form: same sums as $T"; else bad "REF $form: sums differ from $T"; fi
done

# ---- a revision expression is not a tag name: its version is the commit sha -------------
# rev-parse --verify accepts NAME^0, so a tag lookup that used it stamped the expression; show-ref
# --verify takes an exact ref name, so these REFs are plain commit-ish and get the full sha.
for form in "$T^0" "refs/tags/$T^0"; do
    OR=$scratch/outrev.$(printf '%s' "$form" | tr '/^' '__')
    bash "$RB" -C "$F" "$form" "$OR" >"$scratch/runrev.log" 2>&1
    rc=$?
    if [ "$rc" -eq 0 ] && grep -aqF "$SHA" "$OR/mangosim_linux_amd64" && ! grep -aqF "$T^0" "$OR/mangosim_linux_amd64"; then ok "REF $form: the version is the sha, not the revision expression"; else bad "REF $form: rc=$rc, version is not the sha"; fi
done

# ---- the monorepo layout (module in a subdirectory) and the default -C -----------------
# The same tree under $MD/ of a second repo, tagged $T there: the sums equal the root layout's, built
# by the copy of the script inside that repo, once with -C and once with no -C (from another cwd). The
# script reads its module's subdirectory from its own location, so the name is neutral here.
MD=mod
M=$scratch/mono
mkdir -p "$M/$MD"
cp -R "$F"/. "$M/$MD/"
rm -rf "$M/$MD/.git"
git -C "$M" init -q
git -C "$M" config user.email t@example.com
git -C "$M" config user.name t
echo monorepo >"$M/README"
git -C "$M" add -A
git -C "$M" commit -q -m mono
git -C "$M" tag "$T"
OM1=$scratch/outm1
bash "$M/$MD/scripts/release_build.sh" -C "$M" "$T" "$OM1" >"$scratch/runm1.log" 2>&1
rc=$?
if [ "$rc" -eq 0 ] && cmp -s "$O1/SHA256SUMS" "$OM1/SHA256SUMS"; then ok "monorepo layout with -C: rc=0, same sums as the root layout"; else bad "monorepo layout with -C: rc=$rc or sums differ"; sed 's/^/    /' "$scratch/runm1.log" | tail -5; fi
OM2=$scratch/outm2
(cd "$scratch/cwd2" && bash "$M/$MD/scripts/release_build.sh" "$T" "$OM2" >"$scratch/runm2.log" 2>&1)
rc=$?
if [ "$rc" -eq 0 ] && cmp -s "$O1/SHA256SUMS" "$OM2/SHA256SUMS"; then ok "monorepo layout, default -C: rc=0, same sums"; else bad "monorepo layout, default -C: rc=$rc or sums differ"; sed 's/^/    /' "$scratch/runm2.log" | tail -5; fi
# The export's layout (the module at the repo root, $F) with the default -C: the copy in $F finds its
# own repo and the root go.mod.
OX=$scratch/outx
(cd "$scratch/cwd2" && bash "$F/scripts/release_build.sh" "$T" "$OX" >"$scratch/runx.log" 2>&1)
rc=$?
if [ "$rc" -eq 0 ] && cmp -s "$O1/SHA256SUMS" "$OX/SHA256SUMS"; then ok "export layout (module at the repo root), default -C: rc=0, same sums"; else bad "export layout, default -C: rc=$rc or sums differ"; sed 's/^/    /' "$scratch/runx.log" | tail -5; fi
# A git-less copy of the module directory (a dispatch copy, an unpacked tarball), named $MD, run with -C
# at the monorepo checkout: with no git around the script, the module directory's own name is the
# subdirectory, and the sums equal the root layout's. GIT_CEILING_DIRECTORIES keeps git from finding a
# repository above the copy (TMPDIR may sit inside one).
NG=$scratch/nogit
mkdir -p "$NG/$MD"
tar -C "$M/$MD" -cf - . | tar -C "$NG/$MD" -xf -
if GIT_CEILING_DIRECTORIES=$NG git -C "$NG/$MD" rev-parse --git-dir >/dev/null 2>&1 || [ -e "$NG/$MD/.git" ]; then
    bad "control: the git-less copy $NG/$MD is inside a git repository"
else
    ok "control: the copy $NG/$MD has no git around it"
fi
ON=$scratch/outnogit
(cd "$scratch/cwd2" && GIT_CEILING_DIRECTORIES=$NG bash "$NG/$MD/scripts/release_build.sh" -C "$M" "$T" "$ON" >"$scratch/runn.log" 2>&1)
rc=$?
if [ "$rc" -eq 0 ] && cmp -s "$O1/SHA256SUMS" "$ON/SHA256SUMS"; then ok "a git-less copy named $MD with -C at the monorepo: rc=0, same sums as the root layout"; else bad "a git-less copy named $MD with -C at the monorepo: rc=$rc or sums differ"; sed 's/^/    /' "$scratch/runn.log" | tail -5; fi

# ---- an annotated tag gives its name; a commit gives its sha ------------------
O3=$scratch/out3
bash "$RB" -C "$F" "$A" "$O3" >"$scratch/run3.log" 2>&1
rc=$?
if [ "$rc" -eq 0 ] && grep -aqF "$A" "$O3/mangosim_linux_amd64"; then ok "annotated tag $A: its name is the version"; else bad "annotated tag $A: rc=$rc"; fi
if grep -aqF "$T" "$O3/mangosim_linux_amd64"; then bad "the build of $A carries the other tag $T"; else ok "the build of $A does not carry $T"; fi
if cmp -s "$O1/SHA256SUMS" "$O3/SHA256SUMS"; then bad "a different version gave the same sums"; else ok "a different version gives different sums"; fi
O4=$scratch/out4
bash "$RB" -C "$F" HEAD "$O4" >"$scratch/run4.log" 2>&1
rc=$?
if [ "$rc" -eq 0 ] && grep -aqF "$SHA" "$O4/mangosim_linux_amd64"; then ok "a commit: its full sha is the version"; else bad "a commit: rc=$rc"; fi

# ---- fail closed: a failed build, a failing hasher, no hasher, an empty or junk hasher ----------------------
# failed build: a darwin/arm64-only syntax error in a clone; rc 1, OUTDIR empty (the three earlier
# binaries are removed again), no SHA256SUMS, no "wrote" line.
B=$scratch/brokenfix
git clone -q "$F" "$B"
git -C "$B" config user.email t@example.com
git -C "$B" config user.name t
printf 'package main\n\nfunc broken( {\n' >"$B/cmd/mangosim/zz_darwin_arm64.go"
git -C "$B" add -A
git -C "$B" commit -q -m broken
OB=$scratch/outb
bash "$RB" -C "$B" HEAD "$OB" >"$scratch/runb.log" 2>&1
rc=$?
if [ "$rc" -eq 1 ]; then ok "a failed build: rc=1"; else bad "a failed build: rc=$rc"; fi
if grep -q 'build for darwin/arm64 failed' "$scratch/runb.log"; then ok "a failed build: names the target"; else bad "a failed build: no message naming darwin/arm64"; fi
if [ -d "$OB" ] && [ -z "$(ls -A "$OB")" ]; then ok "a failed build: OUTDIR is empty"; else bad "a failed build: OUTDIR is not empty: $(ls -A "$OB" 2>&1 | tr '\n' ' ')"; fi
if grep -q 'wrote' "$scratch/runb.log"; then bad "a failed build: reported 'wrote'"; else ok "a failed build: no 'wrote' line"; fi

# fake PATH: only the tools the script and go need, symlinked, so that the hasher is ours or absent
FB=$scratch/fakebin
mkdir -p "$FB"
for t in bash sh git go tar sort ls dirname mktemp rm mkdir cat grep sed tr env uname head tail cp mv wc pwd date basename readlink chmod find xargs gzip; do
    tp=$(command -v "$t" 2>/dev/null) && ln -sf "$tp" "$FB/$t"
done
GOROOT_REAL=$(go env GOROOT)
# hashrow DESC OUT MSG: run the build with PATH=$FB; expect rc 1, MSG on stderr, no "wrote" line, nothing left in OUT.
hashrow() {
    local desc=$1 o=$2 msg=$3 rc
    PATH=$FB GOROOT=$GOROOT_REAL bash "$RB" -C "$F" "$T" "$o" >"$scratch/runh.log" 2>&1
    rc=$?
    if [ "$rc" -eq 1 ]; then ok "$desc: rc=1"; else bad "$desc: rc=$rc"; sed 's/^/    /' "$scratch/runh.log" | tail -5; fi
    if grep -qF -- "$msg" "$scratch/runh.log"; then ok "$desc: says '$msg'"; else bad "$desc: no '$msg' message"; fi
    if grep -q 'wrote' "$scratch/runh.log"; then bad "$desc: reported 'wrote'"; else ok "$desc: no 'wrote' line"; fi
    if [ -n "$(ls -A "$o" 2>/dev/null)" ]; then bad "$desc: left files in OUTDIR: $(ls -A "$o" 2>&1 | tr '\n' ' ')"; else ok "$desc: OUTDIR is empty"; fi
}
printf '#!/bin/sh\nexit 1\n' >"$FB/sha256sum"
chmod +x "$FB/sha256sum"
hashrow "a failing sha256sum" "$scratch/outh1" "writing SHA256SUMS failed"
rm -f "$FB/sha256sum"
if PATH=$FB command -v sha256sum >/dev/null 2>&1 || PATH=$FB command -v shasum >/dev/null 2>&1; then
    bad "fake PATH still has a hasher"
else
    hashrow "no hasher" "$scratch/outh2" "neither sha256sum nor shasum found"
fi

# a hasher that exits 0 with no output, or with four junk lines, or with one good line four times:
# only the check on SHA256SUMS itself catches these (pipefail sees a success).
printf '#!/bin/sh\nexit 0\n' >"$FB/sha256sum"
chmod +x "$FB/sha256sum"
hashrow "a sha256sum that prints nothing" "$scratch/outh3" "does not have five lines"
printf '#!/bin/sh\nfor i in 1 2 3 4; do echo x; done\n' >"$FB/sha256sum"
hashrow "a sha256sum that prints four junk lines" "$scratch/outh4" "does not have five lines"
printf '#!/bin/sh\nfor i in 1 2 3 4; do echo "0000000000000000000000000000000000000000000000000000000000000000  mangosim_linux_amd64"; done\n' >"$FB/sha256sum"
hashrow "a sha256sum that prints one valid line four times" "$scratch/outh5" "does not have five lines"
# shellcheck disable=SC2016 # the fake hasher's own $f and $@ must stay literal
printf '#!/bin/sh\nfor f in "$@"; do echo "0000000000000000000000000000000000000000000000000000000000000000  ./$f"; done\n' >"$FB/sha256sum"
hashrow "a sha256sum that prefixes the names with ./" "$scratch/outh6" "does not have five lines"
# the boundaries of the line check: 63 and 65 hex digits; four good lines plus a junk line; four good
# lines plus a duplicate of one of them
Z64=0000000000000000000000000000000000000000000000000000000000000000
# shellcheck disable=SC2016 # as above
printf '#!/bin/sh\nfor f in "$@"; do echo "%s  $f"; done\n' "${Z64%?}" >"$FB/sha256sum"
hashrow "a sha256sum that prints 63 hex digits" "$scratch/outh7" "does not have five lines"
# shellcheck disable=SC2016 # as above
printf '#!/bin/sh\nfor f in "$@"; do echo "%s  $f"; done\n' "${Z64}0" >"$FB/sha256sum"
hashrow "a sha256sum that prints 65 hex digits" "$scratch/outh8" "does not have five lines"
# shellcheck disable=SC2016 # as above
printf '#!/bin/sh\nfor f in "$@"; do echo "%s  $f"; done\necho junk\n' "$Z64" >"$FB/sha256sum"
hashrow "a sha256sum that prints four good lines and a junk line" "$scratch/outh9" "does not have five lines"
# shellcheck disable=SC2016 # as above
printf '#!/bin/sh\nfor f in "$@"; do echo "%s  $f"; done\necho "%s  $1"\n' "$Z64" "$Z64" >"$FB/sha256sum"
hashrow "a sha256sum that prints four good lines and a duplicate" "$scratch/outh10" "does not have five lines"
rm -f "$FB/sha256sum"

# a tree without a LICENSE or without third_party/ is refused before any build: rc 1, empty OUTDIR
for gone in LICENSE third_party; do
    NL=$scratch/nolic_$gone
    git clone -q "$F" "$NL"
    git -C "$NL" config user.email t@example.com
    git -C "$NL" config user.name t
    git -C "$NL" rm -rq "$gone"
    git -C "$NL" commit -q -m "no $gone"
    bash "$RB" -C "$NL" HEAD "$scratch/outnl_$gone" >"$scratch/runnl.log" 2>&1
    rc=$?
    if [ "$rc" -eq 1 ] && grep -q "has no $gone" "$scratch/runnl.log" && [ -z "$(ls -A "$scratch/outnl_$gone")" ]; then ok "no $gone: rc=1, says so, OUTDIR is empty"; else bad "no $gone: rc=$rc or no message or OUTDIR not empty"; fi
done

# ---- malformed arguments: rc 2, a message, nothing written ---------------------
X=$scratch/never
refuse "no arguments" "$X" bash "$RB"
refuse "one argument" "$X" bash "$RB" -C "$F" "$T"
refuse "three arguments" "$X" bash "$RB" -C "$F" "$T" "$X" extra
refuse "unknown flag" "$X" bash "$RB" -x -C "$F" "$T" "$X"
refuse "-C without a value" "$X" bash "$RB" -C
refuse "-C twice" "$X" bash "$RB" -C "$F" -C "$F" "$T" "$X"
refuse "empty ref" "$X" bash "$RB" -C "$F" "" "$X"
refuse "ref that looks like a flag" "$X" bash "$RB" -C "$F" -v0 "$X"
refuse "ref with a space inside" "$X" bash "$RB" -C "$F" "v0.0.0 -fixture" "$X"
refuse "ref with a trailing space" "$X" bash "$RB" -C "$F" "$T " "$X"
refuse "ref with a CR (CRLF)" "$X" bash "$RB" -C "$F" "$T"$'\r' "$X"
refuse "ref with a trailing comment" "$X" bash "$RB" -C "$F" "$T # c" "$X"
refuse "ref with a trailing #" "$X" bash "$RB" -C "$F" "$T#c" "$X"
refuse "ref with a quote" "$X" bash "$RB" -C "$F" "$T\"" "$X"
refuse "two refs in one word" "$X" bash "$RB" -C "$F" "$T $A" "$X"
refuse "prefix of a tag" "$X" bash "$RB" -C "$F" "${T%?}" "$X"
refuse "extension of a tag" "$X" bash "$RB" -C "$F" "${T}2" "$X"
refuse "unknown tag" "$X" bash "$RB" -C "$F" v9.9.9 "$X"
refuse "-C is not a repository" "$X" bash "$RB" -C "$scratch" "$T" "$X"
refuse "-C is a file" "$X" bash "$RB" -C "$F/go.mod" "$T" "$X"
refuse "-C does not exist" "$X" bash "$RB" -C "$scratch/nope" "$T" "$X"
refuse "empty outdir argument" "$X" bash "$RB" -C "$F" "$T" ""
: >"$scratch/afile"
refuse "outdir is a file" "$scratch/afile/SHA256SUMS" bash "$RB" -C "$F" "$T" "$scratch/afile"
mkdir "$scratch/full"
: >"$scratch/full/keep"
refuse "outdir is a non-empty directory" "$scratch/full/mangosim_linux_amd64" bash "$RB" -C "$F" "$T" "$scratch/full"
if [ -e "$scratch/full/keep" ] && [ "$(LC_ALL=C ls -A "$scratch/full" | wc -l)" = 1 ]; then ok "the non-empty outdir is untouched"; else bad "the non-empty outdir was changed"; fi
refuse "outdir parent does not exist" "$scratch/no" bash "$RB" -C "$F" "$T" "$scratch/no/such/out"
# a commit without a go.mod is refused before any build
git -C "$F" checkout -q --orphan nomod
git -C "$F" rm -rq --cached . >/dev/null
echo x >"$F/x.txt"
git -C "$F" add x.txt
git -C "$F" commit -q -m nomod
refuse "ref without a go.mod" "$X" bash "$RB" -C "$F" nomod "$X"

if [ "$fails" -eq 0 ]; then
    echo "release_build_test: OK"
    exit 0
fi
echo "release_build_test: FAILED ($fails)"
exit 1
