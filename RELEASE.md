# Release process

How `github.com/iodesystems/gwag/v2` is released: development on `dev`, a
release branch per minor, release candidates that CI passed, and a final
that is the rc's own commit, signed.

## Branches

- **`dev` is the development line.** Work lands there; nothing is merged
  to main by hand. ci.yml tests every push to dev.
- **A release is cut as the branch `vX.Y.x`** from origin/dev when one is
  due: `make rc-branch VERSION=vX.Y`. Release candidates `vX.Y.Z-rc.N`
  are tagged there.
- **An rc is a prerelease.** release.yml drafts it as a GitHub prerelease
  (never latest, so `install.sh`, which reads releases/latest, never
  installs it) and pushes the image `:X.Y.Z-rc.N` (not `:latest`). The Go
  proxy serves it to `go get github.com/iodesystems/gwag/v2@vX.Y.Z-rc.N`;
  `@latest` skips it (a semver prerelease). A consumer (dun) tries the rc
  before the final is tagged.
- **Hardening fixes go on `vX.Y.x`** and are merged back into dev right
  away. A fix after an rc means a new rc (`-rc.N+1`).
- **The final `vX.Y.Z` is tagged on the commit of the rc that held up.**
  `make tag` refuses a final whose commit carries no `vX.Y.Z-rc.N`, so
  what is released is the tested commit. Then it fast-forwards main to it
  (`git push origin SHA:main`, no force; it refuses before tagging if main
  is not an ancestor): **main is the latest release**, nothing else.
- **A patch to a past release** goes on its `vX.Y.x`, rc first, and is
  merged back into dev. When it is not the newest final, main and
  `:latest` stay where they are and it is not marked latest.

Every tag is gated on ci.yml having passed on its commit: `make tag` waits
for it, and release.yml checks it again before it builds.

## Cutting a release

1. **The branch.** For a new minor, `make rc-branch VERSION=v2.15`
   (pushes `v2.15.x` from origin/dev). For a patch, the line's existing
   `vX.Y.x`. `git checkout v2.15.x`.

2. **The changelog.** Move `## Unreleased` to a dated section on the
   release branch and push:

   ```markdown
   ## Unreleased

   ## v2.15.0 — 2026-MM-DD

   One line: what this release is for.

   ### Added
   …
   ```

   ```
   git commit -am "docs(release): cut v2.15.0"
   git push origin v2.15.x
   ```

   `make tag` refuses a version with no `## vX.Y.Z — ` section.

3. **The rc.** `make tag VERSION=v2.15.0-rc.1`. It waits for ci.yml on
   HEAD, tags, pushes the tag and starts release.yml, which builds the
   draft prerelease (GoReleaser, `.goreleaser.yaml`: the UI, `gwag` for
   linux and darwin on amd64 and arm64, `checksums.txt`, the multi-arch
   image `ghcr.io/iodesystems/gwag:2.15.0-rc.1`).

4. **Sign and publish the rc.** `make release VERSION=v2.15.0-rc.1` (see
   Signing). It is published as a prerelease. Tell dun the tag; dun tries
   it.

5. **Fixes.** On `v2.15.x`, push, merge back into dev, and
   `make tag VERSION=v2.15.0-rc.2`.

6. **The final.** On the rc's commit (HEAD of `v2.15.x` with nothing
   after it): `make tag VERSION=v2.15.0`, then
   `make release VERSION=v2.15.0`. It is published as latest, the image
   gets `:2.15.0` and `:latest`, and main is at it.

7. **Merge the release branch back into dev** (the changelog cut and any
   fixes): `git checkout dev && git merge v2.15.x && git push`.

8. **Check the proxy:** `go list -m -versions github.com/iodesystems/gwag/v2`.
   `GOPROXY=direct` if it lags.

Tags are annotated, not lightweight: `git describe` and the Go proxy
expect the metadata. A tag is never moved: if release.yml fails, fix the
cause and run it again (`gh workflow run release.yml --ref vX.Y.x -f
version=vX.Y.Z`); a draft is replaced (`replace_existing_draft`).

`make release-test` (and ci.yml) runs the tag checks in a throwaway
repository.

## Signing

A release's `checksums.txt` is signed with minisign, trusted comment
`gwag vX.Y.Z checksums` (an rc's: `gwag vX.Y.Z-rc.N checksums`), and the
signature published beside it as `checksums.txt.minisig`. It names every
archive by its sha256, so it covers them all. The public key is
`release/minisign.pub`.

The key is not in CI and not on disk: it lives in 1Password and signs
through websign (`github.com/iodesystems/trust`), the way dun's releases
are signed. `make release` (tools/sign-release.sh):

1. refuses a version that is not a draft;
2. downloads `checksums.txt` and the archives, and checks that it names
   exactly those archives, each with its sha256;
3. asks websign to sign it (tools/opsign.sh): the request appears on
   websign's page, Carl opens it on his phone or laptop, 1Password fills
   gwag's key in, and the page signs in the browser;
4. verifies the signature with the tag's `release/minisign.pub` and the
   trusted comment;
5. after a yes (`YES=1`: without asking), uploads the signature and
   publishes the draft.

`MINISIGN_VIA=op` signs on this machine with `op read` instead
(`MINISIGN_OP`, default `op://Release/gwag-minisign/secret-key`);
`MINISIGN_KEY=FILE` with a key file.

Verify a release:

```
minisign -Vm checksums.txt -P "$(tail -n1 release/minisign.pub)"
sha256sum -c --ignore-missing checksums.txt
```

### The key's first setup

gwag signs with dun's key, `0B8E69E68561D609` (the org release key,
which para also uses); `release/minisign.pub` is its public key. The
trusted comment tells the three apart, and gwag's proposers may sign
only `gwag …` comments. The steps below bound it (2027-01-01); they are
kept for a rebuild.

```
printf 'WEBSIGN_URL=https://websign.iodesystems.com\nWEBSIGN_PRODUCT=gwag\n' >> .env.local
trust enroll --product gwag --borrow dun     # prints the approval link and code
```

On trust's page, approve the enrollment with its code and dun's key
(filled from 1Password). Put dun's public key
(`dun/release/minisign.pub`) in `release/minisign.pub` and commit it on
dev (it reaches the next release branch). A later proposer (another
machine) enrolls with plain `trust enroll` and is approved with the same
key. `.env.local` holds the proposer's token and is gitignored.

## Versions

Reminder of the policy from [`docs/stability.md`](./docs/stability.md):

- **PATCH** (`x.y.z → x.y.(z+1)`): bug fixes, doc fixes, internal
  performance improvements. No surface change.
- **MINOR** (`x.y.z → x.(y+1).0`): adds stable symbols, promotes
  experimental → stable, additive proto / metric fields, raises
  defaults.
- **MAJOR** (`x.y.z → (x+1).0.0`): drops or renames stable symbols,
  changes wire format, demotes stable → experimental. A new major brings
  up a `/vN` import path; never break the existing module's tag history.

A dry run of the build without publishing:

```
goreleaser release --snapshot --clean --skip=publish
```
