#!/usr/bin/env bash
# build.sh: build the docs site (escoza.com/mangosim/) from the repo's Markdown.
#   site/build.sh [OUT]     OUT defaults to site/out; the result is OUT/mangosim/, OUT/_redirects and
#   the home page (site/root/ copied into OUT/).
# Steps: fetch Hugo extended and FlexSearch (each checked against the sha256 below) and Hextra (a
# git clone of the pinned tag, checked against the commit below) into a tool cache; run gen.py to
# write the content tree; run `hugo --minify`; check the output with `gen.py --check-built`.
# Nothing third-party is committed: the tools live in SITE_WORK (default site/.work, git-ignored),
# and Hextra's licence stays in its own clone. Linux amd64 or arm64; needs curl, git, python3, tar.
# In a copy with no git, SITE_PATHS (the export listing), SITE_LASTMOD (gen.py --lastmod lines) and
# SITE_COMMIT stand in for what the checkout gives. rc 0 only when every step passed.
set -euo pipefail

HUGO_VERSION=0.169.0 # not 0.170: 0.170 dropped the extended edition that Hextra asks for
HUGO_SHA256_amd64=c41672a0725d307758a132bc94a962e59760eb33f9ba08c991b81f9881d6fa7d
HUGO_SHA256_arm64=5b190e5d2836c09efe25cc6249f70bde8a6c5331ef412a4c9137e9d5de89a515
HEXTRA_TAG=v0.13.0
HEXTRA_COMMIT=adf732f8d97cb8e149d4aba232a449d41cd9e38c
FLEXSEARCH_VERSION=0.8.143 # the version Hextra v0.13.0 loads by default
FLEXSEARCH_SHA256=433e941a8a573ebb9931fc16fc75266ab6b93f569ac2fb4f3dc66882e0416f4c

site=$(cd -- "$(dirname -- "$0")" && pwd)
root=$(dirname -- "$site")
out=${1:-$site/out}
work=${SITE_WORK:-$site/.work}
mkdir -p "$work/tools"
out=$(mkdir -p "$out" && cd -- "$out" && pwd)

die() { echo "build: $*" >&2; exit 1; }
sha_ok() { [ "$(sha256sum "$1" | cut -d' ' -f1)" = "$2" ] || die "sha256 of $1 is not $2"; }

case $(uname -m) in
x86_64) arch=amd64 hugo_sha=$HUGO_SHA256_amd64 ;;
aarch64 | arm64) arch=arm64 hugo_sha=$HUGO_SHA256_arm64 ;;
*) die "unsupported machine $(uname -m)" ;;
esac

hugo_tgz=$work/tools/hugo_extended_${HUGO_VERSION}_linux-$arch.tar.gz
hugo=$work/tools/hugo-$HUGO_VERSION/hugo
if [ ! -x "$hugo" ]; then
	curl -sSfL -o "$hugo_tgz" \
		"https://github.com/gohugoio/hugo/releases/download/v$HUGO_VERSION/hugo_extended_${HUGO_VERSION}_linux-$arch.tar.gz"
	sha_ok "$hugo_tgz" "$hugo_sha"
	mkdir -p "$(dirname "$hugo")"
	tar -xzf "$hugo_tgz" -C "$(dirname "$hugo")" hugo
fi
"$hugo" version | grep -q "v$HUGO_VERSION.*extended" || die "$hugo is not Hugo extended v$HUGO_VERSION"

themes=$work/tools/themes-$HEXTRA_TAG
if [ ! -d "$themes/hextra" ]; then
	rm -rf "$themes"
	git -c advice.detachedHead=false clone -q --depth 1 --branch "$HEXTRA_TAG" \
		https://github.com/imfing/hextra "$themes/hextra"
fi
[ "$(git -C "$themes/hextra" rev-parse HEAD)" = "$HEXTRA_COMMIT" ] || die "Hextra $HEXTRA_TAG is not commit $HEXTRA_COMMIT"

flex=$work/tools/flexsearch-$FLEXSEARCH_VERSION.bundle.min.js
[ -f "$flex" ] || curl -sSfL -o "$flex" \
	"https://cdn.jsdelivr.net/npm/flexsearch@$FLEXSEARCH_VERSION/dist/flexsearch.bundle.min.js"
