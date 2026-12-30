#!/bin/sh
# Gives a CI machine a stand-in AMD GPU for the AMD case of scripts/ci/service-user-test.sh: a
# sysfs view of an RX 7900 XT (the hardware fixture) mounted over
# /sys/class/drm, and /dev/dri/renderD128 as a copy of /dev/null that only
# root may open. Needs root. Never run it on a machine with a real GPU.
set -eu
[ ! -e /dev/dri/renderD128 ] || { echo "this machine has a render node: it may have a real GPU" >&2; exit 1; }
here=$(cd "$(dirname "$0")" && pwd)
fix=$here/../../hardware/testdata/machines/linux-ryzen7-rx7900xt/root/sys/class/drm
drm=/run/hobkeep-fake-drm
mkdir -p "$drm"
cp -R "$fix"/. "$drm"/
mount --bind "$drm" /sys/class/drm
mkdir -p /dev/dri
mknod -m 0600 /dev/dri/renderD128 c 1 3
ls -l /dev/dri /sys/class/drm/card1/device/drm
