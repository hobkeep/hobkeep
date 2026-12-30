#!/bin/sh
# Builds release binaries reproducibly. Usage: build.sh TAG OUTDIR
#
# Same inputs, same bytes: -trimpath, an empty build id, CGO off, and the
# version, commit and date taken from the tag and the commit (not the clock).
set -eu
tag=$1
out=$2
case $tag in v[0-9]*) ;; *)
	echo "tag must look like v1.2.3" >&2
	exit 2
	;;
esac
commit=$(git rev-parse HEAD)
date=$(git log -1 --format=%cI HEAD)
pkg=github.com/hobkeep/hobkeep/internal/buildinfo
ldflags="-s -w -buildid= -X $pkg.version=$tag -X $pkg.commit=$commit -X $pkg.date=$date"
mkdir -p "$out"
export CGO_ENABLED=0
# Linux comes first: each hobkeep.exe and macOS build carries the hash of
# the Linux binary it uses (in the WSL distro, or in the containers).
for target in linux/amd64 linux/arm64 windows/amd64 windows/arm64 darwin/amd64 darwin/arm64; do
	os=${target%/*}
	arch=${target#*/}
	ext=
	flags=$ldflags
	if [ "$os" = windows ]; then
		ext=.exe
	fi
	# hobkeep.exe puts the Linux binary in the WSL distro; on a Mac it goes
	# into the containers.
	if [ "$os" = windows ] || [ "$os" = darwin ]; then
		linux=$out/hobkeep-linux-$arch
		sum=$( (sha256sum "$linux" 2>/dev/null || shasum -a 256 "$linux") | cut -d' ' -f1)
		size=$(wc -c <"$linux" | tr -d ' ')
		flags="$ldflags -X github.com/hobkeep/hobkeep/internal/wsl.linuxPin=$sum:$size"
	fi
	GOOS=$os GOARCH=$arch go build -trimpath -buildvcs=false -ldflags "$flags" \
		-o "$out/hobkeep-$os-$arch$ext" ./cmd/hobkeep
done
# The maintainers' catalog signer, for the offline Linux boot.
for arch in amd64 arm64; do
	GOOS=linux GOARCH=$arch go build -trimpath -buildvcs=false -ldflags "$ldflags" \
		-o "$out/hobkeep-publish-linux-$arch" ./cmd/hobkeep-publish
done
