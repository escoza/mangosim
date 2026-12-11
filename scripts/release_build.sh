#!/usr/bin/env bash
# release_build.sh - build the release binaries for one git tag or commit (release-prep item E7).
#
# Usage: release_build.sh [-C REPO] REF OUTDIR
#   REF     a tag (its name becomes the version; refs/tags/NAME and tags/NAME give NAME) or any
#           commit-ish (the full sha becomes the version; a revision expression such as NAME^0 is a
#           commit-ish, not a tag name, so it gives the sha)
#   OUTDIR  a directory that does not exist, or is empty; its parent must exist
#   -C REPO the git repository holding REF (default: the one this script is in)
# Writes OUTDIR/mangosim_<os>_<arch> for linux and darwin on amd64 and arm64, OUTDIR/mangosim_licenses.tar.gz
# and OUTDIR/SHA256SUMS (`sha256sum -c` format, bare names, sorted, one line per file). The archive holds
# the licence texts of the files compiled into the binaries, under mangosim_licenses/: LICENSE, NOTICE
# if the tree has one, and everything under third_party/ (sorted names, fixed mtime and owner, gzip -n,
# so the same REF gives the same archive; GNU tar is needed). The sources are `git archive` of REF in a
# temp dir, so the working tree, its dirt and the checkout path do not matter. Flags, as the Dockerfile and the
# gates build: CGO_ENABLED=0 -trimpath -buildvcs=false, and the version linked the way the Dockerfile
# does it, -ldflags "-X <module>/host.BuildRev=<version>" (host.HostVersion reads BuildRev first, the
# host identity in every trace header). The same REF gives byte-identical sums with the same Go
# toolchain, on any checkout path and TMPDIR, whatever GOAMD64, GOARM64, GOEXPERIMENT, GOFIPS140 or
# GOTOOLCHAIN the caller has exported and whatever a `go env -w` file sets: the script pins them and
# turns the go env file off (below), then refuses to build unless `go env` reports the pinned values.
# Exit: 0 built; 2 bad arguments, an unusable repo, REF or OUTDIR, or a `go env` value that differs
# from the pin (nothing written); 1 a build or
# the licence archive or the checksum step failed, the tree has no LICENSE or third_party/, or neither
# sha256sum nor shasum exists (no binary, archive or SHA256SUMS is left).
set -u
set -o pipefail

# The build environment, pinned so that the same REF and Go give the same sums whatever the caller
# exported: the baseline instruction levels, no experiments, no FIPS 140 module, and the local Go
# (never a downloaded one). GOENV=off: cmd/go reads an empty GOEXPERIMENT as unset and falls back to
# the `go env -w` file, so the file is turned off. The values are checked against `go env` below.
PIN="GOAMD64=v1 GOARM64=v8.0 GOEXPERIMENT= GOFIPS140=off GOTOOLCHAIN=local"
export GOAMD64=v1 GOARM64=v8.0 GOEXPERIMENT='' GOFIPS140=off GOTOOLCHAIN=local GOENV=off

# What step 18 (the rename) changes: CMD, and BIN if the binary's name changes.
CMD=./cmd/mangosim
BIN=mangosim
LICENSES=mangosim_licenses.tar.gz
PLATFORMS="linux/amd64 linux/arm64 darwin/amd64 darwin/arm64"

die() {
    echo "release_build: $*" >&2
    exit 2
}

repo=""
while [ $# -gt 0 ]; do
    case $1 in
    -C)
        [ $# -ge 2 ] || die "-C needs a directory"
        [ -z "$repo" ] || die "-C given twice"
        repo=$2
        shift 2
        ;;
    -*) die "unknown flag $1 (usage: release_build.sh [-C REPO] REF OUTDIR)" ;;
    *) break ;;
    esac
