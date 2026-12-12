#!/bin/sh
# Runs inside the pinned builder container (see build.sh). Usage:
#   mkrootfs.sh ARCH OUTDIR
set -eu

arch=$1
out=$2

# Every Debian package comes from this snapshot, the builder's tools too.
# Bump it (and the pin in internal/wsl/rootfs.json) to take updates.
snapshot=20261201T000000Z
SOURCE_DATE_EPOCH=$(date -u -d "$(echo "$snapshot" | sed 's/^\(....\)\(..\)\(..\)T.*/\1-\2-\3/')" +%s)
export SOURCE_DATE_EPOCH

# Docker's own packages: the same ones the Linux path asks for
# (docker-ce-rootless-extras), pinned by version. Docker keeps old versions
# in its repo, signed by the vendored key below.
docker_version=5:29.9.3-1~debian.13~trixie
containerd_version=2.4.2-4~debian.13~trixie
compose_version=5.8.1-1~debian.13~trixie
docker_fpr=9DC858229FC7DD38854AE2D88D81803C0EBFCD88

deb=http://snapshot.debian.org/archive/debian/$snapshot
sec=http://snapshot.debian.org/archive/debian-security/$snapshot

# The builder's own apt reads the same snapshot.
cat >/etc/apt/sources.list.d/debian.sources <<EOF
Types: deb
URIs: $deb
Suites: trixie trixie-updates
Components: main
Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg
EOF
apt-get -o Acquire::Check-Valid-Until=false -qq update
apt-get -qq install -y --no-install-recommends mmdebstrap gpg ca-certificates >/dev/null

# Check the vendored Docker key before anything trusts it.
mkdir -p /etc/apt/keyrings
gpg --dearmor </src/docker.asc >/etc/apt/keyrings/docker.gpg
got=$(gpg --show-keys --with-colons /etc/apt/keyrings/docker.gpg | awk -F: '/^fpr/{print $10; exit}')
if [ "$got" != "$docker_fpr" ]; then
	echo "docker.asc fingerprint is $got, want $docker_fpr" >&2
	exit 1
fi

packages="systemd systemd-sysv dbus dbus-user-session libpam-systemd \
ca-certificates procps iproute2 iptables uidmap slirp4netns \
docker-ce=$docker_version docker-ce-cli=$docker_version \
docker-ce-rootless-extras=$docker_version containerd.io=$containerd_version \
docker-compose-plugin=$compose_version"

tar=$out/hobkeep-wsl-rootfs-$arch.tar
# shellcheck disable=SC2086 # packages is a word list on purpose
mmdebstrap \
	--mode=root --variant=minbase --format=tar --architectures="$arch" \
	--aptopt='Acquire::Check-Valid-Until "false"' \
	--aptopt='Apt::Install-Recommends "false"' \
	--dpkgopt='path-exclude=/usr/share/doc/*' \
	--dpkgopt='path-include=/usr/share/doc/*/copyright' \
	--dpkgopt='path-exclude=/usr/share/man/*' \
	--dpkgopt='path-exclude=/usr/share/locale/*' \
	--dpkgopt='path-exclude=/usr/share/info/*' \
	--include="$(echo $packages | tr ' ' ',')" \
	--setup-hook='mkdir -p "$1/etc/apt/keyrings"' \
	--setup-hook='copy-in /etc/apt/keyrings/docker.gpg /etc/apt/keyrings' \
	--customize-hook='sh /src/customize.sh "$1"' \
	trixie "$tar" \
	"deb $deb trixie main" \
	"deb $deb trixie-updates main" \
	"deb $sec trixie-security main" \
	"deb [signed-by=/etc/apt/keyrings/docker.gpg] https://download.docker.com/linux/debian trixie stable"

# gzip -n leaves out the name and time, so the bytes depend only on the tar.
gzip -n -9 -f "$tar"
cd "$out"
sha256sum "hobkeep-wsl-rootfs-$arch.tar.gz" >"hobkeep-wsl-rootfs-$arch.tar.gz.sha256"
cat "hobkeep-wsl-rootfs-$arch.tar.gz.sha256"
