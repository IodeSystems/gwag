#!/bin/sh
# make tag VERSION=vX.Y.Z-rc.N | vX.Y.Z: tag HEAD on its release branch,
# only once ci.yml has passed on it (RELEASE.md "Branches").
#
#   - HEAD is the branch vMAJOR.MINOR.x of the version (v2.15.0-rc.1 and
#     v2.15.0 on v2.15.x), pushed: HEAD is on origin/vMAJOR.MINOR.x; the
#     tree is clean; the tag does not exist yet; CHANGELOG.md has the
#     section "## vX.Y.Z — ".
#   - vX.Y.Z-rc.N: a release candidate. release.yml drafts it as a GitHub
#     prerelease (never latest; the image gets no latest tag); the Go
#     proxy serves it, and `go get @latest` skips it (a semver
#     prerelease). Refused once vX.Y.Z exists.
#   - vX.Y.Z: the final, on the commit an rc of the same version already
#     carries (the tested commit; nothing else is tagged final). After the
#     tag, main is fast-forwarded to it when it is the newest final (git
#     push origin SHA:main, refused if not a fast-forward); a patch to an
#     older line leaves main where it is.
#   - ci.yml passed on the commit: waits for a run still going, refuses a
#     failed one.
# Then pushes the tag and starts release.yml, which builds the draft from
# this commit (it checks ci again and runs no tests of its own). Signing and
# publishing are make release's.
#
# DRY_RUN=1 checks everything and prints the pushes, the tag and the
# workflow start instead of doing them; with DRY_RUN=1 only, CI_STATUS=
# success|failed|running|none stands in for ci.yml's runs
# (tools/tag-release-test.sh; never honoured outside a dry run).
set -eu
v=${1:?usage: tools/tag-release.sh vX.Y.Z-rc.N | vX.Y.Z}
dry=${DRY_RUN:-}
run() {
	if [ -n "$dry" ]; then echo "dry run: $*"; else "$@"; fi
}

if echo "$v" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+-rc\.[1-9][0-9]*$'; then
	kind=rc
	final=${v%-rc.*}
elif echo "$v" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$'; then
	kind=final
	final=$v
else
	echo "not vX.Y.Z-rc.N or vX.Y.Z: $v" >&2; exit 1
fi
branch=$(echo "$final" | sed 's/^\(v[0-9]*\.[0-9]*\)\.[0-9]*$/\1.x/')

[ -z "$(git status --porcelain --untracked-files=no)" ] || { echo "the tree has changes: commit or stash them" >&2; exit 1; }
cur=$(git symbolic-ref -q --short HEAD || echo "(detached)")
[ "$cur" = "$branch" ] || { echo "$v is tagged on $branch, and HEAD is on $cur (git checkout $branch)" >&2; exit 1; }
git fetch -q --tags origin
sha=$(git rev-parse HEAD)
git rev-parse -q --verify "refs/remotes/origin/$branch" >/dev/null || { echo "origin has no $branch: push it first (make rc-branch VERSION=${branch%.x})" >&2; exit 1; }
git merge-base --is-ancestor "$sha" "origin/$branch" || { echo "$sha is not on origin/$branch: push it first" >&2; exit 1; }
if git rev-parse -q --verify "refs/tags/$v" >/dev/null; then echo "$v exists already" >&2; exit 1; fi
grep -qF "## $final — " CHANGELOG.md || { echo "CHANGELOG.md has no \"## $final — \" section: cut it on $branch first (docs(release): cut $final)" >&2; exit 1; }
if [ "$kind" = rc ]; then
	if git rev-parse -q --verify "refs/tags/$final" >/dev/null; then echo "$final is released already: an rc of it is too late (the next patch's rc instead)" >&2; exit 1; fi
else
	rc=$(git tag --points-at "$sha" | grep -E "^$(echo "$final" | sed 's/\./\\./g')-rc\.[0-9]+\$" | sort -V | tail -n1 || true)
	[ -n "$rc" ] || { echo "$sha carries no rc of $final: tag $final-rc.N here first, and tag $final only on the rc that held up" >&2; exit 1; }
	echo "$final goes on $rc's commit $sha"
fi

if [ -n "$dry" ] && [ -n "${CI_STATUS:-}" ]; then
	ci() { echo "$CI_STATUS"; }
else
	repo=$(gh repo view --json nameWithOwner --jq .nameWithOwner)
	ci() {
		gh api "repos/$repo/actions/workflows/ci.yml/runs?head_sha=$sha" --jq '[.workflow_runs[] | {status, conclusion}] | (map(select(.conclusion == "success")) | length) as $ok | (map(select(.status != "completed")) | length) as $going | if $ok > 0 then "success" elif $going > 0 then "running" elif length > 0 then "failed" else "none" end'
	}
fi
echo "waiting for ci.yml on $sha…"
while :; do
	st=$(ci)
	case $st in
	success) break ;;
	failed) echo "ci.yml failed on $sha: fix on $branch, push, and tag the commit it passes on" >&2; exit 1 ;;
	none) echo "ci.yml has no run on $sha (was $branch pushed?)" >&2; exit 1 ;;
	esac
	[ -z "$dry" ] || { echo "dry run: ci.yml is $st on $sha" >&2; exit 1; }
	sleep 20
done
echo "ci.yml passed on $sha"

# main is the latest release: it moves to a final tag only, and only when
# that is the newest final (a patch to an older line does not move it).
ffmain=
if [ "$kind" = final ]; then
	newest=$( (git tag -l 'v*' | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' || true; echo "$final") | sort -V | tail -n1)
	if [ "$newest" = "$final" ]; then
		git merge-base --is-ancestor origin/main "$sha" || { echo "main cannot fast-forward to $sha (origin/main is not its ancestor): nothing tagged" >&2; exit 1; }
		ffmain=1
	else
		echo "$final is a patch to an older line ($newest is newer): main stays"
	fi
fi

# Annotated: git describe and the Go proxy expect the metadata.
run git tag -a "$v" -m "gwag $v" "$sha"
run git push origin "refs/tags/$v"
if [ -n "$ffmain" ]; then
	# No --force: the push itself refuses a non-fast-forward too.
	run git push origin "$sha:refs/heads/main"
	echo "main is at $v ($sha)"
fi
# --ref: a dispatched workflow runs the file on the ref it is started from;
# the default is main, the last release's release.yml.
run gh workflow run release.yml --ref "$branch" -f version="$v"
echo "tagged $v at $sha; release.yml is building the draft (gh run list --workflow release.yml); then make release VERSION=$v"