done
[ $# -eq 2 ] || die "need REF and OUTDIR (usage: release_build.sh [-C REPO] REF OUTDIR)"
ref=$1
out=$2

# REF goes into a linker flag and a file name: allow-list its characters, and never a leading '-'.
[ -n "$ref" ] || die "REF is empty"
case $ref in
-*) die "REF '$ref' starts with '-'" ;;
*[!A-Za-z0-9._/+~^-]*) die "REF has a character outside A-Za-z0-9._/+~^-" ;;
esac
[ -n "$out" ] || die "OUTDIR is empty"
command -v git >/dev/null 2>&1 || die "git not found"
command -v go >/dev/null 2>&1 || die "go not found"
# What go itself reports must be the pin; any other source of a value (a newer cmd/go rule, a wrapper)
# is a refusal, not a silent change of the sums.
for kv in $PIN; do
    k=${kv%%=*}
    w=${kv#*=}
    g=$(go env "$k") || die "go env $k failed"
    [ "$g" = "$w" ] || die "go env $k reports '$g', not the pinned '$w'"
done

if [ -z "$repo" ]; then
    repo=$(git -C "$(dirname -- "$0")" rev-parse --show-toplevel 2>/dev/null) || die "this script is not inside a git repository; pass -C REPO"
fi
[ -d "$repo" ] || die "-C $repo is not a directory"
git -C "$repo" rev-parse --git-dir >/dev/null 2>&1 || die "$repo is not a git repository"

# The version: a tag's name, else the commit's full sha.
commit=$(git -C "$repo" rev-parse -q --verify "$ref^{commit}") || die "REF '$ref' is not a commit or tag in $repo"
# A tag may be given as NAME, refs/tags/NAME or tags/NAME; its version is NAME.
case $ref in
refs/tags/*) tagname=${ref#refs/tags/} ;;
tags/*) tagname=${ref#tags/} ;;
*) tagname=$ref ;;
esac
# show-ref --verify takes an exact ref name, never a revision expression, so REF v1^0 (or
# refs/tags/v1^0) is not a tag here and gets the commit's sha.
if git -C "$repo" show-ref --verify -q "refs/tags/$ref" >/dev/null; then
    version=$ref
elif git -C "$repo" show-ref --verify -q "refs/tags/$tagname" >/dev/null; then
    version=$tagname
else
    version=$commit
fi

# The module directory: the repo root (the export's layout), else the subdirectory this script's own
# module sits in within its checkout, read from the script's location, never spelled (git's
# --show-prefix; with no git around the script, as in a bare copy of the module directory, the module directory's name).
selfmod=$(cd -- "$(dirname -- "$0")/.." && pwd) || die "cannot find this script's module directory"
if selfpfx=$(git -C "$selfmod" rev-parse --show-prefix 2>/dev/null); then
    selfpfx=${selfpfx%/}
else
    selfpfx=${selfmod##*/}
fi
if git -C "$repo" cat-file -e "$commit:go.mod" 2>/dev/null; then
    moddir=.
elif [ -n "$selfpfx" ] && git -C "$repo" cat-file -e "$commit:$selfpfx/go.mod" 2>/dev/null; then
    moddir=$selfpfx
else
    die "REF '$ref' has no go.mod at the root${selfpfx:+ or in $selfpfx/}"
fi

# OUTDIR: absent (its parent exists) or an empty directory; never a file, never anything non-empty.
if [ -e "$out" ] || [ -L "$out" ]; then
    [ -d "$out" ] || die "OUTDIR $out exists and is not a directory"
    [ -z "$(ls -A -- "$out")" ] || die "OUTDIR $out is not empty"
else
    [ -d "$(dirname -- "$out")" ] || die "the parent of OUTDIR $out does not exist"
fi

tmp=$(mktemp -d "${TMPDIR:-/tmp}"/release_build.XXXXXX) || die "cannot make a temp dir"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$out" || die "cannot create $out"
out=$(cd -- "$out" && pwd)

archpath=()
[ "$moddir" = . ] || archpath=("$moddir")
git -C "$repo" archive --format=tar "$commit" "${archpath[@]}" | tar -x -C "$tmp" || {
    echo "release_build: git archive of $commit failed" >&2
    exit 1
}
src=$tmp/$moddir
modpath=$(cd -- "$src" && GOFLAGS=-mod=readonly GOWORK=off go list -m 2>/dev/null) || {
    echo "release_build: go list -m failed in the archived $moddir" >&2
    exit 1
}

