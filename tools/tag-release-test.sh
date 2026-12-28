#!/usr/bin/env bash
# The checks of tools/tag-release.sh (make tag) and tools/rc-branch.sh
# (make rc-branch), in a throwaway repository with a bare origin, under
# DRY_RUN=1: nothing is tagged, pushed or started, and ci.yml's answer is
# CI_STATUS. make release-test runs it. The branch model: RELEASE.md
# "Branches".
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tag=$here/tag-release.sh
rcb=$here/rc-branch.sh
t=$(mktemp -d)
trap 'rm -rf "$t"' EXIT
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t
export DRY_RUN=1
g() { git -C "$t/w" "$@"; }
fail=0
# expect OK|NO NEEDLE CMD...: the command passes (OK) or fails (NO), and its
# output says NEEDLE.
expect() {
	local want=$1 needle=$2 out rc=0
	shift 2
	out=$(cd "$t/w" && "$@" 2>&1) || rc=$?
	if { [ "$want" = OK ] && [ $rc -ne 0 ]; } || { [ "$want" = NO ] && [ $rc -eq 0 ]; } || ! grep -qF -- "$needle" <<<"$out"; then
		echo "FAIL: $* (want $want, \"$needle\"; exit $rc):"; sed 's/^/  /' <<<"$out"; fail=1
	fi
}

git init -q --bare -b main "$t/origin.git"
git clone -q "$t/origin.git" "$t/w" 2>/dev/null
printf '## v2.14.1 — d\n\n## v2.14.0 — d\n' >"$t/w/CHANGELOG.md" && g add CHANGELOG.md
g commit -q -m v2.14.0
g tag -a v2.14.0 -m v2.14.0
g push -q origin main v2.14.0
g branch -q v2.14.x && g push -q origin v2.14.x
g checkout -q -b dev && g commit -q --allow-empty -m feature && g push -q origin dev

# rc-branch: cut from origin/dev.
expect OK "dry run: git push origin $(g rev-parse origin/dev):refs/heads/v2.15.x" "$rcb" v2.15
expect NO "not vMAJOR.MINOR" "$rcb" v2.15.0
expect NO "exists already" "$rcb" v2.14
g branch -q v2.15.x origin/dev && g push -q origin v2.15.x
g checkout -q v2.15.x
expect NO 'no "## v2.15.0 — " section' env CI_STATUS=success "$tag" v2.15.0-rc.1
{ printf '## v2.15.0 — d\n\n'; cat "$t/w/CHANGELOG.md"; } >"$t/w/c" && mv "$t/w/c" "$t/w/CHANGELOG.md"
g commit -q -am "cut v2.15.0" && g push -q origin v2.15.x
g checkout -q dev

expect NO "not vX.Y.Z-rc.N or vX.Y.Z" "$tag" v2.15.0-beta.1
expect NO "not vX.Y.Z-rc.N or vX.Y.Z" "$tag" v2.15
expect NO "HEAD is on dev" env CI_STATUS=success "$tag" v2.15.0-rc.1
g checkout -q v2.14.x
expect NO "is tagged on v2.15.x" env CI_STATUS=success "$tag" v2.15.0-rc.1
g checkout -q v2.15.x
expect NO "ci.yml failed" env CI_STATUS=failed "$tag" v2.15.0-rc.1
expect NO "no run" env CI_STATUS=none "$tag" v2.15.0-rc.1
expect NO "is running" env CI_STATUS=running "$tag" v2.15.0-rc.1
expect NO "carries no rc" env CI_STATUS=success "$tag" v2.15.0
out=$(cd "$t/w" && CI_STATUS=success "$tag" v2.15.0-rc.1 2>&1)
grep -qF "dry run: git push origin refs/tags/v2.15.0-rc.1" <<<"$out" || { echo "FAIL: rc tag: $out"; fail=1; }
grep -qF "dry run: gh workflow run release.yml --ref v2.15.x -f version=v2.15.0-rc.1" <<<"$out" || { echo "FAIL: rc release.yml: $out"; fail=1; }
! grep -q ":refs/heads/main" <<<"$out" || { echo "FAIL: an rc moved main: $out"; fail=1; }

# A commit not pushed, and a dirty tree.
g commit -q --allow-empty -m fix
expect NO "is not on origin/v2.15.x" env CI_STATUS=success "$tag" v2.15.0-rc.1
g reset -q --hard HEAD~1
echo x >"$t/w/f" && g add f
expect NO "the tree has changes" env CI_STATUS=success "$tag" v2.15.0-rc.1
g reset -q --hard

# The rc held up: the final goes on its commit, and main moves to it.
g tag -a v2.15.0-rc.1 -m rc && g push -q origin v2.15.0-rc.1
expect NO "exists already" env CI_STATUS=success "$tag" v2.15.0-rc.1
out=$(cd "$t/w" && CI_STATUS=success "$tag" v2.15.0 2>&1) || { echo "FAIL: final: $out"; fail=1; }
grep -qF "v2.15.0 goes on v2.15.0-rc.1's commit" <<<"$out" || { echo "FAIL: final names its rc: $out"; fail=1; }
grep -qF "dry run: git push origin $(g rev-parse HEAD):refs/heads/main" <<<"$out" || { echo "FAIL: final does not move main: $out"; fail=1; }
# A fix after the rc: the new commit carries no rc.
g commit -q --allow-empty -m fix2 && g push -q origin v2.15.x
expect NO "carries no rc of v2.15.0" env CI_STATUS=success "$tag" v2.15.0
expect OK "dry run: git push origin refs/tags/v2.15.0-rc.2" env CI_STATUS=success "$tag" v2.15.0-rc.2
g tag -a v2.15.0-rc.2 -m rc && g push -q origin v2.15.0-rc.2
# main has a commit the release branch has not: no fast-forward, no tag.
g checkout -q main && g commit -q --allow-empty -m stray && g push -q origin main && g checkout -q v2.15.x
expect NO "main cannot fast-forward" env CI_STATUS=success "$tag" v2.15.0
g push -q -f origin v2.14.0^{commit}:refs/heads/main && g fetch -q origin
expect OK "refs/heads/main" env CI_STATUS=success "$tag" v2.15.0
g tag -a v2.15.0 -m final && g push -q origin v2.15.0
expect NO "is released already" env CI_STATUS=success "$tag" v2.15.0-rc.3

# A patch to the older line: tagged on v2.14.x, main stays at v2.15.0.
g checkout -q v2.14.x && g commit -q --allow-empty -m patch && g push -q origin v2.14.x
g tag -a v2.14.1-rc.1 -m rc && g push -q origin v2.14.1-rc.1
expect OK "main stays" env CI_STATUS=success "$tag" v2.14.1
out=$(cd "$t/w" && CI_STATUS=success "$tag" v2.14.1 2>&1)
! grep -q ":refs/heads/main" <<<"$out" || { echo "FAIL: a patch to an older line moved main: $out"; fail=1; }

# CI_STATUS is a dry run's only.
# gh is a stub that fails, so the real check refuses before anything is tagged.
mkdir "$t/bin" && printf '#!/bin/sh\necho "gh stub: $*" >&2\nexit 1\n' >"$t/bin/gh" && chmod +x "$t/bin/gh"
expect NO "gh stub" env DRY_RUN= CI_STATUS=success PATH="$t/bin:$PATH" "$tag" v2.14.1
[ "$(git -C "$t/origin.git" tag -l v2.14.1)" = "" ] || { echo "FAIL: CI_STATUS outside a dry run tagged"; fail=1; }

[ $fail = 0 ] && echo "tag-release-test: ok"
exit $fail
