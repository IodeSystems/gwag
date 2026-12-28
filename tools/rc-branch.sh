#!/bin/sh
# make rc-branch VERSION=vMAJOR.MINOR: cut the release branch vMAJOR.MINOR.x
# from origin/dev and push it (RELEASE.md "Branches"). The rcs and the final
# of every vMAJOR.MINOR.Z are tagged there (make tag); hardening fixes land
# there and are merged back into dev at once. Refuses a branch that exists
# already, here or on origin.
#
# DRY_RUN=1 prints the push instead of doing it.
set -eu
v=${1:?usage: tools/rc-branch.sh vMAJOR.MINOR}
echo "$v" | grep -Eq '^v[0-9]+\.[0-9]+$' || { echo "not vMAJOR.MINOR (v2.15): $v" >&2; exit 1; }
b=$v.x
git fetch -q origin
git rev-parse -q --verify refs/remotes/origin/dev >/dev/null || { echo "origin has no dev" >&2; exit 1; }
if git rev-parse -q --verify "refs/remotes/origin/$b" >/dev/null || git rev-parse -q --verify "refs/heads/$b" >/dev/null; then
	echo "$b exists already: check it out (git checkout $b) and tag there" >&2; exit 1
fi
sha=$(git rev-parse origin/dev)
if [ -n "${DRY_RUN:-}" ]; then
	echo "dry run: git push origin $sha:refs/heads/$b"
	exit 0
fi
git push origin "$sha:refs/heads/$b"
git branch --track "$b" "origin/$b" 2>/dev/null || git fetch -q origin "$b:$b"
echo "cut $b from dev at $sha; next: git checkout $b, cut the CHANGELOG section, push, make tag VERSION=${v}.0-rc.1"