fail() {
    echo "release_build: $*" >&2
    for p in $PLATFORMS; do rm -f -- "$out/${BIN}_${p%/*}_${p#*/}"; done
    rm -f -- "$out/${LICENSES}" "$out/SHA256SUMS"
    exit 1
}

# The licence bundle, from the same archived tree as the binaries: the licence texts of the upstream
# files compiled into them. Fixed order, mtime, owner, group and mode, and gzip -n (no name, no time),
# so the bytes depend only on REF and the gzip in use. Needs GNU tar (--mtime, --owner, --mode and --files-from=- are GNU's).
if tar --version 2>/dev/null | grep -q 'GNU tar'; then
    tarbin=tar
elif command -v gtar >/dev/null 2>&1; then
    tarbin=gtar
else
    fail "GNU tar not found (tar --version does not say GNU tar, and there is no gtar)"
fi
[ -f "$src/LICENSE" ] || fail "REF '$ref' has no LICENSE"
[ -d "$src/third_party" ] || fail "REF '$ref' has no third_party/"
stage=$tmp/stage
mkdir -p "$stage/${LICENSES%.tar.gz}" || fail "cannot make the licence staging directory"
cp -- "$src/LICENSE" "$stage/${LICENSES%.tar.gz}/" || fail "copying LICENSE failed"
if [ -f "$src/NOTICE" ]; then
    cp -- "$src/NOTICE" "$stage/${LICENSES%.tar.gz}/" || fail "copying NOTICE failed"
fi
cp -R -- "$src/third_party" "$stage/${LICENSES%.tar.gz}/third_party" || fail "copying third_party/ failed"
(cd -- "$stage" && find "${LICENSES%.tar.gz}" -type f | LC_ALL=C sort |
    "$tarbin" --create --no-recursion --files-from=- --format=gnu --mtime=@0 --owner=0 --group=0 \
        --numeric-owner --mode='u=rw,go=r' | gzip -n -9 >"$out/$LICENSES") || fail "writing $LICENSES failed"

for p in $PLATFORMS; do
    os=${p%/*}
    arch=${p#*/}
    echo "release_build: $os/$arch $version" >&2
    (cd -- "$src" && CGO_ENABLED=0 GOOS=$os GOARCH=$arch GOFLAGS=-mod=readonly GOWORK=off \
        go build -trimpath -buildvcs=false -ldflags "-X $modpath/host.BuildRev=$version" \
        -o "$out/${BIN}_${os}_${arch}" "$CMD") || fail "build for $os/$arch failed"
done

if command -v sha256sum >/dev/null 2>&1; then
    hasher=(sha256sum)
elif command -v shasum >/dev/null 2>&1; then
    hasher=(shasum -a 256)
else
    fail "neither sha256sum nor shasum found"
fi
# pipefail: a failing hasher fails the whole pipeline, whatever sort says.
(cd -- "$out" && "${hasher[@]}" "${BIN}"_* | LC_ALL=C sort -k2 >SHA256SUMS) || fail "writing SHA256SUMS failed"
# Five well-formed lines, one per binary and one for the licence archive: "<64 hex>  <name>". Anything
# else (a hasher that printed nothing, too little, junk or one line five times) fails closed.
nok=0
for name in $(for p in $PLATFORMS; do echo "${BIN}_${p%/*}_${p#*/}"; done) "$LICENSES"; do
    [ "$(grep -cE "^[0-9a-f]{64}  $name\$" "$out/SHA256SUMS")" -eq 1 ] && nok=$((nok + 1))
done
if [ "$nok" -ne 5 ] || [ "$(grep -c . "$out/SHA256SUMS")" -ne 5 ]; then
    fail "SHA256SUMS does not have five lines, one well-formed line per binary and one for $LICENSES"
fi
echo "release_build: wrote $out/SHA256SUMS" >&2
