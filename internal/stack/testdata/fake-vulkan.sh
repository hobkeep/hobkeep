#!/bin/sh
# Gives a CI machine a stand-in GPU for the AMD and Intel cases of
# scripts/ci/service-user-test.sh: the sysfs view of a hardware fixture
# (amd: an RX 7900 XT; intel: UHD Graphics 630 and an Arc B580) in
# /run/hobkeep-fake-drm, which the test mounts over /sys/class/drm in the
# engine's own mount namespace only (over the real one, rootless Docker
# could no longer mount sysfs into containers), and the card's render
# node as a copy of /dev/null that only root may open.
# Usage: fake-vulkan.sh amd|intel. Needs root. Never run it on a machine with
# a real GPU.
set -eu
case ${1:-} in
amd) machine=linux-ryzen7-rx7900xt node=renderD128 ;;
intel) machine=linux-i7-10700-arc-b580 node=renderD129 ;;
*) echo "usage: $0 amd|intel" >&2; exit 2 ;;
esac
if ls /dev/dri/renderD* >/dev/null 2>&1; then
  echo "this machine has a render node: it may have a real GPU" >&2
  exit 1
fi
here=$(cd "$(dirname "$0")" && pwd)
fix=$here/../../hardware/testdata/machines/$machine/root/sys/class/drm
drm=/run/hobkeep-fake-drm
mkdir -p "$drm"
cp -R "$fix"/. "$drm"/
mkdir -p /dev/dri
mknod -m 0600 /dev/dri/$node c 1 3
ls -l /dev/dri "$drm"/card*/device/drm
