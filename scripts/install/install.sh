#!/bin/sh
# Installs the hobkeep binary on Linux or macOS.
#
#   curl -fsSL https://raw.githubusercontent.com/hobkeep/hobkeep/main/scripts/install/install.sh | sh
#   sh install.sh [--version vX.Y.Z] [--dir ~/.local/bin]
#
# What it checks before anything is installed:
#   1. The binary's SHA-256 matches SHA256SUMS from the same release.
#   2. If cosign is installed, SHA256SUMS carries a valid keyless signature
#      made by this repository's release workflow for that tag (the
#      signature is in the public Rekor log). Without cosign, the trust
#      root is HTTPS to github.com; the script says so. Pass
#      --require-signature to refuse in that case.
# It installs to a user folder, never uses sudo, and changes nothing else.
set -eu

repo=hobkeep/hobkeep
version=
dir="$HOME/.local/bin"
require_sig=0

while [ $# -gt 0 ]; do
	case $1 in
	--version) version=$2; shift 2 ;;
	--dir) dir=$2; shift 2 ;;
	--require-signature) require_sig=1; shift ;;
	*) echo "unknown option: $1" >&2; exit 2 ;;
	esac
done

say() { printf '%s\n' "$*" >&2; }
die() { say "error: $*"; exit 1; }

case $(uname -s) in
Linux) os=linux ;;
Darwin) os=darwin ;;
*) die "this script is for Linux and macOS; on Windows use install.ps1" ;;
esac
case $(uname -m) in
x86_64 | amd64) arch=amd64 ;;
aarch64 | arm64) arch=arm64 ;;
*) die "unsupported CPU: $(uname -m)" ;;
esac

if [ -z "$version" ]; then
	# The latest published (not draft, not pre-release) release.
	version=$(curl -fsSL --proto '=https' --tlsv1.2 -o /dev/null -w '%{url_effective}' \
		"https://github.com/$repo/releases/latest" | sed 's#.*/tag/##')
fi
case $version in
v[0-9]*.[0-9]*.[0-9]*) ;;
*) die "bad version '$version'" ;;
esac

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM
base="https://github.com/$repo/releases/download/$version"
asset="hobkeep-$os-$arch"
fetch() { curl -fsSL --proto '=https' --tlsv1.2 -o "$tmp/$1" "$base/$1"; }

say "Downloading hobkeep $version for $os/$arch"
fetch "$asset"
fetch SHA256SUMS

if command -v cosign >/dev/null 2>&1; then
	fetch SHA256SUMS.sigstore.json
	cosign verify-blob \
		--bundle "$tmp/SHA256SUMS.sigstore.json" \
		--certificate-identity "https://github.com/$repo/.github/workflows/release.yml@refs/tags/$version" \
		--certificate-oidc-issuer https://token.actions.githubusercontent.com \
		"$tmp/SHA256SUMS" >/dev/null 2>&1 || die "SHA256SUMS signature does not verify; nothing installed"
	say "Signature verified: built by $repo's release workflow for $version"
elif [ $require_sig = 1 ]; then
	die "cosign is not installed and --require-signature was given; nothing installed"
else
	say "cosign not found: checking the checksum only (trusting HTTPS to github.com)."
	say "For a signature check, install cosign and run this again."
fi

want=$(awk -v f="$asset" '$2 == f || $2 == "*" f { print $1 }' "$tmp/SHA256SUMS")
[ -n "$want" ] || die "$asset is not in SHA256SUMS"
if command -v sha256sum >/dev/null 2>&1; then
	got=$(sha256sum "$tmp/$asset" | cut -d' ' -f1)
else
	got=$(shasum -a 256 "$tmp/$asset" | cut -d' ' -f1)
fi
[ "$got" = "$want" ] || die "checksum mismatch for $asset; nothing installed"
say "Checksum verified"

mkdir -p "$dir"
chmod 0755 "$tmp/$asset"
mv -f "$tmp/$asset" "$dir/hobkeep"
say "Installed $dir/hobkeep"
case ":$PATH:" in
*":$dir:"*) ;;
*) say "Add $dir to your PATH to run hobkeep." ;;
esac
say "Next: hobkeep hardware, then hobkeep models choose"
