# Releases and installing

## Installing

Linux and macOS:

```bash
curl -fsSL https://raw.githubusercontent.com/hobkeep/hobkeep/main/scripts/install/install.sh | sh
```

Windows (PowerShell, no admin needed):

```powershell
irm https://raw.githubusercontent.com/hobkeep/hobkeep/main/scripts/install/install.ps1 | iex
```

Both scripts download the binary for your OS and CPU from the latest
release. Before installing anything they check:

1. **Checksum.** The binary's SHA-256 must match `SHA256SUMS` from the same
   release.
2. **Signature, if cosign is installed.** `SHA256SUMS` must carry a keyless
   signature from `.github/workflows/release.yml` in this repository, for
   that exact tag, issued by GitHub's OIDC provider and recorded in the
   public Rekor log.

Without cosign, the only trust root is HTTPS to github.com, and the script
says so. Pass `--require-signature` (`-RequireSignature` on Windows) to
refuse instead.

Each script installs into a user folder (`~/.local/bin`, or
`%LOCALAPPDATA%\hobkeep\bin`), never asks for sudo or admin, and changes
nothing else. The Windows script adds its folder to your user PATH.
Reading a script before piping it to a shell is always wise. Both are
short.

`installers.yml` runs both scripts on GitHub's Linux, macOS and Windows
runners (Windows PowerShell 5.1 and PowerShell 7) against a stand-in
release, including tampered and unsigned ones.

### Verifying by hand

```bash
tag=v0.1.0
cosign verify-blob --bundle SHA256SUMS.sigstore.json \
  --certificate-identity "https://github.com/hobkeep/hobkeep/.github/workflows/release.yml@refs/tags/$tag" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  SHA256SUMS
sha256sum --ignore-missing -c SHA256SUMS
```

Every file also has its own `.sigstore.json` bundle, verified the same way.

## What a release contains

| File | What |
|---|---|
| `hobkeep-{linux,darwin,windows}-{amd64,arm64}[.exe]` | the CLI and engine |
| `hobkeep-publish-linux-{amd64,arm64}` | the maintainers' catalog tool, as hobkeep/data's CI uses it; built without YubiKey support ([catalog-keys.md](catalog-keys.md)) |
| `hobkeep.cdx.json` | CycloneDX SBOM of the hobkeep binary's Go modules |
| `SHA256SUMS` | checksums of all of the above |
| `*.sigstore.json` | a cosign bundle for each file |
| `hobkeep-wsl-rootfs-{amd64,arm64}.tar.gz` (+ `.sha256`, `.sigstore.json`) | the WSL image, from `rootfs.yml` ([wsl.md](wsl.md)) |

## Reproducible builds

`scripts/release/build.sh TAG OUT` builds every binary with `-trimpath`,
an empty build id and CGO off. The version, commit and date come from the
tag and the commit, not from the clock. The same commit, tag and Go
version (from `go.mod`) give the same bytes, so anyone can rebuild a
release and compare it with `SHA256SUMS`:

```bash
git checkout v0.1.0
scripts/release/build.sh v0.1.0 /tmp/rebuild
(cd /tmp/rebuild && sha256sum *)
```

## Cutting a release (maintainers)

1. Tag a signed commit on main:
   `git tag -s v0.1.0 -m v0.1.0 && git push origin v0.1.0`.
2. `release.yml` builds and checksums the binaries, writes the SBOM, signs
   everything with keyless cosign, and attaches it all to a **draft**
   release. `rootfs.yml` rebuilds the WSL image, checks it against the pin,
   signs it and attaches it to the same release.
3. Check the draft: every file is there, and a rebuild on another machine
   matches `SHA256SUMS`. Then write the notes and publish. The install
   scripts only see published releases.
