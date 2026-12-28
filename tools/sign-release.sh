#!/usr/bin/env bash
# Sign and publish a release that release.yml drafted (make release).
#
#   make release VERSION=vX.Y.Z | vX.Y.Z-rc.N      (YES=1: publish without asking)
#
# 1. The release must be a draft (install.sh reads releases/latest, which
#    skips drafts and prereleases).
# 2. Its checksums.txt and archives are downloaded and checked: checksums.txt
#    names exactly the draft's gwag_*.tar.gz, each with its sha256.
# 3. checksums.txt is signed "gwag <version> checksums" (tools/opsign.sh:
#    websign, so Carl approves in his browser, 1Password filling the key),
#    and the signature checked with the tag's release/minisign.pub and its
#    trusted comment. A draft whose checksums.txt.minisig already verifies is
#    not signed again.
# 4. After a yes, the signature is uploaded and the draft published: an rc
#    as a prerelease (never latest), the newest final as latest, a patch to
#    an older line as neither.
#
# Needs gh, git, minisign (to verify) and what tools/opsign.sh needs.
# RELEASE.md "Signing".
set -euo pipefail

version=${1:-}
echo "$version" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-rc\.[1-9][0-9]*)?$' || { echo "usage: make release VERSION=vX.Y.Z|vX.Y.Z-rc.N" >&2; exit 2; }

repo=${GWAG_REPO:-iodesystems/gwag}
for c in gh git minisign sha256sum; do command -v "$c" >/dev/null || { echo "release: $c is not installed" >&2; exit 1; }; done
cd "$(git rev-parse --show-toplevel)"
here=$(pwd)

draft=$(gh release view "$version" -R "$repo" --json isDraft -q .isDraft)
[ "$draft" = true ] || { echo "release: $version is not a draft release (published already, or release.yml has not drafted it)" >&2; exit 1; }

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
git fetch -q origin "refs/tags/$version:refs/tags/$version" 2>/dev/null || true
git show "$version:release/minisign.pub" >"$work/minisign.pub"
if grep -q PLACEHOLDER "$work/minisign.pub"; then
	echo "release: $version's release/minisign.pub is the placeholder (RELEASE.md \"Signing\": the key's first setup)" >&2; exit 1
fi
comment="gwag $version checksums"

echo "downloading the draft's assets…"
gh release download "$version" -R "$repo" -D "$work/a" --pattern 'checksums.txt' --pattern 'gwag_*.tar.gz'
"$here/tools/checksums-check.sh" "$work/a"

verify() {
	local out
	out=$(minisign -V -p "$work/minisign.pub" -m "$work/a/checksums.txt" -x "$work/a/checksums.txt.minisig") || return 1
	grep -qxF "Trusted comment: $comment" <<<"$out" || { echo "release: the signature's trusted comment is not \"$comment\"" >&2; return 1; }
}
if gh release download "$version" -R "$repo" -D "$work/a" --pattern 'checksums.txt.minisig' 2>/dev/null && verify >/dev/null 2>&1; then
	echo "the draft is signed already; the signature verifies with the tag's release/minisign.pub"
else
	rm -f "$work/a/checksums.txt.minisig"
	"$here/tools/opsign.sh" "$work/a/checksums.txt" "$comment"
fi
verify
echo "signed \"$comment\"; the signature verifies with the tag's release/minisign.pub"

git fetch -q --tags origin
newest=$( (git tag -l 'v*' | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' || true; echo "${version%-rc.*}") | sort -V | tail -n1)
case "$version" in
*-rc.*) latest=(--prerelease --latest=false); as="a prerelease (not latest)" ;;
"$newest") latest=(--prerelease=false --latest); as="the latest release" ;;
*) latest=(--prerelease=false --latest=false); as="a release, not latest ($newest is newer)" ;;
esac
echo "$version is published as $as"

if [ "${YES:-}" != 1 ]; then
	[ -t 0 ] || { echo "no terminal to ask on: set YES=1 to publish without asking" >&2; exit 1; }
	read -r -p "publish gwag $version? [y/N] " ok
	case "$ok" in y|Y|yes) ;; *) echo "not published: the draft is as it was"; exit 1 ;; esac
fi
gh release upload "$version" -R "$repo" --clobber "$work/a/checksums.txt.minisig"
gh release edit "$version" -R "$repo" --draft=false "${latest[@]}"
echo "published https://github.com/$repo/releases/tag/$version"
