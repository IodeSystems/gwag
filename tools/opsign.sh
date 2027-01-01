#!/usr/bin/env bash
# Sign one file with a minisign key that lives in 1Password, on this machine.
# Every signature gwag publishes goes through here (make release):
# the key is not in CI and never written to disk.
#
#   tools/opsign.sh FILE "TRUSTED COMMENT"      → FILE.minisig
#
# The key: MINISIGN_OP, a 1Password secret reference (op read), default
# op://Release/gwag-minisign/secret-key. The field holds the secret key file
# whole, or only its base64 line (a one-line field: the comment line is
# added back). A passwordless key (minisign -G -W) is the usual one, since
# 1Password guards it; a key with a password is asked for it here.
# MINISIGN_KEY, a secret key FILE, is used instead when set (no 1Password).
#
# websign (now trust) is the default when .env.local (the repo root's) has a
# WEBSIGN_TOKEN (trust enroll; github.com/iodesystems/trust): the
# request goes to websign, whose page lists it; Carl opens it on his phone or
# laptop, 1Password fills gwag's key into the page, and the page signs in his
# browser. Nothing here holds or reads the key, so this is the way to sign
# from a session he is not sitting at. Needs trust (or websign) on PATH, not minisign or
# op. MINISIGN_VIA=op (or MINISIGN_KEY) signs here instead.
#
# The trusted comment is what binds a signature to what it is for: a
# release's checksums.txt is signed "gwag <version> checksums", and
# tools/sign-release.sh refuses any other. Every kind of signed thing needs
# its own, so one cannot be passed off as another.
#
# Needs minisign, and op (the 1Password CLI, with the desktop app's CLI
# integration on for the approval prompt) unless MINISIGN_KEY is set.
set -euo pipefail

[ $# -eq 2 ] || { echo "usage: tools/opsign.sh FILE \"TRUSTED COMMENT\"" >&2; exit 2; }
file=$1 comment=$2
[ -f "$file" ] || { echo "opsign: no file $file" >&2; exit 1; }
[ -n "$comment" ] || { echo "opsign: the trusted comment is empty" >&2; exit 1; }
root=$(git rev-parse --show-toplevel)
via=${MINISIGN_VIA:-}
if [ -z "$via" ] && [ -z "${MINISIGN_KEY:-}" ] && grep -q '^WEBSIGN_TOKEN=' "$root/.env.local" 2>/dev/null; then
	via=websign
fi
if [ "$via" = websign ]; then
	# trust is websign's new name (same flags, same .env.local); either will do.
	cli=$(command -v trust || command -v websign || true)
	[ -n "$cli" ] || { echo "opsign: trust (websign) is not installed (github.com/iodesystems/trust: make build, put it on PATH)" >&2; exit 1; }
	exec "$cli" sign -env "$root/.env.local" -comment "$comment" -o "$file.minisig" "$file"
fi
command -v minisign >/dev/null || { echo "opsign: minisign is not installed" >&2; exit 1; }

if [ -n "${MINISIGN_KEY:-}" ]; then
	exec minisign -S -s "$MINISIGN_KEY" -m "$file" -x "$file.minisig" -t "$comment"
fi

ref=${MINISIGN_OP:-op://Release/gwag-minisign/secret-key}
command -v op >/dev/null || { echo "opsign: op (the 1Password CLI) is not installed; or set MINISIGN_KEY to a key file" >&2; exit 1; }
# Read once first: a failed read inside the pipe below would reach
# minisign as an empty key, with its error and not op's.
op read --no-newline "$ref" >/dev/null || { echo "opsign: op read $ref failed (MINISIGN_OP names the key's field)" >&2; exit 1; }
echo "opsign: signing $file (\"$comment\") with $ref" >&2
# The key goes from op to minisign through a pipe. A one-line field is the
# base64 line only: the file's comment line goes back in front of it.
minisign -S -m "$file" -x "$file.minisig" -t "$comment" \
	-s <(op read --no-newline "$ref" | awk 'NR == 1 && !/^untrusted comment:/ { print "untrusted comment: minisign secret key" } { print }')
