#!/bin/sh
# tools/checksums-check.sh DIR: DIR holds a release's checksums.txt and its
# gwag_*.tar.gz; checksums.txt must name exactly those archives, each with
# its sha256 (tools/sign-release.sh, before it signs checksums.txt).
set -eu
d=${1:?usage: tools/checksums-check.sh DIR}
[ -f "$d/checksums.txt" ] || { echo "checksums: no $d/checksums.txt" >&2; exit 1; }
listed=$(awk '{ print $2 }' "$d/checksums.txt" | sort)
have=$(cd "$d" && ls gwag_*.tar.gz 2>/dev/null | sort)
[ -n "$have" ] || { echo "checksums: no gwag_*.tar.gz in $d" >&2; exit 1; }
[ "$listed" = "$have" ] || { printf 'checksums: checksums.txt names\n%s\nand the release has\n%s\n' "$listed" "$have" >&2; exit 1; }
(cd "$d" && sha256sum --quiet --strict -c checksums.txt) || { echo "checksums: an archive does not match checksums.txt" >&2; exit 1; }
echo "checksums.txt names the $(echo "$have" | wc -l) archives, each with its sha256"