sha_ok "$flex" "$FLEXSEARCH_SHA256"

# The paths the published repository has: the export listing in the private tree, git's in the
# public one. A link to anything else is dead on GitHub, so gen.py fails it.
# The footer links the public commit the site was built from. Only a checkout of the public repo
# knows it; a private checkout or a copy with no git takes it from SITE_COMMIT (the exported
# commit), and with none the footer names no commit. A private commit id never reaches the site.
paths=$work/paths.txt lastmod=$work/lastmod.tsv commit=${SITE_COMMIT:-}
: >"$lastmod"
if git -C "$root" rev-parse --git-dir >/dev/null 2>&1; then
	if [ -x "$root/scripts/export.sh" ]; then
		"$root/scripts/export.sh" --list >"$paths" || die "scripts/export.sh --list failed"
	else
		git -C "$root" ls-files >"$paths"
	fi
	[ -x "$root/scripts/export.sh" ] || commit=$(git -C "$root" rev-parse HEAD)
	awk -F'\t' '!/^#/ && NF == 4 && $1 != "-" { print $1 }' "$site/nav.tsv" | while read -r f; do
		printf '%s\t%s\n' "$f" "$(git -C "$root" log -1 --format=%cs -- "$f")"
	done >"$lastmod"
elif [ -n "${SITE_PATHS:-}" ]; then
	# A copy with no git (a build box): the caller ships what the checkout would have computed.
	cp -- "$SITE_PATHS" "$paths"
	[ -z "${SITE_LASTMOD:-}" ] || cp -- "$SITE_LASTMOD" "$lastmod"
else
	echo "build: no git checkout and no SITE_PATHS: links are checked against the file system" >&2
	paths=
fi

[ -z "$commit" ] || [[ $commit =~ ^[0-9a-f]{40}$ ]] || die "SITE_COMMIT is not a full commit id: $commit"
# The footer's "latest release" is the newest released section of CHANGELOG.md, never a value kept by hand.
release=$(python3 "$site/gen.py" --latest-release "$root/CHANGELOG.md") || die "no release in $root/CHANGELOG.md"

src=$work/src
rm -rf "$src"
mkdir -p "$src/assets/lib"
cp -R "$site/hugo.yaml" "$site/layouts" "$site/assets" "$site/static" "$src/"
cp "$flex" "$src/assets/lib/flexsearch.bundle.min.js"
python3 "$site/gen.py" --root "$root" --out "$src" --lastmod "$lastmod" ${paths:+--paths "$paths"}

rm -rf "$out/mangosim"
HUGO_PARAMS_COMMIT=$commit HUGO_PARAMS_RELEASE=$release "$hugo" --source "$src" --themesDir "$themes" --minify --quiet \
	--destination "$out/mangosim"
cp -R "$site/root/." "$out/"
cp "$site/redirects" "$out/_redirects" # after site/root/, so a _redirects there never wins
for f in index.html _redirects mangosim/index.html; do
	[ -s "$out/$f" ] || die "build output has no $f"
done
python3 "$site/gen.py" --check-built "$out/mangosim"
# Every commit link names exactly the commit above, and there is none when it is unknown.
bad=$(grep -rhoE 'mangosim/commit/[^"> ]*' "$out/mangosim" --include='*.html' | sort -u |
	grep -vxF "mangosim/commit/${commit:-none}" || true)
[ -z "$bad" ] || die "footer commit link is not the public commit: $(echo "$bad" | head -1)"
# Every release link names exactly the changelog's newest release.
rels=$(grep -rhoE 'mangosim/releases/tag/[^"> ]*' "$out/mangosim" --include='*.html' | sort -u)
[ "$rels" = "mangosim/releases/tag/$release" ] || die "footer release links are not $release: $(echo "$rels" | head -2 | tr '\n' ' ')"
echo "build: OK $(find "$out/mangosim" -name '*.html' | wc -l) HTML files in $out/mangosim (commit ${commit:-none}, release $release)"
