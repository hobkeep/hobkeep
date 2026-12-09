#!/bin/sh
# mmdebstrap customize hook: $1 is the finished chroot. Runs before the
# tarball is written.
set -eu
root=$1

# No apt at install or at run time: the image is replaced as a whole by a
# newer signed image, never patched in place. Leave no package sources, no
# lists and no caches, so nothing in the distro can fetch packages.
rm -f "$root/etc/apt/sources.list"
rm -rf "$root/etc/apt/sources.list.d" "$root/etc/apt/keyrings"
mkdir -p "$root/etc/apt/sources.list.d"
rm -rf "$root/var/lib/apt/lists" "$root/var/cache/apt"
mkdir -p "$root/var/lib/apt/lists/partial" "$root/var/cache/apt/archives/partial"

# Rootful Docker stays off: hobkeep runs rootless Docker as the _hobkeep
# service user (docs/service-user.md).
chroot "$root" systemctl mask docker.service docker.socket containerd.service

# systemd makes a machine-id on first boot; an empty file keeps the image
# free of one (and the same for every install).
: >"$root/etc/machine-id"
rm -f "$root/var/lib/dbus/machine-id"

# Logs and state from the build itself.
rm -rf "$root/var/log/"* "$root/tmp/"* "$root/var/tmp/"*
rm -f "$root/var/cache/ldconfig/aux-cache"

# mmdebstrap copies the build host's name; WSL sets the real one at boot.
echo hobkeep >"$root/etc/hostname"

# mmdebstrap copies the build host's resolver config, which would make the
# image depend on where it was built. WSL writes the real one at boot.
printf '# Written by WSL at boot.\n' >"$root/etc/resolv.conf"

# wsl.conf from the source tree, owned by root whoever checked it out
# (copy-in would keep the checkout's uid, which differs between machines).
install -m 0644 -o 0 -g 0 /src/wsl.conf "$root/etc/wsl.conf"
