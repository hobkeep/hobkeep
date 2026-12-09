#!/bin/sh
# Builds the hobkeep WSL rootfs: a minimal Debian 13 (trixie) tarball for
# `wsl --import`. Run from anywhere; needs Docker. Usage:
#
#   distro/wsl/build.sh [amd64|arm64] [OUTDIR]
#
# The build is reproducible: every input is pinned (the builder image by
# digest, Debian by snapshot.debian.org timestamp, Docker's packages by
# version, the clock by SOURCE_DATE_EPOCH), so two builds of the same commit
# give the same bytes. CI rebuilds it and fails unless the SHA-256 matches
# the pin in internal/wsl/rootfs.json, which is what hobkeep.exe trusts.
#
# The builder container runs --privileged because mmdebstrap's root mode
# mounts /proc and /sys inside the chroot it builds. It runs only pinned
# code against pinned, signature-checked packages, on a build machine.
set -eu

arch=${1:-amd64}
out=${2:-out}
case $arch in amd64 | arm64) ;; *)
	echo "arch must be amd64 or arm64" >&2
	exit 2
	;;
esac

here=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$out"
out=$(cd "$out" && pwd)

# debian:trixie-slim, multi-arch index.
builder=debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0

docker run --rm --privileged --platform "linux/$arch" \
	-v "$here":/src:ro -v "$out":/out \
	"$builder" sh /src/mkrootfs.sh "$arch" /out
