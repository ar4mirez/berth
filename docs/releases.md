# Releases

berth is released from tags. Each release is signed and has build provenance.

## Versions

berth uses semantic versioning: `vMAJOR.MINOR.PATCH`.
- **While berth is below 1.0, a MINOR bump may change behaviour.** PARITY.md records every intended difference from
  ccenv, and the release notes call out anything that touches the image, since that needs a restart of each org to
  take effect.
- **A tag with a suffix is marked as a pre-release** (`v0.2.0-rc.1`, for example).
- **Snapshots** (CI builds of `main`) are `<next>-snapshot+<commit>`.

## What a release contains

- `berth_<version>_<os>_<arch>.tar.gz` for linux and darwin, amd64 and arm64.
- `checksums.txt`: the sha256 of every archive.
- `checksums.txt.sigstore.json`: a keyless cosign signature over `checksums.txt`. Its certificate names
  `.github/workflows/release.yml` at that release's tag, in `ar4mirez/berth`.
- A build-provenance attestation (SLSA) for each archive and for `checksums.txt`, stored with GitHub.
- Release notes generated from the merged PRs.

## Verifying a release

```bash
v=v0.1.0                                   # the release you're installing
gh release download "$v" -R ar4mirez/berth -D berth-"$v" && cd berth-"$v"

# 1. The checksums were signed by berth's release workflow, at that tag.
#    (v0.3.0 and later use the standard Sigstore bundle: add --new-bundle-format, as here.)
cosign verify-blob --new-bundle-format --bundle checksums.txt.sigstore.json \
  --certificate-identity "https://github.com/ar4mirez/berth/.github/workflows/release.yml@refs/tags/$v" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  checksums.txt

# 2. The archive matches its checksum.
sha256sum -c --ignore-missing checksums.txt        # macOS: shasum -a 256 -c --ignore-missing checksums.txt

# 3. Optional: its provenance (which workflow and commit built it).
gh attestation verify berth_*_linux_amd64.tar.gz -R ar4mirez/berth
```

Steps 1 and 2 together cover every archive. `docs/host-install.md` puts them in the install steps.

## Upgrading

From v0.3.0, berth upgrades itself:

```bash
berth system upgrade                    # the latest release
berth system upgrade --version v0.4.0   # a given one
berth system upgrade --rollback         # back to the version before
```

What `berth system upgrade` does:
- **Verifies before installing.** It downloads the release for this platform, and checks the signature over
  `checksums.txt` against Sigstore's trust root: the certificate must name berth's release workflow at that tag,
  and the signature must be in the transparency log. It then checks the archive's checksum. **Nothing changes unless
  both pass.**
- **Installs next to the current version,** in `~/.local/opt/berth/<version>/`, and checks that the new binary runs
  as that version.
- **Switches the `berth` link to it,** using the new binary's own `install`, so the shell completion matches.
- **Keeps the previous version** for `--rollback`.
- **Never restarts a container.** It says whether the container image changes. If it does, each org picks the new
  image up at its next restart: `docs/image-update.md`.

berth does all this itself, with no cosign or gh needed on the host. Releases before v0.3.0 were signed in cosign's older
bundle format; install those by hand.

## What a release has (#60)

| File | What |
|---|---|
| `berth_<v>_<os>_<arch>.tar.gz` | the binary, with the README, LICENSE, man pages and completion (linux and darwin, amd64 and arm64) |
| `berth_<v>_<arch>.deb`, `berth-<v>-1.<arch>.rpm`, `berth-<v>-1-<arch>.pkg.tar.zst` | packages for Debian and Ubuntu, Fedora and RHEL, and Arch (linux, amd64 and arm64) |
| the apt and yum repositories | the same packages of the latest five releases, at `https://ar4mirez.github.io/berth/apt` and `/rpm`, with an index signed by berth's packages key ([getting started](getting-started.md#install-berth)) |
| `berth_<v>.tar.gz` | the source, which the AUR's `berth` package builds |
| `install.sh` | the install script ([Getting started](getting-started.md#install-berth)) |
| `checksums.txt`, `checksums.txt.sigstore.json` | every file's SHA-256, and its signature |

mise installs from the archives above, so it needs nothing published for it. The `packages` workflow tests it every week,
on Linux and macOS, x64 and arm64.

The release also publishes the AUR packages (`berth-bin`, `berth`), only when the workflow has their secret: `AUR_KEY`
(the AUR account's SSH key). Once they publish, set the repository variable `AUR` to `true`, and the `packages` workflow
tests installing from there every week.

Homebrew gets no new releases: the cask in `ar4mirez/homebrew-tap` stays at 0.18.0, and
[its users can switch to mise](getting-started.md#switch-from-homebrew-to-mise).

## Cutting a release (maintainers)

1. `main` is green in `ci` and `integration`.
2. Tag and push:
   ```bash
   git tag -a v0.1.0 -m v0.1.0 && git push origin v0.1.0
   ```
3. The `release` workflow does the rest, in order:
   - builds the archives;
   - signs `checksums.txt`;
   - publishes the release;
   - verifies the signature and the checksums, as a user would;
   - attests provenance.

Pull requests that change `.goreleaser.yaml` or the release workflow run the same pipeline as a dry run. It builds,
signs and verifies, and publishes nothing. `gh workflow run release` runs the dry run by hand.

## Releases that change the image

A release whose image changed reaches each org only at that org's next restart. `docs/image-update.md` rolls one out:
one org at a time, each restart approved, verified and undoable. Its release notes list the image changes.

## The released image

From the first release after #41, the release workflow also builds the container image for linux/amd64 and
linux/arm64, publishes it as `ghcr.io/ar4mirez/berth-image`, tagged with berth's content hash and the version, signs it
with cosign (keyless, same identity as above), and attests its provenance. The release binary embeds its digest
(`berth --version` shows it), and berth pulls that digest instead of building: `berth system pull` gets it ahead of time,
restarting nothing. When the pull fails, berth builds locally, as before.

To check the image yourself:

```bash
cosign verify ghcr.io/ar4mirez/berth-image@<digest> \
  --certificate-identity "https://github.com/ar4mirez/berth/.github/workflows/release.yml@refs/tags/<version>" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
gh attestation verify oci://ghcr.io/ar4mirez/berth-image@<digest> -R ar4mirez/berth
```

### The package mirror's image

The release workflow publishes `ghcr.io/ar4mirez/berth-egress`, the [package mirror](guides/mirror.md), the same way: built from `egress/Dockerfile`, tagged with its content hash and the version, signed with cosign and attested, its digest embedded in the release binary. berth pulls it when an org in mirror mode starts, and builds it on the host if it can't. The commands above check it too, with `berth-egress` in place of `berth-image`.

A new GHCR package starts private. After the first release that has it, make `berth-egress` public in the package's settings, or every host builds it itself.

## Keeping the image's tools current

The image pins every tool it downloads, by version and checksum: the base image by digest, gh, ttyd and mise by
sha256, and Claude Code by its npm integrity. They're kept current without third-party apps:

| What | Bumped by |
|---|---|
| the base image's digest, Go modules, GitHub Actions | GitHub's Dependabot, weekly |
| gh, ttyd, mise, Claude Code (`# pin:` lines in `image/Dockerfile`) | the `pinbump` workflow (`tools/pinbump`), weekly or `gh workflow run pinbump` |

`pinbump` opens one PR per tool, with the version and its checksums changed together:

- **Where the checksums come from:** the project's own checksum file in its GitHub release, which must match GitHub's
  own digest of each asset where GitHub has one; for Claude Code, the integrity the npm registry signed, which must
  verify with npm's published keys. A mismatch is refused, and nothing is opened. Claude Code follows its `stable`
  dist-tag.
- **What the PR runs:** `ci` and the `image` build, which checks each download against its checksum and the installed
  versions against the pins.
- **Live orgs:** a merged bump reaches an org only in a release, at that org's next restart (above).
